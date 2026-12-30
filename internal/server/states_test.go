package server

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// setTo puts u in state as nothing but a test does: from any state, and with the logins and codes it has left where they are.
func setTo(t *testing.T, a *Accounts, u User, state State) {
	t.Helper()
	if _, err := a.db.Exec(`UPDATE users SET state=? WHERE id=?`, state, u.ID); err != nil {
		t.Fatal(err)
	}
}

// 사용 중이 아닌 계정은 가진 것이 무엇이든 들어오지 못한다. 중지가 지우는 로그인과 코드도 남겨 두고 본다: 지우는 것을 놓쳐도 질의가
// 막아야 한다.
func TestStates_사용_중이_아닌_계정은_로그인과_토큰의_모든_길에서_막힌다(t *testing.T) {
	for _, state := range []State{StateWaiting, StateStopped, StateActive} {
		t.Run(string(state), func(t *testing.T) {
			a, _, _ := newAccounts(t)
			u := userWith(t, a, "하영", goodPassword)
			checked := login(t, a, "하영", goodPassword)
			list := session(t, a, "하영", goodPassword)
			consent, _, err := a.StartConsent(checked, "요청")
			if err != nil {
				t.Fatal(err)
			}
			deviceToken, _ := connect(t, a, u.ID, "노트북")
			writer := deviceOf(t, a, u, "낮출 기기")
			id, err := a.Authenticate(deviceToken)
			if err != nil {
				t.Fatal(err)
			}
			reader, other := readOnly(t, a, u, "읽기 기기"), deviceOf(t, a, u, "끊을 기기")
			app := connected(t, a, "하영", appGrant(AccessWrite))
			appCode, computerCode := allowed(t, a, "하영", appGrant(AccessWrite)), allowed(t, a, "하영", deviceGrant(AccessWrite, ""))
			connectCode, setCode := newCode(t, a, u.ID), passwordCode(t, a, u.ID)
			setTo(t, a, u, state)
			before := rowsOf(t, a.db, func(table string, _ map[string]any) bool { return table == "login_failures" })
			for _, c := range []struct {
				what string
				want error
				got  func() error
			}{
				{"로그인", map[State]error{StateWaiting: ErrWaiting, StateStopped: ErrBadLogin}[state], func() error { return second(a.Login("하영", goodPassword, somewhere())) }},
				{"확인한 뒤의 웹 로그인", ErrBadLogin, func() error { return third(a.StartSession(checked)) }},
				{"확인한 뒤의 허락 로그인", ErrBadLogin, func() error { return third(a.StartConsent(checked, "요청")) }},
				{"웹 로그인", ErrNoSession, func() error { return second(a.Session(list)) }},
				{"권한 낮추기", ErrNoSession, func() error { return a.ChangeAccess(list, writer.ID, AccessRead, "", somewhere()) }},
				{"권한 올리기", ErrNoSession, func() error { return a.ChangeAccess(list, reader.ID, AccessWrite, goodPassword, somewhere()) }},
				{"연결 끊기", ErrNoSession, func() error { return a.EndConnection(list, other.ID) }},
				{"허락", ErrNoSession, func() error { return second(a.Allow(consent, "요청", appGrant(AccessRead))) }},
				{"허락한 뒤의 일", ErrNoSession, func() error { return a.TakeConsent(consent, "요청", func(*sql.Tx, User) error { return nil }) }},
				{"컴퓨터의 토큰", ErrUnauthorized, func() error { return second(a.Authenticate(deviceToken)) }},
				{"확인한 뒤의 쓰기", ErrUnauthorized, func() error { return a.stillWrites(id) }},
				{"컴퓨터가 만드는 코드", ErrUnauthorized, func() error { return third(a.CodeFrom(id, AccessWrite)) }},
				{"앱의 토큰", ErrUnauthorized, func() error { return second(a.AuthenticateApp(app.Access)) }},
				{"앱의 갱신", errGrant, func() error { return second(a.Refresh(app.Refresh, testApp)) }},
				{"앱의 허락 코드", errGrant, func() error { return second(a.Redeem(use(appCode, appGrant(AccessWrite)))) }},
				{"컴퓨터의 허락 코드", errGrant, func() error { return second(a.Redeem(use(computerCode, deviceGrant(AccessWrite, "")))) }},
				{"연결 코드", ErrBadCode, func() error { return third(a.Connect(connectCode, "새 기기")) }},
				{"새 연결 코드", ErrNoUser, func() error { return third(a.NewCode(u.ID)) }},
				{"비밀번호 코드", ErrBadPasswordCode, func() error {
					return a.SetPassword(setCode, "새로 정한 비밀번호 열다섯 글자", somewhere(), false)
				}},
				{"새 비밀번호 코드", ErrNoUser, func() error { return third(a.NewPasswordCode(u.ID)) }},
			} {
				err := c.got()
				if state != StateActive && !errors.Is(err, c.want) {
					t.Errorf("%s: %v, 바라는 것 %v", c.what, err, c.want)
				}
				if state == StateActive && err != nil && c.what != "허락한 뒤의 일" { // 바로 앞의 허락이 그 로그인을 썼다
					t.Errorf("사용 중인 계정의 %s: %v", c.what, err)
				}
			}
			if state != StateActive {
				sameRows(t, string(state), before, rowsOf(t, a.db, func(table string, _ map[string]any) bool { return table == "login_failures" }))
			}
		})
	}
}

