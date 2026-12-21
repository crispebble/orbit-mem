package inject

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func store(t *testing.T) *memory.Store {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return time.Date(2026, 10, 27, 9, 0, 0, 0, time.Local) }
	t.Cleanup(func() { s.Close() })
	return s
}

func save(t *testing.T, s *memory.Store, kind, title, body, scope string, quote bool) memory.Memory {
	t.Helper()
	src := memory.Source{Kind: memory.SourceSession, Ref: "x"}
	if quote {
		src = memory.Source{Kind: memory.SourceQuote, Excerpt: title}
	}
	m, err := s.Save(memory.SaveInput{Kind: kind, Title: title, Body: body, Scope: scope, Source: src})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const here = "project:github.com/me/app"

func TestSessionStart_핵심_밖_규칙_전문도_결정_본문도_대기_제안_줄도_없고_최근_결정은_제목만_있다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	save(t, s, memory.KindRule, "이 앱은 pnpm", "npm을 쓰지 않는다", here, true)
	save(t, s, memory.KindRule, "다른 앱 규칙", "보이면 안 됨", "project:github.com/me/other", true)
	save(t, s, memory.KindRule, "후보 규칙", "확정 전이라 안 보임", memory.ScopeGlobal, false)
	save(t, s, memory.KindDecision, "Orbit 먼저 만든다", "본문은 안 넣음", memory.ScopeGlobal, true)
	c := save(t, s, memory.KindFact, "후보 사실", "", memory.ScopeGlobal, false)
	s.Propose(memory.ProposalInput{Kind: memory.ProposalConfirm, Title: "확정?", MemoryIDs: []string{c.ID}})

	got := SessionStart(s, config.Default(), here)
	// 상시 핵심 밖 확정 규칙·결정의 본문은 넣지 않고 먼저 찾을 곳만 개수 없이 알린다(S3-R6, 7판 4절). 최근 결정은
	// 제목 줄로만 있다(1-6 b6r, T-3을 사용자 결정으로 되돌림).
	for _, want := range []string{wantFindLine, "memory_find", recentHead, "Orbit 먼저 만든다"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	// 사람 승인 대기열은 없다(설계 · orbit-mem 2판 18.6): 옛 대기 제안이 남아 있어도 줄을 붙이지 않는다.
	for _, bad := range []string{"답은 한글 존댓말", "이 앱은 pnpm", "다른 앱 규칙", "후보 규칙", "본문은 안 넣음", "2개", "제안 1건", "대기"} {
		if strings.Contains(got, bad) {
			t.Errorf("must not contain %q", bad)
		}
	}
}

func TestSessionStart_주입_수준(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "규칙", "본문", memory.ScopeGlobal, true)
	save(t, s, memory.KindDecision, "결정", "", memory.ScopeGlobal, true)
	cfg := config.Default()
	cfg.Inject = config.InjectRules
	got := SessionStart(s, cfg, here)
	if !strings.Contains(got, "규칙") || strings.Contains(got, "결정") {
		t.Fatalf("rules level: %s", got)
	}
	cfg.Inject = config.InjectOff
	if got := SessionStart(s, cfg, here); got != "" {
		t.Fatalf("off level: %q", got)
	}
}

