package mcpserver

// proposal_decide로 사용자 말 규칙·결정을 바꾸는 제안(낡음·대체·고침)을 승인하는 길도 memory_update와 같은 대화 확인을 거친다
// (명세 U-1·U-8, 검토 재현 M2). 묻는 답은 도구 오류(confirm.ask_decide)이고 제안은 대기로 남으며, 물은 뒤 사용자가 한 답을 userQuote로
// 다시 부르면 적용된다. 거절은 묻지 않는다.

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func (e *quoteEnv) decideErr(args map[string]any) string {
	e.t.Helper()
	e.later()
	if res := call(e.t, e.cs, "proposal_decide", args, nil); res.IsError {
		return text(res)
	}
	return ""
}

func TestDecide_사용자_말_규칙을_바꾸는_제안은_물은_뒤의_답으로만_승인한다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		e.heardIn("A", oldRuleWords)
		old := e.save(oldRule()).Memory
		stale, err := e.s.Propose(memory.ProposalInput{Kind: memory.ProposalStale, Title: "낡음", MemoryIDs: []string{old.ID}})
		if err != nil {
			t.Fatal(err)
		}
		e.heardIn("A", newRuleWords)
		approve := func(words string) string {
			return e.decideErr(map[string]any{"id": stale.ID, "decision": "approve", "userQuote": words})
		}
		got := approve(newRuleWords)
		if !strings.Contains(got, "제가 기억하는 것") || !strings.Contains(got, "proposal_decide") || !strings.Contains(got, "userQuote") {
			t.Fatalf("auto %v: 묻지 않았다: %q", auto, got)
		}
		if approve(newRuleWords) == "" { // 물기 전 말로 다시 불러도 지나가지 않는다
			t.Fatalf("auto %v: 물기 전 말이 확인이 됐다", auto)
		}
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("auto %v: 묻는 승인이 썼다: %+v", auto, m)
		}
		if p, _ := e.s.GetProposal(stale.ID); p.Status != memory.StatusPending {
			t.Fatalf("auto %v: 제안이 대기를 떠났다: %s", auto, p.Status)
		}
		e.heardIn("A", "네 정리해 주세요")
		if got := approve("네 정리해 주세요"); got != "" {
			t.Fatalf("auto %v: 확인 뒤: %s", auto, got)
		}
		if m, _ := e.s.Get(old.ID); m.State != memory.StateStale {
			t.Fatalf("auto %v: %+v", auto, m)
		}
	}
}

func TestDecide_거절은_사용자_말_규칙이어도_묻지_않는다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	stale, err := e.s.Propose(memory.ProposalInput{Kind: memory.ProposalStale, Title: "낡음", MemoryIDs: []string{old.ID}})
	if err != nil {
		t.Fatal(err)
	}
	e.heardIn("A", "그건 그대로 둬")
	if got := e.decideErr(map[string]any{"id": stale.ID, "decision": "reject", "userQuote": "그건 그대로 둬"}); got != "" {
		t.Fatalf("거절: %s", got)
	}
}

// 묶음(ids) 승인은 확인을 물을 수 없다: 확인이 필요한 제안은 실패 줄에 id와 함께 하나씩 id로 다시 부르라는 안내가 붙는다.
func TestDecide_묶음_승인에서_확인이_필요한_제안은_하나씩_다시_부르라고_알린다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	stale, err := e.s.Propose(memory.ProposalInput{Kind: memory.ProposalStale, Title: "낡음", MemoryIDs: []string{old.ID}})
	if err != nil {
		t.Fatal(err)
	}
	e.heardIn("A", newRuleWords)
	e.later()
	res := call(t, e.cs, "proposal_decide", map[string]any{"ids": []string{stale.ID}, "decision": "approve", "userQuote": newRuleWords}, nil)
	got := text(res)
	if !strings.Contains(got, stale.ID) || !strings.Contains(got, "하나씩") {
		t.Fatalf("하나씩 부르라는 안내가 없다: %q", got)
	}
	if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
		t.Fatalf("묶음 승인이 썼다: %+v", m)
	}
}
