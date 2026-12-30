package memory

import (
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
// find must not fail because it could not be counted.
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
	if _, err := tx.Exec(insert, args...); err != nil {
		return err
	}
	if fits(tx, s.Room) != nil {
		return nil
	}
	return tx.Commit()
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
