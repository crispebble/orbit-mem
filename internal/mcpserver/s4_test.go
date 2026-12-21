package mcpserver

// S4 명세 1.1·3.1: memory_update가 적용 대상을 옮기면 원장에 한 줄을 남겨 감사 목록에 보이고
// audit revert로 되돌릴 수 있다. 옮겨서 상시 핵심에서 빠지면 응답 경고에 그렇게 적는다.

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestS4_적용_대상_옮기기는_원장에_남고_되돌리면_핵심도_돌아온다(t *testing.T) {
	// 사람이 옮긴다: AI가 사용자 말 규칙의 적용 대상을 옮기면 먼저 묻는다(U-9, confirm_change_test.go). 여기서 보는 것은 원장과 핵심이다.
	cs, s := connectAs(t, memory.ActorUser)
	rule := quotedRule(t, s, "화면 일은 그 시스템의 UI 키트로 만든다")
	if _, err := s.Pin(rule.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	var up MemoryOut
	res := call(t, cs, "memory_update", map[string]any{"id": rule.ID, "appliesTo": "repo"}, &up)
	if res.IsError || up.Memory.Pinned || up.Memory.Scope == memory.ScopeGlobal {
		t.Fatalf("move: %v %s %+v", res.IsError, text(res), up.Memory)
	}
	warned := false
	for _, w := range up.Warnings {
		warned = warned || strings.Contains(w, "상시 핵심에서 빠짐")
	}
	if !warned {
		t.Fatalf("no core warning: %v", up.Warnings)
	}
	lines, err := s.Ledger(memory.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var line memory.LedgerEntry
	for _, l := range lines { // 최신부터: 옮긴 고침의 줄(저장·pin 줄보다 뒤)
		if len(l.Targets) == 1 && l.Targets[0] == rule.ID && l.ProposalKind == memory.ChangeUpdate {
			line = l
			break
		}
	}
	if line.ID == "" || !strings.Contains(line.Change, "적용 대상") && !strings.Contains(line.Change, "범위") {
		t.Fatalf("no ledger line for the move: %+v", lines)
	}
	if _, err := s.RevertChange(line.ID, memory.Who{}, "옮기기 되돌림"); err != nil {
		t.Fatal(err)
	}
	back, _ := s.Get(rule.ID)
	if back.Scope != memory.ScopeGlobal || !back.Pinned {
		t.Fatalf("revert: scope %s pinned %v", back.Scope, back.Pinned)
	}
}

func TestS4_사용자_말_출처_기억을_AI가_옮기면_감사_목록에_자동_변경으로_나온다(t *testing.T) {
	cs, s := connectAs(t, "")
	// 감사 목록은 사용자 말 출처나 상시 핵심을 건드린 변경만 싣는다(「바뀐 것」과 같은 기준).
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "빌드는 make로 한다", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "빌드는 make로 해"}})
	if err != nil {
		t.Fatal(err)
	}
	if res := call(t, cs, "memory_update", map[string]any{"id": m.ID, "appliesTo": "repo"}, nil); res.IsError {
		t.Fatal(text(res))
	}
	a, err := s.Audit(memory.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range a.Changes {
		found = found || len(c.Targets) == 1 && c.Targets[0] == m.ID && c.Actor == memory.ActorAI
	}
	if !found {
		t.Fatalf("move not in the audit list: %+v", a.Changes)
	}
	// 옮기지 않은 고치기(제목만)도 원장 한 줄이다(명세 · orbit-mem 2판 AC-17: 모든 기억 변경).
	n := len(mustLedger(t, s))
	if res := call(t, cs, "memory_update", map[string]any{"id": m.ID, "title": "빌드는 make로만 한다"}, nil); res.IsError {
		t.Fatal(text(res))
	}
	if got := len(mustLedger(t, s)); got != n+1 {
		t.Fatalf("title edit wrote %d ledger lines, want 1", got-n)
	}
}

func mustLedger(t *testing.T, s *memory.Store) []memory.LedgerEntry {
	t.Helper()
	l, err := s.Ledger(memory.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return l
}
