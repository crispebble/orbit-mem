package inject

// 요청 회상의 후보 단(계획 T11b): 확실한 단에 들지 않은 관련 있을 수도 있는 기억을 제목과 id만 더 보인다.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const candidatePrompt = "kafka consumer lag alert threshold"

// candidateStore holds one memory that answers candidatePrompt in full (sure) and one that shares four of its
// five words (below the sure tier's relative floor, inside the candidate tier's).
func candidateStore(t *testing.T) (s *memory.Store, sure, maybe memory.Memory) {
	t.Helper()
	s = store(t)
	sure = save(t, s, memory.KindFact, "kafka consumer lag alert threshold", "Page when the lag stays above ten thousand for five minutes, checked by the on call person every morning before the standup meeting starts.", memory.ScopeGlobal, true)
	maybe = save(t, s, memory.KindLesson, "kafka consumer lag alert dashboard", "Read the partition view first.", memory.ScopeGlobal, false)
	save(t, s, memory.KindFact, "the office coffee machine", "Descale it monthly.", memory.ScopeGlobal, false)
	return s, sure, maybe
}

func recallIn(t *testing.T, s *memory.Store, cfg config.Config, session, prompt string) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	inj := PromptInjectionFor(s, cfg, folder(here), prompt, "claude", session, Options{})
	RecordShown(s, "claude", session, inj)
	return inj
}

func TestCandidate_확실한_줄_뒤에_후보를_제목과_id만_보인다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	inj := recallIn(t, s, config.Default(), "S", candidatePrompt)
	if !slices.Equal(inj.MemoryIDs, []string{sure.ID, maybe.ID}) {
		t.Fatalf("ids %v, want %s then %s\n%s", inj.MemoryIDs, sure.ID, maybe.ID, inj.Text)
	}
	if inj.SureLines != 1 || inj.CandidateLines != 1 || !slices.Equal(inj.CandidateIDs, []string{maybe.ID}) {
		t.Errorf("sure %d candidate %d %v", inj.SureLines, inj.CandidateLines, inj.CandidateIDs)
	}
	want := candidateHead + "\n- kafka consumer lag alert dashboard — " + maybe.ID + " · AI 추론"
	if !strings.HasSuffix(inj.Text, want) {
		t.Errorf("text does not end with the candidate line:\n%s", inj.Text)
	}
	if strings.Contains(inj.Text, "partition view") {
		t.Errorf("a candidate line carries the body:\n%s", inj.Text)
	}
	if got := CandidateShare(inj.Text, inj.MemoryIDs); !slices.Equal(got, []string{maybe.ID}) {
		t.Errorf("CandidateShare %v", got)
	}
}

func TestCandidate_recallMaxLines가_3이면_후보_단이_꺼진다(t *testing.T) {
	s, sure, _ := candidateStore(t)
	cfg := config.Default()
	cfg.RecallMaxLines = 3
	inj := recallIn(t, s, cfg, "S", candidatePrompt)
	if !slices.Equal(inj.MemoryIDs, []string{sure.ID}) || strings.Contains(inj.Text, candidateHead) || inj.CandidateLines != 0 {
		t.Fatalf("ids %v\n%s", inj.MemoryIDs, inj.Text)
	}
}

func TestCandidate_확실한_단이_비어도_후보만_나온다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	cfg := config.Default()
	cfg.RecallMinScore = 1 // 확실한 단에 아무것도 들지 않는다
	cfg.RecallMinCoverage = 1
	sure2 := save(t, s, memory.KindFact, "kafka consumer restart", "x", memory.ScopeGlobal, false)
	inj := recallIn(t, s, cfg, "S", "kafka consumer lag restart")
	if inj.SureLines != 0 || inj.CandidateLines == 0 {
		t.Fatalf("sure %d candidate %d (%s %s %s)\n%s", inj.SureLines, inj.CandidateLines, sure.ID, maybe.ID, sure2.ID, inj.Text)
	}
	if !strings.HasPrefix(inj.Text, recallHead+"\n"+candidateHead+"\n- ") {
		t.Errorf("text:\n%s", inj.Text)
	}
}

