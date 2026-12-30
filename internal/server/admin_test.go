package server

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"golang.org/x/text/unicode/norm"
)

const adminPassword = "관리자의 비밀번호 하나"

func firstAdmin(name string) FirstAdmin {
	return FirstAdmin{Name: name, Password: adminPassword, Signup: SignupRequest}
}

// adminAccounts are accounts whose first one, 관리자, is the admin, with a web session of it.
func adminAccounts(t *testing.T) (a *Accounts, c *clock, admin User, session string) {
	t.Helper()
	a, c, _ = newAccounts(t)
	admin, err := a.FirstAdmin(firstAdmin("관리자"), c.t.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	session, _, err = a.StartSession(admin)
	if err != nil {
		t.Fatal(err)
	}
	return a, c, admin, session
}

func waiting(t *testing.T, a *Accounts, name string) User {
	t.Helper()
	u := userWith(t, a, name, goodPassword)
	if _, err := a.db.Exec(`UPDATE users SET state='waiting', note='저예요', signup_from='주소의 해시' WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	return u
}

// now is the account u as it is kept.
func now(t *testing.T, a *Accounts, u User) User {
	t.Helper()
	got, err := a.UserNamed(u.Name)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFirstAdmin_관리자와_가입_방식을_함께_만들고_바로_로그인된다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u, err := a.FirstAdmin(firstAdmin(" 하영 "), c.t.Add(5*time.Minute))
	if err != nil || u.Name != "하영" || !u.Admin || u.State != StateActive || !u.HasPassword {
		t.Fatalf("%+v %v", u, err)
	}
	if _, _, err := a.StartSession(u); err != nil {
		t.Errorf("바로 로그인: %v", err)
	}
	if s, err := a.Settings(); err != nil || s.Signup != SignupRequest {
		t.Errorf("%+v %v", s, err)
	}
	if got := login(t, a, "하영", adminPassword); !got.Admin {
		t.Errorf("%+v", got)
	}
	before := rowsOf(t, a.db, nil)
	if _, err := a.FirstAdmin(firstAdmin("민"), c.t.Add(5*time.Minute)); !errors.Is(err, ErrSetupDone) {
		t.Errorf("두 번째: %v", err)
	}
	sameRows(t, "두 번째 첫 설정", before, rowsOf(t, a.db, nil))
}

func TestFirstAdmin_틀린_값과_지난_시간은_아무것도_만들지_않는다(t *testing.T) {
	a, c, _ := newAccounts(t)
	hashes := countHashes(a)
	until := c.t.Add(time.Minute)
	for name, x := range map[string]struct {
		in    FirstAdmin
		until time.Time
		want  error
	}{
		"빈 이름":       {FirstAdmin{" ", adminPassword, SignupOpen}, until, ErrBadName},
		"짧은 비밀번호":    {FirstAdmin{"하영", "일곱글자입니다", SignupOpen}, until, ErrBadPassword},
		"아이디와 같은 것":  {FirstAdmin{"hayoung.kim", "Hayoung.Kim", SignupOpen}, until, ErrBadPassword},
		"모르는 가입 방식":  {FirstAdmin{"하영", adminPassword, "all"}, until, ErrBadSignup},
		"시간이 막 지난 것": {firstAdmin("하영"), c.t, ErrSetupClosed},
	} {
		if _, err := a.FirstAdmin(x.in, x.until); !errors.Is(err, x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := count(t, a, `SELECT (SELECT COUNT(*) FROM users)+(SELECT COUNT(*) FROM settings)+(SELECT COUNT(*) FROM audit)`); n != 0 || hashes.Load() != 0 {
		t.Errorf("줄 %d, 잰 해시 %d", n, hashes.Load())
	}
}

func TestFirstAdmin_해시를_기다리는_사이_시간이_지나거나_계정이_생기면_만들지_않는다(t *testing.T) {
	for name, x := range map[string]struct {
		meanwhile func(b *Accounts, c *clock)
		want      error
		users     int
	}{
		"시간이 지남":     {func(_ *Accounts, c *clock) { c.t = c.t.Add(time.Minute) }, ErrSetupClosed, 0},
		"명령이 계정을 만듦": {func(b *Accounts, _ *clock) { addUser(t, b, "명령") }, ErrSetupDone, 1},
	} {
		t.Run(name, func(t *testing.T) {
			a, b, c := twoAccounts(t)
			until := c.t.Add(time.Minute)
			held, let := holdHash(a)
			ended := make(chan error, 1)
			go func() { ended <- second(a.FirstAdmin(firstAdmin("하영"), until)) }()
			<-held
			x.meanwhile(b, c)
			let()
			if err := <-ended; !errors.Is(err, x.want) {
				t.Errorf("%v", err)
			}
			if n, admins := count(t, a, `SELECT COUNT(*) FROM users`), count(t, a, `SELECT COUNT(*) FROM users WHERE admin=1`); n != x.users || admins != x.users {
				t.Errorf("계정 %d, 관리자 %d", n, admins)
			}
		})
	}
}

func TestFirstAdmin_함께_보내도_관리자는_하나다(t *testing.T) {
	for i := range 10 {
		a, b, c := twoAccounts(t)
		until := c.t.Add(time.Minute)
		errs := make([]error, 3)
		together(
			func() { _, errs[0] = a.FirstAdmin(firstAdmin("하영"), until) },
			func() { _, errs[1] = b.FirstAdmin(firstAdmin("민"), until) },
			func() { _, errs[2] = b.AddUser("명령") },
		)
		made := 0
		for _, err := range errs[:2] {
			if err == nil {
				made++
			} else if !errors.Is(err, ErrSetupDone) {
				t.Errorf("%v", err)
			}
		}
		if n := count(t, a, `SELECT COUNT(*) FROM users WHERE admin=1`); n != 1 || made > 1 || errs[2] != nil {
			t.Errorf("%d번째: 관리자 %d, 첫 설정 %d, 명령 %v", i, n, made, errs[2])
		}
	}
}

// otherProcess is the data folder the test process of TestFirstAdmin_다른_프로세스의_… adds an account to.
const otherProcess = "ORBIT_TEST_ADD_USER"

func TestFirstAdmin_다른_프로세스의_명령과_겹쳐도_관리자는_하나다(t *testing.T) {
	testtier.Heavy(t, "SQLite, 하위 프로세스")
	if dir := os.Getenv(otherProcess); dir != "" {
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
		a, c, dir := newAccounts(t)
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), otherProcess+"="+dir)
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
		held, let := holdHash(a)
		ended := make(chan error, 1)
		go func() { ended <- second(a.FirstAdmin(firstAdmin("하영"), c.t.Add(time.Minute))) }()
		<-held // 해시까지 잰 첫 설정의 쓰기와 다른 프로세스의 쓰기를 겹친다
		together(let, func() { _, _ = in.Write([]byte("x")) })
		if err := <-ended; err != nil && !errors.Is(err, ErrSetupDone) {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		if n := count(t, a, `SELECT COUNT(*) FROM users WHERE admin=1`); n != 1 || count(t, a, `SELECT COUNT(*) FROM users WHERE name='명령'`) != 1 {
			t.Errorf("관리자 %d", n)
		}
	}
}

func TestAddUser_첫_계정만_관리자다(t *testing.T) {
	a, _, _ := newAccounts(t)
	first, next := addUser(t, a, "하영"), addUser(t, a, "민")
	if !first.Admin || next.Admin || first != now(t, a, first) || next != now(t, a, next) {
		t.Errorf("%+v %+v", first, next)
	}
}

// 관리자 표시를 적는 곳이 늘면, 가입이나 화면으로 관리자가 되는 길이 생긴다.
func TestSource_관리자_표시는_정한_곳에서만_적는다(t *testing.T) {
	checkWrites(t, "admin", "setAdmin", "upgrade")
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	var by []string
	for _, f := range pkgs["server"].Files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "setAdmin" {
					if fd, ok := d.(*ast.FuncDecl); !ok {
						by = append(by, "함수 밖")
					} else if fd.Name.Name != "setAdmin" {
						by = append(by, fd.Name.Name)
					}
				}
				return true
			})
		}
	}
	slices.Sort(by)
	if !slices.Equal(by, []string{"AddUser", "FirstAdmin", "SetAdmin"}) {
		t.Errorf("setAdmin을 부르는 곳 %v", by)
	}
}

// 관리자의 메서드는 저마다 그 트랜잭션에서 로그인과 관리자 표시를 읽는다.
func TestAdmin_관리자가_아니면_아무것도_바꾸지_못한다(t *testing.T) {
	a, c, admin, boss := adminAccounts(t)
	u, other, victim, asks := userWith(t, a, "하영", goodPassword), addUser(t, a, "민"), addUser(t, a, "멈출 계정"), waiting(t, a, "대기")
	stopped := addUser(t, a, "멈춘 계정")
	if err := a.SetDisabled(stopped.ID, true); err != nil {
		t.Fatal(err)
	}
	token := session(t, a, "하영", goodPassword)
	consent, _, err := a.StartConsent(login(t, a, "관리자", adminPassword), "요청")
	if err != nil {
		t.Fatal(err)
	}
	was, err := a.FirstAdmin(firstAdmin("x"), c.t.Add(time.Minute)) // 이미 끝난 첫 설정으로도 되지 않는다
	if !errors.Is(err, ErrSetupDone) || was.ID != "" {
		t.Fatalf("%+v %v", was, err)
	}
	calls := map[string]func(token string) error{
		"승인":    func(token string) error { return a.Approve(token, asks.ID) },
		"거절":    func(token string) error { return second(a.Deny(token, []string{asks.ID})) },
		"추가":    func(token string) error { _, _, _, err := a.Invite(token, "새 사람"); return err },
		"링크":    func(token string) error { return third(a.LinkFor(token, other.ID, goodPassword, somewhere())) },
		"중지":    func(token string) error { return a.Stop(token, victim.ID) },
		"다시 사용": func(token string) error { return a.Resume(token, stopped.ID) },
		"설정":    func(token string) error { return a.ChangeSettings(token, func(s *Settings) { s.Signup = SignupOpen }) },
	}
	before := rowsOf(t, a.db, nil)
	for name, call := range calls {
		for who, x := range map[string]struct {
			token string
			want  error
		}{"관리자가 아닌 계정": {token, ErrNotAdmin}, "로그인 없음": {"", ErrNoSession}, "허락의 로그인": {consent, ErrNoSession}} {
			if err := call(x.token); !errors.Is(err, x.want) {
				t.Errorf("%s, %s: %v", name, who, err)
			}
		}
	}
	sameRows(t, "관리자가 아닌 것", before, rowsOf(t, a.db, nil))
	// 표시를 뺀 뒤 남아 있던 로그인도 같다
	if err := errors.Join(a.SetAdmin(u.ID, true), a.SetAdmin(admin.ID, false)); err != nil {
		t.Fatal(err)
	}
	before = rowsOf(t, a.db, nil)
	for name, call := range calls {
		if err := call(boss); !errors.Is(err, ErrNotAdmin) {
			t.Errorf("표시를 뺀 뒤의 %s: %v", name, err)
		}
	}
	sameRows(t, "표시를 뺀 것", before, rowsOf(t, a.db, nil))
	for name, call := range calls { // 관리자에게는 되는 것이다
		if name == "거절" {
			continue // 승인과 함께 할 수 없다
		}
		if err := call(token); err != nil {
			t.Errorf("관리자의 %s: %v", name, err)
		}
	}
}

func TestApprove_요청을_승인하면_바로_들어오고_요청의_말이_지워진다(t *testing.T) {
	a, _, _, boss := adminAccounts(t)
	u := waiting(t, a, "하영")
	if err := a.Approve(boss, u.ID); err != nil {
		t.Fatal(err)
	}
	if got := login(t, a, "하영", goodPassword); got.State != StateActive || got.Admin {
		t.Errorf("%+v", got)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users WHERE id=? AND note='' AND signup_from=''`, u.ID); n != 1 {
		t.Error("요청의 말이나 주소가 남았다")
	}
	if err := a.Approve(boss, u.ID); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("이미 쓰는 계정: %v", err)
	}
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Approve(boss, u.ID); !errors.Is(err, ErrNotWaiting) { // 멈춘 계정이 승인으로 풀리지 않는다
		t.Errorf("멈춘 계정: %v", err)
	}
	if err := a.Approve(boss, "u-없음"); !errors.Is(err, ErrNoUser) {
		t.Errorf("없는 계정: %v", err)
	}
}

