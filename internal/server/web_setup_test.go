package server

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template/parse"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func setupForm(code string) url.Values {
	return url.Values{"code": {code}, "user": {"하영"}, "password": {goodPassword}, "confirm": {goodPassword}, "signup": {"request"}}
}

func changed(form url.Values, change ...string) url.Values {
	for i := 0; i < len(change); i += 2 {
		form.Set(change[i], change[i+1])
	}
	return form
}

// focused are the ids of the fields that take the focus when the page opens.
func focused(body string) (out []string) {
	for _, m := range regexp.MustCompile(`<input id="([^"]+)"[^>]* autofocus`).FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func (p *pages) users() []User {
	p.t.Helper()
	us, err := p.accounts.Users()
	if err != nil {
		p.t.Fatal(err)
	}
	return us
}

func TestSetup_링크로_관리자를_만들면_로그인된_연결_관리가_열린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	for range 3 { // 여는 것만으로는 닳지 않는다
		wantPage(t, p.get("/setup?code="+code, nil), 200, "<h1>서버 설정</h1>", `관리자 계정을 만드세요. <strong>약 5분</strong> 남았습니다. 지나면 서버가 닫힙니다.`,
			`<input type="hidden" name="code" value="`+code+`">`, `name="signup" value="closed" checked`)
	}
	p.clock.t = p.clock.t.Add(4*time.Minute + 30*time.Second)
	wantPage(t, p.get("/setup?code="+code, nil), 200, "<strong>약 30초</strong>")
	w := p.post("/setup", nil, setupForm(code))
	c := sessionCookie(w)
	if w.Code != 303 || w.Header().Get("Location") != "/connections" || c == nil || !c.HttpOnly || !c.Secure || c.Name != "__Host-orbit" {
		t.Fatalf("%d %q %+v", w.Code, w.Header().Get("Location"), c)
	}
	if us := p.users(); len(us) != 1 || us[0].Name != "하영" || !us[0].Admin {
		t.Errorf("%+v", us)
	}
	if s, err := p.accounts.Settings(); err != nil || s.Signup != SignupRequest {
		t.Errorf("%+v %v", s, err)
	}
	wantPage(t, p.get("/connections", c), 200, "<span>하영</span>", "orbit-mem login "+publicURL, publicURL+"/mcp")
	p.login("하영", goodPassword)
	if h := p.health(); h.State != "open" {
		t.Errorf("%+v", h)
	}
}

func TestSetup_이미_끝났으면_로그인으로_보내고_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	c := sessionCookie(p.post("/setup", nil, setupForm(code)))
	for _, at := range []string{"/setup", "/setup?code=" + code} {
		w := p.get(at, nil)
		if w.Code != 303 || w.Header().Get("Location") != "/login?notice=setup-done" {
			t.Errorf("%s: %d %q", at, w.Code, w.Header().Get("Location"))
		}
		if w := p.get(at, c); w.Code != 303 || w.Header().Get("Location") != "/connections?notice=setup-done" {
			t.Errorf("로그인한 %s: %d %q", at, w.Code, w.Header().Get("Location"))
		}
	}
	wantPage(t, p.get("/login?notice=setup-done", nil), 200, "이미 설정이 끝났습니다")
	wantPage(t, p.get("/connections?notice=setup-done", c), 200, "이미 설정이 끝났습니다")
	if w := p.post("/setup", nil, changed(setupForm(code), "user", "민")); w.Code != 303 || len(p.users()) != 1 {
		t.Errorf("두 번째 관리자: %d %+v", w.Code, p.users())
	}
	p.server = New(p.server.spaces.dir, p.accounts, nil, WithPublicURL(p.server.public), WithSetup())
	if o, err := p.server.Open(); err != nil || o != (Opening{}) {
		t.Errorf("다시 켜기: %+v %v", o, err)
	}
}

