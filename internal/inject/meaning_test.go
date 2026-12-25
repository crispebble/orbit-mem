package inject

// 요청 회상과 진단이 뜻 점수(검색 모델 확장팩)를 쓰는 법. 점수는 가짜 함수가 준다.

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// scored is a MeaningFunc that gives fixed vector scores and keeps what it was asked.
type scored struct {
	scores map[string]memory.MeaningScore
	asked  [][]string
}

func (f *scored) give(m memory.Memory, value float64) *scored {
	if f.scores == nil {
		f.scores = map[string]memory.MeaningScore{}
	}
	f.scores[m.ID] = memory.MeaningScore{Value: value, TextKey: memory.MeaningTextKey(m)}
	return f
}

func (f *scored) score(phrases []string) *memory.Meaning {
	f.asked = append(f.asked, slices.Clone(phrases))
	return &memory.Meaning{Scores: f.scores, Keyword: 4, Sure: 10.17, Candidate: 8.14}
}

func recallWith(t *testing.T, s *memory.Store, cfg config.Config, session, prompt string, mean memory.MeaningFunc) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	inj := PromptInjectionFor(s, cfg, here, prompt, "claude", session, Options{Meaning: mean})
	RecordShown(s, "claude", session, inj)
	return inj
}

const meaningPrompt = "거래처와 맺은 약속을 끝내려면"

func TestMeaning_낱말이_안_맞아도_벡터_점수로_두_단에_든다(t *testing.T) {
	s := store(t)
	sure := save(t, s, memory.KindFact, "계약 해지 절차", "한 달 앞서 알린다", memory.ScopeGlobal, false)
	maybe := save(t, s, memory.KindFact, "위약금 계산", "남은 달로 나눈다", memory.ScopeGlobal, false)
	low := save(t, s, memory.KindFact, "사무실 커피 기계", "달마다 닦는다", memory.ScopeGlobal, false)
	f := (&scored{}).give(sure, 10.17).give(maybe, 8.14).give(low, 8.13)
	inj := recallWith(t, s, config.Default(), "S", meaningPrompt, f.score)
	if !slices.Equal(inj.MemoryIDs, []string{sure.ID, maybe.ID}) || inj.SureLines != 1 || !slices.Equal(inj.CandidateIDs, []string{maybe.ID}) {
		t.Fatalf("ids %v sure %d candidates %v\n%s", inj.MemoryIDs, inj.SureLines, inj.CandidateIDs, inj.Text)
	}
	if !reflect.DeepEqual(f.asked, [][]string{{meaningPrompt}}) {
		t.Fatalf("asked %q", f.asked)
	}
	// 이미 보인 기억은 뜻으로 맞아도 다시 내지 않는다.
	if again := recallWith(t, s, config.Default(), "S", meaningPrompt, f.score); again.Text != "" {
		t.Fatalf("repeated:\n%s", again.Text)
	}
}

// 합친 점수의 문턱은 고정값이다: 키워드 문턱 설정은 쓸 벡터가 있는 기억에 쓰이지 않는다.
func TestMeaning_키워드_문턱_설정은_합친_점수에_쓰이지_않는다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindFact, "계약 해지 절차", "", memory.ScopeGlobal, false)
	c := save(t, s, memory.KindFact, "위약금 계산", "", memory.ScopeGlobal, false)
	cfg := config.Default()
	cfg.RecallMinScore, cfg.RecallMinCoverage, cfg.RecallCandidateMinScore, cfg.RecallCandidateMinRelative = 1, 1, 1, 1
	inj := recallWith(t, s, cfg, "S", meaningPrompt, (&scored{}).give(m, 10.5).give(c, 8.5).score)
	if inj.SureLines != 1 || !slices.Equal(inj.CandidateIDs, []string{c.ID}) {
		t.Fatalf("sure %d candidates %v\n%s", inj.SureLines, inj.CandidateIDs, inj.Text)
	}
}

func TestMeaning_줄_수와_분야당_한_줄은_그대로다(t *testing.T) {
	s := store(t)
	f := &scored{}
	for i := range 6 {
		f.give(save(t, s, memory.KindFact, fmt.Sprintf("계약 %d", i), "", memory.ScopeGlobal, false), 12)
	}
	inj := recallWith(t, s, config.Default(), "S", meaningPrompt, f.score)
	if inj.SureLines != maxRecallLines || inj.CandidateLines != config.DefaultRecallMaxLines-maxRecallLines {
		t.Fatalf("sure %d candidates %d\n%s", inj.SureLines, inj.CandidateLines, inj.Text)
	}

	s = store(t)
	f = &scored{}
	for i := range 3 {
		m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: fmt.Sprintf("계약 %d", i), Tags: []string{memory.DomainPrefix + "법무"},
			Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		f.give(m, 8.5)
	}
	if inj := recallWith(t, s, config.Default(), "S", meaningPrompt, f.score); inj.SureLines != 0 || inj.CandidateLines != 1 {
		t.Fatalf("sure %d candidates %d\n%s", inj.SureLines, inj.CandidateLines, inj.Text)
	}
}

