package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newAccounts(t *testing.T) (*Accounts, *clock, string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	a, err := OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	c := &clock{time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	a.Now = c.now
	return a, c, dir
}

func addUser(t *testing.T, a *Accounts, name string) User {
	t.Helper()
	u, err := a.AddUser(name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newCode(t *testing.T, a *Accounts, user string) string {
	t.Helper()
	code, _, err := a.NewCode(user)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func connect(t *testing.T, a *Accounts, user, name string) (string, Device) {
	t.Helper()
	token, d, err := a.Connect(newCode(t, a, user), name)
	if err != nil {
		t.Fatal(err)
	}
	return token, d
}

func TestAccounts_토큰이_계정과_공간과_기기를_정한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	ha, min := addUser(t, a, "하영"), addUser(t, a, "Min")
	if ha.Space == min.Space || ha.ID == min.ID {
		t.Fatalf("공간이 같다: %+v %+v", ha, min)
	}
	t1, d1 := connect(t, a, ha.ID, "노트북")
	t2, d2 := connect(t, a, ha.ID, "데스크톱")
	t3, d3 := connect(t, a, min.ID, "노트북")
	for token, want := range map[string]Identity{
		t1: {ha.ID, ha.Space, d1.ID, KindDevice, AccessWrite}, t2: {ha.ID, ha.Space, d2.ID, KindDevice, AccessWrite}, t3: {min.ID, min.Space, d3.ID, KindDevice, AccessWrite}} {
		if got, err := a.Authenticate(token); err != nil || got != want {
			t.Errorf("%+v %v, 바라는 것 %+v", got, err, want)
		}
	}
	for _, bad := range []string{"", "omd_", t1 + "x", strings.TrimPrefix(t1, tokenPrefix), hashOf(t1), tokenPrefix + hashOf(t1)} {
		if _, err := a.Authenticate(bad); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	us, err := a.Users()
	if err != nil || len(us) != 2 || us[0].Devices+us[1].Devices != 3 {
		t.Errorf("%+v %v", us, err)
	}
}

func TestConnect_코드는_십_분_동안_한_번만_쓴다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	code := newCode(t, a, u.ID)
	if len(code) != 11 || code[5] != '-' {
		t.Fatalf("코드 %q", code)
	}
	// 사람이 옮겨 적은 꼴: 소문자, 빈칸, 헷갈리는 글자
	typed := " " + strings.NewReplacer("-", " ", "0", "o", "1", "l").Replace(strings.ToLower(code))
	if _, _, err := a.Connect(typed, "노트북"); err != nil {
		t.Errorf("옮겨 적은 코드 %q: %v", typed, err)
	}
	if _, _, err := a.Connect(code, "노트북"); !errors.Is(err, ErrBadCode) {
		t.Errorf("두 번째: %v", err)
	}
	late := newCode(t, a, u.ID)
	c.t = c.t.Add(codeLife)
	if _, _, err := a.Connect(late, "노트북"); !errors.Is(err, ErrBadCode) {
		t.Errorf("지난 코드: %v", err)
	}
	if _, _, err := a.Connect("", "노트북"); !errors.Is(err, ErrBadCode) {
		t.Errorf("빈 코드: %v", err)
	}
	// 이름이 틀리면 코드는 남는다
	kept := newCode(t, a, u.ID)
	if _, _, err := a.Connect(kept, " \n"); !errors.Is(err, ErrBadName) {
		t.Errorf("빈 이름: %v", err)
	}
	if _, _, err := a.Connect(kept, "노트북"); err != nil {
		t.Errorf("이름을 고친 뒤: %v", err)
	}
}

func TestConnect_같은_코드를_함께_써도_기기는_하나다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	code := newCode(t, a, u.ID)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 8 {
		wg.Go(func() {
			if _, _, err := a.Connect(code, "노트북"); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			} else if !errors.Is(err, ErrBadCode) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	ds, err := a.Devices(u.ID)
	if ok != 1 || err != nil || len(ds) != 1 {
		t.Errorf("성공 %d, 기기 %d, %v", ok, len(ds), err)
	}
}

func TestAccounts_끊은_기기와_멈춘_계정은_거절된다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	ha, min := addUser(t, a, "하영"), addUser(t, a, "민")
	t1, d1 := connect(t, a, ha.ID, "노트북")
	t2, _ := connect(t, a, ha.ID, "데스크톱")
	if err := a.Revoke(min.ID, d1.ID); !errors.Is(err, ErrNoDevice) {
		t.Errorf("남의 기기를 끊었다: %v", err)
	}
	if err := a.Revoke(ha.ID, d1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(t1); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("끊은 기기: %v", err)
	}
	if _, err := a.Authenticate(t2); err != nil {
		t.Errorf("다른 기기: %v", err)
	}
	code := newCode(t, a, ha.ID)
	if err := a.SetDisabled(ha.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(t2); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("멈춘 계정: %v", err)
	}
	if _, _, err := a.Connect(code, "새것"); !errors.Is(err, ErrBadCode) {
		t.Errorf("멈춘 계정의 코드: %v", err)
	}
	if _, _, err := a.NewCode(ha.ID); !errors.Is(err, ErrNoUser) {
		t.Errorf("멈춘 계정에 새 코드: %v", err)
	}
	if err := a.SetDisabled(ha.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(t2); err != nil {
		t.Errorf("다시 켠 계정: %v", err)
	}
	if _, err := a.Authenticate(t1); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("다시 켜도 끊은 기기는 끊긴 채다: %v", err)
	}
}

func TestAddUser_이름은_대소문자를_가리지_않고_하나다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, " Min ")
	if u.Name != "Min" {
		t.Errorf("이름 %q", u.Name)
	}
	if _, err := a.AddUser("mIN"); !errors.Is(err, ErrUserExists) {
		t.Errorf("%v", err)
	}
	if got, err := a.UserNamed("MIN"); err != nil || got.ID != u.ID {
		t.Errorf("%+v %v", got, err)
	}
	for _, bad := range []string{"", "  ", "a\nb", "a\x00", strings.Repeat("가", 65), "\xff"} {
		if _, err := a.AddUser(bad); !errors.Is(err, ErrBadName) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if us, err := a.Users(); err != nil || len(us) != 1 {
		t.Errorf("거절한 계정이 남았다: %+v %v", us, err)
	}
}

func TestAccounts_파일에_토큰과_코드가_없다(t *testing.T) {
	a, _, dir := newAccounts(t)
	u := addUser(t, a, "하영")
	token, _ := connect(t, a, u.ID, "노트북")
	code := newCode(t, a, u.ID)
	files, err := filepath.Glob(filepath.Join(dir, "server.db*"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if s := string(b); strings.Contains(s, token) || strings.Contains(s, cleanCode(code)) || strings.Contains(s, code) {
			t.Errorf("%s에 비밀값이 그대로 있다", f)
		}
		if st, err := os.Stat(filepath.Join(dir, "server.db")); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("권한 %v %v", st.Mode(), err)
		}
	}
}

// 폴더에 묶인 기억은 기기의 id를 따라간다. 끊었던 컴퓨터가 다시 이으면 그 기기로 돌아오되, 이름을 아는 것만으로 남을 밀어내지는 못한다.
func TestConnectAgain_끊긴_제_연결만_이어_쓴다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u, other := userWith(t, a, "하영", goodPassword), addUser(t, a, "민")
	_, live := connect(t, a, u.ID, "거실 컴퓨터")
	oldToken, ended := connect(t, a, u.ID, "노트북")
	_, theirs := connect(t, a, other.ID, "민의 노트북")
	app := connected(t, a, "하영", appGrant(AccessWrite)).Device
	for _, x := range []struct{ user, device string }{{u.ID, ended.ID}, {other.ID, theirs.ID}, {u.ID, app.ID}} {
		if err := a.Revoke(x.user, x.device); err != nil {
			t.Fatal(err)
		}
	}
	again := func(was string) (string, Device) {
		t.Helper()
		token, d, err := a.ConnectAgain(newCode(t, a, u.ID), "새 이름", was)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := a.Authenticate(token); err != nil || id != (Identity{u.ID, u.Space, d.ID, KindDevice, AccessWrite}) {
			t.Errorf("%s: %+v %v", was, id, err)
		}
		return token, d
	}
	before := count(t, a, `SELECT COUNT(*) FROM devices`)
	if _, d := again(ended.ID); d.ID != ended.ID || d.Name != "새 이름" || d.CreatedAt != ended.CreatedAt {
		t.Errorf("끊긴 제 연결: %+v", d)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM devices`); n != before {
		t.Errorf("기기가 늘었다: %d", n-before)
	}
	if _, err := a.Authenticate(oldToken); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("앞의 토큰이 통한다: %v", err)
	}
	// 옛 사본으로 되살린 서버는 그 뒤에 이은 기기를 모른다
	if _, d := again("d-0123456789ab"); d.ID != "d-0123456789ab" {
		t.Errorf("모르는 연결: %+v", d)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE device_id='d-0123456789ab' AND what='device.added'`); n != 1 {
		t.Errorf("더한 기록 %d", n)
	}
	for what, was := range map[string]string{"이어진 것": live.ID, "남의 것": theirs.ID, "앱의 것": app.ID, "꼴이 틀린 것": "d-../x", "없음": ""} {
		if _, d := again(was); d.ID == was || d.ID == "" {
			t.Errorf("%s을 이었다: %+v", what, d)
		}
	}
	if got := connection(t, a, u, live); got != "write" {
		t.Errorf("이어진 연결이 %s", got)
	}
	// 읽기 코드는 읽기 연결이 된다
	if err := a.Revoke(u.ID, ended.ID); err != nil {
		t.Fatal(err)
	}
	code, _, err := a.NewAccessCode(u.ID, AccessRead)
	if err != nil {
		t.Fatal(err)
	}
	if _, d, err := a.ConnectAgain(code, "노트북", ended.ID); err != nil || d.ID != ended.ID || d.Access != AccessRead {
		t.Errorf("%+v %v", d, err)
	}
}
