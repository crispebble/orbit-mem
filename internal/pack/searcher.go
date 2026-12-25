package pack

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sparse"
)

// Searcher gives the function that scores the memories in home by meaning. Every call asks load for the settings, so
// a server that is already running follows the pack being switched on and off, and reads the vectors that are there
// at that moment. It gives nil, for a find by keywords alone, when no pack is on, before any file is opened, and
// whenever something is wrong with the pack, the vector file or the settings. It makes no file and starts no process.
func Searcher(home string, load func() (config.Config, error)) memory.MeaningFunc {
	return func(phrases []string) *memory.Meaning {
		c, err := load()
		if err != nil || c.SearchPack == nil || !c.SearchPack.On || len(phrases) == 0 {
			return nil
		}
		m, err := meaning(home, *c.SearchPack, phrases)
		if err != nil || len(m.Scores) == 0 {
			return nil
		}
		return m
	}
}

func meaning(home string, set config.SearchPack, phrases []string) (*memory.Meaning, error) {
	p, err := openPack(home, set.Name, set.Version)
	if err != nil {
		return nil, err
	}
	vectors, err := openVectors(home)
	if err != nil {
		return nil, err
	}
	defer vectors.close()
	b, err := os.ReadFile(filepath.Join(p.dir, manifest.VocabFile))
	if err != nil {
		return nil, err
	}
	vocab, err := sparse.OpenVocab(b)
	if err != nil {
		return nil, err
	}
	query := vocab.Query(phrases)
	m := &memory.Meaning{Scores: map[string]memory.MeaningScore{}, Keyword: p.entry.Keyword, Sure: p.entry.Sure, Candidate: p.entry.Candidate}
	var values []float64
	err = vectors.each(p.manifest.Fingerprint(memory.MeaningTextRule), func(id, key string, v []byte) {
		value := query.Score(v, p.manifest.Scale)
		m.Scores[id] = memory.MeaningScore{Value: value, TextKey: key}
		values = append(values, value)
	})
	// 회상은 늘 요청 하나로 묻는다. 표현이 여럿인 찾기의 점수는 평균이라 요청의 무게라는 것이 없다.
	if r := p.entry.Recall; r.measured() && len(phrases) == 1 {
		m.Recall = &memory.MeaningRecall{Base: r.base(values, rootWeight(query)), Kinds: r.Kinds, Sure: r.Sure, Candidate: r.Candidate, Floor: r.Floor}
	}
	return m, err
}

// measured says whether the catalog has the numbers the base score is made from. Offset may well be 0, and the
// others are judged where they are used (memory.MeaningRecall).
func (r *RecallNumbers) measured() bool {
	return r != nil && r.Slope > 0 && r.Prior > 0 && len(r.Kinds) > 0
}

// base is the base score of a request (see RecallNumbers): scores are those of all the vectors, in any order, and
// rootWeight is √W.
func (r *RecallNumbers) base(scores []float64, rootWeight float64) float64 {
	n, median := len(scores), 0.0
	if n > 0 {
		s := slices.Sorted(slices.Values(scores))
		median = (s[(n-1)/2] + s[n/2]) / 2
	}
	return (float64(n)*median + r.Prior*(r.Slope*rootWeight+r.Offset)) / (float64(n) + r.Prior)
}

// everyWord is a stored vector that has every word at the highest strength.
var everyWord = sync.OnceValue(func() []byte {
	v := make([]byte, 0, 3*(math.MaxUint16+1))
	for id := range math.MaxUint16 + 1 {
		v = append(binary.LittleEndian.AppendUint16(v, uint16(id)), math.MaxUint8)
	}
	return v
})

// rootWeight is the square root of the sum of the weights of the words of a question of one phrase. The question
// does not give the sum, but a vector with the value 1 for every word scores sum ÷ √sum, or the sum itself when it is
// less than 1 (sparse.Vocab.Query).
func rootWeight(q sparse.Query) float64 {
	if s := q.Score(everyWord(), 1); s < 1 {
		return math.Sqrt(s)
	} else {
		return s
	}
}
