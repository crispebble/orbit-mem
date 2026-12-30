package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// joinable is a server with an admin, 관리자, where people sign up by mode, on a disk with room. It is a server of apps too.
func joinable(t *testing.T, address string, mode Signup, opts ...Option) *oauth {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	p := newPages(t, address, opts...)
	p.server.spaces.free = func(string) (int64, error) { return plenty, nil }
	if _, err := p.accounts.FirstAdmin(FirstAdmin{Name: "관리자", Password: adminPassword, Signup: mode}, p.clock.t.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	src := &appSource{}
	src.set(false, claudeID, claudeReturn)
	WithAppSource(src)(p.server)
	return &oauth{p, src}
}

func signupForm(name string) url.Values {
	return url.Values{"user": {name}, "password": {goodPassword}, "confirm": {goodPassword}, "note": {"옆자리 민입니다"}}
}

func location(w *httptest.ResponseRecorder) string {
	return fmt.Sprint(w.Code, " ", w.Header().Get("Location"))
}

// lacks says that the page of w has none of texts.
func lacks(t *testing.T, w *httptest.ResponseRecorder, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(w.Body.String(), text) {
			t.Errorf("글 %q가 있다:\n%s", text, w.Body)
		}
	}
}

func TestSignupPage_바로_가입하면_로그인된_연결_관리가_열린다(t *testing.T) {
	o := joinable(t, publicURL, SignupOpen)
	wantPage(t, o.get("/login", nil), 200, `<a href="/signup">가입하기</a>`)
	w := o.get("/signup", nil)
	wantPage(t, w, 200, "<h1>가입</h1>", `<button class="primary">가입하기</button>`, `<a href="/login">로그인</a>`, "8자 이상으로 정하세요.")
	lacks(t, w, `name="note"`, "승인", "가입 요청")
	w = o.post("/signup", nil, signupForm("하영"))
	c := sessionCookie(w)
	if location(w) != "303 /connections?notice=signed-up" || c == nil || !c.HttpOnly || !c.Secure {
		t.Fatalf("%s %+v", location(w), c)
	}
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "<h1>연결 관리</h1>", "가입했습니다.", "<span>하영</span>")
	if u := mustUser(t, o.accounts, "하영"); u.Admin || u.State != StateActive {
		t.Errorf("%+v", u)
	}
	if got := location(o.get("/signup", c)); got != "303 /connections" { // 로그인한 사람은 할 일이 없다
		t.Errorf("로그인한 채: %s", got)
	}
}

