package inject

// 「바뀐 것」: 지난 사람 세션 시작 뒤 다른 세션·정리 에이전트가 바꾼 사용자 말 출처 기억·
// 상시 핵심 변경을 세션 시작에 한 덩이로 알리고, 요청 훅이 세션 중 상시 핵심 변경을 한 번 알린다.

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const changedHeading = "[orbit-mem 기억 · 바뀐 것]"

var aiB = memory.Who{Actor: memory.ActorAI, Session: "B", Host: "claude"}

// quoteRule saves a rule the user's words are the source of, in the global scope.
func quoteRule(t *testing.T, s *memory.Store, title, topic string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: "본문 " + title, Topic: topic, Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// lastChange is the id of the newest ledger line.
func lastChange(t *testing.T, s *memory.Store) string {
	t.Helper()
	es, err := s.Ledger(memory.LedgerFilter{Limit: 1})
	if err != nil || len(es) == 0 {
		t.Fatalf("ledger: %v %v", es, err)
	}
	return es[0].ID
}

// editAs changes a memory's body as who.
func editAs(t *testing.T, s *memory.Store, id, body string, who memory.Who) {
	t.Helper()
	if _, err := s.Update(memory.UpdateInput{ID: id, Body: &body, Who: who, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
}

func TestAC18_다른_세션이_사용자_말_규칙을_대체하면_다음_사람_세션_시작에_한_번만_바뀐_것으로_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	old := quoteRule(t, s, "응답은 한국어로 쓴다", "응답 언어")
	SessionBundle(s, cfg, folder(here), "claude", "A") // 지난 사람 세션 시작
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "응답은 영어로 쓴다", Body: "영어", Topic: "응답 언어", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "B"}, Who: aiB}); err != nil {
		t.Fatal(err)
	}
	change := lastChange(t, s)
	if got, _ := s.Get(old.ID); got.State != memory.StateSuperseded {
		t.Fatalf("준비가 어긋났다: %+v", got)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	for _, want := range []string{changedHeading, "대체", "「응답은 한국어로 쓴다」", change, "되돌리려면 말씀하세요"} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("바뀐 것에 %q가 없다:\n%s", want, c.Text)
		}
	}
	if c.ChangesShown != 1 {
		t.Errorf("보인 줄 수 %d, 1이어야 한다", c.ChangesShown)
	}
	if d := SessionBundle(s, cfg, folder(here), "claude", "D"); strings.Contains(d.Text, changedHeading) || d.ChangesShown != 0 {
		t.Errorf("그다음 세션에는 나오면 안 된다:\n%s", d.Text)
	}
}

func TestAC18_보는_곳별로_따로_남는다_한_곳이_받아도_다른_호스트_첫_세션은_받는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	quoteRule(t, s, "보고는 짧게 쓴다", "보고 길이")
	SessionBundle(s, cfg, folder(here), "claude", "A")
	SessionBundle(s, cfg, folder(here), "codex", "A2")
	editAs(t, s, quoteRule(t, s, "커밋은 영어로", "커밋 언어").ID, "바뀐 본문", aiB)
	if c := SessionBundle(s, cfg, folder(here), "claude", "C"); !strings.Contains(c.Text, changedHeading) {
		t.Fatalf("claude가 못 받았다:\n%s", c.Text)
	}
	if x := SessionBundle(s, cfg, folder(here), "codex", "X"); !strings.Contains(x.Text, changedHeading) {
		t.Fatalf("claude가 받았다고 codex 몫이 빠졌다:\n%s", x.Text)
	}
}

func TestAC18_지난_세션이_스스로_한_변경과_사람_명령_변경은_알리지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	r := quoteRule(t, s, "응답은 한국어로 쓴다", "응답 언어")
	SessionBundle(s, cfg, folder(here), "claude", "A")
	editAs(t, s, r.ID, "A가 고친 본문", memory.Who{Actor: memory.ActorAI, Session: "A", Host: "claude"}) // 사람이 지켜본 변경
	editAs(t, s, r.ID, "사람이 고친 본문", memory.Who{})                                                   // 사람 명령
	if c := SessionBundle(s, cfg, folder(here), "claude", "C"); strings.Contains(c.Text, changedHeading) {
		t.Fatalf("알릴 것이 없다:\n%s", c.Text)
	}
}

