package memory

import (
	"math"
	"strings"
	"unicode/utf8"
)

// 찾기 점수.
//
// FTS5 색인은 후보를 찾는 데만 쓴다. 점수는 Go가 후보 전체(색인된 기억과 훑은 늦은 기억)에 같은 함수로 매긴다.
// FTS5의 bm25()는 쓰지 않는다: IDF 바닥(1e-6) 때문에 기억이 한두 건이면 모든 점수가 한 값으로 무너지고,
// 결과 안에서 최소·최대로 맞추면 1건은 늘 1, 2건은 1과 0이 된다.
//
// 질의 토큰 t마다 기억 d의 일치 q(t,d)는 BM25F 꼴이다: 칸마다 맞은 수를 그 칸의 길이로 나눠 무게를 곱해 더한 뒤
// 포화시킨다.
//
//	x = Σ_칸 w(칸) × tf(t,칸) ÷ (1 − b(칸) + b(칸) × len(칸) ÷ ref(칸)) + aliasWeight × 같음(t)
//	sat(x) = min(1, x ÷ (k1 + x) × (k1 + w(제목)) ÷ w(제목))
//	q(t,d) = max(sat(x), prefixMatch × sat(x′))
//	x′ = x의 각 칸에서 접두로만 맞는 토큰(라틴 낱말과 한 글자)이 있는 칸의 tf에 1을 더하고, aliasWeight × 접두(t)를 더한 값
//	tf = 같은 토큰의 수. 같음(t)·접두(t)는 별칭 토큰 가운데 같은 토큰·접두로 맞는 토큰이 하나라도 있으면 1, 없으면 0이다
//	len = 그 칸의 색인 토큰 수(주제·태그 칸은 별칭 토큰을 빼고 센다), k1 = 1.2
//	칸      w     b     ref
//	제목    3     0.3   20
//	주제·태그 2   0.3   8
//	본문    0.75  0.75  150
//	별칭    0.5   —     —   (aliasWeight)
//
// 별칭은 주제·태그와 같은 색인 칸에 있지만 따로 센다. 새 기억에는 별칭이 여럿 붙으므로, 태그처럼 세면 별칭 없는 기억이
// 밀린다. 그래서 무게가 낮고, 같은 낱말이 여러 별칭에 있어도 한 번이며, 별칭의 길이는 보지 않는다(이름을 더 준 기억이
// 이미 있던 이름에서 낮아지지 않게). 맞은 몫 m은 별칭도 다른 칸과 같다.
//
// 길이를 보는 것은 긴 글이 낱말을 우연히 담기 때문이다. 길이를 보지 않던 때에는 본문에 한 번 나온 낱말이 제목의 91%를
// 받아, 1만 자짜리 기억이 거의 모든 질의에 맞았고 기억이 많아지면 정답이 긴 기억에 밀렸다. 기준 길이 ref는 저장소의
// 평균 길이가 아니라 상수다: 평균을 쓰면 무관한 기억이 늘 때마다 같은 기억의 점수가 흔들린다. q는 제목에 기준 길이로
// 한 번 나오면 1이 된다. 그보다 짧은 칸은 더 받지만 1에서 잘린다. 접두 일치의 절반은 포화 뒤에 곱한다: 앞에서
// 곱하면 짧은 칸에서 포화에 묻혀 사라진다.
//
// 질의 토큰의 무게는 BM25의 음수 없는 IDF 꼴로, d 자신은 세지 않는다(leave-one-out). 그래야 기억이 1건일 때도 「다른 기억
// 대비 얼마나 드문가」가 정의되고, 무관한 기억이 늘어도 같은 기억의 점수가 흔들리지 않는다.
//
//	N′ = (기억 수 − 1) + idfPrior,  n′ = (t에 맞는 기억 수) − [d가 t에 맞음]
//	idf(t,d) = ln(1 + (N′ − n′ + 0.5) / (n′ + 0.5))  (n′ ≤ N′라 음수가 되지 않는다)
//
// 점수는 이상적인 기억(모든 질의 토큰이 제목에 그대로 있는 기억, q = 1)의 점수로 나눈 0~1 값이다. 회상(FindInput
// SkipUnknownTokens)은 어느 기억에도 없는 토큰(후보 가운데 맞는 기억 0)을 합에서 뺀다(설계 보완, 계획 1-6 b6): 모든 기억에서 q = 0이고 무게가 같아 어느 기억인지는
// 가르지 못하고, 제품 이름·말꼬리처럼 저장소에 없는 낱말이 섞인 질의의 점수만 일률적으로 깎는다. 그래서 점수는 「저장소에
// 있는 질의 낱말 가운데 얼마나 맞나」이고, 주제 밖 질의도 높게 나올 수 있다(회상은 맞은 비율 문턱이 함께 막는다).
// memory_find는 빼지 않는다: 찾기 점수는 순위용이라 상대값만 뜻이 있고, 회상 점수는 문을 여닫는 값이라 절대값이 뜻이 있다.
// memory_find에서 빼면 기억이 몇 건뿐일 때 점수가 기억 수에 흔들리고, 낱말 하나 겹친 무관한 기억이 높아진다(rank_test).
// 회상에서 빼면 점수 문턱이 넓은 구간(0.2~0.35)에서 같은 결과를 내고, 실제 문은 맞은 비율·맞은 낱말 수·상대 문턱이 연다.
//
//	score(d) = Σ_t idf(t,d) × q(t,d) / Σ_t idf(t,d)
//
// 낱말 하나만 겹치면 그 토큰의 무게 몫만 받는다. 기억이 많아 흔한 토큰은 idf가 작아 몫이 줄어든다. 본문에만 있는 낱말은
// 본문이 길수록 몫이 작다(기준 길이에서 한 번 q ≈ 0.54).