func TestDeny_기다리는_요청만_지우고_같은_아이디로_다시_요청할_수_있다(t *testing.T) {
	a, _, _, boss := adminAccounts(t)
	u, one, two, rest := userWith(t, a, "하영", goodPassword), waiting(t, a, "하나"), waiting(t, a, "둘"), waiting(t, a, "셋")
	n, err := a.Deny(boss, []string{one.ID, u.ID, two.ID, "u-없음", one.ID})
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	for table, column := range map[string]string{"users": "id", "spaces": "owner", "password_codes": "user_id", "audit": "user_id"} {
		if n := count(t, a, `SELECT COUNT(*) FROM `+table+` WHERE `+column+` IN (?,?)`, one.ID, two.ID); n != 0 {
			t.Errorf("%s에 %d줄 남았다", table, n)
		}
	}
	login(t, a, "하영", goodPassword)
	if got := now(t, a, rest); got.State != StateWaiting {
		t.Errorf("고르지 않은 요청: %+v", got)
	}
	addUser(t, a, "하나")
}

func TestInvite_비밀번호_링크의_코드와_함께_만든다(t *testing.T) {
	a, c, _, boss := adminAccounts(t)
	u, code, until, err := a.Invite(boss, "하영")
	if err != nil || u.Admin || u.HasPassword || u.State != StateActive || !until.Equal(c.t.Add(24*time.Hour)) {
		t.Fatalf("%+v %v %v", u, until, err)
	}
	before := rowsOf(t, a.db, nil)
	for name, want := range map[string]error{" 하영": ErrUserExists, "\n": ErrBadName} {
		if _, _, _, err := a.Invite(boss, name); !errors.Is(err, want) {
			t.Errorf("%q: %v", name, err)
		}
	}
	sameRows(t, "만들지 못한 추가", before, rowsOf(t, a.db, nil))
	if err := a.SetPassword(code, goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	login(t, a, "하영", goodPassword)
}

func TestLinkFor_관리자의_비밀번호로_다른_계정의_링크를_만든다(t *testing.T) {
	a, c, admin, boss := adminAccounts(t)
	u, fresh := userWith(t, a, "하영", goodPassword), addUser(t, a, "새 계정")
	other, asks, stopped := addUser(t, a, "다른 관리자"), waiting(t, a, "대기"), addUser(t, a, "멈춘 계정")
	if err := errors.Join(a.SetAdmin(other.ID, true), a.SetDisabled(stopped.ID, true)); err != nil {
		t.Fatal(err)
	}
	link := func(id, password string) (string, time.Time, error) {
		return a.LinkFor(boss, id, password, somewhere())
	}
	old := passwordCode(t, a, u.ID)
	before := rowsOf(t, a.db, nil)
	for name, x := range map[string]struct {
		id   string
		want error
	}{"다른 관리자": {other.ID, ErrAdminLink}, "자기 자신": {admin.ID, ErrAdminLink}, "승인 대기": {asks.ID, ErrWaiting}, "멈춘 계정": {stopped.ID, ErrStopped}, "없는 계정": {"u-없음", ErrNoUser}} {
		if _, _, err := link(x.id, adminPassword); !errors.Is(err, x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	sameRows(t, "만들 수 없는 링크", before, rowsOf(t, a.db, nil))
	for _, wrong := range []string{"", goodPassword} { // 그 계정의 비밀번호가 아니라 관리자의 것이다
		if _, _, err := link(u.ID, wrong); !errors.Is(err, ErrBadLogin) {
			t.Errorf("틀린 비밀번호: %v", err)
		}
	}
	if n := count(t, a, `SELECT count FROM login_failures WHERE name_key=?`, hashOf(nameKey(admin.Name))); n != 2 {
		t.Errorf("센 실패 %d", n)
	}
	code, until, err := link(u.ID, adminPassword)
	if err != nil || !until.Equal(c.t.Add(30*time.Minute)) {
		t.Fatalf("비밀번호가 있는 계정: %v %v", until, err)
	}
	if err := a.SetPassword(old, goodPassword, somewhere(), false); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("앞의 링크: %v", err)
	}
	if err := a.SetPassword(code, "링크로 새로 정한 것", somewhere(), false); err != nil {
		t.Fatal(err)
	}
	if _, until, err := link(fresh.ID, adminPassword); err != nil || !until.Equal(c.t.Add(24*time.Hour)) {
		t.Errorf("비밀번호가 없는 계정: %v %v", until, err)
	}
}

func TestLinkFor_비밀번호를_확인하는_사이_바뀌면_만들지_않는다(t *testing.T) {
	for name, x := range map[string]struct {
		meanwhile func(b *Accounts, admin, u User, code string) error
		want      error
	}{
		"관리자 표시를 뺌":  {func(b *Accounts, admin, u User, _ string) error { return b.SetAdmin(admin.ID, false) }, ErrNotAdmin},
		"관리자를 멈춤":    {func(b *Accounts, admin, u User, _ string) error { return b.SetDisabled(admin.ID, true) }, ErrBadLogin},
		"대상이 관리자가 됨": {func(b *Accounts, _, u User, _ string) error { return b.SetAdmin(u.ID, true) }, ErrAdminLink},
		"대상을 멈춤":     {func(b *Accounts, _, u User, _ string) error { return b.SetDisabled(u.ID, true) }, ErrStopped},
		"관리자의 비밀번호를 새로 정함": {func(b *Accounts, _, _ User, code string) error {
			return b.SetPassword(code, "그사이 바뀐 관리자의 것", somewhere(), false)
		}, ErrBadLogin},
	} {
		t.Run(name, func(t *testing.T) {
			a, b, c := twoAccounts(t)
			admin, err := a.FirstAdmin(firstAdmin("관리자"), c.t.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			boss, _, err := a.StartSession(admin)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.SetAdmin(addUser(t, a, "다른 관리자").ID, true); err != nil { // 마지막 관리자 규칙에 걸리지 않게
				t.Fatal(err)
			}
			u, code := addUser(t, a, "하영"), passwordCode(t, a, admin.ID)
			held, let := holdHash(a)
			ended := make(chan error, 1)
			go func() { ended <- third(a.LinkFor(boss, u.ID, adminPassword, somewhere())) }()
			<-held
			if err := x.meanwhile(b, admin, u, code); err != nil {
				t.Fatal(err)
			}
			let()
			if err := <-ended; !errors.Is(err, x.want) {
				t.Errorf("%v", err)
			}
			if n := count(t, a, `SELECT COUNT(*) FROM password_codes WHERE user_id=?`, u.ID); n != 0 {
				t.Errorf("코드 %d", n)
			}
		})
	}
}

// 비밀번호를 확인한 뒤 적기 전에 관리자의 비밀번호가 바뀌었다: 앞의 비밀번호를 아는 사람의 요청이다.
func TestLinkFor_확인한_뒤_바뀐_비밀번호로는_만들지_않는다(t *testing.T) {
	a, _, admin, boss := adminAccounts(t)
	u := addUser(t, a, "하영")
	old := login(t, a, admin.Name, adminPassword).checked
	if err := a.ChangePassword(boss, adminPassword, "새 관리자 비밀번호", somewhere()); err != nil {
		t.Fatal(err)
	}
	for name, checked := range map[string]string{"앞의 비밀번호": old, "확인하지 않음": ""} {
		if _, _, err := a.linkFor(boss, u.ID, checked); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := third(a.linkFor(boss, u.ID, login(t, a, admin.Name, "새 관리자 비밀번호").checked)); err != nil {
		t.Errorf("지금 비밀번호: %v", err)
	}
}

// 아직 쓰지 않은 링크로는, 그 뒤에 바뀐 비밀번호를 다시 바꾸거나 관리자 계정에 들어갈 수 없다.
func TestLink_비밀번호를_바꾸거나_관리자가_되면_앞의_링크가_죽는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	for name, change := range map[string]func() error{
		"비밀번호 바꾸기": func() error {
			return a.ChangePassword(session(t, a, "하영", goodPassword), goodPassword, goodPassword, somewhere())
		},
		"관리자 되기": func() error { return a.SetAdmin(u.ID, true) },
	} {
		code := passwordCode(t, a, u.ID)
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if err := a.SetPassword(code, "옛 링크로 정한 비밀번호", somewhere(), false); !errors.Is(err, ErrBadPasswordCode) {
			t.Errorf("%s: %v", name, err)
		}
	}
	login(t, a, "하영", goodPassword)
}

func TestStop_자기_자신은_멈추지_못한다(t *testing.T) {
	a, _, admin, boss := adminAccounts(t)
	u := addUser(t, a, "하영")
	if err := a.SetAdmin(u.ID, true); err != nil { // 마지막 관리자가 아니어도 그렇다
		t.Fatal(err)
	}
	if err := a.Stop(boss, admin.ID); !errors.Is(err, ErrSelf) {
		t.Errorf("자기 자신: %v", err)
	}
	asks := waiting(t, a, "대기")
	for name, err := range map[string]error{"중지": a.Stop(boss, asks.ID), "다시 사용": a.Resume(boss, asks.ID)} {
		if !errors.Is(err, ErrWaiting) {
			t.Errorf("승인 대기의 %s: %v", name, err)
		}
	}
	if err := a.Stop(boss, u.ID); err != nil || now(t, a, u).State != StateStopped {
		t.Errorf("다른 관리자: %v", err)
	}
	if err := a.Resume(boss, u.ID); err != nil || now(t, a, u).State != StateActive {
		t.Errorf("다시 사용: %v", err)
	}
}

func TestLastAdmin_하나_남은_관리자는_멈추거나_뺄_수_없다(t *testing.T) {
	a, _, admin, _ := adminAccounts(t)
	u, stopped := addUser(t, a, "하영"), addUser(t, a, "멈춘 관리자")
	if err := errors.Join(a.SetAdmin(stopped.ID, true), a.SetDisabled(stopped.ID, true)); err != nil {
		t.Fatal(err)
	}
	before := rowsOf(t, a.db, nil)
	for name, err := range map[string]error{"멈추기": a.SetDisabled(admin.ID, true), "빼기": a.SetAdmin(admin.ID, false)} {
		if !errors.Is(err, ErrLastAdmin) { // 멈춘 관리자는 관리자로 세지 않는다
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := a.DeleteUser(admin.ID); !errors.Is(err, ErrNotStopped) { // 지우려면 먼저 멈춰야 하고, 그것이 막힌다
		t.Errorf("지우기: %v", err)
	}
	sameRows(t, "마지막 관리자", before, rowsOf(t, a.db, nil))
	if err := errors.Join(a.SetAdmin(u.ID, true), a.SetAdmin(admin.ID, false)); err != nil {
		t.Errorf("다른 관리자가 있을 때: %v", err)
	}
	if err := a.SetAdmin(admin.ID, false); err != nil { // 이미 아니면 그대로다
		t.Error(err)
	}
}

func TestLastAdmin_둘이_서로를_함께_멈춰도_하나는_남는다(t *testing.T) {
	for range 10 {
		a, b, _ := twoAccounts(t)
		one, two := addUser(t, a, "하나"), addUser(t, a, "둘")
		if err := a.SetAdmin(two.ID, true); err != nil {
			t.Fatal(err)
		}
		var e1, e2 error
		together(func() { e1 = a.SetDisabled(one.ID, true) }, func() { e2 = b.SetAdmin(two.ID, false) })
		if (e1 == nil) == (e2 == nil) || !errors.Is(errors.Join(e1, e2), ErrLastAdmin) {
			t.Errorf("%v / %v", e1, e2)
		}
		if n := count(t, a, `SELECT COUNT(*) FROM users WHERE admin=1 AND state='active'`); n != 1 {
			t.Errorf("관리자 %d", n)
		}
	}
}

// 계정이 여럿인 옛 서버는 올린 뒤에도 관리자가 없다. 그때도 계정을 멈추고 지울 수 있어야 한다.
func TestLastAdmin_관리자가_없는_서버에서는_멈추고_지울_수_있다(t *testing.T) {
	dir := oldAccountsOf(t, 2)
	changeOld(t, dir, `UPDATE users SET disabled_at=0`)
	a := upgraded(t, dir)
	if none, err := a.LacksAdmin(); err != nil || !none {
		t.Errorf("%v %v", none, err)
	}
	if err := errors.Join(a.SetDisabled(stoppedUser, true), a.DeleteUser(stoppedUser)); err != nil {
		t.Error(err)
	}
	if err := a.SetAdmin(oldUser, true); err != nil {
		t.Fatal(err)
	}
	if none, err := a.LacksAdmin(); err != nil || none {
		t.Errorf("정한 뒤: %v %v", none, err)
	}
	fresh, _, _ := newAccounts(t)
	if none, err := fresh.LacksAdmin(); err != nil || none { // 계정이 없는 서버는 첫 설정을 한다
		t.Errorf("새 서버: %v %v", none, err)
	}
}

func TestSetAdmin_쓰는_계정만_관리자가_된다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	asks, stopped := waiting(t, a, "대기"), addUser(t, a, "멈춘 계정")
	if err := a.SetDisabled(stopped.ID, true); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]error{asks.ID: ErrWaiting, stopped.ID: ErrStopped, "u-없음": ErrNoUser} {
		if err := a.SetAdmin(id, true); !errors.Is(err, want) {
			t.Errorf("%v, 바라는 것 %v", err, want)
		}
	}
	if err := a.SetAdmin("u-없음", false); !errors.Is(err, ErrNoUser) {
		t.Error(err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users WHERE admin=1`); n != 1 {
		t.Errorf("관리자 %d", n)
	}
}

func TestChangeSettings_관리자가_고치고_틀린_값은_거절한다(t *testing.T) {
	a, _, _, boss := adminAccounts(t)
	if err := a.ChangeSettings(boss, func(s *Settings) { s.MaxAccounts = 0 }); !errors.Is(err, ErrBadLimit) {
		t.Error(err)
	}
	if err := a.ChangeSettings(boss, func(s *Settings) { s.MaxAccounts = 3 }); err != nil {
		t.Fatal(err)
	}
	if s, err := a.Settings(); err != nil || s.MaxAccounts != 3 || s.Signup != SignupRequest {
		t.Errorf("%+v %v", s, err)
	}
}

func TestLimitOf_관리자는_제한이_없고_나머지는_설정을_따른다(t *testing.T) {
	a, _, admin, _ := adminAccounts(t)
	u := addUser(t, a, "하영")
	limit := func(id string) int64 {
		t.Helper()
		n, err := a.LimitOf(id)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if limit(admin.ID) != 0 || limit(u.ID) != 200<<20 {
		t.Errorf("%d %d", limit(admin.ID), limit(u.ID))
	}
	if err := errors.Join(a.SaveSettings(func(s *Settings) { s.MaxBytes = 10 << 20 }), a.SetAdmin(u.ID, true), a.SetAdmin(admin.ID, false)); err != nil {
		t.Fatal(err)
	}
	if limit(admin.ID) != 10<<20 || limit(u.ID) != 0 {
		t.Errorf("바꾼 뒤 %d %d", limit(admin.ID), limit(u.ID))
	}
	if n, err := a.LimitOf("u-없음"); !errors.Is(err, ErrNoUser) || n != 0 {
		t.Errorf("없는 계정: %d %v", n, err)
	}
	if _, err := a.db.Exec(`UPDATE settings SET value='x' WHERE key='max_bytes'`); err != nil {
		t.Fatal(err)
	}
	if n, err := a.LimitOf(admin.ID); err == nil { // 0은 「제한 없음」이다: 오류를 함께 주어야 한다
		t.Errorf("읽지 못한 설정: %d", n)
	}
}

func TestChangePassword_지금_로그인만_남기고_연결은_이어진다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	u, other := userWith(t, a, "하영", goodPassword), userWith(t, a, "민", goodPassword)
	mine, elsewhere, theirs := session(t, a, "하영", goodPassword), session(t, a, "하영", goodPassword), session(t, a, "민", goodPassword)
	consent, _, err := a.StartConsent(login(t, a, "하영", goodPassword), "요청")
	if err != nil {
		t.Fatal(err)
	}
	computer, _ := connect(t, a, u.ID, "노트북")
	app := connected(t, a, "하영", appGrant(AccessWrite))
	code := allowed(t, a, "하영", appGrant(AccessWrite))
	theirCode := passwordCode(t, a, other.ID)
	const next = "새로 정한 비밀번호"
	before := rowsOf(t, a.db, func(table string, _ map[string]any) bool { return table == "login_failures" })
	for name, x := range map[string]struct {
		token, now, next string
		want             error
	}{
		"틀린 지금 비밀번호": {mine, wrongPassword, next, ErrBadLogin},
		"남의 비밀번호":    {mine, adminPassword, next, ErrBadLogin},
		"짧은 새 비밀번호":  {mine, goodPassword, "일곱글자입니다", ErrBadPassword},
		"흔한 새 비밀번호":  {mine, goodPassword, "12345678", ErrBadPassword},
		"로그인 없음":     {"", goodPassword, next, ErrNoSession},
		"허락의 로그인으로는": {consent, goodPassword, next, ErrNoSession},
	} {
		if err := a.ChangePassword(x.token, x.now, x.next, somewhere()); !errors.Is(err, x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	sameRows(t, "거절", before, rowsOf(t, a.db, func(table string, _ map[string]any) bool { return table == "login_failures" }))
	if err := a.ChangePassword(mine, goodPassword, next, somewhere()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Session(mine); err != nil {
		t.Errorf("지금 로그인: %v", err)
	}
	if _, err := a.Session(elsewhere); !errors.Is(err, ErrNoSession) {
		t.Errorf("다른 브라우저: %v", err)
	}
	if _, err := a.Allow(consent, "요청", appGrant(AccessRead)); !errors.Is(err, ErrNoSession) {
		t.Errorf("앞의 비밀번호로 연 허락: %v", err)
	}
	if _, err := a.Redeem(use(code, appGrant(AccessWrite))); !errors.Is(err, errGrant) {
		t.Errorf("앞의 비밀번호로 받은 허락 코드: %v", err)
	}
	if _, err := a.Authenticate(computer); err != nil {
		t.Errorf("컴퓨터: %v", err)
	}
	if _, err := a.AuthenticateApp(refreshed(t, a, app.Refresh).Access); err != nil {
		t.Errorf("앱: %v", err)
	}
	login(t, a, "하영", next)
	if _, err := a.Login("하영", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Errorf("앞의 비밀번호: %v", err)
	}
	if _, err := a.Session(theirs); err != nil {
		t.Errorf("다른 계정의 로그인: %v", err)
	}
	if err := a.SetPassword(theirCode, goodPassword, somewhere(), false); err != nil {
		t.Errorf("다른 계정의 코드: %v", err)
	}
}

// 두 번 보낸 것은 잠깐 사이의 일이다. 지난 것은 답하지 않고 옛 해시도 버린다.
func TestChangePassword_두_번_보낸_것은_1분만_바뀐_것으로_답하고_버린다(t *testing.T) {
	a, _, _ := twoAccounts(t)
	clock := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return clock }
	u := userWith(t, a, "하영", goodPassword)
	const next = "새로 정하는 비밀번호"
	token := session(t, a, "하영", goodPassword)
	if err := a.ChangePassword(token, goodPassword, next, somewhere()); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(59 * time.Second)
	if err := a.ChangePassword(token, goodPassword, next, somewhere()); err != nil {
		t.Errorf("1분 안: %v", err)
	}
	// 옛 비밀번호가 맞아도 새 비밀번호가 그때 정한 것이 아니면 두 번 보낸 것이 아니다
	if err := a.ChangePassword(token, goodPassword, "그때와 다른 새 비밀번호", somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Errorf("다른 새 비밀번호: %v", err)
	}
	session(t, a, "하영", next)
	clock = clock.Add(2 * time.Second)
	if err := a.ChangePassword(token, goodPassword, next, somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Errorf("1분 뒤: %v", err)
	}
	if _, held := a.changed.last[u.ID]; held {
		t.Error("지난 것을 버리지 않았다")
	}
}

// 다른 계정의 것과 아무도 다시 보내지 않은 것도 지나면 버린다.
func TestChangePassword_지난_옛_해시는_돌보기에서도_버린다(t *testing.T) {
	a, _, _ := twoAccounts(t)
	clock := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return clock }
	userWith(t, a, "하영", goodPassword)
	if err := a.ChangePassword(session(t, a, "하영", goodPassword), goodPassword, "새로 정하는 비밀번호", somewhere()); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	if err := a.dropExpired(); err != nil {
		t.Fatal(err)
	}
	if n := len(a.changed.last); n != 0 {
		t.Errorf("남은 것 %d", n)
	}
}

// 옛 비밀번호가 맞는지가 답하는 시간으로 갈리지 않는다: 두 번 보낸 것인지 볼 때 해시를 늘 같은 수만큼 잰다.
func TestChangePassword_두_번_보낸_것을_볼_때_옛_것이_틀려도_해시를_같은_수만큼_잰다(t *testing.T) {
	a, _, _ := twoAccounts(t)
	userWith(t, a, "하영", goodPassword)
	const next = "새로 정하는 비밀번호"
	token := session(t, a, "하영", goodPassword)
	if err := a.ChangePassword(token, goodPassword, next, somewhere()); err != nil {
		t.Fatal(err)
	}
	real, count := a.hashes.derive, 0
	a.hashes.derive = func(password, salt []byte) []byte { count++; return real(password, salt) }
	counted := func(old, password string) int {
		count = 0
		_ = a.ChangePassword(token, old, password, somewhere())
		return count
	}
	wrong, right := counted("그것은 아닌 비밀번호", "이것도 아닌 비밀번호"), counted(goodPassword, "이것도 아닌 비밀번호")
	if wrong != right || right != 3 {
		t.Errorf("틀린 옛 것 %d번, 맞는 옛 것 %d번", wrong, right)
	}
}

func TestChangePassword_해시를_재는_사이_로그인이나_비밀번호가_바뀌면_바꾸지_않는다(t *testing.T) {
	const meanwhilePassword = "그사이 정한 비밀번호"
	const first, next = "지금 비밀번호", "새 비밀번호" // 해시를 두 번 잰다. 둘째에서는 지금 비밀번호의 확인이 이미 끝났다
	type meanwhile struct {
		do       func(b *Accounts, token, code string) error
		want     map[string]error
		password string
	}
	for name, x := range map[string]meanwhile{
		"로그아웃": {func(b *Accounts, token, _ string) error { return b.EndSession(token) },
			map[string]error{first: ErrNoSession, next: ErrNoSession}, goodPassword},
		"링크로 새로 정함": {func(b *Accounts, _, code string) error {
			return b.SetPassword(code, meanwhilePassword, somewhere(), false)
		},
			map[string]error{first: ErrBadLogin, next: ErrNoSession}, meanwhilePassword},
		"같은 로그인으로 먼저 바꿈": {func(b *Accounts, token, _ string) error { // 그 로그인은 남으므로 비밀번호를 다시 보아야 막힌다
			return b.ChangePassword(token, goodPassword, meanwhilePassword, somewhere())
		}, map[string]error{first: ErrBadLogin, next: ErrBadLogin}, meanwhilePassword},
	} {
		t.Run(name, func(t *testing.T) {
			a, b, _ := twoAccounts(t)
			u := userWith(t, a, "하영", goodPassword)
			real := a.hashes.derive
			for _, at := range []string{first, next} {
				a.hashes.derive = real
				if err := a.SetPassword(passwordCode(t, a, u.ID), goodPassword, somewhere(), false); err != nil {
					t.Fatal(err)
				}
				token, code := session(t, a, "하영", goodPassword), passwordCode(t, a, u.ID)
				const late = "늦게 도착한 비밀번호"
				held, let := make(chan struct{}), make(chan struct{})
				a.hashes.derive = func(password, salt []byte) []byte {
					if (string(password) == norm.NFKC.String(late)) == (at == next) {
						close(held)
						<-let
					}
					return real(password, salt)
				}
				ended := make(chan error, 1)
				go func() { ended <- a.ChangePassword(token, goodPassword, late, somewhere()) }()
				<-held
				if err := x.do(b, token, code); err != nil {
					t.Fatal(err)
				}
				close(let)
				if err := <-ended; !errors.Is(err, x.want[at]) {
					t.Errorf("%s 해시를 재는 동안: %v", at, err)
				}
				login(t, b, "하영", x.password)
			}
		})
	}
}

// spaceOf makes the memory folder of u with a file in it, and gives its path.
func spaceOf(t *testing.T, dir string, u User) string {
	t.Helper()
	home := filepath.Join(dir, "spaces", u.Space)
	if err := os.MkdirAll(filepath.Join(home, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "memory.db"), []byte("기억 "+u.Name), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func goneOf(home string) string {
	return filepath.Join(filepath.Dir(home), ".gone-"+filepath.Base(home))
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// stoppedOne is a data folder with the admin 관리자 and the stopped account 지울사람, which has one of everything, and the
// memory folders of both.
func stoppedOne(t *testing.T) (a *Accounts, dir string, u User, home, other string) {
	t.Helper()
	a, c, dir := newAccounts(t)
	admin, err := a.FirstAdmin(firstAdmin("관리자"), c.t.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	u = userWith(t, a, "지울사람", goodPassword)
	connect(t, a, u.ID, "그 사람의 노트북")
	refreshed(t, a, connected(t, a, u.Name, appGrant(AccessWrite)).Refresh)
	allowed(t, a, u.Name, appGrant(AccessWrite))
	session(t, a, u.Name, goodPassword)
	newCode(t, a, u.ID)
	passwordCode(t, a, u.ID)
	fail(t, a, u.Name, 2)
	deviceOf(t, a, admin, "관리자의 노트북")
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	return a, dir, now(t, a, u), spaceOf(t, dir, u), spaceOf(t, dir, admin)
}

func TestDeleteUser_계정과_기억_폴더가_남지_않고_다른_계정은_그대로다(t *testing.T) {
	a, dir, u, home, other := stoppedOne(t)
	var devices []string
	ds, err := a.Devices(u.ID)
	if err != nil || len(ds) < 2 {
		t.Fatalf("%v %v", ds, err)
	}
	for _, d := range ds {
		devices = append(devices, d.ID)
	}
	kept := func() []string { // 줄의 차례는 지운 줄만큼 당겨진다
		return slices.Sorted(maps.Values(rowsOf(t, a.db, func(table string, row map[string]any) bool {
			text := fmt.Sprint(row)
			return strings.Contains(text, u.ID) || slices.ContainsFunc(devices, func(id string) bool { return strings.Contains(text, id) }) ||
				table == "login_failures" || strings.Contains(text, "user.deleted")
		})))
	}
	before := kept()
	if err := a.DeleteUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if after := kept(); !slices.Equal(before, after) || len(before) < 8 {
		t.Errorf("다른 계정의 줄 %v\n앞 %v", after, before)
	}
	left := fmt.Sprint(rowsOf(t, a.db, nil))
	for _, id := range append(devices, u.ID, u.Name, hashOf(nameKey(u.Name))) {
		if strings.Contains(left, id) {
			t.Errorf("DB의 줄에 %s가 남았다", id)
		}
	}
	for _, file := range []string{"server.db", "server.db-wal"} { // 지운 줄이 파일의 빈 곳에도 남지 않는다
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(u.Name)) || bytes.Contains(data, []byte("그 사람의 노트북")) {
			t.Errorf("%s에 이름이 남았다", file)
		}
	}
	if exists(home) || exists(goneOf(home)) || !exists(filepath.Join(other, "memory.db")) {
		t.Errorf("폴더: 지운 것 %v %v, 다른 것 %v", exists(home), exists(goneOf(home)), exists(other))
	}
	// 공간의 id만 남는다: 도중에 멈춘 지우기의 폴더를 이 기록으로 가린다
	if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE what='user.deleted' AND user_id='' AND device_id=?`, u.Space); n != 1 || strings.Count(left, u.Space) != 1 {
		t.Errorf("기록 %d", n)
	}
	if err := a.DeleteUser(u.ID); !errors.Is(err, ErrNoUser) {
		t.Errorf("다시: %v", err)
	}
	addUser(t, a, u.Name)
}

func TestDeleteUser_멈춘_계정만_지운다(t *testing.T) {
	a, _, dir := newAccounts(t)
	addUser(t, a, "관리자")
	u := addUser(t, a, "하영")
	home := spaceOf(t, dir, u)
	for _, state := range []State{StateActive, StateWaiting} {
		setTo(t, a, u, state)
		before := rowsOf(t, a.db, nil)
		if err := a.DeleteUser(u.ID); !errors.Is(err, ErrNotStopped) {
			t.Errorf("%s: %v", state, err)
		}
		sameRows(t, string(state), before, rowsOf(t, a.db, nil))
	}
	if !exists(filepath.Join(home, "memory.db")) || exists(goneOf(home)) {
		t.Error("거절하면서 폴더를 건드렸다")
	}
}

func TestDeleteUser_기억을_쓴_적_없는_계정도_지운다(t *testing.T) {
	a, _, dir := newAccounts(t)
	addUser(t, a, "관리자")
	u := addUser(t, a, "하영")
	if err := errors.Join(a.SetDisabled(u.ID, true), a.DeleteUser(u.ID)); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "spaces")) {
		t.Error("없던 폴더를 만들었다")
	}
}

// 줄을 지우지 못하면 기억도 그대로 있어야 한다.
func TestDeleteUser_커밋하지_못하면_폴더의_이름을_되돌린다(t *testing.T) {
	for name, when := range map[string]string{"지우는 중": "", "커밋할 때": "DEFERRABLE INITIALLY DEFERRED"} {
		t.Run(name, func(t *testing.T) {
			a, _, u, home, _ := stoppedOne(t)
			if _, err := a.db.Exec(`CREATE TABLE holds (user TEXT REFERENCES users(id) ` + when + `)`); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`INSERT INTO holds VALUES(?)`, u.ID); err != nil {
				t.Fatal(err)
			}
			before := rowsOf(t, a.db, nil)
			if err := a.DeleteUser(u.ID); err == nil {
				t.Fatal("지웠다")
			}
			sameRows(t, name, before, rowsOf(t, a.db, nil))
			if !exists(filepath.Join(home, "memory.db")) || exists(goneOf(home)) {
				t.Error("폴더가 제자리에 없다")
			}
			if _, err := a.db.Exec(`DROP TABLE holds`); err != nil {
				t.Fatal(err)
			}
			if err := a.DeleteUser(u.ID); err != nil || exists(home) {
				t.Errorf("다시: %v", err)
			}
		})
	}
}

// 도는 사본이 끝나기 전에 폴더를 옮기면, 사본이 지운 폴더를 다시 만들어 기억을 남긴다.
func TestDeleteUser_도는_사본을_기다린다(t *testing.T) {
	a, _, u, home, _ := stoppedOne(t)
	unlock, ok, err := backup.Lock(filepath.Join(home, "backups"), 0)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	ended := make(chan error, 1)
	go func() { ended <- a.DeleteUser(u.ID) }()
	select {
	case err := <-ended:
		t.Fatalf("기다리지 않았다: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if !exists(filepath.Join(home, "memory.db")) {
		t.Error("사본이 도는 동안 옮겼다")
	}
	unlock()
	if err := <-ended; err != nil || exists(home) {
		t.Errorf("%v", err)
	}
}

// 잠금은 이름을 바꾸기 직전까지 쥔다. 쓰기 차례를 기다리는 동안 놓으면 그 사이에 새 사본이 시작된다.
func TestDeleteUser_쓰기_차례를_기다리는_동안_새_사본을_막는다(t *testing.T) {
	a, dir, u, home, _ := stoppedOne(t)
	b, err := OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	tx, err := b.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- a.DeleteUser(u.ID) }()
	taken := false
	for deadline := time.Now().Add(3 * time.Second); !taken && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		unlock, ok, err := backup.Lock(filepath.Join(home, "backups"), 0)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			unlock()
		}
		taken = !ok
	}
	if !taken {
		t.Error("쓰기 차례를 기다리는 동안 사본의 잠금을 쥐고 있지 않다")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil || exists(home) {
		t.Errorf("%v", err)
	}
}

