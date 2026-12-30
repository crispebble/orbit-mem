package memory

import "strings"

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
func (s *Store) scoresBeside(r *ranker) map[string]float64 {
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
	r.total = max(r.total, len(r.docs)) + other.total
	for i := range r.df {
		r.df[i] += other.df[i]
	}
	return r.scores()
}
