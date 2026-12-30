package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// setupCode is the code in the link of a first setup.
func setupCode(t *testing.T, link string) string {
	t.Helper()
	m := regexp.MustCompile(`/setup\?code=([0-9A-Z]{5}-[0-9A-Z]{5})$`).FindStringSubmatch(link)
	if m == nil {
		t.Fatalf("링크 %q", link)
	}
	return m[1]
}

// newSetup is a new server at address, open for its first setup, and the code of its link.
func newSetup(t *testing.T, address string, opts ...Option) (*pages, string) {
	t.Helper()
	p := newPages(t, address, append([]Option{WithSetup()}, opts...)...)
	return p, p.open()
}

// open opens the server for its first setup.
func (p *pages) open() string {
	p.t.Helper()
	o, err := p.server.Open()
	if err != nil || o.Halted || !strings.HasPrefix(o.Link, p.server.public.String()+"/setup?") {
		p.t.Fatalf("%+v %v", o, err)
	}
	return setupCode(p.t, o.Link)
}

type healthOut struct {
	OK    bool   `json:"ok"`
	State string `json:"state"`
	Left  *int   `json:"left"`
}

func (p *pages) health() (h healthOut) {
	p.t.Helper()
	w := p.get(cloudapi.PathHealth, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil || w.Code != 200 || !h.OK || (h.Left != nil) != (h.State == "setup") {
		p.t.Errorf("healthz %d %s %v", w.Code, w.Body, err)
	}
	return h
}

// 상태마다 모든 길을 부른다. 막는 쪽이 기본이라 표에 없는 길과 새 길도 저절로 막힌다: 여기의 예외는 셋뿐이다.
func TestGate_사용_중이_아니면_어떤_길도_하던_일을_하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, x := range map[string]struct {
		into func(p *pages)
		text string // 화면의 글
	}{
		"setup":  {func(*pages) {}, "아직 설정하지 않은 서버입니다"},
		"closed": {func(p *pages) { p.clock.t = p.clock.t.Add(setupTime) }, "서버가 닫혔습니다"},
		"halted": {func(p *pages) {
			put(p.t, filepath.Join(p.server.spaces.dir, "spaces", "s-1", "memory.db"), "기억")
			if o, err := p.server.Open(); err != nil || !o.Halted || o.Link != "" {
				p.t.Fatalf("%+v %v", o, err)
			}
		}, "계정 정보가 없습니다"},
		"unknown": {func(p *pages) {
			if _, err := p.accounts.db.Exec(`ALTER TABLE users RENAME TO lost`); err != nil {
				p.t.Fatal(err)
			}
		}, "서버에서 문제가 생겼습니다"},
	} {
		t.Run(name, func(t *testing.T) {
			p, code := newSetup(t, publicURL)
			hashes := countHashes(p.accounts)
			x.into(p)
			before := p.rows()
			if h := p.health(); h.State != name {
				t.Errorf("healthz %+v", h)
			}
			if w := p.get("/style.css", nil); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
				t.Errorf("style.css %d", w.Code)
			}
			want := 503
			if name == "setup" {
				want = 200
			}
			if w := p.get("/setup", nil); w.Code != want {
				t.Errorf("/setup %d", w.Code)
			}
			routes := append(p.server.routes(), route{"GET /new", needUnset, nil}, route{"POST /v1/new", needUnset, nil}, route{"GET /mcp", needUnset, nil})
			n := 0
			for _, rt := range routes {
				method, at := pathOf(rt.pattern, "d-1")
				if rt.need == needAlways || rt.need == needAsset || rt.need == needSetup && (name == "setup" || method == "GET") {
					continue
				}
				n++
				a := ask{method: method, path: at, change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer omd_아무것") }}
				if method == "POST" {
					a.form = url.Values{"user": {"하영"}, "password": {goodPassword}, "confirm": {goodPassword}, "signup": {"open"}, "code": {code},
						"grant_type": {"refresh_token"}, "refresh_token": {"omr_아무것"}, "client_id": {testApp}, "token": {"omr_아무것"}}
				}
				w := p.do(a)
				if w.Code != 503 || len(w.Result().Cookies()) != 0 {
					t.Errorf("%s: %d", rt.pattern, w.Code)
				}
				switch rt.need {
				case needPublic, needRead, needWrite, needSelf, needApp:
					var e cloudapi.Error
					if json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Code != cloudapi.CodeNotReady || e.Message == "" {
						t.Errorf("%s: %s", rt.pattern, w.Body)
					}
				case needOAuth:
					if !strings.Contains(w.Body.String(), `"error":"temporarily_unavailable"`) {
						t.Errorf("%s: %s", rt.pattern, w.Body)
					}
				default:
					wantPage(t, w, 503, x.text)
				}
			}
			if n < 27 {
				t.Errorf("확인한 길이 %d개뿐이다", n)
			}
			sameRows(t, name, before, p.rows())
			if hashes.Load() != 0 {
				t.Errorf("비밀번호를 %d번 쟀다", hashes.Load())
			}
		})
	}
}

