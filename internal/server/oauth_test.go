package server

import (
	"cmp"
	"encoding/json"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/version"
)

// oauth is a server whose apps are read from src.
type oauth struct {
	*pages
	src *appSource
}

func newOAuth(t *testing.T) *oauth {
	t.Helper()
	p := newPages(t, publicURL)
	src := &appSource{}
	src.set(false, claudeID, claudeReturn)
	src.set(false, claudeCodeID, "http://localhost/callback", "http://127.0.0.1/callback")
	WithAppSource(src)(p.server)
	return &oauth{p, src}
}

// claudeAsks and computerAsks are the requests of an app and of orbit-mem login.
func claudeAsks() url.Values {
	return url.Values{"client_id": {claudeID}, "redirect_uri": {claudeReturn}, "response_type": {"code"}, "code_challenge": {challengeFor(testVerifier)},
		"code_challenge_method": {"S256"}, "resource": {testResource}, "state": {"st&te=1 +%"}, "scope": {"memory:read memory:write"}}
}

func computerAsks(connection string) url.Values {
	v := url.Values{"client_id": {cloudapi.LoginClient}, "redirect_uri": {loginReturn}, "response_type": {"code"}, "code_challenge": {challengeFor(testVerifier)},
		"code_challenge_method": {"S256"}, "state": {"s1"}, "device_name": {"노트북"}}
	if connection != "" {
		v.Set("connection", connection)
	}
	return v
}

func with(v url.Values, pairs ...string) url.Values {
	v = maps.Clone(v)
	for i := 0; i < len(pairs); i += 2 {
		v[pairs[i]] = []string{pairs[i+1]}
	}
	return v
}

func (o *oauth) ask(v url.Values) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.get(consentPath+"?"+v.Encode(), nil)
}

var hiddenInput = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`)

// hidden are the values the form of a page sends back by itself.
func hidden(t *testing.T, w *httptest.ResponseRecorder) url.Values {
	t.Helper()
	out := url.Values{}
	for _, m := range hiddenInput.FindAllStringSubmatch(w.Body.String(), -1) {
		out.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	if len(out) == 0 {
		t.Fatalf("숨긴 칸이 없다: %d\n%s", w.Code, w.Body)
	}
	wantHeaders(t, w) // 폼이 있는 화면은 모두 여기를 지난다: 폼은 이 서버로만 간다
	return out
}

// choosing is the page of the second step for the request v of the account name.
func (o *oauth) choosing(v url.Values, name string) *httptest.ResponseRecorder {
	o.t.Helper()
	w := o.post(consentPath, nil, with(hidden(o.t, o.ask(v)), "decision", "login", "user", name, "password", goodPassword))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `value="connect"`) {
		o.t.Fatalf("고르는 화면이 아니다: %d %s\n%s", w.Code, w.Header().Get("Location"), w.Body)
	}
	return w
}

// refreshes is where a browser goes for the Refresh header value: the shared declarative refresh steps of the HTML standard.
func refreshes(value string) string {
	const space = " \t\n\f\r"
	rest := strings.TrimLeft(strings.TrimLeft(value, space), "0123456789.")
	if rest == value || rest == "" || !strings.Contains(";,"+space, rest[:1]) {
		return ""
	}
	rest = strings.TrimLeft(rest, space)
	if rest != "" && strings.Contains(";,", rest[:1]) {
		rest = strings.TrimLeft(rest[1:], space)
	}
	if len(rest) >= 3 && strings.EqualFold(rest[:3], "url") {
		if after, ok := strings.CutPrefix(strings.TrimLeft(rest[3:], space), "="); ok {
			rest = strings.TrimLeft(after, space)
		}
	}
	if rest != "" && strings.Contains(`"'`, rest[:1]) {
		rest, _, _ = strings.Cut(rest[1:], rest[:1])
	}
	return strings.Trim(rest, space)
}

var returnLink = regexp.MustCompile(`<a class="button" href="([^"]*)">`)

// movesTo is the address the page of an answer leads to: by itself, and with its link.
func movesTo(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	wantPage(t, w, 200)
	where := refreshes(w.Header().Get("Refresh"))
	links := returnLink.FindAllStringSubmatch(w.Body.String(), -1)
	if where == "" || len(links) != 1 || html.UnescapeString(links[0][1]) != where {
		t.Fatalf("저절로 가는 곳 %q와 링크 %q가 다르다\n%s", where, links, w.Body)
	}
	if w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "<form") {
		t.Errorf("다른 길로도 보낸다: %q\n%s", w.Header().Get("Location"), w.Body)
	}
	return where
}

// moved says whether an answer sends the browser anywhere.
func moved(w *httptest.ResponseRecorder) bool {
	return w.Header().Get("Location") != "" || w.Header().Get("Refresh") != ""
}

// sentBack are the values that the page a form is answered with leads back to the address to with.
func (o *oauth) sentBack(w *httptest.ResponseRecorder, to string) url.Values {
	o.t.Helper()
	return o.backAt(movesTo(o.t, w), to)
}

// redirected are the values that the answer to a GET sends the browser back to the address to with.
func (o *oauth) redirected(w *httptest.ResponseRecorder, to string) url.Values {
	o.t.Helper()
	if w.Code != 303 || w.Header().Get("Refresh") != "" {
		o.t.Fatalf("넘기지 않았다: %d\n%s", w.Code, w.Body)
	}
	return o.backAt(w.Header().Get("Location"), to)
}

func (o *oauth) backAt(where, to string) url.Values {
	o.t.Helper()
	rest, ok := strings.CutPrefix(where, to+"?")
	if !ok {
		o.t.Fatalf("%q로 돌아가지 않았다: %q", to, where)
	}
	v, err := url.ParseQuery(rest)
	if err != nil {
		o.t.Fatal(err)
	}
	if v.Get("iss") != publicURL {
		o.t.Errorf("iss %q", v.Get("iss"))
	}
	return v
}

// agreed is the code of a request that name agreed to.
func (o *oauth) agreed(v url.Values, name string, access Access) string {
	o.t.Helper()
	w := o.post(consentPath, nil, with(hidden(o.t, o.choosing(v, name)), "decision", "connect", "name", "내 연결", "access", string(access)))
	back := o.sentBack(w, v.Get("redirect_uri"))
	if back.Get("state") != v.Get("state") || back.Get("code") == "" || back.Has("error") {
		o.t.Fatalf("돌아온 값 %v", back)
	}
	return back.Get("code")
}

type tokenOut struct {
	cloudapi.LoginOut
	Refresh string `json:"refresh_token"`
	Life    int    `json:"expires_in"`
	Error   string `json:"error"`
}

// send posts a form as an app does: not from a page, and without the headers of a browser.
func (o *oauth) send(path string, form url.Values) (int, tokenOut, *httptest.ResponseRecorder) {
	o.t.Helper()
	w := o.do(ask{method: "POST", path: path, form: form, change: func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }})
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		o.t.Errorf("%s: Cache-Control %q", path, got)
	}
	var out tokenOut
	if w.Body.Len() > 0 {
		if got := w.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			o.t.Errorf("%s: 꼴 %q", path, got)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			o.t.Fatalf("%s: %v %s", path, err, w.Body)
		}
	}
	return w.Code, out, w
}

func codeForm(ask url.Values, code string) url.Values {
	v := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": ask["client_id"], "redirect_uri": ask["redirect_uri"], "code_verifier": {testVerifier}}
	if ask.Has("resource") {
		v["resource"] = ask["resource"]
	}
	return v
}

