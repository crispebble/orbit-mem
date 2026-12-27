package memory

// 보관: 오래된 기록을 줄인다. 세 종류를 다룬다.
//
//   - 주입 기록(RetainInject): historyDays일보다 오래된 날의 주입 사건을 그날의 하루 합계 사건(EventDayInject)으로 바꾼다.
//   - 세션 표시(RetainMarks): 그동안 쓰지 않은 세션의 「이미 넣은 기억」 표시를 지운다.
//   - 바꾸기 전 사본(RetainSnapshots): 종류마다 최근 snapshotKeep개와 30일 안의 것을 뺀 before-* 사본을 지운다(backup.PruneSnapshots).
//
// 늘 지키는 것:
//
//   - 알리기 전에는 아무것도 지우지 않는다. 종류마다 서로 다른 사흘에 알리고, 처음 알린 때부터 7일과 마지막으로
//     알린 때부터 3일이 모두 지나야 풀린다(released). 앞의 알림을 사람이 못 봤어도 마지막 것을 읽고 설정을 바꿀 시간이 남는다.
//     풀렸다는 것을 meta에 쓴 다음에 지운다. meta를 읽거나 쓰지 못하면 지우지 않는다.
//   - 되살린 기록은 다시 알리기 전에 지우지 않는다. 복구는 사본의 알림 상태를 비운 채로 바꾸고(OpenedCopy.clearTelling),
//     도는 중인 정리는 배치마다 아직 풀려 있는지 다시 본다.
//   - 합계를 더하는 것과 그 줄을 지우는 것은 한 트랜잭션이다. 도중에 죽거나 둘이 함께 돌아도 두 번 세거나 잃지 않는다.
//   - 쓰기 잠금을 오래 쥐지 않는다: 훅은 표시나 사건을 쓰려고 300ms까지만 기다린다.
//
// 되돌리는 길은 지우기 전에 만들어진 하루 사본이다.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
)

// EventDayInject is the totals of a day's injection events of one host, which the daily tidy made of rows it then
// removed (InjectTotals). A day may have several: they add up.
const EventDayInject = "day.inject"

// The kinds of old records the daily tidy removes. Each is told and released on its own.
const (
	RetainInject    = "inject"
	RetainMarks     = "marks"
	RetainSnapshots = "snapshots"
)

// InjectTotals are the numbers of a set of injection events that outlive the events. Add takes both the events and
// the totals made of them, so counting a day gives the same numbers before and after its rows became totals.
type InjectTotals struct {
	Starts        int      `json:"starts,omitempty"`        // 세션 시작 주입 수
	Sessions      []string `json:"sessions,omitempty"`      // 시작한 세션(겹치지 않게): 한 세션이 여러 날에 시작하므로 수가 아니라 id를 둔다
	NoSession     int      `json:"noSession,omitempty"`     // 세션을 모르는 시작 수(하나씩 센다)
	StartChars    int      `json:"startChars,omitempty"`    // 세션 시작에 넣은 글자
	TitleOnlyMax  int      `json:"titleOnlyMax,omitempty"`  // 제목만 넣은 규칙 수의 최대
	OmittedMax    int      `json:"omittedMax,omitempty"`    // 길이 때문에 뺀 규칙 수의 최대
	Prompts       int      `json:"prompts,omitempty"`       // 요청 주입 수
	PromptHits    int      `json:"promptHits,omitempty"`    // 기억을 하나 이상 넣은 요청 수
	PromptChars   int      `json:"promptChars,omitempty"`   // 그 요청들에 넣은 글자
	Tools         int      `json:"tools,omitempty"`         // 도구 직전 주입 수
	ToolChars     int      `json:"toolChars,omitempty"`     // 도구 직전에 넣은 글자
	Subagents     int      `json:"subagents,omitempty"`     // 서브에이전트 시작 주입 수
	SubagentChars int      `json:"subagentChars,omitempty"` // 서브에이전트 시작에 넣은 글자

	seen map[string]bool
}

