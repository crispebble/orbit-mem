package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

type testCloud struct {
	accounts *server.Accounts
	user     server.User
	db, url  string
	http     *httptest.Server

	mu   sync.Mutex
	sent []string // 기기가 보낸 본문
	lose int      // 이만큼의 다음 쓰기는 하고 나서 답 없이 끊는다
}

// serve is the server with what the devices send kept.
func (c *testCloud) serve(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		c.mu.Lock()
		c.sent = append(c.sent, r.URL.Path+" "+string(b))
		lose := c.lose > 0 && r.Method == http.MethodPost
		if lose {
			c.lose--
		}
		c.mu.Unlock()
		if lose {
			h.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		h.ServeHTTP(w, r)
	})
}

// requests gives what was sent since the last call.
func (c *testCloud) requests() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := strings.Join(c.sent, "\n")
	c.sent = nil
	return out
}

func (c *testCloud) memories(t *testing.T) []memory.Memory {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return mustList(t, s)
}

func newCloud(t *testing.T) *testCloud {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	a, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, err := a.AddUser("하영")
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(dir, a, nil)
	c := &testCloud{accounts: a, user: u, db: filepath.Join(dir, "spaces", u.Space, "memory.db")}
	c.http = httptest.NewServer(c.serve(h))
	c.url = c.http.URL
	t.Cleanup(func() { c.http.Close(); h.Wait(); a.Close() })
	return c
}

func (c *testCloud) code(t *testing.T) string {
	t.Helper()
	code, _, err := c.accounts.NewCode(c.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (c *testCloud) save(t *testing.T, title string) memory.Memory {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: title, Topic: title, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func statusOf(t *testing.T) cloudStatus {
	t.Helper()
	var st cloudStatus
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestCloud_연결하고_받고_끊는다(t *testing.T) {
	c := newCloud(t)
	home(t)
	c.save(t, "배포는 금요일에 하지 않는다")
	if st := statusOf(t); st.Connected {
		t.Fatalf("%+v", st)
	}
	if _, errOut, code := run(t, "", "cloud", "sync"); code != 1 || !strings.Contains(errOut, "connect") {
		t.Errorf("연결 전의 받기: %d %s", code, errOut)
	}
	if _, errOut, code := run(t, "AAAAA-AAAAA\n", "connect", c.url); code != 1 || statusOf(t).Connected {
		t.Errorf("틀린 코드: %d %s", code, errOut)
	}
	code := c.code(t)
	runOK(t, code+"\n", "connect", c.url, "--name", "노트북") // 코드를 묻는다
	st := statusOf(t)
	if !st.Connected || st.Name != "노트북" || st.Memories != 1 || st.SyncedAt == 0 || st.Problem != "" {
		t.Errorf("%+v", st)
	}
	if _, _, code := run(t, "", "connect", c.url, "--code", c.code(t)); code != 1 {
		t.Error("이미 연결됐는데 또 연결한다")
	}
	// 저장한 적이 없는 기기도 클라우드 기억을 회상한다
	if out, errOut, _ := run(t, `{"cwd":"/tmp","session_id":"s-1","hook_event_name":"UserPromptSubmit","prompt":"배포 금요일에 해도 돼?"}`, "hook", "prompt"); !strings.Contains(out, "배포는 금요일에 하지 않는다") {
		t.Errorf("회상: %s %s", out, errOut)
	}
	// 로컬 기억 DB에는 들어가지 않는다
	if s := seed(t); len(mustList(t, s)) != 0 {
		t.Error("클라우드 기억이 로컬 DB에 들어갔다")
	}
	var next struct{ Code string }
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "code", "--json")), &next); err != nil {
		t.Fatal(err)
	}
	_, other, err := c.accounts.Connect(next.Code, "데스크톱")
	if err != nil {
		t.Fatal(err)
	}
	if out := runOK(t, "", "cloud", "devices"); !strings.Contains(out, other.ID) || !strings.Contains(out, "this device") {
		t.Errorf("기기 목록: %s", out)
	}
	runOK(t, "", "cloud", "devices", "revoke", other.ID)
	if _, _, code := run(t, "", "cloud", "devices", "revoke", st.Device); code != 1 {
		t.Error("이 기기를 목록에서 끊었다")
	}
	runOK(t, "", "disconnect")
	if st := statusOf(t); st.Connected || st.Memories != 0 {
		t.Errorf("끊은 뒤 %+v", st)
	}
	ds, err := c.accounts.Devices(c.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.RevokedAt == 0 {
			t.Errorf("서버에 토큰이 남았다: %+v", d)
		}
	}
}

func mustList(t *testing.T, s *memory.Store) []memory.Memory {
	t.Helper()
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestCloud_서버가_꺼져도_끊을_수_있다(t *testing.T) {
	c := newCloud(t)
	home(t)
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	c.http.Close()
	_, errOut, code := run(t, "", "disconnect")
	if code != 0 || !strings.Contains(errOut, "revoke") || statusOf(t).Connected {
		t.Errorf("%d %s", code, errOut)
	}
}

// 훅은 연결된 기기에서만, 마지막으로 받은 지 오래됐을 때만 받기를 띄운다. 거절된 기기는 세션 시작에서 알린다.
func TestHook_클라우드_받기를_뒤에서_띄운다(t *testing.T) {
	c := newCloud(t)
	home(t)
	seed(t)
	started := 0
	old := startBackground
	t.Cleanup(func() { startBackground = old })
	startBackground = func(args ...string) error {
		if args[0] == "cloud" {
			started++
		}
		return nil
	}
	hook := func() string {
		out, _, _ := run(t, `{"cwd":"/tmp","session_id":"s-1","hook_event_name":"UserPromptSubmit","prompt":"배포 해도 돼?"}`, "hook", "prompt")
		return out
	}
	if hook(); started != 0 {
		t.Fatal("연결하지 않았는데 받기를 띄운다")
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	if hook(); started != 0 {
		t.Error("방금 받았는데 또 받는다")
	}
	state := filepath.Join(string(cloudDir()), "state.json")
	if err := os.WriteFile(state, []byte(`{"at":1,"ok":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if hook(); started != 1 {
		t.Errorf("받기를 %d번 띄웠다", started)
	}
	if err := os.WriteFile(state, []byte(`{"at":1,"ok":1,"error":"`+cloud.ProblemUnauthorized+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, _ := run(t, `{"cwd":"/tmp","session_id":"s-2","hook_event_name":"SessionStart","source":"startup"}`, "hook", "session-start")
	if !strings.Contains(out, "orbit-mem disconnect") {
		t.Errorf("거절된 것을 알리지 않는다: %s", out)
	}
}
