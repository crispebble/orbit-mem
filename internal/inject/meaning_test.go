package inject

// 요청 회상과 진단이 뜻 점수(검색 모델 확장팩)를 쓰는 법. 점수는 가짜 함수가 준다.

import (
	"fmt"
	"math/rand/v2"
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
	base   float64            // 바탕 점수. 0이면 벡터 점수가 그대로 합친 점수의 바탕이 된다
	kinds  map[string]float64 // 종류 값. 비우면 종류를 보지 않는다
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
	return &memory.Meaning{Scores: f.scores, Keyword: 4, Sure: 10.17, Candidate: 8.14,
		Recall: &memory.MeaningRecall{Base: f.base, Kinds: f.kinds, Sure: 7.5, Candidate: 6, Floor: 4}}
}

func recallWith(t *testing.T, s *memory.Store, cfg config.Config, session, prompt string, mean memory.MeaningFunc) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	inj := PromptInjectionFor(s, cfg, folder(here), prompt, "claude", session, Options{Meaning: mean})
	RecordShown(s, "claude", session, inj)
	return inj
}

const meaningPrompt = "거래처와 맺은 약속을 끝내려면"

func TestMeaning_낱말이_안_맞아도_벡터_점수로_두_단에_든다(t *testing.T) {
	s := store(t)
	sure := save(t, s, memory.KindFact, "계약 해지 절차", "한 달 앞서 알린다", memory.ScopeGlobal, false)
	maybe := save(t, s, memory.KindFact, "위약금 계산", "남은 달로 나눈다", memory.ScopeGlobal, false)
	low := save(t, s, memory.KindFact, "사무실 커피 기계", "달마다 닦는다", memory.ScopeGlobal, false)
	f := (&scored{}).give(sure, 7.5).give(maybe, 6).give(low, 5.99)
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
	inj := recallWith(t, s, cfg, "S", meaningPrompt, (&scored{}).give(m, 7.7).give(c, 6.2).score)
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
		f.give(m, 6.2)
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
		if inj := PromptInjectionFor(s, c.cfg, folder(here), c.prompt, "claude", "S", c.opts); inj.Text != "" {
			t.Errorf("%s:\n%s", c.name, inj.Text)
		}
		d := Diagnose(s, c.cfg, DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: c.prompt, Options: Options{Meaning: f.score}})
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
	s, sure, maybe := candidateStore(t)
	want := PromptInjectionFor(s, config.Default(), folder(here), candidatePrompt, "claude", "S", Options{})
	f := &scored{}
	for _, m := range []memory.Memory{sure, maybe} {
		f.give(m, 20)
	}
	for name, mean := range map[string]memory.MeaningFunc{
		"답이 없음":        func([]string) *memory.Meaning { return nil },
		"회상의 값이 없음":    func(p []string) *memory.Meaning { m := f.score(p); m.Recall = nil; return m },
		"회상의 값이 이상함":   func(p []string) *memory.Meaning { m := f.score(p); m.Recall.Floor = 6.5; return m },
		"벡터가 있는 기억 없음": (&scored{}).score,
	} {
		got := PromptInjectionFor(s, config.Default(), folder(here), candidatePrompt, "claude", "S", Options{Meaning: mean})
		if want.Text == "" || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got\n%s\nwant\n%s", name, got.Text, want.Text)
		}
	}
}

