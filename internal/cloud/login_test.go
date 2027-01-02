package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// authServer answers the document of an authorization server with what doc makes of its own address, and the token
// endpoint with token.
func authServer(t *testing.T, doc func(at string) (int, any), token http.HandlerFunc) *httptest.Server {
	t.Helper()
	testtier.Heavy(t, "localhost 서버")
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" && token != nil {
			token(w, r)
			return
		}
		status, body := doc(ts.URL)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func goodDoc(at string) (int, any) {
	return 200, map[string]string{"issuer": at, "authorization_endpoint": at + "/oauth/authorize", "token_endpoint": at + "/oauth/token"}
}

func TestDiscover_이_주소의_안내만_받는다(t *testing.T) {
	edit := func(key, value string) func(string) (int, any) {
		return func(at string) (int, any) {
			_, doc := goodDoc(at)
			doc.(map[string]string)[key] = value
			return 200, doc
		}
	}
	status := func(code int) func(string) (int, any) {
		return func(string) (int, any) { return code, map[string]string{} }
	}
	for name, c := range map[string]struct {
		doc  func(string) (int, any)
		want error
	}{
		"404":          {status(404), ErrNoLogin},
		"421":          {status(421), ErrNotPublic},
		"429":          {status(429), ErrTooMany},
		"502":          {status(502), ErrUnreachable},
		"넘김":           {status(302), ErrNotServer},
		"다른 issuer":    {edit("issuer", "https://mem.example.com"), ErrLoginInfo},
		"길이 붙은 issuer": {func(at string) (int, any) { return edit("issuer", at+"/x")(at) }, ErrLoginInfo},
		"다른 곳의 허락 길":   {edit("authorization_endpoint", "https://other.example.com/oauth/authorize"), ErrLoginInfo},
		"다른 곳의 토큰 길":   {edit("token_endpoint", "https://other.example.com/oauth/token"), ErrLoginInfo},
		"사용자가 든 길": {func(at string) (int, any) {
			return edit("token_endpoint", strings.Replace(at, "//", "//a@", 1)+"/t")(at)
		}, ErrLoginInfo},
		"질의가 붙은 허락 길":    {func(at string) (int, any) { return edit("authorization_endpoint", at+"/a?x=1")(at) }, ErrLoginInfo},
		"주소가 아닌 것을 연다":   {edit("authorization_endpoint", "file:///etc/passwd"), ErrLoginInfo},
		"토큰 길이 없다":       {edit("token_endpoint", ""), ErrLoginInfo},
		"JSON이 아닌 200 답": {func(string) (int, any) { return 200, "x" }, ErrNotServer},
	} {
		t.Run(name, func(t *testing.T) {
			ts := authServer(t, c.doc, nil)
			if _, err := (Client{URL: ts.URL}).Discover(t.Context()); !errors.Is(err, c.want) {
				t.Errorf("%v, want %v", err, c.want)
			}
		})
	}
	ts := authServer(t, goodDoc, nil)
	got, err := Client{URL: ts.URL}.Discover(t.Context())
	if err != nil || got.Issuer != ts.URL || got.Authorize != ts.URL+"/oauth/authorize" || got.Token != ts.URL+"/oauth/token" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestSameServer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"https://mem.example.com", "https://MEM.example.com:443", true},
		// 앞서 긴 꼴로 적어 둔 account.json의 주소도 같은 서버다
		{"https://[2001:db8:0::1]", "https://[2001:db8::1]", true},
		{"http://[2001:0db8:0:0:0:0:0:1]:8377", "http://[2001:db8::1]:8377", true},
		{"https://[2001:db8:0::1]", "https://[2001:db8::2]", false},
		{"http://127.0.0.1:80", "http://127.0.0.1/", true},
		{"https://mem.example.com", "https://mem.example.com/x", false},
		{"https://mem.example.com", "https://mem.example.com:8443", false},
		{"https://mem.example.com", "http://mem.example.com", false},
		{"https://mem.example.com", "https://other.example.com", false},
		{"", "", false},
	} {
		if got := SameServer(c.a, c.b); got != c.want {
			t.Errorf("%q %q: %v", c.a, c.b, got)
		}
	}
}

