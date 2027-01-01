package cloud

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 브라우저 로그인(OAuth 2.1, PKCE, RFC 8414·9207)의 기기 쪽: 서버의 인증 안내를 읽고, 127.0.0.1에서 답을 기다리고, 코드를 기기
// 토큰으로 바꿔 간직한다.
//
// 지키는 것:
//   - 안내의 issuer와 길이 사람이 준 주소의 것이어야 한다. 다른 곳으로는 브라우저를 열지도 코드를 보내지도 않는다.
//   - 돌아온 답은 state와 iss가 이번 로그인의 것일 때만 답이다. 그 밖의 요청과 붙인 글은 기다림을 끝내지 않는다: 남의 화면이나
//     프로그램이 127.0.0.1을 불러 로그인을 끊거나 다른 코드를 끼워 넣지 못한다.
//   - 코드, 확인값, 토큰은 오류의 글, 화면, 기록에 넣지 않는다.
//   - 코드는 한 번만 보낸다. 서버는 같은 코드의 두 번째 바른 쓰기를 샌 것으로 보고 연결을 끊는다. 답을 못 받으면 처음부터 다시 로그인한다.

// Errors of a login.
var (
	// ErrNoLogin is a server that has no login: one of before 0.28, or without a public address.
	ErrNoLogin       = i18n.Err("cloud.err.no_login")
	ErrNotPublic     = i18n.Err("cloud.err.not_public")
	ErrNotSameServer = i18n.Err("cloud.err.not_same_server")
	ErrUnchecked     = i18n.Err("cloud.err.unchecked")
	// ErrLoginInfo is a document of the authorization server that is not of the address it was read from.
	ErrLoginInfo = i18n.Err("cloud.err.login_info")
	// ErrNotReturned is a pasted text that is not a return address, ErrOtherLogin the return address of another login.
	ErrNotReturned = i18n.Err("cloud.err.not_returned")
	ErrOtherLogin  = i18n.Err("cloud.err.other_login")
	// ErrLostAnswer is a code that was sent and got no answer that can be read: the server may have given the token.
	ErrLostAnswer = i18n.Err("cloud.err.lost_answer")
	// ErrLoginRefused is a code the server did not give a token for.
	ErrLoginRefused = i18n.Err("cloud.err.login_refused")
	// ErrLoginChanged is a connection of this device that changed while the person logged in: the code was not used.
	ErrLoginChanged = i18n.Err("cloud.err.login_changed")
	// ErrOtherConnection is a token for another connection or account than this device's: it must not be kept.
	ErrOtherConnection = i18n.Err("cloud.err.other_connection")
	// ErrNotKept is a token the server gave that could not be written here.
	ErrNotKept = i18n.Err("cloud.err.not_kept")
)

const (
	callbackPath   = "/callback"
	maxLoginAnswer = 64 << 10
)

// oauthName is the form of an error of the standards. Only such a name of a server's answer is shown.
var oauthName = regexp.MustCompile(`^[a-z_]{1,40}$`)

// ServerLogin is what a server says about its login.
type ServerLogin struct {
	Issuer    string `json:"issuer"`
	Authorize string `json:"authorization_endpoint"`
	Token     string `json:"token_endpoint"`

	http *http.Client
}

// originOf is the scheme and host of u in the one form they are compared in; "" for an address that is not of a server.
func originOf(u *url.URL) string {
	o := cloudapi.NewOrigin(u.Scheme, u.Host)
	switch {
	case u.User != nil || u.Opaque != "" || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return ""
	case o.Scheme == "https" || o.Scheme == "http":
		return o.String()
	}
	return ""
}

// SameServer says whether two addresses of a server are one: the case of the scheme and host, the port the scheme has
// anyway and a slash at the end do not matter.
func SameServer(a, b string) bool {
	one := func(address string) string {
		u, err := url.Parse(address)
		if err != nil || originOf(u) == "" {
			return ""
		}
		return originOf(u) + strings.TrimRight(u.EscapedPath(), "/")
	}
	return one(a) != "" && one(a) == one(b)
}

func (c Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

// answerOf sends req of a login and gives the status and the body.
func answerOf(h *http.Client, req *http.Request) (*http.Response, []byte, error) {
	res, err := h.Do(req)
	if err != nil {
		return nil, nil, i18n.Errorf("cloud.err.unreachable_why", ErrUnreachable, plain(err))
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxLoginAnswer))
	if err != nil {
		return nil, nil, i18n.Errorf("cloud.err.unreachable_why", ErrUnreachable, plain(err))
	}
	return res, b, nil
}

