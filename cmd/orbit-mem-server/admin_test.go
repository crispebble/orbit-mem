package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func opened(t *testing.T, dir string) *server.Accounts {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func named(t *testing.T, s *server.Accounts, name string) server.User {
	t.Helper()
	u, err := s.UserNamed(name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestServerCLI_첫_계정이_관리자가_되고_명령으로_바꾼다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	if r := do("user", "add", "하영"); r.code != 0 || !strings.Contains(r.out, "관리자") {
		t.Errorf("첫 계정: %+v", r)
	}
	if r := do("user", "add", "민"); r.code != 0 || strings.Contains(r.out, "관리자") {
		t.Errorf("다음 계정: %+v", r)
	}
	s := opened(t, dir)
	for _, args := range [][]string{{"admin", "하영", "off"}, {"disable", "하영"}} {
		if r := do(append([]string{"user"}, args...)...); r.code != 1 || !strings.Contains(r.err, "마지막 관리자") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := do("user", "admin", "민", "on"); r.code != 0 || !named(t, s, "민").Admin {
		t.Errorf("정하기: %+v", r)
	}
	if r := do("user", "admin", "하영", "off"); r.code != 0 || named(t, s, "하영").Admin {
		t.Errorf("빼기: %+v", r)
	}
	for _, args := range [][]string{{"민"}, {"민", "yes"}, {"민", "ON"}} {
		if r := do(append([]string{"user", "admin"}, args...)...); r.code != 2 {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := do("user", "admin", "없는이", "on"); r.code != 1 || r.err == "" {
		t.Errorf("없는 계정: %+v", r)
	}
	do("user", "disable", "하영")
	if r := do("user", "admin", "하영", "on"); r.code != 1 || named(t, s, "하영").Admin {
		t.Errorf("멈춘 계정: %+v", r)
	}
}

func TestServerCLI_목록에_관리자와_상태가_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	for _, name := range []string{"관리하는이", "멈춘이", "기다리는이", "쓰는이"} {
		do("user", "add", name)
	}
	do("user", "disable", "멈춘이")
	setWaiting(t, dir, "기다리는이")
	r := do("user", "list")
	want := map[string]string{"관리하는이": "관리자", "멈춘이": "멈춤", "기다리는이": "승인 대기", "쓰는이": ""}
	for line := range strings.Lines(r.out) {
		name, _, _ := strings.Cut(line, " ")
		for _, mark := range []string{"관리자", "멈춤", "승인 대기"} {
			if strings.Contains(line, mark) != (want[name] == mark) {
				t.Errorf("%s", line)
			}
		}
		delete(want, name)
	}
	if r.code != 0 || len(want) != 0 {
		t.Errorf("%+v, 빠진 것 %v", r, want)
	}
	var us []struct {
		Name            string
		State           string
		Admin, Disabled bool
	}
	if r := do("user", "list", "--json"); json.Unmarshal([]byte(r.out), &us) != nil || len(us) != 4 {
		t.Errorf("%+v", r)
	}
	for _, u := range us { // 같은 밀리초에 만든 계정의 차례는 정해져 있지 않다
		want := map[string]string{"멈춘이": "stopped", "기다리는이": "waiting"}[u.Name]
		if want == "" {
			want = "active"
		}
		if u.State != want || u.Admin != (u.Name == "관리하는이") || u.Disabled != (u.Name == "멈춘이") {
			t.Errorf("%+v", u)
		}
	}
	for _, command := range []string{"code", "password", "enable", "disable"} { // 승인을 건너뛰지 못한다
		if r := do("user", command, "기다리는이"); r.code != 1 || !strings.Contains(r.err, "승인을 기다리는") {
			t.Errorf("승인 대기의 user %s: %+v", command, r)
		}
	}
}

// setWaiting makes the account called name one that asked to sign up.
func setWaiting(t *testing.T, dir, name string) {
	t.Helper()
	changeDB(t, dir, `UPDATE users SET state='waiting' WHERE name=?`, name)
}

// deletable is a data folder with an admin and the stopped account 하영, and the memory folder of 하영.
func deletable(t *testing.T) (dir, home string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir = t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "add", "관리자")
	do("user", "add", "하영")
	do("user", "disable", "하영")
	s := opened(t, dir)
	home = filepath.Join(dir, "spaces", named(t, s, "하영").Space)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "memory.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, home
}

func there(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestServerCLI_이름을_다시_쳐야_지운다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, c := range map[string]struct {
		typed string
		yes   bool
		gone  bool
	}{
		"이름":      {"하영\n", false, true},
		"줄 끝 없음":  {" 하영 ", false, true},
		"다른 이름":   {"관리자\n", false, false},
		"y":       {"y\n", false, false},
		"그냥 엔터":   {"\n", false, false},
		"입력이 없음":  {"", false, false},
		"묻지 않고 함": {"", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, home := deletable(t)
			args := []string{"user", "delete", "하영"}
			if c.yes {
				args = append(args, "--yes")
			}
			r := typing(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"}, strings.NewReader(c.typed))(args...)
			if (r.code == 0) != c.gone || there(home) == c.gone {
				t.Errorf("%+v, 폴더 %v", r, there(home))
			}
			if asked := strings.Contains(r.err, "다시 입력"); asked == c.yes {
				t.Errorf("물음: %+v", r)
			}
			if c.gone && !strings.Contains(r.out, "기본 14일") {
				t.Errorf("사본에 남는 것을 알리지 않는다: %+v", r)
			}
			if !c.gone && !strings.Contains(r.err, "지우지 않았습니다") {
				t.Errorf("지우지 않은 것을 알리지 않는다: %+v", r)
			}
		})
	}
}

// asked runs do when the answer is asked for, and then gives answer.
type asked struct {
	do     func()
	answer *strings.Reader
}

func (a *asked) Read(p []byte) (int, error) {
	if a.do != nil {
		a.do()
		a.do = nil
	}
	return a.answer.Read(p)
}

func TestServerCLI_확인하는_사이_다시_사용한_계정은_지우지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir, home := deletable(t)
	env := map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"}
	in := &asked{func() { runner(t, env)("user", "enable", "하영") }, strings.NewReader("하영\n")}
	if r := typing(t, env, in)("user", "delete", "하영"); r.code != 1 || !there(home) {
		t.Errorf("%+v, 폴더 %v", r, there(home))
	}
	if u := named(t, opened(t, dir), "하영"); u.State != server.StateActive {
		t.Errorf("%+v", u)
	}
}

func TestServerCLI_멈추지_않은_계정은_묻기_전에_거절한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir, home := deletable(t)
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "enable", "하영")
	for _, args := range [][]string{{"하영"}, {"하영", "--yes"}, {"관리자", "--yes"}} {
		if r := do(append([]string{"user", "delete"}, args...)...); r.code != 1 || !strings.Contains(r.err, "user disable") || strings.Contains(r.err, "다시 입력") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if !there(home) {
		t.Error("폴더가 없다")
	}
}

func TestServerCLI_도중에_멈춘_지우기를_다시_돌리면_끝난다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir, left := halfDeleted(t)
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	// 남은 폴더가 누구의 것이었는지는 남기지 않는다. 이름을 잘못 쳤을 수도 있으니 지웠다고 답하지 않는다
	if r := do("user", "delete", "하녕"); r.code != 1 || there(left) || r.out != "" || !strings.Contains(r.err, "하녕 계정이 없습니다") || !strings.Contains(r.err, "앞서") || !strings.Contains(r.err, "1개") {
		t.Errorf("%+v, 폴더 %v", r, there(left))
	}
	if r := do("user", "delete", "하녕"); r.code != 1 || !strings.Contains(r.err, "하녕 계정이 없습니다") || strings.Contains(r.err, "앞서") {
		t.Errorf("남은 것이 없을 때: %+v", r)
	}
}

