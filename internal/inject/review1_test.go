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
	got := ToolInjection(s, gated(), folder(here), "claude", "S", "Bash", "ls -la")
	if !strings.Contains(got.Text, said.ID) || strings.Contains(got.Text, ai.ID) {
		t.Fatalf("사용자 말 규칙만 이름으로 붙어야 한다:\n%s", got.Text)
	}
	if got := ToolInjection(s, gated(), folder(here), "claude", "S2", "Bash", "jq -n filter"); !strings.Contains(got.Text, ai.ID) {
		t.Fatalf("입력과 관련 있으면 AI 규칙도 붙는다:\n%s", got.Text)
	}
}

func TestF3_회상_도구_새_기억_줄은_출처를_말하고_확정이라고_하지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	said := saveOn(t, s, memory.KindRule, "배포 순서 점검 절차 확인", "본문", []string{"Bash"}, true)
	ai := saveOn(t, s, memory.KindLesson, "배포 순서 점검 절차 정리", "본문", nil, false)
	p := PromptInjection(s, cfg, folder(here), "배포 순서 점검 절차").Text
	for _, c := range []struct{ id, want string }{{said.ID, "사용자 말"}, {ai.ID, "AI 추론"}} {
		l := lineOf(p, c.id)
		if !strings.Contains(l, c.want) || strings.Contains(l, "확정") {
			t.Errorf("회상 줄 %q에 %q가 있고 「확정」은 없어야 한다", l, c.want)
		}
	}
	tool := ToolInjection(s, cfg, folder(here), "claude", "S", "Bash", "").Text
	if l := lineOf(tool, said.ID); !strings.Contains(l, "사용자 말") || strings.Contains(l, "확정") {
		t.Errorf("도구 줄 %q", l)
	}
	SessionBundle(s, cfg, folder(here), "claude", "A")
	later(s, 60e9)
	nw := save(t, s, memory.KindFact, "새로 말한 배포 주소", "주소", memory.ScopeGlobal, true)
	if n := PromptInjectionFor(s, cfg, folder(here), "점심", "claude", "A", Options{NewsOnly: true}).Text; !strings.Contains(lineOf(n, nw.ID), "사용자 말") || strings.Contains(n, "확정") {
		t.Errorf("새 기억 줄:\n%s", n)
	}
}

func TestF9_대체로_pin을_이은_새_기억은_대체_한_줄이고_변경_하나는_한_줄이다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	old := pinned(t, s, memory.SaveInput{Title: "응답은 한국어로 쓴다", Topic: "응답 언어"})
	SessionBundle(s, cfg, folder(here), "claude", "A")
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "응답은 영어로 쓴다", Body: "영어", Topic: "응답 언어", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "영어로"}, Who: aiB}); err != nil {
		t.Fatal(err)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	if !strings.Contains(c.Text, "- 대체 「"+old.Title+"」") || strings.Contains(c.Text, "추가") || c.ChangesShown != 1 {
		t.Fatalf("대체 한 줄이어야 한다(보인 %d):\n%s", c.ChangesShown, c.Text)
	}
}

