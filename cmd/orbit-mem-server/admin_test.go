package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/server"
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
	if r := do("user", "list", "--json"); json.Unmarshal([]byte(r.out), &us) != nil || len(us) != 4 || !us[0].Admin || !us[1].Disabled || us[2].State != "waiting" || us[2].Disabled {
		t.Errorf("%+v", r)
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
			if c.gone && !strings.Contains(r.out, "14일") {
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
	dir, _ := deletable(t)
	left := filepath.Join(dir, "spaces", ".gone-s-0123456789ab")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	if r := do("user", "delete", "이미지운이"); r.code != 0 || there(left) || !strings.Contains(r.out, "1개") {
		t.Errorf("%+v, 폴더 %v", r, there(left))
	}
	if r := do("user", "delete", "이미지운이"); r.code != 1 || r.err == "" { // 남은 것이 없으면 없는 계정이다
		t.Errorf("%+v", r)
	}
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
	if r := do("signup", "all"); r.code != 1 || !strings.Contains(r.err, "request") {
		t.Errorf("모르는 방식: %+v", r)
	}
	if r := do("signup"); r.code != 2 {
		t.Errorf("인자 없음: %+v", r)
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
	if r := do("user", "password", "하영"); r.code != 0 || !strings.Contains(r.out, "https://mem.example.com/password?code=") || !strings.Contains(r.out, "코드: ") {
		t.Errorf("%+v", r)
	}
}

func TestServe_관리자가_없으면_켤_때마다_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	served := func(dir string) string {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var logs syncBuffer
		ended := make(chan error, 1)
		go func() {
			ended <- listenAndServe(ctx, &app{stderr: &logs}, options{data: dir, listen: "127.0.0.1:0"})
		}()
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(logs.String(), "127.0.0.1:") && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		}
		cancel()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		return logs.String()
	}
	dir := oldData(t)
	changeDB(t, dir, `UPDATE users SET disabled_at=0`) // 쓰는 계정이 둘인 옛 서버
	for i := range 2 {
		if got := served(dir); strings.Count(got, "user admin") != 1 {
			t.Errorf("%d번째: %s", i+1, got)
		}
	}
	if r := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})("user", "admin", "하영", "on"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	for name, dir := range map[string]string{"정한 뒤": dir, "새 서버": t.TempDir(), "계정이 하나인 옛 서버": oldData(t)} {
		if got := served(dir); strings.Contains(got, "user admin") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestServe_켤_때_도중에_멈춘_지우기를_정리한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir, home := deletable(t)
	left, back := filepath.Join(dir, "spaces", ".gone-s-0123456789ab"), filepath.Join(filepath.Dir(home), ".gone-"+filepath.Base(home))
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(home, back); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var logs syncBuffer
	ended := make(chan error, 1)
	go func() {
		ended <- listenAndServe(ctx, &app{stderr: &logs}, options{data: dir, listen: "127.0.0.1:0"})
	}()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(logs.String(), "127.0.0.1:") && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
	}
	cancel()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if there(left) || there(back) || !there(home) {
		t.Errorf("남은 것 %v %v, 되돌린 것 %v: %s", there(left), there(back), there(home), logs.String())
	}
}