// 이 상수나 fieldParams를 바꾸면 ScoreRule(meaning.go)을 올린다.
const (
	// findTokenLimit은 질의 토큰 상한이다(넘는 뒤 어절은 버린다). OR 토큰 수백 개면 FTS가 느려진다.
	findTokenLimit = 60
	// prefixMatch는 접두로만 맞은 토큰(deploy → deployment)의 몫이다: 같은 토큰 한 번의 절반.
	prefixMatch = 0.5
	// idfPrior는 IDF에 더하는 가상 기억 수다. 기억이 몇 건뿐일 때 「다른 기억 하나에 있다」만으로 토큰이
	// 흔한 낱말처럼 취급되지 않게 한다. 기억이 많아지면 영향이 사라진다.
	idfPrior = 10
	// bm25K1 is how fast repeated mentions of a token stop adding to q.
	bm25K1 = 1.2
	// aliasWeight is what a token found in the aliases adds to x, on the scale of fieldParams (see above).
	aliasWeight = 0.5
)

// fieldParam is how one field (title, topic and tags, body) counts in q (see above).
type fieldParam struct {
	weight float64 // w
	b      float64 // how much the length of the field takes from a mention, 0 (nothing) to 1
	ref    float64 // the field length in index tokens at which a mention counts as its weight
}

// fieldParams are the parameters of the title, the topic and tags, and the body, in the order of fieldTokens.
var fieldParams = [3]fieldParam{{3, 0.3, 20}, {2, 0.3, 8}, {0.75, 0.75, 150}}

// queryToken은 점수용 질의 토큰이다. prefix면 그 글로 시작하는 토큰에도 낮게 맞는다.
type queryToken struct {
	text   string
	prefix bool
}

// scoreTokens는 질의를 점수용 토큰으로 바꾼다(중복 없음, 상한 findTokenLimit).
func scoreTokens(q string) []queryToken {
	toks := queryTokens(q, findTokenLimit)
	out := make([]queryToken, len(toks))
	for i, t := range toks {
		out[i] = queryToken{t, prefixable(t)}
	}
	return out
}

// prefixable은 접두로도 잡는 토큰인지다: 라틴·숫자 낱말과 한 글자. 한·중·일 바이그램은 그대로만 맞는다.
func prefixable(t string) bool {
	r, _ := utf8.DecodeRuneInString(t)
	return kindOf(r) == kindOther || utf8.RuneCountInString(t) == 1
}

// candidateMatch는 후보를 찾는 FTS5 MATCH 글이다. 토큰 하나라도 맞는 기억이 모두 후보다. 어절의 바이그램을
// 구로 묶지 않는다: 「배포」로 저장하고 「배포를」로 찾을 때 「포를」이 없어도 후보가 돼야 한다.
func candidateMatch(qs []queryToken) string {
	parts := make([]string, len(qs))
	for i, t := range qs {
		parts[i] = quoteFTS(t.text)
		if t.prefix {
			parts[i] += "*"
		}
	}
	return strings.Join(parts, " OR ")
}

