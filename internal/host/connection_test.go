package host_test

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func folderAt(dir string) map[string]any {
	return map[string]any{"where": map[string]any{"key": dir, "kind": "folder", "home": "/home/ha"}}
}

func (f fakeAdapter) over(connection string) fakeAdapter {
	f.opts.Connection = connection
	return f
}

// 두 기기의 같은 경로는 다른 폴더다: 서로의 기억이 보이지 않고, 같은 주제여도 서로 대체하지 않는다.
func TestConnection_같은_경로의_두_기기는_섞이지_않는다(t *testing.T) {
	e := serverEnv(t)
	s := e.store()
	one, two := e.adapter("s-1").over(memory.DeviceConnection("dev-1")), e.adapter("s-2").over(memory.DeviceConnection("dev-2"))
	at := folderAt("/home/ha/app")
	for _, applies := range []string{"repo", "product:?", "repo:/home/ha/app"} { // 경로를 직접 대도 자기 기기의 폴더다

		for name, a := range map[string]fakeAdapter{"dev-1": one, "dev-2": two} {
			in := portFact(applies)
			in["topic"], in["title"] = "포트 "+applies, "포트 "+name+" "+applies
			out, err := tool[mcpserver.SaveOut](t, a, at, "memory_save", in)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Superseded) > 0 {
				t.Errorf("%s %s: 다른 기기의 기억을 대체했다 %v", name, applies, out.Superseded)
			}
			m, gerr := s.Get(out.Memory.ID)
			if gerr != nil || m.Project != "@"+name+"/home/ha/app" {
				t.Errorf("%s %s: 폴더 %q %v", name, applies, m.Project, gerr)
			}

		}
	}
	for name, a := range map[string]fakeAdapter{"dev-1": one, "dev-2": two} {
		out, err := tool[mcpserver.FindOut](t, a, folderAt("/home/ha/app/web"), "memory_find", map[string]any{"query": "포트"})
		if err != nil || len(out.Items) != 3 {
			t.Fatalf("%s: %d건 %v", name, len(out.Items), err)
		}
		for _, it := range out.Items {
			if !strings.Contains(it.Title, name) {
				t.Errorf("%s에게 %s가 보인다", name, it.Title)
			}
		}
	}
}

// 원장 줄은 어느 연결이 바꿨는지 남긴다. 요청으로는 정하지 못한다. 웹은 저장하지 못하므로 다른 연결이 저장한 것을 되돌린다.
func TestConnection_원장에_쓴_연결이_남는다(t *testing.T) {
	e := serverEnv(t)
	s := e.store()
	at := map[string]any{"where": remoteAt("/home/ha/app"), "connection": "dev:거짓"}
	logged := func(what, id, want string) {
		t.Helper()
		l, err := s.LedgerEntry(id)
		if err != nil || l.Connection != want {
			t.Errorf("%s: 연결 %q, 기대 %q (%v)", what, l.Connection, want, err)
		}
	}
	for _, c := range []struct{ save, revert, saved, reverted string }{
		{"", "", memory.ConnectionLocal, memory.ConnectionLocal},
		{memory.DeviceConnection("dev-1"), memory.DeviceConnection("dev-1"), "dev:dev-1", "dev:dev-1"},
		{memory.DeviceConnection("dev-1"), memory.WebConnection("u-1"), "dev:dev-1", "web:u-1"},
	} {
		in := portFact("repo")
		in["title"], in["topic"] = "포트 "+c.reverted, c.reverted
		saved, err := tool[mcpserver.SaveOut](t, e.adapter("s-1").over(c.save), at, "memory_save", in)
		if err != nil {
			t.Fatal(err)
		}
		reverted, err := tool[mcpserver.RevertOut](t, e.adapter("s-1").over(c.revert), at, "memory_revert", map[string]any{"change": saved.ChangeID})
		if err != nil {
			t.Fatal(err)
		}
		logged("저장 "+c.reverted, saved.ChangeID, c.saved)
		logged("되돌리기 "+c.reverted, reverted.ChangeID, c.reverted)
	}
}
