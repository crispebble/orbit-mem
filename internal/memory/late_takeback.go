package memory

import (
	"cmp"
	"database/sql"
	"maps"
	"slices"
)

// 갈라진 되돌리기가 기억의 값에 하는 일이다. 쓴 쪽이 받은 답(Late.Mine)의 값은 보지 않는다: 그쪽 컴퓨터의 끝 상태라, 거기 있는 값이 이 줄이
// 여기서 남긴 것인지 추리해야 한다. 원장은 그것을 안다. 그래서 되돌릴 줄을 새것부터 메모리에서 거두어(takeBack) 기억마다 바탕과
// 결과 한 쌍을 만들고, 지금과 한 번 견줘(Judge) 한 번 적는다. 줄마다 적으면 되돌리는 길에 지나간 글이 밀린 글이 되고, 되돌리기의 때를 얻은
// 중간의 글이 다음 줄을 이긴다. 늘 참이어야 하는 것은 다섯이다.
//
//   - 되돌린 줄이 여기서 남긴 값은 그 줄 앞의 값으로 돌아가고, 다른 값은 그대로다.
//   - 상관없는 남의 변경(다른 칸)이 끼어도 나머지 결과는 끼지 않았을 때와 같다.
//   - 되돌린 줄이 거둔 기억과 되돌아온 기억이 함께 현재값으로 남지 않는다. 앞의 것이 남의 근거로 남으면 옛 글은 그 옆에 밀린 글로 보인다.
//   - 되돌린 줄이 쓴 글을 가리키는 열린 표시는 남지 않는다(split_settle.go). 되돌리기가 다시 세운 글은 그것을 말한 줄의 것이다.
//   - 되돌리려던 기억이 남의 근거 때문에 남으면 표시나 알림이 있다.
//
// 돌아올 기억의 주제 자리에 되돌리지 않는 기억이 서 있으면 돌아오지 않고 그 옆에 표시한다. 버전 기록이 없는 옛 줄은 그 기억의 값을
// 건너뛴다.

// lineStep is what one ledger line did to the values of one memory: from was, version before, to left, version after. A line
// that made the memory (made) has no version before, and was is the memory put away.
type lineStep struct {
	id            string
	before, after int
	was, left     Content
	made          bool
}

// taken is what the undo of lines, newest first, asks of the memory now is: base is it as the newest of them left it here, and
// mine the same with what each of them did taken out.
type taken struct {
	now        Memory
	base, mine Content
	lines      []LedgerEntry
	text       Content   // 되돌리면 서는 글. 그것을 적지 않으면(said, gone) mine의 글과 다르다
	common     splitNote // 그 글이 밀릴 때 표시할 공통 글
	made       bool      // 되돌리는 줄이 만든 기억이다: 그 앞의 글이 없다
	said       bool      // 되돌리는 글에 남이 근거를 붙였다: 그 글은 남이 다시 말한 것이라 남는다
	saidAt     int       // 그 글을 쓴 줄이 lines의 몇째인지
	stays      bool      // 거두려던 기억이 그 근거 때문에 남는다
	gone       bool      // 되돌리는 글이 이미 여기서 남의 글에 졌다: 지금 글은 되돌릴 것이 아니다
	marked     bool      // 되돌리는 글이 밀려 표시가 있다: common은 그 표시의 것이다
	behind     string    // 이것이 다시 서지 못하게 그 자리에 남는 현재값
	lost       bool      // 되돌린 글이나 상태가 끝내 적히지 않았다
}

