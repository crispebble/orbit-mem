package inject

// 후보 단의 자리(계획 T11b, L-2): 같은 요청을 되풀이해도 후보 단은 새 줄을 내지 않는다.

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// lowGate lets every memory that shares enough words be a candidate: the tests of this file look at which lines
// are taken, not at the score thresholds (scores fall as more memories share a word).
func lowGate() config.Config {
	cfg := config.Default()
	cfg.RecallCandidateMinScore, cfg.RecallCandidateMinRelative = 0.01, 0.01
	return cfg
}

// weakStore holds one memory that answers candidatePrompt in full and n that share four of its words.
func weakStore(t *testing.T, n int, tags ...string) (s *memory.Store, weak []string) {
	t.Helper()
	s = store(t)
	save(t, s, memory.KindFact, "kafka consumer lag alert threshold", "x", memory.ScopeGlobal, true)
	for i := range n {
		var mine []string
		if i < len(tags) && tags[i] != "" {
			mine = []string{tags[i]}
		}
		weak = append(weak, saveTagged(t, s, fmt.Sprintf("kafka consumer lag alert item%c", 'a'+i), mine).ID)
	}
	return s, weak
}

func saveTagged(t *testing.T, s *memory.Store, title string, tags []string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Body: "x", Scope: memory.ScopeGlobal, Tags: tags,
		Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}, State: candidateUnless(false)})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// repeats asks the same request again twice (no candidate line may come), then after a reset (as the first).
func repeats(t *testing.T, s *memory.Store, cfg config.Config, first Injection) {
	t.Helper()
	for i := 2; i <= 3; i++ {
		if again := recallIn(t, s, cfg, "S", candidatePrompt); again.CandidateLines != 0 || again.Text != "" {
			t.Fatalf("request %d brought new lines:\n%s", i, again.Text)
		}
	}
	if err := s.ResetSession("claude", "S"); err != nil {
		t.Fatal(err)
	}
	if after := recallIn(t, s, cfg, "S", candidatePrompt); after.Text != first.Text {
		t.Fatalf("after a reset:\n%s\nfirst:\n%s", after.Text, first.Text)
	}
}

func TestCandidate_상한에_잘린_후보는_되풀이해도_올라오지_않는다(t *testing.T) {
	s, weak := weakStore(t, 10)
	cfg := lowGate()
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	if first.SureLines != 1 || first.CandidateLines != 4 {
		t.Fatalf("sure %d candidate %d\n%s", first.SureLines, first.CandidateLines, first.Text)
	}
	repeats(t, s, cfg, first)
	// 다른 요청에서는 아직 보이지 않은 기억이 후보로 나온다.
	var unseen []string
	for _, id := range weak {
		if !slices.Contains(first.MemoryIDs, id) {
			unseen = append(unseen, id)
		}
	}
	other, _ := s.Get(unseen[0])
	words := strings.Fields(other.Title)
	next := recallIn(t, s, cfg, "S", "kafka partition "+words[len(words)-1])
	if !slices.Contains(next.MemoryIDs, other.ID) {
		t.Fatalf("an unseen memory did not come to another request:\n%s", next.Text)
	}
}

func TestCandidate_분야_줄_뒤의_같은_분야_기억은_되풀이해도_올라오지_않는다(t *testing.T) {
	s, _ := weakStore(t, 3, "분야:queue", "분야:queue", "분야:queue")
	cfg := lowGate()
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	// 분야마다 후보 한 줄: 같은 분야 셋 가운데 하나만 든다.
	if first.SureLines != 1 || first.CandidateLines != 1 {
		t.Fatalf("sure %d candidate %d\n%s", first.SureLines, first.CandidateLines, first.Text)
	}
	repeats(t, s, cfg, first)
}

func TestCandidate_글자_상한에_잘린_후보는_되풀이해도_올라오지_않는다(t *testing.T) {
	s, _ := weakStore(t, 4)
	cfg := lowGate()
	full := recallIn(t, s, cfg, "full", candidatePrompt)
	cfg.RecallChars = runes(full.Text) - 60
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	if first.CandidateLines == 0 || first.CandidateLines >= full.CandidateLines {
		t.Fatalf("candidate %d of %d\n%s", first.CandidateLines, full.CandidateLines, first.Text)
	}
	repeats(t, s, cfg, first)
}

// 확실한 단 문턱을 넘는 기억이 3개보다 많으면 되풀이한 요청의 확실한 줄은 다음 순위를 낸다(0.22부터). 후보 단은
// 거기에 줄을 보태지 않는다.
func TestCandidate_확실한_단의_다음_순위가_나와도_후보는_늘지_않는다(t *testing.T) {
	s := store(t)
	for i := range 7 {
		save(t, s, memory.KindFact, fmt.Sprintf("kafka consumer lag alert threshold item%c", 'a'+i), "x", memory.ScopeGlobal, false)
	}
	cfg := lowGate()
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	if first.SureLines != 3 || first.CandidateLines != 2 {
		t.Fatalf("sure %d candidate %d\n%s", first.SureLines, first.CandidateLines, first.Text)
	}
	second := recallIn(t, s, cfg, "S", candidatePrompt)
	if second.SureLines != 3 || second.CandidateLines != 0 {
		t.Fatalf("sure %d candidate %d\n%s", second.SureLines, second.CandidateLines, second.Text)
	}
	third := recallIn(t, s, cfg, "S", candidatePrompt)
	if third.SureLines != 1 || third.CandidateLines != 0 {
		t.Fatalf("sure %d candidate %d\n%s", third.SureLines, third.CandidateLines, third.Text)
	}
}

