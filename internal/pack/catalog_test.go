package pack

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 점수 식을 바꾸고 기준값을 다시 재지 않으면 이 시험이 실패한다: 그대로 내면 확장팩이 모두 꺼진다.
func TestCatalog_지금_점수_규칙의_확장팩이_있다(t *testing.T) {
	e, ok := Current()
	if !ok || e.ScoreRule != memory.ScoreRule {
		t.Fatalf("memory.ScoreRule %d의 줄이 catalog.json에 없다", memory.ScoreRule)
	}
	if e.Keyword != 4 || e.Sure != 10.17 || e.Candidate != 8.14 {
		t.Fatalf("%+v", e)
	}
	want := RecallNumbers{Slope: 0.27, Offset: -0.21, Prior: 100, Kinds: map[string]float64{"lesson": 1, "fact": 1, "rule": 0, "decision": 0}, Sure: 7.5, Candidate: 6, Floor: 4}
	if e.Recall == nil || !reflect.DeepEqual(*e.Recall, want) {
		t.Fatalf("%+v, want %+v", e.Recall, want)
	}
	if got, ok := Usable(e.Name, e.Version); !ok || got.Name != e.Name || got.Version != e.Version {
		t.Fatalf("%+v %v", got, ok)
	}
}

func TestCatalog_줄은_모두_쓸_수_있는_값이다(t *testing.T) {
	sum := regexp.MustCompile(`^[0-9a-f]{64}$`)
	if len(catalog) == 0 {
		t.Fatal("목록이 비었다")
	}
	for _, e := range catalog {
		if e.Name == "" || e.Version == "" || !(e.Keyword > 0) || !(0 < e.Candidate && e.Candidate < e.Sure) {
			t.Errorf("%+v", e)
		}
		if r := e.Recall; r != nil {
			if !(r.Slope > 0) || !(r.Prior > 0) || len(r.Kinds) == 0 || !(0 < r.Floor && r.Floor <= r.Candidate && r.Candidate < r.Sure) {
				t.Errorf("%s %s: %+v", e.Name, e.Version, *r)
			}
			for kind := range r.Kinds {
				if !slices.Contains(memory.Kinds, kind) {
					t.Errorf("%s %s: 없는 종류 %q", e.Name, e.Version, kind)
				}
			}
		}
		for _, p := range []string{"darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64"} {
			if _, ok := e.Platforms[p]; !ok {
				t.Errorf("%s %s에 %s가 없다", e.Name, e.Version, p)
			}
		}
		for p, d := range e.Platforms {
			filled := strings.HasPrefix(d.URL, "https://") && d.Size > 0 && sum.MatchString(d.SHA256)
			if d != (Download{}) && !filled {
				t.Errorf("%s %s %s: 반만 채운 줄 %+v", e.Name, e.Version, p, d)
			}
		}
	}
}

func TestUsable_목록에_없거나_점수_규칙이_다르면_쓰지_않는다(t *testing.T) {
	was := catalog
	t.Cleanup(func() { catalog = was })
	catalog = []CatalogEntry{
		{Name: "a", Version: "1", ScoreRule: memory.ScoreRule + 1, Sure: 9},
		{Name: "a", Version: "2", ScoreRule: memory.ScoreRule - 1, Sure: 8},
		{Name: "a", Version: "3", ScoreRule: memory.ScoreRule - 1, Sure: 7},
		{Name: "a", Version: "3", ScoreRule: memory.ScoreRule, Sure: 6},
	}
	for _, c := range []struct {
		name, version string
		sure          float64
	}{{"a", "1", 0}, {"a", "2", 0}, {"a", "3", 6}, {"a", "4", 0}, {"b", "3", 0}, {"", "", 0}, {"../a", "3", 0}} {
		if e, ok := Usable(c.name, c.version); ok != (c.sure > 0) || e.Sure != c.sure {
			t.Errorf("%s %s = %+v %v", c.name, c.version, e, ok)
		}
	}
}
