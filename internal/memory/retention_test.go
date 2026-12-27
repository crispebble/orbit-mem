package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// MetaRetention is metaRetention for the tests outside the package.
const MetaRetention = metaRetention

var keepMonth = TidyOptions{HistoryDays: 30, SnapshotKeep: 3}

// SetRetentionPace makes the batches small and takes the pause out, for a test. stop, when given, is asked after
// each batch and ends the tidy as a killed process would.
func SetRetentionPace(t testing.TB, rows int, stop func() bool) {
	oldRows, oldBetween := retentionBatch, betweenBatches
	t.Cleanup(func() { retentionBatch, betweenBatches = oldRows, oldBetween })
	retentionBatch = rows
	betweenBatches = func() bool { return stop == nil || !stop() }
}

// TellRetention tells every kind that waits on three days and leaves the clock 7 days after the first telling, so
// the next tidy removes. set moves the clock.
func TellRetention(t testing.TB, s *Store, set func(time.Time)) {
	t.Helper()
	start := s.Now()
	for d := range 3 {
		set(start.AddDate(0, 0, d))
		if err := s.RetentionTold([]string{RetainInject, RetainMarks, RetainSnapshots}); err != nil {
			t.Fatal(err)
		}
	}
	set(start.AddDate(0, 0, 7))
}

