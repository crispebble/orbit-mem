package mcpserver

// 읽기 다리(명세 · orbit-mem 2판 17절, AC-36): Claude auto memory 파일이 memory_find에 h- id·출처 host_memory로 섞여 찾히고
// memory_get이 본문을 준다. 시험은 실제 ~/.claude를 읽지 않고 임시 폴더를 설정 폴더로 쓴다.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func putHostFile(t *testing.T, cfg, enc, name, text string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(cfg, "projects", enc, "memory", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

// AC-36 · TestMemoryFind_Bridge: 30일 안 파일의 낱말로 찾으면 h- id·host_memory 출처로 찾히고 memory_get이 본문을 준다.
// 30일이 지난 파일·지워진 파일·비밀값이 든 파일은 찾히지 않는다.
func TestMemoryFind_Bridge_호스트_기억_파일이_섞여_찾히고_memory_get이_본문을_준다(t *testing.T) {
	cfg := t.TempDir()
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	fresh := putHostFile(t, cfg, "-w-app", "ports.md", "---\nname: 앱 포트\ndescription: 개발 서버 포트\n---\n개발 서버는 zebrafinch 포트 8080을 쓴다\n", time.Hour)
	putHostFile(t, cfg, "-w-app", "old.md", "# 옛 포트\nzebrafinch 옛 설명\n", 40*24*time.Hour)
	putHostFile(t, cfg, "-w-app", "secret.md", "# 키\nzebrafinch 키는 sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEF\n", time.Hour)
	gone := putHostFile(t, cfg, "-w-app", "gone.md", "# 사라질 메모\nzebrafinch 사라질\n", time.Hour)
	if _, err := hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}}); err != nil {
		t.Fatal(err)
	}
	var out FindOut
	call(t, cs, "memory_find", map[string]any{"query": "zebrafinch"}, &out)
	titles := map[string]FindItem{}
	for _, it := range out.Items {
		titles[it.Title] = it
	}
	got, ok := titles["앱 포트"]
	if !ok || len(out.Items) != 2 || !strings.HasPrefix(got.ID, "h-") || got.Source != memory.SourceHostMemory {
		t.Fatalf("find: %+v", out.Items)
	}
	if _, ok := titles["사라질 메모"]; !ok {
		t.Fatalf("the file not yet deleted is found: %+v", out.Items)
	}
	if _, ok := titles["옛 포트"]; ok {
		t.Fatal("a file older than 30 days is found")
	}
	if _, ok := titles["키"]; ok {
		t.Fatal("a file with a secret is found")
	}
	var g GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{got.ID}, "full": true}, &g)
	if len(g.Items) != 1 || !strings.Contains(g.Items[0].Body, "포트 8080") || g.Items[0].ID != got.ID ||
		len(g.Items[0].Sources) != 1 || g.Items[0].Sources[0].Kind != memory.SourceHostMemory || g.Items[0].Sources[0].Ref != fresh {
		t.Fatalf("get: %+v", g.Items)
	}
	// 파일이 지워지면 다음 훑기 전이라도 memory_get은 본문을 주지 않는다. 훑은 뒤에는 찾히지도 않는다.
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	for _, it := range out.Items {
		if it.Title == "사라질 메모" {
			if res := call(t, cs, "memory_get", map[string]any{"ids": []string{it.ID}}, nil); !res.IsError {
				t.Fatalf("a deleted file was read: %s", text(res))
			}
		}
	}
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	call(t, cs, "memory_find", map[string]any{"query": "zebrafinch"}, &out)
	if len(out.Items) != 1 || out.Items[0].Title != "앱 포트" {
		t.Fatalf("after rescan: %+v", out.Items)
	}
}

func TestMemoryFind_Bridge_범위는_here에서_맞춘_폴더만_all에서는_모두_보인다(t *testing.T) {
	cfg := t.TempDir()
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	putHostFile(t, cfg, "-w-app", "a.md", "# 이 앱\nquokka 이 앱 메모\n", time.Hour)
	putHostFile(t, cfg, "-x-other", "b.md", "# 다른 곳\nquokka 다른 곳 메모\n", time.Hour)
	putHostFile(t, cfg, "-nowhere", "c.md", "# 모르는 곳\nquokka 모르는 곳 메모\n", time.Hour)
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app", "/x/other"}})
	titles := func(scope string) string {
		var out FindOut
		call(t, cs, "memory_find", map[string]any{"query": "quokka", "scope": scope}, &out)
		var ts []string
		for _, it := range out.Items {
			ts = append(ts, it.Title)
		}
		return strings.Join(ts, ",")
	}
	if got := titles(""); got != "이 앱" {
		t.Fatalf("here: %q", got)
	}
	if got := titles("global"); got != "" {
		t.Fatalf("global: %q", got)
	}
	if got := titles("all"); !strings.Contains(got, "이 앱") || !strings.Contains(got, "다른 곳") || !strings.Contains(got, "모르는 곳") {
		t.Fatalf("all: %q", got)
	}
}

func TestMemoryFind_Bridge_기억_결과_뒤에_표시와_함께_섞이고_걸러_찾을_때는_빠진다(t *testing.T) {
	cfg := t.TempDir()
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "okapi 서버 포트는 8080", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	putHostFile(t, cfg, "-w-app", "a.md", "# okapi 메모\nokapi 작업 메모\n", time.Hour)
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	var out FindOut
	call(t, cs, "memory_find", map[string]any{"query": "okapi"}, &out)
	if len(out.Items) != 2 || out.Items[0].ID != m.ID || out.Items[0].Source != "" || out.Items[1].Source != memory.SourceHostMemory {
		t.Fatalf("mixed: %+v", out.Items)
	}
	for name, args := range map[string]map[string]any{
		"kinds":  {"query": "okapi", "kinds": []string{"fact"}},
		"tags":   {"query": "okapi", "tags": []string{"x"}},
		"states": {"query": "okapi", "states": []string{"removed"}},
	} {
		call(t, cs, "memory_find", args, &out)
		for _, it := range out.Items {
			if it.Source == memory.SourceHostMemory {
				t.Errorf("%s filter still shows a bridge file: %+v", name, it)
			}
		}
	}
}

// 기억 결과가 한도를 다 채워도 다리 항목은 한도의 4분의 1(여덟 개면 둘)을 얻는다.
func TestMemoryFind_Bridge_기억_결과가_한도를_채워도_다리_항목_자리가_남는다(t *testing.T) {
	cfg := t.TempDir()
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	for i := 0; i < 12; i++ {
		if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "binturong 사실 " + string(rune('가'+i)), Scope: memory.ScopeGlobal,
			Source: memory.Source{Kind: memory.SourceSession, Ref: "s"}}); err != nil {
			t.Fatal(err)
		}
	}
	putHostFile(t, cfg, "-w-app", "a.md", "# binturong 메모\nbinturong 작업 메모\n", time.Hour)
	putHostFile(t, cfg, "-w-app", "b.md", "# binturong 둘째\nbinturong 작업 둘째\n", time.Hour)
	putHostFile(t, cfg, "-w-app", "c.md", "# binturong 셋째\nbinturong 작업 셋째\n", time.Hour)
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	var out FindOut
	call(t, cs, "memory_find", map[string]any{"query": "binturong", "limit": 8}, &out)
	bridge := 0
	for _, it := range out.Items {
		if it.Source == memory.SourceHostMemory {
			bridge++
		}
	}
	if len(out.Items) != 8 || bridge != 2 {
		t.Fatalf("%d items, %d from the bridge", len(out.Items), bridge)
	}
}