func listen(t *testing.T, token http.HandlerFunc, connection string) *Login {
	t.Helper()
	ts := authServer(t, goodDoc, token)
	found, err := Client{URL: ts.URL}.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	l, err := found.Listen(connection, "", "노트북 & 1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// asked are the values the address to open carries.
func asked(t *testing.T, l *Login) url.Values {
	t.Helper()
	u, err := url.Parse(l.URL())
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestLogin_여는_주소(t *testing.T) {
	v := asked(t, listen(t, nil, "d-1"))
	to, err := url.Parse(v.Get("redirect_uri"))
	if err != nil || to.Scheme != "http" || to.Hostname() != "127.0.0.1" || to.Port() == "" || to.Path != "/callback" {
		t.Errorf("돌아올 주소 %q", v.Get("redirect_uri"))
	}
	if v.Get("client_id") != cloudapi.LoginClient || v.Get("response_type") != "code" || v.Get("code_challenge_method") != "S256" ||
		len(v.Get("code_challenge")) != 43 || len(v.Get("state")) < 20 || v.Get("connection") != "d-1" || v.Get("device_name") != "노트북 & 1" {
		t.Errorf("%v", v)
	}
	other := asked(t, listen(t, nil, ""))
	if other.Has("connection") || other.Get("state") == v.Get("state") || other.Get("code_challenge") == v.Get("code_challenge") {
		t.Errorf("%v", other)
	}
}

// returned is the address the server's page leads back to.
func returned(t *testing.T, l *Login, pairs ...string) string {
	t.Helper()
	v := asked(t, l)
	out := url.Values{"state": {v.Get("state")}, "iss": {l.server.Issuer}, "code": {"omc_the-code"}}
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			out.Del(pairs[i])
		} else {
			out.Set(pairs[i], pairs[i+1])
		}
	}
	return v.Get("redirect_uri") + "?" + out.Encode()
}

func fetch(t *testing.T, method, address, language string, change func(*http.Request)) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Language", language)
	if change != nil {
		change(req)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestLogin_남이_보낸_것은_기다림을_끝내지_않는다(t *testing.T) {
	l := listen(t, nil, "")
	good := returned(t, l)
	for name, c := range map[string]struct {
		method, address string
		change          func(*http.Request)
		want            int
	}{
		"다른 길":      {"GET", strings.Replace(good, "/callback", "/other", 1), nil, 404},
		"POST":      {"POST", good, nil, 405},
		"다른 Host":   {"GET", good, func(r *http.Request) { r.Host = "mem.example.com" }, 421},
		"다른 state":  {"GET", returned(t, l, "state", "x"), nil, 400},
		"state 없음":  {"GET", returned(t, l, "state", ""), nil, 400},
		"다른 iss":    {"GET", returned(t, l, "iss", "https://other.example.com"), nil, 400},
		"iss 없음":    {"GET", returned(t, l, "iss", ""), nil, 400},
		"state 둘":   {"GET", good + "&state=x", nil, 400},
		"code도 오류도": {"GET", returned(t, l, "error", "access_denied"), nil, 400},
		"둘 다 없음":    {"GET", returned(t, l, "code", ""), nil, 400},
	} {
		status, body := fetch(t, c.method, c.address, "en", c.change)
		if status != c.want || strings.Contains(body, "omc_") {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	if len(l.answers) != 0 {
		t.Fatal("남의 것이 답이 되었다")
	}
	status, body := fetch(t, "GET", good, "fr-FR, ko-KR;q=0.9, en;q=0.8", nil)
	if status != 200 || !strings.Contains(body, i18n.TIn(i18n.KO, "cloud.login.page.done")) || strings.Contains(body, "omc_") {
		t.Errorf("%d %s", status, body)
	}
	if status, _ := fetch(t, "GET", good, "ko", nil); status != 410 {
		t.Errorf("두 번째: %d", status)
	}
	a, err := l.Wait(t.Context(), nil, nil)
	if err != nil || a.Code != "omc_the-code" || a.Error != "" {
		t.Errorf("%+v %v", a, err)
	}
	l.Close()
	host := strings.TrimPrefix(asked(t, l).Get("redirect_uri"), "http://")
	if c, err := net.Dial("tcp", strings.TrimSuffix(host, "/callback")); err == nil {
		c.Close()
		t.Error("닫은 뒤에도 듣는다")
	}
}

func TestLogin_거절된_답의_화면은_되지_않았다고_한다(t *testing.T) {
	l := listen(t, nil, "")
	status, body := fetch(t, "GET", returned(t, l, "code", "", "error", "access_denied"), "en-US", nil)
	if status != 200 || !strings.Contains(body, i18n.TIn(i18n.EN, "cloud.login.page.failed")) {
		t.Errorf("%d %s", status, body)
	}
	if a, err := l.Wait(t.Context(), nil, nil); err != nil || a.Error != "access_denied" || a.Code != "" {
		t.Errorf("%+v %v", a, err)
	}
}

func TestLogin_붙인_글(t *testing.T) {
	l := listen(t, nil, "")
	good := returned(t, l)
	port := asked(t, l).Get("redirect_uri")
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"글":        {"안녕하세요", ErrNotReturned},
		"다른 주소":    {"https://mem.example.com/oauth/authorize?code=x", ErrNotReturned},
		"여는 주소":    {l.URL(), ErrNotReturned},
		"깨진 질의":    {port + "?code=%zz", ErrNotReturned},
		"다른 state": {returned(t, l, "state", "x"), ErrOtherLogin},
		"다른 iss":   {returned(t, l, "iss", "https://other.example.com"), ErrOtherLogin},
		"다른 포트":    {"http://127.0.0.1:1/callback?state=x", ErrOtherLogin},
		"코드 없음":    {returned(t, l, "code", ""), ErrNotReturned},
	} {
		if _, err := l.Pasted(c.text); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	for _, text := range []string{good, "  " + good + " \r\n", strings.TrimPrefix(good, "http://"), "<" + good + ">"} {
		if a, err := l.Pasted(text); err != nil || a.Code != "omc_the-code" {
			t.Errorf("%q: %+v %v", text, a, err)
		}
	}
}

func TestLogin_먼저_온_것을_쓰고_틀린_글에는_계속_기다린다(t *testing.T) {
	l := listen(t, nil, "")
	lines := make(chan string, 4)
	lines <- "\n"
	lines <- "아님\n"
	lines <- returned(t, l, "state", "x") + "\n"
	lines <- returned(t, l) + "\n"
	var wrong []error
	a, err := l.Wait(t.Context(), lines, func(err error) { wrong = append(wrong, err) })
	if err != nil || a.Code != "omc_the-code" || len(wrong) != 2 || wrong[0] != ErrNotReturned || wrong[1] != ErrOtherLogin {
		t.Errorf("%+v %v %v", a, err, wrong)
	}
	// 입력이 끝나도 브라우저의 답을 기다린다
	l = listen(t, nil, "")
	closed := make(chan string)
	close(closed)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { _, err := l.Wait(ctx, closed, nil); done <- err }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}

func TestLogin_코드를_한_번_토큰으로_바꾼다(t *testing.T) {
	var mu sync.Mutex // 끊긴 답의 처리는 Redeem이 돌아온 뒤에도 돌 수 있다
	var got []url.Values
	answer := func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(cloudapi.LoginOut{Token: "omd_t", Device: "d-1", Access: "read", Account: "u-1", Schema: 9})
	}
	l := listen(t, func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" || r.Method != "POST" {
			t.Errorf("%s %q %q", r.Method, ct, r.URL.RawQuery)
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = append(got, r.PostForm)
		give := answer
		mu.Unlock()
		give(w)
	}, "")
	out, err := l.Redeem(t.Context(), "omc_c")
	if err != nil || out.Token != "omd_t" || out.Account != "u-1" || len(got) != 1 {
		t.Fatalf("%+v %v %d", out, err, len(got))
	}
	f, v := got[0], asked(t, l)
	if f.Get("grant_type") != "authorization_code" || f.Get("code") != "omc_c" || f.Get("client_id") != cloudapi.LoginClient ||
		f.Get("redirect_uri") != v.Get("redirect_uri") || len(f.Get("code_verifier")) < 43 || len(f.Get("code_verifier")) > 128 {
		t.Errorf("%v", f)
	}
	if challengeOf(f.Get("code_verifier")) != v.Get("code_challenge") {
		t.Error("확인값이 요청과 맞지 않는다")
	}
	for name, c := range map[string]struct {
		answer func(http.ResponseWriter)
		want   error
	}{
		"거절": {func(w http.ResponseWriter) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"omc_c omd_t"}`))
		}, ErrLoginRefused},
		"토큰 없음":    {func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"device":"d-1"}`)) }, ErrNotServer},
		"읽지 못하는 답": {func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{`)) }, ErrLostAnswer},
		"앞단의 502":  {func(w http.ResponseWriter) { w.WriteHeader(502) }, ErrLostAnswer},
		"끊긴 답":     {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, ErrLostAnswer},
		"잦은 요청":    {func(w http.ResponseWriter) { w.WriteHeader(429) }, ErrTooMany},
		"모르는 권한": {func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"access_token":"t","device":"d","account":"u","access":"all"}`))
		}, ErrNotServer},
	} {
		mu.Lock()
		answer, got = c.answer, got[:1]
		mu.Unlock()
		_, err := l.Redeem(t.Context(), "omc_c")
		mu.Lock()
		sent := len(got) - 1
		mu.Unlock()
		if sent != 1 {
			t.Errorf("%s: 코드를 %d번 보냈다", name, sent)
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if text := err.Error(); strings.Contains(text, "omc_") || strings.Contains(text, "omd_") || strings.Contains(text, got[0].Get("code_verifier")) {
			t.Errorf("%s: 비밀값이 오류에 있다: %s", name, text)
		}
	}
}