// 벡터가 없는 기억이 두 단에 드는지는, 다른 어느 기억에 어떤 벡터가 있든 확장팩이 없을 때와 같다. 기억마다 벡터 없음, 낮은 점수,
// 줄을 채우는 점수, 높은 점수의 모든 조합을 본다.
func TestMeaning_벡터_없는_기억의_판정은_확장팩이_없을_때와_같다(t *testing.T) {
	s, _, _ := candidateStore(t)
	save(t, s, memory.KindFact, "kafka consumer restart", "x", memory.ScopeGlobal, false)
	save(t, s, memory.KindFact, "lag alert", "x", memory.ScopeGlobal, false)
	byID, _, by, err := candidatesAt(s, at(config.Default(), here), Options{Meaning: (&scored{}).score}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var all []memory.Memory
	for _, m := range byID {
		all = append(all, m)
	}
	held := map[string]bool{all[0].ID: true} // 묶음에 든 기억도 1등에 센다
	delete(byID, all[0].ID)
	filled := 0
	for _, prompt := range []string{candidatePrompt, "kafka consumer lag restart", "lag alert dashboard"} {
		tiers := func(mean memory.MeaningFunc) (map[string]string, map[string]bool) {
			th := requestThresholds(config.Default())
			th.mean = by
			th.mean.Mean = mean
			found := th.found(s, prompt)
			combined, tier := map[string]bool{}, map[string]string{}
			passing, floor := floorOf(th, found, byID, held)
			for _, h := range passing {
				if reaches(h, floor) {
					tier[h.Memory.ID] = "sure"
				}
			}
			gate, pl := candidateGateOf(config.Default()), at(config.Default(), here)
			lines := eligibleOf(gate, pl, found, byID, held, sureTier{}, wordLines(s, config.Default(), th, gate, pl, prompt, found, byID, held))
			for _, m := range lines.pool {
				tier[m.ID] += " candidate"
			}
			filled += len(lines.filled)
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
			total *= 4
		}
		for n := range total {
			f := &scored{scores: map[string]memory.MeaningScore{}}
			for i, k := 0, n; i < len(all); i, k = i+1, k/4 {
				if k%4 > 0 {
					f.give(all[i], []float64{0.5, 5, 15}[k%4-1])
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
	if filled == 0 {
		t.Fatal("줄을 채운 조합이 없어 채우는 길을 보지 않았다")
	}
}

// 줄 수를 채우는 시험의 저장소: word는 요청의 낱말이 맞는 기억, more는 낱말이 하나도 안 맞는 기억이다. 채우는 규칙만 보이게 word의
// 합친 점수는 바닥 아래로 둔다.
type fillStore struct {
	*memory.Store
	f          *scored
	word, more []memory.Memory
}

const fillBase = 10

func newFillStore(t *testing.T, words, more int) *fillStore {
	t.Helper()
	b := &fillStore{Store: store(t), f: &scored{base: fillBase}}
	for i := range words {
		title := "kafka consumer lag alert threshold"
		if i > 0 {
			title = fmt.Sprintf("kafka consumer lag alert item%c", 'a'+i)
		}
		b.word = append(b.word, saveTagged(t, b.Store, title, nil))
		b.f.give(b.word[i], 0)
	}
	for i := range more {
		b.more = append(b.more, saveTagged(t, b.Store, fmt.Sprintf("계약 %d", i), nil))
		b.f.give(b.more[i], fillBase+5.9-float64(i)*0.1)
	}
	return b
}

func idsOf(ms []memory.Memory) (ids []string) {
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestMeaning_바닥_위의_기억으로_키워드만으로_보였을_줄_수까지_채운다(t *testing.T) {
	for _, c := range []struct{ words, more, want int }{
		{0, 7, 0}, {1, 7, 1}, {5, 7, 5}, {7, 7, 5}, // 줄 수 상한 5
		{5, 2, 2}, // 채울 기억이 모자라면 있는 만큼
	} {
		b := newFillStore(t, c.words, c.more)
		if plain := recallIn(t, b.Store, lowGate(), "words", candidatePrompt); len(plain.MemoryIDs) != min(c.words, 5) {
			t.Fatalf("키워드만으로 %d줄, want %d", len(plain.MemoryIDs), min(c.words, 5))
		}
		inj := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score)
		if want := idsOf(b.more[:c.want]); inj.SureLines != 0 || !slices.Equal(inj.CandidateIDs, want) {
			t.Errorf("낱말이 맞은 기억 %d개: sure %d, candidates %v, want %v\n%s", c.words, inj.SureLines, inj.CandidateIDs, want, inj.Text)
		}
	}
}

func TestMeaning_바닥에_못_미친_기억으로는_채우지_않는다(t *testing.T) {
	b := newFillStore(t, 5, 3)
	b.f.give(b.more[0], fillBase+4).give(b.more[1], fillBase+3.99).give(b.more[2], fillBase+3)
	if inj := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score); !slices.Equal(inj.MemoryIDs, []string{b.more[0].ID}) {
		t.Fatalf("%v\n%s", inj.MemoryIDs, inj.Text)
	}
}

func TestMeaning_기준을_넘은_줄을_뺀_만큼만_채운다(t *testing.T) {
	b := newFillStore(t, 4, 6)
	b.f.give(b.more[4], fillBase+9).give(b.more[5], fillBase+6.5)
	inj := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score)
	if want := idsOf([]memory.Memory{b.more[4], b.more[5], b.more[0], b.more[1]}); !slices.Equal(inj.MemoryIDs, want) || inj.SureLines != 1 {
		t.Fatalf("sure %d, %v, want %v\n%s", inj.SureLines, inj.MemoryIDs, want, inj.Text)
	}
	// 기준을 넘은 줄만으로 줄 수에 닿으면 채우지 않고, 넘쳐도 자르지 않는다.
	for i, v := range []float64{9, 8, 6.5, 6.4, 6.3} {
		b.f.give(b.more[i], fillBase+v)
	}
	b.f.give(b.more[5], fillBase+5)
	inj = recallWith(t, b.Store, lowGate(), "S2", candidatePrompt, b.f.score)
	if want := idsOf(b.more[:5]); !slices.Equal(inj.MemoryIDs, want) {
		t.Fatalf("%v, want %v\n%s", inj.MemoryIDs, want, inj.Text)
	}
}

func TestMeaning_채우는_줄도_분야당_하나다(t *testing.T) {
	b := newFillStore(t, 5, 0)
	law := []string{memory.DomainPrefix + "법무"}
	sure, first, second := saveTagged(t, b.Store, "계약 해지", law), saveTagged(t, b.Store, "위약금", []string{memory.DomainPrefix + "돈"}), saveTagged(t, b.Store, "할인", []string{memory.DomainPrefix + "돈"})
	same, free := saveTagged(t, b.Store, "계약 갱신", law), saveTagged(t, b.Store, "휴가", nil)
	b.f.give(sure, fillBase+6.5).give(same, fillBase+5.5).give(first, fillBase+5.4).give(second, fillBase+5.3).give(free, fillBase+4.5)
	inj := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score)
	if want := []string{sure.ID, first.ID, free.ID}; !slices.Equal(inj.MemoryIDs, want) {
		t.Fatalf("%v, want %v\n%s", inj.MemoryIDs, want, inj.Text)
	}

	// 낱말이 맞은 기억이 모두 한 분야이면 키워드만으로는 한 줄이다.
	b = newFillStore(t, 0, 3)
	for i := range 3 {
		b.f.give(saveTagged(t, b.Store, fmt.Sprintf("kafka consumer lag alert item%c", 'a'+i), []string{memory.DomainPrefix + "큐"}), 0)
	}
	if inj := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score); !slices.Equal(inj.MemoryIDs, idsOf(b.more[:1])) {
		t.Fatalf("%v\n%s", inj.MemoryIDs, inj.Text)
	}
}

func TestMeaning_이미_준_기억의_자리를_더_약한_기억으로_채우지_않는다(t *testing.T) {
	b := newFillStore(t, 3, 6)
	first := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score)
	if !slices.Equal(first.MemoryIDs, idsOf(b.more[:3])) {
		t.Fatalf("%v\n%s", first.MemoryIDs, first.Text)
	}
	for i := 2; i <= 3; i++ {
		if again := recallWith(t, b.Store, lowGate(), "S", candidatePrompt, b.f.score); again.Text != "" {
			t.Fatalf("%d번째 요청이 새 줄을 냈다:\n%s", i, again.Text)
		}
	}
	// 다른 길로 준 기억과, 준 적이 있는 낱말이 맞은 기억도 줄 수와 자리를 바꾸지 않는다.
	told := Injection{}
	told.mark(memory.MarkShown, b.more[0].ID, b.word[0].ID)
	RecordShown(b.Store, "claude", "S2", told)
	if inj := recallWith(t, b.Store, lowGate(), "S2", candidatePrompt, b.f.score); !slices.Equal(inj.MemoryIDs, idsOf(b.more[1:3])) {
		t.Fatalf("%v\n%s", inj.MemoryIDs, inj.Text)
	}
}

