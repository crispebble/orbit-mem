package memory

// 지표 수집의 저장 쪽(계획 T10, 명세 F-10·AC-32·34). 지표는 설정 metrics를 켰을 때만 남긴다. 사건에는 id·종류·범위 꼴·통로·수·시간만
// 넣고 기억·요청·대화의 글은 넣지 않는다. 원장에서 셀 수 있는 것(쓰기·되돌리기)은 사건을 만들지 않고 원장에서 센다.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/place"
)

// Kinds of the events that exist only for the usage metrics. They are written only while the collection is on, and
// the daily tidy removes them after MetricEventDays. What the events the features themselves read gain for the
// metrics is a field on them, never one of these kinds.
const (
	EventMetricPrefix      = "metric."
	EventMetricReset       = "metric.reset"        // 압축·clear: 그 세션의 「이미 넣은 기억」이 처음부터다
	EventMetricNudge       = "metric.nudge"        // 갈무리 줄(주입 사건을 남기지 않는 요청만)
	EventMetricChanges     = "metric.changes"      // 「바뀐 것」(주입 사건을 남기지 않는 세션 시작만)
	EventMetricBridge      = "metric.bridge"       // 읽기 다리가 새로 보거나 바뀐 것으로 본 파일 수
	EventMetricLearnReport = "metric.learn_report" // 정리 보고 한 번의 항목 종류별 적용·거절 수
)

// MetricEventDays is how long a metric event is kept.
const MetricEventDays = 180

// MetricsEnabled says whether the usage metrics are collected (Store.Metrics; off when unset).
func (s *Store) MetricsEnabled() bool { return s.Metrics != nil && s.Metrics() }

// RecordMetric keeps a metric event while the collection is on, and nothing otherwise. A failure to write is
// dropped: a metric never fails the work that made it. data must hold no words of a memory, a request or a
// conversation; the event's scope is left empty, since a scope names a product or a repository.
func (s *Store) RecordMetric(e Event, data any) {
	if s.Collecting() {
		e.Scope = ""
		_ = s.RecordEvent(e, data)
	}
}

// MetricPeriod is one stretch the collection was on, in Unix milliseconds: From included, To excluded (0 while
// it is still on).
type MetricPeriod struct {
	From int64 `json:"from"`
	To   int64 `json:"to,omitempty"`
}

// Has says whether at (ms) is in the period.
func (p MetricPeriod) Has(at int64) bool { return at >= p.From && (p.To == 0 || at < p.To) }

// The periods are in meta, not in events: the daily tidy removes old metric events and must not forget when the
// collection was on.
const metaMetricPeriods = "metrics.periods"

// MetricPeriods are the stretches the collection was on, oldest first.
func (s *Store) MetricPeriods() []MetricPeriod {
	var ps []MetricPeriod
	_ = json.Unmarshal([]byte(s.Meta(metaMetricPeriods)), &ps)
	return ps
}

// MarkMetrics keeps that the collection is on or off from now: on opens a period when none is open, off closes
// the open one. Otherwise nothing changes.
func (s *Store) MarkMetrics(on bool) error {
	return s.inTx(func(tx *sql.Tx) error {
		var raw string
		if err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, metaMetricPeriods).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var ps []MetricPeriod
		_ = json.Unmarshal([]byte(raw), &ps)
		open := len(ps) > 0 && ps[len(ps)-1].To == 0
		switch {
		case on && !open:
			ps = append(ps, MetricPeriod{From: s.nowMs()})
		case !on && open:
			ps[len(ps)-1].To = s.nowMs()
		default:
			return nil
		}
		b, err := json.Marshal(ps)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaMetricPeriods, string(b))
		return err
	})
}

// CloseOffMetrics closes the open collection period when the setting is off: config.json was edited by hand, and
// without this the writes made while it was off would be counted once it is turned on again. The daily tidy and
// stats call it; the hooks and the write paths do not. The period closes at the time of that call, which may be
// later than the edit, so only "config set metrics false" ends it at the moment of turning off. Turned off and on
// again by hand with neither in between, it stays open. A store no setting is wired to is left as it is.
// Metrics also answers off for a configuration that does not load, so the caller calls this only after one did.
func (s *Store) CloseOffMetrics() error {
	if s.Metrics == nil || s.Metrics() {
		return nil
	}
	if ps := s.MetricPeriods(); len(ps) == 0 || ps[len(ps)-1].To != 0 {
		return nil
	}
	return s.MarkMetrics(false)
}