// 닿지 못한 것은 답을 잃은 것이 아니다: 코드는 서버에 가지 않았다.
// 로그인하는 사이 서버의 주소가 바뀐 것이다. 코드는 쓰이지 않았다.
func TestLogin_토큰_길의_421은_공개_주소가_아니라고_한다(t *testing.T) {
	ts := authServer(t, goodDoc, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusMisdirectedRequest) })
	s, err := Client{URL: ts.URL}.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.Listen("", "", "노트북")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := l.Redeem(t.Context(), "omc_c"); !errors.Is(err, ErrNotPublic) || errors.Is(err, ErrLostAnswer) {
		t.Error(err)
	}
}

func TestLogin_서버에_닿지_못하면_답을_잃었다고_하지_않는다(t *testing.T) {
	l := listen(t, nil, "")
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	l.server.Token = gone.URL + "/oauth/token"
	if _, err := l.Redeem(t.Context(), "omc_c"); !errors.Is(err, ErrUnreachable) || errors.Is(err, ErrLostAnswer) {
		t.Errorf("%v", err)
	}
}

func TestLogIn_같은_연결이면_연결만_바꾼다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	was, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	s.save("사실")
	if _, err := d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Choose(func(c *Choice) error { c.Personal = true; return nil }); err != nil {
		t.Fatal(err)
	}
	l, err := d.OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	line := update("l-000000000001", memA)
	line.Device, line.Key = was.Device, "k"
	if _, err := l.Add(line, 10); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	files := func() string {
		var b strings.Builder
		for _, p := range []string{d.choice(), d.state(), d.WaitingDB(), d.DB()} {
			x, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(x)
		}
		return b.String()
	}
	before := files()
	next := Account{URL: "HTTP://" + strings.TrimPrefix(was.URL, "http://"), Token: "omd_new", Device: was.Device, Name: "다른 이름", User: "u-1", ConnectedAt: 5}
	kept, err := d.LogIn(was.Device, func() (Account, error) { return next, nil })
	if err != nil {
		t.Fatal(err)
	}
	now, _, err := d.Account()
	want := was
	want.Token, want.User, want.Name = "omd_new", "u-1", "다른 이름"
	if err != nil || now != want || kept != want {
		t.Errorf("%+v %+v %v", now, kept, err)
	}
	if files() != before {
		t.Error("고른 것, 상태, 보낼 목록, 사본이 달라졌다")
	}

	refuse := func(name, asked string, got Account, want error) {
		t.Helper()
		called := false
		_, err := d.LogIn(asked, func() (Account, error) { called = true; return got, nil })
		if !errors.Is(err, want) || errors.Is(err, ErrLoginChanged) == called {
			t.Errorf("%s: %v (바꿨나 %v)", name, err, called)
		}
		if after, _, _ := d.Account(); after != now || files() != before {
			t.Errorf("%s: 있던 것이 달라졌다: %+v", name, after)
		}
	}
	ok := Account{URL: was.URL, Token: "omd_x", Device: was.Device, User: "u-1"}
	device, user, server := ok, ok, ok
	device.Device, user.User, server.URL = "d-other", "u-2", "https://other.example.com"
	refuse("다른 연결", was.Device, device, ErrOtherConnection)
	refuse("다른 계정", was.Device, user, ErrOtherConnection)
	refuse("다른 서버", was.Device, server, ErrOtherConnection)
	refuse("그사이 연결됨", "", ok, ErrLoginChanged)
	refuse("그사이 다른 연결", "d-gone", ok, ErrLoginChanged)

	failed := errors.New("no token")
	if _, err := d.LogIn(was.Device, func() (Account, error) { return Account{}, failed }); err != failed {
		t.Errorf("%v", err)
	}
}

