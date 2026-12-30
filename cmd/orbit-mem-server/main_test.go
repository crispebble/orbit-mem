package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

type run struct {
	code     int
	out, err string
}

func runner(t *testing.T, env map[string]string) func(args ...string) run {
	t.Helper()
	return func(args ...string) run {
		var out, errs bytes.Buffer
		a := &app{stdout: &out, stderr: &errs, getenv: func(k string) string { return env[k] }}
		code := a.main(args)
		return run{code, out.String(), errs.String()}
	}
}

func TestServerCLI_계정을_만들고_기기를_끊는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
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
	go func() { ended <- serve(ctx, &app{stderr: &logs}, s, options{data: dir}, l) }()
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