func TestF6_올림과_내림을_구분한다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	up := save(t, s, memory.KindRule, "핵심으로 올릴 규칙", "본문", memory.ScopeGlobal, true)
	down := pinned(t, s, memory.SaveInput{Title: "핵심에서 내릴 규칙", Topic: "내릴 것"})
	SessionBundle(s, cfg, folder(here), "claude", "A")
	if _, err := s.Pin(up.ID, aiB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Unpin(down.ID, aiB); err != nil {
		t.Fatal(err)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C").Text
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
		"조정 0건": {`{"before":{"confirmed":3},"after":{"current":3},"adjusted":[]}`, []string{"기억 3개", "before-schema 사본", "backup restore로는 돌아가지 않는다"}, []string{"겹친", "건 중"}},
		"조정 있음": {`{"before":{"confirmed":9},"after":{"current":9},"adjusted":[{"memory":"m-a"},{"memory":"m-b"}]}`, []string{"겹친 현재값 2건", "건 중", "나머지는 orbit-mem ledger로 본다", "before-schema 사본", "다시 시작"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := store(t)
			if err := s.SetMeta("schema8.report", c.report); err != nil {
				t.Fatal(err)
			}
			text := SessionBundle(s, config.Default(), folder(here), "claude", "A").Text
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
	SessionBundle(s, cfg, folder(here), "claude", "A")
	editAs(t, s, keep.ID, "다른 세션이 고친 본문", aiB)
	if _, err := s.SetState(gone.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	re := SessionBundle(s, cfg, folder(here), "claude", "A") // 재개: 묶음 안 기억이 낡아 다시 만든다
	if !strings.Contains(re.Text, "다른 세션이 고친 본문") || strings.Contains(re.Text, gone.ID) {
		t.Fatalf("묶음이 다시 만들어지지 않았다:\n%s", re.Text)
	}
	if p := PromptInjectionFor(s, cfg, folder(here), "배포 순서가 어떻게 되지", "claude", "A", Options{NewsOnly: true}); strings.Contains(p.Text, "상시 핵심 바뀜") {
		t.Fatalf("묶음이 이미 반영한 변경을 다시 알렸다:\n%s", p.Text)
	}
}

// F5(AC-28): 사용자 말 출처로 새로 만든 기억도 「추가」 줄이다. 대화 AI의 저장도, 정리 보고의 add 항목도(인용이 사용자 말이다).
func TestF5_사용자_말로_새로_만든_기억은_추가_줄로_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	SessionBundle(s, cfg, folder(here), "claude", "A")
	nw, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "릴리스는 목요일에 낸다", Body: "본문", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "릴리스는 목요일"}, Who: aiB})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "AI가 추론한 사실", Body: "본문", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "B"}, Who: aiB}); err != nil {
		t.Fatal(err)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	if !strings.Contains(c.Text, "- 추가 「"+nw.Title+"」") || strings.Contains(c.Text, "AI가 추론한 사실") || c.ChangesShown != 1 {
		t.Fatalf("추가 줄:\n%s", c.Text)
	}
}

func TestF5_정리_보고의_add_항목도_추가_줄로_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	SessionBundle(s, cfg, folder(here), "claude", "A")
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
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	if !strings.Contains(c.Text, "「배포는 금요일에 하지 않는다」") || !strings.Contains(c.Text, "추가") {
		t.Fatalf("정리 보고의 add가 추가 줄로 안 나온다:\n%s", c.Text)
	}
}

// 검토 2회차 N2(검토자 재현): 훅 1이 묶음을 다시 만든 뒤 다른 세션이 핵심을 고치고, 옛 묶음을 읽은 훅 2가 다시 만들어도
// 묶음을 바꾼 것은 훅 1이다. 훅 2가 원장 자리를 옮기지 않아 요청 훅이 그 고침을 한 번 알린다.
func TestN2_옛_묶음을_읽은_훅의_다시_만들기가_원장_자리를_옮기지_못한다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	keep := pinned(t, s, memory.SaveInput{Title: "답은 존댓말로 한다", Topic: "존댓말"})
	gone := pinned(t, s, memory.SaveInput{Title: "곧 치울 핵심", Topic: "곧 치움"})
	first := SessionBundle(s, cfg, folder(here), "claude", "A")
	if _, err := s.SetState(gone.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	SessionBundle(s, cfg, folder(here), "claude", "A") // 훅 1: 다시 만들어 저장한다
	editAs(t, s, keep.ID, "다른 세션이 나중에 고친 본문", aiB)
	if _, rebuilt := rebuildBundle(s, cfg, folder(here), "claude", "A", first.MemoryIDs, nil, bundleForm{limit: MaxSessionStartRunes}); !rebuilt {
		t.Fatal("훅 2의 다시 만들기가 일어나야 한다(저장은 못 한다)")
	}
	p := PromptInjectionFor(s, cfg, folder(here), "배포 순서가 어떻게 되지", "claude", "A", Options{NewsOnly: true})
	if strings.Count(p.Text, "상시 핵심 바뀜") != 1 {
		t.Fatalf("나중의 고침을 한 번 알려야 한다:\n%s", p.Text)
	}
}

