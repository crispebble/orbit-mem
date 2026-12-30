package server

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

// 이 파일의 시험은 비밀번호 해시를 늘 실제 값(argon2id 19MiB, 2회)으로 잰다. derive를 바꾸는 시험도 실제 계산을 감싸
// 세거나 붙잡을 뿐이다.

const (
	goodPassword  = "맞는 비밀번호 열다섯 글자 넘게"
	wrongPassword = "틀린 비밀번호 열다섯 글자 넘게"
)

// somewhere gives a new address at each call, so that a test of one account does not meet the limit of an address.
var addresses atomic.Int64

func somewhere() string { return fmt.Sprintf("192.0.2.%d", addresses.Add(1)) }

func passwordCode(t *testing.T, a *Accounts, user string) string {
	t.Helper()
	code, _, err := a.NewPasswordCode(user)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// userWith is an account called name whose password is password.
func userWith(t *testing.T, a *Accounts, name, password string) User {
	t.Helper()
	u := addUser(t, a, name)
	if err := a.SetPassword(passwordCode(t, a, u.ID), password, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	return u
}

func login(t *testing.T, a *Accounts, name, password string) User {
	t.Helper()
	u, err := a.Login(name, password, somewhere())
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func session(t *testing.T, a *Accounts, name, password string) string {
	t.Helper()
	token, _, err := a.StartSession(login(t, a, name, password))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func lower(t *testing.T, a *Accounts, u User, d Device) {
	t.Helper()
	if err := a.SetAccess(u.ID, d.ID, AccessRead); err != nil {
		t.Fatal(err)
	}
}

func deviceOf(t *testing.T, a *Accounts, u User, name string) Device {
	t.Helper()
	_, d := connect(t, a, u.ID, name)
	return d
}

func readOnly(t *testing.T, a *Accounts, u User, name string) Device {
	t.Helper()
	d := deviceOf(t, a, u, name)
	lower(t, a, u, d)
	return d
}

// connection is what is kept of d now: its access, or "끊음".
func connection(t *testing.T, a *Accounts, u User, d Device) string {
	t.Helper()
	ds, err := a.Devices(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range ds {
		if x.ID == d.ID && x.RevokedAt != 0 {
			return "끊음"
		}
		if x.ID == d.ID {
			return string(x.Access)
		}
	}
	return "없음"
}

// fail makes n wrong logins of name.
func fail(t *testing.T, a *Accounts, name string, n int) {
	t.Helper()
	for range n {
		if _, err := a.Login(name, wrongPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
			t.Fatalf("틀린 로그인: %v", err)
		}
	}
}

// countHashes counts the password hashes a computes from now on.
func countHashes(a *Accounts) *atomic.Int64 {
	var n atomic.Int64
	real := a.hashes.derive
	a.hashes.derive = func(password, salt []byte) []byte { n.Add(1); return real(password, salt) }
	return &n
}

// holdHash makes the next hash of a wait before it is computed: held ends when it waits, and let lets it go on.
func holdHash(a *Accounts) (held <-chan struct{}, let func()) {
	in, out := make(chan struct{}), make(chan struct{})
	real := a.hashes.derive
	var first atomic.Bool
	a.hashes.derive = func(password, salt []byte) []byte {
		if first.CompareAndSwap(false, true) { // sync.Once는 붙잡는 동안 다른 해시까지 세운다
			close(in)
			<-out
		}
		return real(password, salt)
	}
	return in, func() { close(out) }
}

func count(t *testing.T, a *Accounts, query string, args ...any) (n int) {
	t.Helper()
	if err := a.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSetPassword_코드로_정한_비밀번호로_로그인한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "Min", goodPassword)
	for _, name := range []string{"Min", " mIN "} {
		if got, err := a.Login(name, goodPassword, somewhere()); err != nil || got.ID != u.ID || got.Space != u.Space {
			t.Errorf("%q: %+v %v", name, got, err)
		}
	}
	// 새로 정하면 앞의 것은 통하지 않는다
	if err := a.SetPassword(passwordCode(t, a, u.ID), "새로 정한 비밀번호 열다섯 글자", somewhere(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Login("Min", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Errorf("앞의 비밀번호: %v", err)
	}
	login(t, a, "Min", "새로 정한 비밀번호 열다섯 글자")
}

func TestSetPassword_코드는_정한_시간_동안_한_번만_쓴다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	set := func(code, password string) error { return a.SetPassword(code, password, somewhere(), false) }
	code, until, err := a.NewPasswordCode(u.ID)
	if err != nil || !until.Equal(c.t.Add(24*time.Hour)) { // 비밀번호를 정한 적이 없는 계정: 받은 사람이 그날 안에 열면 된다
		t.Fatalf("%v %v", until, err)
	}
	// 규칙에 맞지 않는 비밀번호는 코드를 쓰지 않는다
	if err := set(code, "짧다"); !errors.Is(err, ErrBadPassword) {
		t.Errorf("짧은 비밀번호: %v", err)
	}
	c.t = until.Add(-time.Millisecond)
	if err := set(" "+strings.ToLower(strings.ReplaceAll(code, "-", " ")), goodPassword); err != nil { // 사람이 옮겨 적은 꼴
		t.Errorf("끝나기 바로 전: %v", err)
	}
	if err := set(code, wrongPassword); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("두 번째: %v", err)
	}
	late, until, err := a.NewPasswordCode(u.ID)
	if err != nil || !until.Equal(c.t.Add(30*time.Minute)) { // 이미 쓰는 계정의 비밀번호를 바꾸는 코드
		t.Fatalf("%v %v", until, err)
	}
	c.t = until
	if err := set(late, wrongPassword); !errors.Is(err, ErrBadPasswordCode) { // 새 코드가 지난 코드를 지우기 전에 본다
		t.Errorf("30분 뒤: %v", err)
	}
	old := passwordCode(t, a, addUser(t, a, "민").ID)
	// 새 코드를 만들면 앞의 것은 끝나고, 다른 계정의 것은 남는다
	before, after := passwordCode(t, a, u.ID), passwordCode(t, a, u.ID)
	if err := set(before, wrongPassword); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("앞의 코드: %v", err)
	}
	for name, code := range map[string]string{"새 코드": after, "다른 계정의 코드": old} {
		if err := set(code, goodPassword); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// 연결 코드와 비밀번호 코드는 서로 통하지 않는다
	if err := set(newCode(t, a, u.ID), wrongPassword); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("연결 코드: %v", err)
	}
	if _, _, err := a.Connect(passwordCode(t, a, u.ID), "기기"); !errors.Is(err, ErrBadCode) {
		t.Errorf("비밀번호 코드로 연결: %v", err)
	}
	if err := set("", wrongPassword); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("빈 코드: %v", err)
	}
	login(t, a, "하영", goodPassword)
}

func TestSetPassword_해시를_재는_동안_끝난_코드는_쓰지_못한다(t *testing.T) {
	for what, end := range map[string]func(a *Accounts, c *clock, u User) error{
		"30분이 지남":  func(_ *Accounts, c *clock, _ User) error { c.t = c.t.Add(30 * time.Minute); return nil },
		"새 코드를 만듦": func(a *Accounts, _ *clock, u User) error { _, _, err := a.NewPasswordCode(u.ID); return err },
		"계정을 멈춤":   func(a *Accounts, _ *clock, u User) error { return a.SetDisabled(u.ID, true) },
	} {
		t.Run(what, func(t *testing.T) {
			a, c, _ := newAccounts(t)
			addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
			u := userWith(t, a, "하영", goodPassword)
			code := passwordCode(t, a, u.ID)
			held, let := holdHash(a)
			got := make(chan error, 1)
			go func() { got <- a.SetPassword(code, wrongPassword, somewhere(), true) }()
			<-held
			if err := end(a, c, u); err != nil {
				t.Error(err)
			}
			let()
			if err := <-got; !errors.Is(err, ErrBadPasswordCode) {
				t.Errorf("%v", err)
			}
			if err := a.SetDisabled(u.ID, false); err != nil {
				t.Fatal(err)
			}
			login(t, a, "하영", goodPassword) // 앞의 비밀번호가 그대로다
		})
	}
}

func TestSetPassword_같은_코드를_함께_써도_한_번만_된다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	for round := range 5 {
		code := passwordCode(t, a, u.ID)
		// 둘 다 코드를 확인한 뒤 해시를 재는 곳에서 만난다: 뒤에 쓰는 쪽도 앞의 확인은 지났다
		real := a.hashes.derive
		var meet sync.WaitGroup
		meet.Add(hashesAtOnce)
		a.hashes.derive = func(password, salt []byte) []byte { meet.Done(); meet.Wait(); return real(password, salt) }
		errs := make([]error, hashesAtOnce)
		password := func(i int) string { return fmt.Sprintf("비밀번호 후보 %d-%d %s", round, i, goodPassword) }
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = a.SetPassword(code, password(i), somewhere(), false) })
		}
		wg.Wait()
		a.hashes.derive = real
		won := slices.Index(errs, nil)
		if won < 0 || !errors.Is(errs[1-won], ErrBadPasswordCode) {
			t.Fatalf("%v", errs)
		}
		login(t, a, "하영", password(won))
		if _, err := a.Login("하영", password(1-won), somewhere()); !errors.Is(err, ErrBadLogin) {
			t.Errorf("진 쪽의 비밀번호가 통한다: %v", err)
		}
	}
}