func TestMeaning_요청_회상이_없는_때에는_부르지_않는다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindFact, "계약 해지 절차", "", memory.ScopeGlobal, false)
	f := (&scored{}).give(m, 12)
	mode := func(v string) config.Config {
		cfg := config.Default()
		cfg.Recall = v
		return cfg
	}
	for _, c := range []struct {
		name, prompt string
		cfg          config.Config
		opts         Options
	}{
		{"뜻 있는 낱말 하나", "계약", config.Default(), Options{}},
		{"빈 요청", "  ", config.Default(), Options{}},
		{"사소한 요청", meaningPrompt, config.Default(), Options{NewsOnly: true}},
		{"recall off", meaningPrompt, mode(config.RecallOff), Options{}},
		{"recall on_demand", meaningPrompt, mode(config.RecallOnDemand), Options{}},
	} {
		c.opts.Meaning = f.score
		if inj := PromptInjectionFor(s, c.cfg, here, c.prompt, "claude", "S", c.opts); inj.Text != "" {
			t.Errorf("%s:\n%s", c.name, inj.Text)
		}
		d := Diagnose(s, c.cfg, DiagnoseInput{ID: m.ID, Scope: here, Prompt: c.prompt, Options: Options{Meaning: f.score}})
		if c.name != "사소한 요청" && strings.HasPrefix(stages(d)[StageSelected].Code, "meaning_") {
			t.Errorf("%s: %+v", c.name, d)
		}
		if c.name == "사소한 요청" {
			f.asked = nil // 진단은 NewsOnly를 받지 않는다: 준 글을 요청으로 본다
		}
		if len(f.asked) != 0 {
			t.Errorf("%s: asked %q", c.name, f.asked)
			f.asked = nil
		}
	}
}

func TestMeaning_점수를_못_얻으면_확장팩이_없을_때와_글자까지_같다(t *testing.T) {
	s, _, _ := candidateStore(t)
	want := PromptInjectionFor(s, config.Default(), here, candidatePrompt, "claude", "S", Options{})
	got := PromptInjectionFor(s, config.Default(), here, candidatePrompt, "claude", "S", Options{Meaning: func([]string) *memory.Meaning { return nil }})
	if want.Text == "" || !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", got.Text, want.Text)
	}
}

