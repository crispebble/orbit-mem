package memory

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/place"
)

// 뜻 점수(FindInput.Meaning)를 키워드 점수와 합치는 시험. 뜻 점수는 시험이 직접 준다.

const (
	testKeyword   = 4.0
	testCandidate = 8.14
	testSure      = 10.17
)

// meaningOf gives each memory of values its value, made from the text it has now.
func meaningOf(values map[string]float64, ms ...Memory) *Meaning {
	m := &Meaning{Scores: map[string]MeaningScore{}, Keyword: testKeyword, Sure: testSure, Candidate: testCandidate}
	for _, x := range ms {
		if v, ok := values[x.ID]; ok {
			m.Scores[x.ID] = MeaningScore{Value: v, TextKey: MeaningTextKey(x)}
		}
	}
	return m
}

func gives(m *Meaning) MeaningFunc { return func([]string) *Meaning { return m } }

func hitByID(hits []Hit, id string) (Hit, bool) {
	i := slices.IndexFunc(hits, func(h Hit) bool { return h.Memory.ID == id })
	if i < 0 {
		return Hit{}, false
	}
	return hits[i], true
}

// sameScored also compares what the meaning adds to a hit.
func sameScored(a, b []Hit) bool {
	return sameHits(a, b) && slices.EqualFunc(a, b, func(x, y Hit) bool { return x.Combined == y.Combined && x.Keyword == y.Keyword })
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// onScale is the expected scale of a combined score: a line through (0, 0), (candidate, 0.2) and (sure, 0.3),
// going on above sure with the slope of its last part.
func onScale(x float64) float64 {
	if x <= testCandidate {
		return 0.2 * x / testCandidate
	}
	return 0.2 + 0.1*(x-testCandidate)/(testSure-testCandidate)
}

func TestMeaning_낱말이_하나도_안_맞은_기억이_벡터만으로_나온다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "드라이런 먼저", "", "")
	mean := meaningOf(map[string]float64{m.ID: 9}, m)
	for _, related := range []bool{false, true} {
		got := findAll(t, s, FindInput{Query: "zebra", Related: related, Meaning: gives(mean)})
		if len(got) != 1 || !got[0].Combined || got[0].Keyword != 0 || !near(got[0].Score, onScale(9)) {
			t.Fatalf("related %v: %+v", related, got)
		}
	}
}

func TestMeaning_벡터만_있는_기억은_후보_기준_아래이면_안_나온다(t *testing.T) {
	s, _ := newTestStore(t)
	at := saveDoc(t, s, "드라이런 먼저", "", "")
	below := saveDoc(t, s, "말투 규칙", "", "")
	mean := meaningOf(map[string]float64{at.ID: testCandidate, below.ID: testCandidate - 0.001}, at, below)
	got := findAll(t, s, FindInput{Query: "zebra", Meaning: gives(mean)})
	if len(got) != 1 || got[0].Memory.ID != at.ID {
		t.Fatalf("%s", hitsText(got))
	}
}

func TestMeaning_눈금은_후보_기준과_확실_기준에서_꺾인다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "드라이런 먼저", "", "")
	base := findAll(t, s, FindInput{Query: "드라이런 zebra"})[0].Score
	if !(base > 0 && base < 1) {
		t.Fatalf("base %v", base)
	}
	for _, c := range []struct{ combined, want float64 }{
		{testCandidate / 2, 0.1},
		{testCandidate, 0.2},
		{testSure, 0.3},
		{testSure + (testSure - testCandidate), 0.4},
	} {
		// 벡터 점수와 4 × 키워드 점수의 합이 combined가 되게 키워드 비율을 작게 둔다.
		mean := meaningOf(map[string]float64{m.ID: c.combined - 0.5*base}, m)
		mean.Keyword = 0.5
		got := findAll(t, s, FindInput{Query: "드라이런 zebra", Meaning: gives(mean)})
		if len(got) != 1 || !near(got[0].Score, c.want) || got[0].Keyword != base {
			t.Errorf("combined %v: %+v, want score %v", c.combined, got, c.want)
		}
	}
}