func TestSetup_코드_없이_열면_링크를_열라고_하고_코드를_넣는_칸이_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	w := p.get("/setup", nil)
	wantPage(t, w, 503, "<h1>아직 설정하지 않은 서버입니다</h1>", "서버를 켤 때 나온 링크를 여세요.")
	if body := w.Body.String(); strings.Contains(body, "<input") || strings.Contains(body, `href="/setup"`) {
		t.Errorf("코드를 넣는 칸이나 제자리로 오는 링크가 있다:\n%s", body)
	}
	if other := p.get("/login", nil); other.Code != 503 || other.Body.String() != w.Body.String() {
		t.Errorf("다른 주소의 화면과 다르다: %d\n%s", other.Code, other.Body)
	}
	// 링크의 코드는 적는 꼴이 달라도 맞는 코드다
	typed := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	wantPage(t, p.get("/setup?code="+url.QueryEscape(typed), nil), 200, `autocomplete="new-password"`)
	if w := p.post("/setup", nil, setupForm(typed)); w.Code != 303 || len(p.users()) != 1 {
		t.Errorf("%d %+v", w.Code, p.users())
	}
}

func TestSetup_코드가_틀리면_비밀번호를_재지_않고_아무것도_만들지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	hashes, before := countHashes(p.accounts), p.rows()
	wrong := "ZZZZZ-ZZZZZ"
	for name, w := range map[string]*httptest.ResponseRecorder{
		"링크":        p.get("/setup?code="+wrong, nil),
		"코드만 보낸 것":  p.post("/setup", nil, url.Values{"step": {"code"}, "code": {wrong}}),
		"폼":         p.post("/setup", nil, setupForm(wrong)),
		"빈 코드의 폼":   p.post("/setup", nil, setupForm("")),
		"주소에 실은 코드": p.post("/setup?code="+code, nil, setupForm("")),
		"앞부분만 맞는 것": p.post("/setup", nil, setupForm(code[:len(code)-1])),
	} {
		wantPage(t, w, 403, "<h1>서버 설정</h1>", "이 설정 링크는 쓸 수 없습니다. 주소가 틀렸거나 서버를 다시 켜기 전의 링크입니다. 주소를 확인하거나 새로 나온 링크를 열어 주세요.")
		if strings.Contains(w.Body.String(), "<form") || strings.Contains(w.Body.String(), "<input") || strings.Contains(w.Body.String(), code) {
			t.Errorf("%s: 폼이나 코드가 나왔다:\n%s", name, w.Body)
		}
	}
	if hashes.Load() != 0 {
		t.Errorf("비밀번호를 %d번 쟀다", hashes.Load())
	}
	sameRows(t, "틀린 코드", before, p.rows())
}

func TestSetup_남이_틀린_코드를_천_번_보내도_주인은_막히지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	same := func(r *http.Request) { r.RemoteAddr = "192.0.2.200:1" }
	for i := range 1000 {
		if w := p.do(ask{method: "POST", path: "/setup", form: setupForm(fmt.Sprintf("%010d", i)), change: same}); w.Code != 403 {
			t.Fatalf("%d번째: %d", i+1, w.Code)
		}
	}
	if w := p.do(ask{method: "POST", path: "/setup", form: setupForm(code), change: same}); w.Code != 303 || len(p.users()) != 1 {
		t.Errorf("맞는 코드 %d", w.Code)
	}
}