// Discover reads how to log in to the server at c.URL. ErrNoLogin when it has no login, ErrNotPublic when c.URL is not
// the public address it was started with, ErrLoginInfo when what it says points elsewhere.
func (c Client) Discover(ctx context.Context) (ServerLogin, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+cloudapi.PathServerInfo, nil)
	if err != nil {
		return ServerLogin{}, err
	}
	res, b, err := answerOf(c.httpClient(), req)
	if err != nil {
		return ServerLogin{}, err
	}
	switch {
	case res.StatusCode == http.StatusNotFound:
		return ServerLogin{}, ErrNoLogin
	case res.StatusCode == http.StatusMisdirectedRequest:
		return ServerLogin{}, ErrNotPublic
	case res.StatusCode == http.StatusTooManyRequests:
		return ServerLogin{}, ErrTooMany
	case res.StatusCode >= 500:
		return ServerLogin{}, i18n.Errorf("cloud.err.unreachable_why", ErrUnreachable, errors.New(res.Status))
	}
	s := ServerLogin{http: c.HTTP}
	if res.StatusCode != http.StatusOK || json.Unmarshal(b, &s) != nil {
		return ServerLogin{}, ErrNotServer
	}
	if !SameServer(s.Issuer, c.URL) {
		return ServerLogin{}, ErrLoginInfo
	}
	issuer, err := url.Parse(s.Issuer)
	if err != nil {
		return ServerLogin{}, ErrLoginInfo
	}
	for _, endpoint := range []string{s.Authorize, s.Token} {
		u, err := url.Parse(endpoint)
		if err != nil || originOf(u) != originOf(issuer) || u.Path == "" {
			return ServerLogin{}, ErrLoginInfo
		}
	}
	return s, nil
}

// Answer is what the server's pages led back with: a code, or the name of an error. One of the two is set.
type Answer struct{ Code, Error string }

// Name is Error when it has the form of an OAuth error name, else "": the value comes from an address a person may paste,
// so nothing else of it is shown.
func (a Answer) Name() string {
	if !oauthName.MatchString(a.Error) {
		return ""
	}
	return a.Error
}

// Login is one login by the browser, which waits for its answer at 127.0.0.1 until Close.
type Login struct {
	server     ServerLogin
	connection string
	previous   string
	name       string
	state      string
	verifier   string
	host       string // 127.0.0.1:<포트>

	web      *http.Server
	answered atomic.Bool
	answers  chan Answer
}

// secret is 32 random bytes as text.
func secret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// challengeOf is the S256 code_challenge of verifier (RFC 7636).
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Listen starts a login: of the connection this device has at the server, or of a new one when connection is "", which
// the person is offered name for. The new one is previous again, the device this was before (Dir.Before), when the server lets it.
func (s ServerLogin) Listen(connection, previous, name string) (*Login, error) {
	l := &Login{server: s, connection: connection, previous: previous, name: name, answers: make(chan Answer, 1)}
	var err error
	if l.state, err = secret(); err != nil {
		return nil, err
	}
	if l.verifier, err = secret(); err != nil {
		return nil, err
	}
	// 이름이 아니라 숫자로 듣는다: localhost는 다른 주소를 가리킬 수 있고, 모든 주소에서 들으면 남의 컴퓨터가 닿는다.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l.host = listener.Addr().String()
	l.web = &http.Server{Handler: http.HandlerFunc(l.callback), ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)} // 요청의 글을 기록하지 않는다
	l.web.SetKeepAlivesEnabled(false)
	go func() { _ = l.web.Serve(listener) }()
	return l, nil
}

func (l *Login) redirectURI() string { return "http://" + l.host + callbackPath }

// URL is the address the person opens to log in.
func (l *Login) URL() string {
	v := url.Values{"client_id": {cloudapi.LoginClient}, "redirect_uri": {l.redirectURI()}, "response_type": {"code"},
		"code_challenge": {challengeOf(l.verifier)}, "code_challenge_method": {"S256"}, "state": {l.state}, "device_name": {l.name}}
	if l.connection != "" {
		v.Set("connection", l.connection)
	} else if l.previous != "" {
		v.Set("previous", l.previous)
	}
	return l.server.Authorize + "?" + v.Encode()
}

// Close stops listening, after the page of an answer that is being given.
func (l *Login) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if l.web.Shutdown(ctx) != nil {
		_ = l.web.Close()
	}
}