// reportOf runs items as one cleanup report and returns its change id.
func reportOf(t *testing.T, s *memory.Store, items []memory.LearnItem) string {
	t.Helper()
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
	res, err := s.LearnReport(tk.Ticket, items, memory.LearnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range res.Items {
		if !it.Applied {
			t.Fatalf("항목이 적용되지 않았다: %+v", res.Items)
		}
	}
	return res.Items[0].LedgerIDs[0]
}

// N3·N4: 정리 보고 하나는 변경 하나다. 기억이 여럿이어도 줄 하나이고 보인 수 1, 대표 줄은 사용자 말 대체이며 나머지는 라벨별 수다.
func TestN3_N4_정리_보고_하나는_한_줄이고_대표_줄은_사용자_말_대체다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	aiCore, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "AI가 배운 핵심 사실", Body: "본문", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pin(aiCore.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	rule := quoteRule(t, s, "릴리스 노트는 영어로 쓴다", "릴리스 노트 언어")
	SessionBundle(s, cfg, folder(here), "claude", "A")
	id := reportOf(t, s, []memory.LearnItem{
		{Kind: memory.LearnEdit, Host: "claude", Session: "due-0", MemoryID: aiCore.ID, Body: "고친 본문", Note: "근거"}, // 핵심 AI 기억 고침이 먼저 기록된다
		{Kind: memory.LearnSupersede, Host: "claude", Session: "due-0", Quote: "한국어로 써 달라고 했다", MemoryID: rule.ID, MemoryKind: memory.KindRule, AppliesTo: "user",
			Title: "릴리스 노트는 한국어로 쓴다", Body: "영어로 쓰지 않는다", Topic: "릴리스 노트 언어", Note: "근거"},
	})
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	if c.ChangesShown != 1 {
		t.Fatalf("변경 하나가 보인 수 1이어야 한다: %d\n%s", c.ChangesShown, c.Text)
	}
	if !strings.Contains(c.Text, "- 대체 「릴리스 노트는 영어로 쓴다」 — "+id) || !strings.Contains(c.Text, " 외 ") || strings.Contains(c.Text, "\n- 외 ") {
		t.Fatalf("대표 줄이 사용자 말 대체여야 하고 나머지는 외 …로 붙는다:\n%s", c.Text)
	}
}

// N4: 「외 N건」은 변경 수이고 줄 수가 아니다(여섯 변경 가운데 둘이 기억 여럿을 건드려도 외 1건).
func TestN4_외_건수는_변경_단위다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	var ms []memory.Memory
	for i := 0; i < 8; i++ {
		ms = append(ms, quoteRule(t, s, fmt.Sprintf("규칙 %c 하나", 'A'+i), fmt.Sprintf("주제 %c", 'A'+i)))
	}
	SessionBundle(s, cfg, folder(here), "claude", "A")
	for i := 0; i < 4; i++ { // 변경 넷: 하나씩
		editAs(t, s, ms[i].ID, "고침", aiB)
	}
	reportOf(t, s, []memory.LearnItem{ // 변경 하나가 기억 둘
		{Kind: memory.LearnEdit, Host: "claude", Session: "due-0", MemoryID: ms[4].ID, Body: "정리가 고침", Note: "근거"},
		{Kind: memory.LearnEdit, Host: "claude", Session: "due-0", MemoryID: ms[5].ID, Body: "정리가 고침", Note: "근거"},
	})
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	// 변경 다섯(하나씩 넷 + 보고 하나): 다섯 줄이고 외 건수가 없다. 기억 수(여섯)로 세면 외 1건이 붙는다.
	if c.ChangesShown != 5 || strings.Contains(c.Text, "외 1건") || strings.Contains(c.Text, "\n- 외 ") {
		t.Fatalf("변경 5개: 보인 %d\n%s", c.ChangesShown, c.Text)
	}
}

