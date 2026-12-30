package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// adminPages is a server with the admin 관리자 who is logged in, where people ask to sign up.
func adminPages(t *testing.T) (*oauth, *http.Cookie) {
	t.Helper()
	o := joinable(t, publicURL, SignupRequest)
	return o, o.login("관리자", adminPassword)
}

// member is an account that runs, with a password.
func member(t *testing.T, o *oauth, name string) User {
	t.Helper()
	return userWith(t, o.accounts, name, goodPassword)
}

func requested(t *testing.T, o *oauth, name, note string) User {
	t.Helper()
	u, err := o.accounts.SignUp(name, goodPassword, note, somewhere(), roomy)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// fillStore takes about n more bytes in a memory DB.
func fillStore(t *testing.T, n int) func(*memory.Store) error {
	return func(st *memory.Store) error {
		_, err := st.DB().Exec(fmt.Sprintf(`CREATE TABLE filler AS SELECT zeroblob(%d) AS x`, n))
		return err
	}
}

// adminRoutes are the routes of the users and the settings.
func adminRoutes(s *Server) (out []route) {
	for _, rt := range s.routes() {
		_, at, _ := strings.Cut(rt.pattern, " ")
		if at == "/users" || strings.HasPrefix(at, "/users/") || at == "/settings" {
			out = append(out, rt)
		}
	}
	return out
}

func adminForm(id string) url.Values {
	return url.Values{"user": {"새사람"}, "password": {adminPassword}, "id": {id}, "signup": {"open"}, "accounts": {"3"}, "storage": {"11"}}
}

var codeInLink = regexp.MustCompile(regexp.QuoteMeta(publicURL) + `/password\?code=([0-9A-Z]{5}-[0-9A-Z]{5})`)

func codesOf(t *testing.T, o *oauth, user string) (n int) {
	t.Helper()
	if err := o.accounts.db.QueryRow(`SELECT COUNT(*) FROM password_codes WHERE user_id=?`, user).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func stateNamed(t *testing.T, o *oauth, name string) State {
	t.Helper()
	return mustUser(t, o.accounts, name).State
}

func TestAdminPages_관리자가_아니면_모든_길이_없는_주소와_같은_404다(t *testing.T) {
	o, _ := adminPages(t)
	target := requested(t, o, "요청한사람", "남긴 말")
	member(t, o, "하영")
	c := o.login("하영", goodPassword)
	routes := adminRoutes(o.server)
	if len(routes) < 13 {
		t.Fatalf("관리자의 길이 %d개뿐이다", len(routes))
	}
	before := o.rows()
	absent := o.get("/no-such-page", c)
	if absent.Code != 404 {
		t.Fatal(absent.Code)
	}
	for _, rt := range routes {
		method, at := pathOf(rt.pattern, target.ID)
		var w, out *httptest.ResponseRecorder
		if method == "GET" {
			w, out = o.get(at, c), o.get(at, nil)
		} else {
			w, out = o.post(at, c, adminForm(target.ID)), o.post(at, nil, adminForm(target.ID))
		}
		if w.Code != 404 || w.Body.String() != absent.Body.String() {
			t.Errorf("%s: %d %q", rt.pattern, w.Code, w.Body)
		}
		for _, h := range []string{"Content-Type", "Content-Security-Policy", "X-Frame-Options", "Referrer-Policy", "Cache-Control", "X-Content-Type-Options"} {
			if got, want := w.Header().Get(h), absent.Header().Get(h); got != want {
				t.Errorf("%s: %s %q, 없는 주소는 %q", rt.pattern, h, got, want)
			}
		}
		// 로그인하지 않은 사람은 다른 로그인 화면처럼 로그인으로 간다
		if out.Code != 303 || !strings.HasPrefix(out.Header().Get("Location"), "/login") {
			t.Errorf("%s 로그인 없이: %s", rt.pattern, location(out))
		}
	}
	sameRows(t, "관리자가 아닌 사람", before, o.rows())
}

func TestAdminPages_관리자_표시를_뺀_뒤_남은_로그인은_다음_요청부터_404다(t *testing.T) {
	o, _ := adminPages(t)
	u := member(t, o, "둘째")
	if err := o.accounts.SetAdmin(u.ID, true); err != nil {
		t.Fatal(err)
	}
	c := o.login("둘째", goodPassword)
	target := requested(t, o, "요청한사람", "")
	wantPage(t, o.get("/users", c), 200, "<h1>사용자</h1>")
	if err := o.accounts.SetAdmin(u.ID, false); err != nil {
		t.Fatal(err)
	}
	before := o.rows()
	for _, rt := range adminRoutes(o.server) {
		method, at := pathOf(rt.pattern, target.ID)
		var w *httptest.ResponseRecorder
		if method == "GET" {
			w = o.get(at, c)
		} else {
			w = o.post(at, c, adminForm(target.ID))
		}
		if w.Code != 404 {
			t.Errorf("%s: %d", rt.pattern, w.Code)
		}
	}
	sameRows(t, "표시를 뺀 로그인", before, o.rows())
	lacks(t, o.get("/connections", c), `href="/users"`, `href="/settings"`)
}

func TestAdminPages_다른_사이트에서_보낸_폼은_받지_않는다(t *testing.T) {
	o, c := adminPages(t)
	target := requested(t, o, "요청한사람", "")
	other := member(t, o, "하영")
	before := o.rows()
	for _, at := range []string{"/users/" + target.ID + "/approve", "/users/" + target.ID + "/deny", "/users/deny-all", "/users/new",
		"/users/" + other.ID + "/link", "/users/" + other.ID + "/stop", "/settings", "/account"} {
		w := o.do(ask{method: "POST", path: at, cookie: c, form: adminForm(target.ID), change: func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }})
		if w.Code != 403 {
			t.Errorf("%s: %d", at, w.Code)
		}
	}
	sameRows(t, "다른 사이트", before, o.rows())
}

func TestAdminPages_GET은_아무것도_바꾸지_않는다(t *testing.T) {
	o, c := adminPages(t)
	target := requested(t, o, "요청한사람", "")
	other := member(t, o, "하영")
	before := o.rows()
	for _, rt := range adminRoutes(o.server) {
		for _, id := range []string{target.ID, other.ID} {
			if method, at := pathOf(rt.pattern, id); method == "GET" {
				o.get(at+"?id="+id+"&password=x", c)
			}
		}
	}
	o.get("/account", c)
	sameRows(t, "GET", before, o.rows())
}

func TestUsersPage_승인하면_로그인할_수_있다(t *testing.T) {
	o, c := adminPages(t)
	u := requested(t, o, "minji", "개발팀 민지입니다")
	wantPage(t, o.get("/users", c), 200, "<h1>사용자</h1>", "가입 요청 1건", `<bdi>minji</bdi>`, `<bdi>개발팀 민지입니다</bdi>`, "승인", "거절", "모두 거절", "계정 1개",
		`href="/users/`+u.ID+`/deny"`, `action="/users/`+u.ID+`/approve"`)
	w := o.post("/users/"+u.ID+"/approve", c, nil)
	if w.Code != 303 {
		t.Fatal(location(w), w.Body)
	}
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "가입을 승인했습니다", "계정 2개")
	o.login("minji", goodPassword)
	// 이미 처리한 요청
	wantPage(t, o.post("/users/"+u.ID+"/approve", c, nil), 409, "이미 처리한 가입 요청입니다", `href="/users"`)
	wantPage(t, o.get("/users/"+u.ID+"/deny", c), 409, "이미 처리한 가입 요청입니다")
}

