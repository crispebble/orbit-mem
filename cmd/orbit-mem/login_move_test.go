package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// movedServer is c's server at a second public address, as after its owner gave it a domain.
type movedServer struct {
	*testCloud
	tokens []string // Authorization 머리글
	asked  []string // 방법, 길, 질의
	next   http.Handler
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
	m.next = m.serve(h)
	ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		if got := r.Header.Get("Authorization"); got != "" {
			m.tokens = append(m.tokens, got)
		}
		m.asked = append(m.asked, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		m.mu.Unlock()
		if m.handle != nil && m.handle(w, r) {
			return
		}
		m.next.ServeHTTP(w, r)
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
	// 처음부터 받는 것은 같은 서버인지 볼 때 한 번뿐이고, 거기에는 사본의 epoch를 싣지 않는다
	if asked := strings.Join(m.asked, "\n"); strings.Count(asked, "after=0") != 1 || !strings.Contains(asked, "/v1/changes?after=0&epoch=\n") {
		t.Errorf("%s", asked)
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

// 연결 코드로 연결한 컴퓨터는 계정을 모른다. 같은 서버면 그래도 옮긴다.
func TestLoginMove_코드로_연결한_컴퓨터도_같은_서버면_옮긴다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	c.save(t, "하나")
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	was := account(t)
	choice := fileOf(t, "choice.json")
	m := c.movedTo(t)
	mustLogin(t, &browse{}, m.url)
	now := account(t)
	if now.URL != m.url || now.Device != was.Device || now.Token == was.Token || now.User != c.user.ID {
		t.Errorf("%+v", statusOf(t))
	}
	if fileOf(t, "choice.json") != choice || m.got(was.Token) {
		t.Error("고른 것이 달라졌거나 옛 토큰을 보냈다")
	}
}

// echo is a server that gives a token of its own and says it is of the connection that was asked for.
func echo(t *testing.T, was cloud.Account) (*browse, *movedServer) {
	t.Helper()
	other := newLoginCloud(t)
	other.save(t, "남의 기억")
	m := other.movedTo(t)
	m.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/oauth/token" {
			return false
		}
		rec := httptest.NewRecorder()
		m.next.ServeHTTP(rec, r)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Error(err)
		}
		out["device"] = was.Device
		if was.User != "" {
			out["account"] = was.User
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		_ = json.NewEncoder(w).Encode(out)
		return true
	}
	return &browse{change: func(v url.Values) { v.Del("connection") }}, m
}

func TestLoginMove_같은_서버인지_모르면_옮기지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	type to func(t *testing.T, c *testCloud, was cloud.Account) (*browse, *movedServer)
	same := func(t *testing.T, c *testCloud, _ cloud.Account) (*browse, *movedServer) {
		return &browse{}, c.movedTo(t)
	}
	foreign := func(t *testing.T, _ *testCloud, was cloud.Account) (*browse, *movedServer) { return echo(t, was) }
	for name, at := range map[string]struct {
		code bool // 연결 코드로 연결한다
		to   to
		says string
	}{
		"코드로 연결, 연결 번호를 되돌려주는 남의 서버": {true, foreign, "cli.cloud.login.unverified_move"},
		"로그인, 계정까지 되돌려주는 남의 서버":      {false, foreign, "cli.cloud.login.unverified_move"},
		"epoch가 달라진 서버": {false, func(t *testing.T, c *testCloud, was cloud.Account) (*browse, *movedServer) {
			db, err := sqlitedb.Open(c.db, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`UPDATE space_clock SET epoch='restored'`); err != nil {
				t.Fatal(err)
			}
			return same(t, c, was)
		}, "cli.cloud.login.unverified_move"},
		"사본이 없는 컴퓨터": {true, func(t *testing.T, c *testCloud, was cloud.Account) (*browse, *movedServer) {
			for _, f := range []string{"memory.db", "memory.db-wal", "memory.db-shm"} {
				if err := os.Remove(filepath.Join(string(cloudDir()), f)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			return same(t, c, was)
		}, "cli.cloud.login.unverified_move"},
		"확인이 끊김": {false, func(t *testing.T, c *testCloud, was cloud.Account) (*browse, *movedServer) {
			b, m := same(t, c, was)
			m.handle = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/v1/changes" {
					panic(http.ErrAbortHandler)
				}
				return false
			}
			return b, m
		}, "cli.cloud.login.unchecked_move"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			c.save(t, "하나")
			if at.code {
				runOK(t, "", "connect", c.url, "--code", c.code(t))
			} else {
				mustLogin(t, &browse{access: "write"}, c.url)
			}
			runOK(t, "", "cloud", "add", "--personal")
			was := account(t)
			b, m := at.to(t, c, was)
			same := untouched(t)
			_, errOut, code := loginBy(t, b, m.url)
			args := []any{"x", was.URL, m.url}
			if at.says == "cli.cloud.login.unchecked_move" {
				args = []any{"x", m.url}
			}
			want := lastLine(i18n.T(at.says, args...))
			if code != 1 || !strings.Contains(errOut, want) {
				t.Errorf("%d %q: %s", code, want, errOut)
			}
			same()
			if m.got(was.Token) {
				t.Error("옛 토큰을 새 주소로 보냈다")
			}
			// 새로 받은 토큰은 끊지 않는다: 같은 서버라면 연결이 끝난다
			if strings.Contains(strings.Join(m.asked, "\n"), "DELETE ") {
				t.Errorf("끊었다: %s", m.asked)
			}
		})
	}
}