func TestMeaning_후보_단이_꺼져_있으면_채우지_않는다(t *testing.T) {
	b := newFillStore(t, 3, 3)
	cfg := lowGate()
	cfg.RecallMaxLines = 3
	b.f.give(b.more[0], fillBase+8)
	if inj := recallWith(t, b.Store, cfg, "S", candidatePrompt, b.f.score); !slices.Equal(inj.MemoryIDs, idsOf(b.more[:1])) {
		t.Fatalf("%v\n%s", inj.MemoryIDs, inj.Text)
	}
}

// 세션 묶음에 1위 기억이 있으면 나머지는 그 점수와 견주어 키워드만으로는 두 단 어디에도 들지 못한다: 채울 줄도 없다.
func TestMeaning_세션_묶음의_1위_기억도_키워드만의_줄_수를_정한다(t *testing.T) {
	b := newFillStore(t, 3, 4)
	cfg := lowGate()
	cfg.RecallCandidateMinRelative = 1
	fill := func(bundle ...string) []string {
		byID, _, by, err := candidatesAt(b.Store, at(cfg, here), Options{Meaning: b.f.score}, bundle)
		if err != nil {
			t.Fatal(err)
		}
		return planRecall(b.Store, cfg, by, at(cfg, here), candidatePrompt, byID, recallSession{held: idSet(bundle)}, MaxHookRunes).listed
	}
	if got := fill(); !slices.Equal(got, idsOf(b.more[:1])) {
		t.Fatalf("묶음이 비면 1위 한 줄만큼 채운다: %v", got)
	}
	if got := fill(b.word[0].ID); len(got) != 0 {
		t.Fatalf("1위가 묶음에 있는데 채웠다: %v", got)
	}
	cfg.RecallCandidateMinRelative = 0.01
	if got := fill(b.word[0].ID); !slices.Equal(got, idsOf(b.more[:2])) {
		t.Fatalf("묶음의 기억은 줄 수에 들지 않는다: %v, want 둘", got)
	}
}