func refreshForm(token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {claudeID}}
}

func (o *oauth) exchange(form url.Values) tokenOut {
	o.t.Helper()
	st, out, w := o.send(pathToken, form)
	if st != 200 || out.Token == "" {
		o.t.Fatalf("토큰 %d %s", st, w.Body)
	}
	return out
}

func TestOAuth_안내_문서가_길과_할_수_있는_일을_말한다(t *testing.T) {
	o := newOAuth(t)
	read := func(path string) map[string]any {
		t.Helper()
		w := o.do(ask{method: "GET", path: path, change: func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }})
		out := map[string]any{}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%s: %d %v %s", path, w.Code, err, w.Body)
		}
		return out
	}
	list := func(v any) (out []string) {
		for _, x := range v.([]any) {
			out = append(out, x.(string))
		}
		return out
	}
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		doc := read(path)
		if doc["resource"] != testResource || !slices.Equal(list(doc["authorization_servers"]), []string{publicURL}) ||
			!slices.Equal(list(doc["scopes_supported"]), []string{"memory:read", "memory:write"}) || !slices.Equal(list(doc["bearer_methods_supported"]), []string{"header"}) {
			t.Errorf("%s: %v", path, doc)
		}
	}
	doc := read(cloudapi.PathServerInfo)
	for name, want := range map[string]any{"issuer": publicURL, "authorization_endpoint": publicURL + "/oauth/authorize", "token_endpoint": publicURL + "/oauth/token",
		"revocation_endpoint": publicURL + "/oauth/revoke", "client_id_metadata_document_supported": true, "authorization_response_iss_parameter_supported": true} {
		if doc[name] != want {
			t.Errorf("%s: %v, 바라는 것 %v", name, doc[name], want)
		}
	}
	for name, want := range map[string][]string{"response_types_supported": {"code"}, "grant_types_supported": {"authorization_code", "refresh_token"},
		"code_challenge_methods_supported": {"S256"}, "token_endpoint_auth_methods_supported": {"none"}, "revocation_endpoint_auth_methods_supported": {"none"},
		"scopes_supported": {"memory:read", "memory:write"}} {
		if got := list(doc[name]); !slices.Equal(got, want) {
			t.Errorf("%s: %v, 바라는 것 %v", name, got, want)
		}
	}
	if _, ok := doc["registration_endpoint"]; ok {
		t.Error("스스로 등록하는 길을 알린다")
	}
}

func TestOAuth_앱이_허락부터_갱신과_끊기까지_한다(t *testing.T) {
	for id, to := range map[string]string{claudeID: claudeReturn, claudeCodeID: "http://localhost:43210/callback"} {
		o := newOAuth(t)
		u := userWith(t, o.accounts, "하영", goodPassword)
		v := with(claudeAsks(), "client_id", id, "redirect_uri", to)
		out := o.exchange(codeForm(v, o.agreed(v, "하영", AccessRead)))
		if out.TokenType != "Bearer" || out.Life != 3600 || out.Refresh == "" || out.Scope != "memory:read" || out.Device != "" || out.Account != "" {
			t.Errorf("%s: %+v", id, out)
		}
		who, err := o.accounts.AuthenticateApp(out.Token)
		if err != nil || who.User != u.ID || who.Access != AccessRead {
			t.Errorf("%s: %+v %v", id, who, err)
		}
		// 앱의 토큰은 /v1을 지나지 못한다
		if w := o.do(ask{method: "GET", path: cloudapi.PathChanges, change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+out.Token) }}); w.Code != 401 {
			t.Errorf("%s: /v1 %d", id, w.Code)
		}
		if err := o.accounts.SetAccess(u.ID, who.Device, AccessWrite); err != nil {
			t.Fatal(err)
		}
		again := o.exchange(with(refreshForm(out.Refresh), "client_id", id, "resource", testResource, "scope", "memory:read"))
		if again.Refresh == out.Refresh || again.Scope != "memory:read memory:write" { // 요청이 아니라 지금의 권한이다
			t.Errorf("%s: %+v", id, again)
		}
		if st, _, w := o.send(pathRevoke, url.Values{"token": {again.Refresh}, "client_id": {id}, "token_type_hint": {"access_token"}}); st != 200 || w.Body.Len() != 0 {
			t.Errorf("%s: 끊기 %d %s", id, st, w.Body)
		}
		if _, err := o.accounts.AuthenticateApp(again.Token); err == nil {
			t.Errorf("%s: 끊은 뒤에 통한다", id)
		}
		if st, out, _ := o.send(pathToken, with(refreshForm(again.Refresh), "client_id", id)); st != 400 || out.Error != "invalid_grant" {
			t.Errorf("%s: 끊은 뒤의 갱신 %d %q", id, st, out.Error)
		}
	}
}

func TestOAuth_컴퓨터의_답에는_기기_토큰과_서버의_버전이_있다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	w := o.choosing(computerAsks(""), "하영")
	has(t, w.Body.String(), `name="name" value="노트북"`, `value="write" checked`, "orbit-mem", "이 컴퓨터")
	code := o.agreed(computerAsks(""), "하영", AccessWrite)
	_, _, raw := o.send(pathToken, codeForm(computerAsks(""), code))
	var out cloudapi.LoginOut
	if err := json.Unmarshal(raw.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	id, err := o.accounts.Authenticate(out.Token)
	if err != nil {
		t.Fatal(err)
	}
	want := cloudapi.LoginOut{Token: out.Token, TokenType: "Bearer", Scope: "memory:read memory:write", Device: id.Device, Name: "내 연결", Access: "write", Account: u.ID,
		Server: version.Version, Schema: memory.SchemaVersion, Contract: contractVersion}
	if out != want || id.Kind != KindDevice {
		t.Errorf("%+v, 바라는 것 %+v", out, want)
	}
	if strings.Contains(raw.Body.String(), "expires_in") || strings.Contains(raw.Body.String(), "refresh_token") {
		t.Errorf("만료나 갱신 토큰이 있다: %s", raw.Body)
	}
	if !strings.Contains(raw.Body.String(), `"name":"내 연결"`) { // 권하는 이름은 노트북이었고, 사람이 바꿨다
		t.Errorf("답에 이름이 없다: %s", raw.Body)
	}
	// 다시 로그인하면 보낸 device_name이 아니라 화면에 있던 앞의 이름이 남는다. 그때도 바꾸면 바꾼 이름이다
	again := with(computerAsks(out.Device), "device_name", "다른 이름")
	for _, typed := range []string{"", " 새 이름 "} {
		chosen := o.choosing(again, "하영")
		shown := regexp.MustCompile(`id="name" name="name" value="([^"]*)"`).FindStringSubmatch(chosen.Body.String())
		if len(shown) != 2 || html.UnescapeString(shown[1]) != "내 연결" {
			t.Fatalf("화면의 이름 %q", shown)
		}
		name := cmp.Or(typed, shown[1])
		back := o.sentBack(o.post(consentPath, nil, with(hidden(t, chosen), "decision", "connect", "name", name, "access", "write")), loginReturn)
		next := o.exchange(codeForm(again, back.Get("code")))
		if next.Device != out.Device || next.Name != strings.TrimSpace(name) {
			t.Errorf("다시 로그인한 답 %q %q, 바라는 이름 %q", next.Device, next.Name, strings.TrimSpace(name))
		}
		out.Token = next.Token
	}
	// 이름을 알리지 않았거나 쓸 수 없는 이름이면 사람이 적는다
	for _, name := range []string{"", strings.Repeat("가", 65), "a\x00b"} {
		has(t, o.choosing(with(computerAsks(""), "device_name", name), "하영").Body.String(), `name="name" value=""`)
	}
	if st, _, _ := o.send(pathRevoke, url.Values{"token": {out.Token}, "client_id": {cloudapi.LoginClient}}); st != 200 {
		t.Errorf("끊기 %d", st)
	}
	if _, err := o.accounts.Authenticate(out.Token); err == nil {
		t.Error("끊은 컴퓨터가 통한다")
	}
}

