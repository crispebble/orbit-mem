package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

type run struct {
	code     int
	out, err string
}

func runner(t *testing.T, env map[string]string) func(args ...string) run {
	t.Helper()
	return typing(t, env, strings.NewReader(""))
}

// typing is runner of a person who answers what a command asks with what is read from in.
func typing(t *testing.T, env map[string]string, in io.Reader) func(args ...string) run {
	t.Helper()
	return func(args ...string) run {
		var out, errs bytes.Buffer
		a := &app{stdin: in, stdout: &out, stderr: &errs, getenv: func(k string) string { return env[k] }}
		code := a.main(args)
		return run{code, out.String(), errs.String()}
	}
}

func TestServerCLI_계정을_만들고_기기를_끊는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "add", "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	r := do("user", "add", "하영", "--json")
	var made codeOut
	if err := json.Unmarshal([]byte(r.out), &made); r.code != 0 || err != nil || made.Code == "" {
		t.Fatalf("%+v %v", r, err)
	}
	if r := do("user", "add", "하영"); r.code != 1 || !strings.Contains(r.err, "이미") {
		t.Errorf("같은 이름: %+v", r)
	}
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	token, d, err := s.Connect(made.Code, "노트북")
	if err != nil {
		t.Fatal(err)
	}
	if r := do("device", "list", "하영"); r.code != 0 || !strings.Contains(r.out, d.ID) || !strings.Contains(r.out, "노트북") || strings.Contains(r.out, token) {
		t.Errorf("기기 목록: %+v", r)
	}
	if r := do("device", "revoke", "하영", d.ID); r.code != 0 {
		t.Errorf("끊기: %+v", r)
	}
	if _, err := s.Authenticate(token); err == nil {
		t.Error("끊은 토큰이 통한다")
	}
	s.Close()
	if r := do("user", "disable", "하영"); r.code != 0 {
		t.Errorf("멈추기: %+v", r)
	}
	if r := do("user", "code", "하영"); r.code != 1 || !strings.Contains(r.err, "멈") {
		t.Errorf("멈춘 계정의 코드: %+v", r)
	}
	if r := do("user", "enable", "하영"); r.code != 0 {
		t.Errorf("다시 켜기: %+v", r)
	}
	if r := do("user", "list"); r.code != 0 || !strings.Contains(r.out, "하영") {
		t.Errorf("목록: %+v", r)
	}
}