func TestGate_사용_중인_서버와_첫_설정을_켜지_않은_서버는_모든_길이_열려_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	with, without := newPages(t, publicURL, WithSetup()), newPages(t, publicURL)
	addUser(t, with.accounts, "하영")
	if o, err := with.server.Open(); err != nil || o != (Opening{}) {
		t.Errorf("%+v %v", o, err)
	}
	if o, err := without.server.Open(); err != nil || o != (Opening{}) {
		t.Errorf("%+v %v", o, err)
	}
	for name, p := range map[string]*pages{"계정이 있다": with, "켜지 않았다": without} {
		if h := p.health(); h.State != "open" {
			t.Errorf("%s: %+v", name, h)
		}
		for _, rt := range p.server.routes() {
			method, at := pathOf(rt.pattern, "d-1")
			if w := p.do(ask{method: method, path: at}); w.Code == 503 {
				t.Errorf("%s: %s %d", name, rt.pattern, w.Code)
			}
		}
	}
}

func TestGate_열지_않은_서버와_공개_주소가_없는_서버에는_첫_설정이_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p := newPages(t, publicURL, WithSetup())
	if h := p.health(); h.State != "closed" {
		t.Errorf("Open 전: %+v", h)
	}
	if w := p.post("/setup", nil, url.Values{"code": {""}, "user": {"하영"}, "password": {goodPassword}, "confirm": {goodPassword}, "signup": {"open"}}); w.Code != 503 {
		t.Errorf("빈 코드 %d", w.Code)
	}
	bare := newWeb(t, WithSetup())
	if o, err := bare.server.Open(); err != nil || o != (Opening{}) {
		t.Errorf("%+v %v", o, err)
	}
	if st, _ := bare.do("GET", "/setup", "", nil, nil); st != 404 {
		t.Errorf("화면 없는 서버의 /setup %d", st)
	}
	if st, _ := bare.do("GET", cloudapi.PathChanges, "", nil, nil); st != 401 {
		t.Errorf("화면 없는 서버의 v1 %d", st)
	}
}

func TestGate_상태를_읽지_못한_것은_상태를_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	rename := func(from, to string) {
		if _, err := p.accounts.db.Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("users", "lost")
	if h := p.health(); h.State != "unknown" {
		t.Errorf("%+v", h)
	}
	wantPage(t, p.post("/setup", nil, setupForm(code)), 503, "서버에서 문제가 생겼습니다")
	rename("lost", "users")
	if h := p.health(); h.State != "setup" {
		t.Errorf("다시 읽힌 뒤: %+v", h)
	}
	if w := p.post("/setup", nil, setupForm(code)); w.Code != 303 {
		t.Errorf("다시 읽힌 뒤의 설정 %d", w.Code)
	}
}

