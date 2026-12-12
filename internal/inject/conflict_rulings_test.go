package inject

// U-6(명세 · 묻지 않고 알아서 하는 기억 관리): 어긋남 쌍의 양쪽이 모두 사용자 말 규칙·결정이면(주제가 달라 저장 때 묻지 못한 쌍)
// 자동 모드와 무관하게 회상 줄에 「이 기억에 기대는 일이면 사용자에게 한 번 확인한다」가 붙고, 같은 쌍은 세션에 한 번이다.
// 새 쪽이 AI 추정인 쌍은 지금처럼 자동 모드가 켜져 있으면 묻지 않는다(U-5, conflict_test.go).

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// rulingPair saves two rules of the user's words on different topics and marks them as going against each
// other, as a conflict found outside a save (D8: from the conflict records). A conflict mark's newer side is a
// candidate (FlagConflict), so the newer rule is kept as one.
func rulingPair(t *testing.T, s *memory.Store) (old, nw memory.Memory) {
	t.Helper()
	save := func(title, topic, state string) memory.Memory {
		m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: title + "는 정한 일정이다", Topic: topic, Scope: here, State: state,
			Tools: []string{"Bash"}, Who: memory.Who{Actor: memory.ActorAI}, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	old = save(conflictOldTitle, "배포 요일", "")
	nw = save(conflictNewTitle, "배포 창", memory.StateCandidate)
	if _, err := s.FlagConflict(nw.ID, old.ID, "주제가 다른 두 사용자 말 규칙", memory.Who{}); err != nil {
		t.Fatal(err)
	}
	return old, nw
}

func TestRecallLine_두_사용자_말_규칙의_어긋남은_자동_모드와_무관하게_세션에_한_번_묻는다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		s := store(t)
		old, nw := rulingPair(t, s)
		cfg := autoModeOff()
		cfg.AutoMode = auto
		SessionBundle(s, cfg, here, "claude", "A")
		first := PromptInjectionFor(s, cfg, here, conflictPrompt, "claude", "A", Options{})
		line := lineOf(first.Text, old.ID)
		if !strings.Contains(line, nw.ID) || !strings.Contains(line, askMark) {
			t.Fatalf("자동 모드 %v: 확인 지시가 없습니다:\n%s", auto, first.Text)
		}
		RecordShown(s, "claude", "A", first)
		tool := ToolInjection(s, cfg, here, "claude", "A", "Bash", "")
		if l := lineOf(tool.Text, old.ID); !strings.Contains(l, sideMark) || strings.Contains(l, askMark) {
			t.Fatalf("자동 모드 %v: 같은 쌍을 다시 물었습니다:\n%s", auto, tool.Text)
		}
		// 세션을 모르면(서브에이전트에 맡긴 일) 셀 수 없으니 지시 없이 나란히만 보인다.
		if l := lineOf(PromptInjectionFor(s, cfg, here, conflictPrompt, "claude", "", Options{}).Text, old.ID); strings.Contains(l, askMark) {
			t.Fatalf("자동 모드 %v: 세션 없는 줄에 지시: %s", auto, l)
		}
	}
}