func TestCandidate_다른_장소의_기억과_치운_기억과_대체된_기억은_후보가_아니다(t *testing.T) {
	s, weak := weakStore(t, 1)
	other := save(t, s, memory.KindFact, "kafka consumer lag alert elsewhere", "x", "project:github.com/me/other", false)
	gone := save(t, s, memory.KindFact, "kafka consumer lag alert removed", "x", memory.ScopeGlobal, false)
	if _, err := s.SetState(gone.ID, memory.StateRemoved, "gone"); err != nil {
		t.Fatal(err)
	}
	old := saveIn(t, s, memory.KindFact, "kafka consumer lag alert previous", memory.ScopeGlobal, "", "kafka paging")
	newer := saveIn(t, s, memory.KindFact, "queue paging moved", memory.ScopeGlobal, "", "kafka paging")
	if got, err := s.Get(old.ID); err != nil || got.State != memory.StateSuperseded {
		t.Fatalf("not superseded: %+v %v (%s)", got.State, err, newer.ID)
	}
	inj := recallIn(t, s, lowGate(), "S", candidatePrompt)
	if !slices.Equal(inj.CandidateIDs, weak) {
		t.Fatalf("candidates %v, want %v (not %s %s %s)\n%s", inj.CandidateIDs, weak, other.ID, gone.ID, old.ID, inj.Text)
	}
}

func injectedStage(t *testing.T, s *memory.Store, cfg config.Config, id, session string) Stage {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	in := DiagnoseInput{ID: id, Folder: folder(here), Prompt: candidatePrompt}
	if session != "" {
		in.Host, in.Session = "claude", session
	}
	return stages(Diagnose(s, cfg, in))[StageInjected]
}

func TestDiagnose_같은_분야의_다른_줄에_밀린_기억은_분야_줄이_까닭이다(t *testing.T) {
	s, weak := weakStore(t, 2, "분야:queue", "분야:queue")
	cfg := lowGate()
	inj := recallIn(t, s, cfg, "other", candidatePrompt)
	if inj.CandidateLines != 1 {
		t.Fatalf("candidate %d\n%s", inj.CandidateLines, inj.Text)
	}
	left := weak[0]
	if inj.CandidateIDs[0] == left {
		left = weak[1]
	}
	if st := injectedStage(t, s, cfg, left, ""); st.Status != No || st.Code != "domain_line" || !slices.Equal(st.Args, []string{"queue"}) {
		t.Errorf("injected %+v", st)
	}
}

func TestDiagnose_확실한_단의_넷째는_제목만_든다고_알린다(t *testing.T) {
	s := store(t)
	for i := range 4 {
		save(t, s, memory.KindFact, fmt.Sprintf("kafka consumer lag alert threshold item%c", 'a'+i), "x", memory.ScopeGlobal, false)
	}
	cfg := config.Default()
	inj := recallIn(t, s, cfg, "other", candidatePrompt)
	if inj.SureLines != 3 || inj.CandidateLines != 1 {
		t.Fatalf("sure %d candidate %d\n%s", inj.SureLines, inj.CandidateLines, inj.Text)
	}
	if st := injectedStage(t, s, cfg, inj.CandidateIDs[0], ""); st.Code != "would_inject_title" || !slices.Equal(st.Args, []string{"4"}) {
		t.Errorf("injected %+v", st)
	}
	// 후보 표시가 있어도 확실한 단 문턱을 넘은 기억이 이번에 빠지면 까닭은 줄 수다.
	cfg.RecallMaxLines = 3
	s.MarkSession("claude", "S", memory.MarkCandidate, inj.CandidateIDs[0])
	if st := injectedStage(t, s, cfg, inj.CandidateIDs[0], "S"); st.Code != "over_budget" {
		t.Errorf("injected %+v", st)
	}
}

func TestDiagnose_되풀이한_요청의_빈_자리를_못_받은_기억은_already_shown이_아니다(t *testing.T) {
	s, weak := weakStore(t, 10)
	cfg := lowGate()
	first := recallIn(t, s, cfg, "S", candidatePrompt)
	for _, id := range weak {
		want := "over_budget"
		if slices.Contains(first.MemoryIDs, id) {
			want = "already_shown"
		}
		if st := injectedStage(t, s, cfg, id, "S"); st.Code != want {
			t.Errorf("%s injected %+v, want %s", id, st, want)
		}
	}
}
