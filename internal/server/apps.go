package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 믿는 앱: 이 서버의 계정에 연결을 부탁할 수 있는 프로그램의 목록. 스스로 등록하는 길은 없다.
//
// 지키는 것:
//   - 목록에 없는 앱에는 아무것도 하지 않는다. 앱 정보도 목록에 있는 주소만 읽는다: 남이 준 주소로 서버가 나가지 않는다.
//   - 돌아갈 주소는 글자까지 같아야 한다. 자기 컴퓨터의 http 주소 셋(127.0.0.1, [::1], localhost)만 포트가 달라도 된다. 셋은
//     서로 다른 주소다.
//   - 목록에 있는 앱을 남이 되풀이해 불러도 밖으로 나가는 읽기는 앱 하나에 1분에 한 번을 넘지 않는다. 읽은 것은 24시간, 읽지 못한
//     것은 1분 기억하고, 함께 온 요청은 읽기 하나를 나눠 기다린다.
//   - 다시 읽지 못하면 앞에 읽은 것을 쓴다. 앱 쪽이 잠깐 멎었다고 연결이 막히지 않게 하려는 것이다. 앱이 거둔 주소를 언제까지나
//     믿지 않도록 읽은 지 7일이면 버린다. 처음부터 믿는 앱은 그때 여기에 적어 둔 주소로 돌아간다.

const (
	appInfoLife  = 24 * time.Hour
	appInfoStale = 7 * 24 * time.Hour
	appInfoRetry = time.Minute
	appInfoWait  = 5 * time.Second
	maxAppInfo   = 64 << 10
)

// App is a program that may ask for a connection.
type App struct {
	ID        string   // client_id
	Name      string   // 허락 화면에 보이는 이름. 앱이 스스로 말한 이름은 쓰지 않는다
	Redirects []string // 돌아갈 수 있는 주소. Metadata면 읽지 못했을 때의 것
	Metadata  bool     // ID가 앱 정보(Client ID Metadata Document)의 주소다
}

// AppSource reads what an app says about itself at its address id.
type AppSource interface {
	Fetch(ctx context.Context, id string) (App, error)
}

var builtInApps = []App{
	{ID: cloudapi.LoginClient, Name: "orbit-mem", Redirects: []string{"http://127.0.0.1/callback"}},
	{ID: "https://claude.ai/oauth/mcp-oauth-client-metadata", Name: "Claude", Redirects: []string{"https://claude.ai/api/mcp/auth_callback"}, Metadata: true},
	{ID: "https://claude.ai/oauth/claude-code-client-metadata", Name: "Claude Code",
		Redirects: []string{"http://localhost/callback", "http://127.0.0.1/callback"}, Metadata: true},
}

var (
	errAppAddress = i18n.Err("server.err.app")
	errAppID      = i18n.Err("server.err.app_id")

	errNoApp     = errors.New("the app is not on the list")
	errAppUnread = errors.New("the metadata of the app could not be read")

	appIDPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]*$`)
	returnPattern  = regexp.MustCompile(`^[A-Za-z0-9._~:/?\[\]@!$&'()*+,;=%-]+$`) // #은 앱이 받지 못한다
	returnHost     = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]*)?$`)
	loopbackReturn = regexp.MustCompile(`^(http://(?:127\.0\.0\.1|\[::1\]|localhost))(?::([1-9][0-9]{0,4}))?((?:[/?].*)?)$`)
)

// ParseApp reads the address of an app's metadata document given to the server: https with a path.
func ParseApp(address string) (App, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || strings.ContainsAny(address, "?#") ||
		!hostPattern.MatchString(strings.ToLower(u.Hostname())) || strings.Trim(u.Path, "/") == "" {
		return App{}, errAppAddress
	}
	for part := range strings.SplitSeq(u.Path, "/") {
		if part == "." || part == ".." {
			return App{}, errAppAddress
		}
	}
	return App{ID: address, Name: u.Host, Metadata: true}, nil
}

