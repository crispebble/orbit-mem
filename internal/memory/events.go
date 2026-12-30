package memory

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// Event kinds. A new metric adds a kind and its data; the table stays.
const (
	EventInjectSessionStart = "inject.session_start"
	EventInjectPrompt       = "inject.prompt"
	EventInjectDelivered    = "inject.delivered" // 호스트가 회상을 모델 요청에 실었다고 알려 옴(Orbit Code)
	EventInjectTool         = "inject.tool"      // 도구 호출 직전에 넣음(PreToolUse)
	EventInjectSubagent     = "inject.subagent"  // 서브에이전트 시작에 넣음(SubagentStart, 세션 키는 「세션/agent_id」)
	EventToolPrefix         = "tool."
	EventHostFail           = "host.fail" // 오류나 시간 초과로 끝난 호스트 동작(자료 {op, code})
	EventProposalDecided    = "proposal.decided"
	EventCorrection         = "correction"
	EventMemoryUsed         = "memory.used"   // 세션 끝 회고가 넣은 기억마다 낸 사용 판정
	EventSourceCheck        = "source.check"  // 근거 파일이 바뀐 기억의 판정(제안하지 않은 것 포함)
	EventLegacyJudged       = "legacy.judged" // 옮겨 온 옛 기억 하나의 판정(그대로 둠 포함)
)

// Usage verdicts of a memory put into a session.
const (
	UsageFollowed   = "followed"   // 따름
	UsageViolated   = "violated"   // 어김
	UsageIrrelevant = "irrelevant" // 상관없음
)

var UsageVerdicts = []string{UsageFollowed, UsageViolated, UsageIrrelevant}

const eventsSchema = `
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, day TEXT NOT NULL, kind TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT '', session TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '',
  data TEXT NOT NULL DEFAULT '{}');
CREATE INDEX IF NOT EXISTS events_day ON events(day, kind);
CREATE INDEX IF NOT EXISTS events_session ON events(session) WHERE session <> '';
`

// Tool records are the events of tool calls (EventToolPrefix) and of failed operations (EventHostFail). A store with a Room
// keeps only those among its newest events.
const (
	recentEvents     = 2000 // 종류와 상관없이 센다: 다른 사건이 섞여 있으면 남는 도구 기록은 그만큼 적다
	toolRecordsBatch = 5000 // 한 트랜잭션이 훑는 사건의 수. 오래 쌓인 DB에서도 요청 하나가 오래 걸리지 않게 한다
)

