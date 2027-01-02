package main

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const testPassword = "correct-horse-battery-staple"

// newLoginCloud is a server with a public address, whose first account has a password. edit, when not nil, changes
// what the server answers with.
func newLoginCloud(t *testing.T) *testCloud {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버")
	dir := t.TempDir()
	a, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(nil)
	public, err := server.ParsePublicURL("http://" + ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(dir, a, nil, server.WithPublicURL(public))
	c := &testCloud{accounts: a, http: ts}
	c.user = c.person(t, "하영")
	c.db = dir + "/spaces/" + c.user.Space + "/memory.db"
	ts.Config.Handler = c.serve(h)
	ts.Start()
	c.url = ts.URL
	t.Cleanup(func() { ts.Close(); h.Wait(); a.Close() })
	return c
}

func (c *testCloud) person(t *testing.T, name string) server.User {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	u, err := c.accounts.AddUser(name)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := c.accounts.NewPasswordCode(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.accounts.SetPassword(code, testPassword, "test-"+name, false); err != nil {
		t.Fatal(err)
	}
	return u
}

func (c *testCloud) devices(t *testing.T, user string) []server.Device {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	ds, err := c.accounts.Devices(user)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// browse is what a person does in a browser with the address orbit-mem gives.
type browse struct {
	user   string // 비면 하영
	access string // 비면 화면이 골라 둔 것
	cancel bool
	name   string           // 비면 화면의 이름을 그대로 둔다
	change func(url.Values) // 여는 주소의 값을 바꾼다

	mu     sync.Mutex
	opened []string
	shown  []string // 고르는 화면에 있던 이름과 권한
}

var (
	hiddenValue  = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`)
	nameValue    = regexp.MustCompile(`id="name" name="name" value="([^"]*)"`)
	checkedValue = regexp.MustCompile(`name="access" value="(read|write)" checked`)
)

func formOf(body string) url.Values {
	out := url.Values{}
	for _, m := range hiddenValue.FindAllStringSubmatch(body, -1) {
		out.Add(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	return out
}

// agree goes through the pages of the server and gives the address they lead back to.
func (b *browse) agree(t *testing.T, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Error(err)
		return ""
	}
	if b.change != nil {
		v := u.Query()
		b.change(v)
		u.RawQuery = v.Encode()
	}
	read := func(res *http.Response, err error) (string, string) {
		if err != nil {
			t.Error(err)
			return "", ""
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return string(body), strings.TrimPrefix(res.Header.Get("Refresh"), "0; url=")
	}
	post := func(form url.Values) (string, string) {
		return read(http.PostForm(u.Scheme+"://"+u.Host+u.Path, form))
	}
	body, _ := read(http.Get(u.String()))
	form := formOf(body)
	user := b.user
	if user == "" {
		user = "하영"
	}
	form.Set("user", user)
	form.Set("password", testPassword)
	form.Set("decision", "login")
	body, back := post(form)
	if back != "" { // 거절되어 돌아간다
		return back
	}
	form = formOf(body)
	name := nameValue.FindStringSubmatch(body)
	checked := checkedValue.FindStringSubmatch(body)
	if name == nil || checked == nil {
		t.Errorf("고르는 화면이 아니다:\n%s", body)
		return ""
	}
	b.mu.Lock()
	b.shown = append(b.shown, html.UnescapeString(name[1])+"/"+checked[1])
	b.mu.Unlock()
	access := b.access
	if access == "" {
		access = checked[1]
	}
	form.Set("name", html.UnescapeString(name[1]))
	if b.name != "" {
		form.Set("name", b.name)
	}
	form.Set("access", access)
	form.Set("decision", "connect")
	if b.cancel {
		form.Set("decision", "cancel")
	}
	_, back = post(form)
	if back == "" {
		t.Error("돌아갈 주소가 없다")
	}
	return back
}

// open replaces the person's browser: it agrees and follows the page back to the computer.
func (b *browse) open(t *testing.T) {
	t.Helper()
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	openBrowser = func(address string) error {
		b.mu.Lock()
		b.opened = append(b.opened, address)
		b.mu.Unlock()
		wg.Go(func() {
			res, err := http.Get(b.agree(t, address))
			if err != nil {
				t.Error(err)
				return
			}
			res.Body.Close()
		})
		return nil
	}
}

// waitLimit keeps a broken login from holding the test for ten minutes.
func waitLimit(t *testing.T, d time.Duration) {
	t.Helper()
	old := loginWait
	loginWait = d
	t.Cleanup(func() { loginWait = old })
}

func terminal(t *testing.T) {
	t.Helper()
	old := stdinIsTerminal
	stdinIsTerminal = func(any) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
}

// loginBy runs login with a person who agrees in the browser.
func loginBy(t *testing.T, b *browse, args ...string) (string, string, int) {
	t.Helper()
	waitLimit(t, 20*time.Second)
	b.open(t)
	return run(t, "", append([]string{"login"}, args...)...)
}

func mustLogin(t *testing.T, b *browse, args ...string) string {
	t.Helper()
	out, errOut, code := loginBy(t, b, args...)
	if code != 0 {
		t.Fatalf("종료 %d %s", code, errOut)
	}
	return out
}

func account(t *testing.T) cloud.Account {
	t.Helper()
	a, ok, err := cloudDir().Account()
	if !ok || err != nil {
		t.Fatal("연결이 없다", err)
	}
	return a
}

// revoke ends the connection of this device at the server, as the person does there.
func (c *testCloud) revoke(t *testing.T) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	if err := c.accounts.Revoke(c.user.ID, account(t).Device); err != nil {
		t.Fatal(err)
	}
}

// AC-1
func TestLogin_새_컴퓨터가_로그인하고_기억을_받는다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	c.save(t, "배포는 금요일에 하지 않는다")
	b := &browse{access: "read"}
	out, errOut, code := loginBy(t, b, c.url, "--name", "노트북")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	a := account(t)
	if a.URL != c.url || a.Name != "노트북" || a.User != c.user.ID || !strings.HasPrefix(a.Token, "omd_") {
		t.Errorf("%+v", a.Device)
	}
	if len(b.shown) != 1 || b.shown[0] != "노트북/write" {
		t.Errorf("화면이 받은 것 %v", b.shown)
	}
	if !strings.Contains(out, i18n.T("cli.cloud.connected", c.url, "노트북")) || !strings.Contains(out, i18n.T("cli.cloud.status.access_read")) {
		t.Errorf("%s", out)
	}
	if st := statusOf(t); st.Access != cloudapi.AccessRead || st.Memories != 1 || st.Problem != "" {
		t.Errorf("%+v", st)
	}
	if list := runOK(t, "", "list", "--json"); !strings.Contains(list, "배포는 금요일에 하지 않는다") {
		t.Errorf("list: %s", list)
	}
	if ds := c.devices(t, c.user.ID); len(ds) != 1 || ds[0].ID != a.Device || ds[0].Kind != server.KindDevice {
		t.Errorf("%+v", ds)
	}
	asked, err := url.Parse(b.opened[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{a.Token, "omc_", "code_verifier"} {
		if strings.Contains(out+errOut, secret) {
			t.Errorf("비밀값이 보인다: %s", secret)
		}
	}
	// 브라우저를 열었어도 주소는 보인다
	if !strings.Contains(errOut, b.opened[0]) || asked.Query().Has("connection") {
		t.Errorf("%s", errOut)
	}
}

func TestLogin_읽기와_쓰기를_고르면_고를_것을_알린다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	out := mustLogin(t, &browse{access: "write"}, c.url)
	if !strings.Contains(out, choiceLine(cloud.Choice{})) || statusOf(t).Access != cloudapi.AccessWrite {
		t.Errorf("%s", out)
	}
	if host, _ := os.Hostname(); host != "" && account(t).Name != host {
		t.Errorf("이름 %q", account(t).Name)
	}
}

// session runs login as a person on a terminal runs it: the test reads what it says while it waits, and types.
type session struct {
	out, errOut *heard
	typed       *io.PipeWriter
	done        chan int
}

type heard struct {
	mu   sync.Mutex
	text strings.Builder
}

func (w *heard) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.Write(p)
}

func (w *heard) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.String()
}

