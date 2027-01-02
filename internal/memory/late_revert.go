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
//   - 아니면 기억마다 그 변경이 여기서 한 일을 거둔 값을 지금과 합쳐 적는다(late_takeback.go). 출처와 연결은 원장이 아는 대로 되돌린다.

// revertReasonHead는 되돌리기가 바꾼 것에 저장소가 적는 까닭의 머리다(undoTx의 것도 같은 말이다). RemovalNote가 이것으로
// 알아본다.
const revertReasonHead = "되돌림 "

// revertLateTx undoes the lines of p for the late write of tx whose memories are not as its writer saw them.
func (s *Store) revertLateTx(tx *sql.Tx, p undoPlan, who Who, reason string, res *RevertResult) error {
	l := s.late(tx)
	if p.unchanged != nil {
		*res = RevertResult{}
		if m, err := getTx(tx, p.unchanged.MemoryID); err == nil && m.State == StateRemoved { // 쓴 쪽은 되살아난 줄 안다
			l.run.note(noteKeptRemoved, m.ID)
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		return nil
	}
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
	if said, err := l.outdatesSaidSince(s.nowMs()); err != nil {
		return err
	} else if !said {
		if _, err := tx.Exec(`SAVEPOINT undo`); err != nil {
			return err
		}
		if err := s.undoPlannedTx(tx, p, who, reason, res); err != nil && mayPass(err) {
			return err
		} else if err == nil {
			if out, err := l.outseated(); err != nil {
				return err
			} else if !out {
				// 되돌리기의 되돌리기는 쓴 쪽이 본 적 없는 글을 덮을 수 있다.
				return s.markLinesTx(tx, 0)
			}
		}
		if _, err := tx.Exec(`ROLLBACK TO undo`); err != nil {
			return err
		}
		l.run = newLateRun(tx)
	}
	return s.undoAsEditsTx(tx, p, who, reason, res)
}

// outseated says whether a memory the revert made current again on its writer's side came back here only to lose its topic seat to
// another one: that is told only when the undo is written beside what stands here (undoAsEditsTx).
func (l *Late) outseated() (bool, error) {
	for id, mine := range l.Mine {
		if mine.State != StateCurrent || l.Seen[id].State == StateCurrent {
			continue
		}
		if m, err := getTx(l.run.tx, id); err != nil && !missing(err) {
			return false, err
		} else if err == nil && m.State == StateSuperseded {
			return true, nil
		}
	}
	return false, nil
}

// changedNothingTx says whether change is a write applied here that left no line, as there was nothing left for it to change, and
// gives the record of it. Only the revert that comes as a late write asks: its writer saw the change made.
func (s *Store) changedNothingTx(tx *sql.Tx, change string) (SaveRequest, bool) {
	if l := s.late(tx); l == nil || l.First {
		return SaveRequest{}, false
	}
	did, ok, err := opTx(tx, change)
	return did, ok && err == nil // 읽지 못하면 없다고 한 오류가 그대로 나간다
}

// undoAsEditsTx writes the revert of the lines of p as an edit of each memory they wrote (takeBackTx), all with the first line it
// undoes. Each line that is still in effect gets a line of its own that undoes its sources and its links; of one undone here
// already neither is touched again.
func (s *Store) undoAsEditsTx(tx *sql.Tx, p undoPlan, who Who, reason string, res *RevertResult) error {
	*res = RevertResult{}
	l := s.late(tx)
	l.run.undoes = p.about
	set := p.set
	if p.session == "" {
		if set[0].RevertedBy != "" {
			set = nil
		}
	} else {
		l.linePerRevert()
	}
	j := &judging{s: s, tx: tx, l: l, now: s.nowMs(), undone: p.about,
		w: lateWrite{who: who, action: actionUndo, reason: revertReasonHead + p.about[0].ID}}
	first := Change{Kind: ChangeRevert, Basis: strings.TrimSpace(j.w.reason + "\n" + ClipRunes(MaskSecrets(reason), 300))}
	var plan map[string]*taken
	var lines []*besideUndo
	for _, e := range append(slices.Clone(set), LedgerEntry{})[:max(1, len(set))] {
		lines = append(lines, &besideUndo{e: e, cs: newChangeSet()})
	}
	for i, u := range lines {
		e := u.e
		if err := func() error {
			j.cs, j.kept = u.cs, nil
			j.cs.collect(tx)
			defer j.cs.close(tx)
			if i == 0 {
				var err error
				if plan, err = j.takeBackTx(p.read, lines); err != nil {
					return err
				}
			}
			c := first
			if e.ID != "" {
				c = undoChange(e, reason)
				if err := j.undoBesideTx(u); err != nil {
					return err
				}
			}
			// 이 되돌리기가 밀어낸 남의 핵심은 그 자리의 기억이 잇는다. 되돌린 기억의 핵심은 되돌린 줄이 스스로 말한다.
			for _, id := range j.cs.order {
				m, err := getTx(tx, id)
				if err != nil {
					return err
				}
				if plan[id] == nil && j.cs.before[id].State == StateCurrent && m.State == StateSuperseded {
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
	return nil
}

// reviewBeforeTx is the review date next, what the undo leaves of t, gets: the one from before the lines taken out, unless
// someone confirmed the memory after them.
func (j *judging) reviewBeforeTx(t *taken, next Memory) (int64, error) {
	var newest, oldest *LedgerEntry
	for i, e := range t.lines {
		k := slices.IndexFunc(e.Before.Memories, func(b Memory) bool { return b.ID == next.ID })
		if k < 0 {
			continue // 만든 줄이다: 그 앞의 날이 없다
		}
		if newest == nil {
			newest = &t.lines[i]
		}
		oldest, next.ReviewAt = &t.lines[i], e.Before.Memories[k].ReviewAt
	}
	if newest == nil {
		return t.now.ReviewAt, nil
	}
	if next.hasShortPeriod() {
		var err error
		if next.ReviewAt, err = settledReviewTx(j.tx, next, oldest.ID); err != nil {
			return 0, err
		}
	}
	return undoneReviewTx(j.tx, *newest, t.now, next)
}

// besideUndo is what the undo of line e does beside the values of its memories, collected in cs. Its sources go first
// (takeSourcesTx), before any memory is written: their trust says which topic seat and core place a memory can have.
type besideUndo struct {
	e    LedgerEntry
	cs   *changeSet
	b    LedgerBefore   // what the line did to sources, without those a memory keeps (taken.keepsSources)
	took map[string]int // takeSourcesTx
}

// takeSourcesTx takes off the sources the line attached, and puts back those it took off, but for the memories of plan that
// keep them.
func (u *besideUndo) takeSourcesTx(tx *sql.Tx, plan map[string]*taken) error {
	keeps := func(id string) bool { return plan[id] != nil && plan[id].keepsSources(u.e) }
	u.b = u.e.Before
	u.b.SourceIDs, u.b.SourcesGone = nil, nil
	for _, id := range u.e.Before.SourceIDs {
		if g, ok, err := standingTx(tx, id); err != nil {
			return err
		} else if ok && !keeps(g.MemoryID) {
			u.b.SourceIDs = append(u.b.SourceIDs, id)
		}
	}
	for _, g := range u.e.Before.SourcesGone {
		if !keeps(g.MemoryID) {
			u.b.SourcesGone = append(u.b.SourcesGone, g)
		}
	}
	u.cs.collect(tx)
	var err error
	u.took, err = takeSourcesTx(tx, u.cs, u.b)
	return err
}

// keepSourcesTx undoes takeSourcesTx for memory id, whose text lost: it keeps the sources as the line left them.
func (u *besideUndo) keepSourcesTx(tx *sql.Tx, id string) error {
	took := map[string]int{}
	var gone []GoneSource
	var ids []string
	for i, g := range u.cs.sourcesGone {
		if g.MemoryID != id {
			for src, at := range u.took {
				if at == i {
					took[src] = len(gone)
					ids = append(ids, src)
				}
			}
			gone = append(gone, g)
		} else if _, err := reattachTx(tx, g); err != nil {
			return err
		}
	}
	var attached []string
	for _, src := range u.cs.sources {
		if u.cs.owners[src] != id {
			attached = append(attached, src)
			continue
		}
		if _, err := tx.Exec(`DELETE FROM sources WHERE id=?`, src); err != nil {
			return err
		}
		delete(u.cs.owners, src)
		delete(u.cs.back, src)
	}
	u.cs.sourcesGone, u.cs.sources, u.took, u.b.SourceIDs = gone, attached, took, ids
	u.b.SourcesGone = slices.DeleteFunc(u.b.SourcesGone, func(g GoneSource) bool { return g.MemoryID == id })
	return nil
}

// undoBesideTx does the rest of u, once the memories are written: the review dates the line moved, the sources that depend on
// what the memories say now, its links and its activity row.
func (j *judging) undoBesideTx(u *besideUndo) error {
	e := u.e
	if _, err := undoMovesTx(j.tx, j.cs, e); err != nil {
		return err
	}
	if err := putSourcesBackTx(j.tx, j.cs, Change{Kind: ChangeRevert, RevertOf: e.ID, Before: LedgerBefore{App: j.s.Guarded}}, u.b, u.took); err != nil {
		return err
	}
	for _, id := range lineMemories(e) {
		if err := j.reseatTx(id); err != nil {
			return err
		}
	}
	if err := undoLinksTx(j.tx, e, revertReasonHead+e.ID, j.now); err != nil {
		return err
	}
	return undoActivityTx(j.tx, e)
}