func rowsOf(t testing.TB, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const injectRows = `SELECT COUNT(*) FROM events WHERE kind IN ('inject.session_start','inject.prompt','inject.tool','inject.subagent')`

// injectAt records one prompt injection of session days ago.
func injectAt(t testing.TB, s *Store, c *clock, daysAgo int, session string) {
	t.Helper()
	now := c.t
	c.t = now.AddDate(0, 0, -daysAgo)
	if err := s.RecordEvent(Event{Kind: EventInjectPrompt, Host: "claude", Session: session}, map[string]any{"memoryIds": []string{"m-a"}, "chars": 10}); err != nil {
		t.Fatal(err)
	}
	c.t = now
}

func tidyOK(t testing.TB, s *Store, o TidyOptions) TidyResult {
	t.Helper()
	r := s.Tidy(o)
	if len(r.Errors) != 0 {
		t.Fatalf("errors = %v", r.Errors)
	}
	return r
}

func statusOf(t testing.TB, s *Store, kind string) RetentionStatus {
	t.Helper()
	all, err := s.Retention(30, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range all {
		if st.Kind == kind {
			return st
		}
	}
	t.Fatalf("%s가 없다: %+v", kind, all)
	return RetentionStatus{}
}

func toTell(t testing.TB, s *Store) string {
	t.Helper()
	sts, err := s.RetentionToTell(30, 3)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, st := range sts {
		out = append(out, fmt.Sprintf("%s %d %s", st.Kind, st.Waiting, st.From))
	}
	return strings.Join(out, ", ")
}

func TestRetention_알림을_마치기_전에는_아무것도_지우지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	injectAt(t, s, c, 60, "b")
	start := c.t
	tell := func() {
		t.Helper()
		if err := s.RetentionTold([]string{RetainInject}); err != nil {
			t.Fatal(err)
		}
	}
	still := func(when string) {
		t.Helper()
		if r := tidyOK(t, s, keepMonth); r.Totaled != 0 || rowsOf(t, s, injectRows) != 2 {
			t.Fatalf("%s: 바꾼 것 %d, 남은 줄 %d", when, r.Totaled, rowsOf(t, s, injectRows))
		}
	}
	if got := toTell(t, s); got != "" {
		t.Fatalf("세기 전에 알린다: %s", got)
	}
	still("첫 정리")
	if got := toTell(t, s); got != "inject 2 "+Day(start.AddDate(0, 0, 7)) {
		t.Fatalf("알릴 것 = %q", got)
	}
	tell()
	if got := toTell(t, s); got != "" {
		t.Fatalf("같은 날 두 번 알린다: %s", got)
	}
	tell() // 같은 날의 두 세션은 한 번으로 센다
	c.t = start.AddDate(0, 0, 1)
	tell()
	c.t = start.AddDate(0, 0, 20)
	still("이틀만 알림")
	c.t = start.AddDate(0, 0, 21)
	tell()
	still("마지막으로 알린 날")
	c.t = start.AddDate(0, 0, 24)
	if r := tidyOK(t, s, keepMonth); r.Totaled != 2 || rowsOf(t, s, injectRows) != 0 {
		t.Fatalf("다 알리고 기다렸는데 남았다: %+v", r)
	}
	if st := statusOf(t, s, RetainInject); !st.Released || st.Waiting != 0 || st.Last == nil || st.Last.Count != 2 || st.Last.Day != Day(c.t) {
		t.Fatalf("상태 = %+v", st)
	}
	// 풀린 뒤에는 말없이 줄인다.
	injectAt(t, s, c, 31, "c")
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 || toTell(t, s) != "" {
		t.Fatalf("풀린 뒤 = %+v, 알릴 것 %q", r, toTell(t, s))
	}
}

func TestRetention_사흘을_알렸어도_처음_알린_때부터_7일이_지나야_지운다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	start := c.t
	tidyOK(t, s, keepMonth)
	for d := range 3 {
		c.t = start.AddDate(0, 0, d)
		if err := s.RetentionTold([]string{RetainInject}); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []time.Time{start.AddDate(0, 0, 6), start.AddDate(0, 0, 7).Add(-time.Minute)} {
		c.t = at
		if r := tidyOK(t, s, keepMonth); r.Totaled != 0 || rowsOf(t, s, injectRows) != 1 {
			t.Fatalf("%s에 지웠다: %+v", at, r)
		}
	}
	c.t = start.AddDate(0, 0, 7)
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 {
		t.Fatalf("7일 뒤 = %+v", r)
	}
}

// 앞의 두 번을 사람이 못 봤어도 마지막 알림을 읽고 설정을 바꿀 날이 남는다. 세션 시작은 알린 바로 뒤에 정리를 띄운다.
func TestRetention_마지막으로_알린_때부터_3일이_지나야_지운다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	start := c.t
	tidyOK(t, s, keepMonth)
	for _, d := range []int{0, 10, 20} {
		c.t = start.AddDate(0, 0, d)
		if err := s.RetentionTold([]string{RetainInject}); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []time.Time{c.t.Add(3 * time.Second), start.AddDate(0, 0, 23).Add(-time.Minute)} {
		c.t = at
		if r := tidyOK(t, s, keepMonth); r.Totaled != 0 || rowsOf(t, s, injectRows) != 1 {
			t.Fatalf("%s에 지웠다: %+v", at, r)
		}
	}
	c.t = start.AddDate(0, 0, 23)
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 {
		t.Fatalf("3일 뒤 = %+v", r)
	}
}

// 알린 날들마다, 그때 말한 날이 남은 알림을 바로 다음 날들에 했을 때 정리가 정말 처음 지우는 날과 같다.
func TestRetention_말한_날은_정말_지울_수_있는_가장_이른_날이다(t *testing.T) {
	for _, told := range [][]int{{0}, {0, 1}, {0, 1, 2}, {0, 5}, {0, 5, 6}, {0, 10}, {0, 10, 20}, {0, 3, 4}} {
		t.Run(fmt.Sprint(told), func(t *testing.T) {
			s, c := newTestStore(t)
			SetRetentionPace(t, 2000, nil)
			injectAt(t, s, c, 60, "a")
			start := c.t
			tidyOK(t, s, keepMonth)
			said := ""
			tell := func(day int) {
				c.t = start.AddDate(0, 0, day)
				sts, err := s.RetentionToTell(30, 3)
				if err != nil || len(sts) != 1 {
					t.Fatalf("%d일째 알릴 것 = %+v %v", day, sts, err)
				}
				said = sts[0].From
				if err := s.RetentionTold([]string{RetainInject}); err != nil {
					t.Fatal(err)
				}
				if st := statusOf(t, s, RetainInject); st.From != said {
					t.Fatalf("알린 뒤의 상태는 %s, 줄은 %s", st.From, said)
				}
			}
			for _, day := range told {
				tell(day)
			}
			want, last := said, told[len(told)-1]
			c.t = c.t.AddDate(0, 0, 1) // 다음 날 아직 알리기 전에 doctor가 말하는 날도 같다
			if st := statusOf(t, s, RetainInject); st.From != want {
				t.Fatalf("다음 날의 상태 = %s, 말한 날 %s", st.From, want)
			}
			for i := len(told); i < 3; i++ {
				last++
				tell(last)
			}
			for day := last; day < last+20; day++ {
				c.t = time.Date(start.Year(), start.Month(), start.Day()+day, 23, 59, 0, 0, start.Location())
				if tidyOK(t, s, keepMonth).Totaled > 0 {
					if Day(c.t) != want {
						t.Fatalf("지운 날 %s, 말한 날 %s", Day(c.t), want)
					}
					return
				}
			}
			t.Fatal("지우지 않았다")
		})
	}
}

func TestRetention_종류마다_따로_알리고_따로_푼다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	start := c.t
	c.t = start.AddDate(0, 0, -40)
	if err := s.MarkSession("claude", "old", MarkShown, "m-a"); err != nil {
		t.Fatal(err)
	}
	c.t = start
	tidyOK(t, s, keepMonth)
	for d := range 3 {
		c.t = start.AddDate(0, 0, d)
		if err := s.RetentionTold([]string{RetainInject}); err != nil {
			t.Fatal(err)
		}
	}
	c.t = start.AddDate(0, 0, 8)
	r := tidyOK(t, s, keepMonth)
	if r.Totaled != 1 || r.Marks != 0 || rowsOf(t, s, `SELECT COUNT(*) FROM session_marks`) != 1 {
		t.Fatalf("알리지 않은 표시까지 지웠다: %+v", r)
	}
	if got := toTell(t, s); got != "marks 1 "+Day(c.t.AddDate(0, 0, 7)) {
		t.Fatalf("알릴 것 = %q", got)
	}
}

