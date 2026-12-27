package memory

import (
	"encoding/json"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// 단어 유사도(FindInput.Related): 조사를 뗀 단어로 계산한 TF-IDF 코사인 유사도다. 키워드 점수(rank.go)는 질의 단어가
// 어느 칸에 얼마나 나오나를 보고, 이것은 기억 전체가 그 단어들의 이야기인가를 본다. 후보의 순서만 바꾸고 새 후보를
// 만들지 않는다(store.go readFind).
//
//	idf(w)      = max(0, ln((N + 1) ÷ (df(w) + 0.5)))   N, df는 상태와 상관없이 DB의 모든 기억에서 센다
//	기억의 무게 = idf × (1 + ln 횟수),  표현의 무게 = idf (단어마다 한 번)
//	유사도      = 두 무게 벡터의 내적 ÷ 두 길이의 곱
//
// 횟수는 서로 다르게 쓴 꼴의 수다: Terms가 같은 글을 한 번만 내므로 「배포를 배포를」은 1이고 「배포를 배포가」는 2다.
// 어느 기억에도 없는 표현 단어는 표현의 길이에 넣지 않는다: 모든 기억의 점수를 같은 비율로 깎을 뿐 순서를 가르지 못한다.

// 이 비율을 바꾸면 ScoreRule(meaning.go)을 올린다.
const (
	// wordSimWeight is how much the word similarity adds to a phrase's score.
	wordSimWeight = 0.5
	// maxSplitters is the most goroutines that split memories into words at once.
	maxSplitters = 8
)

// wordIndex keeps the words of every memory between finds, in this process only: splitting all of them takes far
// longer than a find, and few change in between. The zero value is ready to use. It is safe for use by
// several goroutines.
//
// 옳음은 담아 둔 것이 최신인지에 기대지 않는다. 찾기마다 자기 읽기 트랜잭션에서 모든 기억의 id와 버전을 읽어 맞는 것만 쓰고,
// 맞지 않는 기억은 글을 새로 읽는다(wordRead). 그래서 다른 연결이나 다른 프로세스가 고쳐도, 여러 찾기가 어떤 순서로
// 끝나도 각 찾기는 자기가 본 시점의 글로 계산한다. 담아 둔 값이 낡으면 다시 나누는 시간만 더 든다.
type wordIndex struct {
	// reads counts the reads. The store has one connection, so the read transactions run one after another and a
	// higher count is a later moment of the database.
	reads atomic.Uint64
	// kept is replaced as a whole and never changed, so a find reads it inside its transaction without waiting for
	// mu, which another find may hold while it splits every memory.
	kept atomic.Pointer[keptWords]

	mu sync.Mutex // held while splitting and computing
	// numbers gives each word its number. Numbers are never taken back: docWords of an older read still use them.
	// What is left behind by edited and forgotten memories is their single words, until the process ends.
	numbers map[string]int32
}

// keptWords are the words of every memory at one read.
type keptWords struct {
	seq  uint64 // the read (wordIndex.reads) they are of
	docs map[string]*docWords
}

// docVersion tells whether a memory's text is still the one that was split: every write of the text raises
// the version (the search index relies on updated_at the same way, index.go). Both are compared because two writes
// may fall in one millisecond, and a database put back from a copy may reach the same version with another text.
type docVersion struct{ version, updatedAt int64 }

// docWords are the words of one memory, in the order they first appear. It is not changed once made.
type docWords struct {
	at    docVersion
	words []wordCount
}

type wordCount struct{ number, count int32 }

// wordRead is what a find reads for the word similarity in its transaction: every memory of the database, as
// kept words that still hold (docs) or as text to split (changed).
type wordRead struct {
	seq     uint64
	docs    map[string]*docWords
	changed []docText
}

type docText struct {
	id   string
	at   docVersion
	text string
}

// read reads the versions of all memories and the texts of those whose words are not kept. It only reads, and
// does no splitting: the store's one connection is held until the transaction ends.
func (x *wordIndex) read(q querier) (wordRead, error) {
	r := wordRead{seq: x.reads.Add(1), docs: map[string]*docWords{}}
	var kept map[string]*docWords
	if k := x.kept.Load(); k != nil {
		kept = k.docs
	}
	var changed []string
	rows, err := q.Query(`SELECT id, version, updated_at FROM memories`)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var at docVersion
		if err := rows.Scan(&id, &at.version, &at.updatedAt); err != nil {
			return r, err
		}
		if d := kept[id]; d != nil && d.at == at {
			r.docs[id] = d
		} else {
			changed = append(changed, id)
		}
	}
	if err := rows.Err(); err != nil {
		return r, err
	}
	rows.Close()
	if len(changed) == 0 {
		return r, nil
	}
	r.changed, err = docTexts(q, changed)
	return r, err
}

// docTexts reads the texts of the memories ids.
func docTexts(q querier, ids []string) ([]docText, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT id, version, updated_at, title, topic, tags, aliases, body FROM memories
		WHERE id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]docText, 0, len(ids))
	for rows.Next() {
		var d docText
		var title, topic, tags, aliases, body string
		if err := rows.Scan(&d.id, &d.at.version, &d.at.updatedAt, &title, &topic, &tags, &aliases, &body); err != nil {
			return nil, err
		}
		d.text = similarText(title, topic, tags, aliases, body)
		out = append(out, d)
	}
	return out, rows.Err()
}

