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
