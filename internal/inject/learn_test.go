package inject

// 배우는 정리의 문맥 줄(T8): 지시 한 줄의 꼴, 요청 훅 한도에서 회상 몫을 줄이는 Reserve, 세션 시작의 지난 결과·미실행 알림.

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const testTicket = "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789-_AbCdE" // 43자

func inLang(t *testing.T, l i18n.Lang) {
	t.Helper()
	prev := i18n.Current()
	i18n.Set(l)
	t.Cleanup(func() { i18n.Set(prev) })
}

func TestCleanupInstruction_한_줄이고_에이전트_백그라운드_표를_담고_표_앞뒤는_다른_표_글자가_아니다(t *testing.T) {
	if len(testTicket) != 43 {
		t.Fatal("시험 표는 43자")
	}
	for _, l := range i18n.Langs {
		inLang(t, l)
		line := CleanupInstruction(testTicket)
		if strings.Contains(line, "\n") || strings.TrimSpace(line) != line {
			t.Fatalf("%s: 한 줄이 아니다: %q", l, line)
		}
		if strings.Count(line, testTicket) != 1 || !strings.Contains(line, "orbit-mem:cleanup") {
			t.Fatalf("%s: 표 또는 에이전트 이름: %q", l, line)
		}
		// AI가 읽는 글이라 사람의 언어 설정과 상관없이 한국어 문구다.
		if !strings.Contains(line, "백그라운드") || strings.Contains(line, "Carry on") {
			t.Fatalf("%s: 백그라운드 말이 없다: %q", l, line)
		}
		i := strings.Index(line, testTicket)
		if before := line[i-1]; before != ' ' {
			t.Fatalf("%s: 표 앞은 공백: %q", l, line)
		}
		if after := line[i+len(testTicket):]; after != "" && !regexp.MustCompile(`^[^A-Za-z0-9_-]`).MatchString(after) {
			t.Fatalf("%s: 표 뒤는 다른 표 글자가 아니다: %q", l, line)
		}
		// 사람에게 묻는 말·도구 지시를 넣지 않는다.
		for _, bad := range []string{"?", "run_in_background", "Agent(", "Task("} {
			if strings.Contains(line, bad) {
				t.Fatalf("%s: %q가 들어 있다: %q", l, bad, line)
			}
		}
	}
}

func TestWithLine_글_뒤에_한_줄을_붙이고_글자_수와_기억_id를_지킨다(t *testing.T) {
	inj := Injection{Text: "앞 글", MemoryIDs: []string{"m-1"}, Chars: 3}
	got := inj.WithLine("  줄  ")
	if got.Text != "앞 글\n줄" || got.Chars != 5 || len(got.MemoryIDs) != 1 {
		t.Fatalf("%+v", got)
	}
	empty := Injection{}.WithLine("줄")
	if empty.Text != "줄" || empty.Chars != 1 || empty.MemoryIDs == nil {
		t.Fatalf("빈 글에 붙이면 그 줄뿐: %+v", empty)
	}
	if same := inj.WithLine("   "); same.Text != inj.Text {
		t.Fatalf("빈 줄은 붙이지 않는다: %+v", same)
	}
}

func TestPrompt_Reserve는_회상_몫을_줄여_한도를_늘리지_않고_0이면_글자_그대로다(t *testing.T) {
	s := store(t)
	for i := range 6 {
		saveReview(t, s, fmt.Sprintf("배포 창은 금요일 오후다 %d번째", i), memory.ScopeGlobal)
	}
	cfg := config.Default()
	base := PromptInjectionFor(s, cfg, folder(here), reviewAsk, "claude", "A", Options{})
	if base.Chars == 0 {
		t.Fatal("회상이 비었다: 시험 전제")
	}
	same := PromptInjectionFor(s, cfg, folder(here), reviewAsk, "claude", "A", Options{Reserve: 0})
	if same.Text != base.Text {
		t.Fatal("Reserve 0은 기존과 글자 그대로여야 한다")
	}
	small := PromptInjectionFor(s, cfg, folder(here), reviewAsk, "claude", "A", Options{Reserve: MaxHookRunes - 20})
	if small.Chars > 20 {
		t.Fatalf("남은 몫 20자인데 %d자: %q", small.Chars, small.Text)
	}
	line := CleanupInstruction(testTicket)
	mid := PromptInjectionFor(s, cfg, folder(here), reviewAsk, "claude", "A", Options{Reserve: runes(line) + 1}).WithLine(line)
	if mid.Chars > MaxHookRunes {
		t.Fatalf("한도를 넘었다: %d", mid.Chars)
	}
}

