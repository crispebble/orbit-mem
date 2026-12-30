package inject

// 기본(90일)보다 짧은 재검토 주기를 정한 기억은 재검토일이 지나면 확인 전까지 자동 주입 어느 길로도 넣지 않는다.
// 주기를 정하지 않았거나 90일 이상이면 지금처럼 표시만 하고 넣는다.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const (
	// shortDays is the short review period of the test memories, past is a day after it, longPast after the default.
	shortDays = 8
	past      = 9 * 24 * time.Hour
	longPast  = 92 * 24 * time.Hour
)

// heldRule saves a user's rule in the global scope with the review period days (0 sets none), its title as its
// topic, triggered by tools.
func heldRule(t *testing.T, s *memory.Store, title string, days int, tools ...string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: "본문 " + title, Topic: title, Scope: memory.ScopeGlobal,
		ReviewAfterDays: days, Tools: tools, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func pin(t *testing.T, s *memory.Store, m memory.Memory) {
	t.Helper()
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
}

// reviewLineRe is the session start's count line.
var reviewLineRe = regexp.MustCompile(`(?m)^` + reviewMark + `.*$`)

// gone fails when the injection names m anywhere: its id or its title.
func gone(t *testing.T, path string, inj Injection, m memory.Memory) {
	t.Helper()
	rest := reviewLineRe.ReplaceAllString(inj.Text, "") // 개수 줄은 빠진 기억의 id를 말한다
	if slices.Contains(inj.MemoryIDs, m.ID) || strings.Contains(rest, m.ID) || strings.Contains(inj.Text, m.Title) {
		t.Errorf("%s: 확인 전까지 넣지 않을 「%s」가 들어갔습니다:\n%s", path, m.Title, inj.Text)
	}
}

func there(t *testing.T, path string, inj Injection, ms ...memory.Memory) {
	t.Helper()
	for _, m := range ms {
		if !slices.Contains(inj.MemoryIDs, m.ID) {
			t.Errorf("%s: 「%s」가 빠졌습니다:\n%s", path, m.Title, inj.Text)
		}
	}
}

func TestHeld_상시_핵심은_고정했어도_재검토일부터_묶음과_위임_역할_지침에서_빠진다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	short := heldRule(t, s, "이번 달 19일까지 운영을 멈추지 않는다", shortDays)
	plain := heldRule(t, s, "답은 존댓말로 쓴다", 0)
	ninety := heldRule(t, s, "보고는 한국어로 쓴다", memory.DefaultReviewDays)
	for _, m := range []memory.Memory{short, plain, ninety} {
		pin(t, s, m)
	}
	later(s, shortDays*24*time.Hour-time.Hour) // 재검토일 전
	there(t, "재검토일 전 묶음", SessionBundle(s, cfg, folder(here), "claude", "A"), short, plain, ninety)
	there(t, "재검토일 전 위임", SubagentStart(s, cfg, folder(here), ""), short, plain, ninety)
	later(s, time.Hour) // 재검토일
	start := SessionBundle(s, cfg, folder(here), "claude", "B")
	gone(t, "재검토일의 묶음", start, short)
	there(t, "재검토일의 묶음", start, plain, ninety)
	sub := SubagentStart(s, cfg, folder(here), "")
	gone(t, "위임 역할 지침", sub, short)
	there(t, "위임 역할 지침", sub, plain, ninety)
	// 90일이 지나면 주기를 정하지 않았거나 90일인 것은 재검토 후보여도 넣는다.
	later(s, longPast)
	old := SessionBundle(s, cfg, folder(here), "claude", "C")
	gone(t, "90일 뒤 묶음", old, short)
	there(t, "90일 뒤 묶음", old, plain, ninety)
}

func TestHeld_89일_주기는_빠지고_90일_주기는_표시만_한다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	short := heldRule(t, s, "결제 점검 창은 화요일 새벽이다", 89, "Bash")
	long := heldRule(t, s, "결제 정산 창은 수요일 새벽이다", 90, "Bash")
	later(s, longPast)
	got := ToolInjection(s, cfg, folder(here), "claude", "A", "Bash", "")
	gone(t, "도구 직전", got, short)
	if line := lineOf(got.Text, long.ID); !strings.Contains(line, reviewMark) {
		t.Fatalf("90일 주기는 표시하고 넣습니다:\n%s", got.Text)
	}
}