// ParseAppID reads an app without a metadata document given to the server, as "id=return address".
func ParseAppID(text string) (App, error) {
	id, to, _ := strings.Cut(text, "=")
	if !appIDPattern.MatchString(id) || id == cloudapi.LoginClient || !goodReturn(to) {
		return App{}, errAppID
	}
	return App{ID: id, Name: id, Redirects: []string{to}}, nil
}

// goodReturn says whether an app may have the return address to at all: https, or http of the person's own computer, with
// the characters of an address only (RFC 3986). It is asked when an app is given, when its metadata is read, and before
// anyone is shown a page or sent anywhere. 그 밖의 글자는 브라우저와 머리글이 저마다 다르게 읽어서, 확인한 주소와 가는 주소가
// 달라질 수 있다.
func goodReturn(to string) bool {
	u, err := url.Parse(to)
	if err != nil || u.User != nil || !returnPattern.MatchString(to) {
		return false
	}
	_, _, own := cutPort(to)
	return own || u.Scheme == "https" && returnHost.MatchString(u.Host)
}

// cutPort is the address to of the person's own computer without its port, in two parts. It is false for every other.
func cutPort(to string) (host, rest string, ok bool) {
	m := loopbackReturn.FindStringSubmatch(to)
	if m == nil {
		return "", "", false
	}
	if n, err := strconv.Atoi(m[2]); m[2] != "" && (err != nil || n > 65535) {
		return "", "", false
	}
	return m[1], m[3], true
}

// returns says whether to is one of the return addresses of the app.
func (a App) returns(to string) bool {
	return slices.ContainsFunc(a.Redirects, func(registered string) bool {
		if registered == to {
			return true
		}
		h1, r1, ok1 := cutPort(registered)
		h2, r2, ok2 := cutPort(to)
		return ok1 && ok2 && h1 == h2 && r1 == r2
	})
}

// appList is the apps the server trusts, with what was read about them.
type appList struct {
	source AppSource
	now    func() time.Time
	log    *log.Logger
	apps   map[string]App // 서버를 만든 뒤에는 바뀌지 않는다

	mu   sync.Mutex
	info map[string]*appInfo
}

// appInfo is what is known of one app with a metadata document. appList.mu guards it.
type appInfo struct {
	redirects []string
	readAt    time.Time     // redirects를 읽은 때. 읽은 적이 없으면 0
	failedAt  time.Time     // 마지막으로 읽지 못한 때
	reading   chan struct{} // 지금 도는 읽기. 끝나면 닫힌다
}

func newAppList(now func() time.Time, logs *log.Logger) *appList {
	l := &appList{source: newWebApps(), now: now, log: logs, apps: map[string]App{}, info: map[string]*appInfo{}}
	for _, a := range builtInApps {
		l.add(a)
	}
	return l
}

// add puts a on the list. The same id again adds its return addresses, but a built-in app stays as it is.
func (l *appList) add(a App) {
	if old, ok := l.apps[a.ID]; ok {
		if slices.ContainsFunc(builtInApps, func(b App) bool { return b.ID == a.ID }) {
			return
		}
		a.Redirects = append(slices.Clone(old.Redirects), a.Redirects...)
	}
	l.apps[a.ID] = a
}

// WithApps lets more apps ask for a connection, beside the ones the server knows (ParseApp, ParseAppID).
func WithApps(apps ...App) Option {
	return func(s *Server) {
		for _, a := range apps {
			s.apps.add(a)
		}
	}
}

// WithoutApps gives the server no way in for apps: /mcp and what tells of it are not there, and only orbit-mem login is on the
// list, whatever WithApps adds. The computers go on as before.
func WithoutApps() Option { return func(s *Server) { s.noApps = true } }

// onlyLogin takes every app off the list but the login of the computers.
func (l *appList) onlyLogin() {
	maps.DeleteFunc(l.apps, func(id string, _ App) bool { return id != cloudapi.LoginClient })
}