func TestMeaning_합친_점수는_벡터_점수에_키워드_점수의_네_배를_더한_눈금이다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "배포 전에 드라이런", "", "", "deploy")
	for _, related := range []bool{false, true} {
		in := FindInput{Query: "deploy 드라이런", Related: related}
		base := findAll(t, s, in)[0].Score
		in.Meaning = gives(meaningOf(map[string]float64{m.ID: 3}, m))
		got := findAll(t, s, in)[0]
		if !got.Combined || got.Keyword != base || !near(got.Score, onScale(3+testKeyword*base)) {
			t.Errorf("related %v: %+v, keyword %v", related, got, base)
		}
	}
}

func TestMeaning_쓸_벡터가_없는_기억은_확장팩이_없을_때와_같다(t *testing.T) {
	s, _ := newTestStore(t)
	changed := saveDoc(t, s, "배포 전에 드라이런", "", "")
	missing := saveDoc(t, s, "배포 뒤에 확인", "", "")
	bad := saveDoc(t, s, "배포 기록을 남긴다", "", "")
	onlyVector := saveDoc(t, s, "말투 규칙", "", "")
	old := meaningOf(map[string]float64{changed.ID: 20, onlyVector.ID: 20}, changed, onlyVector)
	for _, m := range []Memory{changed, onlyVector} {
		body := "고친 본문"
		if _, err := s.Update(UpdateInput{ID: m.ID, Body: &body}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1} {
		old.Scores[bad.ID] = MeaningScore{Value: v, TextKey: MeaningTextKey(bad)}
		for _, related := range []bool{false, true} {
			in := FindInput{Query: "배포 드라이런", Related: related}
			want := findAll(t, s, in)
			in.Meaning = gives(old)
			if got := findAll(t, s, in); !sameScored(got, want) || len(got) != 3 {
				t.Errorf("value %v, related %v:\n got %s\nwant %s", v, related, hitsText(got), hitsText(want))
			}
		}
	}
	for _, h := range findAll(t, s, FindInput{Query: "배포 드라이런"}) {
		if h.Combined || h.Keyword != h.Score {
			t.Errorf("without meaning: %+v", h)
		}
	}
	if _, ok := hitByID(findAll(t, s, FindInput{Query: "배포", Meaning: gives(old)}), missing.ID); !ok {
		t.Error("벡터 없는 기억이 사라졌다")
	}
}

func TestMeaning_단어_유사도만_있는_기억은_벡터를_못_쓰면_빠지고_쓰면_그_몫을_합친다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "값이 크다", "", "")
	saveDoc(t, s, "말투 규칙", "", "")
	// 「값을」은 「값이」와 색인 토큰이 달라 키워드로는 안 맞고, 조사를 뗀 낱말이 같아 유사도만 0보다 크다.
	mean := meaningOf(map[string]float64{m.ID: 9}, m)
	in := FindInput{Query: "값을", Related: true, Meaning: gives(mean)}
	got := findAll(t, s, in)
	if len(got) != 1 || !got[0].Combined || !(got[0].Keyword > 0) || !near(got[0].Score, onScale(9+testKeyword*got[0].Keyword)) {
		t.Fatalf("usable vector: %+v", got)
	}
	mean.Scores[m.ID] = MeaningScore{Value: 9, TextKey: "stale"}
	if got := findAll(t, s, in); len(got) != 0 {
		t.Fatalf("stale vector: %s", hitsText(got))
	}
}

