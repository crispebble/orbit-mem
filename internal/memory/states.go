package memory

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/place"
)

// StatesOf reads the state (current, superseded, removed) of each memory in ids, in one query.
// An id the DB does not have (forgotten, or never kept) is left out of the result; no ids give an empty map.
// It reads what the memory is now: a volatile memory past its days keeps its state here (it is not marked
// stale by the day passing), so it reads as it was saved.
func (s *Store) StatesOf(ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT id, state FROM memories WHERE id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		out[id] = state
	}
	return out, rows.Err()
}

// The states memories had before schema 8. They are never written: only legacyState, legacyStateFilter and the
// schema 8 migration (schema8.go) name them.
const (
	legacyCandidate = "candidate" // 후보: AI가 배운 것
	legacyConfirmed = "confirmed" // 확정
	legacyStale     = "stale"     // 낡음: 대체됐거나(후계 있음) 만료·수동 낡음·후보 기한(후계 없음)
	legacyHidden    = "hidden"    // 거절한 후보
)

// legacyState is the state of schema 8 for a state read from a record written before it (a version snapshot, a
// ledger line's before, an export line): confirmed and candidate are current, stale is superseded when the memory
// names a successor (hasSuccessor, its SupersededBy) and removed when it does not, hidden is removed.
// A state of schema 8 comes back as it is, and so does an unknown one, for the caller to
// refuse. Every reader of an old record goes through decodeSnapshot or decodeLedgerBefore, which call it, so an
// old value is never written back (계획 P-3).
func legacyState(old string, hasSuccessor bool) string {
	switch old {
	case legacyConfirmed, legacyCandidate:
		return StateCurrent
	case legacyStale:
		if hasSuccessor {
			return StateSuperseded
		}
		return StateRemoved
	case legacyHidden:
		return StateRemoved
	}
	return old
}

// snapshotCurrentSQL is the SQL test that a memory_versions row (table alias alias) holds a snapshot that reads
// as current: legacyState in SQL, for the queries that look into snapshots without decoding them (snapshots are
// never written again, so old ones keep confirmed and candidate).
func snapshotCurrentSQL(alias string) string {
	return "json_extract(" + alias + ".snapshot,'$.state') IN ('" + StateCurrent + "','" + legacyConfirmed + "','" + legacyCandidate + "')"
}

// legacyStateFilter reads a list of states a caller asked to find by (a v1 host contract, an old command line),
// where the names before schema 8 may appear: stale asks for both superseded and removed, as it held both. The
// result has no repeats and keeps the order of first appearance; an unknown name is kept for the caller to refuse.
func legacyStateFilter(states []string) []string {
	var out []string
	add := func(st string) {
		if !slices.Contains(out, st) {
			out = append(out, st)
		}
	}
	for _, st := range states {
		if st == legacyStale {
			add(StateSuperseded)
			add(StateRemoved)
			continue
		}
		add(legacyState(st, false))
	}
	return out
}

// LegacyStateFilter is legacyStateFilter for the callers outside the package (the MCP server and the command
// line, which still accept the state names of before schema 8 for one release).
func LegacyStateFilter(states []string) []string { return legacyStateFilter(states) }

// ValidState says whether st is a state of schema 8.
func ValidState(st string) bool { return slices.Contains(States, st) }

// Kind groups (「종류 무리」): a new memory replaces an old one only in the same group.
// Rules and decisions are one group; facts and lessons are a group each. Journals have none.
const (
	GroupRule   = "rule"   // 규칙·결정
	GroupFact   = "fact"   // 사실
	GroupLesson = "lesson" // 교훈
)

// KindGroup is the kind group of kind, or "" for a kind in no group (journal, or an unknown kind).
func KindGroup(kind string) string {
	switch kind {
	case KindRule, KindDecision:
		return GroupRule
	case KindFact:
		return GroupFact
	case KindLesson:
		return GroupLesson
	}
	return ""
}

// seatOf is the topic seat a memory holds (memories.topic_seat, 계획 P-5): "scope|group|topic" for a current,
// not volatile memory with a topic and a kind group whose trust (the highest of its sources) can be believed,
// else "". The seat of a product:? memory has its folder at the end: it applies to that folder only. A partial unique index on the column keeps one seat holder per place, so "the current value of a
// topic is one" is held by the DB and not only by the code that writes. trust is the memory's trust as
// memoryTrustTx reads it (agent when it has no source).
func seatOf(m Memory, trust string) string {
	group := KindGroup(m.Kind)
	// 믿음 등급이 자리를 가르는 것은 쓰기 규칙 표의 믿음 칸(rules.go writePolicy의 Seat)이다: 통로와 상관없다.
	if m.State != StateCurrent || m.Retention == RetentionVolatile || m.Topic == "" || group == "" || !writePolicy(ChannelCLI, OpAdd, trust).Seat {
		return ""
	}
	seat := m.Scope + "|" + group + "|" + m.Topic
	if m.Scope == place.ScopeUnknown && m.Project != "" { // 「이 폴더에서만」은 폴더마다 다른 자리다
		seat += "|" + m.Project
	}
	return seat
}

// sameScopeSQL is the condition that a memory applies to the same place as another with the arguments (scope, project):
// the same scope and, for product:?, whose scope value every folder shares, the same folder.
const sameScopeSQL = `scope=? AND (scope<>'` + place.ScopeUnknown + `' OR project=?)`

// decodeSnapshot reads a memory as a version snapshot or a ledger line's before holds it (JSON), with its state
// read by legacyState. It is the only reader of those records, so a state of before schema 8 never comes back
// out of them.
func decodeSnapshot(raw []byte) (Memory, error) {
	var m Memory
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	m.State = legacyState(m.State, m.SupersededBy != "")
	return m, nil
}

// decodeLedgerBefore reads a ledger line's before (JSON) with the state of each memory read by legacyState, as
// decodeSnapshot reads one. An empty or broken text gives an empty before, as the readers of the ledger took it.
func decodeLedgerBefore(raw string) LedgerBefore {
	var b LedgerBefore
	if json.Unmarshal([]byte(raw), &b) != nil {
		return LedgerBefore{}
	}
	for i := range b.Memories {
		b.Memories[i].State = legacyState(b.Memories[i].State, b.Memories[i].SupersededBy != "")
	}
	return b
}

// LegacyState is legacyState for the callers outside the package that read a state written before schema 8
// (internal/bench, internal/metrics).
func LegacyState(old string, hasSuccessor bool) string { return legacyState(old, hasSuccessor) }