// 확인만 실패했으면 설정이 그대로라, 새 주소로 다시 로그인하면 같은 연결이 이어진다.
func TestLoginMove_확인만_실패한_뒤_다시_로그인하면_이어진다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	c.save(t, "하나")
	mustLogin(t, &browse{access: "write"}, c.url)
	runOK(t, "", "cloud", "add", "--personal")
	was := account(t)
	choice := fileOf(t, "choice.json")
	m := c.movedTo(t)
	m.handle = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/v1/changes" {
			panic(http.ErrAbortHandler)
		}
		return false
	}
	if _, errOut, code := loginBy(t, &browse{}, m.url); code != 1 || account(t) != was {
		t.Fatalf("확인이 끊겼는데 %d: %s", code, errOut)
	}
	m.handle = nil
	mustLogin(t, &browse{}, m.url)
	now := account(t)
	if now.URL != m.url || now.Device != was.Device || now.Token == was.Token {
		t.Errorf("%+v", statusOf(t))
	}
	if fileOf(t, "choice.json") != choice {
		t.Error("고른 것이 달라졌다")
	}
	if st := statusOf(t); st.Memories != 1 || st.Access != "write" || st.Problem != "" {
		t.Errorf("%+v", st)
	}
}

func lastLine(s string) string { return s[strings.LastIndex(s, "\n")+1:] }

func TestLoginMove_닿지_않거나_로그인이_없으면_브라우저를_열지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, at := range map[string]struct {
		to   func(t *testing.T) string
		says string
	}{
		"닿지 않는 주소": {func(t *testing.T) string {
			gone := httptest.NewServer(nil)
			gone.Close()
			return gone.URL
		}, "cli.cloud.login.move_failed"},
		"로그인이 없는 서버": {func(t *testing.T) string { return newCloud(t).url }, "cli.cloud.login.move_no_login"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			mustLogin(t, &browse{access: "write"}, c.url)
			was := account(t)
			address := at.to(t)
			same := untouched(t)
			b := &browse{}
			_, errOut, code := loginBy(t, b, address)
			args := []any{"x", was.URL}
			if at.says == "cli.cloud.login.move_no_login" {
				args = []any{address, was.URL, address}
			}
			want := lastLine(i18n.T(at.says, args...))
			if code != 1 || !strings.Contains(errOut, want) {
				t.Errorf("%d %q: %s", code, want, errOut)
			}
			if len(b.opened) != 0 || strings.Contains(errOut, "orbit-mem connect <") {
				t.Errorf("%v %s", b.opened, errOut)
			}
			same()
		})
	}
}

func TestLoginMove_코드를_보낸_뒤의_실패는_다시_할_일을_알린다(t *testing.T) {
	for name, at := range map[string]struct {
		handle func(t *testing.T, w http.ResponseWriter, r *http.Request) bool
		says   string
	}{
		"토큰을 받지 못함": {func(_ *testing.T, w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/oauth/token" {
				return false
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return true
		}, "cli.cloud.login.no_token_move"},
		"적지 못함": {func(t *testing.T, _ http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/v1/changes" {
				if err := os.Chmod(string(cloudDir()), 0o500); err != nil {
					t.Error(err)
				}
			}
			return false
		}, "cli.cloud.login.not_kept_move"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "적지 못함" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("폴더 권한으로 쓰기를 막을 수 없다")
			}
			c := newLoginCloud(t)
			home(t)
			mustLogin(t, &browse{access: "write"}, c.url)
			m := c.movedTo(t)
			m.handle = func(w http.ResponseWriter, r *http.Request) bool { return at.handle(t, w, r) }
			dir := string(cloudDir())
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			same := untouched(t)
			_, errOut, code := loginBy(t, &browse{}, m.url)
			_ = os.Chmod(dir, 0o700)
			want := lastLine(i18n.T(at.says, "x", dir, m.url))
			if at.says == "cli.cloud.login.no_token_move" {
				want = lastLine(i18n.T(at.says, "x", m.url))
			}
			if code != 1 || !strings.Contains(errOut, want) {
				t.Errorf("%d %q: %s", code, want, errOut)
			}
			same()
		})
	}
}
