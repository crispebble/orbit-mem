package memory

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
)

// 용어 사전으로 표현 넓히기(FindInput.Related). 기억은 「deploy」로 적혀 있고 「배포」로 물으면 글자가 겹치지 않아 키워드
// 점수로는 후보도 되지 않는다. 표현의 단어가 사전의 묶음에 있으면 그 묶음의 다른 말로 별도 질의를 하나 만들고,
// 그 키워드 점수를 synonymWeight만큼 더한다. 표현 자체를 늘리지 않는 것은, 늘리면 표현의 원래 단어가 받는 몫이 줄기 때문이다.

//go:embed synonyms-ko-en.txt
var synonymText string

const (
	// synonymWeight is how much the keyword score of the widened words adds to a phrase's score.
	synonymWeight = 0.25
	// maxSynonyms is the most words a phrase is widened by. The keyword query also keeps its own token limit
	// (findTokenLimit), so the last of many Hangul words may not be looked up.
	maxSynonyms = 60
)

// synonyms are, for each word of the dictionary, the other words of its groups, sorted and without repeats.
type synonyms map[string][]string

// parseSynonyms reads the dictionary: one group per line, its words split by commas; # starts a note.
func parseSynonyms(text string) synonyms {
	d := synonyms{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		group := strings.Split(line, ",")
		for _, w := range group {
			for _, other := range group {
				if other != w {
					d[w] = append(d[w], other)
				}
			}
		}
	}
	for w, others := range d {
		slices.Sort(others)
		d[w] = slices.Compact(others)
	}
	return d
}

// query is the find query of the words that words are widened by: for each word in order, the others of its
// groups, less the ones words already has, at most maxSynonyms. "" when there is none.
func (d synonyms) query(words []string) string {
	seen := make(map[string]bool, len(words))
	for _, w := range words {
		seen[w] = true
	}
	var out []string
	for _, w := range words {
		for _, other := range d[w] {
			if seen[other] {
				continue
			}
			seen[other] = true
			if out = append(out, other); len(out) == maxSynonyms {
				return strings.Join(out, " ")
			}
		}
	}
	return strings.Join(out, " ")
}

// builtinSynonyms is the embedded dictionary, read at its first use.
var builtinSynonyms = sync.OnceValue(func() synonyms { return parseSynonyms(synonymText) })

// synonymQuery widens the words of a phrase (wordsOf) by the embedded dictionary (synonyms.query).
func synonymQuery(words []string) string { return builtinSynonyms().query(words) }