// lineStepsTx is what line e did to each memory it wrote and that has the versions to tell.
func lineStepsTx(tx *sql.Tx, e LedgerEntry) ([]lineStep, error) {
	var steps []lineStep
	replaced := map[string]string{} // 대신한 기억 → 그 줄이 그것으로 대체한 현재값
	made := slices.Clone(e.Before.Created)
	if id, old, err := legacyReplacedTx(tx, e); err != nil {
		return nil, err
	} else if id != "" {
		made, replaced[id] = append(made, id), old
	}
	for _, b := range e.Before.Memories {
		made = slices.DeleteFunc(made, func(id string) bool { return id == b.ID })
		if unchangedBy(e, b) {
			continue
		}
		after, ok := e.Before.After[b.ID]
		if !ok {
			after = b.Version + 1 // 바꾼 뒤의 버전을 적지 않은 옛 줄
		}
		left, had, err := versionSnapshotTx(tx, b.ID, after)
		if err != nil {
			return nil, err
		} else if !had {
			continue
		}
		if b.State == StateCurrent && left.State == StateSuperseded {
			replaced[left.SupersededBy] = b.ID
		}
		if b, err = screenSnapshot(b); err != nil {
			return nil, err
		}
		steps = append(steps, lineStep{id: b.ID, before: b.Version, after: after, was: ContentOf(b), left: ContentOf(left)})
	}
	for _, id := range uniq(made) {
		after := max(1, e.Before.After[id])
		m, had, err := versionSnapshotTx(tx, id, after)
		if err != nil {
			return nil, err
		} else if !had {
			continue
		}
		left := ContentOf(m)
		was := left
		was.Pinned = false
		if left.State == StateCurrent { // 도착하자마자 밀린 저장은 이미 물러나 있다: 거둘 상태가 없다
			was.State, was.SupersededBy = StateRemoved, ""
			if old := replaced[id]; old != "" {
				was.State, was.SupersededBy = StateSuperseded, old
			}
		}
		steps = append(steps, lineStep{id: id, after: after, was: was, left: left, made: true})
	}
	return steps, nil
}

