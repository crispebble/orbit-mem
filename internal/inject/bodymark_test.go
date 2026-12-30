package inject

// 명세 목표 8·AC-33: 도구 직전 회상은 이 세션이 본문(또는 그 앞부분)을 이미 받은 기억만 다시 주지 않는다. 제목만 본 기억은
// 도구를 부르기 직전에 본문을 받아야 한다.

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const (
	commitInput  = "git commit -m x"
	bodyPrompt   = "결제 모듈 동시성 시험을 고치고 싶다"
	firstSummary = "고루틴 여럿을 한꺼번에 풀어"
	secondBody   = "결제 모듈 동시성 시험 기록은 커밋 본문에 남긴다"
)

func commitRule(t *testing.T, s *memory.Store, title, body string, tags ...string) memory.Memory {
	t.Helper()
	return subSave(t, s, memory.SaveInput{Kind: memory.KindRule, Title: title, Body: body, Topic: title, Tags: tags,
		Tools: []string{"Bash(git commit)"}})
}

func commitRecall(s *memory.Store, session string) Injection {
	return ToolInjection(s, config.Default(), folder(here), "claude", session, "Bash", commitInput)
}

// ask runs the request recall of a session and keeps what it told, as the hook does.
func ask(s *memory.Store, session string) Injection {
	inj := PromptInjectionFor(s, config.Default(), folder(here), bodyPrompt, "claude", session, Options{})
	RecordShown(s, "claude", session, inj)
	return inj
}

func TestToolInjection_서브에이전트는_제목만_본_핵심_규칙의_본문을_도구_직전에_받는다(t *testing.T) {
	s := store(t)
	m := commitRule(t, s, "커밋 전에 시험을 돌린다", "커밋하기 전에 바뀐 패키지의 시험을 돌리고 결과를 본다")
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	start := SubagentStart(s, config.Default(), folder(memory.ScopeGlobal), "")
	if !strings.Contains(start.Text, m.ID) || strings.Contains(start.Text, "바뀐 패키지") {
		t.Fatalf("start gives the title line alone:\n%s", start.Text)
	}
	RecordShown(s, "claude", "sub", start)
	if got := commitRecall(s, "sub"); !strings.Contains(got.Text, "바뀐 패키지") {
		t.Fatalf("no body before the call:\n%q", got.Text)
	}
}

func TestToolInjection_요청_회상이_제목만_보인_둘째_줄은_도구_직전에_오고_요약을_준_첫_줄은_오지_않는다(t *testing.T) {
	s := store(t)
	second := commitRule(t, s, "결제 모듈 동시성 시험 기록", secondBody)
	later(s, time.Minute) // 더 새 기억이 첫 줄이다
	first := commitRule(t, s, "결제 모듈 동시성 시험을 고칠 때는 경합을 일으킨다", firstSummary+" 경합을 실제로 일으킨다")
	inj := ask(s, "S")
	if len(inj.RecallTitleIDs) != 1 || inj.RecallTitleIDs[0] != second.ID || !strings.Contains(inj.Text, firstSummary) ||
		strings.Contains(inj.Text, secondBody) {
		t.Fatalf("want the summary under the first line alone: %v\n%s", inj.RecallTitleIDs, inj.Text)
	}
	got := commitRecall(s, "S")
	if !strings.Contains(got.Text, secondBody) || strings.Contains(got.Text, first.ID) {
		t.Fatalf("before the call:\n%q", got.Text)
	}
	RecordShown(s, "claude", "S", got)
	if again := commitRecall(s, "S"); again.Text != "" {
		t.Fatalf("given twice:\n%s", again.Text)
	}
	if again := ask(s, "S"); strings.Contains(again.Text, second.ID) {
		t.Fatalf("the request recall gave it again:\n%s", again.Text)
	}
	// 압축·clear 뒤에는 처음부터다.
	ResetSession(s, "claude", "S")
	got = commitRecall(s, "S")
	for _, id := range []string{first.ID, second.ID} {
		if !strings.Contains(got.Text, id) {
			t.Fatalf("after a reset %s is missing:\n%q", id, got.Text)
		}
	}
}

func TestToolInjection_압축_clear는_요약을_받았다는_표시도_지운다(t *testing.T) {
	s := store(t)
	first := commitRule(t, s, "결제 모듈 동시성 시험을 고칠 때는 경합을 일으킨다", firstSummary+" 경합을 실제로 일으킨다")
	if inj := ask(s, "S"); !strings.Contains(inj.Text, firstSummary) {
		t.Fatalf("no summary:\n%s", inj.Text)
	}
	if got := commitRecall(s, "S"); got.Text != "" {
		t.Fatalf("given twice:\n%s", got.Text)
	}
	ResetSession(s, "claude", "S")
	if got := commitRecall(s, "S"); !strings.Contains(got.Text, first.ID) {
		t.Fatalf("after a reset:\n%q", got.Text)
	}
}

func TestToolInjection_분야_줄로_본_기억은_도구_직전에_본문을_받는다(t *testing.T) {
	s := store(t)
	a := commitRule(t, s, "결제 모듈 동시성 시험을 고칠 때는 경합을 일으킨다", firstSummary+" 경합을 실제로 일으킨다", memory.DomainPrefix+"billing")
	b := commitRule(t, s, "결제 모듈 동시성 시험 기록", secondBody, memory.DomainPrefix+"billing")
	inj := ask(s, "S")
	if !strings.Contains(inj.Text, "분야 「billing」") || strings.Contains(inj.Text, secondBody) || strings.Contains(inj.Text, firstSummary) {
		t.Fatalf("want one domain line:\n%s", inj.Text)
	}
	got := commitRecall(s, "S")
	for _, want := range []string{a.ID, b.ID, secondBody, firstSummary} {
		if !strings.Contains(got.Text, want) {
			t.Fatalf("%q is missing before the call:\n%q", want, got.Text)
		}
	}
}

func TestToolInjection_위임_회상이_요약까지_준_기억은_도구_직전에_다시_오지_않는다(t *testing.T) {
	s := store(t)
	m := commitRule(t, s, "결제 모듈 동시성 시험은 경합을 실제로 일으킨다", firstSummary+" 경합을 실제로 일으킨다")
	start := SubagentStart(s, config.Default(), folder(memory.ScopeGlobal), subTask)
	if !strings.Contains(start.Text, m.ID) || !strings.Contains(start.Text, firstSummary) {
		t.Fatalf("no task recall:\n%s", start.Text)
	}
	RecordShown(s, "claude", "sub", start)
	if got := commitRecall(s, "sub"); got.Text != "" {
		t.Fatalf("given twice:\n%s", got.Text)
	}
}