func TestGate_5분이_지나면_닫히고_다시_켜면_새_코드로_첫_설정이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p, code := newSetup(t, publicURL)
	begin := p.clock.t
	for _, c := range []struct {
		after time.Duration
		state string
		left  int
	}{{0, "setup", 300}, {time.Second / 2, "setup", 300}, {4*time.Minute + 59*time.Second, "setup", 1}, {5*time.Minute - 1, "setup", 1}, {5 * time.Minute, "closed", 0}, {time.Hour, "closed", 0}} {
		p.clock.t = begin.Add(c.after)
		h := p.health()
		if h.State != c.state || h.Left != nil && *h.Left != c.left {
			t.Errorf("%v: %+v", c.after, h)
		}
		p.server.upkeep(context.Background(), BackupKeep) // 하루 사본은 어느 상태에서도 생기지 않는다
	}
	wantPage(t, p.post("/setup", nil, setupForm(code)), 503, "서버가 닫혔습니다")
	if us, err := p.accounts.Users(); err != nil || len(us) != 0 {
		t.Errorf("%v %v", us, err)
	}
	if n := backup.Count(p.server.accountCopies(), backup.PrefixAccounts); n != 0 {
		t.Errorf("사본 %d", n)
	}
	// 계정 없이 돌던 0.28.0은 계정이 0개인 하루 사본을 남겼다
	if _, err := p.accounts.backup(p.server.accountCopies(), 0); err != nil {
		t.Fatal(err)
	}
	p.server = New(p.server.spaces.dir, p.accounts, nil, WithPublicURL(p.server.public), WithSetup())
	next := p.open()
	if next == code {
		t.Error("같은 코드가 다시 나왔다")
	}
	if h := p.health(); h.State != "setup" || *h.Left != 300 {
		t.Errorf("다시 켠 뒤: %+v", h)
	}
	if w := p.post("/setup", nil, setupForm(code)); w.Code != 403 {
		t.Errorf("앞의 코드 %d", w.Code)
	}
	if w := p.post("/setup", nil, setupForm(next)); w.Code != 303 {
		t.Errorf("새 코드 %d", w.Code)
	}
}

// 벽시계는 사람이나 시각 맞추기가 바꾼다. 5분은 단조 시계로 센다.
func TestGate_벽시계를_돌려도_5분은_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p := newPages(t, publicURL, WithSetup())
	begin := time.Now()
	p.clock.t = begin
	p.open()
	for _, c := range []struct {
		wall, passed time.Duration
		want         string
	}{{24 * time.Hour, time.Minute, "setup"}, {-24 * time.Hour, time.Minute, "setup"}, {-24 * time.Hour, 5 * time.Minute, "closed"}, {24 * time.Hour, 5*time.Minute - 1, "setup"}} {
		p.clock.t = wallMoved(t, begin.Add(c.passed), c.wall)
		if h := p.health(); h.State != c.want {
			t.Errorf("벽시계 %v, 지난 시간 %v: %+v", c.wall, c.passed, h)
		}
	}
}

// wallMoved is at as time.Now gives it after the wall clock was moved by d: the monotonic reading stays.
func wallMoved(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	moved := at
	// time.Time의 첫 낱말: 맨 위 비트가 단조 시각이 있다는 표시, 그 아래 33비트가 벽시계의 초다
	*(*uint64)(unsafe.Pointer(&moved)) += uint64(int64(d/time.Second)) << 30
	if moved.Sub(at) != 0 || moved.Round(0).Sub(at.Round(0)) != d {
		t.Fatalf("시계를 옮기지 못했다: %v → %v", at, moved)
	}
	return moved
}