// 앱이나 돌아갈 주소를 믿을 수 없으면 사람을 어디로도 보내지 않는다. 화면에 그 주소도 내지 않는다.
func TestAuthorize_믿을_수_없는_앱과_주소로는_보내지_않는다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	good := hidden(t, o.choosing(claudeAsks(), "하영"))
	double := func(name, value string) url.Values {
		v := maps.Clone(claudeAsks())
		v[name] = append(slices.Clone(v[name]), value)
		return v
	}
	for what, v := range map[string]url.Values{
		"모르는 앱":        with(claudeAsks(), "client_id", "https://evil.example.com/client.json"),
		"앱 없음":         with(claudeAsks(), "client_id", ""),
		"앱이 둘":         double("client_id", claudeID),
		"다른 주소":        with(claudeAsks(), "redirect_uri", "https://evil.example.com/cb"),
		"주소 없음":        with(claudeAsks(), "redirect_uri", ""),
		"주소가 둘":        double("redirect_uri", "https://evil.example.com/cb"),
		"남의 앱의 주소":     with(claudeAsks(), "redirect_uri", "http://localhost:1/callback"),
		"주소에 붙인 것":     with(claudeAsks(), "redirect_uri", claudeReturn+"?x=1"),
		"자기 컴퓨터가 아닌 곳": with(computerAsks(""), "redirect_uri", "http://127.0.0.1:1@evil.example.com/callback"),
	} {
		posted := maps.Clone(good)
		for name := range claudeAsks() {
			delete(posted, name)
		}
		maps.Copy(posted, v)
		for how, w := range map[string]*httptest.ResponseRecorder{"GET": o.ask(v),
			"로그인": o.post(consentPath, nil, with(posted, "decision", "login", "user", "하영", "password", goodPassword)),
			"연결":  o.post(consentPath, nil, with(posted, "decision", "connect", "name", "앱", "access", "read")),
			"취소":  o.post(consentPath, nil, with(posted, "decision", "cancel"))} {
			wantPage(t, w, 400, "처리하지 못했습니다")
			if moved(w) || strings.Contains(w.Body.String(), "evil") {
				t.Errorf("%s, %s: 보내거나 주소를 보였다 %v", what, how, w.Header())
			}
		}
	}
	if w := o.get(consentPath+"?client_id=%zz", nil); w.Code != 400 || moved(w) {
		t.Errorf("깨진 질의: %d", w.Code)
	}
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM auth_codes`); n != 0 {
		t.Errorf("코드 %d", n)
	}
}

func TestAuthorize_앱_정보를_읽지_못한_앱은_나중에_다시_하라고_한다(t *testing.T) {
	o := newOAuth(t)
	WithApps(App{ID: otherApp, Name: "app.example.com", Metadata: true})(o.server)
	v := with(claudeAsks(), "client_id", otherApp, "redirect_uri", "https://app.example.com/cb")
	w := o.ask(v)
	wantPage(t, w, 503, "앱의 정보를 읽지 못했습니다")
	if moved(w) || w.Header().Get("Retry-After") != "60" {
		t.Errorf("%v", w.Header())
	}
	o.src.set(false, otherApp, "https://app.example.com/cb")
	o.clock.t = o.clock.t.Add(time.Minute)
	if w := o.ask(v); w.Code != 200 || !strings.Contains(w.Body.String(), "app.example.com") {
		t.Errorf("다시 물은 뒤 %d", w.Code)
	}
}

func TestAuthorize_그_밖의_잘못은_오류를_들고_돌아간다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	twice := func(v url.Values, name string) url.Values {
		v = maps.Clone(v)
		v[name] = append(slices.Clone(v[name]), v[name]...)
		return v
	}
	without := func(name string) url.Values { v := claudeAsks(); v.Del(name); return v }
	for what, x := range map[string]struct {
		v    url.Values
		want string
	}{
		"꼴 없음":      {without("response_type"), "invalid_request"},
		"다른 꼴":      {with(claudeAsks(), "response_type", "token"), "unsupported_response_type"},
		"확인값 없음":    {without("code_challenge"), "invalid_request"},
		"짧은 확인값":    {with(claudeAsks(), "code_challenge", "abc"), "invalid_request"},
		"확인값의 글자":   {with(claudeAsks(), "code_challenge", strings.Repeat("=", 43)), "invalid_request"},
		"방법 없음":     {without("code_challenge_method"), "invalid_request"}, // 비면 plain이라는 뜻이다
		"plain":     {with(claudeAsks(), "code_challenge_method", "plain"), "invalid_request"},
		"확인값이 둘":    {twice(claudeAsks(), "code_challenge"), "invalid_request"},
		"자원 없음":     {without("resource"), "invalid_target"},
		"다른 서버":     {with(claudeAsks(), "resource", "https://other.example.com/mcp"), "invalid_target"},
		"서버 자체":     {with(claudeAsks(), "resource", publicURL), "invalid_target"},
		"자원의 뒤":     {with(claudeAsks(), "resource", testResource+"/"), "invalid_target"},
		"자원의 질의":    {with(claudeAsks(), "resource", testResource+"?a"), "invalid_target"},
		"자원이 둘":     {twice(claudeAsks(), "resource"), "invalid_target"},
		"컴퓨터에 /mcp": {with(computerAsks(""), "resource", testResource), "invalid_target"},
	} {
		to, state := x.v.Get("redirect_uri"), x.v.Get("state")
		for how, w := range map[string]*httptest.ResponseRecorder{"GET": o.ask(x.v),
			"POST": o.post(consentPath, nil, with(x.v, "decision", "login", "user", "하영", "password", goodPassword))} {
			read := o.sentBack
			if how == "GET" {
				read = o.redirected
			}
			if back := read(w, to); back.Get("error") != x.want || back.Get("state") != state || back.Has("code") {
				t.Errorf("%s, %s: %v", what, how, back)
			}
		}
	}
	// state가 없었으면 돌려주지도 않고, 둘이면 어느 것도 믿지 않는다
	bad := with(without("state"), "response_type", "token")
	if back := o.redirected(o.ask(bad), claudeReturn); back.Has("state") {
		t.Errorf("%v", back)
	}
	if back := o.redirected(o.ask(twice(claudeAsks(), "state")), claudeReturn); back.Has("state") || back.Get("error") != "invalid_request" {
		t.Errorf("%v", back)
	}
	// 폼은 제어 문자와 깨진 글자를 그대로 나르지 못한다. 받으면 로그인한 요청과 늘 달라져 로그인을 끝없이 되풀이한다
	for _, state := range []string{"a\nb", "a\x00b", "a\xffb", "\x7f"} {
		if back := o.redirected(o.ask(with(claudeAsks(), "state", state)), claudeReturn); back.Has("state") || back.Get("error") != "invalid_request" {
			t.Errorf("%q: %v", state, back)
		}
	}
	// 대문자로 적거나 포트를 적은 같은 자원, 모르는 값은 받는다. 컴퓨터는 서버의 주소를 자원으로 보내도 된다
	for _, v := range []url.Values{with(claudeAsks(), "resource", "HTTPS://MEM.example.com:443/mcp"), with(claudeAsks(), "prompt", "consent"),
		with(claudeAsks(), "scope", "openid"), with(computerAsks(""), "resource", publicURL), with(computerAsks(""), "resource", publicURL+"/")} {
		if w := o.ask(v); w.Code != 200 {
			t.Errorf("%v: %d %s", v, w.Code, w.Header().Get("Location"))
		}
	}
}

// 잘못이 둘이어도 어느 것도 다른 것에 가려지지 않는다. 특히 device_name의 잘못은 지나치므로, 그것이 다른 값의 잘못을 숨기면
// 그 값만 조용히 빠진 요청이 된다.
func TestAuthorize_잘못된_값은_다른_잘못에_가려지지_않는다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	_, d := connect(t, o.accounts, u.ID, "노트북")
	whole := with(computerAsks(d.ID), "resource", publicURL, "scope", "memory:read")
	others := map[string][]string{"없음": nil, "깨진 이름": {"\x01"}, "둘인 이름": {"가", "나"}}
	for _, name := range slices.Concat(requestFields, loginFields) {
		if name == "device_name" {
			continue
		}
		for how, values := range map[string][]string{"제어 문자": {whole.Get(name) + "\x01"}, "줄바꿈": {"a\nb"}, "깨진 글자": {"a\xffb"}, "둘": {whole.Get(name), whole.Get(name)}} {
			for also, second := range others {
				v := maps.Clone(whole)
				v[name] = values
				if second != nil {
					v["device_name"] = second
				}
				what := name + ", " + how + ", " + also
				got, posted := o.ask(v), o.post(consentPath, nil, with(v, "decision", "login", "user", "하영", "password", goodPassword))
				if name == "client_id" || name == "redirect_uri" { // 이 둘이 틀리면 아무 데도 보내지 않는다
					if got.Code != 400 || posted.Code != 400 || moved(got) || moved(posted) {
						t.Errorf("%s: %d %d", what, got.Code, posted.Code)
					}
					continue
				}
				if got.Code != 303 || refreshes(posted.Header().Get("Refresh")) == "" {
					t.Errorf("%s: 거절하지 않았다 %d %d", what, got.Code, posted.Code)
					continue
				}
				want := "invalid_request"
				if name == "resource" && how == "둘" {
					want = "invalid_target"
				}
				for _, back := range []url.Values{o.redirected(got, loginReturn), o.sentBack(posted, loginReturn)} {
					if back.Get("error") != want || back.Has("state") != (name != "state") {
						t.Errorf("%s: %v", what, back)
					}
				}
			}
		}
	}
	// 이름은 권하는 것일 뿐이라 깨졌으면 없는 것과 같다. 둘이면 다른 값처럼 거절한다
	has(t, o.choosing(with(computerAsks(""), "device_name", "\x01"), "하영").Body.String(), `name="name" value=""`)
	if back := o.redirected(o.ask(withAll(whole, "device_name", "가", "나")), loginReturn); back.Get("error") != "invalid_request" {
		t.Errorf("%v", back)
	}
	// 자원이 둘인 것은 뒤에 다른 잘못이 있어도 자원의 잘못이다
	if back := o.redirected(o.ask(withAll(withAll(whole, "resource", publicURL, publicURL), "scope", "a", "b")), loginReturn); back.Get("error") != "invalid_target" {
		t.Errorf("%v", back)
	}
	// 앱에게 컴퓨터의 값은 모르는 값이다: 틀려도 요청의 잘못이 아니다
	for _, v := range []url.Values{with(claudeAsks(), "connection", "\x01", "device_name", "\x01"), withAll(claudeAsks(), "connection", "a", "b"), withAll(claudeAsks(), "device_name", "a", "b")} {
		if w := o.ask(v); w.Code != 200 || hidden(t, w).Has("connection") || hidden(t, w).Has("device_name") {
			t.Errorf("%v: %d %s", v, w.Code, w.Header().Get("Location"))
		}
	}
}

// withAll is v with every one of values under name.
func withAll(v url.Values, name string, values ...string) url.Values {
	v = maps.Clone(v)
	v[name] = values
	return v
}

func TestAuthorize_늘_로그인을_받고_브라우저에_로그인을_남기지_않는다(t *testing.T) {
	o := newOAuth(t)
	_, cookie := o.signedIn("하영")
	w := o.get(consentPath+"?"+claudeAsks().Encode(), cookie)
	has(t, w.Body.String(), `type="password"`, "Claude", "claude.ai")
	if strings.Contains(w.Body.String(), "하영") {
		t.Error("있던 로그인을 썼다")
	}
	form := hidden(t, w)
	for _, name := range []string{"user", "password"} { // 어느 쪽이 틀려도 같은 화면이다
		bad := with(form, "decision", "login", "user", "하영", "password", goodPassword)
		bad.Set(name, "틀린 것")
		w := o.post(consentPath, nil, bad)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "로그인하지 못했습니다") || hidden(t, w).Has("consent") {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	chosen := o.choosing(claudeAsks(), "하영")
	has(t, chosen.Body.String(), `value="read" checked`, `name="name" value="Claude"`)
	done := o.post(consentPath, nil, with(hidden(t, chosen), "decision", "connect", "name", "앱", "access", "read"))
	for _, w := range []*httptest.ResponseRecorder{w, chosen, done} {
		if len(w.Result().Cookies()) != 0 {
			t.Errorf("쿠키 %v", w.Result().Cookies())
		}
		if moved(w) && strings.Contains(w.Header().Get("Location")+w.Header().Get("Refresh")+w.Body.String(), sessionPrefix) {
			t.Error("허락 로그인이 넘어가는 답에 있다")
		}
	}
	// 허락 로그인을 목록의 쿠키로 넣어도 목록이 열리지 않는다
	token := hidden(t, o.choosing(claudeAsks(), "하영")).Get("consent")
	c := *cookie
	c.Value = token
	if w := o.get("/connections", &c); w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Errorf("목록 %d", w.Code)
	}
}

func TestAuthorize_취소하면_거절했다고_돌아간다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	chosen := hidden(t, o.choosing(claudeAsks(), "하영"))
	for what, form := range map[string]url.Values{"로그인 앞": hidden(t, o.ask(claudeAsks())), "고르기 앞": chosen} {
		back := o.sentBack(o.post(consentPath, nil, with(form, "decision", "cancel", "name", "", "access", "write")), claudeReturn)
		if back.Get("error") != "access_denied" || back.Get("state") != "st&te=1 +%" || back.Has("code") {
			t.Errorf("%s: %v", what, back)
		}
	}
	// 취소한 허락으로는 더 할 수 없다
	if w := o.post(consentPath, nil, with(chosen, "decision", "connect", "name", "앱", "access", "write")); w.Code != 403 || moved(w) {
		t.Errorf("취소한 뒤의 연결 %d %v", w.Code, w.Header())
	}
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM auth_codes`); n != 0 {
		t.Errorf("코드 %d", n)
	}
}

