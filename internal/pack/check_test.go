package pack

import (
	"errors"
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
	got, err := Check(r.store, mean, false)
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

// applied is a meaning that scores the given memories in every search.
func applied(over ...memory.Memory) memory.MeaningFunc {
	return crowdOut(func([]string) bool { return true }, over)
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
	const here = "project:github.com/a/here"
	in := func(session, folder string) func(*record, string) {
		return func(r *record, id string) {
			r.event("tool.memory_find", session, folder, map[string]any{"ok": true, "query": "계약", "ids": []string{id}})
		}
	}
	readIn := func(session, folder string) func(*record, string) {
		return func(r *record, id string) {
			r.event("tool.memory_get", session, folder, map[string]any{"ok": true, "ids": []string{id}})
		}
	}
	learn := func(r *record, _ string) { r.event("tool.memory_learn_material", "", here, map[string]any{"ok": true}) }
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
		"세션 없이 같은 폴더에서 읽음":        {steps{in("", here), readIn("", here)}, 1},
		"세션 없이 다른 폴더에서 읽음":        {steps{in("", here), readIn("", "path:/a/there")}, 0},
		"세션이 있는 찾기를 세션 없이 읽음":     {steps{in("s", here), readIn("", here)}, 0},
		"폴더와 이름이 같은 세션":           {steps{in("", here), read(here)}, 0},
		"세션 없는 정리의 찾기":            {steps{learn, in("", here), readIn("", here)}, 0},
		"서버가 지어낸 세션":              {steps{found("run-1"), read("run-1")}, 1},
		"서버가 지어낸 다른 세션":           {steps{found("run-1"), read("run-2")}, 0},
		"하위 에이전트가 찾고 본체가 읽음":      {steps{found("s/agent"), read("s")}, 1},
		"두 검색이 낸 id는 마지막 검색에 잇는다": {steps{found("s"), func(r *record, id string) { r.found("s", "갱신", id) }, read("s")}, 1},
		"결과에 없던 id를 읽음":           {steps{find(true, "s", "계약", "m-other"), read("s")}, 0},
		"실패한 찾기": {steps{func(r *record, id string) {
			r.event("tool.memory_find", "s", "", map[string]any{"ok": false, "query": "계약", "ids": []string{id}})
		}, read("s")}, 0},
		"실패한 읽기": {steps{found("s"), func(r *record, id string) {
			r.event("tool.memory_get", "s", "", map[string]any{"ok": false, "ids": []string{id}})
		}}, 0},
		"정리 에이전트의 찾기":                {steps{tool("memory_learn_material", "s"), found("s"), read("s"), tool("memory_learn_done", "s")}, 0},
		"정리가 끝난 뒤의 찾기":               {steps{tool("memory_learn_material", "s"), tool("memory_learn_done", "s"), found("s"), read("s")}, 1},
		"찾는 말이 없는 목록 보기":             {steps{func(r *record, id string) { r.found("s", "  ", id) }, read("s")}, 0},
		"목록 보기 뒤의 읽기는 앞선 검색의 것이 아니다": {steps{found("s"), func(r *record, id string) { r.found("s", "", id) }, read("s")}, 0},
		"태그로 거른 검색": {steps{func(r *record, id string) {
			r.event("tool.memory_find", "s", "", map[string]any{"ok": true, "query": "계약", "tags": 1, "ids": []string{id}})
		}, read("s")}, 0},
		"태그로 거른 검색 뒤의 읽기는 앞선 검색의 것이 아니다": {steps{found("s"), func(r *record, id string) {
			r.event("tool.memory_find", "s", "", map[string]any{"ok": true, "query": "갱신", "tags": 2, "ids": []string{id}})
		}, read("s")}, 0},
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
	m := r.global("계약 갱신 contract")
	for _, s := range []struct{ session, query, scope, folder string }{
		{"a", "계약", "", ""}, {"a", "계약", "", ""}, {"a", " 계약 ", "", ""},
		{"a", "갱신", "", ""},
		{"b", "계약", "", ""},
		{"a", "Contract", "", ""}, {"a", "contract", "", ""},
		{"a", "계약", "all", ""},
		{"a", "계약", "", "project:github.com/a/here"},
	} {
		r.event("tool.memory_find", s.session, s.folder, map[string]any{"ok": true, "query": s.query, "scope": s.scope, "ids": []string{m.ID}})
		r.read(s.session, m.ID)
	}
	if got := r.check(nil); got.Searches != 6 {
		t.Fatalf("%+v", got)
	}
}

func TestCheck_되풀이한_검색은_마지막_시각으로_최근을_가린다(t *testing.T) {
	r := newRecord(t)
	m := r.global("계약")
	again := func() {
		r.found("되풀이", "계약 나쁨", m.ID)
		r.read("되풀이", m.ID)
		r.wait(time.Second)
	}
	again()
	r.searches(checkMax, 0, m)
	again()
	seen := false
	r.check(func(p []string) *memory.Meaning { seen = seen || marked(p); return applied(m)(p) })
	if !seen {
		t.Fatal("마지막에 되풀이한 검색을 재지 않았다")
	}
}

func TestCheck_유의어로만_맞는_정답도_찾는다(t *testing.T) {
	r := newRecord(t)
	m := r.global("deploy")
	for i := range checkMin {
		session := fmt.Sprint(i)
		r.found(session, "배포", m.ID)
		r.read(session, m.ID)
	}
	if got := r.check(nil); got.Without != checkMin {
		t.Fatalf("%+v", got)
	}
}

func TestCheck_현재값이_아닌_기억은_8위_안을_차지하지_않는다(t *testing.T) {
	r := newRecord(t)
	m := r.global("계약 9")
	for i := range checkTop {
		r.now += 1000
		if _, err := r.store.Save(memory.SaveInput{Kind: memory.KindFact, Title: fmt.Sprintf("계약 %d", i), Scope: memory.ScopeGlobal,
			Retention: "volatile", TTLDays: 1, Source: memory.Source{Kind: memory.SourceSession}}); err != nil {
			t.Fatal(err)
		}
	}
	r.wait(72 * time.Hour) // 임시 기억 8개가 만료된다
	for i := range checkMin {
		session := fmt.Sprint(i)
		r.found(session, "계약", m.ID)
		r.read(session, m.ID)
	}
	if got := r.check(nil); got.Without != checkMin {
		t.Fatalf("%+v", got)
	}
}

func TestCheck_30건보다_적으면_재지_않는다(t *testing.T) {
	for n, skipped := range map[int]bool{checkMin - 1: true, checkMin: false} {
		r := newRecord(t)
		m := r.global("계약")
		r.searches(n, 0, m)
		asked := 0
		got := r.check(func(p []string) *memory.Meaning { asked++; return applied(m)(p) })
		want := CheckResult{Searches: n, Skipped: skipped}
		if !skipped {
			want.Without, want.With, want.Scored = n, n, n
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
		want := CheckResult{Searches: 40, Without: 40, With: 40 - bad, Scored: bad, Worse: worse}
		if got := r.check(crowdOut(marked, over)); got != want {
			t.Fatalf("%+v, want %+v", got, want)
		}
	}
}

func TestCheck_뜻_점수_함수가_없으면_둘이_같다(t *testing.T) {
	r := newRecord(t)
	r.searches(checkMin, 0, r.global("계약"))
	if got, want := r.check(nil), (CheckResult{Searches: checkMin, Without: checkMin, With: checkMin}); got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
}

func TestCheck_한_번도_적용되지_않은_뜻_점수는_오류다(t *testing.T) {
	r := newRecord(t)
	m := r.global("계약")
	r.searches(checkMin, 0, m)
	for name, meaning := range map[string]*memory.Meaning{
		"nil":   nil,
		"점수 없음": {Keyword: 4, Sure: 10, Candidate: 8},
		"글이 바뀐 벡터": {Scores: map[string]memory.MeaningScore{m.ID: {Value: 100, TextKey: "옛 글"}},
			Keyword: 4, Sure: 10, Candidate: 8},
		"쓸 수 없는 수": {Scores: map[string]memory.MeaningScore{m.ID: {Value: 100, TextKey: memory.MeaningTextKey(m)}}},
	} {
		got, err := Check(r.store, func([]string) *memory.Meaning { return meaning }, false)
		if !errors.Is(err, ErrNotApplied) || got != (CheckResult{}) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestCheck_재지_않을_때는_적용되지_않아도_오류가_아니다(t *testing.T) {
	r := newRecord(t)
	r.searches(checkMin-1, 0, r.global("계약"))
	if got := r.check(func([]string) *memory.Meaning { return nil }); !got.Skipped {
		t.Fatalf("%+v", got)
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
	got := r.check(func(p []string) *memory.Meaning { seen[strings.Join(p, "|")] = true; return applied(m)(p) })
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
	got := r.check(func(p []string) *memory.Meaning { asked = append(asked, p[0]); return applied(m)(p) })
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

func TestCheck_조사_떼기_설정을_memory_find처럼_따른다(t *testing.T) {
	r := newRecord(t)
	m := r.global("값")
	for i := range checkTop {
		r.global(fmt.Sprintf("값을 %d", i))
	}
	for i := range checkMin {
		session := fmt.Sprint(i)
		// 앞의 절반은 query로, 나머지는 queries로 묻는다.
		data := map[string]any{"ok": true, "query": "값을", "ids": []string{m.ID}}
		if i >= checkMin/2 {
			data["query"], data["queries"] = "", []string{"값을"}
		}
		r.event("tool.memory_find", session, "", data)
		r.read(session, m.ID)
	}
	for strip, want := range map[bool]int{false: 0, true: checkMin} {
		got, err := Check(r.store, nil, strip)
		if err != nil || got.Without != want || got.With != want {
			t.Errorf("조사 떼기 %v: %+v %v, want %d", strip, got, err, want)
		}
	}
}

// 폴더로 이으면 몇 달 사이의 같은 질의가 한 건이 된다. 정답은 마지막으로 찾은 뒤에 읽은 것뿐이다.
func TestCheck_되풀이한_검색의_정답은_마지막에_찾은_뒤의_읽기다(t *testing.T) {
	const folder = "project:github.com/a/here"
	for name, session := range map[string]string{"폴더": "", "세션": "s"} {
		t.Run(name, func(t *testing.T) {
			r := newRecord(t)
			a, b, c := r.global("계약 가"), r.global("계약 나"), r.global("계약 다")
			find := func(ids ...string) {
				r.event("tool.memory_find", session, folder, map[string]any{"ok": true, "query": "계약", "ids": ids})
			}
			get := func(id string) {
				r.event("tool.memory_get", session, folder, map[string]any{"ok": true, "ids": []string{id}})
				r.wait(time.Second)
			}
			reads := func(want ...string) {
				t.Helper()
				past, err := pastSearches(r.store)
				var got []string
				for _, p := range past {
					got = append(got, p.read...)
				}
				if err != nil || len(past) > 1 || !slices.Equal(got, want) {
					t.Errorf("정답 %v, want %v (%d건, %v)", got, want, len(past), err)
				}
			}
			find(a.ID, b.ID, c.ID)
			get(a.ID)
			reads(a.ID)
			r.wait(time.Minute)
			find(b.ID, c.ID)
			get(a.ID) // 앞에서 찾은 것이 낸 id다
			get(b.ID)
			get(c.ID)
			reads(b.ID, c.ID)
		})
	}
}