func TestAC18_정리_에이전트가_고친_것도_바뀐_것에_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	r := quoteRule(t, s, "응답은 한국어로 쓴다", "응답 언어")
	SessionBundle(s, cfg, folder(here), "claude", "A")
	editAs(t, s, r.ID, "정리가 고친 본문", memory.Who{Actor: memory.ActorAutomation, Channel: memory.ChannelLearnReport})
	if c := SessionBundle(s, cfg, folder(here), "claude", "C"); !strings.Contains(c.Text, "고침") || !strings.Contains(c.Text, "「응답은 한국어로 쓴다」") {
		t.Fatalf("정리 변경이 안 나온다:\n%s", c.Text)
	}
}

func TestAC19_바뀐_것이_여섯_건이면_다섯_줄과_나머지_건수만_나오고_세션_시작은_한도_안이다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, quoteRule(t, s, fmt.Sprintf("규칙 %c 하나", 'A'+i), fmt.Sprintf("주제 %c", 'A'+i)).ID)
	}
	SessionBundle(s, cfg, folder(here), "claude", "A")
	for _, id := range ids {
		editAs(t, s, id, "다른 세션이 고친 본문", aiB)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	if n := strings.Count(c.Text, "\n- 고침 "); n != 5 {
		t.Fatalf("줄 %d개, 5개여야 한다:\n%s", n, c.Text)
	}
	if !strings.Contains(c.Text, "외 1건") || c.ChangesShown != 5 {
		t.Fatalf("나머지 건수나 보인 수가 틀렸다(%d):\n%s", c.ChangesShown, c.Text)
	}
	if utf8.RuneCountInString(c.Text) > MaxSessionStartRunes {
		t.Fatalf("한도 초과 %d", utf8.RuneCountInString(c.Text))
	}
}

func TestAC23_상시_핵심이_한도까지_차도_바뀐_것_다섯_줄이_들어가고_6000자_이하이며_최근_결정이_없다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	body := strings.Repeat("늘 지키는 규칙의 본문이다. ", 8) // 약 100자
	for i, used := 0, 0; used < memory.UserCoreRunes-300; i++ {
		m := pinned(t, s, memory.SaveInput{Title: fmt.Sprintf("핵심 규칙 %d번", i), Body: body, Topic: fmt.Sprintf("핵심 %d", i)})
		used += utf8.RuneCountInString(memory.CoreEntry(m))
	}
	save(t, s, memory.KindDecision, "최근에 정한 결정", "본문", memory.ScopeGlobal, true)
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, quoteRule(t, s, fmt.Sprintf("바뀔 규칙 %c", 'A'+i), fmt.Sprintf("바뀔 %c", 'A'+i)).ID)
	}
	SessionBundle(s, cfg, folder(here), "claude", "A")
	for _, id := range ids {
		editAs(t, s, id, "다른 세션이 고친 본문", aiB)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	if n := strings.Count(c.Text, "\n- 고침 "); n != 5 {
		t.Fatalf("바뀐 것 줄 %d개:\n%s", n, c.Text)
	}
	if n := utf8.RuneCountInString(c.Text); n > MaxSessionStartRunes {
		t.Fatalf("세션 시작 %d자 > %d", n, MaxSessionStartRunes)
	}
	if strings.Contains(c.Text, "최근 결정") || strings.Contains(c.Text, "감사 목록") || strings.Contains(c.Text, "넘어간 어긋남") || strings.Contains(c.Text, "되돌림 —") {
		t.Fatalf("걷어낸 줄이 남았다:\n%s", c.Text)
	}
}

