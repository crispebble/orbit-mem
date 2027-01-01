package memory

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 읽기용 사본. 서버의 공간 DB에서 바뀐 기억과 원장 줄을 그대로 읽어(Changes) 기기의 사본 DB에 덮어쓴다(ApplyChanges).
//
// 지키는 것:
//   - 판정은 원본에서만 한다. 사본은 받은 줄을 그대로 넣고 대체·합치기·점수를 다시 정하지 않는다. 그래서 다 받은 사본의
//     기억·판 이력·출처·연결·표시·원장은 원본과 같다. 줄의 rowid도 같다(원장과 출처는 rowid 순서를 쓴다).
//   - 사본에만 있는 것(세션 표시, 활동, 검색 색인)은 건드리지 않는다. 색인은 받은 기억만 같은 트랜잭션에서 맞춘다.
//   - 받은 위치는 줄과 같은 트랜잭션에 남는다. 중간에 꺼져도 이어 받고, 같은 것을 두 번 받아도 같다.
//   - 로컬 기억 DB에 잘못 덮어쓰지 않는다: 받은 위치가 없는데 기억이 있는 DB는 사본이 아니다(ErrNotReplica).
//   - epoch가 바뀌면(서버를 사본으로 되살림) 처음부터 다시 받는다. 다 받을 때까지 옛 기억을 남겨 회상이 비지 않게 하고, 다 받은
//     뒤 이번에 나오지 않은 것을 지운다.

// Meta keys of a replica.
const (
	metaReplicaEpoch = "replica.epoch" // 받고 있는 원본의 epoch
	metaReplicaSeq   = "replica.seq"   // 여기까지 받았다
	metaReplicaFresh = "replica.fresh" // 처음부터 다시 받는 중이면 "1"
)

// maxChangesBytes is about where a page of Changes ends, whatever its limit: one memory has all its versions with it.
const maxChangesBytes = 4 << 20

// Errors of ApplyChanges.
var (
	ErrNotReplica    = errors.New("the database holds memories and is not a replica")
	ErrReplicaGap    = errors.New("the changes do not go on from where the replica is")
	ErrReplicaSchema = i18n.Err("memory.err.replica_schema")
)

// Row is one row of a table by its columns (and "rowid"): strings, int64s and nil.
type Row map[string]any

// UnmarshalJSON keeps whole numbers whole: a float64 cannot hold every int64.
func (r *Row) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return err
	}
	for k, v := range m {
		switch v := v.(type) {
		case nil, string:
		case json.Number:
			n, err := v.Int64()
			if err != nil {
				return fmt.Errorf("column %s: %w", k, err)
			}
			m[k] = n
		default:
			return fmt.Errorf("column %s is neither text nor a whole number", k)
		}
	}
	*r = m
	return nil
}

// ChangedRows is a Changed with its rows as they are now, by table. A memory without a row in memories was deleted for
// good, and so was a ledger line without its row.
type ChangedRows struct {
	Changed
	Rows map[string][]Row `json:"rows"`
}

// Changes is a page of what changed after After, oldest change first. Next is the After of the page that follows; with
// More there is one already.
type Changes struct {
	Schema int           `json:"schema"`
	Epoch  string        `json:"epoch"`
	After  int64         `json:"after"`
	Next   int64         `json:"next"`
	More   bool          `json:"more"`
	Items  []ChangedRows `json:"items"`
}

// Position is where a replica is: what to ask the original for next. The zero Position is a replica with nothing yet.
type Position struct {
	Epoch string `json:"epoch"`
	Seq   int64  `json:"seq"`
}

