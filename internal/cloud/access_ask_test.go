package cloud

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/server"
)

func shortAsk(t *testing.T, wait, quiet time.Duration) {
	t.Helper()
	w, q := AskWait, askQuiet
	AskWait, askQuiet = wait, quiet
	t.Cleanup(func() { AskWait, askQuiet = w, q })
}

// 답이 없는 서버는 한 번만 기다리고, 그 뒤 잠시 동안은 묻지 않는다.
func TestAsk_답이_없으면_한_번만_기다리고_잠시_묻지_않는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.accounts.SetAccess(s.user.ID, a.Device, server.AccessRead); err != nil {
		t.Fatal(err)
	}
	if err := d.KeepAccess(a.Device, cloudapi.AccessRead); err != nil {
		t.Fatal(err)
	}
	serve := s.http.Config.Handler
	var asked atomic.Int32
	var silent atomic.Bool
	silent.Store(true)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if silent.Load() {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		serve.ServeHTTP(w, r)
	})
	shortAsk(t, 200*time.Millisecond, time.Hour)
	confirm := func() bool {
		t.Helper()
		c := space(t, d)
		if !c.ReadOnly || c.Confirm == nil {
			t.Fatalf("%+v", c)
		}
		_, ok := c.Confirm()
		return ok
	}
	begin := time.Now()
	for range 4 {
		if confirm() {
			t.Error("답이 없는데 쓸 수 있다고 한다")
		}
	}
	if n, took := asked.Load(), time.Since(begin); n != 1 || took > time.Second {
		t.Errorf("%d번 묻고 %s 걸렸다", n, took)
	}
	// 잠시가 지나면 다시 묻는다
	askQuiet = 0
	shortAway(t, 0)
	if confirm() || asked.Load() != 2 {
		t.Errorf("다시 묻지 않았다: %d", asked.Load())
	}
	// 그새 받기가 답을 들었으면 더 쉬지 않는다
	askQuiet, awayFor = time.Hour, time.Hour
	silent.Store(false)
	if _, err := d.Sync(t.Context(), 0); err != nil || !d.ReadOnly() {
		t.Fatal(err)
	}
	if err := s.accounts.SetAccess(s.user.ID, a.Device, server.AccessWrite); err != nil {
		t.Fatal(err)
	}
	if !confirm() || d.ReadOnly() {
		t.Error("답을 받은 뒤에도 묻지 않았다")
	}
}

// 바로 끊긴 것도 끊긴 것이다: 잠시 묻지 않고 알던 대로 답하고, 그 뒤에 다시 묻는다.
func TestAsk_바로_실패해도_잠시_묻지_않는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.KeepAccess(a.Device, cloudapi.AccessRead); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	s.http.Config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked.Add(1)
		panic(http.ErrAbortHandler)
	})
	for i, asks := range []bool{true, false, true} {
		if i == 2 {
			shortAway(t, 0)
		}
		before := asked.Load() // 클라이언트가 GET을 스스로 다시 보낼 수 있어 번마다 센다
		if _, ok := space(t, d).Confirm(); ok {
			t.Error("답이 없는데 쓸 수 있다고 한다")
		}
		if (asked.Load() != before) != asks {
			t.Errorf("%d번째에 물었나 %v", i+1, !asks)
		}
	}
}

func TestAsk_배우기를_시작할지_볼_때는_서버에_묻지_않는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.KeepAccess(a.Device, cloudapi.AccessRead); err != nil {
		t.Fatal(err)
	}
	s.http.Config.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("물었다: %s", r.URL.Path) })
	c := space(t, d)
	c.Early()
	if c.Fresh != nil {
		t.Error("읽기 전용인데 받기를 기다린다")
	}
}
