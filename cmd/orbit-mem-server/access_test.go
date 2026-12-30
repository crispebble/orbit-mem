package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// oldData is a data folder with the server.db of 0.27.0.
func oldData(t *testing.T) (dir string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir = t.TempDir()
	text, err := os.ReadFile(filepath.Join("..", "..", "internal", "server", "testdata", "accounts-v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(string(text)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// changeDB runs q on the server.db of dir as another program would.
func changeDB(t *testing.T, dir, q string, args ...any) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func userVersion(t *testing.T, dir string) (v int) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	db, err := sqlitedb.OpenWith(filepath.Join(dir, "server.db"), sqlitedb.Options{Busy: time.Second, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestServerCLI_읽기_전용_코드와_권한_바꾸기(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	code := func(args ...string) codeOut {
		t.Helper()
		var out codeOut
		if r := do(append(args, "--json")...); r.code != 0 || json.Unmarshal([]byte(r.out), &out) != nil {
			t.Fatalf("%v: %+v", args, r)
		}
		return out
	}
	added, plain, readOnly := code("user", "add", "하영", "--read-only"), code("user", "code", "하영"), code("user", "code", "--read-only", "하영")
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var last server.Device
	var token string
	for _, c := range []struct {
		made codeOut
		want server.Access
	}{{added, server.AccessRead}, {plain, server.AccessWrite}, {readOnly, server.AccessRead}} {
		if token, last, err = s.Connect(c.made.Code, "노트북"); err != nil || last.Access != c.want || c.made.Access != c.want {
			t.Errorf("%+v: %+v %v", c.made, last, err)
		}
	}
	if r := do("user", "code", "하영", "--read-only"); !strings.Contains(r.out, "읽기 전용") {
		t.Errorf("코드의 권한을 알리지 않는다: %+v", r)
	}
	if r := do("user", "code", "하영"); strings.Contains(r.out, "읽기 전용") {
		t.Errorf("쓰기 코드를 읽기 전용이라고 한다: %+v", r)
	}
	line := func() string {
		for l := range strings.Lines(do("device", "list", "하영").out) {
			if strings.Contains(l, last.ID) {
				return l
			}
		}
		return ""
	}
	if l := line(); !strings.Contains(l, "기기") || !strings.Contains(l, "읽기 전용") {
		t.Errorf("목록: %q", l)
	}
	if r := do("device", "access", "하영", last.ID, "write"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	if id, err := s.Authenticate(token); err != nil || id.Access != server.AccessWrite || !strings.Contains(line(), "읽기·쓰기") {
		t.Errorf("바꾼 뒤: %+v %v %q", id, err, line())
	}
	do("user", "add", "민")
	for name, args := range map[string][]string{"모르는 권한": {"하영", last.ID, "admin"}, "남의 연결": {"민", last.ID, "read"}, "없는 연결": {"하영", "d-0", "read"}} {
		if r := do(append([]string{"device", "access"}, args...)...); r.code != 1 || r.err == "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if id, err := s.Authenticate(token); err != nil || id.Access != server.AccessWrite {
		t.Errorf("거절한 명령이 바꾸었다: %+v %v", id, err)
	}
	if r := do("device", "revoke", "하영", last.ID, "--read-only"); r.code != 2 {
		t.Errorf("다른 명령이 --read-only를 받는다: %+v", r)
	}
}

func TestServerCLI_비밀번호_코드를_만든다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "add", "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	do("user", "add", "하영")
	var out passwordCodeOut
	if r := do("user", "password", "하영", "--json"); r.code != 0 || json.Unmarshal([]byte(r.out), &out) != nil || out.Code == "" || out.User.Name != "하영" || out.Expires == 0 {
		t.Fatalf("%+v", r)
	}
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const password = "명령이 만든 코드로 정한 비밀번호"
	if err := s.SetPassword(out.Code, password, "192.0.2.1", false); err != nil {
		t.Fatal(err)
	}
	if u, err := s.Login("하영", password, "192.0.2.1"); err != nil || u.ID != out.User.ID {
		t.Errorf("%+v %v", u, err)
	}
	if r := do("user", "password", "하영"); r.code != 0 || !strings.Contains(r.out, "서버 주소 뒤에 /password를 붙인 화면에서 넣으세요") {
		t.Errorf("넣을 곳을 알리지 않는다: %+v", r)
	}
	if r := do("user", "password", "하영", password); r.code != 2 { // 비밀번호는 명령의 인자로 받지 않는다
		t.Errorf("비밀번호를 인자로 받는다: %+v", r)
	}
	if r := do("user", "password", "없는이"); r.code != 1 || r.err == "" {
		t.Errorf("없는 계정: %+v", r)
	}
	do("user", "disable", "하영")
	if r := do("user", "password", "하영"); r.code != 1 || !strings.Contains(r.err, "user enable") {
		t.Errorf("멈춘 계정: %+v", r)
	}
}

// 옛 서버가 도는 중일 수 있다: 명령은 계정 DB를 올리지 않는다.
func TestServerCLI_옛_계정_DB는_서버만_올린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := oldData(t)
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	for _, c := range commands() {
		if c.name == "serve" || c.name == "version" {
			continue
		}
		args := strings.Fields(c.name)
		for range c.args {
			args = append(args, "하영")
		}
		if r := do(args...); r.code != 1 || !strings.Contains(r.err, "서버를 먼저 새 버전으로 다시 켜세요") {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	// 포트를 잡지 못한 서버도 올리지 않는다: 그 포트의 옛 서버가 아직 돈다
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if r := do("serve", "--listen", l.Addr().String()); r.code != 1 {
		t.Errorf("%+v", r)
	}
	if v := userVersion(t, dir); v != 1 {
		t.Errorf("버전 %d", v)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(err) {
		t.Errorf("사본 폴더: %v", err)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestServe_포트를_잡은_뒤_옛_계정_DB를_올린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := oldData(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var logs syncBuffer
	ended := make(chan error, 1)
	go func() {
		ended <- listenAndServe(ctx, &app{stdout: &logs, stderr: &logs}, options{data: dir, listen: "127.0.0.1:0"})
	}()
	var addr string
	for deadline := time.Now().Add(10 * time.Second); addr == "" && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		addr = regexp.MustCompile(`127\.0\.0\.1:[0-9]+`).FindString(logs.String())
	}
	req, err := http.NewRequest("GET", "http://"+addr+"/v1/changes", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer omd_testdata-laptop-token") // accounts-v1.sql의 기기
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Orbit-Access") != "write" {
		t.Errorf("옛 기기: %d %q", res.StatusCode, res.Header.Get("Orbit-Access"))
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	copies, err := filepath.Glob(filepath.Join(dir, "backups", "before-accounts-3-*.sqlite"))
	if v := userVersion(t, dir); v != 3 || err != nil || len(copies) != 1 {
		t.Errorf("버전 %d, 사본 %v %v", v, copies, err)
	}
	// 올린 뒤에는 명령이 된다
	if r := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})("device", "list", "하영"); r.code != 0 || !strings.Contains(r.out, "읽기·쓰기") {
		t.Errorf("%+v", r)
	}
}

// 올리면서 이름이 겹친 계정은 번호를 붙여 남긴다: 서버가 몇 개인지 알리고, 이름은 적지 않는다.
func TestServe_올리며_바꾼_이름의_수를_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, extra := range map[string]int{"겹침": 2, "겹치지 않음": 0} {
		t.Run(name, func(t *testing.T) {
			dir := oldData(t)
			db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			for i := range extra {
				id := "u-00000000010" + string(rune('0'+i))
				if _, err := db.Exec(`INSERT INTO users(id, name, name_key, created_at) VALUES(?, ?, ?, ?)`, id, "Zoé", "raw-"+id, 1767000000000+i); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`INSERT INTO spaces(id, owner, kind, created_at) VALUES(?, ?, 'personal', 0)`, "s-"+id, id); err != nil {
					t.Fatal(err)
				}
			}
			if extra > 0 { // 셋이 한 이름이 되게 먼저 있던 계정을 더한다
				if _, err := db.Exec(`INSERT INTO users(id, name, name_key, created_at) VALUES('u-000000000099', 'ZOÉ', 'raw-99', 0)`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`INSERT INTO spaces(id, owner, kind, created_at) VALUES('s-99', 'u-000000000099', 'personal', 0)`); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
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
			got := logs.String()
			if said := strings.Contains(got, "user list"); said != (extra > 0) {
				t.Errorf("%s", got)
			}
			if extra > 0 && (!strings.Contains(got, "계정 2개") && !strings.Contains(got, "names of 2 accounts") || strings.Contains(strings.ToLower(got), "zo")) {
				t.Errorf("%s", got)
			}
		})
	}
}

func TestServerCLI_다음에_할_명령과_연결의_수를_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	for lang, want := range map[string]struct {
		one, two, password string
	}{"ko": {"연결 1개", "연결 2개", "서버 주소 뒤에 /password를 붙인 화면"}, "en": {"1 connection  ", "2 connections", "server address followed by /password"}} {
		do := runner(t, map[string]string{dataEnv: filepath.Join(dir, lang), "ORBIT_LANG": lang})
		do("user", "add", "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
		r := do("user", "add", "하영")
		for _, next := range []string{"orbit-mem connect", "orbit-mem-server user password", "orbit-mem login"} {
			if !strings.Contains(r.out, next) {
				t.Errorf("%s %q 없음: %+v", lang, next, r)
			}
		}
		if r := do("user", "password", "하영"); !strings.Contains(r.out, want.password) {
			t.Errorf("%s: %+v", lang, r)
		}
		s, err := server.OpenAccounts(filepath.Join(dir, lang))
		if err != nil {
			t.Fatal(err)
		}
		u, err := s.UserNamed("하영")
		if err != nil {
			t.Fatal(err)
		}
		for i, count := range []string{want.one, want.two} {
			code, _, err := s.NewCode(u.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.Connect(code, "노트북"+string(rune('0'+i))); err != nil {
				t.Fatal(err)
			}
			if r := do("user", "list"); !strings.Contains(r.out, count) {
				t.Errorf("%s: %+v", lang, r)
			}
		}
		if r := do("user", "disable", "하영"); r.code != 0 {
			t.Errorf("%s: %+v", lang, r)
		}
		if r := do("user", "list"); !strings.Contains(r.out, want.two) {
			t.Errorf("%s 멈춘 계정: %+v", lang, r)
		}
		s.Close()
	}
}