// finishedRun makes a finished cleanup whose counts are given. The store's clock is fixed, so the sessions
// that make it due start an hour before it.
func finishedRun(t *testing.T, s *memory.Store, counts string) memory.LearnTicket {
	t.Helper()
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.Local).UnixMilli()
	for i := range memory.LearnMinSessions {
		id := fmt.Sprintf("due-%d-%d", now, i)
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: id, Prompt: "요청 " + id, At: now - time.Hour.Milliseconds()}); err != nil {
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
	if _, err := s.DB().Exec(`UPDATE learn_runs SET counts=? WHERE id=?`, counts, tk.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnDone(tk.Ticket); err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestSessionBundle_지난_정리_결과_줄은_끝난_뒤_처음_시작하는_세션에_한_번만_난다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	cfg := config.Default()
	before := SessionBundleWith(s, cfg, folder(here), "claude", "S0", nil).Text
	finishedRun(t, s, `{"correction":2,"judgment":3,"merge":1,"stale":4,"rejected":9}`)
	got := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text
	want := "지난 정리: 치움 4 · 합침 1 · 교정 2"
	if !strings.Contains(got, want) {
		t.Fatalf("결과 줄이 없다:\n%s", got)
	}
	if !strings.HasPrefix(got, strings.TrimSpace(before)) {
		t.Fatalf("결과 줄 앞의 글은 그대로여야 한다:\n--- 앞\n%s\n--- 뒤\n%s", before, got)
	}
	if again := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text; again != got {
		t.Fatal("같은 세션을 다시 열면 같은 글이다(저장된 묶음)")
	}
	if other := SessionBundleWith(s, cfg, folder(here), "claude", "S2", nil).Text; strings.Contains(other, "지난 정리") || other != strings.TrimSpace(before) {
		t.Fatalf("한 번 보인 뒤의 새 세션은 결과 줄이 없고 이전과 같은 글이다:\n%s", other)
	}
}

func TestSessionBundle_바뀐_것이_0이면_결과_줄이_없고_보인_것으로_닫는다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	cfg := config.Default()
	before := SessionBundleWith(s, cfg, folder(here), "claude", "S0", nil).Text
	finishedRun(t, s, `{"judgment":3,"rejected":2,"changed":0}`) // 적용된 항목이 없다(0.22의 판정은 세지 않는다)
	if got := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text; got != strings.TrimSpace(before) {
		t.Fatalf("0건이면 이전과 같은 글이다:\n%s", got)
	}
	v, err := s.LearnView()
	if err != nil || v.Result != nil {
		t.Fatalf("보인 것으로 닫혀야 한다: %+v %v", v.Result, err)
	}
}

func TestSessionBundle_결과_줄은_회상이_꺼져도_나오고_정리를_꺼도_보이지_않은_결과는_나온다(t *testing.T) {
	s := store(t)
	finishedRun(t, s, `{"stale":1}`)
	cfg := config.Default()
	cfg.Recall, cfg.Inject, cfg.AutoLearn = config.RecallOff, config.InjectOff, false
	if got := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text; !strings.Contains(got, i18n.T("learn.count.remove", 1)) {
		t.Fatalf("회상이 꺼져도 결과 줄은 나온다:\n%s", got)
	}
}

func TestSessionBundle_미실행_알림은_세_번_연속_어긋났을_때_한_번_나오고_꺼져_있으면_없다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.Local).UnixMilli()
	if _, err := s.DB().Exec(`INSERT INTO meta(key,value) VALUES('learn.misses','3') ON CONFLICT(key) DO UPDATE SET value='3'`); err != nil {
		t.Fatal(err)
	}
	_ = now
	off := config.Default()
	off.AutoLearn = false
	if got := SessionBundleWith(s, off, folder(here), "claude", "S0", nil).Text; strings.Contains(got, "연속 시작되지 않았다") {
		t.Fatalf("꺼져 있으면 알림이 없다:\n%s", got)
	}
	cfg := config.Default()
	got := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text
	if !strings.Contains(got, "정리 에이전트가 3번 연속 시작되지 않았다") {
		t.Fatalf("알림이 없다:\n%s", got)
	}
	if again := SessionBundleWith(s, cfg, folder(here), "claude", "S2", nil).Text; strings.Contains(again, "연속 시작되지 않았다") {
		t.Fatalf("알림은 한 번이다:\n%s", again)
	}
}

