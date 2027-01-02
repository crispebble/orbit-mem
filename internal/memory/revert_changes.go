package memory

// 고른 변경들을 함께 되돌리거나 다시 적용한다. 화면의 「모두 되돌리기」, 「모두 다시 적용」, 줄 하나의 되돌리기가 부른다.
//
// 지키는 것(불변식):
//   - 모두 되거나 하나도 안 된다: 읽고 견주고 쓰는 것이 트랜잭션 하나다.
//   - 사람이 보지 못한 변경은 건드리지 않는다: 사슬의 끝줄이 화면이 본 것(SeenChange.Last)과 다르거나, 함께 움직일 변경이 청에 빠져
//     있으면 아무것도 바꾸지 않는다. 빠진 것을 말없이 더하지 않는다.
//   - 함께 움직이는 변경은 일부만 움직이지 않는다(undoPlan.torn).
//   - 되돌릴 수 있는지는 화면과 같은 함수(blockStuck)가 정한다.
//
// 되돌리는 계산은 세션 되돌리기의 것이다(undoPlannedTx). 남의 세션이 다시 적용한 것을 거절하는 일(revived)만 없다: 화면을 연 뒤의
// 일이면 끝줄이 다르고, 그 앞의 일이면 사람이 보고 눌렀다.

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
	// Already says that the changes, but for those of Stuck, stood as asked before the call: nothing was written.
	Already bool
	// Stuck are the changes left out as they can never be reverted here.
	Stuck []StuckChange
	// Passed are the first changes passed by, as their memories already hold what undoing them would put back. They stand
	// as before.
	Passed []string
}

// errAlready ends the transaction of RevertChanges when nothing is left to do.
var errAlready = errors.New("the changes stand as asked already")

// RevertChanges reverts the changes in names, or applies them again (Redo), in one transaction: all of them or none. Each
// becomes a revert line of its own, so the result can be reverted in the same way. Changes that cannot be reverted here are
// left out (Stuck) and those that stand as asked are left as they are.
//
// It changes nothing and fails with
//   - ErrChangedSince when a change is not as the caller saw it, or one that always moves with another (ChangeStanding.With)
//     is missing from in;
//   - *RevertConflict when a later change or the words of another session would be lost, as RevertSession does. One change alone
//     is refused as Revert refuses it: a memory of it that is back already refuses it too (Back). So does a memory that is back of
//     changes that move together;
//   - ErrNothingToRevert when in is empty or every memory is back already;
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
	done, err := s.revertPlanned(who, "", func(tx *sql.Tx) (undoPlan, error) {
		var err error
		if p, err = pickChangesTx(tx, in); err != nil {
			return undoPlan{}, err
		}
		return p.planTx(tx)
	})
	if errors.Is(err, errAlready) {
		return ChangesReverted{Already: true, Stuck: p.stuck}, nil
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

// pickedChanges are the changes RevertChanges is to undo.
type pickedChanges struct {
	todo   []SeenChange
	blocks [][]string // todo의 끝줄. 함께 움직이는 것끼리 한 조각이다
	chains []string   // todo의 사슬에 든 줄 모두
	stuck  []StuckChange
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
	changed := false
	for _, c := range in.Changes {
		st, ok := standings[c.First]
		if !ok {
			return p, i18n.Errorf("memory.err.not_in_ledger", ErrInvalid, c.First)
		}
		changed = changed || st.Last.ID != c.Last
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
	picked := map[string]bool{}
	for _, id := range firsts {
		if why := stuck[id]; why != nil {
			p.stuck = append(p.stuck, StuckChange{id, why})
		} else if standings[id].Live != in.Redo {
			picked[id] = true
			p.todo = append(p.todo, SeenChange{id, standings[id].Last.ID})
		}
	}
	// 두 번 누른 둘째는 끝줄이 본 것과 다르지만 바라던 대로 되어 있다. 그래서 끝줄보다 먼저 묻는다.
	switch {
	case len(p.stuck) == len(firsts):
		return p, p.stuck[0].Why
	case len(p.todo) == 0:
		return p, errAlready
	case changed:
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
	for _, h := range heads {
		if picked[firstOf[h.ID]] {
			p.chains = append(p.chains, h.ID)
		}
	}
	return p, nil
}

// planTx is the undo of the last line of each chain. One change goes the way of Revert.
//
// 하나를 여럿의 길로 보내면 이미 돌아온 기억을 지나쳐, 배우는 정리에서 기억 하나를 되살린 뒤의 거절(revertRefusal)이 사라진다.
func (p pickedChanges) planTx(tx *sql.Tx) (undoPlan, error) {
	if len(p.todo) == 1 {
		return onlyLineTx(tx, p.todo[0].Last)
	}
	list, err := json.Marshal(p.chains)
	if err != nil {
		return undoPlan{}, err
	}
	read, err := ledgerLinesTx(tx, `id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return undoPlan{}, err
	}
	last := map[string]bool{}
	for _, c := range p.todo {
		last[c.Last] = true
	}
	set := slices.DeleteFunc(slices.Clone(read), func(e LedgerEntry) bool { return !last[e.ID] })
	return undoPlan{read: read, set: set, about: set, chosen: p.blocks}, nil
}