// put makes a file with its folders.
func put(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOpen_계정은_없는데_자료가_있으면_첫_설정을_열지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	accountsCopy := func(accounts int) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			other, _, _ := newAccounts(t)
			for range accounts {
				addUser(t, other, "하영")
			}
			if _, err := other.backup(filepath.Join(dir, "backups"), 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	file := func(name string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) { put(t, filepath.Join(dir, name), "SQLite가 아닌 글") }
	}
	for name, x := range map[string]struct {
		have   func(t *testing.T, dir string)
		halted bool
	}{
		"아무것도 없다":      {func(*testing.T, string) {}, false},
		"spaces 안의 파일": {file("spaces/.DS_Store"), false},
		"파일과 섞인 기억": {func(t *testing.T, dir string) {
			file("spaces/.DS_Store")(t, dir)
			file("spaces/s-1/memory.db")(t, dir)
		}, true},
		"사본 폴더 자리의 파일": {func(t *testing.T, dir string) {
			file("backups")(t, dir)
			file("spaces/s-1/backups")(t, dir)
		}, false},
		"폴더를 가리키는 링크": {func(t *testing.T, dir string) {
			elsewhere := t.TempDir()
			file("memory.db")(t, elsewhere)
			if err := errors.Join(os.MkdirAll(filepath.Join(dir, "spaces"), 0o700), os.Symlink(elsewhere, filepath.Join(dir, "spaces", "s-1"))); err != nil {
				t.Fatal(err)
			}
		}, true},
		"끊긴 링크": {func(t *testing.T, dir string) {
			if err := errors.Join(os.MkdirAll(filepath.Join(dir, "spaces"), 0o700), os.Symlink(filepath.Join(dir, "없는 곳"), filepath.Join(dir, "spaces", "s-1"))); err != nil {
				t.Fatal(err)
			}
		}, false},
		"빈 폴더들": {func(t *testing.T, dir string) {
			if err := errors.Join(os.MkdirAll(filepath.Join(dir, "spaces", "s-1", "backups"), 0o700), os.MkdirAll(filepath.Join(dir, "backups"), 0o700)); err != nil {
				t.Fatal(err)
			}
		}, false},
		"계정이 0개인 사본":      {accountsCopy(0), false},
		"기억 DB":           {file("spaces/s-1/memory.db"), true},
		"지우다 만 기억 DB":     {file("spaces/.gone-s-1/memory.db"), true},
		"기억의 사본":          {file("spaces/s-1/backups/memory-20261230.sqlite.gz"), true},
		"계정이 있는 사본":       {accountsCopy(1), true},
		"열리지 않는 계정 사본":    {file("backups/server-20261230.sqlite"), true},
		"열리지 않는 올리기 전 사본": {file("backups/before-accounts-3-20261230-090000.sqlite"), true},
		"비어 있는 사본 파일":     {func(t *testing.T, dir string) { put(t, filepath.Join(dir, "backups/server-20261230.sqlite"), "") }, true},
	} {
		p := newPages(t, publicURL, WithSetup())
		x.have(t, p.server.spaces.dir)
		o, err := p.server.Open()
		if err != nil || o.Halted != x.halted || (o.Link == "") != x.halted {
			t.Errorf("%s: %+v %v", name, o, err)
		}
		if h := p.health(); (h.State == "halted") != x.halted {
			t.Errorf("%s: %+v", name, h)
		}
		addUser(t, p.accounts, "하영") // 자료가 있어도 계정이 있으면 쓰던 서버다
		if h := p.health(); h.State != "open" {
			t.Errorf("%s, 계정이 생긴 뒤: %+v", name, h)
		}
	}
}

func TestOpen_자료를_볼_수_없으면_켜지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p := newPages(t, publicURL, WithSetup())
	put(t, filepath.Join(p.server.spaces.dir, "spaces"), "폴더 자리의 파일")
	if o, err := p.server.Open(); err == nil || o != (Opening{}) {
		t.Errorf("%+v %v", o, err)
	}
	if h := p.health(); h.State != "closed" {
		t.Errorf("%+v", h)
	}
}

func TestGate_명령이_만든_계정은_다음_요청부터_듣는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, later := range map[string]time.Duration{"첫 설정 중": time.Minute, "닫힌 뒤": time.Hour} {
		p, code := newSetup(t, publicURL)
		p.clock.t = p.clock.t.Add(later)
		b, err := OpenAccounts(p.server.spaces.dir) // 다른 프로세스의 명령처럼 따로 연다
		if err != nil {
			t.Fatal(err)
		}
		u := addUser(t, b, "하영")
		b.Close()
		if h := p.health(); h.State != "open" || !u.Admin {
			t.Errorf("%s: %+v, 관리자 %v", name, h, u.Admin)
		}
		if w := p.post("/setup", nil, setupForm(code)); w.Code != 303 || w.Header().Get("Location") != "/login?notice=setup-done" {
			t.Errorf("%s: 뒤늦은 설정 %d %q", name, w.Code, w.Header().Get("Location"))
		}
		if us, err := p.accounts.Users(); err != nil || len(us) != 1 {
			t.Errorf("%s: %v %v", name, us, err)
		}
	}
}