// Collecting is MetricsEnabled for a caller about to write a metric: when the collection is on and no period is
// open (the setting was turned on by editing config.json), one opens now. Off, it reads and writes nothing. It is
// called before the event is recorded, so the event is inside the period.
func (s *Store) Collecting() bool {
	if !s.MetricsEnabled() {
		return false
	}
	if ps := s.MetricPeriods(); len(ps) == 0 || ps[len(ps)-1].To != 0 {
		_ = s.MarkMetrics(true)
	}
	return true
}

// LinkedHosts are the hosts that made a tool call in one of periods carrying a session that can be joined with
// the hooks': a session id not starting with madeUpPrefix, which marks the ids a server made up for itself.
func (s *Store) LinkedHosts(periods []MetricPeriod, madeUpPrefix string) ([]string, error) {
	b, err := json.Marshal(periods)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT DISTINCT host FROM events AS e
		WHERE substr(kind,1,?)=? AND host<>'' AND session<>'' AND substr(session,1,?)<>?
		AND EXISTS (SELECT 1 FROM json_each(?) AS p WHERE e.at>=json_extract(p.value,'$.from')
			AND (json_extract(p.value,'$.to') IS NULL OR e.at<json_extract(p.value,'$.to')))`,
		len(EventToolPrefix), EventToolPrefix, len(madeUpPrefix), madeUpPrefix, string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		out = append(out, host)
	}
	return out, rows.Err()
}

// SessionParents maps each session that carries an earlier one on by one of vias to that session, from the
// transcript cursors. It writes nothing.
func (s *Store) SessionParents(vias []string) (map[string]string, error) {
	b, err := json.Marshal(vias)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT session, parent_session FROM transcript_cursors
		WHERE parent_session<>'' AND parent_via IN (SELECT value FROM json_each(?)) ORDER BY updated_at`, string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var session, parent string
		if err := rows.Scan(&session, &parent); err != nil {
			return nil, err
		}
		out[session] = parent
	}
	return out, rows.Err()
}

// HousekeepingChange says whether a ledger line of this kind is upkeep and not a memory somebody wrote: the
// schema migration's and the import's settling of a place, the daily tidy's expiry and moves, a product rename,
// a review and the links. The metrics count these apart from the writes.
func HousekeepingChange(kind string) bool {
	switch kind {
	case ChangeMigrateSeat, ChangeImportSeat, ChangeExpire, ChangeMapMove, ChangeProductRename, ChangeReviewed, ChangeLink, ChangeUnlink:
		return true
	}
	return false
}