// Event is one thing that happened on this computer, kept for the metrics.
type Event struct {
	ID      int64           `json:"id"`
	At      int64           `json:"at"`
	Day     string          `json:"day"` // 비우면 기록 시각의 날짜. 회고가 남기는 사건은 대상 날짜
	Kind    string          `json:"kind"`
	Host    string          `json:"host,omitempty"`
	Session string          `json:"session,omitempty"`
	Scope   string          `json:"scope,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// RecordEvent stores an event with its kind-specific data. One there is no room for (Room) is dropped without an error: a
// find must not fail because it could not be counted. A store with a Room keeps only the tool records
// (EventToolPrefix, EventHostFail) among its newest 2,000 events of any kind: each event takes away the one that is no longer
// among them, or a batch where many are left from before, and those stay away when the event itself is dropped.
func (s *Store) RecordEvent(e Event, data any) error {
	if e.At == 0 {
		e.At = s.nowMs()
	}
	if e.Day == "" {
		e.Day = Day(s.Now())
	}
	b := []byte("{}")
	if data != nil {
		var err error
		if b, err = json.Marshal(data); err != nil {
			return err
		}
	}
	const insert = `INSERT INTO events(at,day,kind,host,session,scope,data) VALUES(?,?,?,?,?,?,?)`
	args := []any{e.At, e.Day, e.Kind, e.Host, e.Session, e.Scope, string(b)}
	if s.Room == nil {
		_, err := s.db.Exec(insert, args...)
		return err
	}
	// inTx를 쓰지 않는다: 사건은 기억을 바꾸지 않아 지키는 기억을 볼 까닭이 없고, 자리가 없다는 답과 다른 오류를 갈라야 한다
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, _, err := pruneToolRecordsTx(tx, recentEvents); err != nil {
		return err
	}
	// 넣은 것만 되돌릴 자리: 사건이 들어가지 못해도 지운 것은 남아야 찬 계정이 자리를 되찾는다
	if _, err := tx.Exec(`SAVEPOINT event`); err != nil {
		return err
	}
	if _, err := tx.Exec(insert, args...); err != nil {
		return err
	}
	if fits(tx, s.Room) != nil {
		if _, err := tx.Exec(`ROLLBACK TO event`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PruneToolRecords deletes a batch of the tool records a store with a Room no longer keeps (RecordEvent). more says that there
// may be others: call it again. The local product keeps them all and does not call it.
func (s *Store) PruneToolRecords() (more bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		_, more, err = pruneToolRecordsTx(tx, recentEvents)
		return err
	})
	return more, err
}

// pruneToolRecordsTx deletes the tool records that are not among the newest recent events of any kind, the one about to come
// counted, and says how many it deleted. It looks at no more than toolRecordsBatch events, from the oldest on; more says that it stopped there.
//
// 어디까지 지웠는지를 meta에 적고 거기서부터 id 차례로 본다. 그래서 지우지 않는 사건이 앞에 아무리 쌓여 있어도 다시 훑지 않고, 다
// 지운 뒤에는 사건 하나에 줄 하나만 본다.
func pruneToolRecordsTx(tx *sql.Tx, recent int64) (deleted int64, more bool, err error) {
	const metaPruned = "events.tool_pruned"
	var next, pruned int64
	if err := tx.QueryRow(`SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='events'),0)+1,
		COALESCE((SELECT CAST(value AS INTEGER) FROM meta WHERE key=?),0)`, metaPruned).Scan(&next, &pruned); err != nil {
		return 0, false, err
	}
	last := next - recent
	if last <= pruned {
		return 0, false, nil
	}
	end := min(last, pruned+toolRecordsBatch)
	res, err := tx.Exec(`DELETE FROM events WHERE id>? AND id<=? AND (kind=? OR substr(kind,1,?)=?)`,
		pruned, end, EventHostFail, len(EventToolPrefix), EventToolPrefix)
	if err != nil {
		return 0, false, err
	}
	if deleted, err = res.RowsAffected(); err != nil {
		return 0, false, err
	}
	_, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaPruned, end)
	return deleted, end < last, err
}

// EventFilter selects events by day range (inclusive) and kind prefix.
type EventFilter struct {
	FromDay, ToDay string
	KindPrefix     string
}

// Events returns matching events, oldest first.
func (s *Store) Events(f EventFilter) ([]Event, error) {
	q := `SELECT id,at,day,kind,host,session,scope,data FROM events WHERE day>=? AND day<=?`
	args := []any{f.FromDay, f.ToDay}
	if f.KindPrefix != "" {
		q += ` AND substr(kind,1,?)=?`
		args = append(args, len(f.KindPrefix), f.KindPrefix)
	}
	rows, err := s.db.Query(q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.ID, &e.At, &e.Day, &e.Kind, &e.Host, &e.Session, &e.Scope, &data); err != nil {
			return nil, err
		}
		e.Data = json.RawMessage(data)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ClipRunes cuts s to n characters with an ellipsis.
func ClipRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// Usage counts a memory's usage verdicts.
type Usage struct {
	Followed   int `json:"followed"`
	Violated   int `json:"violated"`
	Irrelevant int `json:"irrelevant"`
}

// UsageCounts counts the usage verdicts of each memory over days from..to (inclusive).
func (s *Store) UsageCounts(from, to string) (map[string]Usage, error) {
	evs, err := s.Events(EventFilter{FromDay: from, ToDay: to, KindPrefix: EventMemoryUsed})
	if err != nil {
		return nil, err
	}
	out := map[string]Usage{}
	for _, e := range evs {
		var d struct {
			MemoryID string `json:"memoryId"`
			Verdict  string `json:"verdict"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.MemoryID == "" {
			continue
		}
		u := out[d.MemoryID]
		switch d.Verdict {
		case UsageFollowed:
			u.Followed++
		case UsageViolated:
			u.Violated++
		case UsageIrrelevant:
			u.Irrelevant++
		}
		out[d.MemoryID] = u
	}
	return out, nil
}
