package memory

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// 갈라진 되돌리기: 쓴 쪽이 되돌린 변경 뒤에 그쪽이 모르는 일이 여기 있을 때 적는 곳이다. 늘 참이어야 하는 것은 갈라진 쓰기
// (late_write.go)와 같고, 하나가 더 있다: 되돌린 변경이 여기서 남긴 것 말고는 아무것도 지우지 않는다.
//
//   - 그 변경 뒤로 내용이 그대로면 여기 선 대로 되돌린다. 그 변경이 여기서 갈라져 적혔으면 쓴 쪽이 받은 답(Late.Mine)과 다를 수
//     있다: 돌아가는 것은 여기서 그 변경 앞에 있던 값이다. 답대로 적으면 그 변경이 밀어냈던 남의 글 위에 공통 글이 올라간다.
//   - 아니면 되돌린 결과로 고친 것으로 보고 기억마다 editTx로 적는다. 출처와 연결은 원장이 아는 대로 되돌린다.
//   - 되돌리는 글에 남이 그 뒤로 근거를 붙였으면 그 글은 남이 다시 말한 것이다(theirsNowTx). 그 기억은 그대로 두고 되돌린 글이 밀린다.

// revertLateTx undoes the lines of p for the late write of tx whose memories are not as its writer saw them.
func (s *Store) revertLateTx(tx *sql.Tx, p undoPlan, who Who, reason string, res *RevertResult) error {
	l := s.late(tx)
	if p.session != "" && len(l.Undone) == 0 {
		return ErrUnseen // 쓴 쪽이 무엇을 되돌렸는지 모른다: 그쪽이 본 적 없는 줄까지 되돌릴 수 있다
	}
	f, err := revertFactsTx(tx, p)
	if err != nil {
		return err
	}
	for _, e := range p.about {
		// 완전히 지운 기억만 빼고 되돌린다. 옮긴 기억은 다른 저장소에 있으니 여기에 다시 만들지 않고, 파일에는 합칠 결과가 없다.
		refusal := lineRefusal(e, f)
		if p.session != "" {
			refusal = sessionLineRefusal(e, f)
		} else if refusal == nil && e.Before.File != nil {
			refusal = ErrNoLocalFiles
		}
		if refusal != nil && !errors.Is(refusal, ErrLedgerForgotten) {
			return refusal
		}
	}
	if said, err := l.removesSaidSince(s.nowMs()); err != nil {
		return err
	} else if !said {
		if _, err := tx.Exec(`SAVEPOINT undo`); err != nil {
			return err
		}
		if err := s.undoPlannedTx(tx, p, who, reason, res); err == nil {
			// 되돌리기의 되돌리기는 쓴 쪽이 본 적 없는 글을 덮을 수 있다.
			return s.markLinesTx(tx, 0)
		} else if mayPass(err) {
			return err
		}
		if _, err := tx.Exec(`ROLLBACK TO undo`); err != nil {
			return err
		}
		l.run = newLateRun(tx)
	}
	return s.undoAsEditsTx(tx, p, who, reason, res)
}

// undoAsEditsTx writes what the revert of the lines of p left on its writer's side (Late.Mine) as edits of the memories the
// lines are about, with the first line it undoes. Each line that is still in effect gets a line of its own that undoes its
// sources and its links; of one undone here already neither is touched again.
func (s *Store) undoAsEditsTx(tx *sql.Tx, p undoPlan, who Who, reason string, res *RevertResult) error {
	*res = RevertResult{}
	l := s.late(tx)
	set := p.set
	if p.session == "" {
		if set[0].RevertedBy != "" {
			set = nil
		}
	} else {
		l.linePerRevert()
	}
	j := &judging{s: s, tx: tx, l: l, now: s.nowMs(), w: lateWrite{undoes: true, who: who, action: "revert",
		confirms: func(_, _ Memory) bool { return false }}, undone: set}
	j.w.reason = "되돌림 " + p.about[0].ID
	first := Change{Kind: ChangeRevert, Basis: strings.TrimSpace(j.w.reason + "\n" + ClipRunes(MaskSecrets(reason), 300))}
	lines := append(slices.Clone(set), LedgerEntry{})[:max(1, len(set))]
	for i, e := range lines {
		if err := func() error {
			j.cs, j.kept = beginChange(tx), nil
			defer j.cs.close(tx)
			if i == 0 {
				if err := j.undoTextsTx(p.about); err != nil {
					return err
				}
			}
			c := first
			if e.ID != "" {
				c = undoChange(e, reason)
				if err := j.undoBesideTx(e); err != nil {
					return err
				}
			}
			// 이 되돌리기가 밀어낸, 쓴 쪽이 모르는 핵심은 그 자리의 기억이 잇는다. 되돌린 기억의 핵심은 결과가 스스로 말한다.
			for _, id := range j.cs.order {
				m, err := getTx(tx, id)
				if err != nil {
					return err
				}
				if _, known := l.Mine[id]; !known && j.cs.before[id].State == StateCurrent && m.State == StateSuperseded {
					j.cs.displaced = append(j.cs.displaced, id)
				}
			}
			if err := j.finishTx(c); err != nil {
				return err
			}
			res.add(j.out.change, c.RevertOf, slices.Clone(j.cs.order), j.cs)
			return nil
		}(); err != nil {
			return err
		}
	}
	return closeUndoneSplitsTx(tx, p.about, s.recordedAt(j.now))
}

