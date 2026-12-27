package host_test

// 훅이 없는 호스트가 쓰는 계약 op도 같은 규칙이다: 짧게 정한 재검토 주기가 지난 기억은 확인 전까지 넣지 않는다.

import (
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestHeld_계약의_context_recall_tool은_확인_전_기억을_넣지_않는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	rule := func(title string, days int) memory.Memory {
		m := save(t, s, memory.SaveInput{Kind: memory.KindRule, Title: title, Topic: title, Scope: memory.ScopeGlobal, ReviewAfterDays: days, Tools: []string{"doc_write"}})
		if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
			t.Fatal(err)
		}
		return m
	}
	short, plain := rule("배포 창 금요일 오후 일정 임시", 8), rule("배포 창 금요일 오후 일정 안내", 0)
	if _, err := s.DB().Exec(`UPDATE memories SET review_at=1`); err != nil {
		t.Fatal(err)
	}
	check := func(op string, got host.Recall) {
		if slices.Contains(got.MemoryIDs, short.ID) || !slices.Contains(got.MemoryIDs, plain.ID) {
			t.Errorf("%s: %v\n%s", op, got.MemoryIDs, got.Text)
		}
	}
	check("context", e.adapter("a").recall(host.OpContext, map[string]any{"source": "startup"}))
	check("subagent", e.adapter("b").recall(host.OpContext, map[string]any{"audience": "subagent", "prompt": "배포 창 금요일 오후 일정을 확인해 줘"}))
	check("tool", e.adapter("c").recall(host.OpToolContext, map[string]any{"tool": "doc_write"}))
}
