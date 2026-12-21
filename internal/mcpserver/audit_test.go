package mcpserver

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AU-6 AC-7: MCP가 쓰는 쪽(actor)으로 사용자 인용 보호를 걸고, 감사 목록과 되돌리기·확인함을 준다.

func connectAs(t *testing.T, actor string) (*mcp.ClientSession, *memory.Store) {
	t.Helper()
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

func TestAC7_감사_목록과_되돌리기와_확인함(t *testing.T) {
	cs, s := connectAs(t, memory.ActorUser)
	clock := time.Date(2026, 11, 1, 9, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return clock }
	rule := quotedRule(t, s, "배포는 직전 승인")
	// 옛 후보의 자동 확정 한 줄(감사 목록의 자동 변경). 새 저장은 늘 확정이라 후보를 직접 만든다.
	in := memory.SaveInput{Kind: memory.KindLesson, Title: "launchd plist는 지우고 다시 건다", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession}, Session: "s-1", State: memory.StateCurrent}
	m, _ := s.Save(in)
	clock = clock.Add(24 * time.Hour)
	// 자동 변경 한 줄: 스키마 8에는 후보가 없어 확정 대신 재분류 자동 변경을 쓴다.
	if _, err := s.AutoApply(memory.AutoInput{Kind: memory.ProposalReclassify, Title: "자동 재분류: " + m.Title, MemoryIDs: []string{m.ID}, Payload: memory.Payload{Kind: memory.KindFact}}); err != nil || stateOfMem(t, s, m.ID) != memory.StateCurrent {
		t.Fatalf("자동 변경 안 됨: %v", err)
	}
	other, _ := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "배포는 묻지 않는다", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession}})
	flag, err := s.FlagConflict(other.ID, rule.ID, "사용자 규칙과 반대", memory.Who{Actor: memory.ActorAutomation})
	if err != nil {
		t.Fatal(err)
	}
	s.Policy.CorrectionSessions = 2
	for _, sess := range []string{"a", "b"} {
		if err := s.RecordCorrection(memory.CorrectionInput{Quote: "테스트 먼저 쓰라고", Session: sess, TargetKind: memory.TargetKindSkill, Target: "orbit-code:tdd"}); err != nil {
			t.Fatal(err)
		}
	}

	var out ProposalsOut
	call(t, cs, "proposals", map[string]any{"status": "audit"}, &out)
	a := out.Audit
	if a == nil || len(a.Changes) != 1 || a.Changes[0].Kind != memory.ProposalReclassify {
		t.Fatalf("changes = %+v", a)
	}
	if len(a.Conflicts) != 1 || a.Conflicts[0].ID != flag.ID || a.Conflicts[0].OtherTitle != rule.Title {
		t.Fatalf("conflicts = %+v", a.Conflicts)
	}
	if len(a.Corrections) != 1 || !a.Corrections[0].Harness {
		t.Fatalf("corrections = %+v", a.Corrections)
	}

	var dec DecideOut
	call(t, cs, "proposal_decide", map[string]any{"id": a.Changes[0].ProposalID, "decision": "revert", "note": "아직 이르다"}, &dec)
	if got, _ := s.Get(m.ID); got.State != memory.StateCurrent {
		t.Fatalf("되돌린 뒤 %s (%+v)", got.State, dec)
	}
	call(t, cs, "proposal_decide", map[string]any{"id": flag.ID, "decision": "dismiss"}, nil)
	call(t, cs, "proposal_decide", map[string]any{"id": a.Corrections[0].Key, "decision": "dismiss"}, nil)
	call(t, cs, "proposals", map[string]any{"status": "audit"}, &out)
	if len(out.Audit.Conflicts) != 0 || len(out.Audit.Corrections) != 0 || out.Audit.Changes[0].RevertedBy == "" {
		t.Fatalf("after = %+v", out.Audit)
	}
}

func TestAC7_memory_save의_conflictsWith는_어긋남을_표시한다(t *testing.T) {
	cs, s := connectAs(t, "")
	rule := quotedRule(t, s, "배포는 직전 승인")
	var saved MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "lesson", "title": "배포는 묻지 않는다", "conflictsWith": []string{rule.ID},
		"source": map[string]any{"kind": "session", "ref": "claude:s"}}, &saved)
	flags, _ := s.OpenFlags()
	if len(flags) != 1 || flags[0].MemoryID != saved.Memory.ID || flags[0].OtherID != rule.ID || flags[0].Actor != memory.ActorAI {
		t.Fatalf("flags = %+v", flags)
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
