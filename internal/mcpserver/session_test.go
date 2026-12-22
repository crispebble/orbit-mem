package mcpserver

import (
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// sessionsOf is the sessions memory id came up again in, from the table the confirmation counts (E-1).
func sessionsOf(t *testing.T, s *memory.Store, id string) []string {
	t.Helper()
	rows, err := s.DB().Query(`SELECT DISTINCT session FROM sighting_sessions WHERE memory_id=? ORDER BY session`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

const sessionSaveInput = `{"kind":"lesson","title":"codex exec는 stdin을 닫는다","body":"입력을 파이프로 주지 않으면 바로 끝난다","appliesTo":"user","source":{"kind":"session","ref":"s"}}`

// MCP 서버로 온 memory_save는 서버 조립이 정한 세션(Options.Session)으로 다시 나온 기록을 남긴다.
func TestMemorySave_서버_세션을_다시_나온_기록에_남긴다(t *testing.T) {
	cs, s := connectWith(t, Options{Project: "project:a", ProjectLabel: "a", Version: "t", Actor: memory.ActorAI, Session: "run-0a1b"})
	var out MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "lesson", "title": "codex exec는 stdin을 닫는다", "body": "입력을 파이프로 주지 않으면 바로 끝난다",
		"appliesTo": "user", "source": map[string]any{"kind": "session", "ref": "s"}}, &out)
	if got := sessionsOf(t, s, out.Memory.ID); !slices.Equal(got, []string{"run-0a1b"}) {
		t.Fatalf("세션 = %v", got)
	}
}