// Changes reads what changed after at, at most limit items. An at of another epoch starts from the beginning: the
// numbers of one epoch mean nothing in another. The list and the rows are read in one transaction.
func (s *Store) Changes(at Position, limit int) (Changes, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Changes{}, err
	}
	defer tx.Rollback()
	out := Changes{Schema: SchemaVersion, Items: []ChangedRows{}}
	var head int64
	if err := tx.QueryRow(`SELECT seq, epoch FROM space_clock WHERE id=1`).Scan(&head, &out.Epoch); err != nil {
		return Changes{}, err
	}
	if at.Epoch == out.Epoch {
		out.After = at.Seq
	}
	list, err := changedAfterSeq(tx, out.After, limit+1)
	if err != nil {
		return Changes{}, err
	}
	if len(list) > limit {
		list, out.More = list[:limit], true
	}
	size := 0
	const step = 50 // 줄을 읽는 묶음: 크기 한도를 넘기는 만큼이 이 묶음 하나를 넘지 않는다
	for len(list) > 0 {
		if size > maxChangesBytes {
			out.More = true
			break
		}
		part := list[:min(step, len(list))]
		list = list[len(part):]
		items, n, err := changedRowsOf(tx, part)
		if err != nil {
			return Changes{}, err
		}
		out.Items, size = append(out.Items, items...), size+n
	}
	out.Next = max(head, out.After)
	if out.More {
		out.Next = out.Items[len(out.Items)-1].Seq
	}
	return out, nil
}