// 로그인하기 전의 취소는 누구나 얼마든지 보낼 수 있다: 하나뿐인 DB 연결을 쓰지 않는다.
func TestAuthorize_로그인하지_않은_취소는_DB를_기다리지_않는다(t *testing.T) {
	o := newOAuth(t)
	form := with(hidden(t, o.ask(claudeAsks())), "decision", "cancel")
	tx, err := o.accounts.db.Begin() // 하나뿐인 연결을 쥔다
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- o.post(consentPath, nil, form) }()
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
	if back := o.sentBack(w, claudeReturn); back.Get("error") != "access_denied" {
		t.Errorf("%v", back)
	}
}

// 로그인한 뒤 숨긴 칸을 하나라도 바꾸면 그 허락은 통하지 않는다.
func TestAuthorize_로그인한_요청과_다른_요청은_허락되지_않는다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	_, mine := connect(t, o.accounts, u.ID, "노트북")
	_, other := connect(t, o.accounts, u.ID, "다른 컴퓨터")
	agree := func(form url.Values, pairs ...string) *httptest.ResponseRecorder {
		return o.post(consentPath, nil, with(with(form, "decision", "connect", "name", "이름", "access", "write"), pairs...))
	}
	app := with(claudeAsks(), "client_id", claudeCodeID, "redirect_uri", "http://localhost:1000/callback")
	for _, x := range []struct {
		ask   url.Values
		pairs []string
	}{
		{app, []string{"redirect_uri", "http://localhost:1001/callback"}},
		{app, []string{"redirect_uri", "http://127.0.0.1:1000/callback"}},
		{app, []string{"code_challenge", challengeFor(strings.Repeat("e", 43))}},
		{app, []string{"state", "다른 것"}},
		{app, []string{"scope", ""}},
		{app, []string{"client_id", claudeID, "redirect_uri", claudeReturn}},
		{computerAsks(mine.ID), []string{"connection", other.ID}},
		{computerAsks(mine.ID), []string{"connection", ""}},
		{computerAsks(""), []string{"connection", mine.ID}},
	} {
		form := hidden(t, o.choosing(x.ask, "하영"))
		if w := agree(form, x.pairs...); w.Code != 403 || moved(w) || !strings.Contains(w.Body.String(), `type="password"`) {
			t.Errorf("%v: %d %v", x.pairs, w.Code, w.Header())
		}
		if back := o.sentBack(agree(form), x.ask.Get("redirect_uri")); back.Get("code") == "" {
			t.Errorf("바꾸지 않은 요청: %v", back)
		}
		if w := agree(form); w.Code != 403 { // 한 번뿐이다
			t.Errorf("두 번째 허락: %d", w.Code)
		}
	}
	if w := agree(hidden(t, o.ask(app))); w.Code != 403 {
		t.Errorf("로그인 없는 허락: %d", w.Code)
	}
}