// undoTextsTx writes the memories of Late.Mine that the lines read are about: those the revert put away, those it left
// current, those it left replaced by one of these, and at last the core places it gave back, once there is room.
//
// 주제 자리는 먼저 모두 비운다: 저희끼리 주고받은 자리에서 차례 때문에 서로를 밀어내면 안 된다(undoSeatTx와 같은 까닭).
func (j *judging) undoTextsTx(read []LedgerEntry) error {
	ids := j.undoneMemories(read)
	for _, id := range ids {
		if theirs, err := j.theirsNowTx(read, id); err != nil {
			return err
		} else if theirs {
			j.stays = append(j.stays, id)
		}
	}
	for _, id := range ids {
		if err := setSeatTx(j.tx, id, ""); err != nil {
			return err
		}
	}
	gone := 0
	for _, id := range ids {
		j.about = id
		if err := j.editTx(id); err != nil {
			return err
		}
		if j.nothing {
			gone++
		}
		j.nothing = false
		if j.l.Mine[id].State != StateCurrent {
			j.knowing = append(j.knowing, id)
		}
	}
	j.nothing = gone == len(ids) && gone > 0
	for _, id := range ids {
		j.about = id
		if err := j.reseatTx(id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if j.pinsBack(id) {
			if err := j.pinTx(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// undoneTextTx is what the text of now, the memory of Late.Mine id, comes to when each line undone here takes back the text it
// left: a line that left no other text than it found takes back none. ok is false when no line undone here changed the memory,
// or another text came after one. A memory the undo puts away has no text of its own to put back then, nor when it is put away
// here already: what the writer was left with is that of the lines undone, and would be marked as a text that lost.
func (j *judging) undoneTextTx(id string, now Memory) (text Content, ok bool, err error) {
	text = ContentOf(now)
	away := j.l.Mine[id].State != StateCurrent
	if away && now.State != StateCurrent {
		return text, true, nil
	}
	for _, e := range j.undone {
		i := slices.IndexFunc(e.Before.Memories, func(b Memory) bool { return b.ID == now.ID })
		if i < 0 || !bumped(e, now.ID) {
			continue
		}
		left, had, err := versionSnapshotTx(j.tx, now.ID, e.Before.After[now.ID])
		if err != nil || !had {
			return ContentOf(now), away, err
		}
		ok = true
		was := ContentOf(e.Before.Memories[i])
		if SameText(ContentOf(left), was) || SameText(text, was) {
			continue
		} else if !SameText(text, ContentOf(left)) {
			return ContentOf(now), away, nil
		}
		text = was
	}
	return text, ok || away, nil
}

// theirsNowTx says whether the text the undo of lines, newest first, takes back from memory id is one that others gave a source
// of their own since: an undo made here is refused for it (heldSinceTx), and a late one leaves that memory as it is.
func (j *judging) theirsNowTx(lines []LedgerEntry, id string) (bool, error) {
	now, err := getTx(j.tx, id)
	if missing(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	text := ContentOf(now)
	for _, e := range lines {
		if !bumped(e, id) {
			continue
		}
		left, had, err := versionSnapshotTx(j.tx, id, max(1, e.Before.After[id]))
		if err != nil {
			return false, err
		} else if !had || !SameText(text, ContentOf(left)) {
			continue
		}
		if grounded, err := groundedSinceTx(j.tx, e, "", id, lines); err != nil || grounded {
			return grounded, err
		}
		if i := slices.IndexFunc(e.Before.Memories, func(b Memory) bool { return b.ID == id }); i >= 0 {
			text = ContentOf(e.Before.Memories[i])
		}
	}
	return false, nil
}

// undoneMemories are the memories of Late.Mine the undo writes, in the order it does. One the lines read say nothing of, not
// even as what stood in the place of one of theirs, is left alone: the change never did anything to it here.
func (j *judging) undoneMemories(read []LedgerEntry) []string {
	about := map[string]bool{}
	for _, e := range read {
		for _, id := range lineMemories(e) {
			about[id] = true
		}
	}
	rank := func(id string) int {
		return slices.Index([]string{StateRemoved, StateCurrent, StateSuperseded}, j.l.Mine[id].State)
	}
	var ids []string
	for id, mine := range j.l.Mine {
		seen, ok := j.l.Seen[id]
		if ok && (about[id] || about[seen.SupersededBy] || about[mine.SupersededBy]) {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return ids
}

// pinsBack says whether the revert gave memory id its core place back.
func (j *judging) pinsBack(id string) bool {
	mine, seen := j.l.Mine[id], j.l.Seen[id]
	return mine.Pinned && mine.State == StateCurrent && !(seen.Pinned && seen.State == StateCurrent)
}

// putAwayTx takes out of mine, what the revert left of now, what must not be written here: the core place that waits for the
// others to leave (undoTextsTx), and a state that puts the memory away when it is put away here already, or in favour of one
// that is not here any more.
func (j *judging) putAwayTx(now Memory, seen Content, mine *Content) error {
	if j.pinsBack(j.about) {
		mine.Pinned = false
	}
	if mine.State == StateCurrent || stateBundle(*mine) == stateBundle(seen) {
		return nil
	}
	if j.l.Mine[mine.SupersededBy].State == StateRemoved { // 대신하는 기억도 같은 되돌리기가 치웠다: 저장이 모두 없던 것이 된다
		mine.State, mine.SupersededBy = StateRemoved, ""
	}
	keep := now.State != StateCurrent
	if mine.State == StateSuperseded && !keep {
		by, err := j.reachTx(mine.SupersededBy)
		if err != nil {
			return err
		}
		if keep = by == ""; !keep {
			m, err := getTx(j.tx, by)
			if err == nil {
				m, err = heirTx(j.tx, m)
			}
			if err != nil && !missing(err) {
				return err
			}
			keep = err != nil || m.State != StateCurrent || m.ID == now.ID
			mine.SupersededBy = by
		}
	}
	if keep {
		mine.State, mine.SupersededBy, mine.StaleReason = seen.State, seen.SupersededBy, seen.StaleReason
	}
	return nil
}

// reviewBeforeTx is the review date next, what the undo leaves of cur, gets: the one from before the lines undone, unless
// someone confirmed the memory after them.
func (j *judging) reviewBeforeTx(cur, next Memory) (int64, error) {
	var newest, oldest *LedgerEntry
	for i, e := range j.undone {
		if bumped(e, next.ID) && !slices.Contains(e.Before.Created, next.ID) {
			if newest == nil {
				newest = &j.undone[i]
			}
			oldest = &j.undone[i]
		}
	}
	if newest == nil {
		return cur.ReviewAt, nil
	}
	i := slices.IndexFunc(oldest.Before.Memories, func(b Memory) bool { return b.ID == next.ID })
	var err error
	if next.ReviewAt = oldest.Before.Memories[i].ReviewAt; next.hasShortPeriod() {
		if next.ReviewAt, err = settledReviewTx(j.tx, next, oldest.ID); err != nil {
			return 0, err
		}
	}
	return undoneReviewTx(j.tx, *newest, cur, next)
}

// undoBesideTx undoes what line e did beside the values of its memories: the review dates it moved, its sources, its links
// and its activity row. The sources stay with a memory whose undo lost: they are what its text here stands on.
func (j *judging) undoBesideTx(e LedgerEntry) error {
	if _, err := undoMovesTx(j.tx, j.cs, e); err != nil {
		return err
	}
	lost := func(id string) bool { return slices.Contains(j.lost, id) }
	b := e.Before
	b.SourceIDs, b.SourcesGone = nil, nil
	for _, id := range e.Before.SourceIDs {
		if g, ok, err := standingTx(j.tx, id); err != nil {
			return err
		} else if ok && !lost(g.MemoryID) {
			b.SourceIDs = append(b.SourceIDs, id)
		}
	}
	for _, g := range e.Before.SourcesGone {
		if !lost(g.MemoryID) {
			b.SourcesGone = append(b.SourcesGone, g)
		}
	}
	if err := undoSourcesTx(j.tx, j.cs, Change{Kind: ChangeRevert, RevertOf: e.ID, Before: LedgerBefore{App: j.s.Guarded}}, b); err != nil {
		return err
	}
	for _, id := range lineMemories(e) {
		j.about = id
		if err := j.reseatTx(id); err != nil {
			return err
		}
	}
	if err := undoLinksTx(j.tx, e, "되돌림 "+e.ID, j.now); err != nil {
		return err
	}
	return undoActivityTx(j.tx, e)
}