func TestUsersPage_거절하면_같은_아이디로_다시_요청할_수_있다(t *testing.T) {
	o, c := adminPages(t)
	u := requested(t, o, "minji", "")
	wantPage(t, o.get("/users", c), 200, "남긴 말 없음")
	wantPage(t, o.get("/users/"+u.ID+"/deny", c), 200, "minji", "거절할까요", `action="/users/`+u.ID+`/deny"`)
	if stateNamed(t, o, "minji") != StateWaiting {
		t.Fatal("확인 화면이 바꿨다")
	}
	w := o.post("/users/"+u.ID+"/deny", c, nil)
	if w.Code != 303 {
		t.Fatal(location(w))
	}
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "가입 요청을 거절했습니다.")
	if _, err := o.accounts.UserNamed("minji"); !errors.Is(err, ErrNoUser) {
		t.Fatal(err)
	}
	requested(t, o, "minji", "")
}

func TestUsersPage_모두_거절은_확인_화면에_보인_것만_지운다(t *testing.T) {
	o, c := adminPages(t)
	a, b := requested(t, o, "하나", "첫째"), requested(t, o, "두울", "둘째")
	w := o.get("/users/deny-all", c)
	wantPage(t, w, 200, "가입 요청 2건을 모두 거절할까요?", "<bdi>하나</bdi>", "<bdi>첫째</bdi>", `name="id" value="`+a.ID+`"`, `name="id" value="`+b.ID+`"`)
	requested(t, o, "나중", "")
	got := o.post("/users/deny-all", c, url.Values{"id": {a.ID, b.ID}})
	if got.Code != 303 {
		t.Fatal(location(got))
	}
	wantPage(t, o.get(got.Header().Get("Location"), c), 200, "가입 요청을 모두 거절했습니다.")
	left, err := o.accounts.Applicants()
	if err != nil || len(left) != 1 || left[0].Name != "나중" {
		t.Fatalf("%+v %v", left, err)
	}
	// 그사이 모두 처리됐으면 그렇다고 한다
	again := o.post("/users/deny-all", c, url.Values{"id": {a.ID}})
	wantPage(t, o.get(again.Header().Get("Location"), c), 200, "이미 처리한 요청이라 거절한 것이 없습니다.")
}