func TestSetup_규칙에_어긋나면_까닭을_보이고_아이디와_가입_방식은_남긴다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	for name, c := range map[string]struct {
		change []string
		status int
		field  string
		text   string
	}{
		"7자":       {[]string{"password", "일곱글자입니다", "confirm", "일곱글자입니다"}, 422, "password", "8자 이상 128자 이하"},
		"흔한 것":     {[]string{"password", "12345678", "confirm", "12345678"}, 422, "password", "12345678처럼 흔한 것"},
		"아이디와 같다":  {[]string{"user", "hayoung.kim", "password", "Hayoung.Kim", "confirm", "Hayoung.Kim"}, 422, "password", "아이디와 같은 것"},
		"서로 다르다":   {[]string{"confirm", "다른 비밀번호"}, 422, "confirm", "비밀번호가 서로 다릅니다"},
		"빈 아이디":    {[]string{"user", "  "}, 422, "user", "아이디는 한 줄, 64자 이하"},
		"긴 아이디":    {[]string{"user", strings.Repeat("가", 65)}, 422, "user", "아이디는 한 줄, 64자 이하"},
		"없는 가입 방식": {[]string{"signup", "all"}, 400, "", "보낸 내용을 읽지 못했습니다"},
	} {
		form := changed(setupForm(code), c.change...)
		w := p.post("/setup", nil, form)
		wantPage(t, w, c.status, c.text)
		body := w.Body.String()
		if strings.Contains(body, form.Get("password")+`"`) || strings.Contains(body, goodPassword) {
			t.Errorf("%s: 비밀번호를 다시 실었다", name)
		}
		if regexp.MustCompile(`type="password"[^>]* value=`).MatchString(body) {
			t.Errorf("%s: 비밀번호 칸이 채워져 있다", name)
		}
		if c.field == "" {
			continue
		}
		focus := c.field
		if focus == "confirm" { // 두 칸이 모두 비었다: 처음부터 다시 친다
			focus = "password"
		}
		if got := focused(body); !slices.Equal(got, []string{focus}) {
			t.Errorf("%s: 초점 %v, 바라는 것 %s", name, got, focus)
		}
		if !regexp.MustCompile(`id="` + c.field + `"[^>]* aria-invalid="true"`).MatchString(body) {
			t.Errorf("%s: 오류가 %s 칸의 것이 아니다", name, c.field)
		}
		for _, kept := range []string{`value="` + form.Get("user") + `"`, `value="request" checked`, `value="` + code + `"`} {
			if !strings.Contains(body, kept) {
				t.Errorf("%s: %s가 없다", name, kept)
			}
		}
	}
	if len(p.users()) != 0 {
		t.Errorf("%+v", p.users())
	}
	if w := p.post("/setup", nil, changed(setupForm(code), "password", "여덟글자입니다.", "confirm", "여덟글자입니다.")); w.Code != 303 {
		t.Errorf("8자 %d", w.Code)
	}
}

