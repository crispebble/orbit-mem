package cloud

import (
	"context"
	"errors"
	"net/http/httptest"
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
	if _, err := d.Sync(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	// 새 주소는 같은 서버를 가리키는 두 번째 서버다
	again := httptest.NewServer(s.http.Config.Handler)
	t.Cleanup(again.Close)
	next := Account{URL: again.URL, Token: was.Token, Device: was.Device, Name: "노트북", User: "u-1", ConnectedAt: 5}
	for name, change := range map[string]func(a *Account){
		"다른 연결": func(a *Account) { a.Device = "d-other" },
		"다른 계정": func(a *Account) { a.User = "u-2" },
	} {
		got := next
		change(&got)
		if _, err := d.Move(context.Background(), was.Device, func() (Account, error) { return got, nil }); !errors.Is(err, ErrOtherConnection) {
			t.Errorf("%s: %v", name, err)
		}
		if now, _, _ := d.Account(); now != was {
			t.Errorf("%s: %+v", name, now.Device)
		}
	}
	kept, err := d.Move(context.Background(), was.Device, func() (Account, error) { return next, nil })
	now, _, _ := d.Account()
	want := was
	want.URL, want.Token = next.URL, next.Token
	if err != nil || kept != want || now != want {
		t.Errorf("%v %+v", err, now.URL)
	}
}

// 새 주소의 서버가 이 컴퓨터가 받은 사본의 서버라고 확인될 때만 옮긴다.
func TestMove_같은_서버인지_확인하지_못하면_옮기지_않는다(t *testing.T) {
	s, other := newServer(t), newServer(t)
	other.save("남의 기억")
	d := s.device("노트북")
	was, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	move := func(url, token string) error {
		_, err := d.Move(context.Background(), was.Device, func() (Account, error) {
			return Account{URL: url, Token: token, Device: was.Device, Name: was.Name}, nil
		})
		if now, _, _ := d.Account(); now != was {
			t.Errorf("옮겼다: %s", now.URL)
		}
		return err
	}
	again := httptest.NewServer(s.http.Config.Handler)
	t.Cleanup(again.Close)
	if err := move(again.URL, was.Token); !errors.Is(err, ErrNotSameServer) {
		t.Errorf("사본이 없는데: %v", err)
	}
	if _, err := d.Sync(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	theirs, _, err := other.device("남").Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := move(other.http.URL, theirs.Token); !errors.Is(err, ErrNotSameServer) {
		t.Errorf("남의 서버: %v", err)
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	if err := move(gone.URL, was.Token); !errors.Is(err, ErrUnchecked) {
		t.Errorf("닿지 않는 서버: %v", err)
	}
}