// fieldTokens는 기억의 칸별 색인 토큰이다.
type fieldTokens struct {
	toks [3][]string // 제목, 주제·태그·별칭, 본문
	// aliases is how many tokens at the end of the second field are the aliases'. They are no part of that field
	// in q: a token among them counts once, at aliasWeight, and they do not count in the length of the field, so
	// a memory given more names does not rank lower for the names it already had.
	aliases int
}

// tokensOf는 기억 글을 색인과 같은 가공으로 칸별 토큰으로 만든다.
func tokensOf(title, topic, tags, aliases, body string) fieldTokens {
	ti, ke, bo := indexFields(title, topic, tags, aliases, body)
	return splitFields(ti, ke, bo, aliases)
}

// splitFields are the field tokens of the three index texts of a memory and its aliases column.
func splitFields(title, keys, body, aliases string) fieldTokens {
	f := fieldTokens{toks: [3][]string{strings.Fields(title), strings.Fields(keys), strings.Fields(body)}}
	if a := parseAliases(aliases); len(a) > 0 {
		f.aliases = len(indexTokens(strings.Join(a, " ")))
	}
	return f
}

// length is the length of field k in index tokens.
func (f fieldTokens) length(k int) float64 {
	if k == 1 {
		return float64(len(f.toks[k]) - f.aliases)
	}
	return float64(len(f.toks[k]))
}

// saturate is q of a weighted, length-normalized mention count x.
func saturate(x float64) float64 {
	title := fieldParams[0].weight
	return math.Min(1, x/(bm25K1+x)*(bm25K1+title)/title)
}

// matches는 질의 토큰마다 q(t,d)와 맞음 m(t,d)를 센다: m은 어느 칸이든 같은 토큰이 있으면 1, 접두로만 맞으면
// prefixMatch, 없으면 0이고 길이를 보지 않는다. 하나도 맞지 않으면 hit가 false다. 칸마다 토큰을 한 번만 훑는다.
func (r *ranker) matches(f fieldTokens) (q, m []float64, hit bool) {
	n := len(r.qs)
	clear(r.count)
	clear(r.begins)
	clear(r.alias)
	// 둘째 칸의 끝이 별칭 토큰이다(indexFields). 색인 글이 깨져 그보다 짧아도 넘어가지 않는다.
	keys := f.toks[1]
	own := max(len(keys)-f.aliases, 0)
	for _, x := range keys[own:] {
		if i, ok := r.index[x]; ok {
			r.alias[i].same = true
		}
		for _, i := range r.prefixes {
			if t := r.qs[i].text; len(x) > len(t) && strings.HasPrefix(x, t) {
				r.alias[i].begins = true
			}
		}
	}
	for k, toks := range [3][]string{f.toks[0], keys[:own], f.toks[2]} {
		for _, x := range toks {
			if i, ok := r.index[x]; ok {
				r.count[i][k]++
			}
			for _, i := range r.prefixes {
				if t := r.qs[i].text; len(x) > len(t) && strings.HasPrefix(x, t) {
					r.begins[i][k] = true
				}
			}
		}
	}
	for i := range n {
		exact, all := 0.0, 0.0
		same := false
		for k, p := range fieldParams {
			c, begins := r.count[i][k], r.begins[i][k]
			if c == 0 && !begins {
				continue
			}
			w := p.weight / (1 - p.b + p.b*f.length(k)/p.ref)
			exact += w * float64(c)
			if begins { // 접두 일치는 칸마다 한 번으로 센다
				c++
			}
			all += w * float64(c)
			same = same || r.count[i][k] > 0
		}
		if a := r.alias[i]; a.same {
			exact += aliasWeight
			all += aliasWeight
			same = true
		}
		if r.alias[i].begins {
			all += aliasWeight
		}
		if all == 0 {
			continue
		}
		if q == nil {
			both := make([]float64, 2*n)
			q, m, hit = both[:n:n], both[n:], true
		}
		q[i] = math.Max(saturate(exact), prefixMatch*saturate(all))
		m[i] = prefixMatch
		if same {
			m[i] = 1
		}
	}
	return q, m, hit
}