// mixed is a password of n letters that is not a common one.
func mixed(n int) string { return string([]rune(strings.Repeat("a1b2 가c3d4!", n))[:n]) }

func TestPassword_길이는_맞춘_뒤의_글자로_센다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	hangul := []rune(strings.Repeat("각난닫랄맘밥삿", 20))
	for name, c := range map[string]struct {
		password string
		want     error
	}{
		"7자":           {mixed(7), ErrBadPassword},
		"8자":           {mixed(8), nil},
		"128자":         {mixed(128), nil},
		"129자":         {mixed(129), ErrBadPassword},
		"한글 8자":        {string(hangul[:8]), nil},
		"풀어 쓴 한글 5자":   {norm.NFD.String(string(hangul[:5])), ErrBadPassword}, // 부호로는 15개다
		"풀어 쓴 한글 128자": {norm.NFD.String(string(hangul[:128])), nil},
		"빈 것":          {"", ErrBadPassword},
		"UTF-8 아님":     {mixed(20) + "\xff", ErrBadPassword},
		"아주 긴 것":       {mixed(1 << 20), ErrBadPassword},
	} {
		if err := a.SetPassword(passwordCode(t, a, u.ID), c.password, somewhere(), false); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, 바라는 것 %v", name, err, c.want)
		} else if err == nil {
			login(t, a, "하영", c.password)
		}
	}
}

func TestNewPassword_아이디와_같거나_흔한_것은_받지_않는다(t *testing.T) {
	for _, bad := range []string{
		"12345678", "87654321", "1234567890", "0987654321", "abcdefgh", "HGFEDCBA", "가각갂갃간갅갆갇", // 이어지는 글자
		"aaaaaaaa", "11111111", "        ", "       a", " a1b2   ", "abababab", "12341234", "asdfasdfasdf", "abcabcabca", "1234512345", "qwertyqwerty", // 되풀이
		"11223344", "aabbccdd", "111222333", "44332211", // 같은 수만큼 겹친 이어지는 글자
		"123456789q", "q12345678", "1234567a", "87654321!", "12345679", "abcdefgj", "11223344a", // 하나 덧붙인 것
		"qwerty12345", "1g2w3e4r", "qwerasdf", "asdfqwer", "123qweasd", "147258369", "Jennifer", "jordan23", // 자판의 줄과 이름
		"password", "Password1", "PASSWORD123", "qwerty123", "1q2w3e4r", "qwer1234", "iloveyou", "비밀번호1234", " password ", // 손으로 적은 것
		"ｐａｓｓｗｏｒｄ", norm.NFD.String("비밀번호1234"), // 다른 꼴로 적은 것
		"hayoung.kim", "HAYOUNG.KIM", "ｈａｙｏｕｎｇ.kim", // 아이디
	} {
		if got, err := newPassword("Hayoung.Kim", bad); err != ErrBadPassword || got != "" {
			t.Errorf("%q: %q %v", bad, got, err)
		}
	}
	for _, good := range []string{"hayoung.kim2", "tr0ub4dor", "correct horse correct horse", "x9$kQ2m!x9$kQ2m!", "우리 집 강아지", "aaaaaaab",
		// 규칙이 잡는 꼴과 한 끗 다른 8자
		"k3v9mz2q", "달빛아래서걷다가", "11223355", "11222334", "12345689", "abcdeabc", "a1b2c3d4", "bcd98xyz", "나무나비나팔나라"} {
		if got, err := newPassword("Hayoung.Kim", good); err != nil || got != norm.NFKC.String(good) {
			t.Errorf("%q: %q %v", good, got, err)
		}
	}
	// 목록에 적은 것은 저마다 patterned가 놓치는 것이고, 견주는 꼴 그대로여야 걸린다
	if len(commonPasswords) < 90 {
		t.Errorf("흔한 비밀번호 %d개", len(commonPasswords))
	}
	for p := range commonPasswords {
		if p != nameKey(norm.NFKC.String(p)) || len([]rune(p)) < minPassword || patterned(p) {
			t.Errorf("%q는 목록에 둘 것이 아니다", p)
		}
	}
}

func TestSetPassword_아이디와_같은_비밀번호는_코드를_쓰지_않고_거절한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "Hayoung.Kim")
	code := passwordCode(t, a, u.ID)
	for _, bad := range []string{"hayoung.kim", "12345678"} {
		if err := a.SetPassword(code, bad, somewhere(), false); !errors.Is(err, ErrBadPassword) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// 코드를 모르는 사람에게는 그 계정의 아이디와 같은지 알리지 않는다
	if err := a.SetPassword("AAAAA-AAAAA", "hayoung.kim", somewhere(), false); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("틀린 코드: %v", err)
	}
	if err := a.SetPassword(code, goodPassword, somewhere(), false); err != nil {
		t.Errorf("거절한 비밀번호가 코드를 썼다: %v", err)
	}
}