// 사용 중인 서버는 요청마다 계정을 다시 세지 않는다.
func TestGate_한_번_열리면_다시_묻지_않는다(t *testing.T) {
	asked := 0
	g := &gate{now: time.Now, any: func() (bool, error) { asked++; return true, nil }}
	for range 3 {
		if st, err := g.state(); st != stateOpen || err != nil {
			t.Fatal(st, err)
		}
	}
	if asked != 1 {
		t.Errorf("%d번 물었다", asked)
	}
}

func TestHTTP_암호화되지_않는_주소의_서버는_모든_길이_Host를_본다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	const address = "http://192.168.0.10:8377"
	p := newPages(t, address)
	u, c := p.signedIn("하영")
	token, d := connect(t, p.accounts, u.ID, "노트북")
	routes := append(p.server.routes(), route{"GET /new", needUnset, nil}, route{"GET /v1/new", needUnset, nil}, route{"POST /style.css", needUnset, nil})
	before := p.rows()
	for _, host := range []string{"evil.example.com:8377", "192.168.0.10", "192.168.0.10:9000", "localhost:8377", ""} {
		for _, rt := range routes {
			method, at := pathOf(rt.pattern, d.ID)
			w := p.do(ask{method: method, path: at, cookie: c, change: func(r *http.Request) { r.Host = host; r.Header.Set("Authorization", "Bearer "+token) }})
			if w.Code != 421 {
				t.Errorf("%s Host %q: %d", rt.pattern, host, w.Code)
			}
		}
	}
	sameRows(t, "다른 Host", before, p.rows())
	for _, x := range []struct {
		from, host string
		want       int
	}{
		{"127.0.0.1:1", "127.0.0.1:8377", 200}, {"127.0.0.1:1", "localhost", 200}, {"[::1]:1", "[::1]:9000", 200}, {"[::ffff:127.0.0.1]:1", "127.0.0.1:8377", 200},
		{"127.0.0.1:1", "evil.example.com", 421}, {"192.168.0.20:1", "127.0.0.1:8377", 421}, {"192.168.0.20:1", "192.168.0.10:8377", 200},
	} {
		w := p.do(ask{method: "GET", path: cloudapi.PathHealth, change: func(r *http.Request) {
			r.RemoteAddr, r.Host = x.from, x.host
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
		}})
		if w.Code != x.want {
			t.Errorf("%s에서 Host %q: healthz %d, 바라는 것 %d", x.from, x.host, w.Code, x.want)
		}
	}
	if w := p.do(ask{method: "GET", path: cloudapi.PathChanges, change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }}); w.Code != 200 {
		t.Errorf("맞는 Host의 v1 %d", w.Code)
	}
}

func TestHTTP_자기_컴퓨터의_주소는_이름이_달라도_같고_v1의_Host는_보지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p := newPages(t, "http://localhost:8377")
	for host, want := range map[string]int{"localhost:8377": 200, "127.0.0.1:8377": 200, "[::1]:8377": 200, "localhost:9000": 421, "evil.example.com:8377": 421} {
		if w := p.do(ask{method: "GET", path: "/login", change: func(r *http.Request) { r.Host = host }}); w.Code != want {
			t.Errorf("Host %q: %d, 바라는 것 %d", host, w.Code, want)
		}
	}
	if w := p.do(ask{method: "GET", path: cloudapi.PathChanges, change: func(r *http.Request) { r.Host = "evil.example.com" }}); w.Code != 401 {
		t.Errorf("v1 %d", w.Code)
	}
	// 답이 공개 주소의 것이라, 다른 이름으로 물은 프로그램에는 주소가 다르다고 알린다
	for host, want := range map[string]int{"localhost:8377": 200, "127.0.0.1:8377": 421} {
		if w := p.do(ask{method: "GET", path: cloudapi.PathServerInfo, change: func(r *http.Request) { r.Host = host }}); w.Code != want {
			t.Errorf("로그인 정보 Host %q: %d, 바라는 것 %d", host, w.Code, want)
		}
	}
}

