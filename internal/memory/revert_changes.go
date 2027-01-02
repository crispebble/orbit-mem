package memory

// 고른 변경들을 함께 되돌리거나 다시 적용한다. 화면의 「모두 되돌리기」, 「모두 다시 적용」, 줄 하나의 되돌리기가 부른다.
//
// 지키는 것(불변식):
//   - 모두 되거나 하나도 안 된다: 읽고 견주고 쓰는 것이 트랜잭션 하나다.
//   - 사람이 보지 못한 변경은 건드리지 않는다: 사슬의 끝줄이 화면이 본 것(SeenChange.Last)과 다르거나, 함께 움직일 변경이 청에 빠져
//     있으면 아무것도 바꾸지 않는다. 빠진 것을 말없이 더하지 않는다.
//   - 함께 움직이는 변경은 일부만 움직이지 않는다(undoPlan.torn).
//   - 되돌릴 수 있는지는 화면과 같은 함수(blockStuck)가 정한다.
//   - 바깥에서 온 글을 그보다 믿는 기억의 지금 글로 새로 만들지 않는다(BecomesOutside). 누르기 전부터 그랬던 기억은 막지 않는다.
//
//   - 한 세션의 살아 있는 변경을 모두 고르면 RevertSession과 같게 된다. 그래서 고르지 않은 것도 이미 상쇄된 줄이면 함께 읽는다
//     (cancelled).
//
// 되돌리는 계산은 세션 되돌리기의 것이다(undoPlannedTx). 남의 세션이 다시 적용한 것을 거절하는 일(revived)이 없다: 화면을 연 뒤의
// 일이면 끝줄이 다르고, 그 앞의 일이면 사람이 보고 눌렀다. 사람이 고른 것만 다루므로, 아예 되돌릴 수 없는 것은 거절하지 않고 빼며, 그
// 세션이 남의 변경을 되돌려 둔 것은 거두지 않는다.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// SeenChange is a change as a screen showed it: First is the first change and Last the last line of its chain then
// (ChangeStanding.Last), First itself when it had no revert.
type SeenChange struct{ First, Last string }

// ChangesRevert asks to revert the changes Changes, or with Redo to apply them again.
type ChangesRevert struct {
	Changes []SeenChange
	Redo    bool
}

// StuckChange is a change that can never be reverted or applied again here, and why (LedgerChange.Stuck).
type StuckChange struct {
	Change string // 첫 변경
	Why    error
}

// ChangesReverted is what RevertChanges did.
type ChangesReverted struct {
	RevertResult
	// Already says that the changes, but for those of Stuck and Passed, stood as asked before the call: nothing was written.
	Already bool
	// Stuck are the changes left out as they can never be reverted here.
	Stuck []StuckChange
	// Passed are the first changes passed by, as their memories already hold what undoing them would put back. They stand
	// as before.
	Passed []string
}

// BecomesOutside is the refusal of a revert after which Memory, a believed memory, would newly have a text from outside as its
// current one (RestoreSeen refuses such a text too). It is ErrUntrusted.
type BecomesOutside struct{ Memory string }

func (b *BecomesOutside) Error() string { return ErrUntrusted.Error() + ": " + b.Memory }

func (b *BecomesOutside) Unwrap() error { return ErrUntrusted }

// errAlready ends the transaction of RevertChanges when nothing is left to do.
var errAlready = errors.New("the changes stand as asked already")