func TestAuthorize_고르는_사이에_끝난_로그인은_다시_로그인으로_이어진다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	form := hidden(t, o.choosing(claudeAsks(), "하영"))
	o.clock.t = o.clock.t.Add(10 * time.Minute)
	w := o.post(consentPath, nil, with(form, "decision", "connect", "name", "앱", "access", "read"))
	has(t, w.Body.String(), "로그인이 끝났습니다", `type="password"`)
	next := hidden(t, w)
	if w.Code != 403 || next.Has("consent") {
		t.Errorf("%d %v", w.Code, next)
	}
	w = o.post(consentPath, nil, with(next, "decision", "login", "user", "하영", "password", goodPassword))
	w = o.post(consentPath, nil, with(hidden(t, w), "decision", "connect", "name", "앱", "access", "read"))
	if back := o.sentBack(w, claudeReturn); back.Get("code") == "" || back.Get("state") != "st&te=1 +%" {
		t.Errorf("%v", back)
	}
}

func TestAuthorize_이름이_틀리면_고른_것을_두고_다시_묻는다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	form := hidden(t, o.choosing(claudeAsks(), "하영"))
	w := o.post(consentPath, nil, with(form, "decision", "connect", "name", strings.Repeat("가", 65), "access", "write"))
	has(t, w.Body.String(), `value="write" checked`, strings.Repeat("가", 65), `aria-invalid="true"`)
	if w.Code != 422 {
		t.Errorf("%d", w.Code)
	}
	for what, pairs := range map[string][]string{"모르는 권한": {"decision", "connect", "name", "앱", "access", "admin"}, "권한 없음": {"decision", "connect", "name", "앱"},
		"모르는 버튼": {"decision", "yes", "name", "앱", "access", "read"}, "버튼 없음": {"name", "앱", "access", "read"}} {
		if w := o.post(consentPath, nil, with(form, pairs...)); w.Code != 400 || moved(w) {
			t.Errorf("%s: %d", what, w.Code)
		}
	}
	// 거절은 허락을 쓰지 않았다
	if back := o.sentBack(o.post(consentPath, nil, with(hidden(t, w), "decision", "connect", "name", "앱", "access", "write")), claudeReturn); back.Get("code") == "" {
		t.Errorf("%v", back)
	}
}

func TestAuthorize_다시_로그인하는_컴퓨터는_있던_이름과_권한에서_시작한다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	_, d := connect(t, o.accounts, u.ID, "거실 컴퓨터")
	has(t, o.choosing(computerAsks(d.ID), "하영").Body.String(), `name="name" value="거실 컴퓨터"`, `value="write" checked`)
	if err := o.accounts.SetAccess(u.ID, d.ID, AccessRead); err != nil {
		t.Fatal(err)
	}
	has(t, o.choosing(computerAsks(d.ID), "하영").Body.String(), `value="read" checked`)
	if err := o.accounts.SetAccess(u.ID, d.ID, AccessWrite); err != nil {
		t.Fatal(err)
	}
	if err := o.accounts.Revoke(u.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	has(t, o.choosing(computerAsks(d.ID), "하영").Body.String(), `name="name" value="거실 컴퓨터"`, `value="read" checked`) // 끊긴 것은 읽기에서 시작한다
	ask := computerAsks(d.ID)
	if out := o.exchange(codeForm(ask, o.agreed(ask, "하영", AccessWrite))); out.Device != d.ID || out.Access != "write" {
		t.Errorf("%+v", out)
	}
	// 남의 것과 없는 것은 똑같이 거절한다. 로그인하기 전에는 답이 같다
	other := addUser(t, o.accounts, "민")
	_, theirs := connect(t, o.accounts, other.ID, "민의 컴퓨터")
	var said []string
	for _, id := range []string{theirs.ID, "d-none"} {
		w := o.ask(computerAsks(id))
		if w.Code != 200 {
			t.Errorf("로그인 앞 %d", w.Code)
		}
		w = o.post(consentPath, nil, with(hidden(t, w), "decision", "login", "user", "하영", "password", goodPassword))
		back := o.sentBack(w, loginReturn)
		if back.Get("error") != "access_denied" || back.Get("state") != "s1" {
			t.Errorf("%v", back)
		}
		has(t, w.Body.String(), "연결하지 못했습니다") // 취소한 사람은 없다
		said = append(said, w.Header().Get("Refresh")+w.Body.String())
	}
	if said[0] != said[1] {
		t.Errorf("답이 다르다: %v", said)
	}
	// 앱이 보낸 connection은 모르는 값이라 무시한다
	app := with(claudeAsks(), "connection", d.ID)
	if out := o.exchange(codeForm(app, o.agreed(app, "하영", AccessRead))); out.Refresh == "" {
		t.Errorf("%+v", out)
	}
	if got := connection(t, o.accounts, u, d); got != "write" {
		t.Errorf("앱이 컴퓨터의 연결을 바꿨다: %s", got)
	}
}

