package inject

// T5 검토 고침 1회차: 점수 문의 「규칙」은 사용자 말 출처 규칙이고(F1), 회상·도구·새 기억 줄은 출처를 말한다(F3).

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestF1_점수_문은_사용자_말_규칙만_도구_이름만으로_건너뛴다(t *testing.T) {
	s := store(t)
	said := saveOn(t, s, memory.KindRule, "rsync 원본 경로 끝에 빗금을 붙인다", "빗금이 없으면 폴더째 복사된다", []string{"Bash"}, true)
	ai := saveOn(t, s, memory.KindRule, "jq 필터가 비면 입력 전체를 그대로 낸다", "빈 필터는 점 하나로 적는다", []string{"Bash"}, false)
	got := ToolInjection(s, gated(), here, "claude", "S", "Bash", "ls -la")
	if !strings.Contains(got.Text, said.ID) || strings.Contains(got.Text, ai.ID) {
		t.Fatalf("사용자 말 규칙만 이름으로 붙어야 한다:\n%s", got.Text)
	}
	if got := ToolInjection(s, gated(), here, "claude", "S2", "Bash", "jq -n filter"); !strings.Contains(got.Text, ai.ID) {
		t.Fatalf("입력과 관련 있으면 AI 규칙도 붙는다:\n%s", got.Text)
	}
}

func TestF3_회상_도구_새_기억_줄은_출처를_말하고_확정이라고_하지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	said := saveOn(t, s, memory.KindRule, "배포 순서 점검 절차 확인", "본문", []string{"Bash"}, true)
	ai := saveOn(t, s, memory.KindLesson, "배포 순서 점검 절차 정리", "본문", nil, false)
	p := PromptInjection(s, cfg, here, "배포 순서 점검 절차").Text
	for _, c := range []struct{ id, want string }{{said.ID, "사용자 말"}, {ai.ID, "AI 추론"}} {
		l := lineOf(p, c.id)
		if !strings.Contains(l, c.want) || strings.Contains(l, "확정") {
			t.Errorf("회상 줄 %q에 %q가 있고 「확정」은 없어야 한다", l, c.want)
		}
	}
	tool := ToolInjection(s, cfg, here, "claude", "S", "Bash", "").Text
	if l := lineOf(tool, said.ID); !strings.Contains(l, "사용자 말") || strings.Contains(l, "확정") {
		t.Errorf("도구 줄 %q", l)
	}
	SessionBundle(s, cfg, here, "claude", "A")
	later(s, 60e9)
	nw := save(t, s, memory.KindFact, "새로 말한 배포 주소", "주소", memory.ScopeGlobal, true)
	if n := PromptInjectionFor(s, cfg, here, "점심", "claude", "A", Options{NewsOnly: true}).Text; !strings.Contains(lineOf(n, nw.ID), "사용자 말") || strings.Contains(n, "확정") {
		t.Errorf("새 기억 줄:\n%s", n)
	}
}

func TestF9_대체로_pin을_이은_새_기억은_대체_한_줄이고_변경_하나는_한_줄이다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	old := pinned(t, s, memory.SaveInput{Title: "응답은 한국어로 쓴다", Topic: "응답 언어"})
	SessionBundle(s, cfg, here, "claude", "A")
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "응답은 영어로 쓴다", Body: "영어", Topic: "응답 언어", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "영어로"}, Who: aiB}); err != nil {
		t.Fatal(err)
	}
	c := SessionBundle(s, cfg, here, "claude", "C")
	if !strings.Contains(c.Text, "- 대체 「"+old.Title+"」") || strings.Contains(c.Text, "추가") || c.ChangesShown != 1 {
		t.Fatalf("대체 한 줄이어야 한다(보인 %d):\n%s", c.ChangesShown, c.Text)
	}
}

func TestF6_올림과_내림을_구분한다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	up := save(t, s, memory.KindRule, "핵심으로 올릴 규칙", "본문", memory.ScopeGlobal, true)
	down := pinned(t, s, memory.SaveInput{Title: "핵심에서 내릴 규칙", Topic: "내릴 것"})
	SessionBundle(s, cfg, here, "claude", "A")
	if _, err := s.Pin(up.ID, aiB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Unpin(down.ID, aiB); err != nil {
		t.Fatal(err)
	}
	c := SessionBundle(s, cfg, here, "claude", "C").Text
	for _, want := range []string{"- 상시 핵심에 올림 「핵심으로 올릴 규칙」", "- 상시 핵심에서 내림 「핵심에서 내릴 규칙」"} {
		if !strings.Contains(c, want) {
			t.Errorf("%q가 없다:\n%s", want, c)
		}
	}
}

