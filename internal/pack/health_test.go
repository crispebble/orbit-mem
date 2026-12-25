package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func (b *box) set() *config.SearchPack {
	b.t.Helper()
	c, err := b.load()
	if err != nil {
		b.t.Fatal(err)
	}
	return c.SearchPack
}

func TestInspect_상태마다_말하고_아무것도_만들지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약 해지")
	b.save("백업 복구")
	look := func(state string, vectors int, problems ...string) Status {
		t.Helper()
		before := homeFiles(t, b.home)
		s := Inspect(b.home, b.set())
		if after := homeFiles(t, b.home); after != before {
			t.Errorf("홈이 바뀌었다:\n%s\n%s", before, after)
		}
		ids := []string{}
		for _, p := range s.Problems {
			ids = append(ids, p.ID)
		}
		if s.State != state || s.Vectors != vectors || !s.Counted || strings.Join(ids, " ") != strings.Join(problems, " ") {
			t.Errorf("%+v, 문제 %v; want %s, 벡터 %d, 문제 %v", s, ids, state, vectors, problems)
		}
		return s
	}
	if s := look(StateOn, 0); s.Total != 2 || s.Model != "m" || s.Bytes == 0 {
		t.Errorf("%+v", s)
	}
	b.work()
	look(StateOn, 2)
	b.turn(false)
	look(StateOff, 2)
	b.turn(true)

	b.behave(fake{Start: "exit"})
	b.save("안내")
	if err := Work(t.Context(), b.home); err == nil {
		t.Fatal("실패하지 않았다")
	}
	if s := look(StateProblem, 2, "encoder"); !strings.Contains(s.LastError, "no such file") || s.LastErrorAt == nil || s.Problems[0].Fix != "orbit-mem pack on" {
		t.Errorf("%+v", s)
	}
	head := filepath.Join(b.dir, manifest.HeadFile)
	was, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(head, []byte(strings.Repeat("x", len(was))), 0o600); err != nil { // 크기는 같다
		t.Fatal(err)
	}
	if s := look(StateProblem, 2, "files"); s.Problems[0].Fix != "orbit-mem pack install" {
		t.Errorf("%+v", s.Problems[0])
	}
	if err := os.WriteFile(head, []byte("longer than it was"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := look(StateProblem, 2, "files"); s.Problems[0].Fix != "orbit-mem pack install" {
		t.Errorf("%+v", s.Problems[0])
	}
	if err := os.RemoveAll(b.dir); err != nil {
		t.Fatal(err)
	}
	look(StateProblem, 0, "files")
	t.Cleanup(SwapCatalog(nil))
	look(StateProblem, 0, "unusable")
	b.choose(nil)
	if s := Inspect(b.home, b.set()); s.State != StateNone || s.Bytes == 0 || len(s.Problems) != 0 {
		t.Errorf("%+v", s)
	}
}

func TestInspect_거듭_실패한_기억을_센다(t *testing.T) {
	b := newBox(t)
	b.save("계약 해지")
	b.save("안내 실패할 기억")
	b.behave(fake{On: "실패할", Do: "error"})
	for range 4 {
		_ = Work(t.Context(), b.home)
	}
	if s := Inspect(b.home, b.set()); s.Vectors != 1 || s.Total != 2 || s.Skipped != 1 || s.State != StateOn {
		t.Errorf("%+v", s)
	}
}

func TestNotice_오류가_새로_생길_때마다_한_번만_알린다(t *testing.T) {
	b := newBox(t)
	notice := func(want string) {
		t.Helper()
		testtier.Heavy(t, "file SQLite")
		if got := Notice(b.home, b.set()); got != want {
			t.Fatalf("알림 %q, want %q", got, want)
		}
	}
	notice("") // 벡터 파일이 없다
	if _, err := os.Stat(b.vectorsPath()); err == nil {
		t.Fatal("벡터 파일을 만들었다")
	}
	b.save("계약 해지")
	b.work()
	notice("")
	b.behave(fake{Start: "exit"})
	b.save("백업 복구")
	_ = Work(t.Context(), b.home)
	b.turn(false)
	notice("")
	b.turn(true)
	unlock, ok, err := Lock(b.home, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	notice("") // 도는 채우기를 막지 않고, 알렸다고 적지 못했으니 다음에 알린다
	unlock()
	notice("encoder")
	notice("")
	_ = Work(t.Context(), b.home) // 같은 오류가 이어진다
	notice("")
	b.behave(fake{})
	b.work()
	notice("")
	time.Sleep(2 * time.Millisecond) // 두 오류의 시각이 다르게
	b.behave(fake{Start: "exit"})
	b.save("안내")
	_ = Work(t.Context(), b.home)
	notice("encoder")
	notice("")
}

func TestNotice_파일이_없거나_쓸_수_없는_버전도_한_번_알린다(t *testing.T) {
	want := map[string]string{"파일": "files", "버전": "unusable"}
	for name, breakIt := range map[string]func(*testing.T, *box){
		"파일": func(t *testing.T, b *box) {
			if err := os.Remove(filepath.Join(b.dir, manifest.FileName)); err != nil {
				t.Fatal(err)
			}
		},
		"버전": func(t *testing.T, _ *box) { t.Cleanup(SwapCatalog(nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.save("계약 해지")
			b.work()
			breakIt(t, b)
			if Notice(b.home, b.set()) != want[name] || Notice(b.home, b.set()) != "" {
				t.Fatal("한 번 알리지 않았다")
			}
		})
	}
}

func TestNotice_확장팩이_없으면_아무것도_열지_않는다(t *testing.T) {
	testtier.Heavy(t, "file SQLite")
	home := filepath.Join(t.TempDir(), "none")
	if Notice(home, nil) != "" || Notice(home, &config.SearchPack{Name: "x", Version: "1"}) != "" {
		t.Fatal("알렸다")
	}
	if s := Inspect(home, nil); s.State != StateNone || s.Bytes != 0 {
		t.Fatalf("%+v", s)
	}
	if _, err := os.Stat(home); err == nil {
		t.Fatal("홈이 생겼다")
	}
}