func TestSignupPage_가입을_요청하면_로그인_화면이_알린다(t *testing.T) {
	o := joinable(t, publicURL, SignupRequest)
	wantPage(t, o.get("/login", nil), 200, `<a href="/signup">가입 요청하기</a>`)
	wantPage(t, o.get("/signup", nil), 200, "<h1>가입 요청</h1>", "관리자가 승인하면 이 아이디로 로그인할 수 있습니다. 승인을 알리는 메일은 가지 않습니다.",
		"관리자에게 남길 말", "누구인지 알 수 있게 적으세요. 100자까지 됩니다.", `<button class="primary">가입 요청하기</button>`)
	w := o.post("/signup", nil, signupForm("하영"))
	if location(w) != "303 /login?notice=requested" || len(w.Result().Cookies()) != 0 {
		t.Fatalf("%s %v", location(w), w.Result().Cookies())
	}
	wantPage(t, o.get(w.Header().Get("Location"), nil), 200, "<h1>로그인</h1>", "가입을 요청했습니다.")
	if u := mustUser(t, o.accounts, "하영"); u.Admin || u.State != StateWaiting {
		t.Errorf("%+v", u)
	}
	if got, err := o.accounts.Applicants(); err != nil || len(got) != 1 || got[0].Note != "옆자리 민입니다" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestSignupPage_받지_않는_서버에는_가입의_길이_없다(t *testing.T) {
	o := joinable(t, publicURL, SignupClosed)
	absent := func(what string) {
		t.Helper()
		before := o.rows()
		lacks(t, o.get("/login", nil), "/signup", "가입")
		lacks(t, o.ask(claudeAsks()), "/signup", "가입하")
		w := o.get("/signup", nil)
		wantPage(t, w, 404, "이 서버는 가입을 받지 않습니다", `href="/login">로그인</a>`)
		lacks(t, w, "연결 관리")
		wantPage(t, o.get("/signup?from=connect", nil), 404)
		wantPage(t, o.post("/signup", nil, signupForm("하영")), 404)
		wantPage(t, o.post("/signup", nil, changed(signupForm("하영"), "confirm", "다름")), 404)
		sameRows(t, what, before, o.rows())
	}
	absent("받지 않음")
	// 다른 프로세스의 명령이 바꾼 것도 다음 요청부터 따른다
	other, err := OpenAccounts(o.server.spaces.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.mode(t, SignupOpen)
	if w := o.get("/signup", nil); w.Code != 200 {
		t.Errorf("열고 나서: %d", w.Code)
	}
	other.mode(t, SignupRequest)
	wantPage(t, o.get("/signup", nil), 200, "<h1>가입 요청</h1>")
	other.mode(t, SignupClosed)
	absent("다시 닫음")
	other.mode(t, SignupOpen)
	if _, err := other.db.Exec(`UPDATE users SET admin=0`); err != nil {
		t.Fatal(err)
	}
	absent("관리자가 없음")
}

func TestSignupPage_비밀번호를_재는_사이_가입을_닫으면_404다(t *testing.T) {
	o := joinable(t, publicURL, SignupOpen)
	held, let := holdHash(o.accounts)
	got := make(chan *httptest.ResponseRecorder)
	go func() { got <- o.post("/signup", nil, signupForm("하영")) }()
	<-held
	o.accounts.mode(t, SignupClosed)
	before := o.rows()
	let()
	w := <-got
	wantPage(t, w, 404, "이 서버는 가입을 받지 않습니다", `href="/login">로그인</a>`)
	if len(w.Result().Cookies()) != 0 {
		t.Error("로그인됐다")
	}
	sameRows(t, "닫는 사이의 가입", before, o.rows())
}

// 로그인을 다시 묻는 화면에도 처음과 같은 가입 링크가 있고, 받지 않는 서버면 없다.
func TestSignupLink_로그인을_다시_묻는_화면에도_있다(t *testing.T) {
	for mode, text := range map[Signup]string{SignupOpen: "가입하기", SignupRequest: "가입 요청하기", SignupClosed: ""} {
		o := joinable(t, publicURL, mode)
		user := adminNamed(t, o)
		check := func(what string, w *httptest.ResponseRecorder, link string) {
			t.Helper()
			wantPage(t, w, 403, `type="password"`)
			if text == "" {
				lacks(t, w, "/signup")
			} else if !strings.Contains(w.Body.String(), `<a href="`+link+`">`+text+`</a>`) {
				t.Errorf("%s, %s: 가입 링크가 없다:\n%s", mode, what, w.Body)
			}
		}
		check("틀린 로그인", o.post("/login", nil, url.Values{"user": {user}, "password": {wrongPassword}}), "/signup")
		form := hidden(t, o.choosing(claudeAsks(), user))
		o.clock.t = o.clock.t.Add(consentLife)
		w := o.post(consentPath, nil, with(form, "decision", "connect", "name", "앱", "access", "read"))
		wantPage(t, w, 403, "로그인이 끝났습니다")
		check("끝난 허락", w, "/signup?from=connect")
		// 비밀번호를 확인한 바로 뒤에 그것이 바뀐다: 맞은 로그인이 앞의 실패를 지우는 때를 쓴다
		fail(t, o.accounts, user, 1)
		if _, err := o.accounts.db.Exec(`CREATE TRIGGER moved AFTER DELETE ON login_failures BEGIN UPDATE users SET password_hash='x' WHERE admin=0; END`); err != nil {
			t.Fatal(err)
		}
		w = o.post(consentPath, nil, with(hidden(t, o.ask(claudeAsks())), "decision", "login", "user", user, "password", goodPassword))
		wantPage(t, w, 403, "로그인하지 못했습니다")
		check("그사이 바뀐 비밀번호", w, "/signup?from=connect")
	}
}

func TestSignupPage_설정을_읽지_못하면_가입만_멈추고_기록한다(t *testing.T) {
	o := joinable(t, publicURL, SignupOpen)
	if _, err := o.accounts.db.Exec(`UPDATE settings SET value='all' WHERE key='signup'`); err != nil {
		t.Fatal(err)
	}
	before := o.rows()
	w := o.get("/login", nil)
	wantPage(t, w, 200, `type="password"`)
	lacks(t, w, "/signup")
	wantPage(t, o.get("/signup", nil), 500)
	wantPage(t, o.post("/signup", nil, signupForm("하영")), 500)
	sameRows(t, "읽지 못한 설정", before, o.rows())
	if got := strings.Count(o.log.String(), "setting signup"); got != 3 {
		t.Errorf("기록 %d번:\n%s", got, o.log)
	}
	o.login("관리자", adminPassword)
}

func TestSignupPage_허락_화면에서_간_사람은_처음_연결을_다시_하라고_듣는다(t *testing.T) {
	for mode, want := range map[Signup]struct{ link, at string }{
		SignupOpen: {"가입하기", "303 /connections?notice=signed-up-connect"}, SignupRequest: {"가입 요청하기", "303 /login?notice=requested-connect"},
	} {
		o := joinable(t, publicURL, mode)
		link := `<a href="/signup?from=connect">` + want.link + `</a>` // 연결의 값은 주소에 싣지 않는다
		for what, v := range map[string]url.Values{"앱": claudeAsks(), "컴퓨터": computerAsks("")} {
			w := o.ask(v)
			wantPage(t, w, 200, link)
			wrong := o.post(consentPath, nil, with(hidden(t, w), "decision", "login", "user", "없는이", "password", wrongPassword))
			if !strings.Contains(wrong.Body.String(), link) {
				t.Errorf("%s의 틀린 로그인에 링크가 없다", what)
			}
		}
		lacks(t, o.choosing(claudeAsks(), adminNamed(t, o)), "/signup")
		w := o.get("/signup?from=connect", nil)
		if got := hidden(t, w); len(got) != 1 || got.Get("from") != "connect" {
			t.Errorf("숨긴 칸 %v", got)
		}
		wrong := o.post("/signup", nil, changed(signupForm("하영"), "from", "connect", "confirm", "다름"))
		if hidden(t, wrong).Get("from") != "connect" {
			t.Error("틀린 폼이 어디서 왔는지 잊었다")
		}
		w = o.post("/signup", nil, changed(signupForm("하영"), "from", "connect"))
		if location(w) != want.at {
			t.Fatalf("%s: %s", mode, location(w))
		}
		wantPage(t, o.get(w.Header().Get("Location"), sessionCookie(w)), 200, "처음 하던 연결을 다시 하세요")
	}
	o := joinable(t, publicURL, SignupOpen)
	lacks(t, o.get("/signup?from=https://evil.example.com", nil), "evil", `type="hidden"`)
	lacks(t, o.get("/login?notice=evil", nil), `role="status"`)
}

// adminNamed gives an account with goodPassword, for the pages that choosing goes through.
func adminNamed(t *testing.T, o *oauth) string {
	t.Helper()
	userWith(t, o.accounts, "쓰는 사람", goodPassword)
	return "쓰는 사람"
}

func TestSignupPage_거절한_까닭과_할_일을_보이고_적은_것은_남긴다(t *testing.T) {
	o := joinable(t, publicURL, SignupRequest)
	addUser(t, o.accounts, "Hayoung")
	for name, x := range map[string]struct {
		form   url.Values
		status int
		text   string
		focus  string
	}{
		"확인이 다르다":     {changed(signupForm("민"), "confirm", "다름"), 422, "비밀번호가 서로 다릅니다.", "password"},
		"짧은 비밀번호":     {changed(signupForm("민"), "password", "짧다", "confirm", "짧다"), 422, "비밀번호는 8자 이상", "password"},
		"빈 아이디":       {signupForm(" "), 422, "아이디는 한 줄", "user"},
		"공백 둘":        {signupForm("kim  minsu"), 422, "공백은 하나씩", "user"},
		"보이지 않는 글자":   {signupForm("관리자\u3164"), 422, "눈에 보이는 글자", "user"},
		"대문자만 다른 아이디": {signupForm("HAYOUNG"), 409, "이미 쓰는 아이디입니다", "user"},
		"긴 말":         {changed(signupForm("민"), "note", strings.Repeat("가", 101)), 422, "100자", "note"},
		"방향을 바꾸는 말":   {changed(signupForm("민"), "note", "가\u202e나"), 422, "100자", "note"},
	} {
		w := o.post("/signup", nil, x.form)
		wantPage(t, w, x.status, x.text, `role="alert"`, `aria-invalid="true"`, `value="`+x.form.Get("user")+`"`, `value="`+x.form.Get("note")+`"`)
		if got := focused(w.Body.String()); !slices.Equal(got, []string{x.focus}) {
			t.Errorf("%s: 초점 %v", name, got)
		}
		lacks(t, w, goodPassword)
	}
	w := o.post("/signup", nil, changed(signupForm(`"><script>alert(1)</script>`), "note", "<img src=x>", "confirm", "다름"))
	wantPage(t, w, 422, `value="&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"`, `value="&lt;img src=x&gt;"`)
	if us := o.users(); len(us) != 2 {
		t.Errorf("%+v", us)
	}
}

// 한계가 찰 때마다 글이 다르고, 두 언어에 있다.
func TestSignupPage_한계가_차면_까닭과_할_일을_알린다(t *testing.T) {
	limits := map[error]struct {
		status int
		retry  string
	}{ErrSignupOften: {429, "3600"}, ErrSignupRush: {429, "3600"}, ErrSignupFull: {503, ""}, ErrManyWaiting: {503, ""}, ErrWaitingHere: {429, ""},
		ErrDiskLow: {503, ""}, ErrNoMeasure: {503, ""}, ErrBusy: {503, "5"}, ErrWaiting: {403, ""}}
	for _, l := range i18n.Langs {
		said := map[string]bool{}
		o := i18n.TIn(l, "web.err.name")
		if v := (&view{Lang: l}); v.T("web.err.user_name") == o || i18n.TIn(l, "server.err.bad_user_name") == i18n.TIn(l, "server.err.bad_name") {
			t.Errorf("%s: 아이디와 연결 이름의 글이 같다", l)
		}
		for err, want := range limits {
			v, h := &view{Lang: l}, http.Header{}
			status, ok := v.refuse(h, err)
			if !ok || status != want.status || h.Get("Retry-After") != want.retry || v.Error == "" || v.Field != "" || said[v.Error] {
				t.Errorf("%s %v: %d %v %q %q", l, err, status, ok, h.Get("Retry-After"), v.Error)
			}
			said[v.Error] = true
		}
	}
	// 디스크는 서버가 잰 것을 따른다
	o := joinable(t, publicURL, SignupOpen)
	o.server.spaces.free = func(string) (int64, error) { return leastFree - 1, nil }
	wantPage(t, o.post("/signup", nil, signupForm("하영")), 503, "디스크에 빈자리가 모자라", `role="alert"`, `value="하영"`)
	if us := o.users(); len(us) != 1 {
		t.Errorf("%+v", us)
	}
}

// http에서는 X-Forwarded-For를 지어내도 한 주소의 가입으로 센다.
func TestSignupPage_http에서_지어낸_주소로_한계를_피하지_못한다(t *testing.T) {
	try := func(o *oauth, i int) int {
		return o.do(ask{method: "POST", path: "/signup", form: signupForm("관리자"), change: func(r *http.Request) {
			r.RemoteAddr = "192.168.0.2:1"
			r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
		}}).Code
	}
	o := joinable(t, "http://192.168.0.10:8377", SignupOpen)
	var got []int
	for i := range 11 {
		got = append(got, try(o, i))
	}
	if want := slices.Concat(slices.Repeat([]int{409}, 10), []int{429}); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	wantPage(t, o.get("/signup", nil), 200, "이 주소는 암호화되지 않습니다")
	proxy, err := ParseProxy("192.168.0.2")
	if err != nil {
		t.Fatal(err)
	}
	o = joinable(t, "http://192.168.0.10:8377", SignupOpen, WithTrustedProxies(proxy))
	for i := range 11 {
		if st := try(o, i); st != 409 {
			t.Errorf("프록시 뒤의 %d번째 손님: %d", i+1, st)
		}
	}
}

func TestWaiting_웹과_컴퓨터와_앱이_비밀번호가_맞을_때만_알린다(t *testing.T) {
	o := joinable(t, publicURL, SignupRequest)
	o.post("/signup", nil, signupForm("하영"))
	const told = "승인을 기다리고 있습니다"
	tries := map[string]func(password string) *httptest.ResponseRecorder{
		"웹": func(password string) *httptest.ResponseRecorder {
			return o.post("/login", nil, url.Values{"user": {"하영"}, "password": {password}})
		},
		"컴퓨터": func(password string) *httptest.ResponseRecorder {
			return o.post(consentPath, nil, with(hidden(t, o.ask(computerAsks(""))), "decision", "login", "user", "하영", "password", password))
		},
		"앱": func(password string) *httptest.ResponseRecorder {
			return o.post(consentPath, nil, with(hidden(t, o.ask(claudeAsks())), "decision", "login", "user", "하영", "password", password))
		},
	}
	for name, try := range tries {
		w := try(goodPassword)
		wantPage(t, w, 403, told, `role="alert"`)
		lacks(t, w, "로그인하지 못했습니다", `value="connect"`)
		if len(w.Result().Cookies()) != 0 || moved(w) {
			t.Errorf("%s: 들어왔다", name)
		}
		w = try(wrongPassword)
		wantPage(t, w, 403, "로그인하지 못했습니다")
		lacks(t, w, told)
	}
	if n := count(t, o.accounts, `SELECT COUNT(*) FROM web_sessions`); n != 0 {
		t.Errorf("웹 로그인 %d", n)
	}
	admin := login(t, o.accounts, "관리자", adminPassword)
	boss, _, err := o.accounts.StartSession(admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.accounts.Approve(boss, mustUser(t, o.accounts, "하영").ID); err != nil {
		t.Fatal(err)
	}
	o.login("하영", goodPassword)
	o.choosing(computerAsks(""), "하영")
	o.choosing(claudeAsks(), "하영")
}

func TestAuthorize_계정의_첫_컴퓨터만_읽기_쓰기가_먼저_골라져_있다(t *testing.T) {
	o := joinable(t, publicURL, SignupOpen)
	chosen := func(v url.Values, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="access" value="(read|write)" checked`).FindAllStringSubmatch(o.choosing(v, name).Body.String(), -1)
		if len(m) != 1 {
			t.Fatalf("고른 것 %v", m)
		}
		return m[0][1]
	}
	first := userWith(t, o.accounts, "하영", goodPassword)
	if got := chosen(claudeAsks(), "하영"); got != "read" {
		t.Errorf("첫 연결인 앱: %s", got)
	}
	if got := chosen(computerAsks(""), "하영"); got != "write" {
		t.Errorf("첫 컴퓨터: %s", got)
	}
	_, d := connect(t, o.accounts, first.ID, "노트북")
	if got := chosen(computerAsks(""), "하영"); got != "read" {
		t.Errorf("두 번째 컴퓨터: %s", got)
	}
	if err := o.accounts.Revoke(first.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if got := chosen(computerAsks(d.ID), "하영"); got != "read" { // 끊은 컴퓨터를 이을 때는 연결이 하나도 없어도 전과 같다
		t.Errorf("이어 가는 연결: %s", got)
	}
	userWith(t, o.accounts, "민", goodPassword)
	o.exchange(codeForm(claudeAsks(), o.agreed(claudeAsks(), "민", AccessRead)))
	if got := chosen(computerAsks(""), "민"); got != "read" {
		t.Errorf("앱 다음의 컴퓨터: %s", got)
	}
}

func TestSignupPage_가입_폼은_비밀번호_관리자가_알아본다(t *testing.T) {
	for mode, want := range map[Signup][]string{SignupOpen: {"user username", "password new-password", "confirm new-password"},
		SignupRequest: {"user username", "password new-password", "confirm new-password", "note off"}} {
		o := joinable(t, publicURL, mode)
		var got []string
		for _, m := range regexp.MustCompile(`<input id="([^"]+)"[^>]*autocomplete="([^"]+)"`).FindAllStringSubmatch(o.get("/signup", nil).Body.String(), -1) {
			got = append(got, m[1]+" "+m[2])
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", mode, got)
		}
	}
}

func TestSignupPage_기록에_아이디와_말과_비밀번호가_없다(t *testing.T) {
	for _, mode := range []Signup{SignupOpen, SignupRequest} {
		o := joinable(t, publicURL, mode)
		form := changed(signupForm("기록에없을이름"), "note", "기록에없을말")
		o.post("/signup", nil, form)
		o.post("/signup", nil, form)
		o.post("/signup", nil, changed(form, "confirm", "다름"))
		o.post("/login", nil, url.Values{"user": {"기록에없을이름"}, "password": {goodPassword}})
		if err := o.accounts.SaveSettings(func(s *Settings) { s.MaxAccounts = 1 }); err != nil {
			t.Fatal(err)
		}
		o.post("/signup", nil, changed(signupForm("기록에없을둘"), "note", "기록에없을말"))
		o.clock.t = o.clock.t.Add(31 * 24 * time.Hour)
		o.server.upkeep(t.Context(), 0)
		logged := o.log.String()
		for _, bad := range []string{"기록에없을", goodPassword, "192.0.2."} {
			if strings.Contains(logged, bad) {
				t.Errorf("기록에 %q가 있다:\n%s", bad, logged)
			}
		}
		if !strings.Contains(logged, "POST /signup 303") || !strings.Contains(logged, "POST /signup 409") {
			t.Errorf("기록이 비었다:\n%s", logged)
		}
	}
}

func TestSignupPage_계정은_만들었는데_로그인을_못_남기면_로그인_화면으로_보낸다(t *testing.T) {
	o := joinable(t, publicURL, SignupOpen)
	if _, err := o.accounts.db.Exec(`CREATE TRIGGER no_session BEFORE INSERT ON web_sessions BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	w := o.post("/signup", nil, signupForm("하영"))
	if location(w) != "303 /login?notice=signed-up" || len(w.Result().Cookies()) != 0 {
		t.Fatalf("%s", location(w))
	}
	wantPage(t, o.get(w.Header().Get("Location"), nil), 200, "가입했습니다.", `type="password"`)
	mustUser(t, o.accounts, "하영")
	w = o.post("/signup", nil, changed(signupForm("민"), "from", "connect"))
	if location(w) != "303 /login?notice=signed-up-connect" {
		t.Fatalf("%s", location(w))
	}
	wantPage(t, o.get(w.Header().Get("Location"), nil), 200, "가입했습니다.", "처음 하던 연결을 다시 하세요")
}

// 기준 25: 실제 해시로, 가입 요청 20개를 한꺼번에 보내는 동안의 로그인.
func TestSignupPage_가입이_몰리는_동안에도_로그인이_된다(t *testing.T) {
	o := joinable(t, publicURL, SignupRequest)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for n := range 20 {
		wg.Go(func() {
			<-start
			if got := location(o.post("/signup", nil, signupForm(fmt.Sprint("손님", n)))); got != "303 /login?notice=requested" {
				t.Errorf("가입: %s", got)
			}
		})
	}
	close(start)
	for range 5 {
		begin := time.Now()
		o.login("관리자", adminPassword)
		if took := time.Since(begin); took > 5*time.Second {
			t.Errorf("로그인에 %v", took)
		}
	}
	wg.Wait()
	if got, err := o.accounts.Applicants(); err != nil || len(got) != 20 {
		t.Errorf("%d %v", len(got), err)
	}
}

func TestSignupPage_영어로도_나온다(t *testing.T) {
	for mode, texts := range map[Signup][]string{SignupOpen: {"<h1>Sign up</h1>"}, SignupRequest: {"<h1>Request an account</h1>", "No email tells you when it is approved."}} {
		o := joinable(t, publicURL, mode)
		w := o.do(ask{method: "GET", path: "/signup", lang: "en"})
		wantPage(t, w, 200, texts...)
		if regexp.MustCompile(`[가-힣]`).MatchString(w.Body.String()) {
			t.Errorf("한글이 남았다:\n%s", w.Body)
		}
	}
}