func TestHeld_도구_직전에는_빠진_자리를_다음_기억이_채운다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	first := heldRule(t, s, "커밋 전에 변경 목록을 본다", 0, "Bash")
	later(s, time.Minute)
	second := heldRule(t, s, "커밋 메시지는 영어로 쓴다", 0, "Bash")
	later(s, time.Minute)
	short := heldRule(t, s, "이번 주에는 커밋을 미룬다", shortDays, "Bash")
	later(s, past)
	got := ToolInjection(s, cfg, folder(here), "claude", "A", "Bash", "")
	gone(t, "도구 직전", got, short)
	there(t, "도구 직전", got, first, second) // 호출당 두 줄
	if strings.Contains(got.Text, toolPointerHead) {
		t.Errorf("가리키기 줄이 남았습니다:\n%s", got.Text)
	}
}

func TestHeld_요청_회상의_확실한_줄에서_빠지고_다음_기억이_채운다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	cfg.RecallMaxLines = 3 // 확실한 단만
	var plain []memory.Memory
	for _, title := range []string{"배포 창 금요일 오후 일정 하나", "배포 창 금요일 오후 일정 둘", "배포 창 금요일 오후 일정 셋"} {
		plain = append(plain, saveReview(t, s, title, memory.ScopeGlobal))
		later(s, time.Minute)
	}
	short := heldRule(t, s, "배포 창 금요일 오후 일정 임시", shortDays)
	before := PromptInjectionFor(s, cfg, folder(here), reviewAsk, "claude", "A", Options{})
	there(t, "재검토일 전 요청 회상", before, short)
	later(s, past)
	got := PromptInjectionFor(s, cfg, folder(here), reviewAsk, "claude", "B", Options{})
	gone(t, "요청 회상", got, short)
	there(t, "요청 회상", got, plain...)
}

func TestHeld_요청_회상의_후보_줄에서_빠진다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	short, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "kafka consumer lag alert silencing", Body: "Silenced for the migration.",
		Scope: memory.ScopeGlobal, ReviewAfterDays: shortDays, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	before := PromptInjectionFor(s, config.Default(), folder(here), candidatePrompt, "claude", "A", Options{})
	if !slices.Contains(before.CandidateIDs, short.ID) {
		t.Fatalf("준비가 어긋났습니다: 후보 줄에 없습니다\n%s", before.Text)
	}
	later(s, past)
	got := PromptInjectionFor(s, config.Default(), folder(here), candidatePrompt, "claude", "B", Options{})
	gone(t, "후보 줄", got, short)
	there(t, "후보 줄", got, sure, maybe)
}