func TestMeaning_nil_함수와_nil_결과와_잘못된_기준은_키워드만이다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "배포 전에 드라이런", "", "")
	in := FindInput{Query: "배포 zebra"}
	want := findAll(t, s, in)
	mean := meaningOf(map[string]float64{m.ID: 20}, m)
	broken := map[string]*Meaning{"nil 결과": nil}
	for name, edit := range map[string]func(*Meaning){
		"NaN 비율":     func(x *Meaning) { x.Keyword = math.NaN() },
		"음수 비율":      func(x *Meaning) { x.Keyword = -1 },
		"무한대 비율":     func(x *Meaning) { x.Keyword = math.Inf(1) },
		"후보 0":       func(x *Meaning) { x.Candidate = 0 },
		"후보 NaN":     func(x *Meaning) { x.Candidate = math.NaN() },
		"확실이 후보와 같음": func(x *Meaning) { x.Sure = x.Candidate },
		"확실 무한대":     func(x *Meaning) { x.Sure = math.Inf(1) },
	} {
		x := *mean
		edit(&x)
		broken[name] = &x
	}
	for name, x := range broken {
		in.Meaning = gives(x)
		if got := findAll(t, s, in); !sameScored(got, want) {
			t.Errorf("%s:\n got %s\nwant %s", name, hitsText(got), hitsText(want))
		}
	}
}

func TestMeaning_일부만_벡터가_있으면_눈금_점수와_키워드_점수를_함께_줄_세운다(t *testing.T) {
	s, _ := newTestStore(t)
	strong := saveDoc(t, s, "말투 규칙", "", "")
	plain := saveDoc(t, s, "배포 드라이런", "", "")
	weak := saveDoc(t, s, "배포 뒤에 확인", "", "")
	base, ok := hitByID(findAll(t, s, FindInput{Query: "배포 드라이런"}), plain.ID)
	if !ok || base.Score <= 0.3 {
		t.Fatalf("base %+v", base)
	}
	mean := meaningOf(map[string]float64{strong.ID: 40, weak.ID: 0}, strong, weak)
	got := findAll(t, s, FindInput{Query: "배포 드라이런", Meaning: gives(mean)})
	if ids := []string{strong.ID, plain.ID, weak.ID}; len(got) != 3 || got[0].Memory.ID != ids[0] ||
		got[1].Memory.ID != ids[1] || got[2].Memory.ID != ids[2] {
		t.Fatalf("%s", hitsText(got))
	}
	if !got[0].Combined || got[1].Combined || !got[2].Combined || got[1].Score != base.Score {
		t.Fatalf("%+v", got)
	}
}

