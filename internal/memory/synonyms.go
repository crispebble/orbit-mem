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
//
// 단어는 쓴 그대로 먼저 찾고, 사전에 없을 때만 조사·어미를 뗀 꼴로 찾는다. stemWord는 조사처럼 끝나는 명사도 떼므로(페이지→페이,
// 인증서→인증) 뗀 꼴만 보면 그 말은 넓혀지지 않거나 다른 묶음으로 넓혀진다. 둘 다 쓰면 「인증서」가 「인증」 묶음의 login까지
// 부른다. 사전의 열쇠도 떼지 않는다: 「이미지」의 뗀 꼴은 부사 「이미」다.

//go:embed synonyms-ko-en.txt
var synonymText string

// synonymWeight를 바꾸면 ScoreRule(meaning.go)을 올린다.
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

// query is the find query of the words that phrase is widened by: for each word in order, the others of its
// groups, less the words phrase already has (as written or stemmed), at most maxSynonyms. "" when there is none.
// A word is looked up as written, and by its stem (stemWord) only when the dictionary does not have it.
func (d synonyms) query(phrase string) string {
	words := writtenWords(phrase)
	seen := make(map[string]bool, 2*len(words))
	for _, w := range words {
		seen[w], seen[stemWord(w)] = true, true
	}
	var out []string
	for _, w := range words {
		others, ok := d[w]
		if !ok {
			others = d[stemWord(w)]
		}
		for _, other := range others {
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

// synonymQuery widens phrase by the embedded dictionary (synonyms.query).
func synonymQuery(phrase string) string { return builtinSynonyms().query(phrase) }