// PruneMetricEvents removes the metric events (EventMetricPrefix) older than days and says how many. The other
// events are left: ranking, the audit and the diagnosis read them.
func (s *Store) PruneMetricEvents(days int) (int, error) {
	before := s.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	res, err := s.db.Exec(`DELETE FROM events WHERE substr(kind,1,?)=? AND at<?`, len(EventMetricPrefix), EventMetricPrefix, before)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// Ways a memory was written, as the metrics count them.
const (
	WriteSave      = "save"      // 새 기억
	WriteEdit      = "edit"      // 고침
	WriteSupersede = "supersede" // 대체된 옛 기억
	WriteRemove    = "remove"    // 치움
	WriteRestore   = "restore"   // 지난 기억을 다시 현재값으로
	WritePin       = "pin"
	WriteUnpin     = "unpin"
)

// WriteEffect is what one change did to one memory: when (Day), by which way (Channel), how (Op), and the memory's
// kind and the form of its scope (ScopeForm).
type WriteEffect struct {
	At                            int64
	Day, Channel, Op, Kind, Scope string
}

// ScopeForm is the form of a scope without its name: user, product, repo or unknown.
func ScopeForm(scope string) string {
	switch {
	case scope == place.ScopeGlobal:
		return "user"
	case place.ProductOf(scope) != "":
		return "product"
	case strings.HasPrefix(scope, "project:"):
		return "repo"
	}
	return "unknown"
}

// WriteEffects says what each change of entries (oldest first, up to the newest line of the ledger) did to the
// memories it touched; now are those memories as they are. What a memory was after a change is the next change's
// before, else what it is now. Undo lines are not writes (they are counted as reverts), nor are upkeep lines
// (HousekeepingChange) and those of the removed harness lab; a memory that cannot be read any more is left out.
func WriteEffects(entries []LedgerEntry, now map[string]Memory) []WriteEffect {
	next := map[string]Memory{}
	var out []WriteEffect
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		after := func(id string) (Memory, bool) {
			if m, ok := next[id]; ok {
				return m, true
			}
			m, ok := now[id]
			return m, ok
		}
		if e.ProposalKind != ChangeRevert && e.ProposalKind != LedgerKindLab && !HousekeepingChange(e.ProposalKind) {
			add := func(op string, m Memory) {
				out = append(out, WriteEffect{At: e.At, Day: e.Day, Channel: e.Channel, Op: op, Kind: m.Kind, Scope: ScopeForm(m.Scope)})
			}
			heir := false // 핵심 기억을 대체한 변경: 새 기억이 pin을 이은 것은 따로 올린 것이 아니다
			for _, b := range e.Before.Memories {
				a, ok := after(b.ID)
				if !ok {
					continue
				}
				switch {
				case a.State == StateSuperseded && b.State != StateSuperseded:
					add(WriteSupersede, b)
					heir = heir || b.Pinned
				case a.State == StateRemoved && b.State != StateRemoved:
					add(WriteRemove, b)
				case a.State == StateCurrent && b.State != StateCurrent:
					add(WriteRestore, a)
				case a.Title != b.Title || a.Body != b.Body || a.Kind != b.Kind || a.Scope != b.Scope || a.Topic != b.Topic || !slices.Equal(a.Tags, b.Tags):
					add(WriteEdit, a)
				}
				if a.State == StateCurrent && b.State == StateCurrent && a.Pinned != b.Pinned {
					if a.Pinned {
						add(WritePin, a)
					} else {
						add(WriteUnpin, a)
					}
				}
			}
			for _, id := range e.Before.Created {
				if a, ok := after(id); ok {
					add(WriteSave, a)
					if a.Pinned && !heir {
						add(WritePin, a)
					}
				}
			}
		}
		for _, b := range e.Before.Memories {
			next[b.ID] = b
		}
	}
	return out
}

// learnMetric is one item kind of a cleanup report in its metric event.
type learnMetric struct {
	Kind     string         `json:"kind"`
	Applied  int            `json:"applied"`
	Pending  int            `json:"pending,omitempty"` // 서버에 맡겼고 결과를 모른다
	Rejected map[string]int `json:"rejected,omitempty"`
}

// recordLearnMetric keeps what became of the items of one report: counts by item kind and reject reason, the run
// and the ledger line of its change. An item kind is the agent's own string, so one that is not in LearnKinds is
// counted as "unknown" and its text is not kept. away are the items that went to the server: their ledger line is not here.
func (s *Store) recordLearnMetric(runID string, items []LearnItem, results []LearnItemResult, away []int) {
	if !s.MetricsEnabled() {
		return
	}
	by := map[string]*learnMetric{}
	change := ""
	for i, res := range results {
		kind := items[i].Kind
		if !slices.Contains(LearnKinds, kind) {
			kind = "unknown"
		}
		m := by[kind]
		if m == nil {
			m = &learnMetric{Kind: kind}
			by[kind] = m
		}
		if res.Applied {
			m.Applied++
			if len(res.LedgerIDs) > 0 && !slices.Contains(away, i) {
				change = res.LedgerIDs[0]
			}
			continue
		}
		if res.State != "" {
			m.Pending++
			continue
		}
		if m.Rejected == nil {
			m.Rejected = map[string]int{}
		}
		m.Rejected[res.Reason]++
	}
	list := []learnMetric{}
	for _, k := range append(slices.Clone(LearnKinds), "unknown") {
		if m := by[k]; m != nil {
			list = append(list, *m)
		}
	}
	s.RecordMetric(Event{Kind: EventMetricLearnReport}, map[string]any{"run": runID, "changeId": change, "items": list})
}
