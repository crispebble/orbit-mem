package server

import (
	"errors"
	"testing"
)

func TestSettings_적은_값을_다른_프로세스가_다음_요청에_읽는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	if got, err := a.Settings(); err != nil || got != (Settings{Signup: SignupClosed, MaxAccounts: 50, MaxBytes: 200 << 20}) {
		t.Fatalf("처음 값: %+v %v", got, err)
	}
	want := Settings{Address: publicURL, AddressFrom: "given", Signup: SignupOpen, MaxAccounts: 7, MaxBytes: 10 << 20}
	if err := a.SaveSettings(func(s *Settings) { *s = want }); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Settings(); err != nil || got != want {
		t.Errorf("%+v %v", got, err)
	}
	// 하나만 고치면 나머지는 그대로다: 웹과 명령이 저마다 다른 칸을 고친다
	if err := b.SaveSettings(func(s *Settings) { s.Signup = SignupRequest }); err != nil {
		t.Fatal(err)
	}
	want.Signup = SignupRequest
	if got, err := a.Settings(); err != nil || got != want {
		t.Errorf("%+v %v", got, err)
	}
}

func TestSettings_함께_고쳐도_서로의_값을_덮지_않는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	for i := range 20 {
		n := 100 + i
		together(func() {
			if err := a.SaveSettings(func(s *Settings) { s.MaxAccounts = n }); err != nil {
				t.Error(err)
			}
		}, func() {
			if err := b.SaveSettings(func(s *Settings) { s.MaxBytes = int64(n) << 20 }); err != nil {
				t.Error(err)
			}
		})
		if got, err := a.Settings(); err != nil || got.MaxAccounts != n || got.MaxBytes != int64(n)<<20 {
			t.Fatalf("%d: %+v %v", i, got, err)
		}
	}
}

func TestSaveSettings_범위를_벗어난_값은_아무것도_바꾸지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	before := rowsOf(t, a.db, nil)
	for name, c := range map[string]struct {
		change func(*Settings)
		want   error
	}{
		"모르는 가입 방식":  {func(s *Settings) { s.Signup = "everyone" }, ErrBadSignup},
		"빈 가입 방식":    {func(s *Settings) { s.Signup = "" }, ErrBadSignup},
		"계정 0개":      {func(s *Settings) { s.MaxAccounts = 0 }, ErrBadLimit},
		"계정 10,001개": {func(s *Settings) { s.MaxAccounts = 10001 }, ErrBadLimit},
		"용량 0":       {func(s *Settings) { s.MaxBytes = 0 }, ErrBadLimit}, // 0이 저장되면 「제한 없음」으로 읽힐 수 있다
		"용량 9MB":     {func(s *Settings) { s.MaxBytes = 9 << 20 }, ErrBadLimit},
		"용량이 너무 큼":   {func(s *Settings) { s.MaxBytes = 100001 << 20 }, ErrBadLimit},
		"함께 고친 것":    {func(s *Settings) { s.Signup, s.MaxAccounts = SignupOpen, 0 }, ErrBadLimit},
	} {
		if err := a.SaveSettings(c.change); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := a.SaveSettings(func(s *Settings) { s.AddressFrom = "guessed" }); err == nil {
		t.Error("모르는 주소의 출처를 적었다")
	}
	sameRows(t, "거절", before, rowsOf(t, a.db, nil))
	for _, c := range []func(*Settings){
		func(s *Settings) { s.MaxAccounts, s.MaxBytes = 1, 10<<20 },
		func(s *Settings) { s.MaxAccounts, s.MaxBytes = 10000, 100000<<20 },
	} {
		if err := a.SaveSettings(c); err != nil {
			t.Errorf("끝 값: %v", err)
		}
	}
}

// 올리면서 큰 계정에 맞춘 용량은 범위를 넘을 수 있다. 그 값을 그대로 둔 채 다른 것을 고칠 수 있어야 한다.
func TestSaveSettings_이미_적힌_큰_용량은_그대로_둘_수_있다(t *testing.T) {
	a, _, _ := newAccounts(t)
	if _, err := a.db.Exec(`INSERT INTO settings(key, value) VALUES('max_bytes', ?)`, int64(200000)<<20); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveSettings(func(s *Settings) { s.Signup = SignupOpen }); err != nil {
		t.Error(err)
	}
	if got, err := a.Settings(); err != nil || got.MaxBytes != 200000<<20 || got.Signup != SignupOpen {
		t.Errorf("%+v %v", got, err)
	}
}

// 읽을 수 없는 값을 처음 값이나 「제한 없음」으로 읽지 않는다.
func TestSettings_읽을_수_없는_값은_오류다(t *testing.T) {
	a, _, _ := newAccounts(t)
	for key, value := range map[string]string{"signup": "all", "max_accounts": "many", "max_bytes": "0", "address_from": "elsewhere"} {
		if _, err := a.db.Exec(`DELETE FROM settings; INSERT INTO settings(key, value) VALUES(?, ?)`, key, value); err != nil {
			t.Fatal(err)
		}
		if got, err := a.Settings(); err == nil {
			t.Errorf("%s=%s: %+v", key, value, got)
		}
	}
	if _, err := a.db.Exec(`DELETE FROM settings; INSERT INTO settings(key, value) VALUES('from_a_later_server', '1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Settings(); err != nil {
		t.Errorf("모르는 키: %v", err)
	}
}

// 고치지 않은 칸까지 적으면 그때의 처음 값이 굳어, 처음 값이 바뀐 새 버전에서도 옛 값으로 남는다.
func TestSaveSettings_고친_칸만_적는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	if err := a.SaveSettings(func(s *Settings) { s.MaxAccounts = 7 }); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM settings`); n != 1 || count(t, a, `SELECT COUNT(*) FROM settings WHERE key='max_accounts' AND value='7'`) != 1 {
		t.Errorf("적은 칸 %d", n)
	}
}