func TestRetention_설정이_0이면_알리지도_지우지도_않는다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	tidyOK(t, s, keepMonth)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if r := tidyOK(t, s, TidyOptions{SnapshotKeep: 3}); r.Totaled != 0 || rowsOf(t, s, injectRows) != 1 {
		t.Fatalf("0인데 지웠다: %+v", r)
	}
	if sts, err := s.RetentionToTell(0, 3); err != nil || len(sts) != 0 {
		t.Fatalf("0인데 알린다: %+v %v", sts, err)
	}
	// 다시 켜면 처음부터 알린다.
	if r := tidyOK(t, s, keepMonth); r.Totaled != 0 || toTell(t, s) == "" {
		t.Fatalf("다시 켰는데 알리지 않는다: %+v", r)
	}
}

// 상태를 읽지 못하면 지우지 않고, 고쳐 쓴 뒤 처음부터 알린다.
func TestRetention_상태가_깨져_있으면_지우지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	for _, broken := range []string{`{"inject":`, `[]`, `{"inject":{"count":1,"released":"yes"}}`, `{"inject":null}`} {
		if err := s.SetMeta(metaRetention, broken); err != nil {
			t.Fatal(err)
		}
		if r := s.Tidy(keepMonth); r.Totaled != 0 || rowsOf(t, s, injectRows) != 1 {
			t.Fatalf("%s: 지웠다 %+v", broken, r)
		}
		if toTell(t, s) == "" {
			t.Fatalf("%s: 다시 알리지 않는다", broken)
		}
	}
}

func TestRetention_상태를_쓰지_못하면_지우지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	tidyOK(t, s, keepMonth)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if _, err := s.db.Exec(`CREATE TRIGGER no_meta BEFORE UPDATE ON meta WHEN new.key='` + metaRetention + `' BEGIN SELECT RAISE(ABORT,'no'); END`); err != nil {
		t.Fatal(err)
	}
	if r := s.Tidy(keepMonth); r.Totaled != 0 || len(r.Errors) == 0 || rowsOf(t, s, injectRows) != 1 {
		t.Fatalf("상태를 못 썼는데 지웠다: %+v", r)
	}
}

// 지울 것이 없어졌다가 다시 생기면 알림도 처음부터다.
func TestRetention_풀리기_전에_지울_것이_없어지면_알린_날을_비운다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	tidyOK(t, s, keepMonth)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	tidyOK(t, s, TidyOptions{HistoryDays: 90, SnapshotKeep: 3})
	if r := tidyOK(t, s, keepMonth); r.Totaled != 0 || rowsOf(t, s, injectRows) != 1 {
		t.Fatalf("지웠다: %+v", r)
	}
}