// 멈출 때 코드를 지우지만, 그러지 못한 줄이 있어도 그 계정의 해시를 재거나 아이디를 알려 주지 않는다.
func TestSetPassword_쓰는_계정의_코드가_아니면_해시를_재지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "Hayoung.Kim")
	code, hashes := passwordCode(t, a, u.ID), countHashes(a)
	for _, state := range []State{StateStopped, StateWaiting} {
		setTo(t, a, u, state)
		for _, password := range []string{goodPassword, "hayoung.kim"} {
			if err := a.SetPassword(code, password, somewhere(), false); !errors.Is(err, ErrBadPasswordCode) {
				t.Errorf("%s: %v", state, err)
			}
		}
	}
	if n := hashes.Load(); n != 0 {
		t.Errorf("잰 해시 %d", n)
	}
	setTo(t, a, u, StateActive)
	if err := a.SetPassword(code, goodPassword, somewhere(), false); err != nil {
		t.Errorf("쓰는 계정: %v", err)
	}
}

// 규칙은 새로 정할 때만 본다. 이미 정한 비밀번호는 지금의 규칙에 맞지 않아도 그대로 통한다.
func TestLogin_지금의_규칙에_맞지_않는_비밀번호도_통한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	for _, old := range []string{"aaaaaaaaaaaaaaa", "하영", "1234567", mixed(200)} {
		salt := make([]byte, saltBytes)
		if _, err := a.db.Exec(`UPDATE users SET password_hash=? WHERE id=?`, phc(salt, argon2Key([]byte(norm.NFKC.String(old)), salt)), u.ID); err != nil {
			t.Fatal(err)
		}
		login(t, a, "하영", old)
	}
}

// 같은 글자를 풀어 보내는 컴퓨터와 모아 보내는 컴퓨터가 있다.
func TestLogin_풀어_쓴_글로_정하고_모아_쓴_글로_로그인한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	nfd, nfc := norm.NFD.String(goodPassword), norm.NFC.String(goodPassword)
	if nfd == nfc {
		t.Fatal("시험의 글이 틀렸다")
	}
	userWith(t, a, "하영", nfd)
	login(t, a, "하영", nfc)
	// 한글 자판의 전각 글자로 정하고 반각으로 넣어도 같은 비밀번호다
	userWith(t, a, "민", "ｐａｓｓｗｏｒｄ－ｉｎ－ｆｕｌｌ－ｗｉｄｔｈ")
	login(t, a, "민", "password-in-full-width")
}

// 이름도 그렇다. 서버의 명령으로 만든 이름과 웹에서 넣은 이름의 꼴이 다를 수 있다.
func TestLogin_이름을_풀어_쓰든_모아_쓰든_같은_계정이다(t *testing.T) {
	for i, name := range []string{"하영", "José", "İnci"} { // İ는 소문자로 바꾸기 전에 모아야 같은 글자가 된다
		nfd, nfc := norm.NFD.String(name), norm.NFC.String(name)
		if nfd == nfc {
			t.Fatal("시험의 글이 틀렸다")
		}
		for made, typed := range map[string]string{nfd: nfc, nfc: nfd} {
			a, _, _ := newAccounts(t)
			u := userWith(t, a, made, goodPassword)
			if got, err := a.Login(typed, goodPassword, somewhere()); err != nil || got.ID != u.ID {
				t.Errorf("%d %+q로 만들고 %+q로 로그인: %+v %v", i, made, typed, got, err)
			}
			if got, err := a.UserNamed(typed); err != nil || got.ID != u.ID {
				t.Errorf("%d %+q로 만들고 %+q로 찾기: %+v %v", i, made, typed, got, err)
			}
			if _, err := a.AddUser(typed); !errors.Is(err, ErrUserExists) {
				t.Errorf("%d %+q로 만들고 %+q로 또 만들기: %v", i, made, typed, err)
			}
			fail(t, a, made, maxFailures-1)
			fail(t, a, typed, 1)
			if _, err := a.Login(made, goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
				t.Errorf("%d 두 꼴의 실패를 따로 셌다: %v", i, err)
			}
		}
	}
}

func TestPassword_표준_꼴의_해시만_남긴다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u, other := userWith(t, a, "하영", goodPassword), userWith(t, a, "민", goodPassword)
	stored := func(u User) (s string) {
		if err := a.db.QueryRow(`SELECT password_hash FROM users WHERE id=?`, u.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	m := regexp.MustCompile(`^\$argon2id\$v=19\$m=19456,t=2,p=1\$([A-Za-z0-9+/]{22})\$([A-Za-z0-9+/]{43})$`).FindStringSubmatch(stored(u))
	if m == nil {
		t.Fatalf("꼴이 다르다: %s", stored(u))
	}
	salt, err := base64.RawStdEncoding.DecodeString(m[1])
	if err != nil || len(salt) != 16 {
		t.Fatal(len(salt), err)
	}
	// 다른 프로그램도 확인할 수 있는 값이다
	if want := base64.RawStdEncoding.EncodeToString(argon2.IDKey([]byte(norm.NFKC.String(goodPassword)), salt, 2, 19456, 1, 32)); m[2] != want {
		t.Error("해시가 적어 둔 값으로 잰 것과 다르다")
	}
	if stored(u) == stored(other) {
		t.Error("같은 비밀번호의 해시가 같다: 소금이 없다")
	}
}

// 로그인이 안 되는 까닭은 무엇으로도 새지 않는다: 답, 해시를 재는 수, 막히는 때가 모두 같다.
func TestLogin_안_되는_까닭을_알리지_않는다(t *testing.T) {
	a, c, _ := newAccounts(t)
	userWith(t, a, "하영", goodPassword)
	stopped := userWith(t, a, "멈춘이", goodPassword)
	if err := a.SetDisabled(stopped.ID, true); err != nil {
		t.Fatal(err)
	}
	addUser(t, a, "아직")
	hashed := countHashes(a)
	for what, try := range map[string]struct{ name, password string }{
		"틀린 비밀번호":       {"하영", wrongPassword},
		"없는 계정":         {"없는이", goodPassword},
		"멈춘 계정":         {"멈춘이", goodPassword},
		"비밀번호가 없는 계정":   {"아직", goodPassword},
		"비밀번호가 없는데 빈 것": {"아직 ", ""},
		"빈 이름":          {"", goodPassword},
		"너무 짧은 비밀번호":    {"하영 ", "짧다"},
	} {
		c.t = c.t.Add(lockTime) // 앞의 것이 센 실패를 지운다
		for n := range maxFailures + 2 {
			before := hashed.Load()
			u, err := a.Login(try.name, try.password, somewhere())
			if err != ErrBadLogin || u != (User{}) {
				t.Errorf("%s %d번째: %+v %v", what, n+1, u, err)
			}
			want := int64(1)
			if n >= maxFailures { // 막힌 동안에는 재지 않는다
				want = 0
			}
			if got := hashed.Load() - before; got != want {
				t.Errorf("%s %d번째: 해시 %d번, 바라는 것 %d", what, n+1, got, want)
			}
		}
	}
}

func TestLogin_다섯_번_틀리면_십오_분_막힌다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	userWith(t, a, "민", goodPassword)
	fail(t, a, "하영", maxFailures-1)
	login(t, a, "하영", goodPassword) // 맞으면 센 것을 지운다
	list := session(t, a, "하영", goodPassword)
	fail(t, a, "하영", maxFailures-1)
	reader := readOnly(t, a, u, "읽기 기기")
	raise := func(password string) error {
		return a.ChangeAccess(list, reader.ID, AccessWrite, password, somewhere())
	}
	if err := raise(wrongPassword); !errors.Is(err, ErrBadLogin) { // 권한을 올릴 때 틀린 것도 같은 표에 센다
		t.Fatal(err)
	}
	locked := c.t
	refused := func(when string) {
		t.Helper()
		if _, err := a.Login("하영", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s 로그인: %v", when, err)
		}
		if err := raise(goodPassword); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s 권한 올리기: %v", when, err)
		}
	}
	refused("막힌 직후")
	login(t, a, "민", goodPassword) // 다른 계정은 그대로다
	c.t = locked.Add(lockTime - time.Millisecond)
	refused("끝나기 바로 전") // 막힌 동안의 시도가 기간을 늘리지도 않는다
	c.t = locked.Add(lockTime)
	fail(t, a, "하영", maxFailures-1) // 다시 처음부터 센다
	login(t, a, "하영", goodPassword)
}