// RevertChanges reverts the changes in names, or applies them again (Redo), in one transaction: all of them or none. Each
// becomes a revert line of its own, so the result can be reverted in the same way. Changes that cannot be reverted here are
// left out (Stuck) and those that stand as asked are left as they are.
//
// The same call again finds the changes as asked, whatever the first one passed by: it says so (Already, Passed).
//
// It changes nothing and fails with
//   - ErrChangedSince when a change is not as the caller saw it and something is left to do, or one that always moves with another (ChangeStanding.With)
//     is missing from in;
//   - *RevertConflict when a later change or the words of another session would be lost, as RevertSession does. One change alone
//     is refused as Revert refuses it: a memory of it that is back already refuses it too (Back). So does a memory that is back of
//     changes that move together;
//   - ErrNothingToRevert when in is empty, or when none of the changes stands as asked and yet every memory is back already;
//   - *BecomesOutside when a believed memory would be left with a text from outside that it does not have now: a revert takes off and
//     puts back the sources of its own line alone, so those of another may stay beside the text;
//   - the reason of the first change (StuckChange.Why) when all of them are stuck;
//   - ErrInvalid when an id is not that of a first change;
//   - ErrNotAllowed when who may not revert (OpRevert).
//
// It is not for a late write (Store.Late), which it refuses with ErrUnseen.
func (s *Store) RevertChanges(in ChangesRevert, who Who) (ChangesReverted, error) {
	if s.Late != nil {
		return ChangesReverted{}, ErrUnseen
	}
	var p pickedChanges
	plan := func(tx *sql.Tx) (undoPlan, error) {
		var err error
		if p, err = pickChangesTx(tx, in); err != nil {
			return undoPlan{}, err
		}
		plan, err := p.planTx(tx)
		if err != nil || len(p.met) == 0 || !p.changed && len(p.todo) > 1 {
			return plan, err
		}
		tried, err := s.triedTx(tx, func() error { return s.undoPlannedTx(tx, plan, who, "", new(RevertResult)) })
		if err != nil {
			return plan, err
		} else if errors.Is(tried, ErrNothingToRevert) { // 남은 것이 모두 지나칠 것이다
			return plan, errAlready
		} else if p.changed {
			if tried, err = s.triedTx(tx, func() error { return s.pressedTx(tx, in, p.met, who) }); err == nil {
				err = tried
			}
			return plan, err
		}
		plan.chosen = nil
		return plan, nil
	}
	done, err := s.revertPlanned(who, "", func(tx *sql.Tx) (undoPlan, error) {
		p, err := plan(tx)
		if err == nil {
			p.refuses, err = refuseNewOutside(tx, p.set)
		}
		return p, err
	})
	if errors.Is(err, errAlready) || len(p.met) > 0 && errors.Is(err, ErrNothingToRevert) {
		out := ChangesReverted{Already: true, Stuck: p.stuck}
		for _, c := range p.todo {
			out.Passed = append(out.Passed, c.First)
		}
		return out, nil
	} else if err != nil {
		return ChangesReverted{}, err
	}
	out := ChangesReverted{RevertResult: done, Stuck: p.stuck}
	for _, c := range p.todo {
		if !slices.Contains(done.Reverted, c.Last) {
			out.Passed = append(out.Passed, c.First)
		}
	}
	return out, nil
}

// refuseNewOutside gives what refuses the undo of lines with *BecomesOutside. It is to be made before the undo and asked after it.
func refuseNewOutside(tx *sql.Tx, lines []LedgerEntry) (func(tx *sql.Tx) error, error) {
	var ids []string
	for _, e := range lines {
		ids = append(ids, lineMemories(e)...)
	}
	ids, err := metOutsideTx(tx, uniq(ids))
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	before, err := believeOutsideTx(tx, ids)
	if err != nil {
		return nil, err
	}
	return func(tx *sql.Tx) error {
		now, err := believeOutsideTx(tx, ids)
		if err != nil {
			return err
		}
		for _, id := range now {
			if !slices.Contains(before, id) {
				return &BecomesOutside{id}
			}
		}
		return nil
	}, nil
}

