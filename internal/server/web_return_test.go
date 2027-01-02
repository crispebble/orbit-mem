package server

import (
	"errors"
	"fmt"
	"html"
	"html/template"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// memoryCSP는 기억 화면의 보안 설정이다. 이 둘만 더한다.
const memoryCSP = strictCSP + "; script-src 'self'; connect-src 'self'"

// badReturns are what a login must not send anyone to.
var badReturns = []string{"", "/", "//evil.example", "///evil.example", "https://evil.example", "https://evil.example/memories", "//evil.example/memories", `/\evil`, `\\evil`,
	"/%2f%2fevil.example", "%2f%2f", "%2f%2fevil.example", "/memories%2f..%2f..", "/memories/../connections", "/memories/", "//memories", "memories", "javascript:alert(1)",
	"/connections", "/users", "/logout", "/style.css", "/nowhere", "/memories/x", "/memories/m-1/x", "/memories/m-%2f", "/memories/m-1%0d%0aSet-Cookie:x", "/memories\r\nX: y",
	"http:/memories", "http:memories", "https://user@evil.example/memories", "/graph.json", "/changes/x/m-1", "/changes/l-0123456789ab", "%zz", "/memories?%zz;in=\x00" + "\x7f"}

func TestReturnTo_아는_화면의_주소만_새로_만들어_준다(t *testing.T) {
	s := &Server{memoryPaths: map[string]bool{"/memories": true, "/memories/{id}": true, "/changes": true, "/changes/{change}/{id}": true}}
	for _, raw := range badReturns {
		if got := s.returnTo(raw); got != "" {
			t.Errorf("%q: %q", raw, got)
		}
	}
	for raw, want := range map[string]string{
		"/changes?type=saved&from=web&split=m-0123456789ab&kind=rule":    "/changes?from=web&split=m-0123456789ab&type=saved",
		"/changes?type=x&from=a%20b&split=x":                             "/changes",
		"/memories":                                                      "/memories",
		"/memories#menu":                                                 "/memories",
		"/memories/m-0123456789ab":                                       "/memories/m-0123456789ab",
		"/memories?in=3fa2c1":                                            "/memories?in=3fa2c1",
		"/memories?in=3FA2C1":                                            "/memories",
		"/memories?in=3fa2c1x":                                           "/memories",
		"/memories?in=//evil&in=3fa2c1":                                  "/memories",
		"/memories?q=비밀말&in=3fa2c1&kind=rule":                            "/memories?in=3fa2c1",
		"/memories?q=%EB%B9%84%EB%B0%80":                                 "/memories",
		"/changes/l-0123456789ab/m-1":                                    "/changes/l-0123456789ab/m-1",
		"/changes?through=l-0123456789ab&after=x":                        "/changes?through=l-0123456789ab",
		"/changes?notice=ended&next=//evil.example":                      "/changes",
		"/changes?after=l-0123456789ab&through=l-ffffffffffff&in=3fa2c1": "/changes?after=l-0123456789ab&in=3fa2c1&through=l-ffffffffffff",
		"/changes?open=l-0123456789ab&done=undo&at=l-0123456789ab":       "/changes?open=l-0123456789ab",
		"/changes?open=x&passed=l-0123456789ab&seen=x":                   "/changes",
		"/graph": "", // 이 서버에 아직 없는 화면이다
	} {
		if got := s.returnTo(raw); got != want {
			t.Errorf("%q: %q, 바라는 것 %q", raw, got, want)
		}
	}
}

// 긴 주소를 폼에 실으면 로그인의 본문이 maxForm을 넘어 로그인까지 막힌다.
func TestLogin_긴_돌아올_주소는_버리고_로그인은_된다(t *testing.T) {
	long := func(n int) string { return "/memories/m-" + strings.Repeat("a", n-len("/memories/m-")) }
	s := &Server{memoryPaths: map[string]bool{"/memories": true, "/memories/{id}": true}}
	for n, want := range map[int]string{512: long(512), 513: "", 70000: ""} {
		if got := s.returnTo(long(n)); got != want {
			t.Errorf("%d바이트: %d바이트를 줬다", n, len(got))
		}
	}
	p := newPages(t, publicURL)
	p.server.memoryPaths = s.memoryPaths
	userWith(t, p.accounts, "하영", goodPassword)
	page := p.get("/login?next="+long(70000), nil)
	w := p.post("/login", nil, url.Values{"user": {"하영"}, "password": {goodPassword}, "next": {nextOf(page)}})
	if location(w) != "303 /connections" {
		t.Errorf("로그인 %s", location(w))
	}
}

func TestMemories_로그인이_없으면_로그인으로_가고_스크립트에는_401이다(t *testing.T) {
	p := newPages(t, publicURL)
	userWith(t, p.accounts, "하영", goodPassword)
	dead := &http.Cookie{Name: "__Host-orbit", Value: "ended-login"}
	for _, c := range []struct {
		at     string
		cookie *http.Cookie
		want   string
	}{
		{"/memories", nil, "/login?next=%2Fmemories"},
		{"/memories", dead, "/login?next=%2Fmemories&notice=ended"},
		{"/memories?in=3fa2c1&q=비밀말", nil, "/login?next=%2Fmemories%3Fin%3D3fa2c1"},
		{"/connections", nil, "/login"},
		{"/connections", dead, "/login?notice=ended"},
	} {
		if w := p.get(c.at, c.cookie); location(w) != "303 "+c.want {
			t.Errorf("%s: %s, 바라는 것 %s", c.at, location(w), c.want)
		}
	}
	n := 0
	for _, rt := range pageRoutes(p.server) {
		if rt.need != needWeb && rt.need != needMemory {
			continue
		}
		n++
		method, at := pathOf(rt.pattern, "d-1")
		for name, c := range map[string]*http.Cookie{"없음": nil, "끝남": dead} {
			w := p.do(ask{method: method, path: at, cookie: c, change: func(r *http.Request) { r.Header.Set("Orbit-Script", "1") }})
			if w.Code != 401 || w.Body.Len() != 0 || w.Header().Get("Location") != "" {
				t.Errorf("%s, 로그인 %s: %s %q", rt.pattern, name, location(w), w.Body)
			}
			wantHeaders(t, w)
		}
	}
	if n < 20 {
		t.Errorf("확인한 길이 %d개뿐이다", n)
	}
	// 로그인이 있으면 스크립트도 같은 화면을 받는다
	w := p.do(ask{method: "GET", path: "/memories", cookie: p.login("하영", goodPassword), change: func(r *http.Request) { r.Header.Set("Orbit-Script", "1") }})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<h1") {
		t.Errorf("%d", w.Code)
	}
}