// ranker는 한 질의의 후보와 그 통계(기억 수, 토큰마다 맞는 기억 수)다.
type ranker struct {
	// skipUnknown leaves the query tokens no memory has out of the score (FindInput.SkipUnknownTokens).
	skipUnknown bool
	qs          []queryToken
	total       int
	df          []int
	docs        map[string]docMatch
	index       map[string]int // query token text to its place in qs
	prefixes    []int          // the places of the prefix tokens
	count       [][3]int       // scratch of matches: mentions per token and field
	begins      [][3]bool      // scratch of matches: a longer token starts with the query token
	alias       []aliasHit     // scratch of matches: how the alias tokens have the query token
}

// aliasHit says whether an alias token is the query token, and whether a longer one starts with it.
type aliasHit struct{ same, begins bool }

// docMatch is q(t,d) and m(t,d) of one memory, per query token (see matches).
type docMatch struct{ q, m []float64 }

func newRanker(qs []queryToken) *ranker {
	r := &ranker{qs: qs, df: make([]int, len(qs)), docs: map[string]docMatch{}, index: make(map[string]int, len(qs)),
		count: make([][3]int, len(qs)), begins: make([][3]bool, len(qs)), alias: make([]aliasHit, len(qs))}
	for i, t := range qs {
		r.index[t.text] = i
		if t.prefix {
			r.prefixes = append(r.prefixes, i)
		}
	}
	return r
}

// add는 기억 하나를 본다. 한 토큰도 맞지 않으면 후보가 아니다. 같은 기억은 한 번만 센다.
func (r *ranker) add(id string, f fieldTokens) {
	if _, ok := r.docs[id]; ok {
		return
	}
	q, m, ok := r.matches(f)
	if !ok {
		return
	}
	r.docs[id] = docMatch{q, m}
	for i, x := range q {
		if x > 0 {
			r.df[i]++
		}
	}
}

// replace is add for a memory whose names changed: what it counted before is taken out first.
func (r *ranker) replace(id string, f fieldTokens) {
	for i, x := range r.docs[id].q {
		if x > 0 {
			r.df[i]--
		}
	}
	delete(r.docs, id)
	r.add(id, f)
}

// score는 후보 하나의 0~1 점수다. v는 그 후보의 q(점수) 또는 m(맞은 몫)이다.
func (r *ranker) score(v []float64) float64 {
	total := max(r.total, len(r.docs))
	others := float64(total-1) + idfPrior
	var num, den float64
	for i, q := range v {
		n := r.df[i]
		if n == 0 && r.skipUnknown { // 어느 기억에도 없는 토큰: 모든 기억에 같은 몫이라 어느 기억인지 가르지 못한다
			continue
		}
		if q > 0 {
			n--
		}
		idf := math.Log(1 + (others-float64(n)+0.5)/(float64(n)+0.5))
		num += idf * q
		den += idf
	}
	if den <= 0 {
		return 0
	}
	return math.Min(1, num/den)
}

// scores는 후보마다 점수다.
func (r *ranker) scores() map[string]float64 {
	out := make(map[string]float64, len(r.docs))
	for id, d := range r.docs {
		out[id] = r.score(d.q)
	}
	return out
}

// shares is the matched share of every candidate: Σ idf × m / Σ idf, the score with lengths, fields and repeats
// left out.
func (r *ranker) shares() map[string]float64 {
	out := make(map[string]float64, len(r.docs))
	for id, d := range r.docs {
		out[id] = r.score(d.m)
	}
	return out
}

// scoreStep is the width of the score steps the ranks compare (ScoreBin): a smaller difference does not decide
// an order alone.
const scoreStep = 0.05

// ScoreBin is the step of width scoreStep a score (0~1, or a score with a margin added) falls in, higher for a
// higher score. The ranks of a find and of the recalls order by it before the other things they look at, and by
// the score itself only after those.
func ScoreBin(score float64) int { return int(math.Floor(score/scoreStep + 1e-9)) }

// ftsCandidatesSQL은 색인이 지금 글과 맞는 후보다. 늦은 기억(표시가 있거나 색인 글이 낡은 기억)은 빼고 따로 훑는다.
// MATCH가 바깥 고리이고 나머지는 rowid·기본 키로 찾으므로 후보 수에 비례한다.
const ftsCandidatesSQL = `SELECT i.memory_id, f.title, f.keys, f.body, m.aliases,
	m.state, m.superseded_by FROM memory_fts f
	JOIN memory_index i ON i.rowid = f.rowid JOIN memories m ON m.id = i.memory_id
	WHERE memory_fts MATCH ? AND i.indexed_at = CAST(m.updated_at AS TEXT)
	AND NOT EXISTS (SELECT 1 FROM memory_index_late l WHERE l.memory_id = i.memory_id)`

