package memory

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// 스키마 8(명세 · orbit-mem 2판 13절, 계획 T1·P-1~P-7·P-16). 기억 상태를 current·superseded·removed 셋으로 바꾸고,
// 원장을 제안 없는 변경도 담는 꼴로 다시 만들고, 같은 자리 현재값이 하나뿐임을 DB가 지키게 한다.
//
// 지키는 것(이전이 끝났을 때, 어떤 순서·실패에서도):
//   - 기억 수와 id 집합이 이전 전과 같다(줄을 지우거나 만들지 않는다). 상태만 대응표로 바뀌고, 겹친 현재값의 진 쪽만
//     superseded로, 그 상시 핵심 자리를 이은 쪽만 pin으로 새 판을 쌓는다. 한 기억은 많아야 한 번 고쳐진다.
//   - 진 쪽의 상시 핵심 자리는 끝에 남은 현재값이 잇거나, 못 잇는 까닭이 그 조정 줄의 notes.pin_dropped에 남는다(AC-40).
//     말없이 사라지지 않는다.
//   - 원장 줄 수 = 이전 전 줄 수 + 조정 줄 수. 원장을 다시 만들기 전후 줄 수가 다르면 이전 전체가 되돌아간다.
//   - 이전 전 원장 줄의 before(되돌릴 자료)는 글자 그대로 남는다. 읽을 때 decodeLedgerBefore가 옛 상태를 푼다.
//   - 판 이력(memory_versions)은 다시 쓰지 않는다. 상태만 바꾼 기억은 판도 고친 시각도 그대로다(P-7: 판을 올리면 이전 전
//     원장 줄이 모두 「뒤에 다시 바뀜」이 되어 되돌릴 수 없다).
//   - 같은 자리(범위·종류 무리·주제)의 현재값은 하나다. 부분 유일 색인 memories_topic_seat를 이전 끝에 만들어, 조정이
//     빠뜨린 겹침이 있으면 이전이 실패한다.
//   - 옛 상태 값은 다시 써지지 않는다: memories 넣기·고치기 트리거가 새 상태 셋이 아닌 값을 RAISE(ABORT)로 막는다(P-4).
//     이전 뒤에도 떠 있는 옛 판 프로세스의 쓰기는 기억을 숨기는 대신 분명한 오류가 된다.
//
// 실패 경로: 모든 단계가 migrate의 한 트랜잭션 안이고, 변환은 잠금 안에서 읽은 판이 8보다 낮을 때만 돈다(backfill6Tx
// 선례). 중간 실패는 DB를 이전 전 그대로 두고 다음 쓰기 열기가 다시 시도한다. 두 프로세스가 함께 열어도 잠금을 먼저 잡은
// 쪽만 변환하고, 다음 쪽은 판 8을 읽고 건너뛴다.
//
// 되돌리는 법: 0.22 실행 파일은 판 8 DB를 열지 않는다(ErrSchemaNewer). 되돌리려면 Open이 이전 전에 남긴 사본
// (backups/의 before-schema)을 손으로 memory.db 자리에 복사하고 옛 실행 파일을 쓴다. backup restore로는 되지 않는다: 옛 판은
// 판 8 DB를 열지 못해 거절하고, 이 판은 되살린 사본을 곧바로 다시 8로 올린다. 사본 뒤의 변경은 잃는다. 겹친 현재값 조정
// 하나만 되돌리려면 그 원장 줄(ChangeMigrateSeat)을 되돌린다.

