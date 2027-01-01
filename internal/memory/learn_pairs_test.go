package memory

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// pairCorpus saves memories of their own scope about other things, so that the words two memories share are rare in the
// DB, as they are in a real one.
func pairCorpus(t *testing.T, s *Store) {
	t.Helper()
	for i := range 10 {
		in := aiLearns(KindLesson, fmt.Sprintf("채움%d번 항목%d번 내용%d번", i, i, i), fmt.Sprintf("filler-%d", i))
		in.Scope = "product:filler"
		mustSave(t, s, in)
	}
}

// pairMemory saves a lesson with a topic of its own.
func pairMemory(t *testing.T, s *Store, scope, title, topic string) Memory {
	t.Helper()
	in := aiLearns(KindLesson, title, topic)
	in.Scope = scope
	m, _ := mustSave(t, s, in)
	return m
}

// nextCleanup takes the lock of the next day's cleanup and its first page.
func nextCleanup(t *testing.T, s *Store, c *clock) (LearnTicket, LearnMaterial) {
	t.Helper()
	c.t = c.t.Add(LearnRunTTL + LearnInterval + time.Hour)
	tk := acquired(t, s)
	return tk, mustMaterial(t, s, tk, LearnOptions{})
}

func pairKeys(m LearnMaterial) []string {
	var out []string
	for _, d := range m.Duplicates {
		ids := []string{d.A.ID, d.B.ID}
		slices.Sort(ids)
		out = append(out, ids[0]+"+"+ids[1])
	}
	return out
}

func pairOf(a, b Memory) string {
	ids := []string{a.ID, b.ID}
	slices.Sort(ids)
	return ids[0] + "+" + ids[1]
}

func topiclessIDs(m LearnMaterial) []string {
	var out []string
	for _, b := range m.Topicless {
		out = append(out, b.ID)
	}
	return out
}

const (
	pairTitleA = "배포 전에는 드라이런을 먼저 돌린다"
	pairTitleB = "배포 전에 드라이런을 꼭 돌린다"
)

func TestLearnPairs_보인_짝은_완료하면_둘_중_하나가_바뀔_때까지_다시_나오지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	pairCorpus(t, s)
	a := pairMemory(t, s, ScopeGlobal, pairTitleA, "dry-a")
	b := pairMemory(t, s, ScopeGlobal, pairTitleB, "dry-b")
	want := []string{pairOf(a, b)}

	// 끝내지 않은 정리가 보인 것은 보인 것이 아니다.
	_, m := nextCleanup(t, s, c)
	if got := pairKeys(m); !slices.Equal(got, want) {
		t.Fatalf("first run %v", got)
	}
	tk, m := nextCleanup(t, s, c)
	if got := pairKeys(m); !slices.Equal(got, want) {
		t.Fatalf("after an abandoned run %v", got)
	}
	mustDone(t, s, tk)

	tk, m = nextCleanup(t, s, c)
	if got := pairKeys(m); len(got) != 0 {
		t.Fatalf("shown and confirmed pair came back %v", got)
	}
	mustDone(t, s, tk)

	title := pairTitleB + " 늘"
	if _, err := s.Update(UpdateInput{ID: b.ID, Title: &title}); err != nil {
		t.Fatal(err)
	}
	// 바뀌어 다시 보인 것을 끝내지 않으면 또 나온다: 앞 버전을 확정한 것이 새 버전을 가리지 않는다.
	_, m = nextCleanup(t, s, c)
	if got := pairKeys(m); !slices.Equal(got, want) {
		t.Fatalf("after an edit %v", got)
	}
	_, m = nextCleanup(t, s, c)
	if got := pairKeys(m); !slices.Equal(got, want) {
		t.Fatalf("after an edit and an abandoned run %v", got)
	}
}