func nextOf(w *httptest.ResponseRecorder) string {
	m := regexp.MustCompile(`name="next" value="([^"]*)"`).FindStringSubmatch(w.Body.String())
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

func TestLogin_보던_기억_화면으로_돌아가고_모르는_주소는_첫_화면이다(t *testing.T) {
	p := newPages(t, publicURL)
	userWith(t, p.accounts, "하영", goodPassword)
	form := func(next string) url.Values {
		return url.Values{"user": {"하영"}, "password": {goodPassword}, "next": {next}}
	}
	const first = "/connections" // 기억도 연결도 없는 계정
	for _, bad := range badReturns {
		if got := nextOf(p.get("/login?next="+url.QueryEscape(bad), nil)); got != "" {
			t.Errorf("%q를 폼에 실었다: %q", bad, got)
		}
		w := p.post("/login", nil, form(bad))
		if location(w) != "303 "+first {
			t.Errorf("%q로 로그인: %s", bad, location(w))
		}
		if w := p.get("/login?next="+url.QueryEscape(bad), sessionCookie(w)); location(w) != "303 "+first {
			t.Errorf("로그인한 채 %q: %s", bad, location(w))
		}
	}
	const good = "/memories?in=3fa2c1"
	// 화면의 주소에서 로그인을 거쳐 그 화면까지, 사람이 가는 대로 간다
	w := p.get(good, nil)
	w = p.get(w.Header().Get("Location"), nil)
	if nextOf(w) != good {
		t.Fatalf("로그인 화면이 잊었다: %q", nextOf(w))
	}
	wrong := form(nextOf(w))
	wrong.Set("password", wrongPassword)
	if w = p.post("/login", nil, wrong); w.Code != 403 || nextOf(w) != good {
		t.Fatalf("틀린 로그인이 잊었다: %d %q", w.Code, nextOf(w))
	}
	w = p.post("/login", nil, form(nextOf(w)))
	if location(w) != "303 "+good {
		t.Errorf("로그인: %s", location(w))
	}
	if w := p.get("/login?next="+url.QueryEscape(good), sessionCookie(w)); location(w) != "303 "+good {
		t.Errorf("로그인한 채: %s", location(w))
	}
	// 주소에 실어 보낸 것은 POST가 읽지 않는다
	if w := p.post("/login?next="+url.QueryEscape(good), nil, form("")); location(w) != "303 "+first {
		t.Errorf("POST의 주소: %s", location(w))
	}
}

func TestFirstPage_기억이나_살아_있는_연결이_있으면_기억_화면이다(t *testing.T) {
	w := newPublicWeb(t)
	p := w.browser()
	u := userWith(t, w.accounts, "하영", goodPassword)
	firsts := func(what, want string) {
		t.Helper()
		in := p.post("/login", nil, url.Values{"user": {"하영"}, "password": {goodPassword}})
		c := sessionCookie(in)
		for how, got := range map[string]*httptest.ResponseRecorder{"로그인": in, "/": p.get("/", c), "/login": p.get("/login", c)} {
			if location(got) != "303 "+want {
				t.Errorf("%s, %s: %s, 바라는 것 %s", what, how, location(got), want)
			}
		}
	}
	firsts("빈 계정", "/connections")
	device, _, d := w.deviceOf("하영")
	firsts("연결만", "/changes")
	if err := w.accounts.Revoke(u.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	firsts("끊은 연결만", "/connections")
	device, _, d = w.deviceOf("하영")
	w.save(device, "남은 기억", "주제")
	if err := w.accounts.Revoke(u.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	firsts("기억만", "/changes")
	w.unopened(u, false)
	firsts("열 수 없는 기억", "/changes") // 까닭은 그 화면이 말한다
	if got := location(p.get("/", nil)); got != "303 /connections" {
		t.Errorf("로그인 없이 /: %s", got) // 그 길이 로그인으로 보낸다
	}
}

func TestMemories_보안_설정은_기억_화면에서만_스크립트를_연다(t *testing.T) {
	w, admin, _, _ := peopleWith(t, fact("기억"))
	p := w.browser()
	opened := 0
	for _, rt := range pageRoutes(w.server) {
		method, at := pathOf(rt.pattern, "m-000000000001")
		for name, c := range map[string]*http.Cookie{"관리자": admin.cookie, "로그인 없음": nil} {
			if rt.pattern == "POST /logout" && c != nil {
				continue // 다음 길이 쓸 로그인이 끝난다. 아래에서 본다
			}
			got := p.do(ask{method: method, path: at, cookie: c})
			want := strictCSP
			if rt.need == needMemory && c != nil {
				want = memoryCSP
				opened++
			}
			if csp := got.Header().Get("Content-Security-Policy"); csp != want {
				t.Errorf("%s, %s: %q, 바라는 것 %q", rt.pattern, name, csp, want)
			}
			if rt.need != needMemory && strings.Contains(strings.ToLower(got.Body.String()), "<script") {
				t.Errorf("%s, %s: 스크립트가 있다", rt.pattern, name)
			}
			noInline(t, rt.pattern, got.Body.String())
		}
	}
	if opened == 0 {
		t.Error("기억 화면을 하나도 보지 못했다")
	}
	wantHeaders(t, p.post("/logout", admin.cookie, nil))
}

// memoriesTemplate is the page of all memories with more in it.
func memoriesTemplate(t *testing.T, more string) *template.Template {
	t.Helper()
	page, err := template.ParseFS(pageFiles, "web/layout.html", "web/app.html", "web/drawing.html", "web/memory.html", "web/memories.html")
	if err == nil {
		page, err = page.Parse(more)
	}
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// 화면이 "scripts"를 정해도 기억 화면의 길이 아니면 나가지 않는다: 화면이 스스로 켜는 깃발이 없다.
func TestMemories_스크립트_태그의_자리는_길이_연다(t *testing.T) {
	p := newPages(t, publicURL)
	_, c := p.signedIn("하영")
	old := pageTemplates["memories"]
	defer func() { pageTemplates["memories"] = old }()
	pageTemplates["memories"] = memoriesTemplate(t, `{{define "scripts"}}<script src="/graph.js" defer></script>{{end}}`)
	h := func(w http.ResponseWriter, r *http.Request, _ Identity) {
		p.server.show(w, 200, "memories", newView(r, "web.menu.memories"))
	}
	p.server.mux = p.server.newMux([]route{{"GET /open", needMemory, h}, {"GET /shut", needWeb, h}, {"GET /out", needPage, h}})
	for at, want := range map[string]bool{"/open": true, "/shut": false, "/out": false} {
		w := p.get(at, c)
		if got := strings.Contains(w.Body.String(), `<script src="/graph.js"`); w.Code != 200 || got != want {
			t.Errorf("%s: %d, 스크립트 %v", at, w.Code, got)
		}
	}
}

// 메뉴의 기억 화면은 그 길이 있는 것만 나온다. 길을 더하면 링크와 첫 화면과 돌아갈 주소가 함께 켜진다.
func TestMenu_기억의_메뉴는_있는_길만_보인다(t *testing.T) {
	links := regexp.MustCompile(`<a href="(/memories|/changes|/graph)"( aria-current="page")?>`)
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	connect(t, p.accounts, u.ID, "노트북")
	has := map[string]bool{}
	for _, rt := range p.server.routes() {
		has[rt.pattern] = true
	}
	shown := func(at string) (out []string) {
		for _, m := range links.FindAllStringSubmatch(p.get(at, c).Body.String(), -1) {
			out = append(out, m[1]+m[2])
			if !has["GET "+m[1]] {
				t.Errorf("%s: 없는 길 %s로 가는 링크가 있다", at, m[1])
			}
		}
		return out
	}
	if got := shown("/memories"); !slices.Contains(got, `/memories aria-current="page"`) {
		t.Errorf("기억 화면의 메뉴 %q", got)
	}
	if got := shown("/connections"); !slices.Contains(got, "/memories") {
		t.Errorf("연결 화면의 메뉴 %q", got)
	}
	routes := append(p.server.routes(), route{"GET /changes", needMemory, p.server.memoriesPage}, route{"GET /graph", needMemory, p.server.memoriesPage})
	routes = slices.CompactFunc(routes, func(a, b route) bool { return a.pattern == b.pattern })
	p.server.memoryPaths = memoryPaths(routes)
	has["GET /changes"], has["GET /graph"] = true, true
	if got := shown("/account"); !slices.Equal(got, []string{"/changes", "/memories", "/graph"}) {
		t.Errorf("모두 있을 때의 메뉴 %q", got)
	}
	if got := location(p.get("/", c)); got != "303 /changes" {
		t.Errorf("모두 있을 때의 첫 화면 %s", got)
	}
}

func TestMenu_틀에_지금_계정의_표시가_있다(t *testing.T) {
	w, _, a, b := peopleWith(t, fact("기억"))
	for _, at := range []string{"/memories", "/connections", "/account"} {
		got := w.browser().get(at, a.cookie)
		wantBody := `data-account="` + accountMark(a.ID) + `"`
		if !strings.Contains(got.Body.String(), wantBody) || strings.Contains(got.Body.String(), accountMark(b.ID)) || strings.Contains(got.Body.String(), a.ID) {
			t.Errorf("%s: 표시가 틀리다", at)
		}
	}
	var out strings.Builder
	if err := memoriesTemplate(t, "").ExecuteTemplate(&out, "own-account", &view{Menu: &menu{Mark: "0123456789ab"}}); err != nil || out.String() != `<input type="hidden" name="account" value="0123456789ab">` {
		t.Errorf("쓰는 폼의 숨은 칸 %q %v", out.String(), err)
	}
	// 기억 화면에서 쓰는 폼은 모두 그 칸을 갖는다
	for _, form := range writeForms(w.browser().get("/memories", a.cookie).Body.String()) {
		if !strings.Contains(form, `name="account" value="`+accountMark(a.ID)+`"`) {
			t.Errorf("계정 표시가 없는 폼:\n%s", form)
		}
	}
}

// writeForms are the forms of a page of the memories that change them.
func writeForms(body string) (out []string) {
	for _, form := range regexp.MustCompile(`(?s)<form .*?</form>`).FindAllString(body, -1) {
		action := regexp.MustCompile(`action="([^"]*)"`).FindStringSubmatch(form)
		if strings.Contains(form, `method="post"`) && !(action != nil && (action[1] == "/logout" || slices.Contains(memoryReads, "POST "+action[1]))) {
			out = append(out, form)
		}
	}
	return out
}

func TestMemories_기억을_열_수_없어도_연결_관리와_계정과_로그아웃은_된다(t *testing.T) {
	const text = "기록에없을기억"
	for name, spoil := range map[string]func(w *web, u User){
		"깨진 파일": func(w *web, u User) {
			w.server.Wait()
			file := w.spaceFile(u)
			for _, p := range []string{file + "-wal", file + "-shm"} {
				os.Remove(p)
			}
			if err := os.WriteFile(file, []byte(strings.Repeat(text, 400)), 0o600); err != nil {
				w.t.Fatal(err)
			}
		},
		"열지 못함": func(w *web, u User) { w.unopened(u, false) },
	} {
		t.Run(name, func(t *testing.T) {
			w, _, a, _ := peopleWith(t, fact(text))
			p := w.browser()
			spoil(w, a.User)
			wantPage(t, p.get("/connections", a.cookie), 200, "연결")
			wantPage(t, p.get("/account", a.cookie), 200)
			got := p.get("/memories?in=3fa2c1&q=찾는말", a.cookie)
			if got.Code != 500 || !strings.Contains(got.Body.String(), "기억을 읽지 못했습니다") || !strings.Contains(got.Body.String(), `href="/memories?in=3fa2c1"`) {
				t.Errorf("%d\n%s", got.Code, got.Body)
			}
			if c := p.login("하영", goodPassword); location(p.get("/", c)) != "303 /changes" {
				t.Error("첫 화면이 달라졌다")
			}
			if got := location(p.post("/logout", a.cookie, nil)); got != "303 /login?notice=out" {
				t.Errorf("로그아웃 %s", got)
			}
			if log := w.log.String(); !strings.Contains(log, "memories:") || strings.Contains(log, text) || strings.Contains(log, "찾는말") {
				t.Errorf("기록:\n%s", log)
			}
		})
	}
}

func TestMemoryProblem_오류의_글은_기록하지_않고_종류만_남긴다(t *testing.T) {
	const text = "기억의 글"
	p := newPages(t, publicURL)
	_, c := p.signedIn("하영")
	_, fault := sqlitedb.OpenWith(t.TempDir(), sqlitedb.Options{ReadOnly: true})
	if fault == nil {
		t.Fatal("폴더를 DB로 열었다")
	}
	for name, x := range map[string]struct {
		err  error
		want string
		log  string
	}{
		"DB의 오류": {fmt.Errorf("%s: %w", text, fault), "500 ", memory.Fault(fault).Error()},
		"모르는 오류": {errors.New(text), "500 ", "*errors.errorString"},
		"로그인 끝":  {fmt.Errorf("%s: %w", text, ErrNoSession), "303 /login?next=%2Fmemories&notice=ended", ""},
	} {
		p.log.Reset()
		p.server.mux = p.server.newMux([]route{{"GET /memories", needMemory, func(w http.ResponseWriter, r *http.Request, _ Identity) {
			p.server.memoryProblem(w, r, x.err)
		}}})
		w := p.get("/memories", c)
		if location(w) != x.want || strings.Contains(w.Body.String(), text) {
			t.Errorf("%s: %s\n%s", name, location(w), w.Body)
		}
		if log := p.log.String(); strings.Contains(log, text) || !strings.Contains(log, x.log) || (x.log == "") != !strings.Contains(log, "memories:") {
			t.Errorf("%s: 기록 %s", name, log)
		}
	}
}

// ── 모든 기억 화면이 지키는 것 ──
//
// 기억 화면의 길(needMemory)을 더하면 아래의 표에 그 길의 요청을 적어야 시험이 통과한다.

// memoryAsks are the requests of the routes of the memories. id is a memory and change a ledger line, which may be another's.
var memoryAsks = map[string]func(id, change string) url.Values{
	"GET /changes": nil, "GET /changes/{change}/{id}": nil,
	"GET /memories":      nil,
	"GET /memories/{id}": nil,
	"POST /memories":     func(string, string) url.Values { return url.Values{"q": {"글"}} },
	"POST /changes/{change}/undo": func(_, change string) url.Values {
		return url.Values{"through": {change}, "seen": {"0"}}
	},
	"POST /changes/{change}/redo": func(_, change string) url.Values {
		return url.Values{"through": {change}, "seen": {"0"}}
	},
	"POST /memories/{id}/restore": func(string, string) url.Values { return url.Values{"version": {"1"}, "seen": {"1"}} },
	"POST /memories/{id}/split": func(string, string) url.Values {
		return url.Values{"mark": {"f-000000000000"}, "side": {"keep"}, "seen": {"1"}}
	},
	"GET /graph":       nil,
	"GET /graph.json":  nil,
	"POST /graph/find": func(string, string) url.Values { return url.Values{"q": {"글"}} },
}

// memoryReads are the routes of the memories that take a form and change nothing: the words of a search do not go into an address.
var memoryReads = []string{"POST /memories", "POST /graph/find"}

// asksMemory sends the request of rt with id and change as who.
func (p *pages) asksMemory(rt route, who someone, id, change string) *httptest.ResponseRecorder {
	p.t.Helper()
	form, known := memoryAsks[rt.pattern]
	if !known {
		p.t.Fatalf("%s의 요청이 memoryAsks에 없다", rt.pattern)
	}
	method, at, _ := strings.Cut(rt.pattern, " ")
	a := ask{method: method, path: strings.NewReplacer("{id}", id, "{change}", change).Replace(at), cookie: who.cookie}
	if form != nil {
		a.form = form(id, change)
		a.form.Set("account", accountMark(who.ID))
	}
	return p.do(a)
}

func memoryRoutes(s *Server) (out []route) {
	for _, rt := range s.routes() {
		if rt.need == needMemory {
			out = append(out, rt)
		}
	}
	return out
}

// 늘 지켜야 할 것: 웹 요청은 로그인한 계정의 공간만 연다. 남의 id를 어느 길에 넣어도 남의 글이 나오지 않고 남의 DB는 그대로다.
func TestMemories_남의_id로는_아무것도_읽거나_바꾸지_못한다(t *testing.T) {
	w, admin, a, b := peopleWith(t, fact("모두에게 있는 기억"))
	p := w.browser()
	people := []someone{admin, a, b}
	secret, ids, lines := map[string]string{}, map[string][]string{}, map[string][]string{}
	before := map[string]map[string]string{}
	for i, who := range people {
		secret[who.ID] = fmt.Sprintf("비밀%d번의글", i+1)
		id, ch := w.save(who.device, secret[who.ID], fmt.Sprintf("주제%d", i+1))
		ids[who.ID], lines[who.ID] = []string{id}, []string{lastLedger(t, ch)}
		before[who.ID] = w.memoryRows(who.User)
	}
	for range 20 {
		for _, rt := range memoryRoutes(w.server) {
			me, other := people[rand.IntN(3)], people[rand.IntN(3)]
			if me.ID == other.ID {
				continue
			}
			got := p.asksMemory(rt, me, ids[other.ID][0], lines[other.ID][0])
			for _, who := range people {
				if who.ID != me.ID && strings.Contains(got.Body.String(), secret[who.ID]) {
					t.Fatalf("%s: %s에게 %s의 글이 보였다", rt.pattern, me.Name, who.Name)
				}
			}
			if !strings.Contains(rt.pattern, "{") && got.Code != 200 { // 거절만 하는 길은 아무것도 보이지 않는다
				t.Errorf("%s: 제 화면에 %d", rt.pattern, got.Code)
			}
			if !strings.Contains(rt.pattern, "{") {
				continue
			}
			// 남의 id는 지어낸 id와 같은 답이다: 있는지도 알 수 없다.
			invented := p.asksMemory(rt, me, "m-ffffffffffff", "l-ffffffffffff")
			if got.Code != 404 || invented.Code != 404 || got.Body.String() != invented.Body.String() {
				t.Errorf("%s: 남의 id에 %d, 지어낸 id에 %d, 글이 같은가 %v", rt.pattern, got.Code, invented.Code, got.Body.String() == invented.Body.String())
			}
			// 화면이 본 마지막 줄이 제 것이어도 남의 변경은 없는 변경이다.
			if method, at, _ := strings.Cut(rt.pattern, " "); method == "POST" && strings.Contains(at, "{change}") {
				form := url.Values{"account": {accountMark(me.ID)}, "through": {lines[me.ID][0]}, "seen": {"0"}}
				if got := p.post(strings.Replace(at, "{change}", lines[other.ID][0], 1), me.cookie, form); got.Code != 404 {
					t.Errorf("%s, 제 through: 남의 변경에 %d", rt.pattern, got.Code)
				}
			}
		}
	}
	for _, who := range people {
		sameRows(t, who.Name, before[who.ID], w.memoryRows(who.User))
	}
}

// 늘 지켜야 할 것: 다른 계정으로 만든 화면의 폼은 아무것도 바꾸지 않는다. 두 계정에 같은 기억이 있어 id로는 가려지지 않는다.
func TestMemories_다른_계정으로_연_화면의_폼은_아무것도_바꾸지_않는다(t *testing.T) {
	m := fact("두 계정에 옮긴 기억")
	w, _, a, b := peopleWith(t, m)
	p := w.browser()
	before := w.memoryRows(b.User)
	sent := 0
	for _, rt := range memoryRoutes(w.server) {
		method, at, _ := strings.Cut(rt.pattern, " ")
		if method != "POST" || slices.Contains(memoryReads, rt.pattern) {
			continue
		}
		sent++
		at = strings.NewReplacer("{id}", m.ID, "{change}", "l-000000000000").Replace(at)
		form := memoryAsks[rt.pattern](m.ID, "l-000000000000")
		// 하영의 화면에서 만든 폼을 민서의 로그인으로 보낸다.
		form.Set("account", accountMark(a.ID))
		if got := p.post(at, b.cookie, form); got.Code != 409 || !strings.Contains(got.Body.String(), "다른 계정으로 로그인해 있습니다") {
			t.Errorf("%s: %d", rt.pattern, got.Code)
		}
		// 주소에 실은 표시는 읽지 않는다.
		form.Del("account")
		if got := p.post(at+"?account="+accountMark(b.ID), b.cookie, form); got.Code != 409 {
			t.Errorf("%s, 표시를 주소에: %d", rt.pattern, got.Code)
		}
	}
	if sent != 4 {
		t.Errorf("쓰는 길 %d개", sent)
	}
	sameRows(t, "민서", before, w.memoryRows(b.User))
}

// 늘 지켜야 할 것: 찾는 말은 주소에 없다. 주소로 들어온 것도 링크, 폼, 이동, 기록으로 이어지지 않는다.
func TestMemories_찾는_말은_링크와_이동과_기록에_남지_않는다(t *testing.T) {
	const word = "비밀검색어"
	w, _, a, _ := peopleWith(t, fact("기억"))
	p := w.browser()
	places := regexp.MustCompile(`(?:href|action|src|value)="([^"]*)"`)
	n := 0
	for _, rt := range memoryRoutes(w.server) {
		method, at, _ := strings.Cut(rt.pattern, " ")
		at = strings.NewReplacer("{id}", "m-000000000001", "{change}", "l-000000000001").Replace(at)
		for _, c := range []*http.Cookie{a.cookie, nil} {
			n++
			x := ask{method: method, path: at + "?q=" + url.QueryEscape(word) + "&in=3fa2c1", cookie: c}
			if method == "POST" {
				x.form = url.Values{"q": {word}}
			}
			got := p.do(x)
			where := []string{got.Header().Get("Location")}
			for _, m := range places.FindAllStringSubmatch(got.Body.String(), -1) {
				if !strings.Contains(m[0], "value=") || method == "GET" { // 찾은 화면은 친 말을 칸에 다시 보인다
					where = append(where, html.UnescapeString(m[1]))
				}
			}
			for _, x := range where {
				if plain, _ := url.QueryUnescape(x); strings.Contains(plain, word) || strings.Contains(x, url.QueryEscape(word)) {
					t.Errorf("%s: %s", rt.pattern, x)
				}
			}
		}
	}
	if log := w.log.String(); n == 0 || strings.Contains(log, word) || strings.Contains(log, url.QueryEscape(word)) {
		t.Errorf("요청 %d개, 기록:\n%s", n, log)
	}
}