func TestLogin_오래된_실패는_세지_않고_지운다(t *testing.T) {
	a, c, _ := newAccounts(t)
	userWith(t, a, "하영", goodPassword)
	fail(t, a, "없는이", 1)
	fail(t, a, "하영", maxFailures-1)
	c.t = c.t.Add(lockTime)
	fail(t, a, "하영", 1)
	if n := count(t, a, `SELECT COUNT(*) FROM login_failures`); n != 1 {
		t.Errorf("남은 줄 %d", n)
	}
	login(t, a, "하영", goodPassword)
}

// 함께 보낸 추측도 하나씩 판정한다: 다섯 번째 뒤에는 맞는 것도 통하지 않고, 기다리던 것은 해시도 재지 않는다.
func TestLogin_틀린_비밀번호를_함께_보내도_다섯_번_뒤에_막힌다(t *testing.T) {
	a, _, _ := newAccounts(t)
	for _, name := range []string{"하영", "없는이"} {
		if name == "하영" {
			userWith(t, a, name, goodPassword)
		}
		hashed := countHashes(a)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 10 {
			wg.Go(func() {
				<-start
				if _, err := a.Login(name, wrongPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
					t.Error(err)
				}
			})
		}
		close(start)
		wg.Wait()
		if n := hashed.Load(); n < maxFailures || n >= maxFailures+hashesAtOnce {
			t.Errorf("%s: 해시 %d번", name, n)
		}
		if _, err := a.Login(name, goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s: 막히지 않았다: %v", name, err)
		}
		if n := count(t, a, `SELECT count FROM login_failures WHERE name_key=?`, hashOf(name)); n != maxFailures {
			t.Errorf("%s: 센 실패 %d", name, n)
		}
	}
}