// until waits for the text to have what pattern matches.
func (w *heard) until(t *testing.T, pattern string) string {
	t.Helper()
	re := regexp.MustCompile(pattern)
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if got := re.FindString(w.String()); got != "" {
			return got
		}
	}
	t.Fatalf("%q를 기다리다 그만둔다:\n%s", pattern, w.String())
	return ""
}

func startLogin(t *testing.T, args ...string) *session {
	t.Helper()
	in, typed := io.Pipe()
	s := &session{out: &heard{}, errOut: &heard{}, typed: typed, done: make(chan int, 1)}
	t.Cleanup(func() { typed.Close() })
	a := &app{stdin: in, stdout: s.out, stderr: s.errOut}
	go func() { s.done <- a.main(append([]string{"login"}, args...)) }()
	return s
}

func (s *session) enter(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(s.typed, line+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (s *session) end(t *testing.T) int {
	t.Helper()
	select {
	case code := <-s.done:
		return code
	case <-time.After(10 * time.Second):
		t.Fatalf("끝나지 않는다:\n%s", s.errOut.String())
		return 0
	}
}

// address is the address the login asks to open.
func (s *session) address(t *testing.T, c *testCloud) string {
	t.Helper()
	return s.errOut.until(t, regexp.QuoteMeta(c.url+"/oauth/authorize?")+`\S+`)
}

func noBrowser(t *testing.T) {
	t.Helper()
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(string) error {
		t.Error("브라우저를 열었다")
		return errors.New("no")
	}
}

// AC-2, 틀린 붙임
func TestLogin_브라우저_없이_돌아온_주소를_붙인다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	c.save(t, "배포는 금요일에 하지 않는다")
	terminal(t)
	noBrowser(t)
	waitLimit(t, 20*time.Second)
	s := startLogin(t, c.url, "--no-browser")
	address := s.address(t, c)
	if got := s.errOut.String(); !strings.Contains(got, "Do not send this address to anyone") {
		t.Errorf("%s", got)
	}
	back := (&browse{access: "read"}).agree(t, address)
	s.enter(t, "이건 주소가 아닙니다")
	s.errOut.until(t, regexp.QuoteMeta("not the address you were sent back to"))
	other, err := url.Parse(back)
	if err != nil {
		t.Fatal(err)
	}
	v := other.Query()
	v.Set("state", "other")
	other.RawQuery = v.Encode()
	s.enter(t, other.String())
	s.errOut.until(t, regexp.QuoteMeta("another login"))
	s.enter(t, back)
	if code := s.end(t); code != 0 {
		t.Fatalf("%d %s", code, s.errOut.String())
	}
	if st := statusOf(t); !st.Connected || st.Memories != 1 {
		t.Errorf("%+v", st)
	}
	if all := s.out.String() + s.errOut.String(); strings.Contains(all, v.Get("code")) || strings.Contains(all, account(t).Token) {
		t.Errorf("비밀값이 보인다: %s", all)
	}
}

func TestLogin_브라우저를_열지_못하면_주소를_보인다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	terminal(t)
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(string) error { return errors.New("no display") }
	waitLimit(t, 20*time.Second)
	s := startLogin(t, c.url)
	address := s.address(t, c)
	if got := s.errOut.String(); strings.Contains(got, "Opening your browser") {
		t.Errorf("%s", got)
	}
	s.enter(t, (&browse{access: "read"}).agree(t, address))
	if code := s.end(t); code != 0 || !statusOf(t).Connected {
		t.Fatalf("%d %s", code, s.errOut.String())
	}
}