// 벡터가 없는 기억이 두 단에 드는지는, 다른 어느 기억에 어떤 벡터가 있든 확장팩이 없을 때와 같다. 기억마다 벡터 없음, 낮은 점수,
// 높은 점수의 모든 조합을 본다.
func TestMeaning_벡터_없는_기억의_판정은_확장팩이_없을_때와_같다(t *testing.T) {
	s, _, _ := candidateStore(t)
	save(t, s, memory.KindFact, "kafka consumer restart", "x", memory.ScopeGlobal, false)
	save(t, s, memory.KindFact, "lag alert", "x", memory.ScopeGlobal, false)
	byID, _, err := CandidatesAt(s, at(config.Default(), here), Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var all []memory.Memory
	for _, m := range byID {
		all = append(all, m)
	}
	held := map[string]bool{all[0].ID: true} // 묶음에 든 기억도 1등에 센다
	delete(byID, all[0].ID)
	for _, prompt := range []string{candidatePrompt, "kafka consumer lag restart", "lag alert dashboard"} {
		tiers := func(mean memory.MeaningFunc) (map[string]string, map[string]bool) {
			th := requestThresholds(config.Default())
			th.mean = mean
			found := th.found(s, prompt)
			combined, tier := map[string]bool{}, map[string]string{}
			passing, floor := floorOf(th, found, byID, held)
			for _, h := range passing {
				if reaches(h, floor) {
					tier[h.Memory.ID] = "sure"
				}
			}
			for _, m := range candidates(candidateGateOf(config.Default()), at(config.Default(), here), found, byID, nil, nil, held) {
				tier[m.ID] += " candidate"
			}
			for _, h := range found {
				combined[h.Memory.ID] = h.Combined
			}
			return tier, combined
		}
		want, _ := tiers(nil)
		if len(want) == 0 {
			t.Fatalf("%s: 확장팩이 없을 때 드는 기억이 없어 비교가 비었다", prompt)
		}
		total := 1
		for range all {
			total *= 3
		}
		for n := range total {
			f := &scored{scores: map[string]memory.MeaningScore{}}
			for i, k := 0, n; i < len(all); i, k = i+1, k/3 {
				if k%3 > 0 {
					f.give(all[i], []float64{0.5, 15}[k%3-1])
				}
			}
			got, combined := tiers(f.score)
			for _, m := range all {
				if !combined[m.ID] && got[m.ID] != want[m.ID] {
					t.Fatalf("%s, 조합 %d, 「%s」: %q, 확장팩이 없으면 %q", prompt, n, m.Title, got[m.ID], want[m.ID])
				}
			}
		}
	}
}

func TestDiagnose_쓸_벡터가_있으면_합친_점수와_두_기준값을_말한다(t *testing.T) {
	s := store(t)
	sure := save(t, s, memory.KindFact, "계약 해지 절차", "", memory.ScopeGlobal, false)
	maybe := save(t, s, memory.KindFact, "위약금 계산", "", memory.ScopeGlobal, false)
	low := save(t, s, memory.KindFact, "사무실 커피 기계", "", memory.ScopeGlobal, false)
	none := save(t, s, memory.KindFact, "휴가 신청", "", memory.ScopeGlobal, false)
	stale := save(t, s, memory.KindFact, "출장 정산", "", memory.ScopeGlobal, false)
	f := (&scored{}).give(sure, 10.5).give(maybe, 9).give(low, 3).give(stale, 3)
	f.scores[stale.ID] = memory.MeaningScore{Value: 3, TextKey: "고치기 전 글"}
	ask := func(cfg config.Config, m memory.Memory) Diagnosis {
		return Diagnose(s, cfg, DiagnoseInput{ID: m.ID, Scope: here, Prompt: meaningPrompt, Options: Options{Meaning: f.score}})
	}
	for _, c := range []struct {
		m            memory.Memory
		status, code string
		value        string
		injected     string
	}{
		{sure, Yes, "meaning_sure", "10.50", "would_inject"},
		{maybe, Yes, "meaning_candidate", "9.00", "would_inject"},
		{low, No, "meaning_low", "3.00", "skipped"},
	} {
		f.asked = nil
		got := stages(ask(config.Default(), c.m))
		want := Stage{Name: StageSelected, Status: c.status, Code: c.code, Args: []string{c.value, c.value, "4", "0.00", "10.17", "8.14"}}
		if !reflect.DeepEqual(got[StageSelected], want) || got[StageInjected].Code != c.injected {
			t.Errorf("%s: %+v, injected %+v", c.m.Title, got[StageSelected], got[StageInjected])
		}
		if len(f.asked) != 1 { // 단계마다 다시 재면 그사이 바뀐 점수로 서로 어긋난 말을 한다
			t.Errorf("%s: asked %d times", c.m.Title, len(f.asked))
		}
	}
	for _, m := range []memory.Memory{none, stale} {
		if st := stages(ask(config.Default(), m))[StageSelected]; st.Code != "weak_match" {
			t.Errorf("쓸 벡터가 없는 기억: %+v", st)
		}
	}
	cfg := config.Default()
	cfg.RecallMaxLines = 3
	// 후보 단이 꺼져 있으면, 후보 기준은 넘고 확실 기준에 못 미친 것과 후보 기준에도 못 미친 것은 까닭이 다르다.
	for _, c := range []struct {
		m           memory.Memory
		code, value string
	}{{maybe, "meaning_below_sure", "9.00"}, {low, "meaning_low", "3.00"}} {
		d := ask(cfg, c.m)
		want := Stage{Name: StageSelected, Status: No, Code: c.code, Args: []string{c.value, c.value, "4", "0.00", "10.17", "8.14"}}
		if st := stages(d)[StageSelected]; !reflect.DeepEqual(st, want) || !slices.ContainsFunc(d.Notes, func(n Note) bool { return n.Code == "candidate_off" }) {
			t.Errorf("후보 단이 꺼지면: %+v %+v, want %+v", st, d.Notes, want)
		}
	}
}

func TestDiagnose_합친_점수에는_키워드_점수도_든다(t *testing.T) {
	s, sure, _ := candidateStore(t)
	d := Diagnose(s, config.Default(), DiagnoseInput{ID: sure.ID, Scope: here, Prompt: candidatePrompt, Options: Options{Meaning: (&scored{}).give(sure, 7).score}})
	hits, err := s.RecallHits(candidatePrompt)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(hits, func(h memory.RecallHit) bool { return h.Memory.ID == sure.ID })
	k := hits[i].Score
	want := []string{fmt.Sprintf("%.2f", 7+4*k), "7.00", "4", fmt.Sprintf("%.2f", k), "10.17", "8.14"}
	if st := stages(d)[StageSelected]; st.Code != "meaning_sure" || !slices.Equal(st.Args, want) {
		t.Fatalf("%+v, want %v", st, want)
	}
}
