package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

// metaMoving keeps the memories that were sent to another store and are in this one still, with the ledger row they were read at:
// a JSON object of the row by memory id. It holds no words of them.
//
// 보내다 그친 뒤 바뀐 기억은, 다시 보낼 때 이미 있다는 답을 받는다. 두 곳의 시각이나 버전으로는 어느 쪽이 바뀌었는지 모른다: 핵심은 들인 뒤에
// 고정해 저쪽이 더 나중이고, 끊으며 가져온 것은 이쪽이 더 나중이며, 같은 글의 다시 저장은 버전을 올리지 않는다.
const metaMoving = "moving"

// MarkMoving keeps, before the memories ids are sent to another store, that they were read at ledger row read (LedgerHead). One that
// is marked already keeps its row: the other store may have it as it was then. MoveOut takes the marks off.
func (s *Store) MarkMoving(ids []string, read int64) error {
	return s.inTx(func(tx *sql.Tx) error {
		rows, err := movingTx(tx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, ok := rows[id]; !ok {
				rows[id] = read
			}
		}
		return setMovingTx(tx, rows)
	})
}

// ChangedSinceMoving are the marked memories (MarkMoving) that a ledger line after their row is about.
func (s *Store) ChangedSinceMoving() (map[string]bool, error) {
	rows, err := movingTx(s.db)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	changed := map[string]bool{}
	first := slices.Min(slices.Collect(maps.Values(rows)))
	err = touchedAfter(s.db, first, func(row int64, id string) {
		if read, ok := rows[id]; ok && row > read {
			changed[id] = true
		}
	})
	return changed, err
}

// touchedAfter gives every memory that a ledger line after row is about, with the row of the line.
func touchedAfter(q querier, row int64, touched func(row int64, id string)) error {
	rows, err := q.Query(`SELECT `+ledgerCols+`, rowid FROM ledger WHERE rowid>?`, row)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		e, err := scanLedgerWith(rows, &at)
		if err != nil {
			return err
		}
		for _, id := range uniq(slices.Concat(lineMemories(e), e.Targets)) {
			touched(at, id)
		}
	}
	return rows.Err()
}

func movingTx(q querier) (map[string]int64, error) {
	rows := map[string]int64{}
	var v string
	switch err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, metaMoving).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return rows, nil
	case err != nil:
		return nil, err
	}
	return rows, json.Unmarshal([]byte(v), &rows)
}

func setMovingTx(tx *sql.Tx, rows map[string]int64) error {
	if len(rows) == 0 {
		_, err := tx.Exec(`DELETE FROM meta WHERE key=?`, metaMoving)
		return err
	}
	v, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return setMetaTx(tx, metaMoving, string(v))
}

// MovedOut is what MoveOut did with each memory it was given. One that is not here for another reason is in none.
type MovedOut struct {
	Moved     []string
	Changed   []string // stayed: a ledger line after read is about it
	Forgotten []string // deleted for good here meanwhile
}

// MoveOut deletes from this store memories that another one has now, so that each is in one place. Unlike Forget it
// leaves no note that they are gone (they may come back by an import) and keeps the ledger lines as they are. The caller
// has kept a copy of the DB: the versions of before the move are nowhere else. A memory that stays and was superseded by one
// that goes is told so (clearSuccessorTx).
//
// read is where the ledger stood before the caller read what the other store has (LedgerHead). A memory that any line after it is
// about stays: the other store does not have that change.
func (s *Store) MoveOut(ids []string, read int64) (out MovedOut, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	touched := map[string]bool{}
	if err := touchedAfter(tx, read, func(_ int64, id string) { touched[id] = true }); err != nil {
		return out, err
	}
	for _, id := range uniq(ids) {
		_, err := getTx(tx, id)
		switch {
		case errors.Is(err, ErrNotFound):
			if gone, err := forgottenTx(tx, id, ""); err != nil {
				return MovedOut{}, err
			} else if gone {
				out.Forgotten = append(out.Forgotten, id)
			}
		case err != nil:
			return MovedOut{}, err
		case touched[id]:
			out.Changed = append(out.Changed, id)
		default:
			out.Moved = append(out.Moved, id)
		}
	}
	marked, err := movingTx(tx)
	if err != nil {
		return MovedOut{}, err
	}
	for _, id := range slices.Concat(out.Moved, out.Forgotten) {
		delete(marked, id)
	}
	if err := setMovingTx(tx, marked); err != nil {
		return MovedOut{}, err
	}
	if len(out.Moved) > 0 {
		if _, err := clearSuccessorTx(tx, out.Moved); err != nil {
			return MovedOut{}, err
		}
		if err := dropMemoriesTx(tx, out.Moved); err != nil {
			return MovedOut{}, err
		}
	}
	return out, tx.Commit()
}

// Holds says whether there has all that m, the same memory in another store, says: the same text and place, and every element of its
// sets and every source. The review date is left out, as each store moves its own, and so is why it is stale, which goes with the state.
func Holds(there, m Memory) bool {
	a, b := ContentOf(there), ContentOf(m)
	for _, c := range []*Content{&a, &b} {
		c.Tags, c.Aliases, c.Tools, c.ReviewDue, c.StaleReason = nil, nil, nil, 0, ""
	}
	if b.SupersededBy == "" {
		a.SupersededBy = ""
	}
	a.Pinned = a.Pinned && b.Pinned // 저쪽에서만 고정한 것은 잃을 것이 아니다
	if !sameWritten(a, b) || there.ExpiresAt != m.ExpiresAt {
		return false
	}
	lacks := func(have, want []string) bool {
		return slices.ContainsFunc(want, func(v string) bool { return !slices.Contains(have, v) })
	}
	if lacks(there.Tags, m.Tags) || lacks(there.Aliases, m.Aliases) || lacks(there.Tools, m.Tools) {
		return false
	}
	return !slices.ContainsFunc(m.Sources, func(want Source) bool {
		return want.points() && !slices.ContainsFunc(there.Sources, func(have Source) bool {
			return have.Kind == want.Kind && have.Ref == want.Ref && have.Excerpt == want.Excerpt && SourceTrust(have) == SourceTrust(want)
		})
	})
}