// planTx takes the lines undone here out of the memories they wrote, in memory. read are the lines the revert looked at. A line
// that is undone here already took its values back then, and is passed by but for those a later line undone now had brought back.
func (j *judging) planTx(read []LedgerEntry) (map[string]*taken, error) {
	back, err := j.putBackTx(read)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range j.undone {
		ids = append(ids, lineMemories(e)...)
	}
	marks, err := lostSplitsTx(j.tx, uniq(ids))
	if err != nil {
		return nil, err
	}
	plan := map[string]*taken{}
	for _, e := range j.undone {
		n, err := revertsOfTx(j.tx, e.ID, "")
		if err != nil {
			return nil, err
		}
		steps, err := lineStepsTx(j.tx, e)
		if err != nil {
			return nil, err
		}
		for _, st := range steps {
			t := plan[st.id]
			if n%2 == 1 {
				if t != nil && !t.said && !t.gone { // 뒤의 줄을 거두어 그 값이 다시 나왔으면, 이미 되돌린 줄이라도 그 앞으로 간다
					t.mine, t.text = takeBack(t.mine, st.left, st.was), takeBack(t.text, st.left, st.was)
				}
				continue
			}
			if is, err := back[st.id].tookTx(j.tx, st, t); err != nil {
				return nil, err
			} else if is {
				continue
			}
			if t == nil {
				now, err := getTx(j.tx, st.id)
				if missing(err) {
					continue
				} else if err != nil {
					return nil, err
				}
				t = &taken{now: now, base: st.left, mine: cloneSets(st.left), text: st.left, common: splitNote{Base: st.after, BaseOf: st.id}}
				plan[st.id] = t
			}
			if err := j.takeOutTx(t, e, st, marks); err != nil {
				return nil, err
			}
		}
	}
	for _, t := range plan {
		if t.gone { // 바탕을 되돌린 글로 두면, 때가 더 나중인 되돌리기가 이미 이긴 남의 글을 공통 글로 밀어낸다
			t.base.Title, t.base.Body, t.mine.Title, t.mine.Body = t.now.Title, t.now.Body, t.now.Title, t.now.Body
		}
		if t.made { // 되돌아올 글이 없다. 거두는 기억은 글을 그대로 지닌 채 물러난다
			if !t.said {
				t.mine.Title, t.mine.Body = t.base.Title, t.base.Body
			}
			t.text = t.mine
		}
	}
	for _, t := range plan {
		t.lost = t.said
		if t.behind, err = j.behindTx(t, plan); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

// takeOutTx takes what line e did, st, out of t.
func (j *judging) takeOutTx(t *taken, e LedgerEntry, st lineStep, marks []splitMark) (err error) {
	wrote := st.made || !SameText(st.left, st.was)
	switch {
	case !t.said && len(t.lines) > 0 && st.left.State == StateCurrent && st.was.State != StateCurrent && SameText(ContentOf(t.now), st.left) && !SameText(ContentOf(t.now), t.base):
		// 되돌리는 뒤의 줄은 졌거나 남이 이미 되돌려, 이 줄이 세운 글이 여기 서 있다. 남도 그 글을 말했으면 기억은 그들의 것이기도 하다.
		t.said, err = j.saidSinceTx(e, st.id)
		t.saidAt = len(t.lines)
	case t.said || t.gone || !SameText(t.mine, st.left): // 이미 멈췄거나, 그 줄이 여기서 남긴 글이 아니다
	case !wrote && st.was.State != StateCurrent && st.left.State == StateCurrent && SameText(ContentOf(t.now), t.base):
		t.said, err = j.saidAwayTx(e, st)
		t.saidAt = len(t.lines)
	case !wrote:
	case SameText(ContentOf(t.now), t.base):
		if t.said, err = j.saidSinceTx(e, st.id); err == nil && !t.said && !t.marked { // 기억이 대체되어 밀린 글은 그 기억에 그대로 있다
			t.marked, err = j.lostTx(t, marks)
		}
		t.saidAt = len(t.lines)
	default:
		t.gone, err = j.lostTx(t, marks)
		t.marked = t.marked || t.gone
	}
	if err != nil {
		return err
	}
	t.lines, t.made = append(t.lines, e), t.made || st.made
	next := takeBack(t.mine, st.left, st.was)
	t.text = takeBack(t.text, st.left, st.was)
	if t.said || t.gone {
		next.Title, next.Body = t.mine.Title, t.mine.Body
	}
	if t.said && t.mine.State == StateCurrent && next.State != StateCurrent {
		next.State, next.SupersededBy, next.StaleReason = t.mine.State, t.mine.SupersededBy, t.mine.StaleReason
		t.stays = true
	}
	t.mine = next
	return nil
}

// saidSinceTx says whether others gave the text line e left of memory id a source of their own since, as an undo made here asks
// it (stepsTx, resavesTx).
func (j *judging) saidSinceTx(e LedgerEntry, id string) (bool, error) {
	said, err := groundedSinceTx(j.tx, e, "", id, resavesTx(j.tx, e, id, j.undone, j.now))
	return len(said) > 0, err
}

// saidAwayTx says whether others said the text of st, a memory that line e brought back as it was, since it had been put away
// (saidSinceTx): the undo of e would put away what they said knowing of it or later. A word from before that is one the memory was put
// away after, late as it may have come.
func (j *judging) saidAwayTx(e LedgerEntry, st lineStep) (bool, error) {
	said, err := groundedSinceTx(j.tx, e, "", st.id, resavesTx(j.tx, e, st.id, j.undone, j.now))
	if err != nil || len(said) == 0 {
		return false, err
	}
	vs, err := historyTx(j.tx, st.id)
	if err != nil {
		return false, err
	}
	var away int64
	if i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == st.before }); i >= 0 {
		for ; i > 0 && stateBundle(ContentOf(vs[i-1].Memory)) == stateBundle(st.was); i-- {
		}
		away = vs[i].At
	}
	for _, id := range said {
		if l, err := ledgerLineTx(j.tx, id); err != nil || l.madeAt() > away {
			return err == nil, err
		}
	}
	return false, nil
}

