package cloud

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

type cloudServer struct {
	t        *testing.T
	accounts *server.Accounts
	user     server.User
	dir      string
	http     *httptest.Server
}

func newServer(t *testing.T) *cloudServer {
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
	ts := httptest.NewServer(h)
	t.Cleanup(func() { ts.Close(); h.Wait(); a.Close() })
	return &cloudServer{t, a, u, dir, ts}
}

// device connects a new device and gives its cloud folder.
func (s *cloudServer) device(name string) Dir {
	s.t.Helper()
	code, _, err := s.accounts.NewCode(s.user.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	out, err := Client{URL: s.http.URL}.Connect(context.Background(), code, name, "")
	if err != nil {
		s.t.Fatal(err)
	}
	d := In(s.t.TempDir())
	if err := d.Connect(Account{URL: s.http.URL, Token: out.Token, Device: out.Device, Name: name}); err != nil {
		s.t.Fatal(err)
	}
	return d
}

// save puts a memory straight into the account's space.
func (s *cloudServer) save(title string) memory.Memory {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, err := memory.Open(s.dir + "/spaces/" + s.user.Space + "/memory.db")
	if err != nil {
		s.t.Fatal(err)
	}
	defer st.Close()
	m, err := st.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: title, Topic: title, Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
	if err != nil {
		s.t.Fatal(err)
	}
	return m
}

func has(t *testing.T, d Dir, id string) bool {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	st, _, err := memory.OpenRead(d.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, err = st.Get(id)
	return err == nil
}

func TestSync_두_기기가_같은_기억을_받고_서버가_꺼져도_남는다(t *testing.T) {
	s := newServer(t)
	a, b := s.device("노트북"), s.device("데스크톱")
	first := s.save("배포는 금요일에 하지 않는다")
	for _, d := range []Dir{a, b} {
		if did, err := d.Sync(t.Context(), 0); err != nil || did.Changes == 0 || !has(t, d, first.ID) {
			t.Fatalf("%+v %v", did, err)
		}
	}
	if did, err := a.Sync(t.Context(), 0); err != nil || did.Changes != 0 {
		t.Errorf("바뀐 것이 없는데 %+v %v", did, err)
	}
	ok := a.State().OK
	s.http.Close()
	if _, err := a.Sync(t.Context(), 0); !errors.Is(err, ErrUnreachable) {
		t.Errorf("꺼진 서버: %v", err)
	}
	if st := a.State(); st.Error != ProblemOther || st.OK != ok || !has(t, a, first.ID) {
		t.Errorf("꺼진 뒤 %+v", st)
	}
}

func TestSync_끊긴_기기는_까닭을_남기고_사본은_남는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	m := s.save("규칙")
	if _, err := d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	acc, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.accounts.Revoke(s.user.ID, acc.Device); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Sync(t.Context(), 0); !errors.Is(err, ErrUnauthorized) || d.State().Error != ProblemUnauthorized || !has(t, d, m.ID) {
		t.Errorf("%v %+v", err, d.State())
	}
}

func TestDir_연결_파일은_본인만_읽고_끊으면_사본까지_없어진다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	s.save("규칙")
	if !d.Due(time.Now()) {
		t.Error("한 번도 안 받았는데 받을 때가 아니라고 한다")
	}
	if _, err := d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if d.Due(time.Now()) || !d.Due(time.Now().Add(syncEvery)) {
		t.Error("받을 때를 잘못 정했다")
	}
	if st, err := os.Stat(d.account()); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st, err)
	}
	unlock, err := d.lock(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Sync(t.Context(), 0); !errors.Is(err, ErrBusy) {
		t.Errorf("함께 받는다: %v", err)
	}
	unlock()
	if err := d.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.Account(); ok || err != nil {
		t.Errorf("연결이 남았다: %v", err)
	}
	if _, err := os.Stat(d.DB()); err == nil {
		t.Error("사본이 남았다")
	}
	if did, err := d.Sync(t.Context(), 0); err != nil || did.Changes != 0 || d.Due(time.Now()) {
		t.Errorf("끊은 뒤의 받기: %+v %v", did, err)
	}
	if _, err := os.Stat(d.DB()); err == nil {
		t.Error("끊은 뒤의 받기가 사본을 다시 만들었다")
	}
}

