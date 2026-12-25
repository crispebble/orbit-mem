package sparse

import (
	"encoding/binary"
	"math"
	"unicode/utf8"
)

// maxQueryRunes is how much of each phrase of a question is read.
const maxQueryRunes = 4000

// Query is a question ready to be scored against stored vectors. The zero value scores 0.
type Query struct {
	// 점수는 표현마다의 합을 평균한 것이라 낱말 무게에 대해 선형이다. 표현별 나눗수를 미리 나눠 한 표로 합쳐 두면, 기억마다
	// 벡터를 한 번만 훑는다.
	table []float64 // by canonical id
}

// Query prepares phrases. The score of one phrase is the sum of weight × value over its words,
// divided by the square root of the sum of their weights (by 1 when that sum is less than 1); the
// score of several phrases is their mean. A word counts once in a phrase, special tokens have no
// weight, and only the first 4000 characters of a phrase are read.
func (v *Vocab) Query(phrases []string) Query {
	q := Query{table: make([]float64, v.terms)}
	for _, phrase := range phrases {
		seen := map[uint16]bool{}
		var found []word
		var sum float64
		v.split(head(phrase, maxQueryRunes), func(w word) bool {
			if w.weight != 0 && !seen[w.canon] {
				seen[w.canon] = true
				found = append(found, w)
				sum += float64(w.weight)
			}
			return true
		})
		div := math.Sqrt(max(sum, 1)) * float64(len(phrases))
		for _, w := range found {
			q.table[w.canon] += float64(w.weight) / div
		}
	}
	return q
}

// head returns the first n characters of s.
func head(s string, n int) string {
	for i := 0; i < len(s); n-- {
		if n == 0 {
			return s[:i]
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s
}

// Score returns the score of a stored vector made by Pack with the same scale. Entries whose word
// the table does not have, and bytes left over after the last whole entry, count nothing.
func (q Query) Score(v []byte, scale float64) float64 {
	var sum float64
	for ; len(v) >= vectorEntryLen; v = v[vectorEntryLen:] {
		if t := int(binary.LittleEndian.Uint16(v)); t < len(q.table) {
			sum += q.table[t] * float64(v[2])
		}
	}
	return sum * scale / maxStrength
}