// 벡터가 없는 기억은 채우는 데 쓰지 않고, 제 문턱을 넘은 것은 채운 줄보다 앞에 선다.
func TestMeaning_채운_줄은_점수가_높아도_벡터_없는_후보의_뒤에_서고_글자_자리를_뺏지_않는다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	coffee := list[slices.IndexFunc(list, func(m memory.Memory) bool { return m.Title == "the office coffee machine" })]
	const prompt = candidatePrompt + " office coffee machine" // 낱말이 많을수록 둘만 맞은 기억의 점수가 낮다
	zero := func() *scored { return (&scored{base: fillBase}).give(sure, 0).give(maybe, 0).give(coffee, 0) }
	more := save(t, s, memory.KindFact, "계약 "+strings.Repeat("해지 ", 15), "", memory.ScopeGlobal, false)
	extra := save(t, s, memory.KindFact, "휴가 신청", "", memory.ScopeGlobal, false)
	weak := save(t, s, memory.KindFact, "다른 이야기", "consumer alert "+strings.Repeat("unrelated wording about nothing ", 30), memory.ScopeGlobal, false)
	f := zero().give(more, fillBase+5.9).give(extra, fillBase+4.5)
	if inj := recallWith(t, s, config.Default(), "S", prompt, f.score); slices.Contains(inj.MemoryIDs, weak.ID) {
		t.Fatalf("문턱에 못 미친 벡터 없는 기억으로 채웠다: %v\n%s", inj.MemoryIDs, inj.Text)
	}
	cfg := lowGate()
	hits, err := s.RecallHits(prompt)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(hits, func(h memory.RecallHit) bool { return h.Memory.ID == weak.ID }); i < 0 || hits[i].Score >= 0.2*4.5/6 {
		t.Fatalf("시험의 전제: 벡터 없는 후보의 점수가 채운 줄보다 낮아야 한다: %v", hits[max(i, 0)].Score)
	}
	inj := recallWith(t, s, cfg, "S2", prompt, f.score)
	if want := []string{weak.ID, more.ID, extra.ID}; !slices.Equal(inj.MemoryIDs, want) {
		t.Fatalf("%v, want %v\n%s", inj.MemoryIDs, want, inj.Text)
	}
	// 후보 한 줄만 들어가는 글자 수이면 채운 줄이 빠진다.
	alone := recallWith(t, s, cfg, "S3", prompt, zero().score)
	cfg.RecallChars = runes(alone.Text) + 5
	if inj := recallWith(t, s, cfg, "S4", prompt, f.score); !slices.Equal(inj.MemoryIDs, []string{weak.ID}) {
		t.Fatalf("%v, want %s\n%s", inj.MemoryIDs, weak.ID, inj.Text)
	}
}

