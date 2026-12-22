package bench_test

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/bench"
	"github.com/crispebble/orbit-mem/internal/bench/paths"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// -update-golden rewrites only baseline-current.json. The legacy baseline is compared strictly and
// never rewritten over: a missing one fails, and -write-legacy-baseline writes it only when it is missing
// (to make it on purpose: the first time, or after removing it because the definition of a metric or the
// cases changed; the legacy recall code stays as it is).
var (
	updateGolden = flag.Bool("update-golden", false, "rewrite internal/bench/testdata/baseline-current.json")
	writeLegacy  = flag.Bool("write-legacy-baseline", false, "write internal/bench/testdata/baseline-legacy.json when it is missing (never over one that exists)")
)

const (
	publicSet      = "testdata/public_set.json"
	holdoutSet     = "testdata/holdout_set.json"
	baselineLegacy = "testdata/baseline-legacy.json"
	baselineNow    = "testdata/baseline-current.json"
)

// sharedMemories is how many memories the public set shares with each judging-only set: the judging-only
// sets copy the first 222 memories verbatim, and the public set adds its own after them.
const sharedMemories = 222

// checkSharedMemories fails unless the memories of a judging-only set are exactly the first sharedMemories
// of the public set. A shorter or longer copy, or one that differs in any field, fails.
func checkSharedMemories(t *testing.T, set, pub *bench.Set) {
	t.Helper()
	if len(pub.Memories) < sharedMemories {
		t.Fatalf("public set memories = %d, want at least %d", len(pub.Memories), sharedMemories)
	}
	if len(set.Memories) != sharedMemories {
		t.Errorf("memories = %d, want %d", len(set.Memories), sharedMemories)
		return
	}
	if !reflect.DeepEqual(set.Memories, pub.Memories[:sharedMemories]) {
		t.Errorf("memories differ from the first %d of the public set, want a verbatim copy", sharedMemories)
	}
}

// factory is the recall path of a name, put together as the command does.
func factory(t *testing.T, name string) bench.Factory {
	t.Helper()
	fs, err := paths.Factories([]string{name})
	if err != nil {
		t.Fatal(err)
	}
	return fs[0]
}

func TestPublicSetData(t *testing.T) {
	set, err := bench.Read(publicSet)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(set.Memories); n < 190 || n > 260 {
		t.Errorf("memories = %d, want 190..260", n)
	}
	if n := len(set.Cases); n < 150 {
		t.Errorf("cases = %d, want >= 150", n)
	}
	all := bench.CountBundles(set.Cases, bench.Partition(set), bench.PartAll)
	if all.Subagent < 20 || all.Duplicate < 20 || all.Empty < 20 {
		t.Errorf("bundles = %+v, want subagent>=20 duplicate>=20 empty>=20", all)
	}
	sessions := map[string]bool{}
	for _, c := range set.Cases {
		if c.Session != "" {
			sessions[c.Session] = true
		}
	}
	if len(sessions) < 8 {
		t.Errorf("sessions = %d, want >= 8", len(sessions))
	}
	h := bench.CountBundles(set.Cases, bench.Partition(set), bench.PartTest)
	if h.Answered < 20 || h.Empty < 10 || h.Subagent < 8 || h.Duplicate < 8 {
		t.Errorf("test bundles = %+v, want answered>=20 empty>=10 subagent>=8 duplicate>=8", h)
	}
}

// TestPublicSetData_changes에_닿은_기억을_뒤_사례가_기대하지_않는다 keeps the order dependence of Case.Changes
// out of the answers: the DB copy of a run keeps what a change did for the rest of the set, so a memory
// moved to stale or hidden by one case is gone for every case after it. A later case that expects it can
// never be answered by any recall.
func TestPublicSetData_changes에_닿은_기억을_뒤_사례가_기대하지_않는다(t *testing.T) {
	set, err := bench.Read(publicSet)
	if err != nil {
		t.Fatal(err)
	}
	moved := map[string]string{} // memory key -> id of the case that moved it
	for _, c := range set.Cases {
		for _, k := range c.Expect {
			if by, ok := moved[k]; ok {
				t.Errorf("case %s expects %s, which case %s moved to stale or hidden before it", c.ID, k, by)
			}
		}
		for _, ch := range c.Changes {
			if _, ok := moved[ch.Memory]; !ok {
				moved[ch.Memory] = c.ID
			}
		}
	}
	if len(moved) == 0 {
		t.Fatal("no case carries changes: the check would read nothing")
	}
}