func TestSessionStart_기억이_없으면_빈_문자열(t *testing.T) {
	if got := SessionStart(store(t), config.Default(), here); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestPrompt_강하게_맞는_기억의_제목과_id와_본문_앞부분(t *testing.T) {
	s := store(t)
	a := save(t, s, memory.KindLesson, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "본문 앞부분"+strings.Repeat("가", 300)+"끝부분", memory.ScopeGlobal, false)
	save(t, s, memory.KindLesson, "launchd 회고 예약", "", "project:github.com/me/other", true)
	got := Prompt(s, config.Default(), here, "codex exec를 백그라운드에서 돌렸더니 멈춰요")
	if !strings.Contains(got, a.ID) || !strings.Contains(got, a.Title) || !strings.Contains(got, "본문 앞부분") || strings.Contains(got, "끝부분") {
		t.Fatalf("got %q", got)
	}
	if got := Prompt(s, config.Default(), here, "오늘 점심 뭐 먹지"); got != "" {
		t.Fatalf("weak prompt: %q", got)
	}
	if got := Prompt(s, config.Default(), here, "launchd 회고 예약 다시"); got != "" {
		t.Fatalf("other project leaked: %q", got)
	}
	cfg := config.Default()
	cfg.Inject = config.InjectRules
	if got := Prompt(s, cfg, here, "codex exec를 백그라운드에서 돌렸더니 멈춰요"); got != "" {
		t.Fatalf("rules level must not add per prompt: %q", got)
	}
}

func TestHookOutput_호스트가_읽는_JSON(t *testing.T) {
	out := HookOutput("SessionStart", "문맥")
	if !strings.Contains(out, `"hookEventName":"SessionStart"`) || !strings.Contains(out, `"additionalContext":"문맥"`) {
		t.Fatal(out)
	}
	if HookOutput("UserPromptSubmit", "") != "" {
		t.Fatal("empty context must print nothing")
	}
}

func TestSessionStartInjection_넣은_기억_id와_넣지_못한_규칙_수(t *testing.T) {
	s := store(t)
	long := strings.Repeat("가", 2500)
	var rules []memory.Memory
	for i := 0; i < 4; i++ {
		rules = append(rules, save(t, s, memory.KindRule, "긴 규칙 "+string(rune('A'+i)), long, memory.ScopeGlobal, true))
	}
	d := save(t, s, memory.KindDecision, "결정 하나", "", memory.ScopeGlobal, true)
	other := save(t, s, memory.KindRule, "다른 앱 규칙", "", "project:github.com/me/other", true)

	inj := SessionStartInjection(s, rulesCfg(), here) // 규칙을 채우는 판(inject=rules)
	if inj.Text != SessionStart(s, rulesCfg(), here) || inj.Chars == 0 || inj.Chars > MaxSessionStartRunes {
		t.Fatalf("text mismatch or too long: %d", inj.Chars)
	}
	ids := strings.Join(inj.MemoryIDs, ",")
	in := 0
	for _, m := range rules {
		if strings.Contains(ids, m.ID) {
			in++
		}
	}
	_ = d // inject=rules는 결정 제목 줄을 넣지 않는다
	if strings.Contains(ids, other.ID) {
		t.Errorf("ids %s", ids)
	}
	// 넣은 규칙은 전문, 못 넣은 규칙은 id도 넣지 않고 수만 센다.
	if in+inj.Omitted != len(rules) || inj.Omitted < 1 || in < 1 {
		t.Errorf("in=%d omitted=%d", in, inj.Omitted)
	}
}

func TestPromptInjection_넣은_기억_id(t *testing.T) {
	s := store(t)
	a := save(t, s, memory.KindLesson, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "", memory.ScopeGlobal, false)
	inj := PromptInjection(s, config.Default(), here, "codex exec를 백그라운드에서 돌렸더니 멈춰요")
	if len(inj.MemoryIDs) != 1 || inj.MemoryIDs[0] != a.ID || inj.Chars == 0 {
		t.Fatalf("inj = %+v", inj)
	}
	if inj := PromptInjection(s, config.Default(), here, "오늘 점심 뭐 먹지"); len(inj.MemoryIDs) != 0 || inj.Text != "" {
		t.Fatalf("weak = %+v", inj)
	}
}

func TestSessionBundle_같은_세션은_처음_묶음을_그대로_쓴다(t *testing.T) {
	s := store(t)
	pin := func(title string) {
		m := save(t, s, memory.KindRule, title, "본문", memory.ScopeGlobal, true)
		if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
			t.Fatal(err)
		}
	}
	pin("첫 규칙")
	first := SessionBundle(s, config.Default(), here, "claude", "s1")
	pin("세션 중에 확정된 규칙")
	again := SessionBundle(s, config.Default(), here, "claude", "s1")
	if again.Text != first.Text || strings.Contains(again.Text, "세션 중에") || strings.Join(again.MemoryIDs, ",") != strings.Join(first.MemoryIDs, ",") {
		t.Fatalf("bundle changed within the session:\n%s\n---\n%s", first.Text, again.Text)
	}
	if next := SessionBundle(s, config.Default(), here, "claude", "s2"); !strings.Contains(next.Text, "세션 중에 확정된 규칙") {
		t.Fatalf("next session must see the new rule:\n%s", next.Text)
	}
	if none := SessionBundle(s, config.Default(), here, "claude", ""); !strings.Contains(none.Text, "세션 중에 확정된 규칙") {
		t.Fatalf("no session id builds afresh")
	}
}

