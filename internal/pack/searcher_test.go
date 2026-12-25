package pack

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestSearcher_기억마다_벡터_점수를_준다(t *testing.T) {
	b := newBox(t)
	contract, copies := b.save("계약"), b.save("백업")
	b.work()
	m := b.find("계약")
	entry, _ := Current()
	if m == nil || m.Keyword != entry.Keyword || m.Sure != entry.Sure || m.Candidate != entry.Candidate || len(m.Scores) != 2 {
		t.Fatalf("%+v", m)
	}
	// 무게 2 × 가장 센 값 3.52 ÷ √2
	if got, want := m.Scores[contract.ID].Value, 2*3.52/math.Sqrt2; math.Abs(got-want) > 1e-6 {
		t.Fatalf("점수 %v, want %v", got, want)
	}
	if m.Scores[copies.ID].Value != 0 || m.Scores[contract.ID].TextKey != memory.MeaningTextKey(contract) {
		t.Fatalf("%+v", m.Scores)
	}
	// 저장소의 찾기가 이 점수를 그대로 쓴다.
	hits, err := b.store.FindScored(memory.FindInput{Query: "계약", Meaning: Searcher(b.home, b.load)})
	if err != nil || len(hits) != 1 || !hits[0].Combined {
		t.Fatalf("%+v %v", hits, err)
	}
}

// 바탕 점수는 (n × 중앙값 + 100 × (0.27 × √W - 0.21)) ÷ (n + 100)이다. W는 요청 단어 무게의 합이다.
func TestSearcher_회상의_바탕_점수는_벡터가_있는_기억의_중앙값과_요청의_무게로_낸다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.save("계약 해지")
	b.save("백업")
	b.work()
	half := b.save("벡터가 없는 계약") // 아직 채우지 않은 기억은 세지 않는다
	entry, _ := Current()
	guess := func(w float64) float64 { return 100 * (0.27*math.Sqrt(w) - 0.21) }
	for _, c := range []struct {
		phrase         string
		median, weight float64
	}{
		{"계약", 2 * 3.52 / math.Sqrt2, 2},         // 7.04, 7.04, 0을 √2로 나눈 것의 가운데
		{"계약 해지", 2 * 3.52 / math.Sqrt(5), 5},    // 2 × 3.52, 5 × 3.52, 0
		{"계약 해지 해지", 2 * 3.52 / math.Sqrt(5), 5}, // 같은 말은 한 번만 센다
		{"모르는 말", 0, 0},
	} {
		m := b.find(c.phrase)
		if m == nil || m.Recall == nil || len(m.Scores) != 3 {
			t.Fatalf("%s: %+v", c.phrase, m)
		}
		if _, ok := m.Scores[half.ID]; ok {
			t.Fatal("벡터가 없는 기억에 점수가 있다")
		}
		if want := (3*c.median + guess(c.weight)) / 103; math.Abs(m.Recall.Base-want) > 1e-6 {
			t.Errorf("%s: 바탕 %v, want %v", c.phrase, m.Recall.Base, want)
		}
		if r := m.Recall; r.Sure != entry.Recall.Sure || r.Candidate != entry.Recall.Candidate || r.Floor != entry.Recall.Floor || !reflect.DeepEqual(r.Kinds, entry.Recall.Kinds) {
			t.Errorf("%+v", r)
		}
	}
	// 표현이 여럿인 찾기는 회상이 아니다.
	if m := b.find("계약", "해지"); m == nil || m.Recall != nil {
		t.Errorf("%+v", m)
	}
}

