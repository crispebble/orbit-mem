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
// 요청 회상은 다른 식을 쓴다(MeaningRecall). 벡터 점수는 요청이 길수록 관련 없는 기억에서도 커지는데, 찾기는 순서를 정하는 데
// 쓰지만 회상은 보일지 말지를 정하므로 그 몫을 빼야 한다:
//
//	회상 점수 = 벡터 점수 - 바탕 점수 + Meaning.Keyword × 키워드 점수 - 종류 값
//
// 눈금은 회상의 후보·확실 기준으로 같은 꼴로 맞추고, 음수는 0으로 본다.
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
	// Recall is how the recall of a request judges the memories instead of Sure and Candidate. nil, or numbers that
	// cannot be used, makes the recall go by the keywords alone; the other finds do not read it.
	Recall *MeaningRecall
}

// MeaningRecall are the numbers of the recall of one request (RecallHitsMeaning). They are used only when all are
// finite and 0 < Floor <= Candidate < Sure.
type MeaningRecall struct {
	// Base is the vector score a memory that has nothing to do with the request gets. It is taken off every vector
	// score, for that score grows with the length of the request.
	Base float64
	// Kinds are by memory kind, 0 for one that is not here: how much more the vector score of a kind says too much
	// than that of the others. What is taken off a score is the value of its kind less the mean of all the memories
	// the recall judges, so a store of one kind is judged as if there were none.
	Kinds map[string]float64
	// Sure and Candidate are the scores that become 0.3 and 0.2 on the scale of the find. Floor is the least score of
	// a memory no keyword matches.
	Sure, Candidate, Floor float64
}

// RecallBy is how RecallHitsMeaning looks at the vectors.
type RecallBy struct {
	// Mean scores the memories; nil means keywords only.
	Mean MeaningFunc
	// Kinds are the kinds, by id, of all the memories a recall may show at any place (Viewer.RecallKinds). The mean of
	// the kinds is over those with a vector, and a memory that is not here is judged by its keywords alone. The caller
	// gives them because it has already read and judged every memory for the request.
	Kinds map[string]string
	// Keep are memories that are hits whatever their score when they have a usable vector, so a diagnosis can say
	// what it was.
	Keep []string
	// Known are current memories, by id, that the caller has already read. A find of the current memories takes
	// their values from here and asks only whether each is still current, so one that stopped being current since the
	// caller's read is dropped, and one only edited since is given as the caller read it. nil reads every memory the
	// find scores.
	Known map[string]Memory
	// Cover says whether the caller reads the Coverage and Matched of a hit; where it says no, both are left empty.
	// It is given the hit's memory, Score, Combined and Keyword. nil measures every hit.
	Cover func(Hit) bool
}

// RecallMeaning is what the score of a RecallHit with a usable vector was made of. The scores are as they are before
// the scale of the find.
type RecallMeaning struct {
	// Value is Vector - Base + Factor × Keyword - Kind.
	Value, Vector, Base, Factor, Keyword, Kind float64
	// Sure, Candidate and Floor are those of MeaningRecall.
	Sure, Candidate, Floor float64
}

// FloorScore is Floor on the scale of RecallHit.Score.
func (r RecallMeaning) FloorScore() float64 { return scaled(r.Floor, r.Candidate, r.Sure) }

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
// token with its meaningful words, and those whose score by MeaningRecall is at least its Floor, ordered by id.
// The keyword side is the same as RecallHits'; by.Mean is given the request as written, as its one phrase. A nil
// Mean, and an answer without a Recall that can be used, gives what RecallHits gives; a prompt without
// meaningful words matches nothing and calls nothing.
func (s *Store) RecallHitsMeaning(prompt string, by RecallBy) ([]RecallHit, error) {
	words, query, err := s.resolvedWords(requestWords(prompt, false), requestWords(prompt, true))
	if err != nil {
		return nil, err
	}
	var whole MeaningFunc
	if by.Mean != nil {
		whole = func([]string) *Meaning { return by.Mean([]string{prompt}) }
	}
	return s.recallHitsBy(words, strings.Join(query, " "), nil, whole, &by)
}

// finite says whether v is a number that can be ordered and added: not NaN and not infinite.
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// meaningJudge is how one find scores the memories with a usable vector.
type meaningJudge struct {
	scores          map[string]MeaningScore
	keyword         float64 // Meaning.Keyword
	sure, candidate float64 // the scores that become 0.3 and 0.2
	least           float64 // the least score of a memory no keyword matches
	// recall is set for the recall of a request only. kinds and keep are then those of RecallBy, and mean is the mean
	// of the values of the kinds (meanKind).
	recall *MeaningRecall
	kinds  map[string]string
	mean   float64
	keep   []string
}

