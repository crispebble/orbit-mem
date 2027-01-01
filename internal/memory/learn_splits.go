package memory

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// 배우는 정리의 재료에 싣는 갈라짐. 앞당길지와 재료에 실을지는 이 파일의 한 함수(mergeableTx)가 정하고, 합칠 수
// 있는지는 LearnResolve가 거절할 때 쓰는 함수(mergeSides)로 가른다.
//
// 본 것은 이 컴퓨터의 learn_shown에 「s:<기억>\x1f<표시>」로 적고 mark는 「본 횟수 쪽의 차례」다. 정리를 끝내지 않아도 센다:
// 에이전트는 그 글을 이미 받았다.

const (
	// learnSplitLimit is how many marks of split texts the material has.
	learnSplitLimit = 3
	// learnSplitShows is how many materials of this computer give one mark.
	learnSplitShows = 3
)

// mergeSides reads the two other texts of a merge of mark into before: the losing one and the common one (empty when there
// was none). reason is why no merge of them is taken, "" when one may be: the rule of LearnResolve.
func mergeSides(q querier, mark splitMark, before Memory) (lost, base OtherText, reason string, err error) {
	if lost, err = lostTextTx(q, mark); err != nil {
		return lost, base, "", err
	}
	// 합친 글은 밀린 글의 새 값을 지닌다: 믿을 수 없는 글의 값이 그 길로 믿는 기억에 들어가면 안 된다. 누가 썼는지 모르는 글도 그렇다.
	if !Untrusted(before.Trust) && !believedText(lost) {
		return lost, base, LearnRejectUntrusted, nil
	}
	if mark.Base > 0 {
		if base, err = otherTextTx(q, mark.BaseOf, mark.Base); err != nil {
			return lost, base, "", err
		}
	}
	if mark.Base != baseNone && base == (OtherText{}) { // 밀린 글이 무엇을 새로 썼는지 알 수 없다
		return lost, base, LearnRejectNotAllowed, nil
	}
	return lost, base, "", nil
}

// lostIsLater says whether the losing text of mark is the later one, for a current text written at `at`: then a merge follows it,
// and the mark is not closed without one. In one memory the later text is the current one, whatever its version says: saying a
// text again makes no version.
func lostIsLater(mark splitMark, lost OtherText, at int64) bool {
	return mark.OtherID != "" && lost.At > at
}

// believedText says whether t is known to be written from a source to be believed.
func believedText(t OtherText) bool { return t.Trust != "" && !Untrusted(t.Trust) }

func resolveKey(split string) string { return "resolve|" + split }

// splitShownKey names the memory too, so that forgetting it drops the row (forgetShownTx).
func splitShownKey(memory, split string) string {
	return learnShownMark + memory + learnShownSep + split
}

func splitShows(m shownMark) int {
	n, _, _ := strings.Cut(m.mark, " ")
	shows, _ := strconv.Atoi(n)
	return shows
}

type splitCandidate struct {
	LearnSplit
	at int64 // 표시를 단 때
}

// learnSplitSources are the DBs whose marks a material has: none on a computer that is not connected.
func (s *Store) learnSplitSources(o LearnOptions) []*Store {
	switch {
	case o.Space == nil:
		return nil
	case o.SpaceReadOnly:
		return []*Store{s}
	}
	return []*Store{s, o.Space}
}

// learnSplitCandidates are the open marks a cleanup can settle, those of o.Early first and then the newest: the ones whose
// two texts may be merged, and that the person did not undo a settling of. Those given learnSplitShows times are among
// them only with again. With an error the list has those that could be read.
func (s *Store) learnSplitCandidates(o LearnOptions, again bool) ([]splitCandidate, error) {
	sources := s.learnSplitSources(o)
	if len(sources) == 0 {
		return nil, nil
	}
	shown, err := learnShownConfirmed(s.db)
	if err != nil {
		return nil, err
	}
	var out []splitCandidate
	var failed error
	seen := map[string]bool{}
	for _, src := range sources {
		err := src.eachMergeable(nil, func(tx querier, c splitCandidate) (bool, error) {
			if !seen[c.Split] && (again || splitShows(shown[splitShownKey(c.MemoryID, c.Split)]) < learnSplitShows) {
				before, err := getTx(tx, c.MemoryID)
				if err != nil {
					return true, err
				}
				if c.Now, err = otherTextTx(tx, before.ID, before.Version); err != nil {
					return true, err
				}
				out = append(out, c)
			}
			seen[c.Split] = true
			return true, nil
		})
		failed = cmp.Or(failed, err)
	}
	late := func(c splitCandidate) int {
		if slices.Contains(o.Early, c.Split) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b splitCandidate) int {
		return cmp.Or(cmp.Compare(late(a), late(b)), cmp.Compare(b.at, a.at), strings.Compare(a.Split, b.Split))
	})
	return out, failed
}