// 다 알린 종류를 정리 도중에 다시 세어도, 알림은 그 상태가 아직 기다릴 때만 센다.
func TestRetention_기다리지_않는_종류는_알린_것으로_세지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	if err := s.RetentionTold([]string{RetainInject, "nope"}); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, s, RetainInject); len(st.ToldDays) != 0 {
		t.Fatalf("상태 = %+v", st)
	}
}

func TestRetention_historyDays일이_꼭_된_날과_다른_사건은_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "gone")
	now := c.t
	c.t = now.AddDate(0, 0, -60)
	for _, kind := range []string{EventInjectDelivered, EventCorrection, EventMemoryUsed, "tool.memory_find"} {
		if err := s.RecordEvent(Event{Kind: kind, Host: "claude", Session: "gone"}, map[string]any{"memoryId": "m-a"}); err != nil {
			t.Fatal(err)
		}
	}
	c.t = now
	tidyOK(t, s, keepMonth)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	c.t = now.AddDate(0, 0, 7)
	injectAt(t, s, c, 30, "thirty")
	injectAt(t, s, c, 31, "thirty-one")
	if r := tidyOK(t, s, keepMonth); r.Totaled != 2 {
		t.Fatalf("바꾼 것 = %+v", r)
	}
	if n := rowsOf(t, s, injectRows+` AND session='thirty'`); n != 1 {
		t.Fatal("30일이 된 날의 기록을 지웠다")
	}
	if n := rowsOf(t, s, `SELECT COUNT(*) FROM events WHERE kind IN ('inject.delivered','correction','memory.used','tool.memory_find')`); n != 4 {
		t.Fatalf("다른 사건 = %d", n)
	}
}

func TestRetention_지표를_켠_기간의_기록은_180일까지_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	now := c.t
	injectAt(t, s, c, 120, "before")
	c.t = now.AddDate(0, 0, -100)
	if err := s.MarkMetrics(true); err != nil {
		t.Fatal(err)
	}
	c.t = now
	injectAt(t, s, c, 90, "during")
	c.t = now.AddDate(0, 0, -80)
	if err := s.MarkMetrics(false); err != nil {
		t.Fatal(err)
	}
	c.t = now
	injectAt(t, s, c, 70, "after")
	tidyOK(t, s, keepMonth)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if r := tidyOK(t, s, keepMonth); r.Totaled != 2 || rowsOf(t, s, injectRows+` AND session='during'`) != 1 {
		t.Fatalf("바꾼 것 = %+v", r)
	}
	c.t = now.AddDate(0, 0, 90) // 꼭 180일
	if r := tidyOK(t, s, keepMonth); r.Totaled != 0 {
		t.Fatalf("180일이 안 됐는데 바꿨다: %+v", r)
	}
	c.t = now.AddDate(0, 0, 91)
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 {
		t.Fatalf("180일이 지났는데 남았다: %+v", r)
	}
	if err := s.SetMeta(metaMetricPeriods, `[{"from":`); err != nil {
		t.Fatal(err)
	}
	injectAt(t, s, c, 60, "unclear")
	if r := s.Tidy(keepMonth); r.Totaled != 0 || len(r.Errors) == 0 || rowsOf(t, s, injectRows) != 1 {
		t.Fatalf("켠 기간을 읽지 못했는데 지웠다: %+v", r)
	}
}

func TestRetention_배우는_정리가_아직_읽을_기록은_90일까지_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	now := c.t
	run := func(id, state string, daysAgo int) {
		t.Helper()
		at := now.AddDate(0, 0, -daysAgo).UnixMilli()
		if _, err := s.db.Exec(`INSERT INTO learn_runs(id,ticket_hash,state,created_at,done_at) VALUES(?,?,?,?,?)`, id, id, state, at, at); err != nil {
			t.Fatal(err)
		}
	}
	run("r-1", "done", 60)
	run("r-2", "expired", 33) // 끝내지 않은 정리는 읽었다고 보지 않는다
	injectAt(t, s, c, 61, "read")
	injectAt(t, s, c, 60, "edge")
	injectAt(t, s, c, 50, "unread")
	tidyOK(t, s, keepMonth)
	if got := toTell(t, s); !strings.HasPrefix(got, "inject 1 ") {
		t.Fatalf("알릴 것 = %q", got)
	}
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 || rowsOf(t, s, injectRows+` AND session IN ('edge','unread')`) != 2 {
		t.Fatalf("바꾼 것 = %+v", r)
	}
	c.t = now.AddDate(0, 0, 31) // edge가 91일
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 || rowsOf(t, s, injectRows+` AND session='unread'`) != 1 {
		t.Fatalf("90일 뒤 = %+v", r)
	}
}