// halfDeleted is a data folder whose only account was deleted but for its memory folder, left.
func halfDeleted(t *testing.T) (dir, left string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir, home := deletable(t)
	left = filepath.Join(filepath.Dir(home), ".gone-"+filepath.Base(home))
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	changeDB(t, dir, `UPDATE users SET admin=0`) // 관리자가 없는 서버에서는 마지막 계정도 지운다
	do("user", "disable", "관리자")
	for _, name := range []string{"관리자", "하영"} {
		if r := do("user", "delete", name, "--yes"); r.code != 0 {
			t.Fatalf("%+v", r)
		}
	}
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, left
}

func TestServerCLI_지울_때_올리기_전_사본을_따로_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir, _ := deletable(t)
	copied := filepath.Join(dir, "backups", "before-accounts-3-20261230T090000.sqlite")
	if err := os.MkdirAll(filepath.Dir(copied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Deleted string   `json:"deleted"`
		Copies  []string `json:"copies"`
	}
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "add", "민")
	do("user", "disable", "민")
	if r := do("user", "delete", "하영", "--yes"); r.code != 0 || !strings.Contains(r.out, copied) || !there(copied) {
		t.Errorf("%+v", r)
	}
	if r := do("user", "delete", "민", "--yes", "--json"); json.Unmarshal([]byte(r.out), &out) != nil || out.Deleted != "민" || len(out.Copies) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestServerCLI_가입_방식을_바꾸면_도는_서버의_다음_요청이_읽는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	s := opened(t, dir) // 도는 서버의 것
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	said := map[string]bool{}
	for _, mode := range []server.Signup{server.SignupOpen, server.SignupRequest, server.SignupClosed} {
		r := do("signup", string(mode))
		if got, err := s.Settings(); r.code != 0 || err != nil || got.Signup != mode {
			t.Errorf("%s: %+v %+v %v", mode, r, got, err)
		}
		said[r.out] = true
	}
	if len(said) != 3 {
		t.Errorf("알린 글 %v", said)
	}
	if r := do("signup", "closed"); strings.Contains(r.out, "아직") { // 받지 않는 데에는 필요한 것이 없다
		t.Errorf("%+v", r)
	}
	if r := do("signup", "all"); r.code != 1 || !strings.Contains(r.err, "request") {
		t.Errorf("모르는 방식: %+v", r)
	}
	if r := do("signup"); r.code != 2 {
		t.Errorf("인자 없음: %+v", r)
	}
}

