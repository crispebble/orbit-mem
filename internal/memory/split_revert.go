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
//
// 기억이 치워지거나 대체되어 닫힌 표시는 끝난 갈라짐이 아니라 덮어 둔 것이다: 치운 줄을 되돌리면 다시 열린다. 그래서 그 사이에 온 되돌리기도
// 덮인 표시를 열린 것처럼 바꾼다(coverSplitTx). 그러지 않으면 치움과 되돌리기 가운데 무엇이 먼저 왔는지에 따라 다시 열리는 글이 달라진다.

// NoteContinued is the notes key of a ledger line of a late write that went on from texts that had lost: the ids of the marks it
// closed for that (continueSplitsTx). To revert the line opens them again.
const NoteContinued = "continued"

// NoteStood is the notes key of the ledger line of a revert: the ids of the memories it gave a text back, or tried to, that its
// writer had there too. To revert the line takes that text back, and closes the marks of it. A memory is not named when the text
// it got back here is one the writer never saw: that is someone else's, and its marks stay. So they do with a line from before
// the key. A memory is taken out again once another write gave it, or chose for it, the same text (sharedTextTx): the text is
// then theirs too, whatever becomes of the revert.
const NoteStood = "stood"

// NoteShared is the notes key of the ledger line of a revert: of the memories taken out of NoteStood because a write of someone
// else gave them the same text, each with the common text of that write (splitNote, without the losing text). That one never saw the
// revert: undone while the text stands, it leaves a mark of it (markSharedTx).
const NoteShared = "shared"

// NoteClosed is the notes key of a change that closed marks: the id of each with how (audit_flags.resolution), for those the
// change settled by what it did to the memories or by what the cleanup said of them. Undone, it settled nothing: they open again.
// A mark an edit or a review closed stays closed, as whoever made it had both texts before them. One that a revert closed by bringing
// the losing text back opens again with the text gone: who wrote it knows nothing of either.
const NoteClosed = "closed"

// closedMark is a mark a change closed.
type closedMark struct{ id, how string }