// 정리는 읽을 세션에 넣은 기억을 그 세션의 처음부터 본다: 오래 이어진 세션은 처음 며칠의 기록도 남긴다.
func TestRetention_정리가_읽을_세션의_처음_기록도_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	now := c.t
	at := func(days int) int64 { return now.AddDate(0, 0, -days).UnixMilli() }
	if _, err := s.db.Exec(`INSERT INTO learn_runs(id,ticket_hash,state,host,created_at,cutoff_at,done_at) VALUES('r-1','r-1','done','claude',?,?,?)`, at(2), at(2), at(2)); err != nil {
		t.Fatal(err)
	}
	session := func(id, launcher string, from, to int) {
		t.Helper()
		for _, days := range []int{from, to} {
			if err := s.RecordActivity(ActivityEvent{Kind: ActivityPrompt, Host: "claude", Session: id, Launcher: launcher, Prompt: "요청", At: at(days)}); err != nil {
				t.Fatal(err)
			}
		}
		injectAt(t, s, c, from, id)
	}
	session("long", "human", 45, 1)
	session("paused", "human", 47, 20) // 하한 밖이지만 표시가 남아 있어, 다시 열면 이어지는 세션이다
	session("ended", "human", 50, 40)
	session("machine", "host", 55, 1) // 정리가 읽지 않는 세션이다
	days, err := s.oldInjectDays(30)
	if err != nil || len(days) != 2 || days[0].day != Day(now.AddDate(0, 0, -55)) || days[1].day != Day(now.AddDate(0, 0, -50)) {
		t.Fatalf("지울 차례 = %+v %v", days, err)
	}
}