// 공개 주소나 쓰는 관리자가 없는 서버는 가입을 받지 못한다. 저장만 하고 된다고 답하면 안 된다.
func TestServerCLI_가입할_수_없는_서버면_무엇이_없는지_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	const address, admin = "--public-url", "user admin"
	for name, x := range map[string]struct {
		account, address bool
		change           string
		says, needs      []string
	}{
		"새 서버":    {false, false, "", []string{address, admin}, []string{"address", "admin"}},
		"주소가 없음":  {true, false, "", []string{address}, []string{"address"}},
		"관리자가 없음": {true, true, `UPDATE users SET admin=0`, []string{admin}, []string{"admin"}},
		"관리자를 멈춤": {true, true, `UPDATE users SET state='stopped'`, []string{admin}, []string{"admin"}},
		"다 있음":    {true, true, "", nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
			s := opened(t, dir)
			if x.account {
				do("user", "add", "관리자")
			}
			if x.address {
				if err := s.SaveSettings(func(s *server.Settings) { s.Address = "https://mem.example.com" }); err != nil {
					t.Fatal(err)
				}
			}
			if x.change != "" {
				changeDB(t, dir, x.change)
			}
			for _, mode := range []server.Signup{server.SignupOpen, server.SignupRequest} {
				r := do("signup", string(mode))
				if got, err := s.Settings(); r.code != 0 || err != nil || got.Signup != mode || strings.Contains(r.out, "아직") != (x.says != nil) {
					t.Errorf("%s: %+v %+v %v", mode, r, got, err)
				}
				for _, what := range []string{address, admin} {
					if strings.Contains(r.out, what) != slices.Contains(x.says, what) {
						t.Errorf("%s %s: %+v", mode, what, r)
					}
				}
				var out struct{ Needs []string }
				if r := do("signup", string(mode), "--json"); json.Unmarshal([]byte(r.out), &out) != nil || !slices.Equal(out.Needs, x.needs) {
					t.Errorf("%s: %+v", mode, r)
				}
			}
		})
	}
}