// recallSlack keeps a score that equals the floor from failing by the rounding of floating point.
const recallSlack = 1e-9

// find is the judge of a find, nil when the numbers of x cannot be used (see Meaning).
func (x *Meaning) find() *meaningJudge {
	if x == nil || !x.weighs() || !finite(x.Sure) || !(x.Candidate > 0 && x.Candidate < x.Sure) {
		return nil
	}
	return &meaningJudge{scores: x.Scores, keyword: x.Keyword, sure: x.Sure, candidate: x.Candidate, least: x.Candidate}
}

// forRecall is the judge of the recall of a request, nil when the numbers of x.Recall cannot be used (see
// MeaningRecall).
func (x *Meaning) forRecall(by *RecallBy) *meaningJudge {
	if x == nil || !x.weighs() || x.Recall == nil {
		return nil
	}
	r := x.Recall
	if !finite(r.Base) || !finite(r.Sure) || !(0 < r.Floor && r.Floor <= r.Candidate && r.Candidate < r.Sure) {
		return nil
	}
	for _, v := range r.Kinds {
		if !finite(v) {
			return nil
		}
	}
	j := &meaningJudge{scores: x.Scores, keyword: x.Keyword, sure: r.Sure, candidate: r.Candidate, least: r.Floor - recallSlack, recall: r, kinds: by.Kinds, keep: by.Keep}
	j.meanKind()
	return j
}

// weighs says whether the keyword score can be added.
func (x *Meaning) weighs() bool { return finite(x.Keyword) && x.Keyword >= 0 }

// meanKind sets mean from the memories of kinds that have a vector. Whether their text has changed since is not
// looked at: that takes the text of every memory, and a few changed ones hardly move a mean.
func (x *meaningJudge) meanKind() {
	var sum, n float64
	for id, kind := range x.kinds {
		if s, ok := x.scores[id]; ok && finite(s.Value) && s.Value >= 0 {
			sum += x.recall.Kinds[kind]
			n++
		}
	}
	if n > 0 {
		x.mean = sum / n
	}
}

// kindValue is what the recall takes off the score of the memory id for its kind, and whether the recall judges that
// memory by its vector at all.
func (x *meaningJudge) kindValue(id string) (float64, bool) {
	kind, ok := x.kinds[id]
	return x.recall.Kinds[kind] - x.mean, ok
}

// reaching are the ids that no keyword matched and that are read all the same: those whose vector score alone is
// enough, and those to keep.
func (x *meaningJudge) reaching(keyword map[string]float64) []string {
	var ids []string
	for id, s := range x.scores {
		if keyword[id] > 0 || !finite(s.Value) {
			continue
		}
		v := s.Value
		if x.recall != nil {
			kind, ok := x.kindValue(id)
			if !ok {
				continue
			}
			v = x.recall.total(v, 0, kind)
		}
		if v >= x.least || slices.Contains(x.keep, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// total is the score of the recall; keyword is already multiplied.
func (r *MeaningRecall) total(vector, keyword, kind float64) float64 {
	return vector - r.Base + keyword - kind
}

// vectorOf is the vector score of m, and whether m has a vector that can be used.
func (x *meaningJudge) vectorOf(m Memory) (float64, bool) {
	s, ok := x.scores[m.ID]
	if x.recall != nil && ok {
		_, ok = x.kinds[m.ID]
	}
	if !ok || m.State != StateCurrent || !finite(s.Value) || s.Value < 0 || s.TextKey != MeaningTextKey(m) {
		return 0, false
	}
	return s.Value, true
}

// combined is the score of the memory id, which has a usable vector, on the scale of the find, and whether it is a
// number that can be ordered (numbers far apart in size can overflow). made is what it was made of, for the recall
// only.
func (x *meaningJudge) combined(id string, vector, keyword float64) (score float64, made *RecallMeaning, ok bool) {
	v := vector + x.keyword*keyword
	if x.recall != nil {
		kind, _ := x.kindValue(id)
		v = x.recall.total(vector, x.keyword*keyword, kind)
		made = &RecallMeaning{Value: v, Vector: vector, Base: x.recall.Base, Factor: x.keyword, Keyword: keyword, Kind: kind,
			Sure: x.recall.Sure, Candidate: x.recall.Candidate, Floor: x.recall.Floor}
	}
	score = scaled(v, x.candidate, x.sure)
	return score, made, finite(score)
}

// scaled is v on the scale of the find: 0 for a negative one, 0.2 at candidate, 0.3 at sure.
func scaled(v, candidate, sure float64) float64 {
	if v > candidate {
		return candidateScale + (sureScale-candidateScale)*((v-candidate)/(sure-candidate))
	}
	return candidateScale * (max(v, 0) / candidate)
}