// TestHoldoutSetData checks that the holdout set loads and keeps its size floors per kind. It asserts
// no measured value: the file is for one judgement, not for tuning.
func TestHoldoutSetData(t *testing.T) {
	set, err := bench.Read(holdoutSet)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := bench.Read(publicSet)
	if err != nil {
		t.Fatal(err)
	}
	checkSharedMemories(t, set, pub)
	ids := map[string]bool{}
	for _, c := range pub.Cases {
		ids[c.ID] = true
	}
	var answered, emptyHuman, nonHuman, subagent, duplicate, twice int
	perSession := map[string]int{}
	for _, c := range set.Cases {
		if ids[c.ID] {
			t.Errorf("case id %q is also in the public set", c.ID)
		}
		perSession[c.Session]++
		switch {
		case c.CaseKind() == bench.KindSubagent:
			subagent++
		case c.CaseKind() == bench.KindDuplicate:
			duplicate++
		case c.CaseOrigin() != bench.OriginUser:
			nonHuman++
		case len(c.Expect) > 0:
			answered++
		default:
			emptyHuman++
		}
	}
	if answered < 40 || emptyHuman < 25 || nonHuman < 6 || subagent < 15 || duplicate < 8 {
		t.Errorf("answered=%d emptyHuman=%d nonHuman=%d subagent=%d duplicate=%d, want >=40 >=25 >=6 >=15 >=8",
			answered, emptyHuman, nonHuman, subagent, duplicate)
	}
	if len(perSession) < 8 {
		t.Errorf("sessions = %d, want >= 8", len(perSession))
	}
	for s, n := range perSession {
		if s == "" || n < 3 || n > 8 {
			t.Errorf("session %q has %d cases, want 3..8", s, n)
		}
	}
	// A memory asked twice in one session: at least two sessions repeat an expected key.
	for s := range perSession {
		seen := map[string]int{}
		for _, c := range set.Cases {
			if c.Session != s || c.CaseKind() != bench.KindRequest {
				continue
			}
			for _, k := range c.Expect {
				seen[k]++
			}
		}
		for _, n := range seen {
			if n > 1 {
				twice++
				break
			}
		}
	}
	if twice < 2 {
		t.Errorf("sessions that ask one memory twice = %d, want >= 2", twice)
	}
}

// measure runs one recall path on a fresh copy of the public set and returns its report JSON.
func measure(t *testing.T, f bench.Factory) []byte {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	fixHome(t)
	set, err := bench.Read(publicSet)
	if err != nil {
		t.Fatal(err)
	}
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rep, err := bench.Run(p, f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// diff names the first lines that differ, with the case id (or the metric block) they sit in.
func diff(want, got []byte) string {
	w, g := strings.Split(string(want), "\n"), strings.Split(string(got), "\n")
	where := func(lines []string, i int) string {
		for ; i >= 0; i-- {
			s := strings.TrimSpace(lines[i])
			if strings.HasPrefix(s, `"id":`) {
				return "case " + strings.Trim(strings.TrimPrefix(s, `"id":`), ` ",`)
			}
			if strings.HasPrefix(s, `"train":`) || strings.HasPrefix(s, `"test":`) || strings.HasPrefix(s, `"all":`) {
				return "metrics " + strings.Trim(strings.SplitN(s, ":", 2)[0], `"`)
			}
		}
		return "header"
	}
	var out []string
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a == b {
			continue
		}
		if len(out) == 8 {
			out = append(out, "...")
			break
		}
		out = append(out, fmt.Sprintf("line %d (%s): baseline %s, now %s", i+1, where(w, min(i, len(w)-1)), strings.TrimSpace(a), strings.TrimSpace(b)))
	}
	return strings.Join(out, "\n")
}

func TestPublicSet(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		if err := checkLegacy(baselineLegacy, measure(t, factory(t, paths.Legacy)), *writeLegacy); err != nil {
			t.Error(err)
		}
	})
	t.Run("current", func(t *testing.T) {
		got := measure(t, factory(t, paths.Current))
		if *updateGolden {
			if err := os.MkdirAll(filepath.Dir(baselineNow), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(baselineNow, got, 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		want, err := os.ReadFile(baselineNow)
		if err != nil {
			t.Fatalf("%v (create it with: go test ./internal/bench -run TestPublicSet -update-golden)", err)
		}
		if string(want) != string(got) {
			t.Errorf("the current recall differs from %s:\n%s\n"+
				"If this follows merging 1-3 and 1-4, re-measure with `go test ./internal/bench -run TestPublicSet -update-golden` and record the difference in the issue.",
				baselineNow, diff(want, got))
		}
	})
}

// checkLegacy compares the legacy report with its baseline. A missing baseline is a failure unless
// write is set; then it is written. write never touches a baseline that exists.
func checkLegacy(path string, got []byte, write bool) error {
	want, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err) && write:
		if err := os.WriteFile(path, got, 0o644); err != nil {
			return err
		}
		return nil
	case os.IsNotExist(err):
		return fmt.Errorf("%s is missing: the legacy baseline is made once, on purpose, with "+
			"go test ./internal/bench -run 'TestPublicSet$/legacy' -write-legacy-baseline", path)
	case err != nil:
		return err
	case write:
		return fmt.Errorf("-write-legacy-baseline does not rewrite %s: the frozen copy must not move", path)
	case string(want) != string(got):
		return fmt.Errorf("the legacy recall differs from %s (the frozen copy must not move):\n%s", path, diff(want, got))
	}
	return nil
}