func TestAC25_다른_세션이_상시_핵심을_바꾸면_이_세션의_다음_요청_훅에_그_변경이_한_번_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	core := pinned(t, s, memory.SaveInput{Title: "답은 한국어 존댓말로 한다", Topic: "답 말투"})
	SessionBundle(s, cfg, folder(here), "claude", "A")
	editAs(t, s, core.ID, "다른 세션이 고친 핵심 본문", aiB)
	change := lastChange(t, s)
	p := PromptInjectionFor(s, cfg, folder(here), "배포 순서가 어떻게 되지", "claude", "A", Options{})
	RecordShown(s, "claude", "A", p)
	for _, want := range []string{newsHead, "상시 핵심", "답은 한국어 존댓말로 한다", change} {
		if !strings.Contains(p.Text, want) {
			t.Errorf("요청 훅에 %q가 없다:\n%s", want, p.Text)
		}
	}
	again := PromptInjectionFor(s, cfg, folder(here), "배포 순서가 어떻게 되지", "claude", "A", Options{})
	if strings.Contains(again.Text, "상시 핵심") {
		t.Fatalf("한 번만 나와야 한다:\n%s", again.Text)
	}
	// 이 세션 자신의 변경은 알리지 않는다.
	editAs(t, s, core.ID, "이 세션이 고친 본문", memory.Who{Actor: memory.ActorAI, Session: "A", Host: "claude"})
	if own := PromptInjectionFor(s, cfg, folder(here), "배포 순서가 어떻게 되지", "claude", "A", Options{}); strings.Contains(own.Text, "상시 핵심") {
		t.Fatalf("자기 변경이 나왔다:\n%s", own.Text)
	}
}

func TestChanges_새_기억_줄은_다른_세션이_저장한_사용자_말_출처_기억만_센다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	SessionBundle(s, cfg, folder(here), "claude", "A")
	later(s, time.Minute) // 새 기억은 묶음을 만든 시각보다 뒤에 확정된 것이다
	userSaid, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "사용자가 말한 배포 주소", Body: "주소", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "배포 주소는 이렇다"}, Who: aiB})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "AI가 추론한 배포 사실", Body: "추론", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "B"}, Who: aiB}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "이 세션이 저장한 사용자 말 사실", Body: "내 것", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "이 세션 말"}, Who: memory.Who{Actor: memory.ActorAI, Session: "A", Host: "claude"}}); err != nil {
		t.Fatal(err)
	}
	p := PromptInjectionFor(s, cfg, folder(here), "배포 주소가 뭐였지", "claude", "A", Options{NewsOnly: true})
	if !strings.Contains(p.Text, "새 기억") || !strings.Contains(p.Text, userSaid.ID) {
		t.Fatalf("다른 세션의 사용자 말 기억이 새 기억으로 안 나온다:\n%s", p.Text)
	}
	for _, bad := range []string{"AI가 추론한 배포 사실", "이 세션이 저장한"} {
		if strings.Contains(p.Text, bad) {
			t.Errorf("%q는 새 기억 줄에 나오면 안 된다:\n%s", bad, p.Text)
		}
	}
}

// AC-28(바뀐 것 표시 부분): 정리 에이전트 보고의 supersede 항목은 원장에 정리 통로·automation으로 남고 다음 사람 세션 시작의
// 「바뀐 것」에 대체로 나온다. 보고 하나는 변경 하나라 변경 id도 하나다.
func TestAC28_정리_에이전트_보고의_대체가_다음_사람_세션_바뀐_것에_나온다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	old := quoteRule(t, s, "릴리스 노트는 영어로 쓴다", "릴리스 노트 언어")
	SessionBundle(s, cfg, folder(here), "claude", "A")
	now := s.Now().UnixMilli()
	for i := range memory.LearnMinSessions { // 정리가 돌 때다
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
	res, err := s.LearnReport(tk.Ticket, []memory.LearnItem{{Kind: memory.LearnSupersede, Host: "claude", Session: "due-0", Quote: "한국어로 써 달라고 했다", MemoryID: old.ID, MemoryKind: memory.KindRule, AppliesTo: "user",
		Title: "릴리스 노트는 한국어로 쓴다", Body: "영어로 쓰지 않는다", Topic: "릴리스 노트 언어", Note: "대화 요지에 근거가 있다"}}, memory.LearnOptions{})
	if err != nil || len(res.Items) != 1 || !res.Items[0].Applied || len(res.Items[0].LedgerIDs) != 1 {
		t.Fatalf("보고가 적용되지 않았다: %+v %v", res, err)
	}
	entry, err := s.LedgerEntry(res.Items[0].LedgerIDs[0])
	if err != nil || entry.Actor != memory.ActorAutomation || entry.Channel != memory.ChannelLearnReport {
		t.Fatalf("원장 줄 %+v %v", entry, err)
	}
	c := SessionBundle(s, cfg, folder(here), "claude", "C")
	for _, want := range []string{changedHeading, "대체", "「릴리스 노트는 영어로 쓴다」", entry.ID} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("바뀐 것에 %q가 없다:\n%s", want, c.Text)
		}
	}
}