// schema8Ledger is the ledger as schema 8 makes it. proposal_id may be NULL: a change that no proposal made
// (recordChangeTx) has none. The columns after reverted_by say who made the change and how (LedgerEntry).
// An older process that names its columns in an INSERT still works: every new column has a default.
const schema8Ledger = `CREATE TABLE IF NOT EXISTS ledger (
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, day TEXT NOT NULL, proposal_id TEXT, proposal_kind TEXT NOT NULL,
  target_kind TEXT NOT NULL, targets TEXT NOT NULL DEFAULT '[]', observe TEXT NOT NULL DEFAULT '[]',
  change TEXT NOT NULL DEFAULT '', basis TEXT NOT NULL DEFAULT '', before TEXT NOT NULL DEFAULT '{}',
  verdict TEXT NOT NULL, evidence INTEGER NOT NULL DEFAULT 0, observation TEXT NOT NULL DEFAULT '{}', judged_at INTEGER NOT NULL DEFAULT 0,
  lesson_id TEXT NOT NULL DEFAULT '', revert_of TEXT NOT NULL DEFAULT '', reverted_by TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL DEFAULT '', session TEXT NOT NULL DEFAULT '', host TEXT NOT NULL DEFAULT '',
  connection TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS ledger_at ON ledger(at);
`

// schema8Guards are the objects schema 8 keeps on every write open (idempotent): the state triggers and the
// unique index of the topic seats. The index is made after the migration settled the seats, so a place still
// held twice fails the migration.
var schema8Guards = `
CREATE TRIGGER IF NOT EXISTS memories_state_insert BEFORE INSERT ON memories
  WHEN NEW.state NOT IN ('` + StateCurrent + `','` + StateSuperseded + `','` + StateRemoved + `') BEGIN
  SELECT RAISE(ABORT, 'orbit-mem schema 8: memories.state must be current, superseded or removed; restart the sessions that run an older orbit-mem');
END;
CREATE TRIGGER IF NOT EXISTS memories_state_update BEFORE UPDATE OF state ON memories
  WHEN NEW.state NOT IN ('` + StateCurrent + `','` + StateSuperseded + `','` + StateRemoved + `') BEGIN
  SELECT RAISE(ABORT, 'orbit-mem schema 8: memories.state must be current, superseded or removed; restart the sessions that run an older orbit-mem');
END;
CREATE UNIQUE INDEX IF NOT EXISTS memories_topic_seat ON memories(topic_seat) WHERE topic_seat <> '';
PRAGMA user_version=8;
`

// schema8DroppedTables are the tables only the approval gates used (명세 · orbit-mem 2판 8절, 계획 P-6).
var schema8DroppedTables = []string{"confirm_waits", "utterances", "utterance_shingles", "supersede_reverts"}

// InferredTag is the tag the schema 8 migration puts on the memories that were candidates (what an AI learned
// and nobody confirmed): schema 8 has no candidate state, and the tag keeps that the memory was the AI's
// inference (명세 · orbit-mem 2판 13절 「AI 추론」 표시). The source rows stay as they were.
const InferredTag = "AI 추론"

// SeatAdjust is one current value the schema 8 migration superseded because a newer memory held its place
// (Reason "seat") or because it was the older side of an open conflict mark (Reason "conflict").
type SeatAdjust struct {
	Loser    string `json:"loser"`
	Winner   string `json:"winner"`
	Reason   string `json:"reason"`
	Seat     string `json:"seat,omitempty"`
	LedgerID string `json:"ledgerId"`
}

// seatAdjust is a SeatAdjust whose ledger line is not written yet: loser as it was before, and winner.
type seatAdjust struct {
	loser, winner Memory
	reason, seat  string
}

// markInferred puts InferredTag on the tags of a memory that was a candidate, keeping the tag limit (maxTags): when
// the tags are full, the oldest tag (the first) moves to the aliases, which still find the memory (at a lower
// weight than a tag, aliasWeight), so no word that found the memory is lost. When the aliases are full too (MaxAliases) or the tag is too long for an
// alias, nothing changes and the memory goes without the mark (changed false). A memory that has the mark already
// is left as it is.
func markInferred(tags, aliases []string) (newTags, newAliases []string, changed bool) {
	if slices.Contains(tags, InferredTag) {
		return tags, aliases, false
	}
	if len(tags) < maxTags {
		return append(slices.Clone(tags), InferredTag), aliases, true
	}
	oldest := tags[0]
	if len(aliases) >= MaxAliases || utf8.RuneCountInString(oldest) > MaxAliasRunes {
		return tags, aliases, false
	}
	if !slices.Contains(aliases, oldest) {
		aliases = append(slices.Clone(aliases), oldest)
	}
	return append(slices.Clone(tags[1:maxTags]), InferredTag), aliases, true
}