func TestLearnPairs_범위가_다르거나_이었거나_대체했거나_치운_짝은_없다(t *testing.T) {
	s, c := newTestStore(t)
	pairCorpus(t, s)
	pairMemory(t, s, ScopeGlobal, "결제 영수증은 분기마다 보관함에 모은다", "scope-a")
	pairMemory(t, s, "product:shop", "결제 영수증은 분기마다 보관함에 넣는다", "scope-b")
	l1 := pairMemory(t, s, ScopeGlobal, "회의 안건은 전날 저녁에 공유한다", "link-a")
	l2 := pairMemory(t, s, ScopeGlobal, "회의 안건은 전날 오후에 공유한다", "link-b")
	if _, _, err := s.Link(LinkInput{From: l1.ID, To: l2.ID, Origin: LinkOriginUser}); err != nil {
		t.Fatal(err)
	}
	r1 := pairMemory(t, s, ScopeGlobal, "화분 물주기는 월요일 아침에 한다", "sup-a")
	r2 := pairMemory(t, s, ScopeGlobal, "화분 물주기는 월요일 저녁에 한다", "sup-b")
	if _, err := s.Supersede(r1.ID, r2.ID, "새 말"); err != nil {
		t.Fatal(err)
	}
	pairMemory(t, s, ScopeGlobal, "사진 원본은 외장 저장소에 복사한다", "rm-a")
	x := pairMemory(t, s, ScopeGlobal, "사진 원본은 외장 저장소에 옮긴다", "rm-b")
	if _, err := s.SetState(x.ID, StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	_, m := nextCleanup(t, s, c)
	if got := pairKeys(m); len(got) != 0 {
		t.Fatalf("pairs %+v", m.Duplicates)
	}
}

func TestLearnPairs_비슷한_차례로_10짝이고_같은_정리의_1쪽은_같은_목록이다(t *testing.T) {
	s, c := newTestStore(t)
	pairCorpus(t, s)
	for i := range 12 {
		pairMemory(t, s, ScopeGlobal, fmt.Sprintf("가%d 나%d 다%d 라%d 마%d", i, i, i, i, i), fmt.Sprintf("p-%d-a", i))
		extra := strings.Repeat(fmt.Sprintf(" 덧%d", i), 1)
		pairMemory(t, s, ScopeGlobal, fmt.Sprintf("가%d 나%d 다%d 라%d 마%d", i, i, i, i, i)+extra, fmt.Sprintf("p-%d-b", i))
	}
	weakA := pairMemory(t, s, ScopeGlobal, "약한말 하나 둘 셋 넷 다섯 여섯", "weak-a")
	weakB := pairMemory(t, s, ScopeGlobal, "약한말 일곱 여덟 아홉 열 열하나 열둘", "weak-b")
	tk, first := nextCleanup(t, s, c)
	if len(first.Duplicates) != 10 {
		t.Fatalf("%d pairs", len(first.Duplicates))
	}
	for i, d := range first.Duplicates {
		if d.Score < 0.30 || d.Score > 1 {
			t.Fatalf("pair %d score %v", i, d.Score)
		}
		if i > 0 {
			p := first.Duplicates[i-1]
			if p.Score < d.Score || p.Score == d.Score && p.A.ID+p.B.ID >= d.A.ID+d.B.ID {
				t.Fatalf("order at %d: %+v before %+v", i, p, d)
			}
		}
	}
	if slices.Contains(pairKeys(first), pairOf(weakA, weakB)) {
		t.Fatal("a pair under the floor is a candidate")
	}
	// 1쪽과 2쪽 사이에 에이전트가 기억을 고친다: 1쪽을 다시 청해도 같은 목록이다.
	title := "아주 다른 제목"
	if _, err := s.Update(UpdateInput{ID: first.Duplicates[0].A.ID, Title: &title}); err != nil {
		t.Fatal(err)
	}
	again := mustMaterial(t, s, tk, LearnOptions{})
	if !slices.Equal(pairKeys(again), pairKeys(first)) || !slices.Equal(topiclessIDs(again), topiclessIDs(first)) {
		t.Fatalf("page 1 again: %v, first %v", pairKeys(again), pairKeys(first))
	}
	for i := range again.Duplicates {
		if again.Duplicates[i].Score != first.Duplicates[i].Score {
			t.Fatalf("score %v, first %v", again.Duplicates[i].Score, first.Duplicates[i].Score)
		}
	}
}

// bareMemories saves n memories without a topic, one a second.
func bareMemories(t *testing.T, s *Store, c *clock, n int) []string {
	t.Helper()
	var ids []string
	for i := range n {
		c.t = c.t.Add(time.Second)
		m, _ := mustSave(t, s, aiLearns(KindLesson, fmt.Sprintf("갑%d 을%d 병%d", i, i, i), ""))
		if m.Topic != "" {
			t.Fatal("the fixture saved a memory with a topic")
		}
		ids = append(ids, m.ID)
	}
	return ids
}

func TestLearnPairs_주제_없는_기억은_30개씩_안_보인_것부터_그_다음_보인_지_오래된_것부터다(t *testing.T) {
	s, c := newTestStore(t)
	all := bareMemories(t, s, c, 70)
	var runs [][]string
	shown := map[string]bool{}
	for range 3 {
		tk, m := nextCleanup(t, s, c)
		got := topiclessIDs(m)
		if len(got) != 30 {
			t.Fatalf("%d topicless", len(got))
		}
		mustDone(t, s, tk)
		runs = append(runs, got)
		for _, id := range got {
			shown[id] = true
		}
	}
	if len(shown) != len(all) {
		t.Fatalf("three runs showed %d of %d", len(shown), len(all))
	}
	_, m := nextCleanup(t, s, c)
	got := topiclessIDs(m)
	var oldest []string // 1번째 정리에서 보이고 3번째에 다시 나오지 않은 10개
	for _, id := range runs[0] {
		if !slices.Contains(runs[2], id) {
			oldest = append(oldest, id)
		}
	}
	if len(oldest) != 10 || !slices.Equal(got[:10], oldest) {
		t.Fatalf("fourth run starts with %v, want %v", got[:10], oldest)
	}
	for _, id := range got[10:] {
		if !slices.Contains(runs[1], id) {
			t.Fatalf("%s is not of the second run", id)
		}
	}
}

func shownRows(t *testing.T, s *Store, where string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM learn_shown WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLearnPairs_쪽에서_덜어_낸_것은_보인_것으로_적지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	bareMemories(t, s, c, 40)
	c.t = c.t.Add(time.Hour)
	tk := acquired(t, s)
	m, err := s.LearnMaterial(tk.Ticket, LearnOptions{MaxRunes: 4000})
	if err != nil {
		t.Fatal(err)
	}
	n := len(m.Topicless)
	if n == 0 || n >= 30 {
		t.Fatalf("the fixture trimmed to %d", n)
	}
	if got := shownRows(t, s, "1=1"); got != n+len(m.Duplicates) {
		t.Fatalf("%d rows for %d topicless and %d pairs", got, n, len(m.Duplicates))
	}
}

func TestLearnPairs_지운_기억은_보인_기록에_남지_않고_현재가_아닌_것은_완료할_때_버린다(t *testing.T) {
	s, c := newTestStore(t)
	pairCorpus(t, s)
	a := pairMemory(t, s, ScopeGlobal, pairTitleA, "dry-a")
	b := pairMemory(t, s, ScopeGlobal, pairTitleB, "dry-b")
	bare := bareMemories(t, s, c, 3)
	tk, _ := nextCleanup(t, s, c)
	mustDone(t, s, tk)
	const names = `instr(key, ?)>0`
	for _, id := range []string{a.ID, bare[0], bare[1]} {
		if shownRows(t, s, names, id) != 1 {
			t.Fatalf("%s is not recorded", id)
		}
	}
	for _, id := range []string{a.ID, bare[0]} {
		if _, err := s.Forget(ForgetInput{IDs: []string{id}}); err != nil {
			t.Fatal(err)
		}
		if shownRows(t, s, names, id) != 0 {
			t.Fatalf("%s is left after forget", id)
		}
	}
	if shownRows(t, s, names, bare[1]) != 1 || shownRows(t, s, names, b.ID) != 0 {
		t.Fatal("forget took the wrong rows")
	}
	if _, err := s.SetState(bare[1], StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	tk, _ = nextCleanup(t, s, c)
	mustDone(t, s, tk)
	if shownRows(t, s, names, bare[1]) != 0 || shownRows(t, s, names, bare[2]) != 1 {
		t.Fatal("a row of a memory that is not current is left, or a current one's is gone")
	}
}

func TestLearnPairs_짝을_찾다_실패해도_재료는_나오고_오류를_센다(t *testing.T) {
	s, c := newTestStore(t)
	bare := bareMemories(t, s, c, 3)
	c.t = c.t.Add(time.Hour)
	tk := acquired(t, s)
	if _, err := s.DB().Exec(`DROP TABLE memory_links`); err != nil {
		t.Fatal(err)
	}
	m := mustMaterial(t, s, tk, LearnOptions{})
	if len(m.Sessions) == 0 || len(m.Duplicates) != 0 || len(m.Topicless) != len(bare) {
		t.Fatalf("%d sessions %d pairs %d topicless", len(m.Sessions), len(m.Duplicates), len(m.Topicless))
	}
	if got := mustDone(t, s, tk)["pairErrors"]; got != 1 {
		t.Fatalf("pairErrors %d", got)
	}
}

// docsOf are docs whose words are the given numbers, once each.
func docsOf(words ...[]int32) []pairDoc {
	out := make([]pairDoc, len(words))
	for i, ws := range words {
		for _, w := range ws {
			out[i].words = append(out[i].words, wordCount{number: w, count: 1})
		}
	}
	return out
}

func foundPairs(docs []pairDoc, left int) []string {
	idf := make([]float64, 1000)
	for i := range idf {
		idf[i] = 1
	}
	var out []string
	scopePairs(docs, left, idf, func(i, j int, _ float64) { out = append(out, fmt.Sprintf("%d-%d", i, j)) })
	return out
}

func TestScopePairs_범위에서_흔한_낱말은_빼고_작은_범위에서는_남긴다(t *testing.T) {
	// 낱말 0이 n건에 들고, 건마다 제 낱말이 하나 더 있다: 낱말 0만이 겹친다(코사인 0.5).
	shared := func(n, total int) []pairDoc {
		var words [][]int32
		for i := range total {
			if i < n {
				words = append(words, []int32{0, int32(1 + i)})
			} else {
				words = append(words, []int32{int32(1 + i)})
			}
		}
		return docsOf(words...)
	}
	if got := len(foundPairs(shared(learnCommonFloor, 30), 30)); got != learnCommonFloor*(learnCommonFloor-1)/2 {
		t.Fatalf("a word in %d of 30: %d pairs", learnCommonFloor, got)
	}
	if got := foundPairs(shared(learnCommonFloor+1, 30), 30); len(got) != 0 {
		t.Fatalf("a word in %d of 30: %v", learnCommonFloor+1, got)
	}
	if got := len(foundPairs(shared(40, 500), 500)); got != 40*39/2 { // 500건의 10%는 50이다
		t.Fatalf("a word in 40 of 500: %d pairs", got)
	}
	if got := foundPairs(shared(51, 500), 500); len(got) != 0 {
		t.Fatalf("a word in 51 of 500: %d pairs", len(got))
	}
}

func TestScopePairs_왼쪽은_최근_것까지이고_오른쪽은_범위_전부다(t *testing.T) {
	docs := docsOf([]int32{1}, []int32{2}, []int32{1}, []int32{2}, []int32{2})
	if got := foundPairs(docs, 1); !slices.Equal(got, []string{"0-2"}) {
		t.Fatalf("left 1: %v", got)
	}
	if got := foundPairs(docs, 2); !slices.Equal(got, []string{"0-2", "1-3", "1-4"}) {
		t.Fatalf("left 2: %v", got)
	}
}

func TestLearnPairs_짝을_찾는_동안_쓰기_잠금을_쥐지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	pairMemory(t, s, ScopeGlobal, pairTitleA, "dry-a")
	var path string
	if err := s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.DB().Begin() // 다른 프로세스가 쓰는 중
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE meta SET value=value`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.learnPairs(nil, false); err != nil {
		t.Fatalf("pair search waited for the write lock: %v", err)
	}
}

// score는 검색의 낱말 유사도보다 높지 않다: 흔한 낱말도 길이에는 남는다.
func TestScopePairs_흔한_낱말은_길이에_남아_드문_낱말_하나로는_짝이_아니다(t *testing.T) {
	// 낱말 1~10은 30건 모두에 가깝게 들어 흔하다. 0번은 1~5, 1번은 6~10을 쓰고, 둘은 낱말 11만 함께 쓴다(코사인 1/6).
	words := [][]int32{{1, 2, 3, 4, 5, 11}, {6, 7, 8, 9, 10, 11}}
	for range 28 {
		words = append(words, []int32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	}
	if got := foundPairs(docsOf(words...), 30); len(got) != 0 {
		t.Fatalf("%d pairs, first %v", len(got), got[0])
	}
}

// bruteBest is what bestPairs should give, from every pair of every scope compared in full.
func bruteBest(scopes [][]pairDoc, lefts []int, idf []float64, excluded func(a, b string) bool) []scoredPair {
	var all []scoredPair
	for s, docs := range scopes {
		df := map[int32]int{}
		for _, d := range docs {
			for _, w := range d.words {
				df[w.number]++
			}
		}
		common := max(learnCommonFloor, int(learnCommonShare*float64(len(docs))))
		weights := make([]map[int32]float64, len(docs))
		for i, d := range docs {
			length := 0.0
			weights[i] = map[int32]float64{}
			for _, w := range d.words {
				x := idf[w.number] * (1 + math.Log(float64(w.count)))
				weights[i][w.number] = x
				length += x * x
			}
			for n := range weights[i] {
				weights[i][n] /= math.Sqrt(length)
			}
		}
		for i := range min(lefts[s], len(docs)) {
			for j := i + 1; j < len(docs); j++ {
				dot := 0.0
				for _, w := range docs[i].words {
					if df[w.number] <= common {
						dot += weights[i][w.number] * weights[j][w.number]
					}
				}
				a, b := pair(docs[i].id, docs[j].id)
				if dot >= learnPairMin && !excluded(a, b) {
					all = append(all, scoredPair{a, b, min(1, math.Round(dot*1000)/1000)})
				}
			}
		}
	}
	slices.SortFunc(all, compareScored)
	return all[:min(len(all), learnDuplicateLimit)]
}

func TestBestPairs_무작위_자료에서_전부_정렬한_것과_같다(t *testing.T) {
	full := 0
	for seed := range uint64(150) {
		r := rand.New(rand.NewPCG(seed, 7))
		vocabulary := 20 + r.IntN(60)
		idf := make([]float64, vocabulary)
		for i := range idf {
			idf[i] = float64(1 + r.IntN(2)) // 값이 몇 안 되어 같은 점수가 많다
		}
		var scopes [][]pairDoc
		var lefts []int
		ids := r.Perm(1000)
		for range 1 + r.IntN(3) {
			docs := make([]pairDoc, 2+r.IntN(80))
			for i := range docs {
				docs[i].id, ids = fmt.Sprintf("m%03d", ids[0]), ids[1:]
				seen := map[int32]bool{}
				for range 1 + r.IntN(6) {
					// 앞 번호일수록 자주 뽑혀 흔한 낱말이 생긴다.
					w := int32(r.IntN(1 + r.IntN(vocabulary)))
					if !seen[w] {
						seen[w] = true
						docs[i].words = append(docs[i].words, wordCount{number: w, count: int32(1 + r.IntN(8)/7)})
					}
				}
			}
			scopes, lefts = append(scopes, docs), append(lefts, r.IntN(len(docs)+1))
		}
		excluded := func(a, b string) bool { return (a[3]+b[3]+byte(seed))%5 == 0 }
		got := bestPairs{excluded: excluded}
		for s, docs := range scopes {
			got.scope(docs, lefts[s], idf)
		}
		want := bruteBest(scopes, lefts, idf, excluded)
		if !slices.Equal(got.list, want) {
			t.Fatalf("seed %d:\n got %v\nwant %v", seed, got.list, want)
		}
		if len(want) == learnDuplicateLimit {
			full++
		}
	}
	if full < 50 {
		t.Fatalf("only %d of the seeds filled the list", full)
	}
}

// 후보 찾기의 메모리는 짝의 수가 아니라 기억의 수를 따른다.
func TestBestPairs_비슷한_기억이_많아도_열째에_못_드는_짝은_더_보지_않는다(t *testing.T) {
	// 같은 기억 20건의 묶음 50개: 짝 9,500개가 모두 점수 1이다.
	var docs []pairDoc
	for i := range 1000 {
		docs = append(docs, pairDoc{id: fmt.Sprintf("m%04d", i), words: []wordCount{{number: int32(i / 20), count: 1}}})
	}
	idf := make([]float64, 50)
	for i := range idf {
		idf[i] = 1
	}
	pairs := 0
	scopePairs(docs, len(docs), idf, func(int, int, float64) { pairs++ })
	if pairs != 50*20*19/2 {
		t.Fatalf("the fixture has %d pairs", pairs)
	}
	asked := 0
	best := bestPairs{excluded: func(string, string) bool { asked++; return false }}
	best.scope(docs, len(docs), idf)
	if got := best.list; len(got) != learnDuplicateLimit || got[0].a != "m0000" || got[9].b != "m0010" {
		t.Fatalf("%v", got)
	}
	if asked > learnDuplicateLimit || cap(best.list) > 2*learnDuplicateLimit {
		t.Fatalf("looked up %d pairs and kept room for %d", asked, cap(best.list))
	}
}