func TestUsersPage_사용자를_추가하면_링크가_한_번_보인다(t *testing.T) {
	o, c := adminPages(t)
	wantPage(t, o.get("/users/new", c), 200, "<h1>사용자 추가</h1>", `name="user"`)
	w := o.post("/users/new", c, url.Values{"user": {"minji"}})
	wantPage(t, w, 200, "<bdi>minji</bdi>의 비밀번호 링크", "24시간 동안 한 번만", "앞의 링크는 못 쓰게 됩니다", "사용자로 돌아가기")
	m := codeInLink.FindStringSubmatch(w.Body.String())
	if m == nil || w.Header().Get("Location") != "" || w.Header().Get("Refresh") != "" {
		t.Fatalf("링크가 없거나 넘긴다:\n%s", w.Body)
	}
	if strings.Contains(o.log.String(), m[1]) {
		t.Error("기록에 코드가 있다")
	}
	// 새로고침은 링크를 또 만들지 않는다
	u := mustUser(t, o.accounts, "minji")
	wantPage(t, o.post("/users/new", c, url.Values{"user": {"minji"}}), 409, "이미 쓰는 아이디입니다")
	if codesOf(t, o, u.ID) != 1 {
		t.Error(codesOf(t, o, u.ID))
	}
	wantPage(t, o.get("/users", c), 200, "비밀번호 없음")
	if err := o.accounts.SetPassword(m[1], goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	o.login("minji", goodPassword)
	for name, want := range map[string]int{"": 422, "가 나\n다": 422, strings.Repeat("가", 65): 422} {
		if w := o.post("/users/new", c, url.Values{"user": {name}}); w.Code != want {
			t.Errorf("%q: %d", name, w.Code)
		}
	}
}

func TestUserPage_링크는_관리자의_비밀번호를_묻고_만든다(t *testing.T) {
	o, c := adminPages(t)
	u := member(t, o, "jun")
	wantPage(t, o.get("/users/"+u.ID, c), 200, `<h1><bdi>jun</bdi></h1>`, "사용 중", `href="/users/`+u.ID+`/link"`, `href="/users/`+u.ID+`/stop"`, "사용자로 돌아가기")
	wantPage(t, o.get("/users/"+u.ID+"/link", c), 200, `type="password"`, `autocomplete="current-password"`)
	wantPage(t, o.post("/users/"+u.ID+"/link", c, url.Values{"password": {wrongPassword}}), 403, "비밀번호를 확인해 주세요")
	if codesOf(t, o, u.ID) != 0 {
		t.Fatal("틀린 비밀번호로 만들었다")
	}
	w := o.post("/users/"+u.ID+"/link", c, url.Values{"password": {adminPassword}})
	wantPage(t, w, 200, "<bdi>jun</bdi>의 비밀번호 링크", "30분 동안 한 번만", "새로고침하면")
	m := codeInLink.FindStringSubmatch(w.Body.String())
	if m == nil || w.Header().Get("Location") != "" {
		t.Fatalf("링크가 없다:\n%s", w.Body)
	}
	for _, secret := range []string{m[1], adminPassword, wrongPassword} {
		if strings.Contains(o.log.String(), secret) {
			t.Error("기록에 비밀이 있다")
		}
	}
	if err := o.accounts.SetPassword(m[1], "새로 정한 비밀번호입니다", somewhere(), false); err != nil {
		t.Fatal(err)
	}
}

func TestUserPage_다른_관리자와_멈춘_계정과_대기_계정에는_링크를_만들지_않는다(t *testing.T) {
	o, c := adminPages(t)
	other := member(t, o, "둘째")
	if err := o.accounts.SetAdmin(other.ID, true); err != nil {
		t.Fatal(err)
	}
	stopped := member(t, o, "멈춤이")
	if err := o.accounts.SetDisabled(stopped.ID, true); err != nil {
		t.Fatal(err)
	}
	pending := requested(t, o, "대기자", "")
	for _, x := range []struct {
		name string
		u    User
		text string
	}{{"다른 관리자", other, "다른 관리자의 비밀번호 링크는 만들 수 없습니다"}, {"중지", stopped, "중지한 계정에는 비밀번호 링크를 만들 수 없습니다"},
		{"대기", pending, "승인을 기다리는 계정에는 비밀번호 링크를 만들 수 없습니다"}} {
		lacks(t, o.get("/users/"+x.u.ID, c), "/users/"+x.u.ID+"/link")
		w := o.get("/users/"+x.u.ID+"/link", c)
		wantPage(t, w, 409, x.text)
		lacks(t, w, `type="password"`)
		for _, password := range []string{adminPassword, wrongPassword} {
			w = o.post("/users/"+x.u.ID+"/link", c, url.Values{"password": {password}})
			wantPage(t, w, 409, x.text)
			if strings.Contains(w.Body.String(), "승인을 기다리고 있습니다") || codeInLink.MatchString(w.Body.String()) {
				t.Errorf("%s: %s", x.name, w.Body)
			}
		}
		if codesOf(t, o, x.u.ID) != 0 {
			t.Errorf("%s: 코드가 생겼다", x.name)
		}
	}
	wantPage(t, o.get("/users/"+pending.ID, c), 200, "승인 대기", `action="/users/`+pending.ID+`/approve"`)
	wantPage(t, o.get("/users/"+stopped.ID, c), 200, "중지", `action="/users/`+stopped.ID+`/resume"`)
	wantPage(t, o.get("/users/u-000000000000", c), 404, "그런 계정이 없습니다")
}

func TestUserPage_틀린_관리자_비밀번호는_시도_제한에_든다(t *testing.T) {
	o, c := adminPages(t)
	u := member(t, o, "jun")
	try := func(password string) *httptest.ResponseRecorder {
		return o.do(ask{method: "POST", path: "/users/" + u.ID + "/link", cookie: c, form: url.Values{"password": {password}},
			change: func(r *http.Request) { r.RemoteAddr = "198.51.100.9:1000" }})
	}
	for range 5 {
		if w := try(wrongPassword); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	locked := try(adminPassword) // 다섯 번 틀려 잠겼다
	wantPage(t, locked, 403, "비밀번호를 확인해 주세요", "내 비밀번호")
	lacks(t, locked, "아이디와 비밀번호") // 아이디를 묻지 않은 화면이다
	for range 4 {
		try(wrongPassword)
	}
	wantPage(t, try(adminPassword), 429, "시도가 너무 많습니다")
	if codesOf(t, o, u.ID) != 0 {
		t.Error("코드가 생겼다")
	}
}

func TestUserPage_중지하면_모두_막히고_다시_사용하면_이어진다(t *testing.T) {
	o, c := adminPages(t)
	u := member(t, o, "jun")
	mine := o.login("jun", goodPassword)
	token, d := connect(t, o.accounts, u.ID, "노트북")
	wantPage(t, o.get("/users/"+u.ID+"/stop", c), 200, "<bdi>jun</bdi> 계정을 중지할까요?", "기억은 남습니다", `action="/users/`+u.ID+`/stop"`)
	if stateNamed(t, o, "jun") != StateActive {
		t.Fatal("확인 화면이 바꿨다")
	}
	w := o.post("/users/"+u.ID+"/stop", c, nil)
	if w.Code != 303 {
		t.Fatal(location(w), w.Body)
	}
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "계정을 중지했습니다", "중지")
	if got := location(o.get("/connections", mine)); !strings.HasPrefix(got, "303 /login") {
		t.Error("웹:", got)
	}
	if _, err := o.accounts.Authenticate(token); !errors.Is(err, ErrUnauthorized) {
		t.Error("컴퓨터:", err)
	}
	w = o.post("/users/"+u.ID+"/resume", c, nil)
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "다시 사용합니다")
	if got := connection(t, o.accounts, u, d); got != "write" {
		t.Error(got)
	}
	if _, err := o.accounts.Authenticate(token); err != nil {
		t.Error(err)
	}
	if got := location(o.get("/connections", mine)); !strings.HasPrefix(got, "303 /login") {
		t.Error("웹은 다시 로그인한다:", got)
	}
}