// metaSchema8Report is the meta key holding the migration's report (JSON of Schema8Report), written once by
// the process that migrated.
const metaSchema8Report = "schema8.report"

// Schema8Report is what the schema 8 migration did, kept in meta for the migration report.
type Schema8Report struct {
	Before   map[string]int `json:"before"`   // 옛 상태별 수
	After    map[string]int `json:"after"`    // 새 상태별 수
	Stale    [2]int         `json:"stale"`    // 옛 stale 가운데 후계 있음·없음
	Ledger   [2]int         `json:"ledger"`   // 원장 줄 수: 다시 만들기 전·이전 끝
	Adjusted []SeatAdjust   `json:"adjusted"` // 겹친 현재값 조정
}

// Moved says the migration had memories to move (a database that was empty when it was migrated has nothing to tell).
func (r Schema8Report) Moved() bool {
	n := 0
	for _, c := range r.Before {
		n += c
	}
	return n > 0
}

// Schema8ReportOf reads the report the schema 8 migration left, if any.
func (s *Store) Schema8ReportOf() (Schema8Report, bool) {
	var r Schema8Report
	raw := s.Meta(metaSchema8Report)
	if raw == "" || json.Unmarshal([]byte(raw), &r) != nil {
		return r, false
	}
	return r, true
}

