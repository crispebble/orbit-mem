package memory

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"slices"
	"strconv"
	"strings"
)

// 배우는 정리의 두 목록: 중복 후보와 주제 없는 기억, 그리고 무엇을 보였는지의 기록(learn_shown).
//
// 중복 후보는 같은 범위의 현재 기억끼리 낱말의 TF-IDF 코사인으로 견준다. 낱말과 무게는 검색의 단어 유사도(wordsim.go)와
// 같다. 범위 안에서 흔한 낱말(learnCommonShare)은 벡터의 길이에는 넣고 내적에서만 뺀다. 그래서 score는 검색의 낱말 유사도보다
// 높지 않고, 흔한 낱말만으로 된 두 기억은 똑같아도 후보가 아니다(받아들인 한계). 모든 짝을 견주는 대신 낱말마다 그 낱말이 든 기억의 목록을
// 따라가며, 왼쪽은 최근에 바뀐 learnPairLeft건까지다. 읽기는 쓰기 잠금 없는 트랜잭션 하나로 끝내고 견주기는 그 밖에서 한다.
//
// 기록의 불변식.
//   - 한 줄의 key는 "t:<id>"(주제 없는 기억)나 "p:<a>\x1f<b>"(짝, a<b)다. run_id가 있으면 그 정리가 쪽에 실었고 아직 완료하지
//     않은 것이고, at은 마지막으로 확정한 때다(0: 확정한 적 없음). 확정은 완료(LearnDone)의 트랜잭션만 한다.
//   - 짝의 mark는 "<a의 버전>,<b의 버전> <비슷함>"이다. 확정한 줄의 두 버전이 지금과 같으면 다시 보이지 않는다.
//   - 주제 없는 기억의 mark는 쪽에 실은 차례다. 같은 정리의 1쪽을 다시 청하면 기록에서 같은 차례로 만든다.
//   - 줄은 쪽을 적는 트랜잭션에서 쪽에 남은 것만 적는다(덜어 낸 것은 적지 않는다). 그 트랜잭션에서 기억이 있는지 다시 보므로
//     그 사이 지운 기억의 id는 남지 않는다.
//
// 되돌아가는 길. 표 하나를 더할 뿐이고 스키마 버전은 그대로다. 옛 실행 파일은 모른 채 전처럼 돈다.

// learnShownSchema adds a table without raising user_version, as learnReadsSchema does.
const learnShownSchema = `
CREATE TABLE IF NOT EXISTS learn_shown (
  key TEXT PRIMARY KEY, mark TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL DEFAULT 0) WITHOUT ROWID;
`

const (
	// learnTopiclessLimit is how many memories without a topic one run is shown.
	learnTopiclessLimit = 30
	// learnDuplicateLimit is how many duplicate pairs one run is shown, most alike first.
	learnDuplicateLimit = 10
	// learnPairMin is the least similarity of a duplicate candidate.
	learnPairMin = 0.30
	// learnPairLeft is how many of the most recently changed memories are compared with the others of their scope.
	learnPairLeft = 2000
	// learnCommonShare is the share of a scope's memories above which a word tells nothing apart and adds nothing
	// to a pair's score, and learnCommonFloor the number of memories a word may be in whatever the share, so that
	// a small scope keeps its words.
	learnCommonShare = 0.10
	learnCommonFloor = 20
)

// LearnCountPairErrors is the counts key that says the duplicate and topicless lists of a run could not be made.
const LearnCountPairErrors = "pairErrors"

const (
	learnShownPair  = "p:"
	learnShownBare  = "t:"
	learnShownSplit = "\x1f"
)

// pairDoc is one memory as the pair search compares it.
type pairDoc struct {
	id    string
	words []wordCount
}