// read is the answer the values of a return address hold, when they are of this login.
func (l *Login) read(v url.Values) (Answer, error) {
	// state와 iss가 맞기 전에는 code도 error도 믿지 않는다.
	if len(v["state"]) != 1 || subtle.ConstantTimeCompare([]byte(v["state"][0]), []byte(l.state)) != 1 ||
		len(v["iss"]) != 1 || v["iss"][0] != l.server.Issuer {
		return Answer{}, ErrOtherLogin
	}
	a := Answer{Code: v.Get("code"), Error: v.Get("error")}
	if len(v["code"])+len(v["error"]) != 1 || a.Code+a.Error == "" {
		return Answer{}, ErrNotReturned
	}
	return a, nil
}

// Pasted is the answer in a return address the person copied from the browser. The scheme may be missing, as some
// address bars leave it out.
func (l *Login) Pasted(text string) (Answer, error) {
	text = strings.Trim(strings.TrimSpace(text), `<>"'`)
	if !strings.Contains(text, "://") {
		text = "http://" + text
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != callbackPath {
		return Answer{}, ErrNotReturned
	}
	if u.Host != l.host {
		return Answer{}, ErrOtherLogin
	}
	v, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Answer{}, ErrNotReturned
	}
	return l.read(v)
}

// Wait gives the first answer that comes: the browser's, or one in lines, which may be nil or closed. A line that holds
// none is told to wrong and the wait goes on. It ends with ctx's error when ctx ends.
func (l *Login) Wait(ctx context.Context, lines <-chan string, wrong func(error)) (Answer, error) {
	for {
		select {
		case a := <-l.answers:
			return a, nil
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
			a, err := l.Pasted(line)
			if err != nil {
				wrong(err)
				continue
			}
			return a, nil
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		}
	}
}

// callback answers the browser that the server's page led back here.
func (l *Login) callback(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Host != l.host: // 남의 이름으로 127.0.0.1을 가리키는 곳에서 온 것이다
		w.WriteHeader(http.StatusMisdirectedRequest)
		return
	case r.URL.Path != callbackPath:
		w.WriteHeader(http.StatusNotFound)
		return
	case r.Method != http.MethodGet:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	v, err := url.ParseQuery(r.URL.RawQuery)
	var a Answer
	if err == nil {
		a, err = l.read(v)
	}
	lang := pageLang(r.Header.Get("Accept-Language"))
	switch {
	case err != nil:
		showPage(w, lang, http.StatusBadRequest, i18n.TIn(lang, "cloud.login.page.failed"))
	case !l.answered.CompareAndSwap(false, true):
		w.WriteHeader(http.StatusGone)
	default:
		l.answers <- a
		text := i18n.TIn(lang, "cloud.login.page.done")
		if a.Error != "" {
			text = i18n.TIn(lang, "cloud.login.page.failed")
		}
		showPage(w, lang, http.StatusOK, text)
	}
}

// pageLang is the language of the page: the first of the browser's that there is, else the program's.
func pageLang(accept string) i18n.Lang {
	for _, part := range strings.Split(accept, ",") {
		name, _, _ := strings.Cut(part, ";")
		if lang, ok := i18n.Parse(name); ok {
			return lang
		}
	}
	return i18n.Current()
}

func showPage(w http.ResponseWriter, lang i18n.Lang, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html>\n<html lang=\"%s\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">"+
		"<title>orbit-mem</title></head><body><h1>orbit-mem</h1><p>%s</p></body></html>\n", lang, html.EscapeString(text))
}