// migrate8Tx is the 7 → 8 conversion, in migrate's transaction, at now (ms). It runs only when the version read
// under the write lock is below 8.
func migrate8Tx(tx *sql.Tx, now int64) error {
	var rep Schema8Report
	var err error
	if rep.Before, err = stateCountsTx(tx); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FILTER (WHERE superseded_by<>''), COUNT(*) FILTER (WHERE superseded_by='') FROM memories WHERE state=?`,
		legacyStale).Scan(&rep.Stale[0], &rep.Stale[1]); err != nil {
		return err
	}
	var memories int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&memories); err != nil {
		return err
	}
	if rep.Ledger[0], err = rebuildLedgerTx(tx); err != nil {
		return err
	}
	if err := mapStatesTx(tx); err != nil {
		return err
	}
	pairs, err := settleConflictPairsTx(tx, now)
	if err != nil {
		return err
	}
	seats, err := settleSeatsTx(tx, now)
	if err != nil {
		return err
	}
	// 핵심 자리는 대체가 모두 끝난 뒤에 잇는다. 먼저 이으면 이은 기억의 고친 때가 지금이 되어 다음 승부를 이기고(P-16은 이전
	// 전의 때로 가른다), 아직 대체하지 않은 진 쪽까지 한도에 들고, 사슬에서 거쳐 가는 기억에 pin이 남는다.
	if rep.Adjusted, err = recordAdjustsTx(tx, append(pairs, seats...), now); err != nil {
		return err
	}
	for _, t := range schema8DroppedTables {
		if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + t); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(schema8Guards); err != nil {
		return fmt.Errorf("schema 8 guards (a place still held twice?): %w", err)
	}
	var after int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&after); err != nil {
		return err
	}
	if after != memories {
		return fmt.Errorf("schema 8: %d memories before, %d after", memories, after)
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&rep.Ledger[1]); err != nil {
		return err
	}
	if rep.Ledger[1] != rep.Ledger[0]+len(rep.Adjusted) {
		return fmt.Errorf("schema 8: ledger has %d lines, want %d + %d", rep.Ledger[1], rep.Ledger[0], len(rep.Adjusted))
	}
	if rep.After, err = stateCountsTx(tx); err != nil {
		return err
	}
	raw, _ := json.Marshal(rep)
	_, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaSchema8Report, string(raw))
	return err
}

func stateCountsTx(tx *sql.Tx) (map[string]int, error) {
	rows, err := tx.Query(`SELECT state, COUNT(*) FROM memories GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// rebuildLedgerTx makes the ledger table schema 8's (schema8Ledger) when it is not yet: SQLite cannot drop NOT
// NULL with ALTER, so the rows move to a new table with their rowid (the ledger orders by it) and the columns
// both tables have; every old line gets connection local. It returns the number of lines, and fails when the
// new table does not hold the same number as the old one.
func rebuildLedgerTx(tx *sql.Tx) (int, error) {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&n); err != nil {
		return 0, err
	}
	var notNull, notes int
	if err := tx.QueryRow(`SELECT COALESCE(SUM("notnull"),0) FROM pragma_table_info('ledger') WHERE name='proposal_id'`).Scan(&notNull); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ledger') WHERE name='notes'`).Scan(&notes); err != nil {
		return 0, err
	}
	if notNull == 0 && notes == 1 {
		return n, nil
	}
	rows, err := tx.Query(`SELECT name FROM pragma_table_info('ledger') ORDER BY cid`)
	if err != nil {
		return 0, err
	}
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return 0, err
		}
		if c != "connection" {
			cols = append(cols, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	list := strings.Join(cols, ",")
	stmts := []string{
		strings.Replace(strings.Split(schema8Ledger, ";")[0], "ledger (", "ledger_v8 (", 1),
		`INSERT INTO ledger_v8(rowid,` + list + `,connection) SELECT rowid,` + list + `,'` + ConnectionLocal + `' FROM ledger`,
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return 0, fmt.Errorf("schema 8 ledger: %w", err)
		}
	}
	var moved int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ledger_v8`).Scan(&moved); err != nil {
		return 0, err
	}
	if moved != n {
		return 0, fmt.Errorf("schema 8 ledger: %d lines before, %d after", n, moved)
	}
	for _, q := range []string{`DROP TABLE ledger`, `ALTER TABLE ledger_v8 RENAME TO ledger`, `CREATE INDEX IF NOT EXISTS ledger_at ON ledger(at)`} {
		if _, err := tx.Exec(q); err != nil {
			return 0, fmt.Errorf("schema 8 ledger: %w", err)
		}
	}
	return n, nil
}

// mapStatesTx puts every memory in its schema 8 state by legacyState's table, without a new version or a new
// updated_at (P-7). A candidate also gets InferredTag. The late index marks the UPDATEs leave are taken out again
// for the memories whose indexed text did not change (all but the candidates, whose tags did).
func mapStatesTx(tx *sql.Tx) error {
	late := map[string]bool{}
	rows, err := tx.Query(`SELECT memory_id FROM memory_index_late`)
	if err != nil && !noIndexTable(err) {
		return err
	}
	if err == nil {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			late[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	// 후보에 「AI 추론」 태그를 단다. 태그 칸이 JSON 배열이 아니면 그 태그 하나로 둔다.
	cands, err := tx.Query(`SELECT id, tags, aliases FROM memories WHERE state=?`, legacyCandidate)
	if err != nil {
		return err
	}
	type tagged struct{ id, tags, aliases string }
	var marks []tagged
	for cands.Next() {
		var id, tags, aliases string
		if err := cands.Scan(&id, &tags, &aliases); err != nil {
			cands.Close()
			return err
		}
		var ts []string
		_ = json.Unmarshal([]byte(tags), &ts)
		nt, na, changed := markInferred(ts, parseAliases(aliases))
		if !changed {
			continue
		}
		b, _ := json.Marshal(nonNil(nt))
		marks = append(marks, tagged{id, string(b), aliasesJSON(na)})
	}
	cands.Close()
	if err := cands.Err(); err != nil {
		return err
	}
	for _, m := range marks {
		if _, err := tx.Exec(`UPDATE memories SET tags=?, aliases=? WHERE id=?`, m.tags, m.aliases, m.id); err != nil {
			return err
		}
		late[m.id] = true // 태그·별칭이 색인 글에 들어가므로 다시 색인한다
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE memories SET state=? WHERE state IN (?,?)`, []any{StateCurrent, legacyConfirmed, legacyCandidate}},
		{`UPDATE memories SET state=? WHERE state=? AND superseded_by<>''`, []any{StateSuperseded, legacyStale}},
		{`UPDATE memories SET state=? WHERE state=?`, []any{StateRemoved, legacyStale}},
		{`UPDATE memories SET state=? WHERE state=?`, []any{StateRemoved, legacyHidden}},
	} {
		if _, err := tx.Exec(q.sql, q.args...); err != nil {
			return err
		}
	}
	var unknown int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE state NOT IN (?,?,?)`, StateCurrent, StateSuperseded, StateRemoved).Scan(&unknown); err != nil {
		return err
	}
	if unknown > 0 {
		// 대응표에 없는 상태는 어느 쪽으로 옮겨도 그 기억의 뜻을 바꾼다: 멈추고 이전 전 그대로 둔다.
		return fmt.Errorf("schema 8: %d memories have a state the migration does not know", unknown)
	}
	keep := make([]string, 0, len(late))
	for id := range late {
		keep = append(keep, id)
	}
	list, _ := json.Marshal(keep)
	_, err = tx.Exec(`DELETE FROM memory_index_late WHERE memory_id NOT IN (SELECT value FROM json_each(?))`, string(list))
	if noIndexTable(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// 태그를 바꾼 후보는 이 트랜잭션에서 다시 색인한다: 이전 뒤 첫 찾기가 옛 색인 글을 보지 않게.
	for _, m := range marks {
		if err := indexTx(tx, m.id); err != nil {
			return err
		}
	}
	return nil
}

// settleConflictPairsTx settles every open conflict mark whose two sides are both current: the side changed
// later (updated_at, then created_at, then id) stays current and the other is superseded by it (명세 13절,
// P-16: no exception). The mark is closed as resolved by the migration. A pair whose side an earlier pair
// already superseded is left to the seat pass.
func settleConflictPairsTx(tx *sql.Tx, now int64) ([]seatAdjust, error) {
	rows, err := tx.Query(`SELECT f.id, f.memory_id, f.other_id FROM audit_flags f JOIN memories n ON n.id=f.memory_id JOIN memories o ON o.id=f.other_id
		WHERE f.kind=? AND f.resolved_at=0 AND f.other_id<>'' AND n.state=? AND o.state=? ORDER BY f.at, f.id`, FlagConflict, StateCurrent, StateCurrent)
	if err != nil {
		return nil, err
	}
	type pair struct{ flag, a, b string }
	var pairs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.flag, &p.a, &p.b); err != nil {
			rows.Close()
			return nil, err
		}
		pairs = append(pairs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []seatAdjust
	for _, p := range pairs {
		a, err := getTx(tx, p.a)
		if err != nil {
			return nil, err
		}
		b, err := getTx(tx, p.b)
		if err != nil {
			return nil, err
		}
		if a.State != StateCurrent || b.State != StateCurrent {
			continue
		}
		winner, loser := a, b
		if newerThan(b, a) {
			winner, loser = b, a
		}
		if err := displaceTx(tx, loser, winner, now); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE audit_flags SET resolved_at=?, resolution=?, resolved_by=? WHERE id=?`,
			now, "schema8_latest", ActorAutomation, p.flag); err != nil {
			return nil, err
		}
		out = append(out, seatAdjust{loser: loser, winner: winner, reason: "conflict"})
	}
	return out, nil
}