// changedRowsOf reads the rows of list and about how many bytes they are.
func changedRowsOf(tx *sql.Tx, list []Changed) ([]ChangedRows, int, error) {
	size := 0
	items := make([]ChangedRows, len(list))
	index := map[Changed]int{} // Seq 없이
	ids := map[string][]string{}
	for i, c := range list {
		items[i] = ChangedRows{Changed: c, Rows: map[string][]Row{}}
		index[Changed{Kind: c.Kind, ID: c.ID}] = i
		ids[c.Kind] = append(ids[c.Kind], c.ID)
	}
	for _, src := range changeSources {
		if len(ids[src.kind]) == 0 {
			continue
		}
		cond, args := src.holds(ids[src.kind])
		rows, err := tx.Query(`SELECT rowid AS rowid, * FROM `+src.table+` WHERE `+cond+` ORDER BY rowid`, args...)
		if err != nil {
			return nil, 0, err
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, 0, err
			}
			row := Row{}
			n := 0
			for i, c := range cols {
				if b, ok := vals[i].([]byte); ok {
					vals[i] = string(b)
				}
				row[c] = vals[i]
				n += len(c) + 8
				if v, ok := vals[i].(string); ok {
					n += len(v)
				}
			}
			seen := ""
			for _, col := range src.columns { // 연결과 표시는 양쪽 기억에 든다
				id, _ := row[col].(string)
				i, ok := index[Changed{Kind: src.kind, ID: id}]
				if !ok || id == seen {
					continue
				}
				seen = id
				items[i].Rows[src.table] = append(items[i].Rows[src.table], row)
				size += n
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
	}
	return items, size, nil
}

// holds is the condition of the rows that are part of one of ids.
func (c changeSource) holds(ids []string) (string, []any) {
	list, _ := json.Marshal(ids)
	var conds []string
	var args []any
	for _, col := range c.columns {
		conds = append(conds, col+` IN (SELECT value FROM json_each(?))`)
		args = append(args, string(list))
	}
	return strings.Join(conds, " OR "), args
}

// ReplicaPosition is where the replica is.
func (s *Store) ReplicaPosition() (Position, error) { return replicaPosition(s.db) }

func replicaPosition(q rowQuerier) (Position, error) {
	var p Position
	var seq string
	err := q.QueryRow(`SELECT COALESCE((SELECT value FROM meta WHERE key=?),''), COALESCE((SELECT value FROM meta WHERE key=?),'0')`,
		metaReplicaEpoch, metaReplicaSeq).Scan(&p.Epoch, &seq)
	if err != nil {
		return Position{}, err
	}
	p.Seq, err = strconv.ParseInt(seq, 10, 64)
	return p, err
}

// ApplyChanges puts a page of the original's Changes into this replica, all of it or nothing. The page must go on from
// ReplicaPosition (ErrReplicaGap: another process took it further, ask again), or start a new epoch at 0. The text of
// memories deleted for good is erased from the file too, after the last page (erase.go).
func (s *Store) ApplyChanges(c Changes) error {
	if c.Schema != SchemaVersion {
		return fmt.Errorf("%w (%d, %d)", ErrReplicaSchema, c.Schema, SchemaVersion)
	}
	if c.Epoch == "" || c.Next < c.After {
		return fmt.Errorf("%w: epoch %q, %d to %d", ErrInvalid, c.Epoch, c.After, c.Next)
	}
	now := s.nowMs()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at, err := replicaPosition(tx)
	if err != nil {
		return err
	}
	if at.Epoch == "" {
		var n int
		if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM memories) + (SELECT COUNT(*) FROM ledger)`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrNotReplica
		}
	}
	switch {
	case c.Epoch == at.Epoch && c.After == at.Seq:
	case c.Epoch != at.Epoch && c.After == 0:
		if err := startOverTx(tx); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: at %d of %s, got %d of %s", ErrReplicaGap, at.Seq, at.Epoch, c.After, c.Epoch)
	}
	gone, err := putRowsTx(tx, c.Items, now)
	if err != nil {
		return err
	}
	left, err := freshTx(tx, c.Items, c.More)
	if err != nil {
		return err
	}
	if gone || left {
		if err := markEraseTx(tx, now); err != nil {
			return err
		}
	}
	for k, v := range map[string]string{metaReplicaEpoch: c.Epoch, metaReplicaSeq: strconv.FormatInt(c.Next, 10)} {
		if err := setMetaTx(tx, k, v); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if !c.More { // 지운 기억의 옛 글을 담은 원장 줄이 뒤의 쪽에서 바뀔 수 있다. 앞에서 못 비운 것도 여기서 한다
		s.eraseNow()
	}
	return nil
}

func setMetaTx(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// putRowsTx writes the rows of items over what the replica has of them. erased says that some of the memories were deleted for
// good. The replica need not have had them: one this device sent was in its session bundles before.
func putRowsTx(tx *sql.Tx, items []ChangedRows, now int64) (erased bool, err error) {
	ids := map[string][]string{}
	var gone []string
	for _, it := range items {
		if it.Kind != ChangedMemory && it.Kind != ChangedLedger || it.ID == "" {
			return false, fmt.Errorf("%w: %s %q", ErrInvalid, it.Kind, it.ID)
		}
		ids[it.Kind] = append(ids[it.Kind], it.ID)
		if it.Kind == ChangedMemory && len(it.Rows["memories"]) == 0 {
			gone = append(gone, it.ID)
		}
	}
	// 지우기가 넣기보다 먼저다: 묶음 안에서 주제 자리나 rowid가 한 기억에서 다른 기억으로 옮겨 갔을 수 있다.
	for _, src := range changeSources {
		if len(ids[src.kind]) == 0 {
			continue
		}
		cond, args := src.holds(ids[src.kind])
		if _, err := tx.Exec(`DELETE FROM `+src.table+` WHERE `+cond, args...); err != nil {
			return false, err
		}
	}
	if err := dropTx(tx, gone); err != nil {
		return false, err
	}
	for _, id := range gone { // 받은 세션에 「지움」을 알리는 근거다. 까닭과 말은 원본에만 있다
		if _, err := tx.Exec(`INSERT INTO forgotten(id, at, actor, reason, quote) VALUES(?,?,?,'','') ON CONFLICT(id) DO NOTHING`, id, now, ActorAutomation); err != nil {
			return false, err
		}
	}
	for _, src := range changeSources {
		w := rowWriter{tx: tx, src: src}
		for _, it := range items {
			for _, row := range it.Rows[src.table] {
				if err := w.put(it.Changed, row); err != nil {
					return false, err
				}
			}
		}
	}
	for _, it := range items { // 모르는 표의 줄을 말없이 버리지 않는다
		for table := range it.Rows {
			if !slices.ContainsFunc(changeSources, func(c changeSource) bool { return c.table == table && c.kind == it.Kind }) {
				return false, fmt.Errorf("%w: table %s of %s", ErrReplicaSchema, table, it.Kind)
			}
		}
		if it.Kind == ChangedMemory && len(it.Rows["memories"]) > 0 {
			if _, err := tx.Exec(`DELETE FROM forgotten WHERE id=?`, it.ID); err != nil { // 원본을 삭제 전으로 되살렸다
				return false, err
			}
			if err := indexTx(tx, it.ID); err != nil {
				return false, err
			}
		}
	}
	return len(gone) > 0, nil
}

// rowWriter inserts rows into one table. The names of the columns come from the replica's own table, never from the row.
type rowWriter struct {
	tx   *sql.Tx
	src  changeSource
	cols []string
	done map[any]bool // 연결과 표시는 양쪽 기억에 들어 두 번 온다
}

func (w *rowWriter) put(c Changed, row Row) error {
	if w.cols == nil {
		cols, err := columnsTx(w.tx, w.src.table)
		if err != nil {
			return err
		}
		w.cols, w.done = append([]string{"rowid"}, cols...), map[any]bool{}
	}
	if !slices.ContainsFunc(w.src.columns, func(col string) bool { return row[col] == c.ID }) {
		return fmt.Errorf("%w: a row of %s is not of %s", ErrInvalid, w.src.table, c.ID)
	}
	id, ok := row["rowid"].(int64)
	if !ok {
		return fmt.Errorf("%w: a row of %s has no rowid", ErrInvalid, w.src.table)
	}
	if w.done[id] {
		return nil
	}
	w.done[id] = true
	vals := make([]any, len(w.cols))
	for i, col := range w.cols {
		v, ok := row[col]
		if !ok {
			return fmt.Errorf("%w: no column %s.%s", ErrReplicaSchema, w.src.table, col)
		}
		vals[i] = v
	}
	if len(row) != len(w.cols) {
		return fmt.Errorf("%w: %d columns of %s, %d here", ErrReplicaSchema, len(row), w.src.table, len(w.cols))
	}
	if seat, _ := row["topic_seat"].(string); w.src.table == "memories" && seat != "" {
		// 자리를 내준 기억이 다음 묶음에 있을 수 있다. 그 기억은 곧 제 줄로 온다.
		if _, err := w.tx.Exec(`UPDATE memories SET topic_seat='' WHERE topic_seat=?`, seat); err != nil {
			return err
		}
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(w.cols)), ",")
	_, err := w.tx.Exec(`INSERT OR REPLACE INTO `+w.src.table+`(`+strings.Join(w.cols, ",")+`) VALUES(`+marks+`)`, vals...)
	return err
}

func columnsTx(tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// dropTx deletes memories from every table Forget clears, the replica's own ones with them.
func dropTx(tx *sql.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	list, _ := json.Marshal(ids)
	for _, c := range forgetTables {
		var err error
		if c.how == forgetCustom {
			err = forgetCustomTx(tx, c.table, ids)
		} else {
			_, err = tx.Exec(`DELETE FROM `+c.table+` WHERE `+c.column+` IN (SELECT value FROM json_each(?))`, string(list))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// startOverTx begins a new epoch: from here to the last page, replica_seen keeps what came.
func startOverTx(tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS replica_seen (kind TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY(kind, id)) WITHOUT ROWID`,
		`DELETE FROM replica_seen`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return setMetaTx(tx, metaReplicaFresh, "1")
}

// freshTx, while a new epoch is coming in, notes the items and after the last page deletes what did not come: erased
// says that there was such a memory.
func freshTx(tx *sql.Tx, items []ChangedRows, more bool) (erased bool, err error) {
	var on string
	if err := tx.QueryRow(`SELECT COALESCE((SELECT value FROM meta WHERE key=?),'')`, metaReplicaFresh).Scan(&on); err != nil || on == "" {
		return false, err
	}
	for _, it := range items {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO replica_seen(kind, id) VALUES(?,?)`, it.Kind, it.ID); err != nil {
			return false, err
		}
	}
	if more {
		return false, nil
	}
	rows, err := tx.Query(`SELECT id FROM memories WHERE id NOT IN (SELECT id FROM replica_seen WHERE kind=?)`, ChangedMemory)
	if err != nil {
		return false, err
	}
	var gone []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		gone = append(gone, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if err := dropTx(tx, gone); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM ledger WHERE id NOT IN (SELECT id FROM replica_seen WHERE kind=?)`, ChangedLedger); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DROP TABLE replica_seen`); err != nil {
		return false, err
	}
	_, err = tx.Exec(`DELETE FROM meta WHERE key=?`, metaReplicaFresh)
	return len(gone) > 0, err
}

// PruneReplica removes the session state (bundles, marks) of sessions nothing was written for in SessionStateDays: a
// replica has no daily tidy of its own, and its memories are the original's to keep or remove.
func (s *Store) PruneReplica() error {
	_, err := s.pruneMarks(SessionStateDays)
	return errors.Join(err, s.PruneSessionState(SessionStateDays))
}