// Redeem trades the code of an answer for this device's token. It sends the code once. ErrLostAnswer says the server may
// have done the trade although no token came back; with any other error it did not.
func (l *Login) Redeem(ctx context.Context, code string) (cloudapi.LoginOut, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {cloudapi.LoginClient},
		"redirect_uri": {l.redirectURI()}, "code_verifier": {l.verifier}}
	var reached atomic.Bool // 이어진 다음에 끊기면 서버가 코드를 받았을 수 있다
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { reached.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.server.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return cloudapi.LoginOut{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, b, err := answerOf(Client{HTTP: l.server.http}.httpClient(), req)
	if err != nil {
		if reached.Load() {
			err = i18n.Errorf("cloud.err.unreachable_why", ErrLostAnswer, err)
		}
		return cloudapi.LoginOut{}, err
	}
	switch {
	case res.StatusCode == http.StatusMisdirectedRequest: // 코드를 보기 전에 돌려보낸 것이다
		return cloudapi.LoginOut{}, ErrNotPublic
	case res.StatusCode == http.StatusTooManyRequests:
		return cloudapi.LoginOut{}, ErrTooMany
	case res.StatusCode >= 500: // 서버가 마친 뒤에 앞단이 낸 답일 수 있다
		return cloudapi.LoginOut{}, i18n.Errorf("cloud.err.unreachable_why", ErrLostAnswer, errors.New(res.Status))
	case res.StatusCode != http.StatusOK:
		var refused struct {
			Error string `json:"error"`
		}
		why := res.Status
		if json.Unmarshal(b, &refused) == nil && oauthName.MatchString(refused.Error) {
			why = refused.Error
		}
		return cloudapi.LoginOut{}, i18n.Errorf("cloud.err.unreachable_why", ErrLoginRefused, errors.New(why))
	}
	var out cloudapi.LoginOut
	if json.Unmarshal(b, &out) != nil || out.Token == "" || out.Device == "" || out.Account == "" ||
		out.Access != cloudapi.AccessRead && out.Access != cloudapi.AccessWrite {
		return cloudapi.LoginOut{}, i18n.Errorf("cloud.err.unreachable_why", ErrLostAnswer, ErrNotServer)
	}
	return out, nil
}

// LoginLockWait is how long LogIn waits for the folder (tests shorten it).
var LoginLockWait = 10 * time.Second

// LogIn keeps the login that redeem gives, asked for the connection asked ("" for a device that is not connected).
//
// The folder is locked before redeem uses the code, so that a login that cannot be kept leaves the connection there was:
// ErrBusy and ErrLoginChanged come without a call of redeem. For the same connection only account.json changes, and of it
// only the token, the account and the name the server has; what was chosen, the replica and the rest stay. A device that was not connected starts
// with an empty replica. With ErrOtherConnection and ErrNotKept the token redeem gave is returned and nothing here holds
// it.
func (d Dir) LogIn(asked string, redeem func() (Account, error)) (Account, error) {
	return d.logIn(asked, nil, redeem)
}

// Move is LogIn at another address: redeem logs in there, and the address is kept with the token. It is for one server
// that is reached at a new address, so the token must be of the same connection and account as before and the server
// must be the one the replica was taken from, or nothing here changes. ErrNotSameServer says it is not known to be,
// ErrUnchecked that the server could not be asked. The token redeem gave is then left as it is: ending it would end the
// connection of a server that is the same one after all. The old token is not used. ctx bounds the asking.
func (d Dir) Move(ctx context.Context, asked string, redeem func() (Account, error)) (Account, error) {
	return d.logIn(asked, func(got Account) error { return d.sameServer(ctx, got) }, redeem)
}

// sameServer says whether a's server is the one the replica was taken from: the epoch of a space is random and no
// request made here tells it. A connect code gives no account to compare, and another server can repeat a connection's
// id, which the login address told it. What the server sends is not kept.
func (d Dir) sameServer(ctx context.Context, a Account) error {
	mine := d.position().Epoch
	if mine == "" { // 견줄 사본이 없다
		return ErrNotSameServer
	}
	ctx, cancel := context.WithTimeout(ctx, pushWait)
	defer cancel()
	page, err := a.Client().Changes(ctx, memory.Position{})
	if err != nil {
		return i18n.Errorf("cloud.err.unreachable_why", ErrUnchecked, err)
	}
	if page.Epoch != mine {
		return ErrNotSameServer
	}
	return nil
}

// logIn is LogIn, or with check Move.
func (d Dir) logIn(asked string, check func(Account) error, redeem func() (Account, error)) (Account, error) {
	unlock, err := d.lock(LoginLockWait)
	if err != nil {
		return Account{}, err
	}
	defer unlock()
	was, connected, err := d.Account()
	if err != nil {
		return Account{}, err
	}
	if was.Device != asked {
		return Account{}, ErrLoginChanged
	}
	got, err := redeem()
	if err != nil {
		return Account{}, err
	}
	keep := got
	if connected {
		if got.Device != was.Device || check == nil && !SameServer(got.URL, was.URL) || was.User != "" && got.User != was.User {
			return got, ErrOtherConnection
		}
		keep = was // 폴더에 묶인 기억이 연결 id를 따라간다
		keep.Token, keep.User, keep.Name = got.Token, got.User, got.Name
		if check != nil {
			if err := check(got); err != nil {
				return got, err
			}
			keep.URL = got.URL
		}
	} else {
		err = d.clear(false)
	}
	if err == nil {
		err = d.writeJSON(d.account(), keep)
		_ = os.Remove(d.beforePath())
	}
	if err != nil {
		return got, i18n.Errorf("cloud.err.unreachable_why", ErrNotKept, err)
	}
	return keep, nil
}