func TestUserPage_자기_자신은_멈추지_못한다(t *testing.T) {
	o, c := adminPages(t)
	me := mustUser(t, o.accounts, "관리자")
	w := o.get("/users/"+me.ID, c)
	wantPage(t, w, 200, "내 비밀번호는", `href="/account"`)
	lacks(t, w, "/users/"+me.ID+"/stop", "/users/"+me.ID+"/link")
	wantPage(t, o.get("/users/"+me.ID+"/stop", c), 409, "지금 로그인한 계정은 중지할 수 없습니다")
	wantPage(t, o.post("/users/"+me.ID+"/stop", c, nil), 409, "지금 로그인한 계정은 중지할 수 없습니다")
	if stateNamed(t, o, "관리자") != StateActive {
		t.Error("멈췄다")
	}
	// 관리자가 둘이면 다른 쪽은 멈출 수 있고, 남은 하나가 마지막 관리자다
	other := member(t, o, "둘째")
	if err := o.accounts.SetAdmin(other.ID, true); err != nil {
		t.Fatal(err)
	}
	if w := o.post("/users/"+other.ID+"/stop", c, nil); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	wantPage(t, o.post("/users/"+me.ID+"/stop", c, nil), 409, "지금 로그인한 계정은 중지할 수 없습니다")
}

func TestSettingsPage_가입_방식과_한계를_바꾼다(t *testing.T) {
	o, c := adminPages(t)
	wantPage(t, o.get("/settings", c), 200, "<h1>설정</h1>", "저장하면 바로 적용됩니다.", `value="request" checked`, `name="accounts" value="50"`, `name="storage" value="200"`)
	save := func(signup, accounts, storage string) *httptest.ResponseRecorder {
		return o.post("/settings", c, edited(shownSettings(t, o, c), "signup", signup, "accounts", accounts, "storage", storage))
	}
	w := save("open", "1", "10")
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "저장했습니다.", `value="open" checked`)
	wantPage(t, o.get("/signup", nil), 200, "<h1>가입</h1>")
	if w := save("closed", "10000", "100000"); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	wantPage(t, o.get("/signup", nil), 404)
	want, err := o.accounts.Settings()
	if err != nil || want.MaxAccounts != 10000 || want.MaxBytes != 100000<<20 || want.Signup != SignupClosed {
		t.Fatalf("%+v %v", want, err)
	}
	before := o.rows()
	for _, x := range []struct {
		accounts, storage, field, text string
	}{
		{"0", "200", "accounts", "1에서 10,000"}, {"10001", "200", "accounts", "1에서 10,000"}, {"-1", "200", "accounts", "1에서 10,000"},
		{"많이", "200", "accounts", "1에서 10,000"}, {"", "200", "accounts", "1에서 10,000"}, {"1.5", "200", "accounts", "1에서 10,000"},
		{"99999999999999999999", "200", "accounts", "1에서 10,000"},
		{"5", "9", "storage", "10에서 100,000"}, {"5", "100001", "storage", "10에서 100,000"}, {"5", "0", "storage", "10에서 100,000"},
		{"5", "200MB", "storage", "10에서 100,000"}, {"5", "17592186044426", "storage", "10에서 100,000"},
		{"5", "99999999999999999999", "storage", "10에서 100,000"},
	} {
		w := save("open", x.accounts, x.storage)
		wantPage(t, w, 422, x.text, `id="`+x.field+`"`, `value="`+x.accounts+`"`, `value="`+x.storage+`"`, `value="open" checked`)
		if !regexp.MustCompile(`<input id="` + x.field + `"[^>]*aria-invalid="true"`).MatchString(w.Body.String()) {
			t.Errorf("%+v: 틀린 칸을 가리키지 않는다:\n%s", x, w.Body)
		}
	}
	wantPage(t, save("admin", "5", "200"), 400)
	sameRows(t, "틀린 설정", before, o.rows())
}