// 맞는 비밀번호라도 해시를 재는 동안 계정이 막히거나 멈추거나 비밀번호가 바뀌면 로그인되지 않는다.
func TestLogin_해시를_재는_동안_바뀐_것을_따른다(t *testing.T) {
	for what, change := range map[string]func(t *testing.T, a *Accounts, u User){
		"다섯 번째로 틀림": func(t *testing.T, a *Accounts, u User) { fail(t, a, u.Name, 1) },
		"계정을 멈춤": func(t *testing.T, a *Accounts, u User) {
			if err := a.SetDisabled(u.ID, true); err != nil {
				t.Error(err)
			}
		},
		"비밀번호를 새로 정함": func(t *testing.T, a *Accounts, u User) {
			if err := a.SetPassword(passwordCode(t, a, u.ID), wrongPassword, somewhere(), false); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(what, func(t *testing.T) {
			a, _, _ := newAccounts(t)
			addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
			u := userWith(t, a, "하영", goodPassword)
			fail(t, a, "하영", maxFailures-1)
			held, let := holdHash(a)
			got := make(chan error, 1)
			go func() { _, err := a.Login("하영", goodPassword, somewhere()); got <- err }()
			<-held
			change(t, a, u)
			let()
			if err := <-got; !errors.Is(err, ErrBadLogin) {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestLogin_한_주소는_일_분에_열_번까지다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	list, reader, own := session(t, a, "하영", goodPassword), readOnly(t, a, u, "읽기 기기"), readOnly(t, a, u, "다른 기기")
	raise := func(d Device, password, address string) error {
		return a.ChangeAccess(list, d.ID, AccessWrite, password, address)
	}
	c.t = c.t.Add(time.Minute)
	code := passwordCode(t, a, u.ID)
	const here = "203.0.113.9"
	for n := range 10 { // 로그인, 권한 올리기, 비밀번호 코드가 한 몫을 나눠 쓴다
		var err error
		switch n % 3 {
		case 0:
			_, err = a.Login(fmt.Sprint("이름", n), wrongPassword, here)
		case 1:
			err = raise(own, goodPassword, here)
			lower(t, a, u, own)
		case 2:
			err = a.SetPassword("AAAAA-AAAAA", goodPassword, here, false)
		}
		if errors.Is(err, ErrTooMany) {
			t.Errorf("%d번째: %v", n+1, err)
		}
	}
	hashed := countHashes(a)
	if _, err := a.Login("하영", goodPassword, here); !errors.Is(err, ErrTooMany) {
		t.Errorf("11번째 로그인: %v", err)
	}
	if err := raise(reader, goodPassword, here); !errors.Is(err, ErrTooMany) {
		t.Errorf("11번째 권한 올리기: %v", err)
	}
	if err := a.ChangeAccess(list, reader.ID, AccessRead, "", here); err != nil { // 비밀번호를 보지 않으니 제한도 없다
		t.Errorf("그대로 두기: %v", err)
	}
	if err := a.SetPassword(code, goodPassword, here, false); !errors.Is(err, ErrTooMany) {
		t.Errorf("11번째 코드: %v", err)
	}
	if hashed.Load() != 0 {
		t.Error("거절한 시도의 해시를 쟀다")
	}
	if n := count(t, a, `SELECT COUNT(*) FROM login_failures WHERE name_key=?`, hashOf("하영")); n != 0 {
		t.Error("거절한 시도를 계정의 실패로 셌다")
	}
	login(t, a, "하영", goodPassword) // 다른 주소
	c.t = c.t.Add(time.Minute)
	if _, err := a.Login("하영", goodPassword, here); err != nil {
		t.Errorf("1분 뒤: %v", err)
	}
	if err := a.SetPassword(code, goodPassword, here, false); err != nil {
		t.Errorf("거절된 코드가 쓰였다: %v", err)
	}
}

func TestPassword_해시는_한_번에_둘까지만_잰다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	real := a.hashes.derive
	var now, most atomic.Int64
	a.hashes.derive = func(password, salt []byte) []byte {
		if n := now.Add(1); n > most.Load() {
			most.Store(n)
		}
		defer now.Add(-1)
		return real(password, salt)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { login(t, a, "하영", goodPassword) })
	}
	wg.Wait()
	if n := most.Load(); n > 2 {
		t.Errorf("한 번에 %d개", n)
	}
	a.hashes.derive = real
	// 자리가 나지 않으면 기다리다 그만두고, 아무것도 세거나 쓰지 않는다
	if a.hashes.wait != 5*time.Second {
		t.Errorf("기다리는 시간 %v", a.hashes.wait)
	}
	a.hashes.wait = 10 * time.Millisecond
	code := passwordCode(t, a, u.ID)
	for range hashesAtOnce {
		a.hashes.slots <- struct{}{}
	}
	if _, err := a.Login("하영", wrongPassword, somewhere()); !errors.Is(err, ErrBusy) {
		t.Errorf("로그인: %v", err)
	}
	if err := a.SetPassword(code, goodPassword, somewhere(), false); !errors.Is(err, ErrBusy) {
		t.Errorf("비밀번호 정하기: %v", err)
	}
	for range hashesAtOnce {
		<-a.hashes.slots
	}
	if n := count(t, a, `SELECT COUNT(*) FROM login_failures`); n != 0 {
		t.Errorf("센 실패 %d", n)
	}
	if err := a.SetPassword(code, goodPassword, somewhere(), false); err != nil {
		t.Errorf("자리가 난 뒤: %v", err)
	}
}

// 판정을 기다리는 시도가 자리를 놓으면, 기다리던 추측이 앞의 실패가 세어지기 전에 해시를 잰다.
func TestLogin_판정이_끝날_때까지_해시_자리를_쥐고_있다(t *testing.T) {
	a, _, dir := newAccounts(t)
	userWith(t, a, "하영", goodPassword)
	b, err := OpenAccounts(dir) // 쓰기 잠금을 쥐고 있을 다른 연결
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	real := a.hashes.derive
	var hashed atomic.Int64
	waiting, let := make(chan struct{}, 10), make(chan struct{})
	a.hashes.derive = func(password, salt []byte) []byte {
		waiting <- struct{}{}
		<-let
		defer hashed.Add(1)
		return real(password, salt)
	}
	var wg sync.WaitGroup
	for range hashesAtOnce {
		wg.Go(func() {
			if _, err := a.Login("하영", wrongPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
				t.Error(err)
			}
		})
	}
	for range hashesAtOnce {
		<-waiting
	}
	if err := b.inTx(func(*sql.Tx) error { // 시작할 때 쓰기 잠금을 얻는다: 이 동안 a는 판정하지 못한다
		close(let)
		for deadline := time.Now().Add(10 * time.Second); hashed.Load() < hashesAtOnce && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		a.hashes.wait = 100 * time.Millisecond
		if _, err := a.Login("하영", wrongPassword, somewhere()); !errors.Is(err, ErrBusy) {
			t.Errorf("앞의 판정을 기다리지 않았다: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if n := hashed.Load(); n != hashesAtOnce {
		t.Errorf("해시 %d번", n)
	}
}

func TestSetPassword_웹_로그인과_대기가_풀리고_연결은_고른_대로다(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprint("모두 끊기 ", all), func(t *testing.T) {
			a, _, _ := newAccounts(t)
			u, other := userWith(t, a, "하영", goodPassword), userWith(t, a, "민", goodPassword)
			t1, _ := connect(t, a, u.ID, "노트북")
			t2, _ := connect(t, a, u.ID, "데스크톱")
			t3, _ := connect(t, a, other.ID, "노트북")
			id, err := a.Authenticate(t1)
			if err != nil {
				t.Fatal(err)
			}
			byDevice, _, err := a.CodeFrom(id, AccessWrite)
			if err != nil {
				t.Fatal(err)
			}
			byServer, theirs := newCode(t, a, u.ID), newCode(t, a, other.ID)
			for _, x := range []User{u, other} {
				if _, err := a.db.Exec(`INSERT INTO auth_codes(code_hash, user_id, client, redirect_uri, challenge, access, name, expires_at) VALUES(?,?,'','','','write','앱',?)`,
					"hash of "+x.ID, x.ID, a.Now().Add(time.Minute).UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			list, theirList := session(t, a, "하영", goodPassword), session(t, a, "민", goodPassword)
			consent, _, err := a.StartConsent(login(t, a, "하영", goodPassword), "요청")
			if err != nil {
				t.Fatal(err)
			}
			earlier := login(t, a, "하영", goodPassword)
			fail(t, a, "하영", maxFailures)
			fail(t, a, "민", maxFailures)

			if err := a.SetPassword(passwordCode(t, a, u.ID), "새로 정한 비밀번호 열다섯 글자", somewhere(), all); err != nil {
				t.Fatal(err)
			}
			login(t, a, "하영", "새로 정한 비밀번호 열다섯 글자")
			if _, err := a.Session(list); !errors.Is(err, ErrNoSession) {
				t.Errorf("전의 웹 로그인: %v", err)
			}
			if err := a.TakeConsent(consent, "요청", func(*sql.Tx, User) error { return nil }); !errors.Is(err, ErrNoSession) {
				t.Errorf("전의 허락 로그인: %v", err)
			}
			// 앞의 비밀번호로 확인을 마친 로그인도 이제 웹 로그인을 만들지 못한다
			if _, _, err := a.StartSession(earlier); !errors.Is(err, ErrBadLogin) {
				t.Errorf("앞의 비밀번호로 웹 로그인: %v", err)
			}
			if _, _, err := a.StartConsent(earlier, "요청"); !errors.Is(err, ErrBadLogin) {
				t.Errorf("앞의 비밀번호로 허락 로그인: %v", err)
			}
			var want error
			if all {
				want = ErrUnauthorized
			}
			for _, token := range []string{t1, t2} {
				if _, err := a.Authenticate(token); !errors.Is(err, want) {
					t.Errorf("연결: %v, 바라는 것 %v", err, want)
				}
			}
			if all {
				want = ErrBadCode
			}
			for name, code := range map[string]string{"기기가 만든 코드": byDevice, "명령이 만든 코드": byServer} {
				if _, _, err := a.Connect(code, "새 기기"); !errors.Is(err, want) {
					t.Errorf("%s: %v, 바라는 것 %v", name, err, want)
				}
			}
			// 허락 코드는 아직 연결이 아니고 앞의 비밀번호로 한 로그인에서 나왔다: 무엇을 고르든 남지 않는다
			if n := count(t, a, `SELECT COUNT(*) FROM auth_codes WHERE user_id=?`, u.ID); n != 0 {
				t.Errorf("허락 코드 %d", n)
			}
			ended := 0
			if all {
				ended = 2
			}
			if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE user_id=? AND what='device.revoked'`, u.ID); n != ended {
				t.Errorf("끊은 기록 %d", n)
			}
			// 다른 계정은 그대로다
			if _, err := a.Session(theirList); err != nil {
				t.Errorf("다른 계정의 웹 로그인: %v", err)
			}
			if _, err := a.Authenticate(t3); err != nil {
				t.Errorf("다른 계정의 연결: %v", err)
			}
			if _, _, err := a.Connect(theirs, "새 기기"); err != nil {
				t.Errorf("다른 계정의 코드: %v", err)
			}
			if n := count(t, a, `SELECT COUNT(*) FROM auth_codes WHERE user_id=?`, other.ID); n != 1 {
				t.Errorf("다른 계정의 허락 코드 %d", n)
			}
			if _, err := a.Login("민", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
				t.Errorf("다른 계정의 대기가 풀렸다: %v", err)
			}
		})
	}
}

// 도중에 실패하면 코드도, 앞의 비밀번호도, 웹 로그인도, 연결도 그대로다.
func TestSetPassword_도중에_실패하면_아무것도_바뀌지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	connect(t, a, u.ID, "노트북")
	session(t, a, "하영", goodPassword)
	code := passwordCode(t, a, u.ID)
	if _, err := a.db.Exec(`CREATE TRIGGER stop BEFORE INSERT ON audit WHEN NEW.what='password.set' BEGIN SELECT RAISE(ABORT, 'stop'); END`); err != nil {
		t.Fatal(err)
	}
	before := rowsOf(t, a.db, nil)
	if err := a.SetPassword(code, wrongPassword, somewhere(), true); err == nil {
		t.Fatal("실패하지 않았다")
	}
	sameRows(t, "도중에 실패", before, rowsOf(t, a.db, nil))
	if _, err := a.db.Exec(`DROP TRIGGER stop`); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPassword(code, wrongPassword, somewhere(), true); err != nil {
		t.Errorf("다시: %v", err)
	}
}

func TestSession_열두_시간_남고_로그아웃하면_끝난다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	token, until, err := a.StartSession(login(t, a, "하영", goodPassword))
	if err != nil || !until.Equal(c.t.Add(12*time.Hour)) {
		t.Fatal(until, err)
	}
	again := session(t, a, "하영", goodPassword)
	if again == token {
		t.Error("로그인마다 새 토큰이어야 한다")
	}
	if got, err := a.Session(token); err != nil || got.ID != u.ID {
		t.Errorf("%+v %v", got, err)
	}
	for _, bad := range []string{"", token + "x", hashOf(token), strings.TrimPrefix(token, sessionPrefix)} {
		if _, err := a.Session(bad); !errors.Is(err, ErrNoSession) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := a.Authenticate(token); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("웹 로그인이 기기로 통한다: %v", err)
	}
	if err := a.EndSession(again); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Session(again); !errors.Is(err, ErrNoSession) {
		t.Errorf("로그아웃한 뒤: %v", err)
	}
	c.t = until.Add(-time.Millisecond)
	if _, err := a.Session(token); err != nil {
		t.Errorf("끝나기 바로 전: %v", err)
	}
	c.t = until
	if _, err := a.Session(token); !errors.Is(err, ErrNoSession) {
		t.Errorf("12시간 뒤: %v", err)
	}
	session(t, a, "하영", goodPassword)
	if n := count(t, a, `SELECT COUNT(*) FROM web_sessions`); n != 1 {
		t.Errorf("끝난 웹 로그인이 남았다: %d", n)
	}
}

func TestSession_비밀번호를_확인하지_않은_계정으로는_시작하지_못한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	userWith(t, a, "하영", goodPassword)
	addUser(t, a, "아직")
	for _, name := range []string{"하영", "아직"} {
		u, err := a.UserNamed(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.StartSession(u); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s 웹 로그인: %v", name, err)
		}
		if _, _, err := a.StartConsent(u, "요청"); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s 허락 로그인: %v", name, err)
		}
	}
	if n := count(t, a, `SELECT COUNT(*) FROM web_sessions`); n != 0 {
		t.Errorf("웹 로그인 %d", n)
	}
}

func TestChangeAccess_올릴_때만_비밀번호를_본다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	list, d := session(t, a, "하영", goodPassword), readOnly(t, a, u, "노트북")
	hashed := countHashes(a)
	change := func(access Access, password string, want error, after string) {
		t.Helper()
		if err := a.ChangeAccess(list, d.ID, access, password, somewhere()); !errors.Is(err, want) {
			t.Errorf("%s로: %v, 바라는 것 %v", access, err, want)
		}
		if got := connection(t, a, u, d); got != after {
			t.Errorf("%s로 바꾼 뒤 %s, 바라는 것 %s", access, got, after)
		}
	}
	change(AccessRead, "", nil, "read")
	if hashed.Load() != 0 {
		t.Error("올리지 않는데 비밀번호를 쟀다")
	}
	change(AccessWrite, "", ErrBadLogin, "read")
	change(AccessWrite, wrongPassword, ErrBadLogin, "read")
	if n := count(t, a, `SELECT count FROM login_failures WHERE name_key=?`, hashOf("하영")); n != 2 {
		t.Errorf("센 실패 %d", n)
	}
	change(AccessWrite, goodPassword, nil, "write")
	hashed.Store(0)
	change(AccessWrite, "", nil, "write")
	change(AccessRead, "", nil, "read")
	change("admin", goodPassword, ErrBadAccess, "read")
	if hashed.Load() != 0 {
		t.Error("올리지 않는데 비밀번호를 쟀다")
	}
	// 낮추면 그 연결이 만든 코드도 끝난다: 명령으로 바꿀 때와 같은 일을 한다
	token, w := connect(t, a, u.ID, "쓰는 기기")
	id, err := a.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := a.CodeFrom(id, AccessWrite)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ChangeAccess(list, w.ID, AccessRead, "", somewhere()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Connect(code, "몰래"); !errors.Is(err, ErrBadCode) {
		t.Errorf("낮춘 연결의 코드: %v", err)
	}
}

func TestEndConnection_고른_연결만_끊는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	list := session(t, a, "하영", goodPassword)
	token, d := connect(t, a, u.ID, "노트북")
	other := deviceOf(t, a, u, "데스크톱")
	if err := a.EndConnection(list, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authenticate(token); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("끊은 연결: %v", err)
	}
	if got := connection(t, a, u, other); got != "write" {
		t.Errorf("다른 연결 %s", got)
	}
	if err := a.EndConnection(list, d.ID); !errors.Is(err, ErrNoDevice) {
		t.Errorf("이미 끊은 연결: %v", err)
	}
	if err := a.ChangeAccess(list, d.ID, AccessWrite, goodPassword, somewhere()); !errors.Is(err, ErrNoDevice) {
		t.Errorf("끊은 연결의 권한: %v", err)
	}
}

func TestList_다른_계정의_연결과_통하지_않는_로그인으로는_바꾸지_못한다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	userWith(t, a, "민", goodPassword)
	writer, reader := deviceOf(t, a, u, "쓰는 기기"), readOnly(t, a, u, "읽기 기기")
	mine, theirs, over := session(t, a, "하영", goodPassword), session(t, a, "민", goodPassword), session(t, a, "하영", goodPassword)
	consent, _, err := a.StartConsent(login(t, a, "하영", goodPassword), "요청")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.EndSession(over); err != nil {
		t.Fatal(err)
	}
	hashed := countHashes(a)
	refused := func(what, token string, want error) {
		t.Helper()
		for how, err := range map[string]error{
			"올리기": a.ChangeAccess(token, reader.ID, AccessWrite, goodPassword, somewhere()),
			"낮추기": a.ChangeAccess(token, writer.ID, AccessRead, "", somewhere()),
			"끊기":  a.EndConnection(token, writer.ID),
		} {
			if !errors.Is(err, want) {
				t.Errorf("%s %s: %v, 바라는 것 %v", what, how, err, want)
			}
		}
		if w, r := connection(t, a, u, writer), connection(t, a, u, reader); w != "write" || r != "read" {
			t.Errorf("%s: 바뀌었다 %s %s", what, w, r)
		}
	}
	refused("다른 계정", theirs, ErrNoDevice)
	refused("허락 로그인", consent, ErrNoSession)
	refused("로그아웃한 것", over, ErrNoSession)
	refused("빈 토큰", "", ErrNoSession)
	c.t = c.t.Add(listLife)
	refused("12시간 뒤", mine, ErrNoSession)
	if hashed.Load() != 0 {
		t.Error("바꿀 수 없는 것에 비밀번호를 쟀다")
	}
}

func TestChangeAccess_비밀번호를_재는_동안_바뀐_것을_따른다(t *testing.T) {
	for what, c := range map[string]struct {
		change func(a *Accounts, u User, list string, d Device) error
		want   error
		after  string
	}{
		"로그아웃": {func(a *Accounts, _ User, list string, _ Device) error { return a.EndSession(list) }, ErrNoSession, "read"},
		"비밀번호를 새로 정함": {func(a *Accounts, u User, _ string, _ Device) error {
			code, _, err := a.NewPasswordCode(u.ID)
			return errors.Join(err, a.SetPassword(code, wrongPassword, somewhere(), false))
		}, ErrBadLogin, "read"},
		"계정을 멈춤":  {func(a *Accounts, u User, _ string, _ Device) error { return a.SetDisabled(u.ID, true) }, ErrBadLogin, "read"},
		"연결을 끊음":  {func(a *Accounts, u User, _ string, d Device) error { return a.Revoke(u.ID, d.ID) }, ErrNoDevice, "끊음"},
		"바뀐 것 없음": {func(*Accounts, User, string, Device) error { return nil }, nil, "write"},
	} {
		t.Run(what, func(t *testing.T) {
			a, _, _ := newAccounts(t)
			addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
			u := userWith(t, a, "하영", goodPassword)
			list, d := session(t, a, "하영", goodPassword), readOnly(t, a, u, "노트북")
			held, let := holdHash(a)
			got := make(chan error, 1)
			go func() { got <- a.ChangeAccess(list, d.ID, AccessWrite, goodPassword, somewhere()) }()
			select {
			case <-held:
			case err := <-got:
				t.Fatalf("비밀번호를 재지 않았다: %v", err)
			}
			if err := c.change(a, u, list, d); err != nil {
				t.Error(err)
			}
			let()
			if err := <-got; !errors.Is(err, c.want) {
				t.Errorf("%v, 바라는 것 %v", err, c.want)
			}
			if now := connection(t, a, u, d); now != c.after {
				t.Errorf("바뀐 뒤 %s, 바라는 것 %s", now, c.after)
			}
		})
	}
}

// 앞서 볼 때는 올리는 것이 아니어서 비밀번호를 보지 않았는데, 바꿀 때는 올리는 것이 되어 있다.
func TestChangeAccess_확인하지_않은_비밀번호로는_올리지_못한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	list, d := session(t, a, "하영", goodPassword), readOnly(t, a, u, "노트북")
	checked := login(t, a, "하영", goodPassword).checked
	for what, c := range map[string]string{"보지 않음": "", "다른 비밀번호": hashOf("다른 해시")} {
		if err := a.changeAccess(list, d.ID, AccessWrite, c); !errors.Is(err, ErrBadLogin) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := connection(t, a, u, d); got != "read" {
		t.Errorf("올라갔다: %s", got)
	}
	if err := a.changeAccess(list, d.ID, AccessWrite, checked); err != nil || connection(t, a, u, d) != "write" {
		t.Errorf("확인한 비밀번호: %v", err)
	}
}

func TestConsent_요청_하나에_한_번만_통하고_웹_로그인과_섞이지_않는다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	start := func(request string) (string, time.Time) {
		t.Helper()
		token, until, err := a.StartConsent(login(t, a, "하영", goodPassword), request)
		if err != nil {
			t.Fatal(err)
		}
		return token, until
	}
	granted := 0
	take := func(token, request string) error {
		return a.TakeConsent(token, request, func(_ *sql.Tx, got User) error {
			if got.ID != u.ID {
				t.Errorf("허락한 계정 %+v", got)
			}
			granted++
			return nil
		})
	}
	token, until := start("요청 하나")
	if !until.Equal(c.t.Add(10 * time.Minute)) {
		t.Error(until)
	}
	list := session(t, a, "하영", goodPassword)
	if _, err := a.Session(token); !errors.Is(err, ErrNoSession) {
		t.Errorf("허락 로그인이 목록을 연다: %v", err)
	}
	for what, x := range map[string][2]string{"다른 요청": {token, "요청 둘"}, "빈 요청": {token, ""},
		"목록 로그인": {list, "요청 하나"}, "목록 로그인과 빈 요청": {list, ""}, "없는 토큰": {token + "x", "요청 하나"}} {
		if err := take(x[0], x[1]); !errors.Is(err, ErrNoSession) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// 요청이 같아도 용도가 다르면 통하지 않는다
	purpose := func(p string) {
		if _, err := a.db.Exec(`UPDATE web_sessions SET purpose=? WHERE token_hash=?`, p, hashOf(token)); err != nil {
			t.Fatal(err)
		}
	}
	purpose(purposeList)
	if err := take(token, "요청 하나"); !errors.Is(err, ErrNoSession) {
		t.Errorf("목록의 용도로 허락했다: %v", err)
	}
	purpose(purposeConsent)
	// 허락을 적지 못하면 쓰지 않은 것이다
	broken := errors.New("적지 못함")
	if err := a.TakeConsent(token, "요청 하나", func(tx *sql.Tx, _ User) error {
		if _, err := tx.Exec(`DELETE FROM users`); err == nil {
			t.Error("시험이 틀렸다")
		}
		return broken
	}); !errors.Is(err, broken) {
		t.Errorf("%v", err)
	}
	if err := take(token, "요청 하나"); err != nil || granted != 1 {
		t.Errorf("허락 %d번: %v", granted, err)
	}
	if err := take(token, "요청 하나"); !errors.Is(err, ErrNoSession) {
		t.Errorf("두 번째: %v", err)
	}
	if _, err := a.Session(list); err != nil {
		t.Errorf("목록 로그인이 풀렸다: %v", err)
	}
	late, until := start("요청 하나")
	c.t = until
	if err := take(late, "요청 하나"); !errors.Is(err, ErrNoSession) {
		t.Errorf("10분 뒤: %v", err)
	}
	if _, _, err := a.StartConsent(login(t, a, "하영", goodPassword), ""); err == nil {
		t.Error("요청 없는 허락 로그인이 만들어졌다")
	}
	if granted != 1 {
		t.Errorf("허락 %d번", granted)
	}
}

func TestConsent_함께_써도_한_번만_허락한다(t *testing.T) {
	a, _, dir := newAccounts(t)
	userWith(t, a, "하영", goodPassword)
	b, err := OpenAccounts(dir) // 연결을 따로 두어 트랜잭션이 실제로 겹치게 한다
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.Now = a.Now
	for range 10 {
		token, _, err := a.StartConsent(login(t, a, "하영", goodPassword), "요청")
		if err != nil {
			t.Fatal(err)
		}
		var granted atomic.Int64
		var wg sync.WaitGroup
		for i := range 6 {
			x := []*Accounts{a, b}[i%2]
			wg.Go(func() {
				var mine int64
				err := x.TakeConsent(token, "요청", func(*sql.Tx, User) error { mine++; return nil })
				if err == nil {
					granted.Add(mine)
				} else if !errors.Is(err, ErrNoSession) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if n := granted.Load(); n != 1 {
			t.Fatalf("허락 %d번", n)
		}
	}
}

func TestLogins_멈춘_계정은_웹에서_모두_거절된다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	u := userWith(t, a, "하영", goodPassword)
	list, checked := session(t, a, "하영", goodPassword), login(t, a, "하영", goodPassword)
	consent, _, err := a.StartConsent(checked, "요청")
	if err != nil {
		t.Fatal(err)
	}
	code, writer, reader := passwordCode(t, a, u.ID), deviceOf(t, a, u, "쓰는 기기"), readOnly(t, a, u, "읽기 기기")
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	granted := func(*sql.Tx, User) error { t.Error("허락했다"); return nil }
	for what, c := range map[string]struct{ got, want error }{
		"웹 로그인":   {second(a.Session(list)), ErrNoSession},
		"허락":      {a.TakeConsent(consent, "요청", granted), ErrNoSession},
		"로그인":     {second(a.Login("하영", goodPassword, somewhere())), ErrBadLogin},
		"권한 올리기":  {a.ChangeAccess(list, reader.ID, AccessWrite, goodPassword, somewhere()), ErrNoSession},
		"권한 낮추기":  {a.ChangeAccess(list, writer.ID, AccessRead, "", somewhere()), ErrNoSession},
		"끊기":      {a.EndConnection(list, writer.ID), ErrNoSession},
		"비밀번호 코드": {a.SetPassword(code, goodPassword, somewhere(), false), ErrBadPasswordCode},
	} {
		if !errors.Is(c.got, c.want) {
			t.Errorf("%s: %v, 바라는 것 %v", what, c.got, c.want)
		}
	}
	if _, _, err := a.StartSession(checked); !errors.Is(err, ErrBadLogin) {
		t.Errorf("멈추기 전에 확인한 로그인: %v", err)
	}
	for _, id := range []string{u.ID, "u-없음"} {
		if _, _, err := a.NewPasswordCode(id); !errors.Is(err, ErrNoUser) {
			t.Errorf("새 코드: %v", err)
		}
	}
	if err := a.SetDisabled(u.ID, false); err != nil {
		t.Fatal(err)
	}
	login(t, a, "하영", goodPassword)
}

func second[T any](_ T, err error) error { return err }

func TestLogin_막힌_동안에도_연결된_기기는_저장한다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	if err := w.accounts.SetPassword(passwordCode(t, w.accounts, u.ID), goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	fail(t, w.accounts, "하영", maxFailures)
	if _, err := w.accounts.Login("하영", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("막히지 않았다: %v", err)
	}
	if id, _ := w.save(token, "막힌 동안의 기억", "주제"); id == "" {
		t.Error("저장되지 않았다")
	}
}

// 비밀번호, 코드, 토큰, 그리고 이름 칸에 잘못 넣은 비밀번호가 파일과 오류의 글에 남지 않는다.
func TestLogins_비밀값이_파일과_오류에_없다(t *testing.T) {
	a, _, dir := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	list := session(t, a, "하영", goodPassword)
	consent, _, err := a.StartConsent(login(t, a, "하영", goodPassword), "허락 요청의 글")
	if err != nil {
		t.Fatal(err)
	}
	code := passwordCode(t, a, u.ID)
	const slipped = "password typed as the name"
	secrets := []string{goodPassword, wrongPassword, slipped, code, cleanCode(code), list, consent,
		strings.TrimPrefix(list, sessionPrefix), strings.TrimPrefix(consent, sessionPrefix), hex.EncodeToString([]byte(goodPassword))}
	var said []string
	for _, err := range []error{
		second(a.Login("하영", wrongPassword, somewhere())),
		second(a.Login(slipped, goodPassword, somewhere())),
		a.ChangeAccess(list, readOnly(t, a, u, "읽기 기기").ID, AccessWrite, wrongPassword, somewhere()),
		a.SetPassword(code+"0", goodPassword, somewhere(), false),
		a.SetPassword(code, goodPassword+strings.Repeat("a", 200), somewhere(), false),
		second(a.Session(list + "x")),
		a.TakeConsent(consent, "다른 요청", nil),
	} {
		if err == nil {
			t.Error("실패해야 할 것이 되었다")
			continue
		}
		said = append(said, fmt.Sprintf("%v %+v %#v", err, err, err))
	}
	files, err := filepath.Glob(filepath.Join(dir, "server.db*"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s에 %q가 있다", filepath.Base(f), s)
			}
		}
	}
	for _, s := range secrets {
		if strings.Contains(strings.Join(said, "\n"), s) {
			t.Errorf("오류에 %q가 있다", s)
		}
	}
	if n := count(t, a, `SELECT COUNT(*) FROM web_sessions WHERE token_hash IN (?,?)`, hashOf(list), hashOf(consent)); n != 2 {
		t.Errorf("해시로 남은 웹 로그인 %d", n)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM password_codes WHERE code_hash=?`, hashOf(cleanCode(code))); n != 1 {
		t.Errorf("해시로 남은 코드 %d", n)
	}
}

// 0.27.0의 파일을 올린 서버에서도 비밀번호를 정하고 로그인한다.
func TestLogins_올린_계정_DB에서도_된다(t *testing.T) {
	a, err := UpgradeAccounts(oldAccounts(t))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.SetPassword(passwordCode(t, a, oldUser), goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	if u, err := a.Session(session(t, a, "하영", goodPassword)); err != nil || u.ID != oldUser {
		t.Errorf("%+v %v", u, err)
	}
	if _, err := a.Authenticate(oldToken); err != nil {
		t.Errorf("옛 기기: %v", err)
	}
}