// 겹쳐 돈 정리 둘이 나눠 지워도, 남은 수와 마지막으로 지운 수는 둘을 합친 것이다.
func TestRetention_겹쳐_돈_정리의_수를_합친다(t *testing.T) {
	s, _ := newTestStore(t)
	if _, err := s.changeRetention(RetainInject, func(e *retentionEntry) { e.Count, e.Released = 10, true }); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{6, 4} { // 둘 다 10건을 세고 시작해 나눠 지웠다
		if err := s.keepRemoval(RetainInject, RetentionRemoval{Day: Day(s.Now()), Count: n, HistoryDays: 30}); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.Retention(30, 3)
	if err != nil || st[0].Waiting != 0 || st[0].Last == nil || st[0].Last.Count != 10 {
		t.Fatalf("상태 = %+v %v", st[0], err)
	}
}

// 정리가 드물었거나 자리가 모자랐으면, 마지막 정리보다 훨씬 앞선 세션도 아직 차례를 기다린다(learnHorizon).
func TestRetention_정리의_차례를_기다리는_세션의_기록은_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	ago := func(days int) int64 { return c.t.AddDate(0, 0, -days).UnixMilli() }
	if _, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?)`, metaLearnReadsFloor, fmt.Sprint(ago(80))); err != nil {
		t.Fatal(err)
	}
	for id, days := range map[string]int{"r-1": 40, "r-2": 2} {
		if _, err := s.db.Exec(`INSERT INTO learn_runs(id,ticket_hash,state,host,created_at,cutoff_at,done_at,counts) VALUES(?,?,'done','claude',?,?,?,'{"pages":1}')`,
			id, id, ago(days), ago(days), ago(days)); err != nil {
			t.Fatal(err)
		}
	}
	injectAt(t, s, c, 81, "gone")
	injectAt(t, s, c, 50, "waits")
	days, err := s.oldInjectDays(30)
	if err != nil || len(days) != 1 || days[0].day != Day(c.t.AddDate(0, 0, -81)) {
		t.Fatalf("지울 차례 = %+v %v", days, err)
	}
}

func mark(t testing.TB, s *Store, session, kind string, ids ...string) {
	t.Helper()
	if err := s.MarkSession("claude", session, kind, ids...); err != nil {
		t.Fatal(err)
	}
}

func activity(t testing.TB, s *Store, kind, session string) {
	t.Helper()
	if err := s.RecordActivity(ActivityEvent{Kind: kind, Host: "claude", Session: session, At: s.nowMs()}); err != nil {
		t.Fatal(err)
	}
}

func markSessions(t testing.TB, s *Store) string {
	t.Helper()
	rows, err := s.db.Query(`SELECT session||':'||COUNT(*) FROM session_marks GROUP BY session ORDER BY session`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return strings.Join(out, " ")
}

func TestRetention_쓰고_있는_세션의_표시는_오래됐어도_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	for _, batch := range []int{2000, 1} { // 배치가 한 세션보다 작아도 고르는 것은 같다
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			SetRetentionPace(t, batch, nil)
			if _, err := s.db.Exec(`DELETE FROM session_marks; DELETE FROM activity; DELETE FROM meta WHERE key='` + metaRetention + `'`); err != nil {
				t.Fatal(err)
			}
			start := c.t
			day := func(d int) { c.t = start.AddDate(0, 0, d) }
			day(0)
			activity(t, s, ActivityStart, "living") // 31일 전에 시작해 어제 쓴 세션
			mark(t, s, "living", MarkShown, "m-a", "m-b")
			mark(t, s, "living/agent-1", MarkShown, "m-a")
			activity(t, s, ActivityStart, "ended")
			mark(t, s, "ended", MarkShown, "m-a", "m-b", "m-c")
			mark(t, s, "ended/agent-1", MarkShown, "m-a", "m-b")
			activity(t, s, ActivityEnd, "ended")
			activity(t, s, ActivityStart, "by-agent") // 서브에이전트의 표시만 새것인 세션
			mark(t, s, "by-agent", MarkShown, "m-a")
			mark(t, s, "unknown", MarkShown, "m-a") // 활동 줄이 없는 세션은 표시로 본다
			mark(t, s, "ended0", MarkShown, "m-a")  // ended와 앞 글자만 같은 다른 세션
			mark(t, s, "ended-2", MarkShown, "m-a")
			day(10)
			mark(t, s, "ended0", MarkShown, "m-b")
			mark(t, s, "ended-2", MarkShown, "m-b")
			day(30)
			activity(t, s, ActivityPrompt, "living")
			mark(t, s, "by-agent/agent-1", MarkShown, "m-b")
			day(31)
			release(t, s, RetainMarks)
			if r := tidyOK(t, s, keepMonth); r.Marks != 6 {
				t.Errorf("지운 표시 = %d", r.Marks)
			}
			if st := statusOf(t, s, RetainMarks); st.Waiting != 0 { // 쓰고 있는 세션의 표시는 지울 차례로 세지도 않는다
				t.Errorf("지울 차례 = %d", st.Waiting)
			}
			if got := markSessions(t, s); got != "by-agent:1 by-agent/agent-1:1 ended-2:2 ended0:2 living:2 living/agent-1:1" {
				t.Errorf("남은 표시 = %s", got)
			}
			c.t = start.AddDate(1, 0, 0)
		})
	}
}

// release puts kind past its telling, as a store whose user was told before stands.
func release(t testing.TB, s *Store, kind string) {
	t.Helper()
	if err := s.SetMeta(metaRetention, `{"`+kind+`":{"released":true}}`); err != nil {
		t.Fatal(err)
	}
}

// 지우려고 센 뒤에 되살아난 세션은 트랜잭션 안에서 다시 보고 남긴다.
func TestRetention_센_뒤에_다시_쓴_세션의_표시는_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	start := c.t
	for _, id := range []string{"a", "b"} {
		activity(t, s, ActivityStart, id)
		mark(t, s, id, MarkShown, "m-a")
	}
	c.t = start.AddDate(0, 0, 40)
	release(t, s, RetainMarks)
	first := true
	SetRetentionPace(t, 1, func() bool {
		if first {
			first = false
			activity(t, s, ActivityPrompt, "b")
		}
		return false
	})
	if r := tidyOK(t, s, keepMonth); r.Marks != 1 || markSessions(t, s) != "b:1" {
		t.Fatalf("지운 표시 %d, 남은 %s", r.Marks, markSessions(t, s))
	}
}

func snapshotFile(t testing.TB, dir, name string, at time.Time, size int) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestRetention_바꾸기_전_사본도_알린_뒤에_지운다(t *testing.T) {
	s, c := newTestStore(t)
	dir := t.TempDir()
	for i := range 5 {
		at := c.t.AddDate(0, 0, -100+i)
		snapshotFile(t, dir, "before-schema-v"+fmt.Sprint(i+3)+"-"+at.Format("20060102T150405")+".sqlite", at, 10)
	}
	o := keepMonth
	o.Backups = dir
	count := func() int {
		es, _ := os.ReadDir(dir)
		n := 0
		for _, e := range es {
			if strings.HasSuffix(e.Name(), ".sqlite") {
				n++
			}
		}
		return n
	}
	if r := tidyOK(t, s, o); r.Snapshots != 0 || count() != 5 {
		t.Fatalf("알리기 전에 지웠다: %+v", r)
	}
	if st := statusOf(t, s, RetainSnapshots); st.Waiting != 2 || st.Bytes != 20 {
		t.Fatalf("상태 = %+v", st)
	}
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if r := tidyOK(t, s, TidyOptions{HistoryDays: 30, Backups: dir}); r.Snapshots != 0 || count() != 5 {
		t.Fatalf("snapshotKeep 0인데 지웠다: %+v", r)
	}
	tidyOK(t, s, o)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if r := tidyOK(t, s, o); r.Snapshots != 2 || r.SnapshotBytes != 20 || count() != 3 {
		t.Fatalf("알린 뒤 = %+v, 남은 %d", r, count())
	}
}

// 훅은 쓰기 잠금을 300ms까지만 기다린다. 큰 정리가 도는 동안에도 표시와 사건 쓰기는 한 번도 실패하지 않아야 한다.
func TestRetention_큰_정리가_도는_동안에도_훅의_쓰기는_실패하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	old := now.AddDate(0, 0, -60)
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = fmt.Sprintf("m-%012d", i)
	}
	data, _ := json.Marshal(map[string]any{"memoryIds": ids, "chars": 900, "agentType": strings.Repeat("a", 400)})
	if _, err := s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<24000)
		INSERT INTO events(at,day,kind,host,session,data) SELECT ?+i, ?, 'inject.prompt', 'claude', 's-'||(i%500), ? FROM n`,
		old.UnixMilli(), Day(old), string(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<24000)
		INSERT INTO session_marks(host,session,memory_id,kind,at) SELECT 'claude', 's-'||(i%3000), 'm-'||i, 'shown', ?+i FROM n`, old.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta(metaRetention, `{"inject":{"released":true},"marks":{"released":true}}`); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan error, 1)
	writes := 0
	go func() {
		h, _, err := OpenRead(path)
		if err != nil {
			done <- err
			return
		}
		defer h.Close()
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			err := h.MarkSession("claude", "now", MarkShown, fmt.Sprintf("m-now-%d", writes))
			if err == nil {
				err = h.RecordEvent(Event{Kind: EventInjectPrompt, Host: "claude", Session: "now"}, map[string]any{"chars": 1})
			}
			if err != nil {
				done <- fmt.Errorf("%d번째 쓰기: %w", writes, err)
				return
			}
			writes++
			time.Sleep(5 * time.Millisecond)
		}
	}()
	r := s.Tidy(keepMonth)
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) != 0 || r.Totaled != 24000 || r.Marks != 24000 {
		t.Fatalf("정리 = %+v", r)
	}
	if writes < 20 {
		t.Fatalf("정리가 도는 동안 쓴 것이 %d번뿐이라 겹치지 않았다", writes)
	}
	if n := rowsOf(t, s, `SELECT COUNT(*) FROM session_marks WHERE session='now'`); n != writes {
		t.Fatalf("쓴 표시 %d, 남은 표시 %d", writes, n)
	}
}
