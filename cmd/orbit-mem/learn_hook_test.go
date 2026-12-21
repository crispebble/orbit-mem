package main

// 배우는 정리 지시의 조립(계획 T8, D4): 지시는 Claude Code 호스트이고 훅이 받은 --plugin-version이 정리 에이전트를 싣는 버전일 때만
// 붙는다. 새 훅 플래그는 없다(--plugin-version은 이미 붙어 오는 값이다). 시험은 임시 ORBIT_HOME에서만 돈다.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func TestCleanupAgentAllowed_호스트와_플러그인_버전으로_정한다(t *testing.T) {
	for _, c := range []struct {
		host, plugin string
		want         bool
	}{
		{"claude", "0.21.0", true},
		{"claude", "0.22.3", true},
		{"claude", "0.20.0", false},
		{"claude", "0.9.0", false},
		{"claude", "", false},
		{"claude", "latest", false},
		{"codex", "0.21.0", false},
		{"codex", "9.0.0", false},
		{"", "0.21.0", false},
	} {
		if got := cleanupAgentAllowed(c.host, c.plugin); got != c.want {
			t.Errorf("cleanupAgentAllowed(%q, %q) = %v, 기대 %v", c.host, c.plugin, got, c.want)
		}
	}
}

// dueHome makes a home whose DB has five human sessions two hours old: the cleanup is due.
func dueHome(t *testing.T) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	home(t)
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now().Add(-2 * time.Hour).UnixMilli()
	for i := range memory.LearnMinSessions {
		id := fmt.Sprintf("old-%d", i)
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: id, Prompt: "요청 " + id, At: at}); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "codex", Session: id, Prompt: "요청 " + id, At: at}); err != nil {
			t.Fatal(err)
		}
	}
}

func firstPrompt(t *testing.T, hostName, pluginVersion string) (out string, locks int) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dueHome(t)
	args := func(ev string) []string {
		a := []string{"hook", ev, "--host", hostName}
		if pluginVersion != "" {
			a = append(a, "--plugin-version", pluginVersion)
		}
		return a
	}
	if _, _, code := run(t, `{"session_id":"s-1","cwd":"/tmp","source":"startup","hook_event_name":"SessionStart"}`, args("session-start")...); code != 0 {
		t.Fatalf("session-start code %d", code)
	}
	out, _, code := run(t, `{"session_id":"s-1","cwd":"/tmp","prompt":"배포 순서를 정리해 줘","hook_event_name":"UserPromptSubmit"}`, args("prompt")...)
	if code != 0 {
		t.Fatalf("prompt code %d", code)
	}
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM learn_runs`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	return out, locks
}

func TestHook_첫_요청의_지시는_Claude_Code이고_플러그인_버전이_충분할_때만_붙는다(t *testing.T) {
	out, locks := firstPrompt(t, "claude", "0.21.0")
	if !strings.Contains(out, "orbit-mem:cleanup") || locks != 1 {
		t.Fatalf("0.21.0 훅: 지시 %q, 잠금 %d", out, locks)
	}
	for _, c := range []struct{ host, plugin string }{{"claude", "0.20.0"}, {"claude", ""}, {"codex", "0.21.0"}, {"codex", "0.22.0"}} {
		out, locks := firstPrompt(t, c.host, c.plugin)
		if strings.Contains(out, "orbit-mem:cleanup") || locks != 0 {
			t.Fatalf("%s %q: 지시가 붙거나 잠금이 잡혔다: %q 잠금 %d", c.host, c.plugin, out, locks)
		}
	}
}
