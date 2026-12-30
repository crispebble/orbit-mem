package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const (
	claudeID     = "https://claude.ai/oauth/mcp-oauth-client-metadata"
	claudeCodeID = "https://claude.ai/oauth/claude-code-client-metadata"
	claudeReturn = "https://claude.ai/api/mcp/auth_callback"
	otherApp     = "https://app.example.com/client.json"
)

// appSource answers for the addresses of the apps without a network.
type appSource struct {
	mu    sync.Mutex
	apps  map[string][]string
	fail  bool
	reads atomic.Int32
	hold  chan struct{} // 있으면 닫힐 때까지 답하지 않는다
}

func (s *appSource) Fetch(ctx context.Context, id string) (App, error) {
	s.reads.Add(1)
	if s.hold != nil {
		<-s.hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	to, ok := s.apps[id]
	if s.fail || !ok {
		return App{}, errors.New("no answer")
	}
	return App{ID: id, Redirects: to, Metadata: true}, ctx.Err()
}

func (s *appSource) set(fail bool, id string, to ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.apps == nil {
		s.apps = map[string][]string{}
	}
	s.fail = fail
	if id != "" {
		s.apps[id] = to
	}
}

func testApps(t *testing.T, src AppSource, more ...App) (*appList, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	l := newAppList(func() time.Time { return c.t }, log.New(io.Discard, "", 0))
	l.source = src
	for _, a := range more {
		l.add(a)
	}
	return l, c
}

func TestApps_돌아갈_주소는_글자까지_같고_자기_컴퓨터만_포트가_달라도_된다(t *testing.T) {
	for _, x := range []struct {
		registered, to string
		want           bool
	}{
		{claudeReturn, claudeReturn, true},
		{claudeReturn, claudeReturn + "/", false},
		{claudeReturn, claudeReturn + "?a=1", false},
		{claudeReturn, claudeReturn + "#a", false},
		{claudeReturn, "https://claude.ai:443/api/mcp/auth_callback", false},
		{claudeReturn, "https://CLAUDE.ai/api/mcp/auth_callback", false},
		{claudeReturn, "https://claude.ai/api/mcp/../mcp/auth_callback", false},
		{claudeReturn, "https://claude.ai/api/mcp/auth%5Fcallback", false},
		{claudeReturn, "https://claude.ai.evil.example/api/mcp/auth_callback", false},
		{claudeReturn, "http://claude.ai/api/mcp/auth_callback", false},
		{"http://127.0.0.1/callback", "http://127.0.0.1:53123/callback", true},
		{"http://127.0.0.1/callback", "http://127.0.0.1/callback", true},
		{"http://127.0.0.1:1000/callback", "http://127.0.0.1:2000/callback", true},
		{"http://[::1]/callback", "http://[::1]:53123/callback", true},
		{"http://localhost/callback", "http://localhost:53123/callback", true},
		{"http://localhost/callback?a=1", "http://localhost:5/callback?a=1", true},
		// 세 이름은 저마다 자기하고만 같다
		{"http://127.0.0.1/callback", "http://localhost:53123/callback", false},
		{"http://localhost/callback", "http://127.0.0.1:53123/callback", false},
		{"http://127.0.0.1/callback", "http://[::1]:53123/callback", false},
		{"http://127.0.0.1/callback", "http://127.0.0.2:53123/callback", false},
		{"http://127.0.0.1/callback", "https://127.0.0.1:53123/callback", false},
		{"http://localhost/callback", "http://localhost.evil.example:53123/callback", false},
		{"http://localhost/callback", "http://LOCALHOST:53123/callback", false},
		// 포트 자리에 다른 것을 넣는다
		{"http://localhost/callback", "http://localhost:1@evil.example/callback", false},
		{"http://localhost/callback", "http://user@localhost:1/callback", false},
		{"http://localhost/callback", "http://localhost:/callback", false},
		{"http://localhost/callback", "http://localhost:0/callback", false},
		{"http://localhost/callback", "http://localhost:65536/callback", false},
		{"http://localhost/callback", "http://localhost:01/callback", false},
		{"http://localhost/callback", "http://localhost:+1/callback", false},
		{"http://localhost/callback", "http://localhost:1/callback/", false},
		{"http://localhost/callback", "http://localhost:1/callback?a", false},
		{"http://localhost/callback", "http://localhost:1/callback#a", false},
		{"http://localhost/callback", "http://localhost:1/callback\n", false},
		{"http://localhost/callback", "http://localhost:1", false},
		{"http://localhost/callback", "", false},
	} {
		if got := (App{Redirects: []string{x.registered}}).returns(x.to); got != x.want {
			t.Errorf("%q로 등록한 앱의 %q: %v", x.registered, x.to, got)
		}
	}
	if (App{}).returns("") {
		t.Error("등록한 주소가 없는 앱이 돌아간다")
	}
}

func TestGoodReturn_https와_자기_컴퓨터의_http_주소만_된다(t *testing.T) {
	for _, to := range []string{claudeReturn, "https://app.example.com", "https://app.example.com:8443/cb?x=1", "https://my_app.example.com/cb", "https://xn--299a1v.example.com/cb",
		"https://[2001:db8::1]:8443/cb", "https://localhost/cb", `https://app.example.com/it's/(a);b,c?x=%20&y=[1]`,
		"http://127.0.0.1/cb", "http://localhost:5000/cb", "http://[::1]:5000/cb"} {
		if !goodReturn(to) {
			t.Errorf("%q를 받지 않았다", to)
		}
	}
	for _, to := range []string{"", "/cb", "app.example.com/cb", "http://app.example.com/cb", "http://127.0.0.2/cb", "https:///cb", "https:cb", "https://:443/cb",
		"https://user@app.example.com/cb", "https://app.example.com/cb#a", "https://app.example.com/cb#",
		"javascript:alert(1)", "data:text/html,a", "cursor://app/cb", "com.example.app:/cb",
		// 주소에 없는 글자(RFC 3986): 브라우저와 머리글이 저마다 다르게 읽는다
		"https://기억.example.com/cb", "https://%EA%B8%B0.example.com/cb", "https://app.example.com/기억", "https://app.example.com/a b", " https://app.example.com/cb", "https://app.example.com/cb ",
		`https://app.example.com/"a"`, `https://app.example.com\@evil.example.com/cb`, `https://app.example.com/a\b`, "https://app.example.com/<a>", "https://app.example.com/a\nb",
		"https://a;b.example.com/cb", "https://a,b/cb", "http://localhost:5000/기억"} {
		if goodReturn(to) {
			t.Errorf("%q를 받았다", to)
		}
	}
}

func TestApps_처음부터_믿는_앱은_셋이다(t *testing.T) {
	l, _ := testApps(t, &appSource{})
	want := map[string][]string{
		cloudapi.LoginClient: {"http://127.0.0.1/callback"},
		claudeID:             {claudeReturn},
		claudeCodeID:         {"http://localhost/callback", "http://127.0.0.1/callback"},
	}
	if len(l.apps) != len(want) {
		t.Errorf("앱 %d개", len(l.apps))
	}
	for id, to := range want {
		// 앱 정보를 읽지 못해도 처음부터 믿는 앱은 정해 둔 주소로 된다
		a, err := l.find(t.Context(), id)
		if err != nil || !slices.Equal(a.Redirects, to) || a.Name == "" {
			t.Errorf("%s: %+v %v", id, a, err)
		}
		for _, to := range a.Redirects {
			if !goodReturn(to) {
				t.Errorf("%s: 돌아갈 수 없는 주소 %q", id, to)
			}
		}
	}
}

func TestApps_목록에_없는_주소는_읽지도_않는다(t *testing.T) {
	src := &appSource{}
	src.set(false, "https://evil.example.com/client.json", "https://evil.example.com/cb")
	l, _ := testApps(t, src)
	for _, id := range []string{"", "https://evil.example.com/client.json", claudeID + "/", claudeID + "?a=1", strings.ToUpper(claudeID), "orbit-mem-cli ", "http" + strings.TrimPrefix(claudeID, "https")} {
		if _, err := l.find(t.Context(), id); !errors.Is(err, errNoApp) {
			t.Errorf("%q: %v", id, err)
		}
	}
	if n := src.reads.Load(); n != 0 {
		t.Errorf("밖으로 %d번 나갔다", n)
	}
}

func TestApps_읽은_정보는_24시간_실패는_1분_기억한다(t *testing.T) {
	src := &appSource{}
	src.set(false, otherApp, "https://app.example.com/one")
	l, c := testApps(t, src, App{ID: otherApp, Name: "app.example.com", Metadata: true})
	want := func(reads int32, to string) {
		t.Helper()
		for range 3 {
			a, err := l.find(t.Context(), otherApp)
			if to == "" {
				if !errors.Is(err, errAppUnread) {
					t.Errorf("%+v %v", a, err)
				}
			} else if err != nil || !slices.Equal(a.Redirects, []string{to}) || a.Name != "app.example.com" {
				t.Errorf("%+v %v, 바라는 것 %s", a, err, to)
			}
		}
		if n := src.reads.Load(); n != reads {
			t.Errorf("밖으로 %d번 나갔다, 바라는 것 %d", n, reads)
		}
	}
	src.set(true, "")
	want(1, "") // 실패를 기억한다: 남이 되풀이해 물어도 나가지 않는다
	c.t = c.t.Add(time.Minute - time.Second)
	want(1, "")
	src.set(false, "")
	c.t = c.t.Add(time.Second)
	want(2, "https://app.example.com/one")
	src.set(false, otherApp, "https://app.example.com/two")
	c.t = c.t.Add(24*time.Hour - time.Second)
	want(2, "https://app.example.com/one")
	c.t = c.t.Add(time.Second)
	want(3, "https://app.example.com/two")
	// 다시 읽지 못하면 앞의 것이 7일까지 남는다. 그동안에도 1분에 한 번만 나간다
	src.set(true, "")
	c.t = c.t.Add(24 * time.Hour)
	want(4, "https://app.example.com/two")
	c.t = c.t.Add(6*24*time.Hour - time.Second)
	want(5, "https://app.example.com/two")
	c.t = c.t.Add(time.Minute)
	want(6, "")
}

func TestApps_함께_물어도_한_번만_읽고_먼저_떠난_사람이_남의_답을_막지_않는다(t *testing.T) {
	src := &appSource{hold: make(chan struct{})}
	src.set(false, otherApp, "https://app.example.com/cb")
	l, _ := testApps(t, src, App{ID: otherApp, Name: "app.example.com", Metadata: true})
	gone, leave := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, err := l.find(gone, otherApp); first <- err }()
	for src.reads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	errs := make(chan error, 20)
	for range cap(errs) {
		go func() { _, err := l.find(t.Context(), otherApp); errs <- err }()
	}
	leave()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("떠난 사람: %v", err)
	}
	if _, err := l.find(t.Context(), cloudapi.LoginClient); err != nil { // 읽는 동안 다른 앱은 기다리지 않는다
		t.Error(err)
	}
	close(src.hold)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if n := src.reads.Load(); n != 1 {
		t.Errorf("밖으로 %d번 나갔다", n)
	}
}