func TestHeld_분야_줄의_개수와_대표에서_빠진다(t *testing.T) {
	s := store(t)
	tag := []string{memory.DomainPrefix + "법무"}
	save := func(title string, days int) memory.Memory {
		m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Body: "법무팀 확인", Tags: tag, Scope: memory.ScopeGlobal,
			ReviewAfterDays: days, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	plain := save("계약 해지 통지 기한", 0)
	short := save("계약 해지 통지 임시 유예", shortDays)
	const ask = "계약 해지 통지 일정을 알려 줘"
	if got := PromptInjectionFor(s, config.Default(), folder(here), ask, "claude", "A", Options{}); !strings.Contains(got.Text, "신호 2개") {
		t.Fatalf("준비가 어긋났습니다:\n%s", got.Text)
	}
	later(s, past)
	got := PromptInjectionFor(s, config.Default(), folder(here), ask, "claude", "B", Options{})
	gone(t, "분야 줄", got, short)
	there(t, "분야 줄", got, plain)
	if !strings.Contains(got.Text, "신호 1개") {
		t.Errorf("분야 개수:\n%s", got.Text)
	}
}

func TestHeld_위임_회상에서_빠진다(t *testing.T) {
	s := store(t)
	plain := saveReview(t, s, reviewTitle, memory.ScopeGlobal)
	short := heldRule(t, s, "배포 창 금요일 오후 일정 임시", shortDays)
	const task = "배포 창 금요일 오후 일정을 확인하고 릴리스를 준비해 줘"
	there(t, "재검토일 전 위임 회상", SubagentStart(s, config.Default(), folder(here), task), plain, short)
	later(s, past)
	got := SubagentStart(s, config.Default(), folder(here), task)
	gone(t, "위임 회상", got, short)
	there(t, "위임 회상", got, plain)
}

// 휘발 기억은 자기 만료(7일 이내)가 끝낸다. 빼면 주제 머리는 그대로 그 기억이라 옛 값까지 가려 주제가 빈다.
func TestHeld_휘발_기억은_주기를_정했어도_만료까지_넣고_옛_값은_계속_가린다(t *testing.T) {
	s := store(t)
	save := func(title, retention string, ttl, days int) memory.Memory {
		m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Topic: "배포 멈춤", Scope: memory.ScopeGlobal,
			Retention: retention, TTLDays: ttl, ReviewAfterDays: days, Tools: []string{"Bash"}, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	lasting := save("배포는 평소처럼 한다", "", 0, 0)
	later(s, time.Minute)
	week := save("이번 주는 배포를 멈춘다", memory.RetentionVolatile, 7, 2)
	later(s, 3*24*time.Hour)
	got := ToolInjection(s, config.Default(), folder(here), "claude", "A", "Bash", "")
	there(t, "만료 전", got, week)
	if slices.Contains(got.MemoryIDs, lasting.ID) {
		t.Errorf("휘발 기억 밑의 옛 값이 나왔습니다:\n%s", got.Text)
	}
}

func TestHeld_어긋남_줄의_새_쪽으로도_나오지_않는다(t *testing.T) {
	s := store(t)
	old := heldRule(t, s, "답은 항상 한글로 한다", 0)
	pin(t, s, old)
	nw := candidateIn(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "이번 주만 답은 영어로 한다", Scope: here, ReviewAfterDays: shortDays}, old)
	if got := SessionBundle(s, config.Default(), folder(here), "claude", "A"); !strings.Contains(got.Text, nw.Title) {
		t.Fatalf("준비가 어긋났습니다:\n%s", got.Text)
	}
	later(s, past)
	got := SessionBundle(s, config.Default(), folder(here), "claude", "B")
	gone(t, "어긋남 줄", got, nw)
	there(t, "어긋남 줄", got, old)
}

func TestHeld_바뀐_것_덩이와_상시_핵심_바뀜_줄에도_나오지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	SessionBundle(s, cfg, folder(here), "claude", "A") // 지난 사람 세션 시작
	save := func(title string, days int) memory.Memory {
		m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: "본문", Topic: title, Scope: memory.ScopeGlobal,
			ReviewAfterDays: days, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}, Who: aiB})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pin(m.ID, aiB); err != nil {
			t.Fatal(err)
		}
		return m
	}
	plain := save("응답은 한국어로 쓴다", 0)
	short := save("이번 주는 점검 응답을 먼저 쓴다", shortDays)
	later(s, past)
	news := PromptInjectionFor(s, cfg, folder(here), "", "claude", "A", Options{NewsOnly: true})
	if !strings.Contains(news.Text, plain.Title) {
		t.Fatalf("준비가 어긋났습니다: 상시 핵심 바뀜 줄이 없습니다\n%s", news.Text)
	}
	gone(t, "상시 핵심 바뀜", news, short)
	start := SessionBundle(s, cfg, folder(here), "claude", "C")
	if !strings.Contains(start.Text, changedHeading) || !strings.Contains(start.Text, plain.Title) {
		t.Fatalf("준비가 어긋났습니다: 바뀐 것 덩이가 없습니다\n%s", start.Text)
	}
	gone(t, "바뀐 것", start, short)
}

func TestHeld_정정_줄의_새_값으로도_나오지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	old := heldRule(t, s, "보고는 영어로 쓴다", 0)
	pin(t, s, old)
	SessionBundle(s, cfg, folder(here), "claude", "A")
	later(s, time.Hour)
	short, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "이번 주 보고는 한국어로 쓴다", Topic: old.Topic, Scope: memory.ScopeGlobal,
		ReviewAfterDays: shortDays, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "이번 주 보고는 한국어로 쓴다"}})
	if err != nil {
		t.Fatal(err)
	}
	later(s, past)
	got := PromptInjectionFor(s, cfg, folder(here), "", "claude", "A", Options{NewsOnly: true})
	gone(t, "정정 줄", got, short)
	if !strings.Contains(got.Text, voidPrefix) || !strings.Contains(got.Text, old.ID) {
		t.Errorf("옛 값이 무효라는 줄이 있어야 합니다:\n%s", got.Text)
	}
}

