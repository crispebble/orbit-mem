package server

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"golang.org/x/text/unicode/norm"
)

// roomy is a disk that has room.
func roomy() error { return nil }

func (a *Accounts) mode(t *testing.T, s Signup) {
	t.Helper()
	if err := a.SaveSettings(func(now *Settings) { now.Signup = s }); err != nil {
		t.Fatal(err)
	}
}

func signUp(t *testing.T, a *Accounts, name string) User {
	t.Helper()
	u, err := a.SignUp(name, goodPassword, "저예요", somewhere(), roomy)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// fill makes n accounts in state without a password, which came from the address.
func fill(t *testing.T, a *Accounts, n int, state State, address string) (out []User) {
	t.Helper()
	for range n {
		u := addUser(t, a, memory.NewID("채움"))
		if _, err := a.db.Exec(`UPDATE users SET state=?, signup_from=? WHERE id=?`, state, hashOf(address), u.ID); err != nil {
			t.Fatal(err)
		}
		out = append(out, u)
	}
	return out
}

func TestSignUp_방식이_처음_상태를_정하고_관리자는_되지_않는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	a.mode(t, SignupOpen)
	u, err := a.SignUp(" 하영 ", goodPassword, "남긴 말", "198.51.100.7", roomy)
	if err != nil || u.Name != "하영" || u.State != StateActive || u.Admin || !u.HasPassword {
		t.Fatalf("%+v %v", u, err)
	}
	if _, _, err := a.StartSession(u); err != nil {
		t.Errorf("가입한 그대로의 로그인: %v", err)
	}
	if got := login(t, a, "하영", goodPassword); got.ID != u.ID || got.Admin || got.State != StateActive {
		t.Errorf("%+v", got)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users WHERE id=? AND note='' AND signup_from=''`, u.ID); n != 1 {
		t.Error("바로 가입한 계정에 말이나 주소를 적었다")
	}
	a.mode(t, SignupRequest)
	u, err = a.SignUp("민", goodPassword, " 옆자리의\n민입니다 ", "198.51.100.7", roomy)
	if err != nil || u.State != StateWaiting || u.Admin || !u.HasPassword {
		t.Fatalf("%+v %v", u, err)
	}
	if got := now(t, a, u); got.State != StateWaiting || got.Admin || !got.HasPassword {
		t.Errorf("%+v", got)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users WHERE id=? AND note='옆자리의 민입니다' AND signup_from=?`, u.ID, hashOf("198.51.100.7")); n != 1 {
		t.Error("요청의 말과 주소의 해시가 없다")
	}
	if _, _, err := a.StartSession(u); !errors.Is(err, ErrBadLogin) {
		t.Errorf("요청한 그대로의 로그인: %v", err)
	}
}