// similarText is the text of a memory the word similarity compares. tags and aliases are the JSON arrays of
// their columns, read as the search index reads them (indexFields).
func similarText(title, topic, tags, aliases, body string) string {
	var ts []string
	if json.Unmarshal([]byte(tags), &ts) != nil {
		ts = []string{tags}
	}
	return strings.Join([]string{title, topic, strings.Join(wordTags(ts), " "), strings.Join(parseAliases(aliases), " "), body}, "\n")
}

// wordsOf are the words of a text with their closed particles and endings taken off, in order. A word written in
// two ways (배포를, 배포가) comes twice.
func wordsOf(text string) []string {
	out := writtenWords(text)
	for i, w := range out {
		if s := stemWord(w); s != "" {
			out[i] = s
		}
	}
	return out
}

// writtenWords are the words of a text as written (normalized, without the marks around them), in order.
func writtenWords(text string) []string {
	var out []string
	for _, t := range Terms(text, math.MaxInt) {
		out = append(out, splitWordMarks(t)...)
	}
	return out
}

// similarities are, for each memory of ids, the mean over phrases of its word similarity (0~1) as the database
// was at r. A phrase that shares no word with a memory counts as 0; a memory that shares none with any phrase
// may be left out. Call it after the transaction of r ended. It keeps the words it split for the next find.
func (x *wordIndex) similarities(r wordRead, phrases, ids []string) map[string]float64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	docs := x.fill(r)

	df, idf := wordWeights(docs, len(x.numbers))

	asking := map[int32][]int{} // word number to the phrases that have it
	lengths := make([]float64, len(phrases))
	for i, p := range phrases {
		seen := map[string]bool{}
		for _, w := range wordsOf(p) {
			number, ok := x.numbers[w]
			// df가 0인 번호는 고치거나 지운 기억에만 있던 단어다: 어느 기억에도 없는 단어와 같다.
			if seen[w] || !ok || df[number] == 0 {
				continue
			}
			seen[w] = true
			asking[number] = append(asking[number], i)
			lengths[i] += idf[number] * idf[number]
		}
	}

	out := make(map[string]float64, len(ids))
	if len(asking) == 0 {
		return out
	}
	dots := make([]float64, len(phrases))
	for _, id := range ids {
		d := docs[id]
		if d == nil {
			continue
		}
		clear(dots)
		length := 0.0
		for _, w := range d.words {
			v := idf[w.number] * (1 + math.Log(float64(w.count)))
			length += v * v
			for _, i := range asking[w.number] {
				dots[i] += idf[w.number] * v
			}
		}
		sum := 0.0
		for i, dot := range dots {
			if dot > 0 {
				sum += dot / (math.Sqrt(lengths[i]) * math.Sqrt(length))
			}
		}
		out[id] = sum / float64(len(phrases))
	}
	return out
}

// wordWeights counts, for every word number, the memories of docs that have it, and gives its idf.
func wordWeights(docs map[string]*docWords, numbers int) ([]int32, []float64) {
	df := make([]int32, numbers)
	for _, d := range docs {
		for _, w := range d.words {
			df[w.number]++
		}
	}
	idf := make([]float64, len(df))
	for i, n := range df {
		idf[i] = math.Max(0, math.Log((float64(len(docs))+1)/(float64(n)+0.5)))
	}
	return df, idf
}

// weighed gives the words of every memory at r and the idf of every word number: what a comparison of the memories
// among themselves works from, the same words and weights as a find's.
func (x *wordIndex) weighed(r wordRead) (map[string]*docWords, []float64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	docs := x.fill(r)
	_, idf := wordWeights(docs, len(x.numbers))
	return docs, idf
}

// fill gives the words of every memory at r, splitting the changed ones, and keeps them unless a later read is
// already kept: an older one would bring back the words of a memory forgotten since. Call it with mu held.
func (x *wordIndex) fill(r wordRead) map[string]*docWords {
	k := x.kept.Load()
	if len(r.changed) > 0 {
		var split []docText
		for _, t := range r.changed {
			// 함께 시작한 다른 찾기가 mu를 쥔 동안 이미 나눴을 수 있다.
			if k != nil {
				if d := k.docs[t.id]; d != nil && d.at == t.at {
					r.docs[t.id] = d
					continue
				}
			}
			split = append(split, t)
		}
		for i, words := range splitTexts(split) {
			r.docs[split[i].id] = &docWords{at: split[i].at, words: x.count(words)}
		}
	}
	if k == nil || k.seq < r.seq {
		x.kept.Store(&keptWords{seq: r.seq, docs: r.docs})
	}
	return r.docs
}

// count turns words into numbers and counts. Call it with mu held.
func (x *wordIndex) count(words []string) []wordCount {
	if x.numbers == nil {
		x.numbers = map[string]int32{}
	}
	at := make(map[int32]int, len(words))
	out := make([]wordCount, 0, len(words))
	for _, w := range words {
		number, ok := x.numbers[w]
		if !ok {
			number = int32(len(x.numbers))
			x.numbers[strings.Clone(w)] = number // 사본: w는 기억 글 전체를 붙잡는 조각이다
		}
		i, ok := at[number]
		if !ok {
			i = len(out)
			at[number] = i
			out = append(out, wordCount{number: number})
		}
		out[i].count++
	}
	return out
}

// splitTexts are the words of each text (wordsOf), split by several goroutines when there are several texts.
func splitTexts(texts []docText) [][]string {
	out := make([][]string, len(texts))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(maxSplitters, runtime.GOMAXPROCS(0), len(texts)) {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(texts) {
					return
				}
				out[i] = wordsOf(texts[i].text)
			}
		})
	}
	wg.Wait()
	return out
}