// lostTx finds the mark that has the text the line taken out left in t as the one that lost since, if there is one, whether or not someone
// closed the mark by saying that the other holds: the common text is then that of the mark. When the text here is another, it is
// not the line's to take back (taken.gone).
func (j *judging) lostTx(t *taken, marks []splitMark) (bool, error) {
	for _, m := range marks {
		if m.holder() != t.now.ID {
			continue
		}
		if m.unread { // 어느 글이 졌는지 모른다. 지금 글이 그 줄의 것이 아니면 이긴 남의 글로 보아 두고, 돌아온 글을 표시로 남긴다
			if SameText(ContentOf(t.now), t.base) {
				continue
			}
			t.common = splitNote{Base: baseUnknown}
			return true, nil
		}
		if lost, ok, err := versionSnapshotTx(j.tx, t.now.ID, m.Lost); err != nil {
			return false, err
		} else if ok && SameText(ContentOf(lost), t.mine) {
			t.common = m.splitNote
			return true, nil
		}
	}
	return false, nil
}

// putBack is the newest revert the writer did not undo that put a memory back: it left version after, which stands for version
// stands (standInsTx).
type putBack struct{ stands, after int }

// putBackTx is the putBack of each memory that has one, among the lines read.
func (j *judging) putBackTx(read []LedgerEntry) (map[string]putBack, error) {
	stands, err := standInsTx(j.tx, read)
	if err != nil {
		return nil, err
	}
	out := map[string]putBack{}
	for _, e := range read {
		if slices.ContainsFunc(j.undone, func(u LedgerEntry) bool { return u.ID == e.ID }) {
			continue
		}
		for id, after := range e.Before.After {
			if n := stands(id, after); n < after && out[id].after < after {
				out[id] = putBack{n, after}
			}
		}
	}
	return out, nil
}

// tookTx says whether the revert b already put the memory back to before the line of st, so that nothing of it is left: unless
// what t, the later lines taken out, comes to (nil is the version b left) holds what the line left all the same.
func (b putBack) tookTx(tx *sql.Tx, st lineStep, t *taken) (bool, error) {
	if b.after <= st.after || b.stands > st.before {
		return false, nil
	}
	if t != nil {
		return !sameWritten(t.mine, st.left), nil
	}
	m, _, err := versionSnapshotTx(tx, st.id, b.after)
	return !sameWritten(ContentOf(m), st.left), err
}

// behindTx is the memory that keeps t from standing again, "" when the undo clears its place: the first of its successors that
// the undo leaves standing though a replacement on the way there is not of the lines undone, or because others stand on it
// (taken.stays). One that is back where it stood on its own, once those replacements are gone, never stood in the place of t:
// what came after it did not either, unless it is one of the undo that others stand on.
func (j *judging) behindTx(t *taken, plan map[string]*taken) (string, error) {
	m, p, others, back := t.now, t, false, false
	for seen := map[string]bool{}; m.State == StateSuperseded && !seen[m.ID]; {
		seen[m.ID] = true
		others = others || p == nil || stateBundle(ContentOf(m)) != stateBundle(p.base) || stateBundle(p.base) == stateBundle(p.mine)
		next, err := getTx(j.tx, m.SupersededBy)
		if missing(err) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		m, p = next, plan[next.ID]
		stands := m.State == StateCurrent
		if p != nil {
			stands = p.mine.State == StateCurrent
		}
		if stands && (others && !back || p != nil && p.stays) {
			return m.ID, nil
		}
		back = back || p != nil && stands
	}
	return "", nil
}