func TestLogIn_처음_연결은_빈_사본에서_시작한다(t *testing.T) {
	testtier.Heavy(t, "파일 잠금")
	d := In(t.TempDir())
	a := Account{URL: "https://mem.example.com", Token: "t", Device: "d-1", Name: "n", User: "u-1"}
	if _, err := d.LogIn("d-gone", func() (Account, error) { return a, nil }); !errors.Is(err, ErrLoginChanged) {
		t.Errorf("그사이 끊김: %v", err)
	}
	if err := d.writeJSON(d.choice(), Choice{All: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LogIn("", func() (Account, error) { return a, nil }); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := d.Account(); !ok || err != nil || got != a {
		t.Errorf("%+v %v %v", got, ok, err)
	}
	if c, err := d.Choice(); err != nil || c.All {
		t.Errorf("앞 연결의 선택이 남았다: %+v %v", c, err)
	}
}

func TestLogIn_적지_못하면_그렇다고_알린다(t *testing.T) {
	testtier.Heavy(t, "파일 잠금")
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("폴더의 쓰기 권한을 막을 수 없다")
	}
	d := In(t.TempDir())
	was := Account{URL: "https://mem.example.com", Token: "t", Device: "d-1", Name: "n"}
	if err := d.Connect(was); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(string(d), 0o700) })
	next := was
	next.Token = "t2"
	got, err := d.LogIn("d-1", func() (Account, error) { return next, os.Chmod(string(d), 0o500) })
	if !errors.Is(err, ErrNotKept) || got.Token != "t2" {
		t.Errorf("%+v %v", got, err)
	}
	if now, _, _ := d.Account(); now != was {
		t.Errorf("있던 연결이 달라졌다: %+v", now)
	}
}

