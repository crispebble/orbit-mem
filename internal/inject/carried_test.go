package inject

import (
	"os"
	"path/filepath"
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