// injectNumbers is what the metrics read of an injection event's data. metrics.Compute counted these fields of every
// event on its own before the totals; a value it cannot read is 0 there and stays 0 here.
type injectNumbers struct {
	MemoryIDs []string `json:"memoryIds"`
	Chars     int      `json:"chars"`
	TitleOnly int      `json:"titleOnly"`
	Omitted   int      `json:"omitted"`
}

// Add counts e when it is an injection event or the totals of some, and says whether it was one of them.
func (t *InjectTotals) Add(e Event) bool {
	if e.Kind == EventDayInject {
		var o InjectTotals
		if json.Unmarshal(e.Data, &o) == nil {
			t.merge(o)
		}
		return true
	}
	if !slices.Contains(learnInjectKinds, e.Kind) {
		return false
	}
	var d injectNumbers
	_ = json.Unmarshal(e.Data, &d)
	switch e.Kind {
	case EventInjectSessionStart:
		t.Starts++
		t.start(e.Session)
		t.StartChars += d.Chars
		t.TitleOnlyMax = max(t.TitleOnlyMax, d.TitleOnly)
		t.OmittedMax = max(t.OmittedMax, d.Omitted)
	case EventInjectPrompt:
		t.Prompts++
		if len(d.MemoryIDs) > 0 {
			t.PromptHits++
			t.PromptChars += d.Chars
		}
	case EventInjectTool:
		t.Tools++
		t.ToolChars += d.Chars
	case EventInjectSubagent:
		t.Subagents++
		t.SubagentChars += d.Chars
	}
	return true
}

// start counts the start of a session, which is not known when session is empty.
func (t *InjectTotals) start(session string) {
	if session == "" {
		t.NoSession++
		return
	}
	if t.seen[session] {
		return
	}
	if t.seen == nil {
		t.seen = map[string]bool{}
	}
	t.seen[session] = true
	t.Sessions = append(t.Sessions, session)
}

func (t *InjectTotals) merge(o InjectTotals) {
	t.Starts += o.Starts
	for _, id := range o.Sessions {
		t.start(id)
	}
	t.NoSession += o.NoSession
	t.StartChars += o.StartChars
	t.TitleOnlyMax = max(t.TitleOnlyMax, o.TitleOnlyMax)
	t.OmittedMax = max(t.OmittedMax, o.OmittedMax)
	t.Prompts += o.Prompts
	t.PromptHits += o.PromptHits
	t.PromptChars += o.PromptChars
	t.Tools += o.Tools
	t.ToolChars += o.ToolChars
	t.Subagents += o.Subagents
	t.SubagentChars += o.SubagentChars
}

// SessionCount is how many sessions started: the distinct ones, and each start whose session is not known.
func (t *InjectTotals) SessionCount() int { return len(t.Sessions) + t.NoSession }

// ---- 알리고 푸는 상태 ----

// metaRetention is the meta key of the state of the telling: a JSON object from kind to retentionEntry.
const metaRetention = "retention.state"

const (
	// retentionTellings is on how many different days a kind is told before it is released.
	retentionTellings = 3
	// retentionNoticeDays is how many days must pass after the first telling.
	retentionNoticeDays = 7
	// retentionLastDays is how many days must pass after the last telling. A session start tells and then starts the
	// tidy, so without them the third telling would be read after the removal.
	retentionLastDays = 3
)

// RetentionRemoval is the last time a kind of old records was removed.
type RetentionRemoval struct {
	Day   string `json:"day"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes,omitempty"`
	// HistoryDays is the setting it ran under (not for the copies).
	HistoryDays int `json:"historyDays,omitempty"`
}

// retentionEntry is the state of one kind.
type retentionEntry struct {
	Count    int               `json:"count,omitempty"` // 마지막 하루 정리가 센, 지울 차례인 수
	Bytes    int64             `json:"bytes,omitempty"`
	ToldAt   []int64           `json:"toldAt,omitempty"` // 알린 때(ms), 서로 다른 날이다
	Released bool              `json:"released,omitempty"`
	Last     *RetentionRemoval `json:"last,omitempty"`
}

