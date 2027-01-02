package server

import (
	"bytes"
	"errors"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const (
	publicHost = "mem.example.com"
	publicURL  = "https://" + publicHost
)

// pages is a server with a public address, asked without a network.
type pages struct {
	t        *testing.T
	accounts *Accounts
	clock    *clock
	server   *Server
	log      *bytes.Buffer
}

func newPages(t *testing.T, address string, opts ...Option) *pages {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	a, c, dir := newAccounts(t)
	public, err := ParsePublicURL(address)
	if err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	s := New(dir, a, log.New(&safeWriter{b: buf}, "", 0), append([]Option{WithPublicURL(public)}, opts...)...)
	t.Cleanup(s.Wait)
	return &pages{t, a, c, s, buf}
}

// ask is one request of a browser that shows the pages. change sets what differs of it.
type ask struct {
	method, path string
	form         url.Values
	cookie       *http.Cookie
	lang         string
	change       func(r *http.Request)
}

func (p *pages) do(a ask) *httptest.ResponseRecorder {
	p.t.Helper()
	body := ""
	if a.form != nil {
		body = a.form.Encode()
	}
	r := httptest.NewRequest(a.method, a.path, strings.NewReader(body))
	r.Host = p.server.public.host
	r.RemoteAddr = somewhere() + ":50000"
	if a.form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if a.method == "POST" {
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if a.lang == "" {
		a.lang = "ko-KR,ko;q=0.9"
	}
	r.Header.Set("Accept-Language", a.lang)
	if a.cookie != nil {
		r.AddCookie(a.cookie)
	}
	if a.change != nil {
		a.change(r)
	}
	w := httptest.NewRecorder()
	p.server.ServeHTTP(w, r)
	return w
}

func (p *pages) get(path string, c *http.Cookie) *httptest.ResponseRecorder {
	p.t.Helper()
	return p.do(ask{method: "GET", path: path, cookie: c})
}

func (p *pages) post(path string, c *http.Cookie, form url.Values) *httptest.ResponseRecorder {
	p.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	return p.do(ask{method: "POST", path: path, cookie: c, form: form})
}

func sessionCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Value != "" {
			return c
		}
	}
	return nil
}

func (p *pages) login(name, password string) *http.Cookie {
	p.t.Helper()
	w := p.post("/login", nil, url.Values{"user": {name}, "password": {password}})
	c := sessionCookie(w)
	if at := w.Header().Get("Location"); w.Code != 303 || at != "/connections" && at != "/changes" || c == nil { // 어느 쪽인지는 TestFirstPage가 본다
		p.t.Fatalf("로그인: %d %q", w.Code, w.Header().Get("Location"))
	}
	return c
}

// signedIn is an account with a password, and the cookie of its login.
func (p *pages) signedIn(name string) (User, *http.Cookie) {
	p.t.Helper()
	u := userWith(p.t, p.accounts, name, goodPassword)
	return u, p.login(name, goodPassword)
}

func (p *pages) rows() map[string]string {
	p.t.Helper()
	return rowsOf(p.t, p.accounts.db, nil)
}

// wantPage checks the status of an answer, that it is a page with every header, and that it has every text.
func wantPage(t *testing.T, w *httptest.ResponseRecorder, status int, texts ...string) {
	t.Helper()
	if w.Code != status {
		t.Errorf("상태 %d, 바라는 것 %d", w.Code, status)
	}
	if got := w.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("꼴 %q", got)
	}
	wantHeaders(t, w)
	for _, text := range texts {
		if !strings.Contains(w.Body.String(), text) {
			t.Errorf("글 %q가 없다:\n%s", text, w.Body)
		}
	}
}

const strictCSP = "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func wantHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	for name, want := range map[string]string{"Content-Security-Policy": strictCSP, "X-Frame-Options": "DENY",
		"Referrer-Policy": "strict-origin", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if got := w.Header().Get(name); got != want {
			t.Errorf("%s: %q, 바라는 것 %q", name, got, want)
		}
	}
}

// publishedRoutes are the routes of the public address: the pages, and the ones programs call.
func publishedRoutes(s *Server) (out []route) {
	for _, rt := range s.routes() {
		if rt.need.published() {
			out = append(out, rt)
		}
	}
	return out
}

func isPage(n need) bool { return n.page() }

// pageRoutes are the published routes a browser shows. The others are asked in oauth_test.go what these are asked here.
func pageRoutes(s *Server) (out []route) {
	for _, rt := range publishedRoutes(s) {
		if isPage(rt.need) {
			out = append(out, rt)
		}
	}
	return out
}

func pathOf(pattern, device string) (method, p string) {
	method, p, _ = strings.Cut(pattern, " ")
	return method, strings.ReplaceAll(strings.ReplaceAll(p, "{$}", ""), "{id}", device)
}

func TestWeb_공개_주소가_없으면_화면은_없고_나머지는_그대로다(t *testing.T) {
	w := newWeb(t)
	token, _, d := w.deviceOf("하영")
	n := 0
	for _, rt := range publishedRoutes(w.server) {
		method, p := pathOf(rt.pattern, d.ID)
		n++
		if st, _ := w.do(method, p, "", nil, nil); st != 404 {
			t.Errorf("%s: %d", rt.pattern, st)
		}
	}
	if n < 19 {
		t.Errorf("공개 주소의 길이 %d개뿐이다", n)
	}
	if st, _ := w.do("GET", cloudapi.PathHealth, "", nil, nil); st != 200 {
		t.Errorf("healthz %d", st)
	}
	if st, _ := w.do("GET", cloudapi.PathChanges, token, nil, nil); st != 200 {
		t.Errorf("v1 %d", st)
	}
}

