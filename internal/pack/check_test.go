package pack

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// record is a memory DB with the tool events a search check reads.
type record struct {
	t     *testing.T
	store *memory.Store
	now   int64
}

func newRecord(t *testing.T) *record {
	t.Helper()
	testtier.Heavy(t, "file SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r := &record{t: t, store: s, now: time.Now().Add(-48 * time.Hour).UnixMilli()}
	s.Now = func() time.Time { return time.UnixMilli(r.now) }
	return r
}

func (r *record) save(title, scope string) memory.Memory {
	r.t.Helper()
	r.now += 1000
	m, err := r.store.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Scope: scope,
		Source: memory.Source{Kind: memory.SourceSession}})
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

func (r *record) global(title string) memory.Memory { return r.save(title, memory.ScopeGlobal) }

func (r *record) event(kind, session, project string, data map[string]any) {
	r.t.Helper()
	if err := r.store.RecordEvent(memory.Event{Kind: kind, Session: session, Scope: project, At: r.now}, data); err != nil {
		r.t.Fatal(err)
	}
}

func (r *record) found(session, query string, ids ...string) {
	r.event("tool.memory_find", session, "", map[string]any{"ok": true, "query": query, "ids": ids, "results": len(ids)})
}

func (r *record) read(session string, ids ...string) {
	r.event("tool.memory_get", session, "", map[string]any{"ok": true, "ids": ids, "results": len(ids)})
}

// wait moves the clock of the events that follow.
func (r *record) wait(d time.Duration) { r.now += d.Milliseconds() }

func (r *record) check(mean memory.MeaningFunc) CheckResult {
	r.t.Helper()
	got, err := Check(r.store, mean)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// crowdOut gives a meaning under which the given memories outrank every other one, for the phrases bad says so.
func crowdOut(bad func([]string) bool, over []memory.Memory) memory.MeaningFunc {
	return func(phrases []string) *memory.Meaning {
		if !bad(phrases) {
			return nil
		}
		scores := map[string]memory.MeaningScore{}
		for _, m := range over {
			scores[m.ID] = memory.MeaningScore{Value: 100, TextKey: memory.MeaningTextKey(m)}
		}
		return &memory.Meaning{Scores: scores, Keyword: 4, Sure: 10, Candidate: 8}
	}
}

func marked(phrases []string) bool { return strings.Contains(strings.Join(phrases, " "), "나쁨") }

func (r *record) distractors() []memory.Memory {
	var out []memory.Memory
	for i := range checkTop {
		out = append(out, r.global(fmt.Sprintf("무관한 글 %c", 'A'+i)))
	}
	return out
}

// searches records n searches that each led to a read of m, the first bad of them marked for crowdOut.
func (r *record) searches(n, bad int, m memory.Memory) {
	for i := range n {
		query := fmt.Sprintf("계약 %d", i)
		if i < bad {
			query += " 나쁨"
		}
		session := fmt.Sprintf("s%d", i)
		r.found(session, query, m.ID)
		r.read(session, m.ID)
		r.wait(time.Second)
	}
}

func TestCheck_이어지는_읽기만_센다(t *testing.T) {
	find := func(ok bool, session, query string, ids ...string) func(*record, string) {
		return func(r *record, _ string) {
			r.event("tool.memory_find", session, "", map[string]any{"ok": ok, "query": query, "ids": ids})
		}
	}
	found := func(session string) func(*record, string) {
		return func(r *record, id string) { r.found(session, "계약", id) }
	}
	read := func(session string) func(*record, string) {
		return func(r *record, id string) { r.read(session, id) }
	}
	wait := func(d time.Duration) func(*record, string) { return func(r *record, _ string) { r.wait(d) } }
	tool := func(name, session string) func(*record, string) {
		return func(r *record, _ string) { r.event("tool."+name, session, "", map[string]any{"ok": true}) }
	}
	type steps = []func(*record, string)
	for name, c := range map[string]struct {
		steps steps
		want  int
	}{
		"찾은 뒤 읽음":                 {steps{found("s"), read("s")}, 1},
		"10분째에 읽음":                {steps{found("s"), wait(10 * time.Minute), read("s")}, 1},
		"10분이 지나 읽음":              {steps{found("s"), wait(10*time.Minute + time.Millisecond), read("s")}, 0},
		"찾기 전에 읽음":                {steps{read("s"), found("s")}, 0},
		"다른 세션에서 읽음":              {steps{found("s"), read("다른")}, 0},
		"세션이 빈 사건":                {steps{found(""), read("")}, 0},
		"호스트가 세션을 주지 않음":          {steps{found("run-1"), read("run-1")}, 0},
		"하위 에이전트가 찾고 본체가 읽음":      {steps{found("s/agent"), read("s")}, 1},
		"두 검색이 낸 id는 마지막 검색에 잇는다": {steps{found("s"), func(r *record, id string) { r.found("s", "갱신", id) }, read("s")}, 1},
		"결과에 없던 id를 읽음":           {steps{find(true, "s", "계약", "m-other"), read("s")}, 0},
		"실패한 찾기": {steps{func(r *record, id string) {
			r.event("tool.memory_find", "s", "", map[string]any{"ok": false, "query": "계약", "ids": []string{id}})
		}, read("s")}, 0},
		"실패한 읽기": {steps{found("s"), func(r *record, id string) {
			r.event("tool.memory_get", "s", "", map[string]any{"ok": false, "ids": []string{id}})
		}}, 0},
		"정리 에이전트의 찾기":    {steps{tool("memory_learn_material", "s"), found("s"), read("s"), tool("memory_learn_done", "s")}, 0},
		"정리가 끝난 뒤의 찾기":   {steps{tool("memory_learn_material", "s"), tool("memory_learn_done", "s"), found("s"), read("s")}, 1},
		"찾는 말이 없는 목록 보기": {steps{func(r *record, id string) { r.found("s", "  ", id) }, read("s")}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRecord(t)
			m := r.global("계약")
			for _, step := range c.steps {
				step(r, m.ID)
			}
			if got := r.check(nil); got.Searches != c.want {
				t.Fatalf("잰 검색 %d, want %d", got.Searches, c.want)
			}
		})
	}
}