// lateScanSQL은 늦은 표시가 있는 기억의 지금 글이다(CROSS JOIN: 표시가 바깥 고리라 늦은 줄 수에 비례한다).
const lateScanSQL = `SELECT m.id, m.title, m.topic, m.tags, m.aliases, m.body,
	m.state, m.superseded_by FROM memory_index_late l CROSS JOIN memories m ON m.id = l.memory_id`

// staleScanSQL은 전체 검사(staleSQL)가 늦다고 본 기억의 지금 글이다: 색인 줄 수가 어긋날 때(index.go 개수 비교 보호
// 장치)만 쓴다. 표시가 있는 기억을 포함하고, ftsCandidatesSQL의 후보(색인 줄·FTS 줄이 있고 글이 맞고 표시가 없음)와
// 겹치지 않는다. 기억 전부를 읽는다.
const staleScanSQL = `SELECT id, title, topic, tags, aliases, body, state, superseded_by FROM memories WHERE id IN (` + staleSQL + `)`

// queryScores는 질의 토큰이 닿는 모든 기억(상태·범위와 무관)의 점수다. 후보는 FTS 색인과, 늦은 표시가 있는 기억을
// 지금 글로 훑은 것을 합친다. 색인 줄 수가 어긋나면(표시 없이 깨진 색인) 늦은 표시 대신 전체 검사의 늦은 줄을 훑는다.
// 색인 표나 표시 표가 없는 DB(판 4 사본이나 표시 전 판 5 사본으로 복구한 직후)는 모두 훑는다. q의 한 읽기
// 트랜잭션에서 읽기만 한다. h가 있으면 후보에 걸린 대체된 기억의 맞는 별칭을 사슬 끝의 현재값에 이어 세고, 이어 준 별칭을
// h.got에 둔다(inherited_aliases.go). nil이면 잇지 않는다. step은 첫 읽기 뒤에 부른다(시험용, nil이면 없음).
func queryScores(q querier, qs []queryToken, h *inheritance, skipUnknown bool, step func()) (map[string]float64, error) {
	r, err := queryRanker(q, qs, h, skipUnknown, step)
	if err != nil {
		return nil, err
	}
	return r.scores(), nil
}

// queryRanker is queryScores before the scores are worked out, so the counts of another store can be added first.
func queryRanker(q querier, qs []queryToken, h *inheritance, skipUnknown bool, step func()) (*ranker, error) {
	r := newRanker(qs)
	r.skipUnknown = skipUnknown
	var donors []donor
	// add counts a row and keeps it as a donor when it was replaced and the query reaches an alias of it.
	add := func(id string, f fieldTokens, state, by, aliases string) {
		r.add(id, f)
		if h != nil && isDonor(state, by, aliases) {
			if a := r.reached(parseAliases(aliases)); len(a) > 0 {
				donors = append(donors, donor{id, by, a})
			}
		}
	}
	scan := lateScanSQL
	// 줄 수 비교가 기억 수(IDF의 N)도 센다. COUNT(*)는 b-tree 쪽만 걷고 줄을 풀지 않는다. 트리거로 센 값을 두지 않는
	// 것은 INSERT OR REPLACE가 지우기 트리거 없이 줄을 바꿔 값이 어긋날 수 있어서다.
	total, agree, err := indexCounts(q)
	switch {
	case noIndexTable(err):
		scan = `SELECT id, title, topic, tags, aliases, body, state, superseded_by FROM memories`
		if err := q.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&total); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if !agree {
			scan = staleScanSQL
		}
		rows, err := q.Query(ftsCandidatesSQL, candidateMatch(qs))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, ti, ke, bo, al, state, by string
			if err := rows.Scan(&id, &ti, &ke, &bo, &al, &state, &by); err != nil {
				rows.Close()
				return nil, err
			}
			add(id, splitFields(ti, ke, bo, al), state, by, al)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	r.total = total
	if step != nil {
		step()
	}
	rows, err := q.Query(scan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, topic, tags, aliases, body, state, by string
		if err := rows.Scan(&id, &title, &topic, &tags, &aliases, &body, &state, &by); err != nil {
			return nil, err
		}
		add(id, tokensOf(title, topic, tags, aliases, body), state, by, aliases)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(donors) > 0 {
		if err := r.inherit(q, donors, h); err != nil {
			return nil, err
		}
	}
	return r, nil
}