// 올리면서 큰 계정에 맞춰 둔 용량은 범위를 넘거나 MB로 떨어지지 않을 수 있다. 그대로 두고 다른 것을 고친다.
func TestSettingsPage_그대로_둔_용량은_바꾸지_않는다(t *testing.T) {
	o, c := adminPages(t)
	const odd = int64(200000<<20 + 12345)
	if _, err := o.accounts.db.Exec(`INSERT INTO settings(key, value) VALUES('max_bytes', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, odd); err != nil {
		t.Fatal(err)
	}
	wantPage(t, o.get("/settings", c), 200, `name="storage" value="200000"`)
	if w := o.post("/settings", c, edited(shownSettings(t, o, c), "signup", "open", "accounts", "7")); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	if got, err := o.accounts.Settings(); err != nil || got.MaxBytes != odd || got.MaxAccounts != 7 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestAccountPage_비밀번호를_바꾸면_다른_브라우저만_끝나고_연결은_이어진다(t *testing.T) {
	o, _ := adminPages(t)
	u := member(t, o, "jun")
	here, there := o.login("jun", goodPassword), o.login("jun", goodPassword)
	token, _ := connect(t, o.accounts, u.ID, "노트북")
	w := o.get("/account", here)
	wantPage(t, w, 200, "<h1>내 계정</h1>", "연결한 컴퓨터와 앱은 그대로 씁니다", "지금 비밀번호", "새 비밀번호 확인",
		`autocomplete="current-password"`, `autocomplete="new-password"`, "비밀번호 바꾸기")
	const next = "새로 정하는 비밀번호입니다"
	form := func(current, password, confirm string) url.Values {
		return url.Values{"current": {current}, "password": {password}, "confirm": {confirm}}
	}
	before := o.rows()
	for _, x := range []struct {
		form   url.Values
		status int
		text   string
		field  string
	}{
		{form(wrongPassword, next, next), 403, "지금 비밀번호를 확인해 주세요", "current"},
		{form(goodPassword, "1234567", "1234567"), 422, "8자 이상", "password"},
		{form(goodPassword, next, next+"x"), 422, "비밀번호가 서로 다릅니다", "confirm"},
	} {
		w := o.post("/account", here, x.form)
		wantPage(t, w, x.status, x.text)
		if !regexp.MustCompile(`<input id="` + x.field + `"[^>]*aria-invalid="true"`).MatchString(w.Body.String()) {
			t.Errorf("%s: %s", x.field, w.Body)
		}
		lacks(t, w, next, wrongPassword)
	}
	rows := o.rows()
	for k := range rows {
		if strings.HasPrefix(k, "login_failures") {
			delete(rows, k)
		}
	}
	sameRows(t, "거절한 바꾸기", before, rows)
	w = o.post("/account", here, form(goodPassword, next, next))
	if location(w) != "303 /account?notice=changed" {
		t.Fatal(location(w), w.Body)
	}
	wantPage(t, o.get(w.Header().Get("Location"), here), 200, "비밀번호를 바꿨습니다")
	if got := location(o.get("/connections", there)); !strings.HasPrefix(got, "303 /login") {
		t.Error("다른 브라우저:", got)
	}
	if w := o.do(ask{method: "GET", path: cloudapi.PathChanges, change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }}); w.Code != 200 {
		t.Error("컴퓨터:", w.Code)
	}
	o.login("jun", next)
}

func TestMenu_대기_건수가_관리자의_모든_화면에_있다(t *testing.T) {
	o, c := adminPages(t)
	me := mustUser(t, o.accounts, "관리자")
	_, d := connect(t, o.accounts, me.ID, "노트북")
	u := member(t, o, "jun")
	mine := o.login("jun", goodPassword)
	for _, name := range []string{"하나", "두울", "셋"} {
		requested(t, o, name, "")
	}
	for _, at := range []string{"/connections", "/connections/" + d.ID + "/revoke", "/users", "/users/new", "/users/" + u.ID, "/users/" + u.ID + "/stop",
		"/users/" + u.ID + "/link", "/users/deny-all", "/settings", "/account"} {
		wantPage(t, o.get(at, c), 200, `<nav class="menu"`, `href="/users"`, `>3</b>`, `href="/settings"`, `href="/account"`, "<span>관리자</span>")
	}
	wantPage(t, o.get("/users", c), 200, `<a href="/users" aria-current="page">`)
	wantPage(t, o.get("/account", c), 200, `<a href="/account" aria-current="page">`)
	for _, at := range []string{"/connections", "/account"} {
		w := o.get(at, mine)
		wantPage(t, w, 200, `href="/connections"`, `href="/account"`, "<span>jun</span>")
		lacks(t, w, `href="/users"`, `href="/settings"`, ">3</b>")
	}
	lacks(t, o.get("/login", nil), `class="menu"`)
}

func TestUsersPage_영어로도_나온다(t *testing.T) {
	o, c := adminPages(t)
	u := member(t, o, "jun")
	requested(t, o, "minji", "")
	hangul := regexp.MustCompile(`[가-힣]+`)
	for _, at := range []string{"/users", "/users/new", "/users/" + u.ID, "/users/" + u.ID + "/stop", "/users/" + u.ID + "/link", "/users/deny-all", "/settings", "/account"} {
		w := o.do(ask{method: "GET", path: at, cookie: c, lang: "en"})
		wantPage(t, w, 200, `<html lang="en">`)
		if got := hangul.FindAllString(strings.NewReplacer("관리자", "", ">관<", "><").Replace(w.Body.String()), -1); got != nil {
			t.Errorf("%s: 영어 화면의 한글 %v", at, got)
		}
	}
}

func TestUsersPage_모르는_사람의_글은_글자로만_보인다(t *testing.T) {
	o, c := adminPages(t)
	const name, note = `<script>alert(1)</script>`, `<img src=x onerror=1> אבג"`
	u := requested(t, o, name, note)
	for _, at := range []string{"/users", "/users/" + u.ID, "/users/" + u.ID + "/deny", "/users/deny-all"} {
		w := o.get(at, c)
		wantPage(t, w, 200, "<bdi>&lt;script&gt;alert(1)&lt;/script&gt;</bdi>")
		lacks(t, w, "<script", "<img")
		if strings.Contains(w.Body.String(), "אבג") && !regexp.MustCompile(`<bdi>[^<]*אבג[^<]*</bdi>`).MatchString(w.Body.String()) {
			t.Errorf("%s: 방향이 바뀌는 글을 가두지 않았다", at)
		}
	}
	o.post("/users/"+u.ID+"/approve", c, nil)
	for _, at := range []string{"/users", "/users/" + u.ID, "/users/" + u.ID + "/stop", "/users/" + u.ID + "/link"} {
		lacks(t, o.get(at, c), "<script")
	}
	if log := o.log.String(); strings.Contains(log, "script") || strings.Contains(log, "אבג") {
		t.Errorf("기록에 글이 있다:\n%s", log)
	}
}

func TestUsersPage_디스크가_모자라면_관리자_화면이_알린다(t *testing.T) {
	o, c := adminPages(t)
	const low, unread = "서버의 디스크에 빈자리가 모자랍니다", "디스크의 빈자리를 재지 못합니다"
	lacks(t, o.get("/users", c), low, unread)
	o.server.spaces.free = func(string) (int64, error) { return leastFree - 1, nil }
	for _, at := range []string{"/users", "/settings"} {
		wantPage(t, o.get(at, c), 200, low)
	}
	o.server.spaces.free = func(string) (int64, error) { return 0, errors.New("읽지 못함") }
	wantPage(t, o.get("/users", c), 200, unread)
	member(t, o, "jun")
	lacks(t, o.get("/account", o.login("jun", goodPassword)), low, unread)
}

func TestUsersPage_쓴_용량을_보이고_폴더를_만들지_않는다(t *testing.T) {
	o, c := adminPages(t)
	unused := member(t, o, "안쓴사람")
	user := member(t, o, "jun")
	token, _ := connect(t, o.accounts, user.ID, "노트북")
	id, err := o.accounts.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.server.spaces.with(id.Space, fillStore(t, 3<<20)); err != nil {
		t.Fatal(err)
	}
	broken := member(t, o, "깨진사람")
	home := filepath.Join(o.server.spaces.dir, "spaces", broken.Space)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "memory.db"), []byte(strings.Repeat("DB가 아니다", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	w := o.get("/users", c)
	wantPage(t, w, 200, "200MB 가운데 0MB", "200MB 가운데 3MB", "용량을 읽지 못함", "<bdi>깨진사람</bdi>")
	if _, err := os.Stat(filepath.Join(o.server.spaces.dir, "spaces", unused.Space)); !errors.Is(err, os.ErrNotExist) {
		t.Error("목록이 폴더를 만들었다:", err)
	}
	wantPage(t, o.get("/users/"+user.ID, c), 200, "200MB 가운데 3MB", "연결 1개")
	wantPage(t, o.get("/users/"+broken.ID, c), 200, "용량을 읽지 못함")
	// 관리자는 제한이 없어 쓴 크기만 보인다
	lacks(t, o.get("/users/"+mustUser(t, o.accounts, "관리자").ID, c), "200MB 가운데")
}

func TestUsersPage_계정_쉰_개와_대기_백_건도_보인다(t *testing.T) {
	o, c := adminPages(t)
	fill(t, o.accounts, 49, StateActive, "198.51.100.1")
	fill(t, o.accounts, 100, StateWaiting, "198.51.100.2")
	begin := time.Now()
	w := o.get("/users", c)
	t.Log("목록:", time.Since(begin))
	wantPage(t, w, 200, "<h2>가입 요청 100건</h2>", "계정 50개", `>100</b>`)
	if n := strings.Count(w.Body.String(), `/approve"`); n != 100 {
		t.Error("승인 단추", n)
	}
	all := o.get("/users/deny-all", c)
	form := url.Values{}
	for _, m := range hiddenInput.FindAllStringSubmatch(all.Body.String(), -1) {
		if m[1] == "id" {
			form.Add("id", m[2])
		}
	}
	if len(form["id"]) != 100 {
		t.Fatal(len(form["id"]))
	}
	if w := o.post("/users/deny-all", c, form); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if left, err := o.accounts.Applicants(); err != nil || len(left) != 0 {
		t.Fatal(len(left), err)
	}
}

// shownSettings is the form of the settings page as it is opened now, sent as it is.
func shownSettings(t *testing.T, o *oauth, c *http.Cookie) url.Values {
	t.Helper()
	body := o.get("/settings", c).Body.String()
	form := url.Values{}
	for _, m := range hiddenInput.FindAllStringSubmatch(body, -1) {
		form.Set(m[1], m[2])
	}
	for _, m := range regexp.MustCompile(`<input type="radio" name="(signup)" value="([a-z]+)" checked|<input id="[a-z]+" name="(accounts|storage)" value="([0-9]*)"`).FindAllStringSubmatch(body, -1) {
		form.Set(m[1]+m[3], m[2]+m[4])
	}
	for _, name := range []string{"signup", "accounts", "storage"} {
		if form.Get(name) == "" || form.Get("was_"+name) != form.Get(name) {
			t.Fatalf("%s: 화면에 %q, 함께 보내는 값 %q", name, form.Get(name), form.Get("was_"+name))
		}
	}
	return form
}

// edited is form with the fields a person changed, given as name and value.
func edited(form url.Values, changes ...string) url.Values {
	out := url.Values{}
	for k, v := range form {
		out[k] = v
	}
	for i := 0; i < len(changes); i += 2 {
		out.Set(changes[i], changes[i+1])
	}
	return out
}

// 화면을 연 사이 다른 관리자나 명령이 바꾼 것을 옛 화면이 되돌리지 않는다.
func TestSettingsPage_옛_화면은_사람이_바꾼_칸만_바꾼다(t *testing.T) {
	type values struct {
		signup            Signup
		accounts, storage int
	}
	start := values{SignupRequest, 50, 200}
	for name, x := range map[string]struct {
		elsewhere func(*Settings)
		changes   []string
		status    int
		want      values
		says      []string
	}{
		"가입을 닫은 뒤 용량만": {func(s *Settings) { s.Signup = SignupClosed }, []string{"storage", "300"}, 303,
			values{SignupClosed, 50, 300}, nil},
		"계정 수를 바꾼 뒤 가입 방식만": {func(s *Settings) { s.MaxAccounts = 7 }, []string{"signup", "open"}, 303,
			values{SignupOpen, 7, 200}, nil},
		"용량을 바꾼 뒤 계정 수만": {func(s *Settings) { s.MaxBytes = 500 << 20 }, []string{"accounts", "9"}, 303,
			values{SignupRequest, 9, 500}, nil},
		"아무것도 바꾸지 않고 저장": {func(s *Settings) { s.Signup, s.MaxAccounts, s.MaxBytes = SignupClosed, 7, 500<<20 }, nil, 303,
			values{SignupClosed, 7, 500}, nil},
		"같은 값으로 바꾼 칸": {func(s *Settings) { s.MaxAccounts = 9 }, []string{"accounts", "9"}, 303,
			values{SignupRequest, 9, 200}, nil},
		"가입 방식이 겹친다": {func(s *Settings) { s.Signup = SignupClosed }, []string{"signup", "open"}, 409,
			values{SignupClosed, 50, 200}, []string{"가입 방식", `value="closed" checked`}},
		"계정 수가 겹친다": {func(s *Settings) { s.MaxAccounts = 7 }, []string{"accounts", "9"}, 409,
			values{SignupRequest, 7, 200}, []string{"계정 수", `name="accounts" value="7"`}},
		"용량이 겹친다": {func(s *Settings) { s.MaxBytes = 500 << 20 }, []string{"storage", "300"}, 409,
			values{SignupRequest, 50, 500}, []string{"저장 용량", `name="storage" value="500"`}},
		"한 칸은 겹치고 한 칸은 겹치지 않는다": {func(s *Settings) { s.MaxAccounts = 7 }, []string{"accounts", "9", "storage", "300"}, 409,
			values{SignupRequest, 7, 200}, []string{"계정 수", `name="accounts" value="7"`, `name="storage" value="200"`}},
	} {
		t.Run(name, func(t *testing.T) {
			o, c := adminPages(t)
			if err := o.accounts.SaveSettings(func(s *Settings) { s.MaxAccounts, s.MaxBytes = start.accounts, int64(start.storage)<<20 }); err != nil {
				t.Fatal(err)
			}
			form := shownSettings(t, o, c)
			if err := o.accounts.SaveSettings(x.elsewhere); err != nil {
				t.Fatal(err)
			}
			w := o.post("/settings", c, edited(form, x.changes...))
			if w.Code != x.status {
				t.Fatal(w.Code, w.Body)
			}
			if x.status == 409 {
				wantPage(t, w, x.status, x.says...)
				wantPage(t, w, 409, "저장하지 않았습니다", "지금 값을 다시 보이니", "바꿀 칸을 다시 고친 뒤 저장해 주세요")
				// 지금 값을 보인 화면에서 다시 저장할 수 있다
				for _, field := range []string{"signup", "accounts", "storage"} {
					if !strings.Contains(w.Body.String(), `name="was_`+field+`"`) {
						t.Error("was_" + field)
					}
				}
			}
			got, err := o.accounts.Settings()
			if now := (values{got.Signup, got.MaxAccounts, int(got.MaxBytes >> 20)}); err != nil || now != x.want {
				t.Errorf("%+v, 바라는 것 %+v (%v)", now, x.want, err)
			}
		})
	}
}

// 틀린 값으로 다시 보인 화면에서 사람이 바꾸지 않은 칸은 지금 값이다. 옛 값이 골라져 있으면 그사이 닫힌 가입이 열린 것으로
// 보인다. 바꾼 칸은 넣은 값과 처음 본 값을 지녀, 다시 보낼 때도 겹침을 안다.
func TestSettingsPage_틀린_값_화면의_바꾸지_않은_칸은_지금_값이다(t *testing.T) {
	o, c := adminPages(t)
	form := shownSettings(t, o, c)
	if err := o.accounts.SaveSettings(func(s *Settings) { s.Signup, s.MaxAccounts, s.MaxBytes = SignupClosed, 7, 500<<20 }); err != nil {
		t.Fatal(err)
	}
	w := o.post("/settings", c, edited(form, "accounts", "0"))
	wantPage(t, w, 422, `value="closed" checked`, `name="was_signup" value="closed"`, `name="storage" value="500"`,
		`name="was_storage" value="500"`, `name="accounts" value="0"`, `name="was_accounts" value="50"`)
	w = o.post("/settings", c, edited(form, "storage", "9", "signup", "open"))
	wantPage(t, w, 422, `value="open" checked`, `name="was_signup" value="request"`, `name="storage" value="9"`,
		`name="was_storage" value="200"`, `name="accounts" value="7"`, `name="was_accounts" value="7"`)
}

// 틀린 값으로 다시 보인 화면에서 바꾼 칸은 처음에 본 값을 그대로 지닌다: 고쳐 보낼 때도 그 값과 견준다.
func TestSettingsPage_다시_보인_화면도_처음_본_값과_견준다(t *testing.T) {
	o, c := adminPages(t)
	w := o.post("/settings", c, edited(shownSettings(t, o, c), "accounts", "0"))
	wantPage(t, w, 422, `name="was_accounts" value="50"`, `name="was_signup" value="request"`, `name="was_storage" value="200"`)
	wantPage(t, o.post("/settings", c, url.Values{"signup": {"open"}, "accounts": {"5"}, "storage": {"200"}}), 400)
}

// 승인을 알리는 메일이 없다는 것을 관리자가 승인하기 전과 뒤에 본다.
func TestUsersPage_승인은_직접_알려야_한다고_말한다(t *testing.T) {
	o, c := adminPages(t)
	wantPage(t, o.get("/users", c), 200)
	lacks(t, o.get("/users", c), "메일")
	u := requested(t, o, "minji", "")
	const before = "승인을 알리는 메일은 가지 않습니다. 승인한 뒤 직접 알려 주세요."
	wantPage(t, o.get("/users", c), 200, before)
	wantPage(t, o.get("/users/"+u.ID, c), 200, before)
	w := o.post("/users/"+u.ID+"/approve", c, nil)
	wantPage(t, o.get(w.Header().Get("Location"), c), 200, "가입을 승인했습니다", "직접 알려 주세요")
}

func TestAccountPage_같은_폼을_두_번_보내도_바뀐_것으로_답한다(t *testing.T) {
	o, _ := adminPages(t)
	member(t, o, "jun")
	here, there := o.login("jun", goodPassword), o.login("jun", goodPassword)
	const next = "새로 정하는 비밀번호입니다"
	form := func(current, password string) url.Values {
		return url.Values{"current": {current}, "password": {password}, "confirm": {password}}
	}
	failures := func() (n int) {
		if err := o.accounts.db.QueryRow(`SELECT COALESCE(SUM(count), 0) FROM login_failures`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range 2 {
		if w := o.post("/account", here, form(goodPassword, next)); location(w) != "303 /account?notice=changed" {
			t.Fatal(location(w), w.Body)
		}
	}
	// 둘 다 틀리면 실패 하나다
	n := failures()
	wantPage(t, o.post("/account", here, form(wrongPassword, "그것도 아닌 비밀번호")), 403, "지금 비밀번호를 확인해 주세요")
	if failures() != n+1 {
		t.Error("실패", n, failures())
	}
	// 옛 비밀번호를 모르면 새 비밀번호를 맞혀도 알려 주지 않는다
	wantPage(t, o.post("/account", here, form(wrongPassword, next)), 403, "지금 비밀번호를 확인해 주세요")
	// 다른 로그인에서 온 것은 두 번 보낸 것이 아니다
	other := o.login("jun", next)
	wantPage(t, o.post("/account", other, form(goodPassword, next)), 403, "지금 비밀번호를 확인해 주세요")
	lacks(t, o.get("/connections", there), "비밀번호를 바꿨습니다")
	// 잠긴 뒤에는 두 번 보낸 것도 받지 않는다
	for range 5 {
		o.post("/account", other, form(wrongPassword, "그것도 아닌 비밀번호"))
	}
	wantPage(t, o.post("/account", here, form(goodPassword, next)), 403)
}

// 두 번 눌러 두 요청이 함께 와도 둘 다 바뀐 것이다.
func TestAccountPage_함께_온_같은_폼도_둘_다_바뀐_것이다(t *testing.T) {
	o, _ := adminPages(t)
	member(t, o, "jun")
	password := goodPassword
	for i := range 3 {
		here := o.login("jun", password)
		next := fmt.Sprintf("새로 정하는 비밀번호 %d번", i)
		done := make(chan error, 2)
		for range 2 {
			go func(current string) { done <- o.accounts.ChangePassword(here.Value, current, next, somewhere()) }(password)
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		password = next
	}
}

func TestUsersPage_이미_있는_이름을_추가하면_그_사용자로_가는_길을_보인다(t *testing.T) {
	o, c := adminPages(t)
	u := member(t, o, "jun")
	for _, name := range []string{"jun", " JUN "} {
		wantPage(t, o.post("/users/new", c, url.Values{"user": {name}}), 409, "이미 쓰는 아이디입니다", `href="/users/`+u.ID+`"`, "<bdi>jun</bdi>")
	}
	lacks(t, o.post("/users/new", c, url.Values{"user": {""}}), `href="/users/`+u.ID+`"`)
}

// 화면을 연 사이 상태가 바뀌었거나, 화면에 없는 요청을 보낸 경우다.
func TestAdminPages_옛_화면에서_온_요청은_바뀐_것을_말한다(t *testing.T) {
	o, c := adminPages(t)
	approved, denied, waiting := requested(t, o, "minji", ""), requested(t, o, "jun", ""), requested(t, o, "seoyeon", "")
	for _, u := range []User{approved, denied} {
		wantPage(t, o.get("/users/"+u.ID+"/deny", c), 200)
	}
	if err := o.accounts.Approve(c.Value, approved.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.accounts.Deny(c.Value, []string{denied.ID}); err != nil {
		t.Fatal(err)
	}
	before := o.rows()
	for _, path := range []string{"/users/" + approved.ID + "/deny", "/users/" + denied.ID + "/deny", "/users/" + approved.ID + "/approve",
		"/users/" + denied.ID + "/approve"} {
		wantPage(t, o.post(path, c, nil), 409, "이미 처리한 가입 요청입니다", `href="/users"`)
	}
	const notYet = "승인을 기다리는 계정은 중지할 수 없습니다"
	wantPage(t, o.get("/users/"+waiting.ID+"/stop", c), 409, notYet)
	wantPage(t, o.post("/users/"+waiting.ID+"/stop", c, nil), 409, notYet)
	wantPage(t, o.post("/users/"+waiting.ID+"/resume", c, nil), 409, notYet)
	wantPage(t, o.post("/users/"+denied.ID+"/stop", c, nil), 404, "그런 계정이 없습니다")
	sameRows(t, "옛 화면", before, o.rows())
}

// 마지막 관리자를 중지하는 것은 화면으로는 닿지 않는다: 부른 사람이 쓰는 관리자이고 자기 자신은 ErrSelf다. 메서드가 그렇게 답하면
// 서버 오류가 아니라 까닭을 말한다.
func TestAdminPages_마지막_관리자_오류는_까닭을_말한다(t *testing.T) {
	o, _ := adminPages(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/users/u/stop", nil)
	r.Header.Set("Accept-Language", "ko")
	o.server.stopped(w, r, "stopped", ErrLastAdmin)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "마지막 관리자는 중지할 수 없습니다") {
		t.Error(w.Code, w.Body)
	}
}

// 누를 때 화면이 튀지 않게, 관리 화면은 목록과 같은 넓은 틀이다.
func TestAdminPages_확인과_추가_화면도_같은_틀이다(t *testing.T) {
	o, c := adminPages(t)
	u := member(t, o, "jun")
	waiting := requested(t, o, "minji", "")
	for _, path := range []string{"/users/new", "/users/" + u.ID + "/link", "/users/" + u.ID + "/stop", "/users/" + waiting.ID + "/deny",
		"/users/deny-all", "/users/u-ffffffffffff"} {
		if body := o.get(path, c).Body.String(); !regexp.MustCompile(`<body class="page-[a-z]+ wide">`).MatchString(body) {
			t.Error(path, "좁은 틀이다")
		}
	}
}

// 좁은 화면에서 「0」과 「MB」가 다른 줄로 갈리지 않는다.
func TestUsersPage_영어의_숫자와_단위는_갈리지_않는다(t *testing.T) {
	o, c := adminPages(t)
	member(t, o, "jun")
	english := func(path string) string {
		return o.do(ask{method: "GET", path: path, cookie: c, change: func(r *http.Request) { r.Header.Set("Accept-Language", "en") }}).Body.String()
	}
	for _, path := range []string{"/users", "/settings"} {
		body := english(path)
		if regexp.MustCompile(`[0-9] MB`).MatchString(body) || !regexp.MustCompile("[0-9]\u00a0MB").MatchString(body) {
			t.Error(path, "갈릴 수 있다")
		}
	}
}

// 셈은 가입으로 만든 계정만이 아니라 쓰는 계정 모두다. 글이 그 뜻이어야 관리자가 지금 계정보다 작은 수를 넣지 않는다.
func TestSettingsPage_계정_수의_글은_쓰는_계정_모두를_센다고_말한다(t *testing.T) {
	o, c := adminPages(t)
	wantPage(t, o.get("/settings", c), 200, `<label for="accounts">가입을 받는 계정 수</label>`,
		`<p class="hint" id="accounts-hint">쓰는 계정이 이 수가 되면 가입을 받지 않습니다. 관리자는 더 만들고 승인할 수 있습니다.</p>`,
		`aria-describedby="accounts-hint"`)
	w := o.post("/settings", c, edited(shownSettings(t, o, c), "accounts", "0"))
	wantPage(t, w, 422, `aria-describedby="form-error accounts-hint"`)
}
