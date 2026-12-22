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
	SessionBundle(s, cfg, here, "claude", "A")
	later(s, time.Minute)
	doc := quoteRule(t, s, "설계 문서는 발행 전에 검토한다", "설계 문서 발행")
	nw, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "응답은 영어로 쓴다", Body: "영어", Topic: "응답 언어", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "영어로"}, Who: aiB})
	if err != nil {
		t.Fatal(err)
	}
	p := PromptInjectionFor(s, cfg, here, "아무 요청", "claude", "A", Options{})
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
	in := ToolInjection(s, cfg, here, "claude", "T", "Deploy", "")
	if len(in.MemoryIDs) != 4 || !slices.Equal(in.TitleIDs, in.MemoryIDs[MaxToolMemories:]) {
		t.Errorf("tool title %v ids %v", in.TitleIDs, in.MemoryIDs)
	}

	pinned := quoteRule(t, s, "보고는 짧게 쓴다", "보고 길이")
	if _, err := s.Pin(pinned.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	sub := SubagentStart(s, cfg, here, "")
	if !slices.Equal(sub.TitleIDs, []string{pinned.ID}) {
		t.Errorf("subagent title %v", sub.TitleIDs)
	}
}