// takeBackTx writes the undo of the lines undone here on the values of the memories they wrote (planTx): those it leaves
// current first, then those it puts away, then those it leaves replaced by one of these, and at last the core places it gives
// back, once there is room. Those whose seat it does not change come before them all.
//
// 이 되돌리기로 바뀌는 주제 자리는 먼저 모두 비운다: 저희끼리 주고받은 자리에서 차례 때문에 서로를 밀어내면 안 된다(undoSeatTx와 같은 까닭).
//
// lines are the undos that take the sources off: before the memories are written, and not from those whose text lost.
func (j *judging) takeBackTx(read []LedgerEntry, lines []*besideUndo) (map[string]*taken, error) {
	gone, here := 0, 0
	for _, e := range j.undone {
		for _, id := range lineMemories(e) {
			if forgotten, err := forgottenTx(j.tx, id, ""); err != nil {
				return nil, err
			} else if !forgotten {
				here++
			} else if _, known := j.l.Mine[id]; known { // 쓴 쪽이 모르는 기억은 알리지 않는다
				gone++
				j.l.run.note(noteForgotten, id)
			}
		}
	}
	j.nothing = gone > 0 && here == 0
	plan, err := j.planTx(read)
	if err != nil {
		return nil, err
	}
	for _, u := range lines {
		if err := u.takeSourcesTx(j.tx, plan); err != nil {
			return nil, err
		}
	}
	j.cs.collect(j.tx)
	order := []string{StateCurrent, StateRemoved, StateSuperseded}
	rank := func(id string) int {
		if t := plan[id]; t.moves() {
			return 1 + slices.Index(order, t.mine.State)
		}
		return 0 // 자리를 지닌 채다: 자리로 돌아오는 기억이 밀어낼 수 있으니 그보다 먼저 적는다
	}
	ids := slices.SortedFunc(maps.Keys(plan), func(a, b string) int { return cmp.Or(rank(a)-rank(b), cmp.Compare(a, b)) })
	for _, id := range ids {
		if !plan[id].moves() {
			continue // 남이 옮겨 준 자리일 수 있다: 비우면 돌아오는 기억이 차지한다
		}
		if err := setSeatTx(j.tx, id, ""); err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		if plan[id].mine.State != StateCurrent {
			j.knowing = append(j.knowing, id)
		}
		if err := j.writeTakenTx(plan[id], plan, lines); err != nil {
			return nil, err
		}
		if !plan[id].moves() { // 출처가 떨어져 자리를 놓는 기억이다: 자리로 돌아오는 기억보다 먼저 비운다
			if err := j.reseatTx(id); err != nil {
				return nil, err
			}
		}
	}
	for _, id := range ids {
		if err := j.reseatTx(id); err != nil {
			return nil, err
		}
	}
	for _, id := range ids { // 물려받은 기억도 계획에 있을 수 있다: 모두 적은 뒤에 내린다
		if err := j.unpinHeirTx(plan[id]); err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		if plan[id].pinsBack() {
			if err := j.pinTx(id); err != nil {
				return nil, err
			}
		}
	}
	return plan, nil
}

// pinsBack says whether the undo gives the memory its core place back.
func (t *taken) pinsBack() bool {
	return t.mine.Pinned && t.mine.State == StateCurrent && !(t.base.Pinned && t.base.State == StateCurrent)
}

// moves says whether the undo changes the seat of the memory: its state or its place.
func (t *taken) moves() bool {
	return stateBundle(t.base) != stateBundle(t.mine) || placeBundle(t.base) != placeBundle(t.mine)
}

// putAwayTx is the state bundle the undo writes on t, which it puts away: replaced by the memory at the end of the replacements,
// those the undo itself leaves and those made here, though that one may have been removed since, or removed when there is none.
// One that is put away here already, in another way than the lines undone left it, stays so.
func (j *judging) putAwayTx(t *taken, plan map[string]*taken) (base, mine stateValues, err error) {
	base, mine = stateBundle(t.base), stateBundle(t.mine)
	if now := stateBundle(ContentOf(t.now)); now.state != StateCurrent && now != base {
		return now, now, nil
	} else if mine == base {
		return base, mine, nil
	}
	by := mine.by
	for seen := map[string]bool{}; plan[by] != nil && plan[by].mine.State != StateCurrent && !seen[by]; {
		seen[by] = true
		by = plan[by].mine.SupersededBy
	}
	m, err := getTx(j.tx, by)
	if err == nil {
		m, err = heirTx(j.tx, m)
	}
	if missing(err) || err == nil && m.ID == t.now.ID {
		return base, stateValues{state: StateRemoved}, nil
	}
	return base, stateValues{StateSuperseded, m.ID}, err
}