func TestRecallNumbers_바탕_점수는_기억이_적으면_요청으로_어림한다(t *testing.T) {
	r := RecallNumbers{Slope: 0.27, Offset: -0.21, Prior: 100}
	many := make([]float64, 900)
	for i := range many {
		many[i] = float64(i % 9) // 중앙값 4
	}
	const guess = 0.27*5 - 0.21
	for _, c := range []struct {
		name   string
		scores []float64
		want   float64
	}{
		{"없음", nil, guess},
		{"하나", []float64{12}, (12 + 100*guess) / 101},
		{"짝수 개", []float64{9, 1, 3, 2}, (4*2.5 + 100*guess) / 104},
		{"많음", many, (900*4 + 100*guess) / 1000},
	} {
		if got := r.base(c.scores, 5); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func (b *box) recall(prompt string, mean memory.MeaningFunc) ([]memory.RecallHit, error) {
	b.t.Helper()
	list, err := b.store.List(memory.StateCurrent)
	if err != nil {
		b.t.Fatal(err)
	}
	v, err := b.store.Viewer()
	if err != nil {
		b.t.Fatal(err)
	}
	return b.store.RecallHitsMeaning(prompt, memory.RecallBy{Mean: mean, Kinds: v.RecallKinds(list)})
}

func TestSearcher_목록에_회상의_값이_없거나_이상하면_찾기에만_쓴다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.work()
	was := catalog
	t.Cleanup(func() { catalog = was })
	entry, _ := Current()
	for name, edit := range map[string]func(*RecallNumbers) *RecallNumbers{
		"없음":         func(*RecallNumbers) *RecallNumbers { return nil },
		"빈 줄":        func(*RecallNumbers) *RecallNumbers { return &RecallNumbers{} },
		"기울기 없음":     func(r *RecallNumbers) *RecallNumbers { r.Slope = 0; return r },
		"어림의 몫 없음":   func(r *RecallNumbers) *RecallNumbers { r.Prior = 0; return r },
		"종류 없음":      func(r *RecallNumbers) *RecallNumbers { r.Kinds = nil; return r },
		"바닥 없음":      func(r *RecallNumbers) *RecallNumbers { r.Floor = 0; return r },
		"바닥이 후보 위":   func(r *RecallNumbers) *RecallNumbers { r.Floor = r.Candidate + 1; return r },
		"후보가 확실과 같음": func(r *RecallNumbers) *RecallNumbers { r.Candidate = r.Sure; return r },
	} {
		numbers := *entry.Recall
		e := entry
		e.Recall = edit(&numbers)
		catalog = []CatalogEntry{e}
		find := Searcher(b.home, b.load)
		hits, err := b.recall("계약 안내", find)
		if err != nil || len(hits) != 1 || hits[0].Combined {
			t.Errorf("%s: 회상 %+v %v", name, hits, err)
		}
		found, err := b.store.FindScored(memory.FindInput{Query: "계약", Meaning: find})
		if err != nil || len(found) != 1 || !found[0].Combined {
			t.Errorf("%s: 찾기 %+v %v", name, found, err)
		}
	}
	catalog = was
	if hits, err := b.recall("계약 안내", Searcher(b.home, b.load)); err != nil || len(hits) != 1 || !hits[0].Combined {
		t.Errorf("온전한 값: %+v %v", hits, err)
	}
}

func TestSearcher_확장팩이_없거나_꺼져_있으면_파일을_열지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.work()
	// 열면 이 폴더의 파일이 있으니 알 수 있게, 확장팩과 벡터 파일이 그대로 있는 채로 설정만 바꾼다.
	for name, load := range map[string]func() (config.Config, error){
		"없음":        func() (config.Config, error) { return config.Default(), nil },
		"꺼짐":        func() (config.Config, error) { b.turn(false); return b.load() },
		"읽지 못하는 설정": func() (config.Config, error) { b.turn(true); c, _ := b.load(); return c, errors.New("x") },
	} {
		if m := Searcher(b.home, load)([]string{"계약"}); m != nil {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

func TestSearcher_부를_때마다_설정을_따른다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.work()
	find := Searcher(b.home, b.load)
	for i, on := range []bool{true, false, true} {
		b.turn(on)
		if got := find([]string{"계약"}); (got != nil) != on {
			t.Fatalf("%d번째: %v", i, got)
		}
	}
}

func TestSearcher_새_파일을_만들지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	for _, filled := range []bool{false, true} {
		if filled {
			b.work()
		}
		before := b.files()
		if m := b.find("계약"); (m != nil) != filled {
			t.Fatalf("%+v", m)
		}
		if got := b.files(); !reflect.DeepEqual(got, before) {
			t.Fatalf("%v → %v", before, got)
		}
	}
}

func TestSearcher_지문이_다른_벡터를_읽지_않는다(t *testing.T) {
	b := newBox(t)
	m := b.save("계약")
	b.work()
	if _, err := b.raw().Exec(`UPDATE vectors SET fingerprint='다른 지문'`); err != nil {
		t.Fatal(err)
	}
	if got := b.find("계약"); got != nil {
		t.Fatalf("%+v", got)
	}
	b.work()
	if got := b.find("계약"); got == nil || got.Scores[m.ID].Value == 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSearcher_쓸_수_없는_확장팩은_키워드로_끝난다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.work()
	was := catalog
	t.Cleanup(func() { catalog = was })
	entry, _ := Current()
	for name, list := range map[string][]CatalogEntry{
		"목록에 없는 버전": slices.DeleteFunc(slices.Clone(was), func(e CatalogEntry) bool { return e.Version == entry.Version }),
		"다른 점수 규칙": {{Name: entry.Name, Version: entry.Version, ScoreRule: memory.ScoreRule + 1,
			Keyword: entry.Keyword, Sure: entry.Sure, Candidate: entry.Candidate}},
	} {
		catalog = list
		if m := b.find("계약"); m != nil {
			t.Errorf("%s: %+v", name, m)
		}
	}
	catalog = was
	if b.find("계약") == nil {
		t.Fatal("되돌린 뒤에도 점수가 없다")
	}
}

func TestSearcher_확장팩_폴더가_온전하지_않으면_키워드로_끝난다(t *testing.T) {
	for _, name := range []string{"pack.json", "vocab.bin"} {
		b := newBox(t)
		b.save("계약")
		b.work()
		path := filepath.Join(b.dir, name)
		if err := os.WriteFile(path, []byte("깨짐"), 0o600); err != nil {
			t.Fatal(err)
		}
		if m := b.find("계약"); m != nil {
			t.Errorf("깨진 %s: %+v", name, m)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if m := b.find("계약"); m != nil {
			t.Errorf("없는 %s: %+v", name, m)
		}
	}
}

// 강제 종료된 채우기는 닫지 못한 WAL을 남긴다. 그래도 읽기 하나가 온전히 읽는다.
func TestSearcher_채우기가_열어_둔_파일도_읽는다(t *testing.T) {
	b := newBox(t)
	b.saveMany(3)
	seen := 0
	in := b.input(works)
	in.Progress = func(done, total int) {
		if m := b.find("계약"); m == nil || len(m.Scores) != done {
			t.Errorf("%d개를 채웠을 때 %+v", done, m)
		}
		seen++
	}
	b.fill(in)
	if seen != 3 {
		t.Fatal(seen)
	}
}
