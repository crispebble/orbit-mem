package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// running is a server this test process runs as cmdServe does.
type running struct {
	t        *testing.T
	out, err syncBuffer
	addr     string // 듣는 곳
	client   *http.Client
	scheme   string
	stop     func() error
}

func noIP() (netip.Addr, bool) { return netip.Addr{}, false }

func ip(text string) func() (netip.Addr, bool) {
	return func() (netip.Addr, bool) { return netip.MustParseAddr(text), true }
}

// start runs the server and returns once it listens. What it says is in Korean.
func start(t *testing.T, find func() (netip.Addr, bool), o options) *running {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버")
	r := &running{t: t, scheme: "http", client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if o.cert != "" {
		// 시험이 만든 인증서다. 연결을 남기면 쓰지 않은 것이 생겨 서버가 끝날 때 5초를 기다린다
		r.scheme, r.client.Transport = "https", &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}
	}
	i18n.Set(i18n.KO)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- listenAndServe(ctx, &app{stdout: &r.out, stderr: &r.err, findIP: find}, o) }()
	stopped := false
	r.stop = func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		return <-ended
	}
	t.Cleanup(func() { r.stop() })
	listening := regexp.MustCompile(`(?m)^(\S+)에서 듣습니다$`)
	for deadline := time.Now().Add(10 * time.Second); r.addr == ""; time.Sleep(2 * time.Millisecond) {
		if m := listening.FindStringSubmatch(r.err.String()); m != nil {
			r.addr = m[1]
		}
		select {
		case err := <-ended:
			stopped = true
			t.Fatalf("켜지지 않았다: %v\n%s", err, r.err.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("듣지 않는다: %s", r.err.String())
		}
	}
	r.state() // 답하면 Open을 지났다: 링크가 이미 나왔다
	return r
}

