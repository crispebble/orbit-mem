package memory

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 표현 여러 개로 찾기(FindInput.Queries)와 단어 유사도·용어 사전을 더한 찾기(FindInput.Related)의 시험.

// findAll is every memory in finds, in order, or a failed test.
func findAll(t *testing.T, s *Store, in FindInput) []Hit {
	t.Helper()
	in.AllProjects, in.Limit = true, 1000
	hits, err := s.FindScored(in)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

func titlesOfHits(hits []Hit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Memory.Title)
	}
	return out
}

// keywordScores are the keyword scores of q as FindScored read them before it took more than one phrase.
func keywordScores(t *testing.T, s *Store, q string, skipUnknown bool) map[string]float64 {
	t.Helper()
	scores, err := queryScores(s.db, scoreTokens(q), nil, skipUnknown, nil)
	if err != nil {
		t.Fatal(err)
	}
	return scores
}

func TestFindPhrases_다른_표현에만_있는_단어로도_찾는다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "커밋 제목은 영어로", "", "")
	saveDoc(t, s, "드라이런 먼저", "", "")
	saveDoc(t, s, "말투 규칙", "", "")
	if got := titlesOfHits(findAll(t, s, FindInput{Query: "커밋", Queries: []string{"드라이런"}})); len(got) != 2 {
		t.Fatalf("query와 queries: %v", got)
	}
	if got := titlesOfHits(findAll(t, s, FindInput{Queries: []string{"드라이런"}})); !slices.Equal(got, []string{"드라이런 먼저"}) {
		t.Fatalf("queries만: %v", got)
	}
}

func TestFindPhrases_빈_표현과_같은_표현은_결과와_점수를_바꾸지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	for i := range 12 {
		filler(t, s, i)
	}
	saveDoc(t, s, "배포 전에 드라이런", "", "", "deploy")
	for _, related := range []bool{false, true} {
		want := findAll(t, s, FindInput{Query: "배포 Deploy", Queries: []string{"드라이런"}, Related: related})
		if len(want) == 0 {
			t.Fatal("찾은 기억이 없다")
		}
		for _, in := range []FindInput{
			{Query: "배포 Deploy", Queries: []string{"", "드라이런", " \t", "배포 deploy", "배포 ｄｅｐｌｏｙ", "드라이런"}},
			{Queries: []string{"배포 Deploy", "드라이런"}},
			{Query: "  ", Queries: []string{"배포 deploy", "드라이런", "배포 DEPLOY"}},
		} {
			in.Related = related
			if got := findAll(t, s, in); !sameHits(got, want) {
				t.Errorf("related %v, %q %q:\n got %s\nwant %s", related, in.Query, in.Queries, hitsText(got), hitsText(want))
			}
		}
	}
}

func TestFindPhrases_표현이_모두_비면_빈_질의와_같다(t *testing.T) {
	s, _ := newTestStore(t)
	for i := range 5 {
		filler(t, s, i)
	}
	want := findAll(t, s, FindInput{})
	if len(want) != 5 || want[0].Score != 1 {
		t.Fatalf("빈 질의 %s", hitsText(want))
	}
	for _, in := range []FindInput{{Queries: []string{"", "  "}}, {Query: " ", Queries: []string{"\n"}, Related: true}, {Related: true}} {
		if got := findAll(t, s, in); !sameHits(got, want) {
			t.Errorf("%q %q: got %s", in.Query, in.Queries, hitsText(got))
		}
	}
}

func TestFindPhrases_기호뿐인_표현은_아무것도_찾지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "배포 전에 드라이런", "", "")
	if got := findAll(t, s, FindInput{Queries: []string{"!!", "()"}, Related: true}); len(got) != 0 {
		t.Fatalf("got %s", hitsText(got))
	}
}