func TestServerCLI_주소를_알면_비밀번호_링크를_함께_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "add", "하영")
	var out passwordCodeOut
	if r := do("user", "password", "하영", "--json"); json.Unmarshal([]byte(r.out), &out) != nil || out.Link != "" || strings.Contains(r.out, "link") {
		t.Errorf("주소를 모를 때: %+v", r)
	}
	if until := time.UnixMilli(out.Expires); time.Until(until) < 23*time.Hour {
		t.Errorf("비밀번호가 없는 계정의 코드: %v", until)
	}
	if err := opened(t, dir).SaveSettings(func(s *server.Settings) { s.Address = "https://mem.example.com" }); err != nil {
		t.Fatal(err)
	}
	if r := do("user", "password", "하영", "--json"); json.Unmarshal([]byte(r.out), &out) != nil || out.Link != "https://mem.example.com/password?code="+out.Code {
		t.Errorf("%+v", r)
	}
	// 링크에 코드가 있고 손으로 넣는 화면은 없다: 코드를 따로 보이지 않는다
	if r := do("user", "password", "하영"); r.code != 0 || !strings.Contains(r.out, "https://mem.example.com/password?code=") || strings.Contains(r.out, "코드") ||
		!strings.Contains(r.out, "까지") {
		t.Errorf("%+v", r)
	}
	if err := opened(t, dir).SaveSettings(func(s *server.Settings) { s.Address, s.AddressFrom = "", server.FromNone }); err != nil {
		t.Fatal(err)
	}
	if r := do("user", "password", "하영"); r.code != 0 || !strings.Contains(r.out, "화면 없이") || !strings.Contains(r.out, "--public-url") ||
		!strings.Contains(r.out, "/password?code=") {
		t.Errorf("화면 없이 도는 서버: %+v", r)
	}
}