func TestRemoteAddr_암호화되지_않는_주소와_적은_프록시(t *testing.T) {
	proxies := func(texts ...string) Option {
		var from []netip.Prefix
		for _, text := range texts {
			p, err := ParseProxy(text)
			if err != nil {
				t.Fatal(err)
			}
			from = append(from, p)
		}
		return WithTrustedProxies(from...)
	}
	for name, c := range map[string]struct {
		address, from, want string
		opts                []Option
	}{
		"http는 옆의 프록시도 믿지 않는다":   {"http://192.168.0.10:8377", "192.168.0.1:1", "192.168.0.1", nil},
		"http의 자기 컴퓨터도 믿지 않는다":   {"http://192.168.0.10:8377", "127.0.0.1:1", "127.0.0.1", nil},
		"localhost 주소도 http다":    {"http://localhost:8377", "127.0.0.1:1", "127.0.0.1", nil},
		"https는 0.28.0과 같다":      {publicURL, "172.18.0.2:1", "198.51.100.1", nil},
		"손님이 바로 오는 https":        {"https://192.168.0.10:8377", "192.168.0.7:1", "192.168.0.7", []Option{WithoutProxy()}},
		"바로 와도 적은 프록시는 믿는다":      {"https://192.168.0.10:8377", "192.168.0.7:1", "198.51.100.1", []Option{WithoutProxy(), proxies("192.168.0.7")}},
		"적은 프록시는 믿는다":            {"http://192.168.0.10:8377", "192.168.0.2:1", "198.51.100.1", []Option{proxies("192.168.0.2")}},
		"대역으로 적은 프록시":            {"http://192.168.0.10:8377", "[::ffff:172.18.0.2]:1", "198.51.100.1", []Option{proxies("10.0.0.1", "172.18.0.0/16")}},
		"적으면 적지 않은 사설 주소는 못 믿는다": {publicURL, "172.18.0.3:1", "172.18.0.3", []Option{proxies("172.18.0.2")}},
	} {
		public, err := ParsePublicURL(c.address)
		if err != nil {
			t.Fatal(err)
		}
		s := &Server{public: public}
		for _, o := range c.opts {
			o(s)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.from
		r.Header.Set("X-Forwarded-For", "10.9.9.9, 198.51.100.1")
		if got := s.remoteAddr(r); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestParseProxy(t *testing.T) {
	for in, want := range map[string]string{"192.168.0.2": "192.168.0.2/32", "::1": "::1/128", "172.18.0.9/16": "172.18.0.0/16", "::ffff:10.0.0.1": "10.0.0.1/32"} {
		if got, err := ParseProxy(in); err != nil || got.String() != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "proxy.example.com", "192.168.0.2:80", "10.0.0.0/33", "fe80::1%en0", "::ffff:10.0.0.0/104"} {
		if got, err := ParseProxy(in); err == nil || !strings.Contains(err.Error(), "--trusted-proxy") {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
}

// X-Forwarded-For를 지어내도 한 주소의 시도로 센다.
func TestLogin_http에서_지어낸_주소로_시도를_늘리지_못한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	try := func(p *pages, i int) int {
		return p.do(ask{method: "POST", path: "/login", form: url.Values{"user": {"없는 이름"}, "password": {"틀린 비밀번호"}},
			change: func(r *http.Request) {
				r.RemoteAddr = "192.168.0.2:1"
				r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
			}}).Code
	}
	p := newPages(t, "http://192.168.0.10:8377")
	var got []int
	for i := range 11 {
		got = append(got, try(p, i))
	}
	if want := slices.Concat(slices.Repeat([]int{403}, 10), []int{429}); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	proxy, err := ParseProxy("192.168.0.2")
	if err != nil {
		t.Fatal(err)
	}
	p = newPages(t, "http://192.168.0.10:8377", WithTrustedProxies(proxy))
	for i := range 11 {
		if st := try(p, i); st != 403 {
			t.Errorf("프록시 뒤의 %d번째 손님: %d", i+1, st)
		}
	}
}