func TestCandidate_낱말_하나가_적은_비율로_맞으면_후보가_아니다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindFact, "kafka", "x", memory.ScopeGlobal, false)
	cfg := config.Default()
	cfg.RecallCandidateMinScore, cfg.RecallCandidateMinRelative = 0.01, 0.01
	// 뜻 있는 낱말 다섯 가운데 하나(비율 0.2)만 맞는다
	if inj := recallIn(t, s, cfg, "S", "kafka partition broker offset retention"); inj.Text != "" {
		t.Fatalf("got\n%s", inj.Text)
	}
}

func TestCandidate_뜻_있는_낱말이_둘_미만이면_아무것도_없다(t *testing.T) {
	s, _, _ := candidateStore(t)
	if inj := recallIn(t, s, config.Default(), "S", "kafka"); inj.Text != "" {
		t.Fatalf("got\n%s", inj.Text)
	}
}

// 1위 점수는 이 세션에 이미 준 기억도 넣어 잰다: 같은 요청을 되풀이해도 약한 것이 새로 나오지 않는다.
func TestCandidate_문턱은_이미_준_1위를_넣어_잰다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	weak := save(t, s, memory.KindFact, "lag alert", "x", memory.ScopeGlobal, false)
	cfg := config.Default()
	cfg.RecallCandidateMinRelative = 0.95
	s.MarkSession("claude", "S", memory.MarkShown, sure.ID)
	inj := recallIn(t, s, cfg, "S", candidatePrompt)
	if slices.Contains(inj.MemoryIDs, weak.ID) || slices.Contains(inj.MemoryIDs, maybe.ID) || inj.Text != "" {
		t.Fatalf("a weak memory came out next to a told best one: %v\n%s", inj.MemoryIDs, inj.Text)
	}
}

func TestCandidate_두_단을_합쳐_recallMaxLines줄까지다(t *testing.T) {
	s, sure, _ := candidateStore(t)
	for _, title := range []string{"kafka consumer lag runbook", "kafka consumer lag history", "kafka consumer lag owner", "kafka consumer lag metric", "kafka consumer lag probe"} {
		save(t, s, memory.KindFact, title, "x", memory.ScopeGlobal, false)
	}
	cfg := config.Default()
	// 낱말을 함께 가진 기억이 늘면 그 낱말이 흔해져 점수가 내려간다: 이 시험은 줄 수 상한만 본다
	cfg.RecallCandidateMinScore, cfg.RecallCandidateMinRelative = 0.01, 0.01
	inj := recallIn(t, s, cfg, "S", candidatePrompt)
	if inj.SureLines != 1 || inj.CandidateLines != 4 || len(inj.MemoryIDs) != 5 || inj.MemoryIDs[0] != sure.ID {
		t.Fatalf("sure %d candidate %d ids %v\n%s", inj.SureLines, inj.CandidateLines, inj.MemoryIDs, inj.Text)
	}
}

func TestCandidate_글자_상한_안에서_요약을_줄여_후보를_살린다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	full := recallIn(t, s, config.Default(), "full", candidatePrompt)
	cfg := config.Default()
	cfg.RecallChars = runes(full.Text) - 40
	inj := recallIn(t, s, cfg, "S", candidatePrompt)
	if runes(inj.Text) > cfg.RecallChars {
		t.Errorf("%d chars over %d:\n%s", runes(inj.Text), cfg.RecallChars, inj.Text)
	}
	if !slices.Equal(inj.MemoryIDs, []string{sure.ID, maybe.ID}) || !strings.Contains(inj.Text, "  Page when") || !strings.Contains(inj.Text, "…\n"+candidateHead) {
		t.Errorf("the summary did not give way:\n%s", inj.Text)
	}
}

func TestCandidate_Reserve를_뺀_훅_상한을_지킨다(t *testing.T) {
	s, _, _ := candidateStore(t)
	for reserve := MaxHookRunes - 400; reserve <= MaxHookRunes; reserve += 10 {
		inj := PromptInjectionFor(s, config.Default(), folder(here), candidatePrompt, "claude", "R", Options{Reserve: reserve})
		if got := runes(inj.Text); got > MaxHookRunes-reserve {
			t.Fatalf("reserve %d: %d chars\n%s", reserve, got, inj.Text)
		}
	}
}