// writeTakenTx writes t on its memory: what Judge makes of it against what the memory is now. A text of the undo that does not
// become the text here is kept in the history and marked, as in any write that comes apart (editTx).
func (j *judging) writeTakenTx(t *taken, plan map[string]*taken, lines []*besideUndo) error {
	tx, run := j.tx, j.l.run
	if err := j.l.touch(t.now.ID); err != nil {
		return err
	}
	known, err := j.l.knownTx(t.now)
	if err != nil {
		return err
	}
	run.knew(t.now.ID, known)
	now, err := getTx(tx, t.now.ID) // 같은 되돌리기의 앞 쓰기가 이 기억을 밀어냈으면 그 위에 적는다
	if err != nil {
		return err
	}
	base, mine := t.base, t.mine
	if t.pinsBack() {
		mine.Pinned = false // 핵심에는 모두 물러난 뒤에 올린다(takeBackTx)
	}
	if mine.State != StateCurrent {
		was, away, err := j.putAwayTx(t, plan)
		if err != nil {
			return err
		}
		base.State, base.SupersededBy, mine.State, mine.SupersededBy = was.state, was.by, away.state, away.by
	}
	times, err := bundleTimesTx(tx, now)
	if err != nil {
		return err
	}
	v := Judge(base, times, Edit{Content: mine, At: j.now, MayOverwrite: true})
	next := v.Write.onto(now)
	next.StaleReason = staleReason(next, now, j.w.reason)
	lost, where := v.KeepMine || (t.said || t.gone) && !SameText(v.Write, t.text), ""
	if lost && t.marked { // 돌아온 글이 두 글의 공통 글이면 이 쪽이 바꾼 글은 없던 일이 됐다
		if common, ok, err := versionSnapshotTx(tx, t.common.BaseOf, t.common.Base); err != nil {
			return err
		} else if ok && SameText(ContentOf(common), t.text) {
			lost = false
		}
	}
	if v.Revives {
		if where = t.behind; where == "" {
			if where, err = j.newerHolderTx(next, times); err != nil {
				return err
			}
		}
		if where == "" && now.State == StateRemoved { // 치움보다 먼저 한 대체가 늦게 와 있다
			if where, err = replacedByTx(tx, now, j.undone); err != nil {
				return err
			}
		}
		if stateBundle(base) == stateBundle(mine) { // 되돌리기는 그 줄이 치운 것일 때만 되살린다
			next, lost = next.leftAway(now), true
		} else if where != "" {
			if next, err = j.behindHolderTx(next.leftAway(now), where); err != nil {
				return err
			}
			lost = true
		}
	}
	if lost && where == "" && next.State != StateCurrent {
		if _, says, err := heirSaysTx(tx, next, t.text); err != nil {
			return err
		} else if says {
			lost = false
		}
	}
	keep := func(lost bool) error { // 진 되돌리기다: 남은 글의 근거가 그대로 있어야 등급과 자리, 핵심도 그대로다
		if !lost || t.lost {
			return nil
		}
		t.lost = true
		for _, u := range lines {
			if t.keepsSources(u.e) {
				if err := u.keepSourcesTx(tx, next.ID); err != nil {
					return err
				}
			}
		}
		m, err := getTx(tx, next.ID)
		now.Trust, next.Trust = m.Trust, m.Trust
		return err
	}
	if err := keep(lost && !t.gone || stateBundle(mine) != stateBundle(base) && next.State != mine.State); err != nil {
		return err
	}
	outseated, err := j.seatTx(&next)
	if err != nil {
		return err
	}
	if err := keep(stateBundle(mine) != stateBundle(base) && next.State != mine.State); err != nil {
		return err
	}
	j.fitPinTx(&next, false)
	if next.ReviewAt, err = j.reviewBeforeTx(t, next); err != nil {
		return err
	}
	if t.pinsBack() && next.State != StateCurrent {
		next.Pinned = now.Pinned
	}
	next.Version = now.Version + 1
	if lost {
		if err := j.keepLostTx(now, t.text, t.text); err != nil {
			return err
		}
		k := keptText{holder: now.ID, where: where, text: t.text, note: t.common}
		k.note.Lost = next.Version
		j.kept = append(j.kept, k)
		next.Version++
	}
	if t.stays && next.State == StateCurrent && j.now > times.TextAt { // 때로는 거뒀을 것이 근거 때문에 남았다
		run.note(noteKeptSaid, now.ID)
	}
	if !lost && !changedMemory(now, next) && next.ReviewAt == t.now.ReviewAt {
		return nil
	}
	if at, ok := freshExpiry(next, j.now); ok {
		next.ExpiresAt = at
		j.cs.expiryReset = append(j.cs.expiryReset, next.ID)
	}
	if next.UpdatedAt = max(now.UpdatedAt, j.now); lost {
		next.UpdatedAt = now.UpdatedAt
	}
	action, reason := j.w.action, j.w.reason
	if outseated {
		action, reason = "supersede", next.StaleReason
	}
	return writeTx(tx, next, action, reason, j.now)
}