func TestF7_이전_보고_줄은_조정_수와_보이는_수_복구_길을_말한다(t *testing.T) {
	for name, c := range map[string]struct {
		report string
		want   []string
		not    []string
	}{
		"조정 0건": {`{"before":{"confirmed":3},"after":{"current":3},"adjusted":[]}`, []string{"기억 3개", "이전 전 백업"}, []string{"겹친", "건 중"}},
		"조정 있음": {`{"before":{"confirmed":9},"after":{"current":9},"adjusted":[{"memory":"m-a"},{"memory":"m-b"}]}`, []string{"겹친 현재값 2건", "건 중", "orbit-mem history", "이전 전 백업", "다시 시작"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := store(t)
			if err := s.SetMeta("schema8.report", c.report); err != nil {
				t.Fatal(err)
			}
			text := SessionBundle(s, config.Default(), here, "claude", "A").Text
			for _, w := range c.want {
				if !strings.Contains(text, w) {
					t.Errorf("%q가 없다:\n%s", w, text)
				}
			}
			for _, w := range c.not {
				if strings.Contains(text, w) {
					t.Errorf("%q는 없어야 한다:\n%s", w, text)
				}
			}
			if utf8.RuneCountInString(text) > MaxSessionStartRunes {
				t.Fatal("한도 초과")
			}
		})
	}
}

func TestF8_다시_만든_묶음이_이미_반영한_상시_핵심_변경은_요청_훅이_다시_알리지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	keep := pinned(t, s, memory.SaveInput{Title: "답은 존댓말로 한다", Topic: "존댓말"})
	gone := pinned(t, s, memory.SaveInput{Title: "곧 치울 핵심", Topic: "곧 치움"})
	SessionBundle(s, cfg, here, "claude", "A")
	editAs(t, s, keep.ID, "다른 세션이 고친 본문", aiB)
	if _, err := s.SetState(gone.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	re := SessionBundle(s, cfg, here, "claude", "A") // 재개: 묶음 안 기억이 낡아 다시 만든다
	if !strings.Contains(re.Text, "다른 세션이 고친 본문") || strings.Contains(re.Text, gone.ID) {
		t.Fatalf("묶음이 다시 만들어지지 않았다:\n%s", re.Text)
	}
	if p := PromptInjectionFor(s, cfg, here, "배포 순서가 어떻게 되지", "claude", "A", Options{NewsOnly: true}); strings.Contains(p.Text, "상시 핵심 바뀜") {
		t.Fatalf("묶음이 이미 반영한 변경을 다시 알렸다:\n%s", p.Text)
	}
}

// F5(AC-28): 사용자 말 출처로 새로 만든 기억도 「추가」 줄이다. 대화 AI의 저장도, 정리 보고의 add 항목도(인용이 사용자 말이다).
func TestF5_사용자_말로_새로_만든_기억은_추가_줄로_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	SessionBundle(s, cfg, here, "claude", "A")
	nw, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "릴리스는 목요일에 낸다", Body: "본문", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "릴리스는 목요일"}, Who: aiB})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "AI가 추론한 사실", Body: "본문", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "B"}, Who: aiB}); err != nil {
		t.Fatal(err)
	}
	c := SessionBundle(s, cfg, here, "claude", "C")
	if !strings.Contains(c.Text, "- 추가 「"+nw.Title+"」") || strings.Contains(c.Text, "AI가 추론한 사실") || c.ChangesShown != 1 {
		t.Fatalf("추가 줄:\n%s", c.Text)
	}
}

func TestF5_정리_보고의_add_항목도_추가_줄로_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	SessionBundle(s, cfg, here, "claude", "A")
	now := s.Now().UnixMilli()
	for i := range memory.LearnMinSessions {
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: fmt.Sprintf("due-%d", i), Prompt: "요청", At: now - time.Hour.Milliseconds()}); err != nil {
			t.Fatal(err)
		}
	}
	tk, err := s.LearnAcquire("claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnMaterial(tk.Ticket, memory.LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := s.LearnReport(tk.Ticket, []memory.LearnItem{{Kind: memory.LearnAdd, Host: "claude", Session: "due-0", Quote: "배포는 금요일에 하지 말자고 했다",
		MemoryKind: memory.KindRule, AppliesTo: "user", Title: "배포는 금요일에 하지 않는다", Body: "금요일 배포 금지", Topic: "배포 요일", Note: "근거"}}, memory.LearnOptions{})
	if err != nil || len(res.Items) != 1 || !res.Items[0].Applied {
		t.Fatalf("보고 %+v %v", res, err)
	}
	c := SessionBundle(s, cfg, here, "claude", "C")
	if !strings.Contains(c.Text, "「배포는 금요일에 하지 않는다」") || !strings.Contains(c.Text, "추가") {
		t.Fatalf("정리 보고의 add가 추가 줄로 안 나온다:\n%s", c.Text)
	}
}