// 다시 설정하라고 하면 「이미 끝났다」만 만난다. 계정은 있으므로 로그인하면 된다.
func TestSetup_계정은_만들었는데_로그인을_못_남기면_로그인_화면으로_보낸다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	if _, err := p.accounts.db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON web_sessions BEGIN SELECT RAISE(ABORT, '고장'); END`); err != nil {
		t.Fatal(err)
	}
	w := p.post("/setup", nil, setupForm(code))
	if w.Code != 303 || w.Header().Get("Location") != "/login?notice=setup-done" || sessionCookie(w) != nil || len(p.users()) != 1 {
		t.Errorf("%d %q %+v", w.Code, w.Header().Get("Location"), p.users())
	}
	if _, err := p.accounts.db.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	p.login("하영", goodPassword)
}

func TestSetup_함께_보내도_관리자는_하나다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for range 5 {
		p, code := newSetup(t, publicURL)
		var ws [3]*httptest.ResponseRecorder
		var fs []func()
		for i := range ws {
			fs = append(fs, func() { ws[i] = p.post("/setup", nil, changed(setupForm(code), "user", fmt.Sprintf("사람 %d", i))) })
		}
		together(fs...)
		made := 0
		for _, w := range ws {
			switch at := w.Header().Get("Location"); {
			case w.Code == 303 && at == "/connections" && sessionCookie(w) != nil:
				made++
			case w.Code == 303 && at == "/login?notice=setup-done" && sessionCookie(w) == nil:
			default:
				t.Errorf("%d %q", w.Code, at)
			}
		}
		if us := p.users(); made != 1 || len(us) != 1 {
			t.Errorf("로그인 %d, 계정 %+v", made, us)
		}
	}
}

func TestSetup_비밀번호를_재는_사이_닫히거나_계정이_생기면_관리자를_만들지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, x := range map[string]struct {
		meanwhile func(p *pages, b *Accounts)
		check     func(w *httptest.ResponseRecorder)
		users     int
	}{
		"5분이 지난다": {func(p *pages, _ *Accounts) { p.clock.t = p.clock.t.Add(setupTime) },
			func(w *httptest.ResponseRecorder) { wantPage(t, w, 503, "서버가 닫혔습니다") }, 0},
		"user add": {func(_ *pages, b *Accounts) { addUser(t, b, "명령") },
			func(w *httptest.ResponseRecorder) {
				if w.Code != 303 || w.Header().Get("Location") != "/login?notice=setup-done" {
					t.Errorf("%d %q", w.Code, w.Header().Get("Location"))
				}
			}, 1},
	} {
		p, code := newSetup(t, publicURL)
		b, err := OpenAccounts(p.server.spaces.dir)
		if err != nil {
			t.Fatal(err)
		}
		held, let := holdHash(p.accounts)
		ended := make(chan *httptest.ResponseRecorder, 1)
		go func() { ended <- p.post("/setup", nil, setupForm(code)) }()
		<-held
		x.meanwhile(p, b)
		let()
		w := <-ended
		b.Close()
		x.check(w)
		if len(w.Result().Cookies()) != 0 || len(p.users()) != x.users {
			t.Errorf("%s: 쿠키 %v, 계정 %+v", name, w.Result().Cookies(), p.users())
		}
	}
}

// setupOther is the data folder the other process of TestSetup_다른_프로세스의_… adds an account to.
const setupOther = "ORBIT_TEST_SETUP_OTHER"

func TestSetup_다른_프로세스의_user_add와_겹쳐도_관리자는_하나다(t *testing.T) {
	testtier.Heavy(t, "SQLite, 하위 프로세스")
	if dir := os.Getenv(setupOther); dir != "" {
		a, err := OpenAccounts(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		fmt.Println("ready")
		if _, err := os.Stdin.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		addUser(t, a, "명령")
		return
	}
	for range 3 {
		p, code := newSetup(t, publicURL)
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), setupOther+"="+p.server.spaces.dir)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := out.Read(make([]byte, 6)); err != nil {
			t.Fatal(err)
		}
		held, let := holdHash(p.accounts)
		ended := make(chan *httptest.ResponseRecorder, 1)
		go func() { ended <- p.post("/setup", nil, setupForm(code)) }()
		<-held // 비밀번호까지 잰 첫 설정의 쓰기와 다른 프로세스의 쓰기를 겹친다
		together(let, func() { _, _ = in.Write([]byte("x")) })
		w := <-ended
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		admins, us := 0, p.users()
		for _, u := range us {
			if u.Admin {
				admins++
			}
		}
		won := w.Header().Get("Location") == "/connections"
		if admins != 1 || w.Code != 303 || won != (len(us) == 2) {
			t.Errorf("%d %q: %+v", w.Code, w.Header().Get("Location"), us)
		}
	}
}

func TestSetup_다른_사이트에서_보낸_설정은_받지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	w := p.do(ask{method: "POST", path: "/setup", form: setupForm(code), change: func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }})
	if w.Code != 403 || len(p.users()) != 0 {
		t.Errorf("%d %+v", w.Code, p.users())
	}
}

func TestSetup_기록에_코드와_비밀번호가_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	p.get("/setup?code="+code, nil)
	p.get("/login?code="+code, nil)
	p.get("/없는길/"+code, nil)
	p.post("/setup", nil, setupForm("틀린-코드"))
	p.post("/setup", nil, changed(setupForm(code), "confirm", "다른 비밀번호"))
	p.post("/setup", nil, setupForm(code))
	s := p.log.String()
	for _, bad := range []string{code, cleanCode(code), goodPassword, "다른 비밀번호", "틀린-코드", "하영"} {
		if strings.Contains(s, bad) {
			t.Errorf("기록에 %q가 있다:\n%s", bad, s)
		}
	}
	for _, want := range []string{"GET /setup 200", "POST /setup 303", "GET /login 503", "- 503"} {
		if !strings.Contains(s, want) {
			t.Errorf("기록에 %q가 없다:\n%s", want, s)
		}
	}
}

// 비밀번호 관리자가 저장하고 채우게 한다.
func TestWeb_아이디와_비밀번호_칸은_비밀번호_관리자가_알아본다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	fields := func(w *httptest.ResponseRecorder) (out []string) {
		for _, m := range regexp.MustCompile(`<input id="([^"]+)"[^>]*autocomplete="([^"]+)"`).FindAllStringSubmatch(w.Body.String(), -1) {
			out = append(out, m[1]+" "+m[2])
		}
		return out
	}
	for _, c := range []struct {
		at   string
		want []string
	}{{"/setup", nil}, {"/setup?code=" + code, []string{"user username", "password new-password", "confirm new-password"}}} {
		if got := fields(p.get(c.at, nil)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", c.at, got)
		}
	}
	p.post("/setup", nil, setupForm(code))
	reset := passwordCode(t, p.accounts, p.users()[0].ID)
	for _, c := range []struct {
		at   string
		want []string
	}{{"/login", []string{"user username", "password current-password"}}, {"/password", nil}, {"/password?code=" + reset, []string{"password new-password", "confirm new-password"}}} {
		if got := fields(p.get(c.at, nil)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", c.at, got)
		}
	}
}

// 새 화면도 저절로 걸리게 이름이 아니라 비밀번호 칸으로 고른다. 알림은 그 칸이 나올 때마다 나와야 하므로, 칸과 같은 갈래나 그
// 바깥에서 칸보다 앞에 있어야 한다.
func TestWeb_비밀번호_칸이_있는_템플릿은_모두_알림을_지닌다(t *testing.T) {
	password := regexp.MustCompile(`(?i)\btype\s*=\s*["']?password\b`)
	// 훑어서 만난 칸. 여러 화면이 함께 쓰는 파일의 칸은 한 번만 센다.
	met := map[string]bool{}
	for name, page := range pageTemplates {
		var walk func(tree *parse.Tree, n parse.Node, told bool) bool
		walk = func(tree *parse.Tree, n parse.Node, told bool) bool {
			both := func(b *parse.BranchNode) {
				walk(tree, b.List, told)
				if b.ElseList != nil {
					walk(tree, b.ElseList, told)
				}
			}
			switch n := n.(type) {
			case *parse.ListNode:
				for _, in := range n.Nodes {
					told = walk(tree, in, told)
				}
			case *parse.IfNode:
				both(&n.BranchNode)
			case *parse.WithNode:
				both(&n.BranchNode)
			case *parse.RangeNode:
				both(&n.BranchNode)
			case *parse.TemplateNode:
				in := page.Lookup(n.Name).Tree
				return n.Name == "exposed" || walk(in, in.Root, told)
			case *parse.TextNode:
				for _, at := range password.FindAllIndex(n.Text, -1) {
					met[fmt.Sprintf("%s:%d", tree.ParseName, int(n.Pos)+at[0])] = true
					if !told {
						t.Errorf("%s: %s의 비밀번호 칸 앞에 알림이 없다", name, tree.ParseName)
					}
				}
			}
			return told
		}
		layout := page.Lookup("layout").Tree
		walk(layout, layout.Root, false)
	}
	files, err := fs.Glob(pageFiles, "web/*.html")
	if err != nil {
		t.Fatal(err)
	}
	written := 0
	for _, file := range files {
		b, err := pageFiles.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		written += len(password.FindAll(b, -1))
	}
	if len(met) != written {
		t.Errorf("템플릿에 적힌 비밀번호 칸은 %d개인데 훑어서 만난 것은 %d개다", written, len(met))
	}
	if written < 9 {
		t.Errorf("비밀번호 칸을 %d개만 찾았다", written)
	}
}

func TestWeb_암호화되지_않는_주소면_비밀번호를_묻는_화면이_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for address, want := range map[string]string{
		"http://192.168.0.10:8377": "같은 와이파이나 회사망에 있는 사람이", "http://203.0.113.10:8377": "서버까지 가는 길에 있는 사람이", "http://mem.example.com": "서버까지 가는 길에 있는 사람이",
		publicURL: "", "http://localhost:8377": "", "https://192.168.0.10": "",
	} {
		p, code := newSetup(t, address)
		check := func(what string, w *httptest.ResponseRecorder) {
			if !strings.Contains(w.Body.String(), `type="password"`) {
				t.Errorf("%s %s: 비밀번호 칸이 없다: %d", address, what, w.Code)
			}
			if got := strings.Contains(w.Body.String(), "이 주소는 암호화되지 않습니다"); got != (want != "") || !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s %s: 알림 %v\n%s", address, what, got, w.Body)
			}
		}
		check("첫 설정", p.get("/setup?code="+code, nil))
		check("첫 설정의 오류", p.post("/setup", nil, changed(setupForm(code), "confirm", "다름")))
		w := p.post("/setup", nil, setupForm(code))
		if c := sessionCookie(w); c == nil || c.Secure != strings.HasPrefix(address, "https:") {
			t.Errorf("%s: 쿠키 %+v", address, c)
		}
		check("로그인", p.get("/login", nil))
		check("로그인의 오류", p.post("/login", nil, url.Values{"user": {"하영"}, "password": {"틀림"}}))
		reset := passwordCode(t, p.accounts, p.users()[0].ID)
		check("비밀번호", p.get("/password?code="+reset, nil))
		check("비밀번호의 오류", p.post("/password", nil, url.Values{"code": {reset}, "password": {"하나"}, "confirm": {"둘"}}))
		c := p.login("하영", goodPassword)
		_, d := connect(t, p.accounts, p.users()[0].ID, "노트북")
		if err := p.accounts.ChangeAccess(c.Value, d.ID, AccessRead, "", ""); err != nil {
			t.Fatal(err)
		}
		check("권한 올리기", p.get("/connections/"+d.ID+"/access", c))
		check("권한 올리기의 오류", p.post("/connections/"+d.ID+"/access", c, url.Values{"access": {"write"}, "password": {"틀림"}}))
		asks := computerAsks("")
		w = p.get(consentPath+"?"+asks.Encode(), nil)
		check("컴퓨터의 로그인", w)
		check("컴퓨터의 로그인의 오류", p.post(consentPath, nil, with(hidden(t, w), "decision", "login", "user", "하영", "password", "틀림")))
	}
}

