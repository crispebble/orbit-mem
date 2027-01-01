package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

// 되돌리기가 갈라짐 표시에 하는 일이다. 밀린 글을 이어 고친 쓰기는 그 글의 표시를 닫고 제 글로 자리를 잇는다(continueSplitsTx). 그
// 쓰기를 되돌리면 쓴 쪽에서 서 있는 글은 이어 쓴 글이라, 밀린 글도 그것이다: 닫았던 표시를 도로 연다. 그 되돌리기를 다시 되돌리면
// 거꾸로 한다.
//
// 되돌리기도 글을 세운다. 그것을 되돌리면 쓴 쪽이 바꾼 것은 없으니, 그 글이 밀려 남은 표시를 닫는다. 쓴 쪽이 알던 글일 때만이다
// (NoteStood): 여기서 세운 것이 쓴 쪽이 본 적 없는 남의 글이면 그 표시가 그 글을 알리는 하나뿐인 길이다.
//
// 도로 여는 것은 그 쓰기가 닫은 것뿐이다. 그 뒤에 사람이나 정리가 닫았거나, 글이 다시 섰거나, 그 글을 쓴 줄도 되돌려졌으면 그대로 둔다.

// NoteContinued is the notes key of a ledger line of a late write that went on from texts that had lost: the ids of the marks it
// closed for that (continueSplitsTx). To revert the line opens them again.
const NoteContinued = "continued"

// NoteStood is the notes key of the ledger line of a revert: the ids of the memories it gave a text back, or tried to, that its
// writer had there too. To revert the line takes that text back, and closes the marks of it. A memory is not named when the text
// it got back here is one the writer never saw: that is someone else's, and its marks stay. So they do with a line from before
// the key. A memory is taken out again once another write gave it, or chose for it, the same text (sharedTextTx): the text is
// then theirs too, whatever becomes of the revert.
const NoteStood = "stood"

// NoteClosed is the notes key of a change that closed marks: the id of each with how (audit_flags.resolution), for those the
// change settled by what it did to the memories or by what the cleanup said of them. Undone, it settled nothing: they open again.
// A mark an edit or a review closed stays closed, as whoever made it had both texts before them.
const NoteClosed = "closed"

// closedMark is a mark a change closed.
type closedMark struct{ id, how string }

// noteClosed names marks in the notes of c (NoteClosed).
func (c *Change) noteClosed(marks []closedMark) {
	if c.RevertOf != "" { // 되돌리기가 도로 세운 글은 그것을 되돌리면 알고 물리는 것이다
		marks = slices.DeleteFunc(slices.Clone(marks), func(m closedMark) bool { return m.how == splitSame })
	}
	if len(marks) == 0 {
		return
	}
	if c.Notes == nil {
		c.Notes = map[string]any{}
	}
	how := map[string]string{}
	for _, m := range marks {
		how[m.id] = m.how
	}
	c.Notes[NoteClosed] = how
}

// closedSplitsTx are the marks where cond holds that line e closed, and how it closed each.
func closedSplitsTx(tx *sql.Tx, e LedgerEntry, cond string) (marks []splitMark, how map[string]any, err error) {
	how, _ = e.Notes[NoteClosed].(map[string]any)
	if len(how) == 0 {
		return nil, nil, nil
	}
	ids, err := json.Marshal(slices.Collect(maps.Keys(how)))
	if err != nil {
		return nil, nil, err
	}
	marks, _, err = readableSplitsTx(tx, `kind=? AND `+cond+` AND id IN (SELECT value FROM json_each(?))`, FlagSplit, string(ids))
	return marks, how, err
}

// noteStood names ids in the notes of c (NoteStood).
func (c *Change) noteStood(ids []string) {
	if len(ids) == 0 {
		return
	}
	if c.Notes == nil {
		c.Notes = map[string]any{}
	}
	c.Notes[NoteStood] = uniq(ids)
}

// stoodThere says whether memory id had text on the writer's side once the write was made. One that is no late write, or whose
// writer saw what is here, had what it left.
func (l *Late) stoodThere(id string, text Content) bool {
	if l == nil || l.First {
		return true
	}
	mine, ok := l.Mine[id]
	return ok && SameText(mine, text)
}