func TestFindPhrases_두_표현에_모두_맞는_기억이_앞이고_점수는_표현들의_평균이다(t *testing.T) {
	s, _ := newTestStore(t)
	both := saveDoc(t, s, "드라이런 롤백", "", "")
	saveDoc(t, s, "드라이런 절차", "", "")
	saveDoc(t, s, "롤백 절차", "", "")
	hits := findAll(t, s, FindInput{Query: "드라이런", Queries: []string{"롤백"}})
	if len(hits) != 3 || hits[0].Memory.ID != both.ID {
		t.Fatalf("got %s", hitsText(hits))
	}
	a, b := keywordScores(t, s, "드라이런", false), keywordScores(t, s, "롤백", false)
	for _, h := range hits {
		if want := (a[h.Memory.ID] + b[h.Memory.ID]) / 2; math.Abs(h.Score-want) > 1e-12 {
			t.Errorf("%s: score %v, want %v", h.Memory.Title, h.Score, want)
		}
	}
}

func TestFindRelated_배포로_deploy만_적힌_기억을_찾는다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "deploy checklist", "", "")
	saveDoc(t, s, "말투 규칙", "", "")
	if got := titlesOfHits(findAll(t, s, FindInput{Query: "배포", Related: true})); !slices.Equal(got, []string{"deploy checklist"}) {
		t.Fatalf("Related: %v", got)
	}
	if got := titlesOfHits(findAll(t, s, FindInput{Query: "배포"})); len(got) != 0 {
		t.Fatalf("Related 없이: %v", got)
	}
}

func TestFindRelated_별칭에만_있는_단어는_제목에_있는_기억보다_뒤에_온다(t *testing.T) {
	s, _ := newTestStore(t)
	alias := saveDoc(t, s, "운영 메모", "절차를 본다", "")
	aliases := []string{"롤백", "롤백 절차", "긴급 롤백", "롤백 방법", "롤백 순서", "롤백 점검"}
	if _, err := s.Update(UpdateInput{ID: alias.ID, Aliases: &aliases}); err != nil {
		t.Fatal(err)
	}
	saveDoc(t, s, "롤백 메모", "절차를 본다", "")
	got := titlesOfHits(findAll(t, s, FindInput{Query: "롤백", Related: true}))
	if !slices.Equal(got, []string{"롤백 메모", "운영 메모"}) {
		t.Fatalf("got %v", got)
	}
}

func TestFindRelated_점수는_키워드와_단어_유사도와_사전의_합이다(t *testing.T) {
	s, _ := newTestStore(t)
	for i := range 12 {
		filler(t, s, i)
	}
	saveDoc(t, s, "배포 전에 드라이런", "release 앞에 배포를 확인한다", "배포 절차", "deploy")
	saveDoc(t, s, "release notes", "출시 글", "")
	phrases := []string{"배포를 확인", "드라이런 절차"}
	hits := findAll(t, s, FindInput{Queries: phrases, Related: true})
	var ids []string
	want := map[string]float64{}
	for _, h := range hits {
		ids = append(ids, h.Memory.ID)
	}
	for _, p := range phrases {
		for id, v := range keywordScores(t, s, p, false) {
			want[id] += v / 2
		}
		if x := synonymQuery(p); x != "" {
			for id, v := range keywordScores(t, s, x, false) {
				want[id] += 0.25 * v / 2
			}
		}
	}
	if len(hits) != len(want) {
		t.Fatalf("찾은 기억 %d개, 키워드나 사전으로 맞은 기억 %d개", len(hits), len(want))
	}
	var x wordIndex
	read, err := x.read(s.db)
	if err != nil {
		t.Fatal(err)
	}
	like := x.similarities(read, phrases, ids)
	over := false
	for _, h := range hits {
		w := want[h.Memory.ID] + 0.5*like[h.Memory.ID]
		if math.Abs(h.Score-w) > 1e-12 {
			t.Errorf("%s: score %v, want %v", h.Memory.Title, h.Score, w)
		}
		over = over || like[h.Memory.ID] > 0
	}
	if !over {
		t.Fatal("단어 유사도가 모두 0이다")
	}
}

func TestFindRelated_단어_유사도만으로는_새_기억을_찾지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "드라이런 먼저", "", "")
	// 키워드 질의는 앞 findTokenLimit개 토큰만 보고, 단어 유사도는 끝의 「드라이런」도 본다.
	var far []string
	for i := range findTokenLimit + 5 {
		far = append(far, fmt.Sprintf("zq%d", i))
	}
	q := strings.Join(append(far, "드라이런"), " ")
	var x wordIndex
	read, err := x.read(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if like := x.similarities(read, []string{q}, []string{m.ID}); like[m.ID] <= 0 {
		t.Fatalf("전제: 유사도 %v", like)
	}
	if got := findAll(t, s, FindInput{Query: q, Related: true}); len(got) != 0 {
		t.Fatalf("got %s", hitsText(got))
	}
}