func TestCandidate_보인_후보는_다음_요청에_다시_내지_않고_도구_직전은_본문을_준다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindFact, "kafka consumer lag alert threshold", "x", memory.ScopeGlobal, true)
	maybe := saveOn(t, s, memory.KindLesson, "kafka consumer lag alert dashboard", "Read the partition view first.", []string{"Bash"}, true)
	cfg := config.Default()
	cfg.ToolInputGate = false
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	if !slices.Contains(first.CandidateIDs, maybe.ID) {
		t.Fatalf("not a candidate: %v\n%s", first.CandidateIDs, first.Text)
	}
	if again := recallIn(t, s, cfg, "S", candidatePrompt); again.Text != "" {
		t.Errorf("repeated:\n%s", again.Text)
	}
	if tool := ToolInjection(s, cfg, folder(here), "claude", "S", "Bash", ""); !strings.Contains(tool.Text, "partition view") {
		t.Errorf("the tool call did not bring the body:\n%q", tool.Text)
	}
}

func TestCandidate_후보로_보인_뒤_확실한_단에_들면_본문_요약과_함께_한_번_낸다(t *testing.T) {
	s, _, maybe := candidateStore(t)
	first := recallIn(t, s, config.Default(), "S", candidatePrompt)
	if !slices.Contains(first.CandidateIDs, maybe.ID) {
		t.Fatalf("not a candidate: %v", first.CandidateIDs)
	}
	const next = "kafka consumer lag dashboard"
	inj := recallIn(t, s, config.Default(), "S", next)
	if inj.SureLines != 1 || !slices.Contains(inj.MemoryIDs, maybe.ID) || !strings.Contains(inj.Text, "partition view") {
		t.Fatalf("sure %d ids %v\n%s", inj.SureLines, inj.MemoryIDs, inj.Text)
	}
	if again := recallIn(t, s, config.Default(), "S", next); slices.Contains(again.MemoryIDs, maybe.ID) {
		t.Errorf("repeated:\n%s", again.Text)
	}
}

func TestDiagnose_후보_단에_드는_기억은_선택됨이다(t *testing.T) {
	s, _, maybe := candidateStore(t)
	d := Diagnose(s, config.Default(), DiagnoseInput{ID: maybe.ID, Folder: folder(here), Prompt: candidatePrompt})
	got := stages(d)
	if st := got[StageSelected]; st.Status != Yes || st.Code != "candidate" {
		t.Errorf("selected %+v", st)
	}
	if st := got[StageInjected]; st.Code != "would_inject" {
		t.Errorf("injected %+v", st)
	}
	cfg := config.Default()
	cfg.RecallMaxLines = 3
	d = Diagnose(s, cfg, DiagnoseInput{ID: maybe.ID, Folder: folder(here), Prompt: candidatePrompt})
	if st := stages(d)[StageSelected]; st.Status != No {
		t.Errorf("candidates off: selected %+v", st)
	}
	if !slices.ContainsFunc(d.Notes, func(n Note) bool { return n.Code == "candidate_off" }) {
		t.Errorf("notes %+v", d.Notes)
	}
}

func TestDiagnose_후보로_이미_보인_기억은_already_shown이다(t *testing.T) {
	s, _, maybe := candidateStore(t)
	recallIn(t, s, config.Default(), "S", candidatePrompt)
	d := Diagnose(s, config.Default(), DiagnoseInput{ID: maybe.ID, Folder: folder(here), Prompt: candidatePrompt, Host: "claude", Session: "S"})
	if st := stages(d)[StageInjected]; st.Code != "already_shown" {
		t.Errorf("injected %+v", st)
	}
}

// 후보 줄로 제목을 본 기억이 그 뒤 치워지면 세션에 알린다: 제목은 이미 문맥에 있다.
func TestCandidate_후보로_보인_기억이_바뀌면_세션에_알린다(t *testing.T) {
	s, _, maybe := candidateStore(t)
	s.Now = func() time.Time { return time.Date(2026, 10, 27, 9, 0, 0, 0, time.Local) }
	cfg := config.Default()
	SessionBundle(s, cfg, folder(here), "claude", "S")
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	if !slices.Contains(first.CandidateIDs, maybe.ID) {
		t.Fatalf("not a candidate: %v", first.CandidateIDs)
	}
	later(s, time.Hour)
	if _, err := s.SetState(maybe.ID, memory.StateRemoved, "gone"); err != nil {
		t.Fatal(err)
	}
	inj := recallIn(t, s, cfg, "S", candidatePrompt)
	if !strings.Contains(inj.Text, voidPrefix) || !strings.Contains(inj.Text, maybe.ID) {
		t.Errorf("no void line:\n%s", inj.Text)
	}
}