// scopePairs calls found for every two docs of one scope whose cosine, over the words not common in the scope, is
// learnPairMin or more and of which the first is
// among the first left ones (docs are in order of recency), i < j. idf is by word number.
func scopePairs(docs []pairDoc, left int, idf []float64, found func(i, j int, score float64)) {
	df := make([]int32, len(idf))
	for _, d := range docs {
		for _, w := range d.words {
			df[w.number]++
		}
	}
	common := int32(max(learnCommonFloor, int(learnCommonShare*float64(len(docs)))))
	type term struct {
		word   int32
		weight float64
	}
	type posting struct {
		doc    int
		weight float64
	}
	vectors := make([][]term, len(docs))
	postings := make([][]posting, len(idf))
	for i, d := range docs {
		var v []term
		length := 0.0
		for _, w := range d.words {
			if idf[w.number] <= 0 {
				continue
			}
			x := idf[w.number] * (1 + math.Log(float64(w.count)))
			v = append(v, term{w.number, x})
			length += x * x
		}
		rare := v[:0]
		for _, t := range v {
			t.weight /= math.Sqrt(length)
			if df[t.word] <= common {
				rare = append(rare, t)
				postings[t.word] = append(postings[t.word], posting{i, t.weight})
			}
		}
		vectors[i] = rare
	}
	dots := make([]float64, len(docs))
	var touched []int
	before := make([]int, len(idf)) // 낱말마다 목록에서 지금 기억보다 앞선 수
	for i := range min(left, len(docs)) {
		for _, t := range vectors[i] {
			before[t.word]++
			for _, p := range postings[t.word][before[t.word]:] {
				if dots[p.doc] == 0 {
					touched = append(touched, p.doc)
				}
				dots[p.doc] += t.weight * p.weight
			}
		}
		for _, j := range touched {
			if dots[j] >= learnPairMin {
				found(i, j, dots[j])
			}
			dots[j] = 0
		}
		touched = touched[:0]
	}
}

// scoredPair is a candidate pair: the two ids, the smaller first, and the score as the material has it.
type scoredPair struct {
	a, b  string
	score float64
}

func compareScored(x, y scoredPair) int {
	return cmp.Or(cmp.Compare(y.score, x.score), strings.Compare(x.a, y.a), strings.Compare(x.b, y.b))
}

// bestPairs keeps the learnDuplicateLimit best candidates of the scopes it is given: the same ones, in the same order,
// as sorting every candidate would give. The pair search's memory follows the number of memories, not of pairs: alike
// memories make pairs by the million.
type bestPairs struct {
	// excluded says whether a pair is no candidate whatever its score. It is asked only about pairs that would get
	// among the best.
	excluded func(a, b string) bool
	list     []scoredPair // 가장 나은 것부터
}

func (t *bestPairs) scope(docs []pairDoc, left int, idf []float64) {
	scopePairs(docs, left, idf, func(i, j int, score float64) {
		// 셋째 자리까지만 낸다. 기록에서 다시 만든 쪽이 같은 차례가 되게 차례도 이 값으로 정한다.
		p := scoredPair{docs[i].id, docs[j].id, min(1, math.Round(score*1000)/1000)}
		p.a, p.b = pair(p.a, p.b)
		full := len(t.list) == learnDuplicateLimit
		// 열째보다 못한 짝은 이었는지도 보였는지도 볼 것 없이 버린다. 반올림한 점수와 id로 정렬할 때와 똑같이 견준다.
		if full && compareScored(p, t.list[learnDuplicateLimit-1]) >= 0 || t.excluded(p.a, p.b) {
			return
		}
		at, _ := slices.BinarySearchFunc(t.list, p, compareScored)
		if full {
			t.list = t.list[:learnDuplicateLimit-1]
		}
		t.list = slices.Insert(t.list, at, p)
	})
}

type shownMark struct {
	mark string
	at   int64
}

