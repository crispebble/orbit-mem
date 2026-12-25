package memory

import (
	"crypto/sha256"
	"math"
	"slices"
	"strconv"
	"strings"
)

// 뜻 점수(FindInput.Meaning): 낱말이 겹치지 않아도 뜻이 가까운 기억을 벡터로 잰 점수다. 저장소는 그 점수를 받기만 하고,
// 무엇으로 쟀는지는 모른다.
//
//	합친 점수 = 벡터 점수 + Meaning.Keyword × 키워드 점수
//
// 합친 점수는 눈금을 맞춰 키워드 점수와 함께 줄 세운다: (0, 0), (Candidate, 0.2), (Sure, 0.3)을 잇는 꺾인 직선이고 0.3 위는
// 마지막 기울기로 잇는다. 0.2와 0.3은 키워드 점수만 있는 기억의 후보·확실 문턱과 같은 자리라, 두 점수를 한 순서에 둘 수 있다.
//
// 벡터는 만든 때의 글에 대한 것이다. 그 뒤에 글이 바뀐 기억, 현재값이 아닌 기억, 값이 수가 아닌 기억은 쓸 벡터가 없는 것으로
// 보고 뜻 점수가 없을 때와 똑같이 판정한다.

// Meaning are the vector scores of one find and how they are combined with the keyword score. It is used only
// when Keyword is a finite number of 0 or more and 0 < Candidate < Sure, both finite; otherwise the find goes
// by the keywords alone. The find does not change it.
type Meaning struct {
	// Scores are by memory id. A memory without an entry has no vector.
	Scores map[string]MeaningScore
	// Keyword is what the keyword score is multiplied by in the combined score.
	Keyword float64
	// Sure and Candidate are the combined scores that become 0.3 and 0.2 on the scale of the find. A memory no
	// keyword matches is found when its vector score alone is at least Candidate.
	Sure, Candidate float64
}

// MeaningScore is the vector score of one memory.
type MeaningScore struct {
	// Value is the mean over the phrases the MeaningFunc was given, 0 or more. A negative or non-finite value
	// counts as no vector.
	Value float64
	// TextKey is MeaningTextKey of the memory the vector was made from. When the memory read now gives another
	// key, the vector counts as none.
	TextKey string
}

// MeaningFunc scores the memories for the phrases of a find; nil means keywords only. It reports no error: a
// find must not fail for want of a meaning score. A find calls it at most once, before it opens its read
// transaction, so it may read the store.
type MeaningFunc func(phrases []string) *Meaning

const (
	// MeaningTextRule numbers the rule of MeaningText. It is part of MeaningTextKey, so raising it makes every
	// vector made under the old rule count as none. Raise it when MeaningText changes.
	MeaningTextRule = 1
	// ScoreRule numbers the way the keyword score and the combined score are computed. Thresholds measured on
	// one rule do not hold for another: raise it when the constants of the keyword score (rank.go, wordsim.go,
	// synonyms.go) or the combining formula change.
	ScoreRule = 1
)

// The scores of the find that Meaning.Candidate and Meaning.Sure become.
const (
	candidateScale = 0.2
	sureScale      = 0.3
)

// meaningTextKeyBytes is the length of a MeaningTextKey.
const meaningTextKeyBytes = 16

// MeaningText is the text of m a vector is made from: the title, topic, tags (without the mark of where the
// memory came from, wordTags), aliases and body, each that is not empty on its own line. Aliases taken over
// from replaced memories are not part of it.
func MeaningText(m Memory) string {
	parts := slices.Concat([]string{m.Title, m.Topic}, wordTags(m.Tags), m.Aliases, []string{m.Body})
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), "\n")
}

// MeaningTextKey identifies the text of m and the rule it was made by (MeaningTextRule): 16 bytes of a
// SHA-256, as a string of raw bytes. It is for comparing and storing, not for showing.
func MeaningTextKey(m Memory) string {
	sum := sha256.Sum256([]byte(strconv.Itoa(MeaningTextRule) + "\n" + MeaningText(m)))
	return string(sum[:meaningTextKeyBytes])
}

// RecallHitsMeaning is RecallHits with the meaning score of the request: the current memories that share a
// token with its meaningful words, and those whose vector score is at least the candidate score, ordered by id.
// The keyword side is the same as RecallHits'; mean is given the request as written, as its one phrase. A nil
// mean gives what RecallHits gives, and a prompt without meaningful words matches nothing and calls nothing.
func (s *Store) RecallHitsMeaning(prompt string, mean MeaningFunc) ([]RecallHit, error) {
	words, query, err := s.resolvedWords(requestWords(prompt, false), requestWords(prompt, true))
	if err != nil {
		return nil, err
	}
	var whole MeaningFunc
	if mean != nil {
		whole = func([]string) *Meaning { return mean([]string{prompt}) }
	}
	return s.recallHitsBy(words, strings.Join(query, " "), nil, whole)
}

// finite says whether v is a number that can be ordered and added: not NaN and not infinite.
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// usable is x when its numbers can be used (see Meaning), else nil.
func (x *Meaning) usable() *Meaning {
	if x == nil || !finite(x.Keyword) || x.Keyword < 0 || !finite(x.Sure) || !(x.Candidate > 0 && x.Candidate < x.Sure) {
		return nil
	}
	return x
}

// reaching are the ids whose vector score alone makes them candidates and that no keyword matched.
func (x *Meaning) reaching(keyword map[string]float64) []string {
	var ids []string
	for id, s := range x.Scores {
		if finite(s.Value) && s.Value >= x.Candidate && !(keyword[id] > 0) {
			ids = append(ids, id)
		}
	}
	return ids
}

// vectorOf is the vector score of m, and whether m has a vector that can be used.
func (x *Meaning) vectorOf(m Memory) (float64, bool) {
	s, ok := x.Scores[m.ID]
	if !ok || m.State != StateCurrent || !finite(s.Value) || s.Value < 0 || s.TextKey != MeaningTextKey(m) {
		return 0, false
	}
	return s.Value, true
}

// combined is the score of a memory with a usable vector, on the scale of the find, and whether it is a number
// that can be ordered (numbers far apart in size can overflow).
func (x *Meaning) combined(vector, keyword float64) (float64, bool) {
	v := vector + x.Keyword*keyword
	score := candidateScale * (v / x.Candidate)
	if v > x.Candidate {
		score = candidateScale + (sureScale-candidateScale)*((v-x.Candidate)/(x.Sure-x.Candidate))
	}
	return score, finite(score)
}