func TestMeaning_요청이_길어져_모든_점수가_함께_올라도_같은_줄이_나온다(t *testing.T) {
	b := newFillStore(t, 4, 6)
	b.f.kinds = map[string]float64{memory.KindFact: 1}
	b.f.give(b.more[0], fillBase+8).give(b.more[1], fillBase+6.5)
	short := recallWith(t, b.Store, lowGate(), "short", candidatePrompt, b.f.score)
	b.f.base += 5
	for id, v := range b.f.scores {
		v.Value += 5
		b.f.scores[id] = v
	}
	long := recallWith(t, b.Store, lowGate(), "long", candidatePrompt, b.f.score)
	if len(short.MemoryIDs) != 4 || long.Text != short.Text {
		t.Fatalf("짧은 요청\n%s\n긴 요청\n%s", short.Text, long.Text)
	}
}

// meaningNumbers are the arguments of a meaning_* code for a memory no word of the request matches, with no base.
func meaningNumbers(value string, more ...string) []string {
	return append([]string{value, value, "0.00", "4", "0.00", "0.00", "7.50", "6.00", "4.00"}, more...)
}

func TestDiagnose_쓸_벡터가_있으면_합친_점수와_기준값을_말한다(t *testing.T) {
	s := store(t)
	sure := save(t, s, memory.KindFact, "계약 해지 절차", "", memory.ScopeGlobal, false)
	maybe := save(t, s, memory.KindFact, "위약금 계산", "", memory.ScopeGlobal, false)
	near := save(t, s, memory.KindFact, "출퇴근 기록", "", memory.ScopeGlobal, false)
	low := save(t, s, memory.KindFact, "사무실 커피 기계", "", memory.ScopeGlobal, false)
	none := save(t, s, memory.KindFact, "휴가 신청", "", memory.ScopeGlobal, false)
	stale := save(t, s, memory.KindFact, "출장 정산", "", memory.ScopeGlobal, false)
	f := (&scored{}).give(sure, 8).give(maybe, 7).give(near, 5).give(low, 3).give(stale, 3)
	f.scores[stale.ID] = memory.MeaningScore{Value: 3, TextKey: "고치기 전 글"}
	ask := func(cfg config.Config, m memory.Memory) Diagnosis {
		return Diagnose(s, cfg, DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: meaningPrompt, Options: Options{Meaning: f.score}})
	}
	off := config.Default()
	off.RecallMaxLines = 3
	for _, c := range []struct {
		name         string
		cfg          config.Config
		m            memory.Memory
		status, code string
		args         []string
		injected     string
	}{
		{"확실", config.Default(), sure, Yes, "meaning_sure", meaningNumbers("8.00"), "would_inject"},
		{"후보", config.Default(), maybe, Yes, "meaning_candidate", meaningNumbers("7.00"), "would_inject"},
		{"채울 줄이 없음", config.Default(), near, No, "meaning_full", meaningNumbers("5.00", "0"), "skipped"},
		{"바닥 밑", config.Default(), low, No, "meaning_low", meaningNumbers("3.00"), "skipped"},
		// 후보 단이 꺼져 있으면, 바닥을 넘은 것은 점수가 아니라 꺼진 후보 단이 까닭이다.
		{"꺼짐: 확실", off, sure, Yes, "meaning_sure", meaningNumbers("8.00"), "would_inject"},
		{"꺼짐: 후보", off, maybe, No, "meaning_below_sure", meaningNumbers("7.00"), "skipped"},
		{"꺼짐: 바닥 위", off, near, No, "meaning_below_sure", meaningNumbers("5.00"), "skipped"},
		{"꺼짐: 바닥 밑", off, low, No, "meaning_low", meaningNumbers("3.00"), "skipped"},
	} {
		f.asked = nil
		d := ask(c.cfg, c.m)
		got := stages(d)
		want := Stage{Name: StageSelected, Status: c.status, Code: c.code, Args: c.args}
		if !reflect.DeepEqual(got[StageSelected], want) || got[StageInjected].Code != c.injected {
			t.Errorf("%s: %+v, injected %+v", c.name, got[StageSelected], got[StageInjected])
		}
		if noted := slices.ContainsFunc(d.Notes, func(n Note) bool { return n.Code == "candidate_off" }); noted != (c.cfg.RecallMaxLines == 3 && c.status == No) {
			t.Errorf("%s: notes %+v", c.name, d.Notes)
		}
		if len(f.asked) != 1 { // 단계마다 다시 재면 그사이 바뀐 점수로 서로 어긋난 말을 한다
			t.Errorf("%s: asked %d times", c.name, len(f.asked))
		}
	}
	for _, m := range []memory.Memory{none, stale} {
		if st := stages(ask(config.Default(), m))[StageSelected]; st.Code != "weak_match" {
			t.Errorf("쓸 벡터가 없는 기억: %+v", st)
		}
	}
}