func TestSessionBundle_결과도_알림도_없으면_학습_상태가_없는_저장소와_같은_글이다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	for _, auto := range []bool{true, false} {
		cfg := config.Default()
		cfg.AutoLearn = auto
		a := SessionBundleWith(s, cfg, folder(here), "claude", fmt.Sprintf("X%v", auto), nil).Text
		if strings.Contains(a, "정리") && strings.Contains(a, "orbit-mem:cleanup") {
			t.Fatalf("정리 글이 섞였다:\n%s", a)
		}
	}
}

// unfinishedRun makes a cleanup that took its material and expired without done, with the counts given, and moves
// the store's clock past its deadline. Nothing writes the expiry, as at a session start.
func unfinishedRun(t *testing.T, s *memory.Store, counts string) memory.LearnTicket {
	t.Helper()
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.Local)
	for i := range memory.LearnMinSessions {
		id := fmt.Sprintf("due-u-%d", i)
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: id, Prompt: "요청 " + id, At: now.UnixMilli() - time.Hour.Milliseconds()}); err != nil {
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
	if _, err := s.DB().Exec(`UPDATE learn_runs SET counts=? WHERE id=?`, counts, tk.RunID); err != nil {
		t.Fatal(err)
	}
	later := now.Add(memory.LearnRunTTL + time.Minute)
	s.Now = func() time.Time { return later }
	return tk
}

// 지적 M1: 정리 에이전트가 memory_learn_done을 부르지 않고 표가 만료돼도, 그 표가 바꾼 것을 다음 세션 시작이 한 번 알린다.
func TestSessionBundle_끝내지_않은_정리가_바꾼_것은_끝내지_않았다는_결과_줄로_한_번_난다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	cfg := config.Default()
	unfinishedRun(t, s, `{"merge":2,"stale":3,"rejected":1}`)
	got := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text
	want := "지난 정리(끝내지 않고 멈춤): 치움 3 · 합침 2"
	if !strings.Contains(got, want) {
		t.Fatalf("결과 줄이 없다:\n%s", got)
	}
	if other := SessionBundleWith(s, cfg, folder(here), "claude", "S2", nil).Text; strings.Contains(other, "지난 정리") {
		t.Fatalf("한 번만 난다:\n%s", other)
	}
}

func TestSessionBundle_적용된_것_없이_끝내지_않은_정리는_멈췄다는_줄이_한_번_난다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	cfg := config.Default()
	unfinishedRun(t, s, `{"rejected":4}`)
	got := SessionBundleWith(s, cfg, folder(here), "claude", "S1", nil).Text
	if !strings.Contains(got, "지난 정리는 재료를 받고 끝내지 않은 채 멈췄다") || !strings.Contains(got, "「바뀐 것」 줄의 변경 id로 되돌린다") || strings.Contains(got, "감사 목록") {
		t.Fatalf("멈췄다는 줄이 없다:\n%s", got)
	}
	if other := SessionBundleWith(s, cfg, folder(here), "claude", "S2", nil).Text; strings.Contains(other, "멈췄다") {
		t.Fatalf("한 번만 난다:\n%s", other)
	}
}

// 2판 보고가 하는 일(더함·대체·고침·치움·핵심 올림·내림 따위)만 있어도 결과 줄이 나고, 0인 항목은 말하지 않는다.
func TestSessionBundle_지난_정리_결과_줄은_2판_보고의_항목_수를_말한다(t *testing.T) {
	for lang, want := range map[i18n.Lang]string{
		i18n.KO: "지난 정리: 더함 2 · 대체 1 · 고침 3 · 핵심 올림 1 · 핵심 내림 1 · 주제 1 · 연결 2",
		i18n.EN: "Last cleanup: added 2 · replaced 1 · edited 3 · pinned 1 · unpinned 1 · topics 1 · links 2",
	} {
		t.Run(string(lang), func(t *testing.T) {
			inLang(t, lang)
			s := store(t)
			finishedRun(t, s, `{"add":2,"supersede":1,"edit":3,"pin":1,"unpin":1,"topic":1,"link":2,"rejected":1,"changed":9,"coredown":1}`)
			got := SessionBundleWith(s, config.Default(), folder(here), "claude", "S1", nil).Text
			if !strings.Contains(got, want+"\n") && !strings.HasSuffix(got, want) {
				t.Fatalf("want %q:\n%s", want, got)
			}
		})
	}
}