// get asks the server at its listening address with the Host of the address people open.
func (r *running) get(host, path string) (int, string) {
	r.t.Helper()
	req, err := http.NewRequest("GET", r.scheme+"://"+r.addr+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Host = host
	res, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

func (r *running) state() string {
	r.t.Helper()
	var out struct{ State string }
	if st, body := r.get("localhost", "/healthz"); st != 200 || json.Unmarshal([]byte(body), &out) != nil {
		r.t.Errorf("healthz %d %s", st, body)
	}
	return out.State
}

// link is the only link of a first setup the server showed.
func (r *running) link() string {
	r.t.Helper()
	m := regexp.MustCompile(`(?m)^  (http\S+/setup\?code=\S+)$`).FindAllStringSubmatch(r.out.String(), -1)
	if len(m) != 1 {
		r.t.Fatalf("링크 %d개: %q", len(m), r.out.String())
	}
	return m[0][1]
}

func settings(t *testing.T, dir string) server.Settings {
	t.Helper()
	s, err := opened(t, dir).Settings()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServe_빈_폴더로_켜면_나온_링크로_관리자를_만들고_다시_켜면_첫_설정이_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := filepath.Join(t.TempDir(), "data")
	r := start(t, ip("127.0.0.1"), options{data: dir, listen: "127.0.0.1:0", keep: server.BackupKeep})
	link := r.link()
	_, port, err := net.SplitHostPort(r.addr)
	if err != nil {
		t.Fatal(err)
	}
	address := "http://localhost:" + port
	if !strings.HasPrefix(link, address+"/setup?code=") || !strings.Contains(r.out.String(), "5분 안에 이 링크를 열어 관리자 계정을 만드세요.") || r.state() != "setup" {
		t.Errorf("%s %s", r.state(), r.out.String())
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar}
	code := strings.TrimPrefix(link, address+"/setup?code=")
	res, err := browser.PostForm(address+"/setup", url.Values{"code": {code}, "user": {"하영"}, "password": {"여덟글자입니다."}, "confirm": {"여덟글자입니다."}, "signup": {"closed"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Request.URL.Path != "/connections" || !strings.Contains(string(b), "orbit-mem login "+address) || r.state() != "open" {
		t.Errorf("%d %s\n%s", res.StatusCode, res.Request.URL, b)
	}
	if err := r.stop(); err != nil {
		t.Error(err)
	}
	if strings.Contains(r.err.String(), code) || strings.Contains(r.err.String(), strings.ReplaceAll(code, "-", "")) || strings.Count(r.out.String(), code) != 1 {
		t.Errorf("코드가 링크 줄 밖에 있다:\n%s", r.err.String())
	}
	if s := settings(t, dir); s.Address != address || s.AddressFrom != server.FromFound {
		t.Errorf("%+v", s)
	}
	if r := runner(t, map[string]string{dataEnv: dir})("user", "password", "하영"); !strings.Contains(r.out, address+"/password?code=") {
		t.Errorf("비밀번호 링크: %+v", r)
	}
	again := start(t, ip("127.0.0.1"), options{data: dir, listen: "127.0.0.1:0"})
	if again.out.String() != "" || again.state() != "open" {
		t.Errorf("다시 켠 뒤: %s %q", again.state(), again.out.String())
	}
}

func TestServe_앞서_켠_때의_코드로는_만들_수_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	first := start(t, ip("192.168.0.10"), options{data: dir, listen: "127.0.0.1:0", keep: server.BackupKeep})
	old := first.link()
	if err := first.stop(); err != nil {
		t.Fatal(err)
	}
	r := start(t, ip("192.168.0.10"), options{data: dir, listen: "127.0.0.1:0", keep: server.BackupKeep})
	at, err := url.Parse(r.link())
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := r.get(at.Host, at.RequestURI()); st != 200 || r.state() != "setup" {
		t.Errorf("새 링크 %d %s", st, r.state())
	}
	_, query, _ := strings.Cut(old, "?")
	if st, _ := r.get(at.Host, "/setup?"+query); st != 403 {
		t.Errorf("앞의 링크 %d", st)
	}
	if there(filepath.Join(dir, "backups")) {
		t.Error("첫 설정을 기다리는 서버가 사본을 만들었다")
	}
}

// 0.28.0을 옵션 없이 돌리던 서버: 화면이 없고, 자기 컴퓨터에서만 듣고, Host도 손님의 주소도 전처럼 다룬다.
func TestServe_옵션_없이_돌던_쓰던_서버는_전과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := oldData(t)
	for i := range 2 { // 올리는 때와 그 다음
		var bound server.Decision
		was, err := server.Look(dir)
		if err != nil {
			t.Fatal(err)
		}
		if bound, err = decide(t.Context(), &app{findIP: ip("192.168.0.10")}, server.AddressOptions{}, was); err != nil || bound.Listen != "127.0.0.1:8377" || bound.Public != nil {
			t.Errorf("%d번째: %+v %v", i+1, bound, err)
		}
		r := start(t, ip("192.168.0.10"), options{data: dir, listen: "127.0.0.1:0"})
		if r.out.String() != "" || r.state() != "open" || strings.Contains(r.err.String(), "주소가 바뀌") || strings.Contains(r.err.String(), "꼴이 바뀌") {
			t.Errorf("%d번째: %s\n%s", i+1, r.out.String(), r.err.String())
		}
		for path, want := range map[string]int{"/login": 404, "/setup": 404, "/connections": 404, "/mcp": 404, "/v1/changes": 401} {
			if st, _ := r.get("mem.example.com", path); st != want {
				t.Errorf("%d번째 %s: %d, 바라는 것 %d", i+1, path, st, want)
			}
		}
		if err := r.stop(); err != nil {
			t.Error(err)
		}
		if s := settings(t, dir); s.Address != "" || s.AddressFrom != server.FromNone {
			t.Errorf("%+v", s)
		}
	}
}

func TestServe_none이면_계정이_없어도_첫_설정도_닫힘도_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	r := start(t, ip("192.168.0.10"), options{data: t.TempDir(), listen: "127.0.0.1:0", publicURL: "none"})
	if r.out.String() != "" || r.state() != "open" {
		t.Errorf("%s %q", r.state(), r.out.String())
	}
	if st, _ := r.get("x", "/v1/changes"); st != 401 {
		t.Errorf("v1 %d", st)
	}
	if st, _ := r.get("x", "/setup"); st != 404 {
		t.Errorf("/setup %d", st)
	}
}

func TestServe_계정은_없는데_기억이_있으면_링크_없이_까닭을_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "spaces", "s-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spaces", "s-1", "memory.db"), []byte("기억"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := start(t, ip("192.168.0.10"), options{data: dir, listen: "127.0.0.1:0"})
	if r.out.String() != "" || r.state() != "halted" || !strings.Contains(r.err.String(), "첫 설정을 열지 않았습니다: "+dir) {
		t.Errorf("%s %q\n%s", r.state(), r.out.String(), r.err.String())
	}
}

func TestServe_읽지_못하는_계정_DB면_켜지_않고_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	file := filepath.Join(dir, "server.db")
	if err := os.WriteFile(file, []byte("SQLite가 아닌 글"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	if err := listenAndServe(t.Context(), &app{stdout: &out, stderr: &out}, options{data: dir, listen: "127.0.0.1:0"}); err == nil {
		t.Error("켜졌다")
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "SQLite가 아닌 글" || out.String() != "" {
		t.Errorf("%q %v %s", b, err, out.String())
	}
}

func TestServe_찾은_주소나_주소의_꼴이_바뀌면_알리고_새_주소를_적는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	s := opened(t, dir)
	if _, err := s.AddUser("하영"); err != nil {
		t.Fatal(err)
	}
	var port string
	// 모든 주소에서 듣지 않으려고 listen 대신 앞의 주소를 고쳐 가며 본다
	for _, c := range []struct {
		name, before, from string
		o                  options
		says, not          []string
	}{
		{"처음 켠다", "", "", options{}, nil, []string{"바뀌었습니다"}},
		{"같다", "same", server.FromFound, options{}, nil, []string{"바뀌었습니다"}},
		{"찾은 주소가 바뀌었다", "http://192.168.0.9:8377", server.FromFound, options{}, []string{"서버가 찾은 주소가 바뀌었습니다: http://192.168.0.9:8377 → ", "orbit-mem login http://localhost:"}, []string{"꼴이 바뀌"}},
		{"http에서 https로", "http://192.168.0.9:8377", server.FromFound, options{publicURL: "https://mem.example.com"}, []string{"꼴이 바뀌었습니다: http → https"}, []string{"찾은 주소가"}},
		{"https에서 없음으로", "https://mem.example.com", server.FromGiven, options{publicURL: "none"}, []string{"꼴이 바뀌었습니다: https → 없음"}, nil},
		{"없음에서 http로", "", server.FromNone, options{publicURL: "http://192.168.0.10:8377"}, []string{"꼴이 바뀌었습니다: 없음 → http"}, nil},
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ = net.SplitHostPort(l.Addr().String())
		l.Close()
		if c.before == "same" {
			c.before = "http://localhost:" + port
		}
		if err := s.SaveSettings(func(set *server.Settings) { set.Address, set.AddressFrom = c.before, c.from }); err != nil {
			t.Fatal(err)
		}
		c.o.data, c.o.listen = dir, "127.0.0.1:"+port
		r := start(t, ip("192.168.0.10"), c.o)
		if err := r.stop(); err != nil {
			t.Error(err)
		}
		for _, text := range c.says {
			if strings.Count(r.err.String(), text) != 1 {
				t.Errorf("%s: %q가 없다\n%s", c.name, text, r.err.String())
			}
		}
		for _, text := range c.not {
			if strings.Contains(r.err.String(), text) {
				t.Errorf("%s: %q가 있다\n%s", c.name, text, r.err.String())
			}
		}
		want := map[string]string{"": "http://localhost:" + port, "none": ""}
		w, ok := want[c.o.publicURL]
		if !ok {
			w = c.o.publicURL
		}
		if got := settings(t, dir); got.Address != w {
			t.Errorf("%s: 적은 주소 %q, 바라는 것 %q", c.name, got.Address, w)
		}
	}
}

func TestDecide_망을_기다리고_끝내_없으면_까닭과_함께_끝낸다(t *testing.T) {
	old := findWait
	findWait = 200 * time.Millisecond
	t.Cleanup(func() { findWait = old })
	was := server.Standing{Version: 3, Accounts: 1, Address: "http://192.168.0.10:8377", From: server.FromFound}
	for _, lang := range i18n.Langs {
		i18n.Set(lang)
		if d, err := decide(t.Context(), &app{findIP: noIP}, server.AddressOptions{}, was); err == nil || !strings.Contains(err.Error(), "http://192.168.0.10:8377") || !strings.Contains(err.Error(), "--public-url") || d.Public != nil {
			t.Errorf("%s: %+v %v", lang, d, err)
		}
	}
	asked := 0
	late := func() (netip.Addr, bool) {
		if asked++; asked < 4 {
			return noIP()
		}
		return ip("192.168.0.10")()
	}
	if d, err := decide(t.Context(), &app{findIP: late}, server.AddressOptions{}, was); err != nil || d.Listen != "192.168.0.10:8377" {
		t.Errorf("늦게 온 망: %+v %v", d, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := decide(ctx, &app{findIP: noIP}, server.AddressOptions{}, was); err != context.Canceled {
		t.Errorf("기다리다 받은 신호: %v", err)
	}
}

func TestServerCLI_틀린_프록시로는_켜지_않는다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	if r := do("serve", "--listen", "127.0.0.1:0", "--trusted-proxy", "172.18.0.2", "--trusted-proxy", "caddy"); r.code != 1 || !strings.Contains(r.err, "--trusted-proxy caddy") {
		t.Errorf("%+v", r)
	}
	if there(filepath.Join(dir, "server.db")) {
		t.Error("시작하지 않았는데 계정 DB를 만들었다")
	}
}

// 주지 않은 --listen에 기본값이 있으면 새 서버가 IP를 찾지 않는다.
func TestRun_serve의_listen은_주지_않으면_비어_있고_프록시는_여러_번_준다(t *testing.T) {
	var got options
	c := command{name: "serve", usage: "usage.server.serve", run: func(_ *app, o options, _ []string) error { got = o; return nil }}
	if err := (&app{stderr: io.Discard, getenv: func(string) string { return "" }}).run(c, []string{"--trusted-proxy", "172.18.0.2", "--trusted-proxy", "10.0.0.0/8"}); err != nil || got.listen != "" || len(got.proxies) != 2 {
		t.Errorf("%+v %v", got, err)
	}
}

// certified writes a certificate for localhost and its key.
func certified(t *testing.T) (cert, key string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	about := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, about, about, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, key = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := errors.Join(os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600),
		os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), 0o600)); err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// 공개 주소를 주지 않고 인증서만 준 서버에는 손님이 바로 온다. 같은 망의 손님이 주소를 지어내 시도를 늘리면 안 된다.
func TestServe_인증서만_준_서버는_지어낸_손님_주소를_믿지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	cert, key := certified(t)
	for name, x := range map[string]struct {
		publicURL string
		proxies   []string
		want      int // 열한 번째 시도의 답
	}{
		"공개 주소가 없다":     {"", nil, 429},
		"공개 주소를 줬다":     {"https://mem.example.com", nil, 403},
		"공개 주소 없이 프록시만": {"", []string{"127.0.0.1"}, 403},
	} {
		dir := t.TempDir()
		if _, err := opened(t, dir).AddUser("하영"); err != nil {
			t.Fatal(err)
		}
		r := start(t, ip("192.168.0.10"), options{data: dir, listen: "127.0.0.1:0", cert: cert, key: key, publicURL: x.publicURL, proxies: x.proxies})
		host := "mem.example.com"
		if x.publicURL == "" {
			host = strings.Replace(r.addr, "127.0.0.1", "localhost", 1)
		}
		last := 0
		for i := range 11 {
			req, err := http.NewRequest("POST", "https://"+r.addr+"/login", strings.NewReader(url.Values{"user": {fmt.Sprint("없는 사람 ", i)}, "password": {"틀린 비밀번호"}}.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = host
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
			res, err := r.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if last = res.StatusCode; i < 10 && last != 403 {
				t.Fatalf("%s: %d번째 %d", name, i+1, last)
			}
		}
		if last != x.want {
			t.Errorf("%s: 열한 번째 %d, 바라는 것 %d", name, last, x.want)
		}
		if err := r.stop(); err != nil {
			t.Error(err)
		}
	}
}