// stoodTx gives the memories whose text the revert collected in cs changed to one its writer had.
func (s *Store) stoodTx(tx *sql.Tx, cs *changeSet) (ids []string, err error) {
	for _, id := range cs.order {
		m, err := getTx(tx, id)
		if err != nil {
			return nil, err
		}
		if text := ContentOf(m); !SameText(text, ContentOf(cs.before[id])) && s.late(tx).stoodThere(id, text) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// sharedTextTx takes memory id out of NoteStood of the reverts that brought back text, which another write has just given it. The
// reverts among own, which that write undid or is part of, are left alone.
//
// 그런 쓰기는 이력에 흔적이 없을 수 있다. 여기 같은 글이 이미 서 있으면 버전이 늘지 않고, 같은 변경을 저마다 되돌린 것이면 원장 줄도 없다.
// 그래서 나중에 이력에서 찾지 않고 온 때에 적는다.
func sharedTextTx(tx *sql.Tx, id string, text Content, own map[string]bool) error {
	lines, err := ledgerLinesTx(tx, `revert_of<>'' AND notes LIKE ? AND notes LIKE ?`, `%"`+NoteStood+`":%`, `%"`+id+`"%`)
	if err != nil {
		return err
	}
	if len(lines) == 0 {
		return nil
	}
	vs, unread := historyTx(tx, id) // 읽지 못하면 같은 글로 본다: 가릴 수 없으면 표시가 남아야 한다
	for _, e := range lines {
		stood := e.noteIDs(NoteStood)
		if own[e.ID] || !slices.Contains(stood, id) {
			continue
		}
		if unread == nil && !slices.ContainsFunc(vs, func(v Version) bool { return wroteText(e, id, v.Version) && SameText(ContentOf(v.Memory), text) }) {
			continue
		}
		left, err := json.Marshal(nonNil(slices.DeleteFunc(stood, func(one string) bool { return one == id })))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE ledger SET notes=json_set(notes,'$.`+NoteStood+`',json(?)) WHERE id=?`, string(left), e.ID); err != nil {
			return err
		}
	}
	return nil
}

// sharedTextsTx is sharedTextTx for each memory whose text the late write l changed on its writer's side.
func (l *Late) sharedTextsTx(tx *sql.Tx) error {
	if l.First {
		return nil
	}
	var own map[string]bool
	for id, mine := range l.Mine {
		if seen, ok := l.Seen[id]; ok && SameText(seen.Content, mine) {
			continue
		}
		if own == nil {
			own = map[string]bool{}
			for _, c := range l.run.lines {
				for own[c.id], c.id = true, c.RevertOf; c.id != "" && !own[c.id]; {
					own[c.id] = true
					e, err := ledgerLineTx(tx, c.id)
					if errors.Is(err, ErrInvalid) { // 그 줄이 원장에 없다
						break
					} else if err != nil {
						return err
					}
					c.id = e.RevertOf
				}
			}
		}
		if err := sharedTextTx(tx, id, mine, own); err != nil {
			return err
		}
	}
	return nil
}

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

// undoneSplitsTx closes the marks of the texts line e, undone now, said, and opens those it closed and those of the texts it went
// on from: unless what it said was settled since, which settled those too.
func undoneSplitsTx(tx *sql.Tx, e LedgerEntry, now int64) error {
	marks, how, err := closedSplitsTx(tx, e, `resolved_at>0`)
	if err != nil {
		return err
	}
	for _, m := range marks {
		if m.Resolution != how[m.ID] {
			continue // 그 뒤에 다른 것이 닫았다
		}
		if now, err := getTx(tx, m.MemoryID); missing(err) || err == nil && now.State != StateCurrent {
			continue
		} else if err != nil {
			return err
		}
		if lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost); unreadable(err) || err == nil && !ok {
			continue
		} else if err != nil {
			return err
		} else if err := reopenSplitTx(tx, m, ContentOf(lost)); err != nil {
			return err
		}
	}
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
		if unreadable(err) || err == nil && !ok {
			continue
		} else if err != nil {
			return err
		}
		undone, err := takenBackTx(tx, m.holder(), ContentOf(lost))
		if unreadable(err) {
			continue
		} else if err != nil {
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
// one it said, or brought back, is the one that lost.
func redoneSplitsTx(tx *sql.Tx, e LedgerEntry, now int64) error {
	marks, how, err := closedSplitsTx(tx, e, `resolved_at=0`)
	if err != nil {
		return err
	}
	for _, m := range marks {
		// 나머지는 그 변경이 다시 쓴 기억이 닫는다.
		if h := how[m.ID]; h == splitMerged || h == splitKept {
			if err := closeSplitTx(tx, m.ID, h.(string), now); err != nil {
				return err
			}
		}
	}
	from, err := beforeSplitsTx(tx, e, `resolved_at=0`)
	if err != nil {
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
		if lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost); unreadable(err) {
			continue
		} else if err != nil {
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

// saidSplitsTx are the marks where cond holds whose losing text line e said, or brought back for its writer (broughtTx), without
// those of which that cannot be read: they stop no revert, and stay as they are.
func saidSplitsTx(tx *sql.Tx, e LedgerEntry, cond string) ([]splitMark, error) {
	marks, _, err := readableSplitsTx(tx, `kind=? AND `+cond, FlagSplit)
	if err != nil {
		return nil, err
	}
	var out []splitMark
	for _, m := range marks {
		var is bool
		if e.RevertOf != "" {
			is, err = m.broughtTx(tx, e)
		} else {
			is, err = saidTx(tx, e, m.holder(), m.Lost)
		}
		if unreadable(err) {
			continue
		} else if err != nil {
			return nil, err
		} else if is {
			out = append(out, m)
		}
	}
	return out, nil
}

// broughtTx says whether the losing text of m is one the revert e brought back, its writer having it too (NoteStood), and nobody
// said it again before it lost: then it is theirs as well.
func (m splitMark) broughtTx(tx *sql.Tx, e LedgerEntry) (bool, error) {
	if !slices.Contains(e.noteIDs(NoteStood), m.holder()) {
		return false, nil
	}
	if brought, err := leftTextTx(tx, e, m.holder(), m.Lost); err != nil || !brought {
		return false, err
	}
	by, err := lineThatLeftTx(tx, m.ID)
	if err != nil || by == "" {
		return false, err
	}
	again, err := groundedSinceTx(tx, e, by, m.holder(), nil)
	return err == nil && len(again) == 0, err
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