// toldDays are the days (YYYY-MM-DD) the kind was told on.
func (e retentionEntry) toldDays() []string {
	var days []string
	for _, at := range e.ToldAt {
		days = append(days, Day(time.UnixMilli(at)))
	}
	return days
}

func (e retentionEntry) toldOn(day string) bool { return slices.Contains(e.toldDays(), day) }

// tell counts a telling at now. A second one on the same day changes nothing.
func (e *retentionEntry) tell(now time.Time) {
	if !e.toldOn(Day(now)) {
		e.ToldAt = append(slices.Clone(e.ToldAt), now.UnixMilli())
	}
}

// noticeEnds is when the days after the first telling and those after the last one, at last, are both over.
func (e retentionEntry) noticeEnds(last time.Time) time.Time {
	first := time.UnixMilli(slices.Min(e.ToldAt)).AddDate(0, 0, retentionNoticeDays)
	if after := last.AddDate(0, 0, retentionLastDays); after.After(first) {
		return after
	}
	return first
}

// toldEnough says whether the kind was told on enough days, long enough ago.
func (e retentionEntry) toldEnough(now time.Time) bool {
	return len(e.ToldAt) >= retentionTellings && !now.Before(e.noticeEnds(time.UnixMilli(slices.Max(e.ToldAt))))
}

// waits says whether there is something the user has to be told of before it is removed.
func (e retentionEntry) waits() bool { return e.Count > 0 && !e.Released }

// from is the earliest day the kind can be removed: the tellings still missing take one day each, today first when it
// was not told today, and the notice days after them are over. "" when it was never told.
func (e retentionEntry) from(now time.Time) string {
	if len(e.ToldAt) == 0 {
		return ""
	}
	last := time.UnixMilli(slices.Max(e.ToldAt))
	if missing := retentionTellings - len(e.ToldAt); missing > 0 {
		if !e.toldOn(Day(now)) {
			missing-- // 오늘도 알릴 수 있다
		}
		last = now.AddDate(0, 0, missing)
	}
	return max(Day(e.noticeEnds(last)), Day(now))
}

// RetentionStatus is where one kind of old records stands.
type RetentionStatus struct {
	Kind     string            `json:"kind"`               // inject | marks | snapshots
	Waiting  int               `json:"waiting"`            // 마지막 하루 정리가 센, 지울 차례인 수
	Bytes    int64             `json:"bytes,omitempty"`    // 그 크기(사본만)
	ToldDays []string          `json:"toldDays,omitempty"` // 세션 시작에 알린 날
	From     string            `json:"from,omitempty"`     // 가장 이르게 지울 수 있는 날. 아직 알리지 않았거나 이미 풀렸으면 비어 있다
	Released bool              `json:"released"`           // 알림을 마쳐 하루 정리가 말없이 지운다
	Last     *RetentionRemoval `json:"last,omitempty"`     // 마지막으로 지운 것
}

// CountText is n as the texts for a person write it, with thousands separators.
func CountText(n int) string { return comma(n) }

func (e retentionEntry) status(kind string, now time.Time) RetentionStatus {
	st := RetentionStatus{Kind: kind, Waiting: e.Count, Bytes: e.Bytes, ToldDays: e.toldDays(), Released: e.Released, Last: e.Last}
	if e.waits() {
		st.From = e.from(now)
	}
	return st
}

// retentionKinds are the kinds in the order they are told and removed, each with whether the settings let it go.
func retentionKinds(historyDays, snapshotKeep int) []struct {
	kind string
	on   bool
} {
	return []struct {
		kind string
		on   bool
	}{{RetainInject, historyDays > 0}, {RetainMarks, historyDays > 0}, {RetainSnapshots, snapshotKeep > 0}}
}

