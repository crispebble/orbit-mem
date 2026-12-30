package cloud

import (
	"errors"
	"testing"
)

// 주소를 옮길 때만 「같은 서버」를 보지 않는다. 연결 번호나 계정이 다르면 아무것도 바꾸지 않는다.
func TestMove_같은_연결과_계정일_때만_주소를_바꾼다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	was, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	was.User = "u-1"
	if err := d.writeJSON(d.account(), was); err != nil {
		t.Fatal(err)
	}
	next := Account{URL: "https://mem.example.com", Token: "omd_new", Device: was.Device, Name: "노트북", User: "u-1", ConnectedAt: 5}
	for name, change := range map[string]func(a *Account){
		"다른 연결": func(a *Account) { a.Device = "d-other" },
		"다른 계정": func(a *Account) { a.User = "u-2" },
	} {
		got := next
		change(&got)
		if _, err := d.Move(was.Device, func() (Account, error) { return got, nil }); !errors.Is(err, ErrOtherConnection) {
			t.Errorf("%s: %v", name, err)
		}
		if now, _, _ := d.Account(); now != was {
			t.Errorf("%s: %+v", name, now.Device)
		}
	}
	kept, err := d.Move(was.Device, func() (Account, error) { return next, nil })
	now, _, _ := d.Account()
	want := was
	want.URL, want.Token = next.URL, next.Token
	if err != nil || kept != want || now != want {
		t.Errorf("%v %+v", err, now.URL)
	}
}