func TestParseApp_앱_정보는_https_주소만_받는다(t *testing.T) {
	a, err := ParseApp(otherApp)
	if err != nil || a.ID != otherApp || a.Name != "app.example.com" || !a.Metadata || len(a.Redirects) != 0 {
		t.Errorf("%+v %v", a, err)
	}
	for _, bad := range []string{"", "app", "http://app.example.com/client.json", "https://app.example.com", "https://app.example.com/", "https:///client.json",
		"https://user@app.example.com/client.json", "https://app.example.com/a/../client.json", "https://app.example.com/./client.json", "https://app.example.com/%2e%2e/client.json",
		"https://app.example.com/client.json#a", "https://app.example.com/client.json?a=1", "https://app example.com/client.json", "ftp://app.example.com/client.json"} {
		if _, err := ParseApp(bad); err == nil {
			t.Errorf("%q를 받았다", bad)
		}
	}
}

func TestParseAppID_이름과_돌아갈_주소를_받는다(t *testing.T) {
	a, err := ParseAppID("my-app=https://app.example.com/cb?x=1")
	if err != nil || a.ID != "my-app" || a.Name != "my-app" || a.Metadata || !slices.Equal(a.Redirects, []string{"https://app.example.com/cb?x=1"}) {
		t.Errorf("%+v %v", a, err)
	}
	for _, bad := range []string{"", "my-app", "my-app=", "=https://app.example.com/cb", "my app=https://app.example.com/cb", "앱=https://app.example.com/cb",
		cloudapi.LoginClient + "=https://app.example.com/cb", // 컴퓨터의 토큰이 다른 곳으로 간다
		"https://claude.ai/x=https://app.example.com/cb",
		"my-app=http://app.example.com/cb", "my-app=http://127.0.0.2/cb", "my-app=https://app.example.com/cb#a", "my-app=https://user@app.example.com/cb",
		"my-app=https://app.example.com/기억", "my-app=javascript:alert(1)", "my-app=com.example.app:/cb", "my-app=/cb"} {
		if _, err := ParseAppID(bad); err == nil {
			t.Errorf("%q를 받았다", bad)
		}
	}
	// 같은 이름을 두 번 주면 주소가 둘이다. 처음부터 믿는 앱은 바뀌지 않는다
	b, err := ParseAppID("my-app=http://localhost/cb")
	if err != nil {
		t.Fatal(err)
	}
	l, _ := testApps(t, &appSource{}, a, b, App{ID: claudeID, Name: "가짜", Redirects: []string{"https://evil.example.com/cb"}})
	if got, err := l.find(t.Context(), "my-app"); err != nil || len(got.Redirects) != 2 || !got.returns("http://localhost:9/cb") {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := l.find(t.Context(), claudeID); err != nil || got.Name == "가짜" || got.returns("https://evil.example.com/cb") {
		t.Errorf("%+v %v", got, err)
	}
}

// 밖으로 나가는 읽기: 이 컴퓨터의 TLS 서버를 읽는다.
func TestWebApps_앱_정보를_읽는_규칙(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	var server *httptest.Server
	var followed atomic.Bool
	answers := map[string]func(w http.ResponseWriter, self string){
		"/good": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"client_name":"앱","redirect_uris":["https://app.example.com/cb","http://localhost/cb"],"token_endpoint_auth_method":"none","grant_types":["authorization_code"]}`, self)
		},
		"/no-method": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"]}`, self)
		},
		"/some-bad": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["javascript:alert(1)","http://app.example.com/cb","https://app.example.com/cb"]}`, self)
		},
		"/only-bad": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["http://app.example.com/cb"]}`, self)
		},
		"/none": func(w http.ResponseWriter, self string) { fmt.Fprintf(w, `{"client_id":%q}`, self) },
		"/other-id": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"]}`, self+"x")
		},
		"/no-id": func(w http.ResponseWriter, _ string) {
			fmt.Fprint(w, `{"redirect_uris":["https://app.example.com/cb"]}`)
		},
		"/secret": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"],"token_endpoint_auth_method":"client_secret_post"}`, self)
		},
		"/redirect": func(w http.ResponseWriter, _ string) {
			w.Header().Set("Location", server.URL+"/target")
			w.WriteHeader(302)
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"]}`, server.URL+"/redirect")
		},
		"/target": func(http.ResponseWriter, string) { followed.Store(true) },
		"/error": func(w http.ResponseWriter, self string) {
			w.WriteHeader(500)
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"]}`, self)
		},
		"/big": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"],"client_name":%q}`, self, strings.Repeat("a", 64<<10))
		},
		"/padded": func(w http.ResponseWriter, self string) { // 앞부분만 잘라 읽으면 맞는 JSON이다
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"]}%s`, self, strings.Repeat(" ", 64<<10))
		},
		"/html": func(w http.ResponseWriter, _ string) { fmt.Fprint(w, "<html>") },
		"/two": func(w http.ResponseWriter, self string) {
			fmt.Fprintf(w, `{"client_id":%q,"redirect_uris":["https://app.example.com/cb"]} {}`, self)
		},
	}
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		answers[r.URL.Path](w, server.URL+r.URL.Path)
	}))
	defer server.Close()
	src := newWebApps()
	if src.client.Timeout != 5*time.Second {
		t.Errorf("기다리는 시간 %v", src.client.Timeout)
	}
	if _, err := src.Fetch(t.Context(), server.URL+"/good"); err == nil {
		t.Error("모르는 인증서를 믿었다")
	}
	src.client.Transport = server.Client().Transport
	good := map[string][]string{"/good": {"https://app.example.com/cb", "http://localhost/cb"}, "/no-method": {"https://app.example.com/cb"}, "/some-bad": {"https://app.example.com/cb"}}
	for path := range answers {
		if path == "/target" {
			continue
		}
		a, err := src.Fetch(t.Context(), server.URL+path)
		if to, ok := good[path]; ok != (err == nil) || !slices.Equal(a.Redirects, to) {
			t.Errorf("%s: %+v %v", path, a, err)
		}
	}
	if followed.Load() {
		t.Error("넘기는 곳을 따라갔다")
	}
	src.client.Timeout = 50 * time.Millisecond
	if _, err := src.Fetch(t.Context(), server.URL+"/slow"); err == nil {
		t.Error("답하지 않는 곳을 계속 기다렸다")
	}
}