// 폼의 답은 303이 아니라 스스로 넘어가는 화면이다. 브라우저가 폼의 답이 넘기는 곳을 form-action으로 막지 않게 하려는 것이다.
func TestAuthorize_끝난_폼은_돌아갈_주소로_넘어가는_화면으로_답한다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	// 등록한 주소에 있을 수 있는, 머리글과 HTML에서 다른 뜻이 있는 글자
	const odd = `https://app.example.com/it's/(a);b,c?x='1';url=//evil.example.com/&y=%22%20&z=%zz&amp;q=&quot;`
	app, err := ParseAppID("odd-app=" + odd)
	if err != nil {
		t.Fatal(err)
	}
	WithApps(app)(o.server)
	for _, state := range []string{"", `"><script>alert(1)</script>`, `'; url=https://evil.example.com/`, "0;url='x'", " 앞뒤 빈칸 ", "기억\u2028\u00a0é", "%0d%0aSet-Cookie: a=b", "a;b,c&code=x#y", `\`} {
		for _, x := range []struct {
			ask url.Values
			to  string
		}{
			{with(claudeAsks(), "state", state), claudeReturn + "?"},
			{with(claudeAsks(), "state", state, "client_id", "odd-app", "redirect_uri", odd), odd + "&"},
		} {
			first, chosen := hidden(t, o.ask(x.ask)), hidden(t, o.choosing(x.ask, "하영"))
			for _, end := range []struct {
				form          url.Values
				title         string
				code, refusal string
			}{
				{with(first, "decision", "cancel"), "연결을 취소했습니다", "", "access_denied"},
				{with(first, "decision", "login", "response_type", "token"), "연결하지 못했습니다", "", "unsupported_response_type"},
				{with(chosen, "decision", "connect", "name", "앱", "access", "read"), "연결을 허용했습니다", authCodePrefix, ""},
			} {
				w := o.post(consentPath, nil, end.form)
				where := movesTo(t, w)
				has(t, w.Body.String(), "<h1>"+end.title+"</h1>", "창을 닫")
				if strings.ContainsFunc(w.Header().Get("Refresh"), func(r rune) bool { return r < ' ' || r > '~' }) || strings.Contains(w.Body.String(), "<script") {
					t.Errorf("%q: 머리글 %q\n%s", state, w.Header().Get("Refresh"), w.Body)
				}
				rest, ok := strings.CutPrefix(where, x.to)
				back, err := url.ParseQuery(rest)
				if !ok || err != nil || back.Encode() != rest {
					t.Fatalf("%q: %q, 바라는 앞부분 %q %v", state, where, x.to, err)
				}
				if back.Get("state") != state || back.Has("state") != (state != "") || back.Get("iss") != publicURL || back.Get("error") != end.refusal ||
					!strings.HasPrefix(back.Get("code"), end.code) || back.Has("code") != (end.code != "") {
					t.Errorf("%q, %s: %v", state, end.title, back)
				}
			}
		}
	}
}

func TestAuthorize_넘어가는_화면은_브라우저의_언어로_말한다(t *testing.T) {
	o := newOAuth(t)
	w := o.do(ask{method: "POST", path: consentPath, form: with(claudeAsks(), "decision", "cancel"), change: func(r *http.Request) { r.Header.Set("Accept-Language", "en") }})
	movesTo(t, w)
	has(t, w.Body.String(), `lang="en"`, "You cancelled", "close this window", "Back to the app")
}

// 앱이 될 수 없는 돌아갈 주소(goodReturn)는 등록되어 있어도 화면을 내기 전에 막는다.
func TestAuthorize_쓸_수_없는_주소로는_화면을_내지_않는다(t *testing.T) {
	o := newOAuth(t)
	for _, to := range []string{"javascript:alert(1)", "http://app.example.com/cb", "cursor://app/cb", "https://app.example.com/기억"} {
		WithApps(App{ID: "raw", Name: "raw", Redirects: []string{to}})(o.server)
		v := with(claudeAsks(), "client_id", "raw", "redirect_uri", to)
		for how, w := range map[string]*httptest.ResponseRecorder{"GET": o.ask(v), "취소": o.post(consentPath, nil, with(v, "decision", "cancel")),
			"오류": o.ask(with(v, "response_type", "token"))} {
			wantPage(t, w, 400, "돌아갈 주소")
			if moved(w) || strings.Contains(w.Body.String(), "<form") {
				t.Errorf("%q, %s: %v\n%s", to, how, w.Header(), w.Body)
			}
		}
	}
}

// 이 컴퓨터로 돌아가는 연결은 앱이 누구인지 주소로 알 수 없다. 사람이 시작한 것인지 스스로 보게 한다.
func TestAuthorize_이_컴퓨터로_돌아가는_연결에만_직접_시작했는지_보라고_한다(t *testing.T) {
	const advice = `<p class="notice">직접 시작한 연결이 아니면 취소해 주세요.</p>`
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	WithApps(App{ID: "own", Name: "own", Redirects: []string{"https://localhost:1/cb"}})(o.server)
	code := with(claudeAsks(), "client_id", claudeCodeID, "redirect_uri", "http://localhost:43210/callback")
	for what, x := range map[string]struct {
		ask  url.Values
		want int
	}{"컴퓨터": {computerAsks(""), 1}, "Claude Code": {code, 1}, "https로 듣는 앱": {with(claudeAsks(), "client_id", "own", "redirect_uri", "https://localhost:1/cb"), 1}, "claude.ai": {claudeAsks(), 0}} {
		first := o.ask(x.ask)
		chosen := o.choosing(x.ask, "하영")
		for step, w := range map[string]*httptest.ResponseRecorder{"로그인": first, "고르기": chosen,
			"틀린 로그인": o.post(consentPath, nil, with(hidden(t, first), "decision", "login", "user", "하영", "password", "틀린 것")),
			"틀린 이름":  o.post(consentPath, nil, with(hidden(t, chosen), "decision", "connect", "name", "", "access", "read"))} {
			if got := strings.Count(w.Body.String(), advice); got != x.want || strings.Count(w.Body.String(), "직접 시작한") != x.want {
				t.Errorf("%s, %s: %d번\n%s", what, step, got, w.Body)
			}
		}
	}
}

// "이 컴퓨터"만으로는 무엇이 듣는지 모른다. MCP의 보안 고려 사항대로 주소의 이름도 보인다.
func TestAuthorize_이_컴퓨터로_돌아가면_그_주소의_이름도_보인다(t *testing.T) {
	o := newOAuth(t)
	for to, name := range map[string]string{"http://127.0.0.1:53123/callback": "127.0.0.1", "http://localhost/callback": "localhost", "http://[::1]:53123/callback": "[::1]", "https://localhost:1/cb": "localhost"} {
		WithApps(App{ID: "own", Name: "own", Redirects: []string{to}})(o.server)
		for lang, want := range map[string]string{"ko": "이 컴퓨터(", "en": "this computer ("} {
			w := o.do(ask{method: "GET", path: consentPath + "?" + with(claudeAsks(), "client_id", "own", "redirect_uri", to).Encode(), lang: lang})
			has(t, w.Body.String(), "<strong>"+want+name+")</strong>")
		}
	}
	if w := o.ask(claudeAsks()); !strings.Contains(w.Body.String(), "<strong>claude.ai</strong>") {
		t.Errorf("사이트의 이름이 바뀌었다:\n%s", w.Body)
	}
}

func TestAuthorize_다른_사이트에서_온_허락과_주소로_온_값은_받지_않는다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	form := with(hidden(t, o.choosing(claudeAsks(), "하영")), "decision", "connect", "name", "앱", "access", "write")
	for _, change := range map[string]func(r *http.Request){
		"다른 사이트": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"옛 브라우저": func(r *http.Request) {
			r.Header.Del("Sec-Fetch-Site")
			r.Header.Set("Origin", "https://evil.example.com")
		}} {
		w := o.do(ask{method: "POST", path: consentPath, form: form, change: change})
		wantPage(t, w, 403, "다른 사이트")
	}
	w := o.post(consentPath+"?"+form.Encode(), nil, url.Values{"decision": {"connect"}})
	if w.Code != 400 || w.Header().Get("Location") != "" {
		t.Errorf("주소로 온 값: %d", w.Code)
	}
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM auth_codes`); n != 0 {
		t.Errorf("코드 %d", n)
	}
}