func TestWeb_화면은_공개_주소의_Host만_받고_v1과_healthz는_가리지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u := userWith(t, p.accounts, "하영", goodPassword)
	token, d := connect(t, p.accounts, u.ID, "노트북")
	local := func(r *http.Request) { r.Host = "127.0.0.1:8377" }
	if w := p.do(ask{method: "GET", path: cloudapi.PathHealth, change: local}); w.Code != 200 {
		t.Errorf("healthz %d", w.Code)
	}
	w := p.do(ask{method: "GET", path: cloudapi.PathChanges, change: func(r *http.Request) { local(r); r.Header.Set("Authorization", "Bearer "+token) }})
	if w.Code != 200 {
		t.Errorf("v1 %d", w.Code)
	}
	for _, rt := range publishedRoutes(p.server) {
		method, at := pathOf(rt.pattern, d.ID)
		for _, host := range []string{"127.0.0.1:8377", "evil.example.com", ""} {
			a := ask{method: method, path: at, change: func(r *http.Request) { r.Host = host }}
			if method == "POST" {
				a.form = url.Values{"user": {"하영"}, "password": {goodPassword}}
			}
			w := p.do(a)
			if w.Code != 421 {
				t.Errorf("%s Host %q: %d", rt.pattern, host, w.Code)
			}
			if isPage(rt.need) {
				wantHeaders(t, w)
			} else if w.Header().Get("Content-Type") != "application/json; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s: 머리글 %v", rt.pattern, w.Header())
			}
			if len(w.Result().Cookies()) != 0 {
				t.Errorf("%s: 쿠키를 줬다", rt.pattern)
			}
		}
	}
	if w := p.do(ask{method: "GET", path: "/login", change: func(r *http.Request) { r.Host = publicHost + ":443" }}); w.Code != 200 {
		t.Errorf("기본 포트 %d", w.Code)
	}
}

func TestWeb_모든_화면에_머리글이_있다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	lower(t, p.accounts, u, d) // 올리는 화면은 읽기 연결에만 있다
	wantPage(t, p.get("/login", nil), 200, `<html lang="ko">`)
	for _, at := range []string{"/password", "/connections", "/connections/" + d.ID + "/access", "/connections/" + d.ID + "/revoke"} {
		wantPage(t, p.get(at, c), 200, `<html lang="ko">`, `<meta name="viewport" content="width=device-width, initial-scale=1">`)
	}
	css := p.get("/style.css", nil)
	// 꾸밈 파일은 브라우저가 갖고 있다가 다시 묻는다(no-cache). 나머지 머리글은 화면과 같다
	for name, want := range map[string]string{"Content-Security-Policy": strictCSP, "X-Frame-Options": "DENY",
		"Referrer-Policy": "strict-origin", "Cache-Control": "no-cache", "X-Content-Type-Options": "nosniff"} {
		if got := css.Header().Get(name); got != want {
			t.Errorf("style.css %s: %q, 바라는 것 %q", name, got, want)
		}
	}
	if css.Code != 200 || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") || !strings.Contains(css.Body.String(), "prefers-color-scheme: dark") {
		t.Errorf("style.css %d %q", css.Code, css.Header().Get("Content-Type"))
	}
	for at, want := range map[string]string{"/": "/connections", "/connections": "/login"} {
		w := p.get(at, nil)
		wantHeaders(t, w)
		if w.Code != 303 || w.Header().Get("Location") != want {
			t.Errorf("%s: %d %q", at, w.Code, w.Header().Get("Location"))
		}
	}
	wantPage(t, p.get("/connections/d-없음/access", c), 404)
}

func TestWeb_다른_사이트에서_온_바꾸기는_거절하고_아무것도_바꾸지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	_, rd := connect(t, p.accounts, u.ID, "회사")
	lower(t, p.accounts, u, rd)
	form := url.Values{"user": {"하영"}, "password": {goodPassword}, "confirm": {goodPassword}, "access": {"write"}, "code": {passwordCode(t, p.accounts, u.ID)}}
	before := p.rows()
	n := 0
	for _, rt := range pageRoutes(p.server) {
		method, at := pathOf(rt.pattern, rd.ID)
		if method != "POST" {
			continue
		}
		for name, change := range map[string]func(r *http.Request){
			"다른 사이트":            func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			"같은 사이트의 다른 origin": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
			"Origin만": func(r *http.Request) {
				r.Header.Del("Sec-Fetch-Site")
				r.Header.Set("Origin", "https://evil.example.com")
			},
		} {
			n++
			w := p.do(ask{method: "POST", path: at, cookie: c, form: form, change: change})
			if w.Code != 403 {
				t.Errorf("%s %s: %d", rt.pattern, name, w.Code)
			}
			wantHeaders(t, w)
		}
	}
	if n < 15 {
		t.Errorf("확인한 것이 %d개뿐이다", n)
	}
	sameRows(t, "다른 사이트", before, p.rows())
	if connection(t, p.accounts, u, d) != "write" || connection(t, p.accounts, u, rd) != "read" {
		t.Error("연결이 바뀌었다")
	}
}

func TestWeb_GET은_아무것도_바꾸지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	before := p.rows()
	for _, rt := range publishedRoutes(p.server) {
		if method, at := pathOf(rt.pattern, d.ID); method == "GET" {
			p.get(at+"?access=read&user=x&password=y&done=ended&id="+d.ID, c)
		}
	}
	sameRows(t, "GET", before, p.rows())
}