// settleSeatsTx gives every current memory its topic seat (seatOf). Where a place has more than one, the one
// changed last (newerThan) keeps it and the others are superseded by it.
func settleSeatsTx(tx *sql.Tx, now int64) ([]seatAdjust, error) {
	live, err := listTx(tx, []string{StateCurrent}) // 출처 등급까지 채운다(출처 없는 기억은 agent)
	if err != nil {
		return nil, err
	}
	seats := map[string][]Memory{}
	for _, m := range live {
		if seat := seatOf(m, m.Trust); seat != "" {
			seats[seat] = append(seats[seat], m)
		}
	}
	keys := make([]string, 0, len(seats))
	for k := range seats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []seatAdjust
	for _, seat := range keys {
		ms := seats[seat]
		sort.SliceStable(ms, func(i, j int) bool { return newerThan(ms[i], ms[j]) })
		winner := ms[0]
		for _, loser := range ms[1:] {
			if err := displaceTx(tx, loser, winner, now); err != nil {
				return nil, err
			}
			out = append(out, seatAdjust{loser: loser, winner: winner, reason: "seat", seat: seat})
		}
		if err := setSeatTx(tx, winner.ID, seat); err != nil { // 늦은 색인 표시를 남기지 않는다
			return nil, err
		}
	}
	return out, nil
}

