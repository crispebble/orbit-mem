package cloud

import (
	"net/http"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/server"
)

func space(t *testing.T, d Dir) mcpserver.Cloud {
	t.Helper()
	c, ok := d.Space(func() place.Map { return nil })
	if !ok || c.Broken != nil {
		t.Fatal(c.Broken)
	}
	return c
}

func TestAccess_읽기_전용이면_아무것도_서버로_두지_않는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	if _, err := d.Choose(func(c *Choice) error { c.All = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if c := space(t, d); c.ReadOnly || !c.Takes("user") || !c.LearnSkips("project:github.com/a/b") {
		t.Error("권한을 모를 때는 읽기·쓰기다")
	}
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.KeepAccess(a.Device, cloudapi.AccessRead); err != nil {
		t.Fatal(err)
	}
	if c := space(t, d); !c.ReadOnly || c.Takes("user") || c.LearnSkips("project:github.com/a/b") || c.Send == nil {
		t.Error("읽기 전용인데 서버로 둔다")
	}
	if c, err := d.Choice(); err != nil || !c.All {
		t.Errorf("고른 것이 달라졌다: %+v %v", c, err)
	}
	// 다른 연결의 것은 없는 것으로 본다
	if err := d.KeepAccess("d-other", cloudapi.AccessRead); err != nil {
		t.Fatal(err)
	}
	if d.ReadOnly() {
		t.Error("다른 연결의 권한을 따랐다")
	}
}

// 받기는 오래 걸려 끝에 상태를 다시 쓴다: 그동안 알게 된 권한이 그것에 지워지지 않는다.
func TestAccess_긴_받기_도중에_바뀐_권한이_남는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	serve := s.http.Config.Handler
	changed := false
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathChanges && !changed {
			changed = true
			if err := s.accounts.SetAccess(s.user.ID, a.Device, server.AccessRead); err != nil {
				t.Error(err)
			}
			// 다른 프로세스의 저장이 거절되며 권한을 적는다
			if _, err := d.send(a, mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: "l-1"}}); err != mcpserver.ErrReadOnly {
				t.Errorf("%v", err)
			}
			if !d.ReadOnly() {
				t.Error("거절의 답에서 권한을 적지 않았다")
			}
		}
		serve.ServeHTTP(w, r)
	})
	if _, err := d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if !d.ReadOnly() || d.State().OK == 0 {
		t.Errorf("받기 뒤에 권한이 지워졌다: %+v", d.State())
	}
}