func TestPromptInjection_작업_회상은_순위대로_글자_수_안에서_묶는다(t *testing.T) {
	s := store(t)
	g := save(t, s, memory.KindLesson, "launchd 예약 회고 다시 걸기", "전역 본문", memory.ScopeGlobal, false)
	p := save(t, s, memory.KindLesson, "launchd 예약 회고 다시 걸기 (이 앱)", "프로젝트 본문", here, false)
	cfg := config.Default()
	cfg.RecallMinScore, cfg.RecallMinCoverage = 0.1, 0.1 // 순위와 길이만 본다(문턱은 TestB1_문턱_두_값의_경계)
	inj := PromptInjection(s, cfg, here, "launchd 예약 회고를 다시 걸어야 해")
	if len(inj.MemoryIDs) != 2 || inj.MemoryIDs[0] != p.ID || inj.MemoryIDs[1] != g.ID {
		t.Fatalf("project first: %v (p=%s g=%s)\n%s", inj.MemoryIDs, p.ID, g.ID, inj.Text)
	}
	// 같은 점수·같은 범위면 사용 판정(따름 − 상관없음)이 높은 것이 먼저다.
	s2 := store(t)
	a := save(t, s2, memory.KindLesson, "codex exec 백그라운드 stdin 닫기", "가", memory.ScopeGlobal, false)
	b := save(t, s2, memory.KindLesson, "codex exec 백그라운드 stdin 닫기 두번째", "나", memory.ScopeGlobal, false)
	for i, v := range []string{memory.UsageIrrelevant, memory.UsageIrrelevant} {
		s2.RecordEvent(memory.Event{Kind: memory.EventMemoryUsed, Session: "s" + string(rune('0'+i))}, map[string]any{"memoryId": b.ID, "verdict": v})
	}
	s2.RecordEvent(memory.Event{Kind: memory.EventMemoryUsed, Session: "s9"}, map[string]any{"memoryId": a.ID, "verdict": memory.UsageFollowed})
	inj = PromptInjection(s2, cfg, here, "codex exec 백그라운드 stdin")
	if len(inj.MemoryIDs) != 2 || inj.MemoryIDs[0] != a.ID {
		t.Fatalf("usage order: %v (a=%s)", inj.MemoryIDs, a.ID)
	}
	// 글자 수 상한: 요약은 남는 글자 수 안에서만, 줄이 안 들어가면 멈춘다.
	s3 := store(t)
	var ids []string
	for i := 0; i < 8; i++ {
		m := save(t, s3, memory.KindFact, "회고 예약 launchd 설정 "+string(rune('A'+i)), strings.Repeat("본", 180), memory.ScopeGlobal, false)
		ids = append(ids, m.ID)
	}
	cfg.RecallChars = 400
	inj = PromptInjection(s3, cfg, here, "회고 예약 launchd 설정")
	if inj.Chars > 400 || len(inj.MemoryIDs) == 0 || len(inj.MemoryIDs) == 8 {
		t.Fatalf("budget: %d chars, %d memories\n%s", inj.Chars, len(inj.MemoryIDs), inj.Text)
	}
}