func TestDiagnose_합친_점수를_이루는_값을_모두_말한다(t *testing.T) {
	s, sure, maybe := candidateStore(t)
	f := (&scored{base: 1.5, kinds: map[string]float64{memory.KindLesson: 1}}).give(sure, 6).give(maybe, 0)
	hits, err := s.RecallHits(candidatePrompt)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(hits, func(h memory.RecallHit) bool { return h.Memory.ID == sure.ID })
	k := hits[i].Score
	num := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	want := []string{num(6 - 1.5 + 4*k + 0.5), "6.00", "1.50", "4", num(k), "(-0.50)", "7.50", "6.00", "4.00"}
	d := Diagnose(s, config.Default(), DiagnoseInput{ID: sure.ID, Folder: folder(here), Prompt: candidatePrompt, Options: Options{Meaning: f.score}})
	if st := stages(d)[StageSelected]; st.Code != "meaning_sure" || !slices.Equal(st.Args, want) {
		t.Fatalf("%+v, want %v", st, want)
	}
}

func TestMeaningArgs_음수는_괄호에_넣고_0에는_부호가_없다(t *testing.T) {
	got := meaningArgs(memory.RecallMeaning{Value: -1.5, Vector: 0.004, Base: -0.21, Factor: 4, Keyword: 0.5, Kind: -0.004, Sure: 7.5, Candidate: 6, Floor: 4})
	if want := []string{"-1.50", "0.00", "(-0.21)", "4", "0.50", "0.00", "7.50", "6.00", "4.00"}; !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

// 진단이 고른 단계의 말은 같은 요청의 실제 회상과 같다. 점수를 여러 꼴로 바꿔 모든 기억에 대해 견준다.
func TestDiagnose_채운_것과_빠진_것이_실제_회상과_같다(t *testing.T) {
	b := newFillStore(t, 4, 5)
	law := []string{memory.DomainPrefix + "법무"}
	all := append(slices.Clone(b.more), b.word...)
	for i := range 4 {
		all = append(all, saveTagged(t, b.Store, fmt.Sprintf("약속 %d", i), law))
	}
	seen := map[string]int{}
	r := rand.New(rand.NewPCG(1, 2))
	values := []float64{0, 2, 3.9, 4, 4.5, 5, 5.9, 6, 8}
	for n := range 40 {
		for i, m := range all {
			delete(b.f.scores, m.ID)
			if n%2 == 0 && i < len(b.more) {
				continue // 채울 기억이 분야 기억뿐인 때도 본다
			}
			switch k := r.IntN(len(values) + 1); {
			case k == len(values): // 벡터가 없다
			case i >= len(b.more) && i < len(b.more)+len(b.word):
				b.f.give(m, fillBase+values[k]-4) // 키워드 점수의 몫만큼 뺀다
			default:
				b.f.give(m, fillBase+values[k])
			}
		}
		inj := PromptInjectionFor(b.Store, lowGate(), folder(here), candidatePrompt, "", "", Options{Meaning: b.f.score})
		for _, m := range all {
			st := stages(Diagnose(b.Store, lowGate(), DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: candidatePrompt, Options: Options{Meaning: b.f.score}}))
			sel := st[StageSelected]
			seen[sel.Code]++
			// 고른 뒤에 줄 수, 글자 수, 분야 때문에 빠진 것은 다음 단계가 말한다.
			if in := slices.Contains(inj.MemoryIDs, m.ID); in != (sel.Status == Yes && st[StageInjected].Status != No) {
				t.Errorf("%d번째 점수, 「%s」: 회상 %v, 진단 %+v %+v", n, m.Title, in, sel, st[StageInjected])
			}
		}
	}
	for _, code := range []string{"meaning_sure", "meaning_candidate", "meaning_filled", "meaning_full", "meaning_domain", "meaning_low"} {
		if seen[code] == 0 {
			t.Errorf("%s가 한 번도 나오지 않았다: %v", code, seen)
		}
	}
}
