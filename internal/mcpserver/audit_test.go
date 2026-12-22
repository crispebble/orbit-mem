package mcpserver

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AU-6 AC-7: MCP가 쓰는 쪽(actor)으로 사용자 인용 보호를 걸고, 감사 목록과 되돌리기·확인함을 준다.

func connectAs(t *testing.T, actor string) (*mcp.ClientSession, *memory.Store) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return connectServer(t, New(s, Options{Project: "project:github.com/me/app", ProjectLabel: "github.com/me/app", Version: "test", Actor: actor})), s
}

func quotedRule(t *testing.T, s *memory.Store, title string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAC7_사람_연결은_사용자_인용_기억을_고친다(t *testing.T) {
	cs, s := connectAs(t, memory.ActorUser)
	rule := quotedRule(t, s, "답은 한글 존댓말")
	var upd MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": rule.ID, "title": "답은 한글"}, &upd)
	if upd.Memory.Title != "답은 한글" {
		t.Fatalf("사람이 고치지 못했습니다: %+v", upd.Memory)
	}
}

func TestResolveActor_서버_옵션과_환경(t *testing.T) {
	cases := []struct {
		flag, env, want string
	}{
		{"", "", memory.ActorAI},
		{"user", "", memory.ActorUser},
		{"", "automation", memory.ActorAutomation},
		{"user", "automation", memory.ActorUser}, // 플래그가 앞선다
		{"", "bogus", memory.ActorAI},
	}
	for _, c := range cases {
		if got := ResolveActor(c.flag, c.env, memory.ActorAI); got != c.want {
			t.Errorf("ResolveActor(%q,%q) = %q, want %q", c.flag, c.env, got, c.want)
		}
	}
}

var _ = context.Background

// stateOfMem is the state memory id has now.
func stateOfMem(t *testing.T, s *memory.Store, id string) string {
	t.Helper()
	m, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return m.State
}