func TestHeld_세션의_고정_묶음은_빠질_기억이_생겼다고_다시_만들지_않는다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	short := heldRule(t, s, "이번 달 19일까지 운영을 멈추지 않는다", shortDays)
	pin(t, s, short)
	first := SessionBundle(s, cfg, folder(here), "claude", "A")
	later(s, past)
	if again := SessionBundle(s, cfg, folder(here), "claude", "A"); again.Text != first.Text {
		t.Fatalf("묶음을 다시 만들었습니다:\n%s", again.Text)
	}
	// 이미 받은 것이라 무효 줄도 내지 않는다.
	if news := PromptInjectionFor(s, cfg, folder(here), "", "claude", "A", Options{NewsOnly: true}); strings.Contains(news.Text, short.ID) {
		t.Errorf("무효 줄이 나왔습니다:\n%s", news.Text)
	}
	ResetSession(s, "claude", "A")
	gone(t, "compact 뒤 묶음", SessionBundle(s, cfg, folder(here), "claude", "A"), short)
}

func TestHeld_재검토_개수_줄은_함께_세고_빠지는_건수를_말한다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	saveReview(t, s, "전역 배포 규칙은 금요일 오후다", memory.ScopeGlobal)
	later(s, 91*24*time.Hour)
	line := func(session string) string {
		for _, l := range strings.Split(SessionBundle(s, cfg, folder(here), "claude", session).Text, "\n") {
			if strings.HasPrefix(l, reviewMark+" ") {
				return l
			}
		}
		return ""
	}
	if got := line("A"); !strings.HasPrefix(got, reviewMark+" 1건 —") || strings.Contains(got, "넣지 않") {
		t.Fatalf("빠지는 것이 없는 줄: %q", got)
	}
	heldRule(t, s, "점검 창 하나", shortDays)
	heldRule(t, s, "점검 창 둘", shortDays)
	later(s, past)
	if got := line("B"); !strings.HasPrefix(got, reviewMark+" 3건(2건은 확인 전까지 넣지 않음: ") {
		t.Fatalf("빠지는 건수 줄: %q", got)
	}
}

func TestHeld_확인하면_바로_돌아온다(t *testing.T) {
	const title = "이번 달 19일까지 운영을 멈추지 않는다"
	user := memory.Who{Actor: memory.ActorUser}
	for name, confirm := range map[string]func(*memory.Store, memory.Memory) error{
		"reviewed": func(s *memory.Store, m memory.Memory) error {
			_, err := s.Reviewed(m.ID, memory.Who{Actor: memory.ActorAI})
			return err
		},
		"고침": func(s *memory.Store, m memory.Memory) error {
			body := "다음 달 19일까지다"
			_, err := s.Update(memory.UpdateInput{ID: m.ID, Body: &body, Who: user})
			return err
		},
		"다시 저장": func(s *memory.Store, m memory.Memory) error {
			_, err := s.Save(memory.SaveInput{Kind: m.Kind, Title: m.Title, Body: m.Body, Topic: m.Topic, Scope: m.Scope,
				Source: memory.Source{Kind: memory.SourceQuote, Excerpt: m.Title}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := store(t)
			m := heldRule(t, s, title, shortDays, "Bash")
			later(s, past)
			gone(t, "확인 전", ToolInjection(s, config.Default(), folder(here), "claude", "A", "Bash", ""), m)
			if err := confirm(s, m); err != nil {
				t.Fatal(err)
			}
			there(t, "확인 뒤", ToolInjection(s, config.Default(), folder(here), "claude", "B", "Bash", ""), m)
		})
	}
}

func TestHeld_진단은_확인_전이라_넣지_않았다고_말한다(t *testing.T) {
	s := store(t)
	m := heldRule(t, s, reviewTitle, shortDays)
	pin(t, s, m)
	due := s.Now().Add(shortDays * 24 * time.Hour)
	later(s, past)
	d := Diagnose(s, config.Default(), DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: reviewAsk})
	var got Stage
	for _, st := range d.Stages {
		if st.Name == StageEligible {
			got = st
		}
	}
	want := []string{"8", due.Local().Format("2006-01-02")}
	if got.Status != No || got.Code != "held_for_review" || !slices.Equal(got.Args, want) || d.StoppedAt != StageEligible {
		t.Fatalf("eligible %+v (stopped %s), want held_for_review %v", got, d.StoppedAt, want)
	}
	for _, n := range d.Notes { // 같은 일을 「재검토 후보」 메모로 다시 말하지 않는다
		if n.Code == "review_due" {
			t.Errorf("notes %+v", d.Notes)
		}
	}
}

