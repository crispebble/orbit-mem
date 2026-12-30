package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// movedServer is c's server at a second public address, as after its owner gave it a domain.
type movedServer struct {
	*testCloud
	tokens []string // Authorization 머리글
	handle func(w http.ResponseWriter, r *http.Request) bool
}

func (c *testCloud) movedTo(t *testing.T) *movedServer {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir, _, _ := strings.Cut(c.db, "/spaces/")
	ts := httptest.NewUnstartedServer(nil)
	public, err := server.ParsePublicURL("http://" + ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(dir, c.accounts, nil, server.WithPublicURL(public))
	m := &movedServer{testCloud: &testCloud{accounts: c.accounts, user: c.user, db: c.db, http: ts}}
	served := m.serve(h)
	ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		if got := r.Header.Get("Authorization"); got != "" {
			m.tokens = append(m.tokens, got)
		}
		m.mu.Unlock()
		if m.handle != nil && m.handle(w, r) {
			return
		}
		served.ServeHTTP(w, r)
	})
	ts.Start()
	m.url = ts.URL
	t.Cleanup(func() { ts.Close(); h.Wait() })
	return m
}

func (m *movedServer) got(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Contains(strings.Join(append(m.tokens, m.sent...), "\n"), token)
}

// AC-18
func TestLoginMove_새_주소의_같은_서버면_주소와_토큰만_바뀐다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	c.save(t, "하나")
	mustLogin(t, &browse{access: "write"}, c.url, "--name", "노트북")
	runOK(t, "", "cloud", "add", "--personal")
	was := account(t)
	choice := fileOf(t, "choice.json")
	c.save(t, "둘")
	m := c.movedTo(t)
	out := mustLogin(t, &browse{}, m.url)
	now := account(t)
	want := was
	want.URL, want.Token, want.User = m.url, now.Token, c.user.ID
	if now != want || now.Token == was.Token {
		t.Errorf("%+v", statusOf(t))
	}
	if m.got(was.Token) {
		t.Error("옛 토큰을 새 주소로 보냈다")
	}
	if fileOf(t, "choice.json") != choice {
		t.Error("고른 것이 달라졌다")
	}
	if !strings.Contains(out, i18n.T("cli.cloud.login.moved", was.URL, m.url)) {
		t.Errorf("%s", out)
	}
	if st := statusOf(t); st.Memories != 2 || st.Access != "write" || st.Problem != "" {
		t.Errorf("%+v", st)
	}
	// 사본은 처음부터 다시 받지 않는다
	if sent := strings.Join(m.sent, "\n"); strings.Contains(sent, "after=0") {
		t.Errorf("사본을 비웠다: %s", sent)
	}
	tl, local := ai(t)
	mustSave(t, tl, fact("옮긴 뒤의 사실", "user"))
	if len(mustList(t, local)) != 0 || len(c.memories(t)) != 3 {
		t.Error("저장이 새 주소로 가지 않았다")
	}
}

func TestLoginMove_안_되면_아무것도_바뀌지_않는다(t *testing.T) {
	for name, at := range map[string]struct {
		to   func(t *testing.T, c *testCloud) (*browse, *movedServer)
		says func(address string) string
	}{
		"모르는 연결": {func(t *testing.T, c *testCloud) (*browse, *movedServer) {
			return &browse{}, newLoginCloud(t).movedTo(t)
		}, func(string) string { return i18n.T("cli.cloud.login.denied_move", "OLD") }},
		"다른 계정": {func(t *testing.T, c *testCloud) (*browse, *movedServer) {
			c.person(t, "다온")
			return &browse{user: "다온"}, c.movedTo(t)
		}, func(string) string { return i18n.T("cli.cloud.login.denied_move", "OLD") }},
		"다른 연결 번호": {func(t *testing.T, c *testCloud) (*browse, *movedServer) {
			return &browse{change: func(v url.Values) { v.Del("connection") }}, c.movedTo(t)
		}, func(string) string { return cloud.ErrOtherConnection.Error() }},
		"답을 잃음": {func(t *testing.T, c *testCloud) (*browse, *movedServer) {
			m := c.movedTo(t)
			m.handle = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/oauth/token" {
					return false
				}
				m.serve(http.NotFoundHandler()).ServeHTTP(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			}
			return &browse{}, m
		}, func(address string) string { return "orbit-mem login " + address }},
	} {
		t.Run(name, func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			c.save(t, "하나")
			mustLogin(t, &browse{access: "write"}, c.url)
			runOK(t, "", "cloud", "add", "--personal")
			was := account(t)
			b, m := at.to(t, c)
			same := untouched(t)
			_, errOut, code := loginBy(t, b, m.url)
			want := strings.ReplaceAll(at.says(m.url), "OLD", was.URL)
			if code != 1 || !strings.Contains(errOut, want) {
				t.Errorf("%d %q: %s", code, want, errOut)
			}
			same()
			if m.got(was.Token) {
				t.Error("옛 토큰을 새 주소로 보냈다")
			}
		})
	}
}

func fileOf(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(string(cloudDir()), name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