// noteClosed names marks in the notes of c (NoteClosed).
func (c *Change) noteClosed(marks []closedMark) {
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
// reverts among own, which that write undid or is part of, are left alone. base is the common text of a write that set the text, nil
// for one that only chose it, having seen it here (NoteShared).
//
// 그런 쓰기는 이력에 흔적이 없을 수 있다. 여기 같은 글이 이미 서 있으면 버전이 늘지 않고, 같은 변경을 저마다 되돌린 것이면 원장 줄도 없다.
// 그래서 나중에 이력에서 찾지 않고 온 때에 적는다.
func sharedTextTx(tx *sql.Tx, id string, text Content, base func() (splitNote, error), own map[string]bool) error {
	vs, unread := historyTx(tx, id) // 읽지 못하면 같은 글로 본다: 가릴 수 없으면 표시가 남아야 한다
	if unread == nil && !slices.ContainsFunc(vs, func(v Version) bool { return v.mayBeUndo() && SameText(ContentOf(v.Memory), text) }) {
		return nil // 되돌리기가 이 글을 세운 적이 없다. 아래는 원장 전체를 훑으므로 이력만 보고 그친다
	}
	lines, err := ledgerLinesTx(tx, `revert_of<>'' AND notes LIKE ? AND notes LIKE ?`, `%"`+NoteStood+`":%`, `%"`+id+`"%`)
	if err != nil {
		return err
	}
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
		if base == nil {
			continue
		}
		shared, _ := e.Notes[NoteShared].(map[string]any)
		if shared = maps.Clone(shared); shared == nil {
			shared = map[string]any{}
		}
		if shared[id], err = base(); err != nil {
			return err
		}
		raw, err := json.Marshal(shared)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE ledger SET notes=json_set(notes,'$.`+NoteShared+`',json(?)) WHERE id=?`, string(raw), e.ID); err != nil {
			return err
		}
	}
	return nil
}

// mayBeUndo says that a revert may have written v: its action is none of those that only another kind of write leaves.
func (v Version) mayBeUndo() bool {
	return !slices.Contains([]string{"create", "update", "reviewed", actionRestore}, v.Action)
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
		base := func() (splitNote, error) {
			if known, ok := l.run.bases[id]; ok {
				return splitNote{Base: known.note.Base, BaseOf: known.note.BaseOf}, nil
			}
			note, _, err := commonTextTx(tx, []string{id}, l.Seen[id])
			return splitNote{Base: note.Base, BaseOf: note.BaseOf}, err
		}
		if err := sharedTextTx(tx, id, mine, base, own); err != nil {
			return err
		}
	}
	return nil
}

// markSharedTx marks the texts that line e, a revert undone now, brought back and that someone else set too (NoteShared), where
// undoing it took them away. A text that a mark told of already has had its say.
func markSharedTx(tx *sql.Tx, e LedgerEntry, now int64) error {
	shared, _ := e.Notes[NoteShared].(map[string]any)
	if len(shared) == 0 {
		return nil
	}
	var undo LedgerEntry
	if line, err := ledgerLineTx(tx, e.ID); err != nil {
		return err
	} else if undo, err = ledgerLineTx(tx, line.RevertedBy); errors.Is(err, ErrInvalid) {
		return nil
	} else if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(shared)) {
		m, err := getTx(tx, id)
		if missing(err) || err == nil && m.State != StateCurrent {
			continue
		} else if err != nil {
			return err
		}
		lost, ok, err := versionSnapshotTx(tx, id, e.Before.After[id])
		if unreadable(err) || err == nil && (!ok || SameText(ContentOf(lost), ContentOf(m))) {
			continue
		} else if err != nil {
			return err
		}
		if !slices.ContainsFunc(undo.Before.Memories, func(b Memory) bool { return b.ID == id && SameText(ContentOf(b), ContentOf(lost)) }) {
			continue // 그새 다른 글이 선 것이다: 그 글을 쓴 쪽이 이 글을 밀어냈다
		}
		told, err := toldTx(tx, id, ContentOf(lost))
		if err != nil {
			return err
		} else if told {
			continue
		}
		var note splitNote
		if raw, err := json.Marshal(shared[id]); err != nil || json.Unmarshal(raw, &note) != nil {
			note = splitNote{Base: baseUnknown}
		}
		note.Lost = lost.Version
		f := Flag{ID: splitID(e.ID, NoteShared+"|"+id), Kind: FlagSplit, MemoryID: id, Actor: ActorAutomation, At: now}
		if err := insertSplitTx(tx, f, note); err != nil {
			return err
		}
	}
	return nil
}

// toldTx says whether a mark, open or closed, tells of text in the history of memory id.
func toldTx(tx *sql.Tx, id string, text Content) (bool, error) {
	marks, _, err := readableSplitsTx(tx, `kind=? AND CASE other_id WHEN '' THEN memory_id ELSE other_id END=?`, FlagSplit, id)
	if err != nil {
		return false, err
	}
	for _, m := range marks {
		lost, ok, err := versionSnapshotTx(tx, id, m.Lost)
		if unreadable(err) {
			continue
		} else if err != nil {
			return false, err
		} else if ok && SameText(ContentOf(lost), text) {
			return true, nil
		}
	}
	return false, nil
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
		if moved, err := m.besideAgainTx(tx, e); err != nil {
			return err
		} else if !moved && m.Resolution != how[m.ID] {
			continue // 그 뒤에 다른 것이 닫았다
		}
		if lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost); unreadable(err) || err == nil && !ok {
			continue
		} else if err != nil {
			return err
		} else if err := reopenSplitTx(tx, m, ContentOf(lost)); err != nil {
			return err
		}
	}
	if err := splitsBackTx(tx, e); err != nil {
		return err
	}
	if err := markSharedTx(tx, e, now); err != nil {
		return err
	}
	own, err := saidSplitsTx(tx, e, `1`)
	if err != nil {
		return err
	}
	for _, m := range own {
		if settled, err := m.settledTx(tx); err != nil || settled {
			return err
		}
		if err := m.closeTx(tx, splitReverted, now); err != nil {
			return err
		}
	}
	return reopenBeforeTx(tx, e, map[string]bool{})
}

// splitsBackTx moves the marks beside the memories line e, undone now, put in the place of others, of texts in the history of those,
// beside the memory that stands in their place again: such a text lost to that one as well.
func splitsBackTx(tx *sql.Tx, e LedgerEntry) error {
	for _, b := range e.Before.Memories {
		left, ok, err := versionSnapshotTx(tx, b.ID, e.Before.After[b.ID])
		if unreadable(err) || err == nil && (!ok || b.State != StateCurrent || left.State != StateSuperseded) {
			continue
		} else if err != nil {
			return err
		}
		marks, _, err := readableSplitsTx(tx, `kind=? AND memory_id=? AND other_id<>'' AND resolution IN (?,?)`, FlagSplit, left.SupersededBy, StateRemoved, StateSuperseded)
		if err != nil {
			return err
		}
		for _, m := range marks {
			if covered, err := m.coveredTx(tx); err != nil {
				return err
			} else if !covered {
				continue
			}
			holder, err := getTx(tx, m.holder())
			if err == nil {
				holder, err = heirTx(tx, holder)
			}
			if missing(err) || err == nil && holder.State != StateCurrent {
				continue
			} else if err != nil {
				return err
			}
			lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost)
			if unreadable(err) || err == nil && !ok {
				continue
			} else if err != nil {
				return err
			}
			if err := m.moveTx(tx, holder.ID); err != nil {
				return err
			}
			if err := reopenSplitTx(tx, m, ContentOf(lost)); err != nil {
				return err
			}
		}
	}
	return nil
}

// besideAgainTx moves m, covered now, back beside the memory it was about when line e, undone now, put that one away, and says
// whether it did (splitsBackTx).
func (m *splitMark) besideAgainTx(tx *sql.Tx, e LedgerEntry) (bool, error) {
	if covered, err := m.coveredTx(tx); err != nil || !covered {
		return false, err
	}
	now, err := getTx(tx, m.MemoryID)
	if err == nil {
		now, err = heirTx(tx, now)
	}
	if missing(err) || err == nil && (now.ID == m.MemoryID || now.State != StateCurrent ||
		!slices.ContainsFunc(e.Before.Memories, func(b Memory) bool { return b.ID == now.ID && b.State == StateCurrent })) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, m.moveTx(tx, now.ID)
}

// moveTx makes m, whose losing text stays where it is, a mark about memory id.
func (m *splitMark) moveTx(tx *sql.Tx, id string) error {
	holder := m.holder()
	if m.MemoryID, m.OtherID = id, holder; holder == id {
		m.OtherID = ""
	}
	_, err := tx.Exec(`UPDATE audit_flags SET memory_id=?, other_id=? WHERE id=?`, m.MemoryID, m.OtherID, m.ID)
	return err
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

// closeTx closes m with how: open, or covered (coverSplitTx), which the line that put its memory away then does not open again.
func (m splitMark) closeTx(tx *sql.Tx, how string, now int64) error {
	if m.ResolvedAt == 0 {
		return closeSplitTx(tx, m.ID, how, now)
	}
	covered, err := m.coveredTx(tx)
	if err != nil || !covered {
		return err
	}
	_, err = tx.Exec(`UPDATE audit_flags SET resolution=? WHERE id=?`, how, m.ID)
	return err
}

// coveredTx says whether m is closed only because the memory it is about was put away, by a line that stands.
func (m splitMark) coveredTx(tx *sql.Tx) (bool, error) {
	if m.ResolvedAt == 0 || m.Resolution != StateRemoved && m.Resolution != StateSuperseded {
		return false, nil
	}
	by, err := putAwayLineTx(tx, m.MemoryID)
	how, _ := by.Notes[NoteClosed].(map[string]any)
	return how[m.ID] == m.Resolution, err
}

// putAwayLineTx is the ledger line that put memory id away as it is now, without an id when it is a current value or gone, or when
// no line tells.
func putAwayLineTx(tx *sql.Tx, id string) (LedgerEntry, error) {
	now, err := getTx(tx, id)
	if missing(err) || err == nil && now.State == StateCurrent {
		return LedgerEntry{}, nil
	} else if err != nil {
		return LedgerEntry{}, err
	}
	lines, err := linesOfTx(tx, id)
	if err != nil {
		return LedgerEntry{}, err
	}
	for _, l := range lines {
		if slices.ContainsFunc(l.Before.Memories, func(b Memory) bool { return b.ID == id && b.State == StateCurrent && !unchangedBy(l.LedgerEntry, b) }) {
			return l.LedgerEntry, nil
		}
	}
	return LedgerEntry{}, nil
}

// coverSplitTx has the line that put memory now away open the mark id once it is undone (NoteClosed), as if it had closed it, and
// says whether there is such a line. The mark itself is the caller's to close, with the state of now.
func coverSplitTx(tx *sql.Tx, id string, now Memory) (bool, error) {
	if cs := changeOf(tx); cs != nil && cs.before[now.ID].State == StateCurrent { // 이 쓰기가 치운다: 그 줄은 아직 없다
		cs.closed = append(cs.closed, closedMark{id, now.State})
		return true, nil
	}
	by, err := putAwayLineTx(tx, now.ID)
	if err != nil || by.ID == "" {
		return false, err
	}
	how, _ := by.Notes[NoteClosed].(map[string]any)
	how = maps.Clone(how)
	if how == nil {
		how = map[string]any{}
	}
	how[id] = now.State
	raw, err := json.Marshal(how)
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(`UPDATE ledger SET notes=json_set(CASE WHEN json_valid(notes) THEN notes ELSE '{}' END,'$.`+NoteClosed+`',json(?)) WHERE id=?`, string(raw), by.ID)
	return err == nil, err
}

// settledTx says whether m was closed for good: not by a revert, nor by a write that went on from its text and is undone, nor as its
// memory was put away.
func (m splitMark) settledTx(tx *sql.Tx) (bool, error) {
	if m.ResolvedAt == 0 || m.Resolution == splitReverted {
		return false, nil
	} else if covered, err := m.coveredTx(tx); err != nil || covered {
		return false, err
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
	from, err := beforeSplitsTx(tx, e, `1`)
	if err != nil {
		return err
	}
	for _, m := range from {
		if err := m.closeTx(tx, splitContinued, now); err != nil {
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

// reopenSplitTx opens the closed mark m, whose losing text is lost, again. It stays closed when the memory it is about has the text or
// an open mark of it (openTwinTx), and when that one is no current value: then until it is one again (coverSplitTx).
func reopenSplitTx(tx *sql.Tx, m splitMark, lost Content) error {
	now, err := getTx(tx, m.MemoryID)
	if missing(err) || err == nil && now.State == StateCurrent && SameText(ContentOf(now), lost) {
		return nil
	} else if err != nil {
		return err
	} else if now.State != StateCurrent {
		covered, err := coverSplitTx(tx, m.ID, now)
		if err != nil || !covered {
			return err
		}
		_, err = tx.Exec(`UPDATE audit_flags SET resolution=? WHERE id=?`, now.State, m.ID)
		return err
	}
	if twin, err := m.openTwinTx(tx); err != nil || twin != "" {
		return err
	}
	_, err = tx.Exec(`UPDATE audit_flags SET resolved_at=0, resolution='' WHERE id=?`, m.ID)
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
