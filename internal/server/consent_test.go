package server

import (
	"io"
	"log"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// consentServer renders the consent page: it has no accounts and no routes.
func consentServer(t *testing.T) *Server {
	t.Helper()
	public, err := ParsePublicURL("https://mem.example.com")
	if err != nil {
		t.Fatal(err)
	}
	return &Server{public: public, log: log.New(io.Discard, "", 0)}
}

func consentFor(returnTo string) consentPage {
	return consentPage{App: "Claude", ReturnTo: returnTo, Name: "claude.ai",
		Hidden: url.Values{"state": {`a"b<c>`}, "consent": {"omw_token"}}}
}

func renderConsent(t *testing.T, login bool, c consentPage, lang string, err error) *httptest.ResponseRecorder {
	t.Helper()
	s := consentServer(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/oauth/authorize", nil)
	r.Header.Set("Accept-Language", lang)
	if login {
		s.showConsentLogin(w, r, c, "하영", err)
	} else {
		s.showConsent(w, r, c, err)
	}
	return w
}

func has(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(body, text) {
			t.Errorf("글 %q가 없다:\n%s", text, body)
		}
	}
}

func TestConsentPage_고르는_화면(t *testing.T) {
	w := renderConsent(t, false, consentFor("https://claude.ai/api/mcp/auth_callback"), "ko", nil)
	body := w.Body.String()
	has(t, body, "Claude", "claude.ai", `method="post" action="/oauth/authorize"`,
		`<input type="hidden" name="consent" value="omw_token">`, `<input type="hidden" name="state" value="a&#34;b&lt;c&gt;">`,
		`name="name" value="claude.ai"`, `name="access" value="read" checked`, `name="access" value="write"`, "읽기 전용", "읽기와 쓰기",
		"기억을 찾고 읽기만 합니다", "기억을 저장하고 고칠 수 있습니다", `name="decision" value="cancel"`, `name="decision" value="connect"`)
	if strings.Contains(body, `name="access" value="write" checked`) || strings.Contains(body, `type="password"`) {
		t.Error("처음 선택이 읽기가 아니거나 비밀번호 칸이 있다")
	}
	// 이름 칸에서 Enter를 누르면 취소가 아니라 연결이다
	if first := strings.Index(body, `name="decision" value="connect"`); first < 0 || first > strings.Index(body, `name="decision" value="cancel"`) {
		t.Error("첫 보내기 단추가 취소다")
	}
	if w.Code != 200 || w.Header().Get("Content-Security-Policy") != strings.Replace(strictCSP, "form-action 'self'", "form-action 'self' https://claude.ai", 1) {
		t.Errorf("%d %q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
	if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Errorf("머리글 %v", w.Header())
	}
}

func TestConsentPage_로그인_화면(t *testing.T) {
	c := consentFor("http://127.0.0.1:53123/callback")
	w := renderConsent(t, true, c, "ko", nil)
	body := w.Body.String()
	has(t, body, "Claude", "이 컴퓨터", `action="/oauth/authorize"`, `name="user"`, `name="password"`, `name="consent" value="omw_token"`,
		`name="decision" value="cancel" formnovalidate`, `name="decision" value="login"`)
	if strings.Contains(body, `name="access"`) {
		t.Error("로그인 전에 권한을 보였다")
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "form-action 'self' http://127.0.0.1:53123;") {
		t.Errorf("%q", w.Header().Get("Content-Security-Policy"))
	}
	for err, status := range map[error]int{ErrBadLogin: 403, ErrNoSession: 403, ErrTooMany: 429, ErrBusy: 503} {
		w := renderConsent(t, true, c, "ko", err)
		if w.Code != status || !strings.Contains(w.Body.String(), `role="alert"`) || !strings.Contains(w.Body.String(), `value="하영"`) {
			t.Errorf("%v: %d\n%s", err, w.Code, w.Body)
		}
	}
	w = renderConsent(t, false, c, "en", ErrBadName)
	if w.Code != 422 || !strings.Contains(w.Body.String(), `aria-invalid="true"`) || !strings.Contains(w.Body.String(), `lang="en"`) {
		t.Errorf("%d\n%s", w.Code, w.Body)
	}
}

// 돌아갈 곳은 CSP의 form-action에 그 origin만 더한다. 머리글의 다른 지시를 만들 수 있는 글은 넣지 않는다.
func TestConsentPage_form_action에_돌아갈_origin만_더한다(t *testing.T) {
	for in, want := range map[string]string{
		"https://claude.ai/api/mcp/auth_callback?x=1": "https://claude.ai",
		"http://localhost:3000/callback":              "http://localhost:3000",
		"http://127.0.0.1/callback":                   "http://127.0.0.1",
		"http://[::1]:4000/callback":                  "http:", // CSP는 IPv6 주소를 적지 못한다
		"cursor://anysphere.cursor/callback":          "cursor:",
		"https://a;script-src%20*/x":                  "",
		"https://a b/x":                               "",
		"javascript:alert(1)":                         "",
		"/relative":                                   "",
		"":                                            "",
	} {
		if got := formTarget(in); got != want {
			t.Errorf("%q: %q, 바라는 것 %q", in, got, want)
		}
	}
}

// 폼의 칸 이름이 Hidden에 들면 사람이 고른 값보다 앞에 보내진다: 화면이 빼고 낸다.
func TestConsentPage_Hidden은_폼의_칸을_덮지_못한다(t *testing.T) {
	for _, login := range []bool{true, false} {
		c := consentFor("https://claude.ai/api/mcp/auth_callback")
		for _, name := range []string{"user", "password", "decision", "name", "access"} {
			c.Hidden.Set(name, "smuggled")
		}
		body := renderConsent(t, login, c, "ko", nil).Body.String()
		has(t, body, `name="consent" value="omw_token"`, `name="state"`)
		if strings.Contains(body, "smuggled") {
			t.Errorf("로그인 %v: 숨긴 칸에 폼의 값이 있다:\n%s", login, body)
		}
		if c.Hidden.Get("access") != "smuggled" {
			t.Error("부르는 쪽의 값을 바꿨다")
		}
	}
}

// 브라우저가 넘기기를 막을 주소로는 허락 화면을 내지 않는다. 부르는 쪽은 canReturnTo로 먼저 묻는다.
func TestConsentPage_CSP에_적지_못하는_주소는_화면을_내지_않는다(t *testing.T) {
	for _, to := range []string{"https://my_app.example.com/cb", "https://기억.example.com/cb", "javascript:alert(1)", ""} {
		if canReturnTo(to) {
			t.Errorf("%q를 받겠다고 했다", to)
		}
		for _, login := range []bool{true, false} {
			w := renderConsent(t, login, consentFor(to), "ko", nil)
			wantPage(t, w, 400, "돌아갈 주소")
			if body := w.Body.String(); strings.Contains(body, "<form") || strings.Contains(body, "omw_token") {
				t.Errorf("%q: 허락의 폼을 냈다:\n%s", to, body)
			}
		}
	}
	for _, to := range []string{"https://claude.ai/cb", "http://127.0.0.1:5000/cb", "http://[::1]:5000/cb", "cursor://x/cb"} {
		if !canReturnTo(to) {
			t.Errorf("%q를 받지 않겠다고 했다", to)
		}
	}
}