// 관리자가 없는 서버에는 승인할 사람도 멈출 사람도 없다. 계정이 하나도 없는 서버에서 가입이 첫 계정이 되면 관리자를 만들 길도 없어진다.
func TestSignUp_받지_않거나_쓰는_관리자가_없으면_아무것도_하지_않는다(t *testing.T) {
	for name, into := range map[string]func(a *Accounts){
		"받지 않음": func(a *Accounts) { a.mode(t, SignupClosed) },
		"관리자가 없는 옛 서버": func(a *Accounts) {
			a.mode(t, SignupOpen)
			if _, err := a.db.Exec(`UPDATE users SET admin=0`); err != nil {
				t.Fatal(err)
			}
		},
		"관리자가 멈췄다": func(a *Accounts) {
			a.mode(t, SignupRequest)
			if _, err := a.db.Exec(`UPDATE users SET state='stopped' WHERE admin=1`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		a, _, _, _ := adminAccounts(t)
		addUser(t, a, "다른 사람")
		into(a)
		hashed, before := countHashes(a), rowsOf(t, a.db, nil)
		for range signupsPerAddress + 1 { // 세지 않는다
			if u, err := a.SignUp("하영", goodPassword, "", "198.51.100.7", roomy); !errors.Is(err, ErrSignupClosed) || u != (User{}) {
				t.Fatalf("%s: %+v %v", name, u, err)
			}
		}
		if s, err := a.SignupNow(); err != nil || s != SignupClosed {
			t.Errorf("%s: %q %v", name, s, err)
		}
		if hashed.Load() != 0 {
			t.Errorf("%s: 비밀번호를 쟀다", name)
		}
		sameRows(t, name, before, rowsOf(t, a.db, nil))
	}
	a, _, _ := newAccounts(t)
	a.mode(t, SignupOpen)
	if _, err := a.SignUp("하영", goodPassword, "", somewhere(), roomy); !errors.Is(err, ErrSignupClosed) {
		t.Errorf("계정이 없는 서버: %v", err)
	}
	if u := addUser(t, a, "관리자"); !u.Admin {
		t.Error("첫 계정이 관리자가 되지 못했다")
	}
	for _, s := range []Signup{SignupOpen, SignupRequest, SignupClosed} {
		a.mode(t, s)
		if got, err := a.SignupNow(); err != nil || got != s {
			t.Errorf("%s: %q %v", s, got, err)
		}
	}
}

func TestSignUp_한_주소는_한_시간에_열_번까지다(t *testing.T) {
	a, c, _, _ := adminAccounts(t)
	const here = "198.51.100.7"
	hashed := countHashes(a)
	for n := range 10 { // 아이디 확인까지 간 것은 가입하지 못해도 센다
		if _, err := a.SignUp("관리자", goodPassword, "", here, roomy); !errors.Is(err, ErrUserExists) {
			t.Fatalf("%d번째: %v", n+1, err)
		}
	}
	if _, err := a.SignUp("하영", goodPassword, "", here, roomy); !errors.Is(err, ErrSignupOften) {
		t.Errorf("11번째: %v", err)
	}
	if hashed.Load() != 0 {
		t.Error("거절한 가입의 비밀번호를 쟀다")
	}
	signUp(t, a, "다른 주소")
	if _, err := a.Login("관리자", adminPassword, here); err != nil { // 로그인과 따로 센다
		t.Errorf("같은 주소의 로그인: %v", err)
	}
	c.t = c.t.Add(time.Hour)
	if _, err := a.SignUp("하영", goodPassword, "", here, roomy); err != nil {
		t.Errorf("1시간 뒤: %v", err)
	}
}

func TestSignUp_서버_전체는_한_시간에_예순_번까지다(t *testing.T) {
	a, c, _, _ := adminAccounts(t)
	try := func(address string) error { return second(a.SignUp("관리자", goodPassword, "", address, roomy)) }
	for n := range 60 {
		if err := try(fmt.Sprint("주소", n/10)); !errors.Is(err, ErrUserExists) {
			t.Fatalf("%d번째: %v", n+1, err)
		}
		if n == 9 { // 제 몫을 다 쓴 주소가 더 보내는 것은 남의 몫을 줄이지 않는다
			for range 100 {
				if err := try("주소0"); !errors.Is(err, ErrSignupOften) {
					t.Fatal(err)
				}
			}
		}
	}
	if err := try("새 주소"); !errors.Is(err, ErrSignupRush) {
		t.Errorf("61번째: %v", err)
	}
	c.t = c.t.Add(time.Hour)
	if err := try("새 주소"); !errors.Is(err, ErrUserExists) {
		t.Errorf("1시간 뒤: %v", err)
	}
}

func TestSignUp_전체의_몫이_차면_새_주소를_적지_않는다(t *testing.T) {
	a, c, _, _ := adminAccounts(t)
	try := func(address string) error { return second(a.SignUp("관리자", goodPassword, "", address, roomy)) }
	for n := range signupsInAll {
		if err := try(fmt.Sprint("주소", n)); !errors.Is(err, ErrUserExists) {
			t.Fatal(err)
		}
	}
	for n := range 500 {
		if err := try(fmt.Sprint("새 주소", n)); !errors.Is(err, ErrSignupRush) {
			t.Fatal(err)
		}
	}
	if n := len(a.signups.seen); n != signupsInAll {
		t.Errorf("적어 둔 주소 %d", n)
	}
	c.t = c.t.Add(time.Hour)
	if err := try("새 주소0"); !errors.Is(err, ErrUserExists) {
		t.Errorf("1시간 뒤: %v", err)
	}
	if n := len(a.signups.seen); n != 1 {
		t.Errorf("1시간 뒤 적어 둔 주소 %d", n)
	}
}

// 계정이 생기기 전에 그 이름으로 틀린 것은 새 주인의 것이 아니다. 남으면 남이 가입할 이름을 막아 둘 수 있다.
func TestNewUser_만들기_전에_틀린_로그인은_새_계정을_막지_않는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	a.mode(t, SignupOpen)
	fail(t, a, "HAYOUNG", maxFailures)
	fail(t, a, "다른 이름", maxFailures)
	if _, err := a.SignUp("Hayoung", goodPassword, "", somewhere(), roomy); err != nil {
		t.Fatal(err)
	}
	login(t, a, "hayoung", goodPassword)
	if n := count(t, a, `SELECT COUNT(*) FROM login_failures WHERE name_key=? AND count=?`, hashOf(nameKey("다른 이름")), maxFailures); n != 1 {
		t.Error("다른 이름의 실패까지 지웠다")
	}
	fail(t, a, "Hayoung", maxFailures) // 가입하지 못한 것은 있던 계정의 잠금을 풀지 않는다
	if _, err := a.SignUp("Hayoung", goodPassword, "", somewhere(), roomy); !errors.Is(err, ErrUserExists) {
		t.Errorf("%v", err)
	}
	if _, err := a.AddUser("Hayoung"); !errors.Is(err, ErrUserExists) {
		t.Errorf("%v", err)
	}
	if _, err := a.Login("Hayoung", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Errorf("잠긴 계정: %v", err)
	}
}

func TestSignUp_규칙에_어긋난_가입은_세지_않는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	const here = "198.51.100.7"
	hashed, before := countHashes(a), rowsOf(t, a.db, nil)
	for name, x := range map[string]struct {
		user, password, note string
		want                 error
	}{
		"7자":         {"하영", "짧은것이다요요", "", ErrBadPassword},
		"흔한 것":       {"하영", "12345678", "", ErrBadPassword},
		"아이디와 같다":    {"gildong-hong", "Gildong-Hong", "", ErrBadPassword},
		"빈 아이디":      {" ", goodPassword, "", ErrBadName},
		"두 줄 아이디":    {"하\n영", goodPassword, "", ErrBadName},
		"방향을 바꾸는 글자": {"admin\u202egnp", goodPassword, "", ErrBadName},
		"보이지 않는 글자":  {"관리자\u200b", goodPassword, "", ErrBadName},
		"긴 말":        {"하영", goodPassword, strings.Repeat("가", 101), ErrBadNote},
	} {
		for range signupsPerAddress + 1 {
			if _, err := a.SignUp(x.user, x.password, x.note, here, roomy); !errors.Is(err, x.want) {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	sameRows(t, "어긋난 가입", before, rowsOf(t, a.db, nil))
	if hashed.Load() != 0 {
		t.Error("비밀번호를 쟀다")
	}
	if _, err := a.SignUp("하영", "여덟글자입니다.", "", here, roomy); err != nil {
		t.Errorf("규칙에 맞는 가입: %v", err)
	}
}

// 새 계정을 만드는 네 길이 같은 규칙을 지난다. 연결의 이름과, 이미 있는 계정의 로그인은 그대로다.
func TestNewUser_보이는_것이_같거나_빈_것_같은_아이디는_생기지_않는다(t *testing.T) {
	a, _, _, boss := adminAccounts(t)
	a.mode(t, SignupOpen)
	empty, c, _ := newAccounts(t)
	bad := map[string]string{
		"연속 공백": "kim  minsu", "목록의 한 줄 같은 것": "아무개  연결 1개  관리자", "한글 채움": "\u3164", "이름 뒤의 한글 채움": "관리자\u3164",
		"첫소리 채움": "\u115f\u1160", "반각 채움": "관리자\uffa0", "합치는 글자 이음": "관리자\u034f", "그림 글자의 꼴": "관리자\ufe0f", "한자의 꼴": "葛\U000e0100",
		"빈 점자": "\u2800", "개체 자리": "관리자\ufffc", "빈 음표": "관리자\U0001d159", "거란 채움": "관리자\U00016fe4", "빈 상형 문자": "\U00013441\U00013442",
		"부호만": "\u0301", "전각 영문": "ａｄｍｉｎ", "전각 숫자": "min１", "반각 가나": "ｱ",
	}
	before, none := rowsOf(t, a.db, nil), rowsOf(t, empty.db, nil)
	for what, name := range bad {
		_, add := a.AddUser(name)
		_, _, _, invite := a.Invite(boss, name)
		_, join := a.SignUp(name, goodPassword, "", somewhere(), roomy)
		_, first := empty.FirstAdmin(firstAdmin(name), c.t.Add(time.Minute))
		for way, err := range map[string]error{"추가": add, "초대": invite, "가입": join, "첫 설정": first} {
			if !errors.Is(err, ErrBadUserName) || !errors.Is(err, ErrBadName) {
				t.Errorf("%s, %s: %v", what, way, err)
			}
		}
	}
	sameRows(t, "거절한 아이디", before, rowsOf(t, a.db, nil))
	sameRows(t, "거절한 첫 관리자", none, rowsOf(t, empty.db, nil))
	for _, name := range []string{"kim minsu", "ㅋㅋ", "하영", norm.NFD.String("각"), "José", "李小龍", "カタカナ", "Zoë-1_a.b@c", "₩", "👩", "สมชาย", "नीता"} {
		addUser(t, a, name)
	}
	old := userWith(t, a, "예전 이름", goodPassword) // 규칙이 생기기 전에 만든 것
	if _, err := a.db.Exec(`UPDATE users SET name=?, name_key=? WHERE id=?`, "kim  ａ\u3164", nameKey("kim  ａ\u3164"), old.ID); err != nil {
		t.Fatal(err)
	}
	if got := login(t, a, "kim  ａ\u3164", goodPassword); got.ID != old.ID {
		t.Errorf("%+v", got)
	}
	if _, d := connect(t, a, old.ID, "거실  ＰＣ ❤\ufe0f"); d.Name != "거실  ＰＣ ❤\ufe0f" {
		t.Errorf("연결의 이름 %q", d.Name)
	}
}

func TestCleanNote_말은_한_줄의_글자다(t *testing.T) {
	for in, want := range map[string]string{
		"": "", " \n\t ": "", " 옆자리\r\n\t민 \u2028입니다 ": "옆자리 민 입니다", "<b>민</b> & \"친구\"": "<b>민</b> & \"친구\"",
		strings.Repeat("가", 100): strings.Repeat("가", 100), norm.NFD.String(strings.Repeat("각", 100)): strings.Repeat("각", 100),
		"가족 👨\u200d👩\u200d👧": "가족 👨\u200d👩\u200d👧", "❤\ufe0f": "❤\ufe0f", "☎\ufe0e 1234": "☎\ufe0e 1234", "می\u200cخواهم": "می\u200cخواهم", "ＡＢ ?": "ＡＢ ?",
	} {
		if got, err := cleanNote(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"가\x00나", "가\x1b[31m나", "가\u0085\x07나", "가\u202e나", "가\u2066나", "가\u200e나", "\u061c", "가\u200b나", "\U000e0041", "\xff", strings.Repeat("가", 101),
		"\u3164", "가\u3164", "가\u115f", "가\u034f", "가\ufe00", "가\U000e0100", "\u2800", "가\ufffc", "가\U0001d159", "가\U00016fe4", "\u200d", "\u200c \u200d", "\ufe0f", "\u0301"} {
		if got, err := cleanNote(bad); !errors.Is(err, ErrBadNote) || got != "" {
			t.Errorf("%q: %q %v", bad, got, err)
		}
	}
}

func TestSignUp_이미_있는_아이디는_꼴이_달라도_거절한다(t *testing.T) {
	a, _, _, boss := adminAccounts(t)
	addUser(t, a, "Hayoung")
	stopped := addUser(t, a, "각")
	if err := a.Stop(boss, stopped.ID); err != nil {
		t.Fatal(err)
	}
	signUp(t, a, "Waiting")
	hashed, before := countHashes(a), rowsOf(t, a.db, nil)
	for _, name := range []string{"Hayoung", "HAYOUNG", " hayoung ", norm.NFD.String("각"), "WAITING"} {
		if _, err := a.SignUp(name, goodPassword, "", somewhere(), roomy); !errors.Is(err, ErrUserExists) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if hashed.Load() != 0 {
		t.Error("비밀번호를 쟀다")
	}
	sameRows(t, "있는 아이디", before, rowsOf(t, a.db, nil))
}

func TestSignUp_자리의_한계마다_하나를_넘으면_거절한다(t *testing.T) {
	const here = "198.51.100.7"
	seats := func(n int) func(t *testing.T, a *Accounts) {
		return func(t *testing.T, a *Accounts) {
			if err := a.SaveSettings(func(s *Settings) { s.MaxAccounts = n }); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, x := range map[string]struct {
		mode Signup
		full func(t *testing.T, a *Accounts) // 하나만 더 받을 수 있게 채운다
		want error
	}{
		"쓰는 계정 50개": {SignupOpen, func(t *testing.T, a *Accounts) {
			fill(t, a, 48, StateActive, "")
			fill(t, a, 3, StateWaiting, "먼 곳") // 대기와 중지는 세지 않는다
			fill(t, a, 3, StateStopped, "")
		}, ErrSignupFull},
		"설정한 계정 수":    {SignupOpen, seats(2), ErrSignupFull},
		"대기 100개":     {SignupRequest, func(t *testing.T, a *Accounts) { fill(t, a, 99, StateWaiting, "먼 곳") }, ErrManyWaiting},
		"한 주소의 대기 5개": {SignupRequest, func(t *testing.T, a *Accounts) { fill(t, a, 4, StateWaiting, here) }, ErrWaitingHere},
		"가입 요청이어도 계정이 차면 받지 않음": {SignupRequest, func(t *testing.T, a *Accounts) { seats(1)(t, a) }, ErrSignupFull},
	} {
		t.Run(name, func(t *testing.T) {
			a, _, _, _ := adminAccounts(t)
			a.mode(t, x.mode)
			x.full(t, a)
			if x.want != ErrSignupFull || x.mode != SignupRequest { // 관리자 하나로 이미 찬 것만 빼고, 마지막 자리는 받는다
				if _, err := a.SignUp("마지막 자리", goodPassword, "", here, roomy); err != nil {
					t.Fatal(err)
				}
			}
			hashed, before := countHashes(a), rowsOf(t, a.db, nil)
			if _, err := a.SignUp("하나 더", goodPassword, "", here, roomy); !errors.Is(err, x.want) {
				t.Errorf("%v, 바라는 것 %v", err, x.want)
			}
			if hashed.Load() != 0 {
				t.Error("비밀번호를 쟀다")
			}
			sameRows(t, name, before, rowsOf(t, a.db, nil))
		})
	}
	// 바로 가입은 기다리는 요청의 수와 상관이 없다
	a, _, _, _ := adminAccounts(t)
	a.mode(t, SignupOpen)
	fill(t, a, 100, StateWaiting, here)
	if _, err := a.SignUp("하영", goodPassword, "", here, roomy); err != nil {
		t.Errorf("바로 가입: %v", err)
	}
	// 관리자가 만드는 계정은 한계를 보지 않는다
	seats(1)(t, a)
	addUser(t, a, "명령으로")
}

func TestSignUp_디스크가_모자라거나_잴_수_없으면_받지_않는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	hashed, before := countHashes(a), rowsOf(t, a.db, nil)
	for _, want := range []error{ErrDiskLow, ErrNoMeasure} {
		if _, err := a.SignUp("하영", goodPassword, "", somewhere(), func() error { return want }); !errors.Is(err, want) {
			t.Errorf("%v, 바라는 것 %v", err, want)
		}
	}
	if hashed.Load() != 0 {
		t.Error("비밀번호를 쟀다")
	}
	sameRows(t, "디스크", before, rowsOf(t, a.db, nil))
}

// 비밀번호를 재는 사이 바뀐 것은 적는 트랜잭션이 다시 본다: 받지 않음으로 바꾸는 순간에 도착한 가입은 적히지 않는다.
func TestSignUp_비밀번호를_재는_사이_바뀐_것을_따른다(t *testing.T) {
	const here = "198.51.100.7"
	for name, x := range map[string]struct {
		change func(a *Accounts)
		disk   error
		want   error
	}{
		"받지 않음으로 바꿨다": {func(a *Accounts) { a.mode(t, SignupClosed) }, nil, ErrSignupClosed},
		"관리자가 멈췄다": {func(a *Accounts) {
			if _, err := a.db.Exec(`UPDATE users SET state='stopped' WHERE admin=1`); err != nil {
				t.Fatal(err)
			}
		}, nil, ErrSignupClosed},
		"아이디가 생겼다":     {func(a *Accounts) { addUser(t, a, "하영") }, nil, ErrUserExists},
		"계정이 찼다":       {func(a *Accounts) { fill(t, a, 49, StateActive, "") }, nil, ErrSignupFull},
		"대기가 찼다":       {func(a *Accounts) { fill(t, a, 100, StateWaiting, "먼 곳") }, nil, ErrManyWaiting},
		"그 주소의 대기가 찼다": {func(a *Accounts) { fill(t, a, 5, StateWaiting, here) }, nil, ErrWaitingHere},
		"디스크가 찼다":      {func(*Accounts) {}, ErrDiskLow, ErrDiskLow},
	} {
		t.Run(name, func(t *testing.T) {
			a, _, _, _ := adminAccounts(t)
			held, let := holdHash(a)
			var low atomic.Bool
			got := make(chan error)
			go func() {
				got <- second(a.SignUp("하영", goodPassword, "", here, func() error {
					if low.Load() {
						return x.disk
					}
					return nil
				}))
			}()
			<-held
			x.change(a)
			low.Store(true)
			before := rowsOf(t, a.db, nil)
			let()
			if err := <-got; !errors.Is(err, x.want) {
				t.Errorf("%v, 바라는 것 %v", err, x.want)
			}
			sameRows(t, name, before, rowsOf(t, a.db, nil))
		})
	}
	// 방식이 서로 바뀌었으면 적을 때의 방식을 따른다: 승인을 건너뛰지 못한다
	a, _, _, _ := adminAccounts(t)
	a.mode(t, SignupOpen)
	held, let := holdHash(a)
	got := make(chan User)
	go func() {
		u, err := a.SignUp("하영", goodPassword, "저예요", here, roomy)
		if err != nil {
			t.Error(err)
		}
		got <- u
	}()
	<-held
	a.mode(t, SignupRequest)
	let()
	if u := <-got; u.State != StateWaiting || now(t, a, u).State != StateWaiting {
		t.Errorf("%+v", u)
	}
}

// 다른 프로세스와 겹쳐도 마지막 자리와 이름은 하나만 갖는다. 함께 확인을 지난 뒤에 적게 한다.
func TestSignUp_함께_보내도_자리와_이름은_하나씩이다(t *testing.T) {
	a, _, dir := newAccounts(t)
	addUser(t, a, "관리자")
	if err := a.SaveSettings(func(s *Settings) { s.Signup, s.MaxAccounts = SignupOpen, 2 }); err != nil {
		t.Fatal(err)
	}
	b, err := OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.Now = a.Now
	for _, x := range []struct {
		one, two string
		want     error
	}{{"하영", "HAYOUNG", ErrSignupFull}, {"Min", "MIN", ErrUserExists}} {
		if x.want == ErrUserExists {
			if err := a.SaveSettings(func(s *Settings) { s.MaxAccounts = 50 }); err != nil {
				t.Fatal(err)
			}
		}
		realA, realB := a.hashes.derive, b.hashes.derive
		heldA, letA := holdHash(a)
		heldB, letB := holdHash(b)
		got := make(chan error, 2)
		go func() { got <- second(a.SignUp(x.one, goodPassword, "", somewhere(), roomy)) }()
		go func() { got <- second(b.SignUp(x.two, goodPassword, "", somewhere(), roomy)) }()
		<-heldA
		<-heldB
		letA()
		letB()
		first, last := <-got, <-got
		if first != nil || !errors.Is(last, x.want) {
			t.Errorf("%s: %v, %v", x.one, first, last)
		}
		a.hashes.derive, b.hashes.derive = realA, realB
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users`); n != 3 {
		t.Errorf("계정 %d", n)
	}
}

// 가입이 몰려 모두 비밀번호를 재려 해도 로그인의 자리가 남는다. 재는 것을 붙잡아 두므로, 가입 둘이 자리를 함께 잡는 잘못이면
// 로그인이 자리를 얻지 못한다.
func TestSignUp_가입이_몰려도_로그인의_자리가_남는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	a.mode(t, SignupOpen)
	const joining = "가입하는 비밀번호 하나"
	real := a.hashes.derive
	var hashing, most atomic.Int64
	started, let := make(chan struct{}, 20), make(chan struct{})
	a.hashes.derive = func(password, salt []byte) []byte {
		if string(password) == joining {
			most.Store(max(most.Load(), hashing.Add(1)))
			defer hashing.Add(-1)
			started <- struct{}{}
			<-let
		}
		return real(password, salt)
	}
	var wg sync.WaitGroup
	var in atomic.Int64
	for n := range 20 {
		wg.Go(func() {
			switch _, err := a.SignUp(fmt.Sprint("손님", n), joining, "", somewhere(), roomy); {
			case err == nil:
				in.Add(1)
			case !errors.Is(err, ErrBusy):
				t.Error(err)
			}
		})
	}
	<-started
	time.Sleep(50 * time.Millisecond) // 나머지가 자리를 기다리게 한다
	begin := time.Now()
	for range 5 {
		if _, err := a.Login("관리자", adminPassword, somewhere()); err != nil {
			t.Errorf("로그인: %v", err)
		}
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("로그인 다섯 번에 %v", took)
	}
	close(let)
	wg.Wait()
	if most.Load() != 1 || in.Load() == 0 {
		t.Errorf("함께 잰 가입 %d, 된 것 %d", most.Load(), in.Load())
	}
}

// 차례를 기다리는 동안 가입할 수 없게 된 것은 비밀번호를 재지 않는다.
func TestSignUp_차례가_왔을_때_할_수_없게_됐으면_재지_않는다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	hashed := countHashes(a)
	held, let := holdHash(a)
	try := func() error { return second(a.SignUp("하영", goodPassword, "", somewhere(), roomy)) }
	first, last := make(chan error, 1), make(chan error, 1)
	go func() { first <- try() }()
	<-held
	go func() { last <- try() }()
	time.Sleep(50 * time.Millisecond) // 처음 확인을 지나 차례를 기다리게 한다
	let()
	if err := <-first; err != nil {
		t.Error(err)
	}
	if err := <-last; !errors.Is(err, ErrUserExists) {
		t.Errorf("나중 것: %v", err)
	}
	if hashed.Load() != 1 {
		t.Errorf("해시 %d번", hashed.Load())
	}
}

func TestSignUp_자리를_얻지_못하면_아무것도_적지_않고_자리를_돌려준다(t *testing.T) {
	a, _, _, _ := adminAccounts(t)
	a.hashes.wait = 10 * time.Millisecond
	try := func() error { return second(a.SignUp("하영", goodPassword, "", somewhere(), roomy)) }
	release, err := a.hashes.takeSignup()
	if err != nil {
		t.Fatal(err)
	}
	if err := try(); !errors.Is(err, ErrBusy) {
		t.Errorf("다른 가입이 재는 동안: %v", err)
	}
	release()
	for range hashesAtOnce {
		a.hashes.slots <- struct{}{}
	}
	if err := try(); !errors.Is(err, ErrBusy) {
		t.Errorf("로그인이 자리를 다 쓰는 동안: %v", err)
	}
	for range hashesAtOnce {
		<-a.hashes.slots
	}
	if n := count(t, a, `SELECT COUNT(*) FROM users`); n != 1 {
		t.Errorf("계정 %d", n)
	}
	if err := try(); err != nil {
		t.Errorf("자리가 난 뒤: %v", err)
	}
}

func TestLogin_승인을_기다리는_계정은_비밀번호가_맞을_때만_안다(t *testing.T) {
	a, c, _, boss := adminAccounts(t)
	u := signUp(t, a, "하영")
	hashed := countHashes(a)
	fail(t, a, "하영", 4)
	if got, err := a.Login("하영", goodPassword, somewhere()); !errors.Is(err, ErrWaiting) || got != (User{}) {
		t.Errorf("맞는 비밀번호: %+v %v", got, err)
	}
	if hashed.Load() != 5 {
		t.Errorf("해시 %d번", hashed.Load())
	}
	for range maxFailures + 1 { // 맞는 비밀번호는 실패로 세지 않는다
		if _, err := a.Login("하영", goodPassword, somewhere()); !errors.Is(err, ErrWaiting) {
			t.Fatal(err)
		}
	}
	if n := count(t, a, `SELECT COUNT(*) FROM login_failures`) + count(t, a, `SELECT COUNT(*) FROM web_sessions WHERE user_id=?`, u.ID); n != 0 {
		t.Errorf("센 실패나 웹 로그인 %d", n)
	}
	fail(t, a, "하영", maxFailures)
	if _, err := a.Login("하영", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) { // 막힌 동안에는 맞았는지도 알리지 않는다
		t.Errorf("막힌 동안: %v", err)
	}
	c.t = c.t.Add(lockTime)
	if err := a.Approve(boss, u.ID); err != nil {
		t.Fatal(err)
	}
	login(t, a, "하영", goodPassword)
}

func TestApplicants_기다리는_요청을_온_차례로_준다(t *testing.T) {
	a, c, _, boss := adminAccounts(t)
	if got, err := a.Applicants(); err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
	first := signUp(t, a, "하영")
	at := c.t.UnixMilli()
	c.t = c.t.Add(time.Minute)
	last, err := a.SignUp("민", goodPassword, "옆자리", somewhere(), roomy)
	if err != nil {
		t.Fatal(err)
	}
	want := []Applicant{{first.ID, "하영", "저예요", at}, {last.ID, "민", "옆자리", c.t.UnixMilli()}}
	if got, err := a.Applicants(); err != nil || !slices.Equal(got, want) {
		t.Errorf("%+v %v", got, err)
	}
	if err := a.Approve(boss, first.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Deny(boss, []string{last.ID}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if got, err := a.Applicants(); err != nil || len(got) != 0 {
		t.Errorf("%+v %v", got, err)
	}
	login(t, a, "하영", goodPassword)
	if _, err := a.Login("민", goodPassword, somewhere()); !errors.Is(err, ErrBadLogin) {
		t.Errorf("거절한 요청: %v", err)
	}
	if again := signUp(t, a, "민"); again.State != StateWaiting || again.ID == last.ID {
		t.Errorf("다시 요청: %+v", again)
	}
}

// 서버가 멈춘 동안 30일이 지난 것도, 켤 때의 첫 돌보기가 지운다.
func TestUpkeep_삼십_일_지난_요청을_지운다(t *testing.T) {
	w := newWeb(t)
	a := w.accounts
	addUser(t, a, "관리자")
	a.mode(t, SignupRequest)
	old, kept := signUp(t, a, "오래된 요청"), addUser(t, a, "쓰는 계정")
	stopped := addUser(t, a, "멈춘 계정")
	if err := a.SetDisabled(stopped.ID, true); err != nil {
		t.Fatal(err)
	}
	fail(t, a, "오래된 요청", 1)
	w.clock.t = w.clock.t.Add(2 * 24 * time.Hour)
	young := signUp(t, a, "새 요청")
	w.clock.t = w.clock.t.Add(28*24*time.Hour - time.Minute)
	w.server.upkeep(t.Context(), 0)
	if got := now(t, a, old); got.State != StateWaiting {
		t.Errorf("30일 전: %+v", got)
	}
	w.clock.t = w.clock.t.Add(24 * time.Hour) // 오래된 것은 31일, 새것은 29일
	w.server.upkeep(t.Context(), 0)
	for table, column := range map[string]string{"users": "id", "spaces": "owner", "audit": "user_id"} {
		if n := count(t, a, `SELECT COUNT(*) FROM `+table+` WHERE `+column+`=?`, old.ID); n != 0 {
			t.Errorf("%s에 %d줄 남았다", table, n)
		}
	}
	for _, u := range []User{young, kept, stopped} {
		now(t, a, u)
	}
	if again := signUp(t, a, "오래된 요청"); again.State != StateWaiting {
		t.Errorf("%+v", again)
	}
}
