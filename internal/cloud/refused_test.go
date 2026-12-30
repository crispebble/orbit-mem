package cloud

import (
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// refusedSave runs a write on a connection that was ended.
func refusedSave(t *testing.T, d Dir, a Account) {
	t.Helper()
	if _, err := d.send(a, mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: "l-1"}}); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("끊긴 연결의 쓰기: %v", err)
	}
}

func TestRefused_거절을_받은_때부터_상태가_안다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	s := newServer(t)
	d := s.device("노트북")
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	was := d.State()
	if err := s.accounts.Revoke(s.user.ID, a.Device); err != nil {
		t.Fatal(err)
	}
	refusedSave(t, d, a)
	want := was
	want.Error = ProblemUnauthorized
	if got := d.State(); got != want {
		t.Errorf("상태 %+v, want %+v", got, want)
	}
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(d.state(), past, past); err != nil {
		t.Fatal(err)
	}
	refusedSave(t, d, a)
	if f, err := os.Stat(d.state()); err != nil || !f.ModTime().Equal(past) {
		t.Errorf("이미 아는 거절을 또 적었다: %v", err)
	}
}

// 받기는 상태를 끝에 다시 쓰므로 그것이 도는 동안의 거절은 적지도 기다리지도 않는다.
func TestRefused_받는_중의_거절은_받기를_기다리지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	s := newServer(t)
	d := s.device("노트북")
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	serve := s.http.Config.Handler
	ended := false
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathChanges && !ended {
			ended = true
			if err := s.accounts.Revoke(s.user.ID, a.Device); err != nil {
				t.Error(err)
			}
			start := time.Now()
			refusedSave(t, d, a)
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("받기를 기다렸다: %v", took)
			}
			if st := d.State(); st.Error != "" {
				t.Errorf("받는 중에 상태를 썼다: %+v", st)
			}
		}
		serve.ServeHTTP(w, r)
	})
	if _, err := d.Sync(t.Context(), 0); !errors.Is(err, ErrUnauthorized) || d.State().Error != ProblemUnauthorized {
		t.Errorf("%v %+v", err, d.State())
	}
}

func TestRefused_앞_토큰의_거절은_새_연결에_적지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	s := newServer(t)
	d := s.device("노트북")
	old, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	now, _, err := s.device("새 연결").Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Connect(now); err != nil {
		t.Fatal(err)
	}
	if err := s.accounts.Revoke(s.user.ID, old.Device); err != nil {
		t.Fatal(err)
	}
	refusedSave(t, d, old)
	if st := d.State(); st.Error != "" {
		t.Errorf("%+v", st)
	}
}
