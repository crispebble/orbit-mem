package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
)

// metaShared keeps, of the memories that another store has too, when the two were seen to be the same: a JSON object of SharedAt by
// memory id. It holds no words of them.
//
// 어느 쪽이 바뀌었는지는 두 곳의 시각이나 버전만으로는 모른다: 핵심은 들인 뒤에 고정해 저쪽이 더 나중이고, 끊으며 가져온 것은 이쪽이 더
// 나중이며, 같은 글의 다시 저장은 버전을 올리지 않는다. 그래서 같은 것을 본 때만 적고, 보냈을 뿐인 것은 적지 않는다.
const metaShared = "shared"

// SharedAt is when a memory was the same here and in another store: the ledger row here, and there the store (Position.Epoch) and
// the version.
type SharedAt struct {
	Row     int64  `json:"row"`
	Epoch   string `json:"epoch"`
	Version int    `json:"version"`
	// Unpinned says that it was in the core there alone, as the core here had no place for it.
	Unpinned bool `json:"unpinned,omitempty"`
}

// MarkShared keeps that the memories of at were the same here and in the other store, over what it kept of them before. MoveOut
// takes the marks off.
func (s *Store) MarkShared(at map[string]SharedAt) error {
	if len(at) == 0 {
		return nil
	}
	return s.inTx(func(tx *sql.Tx) error {
		marks, err := sharedTx(tx)
		if err != nil {
			return err
		}
		maps.Copy(marks, at)
		return setSharedTx(tx, marks)
	})
}

// Unchanged are the marked memories (MarkShared) that no ledger line after their row is about.
func (s *Store) Unchanged() (map[string]SharedAt, error) {
	marks, err := sharedTx(s.db)
	if err != nil || len(marks) == 0 {
		return nil, err
	}
	out, first := maps.Clone(marks), int64(math.MaxInt64)
	for _, at := range marks {
		first = min(first, at.Row)
	}
	err = touchedAfter(s.db, first, func(row int64, id string) {
		if row > marks[id].Row {
			delete(out, id)
		}
	})
	return out, err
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

func sharedTx(q querier) (map[string]SharedAt, error) {
	marks := map[string]SharedAt{}
	var v string
	switch err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, metaShared).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return marks, nil
	case err != nil:
		return nil, err
	}
	return marks, json.Unmarshal([]byte(v), &marks)
}

func setSharedTx(tx *sql.Tx, marks map[string]SharedAt) error {
	if len(marks) == 0 {
		_, err := tx.Exec(`DELETE FROM meta WHERE key=?`, metaShared)
		return err
	}
	v, err := json.Marshal(marks)
	if err != nil {
		return err
	}
	return setMetaTx(tx, metaShared, string(v))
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
	marked, err := sharedTx(tx)
	if err != nil {
		return MovedOut{}, err
	}
	for _, id := range slices.Concat(out.Moved, out.Forgotten) {
		delete(marked, id)
	}
	if err := setSharedTx(tx, marked); err != nil {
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

// Same says whether there, the memory m in another store, has the same content, and every source of m: one that only it has is
// nothing of m. The review date is left out, as each store moves its own, and so is why it is stale, which goes with the state.
func Same(there, m Memory) bool {
	a, b := ContentOf(there), ContentOf(m)
	for _, c := range []*Content{&a, &b} {
		c.StaleReason = ""
		for _, set := range []*[]string{&c.Tags, &c.Aliases, &c.Tools} {
			slices.Sort(*set)
		}
	}
	return sameWritten(a, b) && there.ExpiresAt == m.ExpiresAt && hasSources(there, m)
}

func hasSources(there, m Memory) bool {
	return !slices.ContainsFunc(m.Sources, func(want Source) bool {
		return want.points() && !slices.ContainsFunc(there.Sources, func(have Source) bool {
			return have.Kind == want.Kind && have.Ref == want.Ref && have.Excerpt == want.Excerpt && SourceTrust(have) == SourceTrust(want)
		})
	})
}