// 0.28 전이 쓴 연결 파일에는 계정이 없고, 그 버전도 새 파일을 읽는다.
func TestAccount_계정이_없는_파일(t *testing.T) {
	testtier.Heavy(t, "파일")
	d := In(t.TempDir())
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.account(), []byte(`{"url":"https://mem.example.com","token":"t","device":"d-1","name":"n","connectedAt":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a, ok, err := d.Account(); !ok || err != nil || a.User != "" || a.Device != "d-1" {
		t.Errorf("%+v %v %v", a, ok, err)
	}
}

// 307은 본문까지 다시 보낸다: 따라가면 코드와 검증값이 다른 곳으로 간다.
func TestLogin_토큰_요청은_리디렉션을_따르지_않는다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(elsewhere.Close)
	l := listen(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/oauth/token", http.StatusTemporaryRedirect)
	}, "")
	if _, err := l.Redeem(t.Context(), "omc_c"); !errors.Is(err, ErrLoginRefused) || reached.Load() != 0 {
		t.Errorf("%v, 다른 서버가 받은 수 %d", err, reached.Load())
	}
}

func TestDiscover_리디렉션을_따르지_않는다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(elsewhere.Close)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(ts.Close)
	if _, err := (Client{URL: ts.URL}).Discover(t.Context()); !errors.Is(err, ErrNotServer) || reached.Load() != 0 {
		t.Errorf("%v, 다른 서버가 받은 수 %d", err, reached.Load())
	}
}

func TestLogIn_폴더를_잠근_채로_코드를_쓴다(t *testing.T) {
	testtier.Heavy(t, "파일 잠금")
	old := LoginLockWait
	LoginLockWait = 50 * time.Millisecond
	t.Cleanup(func() { LoginLockWait = old })
	d := In(t.TempDir())
	a := Account{URL: "https://mem.example.com", Token: "t", Device: "d-1", Name: "n"}
	if err := d.Connect(a); err != nil {
		t.Fatal(err)
	}
	unlock, err := d.lock(0)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	redeem := func() (Account, error) { called = true; return a, nil }
	if _, err := d.LogIn("d-1", redeem); !errors.Is(err, ErrBusy) || called {
		t.Errorf("잠긴 폴더: %v (코드를 썼나 %v)", err, called)
	}
	unlock()
	if _, err := d.LogIn("d-1", func() (Account, error) {
		if unlock, err := d.lock(0); !errors.Is(err, ErrBusy) {
			t.Errorf("코드를 쓰는 동안 잠기지 않았다: %v", err)
			unlock()
		}
		return a, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnswer_Name(t *testing.T) {
	for in, want := range map[string]string{"server_error": "server_error", "": "", "Bad Words": "", strings.Repeat("a", 41): ""} {
		if got := (Answer{Error: in}).Name(); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
