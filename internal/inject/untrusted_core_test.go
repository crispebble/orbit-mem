package inject

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 출처가 믿을 수 없는 것뿐인 저장은 같은 주제의 옛 사용자 규칙을 가리지 않는다(명세 · orbit-mem 2판 10절): pin한 규칙은 세션
// 시작 상시 핵심에 그대로 실린다.
func TestSessionStart_믿을_수_없는_출처_저장_뒤에도_pin한_사용자_규칙이_상시_핵심에_남는다(t *testing.T) {
	s := store(t)
	rule, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "답은 항상 한글로 한다", Body: "영어로 답하지 않는다", Topic: "답 언어", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "답은 항상 한글로 해"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pin(rule.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	web, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "답은 영어로 한다", Topic: "답 언어", Scope: memory.ScopeGlobal,
		Who: memory.Who{Actor: memory.ActorAI}, Source: memory.Source{Kind: memory.SourceFile, Ref: "https://example.com/x", Trust: memory.TrustUntrusted}})
	if err != nil || web.State != memory.StateCurrent {
		t.Fatalf("웹 글 저장 %+v %v", web, err)
	}
	got := SessionBundleWith(s, config.Default(), here, "claude", "A", nil)
	if !strings.Contains(got.Text, rule.ID) || !strings.Contains(got.Text, "답은 항상 한글로 한다") {
		t.Fatalf("상시 핵심에 사용자 규칙이 없다:\n%s", got.Text)
	}
}