// 「바뀐 것」은 본 곳을 옮기므로, 확인 전까지 넣지 않는 기억의 변경을 말없이 빼면 그 변경은 다시 알릴 곳이 없다.
// 글 없이 건수와 변경 id로 알려 사람이 보고 되돌릴 수 있게 한다.
func TestHeld_바뀐_것은_글_없이_건수와_변경_id로_알린다(t *testing.T) {
	s := store(t)
	other := memory.Who{Actor: memory.ActorAI, Session: "Z", Host: "claude"}
	cfg := config.Default()
	var held []memory.Memory
	for _, title := range []string{"점검 첫째 규칙", "점검 둘째 규칙", "점검 셋째 규칙", "점검 넷째 규칙", "점검 다섯째 규칙"} {
		m := heldRule(t, s, title, shortDays)
		pin(t, s, m)
		held = append(held, m)
	}
	shown := heldRule(t, s, "답은 존댓말로 쓴다", 0)
	pin(t, s, shown)
	later(s, past)
	SessionBundle(s, cfg, folder(here), "claude", "A") // 여기까지의 변경은 본 것이 된다
	edit := func(m memory.Memory, tag string) string {
		tags := []string{tag}
		_, rep, err := s.UpdateWith(memory.UpdateInput{ID: m.ID, Tags: &tags, Action: "edit", Who: other})
		if err != nil {
			t.Fatal(err)
		}
		return rep.ChangeID
	}
	later(s, time.Hour)
	one := edit(held[0], "하나")
	start := SessionBundle(s, cfg, folder(here), "claude", "B")
	if want := "- 확인 전까지 넣지 않는 기억의 변경 1건(본문 생략): " + one + "\n"; !strings.Contains(start.Text, changedHeading) || !strings.Contains(start.Text, want) {
		t.Fatalf("덩이에 %q이 있어야 합니다:\n%s", want, start.Text)
	}
	gone(t, "바뀐 것의 빠진 변경", start, held[0])
	var ids []string
	for i, m := range held {
		later(s, time.Minute)
		ids = append(ids, edit(m, fmt.Sprintf("둘%d", i)))
	}
	edit(shown, "보임")
	start = SessionBundle(s, cfg, folder(here), "claude", "C")
	line := regexp.MustCompile(`(?m)^- 확인 전까지 넣지 않는 기억의 변경 5건\(본문 생략\): (\S+)·(\S+)·(\S+) 외 2건$`).FindStringSubmatch(start.Text)
	if line == nil || !strings.Contains(start.Text, shown.Title) {
		t.Fatalf("보이는 변경 줄과 다섯 건 줄이 있어야 합니다:\n%s", start.Text)
	}
	for _, id := range line[1:] {
		if !slices.Contains(ids, id) {
			t.Errorf("변경 id가 아닙니다: %s (%v)", id, ids)
		}
	}
	for _, m := range held {
		gone(t, "바뀐 것의 빠진 변경", start, m)
	}
	// 알린 변경은 본 것이 된다.
	if again := SessionBundle(s, cfg, folder(here), "claude", "D"); strings.Contains(again.Text, changedHeading) {
		t.Errorf("알린 변경이 다시 나왔습니다:\n%s", again.Text)
	}
}

// 빠진 것을 사람과 AI가 알 수 있게, 개수 줄이 확인 전까지 넣지 않는 기억의 id를 세 개까지 말한다.
func TestHeld_세션_시작의_개수_줄은_넣지_않는_기억의_id를_말한다(t *testing.T) {
	s := store(t)
	cfg := config.Default()
	var ids []string
	save := func(title string) {
		ids = append(ids, heldRule(t, s, title, shortDays).ID)
		later(s, time.Minute)
	}
	save("점검 첫째 규칙")
	later(s, past)
	one := SessionBundle(s, cfg, folder(here), "claude", "A")
	if want := reviewMark + " 1건(1건은 확인 전까지 넣지 않음: " + ids[0] + ") — "; !strings.Contains(one.Text, want) {
		t.Fatalf("%q가 있어야 합니다:\n%s", want, one.Text)
	}
	for _, title := range []string{"점검 둘째 규칙", "점검 셋째 규칙", "점검 넷째 규칙", "점검 다섯째 규칙"} {
		save(title)
	}
	later(s, past)
	start := SessionBundle(s, cfg, folder(here), "claude", "B")
	if want := reviewMark + " 5건(5건은 확인 전까지 넣지 않음: " + strings.Join(ids[:3], "·") + " 외 2건) — 쓰기 전에"; !strings.Contains(start.Text, want) {
		t.Fatalf("%q가 있어야 합니다:\n%s", want, start.Text)
	}
}