func TestCleanURL(t *testing.T) {
	for in, want := range map[string]string{
		"mem.example.com": "https://mem.example.com", " https://mem.example.com/ ": "https://mem.example.com", "https://a.b/mem/": "https://a.b/mem",
		"http://127.0.0.1:8377": "http://127.0.0.1:8377", "http://localhost:8377": "http://localhost:8377", "http://[::1]:1": "http://[::1]:1",
	} {
		if got, err := CleanURL(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	// 자기 컴퓨터가 아닌 http도 받는다: 연결하는 명령이 알리고 묻는다.
	for _, in := range []string{"http://mem.example.com", "http://192.168.0.10:8377", "http://localhost.example.com"} {
		if got, err := CleanURL(in); err != nil || got != in {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for in, want := range map[string]error{
		"": ErrAddress, "ftp://a.b": ErrAddress, "https://": ErrAddress, "https://u:p@a.b": ErrAddress, "https://a.b/?x=1": ErrAddress,
	} {
		if got, err := CleanURL(in); !errors.Is(err, want) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// 주소 규칙을 함께 쓰기 전(0.28.0)과 같이 받고 거절하며, 받은 주소는 적은 꼴 그대로 준다.
func TestCleanURL_대문자와_기본_포트와_IPv6(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://Mem.Example.com:443/Mem": "https://Mem.Example.com:443/Mem", "http://127.0.0.1:80": "http://127.0.0.1:80",
		"HTTP://localhost/x/": "http://localhost/x", "http://[::ffff:127.0.0.1]:1": "http://[::ffff:127.0.0.1]:1",
		"https://[2001:db8::1]:8377": "https://[2001:db8::1]:8377",
		// IPv6는 서버가 쓰는 가장 짧은 꼴로 적는다.
		"https://[2001:db8:0::1]": "https://[2001:db8::1]", "http://[2001:0DB8:0:0:0:0:0:1]:8377/x/": "http://[2001:db8::1]:8377/x",
		"[2001:db8:0::1]:443": "https://[2001:db8::1]",
	} {
		if got, err := CleanURL(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for in, want := range map[string]string{
		"http://LOCALHOST:8377": "http://LOCALHOST:8377", "http://[2001:db8::1]:8377": "http://[2001:db8::1]:8377",
		"http://203.0.113.10": "http://203.0.113.10",
	} {
		if got, err := CleanURL(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for in, want := range map[string]error{
		"http://u@localhost": ErrAddress, "https://a.b/#x": ErrAddress,
	} {
		if got, err := CleanURL(in); !errors.Is(err, want) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// 서버가 아닌 것이 답하거나 다른 곳으로 넘겨도 토큰은 그 주소 밖으로 나가지 않는다.
func TestClient_넘기는_곳으로_토큰을_보내지_않는다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/devices"):
			http.Redirect(w, r, other.URL, http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/codes"):
			w.WriteHeader(http.StatusBadGateway)
		default:
			_, _ = w.Write([]byte("<html>"))
		}
	}))
	defer front.Close()
	c := Client{URL: front.URL, Token: "omd_x"}
	if _, err := c.Devices(t.Context()); !errors.Is(err, ErrNotServer) || len(leaked) != 0 {
		t.Errorf("%v %v", err, leaked)
	}
	if _, err := c.Changes(t.Context(), memory.Position{}); !errors.Is(err, ErrNotServer) {
		t.Errorf("엉뚱한 답: %v", err)
	}
	if _, err := c.NewCode(t.Context()); !errors.Is(err, ErrUnreachable) {
		t.Errorf("앞단의 502: %v", err)
	}
}

// 서버가 429에 까닭을 적었으면 「1분 뒤」라고 바꿔 말하지 않는다: 코드의 한도는 1분 뒤에도 그대로다.
func TestClient_429에_까닭이_있으면_그_글을_보인다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	var body string
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(body))
	}))
	defer front.Close()
	c := Client{URL: front.URL, Token: "omd_x"}
	body = `{"code":"too-many","message":"만든 코드를 쓰세요"}`
	if _, err := c.NewCode(t.Context()); err == nil || err.Error() != "만든 코드를 쓰세요" {
		t.Errorf("%v", err)
	}
	body = `{"code":"too-many"}`
	if _, err := c.NewCode(t.Context()); !errors.Is(err, ErrTooMany) {
		t.Errorf("%v", err)
	}
}