// 명세 · O3-5 「PC 기억 분야 묶음」(수용 기준 8): 분야 표식(분야:<이름>) 기억은 세션 시작 묶음과 작업 회상에 본문으로 들어가지 않는다.
// 요청이 한 분야 기억과 맞으면 그 분야를 한 줄(신호 수와 찾는 법)로 넣고, 맞지 않는 분야는 넣지 않는다(설계 · 지연 회상 5.1 꼴).
// 분야 줄은 가장 맞은 분야 기억 하나의 제목과 id를 함께 든다(설계 보완, 1-6 b6): 본문과 다른 분야 기억 제목은 넣지 않는다.
func TestPrompt_분야_기억은_신호로만_넣는다(t *testing.T) {
	s := store(t)
	domain := func(kind, title, body, name string) memory.Memory {
		m, err := s.Save(memory.SaveInput{Kind: kind, Title: title, Body: body, Tags: []string{"분야:" + name}, Scope: memory.ScopeGlobal,
			State: memory.StateConfirmed, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	a := domain(memory.KindFact, "부가세 신고 기한은 분기 다음 달 25일", "1기 확정은 7월 25일까지 신고한다", "세무")
	b := domain(memory.KindRule, "세금계산서 발행은 공급 시기 다음 달 10일까지", "지연 발행은 가산세", "세무")
	c := domain(memory.KindFact, "출고 마감은 매일 오후 3시", "그 뒤 주문은 다음 날 출고", "물류")
	plain := save(t, s, memory.KindLesson, "부가세 신고 기한 질문에는 날짜를 먼저 답한다", "근거 조항은 뒤에", memory.ScopeGlobal, false)

	start := SessionStart(s, config.Default(), here)
	if strings.Contains(start, b.Title) {
		t.Errorf("분야 규칙은 세션 시작 묶음에 넣지 않습니다:\n%s", start)
	}
	inj := PromptInjection(s, config.Default(), here, "부가세 신고 기한 확인해줘")
	for _, want := range []string{"- 분야 「세무」 신호 2개 · 가장 맞은 것 「" + a.Title + "」 " + a.ID + " — memory_find tags=분야:세무", plain.Title} {
		if !strings.Contains(inj.Text, want) {
			t.Errorf("%q가 없습니다:\n%s", want, inj.Text)
		}
	}
	for _, not := range []string{"1기 확정은", "지연 발행은", b.Title, c.Title, "물류"} {
		if strings.Contains(inj.Text, not) {
			t.Errorf("%q는 들어가면 안 됩니다:\n%s", not, inj.Text)
		}
	}
}

// AU-6 AC-6(A2): 후보는 회상에 쓰고 「후보」로 표시한다. 순서는 설정이 정한다: 끄면 후보는 확정 뒤이고, 기본(켬, 문턱 0.1)에서는
// 요청 낱말에 훨씬 잘 맞는 후보(점수 차가 문턱보다 큼)가 일부만 맞은 확정보다 앞선다.
func TestPromptInjection_후보는_확정과_점수_차에_따라_순서가_정해지고_후보로_표시한다(t *testing.T) {
	s := store(t)
	cand := save(t, s, memory.KindLesson, "launchd 예약 회고 다시 걸기 전에 plist 지우기", "후보 본문", memory.ScopeGlobal, false)
	conf := save(t, s, memory.KindLesson, "launchd 예약 회고", "확정 본문", memory.ScopeGlobal, true)
	const prompt = "launchd 예약 회고 다시 걸기"
	// 순서만 본다: 확정은 요청 낱말 일부만 맞아 상대 문턱(1위의 recallMinRelative배)에 걸릴 수 있으니 그 문턱은 끈다.
	off := rankedOff()
	off.RecallMinRelative = 0.01
	def := config.Default()
	def.RecallMinRelative = 0.01
	// 기본 순서가 점수 차 때문임을 못 박는다: 후보의 점수가 확정보다 문턱(0.1)보다 크게 높다.
	found, err := s.RecallHitsIn(prompt, memory.StateConfirmed, memory.StateCandidate)
	if err != nil {
		t.Fatal(err)
	}
	score := map[string]float64{}
	for _, h := range found {
		score[h.Memory.ID] = h.Score
	}
	if gap := score[cand.ID] - score[conf.ID]; gap <= def.RankScoreMargin {
		t.Fatalf("후보 %.3f, 확정 %.3f: 점수 차 %.3f가 문턱 %.2f보다 커야 이 시험이 뜻이 있다", score[cand.ID], score[conf.ID], gap, def.RankScoreMargin)
	}
	for _, c := range []struct {
		name string
		cfg  config.Config
		want []string
	}{
		{"끔", off, []string{conf.ID, cand.ID}},
		{"기본", def, []string{cand.ID, conf.ID}},
	} {
		inj := PromptInjection(s, c.cfg, here, prompt)
		if !slices.Equal(inj.MemoryIDs, c.want) {
			t.Fatalf("%s: 순서 %v, 기대 %v (conf=%s cand=%s)\n%s", c.name, inj.MemoryIDs, c.want, conf.ID, cand.ID, inj.Text)
		}
		if !strings.Contains(inj.Text, cand.ID+" · 교훈 후보") {
			t.Fatalf("%s: 후보 표시가 없습니다:\n%s", c.name, inj.Text)
		}
	}
}

// AU-6 AC-4: 해로움 판정으로 자동 되돌린 변경을 세션 시작에 알린다.
func TestSessionStart_자동_되돌림을_알린다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	if err := s.RecordEvent(memory.Event{Kind: memory.EventAutoReverted}, map[string]any{"ledgerId": "l-1", "revertId": "l-2", "error": ""}); err != nil {
		t.Fatal(err)
	}
	got := SessionStart(s, config.Default(), here)
	if !strings.Contains(got, "자동 변경 1건을 되돌림") {
		t.Fatalf("알림이 없습니다:\n%s", got)
	}
}

// 출처가 믿을 수 없는 것뿐인 기억은 회상 줄에 「믿을 수 없음」이 붙는다(D7). 회상 글은 고정 한국어라 언어 설정과 무관하다.
func TestPrompt_믿을_수_없는_기억은_회상_줄에_표시가_붙는다(t *testing.T) {
	s := store(t)
	ok := save(t, s, memory.KindLesson, "stdin을 닫고 codex exec를 백그라운드로 돌린다", "본문", memory.ScopeGlobal, false)
	web, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "codex exec 백그라운드 실행은 stdin을 닫으면 된다는 웹 글", Body: "본문", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceFile, Ref: "web", Trust: memory.TrustUntrusted}})
	if err != nil {
		t.Fatal(err)
	}
	got := Prompt(s, config.Default(), here, "codex exec를 백그라운드에서 stdin 닫기")
	lineOf := func(id string) string {
		for _, l := range strings.Split(got, "\n") {
			if strings.Contains(l, id) {
				return l
			}
		}
		return ""
	}
	if l := lineOf(web.ID); !strings.Contains(l, "믿을 수 없음") {
		t.Fatalf("웹 글 줄에 표시가 없다: %q\n%s", l, got)
	}
	if l := lineOf(ok.ID); l == "" || strings.Contains(l, "믿을 수 없음") {
		t.Fatalf("믿을 만한 기억 줄: %q", l)
	}
}

