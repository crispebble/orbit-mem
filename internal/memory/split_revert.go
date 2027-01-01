package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// 되돌리기가 갈라짐 표시에 하는 일이다. 밀린 글을 이어 고친 쓰기는 그 글의 표시를 닫고 제 글로 자리를 잇는다(continueSplitsTx). 그
// 쓰기를 되돌리면 쓴 쪽에서 서 있는 글은 이어 쓴 글이라, 밀린 글도 그것이다: 닫았던 표시를 도로 연다. 그 되돌리기를 다시 되돌리면
// 거꾸로 한다.
//
// 도로 여는 것은 그 쓰기가 닫은 것뿐이다. 그 뒤에 사람이나 정리가 닫았거나, 글이 다시 섰거나, 그 글을 쓴 줄도 되돌려졌으면 그대로 둔다.

// NoteContinued is the notes key of a ledger line of a late write that went on from texts that had lost: the ids of the marks it
// closed for that (continueSplitsTx). To revert the line opens them again.
const NoteContinued = "continued"

// turnSplitsTx has the marks follow the undo of line e, written already: e is undone by it, the line e undid is in effect again,
// the one that undid is undone again, and so on.
func turnSplitsTx(tx *sql.Tx, e LedgerEntry, now int64) error {
	for turn, next := undoneSplitsTx, redoneSplitsTx; ; turn, next = next, turn {
		if err := turn(tx, e, now); err != nil || e.RevertOf == "" {
			return err
		}
		var err error
		if e, err = ledgerLineTx(tx, e.RevertOf); errors.Is(err, ErrInvalid) { // 그 줄이 원장에 없다
			return nil
		} else if err != nil {
			return err
		}
	}
}

// undoneSplitsTx closes the marks of the texts line e, undone now, said, and opens those of the texts it went on from: unless
// what it said was settled since, which settled those too.
func undoneSplitsTx(tx *sql.Tx, e LedgerEntry, now int64) error {
	own, err := saidSplitsTx(tx, e, `1`)
	if err != nil {
		return err
	}
	for _, m := range own {
		if settled, err := m.settledTx(tx); err != nil || settled {
			return err
		}
		if err := closeSplitTx(tx, m.ID, splitReverted, now); err != nil {
			return err
		}
	}
	return reopenBeforeTx(tx, e, map[string]bool{})
}

// reopenBeforeTx opens the marks of the texts line e went on from. Of one that was taken back itself, those of the text from
// before that: on its writer's side that one stands. seen are the lines looked at.
func reopenBeforeTx(tx *sql.Tx, e LedgerEntry, seen map[string]bool) error {
	if seen[e.ID] {
		return nil
	}
	seen[e.ID] = true
	from, err := beforeSplitsTx(tx, e, `resolution='`+splitContinued+`'`)
	if err != nil {
		return err
	}
	for _, m := range from {
		lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost)
		if err != nil {
			return err
		} else if !ok {
			continue
		}
		undone, err := takenBackTx(tx, m.holder(), ContentOf(lost))
		if err != nil {
			return err
		}
		for _, l := range undone {
			if err := reopenBeforeTx(tx, l, seen); err != nil {
				return err
			}
		}
		if len(undone) == 0 {
			if err := reopenSplitTx(tx, m, ContentOf(lost)); err != nil {
				return err
			}
		}
	}
	return nil
}

// settledTx says whether m was closed for good: not by a revert, nor by a write that went on from its text and is undone.
func (m splitMark) settledTx(tx *sql.Tx) (bool, error) {
	if m.ResolvedAt == 0 || m.Resolution == splitReverted {
		return false, nil
	} else if m.Resolution != splitContinued {
		return true, nil
	}
	lines, err := ledgerLinesTx(tx, `notes LIKE ?`, `%"`+m.ID+`"%`)
	for _, l := range lines {
		if !slices.Contains(l.noteIDs(NoteContinued), m.ID) {
			continue
		}
		if n, err := revertsOfTx(tx, l.ID, ""); err != nil || n%2 == 0 {
			return true, err
		}
	}
	return false, err
}

// redoneSplitsTx undoes undoneSplitsTx for line e, in effect again: the texts from before it are gone on from once more, and the
// one it said is the one that lost.
func redoneSplitsTx(tx *sql.Tx, e LedgerEntry, now int64) error {
	from, err := beforeSplitsTx(tx, e, `resolved_at=0`)
	if err != nil || len(from) == 0 {
		return err
	}
	for _, m := range from {
		if err := closeSplitTx(tx, m.ID, splitContinued, now); err != nil {
			return err
		}
	}
	own, err := saidSplitsTx(tx, e, `resolution='`+splitReverted+`'`)
	if err != nil {
		return err
	}
	for _, m := range own {
		if lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost); err != nil {
			return err
		} else if ok {
			if err := reopenSplitTx(tx, m, ContentOf(lost)); err != nil {
				return err
			}
		}
	}
	return nil
}

// beforeSplitsTx are the marks where cond holds of the texts that stood before line e for its writer.
func beforeSplitsTx(tx *sql.Tx, e LedgerEntry, cond string) ([]splitMark, error) {
	ids, err := json.Marshal(nonNil(e.noteIDs(NoteContinued)))
	if err != nil {
		return nil, err
	}
	out, _, err := readableSplitsTx(tx, `kind=? AND `+cond+` AND id IN (SELECT value FROM json_each(?))`, FlagSplit, string(ids))
	return out, err
}

// saidSplitsTx are the marks where cond holds whose losing text line e said.
func saidSplitsTx(tx *sql.Tx, e LedgerEntry, cond string) ([]splitMark, error) {
	if e.RevertOf != "" {
		return nil, nil
	}
	marks, _, err := readableSplitsTx(tx, `kind=? AND `+cond, FlagSplit)
	if err != nil {
		return nil, err
	}
	var out []splitMark
	for _, m := range marks {
		if said, err := saidTx(tx, e, m.holder(), m.Lost); err != nil {
			return nil, err
		} else if said {
			out = append(out, m)
		}
	}
	return out, nil
}

// reopenSplitTx opens the closed mark m, whose losing text is lost, again, beside the memory that stands in the place of the one
// it was about. It stays closed when none does, and when that one has the text.
func reopenSplitTx(tx *sql.Tx, m splitMark, lost Content) error {
	now, err := getTx(tx, m.MemoryID)
	if err == nil {
		now, err = heirTx(tx, now)
	}
	if missing(err) || err == nil && (now.State != StateCurrent || SameText(ContentOf(now), lost)) {
		return nil
	} else if err != nil {
		return err
	}
	other := m.holder()
	if other == now.ID {
		other = ""
	}
	_, err = tx.Exec(`UPDATE audit_flags SET resolved_at=0, resolution='', memory_id=?, other_id=? WHERE id=?`, now.ID, other, m.ID)
	return err
}

// takenBackTx gives the ledger lines that said text, in the history of memory id, when all of them are undone.
func takenBackTx(tx *sql.Tx, id string, text Content) (undone []LedgerEntry, err error) {
	vs, err := historyTx(tx, id)
	if err != nil {
		return nil, err
	}
	lines, err := linesOfTx(tx, id)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		if l.RevertOf != "" || !slices.ContainsFunc(vs, func(v Version) bool {
			return SameText(ContentOf(v.Memory), text) && wroteText(l.LedgerEntry, id, v.Version)
		}) {
			continue
		}
		n, err := revertsOfTx(tx, l.ID, "")
		if err != nil || n%2 == 0 {
			return nil, err
		}
		undone = append(undone, l.LedgerEntry)
	}
	return undone, nil
}