func third[A, B any](_ A, _ B, err error) error { return err }

func TestSetDisabled_중지하면_웹_로그인과_쓰지_않은_코드가_끝나고_연결은_남는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	u, other := userWith(t, a, "하영", goodPassword), userWith(t, a, "민", goodPassword)
	list, theirs := session(t, a, "하영", goodPassword), session(t, a, "민", goodPassword)
	token, _ := connect(t, a, u.ID, "노트북")
	app := connected(t, a, "하영", appGrant(AccessWrite)) // 쓴 허락 코드가 남는다: 다시 오면 알아채야 한다
	allowed(t, a, "하영", appGrant(AccessWrite))
	code, setCode := newCode(t, a, u.ID), passwordCode(t, a, u.ID)
	theirCode := newCode(t, a, other.ID)
	for _, stopped := range []bool{true, true, false, false} { // 이미 그 상태면 그대로다
		if err := a.SetDisabled(u.ID, stopped); err != nil {
			t.Fatal(err)
		}
		if got, err := a.UserNamed("하영"); err != nil || got.Disabled != stopped || got.State != map[bool]State{true: StateStopped, false: StateActive}[stopped] {
			t.Errorf("%+v %v", got, err)
		}
	}
	if _, err := a.Session(list); !errors.Is(err, ErrNoSession) {
		t.Errorf("앞의 웹 로그인: %v", err)
	}
	if _, _, err := a.Connect(code, "새 기기"); !errors.Is(err, ErrBadCode) {
		t.Errorf("앞의 연결 코드: %v", err)
	}
	if err := a.SetPassword(setCode, goodPassword, somewhere(), false); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("앞의 비밀번호 코드: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM auth_codes WHERE used_at=0`) + count(t, a, `SELECT 10*COUNT(*) FROM auth_codes WHERE used_at<>0`); n != 10 {
		t.Errorf("허락 코드 %d", n)
	}
	if _, err := a.Authenticate(token); err != nil {
		t.Errorf("컴퓨터: %v", err)
	}
	refreshed(t, a, app.Refresh)
	if _, err := a.Session(theirs); err != nil {
		t.Errorf("다른 계정의 웹 로그인: %v", err)
	}
	if _, _, err := a.Connect(theirCode, "새 기기"); err != nil {
		t.Errorf("다른 계정의 코드: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE user_id=? AND what IN ('user.disabled','user.enabled')`, u.ID); n != 2 {
		t.Errorf("기록 %d", n)
	}
	if err := a.SetDisabled("u-없음", true); !errors.Is(err, ErrNoUser) {
		t.Errorf("없는 계정: %v", err)
	}
}

// 승인은 관리자가 가입 요청을 보고 하는 일이다. 중지와 다시 사용을 거쳐 승인을 건너뛰지 못한다.
func TestSetDisabled_승인을_기다리는_계정은_바꾸지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자")
	u := addUser(t, a, "하영")
	setTo(t, a, u, StateWaiting)
	for _, stopped := range []bool{true, false} {
		if err := a.SetDisabled(u.ID, stopped); !errors.Is(err, ErrWaiting) {
			t.Errorf("%v: %v", stopped, err)
		}
	}
	if got, err := a.UserNamed("하영"); err != nil || got.State != StateWaiting || got.Disabled {
		t.Errorf("%+v %v", got, err)
	}
}

// 상태를 적는 곳이 흩어지면 그때 끝나야 할 로그인과 마지막 관리자 규칙을 빠뜨린다.
func TestSource_상태는_한_곳에서만_적는다(t *testing.T) {
	checkWrites(t, "state", "setState", "insertUser", "upgradeFrom2") // insertUser는 새 계정의 처음 상태
}

// checkWrites goes through the source for the SQL that writes column of users, and says where it is written outside the
// functions and constants called names.
func checkWrites(t *testing.T, column string, names ...string) {
	t.Helper()
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	var (
		writes = regexp.MustCompile(`(?s)UPDATE users SET (.*?)(?:WHERE|;|$)|INSERT INTO users\s*\(([^)]*)\)`)
		word   = regexp.MustCompile(`\b` + column + `\b`)
		found  []string
	)
	look := func(name string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			for _, m := range writes.FindAllStringSubmatch(lit.Value, -1) {
				if word.MatchString(m[1]+" "+m[2]) && !slices.Contains(found, name) {
					found = append(found, name)
				}
			}
			return true
		})
	}
	for _, f := range pkgs["server"].Files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				look(d.Name.Name, d)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						look(v.Names[0].Name, v)
					}
				}
			}
		}
	}
	slices.Sort(found)
	slices.Sort(names)
	if !slices.Equal(found, names) {
		t.Errorf("users.%s를 적는 곳 %v, 바라는 것 %v", column, found, names)
	}
}