func TestWeb_로그인은_새_쿠키를_주고_앞의_것을_끝낸다(t *testing.T) {
	for address, want := range map[string]struct {
		name   string
		secure bool
	}{publicURL: {"__Host-orbit", true}, "http://127.0.0.1:8377": {"orbit", false}} {
		p := newPages(t, address)
		userWith(t, p.accounts, "하영", goodPassword)
		first := p.login("하영", goodPassword)
		if first.Name != want.name || first.Secure != want.secure || !first.HttpOnly || first.SameSite != http.SameSiteLaxMode ||
			first.Path != "/" || first.Domain != "" || first.MaxAge != int((12*time.Hour).Seconds()) {
			t.Errorf("%s: 쿠키 %+v", address, first)
		}
		w := p.post("/login", first, url.Values{"user": {"하영"}, "password": {goodPassword}})
		second := sessionCookie(w)
		if second == nil || second.Value == first.Value {
			t.Fatalf("새 값이 아니다: %v", second)
		}
		if _, err := p.accounts.Session(first.Value); !errors.Is(err, ErrNoSession) {
			t.Errorf("앞의 로그인이 남았다: %v", err)
		}
		if got := p.get("/connections", second); got.Code != 200 {
			t.Errorf("목록 %d", got.Code)
		}
		if got := p.get("/login", second); got.Code != 303 || got.Header().Get("Location") != "/connections" {
			t.Errorf("로그인한 채 로그인 화면: %d", got.Code)
		}
	}
}

func TestWeb_거절한_로그인은_까닭을_가리지_않고_같다(t *testing.T) {
	p := newPages(t, publicURL)
	userWith(t, p.accounts, "하영", goodPassword)
	stopped := userWith(t, p.accounts, "멈춤", goodPassword)
	if err := p.accounts.SetDisabled(stopped.ID, true); err != nil {
		t.Fatal(err)
	}
	userWith(t, p.accounts, "막힘", goodPassword)
	fail(t, p.accounts, "막힘", 5)
	addUser(t, p.accounts, "비밀번호없음")
	var first string
	for _, c := range []struct{ name, password string }{
		{"하영", wrongPassword}, {"없는사람", goodPassword}, {"멈춤", goodPassword}, {"막힘", goodPassword}, {"비밀번호없음", goodPassword}, {"하영", "짧다"},
	} {
		w := p.post("/login", nil, url.Values{"user": {c.name}, "password": {c.password}})
		wantPage(t, w, 403, "로그인하지 못했습니다", `aria-invalid="true"`, `role="alert"`, `value="`+c.name+`"`)
		if len(w.Result().Cookies()) != 0 || strings.Contains(w.Body.String(), c.password) {
			t.Errorf("%s: 쿠키나 비밀번호가 답에 있다", c.name)
		}
		got := strings.ReplaceAll(w.Body.String(), c.name, "?")
		if first == "" {
			first = got
		}
		if got != first {
			t.Errorf("%s: 답이 다르다", c.name)
		}
	}
}

// 주소마다의 제한은 포트를 뺀 주소로 센다: 앞단이 알려 준 주소도 따른다.
func TestWeb_한_주소의_열한_번째_시도는_429다(t *testing.T) {
	for _, forms := range []struct {
		path string
		form url.Values
	}{
		{"/login", url.Values{"user": {"하영"}, "password": {wrongPassword}}},
		{"/password", url.Values{"code": {"AAAAA-AAAAA"}, "password": {goodPassword}, "confirm": {goodPassword}}},
	} {
		p := newPages(t, publicURL)
		userWith(t, p.accounts, "하영", goodPassword)
		var last *httptest.ResponseRecorder
		for i := range 11 {
			last = p.do(ask{method: "POST", path: forms.path, form: forms.form, change: func(r *http.Request) {
				r.RemoteAddr = "127.0.0.1:" + []string{"1000", "1001", "1002", "1003", "1004", "1005", "1006", "1007", "1008", "1009", "1010"}[i]
				r.Header.Set("X-Forwarded-For", "198.51.100.7")
			}})
			if i < 10 && last.Code == 429 {
				t.Fatalf("%s: %d번째가 429", forms.path, i+1)
			}
		}
		wantPage(t, last, 429, "시도가 너무 많습니다", `role="alert"`)
	}
}

func TestWeb_해시가_몰리면_503이다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, rd := connect(t, p.accounts, u.ID, "회사")
	lower(t, p.accounts, u, rd)
	code := passwordCode(t, p.accounts, u.ID)
	p.accounts.hashes.wait = time.Millisecond
	for range hashesAtOnce {
		release, err := p.accounts.hashes.take()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	for _, w := range []*httptest.ResponseRecorder{
		p.post("/login", nil, url.Values{"user": {"하영"}, "password": {goodPassword}}),
		p.post("/password", nil, url.Values{"code": {code}, "password": {goodPassword}, "confirm": {goodPassword}}),
		p.post("/connections/"+rd.ID+"/access", c, url.Values{"access": {"write"}, "password": {goodPassword}}),
	} {
		wantPage(t, w, 503, "잠시 뒤 다시 해 주세요")
		if w.Header().Get("Retry-After") == "" {
			t.Error("Retry-After가 없다")
		}
	}
}

func TestWeb_로그인_없이_목록을_열면_로그인한_뒤_목록으로_간다(t *testing.T) {
	p := newPages(t, publicURL)
	userWith(t, p.accounts, "하영", goodPassword)
	if w := p.get("/connections", nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	// 모르는 곳으로는 보내지 않는다. 받는 주소는 web_return_test.go가 본다
	w := p.post("/login?next=https://evil.example.com/&return_to=//evil.example.com", nil,
		url.Values{"user": {"하영"}, "password": {goodPassword}, "next": {"https://evil.example.com/"}})
	if w.Code != 303 || w.Header().Get("Location") != "/connections" {
		t.Errorf("%d %q", w.Code, w.Header().Get("Location"))
	}
	// 주소의 값은 읽지 않는다
	if w := p.post("/login?user=하영&password="+url.QueryEscape(goodPassword), nil, nil); w.Code != 403 {
		t.Errorf("주소의 비밀번호를 받았다: %d", w.Code)
	}
}

func TestWeb_허락의_로그인과_기기_토큰은_목록을_열지_못한다(t *testing.T) {
	p := newPages(t, publicURL)
	u := userWith(t, p.accounts, "하영", goodPassword)
	consent, _, err := p.accounts.StartConsent(login(t, p.accounts, "하영", goodPassword), "요청")
	if err != nil {
		t.Fatal(err)
	}
	token, d := connect(t, p.accounts, u.ID, "노트북")
	for name, c := range map[string]*http.Cookie{"허락": {Name: "__Host-orbit", Value: consent}, "기기": {Name: "__Host-orbit", Value: token}} {
		for _, at := range []string{"/connections", "/connections/" + d.ID + "/access", "/connections/" + d.ID + "/revoke"} {
			if w := p.get(at, c); w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
				t.Errorf("%s %s: %d", name, at, w.Code)
			}
		}
		if w := p.post("/connections/"+d.ID+"/revoke", c, nil); w.Code != 303 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	bearer := p.do(ask{method: "GET", path: "/connections", change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }})
	if bearer.Code != 303 || connection(t, p.accounts, u, d) != "write" {
		t.Errorf("Bearer: %d %s", bearer.Code, connection(t, p.accounts, u, d))
	}
}

