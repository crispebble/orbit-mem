package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 턴 끝(Stop) 훅과 정리 에이전트 허용 훅의 조립(계획 T3). 시험은 임시 ORBIT_HOME에서만 돈다.

// Stop 훅은 기록을 읽어 사람 말을 남기고 아무것도 출력하지 않는다(V-6). 같은 기록을 다시 읽어도 두 번 남지 않는다.
func TestHook_stop은_기록을_읽고_출력하지_않는다(t *testing.T) {
	h := failHome(t)
	trail := filepath.Join(h, "s-stop.jsonl")
	line := `{"type":"user","origin":{"kind":"human"},"turnOrigin":"human","timestamp":"` + time.Now().UTC().Format(time.RFC3339) +
		`","message":{"role":"user","content":"작업 도중에 보낸 말도 기억해 줘"}}` + "\n"
	if err := os.WriteFile(trail, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	in := `{"session_id":"s-stop","transcript_path":"` + trail + `","cwd":"/tmp","hook_event_name":"Stop","stop_hook_active":false}`
	for range 2 {
		if out, _, code := run(t, in, "hook", "stop", "--host", "claude"); code != 0 || out != "" {
			t.Fatalf("code %d out %q", code, out)
		}
	}
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if m, _, _ := s.MatchQuote("claude", "s-stop", "작업 도중에 보낸 말도 기억해 줘"); m != memory.QuoteMatched {
		t.Fatalf("not recorded: %s", m)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM utterances WHERE session='s-stop'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("utterances %d %v", n, err)
	}
	// 기록 경로가 없거나 파일이 없어도 정상 종료다(V-10). Codex는 이 훅이 없지만 불려도 조용히 끝난다.
	for _, c := range []struct{ in, host string }{
		{`{"session_id":"s-x","cwd":"/tmp"}`, "claude"},
		{`{"session_id":"s-x","transcript_path":"/tmp/none-orbit.jsonl"}`, "claude"},
		{"not json", "claude"},
		{in, "codex"},
	} {
		if out, _, code := run(t, c.in, "hook", "stop", "--host", c.host); code != 0 || out != "" {
			t.Fatalf("%q: code %d out %q", c.in, code, out)
		}
	}
}

// 허용 훅은 살아 있는 표가 없으면 아무것도 내지 않는다(거부도 내지 않는다).
func TestHook_agent_gate는_표가_없으면_결정을_내지_않는다(t *testing.T) {
	failHome(t)
	in := `{"session_id":"s-1","hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"prompt":"잠금 표: ` + strings.Repeat("A", 43) +
		`","subagent_type":"orbit-mem:cleanup","run_in_background":true}}`
	for _, hn := range []string{"claude", "codex"} {
		if out, _, code := run(t, in, "hook", "agent-gate", "--host", hn); code != 0 || out != "" {
			t.Fatalf("%s: code %d out %q", hn, code, out)
		}
	}
}

// 옛 실행 파일 + 새 플러그인: 옛 실행 파일은 새 훅 이름(stop, agent-gate)을 모른다. 모르는 훅 이름은 지금도 stdout 없이 종료
// 0으로 끝난다(이 경로는 바꾸지 않았다): 턴 끝과 에이전트 호출을 막지 않는다.
func TestHook_모르는_훅_이름은_출력_없이_정상_종료한다(t *testing.T) {
	failHome(t)
	for _, ev := range []string{"no-such-hook", "stop2"} {
		out, _, code := run(t, `{"session_id":"s-1"}`, "hook", ev, "--host", "claude")
		if code != 0 || out != "" {
			t.Fatalf("%s: code %d out %q", ev, code, out)
		}
	}
}
