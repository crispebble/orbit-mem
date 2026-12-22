package bench_test

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/bench"
)

// 요청 회상의 두 단(계획 T11b)을 따로 잰다.
func TestTiers는_확실한_단과_후보_단을_따로_재고_합친_값에_후보를_넣는다(t *testing.T) {
	rep := runFakeTiers(t, `
	 {"id":"t1","session":"s1","prompt":"p1","expect":["a","e"],"allow":["f"]},
	 {"id":"t2","session":"s2","prompt":"p2"},
	 {"id":"t3","session":"s3","prompt":"p3"},
	 {"id":"t4","session":"s4","prompt":"p4","expect":["g"]}`, script{
		"req:p1": {[]string{"a", "b", "c", "d", "e"}, 400}, // d·e는 넷째·다섯째 줄인 후보다
		"req:p2": {[]string{"h"}, 90},                      // 후보만
		"req:p3": {[]string{"i"}, 90},                      // 확실한 줄만
		"req:p4": {[]string{}, 0},
	}, deads{"req:p1": {"d", "e", "f"}, "req:p2": {"h"}}, keyed{})
	q := rep.Runs[0].All.Requests
	wantRate(t, "hit", q.Hit, 1, 2, f64(0.5))
	wantRate(t, "empty", q.Empty, 0, 2, f64(0))
	if q.Injected != 7 || q.Correct != 2 {
		t.Errorf("injected %d correct %d, want 7/2", q.Injected, q.Correct)
	}
	if q.Tiers == nil {
		t.Fatal("no tiers")
	}
	wantRate(t, "sure hit", q.Tiers.SureHit, 0, 2, f64(0))
	s, c := q.Tiers.Sure, q.Tiers.Candidate
	if s.Lines != 4 || s.Correct != 1 || s.Neutral != 0 {
		t.Errorf("sure %+v", s)
	}
	wantRate(t, "sure wrong", s.Wrong, 3, 4, f64(0.75))
	wantRate(t, "sure empty", s.Empty, 1, 2, f64(0.5)) // p2는 확실한 줄이 없다
	wantDist(t, "sure per request", s.PerRequest, 4, 1, 0.5, 3)
	if c.Lines != 3 || c.Correct != 1 || c.Neutral != 0 {
		t.Errorf("candidate %+v", c)
	}
	wantRate(t, "candidate wrong", c.Wrong, 2, 3, f64(0.6667))
	wantRate(t, "candidate empty", c.Empty, 1, 2, f64(0.5)) // p3에는 후보 줄이 없다
	wantDist(t, "candidate per request", c.PerRequest, 4, 0.75, 0.5, 2)
}

func TestTiers는_후보가_없으면_보고에_없다(t *testing.T) {
	rep, _ := runFake(t, `{"id":"t1","session":"s1","prompt":"p1","expect":["a"]}`, script{"req:p1": {[]string{"a"}, 100}}, keyed{})
	if rep.Runs[0].All.Requests.Tiers != nil {
		t.Errorf("tiers %+v", rep.Runs[0].All.Requests.Tiers)
	}
}

// st-3: 앞 요청의 도구 직전이 이미 준 기억은 같은 세션의 뒤 요청에서 다시 주지 않아도 보인 것이다.
func TestHit는_같은_세션_앞_도구_직전이_준_기억을_준_것으로_센다(t *testing.T) {
	rep, _ := runFake(t, `
	 {"id":"h1","session":"s1","tool":"t1"},
	 {"id":"h2","session":"s1","prompt":"p2","expect":["a"]}`, script{"tool:t1": {[]string{"a"}, 80}}, keyed{})
	q := rep.Runs[0].All.Requests
	wantRate(t, "hit", q.Hit, 1, 1, f64(1))
	if q.HitByEarlier != 1 {
		t.Errorf("hitByEarlier %d", q.HitByEarlier)
	}
}

// tierFake is the fake path whose request steps have candidate ids (keys, by step name).
type tierFake struct {
	fake
	c deads
}

func (f tierFake) Request(s, cwd, p string) (bench.Shown, error) {
	shown, err := f.fake.Request(s, cwd, p)
	for _, k := range f.c["req:"+p] {
		shown.Candidates = append(shown.Candidates, f.idOf(k))
	}
	return shown, err
}

// runFakeTiers is runFake with the candidate ids of the request steps.
func runFakeTiers(t *testing.T, cases string, s script, c deads, k keyed) *bench.Report {
	t.Helper()
	p := prepare(t, cases)
	k.idOf = p.IDOf
	var calls []string
	f := func(db string, set *bench.Set) (bench.Env, error) {
		return bench.Env{Recaller: tierFake{fake{name: "fake", s: s, idOf: p.IDOf, calls: &calls}, c}, Finder: k, Similar: k, Close: func() error { return nil }}, nil
	}
	rep, err := bench.Run(p, f)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// 확실한 단의 적중은 앞 요청의 후보 줄 없이 잰다.
func TestTiers의_확실한_적중은_앞_요청의_후보_줄_없이_잰다(t *testing.T) {
	rep := runFakeTiers(t, `
	 {"id":"t1","session":"s1","prompt":"p1"},
	 {"id":"t2","session":"s1","prompt":"p2","expect":["a"]}`, script{
		"req:p1": {[]string{"a"}, 90},
		"req:p2": {[]string{}, 0},
	}, deads{"req:p1": {"a"}}, keyed{})
	q := rep.Runs[0].All.Requests
	wantRate(t, "hit", q.Hit, 1, 1, f64(1))
	wantRate(t, "sure hit", q.Tiers.SureHit, 0, 1, f64(0))
}