func untouched(t *testing.T) func() {
	t.Helper()
	read := func() string {
		var b strings.Builder
		for _, name := range []string{"account.json", "choice.json", "access.json", "state.json", "memory.db"} {
			x, err := os.ReadFile(string(cloudDir()) + "/" + name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			b.WriteString(name + ":" + string(x))
		}
		return b.String()
	}
	before := read()
	return func() {
		t.Helper()
		if read() != before {
			t.Error("있던 것이 달라졌다")
		}
	}
}

// AC-3
func TestLogin_같은_계정으로_다시_로그인하면_연결과_고른_것이_남는다(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(map[bool]string{false: "연결된 채", true: "끊긴 뒤"}[ended], func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			c.save(t, "하나")
			mustLogin(t, &browse{access: "write"}, c.url, "--name", "노트북")
			runOK(t, "", "cloud", "add", "--personal")
			was := account(t)
			if ended {
				c.revoke(t)
				runOK(t, "", "cloud", "sync", "--auto")
				if statusOf(t).Problem != cloud.ProblemUnauthorized {
					t.Fatal("끊긴 것을 모른다")
				}
			}
			c.save(t, "둘")
			b := &browse{}
			out := mustLogin(t, b) // 주소를 비우면 연결된 서버
			now := account(t)
			if now.Device != was.Device || now.Token == was.Token || now.Name != "노트북" || now.User != c.user.ID || now.ConnectedAt != was.ConnectedAt {
				t.Errorf("%+v", statusOf(t))
			}
			want := "노트북/write"
			if ended {
				want = "노트북/read" // 끊긴 연결은 읽기에서 시작한다
			}
			if len(b.shown) != 1 || b.shown[0] != want {
				t.Errorf("화면 %v, want %s", b.shown, want)
			}
			st := statusOf(t)
			if !st.Choice.Personal || st.Memories != 2 || st.Problem != "" || (st.Access == cloudapi.AccessRead) != ended {
				t.Errorf("%+v", st)
			}
			line := choiceLine(st.Choice)
			if ended {
				line = i18n.T("cli.cloud.status.access_read")
			}
			if !strings.Contains(out, i18n.T("cli.cloud.login.again", c.url)) || !strings.Contains(out, line) {
				t.Errorf("%s", out)
			}
			if ds := c.devices(t, c.user.ID); len(ds) != 1 || ds[0].RevokedAt != 0 {
				t.Errorf("%+v", ds)
			}
		})
	}
}

func TestLogin_코드로_연결한_컴퓨터가_로그인한다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	runOK(t, "", "connect", c.url, "--code", c.code(t), "--name", "노트북")
	runOK(t, "", "cloud", "add", "--personal")
	was := account(t)
	if was.User != "" {
		t.Fatalf("%q", was.User)
	}
	_, errOut, code := loginBy(t, &browse{}, c.url, "--name", "새 이름")
	if code != 0 {
		t.Fatal(errOut)
	}
	now := account(t)
	if now.Device != was.Device || now.User != c.user.ID || now.Name != "노트북" || !statusOf(t).Choice.Personal {
		t.Errorf("%+v", statusOf(t))
	}
	if !strings.Contains(errOut, i18n.T("cli.cloud.login.name_kept")) {
		t.Errorf("%s", errOut)
	}
}