func TestWeb_로그인_화면은_비밀번호를_잊었을_때_할_일을_알린다(t *testing.T) {
	p := newPages(t, publicURL)
	wantPage(t, p.get("/login", nil), 200, "비밀번호를 잊었으면 관리자에게 링크를 받으세요.<br>관리자는 서버에서 user password 명령으로 만듭니다.")
}

func TestWeb_비밀번호_링크는_코드를_숨겨_싣고_여는_것만으로는_닳지_않는다(t *testing.T) {
	p := newPages(t, publicURL)
	u := addUser(t, p.accounts, "하영")
	code := passwordCode(t, p.accounts, u.ID)
	before := p.rows()
	const lead = `<p class="lead">새로 쓸 비밀번호를 정해 주세요.</p>`
	hidden := `<input type="hidden" name="code" value="` + code + `">`
	for range 2 {
		wantPage(t, p.get("/password?code="+code, nil), 200, "<h1>비밀번호 설정</h1>", lead, hidden)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"링크":       p.get("/password?code="+code, nil),
		"확인이 다르다":  p.post("/password", nil, url.Values{"code": {code}, "password": {goodPassword}, "confirm": {"둘"}}),
		"규칙에 어긋난다": p.post("/password", nil, url.Values{"code": {code}, "password": {"짧다"}, "confirm": {"짧다"}}),
	} {
		body := w.Body.String()
		if !strings.Contains(body, lead) || !strings.Contains(body, hidden) || strings.Contains(body, "코드") ||
			!slices.Equal(focused(body), []string{"password"}) {
			t.Errorf("%s: 초점 %v\n%s", name, focused(body), body)
		}
	}
	// 여는 것만으로는 코드가 맞는지 알리지 않는다: 알리면 시도 제한 없이 맞혀 볼 수 있다
	wrong := p.get("/password?code=ZZZZZ-ZZZZZ", nil)
	if want := strings.Replace(p.get("/password?code="+code, nil).Body.String(), code, "ZZZZZ-ZZZZZ", 1); wrong.Code != 200 || wrong.Body.String() != want {
		t.Errorf("틀린 코드의 화면이 다르다: %d\n%s", wrong.Code, wrong.Body)
	}
	wantPage(t, p.get("/password?code=%22%3E%3Cscript%3E", nil), 200, `value="&#34;&gt;&lt;script&gt;"`)
	sameRows(t, "링크 열기", before, p.rows())
	if w := p.post("/password", nil, url.Values{"code": {code}, "password": {goodPassword}, "confirm": {goodPassword}}); w.Code != 303 {
		t.Errorf("%d", w.Code)
	}
	p.login("하영", goodPassword)
}

