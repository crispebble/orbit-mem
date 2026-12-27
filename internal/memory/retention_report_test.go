package memory_test

// 하루 합계로 바꾼 앞뒤로 metrics.Compute의 숫자가 같은지 본다. metrics가 memory를 쓰므로 바깥 시험 패키지에 둔다.

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/metrics"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const injectCount = `SELECT COUNT(*) FROM events WHERE kind IN ('inject.session_start','inject.prompt','inject.tool','inject.subagent')`

// recorded is a store holding some months of events of several kinds, told and past the 7 days.
type recorded struct {
	*memory.Store
	path string
	now  time.Time
}

func openAt(t *testing.T, path string, now *time.Time) *memory.Store {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return *now }
	t.Cleanup(func() { s.Close() })
	return s
}

func newRecorded(t *testing.T) *recorded {
	t.Helper()
	r := &recorded{path: filepath.Join(t.TempDir(), "memory.db"), now: time.Date(2026, 6, 20, 12, 0, 0, 0, time.Local)}
	r.Store = openAt(t, r.path, &r.now)
	end := r.now
	rnd := rand.New(rand.NewSource(1))
	rec := func(daysAgo int, kind, host, session string, data any) {
		r.now = end.AddDate(0, 0, -daysAgo)
		if err := r.RecordEvent(memory.Event{Kind: kind, Host: host, Session: session}, data); err != nil {
			t.Fatal(err)
		}
	}
	hosts := []string{"claude", "codex"}
	for _, day := range []int{0, 1, 29, 30, 31, 32, 45, 46, 60, 100} {
		for i := range 40 {
			host := hosts[i%2]
			ids := []string{"m-a", "m-b"}[:rnd.Intn(3)]
			chars := rnd.Intn(4000)
			switch i % 5 {
			case 0:
				session := fmt.Sprintf("s-%d-%d", day, i%15) // 같은 날 다시 시작한 세션이 섞인다
				rec(day, memory.EventInjectSessionStart, host, session, map[string]any{"memoryIds": ids, "chars": chars, "titleOnly": rnd.Intn(5), "omitted": rnd.Intn(9)})
			case 1:
				rec(day, memory.EventInjectSessionStart, host, []string{"", "over-days"}[i%2], map[string]any{"memoryIds": ids, "chars": chars})
			case 2:
				rec(day, memory.EventInjectPrompt, host, "s", map[string]any{"memoryIds": ids, "chars": chars})
			case 3:
				rec(day, memory.EventInjectTool, host, "s", map[string]any{"memoryIds": ids, "chars": chars})
			case 4:
				rec(day, memory.EventInjectSubagent, host, "s/agent", map[string]any{"memoryIds": ids, "chars": chars})
			}
		}
		rec(day, "tool.memory_find", "claude", "s", map[string]any{"ok": true, "results": day % 2, "query": "q"})
		rec(day, memory.EventCorrection, "claude", "s", map[string]any{"memoryId": "m-a", "injected": "yes"})
	}
	// 값이 모자라거나 깨진 옛 줄도 같은 뜻으로 센다.
	for _, raw := range []string{`{}`, `{"chars":"x","memoryIds":["m-a"]}`, `not json`, `{"memoryIds":null,"chars":7}`} {
		for _, kind := range []string{memory.EventInjectSessionStart, memory.EventInjectPrompt} {
			at := end.AddDate(0, 0, -46)
			if _, err := r.DB().Exec(`INSERT INTO events(at,day,kind,host,session,data) VALUES(?,?,?,'claude','odd',?)`, at.UnixMilli(), memory.Day(at), kind, raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	r.now = end
	if err := r.SetMeta(memory.MetaRetention, `{"inject":{"released":true}}`); err != nil {
		t.Fatal(err)
	}
	return r
}

// reports are the reports of several ranges, as JSON.
func (r *recorded) reports(t *testing.T) map[string]string {
	t.Helper()
	day := func(ago int) string { return memory.Day(r.now.AddDate(0, 0, -ago)) }
	out := map[string]string{}
	for _, span := range [][2]int{{0, 0}, {6, 0}, {29, 0}, {45, 45}, {46, 45}, {46, 31}, {31, 29}, {60, 32}, {100, 100}, {200, 0}} {
		rep, err := metrics.Compute(r.Store, day(span[0]), day(span[1]))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(rep)
		out[fmt.Sprint(span)] = string(b)
	}
	return out
}

func (r *recorded) same(t *testing.T, when string, want map[string]string) {
	t.Helper()
	for span, got := range r.reports(t) {
		if got != want[span] {
			t.Errorf("%s, %s:\n전 %s\n뒤 %s", when, span, want[span], got)
		}
	}
}

func (r *recorded) rows(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := r.DB().QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var month = memory.TidyOptions{HistoryDays: 30}

const oldRows = 6*40 + 8 // 30일이 지난 여섯 날(31, 32, 45, 46, 60, 100일 전)

func TestRetention_하루_합계로_바꿔도_통계가_같다(t *testing.T) {
	r := newRecorded(t)
	memory.SetRetentionPace(t, 7, nil) // 하루에 합계 줄이 여럿 생긴다
	want := r.reports(t)
	all := r.rows(t, injectCount)
	if got := r.Tidy(month); len(got.Errors) != 0 || got.Totaled != oldRows {
		t.Fatalf("정리 = %+v", got)
	}
	if n := r.rows(t, injectCount); n != all-oldRows {
		t.Fatalf("남은 줄 = %d", n)
	}
	r.same(t, "한 번 정리", want)
	totals := r.rows(t, `SELECT COUNT(*) FROM events WHERE kind='day.inject'`)
	if got := r.Tidy(month); got.Totaled != 0 || r.rows(t, `SELECT COUNT(*) FROM events WHERE kind='day.inject'`) != totals {
		t.Fatalf("두 번째 정리가 다시 바꿨다: %+v", got)
	}
	r.same(t, "두 번 정리", want)

	// 도구·서브에이전트의 수와 글자는 통계에 나오지 않지만 합계에 남는다.
	var tools, subagents int
	evs, err := r.Events(memory.EventFilter{ToDay: "9999-12-31", KindPrefix: memory.EventDayInject})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		var d memory.InjectTotals
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		tools, subagents = tools+d.Tools, subagents+d.Subagents
		if e.Host == "" || e.Session != "" {
			t.Fatalf("합계 줄 = %+v", e)
		}
	}
	if tools != 48 || subagents != 48 {
		t.Fatalf("도구 %d, 서브에이전트 %d", tools, subagents)
	}
}

func TestRetention_정리가_배치_사이에서_끊겨도_통계가_같다(t *testing.T) {
	r := newRecorded(t)
	want := r.reports(t)
	total := 0
	for i := 0; ; i++ {
		batches := 0
		memory.SetRetentionPace(t, 30, func() bool { batches++; return batches == 2 })
		got := r.Tidy(month)
		total += got.Totaled
		r.same(t, fmt.Sprintf("%d번째로 끊긴 뒤", i+1), want)
		if got.Totaled == 0 {
			break
		}
		if got.Totaled >= oldRows {
			t.Fatal("끊기지 않았다")
		}
	}
	if total != oldRows {
		t.Fatalf("모두 %d줄을 바꿨다", total)
	}
}

func TestRetention_정리_둘이_함께_돌아도_통계가_같다(t *testing.T) {
	r := newRecorded(t)
	want := r.reports(t)
	// 배치 사이에 쉬어 다른 쪽이 끼어들게 한다. 쉬지 않으면 먼저 잠금을 얻은 쪽이 혼자 끝낸다.
	memory.SetRetentionPace(t, 10, func() bool { time.Sleep(50 * time.Millisecond); return false })
	other := openAt(t, r.path, &r.now)
	var wg sync.WaitGroup
	totals := make([]int, 2)
	for i, s := range []*memory.Store{r.Store, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := s.Tidy(month)
			if len(got.Errors) != 0 {
				t.Errorf("errors = %v", got.Errors)
			}
			totals[i] = got.Totaled
		}()
	}
	wg.Wait()
	if totals[0]+totals[1] != oldRows || totals[0] == 0 || totals[1] == 0 {
		t.Fatalf("바꾼 것 = %v", totals)
	}
	r.same(t, "둘이 돈 뒤", want)
}

// 지표를 켠 기간이 있으면 그 기간의 집계(Tracking)도 그대로다.
func TestRetention_지표를_켠_기간의_집계도_같다(t *testing.T) {
	r := newRecorded(t)
	memory.SetRetentionPace(t, 7, nil)
	r.Metrics = func() bool { return true }
	from, to := r.now.AddDate(0, 0, -50), r.now.AddDate(0, 0, -40)
	if err := r.SetMeta("metrics.periods", fmt.Sprintf(`[{"from":%d,"to":%d},{"from":%d}]`, from.UnixMilli(), to.UnixMilli(), r.now.AddDate(0, 0, -5).UnixMilli())); err != nil {
		t.Fatal(err)
	}
	want := r.reports(t)
	if got := r.Tidy(month); len(got.Errors) != 0 || got.Totaled != oldRows-2*40-8 {
		t.Fatalf("정리 = %+v", got)
	}
	r.same(t, "정리한 뒤", want)
}