// AC-4
func TestLogin_다른_계정은_거절되고_있던_연결이_남는다(t *testing.T) {
	for name, connect := range map[string]func(t *testing.T, c *testCloud){
		"로그인으로 연결": func(t *testing.T, c *testCloud) { mustLogin(t, &browse{access: "write"}, c.url) },
		"코드로 연결":   func(t *testing.T, c *testCloud) { runOK(t, "", "connect", c.url, "--code", c.code(t)) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			other := c.person(t, "다온")
			connect(t, c)
			runOK(t, "", "cloud", "add", "--personal")
			same := untouched(t)
			_, errOut, code := loginBy(t, &browse{user: "다온"}, c.url)
			if code != 1 || !strings.Contains(errOut, i18n.T("cli.cloud.login.denied_again")) || !strings.Contains(errOut, "disconnect") {
				t.Errorf("%d %s", code, errOut)
			}
			same()
			if ds := c.devices(t, other.ID); len(ds) != 0 {
				t.Errorf("%+v", ds)
			}
			runOK(t, "", "cloud", "sync")
		})
	}
}

func TestLogin_다른_연결을_주면_끊고_있던_것을_둔다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	mustLogin(t, &browse{access: "write"}, c.url)
	was := account(t)
	same := untouched(t)
	_, errOut, code := loginBy(t, &browse{change: func(v url.Values) { v.Del("connection") }}, c.url)
	if code != 1 || !strings.Contains(errOut, cloud.ErrOtherConnection.Error()) {
		t.Errorf("%d %s", code, errOut)
	}
	same()
	ds := c.devices(t, c.user.ID)
	if len(ds) != 2 {
		t.Fatalf("%+v", ds)
	}
	for _, d := range ds {
		if (d.RevokedAt == 0) != (d.ID == was.Device) {
			t.Errorf("%+v", d)
		}
	}
	runOK(t, "", "cloud", "sync")
}

func TestLogin_취소하면_아무것도_바뀌지_않는다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	_, errOut, code := loginBy(t, &browse{cancel: true}, c.url)
	if code != 1 || !strings.Contains(errOut, i18n.T("cli.cloud.login.denied")) || statusOf(t).Connected {
		t.Errorf("%d %s", code, errOut)
	}
	if ds := c.devices(t, c.user.ID); len(ds) != 0 {
		t.Errorf("%+v", ds)
	}
}

// AC-5
func TestLogin_웹에서_끊은_뒤에도_사본과_로컬_기억은_남고_다시_로그인하라고_한다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	c.save(t, "배포는 금요일에 하지 않는다")
	mustLogin(t, &browse{}, c.url)
	c.revoke(t)
	runOK(t, "", "cloud", "sync", "--auto")
	if note := startNote(t, "s-1"); !strings.Contains(note, "orbit-mem login") || strings.Contains(note, "disconnect") {
		t.Errorf("알림: %s", note)
	}
	if st := statusOf(t); !st.Connected || st.Memories != 1 {
		t.Errorf("%+v", st)
	}
	if out, errOut, _ := run(t, `{"cwd":"/tmp","session_id":"s-2","hook_event_name":"UserPromptSubmit","prompt":"배포 금요일에 해도 돼?"}`, "hook", "prompt"); !strings.Contains(out, "배포는 금요일에 하지 않는다") {
		t.Errorf("회상: %s %s", out, errOut)
	}
}

func listening(t *testing.T, address string) bool {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	to, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", to.Host)
	if err == nil {
		conn.Close()
	}
	return err == nil
}

func TestLogin_기다리는_동안_Ctrl_C를_누르면_바로_끝난다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	terminal(t)
	noBrowser(t)
	cancel := cancelContext(t)
	s := startLogin(t, c.url, "--no-browser")
	address := s.address(t, c)
	cancel()
	if code := s.end(t); code != 1 || !strings.Contains(s.errOut.String(), i18n.T("cli.cloud.login.stopped")) {
		t.Errorf("%d %s", code, s.errOut.String())
	}
	if statusOf(t).Connected || listening(t, address) || len(c.devices(t, c.user.ID)) != 0 {
		t.Error("반쯤 된 것이 남았다")
	}
}

func TestLogin_답이_없으면_그만둔다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	noBrowser(t)
	waitLimit(t, 50*time.Millisecond)
	start := time.Now()
	_, errOut, code := run(t, "", "login", c.url, "--no-browser")
	if code != 1 || !strings.Contains(errOut, "No answer") || statusOf(t).Connected || time.Since(start) > 2*time.Second {
		t.Errorf("%d %s", code, errOut)
	}
	// 터미널이 아니면 붙이라고 하지 않는다
	if strings.Contains(errOut, i18n.T("cli.cloud.login.paste")) {
		t.Errorf("%s", errOut)
	}
}