func TestTool_믿을_수_없는_기억은_도구_직전_줄에_표시가_붙는다(t *testing.T) {
	s := store(t)
	ok, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "Bash 호출 전에 경로를 확인한다", Body: "본문", Scope: memory.ScopeGlobal,
		Tools:  []string{"Bash"},
		Source: memory.Source{Kind: memory.SourceSession, Ref: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	web, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "Bash 호출 전에 웹 글대로 옵션을 붙인다", Body: "본문", Scope: memory.ScopeGlobal,
		Tools:  []string{"Bash"},
		Source: memory.Source{Kind: memory.SourceFile, Ref: "web", Trust: memory.TrustUntrusted}})
	if err != nil {
		t.Fatal(err)
	}
	got := ToolInjection(s, config.Default(), here, "claude", "A", "Bash", "").Text
	lineOf := func(id string) string {
		for _, l := range strings.Split(got, "\n") {
			if strings.Contains(l, id) {
				return l
			}
		}
		return ""
	}
	if l := lineOf(web.ID); !strings.Contains(l, "믿을 수 없음") {
		t.Fatalf("웹 글 줄에 표시가 없다: %q\n%s", l, got)
	}
	if l := lineOf(ok.ID); l == "" || strings.Contains(l, "믿을 수 없음") {
		t.Fatalf("믿을 만한 기억 줄: %q\n%s", l, got)
	}
}

// NewsOnly는 요청 회상을 건너뛴다: 요청이 회상에 맞아도 글이 없고, 빈 요청도 새 소식 길은 연다.
func TestPromptInjection_NewsOnly는_요청_회상을_건너뛴다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindLesson, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "", memory.ScopeGlobal, false)
	ask := "codex exec를 백그라운드에서 돌렸더니 멈춰요"
	if inj := PromptInjectionFor(s, config.Default(), here, ask, "claude", "s1", Options{}); inj.Text == "" {
		t.Fatal("기준: 이 요청은 회상된다")
	}
	if inj := PromptInjectionFor(s, config.Default(), here, ask, "claude", "s2", Options{NewsOnly: true}); inj.Text != "" || len(inj.MemoryIDs) != 0 {
		t.Fatalf("NewsOnly = %+v", inj)
	}
}