func TestToken_거절은_정해진_이름만_말한다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	code := o.agreed(claudeAsks(), "하영", AccessRead)
	good := codeForm(claudeAsks(), code)
	live := o.exchange(codeForm(claudeAsks(), o.agreed(claudeAsks(), "하영", AccessRead)))
	device, _ := connect(t, o.accounts, u.ID, "노트북")
	without := func(v url.Values, name string) url.Values { v = maps.Clone(v); v.Del(name); return v }
	twice := func(v url.Values, name string) url.Values {
		v = maps.Clone(v)
		v[name] = append(slices.Clone(v[name]), v[name]...)
		return v
	}
	before := rowsOf(t, o.accounts.db, nil)
	for what, x := range map[string]struct {
		path string
		form url.Values
		want string
	}{
		"종류 없음":         {pathToken, without(good, "grant_type"), "invalid_request"},
		"다른 종류":         {pathToken, with(good, "grant_type", "client_credentials"), "unsupported_grant_type"},
		"비밀번호 종류":       {pathToken, with(good, "grant_type", "password"), "unsupported_grant_type"},
		"앱 없음":          {pathToken, without(good, "client_id"), "invalid_request"},
		"모르는 앱":         {pathToken, with(good, "client_id", "https://evil.example.com/a"), "invalid_client"},
		"코드가 둘":         {pathToken, twice(good, "code"), "invalid_request"},
		"모르는 값이 둘":      {pathToken, twice(with(good, "x", "1"), "x"), "invalid_request"},
		"코드 없음":         {pathToken, without(good, "code"), "invalid_request"},
		"검증값 없음":        {pathToken, without(good, "code_verifier"), "invalid_request"},
		"틀린 코드":         {pathToken, with(good, "code", "omc_x"), "invalid_grant"},
		"틀린 검증값":        {pathToken, with(good, "code_verifier", strings.Repeat("a", 43)), "invalid_grant"},
		"다른 앱의 코드":      {pathToken, with(good, "client_id", claudeCodeID), "invalid_grant"},
		"다른 돌아갈 주소":     {pathToken, with(good, "redirect_uri", claudeReturn+"/"), "invalid_grant"},
		"다른 서버용":        {pathToken, with(good, "resource", "https://other.example.com/mcp"), "invalid_target"},
		"갱신 토큰 없음":      {pathToken, without(refreshForm("x"), "refresh_token"), "invalid_request"},
		"틀린 갱신 토큰":      {pathToken, refreshForm("omr_x"), "invalid_grant"},
		"접속 토큰으로 갱신":    {pathToken, refreshForm(live.Token), "invalid_grant"},
		"기기 토큰으로 갱신":    {pathToken, with(refreshForm(device), "client_id", cloudapi.LoginClient), "invalid_grant"},
		"다른 앱의 갱신":      {pathToken, with(refreshForm(live.Refresh), "client_id", claudeCodeID), "invalid_grant"},
		"다른 서버용 갱신":     {pathToken, with(refreshForm(live.Refresh), "resource", "https://other.example.com/mcp"), "invalid_target"},
		"끊기: 토큰 없음":     {pathRevoke, url.Values{"client_id": {claudeID}}, "invalid_request"},
		"끊기: 앱 없음":      {pathRevoke, url.Values{"token": {live.Refresh}}, "invalid_request"},
		"끊기: 모르는 앱":     {pathRevoke, url.Values{"token": {live.Refresh}, "client_id": {"x"}}, "invalid_client"},
		"끊기: 다른 앱의 토큰":  {pathRevoke, url.Values{"token": {live.Refresh}, "client_id": {claudeCodeID}}, "invalid_grant"},
		"끊기: 코드로 연결한 것": {pathRevoke, url.Values{"token": {device}, "client_id": {claudeID}}, "invalid_grant"},
	} {
		st, out, w := o.send(x.path, x.form)
		if st != 400 || out.Error != x.want || out.Token != "" || out.Refresh != "" {
			t.Errorf("%s: %d %s, 바라는 것 %s", what, st, w.Body, x.want)
		}
	}
	if st, _, _ := o.send(pathRevoke, url.Values{"token": {"omr_x"}, "client_id": {claudeID}}); st != 200 {
		t.Errorf("없는 토큰 끊기 %d", st)
	}
	sameRows(t, "거절", before, rowsOf(t, o.accounts.db, nil))
	o.exchange(good) // 거절한 요청들은 코드를 쓰지 않았다
}

func TestToken_폼_본문만_받고_주소마다_횟수를_센다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	form := codeForm(claudeAsks(), o.agreed(claudeAsks(), "하영", AccessRead))
	send := func(path, kind, body, from string) (int, string) {
		t.Helper()
		w := o.do(ask{method: "POST", path: path, change: func(r *http.Request) {
			r.Body = http.NoBody
			if body != "" {
				r.Body = httptest.NewRequest("POST", "/", strings.NewReader(body)).Body
			}
			r.Header.Set("Content-Type", kind)
			r.Header.Set("Sec-Fetch-Site", "cross-site") // 앱은 화면이 아니다: 다른 사이트 검사를 하지 않는다
			r.Header.Set("Origin", "https://claude.ai")
			if from != "" {
				r.RemoteAddr = from + ":1"
			}
		}})
		var out struct{ Error string }
		if w.Body.Len() > 0 && json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Errorf("JSON이 아니다: %s", w.Body)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("머리글 %v", w.Header())
		}
		return w.Code, out.Error
	}
	const formKind = "application/x-www-form-urlencoded"
	asJSON, _ := json.Marshal(map[string]string{"grant_type": "authorization_code", "code": form.Get("code")})
	for what, x := range map[string]struct {
		path, kind, body string
		status           int
	}{
		"JSON":    {pathToken, "application/json", string(asJSON), 400},
		"주소의 값":   {pathToken + "?" + form.Encode(), formKind, "", 400},
		"큰 본문":    {pathToken, formKind, "a=" + strings.Repeat("a", 64<<10), 413},
		"깨진 본문":   {pathToken, formKind, "a=%zz", 400},
		"끊기의 큰 것": {pathRevoke, formKind, "a=" + strings.Repeat("a", 64<<10), 413},
	} {
		if st, name := send(x.path, x.kind, x.body, ""); st != x.status || name != "invalid_request" {
			t.Errorf("%s: %d %q", what, st, name)
		}
	}
	if w := o.get(pathToken+"?"+form.Encode(), nil); w.Code != 405 {
		t.Errorf("GET %d", w.Code)
	}
	if st, _ := send(pathToken, formKind+"; charset=utf-8", form.Encode(), ""); st != 200 {
		t.Errorf("폼 %d", st)
	}
	for i := range tokensPerMinute {
		if st, _ := send([]string{pathToken, pathRevoke}[i%2], formKind, "a=1", "198.51.100.7"); st != 400 {
			t.Fatalf("%d번째 %d", i+1, st)
		}
	}
	w := o.do(ask{method: "POST", path: pathToken, form: url.Values{}, change: func(r *http.Request) { r.RemoteAddr = "198.51.100.7:1" }})
	if w.Code != 429 || w.Header().Get("Retry-After") != "60" {
		t.Errorf("너무 많은 요청 %d", w.Code)
	}
	if st, _ := send(pathToken, formKind, "a=1", "198.51.100.8"); st != 400 {
		t.Errorf("다른 주소 %d", st)
	}
	o.clock.t = o.clock.t.Add(time.Minute)
	if st, _ := send(pathToken, formKind, "a=1", "198.51.100.7"); st != 400 {
		t.Errorf("1분 뒤 %d", st)
	}
}

