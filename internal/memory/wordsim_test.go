package memory

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// textRead is a read of the memories texts (by id) at version 1, none of them kept.
func textRead(x *wordIndex, texts map[string]string) wordRead {
	r := wordRead{seq: x.reads.Add(1), docs: map[string]*docWords{}}
	for _, id := range slices.Sorted(maps.Keys(texts)) {
		r.changed = append(r.changed, docText{id: id, at: docVersion{version: 1}, text: texts[id]})
	}
	return r
}

func TestWordsOf_조사와_표시를_떼고_쓴_꼴마다_한_번씩_낸다(t *testing.T) {
	got := wordsOf("배포를 「배포가」 배포를, API-key(서버는) ... Node.js")
	if want := []string{"배포", "배포", "api-key", "서버", "node.js"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// 손으로 계산한 값: 기억 3건, df(배포)=1, df(서버)=df(화면)=2.
//
//	a = idf(배포) = ln(4 ÷ 1.5) = 0.9808292530, b = idf(서버) = idf(화면) = ln(4 ÷ 2.5) = 0.4700036292
//	표현 = (배포 a, 서버 b): 배포가 두 꼴이어도 한 번이고, 어느 기억에도 없는 「헬름차트」는 길이에 들지 않는다
//	m1 = (배포 a × (1 + ln 2), 서버 b): (a² × (1 + ln 2) + b²) ÷ (√(a² + b²) × √((a × (1 + ln 2))² + b²)) = 0.9854053935
//	m2 = (서버 b, 화면 b): b² ÷ (√(a² + b²) × √(2b²)) = 0.3055672420
func TestSimilarities_손으로_계산한_값과_같다(t *testing.T) {
	var x wordIndex
	texts := map[string]string{"m1": "배포를 배포가 서버", "m2": "서버 화면", "m3": "화면"}
	ids := []string{"m1", "m2", "m3"}
	got := x.similarities(textRead(&x, texts), []string{"배포 배포는 서버 헬름차트"}, ids)
	for id, want := range map[string]float64{"m1": 0.9854053935, "m2": 0.3055672420, "m3": 0} {
		if math.Abs(got[id]-want) > 1e-9 {
			t.Errorf("%s: %.10f, want %.10f", id, got[id], want)
		}
	}
	// 표현이 여럿이면 평균이고, 맞는 단어가 없는 표현은 0으로 센다.
	mean := x.similarities(textRead(&x, texts), []string{"배포 서버", "헬름차트"}, ids)
	if math.Abs(mean["m1"]-0.9854053935/2) > 1e-9 {
		t.Errorf("평균 %.10f", mean["m1"])
	}
}

func TestSimilarities_어느_기억에도_없는_단어뿐이면_0이다(t *testing.T) {
	var x wordIndex
	if got := x.similarities(textRead(&x, map[string]string{"m1": "배포"}), []string{"헬름차트"}, []string{"m1"}); got["m1"] != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSimilarText_제목_주제_태그_별칭_본문을_담고_추론_표시_태그는_뺀다(t *testing.T) {
	got := similarText("제목", "주제", `["태그","`+InferredTag+`"]`, `["별칭 하나"]`, "본문")
	if want := "제목\n주제\n태그\n별칭 하나\n본문"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// 먼저 읽은 찾기가 늦게 계산해도 자기가 본 글로 계산하고, 담아 둔 더 새로운 단어를 옛것으로 되돌리지 않는다.
func TestWordIndex_먼저_읽은_찾기가_늦게_끝나도_담아_둔_단어를_되돌리지_않는다(t *testing.T) {
	var x wordIndex
	phrase, ids := []string{"배포"}, []string{"m1", "m2"}
	old := textRead(&x, map[string]string{"m1": "배포 서버", "m2": "화면"})
	now := wordRead{seq: x.reads.Add(1), docs: map[string]*docWords{}, changed: []docText{{id: "m1", at: docVersion{version: 2}, text: "화면"}}}
	if got := x.similarities(now, phrase, ids); got["m1"] != 0 {
		t.Fatalf("새 글: %v", got)
	}
	if got := x.similarities(old, phrase, ids); got["m1"] <= 0 {
		t.Fatalf("옛 글: %v", got)
	}
	kept := x.kept.Load()
	if len(kept.docs) != 1 || kept.docs["m1"].at.version != 2 {
		t.Fatalf("담아 둔 것이 옛 시점으로 돌아갔다: %+v", kept.docs)
	}
}

// 고쳐서 어느 기억에도 남지 않은 단어는 번호가 남아 있어도 처음부터 없던 단어와 같이 센다.
func TestWordIndex_고쳐서_사라진_단어는_표현의_길이에_들지_않는다(t *testing.T) {
	var used, cold wordIndex
	phrase, ids := []string{"배포 서버"}, []string{"m1", "m2"}
	used.similarities(textRead(&used, map[string]string{"m1": "배포 서버", "m2": "화면"}), phrase, ids)
	now := map[string]string{"m1": "배포", "m2": "화면"}
	edited := textRead(&used, now)
	edited.changed[0].at.version = 2
	got, want := used.similarities(edited, phrase, ids), cold.similarities(textRead(&cold, now), phrase, ids)
	if want["m1"] != 1 || got["m1"] != want["m1"] {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// 백업을 되살린 뒤 고치면 담아 둔 것과 버전은 같고 글이 다른 기억이 생긴다. 그때는 updated_at만 다르다.
func TestWordIndex_버전이_같아도_updated_at이_다르면_새_글로_계산한다(t *testing.T) {
	s, _ := newTestStore(t)
	m := saveDoc(t, s, "드라이런 절차", "배포 순서", "")
	saveDoc(t, s, "말투 규칙", "", "")
	phrase, ids := []string{"배포"}, []string{m.ID}
	like := func(x *wordIndex) float64 {
		t.Helper()
		r, err := x.read(s.db)
		if err != nil {
			t.Fatal(err)
		}
		return x.similarities(r, phrase, ids)[m.ID]
	}
	var used, cold wordIndex
	if v := like(&used); v <= 0 {
		t.Fatalf("전제: 처음 글의 유사도 %v", v)
	}
	if _, err := s.db.Exec(`UPDATE memories SET body='서버 배포 서버를 서버가 화면', updated_at=updated_at+1 WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	if now := mustGet(t, s, m.ID); now.Version != m.Version || now.UpdatedAt == m.UpdatedAt {
		t.Fatalf("전제: 버전 %d → %d, updated_at %d → %d", m.Version, now.Version, m.UpdatedAt, now.UpdatedAt)
	}
	before := used.kept.Load().docs[m.ID]
	if got, want := like(&used), like(&cold); got != want {
		t.Errorf("유사도 %v, 새 글의 유사도 %v", got, want)
	}
	if used.kept.Load().docs[m.ID] == before {
		t.Error("옛 글의 단어를 그대로 담아 두었다")
	}
}

// 단어 번호표의 글자는 기억 글 전체를 붙잡지 않고(사본), 같은 단어는 같은 번호를 쓴다.
func TestWordIndex_같은_단어는_기억이_달라도_한_번호다(t *testing.T) {
	var x wordIndex
	x.similarities(textRead(&x, map[string]string{"m1": "배포 서버", "m2": "서버를 배포가"}), []string{"배포"}, []string{"m1"})
	if len(x.numbers) != 2 {
		t.Fatalf("numbers %v", x.numbers)
	}
}

// 여러 고루틴이 함께 찾는 동안 같은 저장소와 다른 연결이 저장하고 고친다. -race로 돌린다.
func TestWordIndex_동시에_찾고_저장해도_맞는_결과를_낸다(t *testing.T) {
	s, _ := newTestStore(t)
	s.Now = time.Now
	other, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	steady := saveDoc(t, s, "배포 전에 드라이런", "서버 상태", "")
	edited := saveDoc(t, s, "서버 화면", "처음", "")
	for i := range 30 {
		filler(t, s, i)
	}
	in := FindInput{Query: "배포 드라이런", Queries: []string{"서버 상태"}, Related: true}

	// 1. 쓰는 이가 없을 때: 찬 저장소에서 한꺼번에 시작해도 모두 같은 결과다. 읽기는 연결이 하나라 차례로 돌므로, 읽기를
	// 마친 찾기들을 모두 모은 뒤에 풀어 단어 나누기와 계산이 실제로 겹치게 한다.
	const finders = 8
	want := findAll(t, other, in)
	var finds atomic.Int64
	var ready, wg sync.WaitGroup
	ready.Add(finders)
	s.rankStep = func() {
		if finds.Add(1) <= finders { // 고루틴마다 첫 찾기
			ready.Done()
			ready.Wait()
		}
	}
	for range finders {
		wg.Go(func() {
			for range 5 {
				got, err := s.FindScored(FindInput{Query: in.Query, Queries: in.Queries, Related: true, AllProjects: true, Limit: 1000})
				if err != nil || !sameHits(got, want) {
					t.Errorf("%v\n got %s\nwant %s", err, hitsText(got), hitsText(want))
					return
				}
			}
		})
	}
	wg.Wait()

	// 2. 쓰는 이가 있을 때: 늘 있는 기억은 늘 나오고, 점수는 뜻있는 범위 안이다.
	for g := range 6 {
		wg.Go(func() {
			for range 15 {
				hits, err := s.FindScored(FindInput{Query: in.Query, Queries: in.Queries, Related: g%3 != 0, AllProjects: true, Limit: 1000})
				if err != nil {
					t.Error(err)
					return
				}
				if !slices.ContainsFunc(hits, func(h Hit) bool { return h.Memory.ID == steady.ID }) {
					t.Errorf("늘 있는 기억이 빠졌다: %s", hitsText(hits))
				}
				for _, h := range hits {
					if !(h.Score > 0 && h.Score <= 1+wordSimWeight+synonymWeight) {
						t.Errorf("점수 %v", h.Score)
					}
				}
			}
		})
	}
	for g, w := range []*Store{s, other} {
		wg.Go(func() {
			for i := range 15 {
				if _, err := w.Save(SaveInput{Kind: KindFact, Title: fmt.Sprintf("동시 저장 %d-%d 서버", g, i), Body: strings.Repeat("배포 ", i), Scope: ScopeGlobal,
					Source: Source{Kind: SourceSession, Ref: "race"}}); err != nil {
					t.Error(err)
				}
				body := fmt.Sprintf("서버 상태 %d-%d", g, i)
				if _, err := w.Update(UpdateInput{ID: edited.ID, Body: &body}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	sameAsCold(t, s, "모두 끝난 뒤", in)
}