// eachMergeable calls do for the open marks of s that a merge may settle, newest first, until it says false; only those of
// ids when ids is not nil. The candidate it is given has no Now, which do reads in tx when it wants it. A mark that cannot
// be read is passed over, and the first such error is given once the others were called.
func (s *Store) eachMergeable(ids []string, do func(tx querier, c splitCandidate) (more bool, err error)) error {
	return s.readSplits(ids, func(tx querier, marks []splitMark, failed error) error {
		for _, m := range marks {
			c, ok, err := mergeableTx(tx, m)
			more := true
			if err == nil && ok {
				more, err = do(tx, c)
			}
			failed = cmp.Or(failed, err)
			if !more {
				break
			}
		}
		return failed
	})
}

// readSplits calls do once with the open marks of s that can be read, newest first, and why the first other one cannot
// (broken); only those of ids when ids is not nil. What do reads in tx is of the same moment, and the ledger is read once for
// all the marks.
func (s *Store) readSplits(ids []string, do func(tx querier, marks []splitMark, broken error) error) error {
	// 쓰기 잠금 없이 읽는다: 훅이 부른다.
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cond, args := "", []any(nil)
	if ids != nil {
		list, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		cond, args = ` AND id IN (SELECT value FROM json_each(?))`, []any{string(list)}
	}
	marks, broken, err := readableSplitsTx(tx, openSplitSQL+cond, args...)
	if err != nil {
		return err
	}
	return do(withLedgerOf(tx, marks), marks, broken)
}

// mergeableTx is the mark m as a candidate, ok false when a cleanup does not settle it.
func mergeableTx(tx querier, m splitMark) (c splitCandidate, ok bool, err error) {
	before, err := getTx(tx, m.MemoryID)
	if err != nil {
		return c, false, err
	}
	lost, base, reason, err := mergeSides(tx, m, before)
	// 믿는 기억이 아니어도 믿을 수 없는 밀린 글은 싣지 않는다: 두 글이 계속 함께 보이면 된다.
	if err != nil || reason != "" || !believedText(lost) {
		return c, false, err
	}
	undone, err := learnUndoneTx(tx, []string{learnKeyHash(resolveKey(m.ID))})
	if err != nil || undone {
		return c, false, err
	}
	c = splitCandidate{LearnSplit{Split: m.ID, MemoryID: before.ID, Base: base, Lost: lost}, m.At}
	if m.OtherID != "" {
		now, err := bundleTimesTx(tx, before)
		if err != nil {
			return c, false, err
		}
		c.LostLater = lostIsLater(m, lost, now.TextAt)
	}
	return c, true, nil
}

// addSplits puts the candidates at the head of the page, as many as it has room for and learnSplitLimit at most, and gives
// the ids of those too large for a page of their own. The first may take the whole page and those after it half of it, so
// that sessions still fit.
func (d *learnDraft) addSplits(list []splitCandidate) (tooLarge []string) {
	for _, c := range list {
		if len(d.m.Splits) == learnSplitLimit {
			break
		}
		limit := d.limit
		if len(d.m.Splits) > 0 {
			limit = d.limit / 2
		}
		d.m.Splits = append(d.m.Splits, c.LearnSplit)
		if d.size() > limit {
			d.m.Splits = d.m.Splits[:len(d.m.Splits)-1]
			if len(d.m.Splits) == 0 {
				tooLarge = append(tooLarge, c.Split)
			}
		}
	}
	return tooLarge
}

// splitsSettled are the ids of o.Early that bring no cleanup forward once page is recorded: those it has, those too large
// for any page, and the marks that are here and are no candidate any more. One this computer has not received stays.
func (s *Store) splitsSettled(o LearnOptions, page []LearnSplit, candidates []splitCandidate, tooLarge []string) (out []string) {
	for _, id := range o.Early {
		given := slices.ContainsFunc(page, func(sp LearnSplit) bool { return sp.Split == id }) || slices.Contains(tooLarge, id)
		left := slices.ContainsFunc(candidates, func(c splitCandidate) bool { return c.Split == id })
		if given || !left && s.hasMark(o, id) {
			out = append(out, id)
		}
	}
	return out
}

func (s *Store) hasMark(o LearnOptions, id string) bool {
	return slices.ContainsFunc(s.learnSplitSources(o), func(src *Store) bool {
		var one int
		return src.db.QueryRow(`SELECT 1 FROM audit_flags WHERE id=? AND kind=?`, id, FlagSplit).Scan(&one) == nil
	})
}

// LearnEarly says whether a mark of o.Early would be in the material of a cleanup that began now. It writes nothing. Of o
// it reads Space, SpaceReadOnly and Early. A mark that cannot be read does not count.
func (s *Store) LearnEarly(o LearnOptions) bool {
	if len(o.Early) == 0 {
		return false
	}
	shown, err := learnShownConfirmed(s.db)
	if err != nil {
		return false
	}
	// 훅이 부른다: 앞당길 표시만 읽고, 하나가 되면 멈춘다.
	found := false
	for _, src := range s.learnSplitSources(o) {
		_ = src.eachMergeable(o.Early, func(_ querier, c splitCandidate) (bool, error) {
			found = splitShows(shown[splitShownKey(c.MemoryID, c.Split)]) < learnSplitShows
			return !found, nil
		})
		if found {
			break
		}
	}
	return found
}
