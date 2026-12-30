package memory

import (
	"slices"
	"strings"
)

// 두 저장소를 한 눈금으로 재기. 찾기 점수는 낱말이 얼마나 드문지(IDF)를 저장소의 기억 수로 잰다. 기억을 두 DB에 나눠 두면 같은
// 기억도 어느 DB에 있느냐에 따라 점수가 달라지고, 관련 있는 것이 없는 쪽의 1위가 다른 쪽의 정답과 나란히 선다. 그래서 두 DB의 기억
// 수와 낱말마다 맞는 기억 수를 더해, 한 DB에 다 있을 때의 무게로 잰다.

// wordCounts is how many memories a store has and how many of them each token of a query matches.
type wordCounts struct {
	key   string
	total int
	df    []int
}

func countsKey(qs []queryToken) string {
	var b strings.Builder
	for _, t := range qs {
		b.WriteString(t.text)
		b.WriteByte(0)
	}
	return b.String()
}

// scoresBeside are the scores of r with the memories of s.Beside counted in. A store that cannot be counted leaves the
// scores as they are.
func (s *Store) scoresBeside(r *ranker, beside *Store) map[string]float64 {
	if beside != nil { // FindBeside: 오래 사는 서버의 저장소는 여러 호출이 함께 쓴다. 저장소에 아무것도 적지 않는다
		if o, err := queryRanker(beside.db, r.qs, nil, r.skipUnknown, nil); err == nil {
			r.countIn(max(o.total, len(o.docs)), o.df)
		}
		return r.scores()
	}
	if s.Beside == nil {
		return r.scores()
	}
	key := countsKey(r.qs)
	s.counted = &wordCounts{key: key, total: max(r.total, len(r.docs)), df: append([]int(nil), r.df...)} // 다른 쪽이 같은 질의를 찾을 때 다시 읽지 않게
	other := s.Beside.counted
	if other == nil || other.key != key {
		o, err := queryRanker(s.Beside.db, r.qs, nil, r.skipUnknown, nil)
		if err != nil {
			return r.scores()
		}
		other = &wordCounts{key: key, total: max(o.total, len(o.docs)), df: o.df}
		s.Beside.counted = other
	}
	r.countIn(other.total, other.df)
	return r.scores()
}

// countIn adds another store's counts to those of r.
func (r *ranker) countIn(total int, df []int) {
	r.total = max(r.total, len(r.docs)) + total
	for i := range r.df {
		r.df[i] += df[i]
	}
}

// FindBeside is FindScored over s and other as if they were one store: in asks s, and otherIn asks other for the same
// words from its own place and with its own limits. in.Limit cuts the whole. The second result says which hits are
// other's. A memory both have (a copy taken when the device was disconnected once) is s's. When other cannot be read, what s has is given with the error.
func (s *Store) FindBeside(in FindInput, other *Store, otherIn FindInput) ([]Hit, []bool, error) {
	in.beside, otherIn.beside = other, s
	mine, _, err := s.findRanked(in)
	if err != nil {
		return nil, nil, err
	}
	theirs, _, err := other.findRanked(otherIn)
	here := make(map[string]bool, len(mine))
	for _, h := range mine {
		here[h.Memory.ID] = true
	}
	theirs = slices.DeleteFunc(theirs, func(h rankedHit) bool { return here[h.Memory.ID] })
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	var hits []Hit
	var from []bool
	for len(hits) < limit && len(mine)+len(theirs) > 0 {
		if len(theirs) == 0 || len(mine) > 0 && mine[0].compare(theirs[0]) <= 0 {
			hits, from, mine = append(hits, mine[0].Hit), append(from, false), mine[1:]
		} else {
			hits, from, theirs = append(hits, theirs[0].Hit), append(from, true), theirs[1:]
		}
	}
	return hits, from, err
}