func TestFindRelated_단어_나누기와_계산은_읽기_트랜잭션이_끝난_뒤에_한다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "배포 전에 드라이런", "", "")
	called := false
	s.rankStep = func() {
		called = true
		if n := s.db.Stats().InUse; n != 0 {
			t.Errorf("연결 %d개를 쥐고 있다", n)
		}
		if s.words.kept.Load() != nil {
			t.Error("트랜잭션 안에서 이미 단어를 나눴다")
		}
	}
	if got := findAll(t, s, FindInput{Query: "배포", Related: true}); len(got) != 1 || !called {
		t.Fatalf("got %s, called %v", hitsText(got), called)
	}
	if s.words.kept.Load() == nil {
		t.Fatal("나눈 단어를 담아 두지 않았다")
	}
}

func TestFind_표현이_하나고_Related가_꺼지면_키워드_점수_그대로다(t *testing.T) {
	s, _ := newTestStore(t)
	for i := range 40 {
		filler(t, s, i)
	}
	saveDoc(t, s, "배포 전에 드라이런", "deploy 전에 배포를 확인한다", "배포 절차", "deploy")
	for _, q := range []string{"배포", "배포를 확인해", "deploy", "없는낱말 배포", "dep"} {
		for _, skip := range []bool{false, true} {
			want := keywordScores(t, s, q, skip)
			hits := findAll(t, s, FindInput{Query: q, SkipUnknownTokens: skip})
			if len(hits) != len(want) || len(hits) == 0 {
				t.Errorf("%q: %d개, want %d개", q, len(hits), len(want))
			}
			for _, h := range hits {
				if h.Score != want[h.Memory.ID] {
					t.Errorf("%q %s: score %v, want %v", q, h.Memory.Title, h.Score, want[h.Memory.ID])
				}
			}
		}
	}
}

// 요청 회상과 저장 확인의 점수는 이 기능과 무관해야 한다: 단어 색인을 읽지 않고, 회상 점수는 키워드 점수 그대로다.
func TestFindRelated_요청_회상과_저장_확인은_쓰지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "배포 전에 드라이런", "", "")
	saveDoc(t, s, "deploy checklist", "", "")
	hits, err := s.RecallHits("배포 확인해줘")
	if err != nil || len(hits) != 1 {
		t.Fatalf("RecallHits %+v %v", hits, err)
	}
	if want := keywordScores(t, s, RecallQuery("배포 확인해줘"), true)[hits[0].Memory.ID]; hits[0].Score != want {
		t.Errorf("회상 점수 %v, want %v", hits[0].Score, want)
	}
	r, err := s.SaveCheck(SaveInput{Kind: KindFact, Title: "배포 순서", Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "x"}}, CheckMins{Similar: 0.99, Near: 0.0001})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Near) != 1 || r.Near[0].Title != "배포 전에 드라이런" {
		t.Errorf("SaveCheck %+v", r)
	}
	if n := s.words.reads.Load(); n != 0 {
		t.Errorf("단어 색인을 %d번 읽었다", n)
	}
}

// sameAsCold fails unless s, whose word index has been used before, finds what a store opened now does: the
// scores depend on every memory's words, so one stale memory in the cache shows up here.
func sameAsCold(t *testing.T, s *Store, step string, in FindInput) []Hit {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	cold, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer cold.Close()
	got, want := findAll(t, s, in), findAll(t, cold, in)
	if !sameHits(got, want) {
		t.Errorf("%s: 담아 둔 단어가 지금 글과 다르다\n got %s\nwant %s", step, hitsText(got), hitsText(want))
	}
	if kept := len(s.words.kept.Load().docs); kept != countRows(t, s, "memories") {
		t.Errorf("%s: 담아 둔 기억 %d개, DB의 기억 %d개", step, kept, countRows(t, s, "memories"))
	}
	return got
}