func TestWeb_코드_없이_비밀번호_화면을_열면_링크를_받으라고_한다(t *testing.T) {
	p := newPages(t, publicURL)
	for _, at := range []string{"/password", "/password?code="} {
		w := p.get(at, nil)
		wantPage(t, w, 200, "<h1>비밀번호 설정</h1>", "받은 비밀번호 링크를 열어 주세요. 링크가 없으면 서버 관리자에게 새로 받아 주세요.", `href="/login"`)
		if body := w.Body.String(); strings.Contains(body, "<form") || strings.Contains(body, "<input") {
			t.Errorf("%s: 폼이 있다:\n%s", at, body)
		}
	}
}

func TestWeb_연결하는_방법은_그_주소에서_되는_것만_말한다(t *testing.T) {
	const (
		http28 = "0.29.0 이상의 orbit-mem"
		plain  = "이 서버는 http라서"
		inside = "이 서버의 주소는 인터넷에서 닿지 않아"
		here   = "다른 컴퓨터는 이 주소에 닿지 못합니다"
	)
	for name, x := range map[string]struct {
		address   string
		opts      []Option
		has, lack []string
	}{
		"https":            {publicURL, nil, []string{publicURL + "/mcp<", "커넥터"}, []string{plain, inside, http28, here}},
		"공인 IP의 https":     {"https://203.0.113.10", nil, []string{"https://203.0.113.10/mcp<"}, []string{plain, inside, http28, here}},
		"사설 IP의 https":     {"https://192.168.0.10", nil, []string{inside}, []string{"/mcp", "커넥터", plain, http28, here}},
		"IPv6 사설의 https":   {"https://[fd00::1]", nil, []string{inside}, []string{"/mcp", "커넥터", plain}},
		"통신사 공유 IP의 https": {"https://100.64.0.10", nil, []string{inside}, []string{"/mcp", "커넥터", plain}},
		"안쪽 이름의 https":     {"https://mem.local", nil, []string{inside}, []string{"/mcp", "커넥터", plain}},
		"점 없는 이름의 https":   {"https://mem", nil, []string{inside}, []string{"/mcp", "커넥터", plain}},
		"자기 컴퓨터의 https":    {"https://localhost:8377", nil, []string{inside, here}, []string{"/mcp", "커넥터", plain, http28}},
		"http":             {"http://192.168.0.10:8377", nil, []string{plain, http28}, []string{"/mcp", "커넥터", inside, here}},
		"도메인의 http":        {"http://mem.example.com", nil, []string{plain, http28}, []string{"/mcp", "커넥터", inside, here}},
		"자기 컴퓨터의 http":     {"http://localhost:8377", nil, []string{plain, here}, []string{"/mcp", "커넥터", inside, http28}},
		"앱을 안 받음":          {publicURL, []Option{WithoutApps()}, nil, []string{"/mcp", "claude.ai"}},
	} {
		p := newPages(t, x.address, x.opts...)
		u, c := p.signedIn("하영")
		check := func(when string, folded bool) {
			w := p.get("/connections", c)
			body := w.Body.String()
			wantPage(t, w, 200, append(x.has, "orbit-mem login "+x.address+"<")...)
			for _, text := range x.lack {
				if strings.Contains(body, text) {
					t.Errorf("%s, %s: %q가 있다", name, when, text)
				}
			}
			before, _, _ := strings.Cut(body, "orbit-mem login")
			if got := strings.Count(before, "<details") > strings.Count(before, "</details>"); got != folded {
				t.Errorf("%s, %s: 접힘 %v", name, when, got)
			}
		}
		check("연결이 없다", false)
		connect(t, p.accounts, u.ID, "노트북")
		check("연결이 있다", true)
	}
}

func TestWeb_첫_설정_화면은_영어로도_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, "http://192.168.0.10:8377")
	wantPage(t, p.do(ask{method: "GET", path: "/setup?code=" + code, lang: "en"}), 200, `<html lang="en">`, "Create the admin account. <strong>About 5 min</strong> left.", "This address is not encrypted.")
	wantPage(t, p.do(ask{method: "GET", path: "/setup", lang: "en"}), 503, "This server is not set up yet", "Open the link shown when the server started.")
}