func TestServerCLI_틀린_명령은_사용법을_보인다(t *testing.T) {
	do := runner(t, map[string]string{"ORBIT_LANG": "en"})
	for _, args := range [][]string{{}, {"user"}, {"user", "add"}, {"nope"}, {"user", "add", "a", "b"}, {"user", "list", "--nope"}} {
		if r := do(args...); r.code != 2 || r.err == "" || r.out != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := do("user", "list"); r.code != 1 || !strings.Contains(r.err, dataEnv) {
		t.Errorf("데이터 폴더 없음: %+v", r)
	}
	if r := do("version"); r.code != 0 || !strings.HasPrefix(r.out, "orbit-mem-server ") {
		t.Errorf("version: %+v", r)
	}
}

// given is the server.Decision of a public address a person gave: without one for "".
func given(t *testing.T, address string) server.Decision {
	t.Helper()
	if address == "" {
		return server.Decision{From: server.FromNone}
	}
	p, err := server.ParsePublicURL(address)
	if err != nil {
		t.Fatal(err)
	}
	return server.Decision{Public: p, From: server.FromGiven}
}

func TestServe_요청을_받고_신호에_끝난다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var logs bytes.Buffer
	ended := make(chan error, 1)
	go func() { ended <- serve(ctx, &app{stderr: &logs}, s, options{data: dir}, given(t, ""), l) }()
	res, err := http.Get("http://" + l.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cancel()
	if err := <-ended; err != nil || res.StatusCode != 200 {
		t.Errorf("%v %d", err, res.StatusCode)
	}
}

func TestServerCLI_계정이_없으면_계정_사본을_만들지_않았다고_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	cli := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	cli("user", "list") // server.db가 생긴다
	good := filepath.Join(dir, "backups", "server-"+time.Now().Format("20060102")+".sqlite")
	if err := os.MkdirAll(filepath.Dir(good), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(good, []byte("정상 사본"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := cli("backup")
	if r.code != 0 || !strings.Contains(r.out, "계정: 사본을 만들지 않았습니다") || !strings.Contains(r.out, "계정이 하나도 없습니다") || strings.Contains(r.out, good) {
		t.Errorf("%+v", r)
	}
	r = cli("backup", "--json")
	var made []server.Copied
	if err := json.Unmarshal([]byte(r.out), &made); r.code != 0 || err != nil || len(made) != 1 || made[0].Path != "" || made[0].Skipped == "" {
		t.Errorf("%+v %v", r, err)
	}
	if b, err := os.ReadFile(good); err != nil || string(b) != "정상 사본" {
		t.Errorf("사본이 달라졌다: %q %v", b, err)
	}
}

func TestServerCLI_백업하고_되살린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	cli := runner(t, map[string]string{dataEnv: dir})
	cli("user", "add", "minji")
	if r := cli("backup"); r.code != 0 || strings.Count(r.out, "\n") != 1 {
		t.Fatalf("쓰지 않은 공간뿐이면 계정만: %+v", r)
	}
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.UserNamed("minji")
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	st, err := memory.Open(filepath.Join(dir, "spaces", u.Space, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if r := cli("backup"); r.code != 0 || !strings.Contains(r.out, "minji: ") {
		t.Fatalf("%+v", r)
	}
	var list []struct{ Name string }
	if r := cli("backup", "list", "minji", "--json"); r.code != 0 || json.Unmarshal([]byte(r.out), &list) != nil || len(list) != 1 {
		t.Fatalf("%+v", r)
	}
	if r := cli("backup", "restore", "minji", list[0].Name); r.code != 0 || !strings.Contains(r.out, "--yes") {
		t.Errorf("묻지 않았다: %+v", r)
	}
	if r := cli("backup", "list", "minji"); strings.Contains(r.out, "before-restore") {
		t.Errorf("--yes 없이 되살렸다: %s", r.out)
	}
	if r := cli("backup", "restore", "minji", list[0].Name, "--yes"); r.code != 0 || !strings.Contains(r.out, "before-restore") {
		t.Errorf("%+v", r)
	}
	if r := cli("backup", "restore", "minji", "memory.db", "--yes"); r.code != 1 {
		t.Errorf("없는 사본: %+v", r)
	}
	if r := cli("serve", "--backup-keep", "-1"); r.code != 1 {
		t.Errorf("틀린 날수: %+v", r)
	}
}

func TestServerCLI_틀린_공개_주소로는_켜지_않는다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	for _, address := range []string{"ftp://mem.example.com", "http://mem.example.com/memory", "https://mem.example.com/memory", "mem.example.com"} {
		if r := do("serve", "--listen", "127.0.0.1:0", "--public-url", address); r.code != 1 || !strings.Contains(r.err, "--public-url") {
			t.Errorf("%s: %+v", address, r)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "server.db")); err == nil {
		t.Error("시작하지 않았는데 계정 DB를 만들었다")
	}
}

func TestServerCLI_틀린_앱으로는_켜지_않는다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	for _, x := range [][2]string{{"--app", "http://app.example.com/client.json"}, {"--app", "my-app"}, {"--app-id", "my-app"},
		{"--app-id", "my-app=http://app.example.com/cb"}, {"--app-id", "orbit-mem-cli=https://app.example.com/cb"}} {
		if r := do("serve", "--listen", "127.0.0.1:0", "--public-url", "https://mem.example.com", "--app-id", "good=https://app.example.com/cb", x[0], x[1]); r.code != 1 || !strings.Contains(r.err, x[0]) {
			t.Errorf("%v: %+v", x, r)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "server.db")); err == nil {
		t.Error("시작하지 않았는데 계정 DB를 만들었다")
	}
}

// 명령에 적은 앱만 허락 화면에 닿는다.
func TestServe_적은_앱을_믿는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.AddUser("하영"); err != nil { // 계정이 없으면 첫 설정이다
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const unread = "https://127.0.0.1:1/client.json" // 아무도 듣지 않는 포트라 읽지 못한다
	at := "http://" + l.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	var logs bytes.Buffer
	ended := make(chan error, 1)
	o := options{data: dir, apps: []string{unread}, appIDs: []string{"one=https://app.example.com/cb", "two=http://localhost/cb"}}
	go func() { ended <- serve(ctx, &app{stderr: &logs}, s, o, given(t, at), l) }()
	for id, x := range map[string]struct {
		to     string
		status int
	}{"one": {"https://app.example.com/cb", 200}, "two": {"http://localhost:4000/cb", 200}, "three": {"https://app.example.com/cb", 400}, unread: {"https://app.example.com/cb", 503}} {
		res, err := http.Get(at + "/oauth/authorize?" + url.Values{"client_id": {id}, "redirect_uri": {x.to}, "response_type": {"code"}, "resource": {at + "/mcp"},
			"code_challenge": {strings.Repeat("a", 43)}, "code_challenge_method": {"S256"}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != x.status {
			t.Errorf("%s: %d, 바라는 것 %d", id, res.StatusCode, x.status)
		}
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if !strings.Contains(logs.String(), "app "+unread+": ") {
		t.Errorf("읽지 못한 까닭이 기록에 없다:\n%s", logs.String())
	}
}

func TestRun_serve는_no_apps를_받는다(t *testing.T) {
	for _, on := range []bool{false, true} {
		var got options
		args := []string{"--public-url", "https://mem.example.com"}
		if on {
			args = append(args, "--no-apps")
		}
		c := command{name: "serve", usage: "usage.server.serve", run: func(_ *app, o options, _ []string) error { got = o; return nil }}
		if err := (&app{stderr: io.Discard, getenv: func(string) string { return "" }}).run(c, args); err != nil || got.noApps != on {
			t.Errorf("%v: %v %v", on, got.noApps, err)
		}
	}
	if !strings.Contains(i18n.T("usage.server.serve"), "--no-apps") {
		t.Error("사용법에 없다")
	}
}

// --no-apps는 앱의 길만 닫는다: 앱이 읽는 문서와 /mcp가 없고, 로그인 화면과 컴퓨터의 길은 그대로다.
func TestServe_앱을_받지_않으면_mcp만_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for _, off := range []bool{false, true} {
		dir := t.TempDir()
		s, err := server.OpenAccounts(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddUser("하영"); err != nil { // 계정이 없으면 첫 설정이다
			t.Fatal(err)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		at := "http://" + l.Addr().String()
		ctx, cancel := context.WithCancel(context.Background())
		var logs bytes.Buffer
		ended := make(chan error, 1)
		go func() {
			ended <- serve(ctx, &app{stderr: &logs}, s, options{data: dir, noApps: off, appIDs: []string{"one=https://app.example.com/cb"}}, given(t, at), l)
		}()
		for path, want := range map[string][2]int{"/mcp": {401, 404}, "/.well-known/oauth-protected-resource/mcp": {200, 404}, "/login": {200, 200}, "/v1/changes": {401, 401},
			"/.well-known/oauth-authorization-server": {200, 200}} {
			ask := http.Get
			if path == "/mcp" {
				ask = func(url string) (*http.Response, error) {
					return http.Post(url, "application/json", strings.NewReader("{}"))
				}
			}
			res, err := ask(at + path)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if i := map[bool]int{false: 0, true: 1}[off]; res.StatusCode != want[i] {
				t.Errorf("앱을 받지 않음 %v, %s: %d", off, path, res.StatusCode)
			}
		}
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
		s.Close()
	}
}

func TestServe_공개_주소를_주면_로그인_화면을_연다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for address, want := range map[string]int{"": 404, "http://127.0.0.1": 421, "self": 200} {
		dir := t.TempDir()
		s, err := server.OpenAccounts(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddUser("하영"); err != nil { // 계정이 없으면 첫 설정이다
			t.Fatal(err)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if address == "self" {
			address = "http://" + l.Addr().String()
		}
		ctx, cancel := context.WithCancel(context.Background())
		var logs bytes.Buffer
		ended := make(chan error, 1)
		go func() { ended <- serve(ctx, &app{stderr: &logs}, s, options{data: dir}, given(t, address), l) }()
		res, err := http.Get("http://" + l.Addr().String() + "/login")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		cancel()
		if err := <-ended; err != nil || res.StatusCode != want {
			t.Errorf("%q: %v %d, 바라는 것 %d", address, err, res.StatusCode, want)
		}
		s.Close()
	}
}
