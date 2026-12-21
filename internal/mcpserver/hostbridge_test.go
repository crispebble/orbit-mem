package mcpserver

// 읽기 다리(명세 · orbit-mem 2판 17절, AC-36): Claude auto memory 파일이 memory_find에 h- id·출처 host_memory로 섞여 찾히고
// memory_get이 본문을 준다. 시험은 실제 ~/.claude를 읽지 않고 임시 폴더를 설정 폴더로 쓴다.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// resolvedTemp is a temporary folder with its links resolved: the bridge keeps real paths.
func resolvedTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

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
	cfg := resolvedTemp(t)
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
	// 파일이 지워지면 다음 훑기 전이라도 찾히지 않고 읽히지도 않는다(명세 17절: 지워졌거나 30일이 지난 파일은 색인에서 뺀다).
	var goneID string
	for _, it := range out.Items {
		if it.Title == "사라질 메모" {
			goneID = it.ID
		}
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	call(t, cs, "memory_find", map[string]any{"query": "zebrafinch"}, &out)
	if len(out.Items) != 1 || out.Items[0].Title != "앱 포트" {
		t.Fatalf("a deleted file is found before the rescan: %+v", out.Items)
	}
	if res := call(t, cs, "memory_get", map[string]any{"ids": []string{goneID}}, nil); !res.IsError {
		t.Fatalf("a deleted file was read: %s", text(res))
	}
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	call(t, cs, "memory_find", map[string]any{"query": "zebrafinch"}, &out)
	if len(out.Items) != 1 || out.Items[0].Title != "앱 포트" {
		t.Fatalf("after rescan: %+v", out.Items)
	}
}

// N-1(a): 고른 줄이 파일 없음·30일 지남이면 빼고 다음 후보로 채운다.
func TestMemoryFind_Bridge_죽은_줄은_빼고_다음_후보로_채운다(t *testing.T) {
	cfg := resolvedTemp(t)
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	var ps []string
	for i, n := range []string{"a", "b", "c"} { // a가 가장 새것이라 먼저 고르는 줄이 죽은 줄이다
		ps = append(ps, putHostFile(t, cfg, "-w-app", n+".md", "# "+n+" 메모\nmongoose "+n+" 메모\n", time.Duration(i+1)*time.Hour))
	}
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	os.Remove(ps[0])
	old := time.Now().Add(-40 * 24 * time.Hour)
	os.Chtimes(ps[1], old, old)
	var out FindOut
	call(t, cs, "memory_find", map[string]any{"query": "mongoose", "limit": 1}, &out)
	if len(out.Items) != 1 || out.Items[0].Title != "c 메모" {
		t.Fatalf("%+v", out.Items)
	}
}

// N-3: h- id는 읽기 전용이다. 쓰기 도구의 대상·supersedes·links에 주면 오류이고 기억도 원장도 그대로다.
func TestBridgeID_쓰기_도구에_주면_오류이고_기억과_원장이_그대로다(t *testing.T) {
	cfg := resolvedTemp(t)
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "기준 사실", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession, Ref: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	p := putHostFile(t, cfg, "-w-app", "a.md", "# 다리 메모\nbridgeword\n", time.Hour)
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	h := memory.BridgeID(p)
	count := func() (int, int) {
		var a, b int
		s.DB().QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&a)
		s.DB().QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&b)
		return a, b
	}
	m0, l0 := count()
	for name, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"update edit":     {"memory_update", map[string]any{"id": h, "action": "edit", "body": "바꿈"}},
		"update pin":      {"memory_update", map[string]any{"id": h, "action": "pin"}},
		"update remove":   {"memory_update", map[string]any{"id": h, "action": "remove"}},
		"update link":     {"memory_update", map[string]any{"id": m.ID, "link": []map[string]any{{"id": h}}}},
		"save supersedes": {"memory_save", map[string]any{"kind": "fact", "title": "새 사실", "body": "내용", "appliesTo": "user", "supersedes": []string{h}, "source": map[string]any{"kind": "session", "ref": "s"}}},
		"save links":      {"memory_save", map[string]any{"kind": "fact", "title": "새 사실2", "body": "내용", "appliesTo": "user", "links": []map[string]any{{"id": h}}, "source": map[string]any{"kind": "session", "ref": "s"}}},
	} {
		res := call(t, cs, c.tool, c.args, nil)
		if !res.IsError {
			t.Errorf("%s: no error: %s", name, text(res))
		}
		if m1, l1 := count(); m1 != m0 || l1 != l0 {
			t.Errorf("%s: memories %d→%d ledger %d→%d", name, m0, m1, l0, l1)
		}
	}
}
func TestMemoryFind_Bridge_범위는_here에서_맞춘_폴더만_all에서는_모두_보인다(t *testing.T) {
	cfg := resolvedTemp(t)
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
	cfg := resolvedTemp(t)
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
	cfg := resolvedTemp(t)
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

// N-7: 죽은 줄이 후보 창보다 많아도 뒤의 살아 있는 파일이 바로 찾히고, 죽은 줄을 봤으면 다음 세션 시작이 바로 다시 훑게 한다.
func TestMemoryFind_Bridge_죽은_줄_마흔_개_뒤의_살아_있는_파일도_바로_찾힌다(t *testing.T) {
	cfg := resolvedTemp(t)
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	var dead []string
	for i := 0; i < 40; i++ {
		dead = append(dead, putHostFile(t, cfg, "-w-app", fmt.Sprintf("d%02d.md", i), "# 죽은 "+fmt.Sprint(i)+"\nwombatword 죽은 메모\n", time.Duration(i+1)*time.Minute))
	}
	putHostFile(t, cfg, "-w-app", "live.md", "# 산 메모\nwombatword 산 메모\n", 5*time.Hour)
	hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}})
	for _, p := range dead {
		os.Remove(p)
	}
	s.BridgeMarkTried()
	var out FindOut
	call(t, cs, "memory_find", map[string]any{"query": "wombatword"}, &out)
	if len(out.Items) != 1 || out.Items[0].Title != "산 메모" {
		t.Fatalf("%+v", out.Items)
	}
	if s.Meta("hostbridge.tried_at") != "" {
		t.Fatal("a dead line was seen but the next session start would not rescan")
	}
}