func TestWeb_비밀번호_코드로_비밀번호를_정한다(t *testing.T) {
	p := newPages(t, publicURL)
	u := addUser(t, p.accounts, "하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	code := passwordCode(t, p.accounts, u.ID)
	set := func(code, password, again string, extra ...string) *httptest.ResponseRecorder {
		form := url.Values{"code": {code}, "password": {password}, "confirm": {again}}
		if len(extra) > 0 {
			form.Set("revoke", extra[0])
		}
		return p.post("/password", nil, form)
	}
	// 규칙에 맞지 않거나 둘이 다르면 코드를 쓰지 않는다
	w := set(code, "짧다", "짧다")
	wantPage(t, w, 422, "8자 이상 128자 이하", `aria-invalid="true"`, `value="`+code+`"`)
	w = set(code, goodPassword, wrongPassword)
	wantPage(t, w, 422, "비밀번호가 서로 다릅니다", `value="`+code+`"`)
	if strings.Contains(w.Body.String(), goodPassword) || strings.Contains(w.Body.String(), wrongPassword) {
		t.Error("비밀번호를 답에 실었다")
	}
	w = set(code, goodPassword, goodPassword)
	if w.Code != 303 || w.Header().Get("Location") != "/login?notice=password" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	wantPage(t, p.get(w.Header().Get("Location"), nil), 200, "비밀번호를 설정했습니다", `role="status"`)
	if connection(t, p.accounts, u, d) != "write" {
		t.Error("고르지 않았는데 연결이 끊겼다")
	}
	const dead = "이 비밀번호 링크는 쓸 수 없습니다. 주소가 틀렸거나 이미 쓰였거나 시간이 지났습니다. 서버 관리자에게 새 링크를 받아 주세요."
	for what, w := range map[string]*httptest.ResponseRecorder{
		"쓴 코드":  set(code, goodPassword, goodPassword),
		"틀린 코드": set("ZZZZZ-ZZZZZ", goodPassword, goodPassword),
		"빈 코드":  set("", goodPassword, goodPassword),
	} {
		wantPage(t, w, 403, "<h1>비밀번호 설정</h1>", dead, `href="/login"`)
		if body := w.Body.String(); strings.Contains(body, "<form") || strings.Contains(body, "<input") {
			t.Errorf("%s: 폼이 있다:\n%s", what, body)
		}
	}
	old := passwordCode(t, p.accounts, u.ID)
	p.clock.t = p.clock.t.Add(passwordCodeLife)
	wantPage(t, set(old, goodPassword, goodPassword), 403, dead)
	w = set(passwordCode(t, p.accounts, u.ID), goodPassword, goodPassword, "all")
	if w.Code != 303 || w.Header().Get("Location") != "/login?notice=password-all" || connection(t, p.accounts, u, d) != "끊음" {
		t.Errorf("모두 끊기: %d %q %s", w.Code, w.Header().Get("Location"), connection(t, p.accounts, u, d))
	}
	wantPage(t, p.get("/login?notice=password-all", nil), 200, "모든 연결을 해제했습니다")
}

var listedNames = regexp.MustCompile(`<h2 class="name" id="[^"]*">([^<]*)</h2>`)

func names(body string) (out []string) {
	for _, m := range listedNames.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestWeb_목록은_최근에_쓴_연결부터_보이고_끊은_것은_따로_둔다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	wantPage(t, p.get("/connections", c), 200, "아직 연결이 없습니다", "로그아웃")
	token, _ := connect(t, p.accounts, u.ID, "먼저 만든 것")
	p.clock.t = p.clock.t.Add(time.Hour)
	long := strings.Repeat("가", 64)
	connect(t, p.accounts, u.ID, long)
	p.clock.t = p.clock.t.Add(time.Hour)
	connect(t, p.accounts, u.ID, `<script>alert("x")</script>`)
	_, gone := connect(t, p.accounts, u.ID, "끊은 컴퓨터")
	if err := p.accounts.Revoke(u.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	p.clock.t = p.clock.t.Add(time.Hour)
	if _, err := p.accounts.Authenticate(token); err != nil {
		t.Fatal(err)
	}
	w := p.get("/connections", c)
	wantPage(t, w, 200, "컴퓨터, ", "읽기·쓰기", "방금 전 사용</time>", "1시간 전 사용</time>", `title="2026년`, "해제한 연결 1개", "끊은 컴퓨터", "<span>하영</span>")
	body := w.Body.String()
	want := []string{"먼저 만든 것", `&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;`, long}
	if got := names(body); !slices.Equal(got, want) {
		t.Errorf("차례 %q, 바라는 것 %q", got, want)
	}
	if strings.Contains(body, "<script") || strings.Contains(body, "/connections/"+gone.ID+"/") {
		t.Error("HTML이 살았거나 끊은 연결에 버튼이 있다")
	}
}

func TestWeb_읽기로_낮추기는_바로_되고_올리기는_비밀번호를_다시_받는다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	at := "/connections/" + d.ID + "/access"
	w := p.post(at, c, url.Values{"access": {"read"}})
	if w.Code != 303 || connection(t, p.accounts, u, d) != "read" {
		t.Fatalf("낮추기: %d %s", w.Code, connection(t, p.accounts, u, d))
	}
	done := p.get(w.Header().Get("Location"), c)
	wantPage(t, done, 200, "「노트북」 권한을 읽기 전용으로 변경했습니다", `role="status"`)
	if strings.Contains(done.Body.String(), "커넥터를 다시 연결") {
		t.Error("기기에 커넥터 안내를 보였다")
	}
	wantPage(t, p.get(at, c), 200, "노트북", `type="password"`, `name="access" value="write"`)
	wantPage(t, p.post(at, c, url.Values{"access": {"write"}}), 403, "비밀번호를 확인해 주세요", `aria-invalid="true"`)
	wantPage(t, p.post(at, c, url.Values{"access": {"write"}, "password": {wrongPassword}}), 403, "비밀번호를 확인해 주세요", `role="alert"`)
	wantPage(t, p.post(at, c, url.Values{"access": {"admin"}, "password": {goodPassword}}), 400)
	if connection(t, p.accounts, u, d) != "read" {
		t.Fatal("비밀번호 없이 올랐다")
	}
	w = p.post(at, c, url.Values{"access": {"write"}, "password": {goodPassword}})
	if w.Code != 303 || connection(t, p.accounts, u, d) != "write" {
		t.Fatalf("올리기: %d %s", w.Code, connection(t, p.accounts, u, d))
	}
	// 이미 쓰기면 올리는 화면을 열지 않는다
	if w := p.get(at, c); w.Code != 303 || w.Header().Get("Location") != "/connections" {
		t.Errorf("%d", w.Code)
	}
}

func TestWeb_앱의_권한을_바꾸면_커넥터를_다시_연결하라고_알린다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "claude.ai")
	if _, err := p.accounts.db.Exec(`UPDATE devices SET kind='app' WHERE id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	lower(t, p.accounts, u, d)
	w := p.post("/connections/"+d.ID+"/access", c, url.Values{"access": {"write"}, "password": {goodPassword}})
	wantPage(t, p.get(w.Header().Get("Location"), c), 200, "앱에서 커넥터를 다시 연결해야")
	confirm := p.get("/connections/"+d.ID+"/revoke", c)
	wantPage(t, confirm, 200, "claude.ai")
	if strings.Contains(confirm.Body.String(), "받아 둔 기억") {
		t.Error("앱에 컴퓨터 안내를 보였다")
	}
}

func TestWeb_끊기는_확인_화면을_거친다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	at := "/connections/" + d.ID + "/revoke"
	wantPage(t, p.get(at, c), 200, "노트북", "노트북 연결을 해제할까요?", "이미 받아 둔 기억은 그 컴퓨터에 남습니다", `method="post" action="`+at+`"`)
	if connection(t, p.accounts, u, d) != "write" {
		t.Fatal("확인 화면이 끊었다")
	}
	w := p.post(at, c, nil)
	if w.Code != 303 || connection(t, p.accounts, u, d) != "끊음" {
		t.Fatalf("%d %s", w.Code, connection(t, p.accounts, u, d))
	}
	wantPage(t, p.get(w.Header().Get("Location"), c), 200, "「노트북」 연결을 해제했습니다")
	wantPage(t, p.post(at, c, nil), 404, "그런 연결이 없거나 이미 해제했습니다")
}

func TestWeb_다른_계정의_연결은_없는_것과_같다(t *testing.T) {
	p := newPages(t, publicURL)
	_, c := p.signedIn("하영")
	other := addUser(t, p.accounts, "민")
	_, d := connect(t, p.accounts, other.ID, "민의 노트북")
	lower(t, p.accounts, other, d)
	before := p.rows()
	for _, w := range []*httptest.ResponseRecorder{
		p.get("/connections/"+d.ID+"/access", c), p.get("/connections/"+d.ID+"/revoke", c),
		p.post("/connections/"+d.ID+"/revoke", c, nil),
		p.post("/connections/"+d.ID+"/access", c, url.Values{"access": {"read"}}),
		p.post("/connections/"+d.ID+"/access", c, url.Values{"access": {"write"}, "password": {goodPassword}}),
	} {
		wantPage(t, w, 404)
		if strings.Contains(w.Body.String(), "민의 노트북") {
			t.Error("남의 연결 이름이 보인다")
		}
	}
	list := p.get("/connections?notice=ended&id="+d.ID, c)
	if strings.Contains(list.Body.String(), "민의 노트북") {
		t.Error("남의 연결 이름이 보인다")
	}
	sameRows(t, "남의 연결", before, p.rows())
}

func TestWeb_화면을_연_채_로그인이_끝나면_다시_로그인하라고_알린다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	p.clock.t = p.clock.t.Add(listLife)
	for _, w := range []*httptest.ResponseRecorder{
		p.post("/connections/"+d.ID+"/revoke", c, nil),
		p.post("/connections/"+d.ID+"/access", c, url.Values{"access": {"read"}}),
		p.get("/connections", c),
	} {
		if w.Code != 303 || w.Header().Get("Location") != "/login?notice=ended" {
			t.Errorf("%d %q", w.Code, w.Header().Get("Location"))
		}
	}
	wantPage(t, p.get("/login?notice=ended", c), 200, "로그인이 끝났습니다")
	if connection(t, p.accounts, u, d) != "write" {
		t.Error("끝난 로그인이 바꿨다")
	}
}

func TestWeb_로그아웃하면_로그인이_끝난다(t *testing.T) {
	p := newPages(t, publicURL)
	_, c := p.signedIn("하영")
	w := p.post("/logout", c, nil)
	cleared := w.Result().Cookies()
	if w.Code != 303 || w.Header().Get("Location") != "/login?notice=out" || len(cleared) != 1 || cleared[0].Name != c.Name || cleared[0].MaxAge >= 0 {
		t.Fatalf("%d %q %v", w.Code, w.Header().Get("Location"), cleared)
	}
	if _, err := p.accounts.Session(c.Value); !errors.Is(err, ErrNoSession) {
		t.Errorf("서버에 로그인이 남았다: %v", err)
	}
	wantPage(t, p.get("/login?notice=out", nil), 200, "로그아웃했습니다")
}

// app.js가 없는 화면에서 로그아웃해도 그 탭의 sessionStorage에 둔 찾은 말이 남지 않는다. 로그인이 이미 끝난 로그아웃도
// 같다.
func TestWeb_로그아웃의_답은_브라우저에_둔_것을_지우게_한다(t *testing.T) {
	p := newPages(t, publicURL)
	_, c := p.signedIn("하영")
	for what, w := range map[string]*httptest.ResponseRecorder{"로그인한 채": p.post("/logout", c, nil), "쿠키 없이": p.post("/logout", nil, nil)} {
		if got := w.Header().Get("Clear-Site-Data"); w.Code != 303 || got != `"storage"` {
			t.Errorf("%s: %d, Clear-Site-Data %q", what, w.Code, got)
		}
	}
}

func TestWeb_큰_폼은_받지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	userWith(t, p.accounts, "하영", goodPassword)
	w := p.post("/login", nil, url.Values{"user": {strings.Repeat("a", maxForm)}, "password": {goodPassword}})
	wantPage(t, w, 413)
	// 비밀번호가 가장 길어도 든다
	code := passwordCode(t, p.accounts, mustUser(t, p.accounts, "하영").ID)
	longest := strings.Repeat("각난닫랄맘밥삿앙", maxPassword/8)
	if w := p.post("/password", nil, url.Values{"code": {code}, "password": {longest}, "confirm": {longest}}); w.Code != 303 {
		t.Errorf("%d", w.Code)
	}
}

func mustUser(t *testing.T, a *Accounts, name string) User {
	t.Helper()
	u, err := a.UserNamed(name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestWeb_브라우저의_언어로_답한다(t *testing.T) {
	p := newPages(t, publicURL)
	defer i18n.Set(i18n.Current())
	i18n.Set(i18n.KO) // serve처럼
	for lang, want := range map[string]string{"en-US,en;q=0.9": "Log in", "ko": "로그인", "fr,ko;q=0.5,en;q=0.8": "Log in", "fr": "Log in"} {
		w := p.do(ask{method: "GET", path: "/login", lang: lang})
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %q가 없다", lang, want)
		}
	}
	w := p.do(ask{method: "POST", path: "/login", lang: "en", form: url.Values{"user": {"x"}, "password": {goodPassword}}})
	if !strings.Contains(w.Body.String(), "Could not log in") {
		t.Errorf("영어 오류가 아니다:\n%s", w.Body)
	}
}

func TestPageLang_Accept_Language에서_고른다(t *testing.T) {
	for header, want := range map[string]i18n.Lang{
		"": i18n.EN, "ko": i18n.KO, "ko-KR,ko;q=0.9,en-US;q=0.8": i18n.KO, "en-US,en;q=0.9,ko;q=0.8": i18n.EN,
		"ko;q=0.3, en;q=0.9": i18n.EN, "en;q=0.3, ko": i18n.KO, "fr-FR, ko;q=0.1": i18n.KO, "ko;q=0": i18n.EN, "*": i18n.EN, ";;;,q=": i18n.EN,
	} {
		if got := pageLang(header); got != want {
			t.Errorf("%q: %s, 바라는 것 %s", header, got, want)
		}
	}
}

func TestWeb_기록에_비밀번호와_코드와_토큰과_이름이_없다(t *testing.T) {
	p := newPages(t, publicURL)
	u := addUser(t, p.accounts, "기록에없을이름")
	code := passwordCode(t, p.accounts, u.ID)
	p.post("/password", nil, url.Values{"code": {code}, "password": {goodPassword}, "confirm": {goodPassword}})
	p.post("/login", nil, url.Values{"user": {"기록에없을이름"}, "password": {wrongPassword}})
	c := p.login("기록에없을이름", goodPassword)
	_, d := connect(t, p.accounts, u.ID, "기록에없을연결")
	p.get("/connections", c)
	p.post("/connections/"+d.ID+"/revoke", c, nil)
	log := p.log.String()
	for _, secret := range []string{code, goodPassword, wrongPassword, c.Value, "기록에없을이름", "기록에없을연결", d.ID} {
		if strings.Contains(log, secret) {
			t.Errorf("기록에 %q가 있다:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, "POST /login") {
		t.Errorf("기록이 비었다:\n%s", log)
	}
}

// builtKeys are the keys memview puts together from its own lists: web.memory.change.<name> (.many for the ones of several
// memories) and web.memory.block.<name>. 글 안에 통째로 적힌 키만 세면 쓰지 않는 키를 잡지 못하므로 그 목록을 원문에서 읽는다.
func builtKeys(t *testing.T) (out []string) {
	t.Helper()
	b, err := os.ReadFile("../memview/rows.go")
	if err != nil {
		t.Fatal(err)
	}
	sentences := regexp.MustCompile(`\{name: "([a-z_]+)"(?:, args: \d+)?(, many: true)?\}`).FindAllStringSubmatch(string(b), -1)
	blocks := regexp.MustCompile(`(?m)^\s*Block\w+\s+Block = "([a-z_]+)"`).FindAllStringSubmatch(string(b), -1)
	if len(sentences) < 30 || len(blocks) < 8 {
		t.Fatalf("memview의 글 %d개, 까닭 %d개만 읽었다", len(sentences), len(blocks))
	}
	for _, m := range sentences {
		out = append(out, "web.memory.change."+m[1])
		if m[2] != "" {
			out = append(out, "web.memory.change."+m[1]+".many")
		}
	}
	for _, m := range blocks {
		out = append(out, "web.memory.block."+m[1])
	}
	return out
}

// 화면의 글은 키로만 둔다: 템플릿과 코드가 부르는 web.* 키가 두 언어에 있고, 쓰지 않는 키가 없다.
func TestWebText_화면의_글은_두_언어에_있고_모두_쓰인다(t *testing.T) {
	used := map[string]bool{}
	ref := regexp.MustCompile(`"(web\.[a-z0-9_.]+)"`)
	read := func(file string, b []byte) {
		for _, m := range ref.FindAllStringSubmatch(string(b), -1) {
			used[m[1]] = true
		}
	}
	files, err := fs.Glob(os.DirFS("."), "web/*.html")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	sources, err := fs.Glob(os.DirFS("."), "*.go")
	if err != nil {
		t.Fatal(err)
	}
	shared, err := filepath.Glob("../memview/*.go")
	if err != nil || len(shared) == 0 {
		t.Fatal(shared, err)
	}
	for _, f := range append(append(files, sources...), shared...) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		read(path.Base(f), b)
	}
	for _, key := range builtKeys(t) {
		used[key] = true
	}
	for key := range used {
		if strings.HasSuffix(key, ".") { // 코드가 이어 붙이는 키의 앞부분: builtKeys가 편다
			delete(used, key)
		}
	}
	for key := range maps.Keys(used) {
		for _, l := range i18n.Langs {
			if got := i18n.TIn(l, key); got == key {
				t.Errorf("%s에 %s가 없다", l, key)
			}
		}
	}
	for _, l := range i18n.Langs {
		for _, name := range []string{"web.json", "web_memory.json"} {
			b, err := os.ReadFile("../i18n/locales/" + string(l) + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range regexp.MustCompile(`(?m)^\s*"(web\.[a-z0-9_.]+)":`).FindAllStringSubmatch(string(b), -1) {
				if !used[m[1]] {
					t.Errorf("%s의 %s: 쓰지 않는 키 %s", l, name, m[1])
				}
			}
		}
	}
}

// 확인은 길의 권한이 한다: 나중에 더한 화면이 아무것도 보지 않아도 닿지 못한다.
func TestRoutes_새_화면도_Host와_다른_사이트와_로그인을_지나야_닿는다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	var got Identity
	reached := false
	h := func(_ http.ResponseWriter, _ *http.Request, id Identity) { reached, got = true, id }
	p.server.mux = p.server.newMux([]route{{"GET /open", needPage, h}, {"POST /open", needPage, h}, {"GET /mine", needWeb, h}, {"POST /mine", needWeb, h}})
	host := func(r *http.Request) { r.Host = "evil.example.com" }
	cross := func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }
	for name, x := range map[string]struct {
		ask  ask
		want bool
	}{
		"열린 화면":          {ask{method: "GET", path: "/open"}, true},
		"열린 화면의 다른 Host": {ask{method: "GET", path: "/open", change: host}, false},
		"열린 화면의 다른 사이트":  {ask{method: "POST", path: "/open", change: cross}, false},
		"로그인 없음":         {ask{method: "GET", path: "/mine"}, false},
		"로그인 없는 바꾸기":     {ask{method: "POST", path: "/mine"}, false},
		"로그인":            {ask{method: "POST", path: "/mine", cookie: c}, true},
		"로그인과 다른 Host":   {ask{method: "GET", path: "/mine", cookie: c, change: host}, false},
		"로그인과 다른 사이트":    {ask{method: "POST", path: "/mine", cookie: c, change: cross}, false},
	} {
		reached, got = false, Identity{}
		p.do(x.ask)
		if reached != x.want {
			t.Errorf("%s: 닿음 %v", name, reached)
		}
		if reached && strings.HasSuffix(x.ask.path, "mine") && got != (Identity{User: u.ID}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// 주소의 값은 앞단의 기록에 남는다: 바꾸는 화면은 폼 본문의 값만 읽는다. 값을 하나씩, 그리고 한꺼번에 주소로 옮겨 본다.
func TestWeb_주소에만_넣은_값으로는_바꾸지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "회사")
	lower(t, p.accounts, u, d)
	code := passwordCode(t, p.accounts, u.ID)
	// 틀린 비밀번호를 세는 줄은 바뀐 것으로 치지 않는다
	rows := func() map[string]string {
		return rowsOf(t, p.accounts.db, func(table string, _ map[string]any) bool { return table == "login_failures" })
	}
	before := rows()
	for _, x := range []struct {
		path string
		form url.Values
	}{
		{"/password", url.Values{"code": {code}, "password": {goodPassword}, "confirm": {goodPassword}}},
		{"/connections/" + d.ID + "/access", url.Values{"access": {"write"}, "password": {goodPassword}}},
	} {
		moved := [][]string{slices.Collect(maps.Keys(x.form))}
		for key := range x.form {
			moved = append(moved, []string{key})
		}
		for _, keys := range moved {
			body, query := maps.Clone(x.form), url.Values{}
			for _, key := range keys {
				query[key] = body[key]
				delete(body, key)
			}
			if w := p.post(x.path+"?"+query.Encode(), c, body); w.Code < 400 {
				t.Errorf("%s: 주소의 %v를 받았다: %d", x.path, keys, w.Code)
			}
			sameRows(t, x.path+" "+strings.Join(keys, ","), before, rows())
		}
	}
}

// 모든 연결을 끊으라는 값도 주소에서는 읽지 않는다.
func TestWeb_주소의_모두_끊기는_따르지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u := addUser(t, p.accounts, "하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	code := passwordCode(t, p.accounts, u.ID)
	w := p.post("/password?revoke=all", nil, url.Values{"code": {code}, "password": {goodPassword}, "confirm": {goodPassword}})
	if w.Code != 303 || w.Header().Get("Location") != "/login?notice=password" || connection(t, p.accounts, u, d) != "write" {
		t.Errorf("%d %q %s", w.Code, w.Header().Get("Location"), connection(t, p.accounts, u, d))
	}
}

// 처리하는 쪽이 어떻게 읽어도 바꾸기의 주소는 비어 있다: 나중에 더한 화면에도 그렇다.
func TestRoutes_바꾸기를_처리하는_쪽은_주소의_값을_읽지_못한다(t *testing.T) {
	p := newPages(t, publicURL)
	var got []string
	reached := false
	p.server.mux = p.server.newMux([]route{{"POST /open", needPage, func(_ http.ResponseWriter, r *http.Request, _ Identity) {
		reached = true
		got = []string{r.FormValue("in_address"), r.Form.Get("in_address"), r.URL.Query().Get("in_address"), r.FormValue("in_body")}
	}}})
	p.post("/open?in_address=a", nil, url.Values{"in_body": {"b"}})
	if want := []string{"", "", "", "b"}; !reached || !slices.Equal(got, want) {
		t.Errorf("닿음 %v, 읽은 값 %q, 바라는 것 %q", reached, got, want)
	}
}

// 알림은 주소로 만들 수 있다. 연결의 지금 상태와 맞지 않는 알림은 보이지 않는다.
func TestWeb_연결의_상태와_다른_알림은_보이지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, active := connect(t, p.accounts, u.ID, "쓰는 것")
	_, ended := connect(t, p.accounts, u.ID, "끊은 것")
	if err := p.accounts.Revoke(u.ID, ended.ID); err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]string{
		"쓰는 연결을 끊었다": "/connections?notice=ended&id=" + active.ID,
		"끊은 연결을 바꿨다": "/connections?notice=access&id=" + ended.ID,
	} {
		w := p.get(at, c)
		wantPage(t, w, 200)
		if strings.Contains(w.Body.String(), `role="status"`) {
			t.Errorf("%s고 알렸다:\n%s", name, w.Body)
		}
	}
}

func TestWeb_끊은_연결의_바꾸기와_끊기_화면은_없다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	_, d := connect(t, p.accounts, u.ID, "노트북")
	lower(t, p.accounts, u, d)
	if err := p.accounts.Revoke(u.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"/connections/" + d.ID + "/access", "/connections/" + d.ID + "/revoke"} {
		wantPage(t, p.get(at, c), 404, "그런 연결이 없거나 이미 해제했습니다")
	}
}

func TestWeb_비밀번호를_정하면_쿠키를_지운다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	code := passwordCode(t, p.accounts, u.ID)
	w := p.post("/password", c, url.Values{"code": {code}, "password": {goodPassword}, "confirm": {goodPassword}})
	cleared := w.Result().Cookies()
	if w.Code != 303 || len(cleared) != 1 || cleared[0].Name != c.Name || cleared[0].Value != "" || cleared[0].MaxAge >= 0 {
		t.Errorf("%d %v", w.Code, cleared)
	}
}

// Sec-Fetch-Site를 보내지 않는 브라우저는 Origin으로 본다. 머리글의 Referrer-Policy는 같은 곳의 폼에 Origin을 남긴다.
func TestWeb_Sec_Fetch_Site가_없으면_Origin으로_받는다(t *testing.T) {
	p := newPages(t, publicURL)
	userWith(t, p.accounts, "하영", goodPassword)
	for origin, want := range map[string]int{publicURL: 303, "https://evil.example.com": 403} {
		w := p.do(ask{method: "POST", path: "/login", form: url.Values{"user": {"하영"}, "password": {goodPassword}},
			change: func(r *http.Request) {
				r.Header.Del("Sec-Fetch-Site")
				r.Header.Set("Origin", origin)
			}})
		if w.Code != want {
			t.Errorf("%s: %d, 바라는 것 %d", origin, w.Code, want)
		}
	}
}

// 쿠키가 없는 로그아웃은 로그인 없이 얼마든지 보낼 수 있다: 하나뿐인 DB 연결을 쓰지 않는다.
func TestWeb_쿠키_없는_로그아웃은_DB를_기다리지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	tx, err := p.accounts.db.Begin() // 하나뿐인 연결을 쥔다
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- p.post("/logout", nil, nil) }()
	var w *httptest.ResponseRecorder
	select {
	case w = <-done:
	case <-time.After(5 * time.Second):
		t.Error("DB 연결을 기다렸다")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if w == nil {
		w = <-done
	}
	cleared := w.Result().Cookies()
	if w.Code != 303 || w.Header().Get("Location") != "/login?notice=out" || len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Errorf("%d %q %v", w.Code, w.Header().Get("Location"), cleared)
	}
}

// 기억의 글은 글자로만 나온다. html/template이 글을 그대로 내보내는 형으로 바꾸면 그 지킴이 풀린다.
func TestWebText_글을_그대로_내보내는_형을_쓰지_않는다(t *testing.T) {
	raw := regexp.MustCompile(`\btemplate\.(HTML|HTMLAttr|JS|JSStr|CSS|URL|Srcset)\b`)
	// 돌아갈 주소의 href 하나다. consent.go가 html.EscapeString으로 감싼다.
	allowed := map[string]int{"consent.go template.HTMLAttr": 2}
	var files []string
	for _, pattern := range []string{"*.go", "../memview/*.go"} {
		found, err := filepath.Glob(pattern)
		if err != nil || len(found) == 0 {
			t.Fatal("볼 파일이 없다:", pattern, err)
		}
		files = append(files, found...)
	}
	seen := map[string]int{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, use := range raw.FindAllString(string(b), -1) {
			seen[f+" "+use]++
		}
	}
	if !maps.Equal(seen, allowed) {
		t.Errorf("글을 그대로 내보내는 형의 쓰임: %v, 바라는 것 %v", seen, allowed)
	}
}