func TestFindRelated_고치고_지우고_더한_뒤에는_새_글로_계산한다(t *testing.T) {
	s, _ := newTestStore(t)
	other, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, w := range []struct {
		name  string
		store *Store
	}{{"같은 연결", s}, {"다른 연결", other}} {
		target := saveDoc(t, s, w.name+" 배포 전에 드라이런", "서버 상태를 본다", "")
		gone := saveDoc(t, s, w.name+" 배포 뒤에 확인", "서버 로그를 본다", "")
		for i := range 6 {
			filler(t, s, i)
		}
		in := FindInput{Query: "배포", Queries: []string{"서버 상태"}, Related: true}
		before := sameAsCold(t, s, w.name+" 처음", in)
		changed := func(step string) {
			t.Helper()
			after := sameAsCold(t, s, w.name+" "+step, in)
			if sameHits(before, after) {
				t.Errorf("%s %s: 결과가 바뀌지 않았다", w.name, step)
			}
			before = after
		}

		body := "서버 상태 서버 상태를 배포 화면에서 서버로 본다"
		if _, err := w.store.Update(UpdateInput{ID: target.ID, Body: &body}); err != nil {
			t.Fatal(err)
		}
		changed("고친 뒤")
		aliases := []string{"서버 점검"}
		if _, err := w.store.Update(UpdateInput{ID: target.ID, Aliases: &aliases}); err != nil {
			t.Fatal(err)
		}
		changed("별칭을 더한 뒤")
		saveDoc(t, w.store, w.name+" 서버 상태 화면", "배포 상태", "")
		changed("더한 뒤")
		if _, err := w.store.Forget(ForgetInput{IDs: []string{gone.ID}}); err != nil {
			t.Fatal(err)
		}
		changed("영구 삭제한 뒤")
		if _, kept := s.words.kept.Load().docs[gone.ID]; kept {
			t.Errorf("%s: 지운 기억의 단어가 남아 있다", w.name)
		}
	}
}

// 찾기가 읽는 동안 다른 연결이 쓰고 커밋해도 그 찾기는 처음 본 시점의 글로 계산하고, 다음 찾기가 새 글을 본다.
func TestFindRelated_찾는_중에_다른_연결이_써도_한_시점의_글로_계산한다(t *testing.T) {
	s, _ := newTestStore(t)
	w, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	target := saveDoc(t, s, "배포 전에 드라이런", "서버 상태", "")
	for i := range 6 {
		filler(t, s, i)
	}
	in := FindInput{Query: "배포 서버", Queries: []string{"드라이런"}, Related: true}
	before := findAll(t, w, in)
	s.findStep = func() {
		s.findStep = nil
		body := "이제 서버 이야기만 길게 적은 본문"
		if _, err := w.Update(UpdateInput{ID: target.ID, Body: &body}); err != nil {
			t.Error(err)
		}
		saveDoc(t, w, "배포 서버 새 기억", "", "")
	}
	if got := findAll(t, s, in); !sameHits(got, before) {
		t.Fatalf("두 시점이 섞였다\n got %s\nwant %s", hitsText(got), hitsText(before))
	}
	if after := sameAsCold(t, s, "다음 찾기", in); sameHits(after, before) {
		t.Fatal("다음 찾기가 새 글을 보지 못했다")
	}
}

func TestFindRelated_읽기_전용으로_연_저장소에서도_찾는다(t *testing.T) {
	s, _ := newTestStore(t)
	saveDoc(t, s, "deploy checklist", "", "")
	saveDoc(t, s, "배포 전에 드라이런", "", "")
	in := FindInput{Query: "배포", Queries: []string{"출시 순서"}, Related: true}
	want := findAll(t, s, in)
	if len(want) != 2 {
		t.Fatalf("want %s", hitsText(want))
	}
	for name, open := range map[string]func(string) (*Store, SchemaInfo, error){"OpenRead": OpenRead, "OpenReadOnly": OpenReadOnly} {
		r, info, err := open(filepath.Clean(s.path))
		if err != nil || info.State != SchemaOK {
			t.Fatalf("%s: %+v %v", name, info, err)
		}
		for range 2 { // 처음 나눌 때와 담아 둔 것을 쓸 때
			if got := findAll(t, r, in); !sameHits(got, want) {
				t.Errorf("%s: got %s, want %s", name, hitsText(got), hitsText(want))
			}
		}
		r.Close()
	}
}