// unpinHeirTx takes the core place an undone line gave t, replaced here before the undo came, off the memory in its place
// (pinHeirTx): only when that one, and each one on the way to it, got the place from the one it replaced (tookPlaceTx).
func (j *judging) unpinHeirTx(t *taken) error {
	if !t.base.Pinned || t.mine.Pinned || t.mine.State != StateCurrent || t.now.State != StateSuperseded {
		return nil
	}
	m, err := getTx(j.tx, t.now.ID)
	if err != nil {
		return err
	}
	for at, seen := m, map[string]bool{}; at.State == StateSuperseded && !seen[at.ID]; {
		seen[at.ID] = true
		if took, err := tookPlaceTx(j.tx, at); err != nil || !took {
			return err
		}
		if at, err = getTx(j.tx, at.SupersededBy); missing(err) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return j.pinHeirTx(m, false, t.now.Pinned)
}

// tookPlaceTx says whether the ledger line that replaced m, a pinned memory then, gave its core place to the memory in its place.
func tookPlaceTx(tx *sql.Tx, m Memory) (bool, error) {
	lines, err := linesOfTx(tx, m.ID)
	if err != nil {
		return false, err
	}
	for _, l := range lines {
		before := func(id string) int {
			return slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == id })
		}
		k := before(m.ID)
		if k < 0 || l.Before.Memories[k].State != StateCurrent {
			continue
		}
		left, had, err := versionSnapshotTx(tx, m.ID, l.Before.After[m.ID])
		if err != nil {
			return false, err
		} else if !had || left.State != StateSuperseded || left.SupersededBy != m.SupersededBy {
			continue
		}
		heir := before(m.SupersededBy)
		if !l.Before.Memories[k].Pinned || heir < 0 && !slices.Contains(l.Before.Created, m.SupersededBy) || heir >= 0 && l.Before.Memories[heir].Pinned {
			return false, nil
		}
		got, had, err := versionSnapshotTx(tx, m.SupersededBy, max(1, l.Before.After[m.SupersededBy]))
		return had && got.Pinned, err
	}
	return false, nil
}

// keepsSources says whether the memory keeps the sources line e gave it: they are what its text here stands on when the undo
// lost. Those of a line whose text was taken out all the same, being later than the one others stand on, come off.
func (t *taken) keepsSources(e LedgerEntry) bool {
	at := slices.IndexFunc(t.lines, func(l LedgerEntry) bool { return l.ID == e.ID })
	return t.lost && !(t.said && at < t.saidAt)
}