func TestCheck_지금_현재값인_읽은_기억만_정답이다(t *testing.T) {
	r := newRecord(t)
	replaced, removed, gone, kept := r.global("계약 옛값"), r.global("계약 치움"), r.global("계약 삭제"), r.global("계약 남음")
	for i, ids := range [][]string{{replaced.ID}, {removed.ID}, {gone.ID}, {gone.ID, kept.ID}} {
		session := fmt.Sprint(i)
		r.found(session, "계약", ids...)
		r.read(session, ids...)
	}
	if _, err := r.store.Save(memory.SaveInput{Kind: memory.KindFact, Title: "새 값", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession}, Supersedes: []string{replaced.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.SetState(removed.ID, memory.StateRemoved, "시험"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Forget(memory.ForgetInput{IDs: []string{gone.ID}}); err != nil {
		t.Fatal(err)
	}
	if got := r.check(nil); got.Searches != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestCheck_같은_세션의_같은_검색은_한_번이다(t *testing.T) {
	r := newRecord(t)
	m := r.global("계약 갱신")
	for _, s := range []struct{ session, query string }{
		{"a", "계약"}, {"a", "계약"}, {"a", " 계약 "}, {"a", "갱신"}, {"b", "계약"},
	} {
		r.found(s.session, s.query, m.ID)
		r.read(s.session, m.ID)
	}
	if got := r.check(nil); got.Searches != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestCheck_30건보다_적으면_재지_않는다(t *testing.T) {
	for n, skipped := range map[int]bool{checkMin - 1: true, checkMin: false} {
		r := newRecord(t)
		r.searches(n, 0, r.global("계약"))
		asked := 0
		got := r.check(func([]string) *memory.Meaning { asked++; return nil })
		want := CheckResult{Searches: n, Skipped: skipped}
		if !skipped {
			want.Without, want.With = n, n
		}
		if got != want || (asked == 0) != skipped {
			t.Fatalf("%d건: %+v(부름 %d), want %+v", n, got, asked, want)
		}
	}
}

func TestCheck_10퍼센트포인트_넘게_나빠지면_Worse다(t *testing.T) {
	for bad, worse := range map[int]bool{4: false, 5: true} {
		r := newRecord(t)
		m := r.global("계약")
		over := r.distractors()
		r.searches(40, bad, m)
		want := CheckResult{Searches: 40, Without: 40, With: 40 - bad, Worse: worse}
		if got := r.check(crowdOut(marked, over)); got != want {
			t.Fatalf("%+v, want %+v", got, want)
		}
	}
}

func TestCheck_뜻_점수가_없으면_둘이_같다(t *testing.T) {
	r := newRecord(t)
	r.searches(checkMin, 0, r.global("계약"))
	for name, mean := range map[string]memory.MeaningFunc{"nil 함수": nil, "nil 결과": func([]string) *memory.Meaning { return nil }} {
		if got := r.check(mean); got.Without != got.With || got.With != checkMin || got.Worse {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func TestCheck_queries가_있는_기록은_모든_표현으로_찾는다(t *testing.T) {
	r := newRecord(t)
	m := r.global("계약 갱신")
	for i := range checkMin {
		session := fmt.Sprint(i)
		query := ""
		if i%2 == 0 {
			query = "없는말"
		}
		r.event("tool.memory_find", session, "", map[string]any{"ok": true, "query": query, "queries": []string{"갱신", "contract"}, "ids": []string{m.ID}})
		r.read(session, m.ID)
	}
	seen := map[string]bool{}
	got := r.check(func(p []string) *memory.Meaning { seen[strings.Join(p, "|")] = true; return nil })
	if got.Without != checkMin || got.With != checkMin {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{"갱신|contract", "없는말|갱신|contract"} {
		if !seen[want] {
			t.Fatalf("%v에 %q가 없다", seen, want)
		}
	}
}

func TestCheck_최근_300건만_잰다(t *testing.T) {
	r := newRecord(t)
	m := r.global("계약")
	// 앞의 10건에만 표지를 붙인다. 뒤의 것 가운데 현재값을 읽지 않은 검색은 300건에 들지 않는다.
	r.searches(checkMax+10, 10, m)
	r.found("없는 기억", "계약 지움", "m-gone")
	r.read("없는 기억", "m-gone")
	var asked []string
	got := r.check(func(p []string) *memory.Meaning { asked = append(asked, p[0]); return nil })
	if got.Searches != checkMax || got.Without != checkMax {
		t.Fatalf("%+v", got)
	}
	if slices.ContainsFunc(asked, func(q string) bool { return marked([]string{q}) }) {
		t.Fatalf("오래된 검색을 쟀다: %d번", len(asked))
	}
}

func TestCheck_기록한_범위로_찾는다(t *testing.T) {
	const here, there = "project:github.com/a/here", "project:github.com/a/there"
	// 같은 말을 가진 더 새로운 기억 8개가 다른 저장소에 있으면, 모든 곳을 찾을 때는 8위 밖으로 밀린다.
	for name, c := range map[string]struct {
		project, scope string
		answer         func(*record) memory.Memory
		want           int
	}{
		"그 폴더":        {here, "", func(r *record) memory.Memory { return r.global("계약 9") }, 1},
		"all":         {here, "all", func(r *record) memory.Memory { return r.global("계약 9") }, 0},
		"global":      {"", "global", func(r *record) memory.Memory { return r.global("계약 9") }, 1},
		"폴더가 없는 사건":   {"", "", func(r *record) memory.Memory { return r.global("계약 9") }, 0},
		"그 폴더 기억이 정답": {here, "here", func(r *record) memory.Memory { return r.save("계약 9", here) }, 1},
		// 사건의 폴더만으로는 보이지 않는 기억(제품 지도가 필요한 제품 기억 등)을 읽었으면 모든 곳에서 찾는다.
		"그 폴더에서 안 보이는 정답": {here, "", func(r *record) memory.Memory { return r.save("계약 갱신 절차", there) }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRecord(t)
			m := c.answer(r)
			if name != "그 폴더에서 안 보이는 정답" {
				for i := range checkTop {
					r.save(fmt.Sprintf("계약 %d", i), there)
				}
			}
			for i := range checkMin {
				session := fmt.Sprint(i)
				r.event("tool.memory_find", session, c.project, map[string]any{"ok": true, "query": "계약", "scope": c.scope, "ids": []string{m.ID}})
				r.read(session, m.ID)
			}
			if got := r.check(nil); got.Searches != checkMin || got.Without != c.want*checkMin {
				t.Fatalf("%+v", got)
			}
		})
	}
}
