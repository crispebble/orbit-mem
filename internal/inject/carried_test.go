package inject

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func opened(t *testing.T, path string) *memory.Store {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// 다시 만든 묶음이 낡은 미리 본 파일의 글을 실었으면, 그 파일을 복사한 뒤의 서버 줄은 말한 것이 아니다.
func TestSessionBundles_낡은_미리_본_파일로_다시_만든_묶음은_그_뒤의_핵심_바뀜을_말한_것으로_치지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	local := opened(t, filepath.Join(dir, "local.db"))
	mine := quoteRule(t, local, "이 컴퓨터의 핵심", "mine")
	if _, err := local.Pin(mine.ID, memory.Who{Actor: memory.ActorUser}); err != nil {
		t.Fatal(err)
	}
	replica := filepath.Join(dir, "replica.db")
	server := opened(t, replica)
	core := quoteRule(t, server, "옛 제목", "deploy")
	if _, err := server.Pin(core.ID, memory.Who{Actor: memory.ActorUser}); err != nil {
		t.Fatal(err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	ahead := filepath.Join(dir, "ahead.db")
	b, err := os.ReadFile(replica)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ahead, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := opened(t, ahead).MarkAhead(); err != nil {
		t.Fatal(err)
	}
	view := func() *memory.Store {
		s, _, err := memory.OpenAhead(replica, ahead)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	cfg := config.Default()
	start := func(session string) Injection {
		return SessionBundles(local, &Cloud{Store: view()}, false, cfg, place.Folder{}, "claude", session, nil)
	}
	if got := start("first").Text; !strings.Contains(got, "옛 제목") {
		t.Fatalf("핵심이 없다:\n%s", got)
	}
	server = opened(t, replica)
	title := "새 제목"
	if _, err := server.Update(memory.UpdateInput{ID: core.ID, Title: &title, Who: memory.Who{Actor: memory.ActorAI, Session: "elsewhere"}, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
	if _, err := local.SetState(mine.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	start("second")
	if got := start("first").Text; !strings.Contains(got, "옛 제목") || strings.Contains(got, "이 컴퓨터의 핵심") {
		t.Fatalf("다시 만든 묶음:\n%s", got)
	}
	cloud := &Cloud{Store: view()}
	got := PromptInjectionFor(local, cfg, place.Folder{}, "알겠습니다", "claude", "first", Options{Cloud: cloud}).Text
	if !strings.Contains(got, "상시 핵심 바뀜: 고침 — 새 제목") {
		t.Errorf("새 제목을 듣지 못한다:\n%s", got)
	}
}

// aheadView is what a computer reads of a server with two core memories while a change of the first waits to be sent.
func aheadView(t *testing.T) (view *memory.Store, core []memory.Memory) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	replica := filepath.Join(dir, "replica.db")
	server := opened(t, replica)
	for _, title := range []string{"핵심 하나", "핵심 둘"} {
		m := quoteRule(t, server, title, title)
		if _, err := server.Pin(m.ID, memory.Who{Actor: memory.ActorUser}); err != nil {
			t.Fatal(err)
		}
	}
	server.Close()
	b, err := os.ReadFile(replica)
	if err != nil {
		t.Fatal(err)
	}
	ahead := filepath.Join(dir, "ahead.db")
	if err := os.WriteFile(ahead, b, 0o600); err != nil {
		t.Fatal(err)
	}
	a := opened(t, ahead)
	if err := a.MarkAhead(); err != nil {
		t.Fatal(err)
	}
	if core, err = a.Core(memory.ScopeGlobal); err != nil {
		t.Fatal(err)
	}
	for _, m := range core { // 둘 다 끊긴 동안 고친다
		body := "고친 " + m.Title
		if _, err := a.Update(memory.UpdateInput{ID: m.ID, Body: &body, Who: memory.Who{Actor: memory.ActorAI, Session: "w"}, Action: "edit"}); err != nil {
			t.Fatal(err)
		}
	}
	view, _, err = memory.OpenAhead(replica, ahead)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { view.Close() })
	if core, err = view.Core(memory.ScopeGlobal); err != nil {
		t.Fatal(err)
	}
	return view, core
}

// coreRoom is the room the heading and the entries of ms take, and no more.
func coreRoom(ms ...memory.Memory) int {
	n := runes("[" + Label + " 기억 · 상시 핵심] 모든 일에 늘 지키는 사용자의 방식이다.\n")
	for _, m := range ms {
		n += runes(memory.CoreEntry(m))
	}
	return n
}

func TestSessionStart_표시_줄은_핵심을_밀어내지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	view, core := aheadView(t)
	limit := coreRoom(core...)
	got := sessionStartFor(view, config.Default(), place.Folder{}, limit, bundleForm{limit: limit, cloud: true, told: true})
	if len(got.MemoryIDs) != 2 || !strings.Contains(got.Text, core[1].Title) || got.Chars > limit {
		t.Errorf("둘째 핵심이 빠졌거나 자리를 넘었다(%d/%d):\n%s", got.Chars, limit, got.Text)
	}
	// 자리가 있으면 표시 줄이 붙는다.
	wide := limit + 100
	if got := sessionStartFor(view, config.Default(), place.Folder{}, wide, bundleForm{limit: wide, cloud: true, told: true}); strings.Count(got.Text, "※ 아직 보내지 않음") != 2 {
		t.Errorf("%s", got.Text)
	}
}

func TestSessionBundle_한도에_빠진_핵심은_들은_것이_아니다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	view, core := aheadView(t)
	limit := coreRoom(core[0])
	got := bundleIn(view, config.Default(), place.Folder{}, "claude", "s", nil, bundleForm{limit: limit, cloud: true, told: true})
	if !slices.Equal(got.MemoryIDs, []string{core[0].ID}) {
		t.Fatalf("%v", got.MemoryIDs)
	}
	heard := view.SessionMarks("claude", "s", markHeardUnsent)
	for _, c := range []struct {
		m    memory.Memory
		want int
	}{{core[0], 1}, {core[1], 0}} {
		n := 0
		for key := range heard {
			if strings.HasSuffix(key, "|"+memory.Fingerprint(c.m)) {
				n++
			}
		}
		if n != c.want {
			t.Errorf("%s: %d번 (%v)", c.m.Title, n, heard)
		}
	}
}
