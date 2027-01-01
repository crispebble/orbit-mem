package memory

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
)

// 배우는 정리의 재료에 싣는 갈라짐. 앞당길지와 재료에 실을지는 이 파일의 한 함수(learnSplitCandidates)가 정하고, 합칠 수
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
// them only with again.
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
	seen := map[string]bool{}
	for _, src := range sources {
		list, err := src.mergeableSplits()
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if !seen[c.Split] && (again || splitShows(shown[splitShownKey(c.MemoryID, c.Split)]) < learnSplitShows) {
				out = append(out, c)
			}
			seen[c.Split] = true
		}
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
	return out, nil
}

// mergeableSplits are the open marks of s that a merge may settle.
func (s *Store) mergeableSplits() ([]splitCandidate, error) {
	// 쓰기 잠금 없이 읽는다: 훅이 부른다.
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	marks, err := openSplitsTx(tx, "")
	if err != nil {
		return nil, err
	}
	var out []splitCandidate
	for _, m := range marks {
		before, err := getTx(tx, m.MemoryID)
		if err != nil {
			return nil, err
		}
		lost, base, reason, err := mergeSides(tx, m, before)
		if err != nil {
			return nil, err
		}
		// 믿는 기억이 아니어도 믿을 수 없는 밀린 글은 싣지 않는다: 두 글이 계속 함께 보이면 된다.
		if reason != "" || !believedText(lost) {
			continue
		}
		if undone, err := learnUndoneTx(tx, []string{learnKeyHash(resolveKey(m.ID))}); err != nil {
			return nil, err
		} else if undone {
			continue
		}
		now, err := otherTextTx(tx, before.ID, before.Version)
		if err != nil {
			return nil, err
		}
		out = append(out, splitCandidate{LearnSplit{Split: m.ID, MemoryID: before.ID, Base: base, Now: now, Lost: lost}, m.At})
	}
	return out, nil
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
// it reads Space, SpaceReadOnly and Early. An error reads as false.
func (s *Store) LearnEarly(o LearnOptions) bool {
	list, err := s.learnSplitCandidates(o, false)
	return err == nil && slices.ContainsFunc(list, func(c splitCandidate) bool { return slices.Contains(o.Early, c.Split) })
}