// N6: 핵심 자리를 못 지킨 까닭마다 줄 글이 다르다.
func TestN6_핵심에서_빠진_까닭마다_줄_글이_다르다(t *testing.T) {
	for reason, want := range map[string]string{memory.PinReasonCoreFull: "한도 초과", memory.PinReasonNotPinnable: "올릴 수 없는 기억", "": "까닭 미상", "새 까닭": "까닭 미상"} {
		if got := pinDropWord(reason); got != want {
			t.Errorf("pinDropWord(%q) = %q, want %q", reason, got, want)
		}
		g := memory.ChangeGroup{ChangeID: "l-1", Lines: []memory.ChangeLine{
			{ChangeID: "l-1", Title: "대체된 규칙", Label: memory.ChangeLabelSupersede},
			{ChangeID: "l-1", Title: "후계", Label: memory.ChangeLabelPinDropped, Reason: reason}}}
		if line := changeLine(g); line != "- 대체 「대체된 규칙」 — l-1 · 상시 핵심에서 빠짐("+want+")" {
			t.Errorf("줄 %q", line)
		}
		only := memory.ChangeGroup{ChangeID: "l-2", Lines: []memory.ChangeLine{{ChangeID: "l-2", Title: "후계", Label: memory.ChangeLabelPinDropped, Reason: reason}}}
		if line := changeLine(only); line != "- 상시 핵심에서 빠짐("+want+") 「후계」 — l-2" {
			t.Errorf("단독 줄 %q", line)
		}
	}
}

// N8 (나): 대표 줄 뒤의 나머지는 라벨별 수로 적는다.
func TestN8_나머지는_라벨별_수로_적는다(t *testing.T) {
	lines := []memory.ChangeLine{{ChangeID: "l-1", Title: "대표", Label: memory.ChangeLabelSupersede}}
	for _, l := range []memory.ChangeLabel{memory.ChangeLabelEdit, memory.ChangeLabelSupersede, memory.ChangeLabelEdit, memory.ChangeLabelRemove} {
		lines = append(lines, memory.ChangeLine{ChangeID: "l-1", Title: "나머지", Label: l})
	}
	if got, want := changeLine(memory.ChangeGroup{ChangeID: "l-1", Lines: lines}), "- 대체 「대표」 — l-1 외 대체 1·치움 1·고침 2"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// N8 (다): 요청 훅이 알리는 기준은 묶음을 만들기 전에 읽은 원장 자리다. 만드는 사이(만든 뒤 저장 전)에 다른 세션이 핵심을
// 고쳐도 그 변경은 묶음에 없으므로 뒤 요청 훅이 알린다.
func TestN8_묶음을_만드는_사이에_들어온_핵심_변경도_요청_훅이_알린다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	core := pinned(t, s, memory.SaveInput{Title: "답은 존댓말로 한다", Topic: "존댓말"})
	afterBuild = func() { editAs(t, s, core.ID, "만드는 사이에 다른 세션이 고친 본문", aiB) }
	t.Cleanup(func() { afterBuild = nil })
	SessionBundle(s, cfg, folder(here), "claude", "A")
	afterBuild = nil
	if p := PromptInjectionFor(s, cfg, folder(here), "배포 순서가 어떻게 되지", "claude", "A", Options{NewsOnly: true}); strings.Count(p.Text, "상시 핵심 바뀜") != 1 {
		t.Fatalf("묶음을 만드는 사이의 변경을 알려야 한다:\n%s", p.Text)
	}
}
