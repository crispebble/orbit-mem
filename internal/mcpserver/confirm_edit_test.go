package mcpserver

// memory_update로 사용자 말 규칙·결정의 주장(본문·제목)을 고치거나 다른 기억으로 대체(action supersede)하는 길도 memory_save와 같은
// 대화 확인을 거친다(명세 U-1, 사용자 결정으로 넓힌 범위, 검토 재현 E1·E5). 묻는 답은 도구 오류(confirm.ask_update)이고, 물은 뒤
// 사용자가 한 답을 userQuote로 다시 부르면 바뀐다. 사람 통로와 AI 추정의 고침은 묻지 않는다.

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// updateErr calls memory_update and gives the tool error text, "" when it succeeded.
func (e *quoteEnv) updateErr(args map[string]any) string {
	e.t.Helper()
	if res := call(e.t, e.cs, "memory_update", args, nil); res.IsError {
		return text(res)
	}
	return ""
}

func asksUpdate(t *testing.T, got string) {
	t.Helper()
	if !strings.Contains(got, "제가 기억하는 것") || !strings.Contains(got, "userQuote") {
		t.Fatalf("묻지 않았다: %q", got)
	}
}

// 검토 재현 E1: 본문·제목 고치기.
func TestUpdate_사용자_말_규칙의_주장을_고치면_물은_뒤의_답으로만_고친다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		e.heardIn("A", oldRuleWords)
		old := e.save(oldRule()).Memory
		e.heardIn("A", newRuleWords)
		edit := func(words string) string {
			return e.updateErr(map[string]any{"id": old.ID, "title": "답 말투는 존댓말", "body": "모든 답은 존댓말로 쓴다", "userQuote": words})
		}
		asksUpdate(t, edit(newRuleWords))
		if edit(newRuleWords) == "" { // 물기 전 말로 다시 불러도 지나가지 않는다
			t.Fatalf("auto %v: 물기 전 말이 확인이 됐다", auto)
		}
		if got, _ := e.s.Get(old.ID); got.Body != "모든 답은 반말로 쓴다" || got.Version != old.Version {
			t.Fatalf("auto %v: 묻는 고침이 썼다: %+v", auto, got)
		}
		e.heardIn("A", "네 바꿔 주세요")
		if got := edit("네 바꿔 주세요"); got != "" {
			t.Fatalf("auto %v: 확인 뒤: %s", auto, got)
		}
		if got, _ := e.s.Get(old.ID); got.Body != "모든 답은 존댓말로 쓴다" || got.Title != "답 말투는 존댓말" {
			t.Fatalf("auto %v: %+v", auto, got)
		}
	}
}

// 검토 재현 E5: action supersede.
func TestUpdate_사용자_말_규칙을_supersede하면_물은_뒤의_답으로만_대체한다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		e.heardIn("A", oldRuleWords)
		old := e.save(oldRule()).Memory
		other := ruleArgs("답은 존댓말", "모든 답은 존댓말로 쓴다", "")
		other["topic"], other["source"] = "답 존댓말", map[string]any{"kind": "session", "ref": "test:s"}
		nw := e.save(other).Memory
		e.heardIn("A", newRuleWords)
		supersede := func(words string) string {
			return e.updateErr(map[string]any{"id": old.ID, "action": "supersede", "supersededBy": nw.ID, "userQuote": words})
		}
		asksUpdate(t, supersede(newRuleWords))
		if supersede(newRuleWords) == "" {
			t.Fatalf("auto %v: 물기 전 말이 확인이 됐다", auto)
		}
		if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed {
			t.Fatalf("auto %v: 묻는 대체가 썼다: %+v", auto, got)
		}
		e.heardIn("A", "네 바꿔 주세요")
		if got := supersede("네 바꿔 주세요"); got != "" {
			t.Fatalf("auto %v: 확인 뒤: %s", auto, got)
		}
		if got, _ := e.s.Get(old.ID); got.State != memory.StateStale || got.SupersededBy != nw.ID {
			t.Fatalf("auto %v: %+v", auto, got)
		}
	}
}

// U-7·U-5: 사람 통로의 고침·대체와 AI 추정의 고침은 묻지 않는다.
func TestUpdate_사람_통로와_AI_추정의_고침은_묻지_않는다(t *testing.T) {
	o := autoModes(false)
	o.TrustLimit = memory.TrustOwner
	e := newQuoteEnv(t, o)
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	e.heardIn("A", newRuleWords)
	if got := e.updateErr(map[string]any{"id": old.ID, "body": "모든 답은 존댓말로 쓴다", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("사람 통로의 고침: %s", got)
	}

	e = newQuoteEnv(t, autoModes(false))
	guess := ruleArgs("커밋은 작게", "커밋은 작게 나눈다", "")
	guess["topic"], guess["source"] = "커밋 크기", map[string]any{"kind": "session", "ref": "test:s"}
	g := e.save(guess).Memory
	e.heardIn("A", "커밋은 주제별로 나눠")
	if got := e.updateErr(map[string]any{"id": g.ID, "body": "커밋은 한 주제로 나눈다", "userQuote": "커밋은 주제별로 나눠"}); got != "" {
		t.Fatalf("AI 추정의 고침: %s", got)
	}
}