// learnShownConfirmed are the confirmed rows, by key.
func learnShownConfirmed(q querier) (map[string]shownMark, error) {
	rows, err := q.Query(`SELECT key, mark, at FROM learn_shown WHERE at>0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]shownMark{}
	for rows.Next() {
		var key string
		var m shownMark
		if err := rows.Scan(&key, &m.mark, &m.at); err != nil {
			return nil, err
		}
		out[key] = m
	}
	return out, rows.Err()
}

func pairShownKey(a, b string) string {
	a, b = pair(a, b)
	return learnShownPair + a + learnShownSplit + b
}

// pairVersions is the part of a pair's mark that says which versions of its two memories were shown.
func pairVersions(a, b Memory) string {
	if b.ID < a.ID {
		a, b = b, a
	}
	return strconv.Itoa(a.Version) + "," + strconv.Itoa(b.Version)
}

func compareDuplicates(x, y LearnDuplicate) int {
	return compareScored(scoredPair{x.A.ID, x.B.ID, x.Score}, scoredPair{y.A.ID, y.B.ID, y.Score})
}

// duplicateOf is the pair as the material has it, the smaller id first.
func duplicateOf(a, b Memory, score float64) LearnDuplicate {
	if b.ID < a.ID {
		a, b = b, a
	}
	return LearnDuplicate{A: briefOf(a), B: briefOf(b), Score: score}
}

// learnPairs are the duplicate candidates of the current memories: the most alike pairs of one scope that are not
// linked and were not shown as they are now.
func (s *Store) learnPairs() ([]LearnDuplicate, error) {
	// 쓰기 잠금 없이 읽는다(store.go readFind와 같다). 저장소의 연결은 하나라 읽자마자 닫고 견주기는 그 뒤에 한다.
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	read, err := s.words.read(tx)
	if err != nil {
		return nil, err
	}
	live, err := listTx(tx, []string{StateCurrent})
	if err != nil {
		return nil, err
	}
	shown, err := learnShownConfirmed(tx)
	if err != nil {
		return nil, err
	}
	linked, err := liveLinkPairs(tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Rollback(); err != nil {
		return nil, err
	}

	docs, idf := s.words.weighed(read)
	// live는 최근에 바뀐 것부터라, 범위별로 나눠도 왼쪽(최근 learnPairLeft건)은 앞부분이다.
	scopes := map[string][]pairDoc{}
	lefts := map[string]int{}
	byID := make(map[string]Memory, len(live))
	for i, m := range live {
		byID[m.ID] = m
		d := docs[m.ID]
		if d == nil {
			continue
		}
		scopes[m.Scope] = append(scopes[m.Scope], pairDoc{m.ID, d.words})
		if i < learnPairLeft {
			lefts[m.Scope]++
		}
	}
	best := bestPairs{excluded: func(x, y string) bool {
		a, b := byID[x], byID[y]
		key := pairShownKey(x, y)
		if linked[key] || a.SupersededBy == b.ID || b.SupersededBy == a.ID {
			return true
		}
		m, ok := shown[key]
		return ok && strings.HasPrefix(m.mark, pairVersions(a, b)+" ")
	}}
	for scope, list := range scopes {
		best.scope(list, lefts[scope], idf)
	}
	var out []LearnDuplicate
	for _, p := range best.list {
		out = append(out, duplicateOf(byID[p.a], byID[p.b], p.score))
	}
	return out, nil
}

// liveLinkPairs are the pair keys of the memories linked now.
func liveLinkPairs(q querier) (map[string]bool, error) {
	rows, err := q.Query(`SELECT a, b FROM memory_links WHERE removed_at=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out[pairShownKey(a, b)] = true
	}
	return out, rows.Err()
}

// learnTopicless are the current memories without a topic (journals aside) a run is shown: those never shown first,
// the most recently changed of them first, then those shown longest ago.
func (s *Store) learnTopicless() ([]LearnBrief, error) {
	live, err := s.list([]string{StateCurrent})
	if err != nil {
		return nil, err
	}
	shown, err := learnShownConfirmed(s.db)
	if err != nil {
		return nil, err
	}
	bare := slices.DeleteFunc(live, func(m Memory) bool { return m.Topic != "" || m.Kind == KindJournal })
	slices.SortStableFunc(bare, func(x, y Memory) int { // live가 이미 최근에 바뀐 차례다
		return cmp.Compare(shown[learnShownBare+x.ID].at, shown[learnShownBare+y.ID].at)
	})
	var out []LearnBrief
	for _, m := range bare[:min(len(bare), learnTopiclessLimit)] {
		out = append(out, briefOf(m))
	}
	return out, nil
}

// learnLists makes the two lists of a new page 1. A list that cannot be made is left out, and failed says so: the
// cleanup goes on with its sessions.
func (s *Store) learnLists() (dups []LearnDuplicate, topicless []LearnBrief, failed bool) {
	dups, err := s.learnPairs()
	if err != nil {
		dups, failed = nil, true
	}
	if topicless, err = s.learnTopicless(); err != nil {
		topicless, failed = nil, true
	}
	return dups, topicless, failed
}

// recordLearnShownTx records the lists page 1 of run has, and whether one could not be made. Only memories that are
// still there are recorded, so a memory forgotten while the page was made leaves no trace.
func recordLearnShownTx(tx *sql.Tx, runID string, dups []LearnDuplicate, topicless []LearnBrief, failed bool) error {
	for _, d := range dups {
		var va, vb int
		err := tx.QueryRow(`SELECT a.version, b.version FROM memories a, memories b WHERE a.id=? AND b.id=?`, d.A.ID, d.B.ID).Scan(&va, &vb)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		mark := pairVersions(Memory{ID: d.A.ID, Version: va}, Memory{ID: d.B.ID, Version: vb}) + " " + strconv.FormatFloat(d.Score, 'f', -1, 64)
		// 짝을 다시 보이는 것은 확정한 버전과 달라졌을 때뿐이라 앞의 확정(at)은 버린다.
		if _, err := tx.Exec(`INSERT INTO learn_shown(key, mark, run_id) VALUES(?,?,?)
			ON CONFLICT(key) DO UPDATE SET mark=excluded.mark, run_id=excluded.run_id, at=0`, pairShownKey(d.A.ID, d.B.ID), mark, runID); err != nil {
			return err
		}
	}
	for i, b := range topicless {
		// 차례를 정하는 앞의 확정(at)은 남긴다.
		if _, err := tx.Exec(`INSERT INTO learn_shown(key, mark, run_id) SELECT ?,?,? FROM memories WHERE id=?
			ON CONFLICT(key) DO UPDATE SET mark=excluded.mark, run_id=excluded.run_id`, learnShownBare+b.ID, strconv.Itoa(i), runID, b.ID); err != nil {
			return err
		}
	}
	if !failed {
		return nil
	}
	_, err := tx.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountPairErrors+`', 1) WHERE id=?`, runID)
	return err
}