func TestServe_관리자가_없으면_켤_때마다_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := oldData(t)
	changeDB(t, dir, `UPDATE users SET disabled_at=0`) // 쓰는 계정이 둘인 옛 서버
	for i := range 2 {
		if got := servedOnce(t, dir); strings.Count(got, "user admin") != 1 {
			t.Errorf("%d번째: %s", i+1, got)
		}
	}
	if r := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})("user", "admin", "하영", "on"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	for name, dir := range map[string]string{"정한 뒤": dir, "새 서버": t.TempDir(), "계정이 하나인 옛 서버": oldData(t)} {
		if got := servedOnce(t, dir); strings.Contains(got, "user admin") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestServe_켤_때_도중에_멈춘_지우기를_정리한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir, home := deletable(t)
	back := filepath.Join(filepath.Dir(home), ".gone-"+filepath.Base(home))
	if err := os.Rename(home, back); err != nil {
		t.Fatal(err)
	}
	if logs := servedOnce(t, dir); there(back) || !there(home) {
		t.Errorf("남은 것 %v, 되돌린 것 %v: %s", there(back), there(home), logs)
	}
	emptied, left := halfDeleted(t)
	if logs := servedOnce(t, emptied); there(left) {
		t.Errorf("마지막 계정의 폴더가 남았다: %s", logs)
	}
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"server.db", "server.db-wal", "server.db-shm"} {
		if err := os.Remove(filepath.Join(emptied, file)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if logs := servedOnce(t, emptied); !there(left) {
		t.Errorf("계정 DB를 잃은 서버의 폴더를 지웠다: %s", logs)
	}
}

// servedOnce starts the server on dir, stops it once it listens, and gives what it logged.
func servedOnce(t *testing.T, dir string) string {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var logs syncBuffer
	ended := make(chan error, 1)
	go func() {
		ended <- listenAndServe(ctx, &app{stdout: &logs, stderr: &logs}, options{data: dir, listen: "127.0.0.1:0"})
	}()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(logs.String(), "127.0.0.1:") && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
	}
	cancel()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	return logs.String()
}

func TestServerCLI_계정_수와_용량을_보고_바꾼다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	s := opened(t, dir) // 도는 서버의 것
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	held := func(accounts int, bytes int64) {
		t.Helper()
		if got, err := s.Settings(); err != nil || got.MaxAccounts != accounts || got.MaxBytes != bytes {
			t.Errorf("%+v %v, 바란 값 %d %d", got, err, accounts, bytes)
		}
	}
	if r := do("limit"); r.code != 0 || !strings.Contains(r.out, "50개") || !strings.Contains(r.out, "200MB") {
		t.Errorf("지금 값: %+v", r)
	}
	if r := do("limit", "accounts", "7"); r.code != 0 || !strings.Contains(r.out, "7개") || !strings.Contains(r.out, "200MB") {
		t.Errorf("계정 수: %+v", r)
	}
	held(7, 200<<20)
	if r := do("limit", "storage", "500"); r.code != 0 || !strings.Contains(r.out, "500MB") {
		t.Errorf("용량: %+v", r)
	}
	held(7, 500<<20)
	var out limitOut
	if r := do("limit", "--json"); json.Unmarshal([]byte(r.out), &out) != nil || out != (limitOut{7, 500 << 20}) {
		t.Errorf("%+v", r)
	}
	if r := do("limit", "accounts", "8", "--json"); json.Unmarshal([]byte(r.out), &out) != nil || out != (limitOut{8, 500 << 20}) {
		t.Errorf("%+v", r)
	}
	for _, x := range [][2]string{
		{"accounts", "0"}, {"accounts", "10001"}, {"accounts", "-1"}, {"accounts", "많이"}, {"accounts", "1.5"}, {"accounts", "99999999999999999999"},
		{"storage", "0"}, {"storage", "9"}, {"storage", "100001"}, {"storage", "-1"}, {"storage", "200MB"},
		// 20비트를 밀면 넘쳐 범위 안의 값이 되는 수
		{"storage", "17592186044426"}, {"storage", "-17592186044216"}, {"storage", "99999999999999999999"},
	} {
		if r := do("limit", x[0], x[1]); r.code != 1 || !strings.Contains(r.err, server.ErrBadLimit.Error()) || r.out != "" {
			t.Errorf("%v: %+v", x, r)
		}
	}
	held(8, 500<<20)
	for _, args := range [][]string{{"limit", "accounts"}, {"limit", "storage", "20", "30"}, {"limit", "speed", "3"}} {
		if r := do(args...); r.code != 2 {
			t.Errorf("%v: %+v", args, r)
		}
	}
	// 올리면서 정해 둔 용량은 범위를 넘고 MB로 떨어지지 않을 수 있다: 계정 수를 바꿔도 그대로다
	const odd = int64(200000<<20 + 12345)
	if err := s.SaveSettings(func(set *server.Settings) { set.MaxBytes = 100000 << 20 }); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenWith(filepath.Join(dir, "server.db"), sqlitedb.Options{Busy: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE settings SET value=? WHERE key='max_bytes'`, odd); err != nil {
		t.Fatal(err)
	}
	if r := do("limit", "accounts", "9"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	held(9, odd)
}