func TestLogin_로그인이_없는_서버에는_connect를_쓰라고_한다(t *testing.T) {
	c := newCloud(t) // 공개 주소가 없다
	home(t)
	noBrowser(t)
	_, errOut, code := run(t, "", "login", c.url)
	if code != 1 || !strings.Contains(errOut, "orbit-mem connect") || strings.Contains(errOut, "disconnect") {
		t.Errorf("%d %s", code, errOut)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	_, errOut, code = run(t, "", "login")
	if code != 1 || !strings.Contains(errOut, "orbit-mem connect") || !strings.Contains(errOut, "orbit-mem disconnect") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestLogin_주소_없이_연결도_없으면_알린다(t *testing.T) {
	home(t)
	noBrowser(t)
	_, errOut, code := run(t, "", "login")
	if code != 1 || !strings.Contains(errOut, "orbit-mem login <server address>") {
		t.Errorf("%d %s", code, errOut)
	}
	if _, errOut, code := run(t, "", "login", "a", "b"); code != 2 || !strings.Contains(errOut, "orbit-mem login [") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestLogin_다시_로그인한_것을_적지_못하면_어떻게_할지_알린다(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("폴더의 쓰기 권한을 막을 수 없다")
	}
	c := newLoginCloud(t)
	home(t)
	mustLogin(t, &browse{}, c.url)
	was := account(t)
	dir := string(cloudDir())
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	// 허락한 뒤 토큰을 받기 전에 폴더를 막는다
	_, errOut, code := loginBy(t, &browse{change: func(url.Values) {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Error(err)
		}
	}}, c.url)
	if code != 1 || !strings.Contains(errOut, "orbit-mem login") || !strings.Contains(errOut, dir) || !strings.Contains(errOut, "no longer works") {
		t.Errorf("%d %s", code, errOut)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if now := account(t); now != was {
		t.Error("있던 연결 파일이 달라졌다")
	}
	mustLogin(t, &browse{}, c.url)
	if now := account(t); now.Device != was.Device || now.Token == was.Token {
		t.Error("다시 로그인하지 못한다")
	}
	runOK(t, "", "cloud", "sync")
}

// 고른 권한은 받기가 되지 않아도 적어 둔다: 로그인의 답이 이미 말했다.
func TestLogin_받기가_안_되어도_권한은_적는다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathChanges {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		serve.ServeHTTP(w, r)
	})
	out, errOut, code := loginBy(t, &browse{access: "read"}, c.url)
	if code != 1 || !strings.Contains(out, i18n.T("cli.cloud.connected", c.url, account(t).Name)) {
		t.Errorf("%d %s %s", code, out, errOut)
	}
	if !cloudDir().ReadOnly() {
		t.Error("권한을 적지 않았다")
	}
}

// 연결의 이름은 서버가 정한다: 사람이 화면에서 고쳤을 수 있다.
func TestLogin_화면에서_고친_이름을_적는다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	out := mustLogin(t, &browse{name: "서재 컴퓨터"}, c.url, "--name", "노트북")
	if account(t).Name != "서재 컴퓨터" || !strings.Contains(out, i18n.T("cli.cloud.connected", c.url, "서재 컴퓨터")) {
		t.Errorf("%q %s", account(t).Name, out)
	}
	mustLogin(t, &browse{name: "거실 컴퓨터"})
	if got := statusOf(t).Name; got != "거실 컴퓨터" {
		t.Errorf("다시 로그인한 뒤 %q", got)
	}
}

// 답을 잃으면 코드를 다시 보내지 않는다: 두 번째의 바른 쓰기는 이 컴퓨터의 연결을 끊는다.
func TestLogin_토큰의_답을_잃으면_다시_로그인하라고_한다(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(map[bool]string{false: "처음", true: "다시"}[again], func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			if again {
				mustLogin(t, &browse{}, c.url)
			}
			serve := c.http.Config.Handler
			var sent atomic.Int32
			c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth/token" && sent.Add(1) == 1 {
					serve.ServeHTTP(httptest.NewRecorder(), r) // 서버는 마쳤고 답만 사라진다
					panic(http.ErrAbortHandler)
				}
				serve.ServeHTTP(w, r)
			})
			same := untouched(t)
			_, errOut, code := loginBy(t, &browse{}, c.url)
			want := "the old token may no longer work"
			if !again {
				want = "may have made a connection"
			}
			if code != 1 || !strings.Contains(errOut, want) || !strings.Contains(errOut, "orbit-mem login") || sent.Load() != 1 {
				t.Errorf("%d 보낸 수 %d: %s", code, sent.Load(), errOut)
			}
			same()
			mustLogin(t, &browse{}, c.url)
			runOK(t, "", "cloud", "sync")
			if st := statusOf(t); st.Problem != "" {
				t.Errorf("%+v", st)
			}
		})
	}
}