// learnListsShown are the lists run's page 1 recorded, of the memories that are still current.
func (s *Store) learnListsShown(runID string) ([]LearnDuplicate, []LearnBrief, error) {
	rows, err := s.db.Query(`SELECT key, mark FROM learn_shown WHERE run_id=?`, runID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type shownPair struct {
		a, b  string
		score float64
	}
	type shownBare struct {
		id    string
		order int
	}
	var pairs []shownPair
	var bare []shownBare
	var ids []string
	for rows.Next() {
		var key, mark string
		if err := rows.Scan(&key, &mark); err != nil {
			return nil, nil, err
		}
		if rest, ok := strings.CutPrefix(key, learnShownPair); ok {
			a, b, _ := strings.Cut(rest, learnShownSplit)
			_, sc, _ := strings.Cut(mark, " ")
			score, _ := strconv.ParseFloat(sc, 64)
			pairs, ids = append(pairs, shownPair{a, b, score}), append(ids, a, b)
		} else if id, ok := strings.CutPrefix(key, learnShownBare); ok {
			order, _ := strconv.Atoi(mark)
			bare, ids = append(bare, shownBare{id, order}), append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	list, err := memoriesTx(s.db, ids, []string{StateCurrent})
	if err != nil {
		return nil, nil, err
	}
	byID := map[string]Memory{}
	for _, m := range list {
		byID[m.ID] = m
	}
	var dups []LearnDuplicate
	for _, p := range pairs {
		a, aok := byID[p.a]
		b, bok := byID[p.b]
		if aok && bok {
			dups = append(dups, duplicateOf(a, b, p.score))
		}
	}
	slices.SortFunc(dups, compareDuplicates)
	slices.SortFunc(bare, func(x, y shownBare) int { return cmp.Compare(x.order, y.order) })
	var topicless []LearnBrief
	for _, t := range bare {
		if m, ok := byID[t.id]; ok {
			topicless = append(topicless, briefOf(m))
		}
	}
	return dups, topicless, nil
}

// confirmLearnShownTx makes what run showed shown, at now, and drops the rows that say nothing any more: those a run
// that never finished left, and those of memories that are not current. It is called by the transaction that finishes
// the run.
func confirmLearnShownTx(tx *sql.Tx, runID string, now int64) error {
	if _, err := tx.Exec(`UPDATE learn_shown SET at=?, run_id='' WHERE run_id=?`, now, runID); err != nil {
		return err
	}
	// 살아 있는 정리는 하나뿐이라, 남은 at=0 줄은 끝내지 않은 정리의 것이다.
	_, err := tx.Exec(`WITH cur(id) AS (SELECT id FROM memories WHERE state=?)
		DELETE FROM learn_shown WHERE at=0
		OR (substr(key,1,2)='`+learnShownBare+`' AND substr(key,3) NOT IN cur)
		OR (substr(key,1,2)='`+learnShownPair+`' AND (substr(key,3,instr(key,char(31))-3) NOT IN cur OR substr(key,instr(key,char(31))+1) NOT IN cur))`, StateCurrent)
	return err
}

// forgetShownTx deletes the rows that name one of ids.
func forgetShownTx(tx *sql.Tx, ids []string) error {
	for _, id := range ids {
		// 끝에 구분 글자를 붙이면 id는 늘 「:」나 구분 글자와 구분 글자 사이에 있다.
		if _, err := tx.Exec(`DELETE FROM learn_shown WHERE instr(key||char(31), ':'||?1||char(31))>0
			OR instr(key||char(31), char(31)||?1||char(31))>0`, id); err != nil {
			return err
		}
	}
	return nil
}
