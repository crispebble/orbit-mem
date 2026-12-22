package bench_test

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/bench"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// out is what a fake recall step shows: memory keys and characters.
type out struct {
	keys  []string
	chars int
}

// lead is the always-on title lines of a delegation bundle: their keys (listed before the keys of
// the step in the ids) and their characters (inside the characters of the step).
type lead struct {
	keys  []string
	chars int
}

// leads answers the lead of the steps, by the same names as script. The lead of a request step ("req:")
// is its session news (Shown.News): the lines of what changed in the session, put before the recall.
type leads map[string]lead

// script answers the fake steps: "start:<session>", "req:<prompt>", "tool:<tool>" ("tool:<tool>(<input>)" with an
// input), "sub:<task>".
type script map[string]out

// deads answers the Dead of the steps (keys), by the same names as script.
type deads map[string][]string

type fake struct {
	name  string
	s     script
	l     leads
	idOf  func(string) string
	calls *[]string
	d     deads
}

func (f fake) show(call string) (bench.Shown, error) {
	*f.calls = append(*f.calls, call)
	o := f.s[call]
	ids, lead := []string{}, []string{}
	ld := f.l[call]
	for _, k := range ld.keys {
		ids, lead = append(ids, f.idOf(k)), append(lead, f.idOf(k))
	}
	for _, k := range o.keys {
		ids = append(ids, f.idOf(k))
	}
	var dead []string
	var why map[string]string
	for _, k := range f.d[call] {
		dead = append(dead, f.idOf(k))
		if why == nil {
			why = map[string]string{}
		}
		why[f.idOf(k)] = bench.DeadStale
	}
	if strings.HasPrefix(call, "req:") {
		return bench.Shown{IDs: ids, Chars: o.chars, Text: strings.Repeat("x", o.chars), News: lead, NewsChars: ld.chars, Dead: dead, DeadWhy: why}, nil
	}
	return bench.Shown{IDs: ids, Chars: o.chars, Text: strings.Repeat("x", o.chars), Lead: lead, LeadChars: ld.chars, Dead: dead, DeadWhy: why}, nil
}
func (f fake) Name() string                                  { return f.name }
func (f fake) Start(s, cwd string) (bench.Shown, error)      { return f.show("start:" + s) }
func (f fake) Request(s, cwd, p string) (bench.Shown, error) { return f.show("req:" + p) }
func (f fake) Tool(s, cwd, tool, input string) (bench.Shown, error) {
	if input != "" {
		return f.show("tool:" + tool + "(" + input + ")")
	}
	return f.show("tool:" + tool)
}
func (f fake) Subagent(s, cwd, task string) (bench.Shown, error) { return f.show("sub:" + task) }

// Reset makes the fake a bench.Resetter: it keeps the call as "reset:<session>".
func (f fake) Reset(s string) error {
	*f.calls = append(*f.calls, "reset:"+s)
	return nil
}

// keyed answers Find and Similar with keys.
type keyed struct {
	idOf func(string) string
	find map[string][]string
	sim  map[string][]string // 막음 후보
	near map[string][]string // 가까운 기억
}

func (k keyed) ids(keys []string) []string {
	out := []string{}
	for _, x := range keys {
		out = append(out, k.idOf(x))
	}
	return out
}
func (k keyed) Find(cwd, q string, limit int) ([]string, error) { return k.ids(k.find[q]), nil }
func (k keyed) Similar(cwd string, d bench.Draft) (bench.SaveMeets, error) {
	return bench.SaveMeets{Block: k.ids(k.sim[d.Title]), Near: k.ids(k.near[d.Title])}, nil
}

// memories is ten fake memories with the keys a..j.
const memories = `"memories": [
 {"key":"a","kind":"fact","scope":"global","title":"memory a"},{"key":"b","kind":"fact","scope":"global","title":"memory b"},
 {"key":"c","kind":"fact","scope":"global","title":"memory c"},{"key":"d","kind":"fact","scope":"global","title":"memory d"},
 {"key":"e","kind":"fact","scope":"global","title":"memory e"},{"key":"f","kind":"fact","scope":"global","title":"memory f"},
 {"key":"g","kind":"fact","scope":"global","title":"memory g"},{"key":"h","kind":"fact","scope":"global","title":"memory h"},
 {"key":"i","kind":"fact","scope":"global","title":"memory i"},{"key":"j","kind":"fact","scope":"global","title":"memory j"}]`

func setJSON(cases string) string {
	return `{"about":"test","now":"2026-11-03T09:00:00+09:00","cwd":"/bench/app","seed":"s",` + memories + `,"cases":[` + cases + `]}`
}

// prepare reads a set of the ten memories and the cases and makes its DB.
func prepare(t *testing.T, cases string) *bench.Prepared {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	fixHome(t)
	set, err := bench.Parse([]byte(setJSON(cases)))
	if err != nil {
		t.Fatal(err)
	}
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

// runFake runs one fake recall path over the cases and gives the report and the calls it got.
func runFake(t *testing.T, cases string, s script, k keyed) (*bench.Report, *[]string) {
	t.Helper()
	return runFakeLead(t, cases, s, nil, k)
}

// runFakeLead is runFake with the lead of the steps.
func runFakeLead(t *testing.T, cases string, s script, l leads, k keyed) (*bench.Report, *[]string) {
	t.Helper()
	return runFakeDead(t, cases, s, l, nil, k)
}

// runFakeDead is runFakeLead with the Dead of the steps.
func runFakeDead(t *testing.T, cases string, s script, l leads, d deads, k keyed) (*bench.Report, *[]string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	p := prepare(t, cases)
	k.idOf = p.IDOf
	var calls []string
	f := func(db string, set *bench.Set) (bench.Env, error) {
		return bench.Env{Recaller: fake{"fake", s, l, p.IDOf, &calls, d}, Finder: k, Similar: k, Close: func() error { return nil }}, nil
	}
	rep, err := bench.Run(p, f)
	if err != nil {
		t.Fatal(err)
	}
	return rep, &calls
}

func wantRate(t *testing.T, name string, r bench.Rate, num, den int, val *float64) {
	t.Helper()
	if r.Num != num || r.Den != den {
		t.Errorf("%s = %d/%d, want %d/%d", name, r.Num, r.Den, num, den)
	}
	switch {
	case val == nil && r.Value != nil:
		t.Errorf("%s value = %v, want null", name, *r.Value)
	case val != nil && (r.Value == nil || *r.Value != *val):
		t.Errorf("%s value = %v, want %v", name, r.Value, *val)
	}
}

func wantDist(t *testing.T, name string, d bench.Dist, n int, mean, median float64, max int) {
	t.Helper()
	if d.N != n || d.Mean != mean || d.Median != median || d.Max != max {
		t.Errorf("%s = %+v, want n=%d mean=%v median=%v max=%d", name, d, n, mean, median, max)
	}
}

func f64(v float64) *float64 { return &v }