func TestBrowserCommand(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	const at = "https://mem.example.com/oauth/authorize?a=1&b=2"
	for name, c := range map[string]struct {
		goos string
		env  map[string]string
		want []string
	}{
		"mac":         {"darwin", nil, []string{"open", at}},
		"windows":     {"windows", nil, []string{"rundll32", "url.dll,FileProtocolHandler", at}},
		"x11":         {"linux", map[string]string{"DISPLAY": ":0"}, []string{"xdg-open", at}},
		"wayland":     {"linux", map[string]string{"WAYLAND_DISPLAY": "w"}, []string{"xdg-open", at}},
		"화면 없음":       {"linux", nil, nil},
		"SSH":         {"darwin", map[string]string{"SSH_CONNECTION": "x"}, nil},
		"SSH 터미널":     {"linux", map[string]string{"SSH_TTY": "x", "DISPLAY": ":10"}, nil},
		"windows SSH": {"windows", map[string]string{"SSH_CONNECTION": "x"}, nil},
	} {
		if got := browserCommand(c.goos, env(c.env), at); strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// 로그인한 연결의 파일은 코드로 연결한 버전도 읽는다.
func TestLogin_연결_파일(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	mustLogin(t, &browse{}, c.url)
	b, err := os.ReadFile(string(cloudDir()) + "/account.json")
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		URL, Token, Device, Name string
		ConnectedAt              int64
	}
	if err := json.Unmarshal(b, &old); err != nil || old.Device == "" || old.Token == "" || !strings.Contains(string(b), `"user"`) {
		t.Errorf("%v", err)
	}
}

// 코드는 5분이 지나면 통하지 않는다. 붙여 넣기 전에 알리고, 늦었을 때는 그것일 수 있다고 한다.
func TestLogin_늦게_붙인_코드는_시간이_지났을_수_있다고_한다(t *testing.T) {
	c := newLoginCloud(t)
	var late atomic.Int64
	now := c.accounts.Now
	c.accounts.Now = func() time.Time { return now().Add(time.Duration(late.Load())) }
	home(t)
	terminal(t)
	noBrowser(t)
	waitLimit(t, 20*time.Second)
	s := startLogin(t, c.url, "--no-browser")
	address := s.address(t, c)
	if got := s.errOut.String(); !strings.Contains(got, "within 5 minutes of pressing Allow") {
		t.Errorf("%s", got)
	}
	back := (&browse{}).agree(t, address)
	late.Store(int64(5 * time.Minute))
	s.enter(t, back)
	if code := s.end(t); code != 1 || !strings.Contains(s.errOut.String(), "more than 5 minutes may have passed") {
		t.Errorf("%d %s", code, s.errOut.String())
	}
}

// onToken runs do when the code arrives at the server, before the server trades it.
func (c *testCloud) onToken(do func()) *atomic.Int32 {
	var sent atomic.Int32
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			sent.Add(1)
			do()
		}
		serve.ServeHTTP(w, r)
	})
	return &sent
}

func lockWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := cloud.LoginLockWait
	cloud.LoginLockWait = d
	t.Cleanup(func() { cloud.LoginLockWait = old })
}

func holdFolder(t *testing.T) func() {
	t.Helper()
	testtier.Heavy(t, "파일 잠금")
	if err := os.MkdirAll(string(cloudDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, ok, err := filelock.Lock(string(cloudDir())+"/sync.lock", 0)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	return unlock
}

func TestLogin_폴더가_쓰이는_중이면_코드를_보내지_않는다(t *testing.T) {
	c := newLoginCloud(t)
	sent := c.onToken(func() {})
	home(t)
	lockWait(t, 50*time.Millisecond)
	defer holdFolder(t)()
	_, errOut, code := loginBy(t, &browse{}, c.url)
	if code != 1 || !strings.Contains(errOut, i18n.T("cli.cloud.err.busy")) || sent.Load() != 0 {
		t.Errorf("%d 보낸 수 %d: %s", code, sent.Load(), errOut)
	}
}

func TestLogin_폴더를_기다리다_Ctrl_C를_누르면_코드를_보내지_않는다(t *testing.T) {
	c := newLoginCloud(t)
	sent := c.onToken(func() {})
	home(t)
	terminal(t)
	noBrowser(t)
	cancel := cancelContext(t)
	waitLimit(t, 20*time.Second)
	unlock := holdFolder(t)
	s := startLogin(t, c.url, "--no-browser")
	s.enter(t, (&browse{}).agree(t, s.address(t, c)))
	time.Sleep(200 * time.Millisecond) // 잠금을 기다리는 데까지
	cancel()
	unlock()
	if code := s.end(t); code != 1 || !strings.Contains(s.errOut.String(), i18n.T("cli.cloud.login.stopped")) || sent.Load() != 0 {
		t.Errorf("%d 보낸 수 %d: %s", code, sent.Load(), s.errOut.String())
	}
	if statusOf(t).Connected {
		t.Error("연결되었다")
	}
}

// 코드를 보낸 뒤의 Ctrl-C는 바꾸기를 끊지 않는다. 연결은 되었고 받기만 그만둔 것이라고 알린다.
func TestLogin_코드를_보낸_뒤의_Ctrl_C는_연결을_마치고_받기만_그만둔다(t *testing.T) {
	for _, way := range []string{"브라우저", "붙여넣기"} {
		t.Run(way, func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			cancel := cancelContext(t)
			c.onToken(func() {
				cancel()
				time.Sleep(100 * time.Millisecond) // 끊는다면 답이 오기 전에 끊긴다
			})
			var errOut string
			var code int
			var out string
			if way == "브라우저" {
				out, errOut, code = loginBy(t, &browse{}, c.url)
			} else {
				terminal(t)
				noBrowser(t)
				waitLimit(t, 20*time.Second)
				s := startLogin(t, c.url, "--no-browser")
				s.enter(t, (&browse{}).agree(t, s.address(t, c)))
				code = s.end(t)
				out, errOut = s.out.String(), s.errOut.String()
			}
			if !statusOf(t).Connected {
				t.Fatalf("연결이 없다: %s", errOut)
			}
			if code != 1 || !strings.Contains(out, i18n.T("cli.cloud.connected", c.url, account(t).Name)) ||
				!strings.Contains(errOut, "The connection is made; only getting the memories was stopped") || strings.Contains(errOut, "context canceled") {
				t.Errorf("%d %s %s", code, out, errOut)
			}
		})
	}
}

func TestLogin_첫_로그인의_토큰을_적지_못하면_서버의_연결을_끊는다(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("폴더의 쓰기 권한을 막을 수 없다")
	}
	c := newLoginCloud(t)
	home(t)
	dir := string(cloudDir())
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	c.onToken(func() {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Error(err)
		}
	})
	_, errOut, code := loginBy(t, &browse{}, c.url)
	if code != 1 || !strings.Contains(errOut, i18n.T("cloud.err.not_kept")) {
		t.Errorf("%d %s", code, errOut)
	}
	if ds := c.devices(t, c.user.ID); len(ds) != 1 || ds[0].RevokedAt == 0 {
		t.Errorf("연결이 남았다: %+v", ds)
	}
}