// lives says whether origin, as a browser writes it, is that of an app on the list: of its metadata or of its return address.
func (l *appList) lives(origin string) bool {
	for id, a := range l.apps {
		for _, address := range append([]string{id}, a.Redirects...) {
			if u, err := url.Parse(address); err == nil && u.Scheme == "https" && strings.EqualFold("https://"+u.Host, origin) {
				return true
			}
		}
	}
	return false
}

// WithAppSource reads the metadata of the apps from source and not from the web.
func WithAppSource(source AppSource) Option { return func(s *Server) { s.apps.source = source } }

// has says whether the app called id is on the list. It reads nothing.
func (l *appList) has(id string) bool {
	_, ok := l.apps[id]
	return ok
}

// find is the app called id with its return addresses as they are now. errNoApp when it is not on the list, errAppUnread
// when nothing is known of where it returns to.
func (l *appList) find(ctx context.Context, id string) (App, error) {
	a, ok := l.apps[id]
	if !ok {
		return App{}, errNoApp
	}
	if !a.Metadata {
		return a, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.info[id]
	if k == nil {
		k = &appInfo{}
		l.info[id] = k
	}
	if l.due(k) {
		if k.reading == nil {
			k.reading = make(chan struct{})
			go l.read(id, k) // 물어본 사람이 떠나도 끝까지 읽는다: 함께 기다리는 사람이 있다
		}
		reading := k.reading
		l.mu.Unlock()
		select {
		case <-reading:
		case <-ctx.Done():
		}
		l.mu.Lock()
		if err := ctx.Err(); err != nil {
			return App{}, err
		}
	}
	if !k.readAt.IsZero() && l.now().Sub(k.readAt) < appInfoStale {
		a.Redirects = k.redirects
	}
	if len(a.Redirects) == 0 {
		return App{}, errAppUnread
	}
	return a, nil
}

// due says whether k is to be read now.
func (l *appList) due(k *appInfo) bool {
	now := l.now()
	return (k.readAt.IsZero() || now.Sub(k.readAt) >= appInfoLife) && (k.failedAt.IsZero() || now.Sub(k.failedAt) >= appInfoRetry)
}

// read reads the app called id into k and lets those waiting for k.reading go on.
func (l *appList) read(id string, k *appInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), appInfoWait)
	defer cancel()
	a, err := l.source.Fetch(ctx, id)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		k.redirects, k.readAt, k.failedAt = a.Redirects, l.now(), time.Time{}
	} else {
		k.failedAt = l.now()
		l.log.Printf("app %s: %v", id, err) // 주소는 서버를 돌리는 사람이 정한 것이다
	}
	close(k.reading)
	k.reading = nil
}

// webApps is the AppSource that asks the web.
type webApps struct{ client *http.Client }

func newWebApps() webApps {
	return webApps{&http.Client{Timeout: appInfoWait, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Fetch reads the metadata document at id. Return addresses in it that no app may have (goodReturn) are left out.
func (s webApps) Fetch(ctx context.Context, id string) (App, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return App{}, err
	}
	r.Header.Set("Accept", "application/json")
	res, err := s.client.Do(r)
	if err != nil {
		return App{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return App{}, fmt.Errorf("status %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAppInfo+1))
	if err != nil {
		return App{}, err
	}
	if len(body) > maxAppInfo {
		return App{}, errors.New("too large")
	}
	var doc struct {
		ID        string   `json:"client_id"`
		Redirects []string `json:"redirect_uris"`
		Method    string   `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return App{}, errors.New("not the JSON of an app")
	}
	switch {
	case doc.ID != id:
		return App{}, errors.New("client_id is another address")
	case doc.Method != "" && doc.Method != "none": // 이 서버는 비밀값으로 앱을 확인하지 않는다: 확인하는 줄 아는 앱을 받지 않는다
		return App{}, errors.New("asks for a client authentication this server has not")
	}
	to := slices.DeleteFunc(doc.Redirects, func(to string) bool { return !goodReturn(to) })
	if len(to) == 0 {
		return App{}, errors.New("no return address that can be used")
	}
	return App{ID: id, Redirects: to, Metadata: true}, nil
}
