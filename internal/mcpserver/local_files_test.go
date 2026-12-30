package mcpserver

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 끈 저장소의 도구는 부른 쪽이 댄 경로를 읽지 않는다: 재확인도 해시도 없이 저장만 된다. 켜면 둘 다 남는다(대조).
func TestSave_LocalFiles를_끄면_출처의_파일을_읽지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	e := newRootEnv(t)
	dir := e.repo(t, filepath.Join(e.home, "app"), "")
	file := e.file(t, filepath.Join(dir, "deploy.md"))
	cs, s := connectWith(t, optionsFor(dir))
	for _, on := range []bool{true, false} {
		s.LocalFiles = on
		for kind, read := range map[string]func(memory.Memory) bool{
			memory.SourceVerification: func(m memory.Memory) bool { return recheckedOf(t, s, m.ID) },
			memory.SourceFile:         func(m memory.Memory) bool { return m.Sources[0].Hash != "" },
		} {
			var out SaveOut
			title := "배포 방법 " + kind
			if on {
				title = "켠 " + title
			}
			call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": title, "body": "release.sh로 배포한다",
				"source": map[string]any{"kind": kind, "ref": file, "excerpt": rootLine}}, &out)
			if !out.Saved {
				t.Fatalf("%s %v: 저장되지 않았다 %+v", kind, on, out)
			}
			m, err := s.Get(out.Memory.ID)
			if err != nil || len(m.Sources) != 1 {
				t.Fatalf("%v %+v", err, m.Sources)
			}
			if got := read(m); got != on {
				t.Errorf("%s: LocalFiles %v인데 파일을 읽은 흔적 %v", kind, on, got)
			}
		}
	}
}

// 끈 저장소에서는 호스트 기억 파일이 찾기와 읽기 어디에도 나오지 않는다. 색인에 줄이 있어도 같다.
func TestMemoryFind_Bridge_LocalFiles를_끄면_나오지_않는다(t *testing.T) {
	cfg := resolvedTemp(t)
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	putHostFile(t, cfg, "-w-app", "ports.md", "# 앱 포트\nzebrafinch 포트 8080\n", time.Hour)
	if _, err := hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}}); err != nil {
		t.Fatal(err)
	}
	find := func() []FindItem {
		var out FindOut
		call(t, cs, "memory_find", map[string]any{"query": "zebrafinch"}, &out)
		return out.Items
	}
	on := find()
	if len(on) != 1 {
		t.Fatalf("시험 전제: 켜면 찾힌다: %v", on)
	}
	s.LocalFiles = false
	if off := find(); len(off) != 0 {
		t.Errorf("찾기: %v", off)
	}
	if res := call(t, cs, "memory_get", map[string]any{"ids": []string{on[0].ID}}, nil); !res.IsError {
		t.Errorf("읽기: %s", text(res))
	}
}