// 코드로 연결한 주소가 공개 주소가 아니면, 공개 주소로 로그인해 연결을 옮기라고 알린다.
func TestLogin_공개_주소가_아닌_곳에_연결된_컴퓨터에는_공개_주소로_옮기라고_한다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	noBrowser(t)
	other := strings.Replace(c.url, "127.0.0.1", "localhost", 1)
	_, errOut, code := run(t, "", "login", other)
	if code != 1 || strings.Contains(errOut, "disconnect") {
		t.Errorf("연결 전: %d %s", code, errOut)
	}
	runOK(t, "", "connect", other, "--code", c.code(t))
	_, errOut, code = run(t, "", "login")
	if strings.Contains(errOut, "disconnect") {
		t.Errorf("끊으라고 한다: %s", errOut)
	}
	for _, want := range []string{"public address", "orbit-mem login <public address>", "stay as they are"} {
		if code != 1 || !strings.Contains(errOut, want) {
			t.Errorf("%d %q가 없다: %s", code, want, errOut)
		}
	}
}

func TestLogin_브라우저도_터미널도_없으면_이_컴퓨터에서_열라고_한다(t *testing.T) {
	const want = "can only finish when the address is opened on this computer"
	c := newLoginCloud(t)
	home(t)
	waitLimit(t, 50*time.Millisecond)
	noBrowser(t)
	if _, errOut, _ := run(t, "", "login", c.url, "--no-browser"); !strings.Contains(errOut, want) || !strings.Contains(errOut, "run it in a terminal") {
		t.Errorf("%s", errOut)
	}
	openBrowser = func(string) error { return errors.New("no display") }
	if _, errOut, _ := run(t, "", "login", c.url); !strings.Contains(errOut, want) {
		t.Errorf("%s", errOut)
	}
	openBrowser = func(string) error { return nil }
	if _, errOut, _ := run(t, "", "login", c.url); strings.Contains(errOut, want) {
		t.Errorf("브라우저를 열었는데: %s", errOut)
	}
	terminal(t)
	if _, errOut, _ := run(t, "", "login", c.url, "--no-browser"); strings.Contains(errOut, want) {
		t.Errorf("터미널인데: %s", errOut)
	}
}

func TestLogin_서버의_판이_달라도_앞의_거절은_지운다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	mustLogin(t, &browse{}, c.url)
	c.revoke(t)
	run(t, "", "cloud", "sync")
	if got := statusOf(t).Problem; got != cloud.ProblemUnauthorized {
		t.Fatalf("%q", got)
	}
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			serve.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		serve.ServeHTTP(rec, r)
		var out cloudapi.LoginOut
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Error(err)
		}
		out.Schema++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	out := mustLogin(t, &browse{}, c.url)
	if !strings.Contains(out, i18n.T("cli.cloud.note.schema")) {
		t.Errorf("%s", out)
	}
	if got := statusOf(t).Problem; got != cloud.ProblemSchema {
		t.Errorf("다시 로그인한 뒤 %q", got)
	}
}

func TestLogin_이름이_아닌_오류_값은_보이지_않는다(t *testing.T) {
	for value, want := range map[string]string{
		"server_error":            "The server refused the login request (server_error)",
		"Call 000 now to fix it!": "The server refused the login request\n",
	} {
		t.Run(value, func(t *testing.T) {
			c := newLoginCloud(t)
			home(t)
			terminal(t)
			noBrowser(t)
			waitLimit(t, 20*time.Second)
			s := startLogin(t, c.url, "--no-browser")
			u, err := url.Parse(s.address(t, c))
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			s.enter(t, q.Get("redirect_uri")+"?"+url.Values{"state": {q.Get("state")}, "iss": {c.url}, "error": {value}}.Encode())
			code := s.end(t)
			got := s.errOut.String()
			if code != 1 || !strings.Contains(got, want) || value != "server_error" && strings.Contains(got, "000") {
				t.Errorf("%d %s", code, got)
			}
		})
	}
}