// newerThan says whether a was changed after b: updated_at, then created_at, then the larger id, so the order
// is total and the same in every run.
func newerThan(a, b Memory) bool {
	if a.UpdatedAt != b.UpdatedAt {
		return a.UpdatedAt > b.UpdatedAt
	}
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt > b.CreatedAt
	}
	return a.ID > b.ID
}

// recordAdjustsTx ends the adjustments the two settling passes made, in their order: the core place of each loser
// goes to the current memory at the end of its chain of successors (passSeatPinTx), and each gets one ledger line
// (ChangeMigrateSeat, actor automation, channel daily) whose undo puts back what that adjustment changed. A memory
// is a loser once and an heir only at the end of a chain, so no memory is written by two lines: any one line can be
// undone while the others stand.
func recordAdjustsTx(tx *sql.Tx, adj []seatAdjust, now int64) ([]SeatAdjust, error) {
	// 저장소는 아직 열리지 않았다. pin 규칙(pinIfFits)이 저장소에서 쓰는 것은 시계뿐이다.
	s := &Store{Now: func() time.Time { return time.UnixMilli(now) }}
	next := make(map[string]string, len(adj))
	for _, a := range adj {
		next[a.loser.ID] = a.winner.ID
	}
	var out []SeatAdjust
	for _, a := range adj {
		heir := a.winner.ID
		for next[heir] != "" { // 대체되는 것은 현재값뿐이고 이긴 쪽은 그때 현재값이었으므로 고리는 없다
			heir = next[heir]
		}
		before, drops, err := s.passSeatPinTx(tx, a.loser, heir, Who{Actor: ActorAutomation, Channel: ChannelDaily})
		if err != nil {
			return nil, err
		}
		why := "스키마 8 이전: 같은 자리의 더 새 현재값 " + a.winner.ID + "가 대체함"
		if a.reason == "conflict" {
			why = "스키마 8 이전: 열린 어긋남 쌍에서 더 새 " + a.winner.ID + "가 대체함"
		}
		notes := map[string]any{"migration": "schema8", "reason": a.reason}
		if len(drops) > 0 {
			notes[NotePinDropped] = drops
		}
		id, err := insertChangeTx(tx, Change{Kind: ChangeMigrateSeat, Actor: ActorAutomation, Channel: ChannelDaily,
			Targets: []string{a.loser.ID, a.winner.ID, heir}, Before: LedgerBefore{Memories: before},
			Summary: "대체: " + a.loser.Title + " → " + a.winner.Title, Basis: why, Notes: notes}, now)
		if err != nil {
			return nil, err
		}
		out = append(out, SeatAdjust{Loser: a.loser.ID, Winner: a.winner.ID, Reason: a.reason, Seat: a.seat, LedgerID: id})
	}
	return out, nil
}