func TestMeaning_다른_곳의_기억과_대체된_기억은_벡터로_나오지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	here, err := s.Save(SaveInput{Kind: KindFact, Title: "이 저장소의 기억", Scope: "project:a", Source: Source{Kind: SourceSession, Ref: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Save(SaveInput{Kind: KindFact, Title: "다른 저장소의 기억", Scope: "project:b", Source: Source{Kind: SourceSession, Ref: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	old := saveDoc(t, s, "옛 방식", "", "")
	next := saveDoc(t, s, "새 방식", "", "")
	if old, err = s.Supersede(old.ID, next.ID, "바뀜"); err != nil {
		t.Fatal(err)
	}
	mean := meaningOf(map[string]float64{here.ID: 20, other.ID: 20, old.ID: 20}, here, other, old)
	in := FindInput{Query: "zebra", Place: &place.Place{Scope: "project:a"}, Meaning: gives(mean)}
	for _, states := range [][]string{nil, {StateCurrent, StateSuperseded}} {
		in.States = states
		got, err := s.FindScored(in)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Memory.ID != here.ID {
			t.Errorf("states %v: %s", states, hitsText(got))
		}
	}
}

func TestMeaning_함수는_읽기_전에_찾기마다_한_번만_표현_그대로_부른다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "배포 전에 드라이런", "", "")
	var asked [][]string
	inUse := 0
	mean := func(phrases []string) *Meaning {
		asked = append(asked, phrases)
		inUse += s.DB().Stats().InUse // 저장소의 연결은 하나라, 읽기 트랜잭션이 열려 있으면 1이다
		return nil
	}
	findAll(t, s, FindInput{Query: "배포", Queries: []string{" ", "Dry Run", "배포"}, Related: true, Meaning: mean})
	findAll(t, s, FindInput{Query: " ", Meaning: mean})
	findAll(t, s, FindInput{Meaning: mean})
	if len(asked) != 1 || !slices.Equal(asked[0], []string{"배포", "Dry Run"}) || inUse != 0 {
		t.Fatalf("asked %q, connections in use %d", asked, inUse)
	}
}

func TestMeaning_벡터로만_들어온_기억도_표를_통째로_읽지_않는다(t *testing.T) {
	for _, n := range []int{10, 400} {
		s, _ := indexedStore(t, n)
		m, err := s.Get("m-000003")
		if err != nil {
			t.Fatal(err)
		}
		rec := &recordingQuerier{execQuerier: s.DB()}
		in := FindInput{Query: "zebra", AllProjects: true}
		in.asked = meaningOf(map[string]float64{m.ID: 20}, m).find()
		read, err := s.readFind(rec, in)
		if err != nil || len(read.all) != 1 {
			t.Fatalf("%d memories: %d read, %v", n, len(read.all), err)
		}
		// 색인 줄 수를 세는 문장은 뜻 점수가 없어도 돈다(index_late_test.go).
		stmts := slices.DeleteFunc(rec.stmts, func(st recordedStmt) bool { return st.query == indexCountsSQL })
		if scans := fullScans(t, s.DB(), stmts); len(scans) > 0 {
			t.Fatalf("%d memories: the find reads whole tables:\n%s", n, strings.Join(scans, "\n"))
		}
	}
}

func TestRecallHitsMeaning_요청_글_그대로를_넘기고_벡터로도_회상한다(t *testing.T) {
	s, _ := newTestStore(t)
	word := saveDoc(t, s, "배포 전에 드라이런", "", "")
	vector := saveDoc(t, s, "말투 규칙", "", "")
	plain := saveDoc(t, s, "배포 뒤에 확인", "", "")
	const prompt = "  배포를 하기 전에 뭘 해야 해?  "
	before, err := s.RecallHits(prompt)
	if err != nil || len(before) != 2 {
		t.Fatalf("before %+v %v", before, err)
	}
	mean := recallOf(1, map[string]float64{word.ID: 7, vector.ID: 20}, word, vector)
	var asked [][]string
	got, err := s.RecallHitsMeaning(prompt, byMeaning(t, s, func(phrases []string) *Meaning {
		asked = append(asked, phrases)
		return mean
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || !slices.Equal(asked[0], []string{prompt}) {
		t.Fatalf("asked %q", asked)
	}
	byID := map[string]RecallHit{}
	for _, h := range got {
		byID[h.Memory.ID] = h
	}
	was := map[string]RecallHit{}
	for _, h := range before {
		was[h.Memory.ID] = h
	}
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if h := byID[word.ID]; !h.Combined || h.Keyword != was[word.ID].Score || !near(h.Score, onRecallScale(6+testKeyword*h.Keyword)) ||
		h.Coverage != was[word.ID].Coverage {
		t.Errorf("word %+v", h)
	}
	if h := byID[vector.ID]; !h.Combined || h.Keyword != 0 || !near(h.Score, onRecallScale(19)) || len(h.Matched) != 0 {
		t.Errorf("vector %+v", h)
	}
	if h := byID[plain.ID]; h.Combined || h.Meaning != nil || h.Score != was[plain.ID].Score || h.Keyword != h.Score {
		t.Errorf("plain %+v", h)
	}
	none, err := s.RecallHitsMeaning(prompt, RecallBy{})
	if err != nil || len(none) != 2 || none[0].Score != before[0].Score || none[1].Score != before[1].Score {
		t.Errorf("nil func %+v %v", none, err)
	}
}

func TestRecallHitsMeaning_뜻_있는_낱말이_없으면_부르지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "배포 전에 드라이런", "", "")
	calls := 0
	for _, prompt := range []string{"", "  ", "?!", "그리고 이거 좀"} {
		hits, err := s.RecallHitsMeaning(prompt, RecallBy{Mean: func([]string) *Meaning { calls++; return nil }})
		if err != nil || len(hits) != 0 || len(MeaningfulWords(prompt)) != 0 {
			t.Fatalf("%q: %v %v", prompt, hits, err)
		}
	}
	if calls != 0 {
		t.Fatalf("calls %d", calls)
	}
}

// 요청 회상(RecallHitsMeaning)의 점수. 바탕, 종류, 기준값은 시험이 직접 준다.

const (
	recallSure      = 7.5
	recallCandidate = 6.0
	recallFloor     = 4.0
)

// recallOf is meaningOf with the numbers of the recall: base, and 1 for a fact and a lesson.
func recallOf(base float64, values map[string]float64, ms ...Memory) *Meaning {
	m := meaningOf(values, ms...)
	m.Recall = &MeaningRecall{Base: base, Kinds: map[string]float64{KindFact: 1, KindLesson: 1}, Sure: recallSure, Candidate: recallCandidate, Floor: recallFloor}
	return m
}

func onRecallScale(x float64) float64 {
	if x <= recallCandidate {
		return 0.2 * max(x, 0) / recallCandidate
	}
	return 0.2 + 0.1*(x-recallCandidate)/(recallSure-recallCandidate)
}

// byMeaning is what the recall of a request gives RecallHitsMeaning.
func byMeaning(t *testing.T, s *Store, mean MeaningFunc, keep ...string) RecallBy {
	t.Helper()
	list, err := s.List(StateCurrent)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Viewer()
	if err != nil {
		t.Fatal(err)
	}
	return RecallBy{Mean: mean, Kinds: v.RecallKinds(list), Keep: keep}
}

func recallHits(t *testing.T, s *Store, prompt string, mean *Meaning, keep ...string) map[string]RecallHit {
	t.Helper()
	hits, err := s.RecallHitsMeaning(prompt, byMeaning(t, s, gives(mean), keep...))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]RecallHit{}
	for _, h := range hits {
		byID[h.Memory.ID] = h
	}
	return byID
}

func saveKind(t *testing.T, s *Store, kind, title, scope string) Memory {
	t.Helper()
	in := SaveInput{Kind: kind, Title: title, Scope: scope, Source: Source{Kind: SourceSession, Ref: "m"}}
	if kind == KindRule || kind == KindDecision {
		in.Topic = title
	}
	m, err := s.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const wordless = "zebra giraffe"

func TestRecallHitsMeaning_점수는_벡터에서_바탕과_종류를_빼고_키워드를_더한_값이다(t *testing.T) {
	s, _ := newTestStore(t)
	fact := saveKind(t, s, KindFact, "zebra 기록", ScopeGlobal)
	rule := saveKind(t, s, KindRule, "말투 규칙", ScopeGlobal)
	lesson := saveKind(t, s, KindLesson, "드라이런 먼저", ScopeGlobal)
	decision := saveKind(t, s, KindDecision, "표를 나눈다", "project:b") // 다른 곳의 기억도 평균에 든다
	mean := recallOf(3, map[string]float64{fact.ID: 8, rule.ID: 9.5, lesson.ID: 12, decision.ID: 9}, fact, rule, lesson, decision)
	got := recallHits(t, s, wordless, mean)
	if len(got) != 4 || !(got[fact.ID].Keyword > 0) {
		t.Fatalf("%+v", got)
	}
	for _, c := range []struct {
		m            Memory
		vector, kind float64
	}{{fact, 8, 0.5}, {rule, 9.5, -0.5}, {lesson, 12, 0.5}, {decision, 9, -0.5}} {
		h := got[c.m.ID]
		value := c.vector - 3 + testKeyword*h.Keyword - c.kind
		want := RecallMeaning{Value: value, Vector: c.vector, Base: 3, Factor: testKeyword, Keyword: h.Keyword, Kind: c.kind,
			Sure: recallSure, Candidate: recallCandidate, Floor: recallFloor}
		if !h.Combined || !near(h.Score, onRecallScale(value)) || h.Meaning == nil || !near(h.Meaning.Value, value) {
			t.Errorf("%s: %+v %+v, want %v", c.m.Title, h, h.Meaning, value)
			continue
		}
		if want.Value = h.Meaning.Value; *h.Meaning != want || !near(h.Meaning.FloorScore(), onRecallScale(recallFloor)) {
			t.Errorf("%s: %+v, want %+v, floor %v", c.m.Title, *h.Meaning, want, h.Meaning.FloorScore())
		}
	}
}

func TestRecallHitsMeaning_종류의_평균은_회상할_수_있고_벡터가_있는_기억만_센다(t *testing.T) {
	s, clock := newTestStore(t)
	save := func(kind, title, topic string, days int) Memory {
		t.Helper()
		in := SaveInput{Kind: kind, Title: title, Topic: topic, Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "m"}}
		if days > 0 {
			in.Retention, in.TTLDays = RetentionVolatile, days
		}
		m, err := s.Save(in)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	rule := save(KindRule, "말투 규칙", "말투", 0)
	fact := save(KindFact, "값을 적는다", "", 0)
	values := map[string]float64{rule.ID: 9, fact.ID: 9}
	all := []Memory{rule, fact}
	count := func(name string, m Memory, value float64) {
		t.Helper()
		if m.ID == rule.ID || m.ID == fact.ID {
			t.Fatalf("%s: 앞의 기억에 합쳐졌다", name)
		}
		all, values[m.ID] = append(all, m), value
	}
	count("일지", save(KindJournal, "그날 한 일", "", 0), 0)
	for i := range 3 {
		count("만료", save(KindFact, fmt.Sprintf("며칠만 맞는 값 %d", i), "", 1), 9)
	}
	covered := save(KindFact, "서버 주소는 첫째", "주소", 0)
	count("가려짐", covered, 9)
	clock.t = clock.t.Add(48 * time.Hour)
	count("위에 덮은 것", save(KindRule, "잠깐 쓰는 규칙", "잠깐", 7), 9)
	over := save(KindFact, "서버 주소는 당분간 둘째", "주소", 7)
	count("덮은 것", over, 9)
	old, next := save(KindFact, "옛 방식", "", 0), save(KindFact, "벡터가 없는 새 방식", "", 0)
	if _, err := s.Supersede(old.ID, next.ID, "바뀜"); err != nil {
		t.Fatal(err)
	}
	count("대체됨", old, 9)
	v, err := s.Viewer()
	if err != nil {
		t.Fatal(err)
	}
	if now, err := s.Get(covered.ID); err != nil || v.Why(now) != WhyOlder {
		t.Fatalf("가려진 기억이 아니다: %v %v", v.Why(now), err)
	}
	// 세는 것은 규칙 둘과 사실 둘(값을 적는다, 당분간 둘째)이다.
	got := recallHits(t, s, wordless, recallOf(0, values, all...))
	if r, f := got[rule.ID].Meaning, got[fact.ID].Meaning; r == nil || f == nil || r.Kind != -0.5 || f.Kind != 0.5 {
		t.Fatalf("규칙 %+v, 사실 %+v", r, f)
	}
}

func TestRecallHitsMeaning_한_종류만_있으면_종류의_영향이_없다(t *testing.T) {
	for _, kind := range []string{KindFact, KindRule} {
		s, _ := newTestStore(t)
		a, b := saveKind(t, s, kind, "말투 규칙", ScopeGlobal), saveKind(t, s, kind, "드라이런 먼저", ScopeGlobal)
		got := recallHits(t, s, wordless, recallOf(1, map[string]float64{a.ID: 7, b.ID: 9}, a, b))
		if len(got) != 2 || got[a.ID].Meaning == nil || got[a.ID].Meaning.Kind != 0 || got[a.ID].Meaning.Value != 6 || got[b.ID].Meaning.Value != 8 {
			t.Errorf("%s: %+v", kind, got)
		}
	}
}

func TestRecallHitsMeaning_낱말이_안_맞은_기억은_바닥부터_나온다(t *testing.T) {
	s, _ := newTestStore(t)
	at := saveKind(t, s, KindFact, "드라이런 먼저", ScopeGlobal)
	below := saveKind(t, s, KindFact, "말투 규칙", ScopeGlobal)
	stale := saveKind(t, s, KindFact, "글이 바뀐 기억", ScopeGlobal)
	// 0.1 + 0.2처럼 끝자리가 어긋나는 셈이어도 바닥과 같은 점수는 나온다.
	mean := recallOf(0.3, map[string]float64{at.ID: 0.1 + 0.2 + 4, below.ID: 4.299, stale.ID: 9}, at, below, stale)
	mean.Scores[stale.ID] = MeaningScore{Value: 9, TextKey: "고치기 전 글"}
	if got := recallHits(t, s, wordless, mean); len(got) != 1 || !got[at.ID].Combined {
		t.Fatalf("%+v", got)
	}
	// 진단은 바닥에 못 미친 기억의 점수도 묻는다. 쓸 벡터가 없는 기억은 물어도 나오지 않는다.
	got := recallHits(t, s, wordless, mean, below.ID, stale.ID, "m-none")
	if h := got[below.ID]; len(got) != 2 || !h.Combined || h.Meaning == nil || !near(h.Meaning.Value, 3.999) {
		t.Fatalf("%+v", got)
	}
}

func TestRecallHitsMeaning_음수인_점수는_0이다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveKind(t, s, KindFact, "zebra 기록", ScopeGlobal)
	h := recallHits(t, s, wordless, recallOf(20, map[string]float64{m.ID: 1}, m))[m.ID]
	if !h.Combined || h.Score != 0 || h.Meaning == nil || !(h.Meaning.Value < 0) {
		t.Fatalf("%+v", h)
	}
}

func TestRecallHitsMeaning_모든_점수와_바탕이_함께_오르면_결과가_같다(t *testing.T) {
	s, _ := newTestStore(t)
	a, b := saveKind(t, s, KindFact, "zebra 기록", ScopeGlobal), saveKind(t, s, KindRule, "말투 규칙", ScopeGlobal)
	c := saveKind(t, s, KindFact, "드라이런 먼저", ScopeGlobal)
	at := func(up float64) map[string]RecallHit {
		return recallHits(t, s, wordless, recallOf(1+up, map[string]float64{a.ID: 2 + up, b.ID: 8 + up, c.ID: 4 + up}, a, b, c))
	}
	short, long := at(0), at(5)
	if len(short) != 2 || len(long) != 2 {
		t.Fatalf("%+v\n%+v", short, long)
	}
	for id, h := range short {
		if !h.Combined || !near(h.Score, long[id].Score) {
			t.Errorf("%s: %v, 긴 요청 %v", h.Memory.Title, h.Score, long[id].Score)
		}
	}
}

func TestRecallHitsMeaning_회상의_값이_없거나_이상하면_키워드만이고_찾기는_그대로_쓴다(t *testing.T) {
	s, _ := newTestStore(t)
	word, vector := saveKind(t, s, KindFact, "zebra 기록", ScopeGlobal), saveKind(t, s, KindFact, "말투 규칙", ScopeGlobal)
	want, err := s.RecallHits(wordless)
	if err != nil || len(want) != 1 {
		t.Fatalf("%+v %v", want, err)
	}
	values := map[string]float64{word.ID: 9, vector.ID: 9}
	in := FindInput{Query: wordless, Meaning: gives(meaningOf(values, word, vector))}
	found := findAll(t, s, in)
	nan, inf := math.NaN(), math.Inf(1)
	edits := map[string]func(*Meaning){
		"없음":         func(x *Meaning) { x.Recall = nil },
		"바탕 NaN":     func(x *Meaning) { x.Recall.Base = nan },
		"종류 무한대":     func(x *Meaning) { x.Recall.Kinds[KindRule] = inf },
		"바닥 0":       func(x *Meaning) { x.Recall.Floor = 0 },
		"바닥 NaN":     func(x *Meaning) { x.Recall.Floor = nan },
		"바닥이 후보 위":   func(x *Meaning) { x.Recall.Floor = 6.1 },
		"후보가 확실과 같음": func(x *Meaning) { x.Recall.Candidate = recallSure },
		"확실 무한대":     func(x *Meaning) { x.Recall.Sure = inf },
	}
	for name, edit := range edits {
		mean := recallOf(0, values, word, vector)
		edit(mean)
		got, err := s.RecallHitsMeaning(wordless, byMeaning(t, s, gives(mean), vector.ID))
		if err != nil || len(got) != 1 || got[0].Combined || got[0].Score != want[0].Score {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		in.Meaning = gives(mean)
		if hits := findAll(t, s, in); !sameScored(hits, found) || len(hits) != 2 {
			t.Errorf("%s: 찾기가 달라졌다: %s", name, hitsText(hits))
		}
	}
	mean := recallOf(0, values, word, vector)
	mean.Recall.Floor = recallCandidate // 바닥이 후보와 같은 것은 쓸 수 있는 값이다
	if got := recallHits(t, s, wordless, mean); len(got) != 2 || !got[vector.ID].Combined {
		t.Errorf("바닥과 후보가 같음: %+v", got)
	}
	// 회상의 값이 있어도 찾기의 점수와 순서는 그대로다.
	in.Meaning = gives(recallOf(5, values, word, vector))
	if hits := findAll(t, s, in); !sameScored(hits, found) {
		t.Errorf("찾기 %s, want %s", hitsText(hits), hitsText(found))
	}
}

func TestMeaningText_제목_주제_태그_별칭_본문을_빈_것_없이_줄마다_잇는다(t *testing.T) {
	m := Memory{Title: "제목", Tags: []string{"태그1", InferredTag, ""}, Aliases: []string{"alias"}, Body: "본문\n둘째 줄"}
	if got, want := MeaningText(m), "제목\n태그1\nalias\n본문\n둘째 줄"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	if n := len(MeaningTextKey(m)); n != 16 {
		t.Fatalf("key of %d bytes", n)
	}
}

func TestMeaningTextKey_핵심에_올리거나_제품_이름만_바꾸면_같고_글을_고치면_다르다(t *testing.T) {
	s, _ := newTestStore(t)
	m, err := s.Save(SaveInput{Kind: KindRule, Title: "답은 존댓말로", Body: "항상", Topic: "말투", Scope: "product:old",
		Source: Source{Kind: SourceQuote, Excerpt: "답은 존댓말로 해"}})
	if err != nil {
		t.Fatal(err)
	}
	key := func() string {
		t.Helper()
		got, err := s.Get(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return MeaningTextKey(got)
	}
	want := key()
	if _, err := s.Pin(m.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	if got := key(); got != want {
		t.Fatal("핵심에 올리니 해시가 달라졌다")
	}
	if _, err := s.RenameProduct("old", "new", false, nil); err != nil {
		t.Fatal(err)
	}
	if got := key(); got != want {
		t.Fatal("제품 이름을 바꾸니 해시가 달라졌다")
	}
	text := func(v string) *string { return &v }
	list := func(v ...string) *[]string { return &v }
	for name, in := range map[string]UpdateInput{
		"제목": {Title: text("답은 반말로")},
		"주제": {Topic: text("호칭")},
		"태그": {Tags: list("대화")},
		"별칭": {Aliases: list("존대")},
		"본문": {Body: text("늘")},
	} {
		was := key()
		in.ID = m.ID
		if _, err := s.Update(in); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if key() == was {
			t.Errorf("%s을 고쳐도 해시가 같다", name)
		}
	}
}