// readRetention reads the state. A value that does not parse counts as an empty state: nothing was told and nothing
// is released, so the tidy starts the telling over.
func readRetention(q querier) (map[string]retentionEntry, error) {
	st := map[string]retentionEntry{}
	rows, err := q.Query(`SELECT value FROM meta WHERE key=?`, metaRetention)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var raw string
	if rows.Next() {
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil || raw == "" {
		return st, err
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil || st == nil {
		return map[string]retentionEntry{}, nil // 깨진 상태는 아무것도 알리지 않은 것이다: 풀린 것도 없다
	}
	return st, nil
}

// changeRetention changes the state of one kind in one write transaction, so the tidy and a session start that change
// it at once both count.
func (s *Store) changeRetention(kind string, change func(e *retentionEntry)) (retentionEntry, error) {
	var out retentionEntry
	err := s.inTx(func(tx *sql.Tx) error {
		st, err := readRetention(tx)
		if err != nil {
			return err
		}
		before, had := st[kind]
		e := before
		change(&e)
		out = e
		if !had && reflect.DeepEqual(e, retentionEntry{}) || had && reflect.DeepEqual(e, before) {
			return nil
		}
		st[kind] = e
		b, err := json.Marshal(st)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaRetention, string(b))
		return err
	})
	return out, err
}

// Retention is where each kind of old records stands, for a person to read. A kind the settings keep for good has
// only what was removed last.
func (s *Store) Retention(historyDays, snapshotKeep int) ([]RetentionStatus, error) {
	state, err := readRetention(s.db)
	if err != nil {
		return nil, err
	}
	var out []RetentionStatus
	for _, k := range retentionKinds(historyDays, snapshotKeep) {
		e := state[k.kind]
		if !k.on {
			e = retentionEntry{Last: e.Last}
		}
		out = append(out, e.status(k.kind, s.Now()))
	}
	return out, nil
}

// RetentionToTell are the kinds a session start has to tell today: something waits, it was told on fewer days than
// it takes and not yet today. From is the day as it stands once this telling is counted. It counts nothing itself
// and reads one meta value (a hook calls it).
func (s *Store) RetentionToTell(historyDays, snapshotKeep int) ([]RetentionStatus, error) {
	state, err := readRetention(s.db)
	if err != nil {
		return nil, err
	}
	now := s.Now()
	var out []RetentionStatus
	for _, k := range retentionKinds(historyDays, snapshotKeep) {
		e := state[k.kind]
		if !k.on || !e.waits() || len(e.ToldAt) >= retentionTellings || e.toldOn(Day(now)) {
			continue
		}
		e.tell(now)
		out = append(out, e.status(k.kind, now))
	}
	return out, nil
}

// RetentionTold keeps that a session start told kinds now. A kind that does not wait any more is left as it is.
func (s *Store) RetentionTold(kinds []string) error {
	for _, kind := range kinds {
		if _, err := s.changeRetention(kind, func(e *retentionEntry) {
			if e.waits() {
				e.tell(s.Now())
			}
		}); err != nil {
			return err
		}
	}
	return nil
}

// ---- 하루 정리의 단계 ----

// snapshotLockWait is how long the tidy waits for a process that writes the backups folder. The next day's tidy
// tries again.
const snapshotLockWait = 30 * time.Second

// tidyRetention counts what each kind would remove, keeps the count for the session start to tell, and removes the
// kinds that are released. A kind whose count or state cannot be read or written is left alone.
func (s *Store) tidyRetention(o TidyOptions, r *TidyResult) []error {
	var errs []error
	steps := map[string]struct {
		count  func() (int, int64, error)
		remove func() (int, int64, error)
	}{
		RetainInject: {
			func() (int, int64, error) {
				days, err := s.oldInjectDays(o.HistoryDays)
				n := 0
				for _, d := range days {
					n += d.rows
				}
				return n, 0, err
			},
			func() (int, int64, error) {
				n, err := s.totalInjects(o.HistoryDays)
				r.Totaled = n
				return n, 0, err
			},
		},
		RetainMarks: {
			func() (int, int64, error) {
				idle, err := s.idleMarks(o.HistoryDays)
				n := 0
				for _, m := range idle {
					n += m.rows
				}
				return n, 0, err
			},
			func() (int, int64, error) {
				n, err := s.pruneMarks(o.HistoryDays)
				r.Marks = n
				return n, 0, err
			},
		},
		RetainSnapshots: {
			func() (int, int64, error) {
				old, err := backup.OldSnapshots(o.Backups, o.SnapshotKeep, s.Now())
				return len(old), copyBytes(old), err
			},
			func() (int, int64, error) {
				gone, err := backup.PruneSnapshots(o.Backups, o.SnapshotKeep, s.Now(), snapshotLockWait)
				r.Snapshots, r.SnapshotBytes = len(gone), copyBytes(gone)
				return len(gone), copyBytes(gone), err
			},
		},
	}
	for _, k := range retentionKinds(o.HistoryDays, o.SnapshotKeep) {
		if !k.on || k.kind == RetainSnapshots && o.Backups == "" {
			// 끈 종류의 알림은 비운다: 다시 켜면 처음부터 알린다. 마지막으로 지운 것만 남긴다.
			if _, err := s.changeRetention(k.kind, func(e *retentionEntry) { *e = retentionEntry{Last: e.Last} }); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		step := steps[k.kind]
		count, bytes, err := step.count()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// 풀렸다는 것을 먼저 쓴다. 쓰지 못하면 지우지 않는다.
		e, err := s.changeRetention(k.kind, func(e *retentionEntry) {
			e.Count, e.Bytes = count, bytes
			switch {
			case e.Released:
			case count == 0:
				e.ToldAt = nil
			case e.toldEnough(s.Now()):
				e.Released = true
			}
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !e.Released || count == 0 {
			continue
		}
		removed, freed, err := step.remove()
		if err != nil {
			errs = append(errs, err)
		}
		if removed == 0 {
			continue
		}
		last := RetentionRemoval{Day: Day(s.Now()), Count: removed, Bytes: freed}
		if k.kind != RetainSnapshots {
			last.HistoryDays = o.HistoryDays
		}
		if err := s.keepRemoval(k.kind, last); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// keepRemoval keeps that r was removed of kind. Two tidies that ran at once each removed a part: what is left goes down
// by both, and the removals of one day add up.
func (s *Store) keepRemoval(kind string, r RetentionRemoval) error {
	_, err := s.changeRetention(kind, func(e *retentionEntry) {
		if !e.Released {
			return // 그 사이에 복구가 DB를 바꿨다: 지운 것은 그 앞 DB의 일이다
		}
		e.Count, e.Bytes = max(0, e.Count-r.Count), max(0, e.Bytes-r.Bytes)
		if e.Last != nil && e.Last.Day == r.Day {
			r.Count, r.Bytes = r.Count+e.Last.Count, r.Bytes+e.Last.Bytes
		}
		e.Last = &r
	})
	return err
}

func copyBytes(copies []backup.Copy) int64 {
	var n int64
	for _, c := range copies {
		n += c.Size
	}
	return n
}

// ---- 배치 ----

// retentionBatch is the most rows one transaction removes.
var retentionBatch = 2000

const (
	// firstRetentionBatch is the size of the first batch.
	firstRetentionBatch = 250
	// minRetentionBatch is how small a batch gets on a slow computer.
	minRetentionBatch = 50
	// slowBatch is how long a batch may hold the write lock before the next ones get smaller. A hook gives up its
	// write after 300 ms (readBusy).
	slowBatch = 60 * time.Millisecond
	// batchPause lets the waiting writers in. SQLite looks for the lock again after at most 72 ms while it waits
	// 300 ms, so every writer that waits meets a free lock in it.
	batchPause = 100 * time.Millisecond
)

// betweenBatches runs after each batch and says whether to go on. A test swaps it.
var betweenBatches = func() bool { time.Sleep(batchPause); return true }

// inBatches runs step in one write transaction after another until it says it is done, with a pause between them. step
// removes at most limit rows of kind and says how many. What was committed stays when a later batch fails or never
// runs. It ends early when kind is not released any more: a restore put another DB in place during a pause, and its
// records have not been told of.
func (s *Store) inBatches(kind string, step func(tx *sql.Tx, limit int) (rows int, done bool, err error)) (int, error) {
	total, limit := 0, min(firstRetentionBatch, retentionBatch) // 이 컴퓨터가 얼마나 빠른지 모르니 작게 시작해 늘린다
	for {
		rows, done := 0, false
		var start time.Time
		err := s.inTx(func(tx *sql.Tx) (err error) {
			start = time.Now() // 잠금을 얻은 뒤부터 커밋이 끝날 때까지 잰다
			if state, err := readRetention(tx); err != nil || !state[kind].Released {
				done = true
				return err
			}
			rows, done, err = step(tx, limit)
			return err
		})
		held := time.Since(start)
		if err != nil {
			return total, err
		}
		total += rows
		switch {
		case held > slowBatch:
			limit = max(min(minRetentionBatch, retentionBatch), limit/2)
		case held < slowBatch/3:
			limit = min(retentionBatch, limit*2)
		}
		if !betweenBatches() || done {
			return total, nil
		}
	}
}

// ---- 주입 기록 ----

// learnKeepDays is how long rows of injection events that the learning cleanup may still ask for (learnWaitsSince) are
// kept when it does not come.
const learnKeepDays = 90

type injectDay struct {
	day  string
	rows int
}

// oldInjectDays are the days, oldest first, whose injection events are due to become totals: more than historyDays
// days ago, less those kept longer.
//
//   - 지표를 켠 기간에 걸친 날은 지표 사건과 같은 180일까지 남긴다: 집계가 둘을 함께 읽는다.
//   - 배우는 정리가 한 번이라도 돌았으면, 다음 정리가 아직 읽을 수 있는 세션이 시작한 때부터는 90일까지 남긴다(learnWaitsSince).
//
// When what has to be kept cannot be read, no day is due.
func (s *Store) oldInjectDays(historyDays int) ([]injectDay, error) {
	now := s.Now()
	ago := func(days int) string { return Day(now.AddDate(0, 0, -days)) }
	var periods []MetricPeriod
	var raw string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaMetricPeriods).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &periods); err != nil {
			return nil, err
		}
	}
	unread := "9999-12-31"
	since, waits, err := s.learnWaitsSince(historyDays)
	if err != nil {
		return nil, err
	}
	if waits {
		unread = Day(time.UnixMilli(since))
	}
	rows, err := s.db.Query(`SELECT day, COUNT(*), MIN(at), MAX(at) FROM events WHERE day<? AND kind IN (?,?,?,?) GROUP BY day ORDER BY day`,
		ago(historyDays), learnInjectKinds[0], learnInjectKinds[1], learnInjectKinds[2], learnInjectKinds[3])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []injectDay
	for rows.Next() {
		var d injectDay
		var first, last int64
		if err := rows.Scan(&d.day, &d.rows, &first, &last); err != nil {
			return nil, err
		}
		start, err := time.ParseInLocation("2006-01-02", d.day, time.Local)
		if err != nil {
			continue // 날짜를 모르는 줄은 건드리지 않는다
		}
		// 날짜 칸과 기록한 때가 어긋날 수 있어(시간대를 옮긴 컴퓨터) 둘을 모두 덮는 구간으로 본다.
		first, last = min(first, start.UnixMilli()), max(last, start.AddDate(0, 0, 1).UnixMilli()-1)
		measured := slices.ContainsFunc(periods, func(p MetricPeriod) bool { return p.From <= last && (p.To == 0 || p.To > first) })
		if measured && d.day >= ago(MetricEventDays) || d.day >= unread && d.day >= ago(learnKeepDays) {
			continue
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// learnWaitsSince is since when a learning cleanup may still ask for injection rows, over the hosts that ever had one:
// from its horizon on (learnHorizon), and from the start of every session it may still read, since the material names
// what was injected into a session from its start. A session used in the last historyDays still has its marks
// (idleMarks): used again, it is read without getting those memories anew, so it counts too. waits is false when there
// never was a cleanup.
func (s *Store) learnWaitsSince(historyDays int) (since int64, waits bool, err error) {
	rows, err := s.db.Query(`SELECT DISTINCT host FROM learn_runs`)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return 0, false, err
		}
		hosts = append(hosts, host)
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	rows.Close() // 저장소의 연결은 하나다
	for i, host := range hosts {
		h, err := learnHorizon(s.db, s.nowMs(), host)
		if err != nil {
			return 0, false, err
		}
		used := min(h, s.Now().AddDate(0, 0, -historyDays).UnixMilli())
		if err := s.db.QueryRow(`SELECT MIN(?, COALESCE(MIN(started_at), ?)) FROM activity
			WHERE last_at>=? AND launcher='human' AND prompts>0 AND (?='' OR host=?)`, h, h, used, host, host).Scan(&h); err != nil {
			return 0, false, err
		}
		if i == 0 || h < since {
			since = h
		}
	}
	return since, len(hosts) > 0, nil
}

// totalInjects turns the injection events of the days that are due into totals and says how many rows went.
func (s *Store) totalInjects(historyDays int) (int, error) {
	days, err := s.oldInjectDays(historyDays)
	if err != nil {
		return 0, err
	}
	return s.inBatches(RetainInject, func(tx *sql.Tx, limit int) (int, bool, error) {
		if len(days) == 0 {
			return 0, true, nil
		}
		n, err := totalInjectsTx(tx, days[0].day, limit)
		if n < limit {
			days = days[1:]
		}
		return n, len(days) == 0, err
	})
}

// totalInjectsTx puts the totals of up to limit injection events of day in their place, one row for each host.
func totalInjectsTx(tx *sql.Tx, day string, limit int) (int, error) {
	rows, err := tx.Query(`SELECT id, at, kind, host, session, data FROM events WHERE day=? AND kind IN (?,?,?,?) LIMIT ?`,
		day, learnInjectKinds[0], learnInjectKinds[1], learnInjectKinds[2], learnInjectKinds[3], limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type hostTotals struct {
		InjectTotals
		at int64
	}
	byHost := map[string]*hostTotals{}
	var ids []int64
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.ID, &e.At, &e.Kind, &e.Host, &e.Session, &data); err != nil {
			return 0, err
		}
		e.Data = json.RawMessage(data)
		t := byHost[e.Host]
		if t == nil {
			t = &hostTotals{at: e.At}
			byHost[e.Host] = t
		}
		t.Add(e)
		t.at = max(t.at, e.At) // 합계의 시각은 마지막 줄의 것이다: 옛 시점의 DB를 다시 만들 때 앞선 시점에 섞이지 않는다
		ids = append(ids, e.ID)
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return 0, err
	}
	rows.Close()
	for _, host := range slices.Sorted(maps.Keys(byHost)) {
		b, err := json.Marshal(byHost[host].InjectTotals)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO events(at,day,kind,host,data) VALUES(?,?,?,?,?)`, byHost[host].at, day, EventDayInject, host, string(b)); err != nil {
			return 0, err
		}
	}
	list, _ := json.Marshal(ids)
	res, err := tx.Exec(`DELETE FROM events WHERE id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err == nil && int(n) != len(ids) {
		err = fmt.Errorf("injection totals of %s: %d rows read, %d removed", day, len(ids), n)
	}
	return len(ids), err
}

// ---- 세션 표시 ----

// 세션 표시는 표시 하나의 때로 판단하지 않는다: 오래 이어지는 세션이 처음에 받은 기억의 표시를 잃으면 같은 기억을 다시 받는다.
// 세션과 그 서브에이전트(「세션/agent id」)의 활동과 표시가 모두 오래됐을 때만 함께 지운다.

// idleSession is a host session, its subagents included, that nothing was written for since the limit.
type idleSession struct {
	host, session string
	rows          int
}

// rootSession is the SQL of the host session a session key belongs to.
const rootSession = `CASE WHEN instr(session,'/')>0 THEN substr(session,1,instr(session,'/')-1) ELSE session END`

// ofSession matches the rows of a host session and its subagents, with the arguments sessionArgs gives. '0' comes
// right after '/', so the keys from "<session>/" up to "<session>0" are exactly those that begin with "<session>/".
// The outer range is one the index on (host, session) can use; an OR alone would read every session of the host.
const ofSession = `host=? AND session>=? AND session<? AND (session=? OR session>=?)`

func sessionArgs(host, session string) []any {
	return []any{host, session, session + "0", session, session + "/"}
}

// idleMarks are the sessions whose marks are due to go: their last activity and latest mark are both older than
// historyDays. A session without an activity row is judged by its latest mark.
func (s *Store) idleMarks(historyDays int) ([]idleSession, error) {
	limit := s.Now().AddDate(0, 0, -historyDays).UnixMilli()
	rows, err := s.db.Query(`WITH
		m AS (SELECT host, `+rootSession+` AS root, COUNT(*) AS n, MAX(at) AS last FROM session_marks GROUP BY 1, 2),
		a AS (SELECT host, `+rootSession+` AS root, MAX(MAX(last_at, ended_at)) AS last FROM activity GROUP BY 1, 2)
		SELECT m.host, m.root, m.n FROM m LEFT JOIN a ON a.host=m.host AND a.root=m.root
		WHERE m.last<? AND COALESCE(a.last,0)<? ORDER BY m.last, m.host, m.root`, limit, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []idleSession
	for rows.Next() {
		var i idleSession
		if err := rows.Scan(&i.host, &i.session, &i.rows); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// pruneMarks removes the marks of the idle sessions and says how many.
func (s *Store) pruneMarks(historyDays int) (int, error) {
	idle, err := s.idleMarks(historyDays)
	if err != nil {
		return 0, err
	}
	limit := s.Now().AddDate(0, 0, -historyDays).UnixMilli()
	return s.inBatches(RetainMarks, func(tx *sql.Tx, most int) (int, bool, error) {
		total := 0
		for start := time.Now(); len(idle) > 0 && total < most && time.Since(start) < slowBatch/2; {
			n, err := pruneMarksTx(tx, idle[0], limit, most-total)
			if err != nil {
				return 0, false, err
			}
			total += n
			if total < most { // 다 지웠거나 그 사이에 되살아난 세션이다
				idle = idle[1:]
			}
		}
		return total, len(idle) == 0, nil
	})
}

// pruneMarksTx removes up to most marks of i, the oldest first, unless something was written for the session since it
// was listed.
func pruneMarksTx(tx *sql.Tx, i idleSession, limit int64, most int) (int, error) {
	args := sessionArgs(i.host, i.session)
	var lastMark, lastUse int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(at),0) FROM session_marks WHERE `+ofSession, args...).Scan(&lastMark); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(MAX(last_at, ended_at)),0) FROM activity WHERE `+ofSession, args...).Scan(&lastUse); err != nil {
		return 0, err
	}
	if max(lastMark, lastUse) >= limit {
		return 0, nil
	}
	res, err := tx.Exec(`DELETE FROM session_marks WHERE rowid IN (SELECT rowid FROM session_marks WHERE `+ofSession+` ORDER BY at LIMIT ?)`, append(args, most)...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