func TestDeleteUser_기다리는_사이_다시_사용한_계정은_지우지_않는다(t *testing.T) {
	a, dir, u, home, _ := stoppedOne(t)
	b, err := OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	unlock, ok, err := backup.Lock(filepath.Join(home, "backups"), 0)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	ended := make(chan error, 1)
	go func() { ended <- a.DeleteUser(u.ID) }()
	time.Sleep(300 * time.Millisecond) // 멈춘 것을 확인하고 사본을 기다리는 데까지 간다
	if err := b.SetDisabled(u.ID, false); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-ended; !errors.Is(err, ErrNotStopped) || !exists(filepath.Join(home, "memory.db")) {
		t.Errorf("%v", err)
	}
	login(t, b, u.Name, goodPassword)
}

// 돌보기가 계정을 읽은 뒤에 그 계정이 지워지면, 열어 둔 DB의 사본으로 폴더를 다시 만들 수 있다.
func TestUpkeep_지운_계정의_폴더를_남기지_않는다(t *testing.T) {
	w := newWeb(t)
	keeper, admin, _ := w.deviceOf("관리자")
	w.save(keeper, "남을 기억", "주제")
	token, u, _ := w.deviceOf("하영")
	w.save(token, "지울 기억", "주제")
	w.server.Wait()
	home := filepath.Dir(w.spaceFile(u))
	data, err := os.ReadFile(w.spaceFile(u))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(w.accounts.SetDisabled(u.ID, true), w.accounts.DeleteUser(u.ID)); err != nil || exists(home) {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(home, 0o700), os.WriteFile(filepath.Join(home, "memory.db"), data, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, space := range []string{u.Space, admin.Space} {
		if err := w.server.keepSpace(space, BackupKeep); err != nil {
			t.Error(err)
		}
	}
	if exists(home) || !exists(w.spaceFile(admin)) {
		t.Errorf("지운 계정 %v, 다른 계정 %v", exists(home), exists(w.spaceFile(admin)))
	}
}

// 사람이 시킨 백업도 계정을 읽은 뒤에 도는 삭제를 만난다.
func TestBackup_그사이_지운_계정의_폴더를_남기지_않는다(t *testing.T) {
	w := newWeb(t)
	keeper, admin, _ := w.deviceOf("관리자")
	w.save(keeper, "남을 기억", "주제")
	w.clock.t = w.clock.t.Add(time.Second) // 백업은 만든 차례로 돈다
	token, u, _ := w.deviceOf("하영")
	w.save(token, "지울 기억", "주제")
	w.server.Wait()
	home := filepath.Dir(w.spaceFile(u))
	data, err := os.ReadFile(w.spaceFile(u))
	if err != nil {
		t.Fatal(err)
	}
	deleted := false
	w.server.spaces.now = func() time.Time { // 관리자의 사본을 만들 때 불린다
		if !deleted {
			deleted = true
			if err := errors.Join(w.accounts.SetDisabled(u.ID, true), w.accounts.DeleteUser(u.ID),
				os.Mkdir(home, 0o700), os.WriteFile(filepath.Join(home, "memory.db"), data, 0o600)); err != nil {
				t.Error(err)
			}
		}
		return w.clock.now()
	}
	made, err := w.server.Backup()
	if err != nil || !deleted || len(made) != 3 || made[2].User != u.Name || made[1].Error+made[2].Error != "" {
		t.Fatalf("%v %v %+v", deleted, err, made) // 지운 계정의 차례까지 와야 시험이 된다
	}
	if exists(home) || !exists(w.spaceFile(admin)) {
		t.Errorf("지운 계정 %v, 다른 계정 %v", exists(home), exists(w.spaceFile(admin)))
	}
}

func TestTidyGone_도중에_멈춘_지우기를_끝내거나_되돌린다(t *testing.T) {
	a, dir, u, home, other := stoppedOne(t)
	if got, err := a.TidyGone(); err != nil || got.Removed+got.Restored+len(got.Kept) != 0 {
		t.Errorf("할 일이 없을 때: %+v %v", got, err)
	}
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	// 커밋한 뒤 폴더를 지우기 전에 멈췄다: 계정이 없으니 지운다
	past := addUser(t, a, "지운 사람")
	if err := errors.Join(a.SetDisabled(past.ID, true), a.DeleteUser(past.ID)); err != nil {
		t.Fatal(err)
	}
	lost := goneOf(spaceOf(t, dir, past))
	move(filepath.Join(dir, "spaces", past.Space), lost)
	spaceOf(t, dir, past) // 도는 서버가 그사이 다시 만든 것
	// 이름을 바꾼 뒤 커밋하기 전에 멈췄다: 계정이 있으니 되돌린다
	move(home, goneOf(home))
	unknown := filepath.Join(dir, "spaces", ".gone-s-0123456789ab") // 지웠다는 기록이 없다
	if err := os.MkdirAll(unknown, 0o700); err != nil {
		t.Fatal(err)
	}
	stranger := filepath.Join(dir, "spaces", ".gone-other") // 이 서버가 만든 이름이 아니다
	if err := os.MkdirAll(stranger, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := a.TidyGone(); err != nil || got.Removed != 1 || got.Restored != 1 || len(got.Kept) != 0 {
		t.Errorf("%+v %v", got, err)
	}
	if !exists(filepath.Join(home, "memory.db")) || exists(goneOf(home)) || exists(lost) || exists(filepath.Join(dir, "spaces", past.Space)) || !exists(unknown) || !exists(stranger) || !exists(other) {
		t.Error("폴더가 바라는 꼴이 아니다")
	}
	again := spaceOf(t, dir, past) // 마저 지운 뒤에 다시 생긴 것
	if got, err := a.TidyGone(); err != nil || got.Removed != 1 || got.Restored != 0 || exists(again) || !exists(home) {
		t.Errorf("다시 생긴 폴더: %+v %v", got, err)
	}
	// 되돌릴 자리에 폴더가 있으면 어느 쪽도 지우지 않는다
	move(home, goneOf(home))
	spaceOf(t, dir, u)
	got, err := a.TidyGone()
	if err != nil || got.Removed+got.Restored != 0 || !slices.Equal(got.Kept, []string{goneOf(home)}) {
		t.Errorf("%+v %v", got, err)
	}
	if !exists(filepath.Join(home, "memory.db")) || !exists(filepath.Join(goneOf(home), "memory.db")) {
		t.Error("둘 가운데 하나를 지웠다")
	}
	// 어느 쪽이 진짜인지 사람이 정하기 전에는 계정도 지우지 않는다
	if err := a.DeleteUser(u.ID); err == nil || !strings.Contains(err.Error(), goneOf(home)) || !exists(home) || !exists(goneOf(home)) || now(t, a, u).State != StateStopped {
		t.Errorf("%v", err)
	}
}

// 계정 DB를 잃은 서버는 모든 폴더가 「계정이 없는 폴더」로 보인다. 계정을 새로 만든 뒤에도 그렇다.
func TestTidyGone_지웠다는_기록이_없으면_아무것도_지우지_않는다(t *testing.T) {
	a, _, dir := newAccounts(t)
	home := filepath.Join(dir, "spaces", "s-0123456789ab")
	gone := filepath.Join(dir, "spaces", ".gone-s-ba9876543210")
	if err := errors.Join(os.MkdirAll(home, 0o700), os.MkdirAll(gone, 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"계정이 없을 때", "계정을 만든 뒤"} {
		if got, err := a.TidyGone(); err != nil || got.Removed != 0 || !exists(gone) || !exists(home) {
			t.Errorf("%s: %+v %v", when, got, err)
		}
		if err := a.dropDeleted(filepath.Base(home)); err != nil || !exists(home) {
			t.Errorf("%s 돌보기: %v", when, err)
		}
		addUser(t, a, when)
	}
}

// 관리자가 없던 서버에서는 마지막 계정도 지운다. 그때 멈추면 남은 계정이 하나도 없다.
func TestTidyGone_마지막_계정을_지우다_멈춰도_끝난다(t *testing.T) {
	a, _, dir := newAccounts(t)
	u := addUser(t, a, "마지막")
	if _, err := a.db.Exec(`UPDATE users SET admin=0`); err != nil {
		t.Fatal(err)
	}
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	home := spaceOf(t, dir, u)
	locked := filepath.Join(home, "backups")
	if err := os.WriteFile(filepath.Join(locked, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, ok, err := backup.Lock(locked, 0) // 잠금 파일을 미리 만들어 둔다
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	unlock()
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(goneOf(home), "backups"), 0o700) })
	if err := a.DeleteUser(u.ID); err == nil || !strings.Contains(err.Error(), u.Name) {
		t.Fatalf("지우지 못한 것을 알리지 않는다: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users`); n != 0 || !exists(goneOf(home)) {
		t.Fatalf("계정 %d", n)
	}
	for _, space := range []string{"s-000000000000", "s-ffffffffffff"} { // 앞서 지운 계정의 것. 하나는 잠긴 것보다 앞, 하나는 뒤다
		_, err := a.db.Exec(`INSERT INTO audit(at, user_id, device_id, what) VALUES(0, '', ?, 'user.deleted')`, space)
		if err := errors.Join(err, os.MkdirAll(filepath.Join(dir, "spaces", ".gone-"+space), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.TidyGone(); err == nil || got.Removed != 2 { // 하나를 못 지워도 나머지는 지운다
		t.Errorf("아직 잠겨 있을 때: %+v %v", got, err)
	}
	if err := os.Chmod(filepath.Join(goneOf(home), "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := a.TidyGone(); err != nil || got.Removed != 1 || exists(goneOf(home)) || exists(home) {
		t.Errorf("%+v %v", got, err)
	}
}

// 이름만 바뀐 채 다시 사용하면, 서버가 빈 기억을 새로 만들어 본래 것이 가려진다.
func TestSetDisabled_다시_사용하면_옮겨_둔_기억을_되돌린다(t *testing.T) {
	a, _, u, home, _ := stoppedOne(t)
	if err := os.Rename(home, goneOf(home)); err != nil {
		t.Fatal(err)
	}
	if err := a.SetDisabled(u.ID, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(home, "memory.db")) || exists(goneOf(home)) {
		t.Error("기억이 제자리에 없다")
	}
}

func TestUpgradeCopies_올리기_전_사본만_센다(t *testing.T) {
	dir := oldAccountsOf(t, 2)
	a := upgraded(t, dir)
	if _, err := a.backup(filepath.Join(dir, "backups"), 0); err != nil {
		t.Fatal(err)
	}
	got, err := a.UpgradeCopies()
	if want := filepath.Join(dir, "backups", "before-accounts-3-"); err != nil || len(got) != 1 || !strings.HasPrefix(got[0], want) || !exists(got[0]) || len(upgradeCopies(t, dir)) != 2 {
		t.Errorf("%v %v", got, err)
	}
	fresh, _, _ := newAccounts(t)
	if got, err := fresh.UpgradeCopies(); err != nil || len(got) != 0 {
		t.Errorf("새 서버: %v %v", got, err)
	}
}