// 폴더에 묶인 기억은 기기의 id를 따라간다.
func TestConnect_끊었던_컴퓨터는_코드로도_로그인으로도_앞의_기기로_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c := newLoginCloud(t)
	home(t)
	t.Chdir(t.TempDir())
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	tl, _ := ai(t)
	mustSave(t, tl, fact("이 폴더의 이야기", "product:?"))
	runOK(t, "", "cloud", "add", "--all")
	pushed(t)
	first := statusOf(t).Device
	again := func(how string) {
		t.Helper()
		if now := statusOf(t).Device; now != first {
			t.Errorf("%s: 기기 %s, 전에는 %s", how, now, first)
		}
		if out := runOK(t, "", "search", "이 폴더의 이야기"); !strings.Contains(out, "이 폴더의 이야기") {
			t.Errorf("%s: 폴더의 기억이 보이지 않는다: %s", how, out)
		}
	}
	runOK(t, "", "disconnect", "--drop")
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	again("코드")
	runOK(t, "", "disconnect", "--drop")
	mustLogin(t, &browse{access: "write"}, c.url)
	again("로그인")
	// 서버에 닿지 않아 끊었다고 말하지 못했다: 다음에 연결하기 전에 말한다
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	runOK(t, "", "disconnect", "--drop")
	c.http.Config.Handler = serve
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	again("끊지 못하고 떠난 뒤")
	// 적어 둔 것은 끊겨 있는 동안만 있다
	if b := cloudDir().Before(c.url); b.Device != "" {
		t.Errorf("%+v", b)
	}
	runOK(t, "", "disconnect", "--drop")
	if b := cloudDir().Before(c.url); b.Device != first || b.Token != "" {
		t.Errorf("끝낸 연결의 토큰을 남겼다: %+v", b)
	}
}

// 앞 연결이 살아 있으면 이어 쓸 수 없다. 그대로 연결하면 새 기기가 되어 폴더의 기억이 보이지 않고, 앞 연결은 끊을 길이 없어진다.
func TestConnect_앞_연결을_끝내지_못하면_연결하지_않고_다시_할_수_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c := newLoginCloud(t)
	home(t)
	code := c.code(t)
	runOK(t, "", "connect", c.url, "--code", code)
	first := statusOf(t).Device
	serve := c.http.Config.Handler
	busy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	c.http.Config.Handler = busy
	runOK(t, "", "disconnect", "--drop")
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			busy(w, r)
			return
		}
		serve.ServeHTTP(w, r)
	})
	code = c.code(t)
	b := &browse{access: "write"}
	for what, try := range map[string]func() (string, string, int){
		"코드":  func() (string, string, int) { return run(t, "", "connect", c.url, "--code", code) },
		"로그인": func() (string, string, int) { return loginBy(t, b, c.url) },
	} {
		if _, errOut, exit := try(); exit == 0 || !strings.Contains(errOut, first) || !strings.Contains(errOut, "cloud devices revoke") {
			t.Errorf("%s: %d %s", what, exit, errOut)
		}
		if statusOf(t).Connected {
			t.Fatalf("%s: 연결했다", what)
		}
	}
	if len(b.opened) != 0 {
		t.Error("될 수 없는 로그인을 열었다")
	}
	c.http.Config.Handler = serve
	runOK(t, "", "connect", c.url, "--code", code) // 코드를 쓰지 않았다
	if now := statusOf(t).Device; now != first {
		t.Errorf("기기 %s, 전에는 %s", now, first)
	}
}

func TestConnect_앞_연결의_이름은_새_이름을_주지_않을_때만_쓴다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c := newLoginCloud(t)
	home(t)
	runOK(t, "", "connect", c.url, "--code", c.code(t), "--name", "거실 컴퓨터")
	for _, x := range []struct {
		how, name, want string
	}{{"로그인", "", "거실 컴퓨터"}, {"코드", "", "거실 컴퓨터"}, {"로그인", "서재 컴퓨터", "서재 컴퓨터"}, {"코드", "부엌 컴퓨터", "부엌 컴퓨터"}} {
		runOK(t, "", "disconnect", "--drop")
		args := []string{c.url}
		if x.name != "" {
			args = append(args, "--name", x.name)
		}
		if x.how == "로그인" {
			mustLogin(t, &browse{access: "write"}, args...)
		} else {
			runOK(t, "", append([]string{"connect", "--code", c.code(t)}, args...)...)
		}
		if ds := c.devices(t, c.user.ID); len(ds) != 1 || ds[0].Name != x.want || account(t).Name != x.want {
			t.Errorf("%+v: %+v", x, ds)
		}
	}
}

// 서버마다 따로 적는다: 한 서버의 것을 다른 서버에 말하지 않고, 다른 서버를 다녀와도 잊지 않는다.
func TestConnect_다른_서버를_다녀와도_앞의_기기로_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	one, two := newLoginCloud(t), newLoginCloud(t)
	home(t)
	runOK(t, "", "connect", one.url, "--code", one.code(t))
	first := statusOf(t).Device
	serve := one.http.Config.Handler
	one.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	runOK(t, "", "disconnect", "--drop") // 끊었다고 말하지 못했다
	one.http.Config.Handler = serve
	runOK(t, "", "connect", two.url, "--code", two.code(t))
	second := statusOf(t).Device
	if second == first {
		t.Error("한 서버의 기기를 다른 서버에 말했다")
	}
	runOK(t, "", "disconnect", "--drop")
	runOK(t, "", "connect", one.url, "--code", one.code(t))
	if now := statusOf(t).Device; now != first {
		t.Errorf("기기 %s, 전에는 %s", now, first)
	}
	if b := cloudDir().Before(two.url); b.Device != second {
		t.Errorf("다른 서버의 것을 잊었다: %+v", b)
	}
}