// metOutsideTx are those of the memories ids that may have a text from outside: a source of them was from outside once, or one of their
// texts was split. The others have none (outsideOfTx).
func metOutsideTx(q querier, ids []string) ([]string, error) {
	list, err := json.Marshal(nonNil(ids))
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`WITH asked AS (SELECT value AS id FROM json_each(?)), met AS (
			SELECT memory_id AS id FROM sources WHERE memory_id IN (SELECT id FROM asked) AND trust NOT IN ('',?,?)
			UNION SELECT json_extract(g.value,'$.memoryId') FROM ledger, json_each(ledger.before,'$.sourcesGone') g
				WHERE ledger.before LIKE '%"sourcesGone":%' AND COALESCE(json_extract(g.value,'$.trust'),'') NOT IN ('',?,?)
			UNION SELECT memory_id FROM memory_versions WHERE memory_id IN (SELECT id FROM asked) AND action=?
			UNION SELECT memory_id FROM audit_flags WHERE kind=? UNION SELECT other_id FROM audit_flags WHERE kind=?)
		SELECT id FROM asked WHERE id IN (SELECT id FROM met)`, string(list), TrustOwner, TrustAgent, TrustOwner, TrustAgent, actionSplitLost, FlagSplit, FlagSplit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// believeOutsideTx are those of the memories ids that are believed and whose current text came from outside (outsideOfTx). It reads the
// ledger once.
func believeOutsideTx(tx *sql.Tx, ids []string) (out []string, err error) {
	marks := make([]splitMark, len(ids))
	for i, id := range ids {
		marks[i].MemoryID = id
	}
	q := withLedgerOf(tx, marks)
	for _, id := range ids {
		m, err := getTx(q, id)
		if missing(err) || err == nil && m.State != StateCurrent {
			continue
		} else if err != nil {
			return nil, err
		}
		if outside, err := outsideVersionsTx(q, id); err != nil {
			return nil, err
		} else if outside[m.Version] {
			out = append(out, id)
		}
	}
	return out, nil
}

// pickedChanges are the changes RevertChanges is to undo.
type pickedChanges struct {
	todo   []SeenChange
	blocks [][]string // todo의 끝줄. 함께 움직이는 것끼리 한 조각이다
	chains []string   // todo의 사슬에 든 줄 모두
	stuck  []StuckChange
	met    []SeenChange // 청의 것 가운데 이미 바라던 대로인 것. Last는 지금의 끝줄이다
	// changed는 met나 stuck의 끝줄이 본 것과 다르다는 것이다.
	changed bool
	// cancelled는 chains 밖의, 뒤의 되돌리기와 상쇄된 줄이다. 청의 세션들의 것과, 이미 바라던 대로인 변경의 것이다.
	//
	// 상쇄된 되돌리기도 기억의 버전을 올리고, 만료일을 새로 잡거나 핵심 자리를 잃게 한다. 읽지 않으면 그것이 앞의 변경 뒤에 남이 한 일로
	// 보인다(standInsTx). 살아 있는 줄은 넣지 않는다: 고르지 않은 살아 있는 변경은 뒤의 변경이 맞다. 세션을 적지 않은
	// 변경은 세션을 적지 않은 것끼리 본다(sameSession).
	cancelled []string
}

// pickChangesTx compares what in says with the ledger, and refuses it when the two differ (RevertChanges).
func pickChangesTx(tx *sql.Tx, in ChangesRevert) (p pickedChanges, err error) {
	if len(in.Changes) == 0 {
		return p, ErrNothingToRevert
	}
	heads, err := ledgerHeads(tx)
	if err != nil {
		return p, err
	}
	standings, firstOf, blocks := standingsOf(heads)
	var firsts []string
	differs := map[string]bool{}
	for _, c := range in.Changes {
		st, ok := standings[c.First]
		if !ok {
			return p, i18n.Errorf("memory.err.not_in_ledger", ErrInvalid, c.First)
		}
		differs[c.First] = differs[c.First] || st.Last.ID != c.Last
		firsts = append(firsts, c.First)
	}
	firsts = uniq(firsts)
	for _, id := range firsts {
		if slices.ContainsFunc(blocks[id], func(member string) bool { return !slices.Contains(firsts, member) }) {
			return p, ErrChangedSince
		}
	}
	stuck, err := blockStuck(tx, heads, firsts)
	if err != nil {
		return p, err
	}
	picked, met, sessions, since := map[string]bool{}, map[string]bool{}, map[string]bool{}, false
	for _, id := range firsts {
		if why := stuck[id]; why != nil {
			p.stuck = append(p.stuck, StuckChange{id, why})
			p.changed = p.changed || differs[id]
		} else if standings[id].Live != in.Redo {
			picked[id] = true
			p.todo = append(p.todo, SeenChange{id, standings[id].Last.ID})
			since = since || differs[id]
		} else {
			met[id] = true
			p.met = append(p.met, SeenChange{id, standings[id].Last.ID})
			p.changed = p.changed || differs[id]
		}
	}
	// 두 번 누른 둘째는 끝줄이 본 것과 다르지만 바라던 대로 되어 있다. 그래서 끝줄보다 먼저 묻는다. 첫 번째가 지나친 것이 남아 있을 수
	// 있으니, 이미 된 것의 끝줄만 다르면 부르는 쪽이 남은 것까지 본다(RevertChanges).
	switch {
	case len(p.stuck) == len(firsts):
		return p, p.stuck[0].Why
	case len(p.todo) == 0:
		return p, errAlready
	case since || p.changed && len(p.met) == 0:
		return p, ErrChangedSince
	}
	grouped := map[string]bool{}
	for _, c := range p.todo {
		if grouped[c.First] {
			continue
		}
		whole := []string{c.Last}
		for _, member := range blocks[c.First] { // 막히지 않은 덩어리는 모두 함께 살아 있거나 모두 되돌려져 있다
			grouped[member] = true
			if member != c.First {
				whole = append(whole, standings[member].Last.ID)
			}
		}
		p.blocks = append(p.blocks, whole)
	}
	undone := map[string]bool{} // 그 줄 뒤에 되돌리기가 홀수 번 이어진다
	for _, h := range slices.Backward(heads) {
		if h.RevertOf != "" {
			undone[h.RevertOf] = !undone[h.ID]
		}
		if picked[h.ID] {
			sessions[h.Session] = true
		}
	}
	cancelled := map[string]bool{}
	for _, h := range heads {
		if picked[firstOf[h.ID]] {
			p.chains = append(p.chains, h.ID)
		} else if cancelled[h.RevertOf] || undone[h.ID] && (sessions[h.Session] || met[firstOf[h.ID]]) {
			cancelled[h.ID] = true
			p.cancelled = append(p.cancelled, h.ID)
		}
	}
	return p, nil
}

// planTx is the undo of the last line of each chain. One change goes the way of Revert, unless it is first to be seen whether it
// is only to be passed by (met).
//
// 하나를 여럿의 길로 보내면 이미 돌아온 기억을 지나쳐, 배우는 정리에서 기억 하나를 되살린 뒤의 거절(revertRefusal)이 사라진다.
func (p pickedChanges) planTx(tx *sql.Tx) (undoPlan, error) {
	list, err := json.Marshal(slices.Concat(p.chains, p.cancelled))
	if err != nil {
		return undoPlan{}, err
	}
	read, err := ledgerLinesTx(tx, `id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return undoPlan{}, err
	}
	last, chains, about := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range p.todo {
		last[c.Last] = true
	}
	for _, id := range p.chains {
		chains[id] = true
	}
	var set []LedgerEntry
	for _, e := range read {
		if last[e.ID] {
			set = append(set, e)
			for _, id := range writtenMemories(e) {
				about[id] = true
			}
		}
	}
	// 읽은 줄마다 그 뒤의 줄을 찾는다(revertFactsTx). 상쇄된 줄은 되돌릴 기억의 것만 남긴다.
	read = slices.DeleteFunc(read, func(e LedgerEntry) bool {
		return !chains[e.ID] && !slices.ContainsFunc(lineMemories(e), func(id string) bool { return about[id] })
	})
	plan := undoPlan{read: read, set: set, about: set, chosen: p.blocks}
	if len(p.todo) == 1 && len(p.met) == 0 {
		plan.chosen = nil
	}
	return plan, nil
}

// triedTx runs try in tx and takes back what it wrote. tried is what it was refused with, err a fault of the database.
func (s *Store) triedTx(tx *sql.Tx, try func() error) (tried, err error) {
	if _, err := tx.Exec(`SAVEPOINT tried`); err != nil {
		return nil, err
	}
	if tried = try(); Fault(tried) != nil {
		return nil, tried
	}
	if _, err := tx.Exec(`ROLLBACK TO tried`); err != nil {
		return nil, err
	}
	_, err = tx.Exec(`RELEASE tried`)
	return tried, err
}

// pressedTx says with errAlready that things stand as in would have left them: with the changes met as in saw them, in would undo
// just these and pass the others by. Else it is ErrChangedSince. It writes in tx, for triedTx to take back.
//
// 지나친 변경은 함께 되돌린 것이 물러난 뒤에는 되돌릴 수 있게 되기도 한다(핵심에 올린 것과 내린 것). 지금 것만 보면 두 번 누른 것과 남이
// 바꾼 것을 가리지 못한다.
func (s *Store) pressedTx(tx *sql.Tx, in ChangesRevert, met []SeenChange, who Who) error {
	heads, err := ledgerHeads(tx)
	if err != nil {
		return err
	}
	at := map[string]int{}
	for i, h := range heads {
		at[h.ID] = i
	}
	seen := map[string]string{}
	for _, c := range in.Changes {
		seen[c.First] = c.Last
	}
	undo := func(these ChangesRevert) (undone []string, err error) {
		p, err := pickChangesTx(tx, these)
		if err != nil {
			return nil, err
		}
		plan, err := p.planTx(tx)
		if err != nil {
			return nil, err
		}
		if these.Redo == in.Redo {
			// 물리며 적힌 줄이 가장 새것이 되었다. 처음 누를 때의 차례로 되돌린다: 차례가 다르면 지나치는 것도 다르다. 물리는 것은 누르며 적힌
			// 줄의 새것부터라 그대로 둔다.
			order := map[string]int{}
			for _, c := range p.todo {
				order[c.Last] = at[seen[c.First]]
			}
			slices.SortFunc(plan.set, func(a, b LedgerEntry) int { return order[b.ID] - order[a.ID] })
		}
		var res RevertResult
		if err := s.undoPlannedTx(tx, plan, who, "", &res); err != nil {
			return nil, err
		}
		for _, c := range p.todo {
			if slices.Contains(res.Reverted, c.Last) {
				undone = append(undone, c.First)
			}
		}
		slices.Sort(undone)
		return undone, nil
	}
	back := ChangesRevert{Redo: !in.Redo}
	for _, c := range met {
		if c.Last == seen[c.First] {
			continue // 그때도 바라던 대로였다
		}
		if e, err := ledgerLineTx(tx, c.Last); err != nil {
			return err
		} else if e.RevertOf != seen[c.First] {
			return ErrChangedSince
		}
		back.Changes = append(back.Changes, c)
	}
	if len(back.Changes) == 0 {
		return ErrChangedSince
	}
	flipped, err := undo(back)
	if err != nil {
		return refusedAs(err, ErrChangedSince)
	}
	if heads, err = ledgerHeads(tx); err != nil {
		return err
	}
	standings, _, _ := standingsOf(heads)
	again := ChangesRevert{Redo: in.Redo}
	for _, c := range in.Changes {
		again.Changes = append(again.Changes, SeenChange{c.First, standings[c.First].Last.ID})
	}
	undone, err := undo(again)
	if err != nil {
		return refusedAs(err, ErrChangedSince)
	}
	if len(flipped) != len(back.Changes) || !slices.Equal(undone, flipped) {
		return ErrChangedSince
	}
	return errAlready
}

// refusedAs is err when it is a fault of the database, else why.
func refusedAs(err, why error) error {
	if Fault(err) != nil {
		return err
	}
	return why
}