// 기준 19의 이 부분: 허락부터 끊기까지 하고, 틀린 것도 보낸 뒤의 기록과 DB.
func TestOAuth_비밀값이_기록과_DB에_없다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	chosen := o.choosing(claudeAsks(), "하영")
	code := o.agreed(claudeAsks(), "하영", AccessWrite)
	first := o.exchange(codeForm(claudeAsks(), code))
	next := o.exchange(refreshForm(first.Refresh))
	login := o.agreed(computerAsks(""), "하영", AccessRead)
	computer := o.exchange(codeForm(computerAsks(""), login))
	o.send(pathToken, codeForm(claudeAsks(), code)) // 두 번 쓴 코드
	o.send(pathToken, refreshForm(next.Refresh))
	o.send(pathRevoke, url.Values{"token": {computer.Token}, "client_id": {cloudapi.LoginClient}})
	db := strings.Join(slices.Collect(maps.Values(o.rows())), "\n")
	logged := o.log.String()
	if !strings.Contains(logged, "POST /oauth/token 200 "+computer.Device) || !strings.Contains(logged, "GET /oauth/authorize 200") {
		t.Errorf("기록에 길과 연결이 없다:\n%s", logged)
	}
	for _, s := range []string{goodPassword, testVerifier, code, login, first.Token, first.Refresh, next.Token, next.Refresh, computer.Token, hidden(t, chosen).Get("consent")} {
		if s == "" || strings.Contains(logged, s) || strings.Contains(db, s) {
			t.Error("비밀값이 비었거나 기록이나 DB에 있다")
		}
	}
	for _, s := range []string{"st&te=1", url.QueryEscape("st&te=1"), "client_id", claudeReturn, loginReturn} {
		if strings.Contains(logged, s) {
			t.Errorf("요청의 값 %q가 기록에 있다", s)
		}
	}
}

// 끊은 컴퓨터는 연결되어 있지 않아 connection을 말하지 못한다. 앞의 것을 말하면 이을 수 있는 것만 잇고, 아니면 말없이 새 연결이다.
func TestAuthorize_끊었던_컴퓨터는_앞의_연결로_돌아온다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	_, ended := connect(t, o.accounts, u.ID, "거실 컴퓨터")
	_, live := connect(t, o.accounts, u.ID, "노트북")
	if err := o.accounts.Revoke(u.ID, ended.ID); err != nil {
		t.Fatal(err)
	}
	other := addUser(t, o.accounts, "민")
	_, theirs := connect(t, o.accounts, other.ID, "민의 컴퓨터")
	// 이름은 컴퓨터가 정해 보낸다: 앞의 이름을 알고 있고, 사람이 새로 준 이름일 수도 있다
	has(t, o.choosing(with(computerAsks(""), "previous", ended.ID), "하영").Body.String(), `name="name" value="노트북"`)
	for what, c := range map[string]struct {
		was  string
		same bool
	}{"끊긴 것": {ended.ID, true}, "모르는 것": {"d-0123456789ab", true}, "이어진 것": {live.ID, false}, "남의 것": {theirs.ID, false}} {
		ask := with(computerAsks(""), "previous", c.was)
		if out := o.exchange(codeForm(ask, o.agreed(ask, "하영", AccessWrite))); (out.Device == c.was) != c.same || out.Access != "write" {
			t.Errorf("%s: %+v", what, out)
		}
	}
	if got := connection(t, o.accounts, u, live); got != "write" {
		t.Errorf("이어진 연결이 %s", got)
	}
	// 앱은 컴퓨터의 연결을 잇지 못한다
	if err := o.accounts.Revoke(u.ID, ended.ID); err != nil {
		t.Fatal(err)
	}
	app := with(claudeAsks(), "previous", ended.ID)
	if out := o.exchange(codeForm(app, o.agreed(app, "하영", AccessRead))); out.Refresh == "" || connection(t, o.accounts, u, ended) != "끊음" {
		t.Errorf("%+v", out)
	}
}

// 옛 사본으로 되살린 서버는 그 뒤에 이은 기기를 모른다. 허락만 하고 만 것은 기기로 남지 않는다.
func TestAuthorize_모르는_앞_연결은_코드를_쓸_때_기기가_된다(t *testing.T) {
	o := newOAuth(t)
	u := userWith(t, o.accounts, "하영", goodPassword)
	const was = "d-0123456789ab"
	ask := with(computerAsks(""), "previous", was)
	code, other := o.agreed(ask, "하영", AccessWrite), o.agreed(ask, "하영", AccessWrite)
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM devices`); n != 0 {
		t.Errorf("쓰지 않은 허락이 기기 %d개로 남았다", n)
	}
	if out := o.exchange(codeForm(ask, code)); out.Device != was || out.Access != "write" {
		t.Errorf("%+v", out)
	}
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM audit WHERE what='device.added' AND user_id=?`, u.ID); n != 1 {
		t.Errorf("더한 기록 %d", n)
	}
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM audit WHERE what='device.renewed'`); n != 0 {
		t.Errorf("새 기기를 다시 이었다고 적었다: %d", n)
	}
	// 그사이 이어진 기기를 먼저 받아 둔 다른 허락이 밀어내지 못한다
	if st, _, w := o.send(pathToken, codeForm(ask, other)); st == 200 {
		t.Errorf("%s", w.Body)
	}
	if got := connection(t, o.accounts, u, Device{ID: was}); got != "write" {
		t.Errorf("이어진 연결이 %s", got)
	}
	// 연결 코드로 먼저 이어진 것도 같다
	const coded = "d-0123456789ac"
	ask = with(computerAsks(""), "previous", coded)
	other = o.agreed(ask, "하영", AccessRead)
	if _, d, err := o.accounts.ConnectAgain(newCode(t, o.accounts, u.ID), "노트북", coded); err != nil || d.ID != coded {
		t.Fatalf("%+v %v", d, err)
	}
	if st, _, w := o.send(pathToken, codeForm(ask, other)); st == 200 || connection(t, o.accounts, u, Device{ID: coded}) != "write" {
		t.Errorf("%s", w.Body)
	}
}
