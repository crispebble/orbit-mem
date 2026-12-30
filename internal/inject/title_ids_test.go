package inject

// Injection.TitleIDs: 제목만 준 기억의 id(지표의 재주입·회상 판정이 본다, 계획 T10).

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestTitleIDs_도구_가리킴_줄과_새_기억과_정정과_역할_제목_줄(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	old := quoteRule(t, s, "응답은 한국어로 쓴다", "응답 언어")
	SessionBundle(s, cfg, folder(here), "claude", "A")
	later(s, time.Minute)
	doc := quoteRule(t, s, "설계 문서는 발행 전에 검토한다", "설계 문서 발행")
	nw, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "응답은 영어로 쓴다", Body: "영어", Topic: "응답 언어", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "영어로"}, Who: aiB})
	if err != nil {
		t.Fatal(err)
	}
	p := PromptInjectionFor(s, cfg, folder(here), "아무 요청", "claude", "A", Options{})
	for _, id := range []string{nw.ID, doc.ID} {
		if !slices.Contains(p.TitleIDs, id) || !slices.Contains(p.MemoryIDs, id) {
			t.Errorf("%s: 정정·새 기억 줄은 제목만 준 것이다: title %v ids %v\n%s", id, p.TitleIDs, p.MemoryIDs, p.Text)
		}
	}
	if slices.Contains(p.TitleIDs, old.ID) {
		t.Errorf("title %v", p.TitleIDs)
	}

	for i := 0; i < 4; i++ {
		saveTool(t, s, fmt.Sprintf("배포 도구 규칙 %d", i), "본문", memory.ScopeGlobal, []string{"Deploy"}, true)
	}
	in := ToolInjection(s, cfg, folder(here), "claude", "T", "Deploy", "")
	if len(in.MemoryIDs) != 4 || !slices.Equal(in.TitleIDs, in.MemoryIDs[MaxToolMemories:]) {
		t.Errorf("tool title %v ids %v", in.TitleIDs, in.MemoryIDs)
	}

	pinned := quoteRule(t, s, "보고는 짧게 쓴다", "보고 길이")
	if _, err := s.Pin(pinned.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	sub := SubagentStart(s, cfg, folder(here), "")
	if !slices.Equal(sub.TitleIDs, []string{pinned.ID}) {
		t.Errorf("subagent title %v", sub.TitleIDs)
	}
}

// 요청 회상의 확실한 줄 가운데 요약이 붙은 첫 줄만 본문을 준 것이고, 나머지 줄과 분야 줄은 제목만 준 것이다.
func TestRecallTitleIDs_요약이_붙은_줄만_본문을_준_것이다(t *testing.T) {
	s := store(t)
	for i := 0; i < 3; i++ {
		save(t, s, memory.KindFact, fmt.Sprintf("kafka consumer lag alert %d", i), "Page the on call person when the lag stays high.", memory.ScopeGlobal, true)
	}
	inj := recallIn(t, s, config.Default(), "S", "kafka consumer lag alert")
	if inj.SureLines != 3 || !slices.Equal(inj.RecallTitleIDs, inj.MemoryIDs[1:3]) {
		t.Errorf("sure %d title %v of %v\n%s", inj.SureLines, inj.RecallTitleIDs, inj.MemoryIDs, inj.Text)
	}
	if len(inj.TitleIDs) != 0 {
		t.Errorf("회상 줄은 TitleIDs에 넣지 않는다(지표가 회상 수에서 뺀다): %v", inj.TitleIDs)
	}

	d := store(t)
	for i := 0; i < 2; i++ {
		saveTagged(t, d, fmt.Sprintf("kafka consumer lag alert %d", i), []string{"분야:queue"})
	}
	inj = recallIn(t, d, config.Default(), "S", "kafka consumer lag alert")
	if inj.SureLines != 1 || !slices.Equal(inj.RecallTitleIDs, inj.MemoryIDs[:1]) {
		t.Errorf("분야 줄: sure %d title %v of %v\n%s", inj.SureLines, inj.RecallTitleIDs, inj.MemoryIDs, inj.Text)
	}
}

// 위임 회상도 요약을 붙이지 못한 기억은 제목만 준 것이다.
func TestTitleIDs_위임_회상의_요약_없는_줄(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindLesson, "결제 모듈 동시성 시험은 경합을 실제로 일으킨다", "", memory.ScopeGlobal, true)
	inj := SubagentStart(s, config.Default(), folder(memory.ScopeGlobal), subTask)
	if len(inj.MemoryIDs) != 1 || !slices.Equal(inj.TitleIDs, inj.MemoryIDs) {
		t.Errorf("title %v ids %v\n%s", inj.TitleIDs, inj.MemoryIDs, inj.Text)
	}
}
