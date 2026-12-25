package bench_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/bench"
	"github.com/crispebble/orbit-mem/internal/bench/paths"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// scaleDistractors is how many generated memories the scale test mixes into the public set: with the public
// memories the store is about as big as a store in real use.
const scaleDistractors = 1000

// scaleWords are common words of work talk. The generated memories hold them at random, so a request shares
// words with many of them by chance, as with a real store.
var scaleWords = strings.Fields(`배포 운영 확인 절차 설정 문서 서버 화면 버튼 결제 로그인 권한 계정 알림 메일 검색 목록 저장 삭제 수정
	추가 요청 응답 오류 에러 로그 기록 시험 테스트 빌드 병합 브랜치 커밋 리뷰 코드 함수 모듈 설계 구조 규칙 결정 방식 순서 기준
	이름 제목 본문 내용 파일 폴더 경로 버전 릴리스 일정 회의 담당 공유 보고 정리 작업 이슈 상태 변경 원인 결과 대상 범위 시간
	날짜 주기 비용 성능 용량 백업 복구 이전 데이터 테이블 컬럼 색인 쿼리 캐시 큐 토큰 세션 쿠키 키 값 옵션 환경 컨테이너 이미지
	도구 명령 스크립트 자동 수동 검사 검증 승인 거절 취소 재시도 제한 분당 번역 접근성 모바일 브라우저
	api deploy build test server client config token cache queue schema migrate backup log error review commit merge release`)

// scaleTails end a word as in running text.
var scaleTails = []string{"", "", "", "은", "는", "을", "를", "이", "가", "에", "로", "의", "와", "도", "한다", "했다", "하기"}

// scaleMemories are n generated memories, the same for the same seed. Their titles hold common work words, their
// bodies half common words and half bodyWords (the words the memories of the set themselves use), so a long body
// holds most words of most requests, as long real memories do. The body lengths follow the shape of a
// real store: most are around 400 characters, about one in ten is over 800 and a few are thousands, up to
// about 10,000.
func scaleMemories(seed int64, n int, bodyWords []string) []bench.MemorySpec {
	rng := rand.New(rand.NewSource(seed))
	word := func() string { return scaleWords[rng.Intn(len(scaleWords))] }
	bodyWord := func() string {
		if rng.Intn(2) == 0 {
			return word()
		}
		return bodyWords[rng.Intn(len(bodyWords))]
	}
	kinds := []string{memory.KindFact, memory.KindLesson, memory.KindDecision}
	out := make([]bench.MemorySpec, n)
	for i := range out {
		var length int
		switch p := rng.Intn(100); {
		case p < 75:
			length = 200 + rng.Intn(400)
		case p < 92:
			length = 600 + rng.Intn(300)
		case p < 98:
			length = 1000 + rng.Intn(2000)
		default:
			length = 5000 + rng.Intn(5000)
		}
		var body strings.Builder
		for chars := 0; chars < length; {
			w := bodyWord() + scaleTails[rng.Intn(len(scaleTails))] + " "
			body.WriteString(w)
			chars += utf8.RuneCountInString(w)
		}
		out[i] = bench.MemorySpec{
			Key:   fmt.Sprintf("scale-%04d", i),
			Kind:  kinds[rng.Intn(len(kinds))],
			Scope: memory.ScopeGlobal,
			Title: fmt.Sprintf("%s %s %s %d", word(), word(), word(), i),
			Body:  strings.TrimSpace(body.String()),
		}
	}
	return out
}

// 규모 시험: 기억이 많고 긴 본문이 섞여도 찾기가 정답을 상위 8개 안에 둔다. 공개 묶음만으로는 기억이 적고 본문이 짧아
// 긴 기억이 아무 요청에나 앞서는 결함이 보이지 않는다.
func TestScale_긴_본문_기억_1000개가_섞여도_정답이_찾기_상위_8개에_든다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	// minTop8 is the share of answered requests whose whole answer the find keeps in its first 8. The score that
	// did not look at lengths kept 39 of 84 (46%) here; memory_find (keywords, word similarity, synonyms) 78 (93%).
	const minTop8 = 0.80
	// minRecall is the share of them the request recall brings, sure and candidate lines together. The sure tier
	// alone brings 69 of 84 (82%) here, both tiers 71 of 84 (85%): without the candidate tier this fails.
	const minRecall = 0.83
	fixHome(t)
	set, err := bench.Read(publicSet)
	if err != nil {
		t.Fatal(err)
	}
	var words []string // the words of the set's own memories, in file order
	for _, m := range set.Memories {
		words = append(words, strings.Fields(m.Title+" "+m.Body)...)
	}
	set.Memories = append(set.Memories, scaleMemories(1, scaleDistractors, words)...)
	set.Cases = slices.DeleteFunc(set.Cases, func(c bench.Case) bool {
		return c.CaseKind() != bench.KindRequest || c.Prompt == "" || len(c.Expect) == 0
	})
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rep, err := bench.Run(p, factory(t, paths.Current))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for _, c := range p.Set.Cases {
		want[c.ID] = c.Expect
	}
	var found, total int
	var missed []string
	for _, r := range rep.Runs[0].Cases {
		total++
		if slices.ContainsFunc(want[r.ID], func(id string) bool { return !slices.Contains(r.Found, id) }) {
			missed = append(missed, r.ID)
			continue
		}
		found++
	}
	q := rep.Runs[0].All.Requests
	if q.Tiers == nil {
		t.Fatal("요청 회상에 후보 줄이 하나도 없습니다")
	}
	sure := fmt.Sprintf("%d/%d", q.Tiers.SureHit.Num, q.Tiers.SureHit.Den)
	// 후보 단이 정답을 더 가져오지 않으면 합친 적중은 확실한 단만의 적중과 같다.
	if q.Tiers.SureHit.Num >= q.Hit.Num {
		t.Errorf("확실한 단만의 적중 %s가 합친 적중 %d/%d보다 적지 않습니다", sure, q.Hit.Num, q.Hit.Den)
	}
	t.Logf("top 8: %d/%d, recall %d/%d (sure %s), missed %v", found, total, q.Hit.Num, q.Hit.Den, sure, missed)
	if total == 0 || float64(found)/float64(total) < minTop8 {
		t.Errorf("정답이 상위 8개에 든 요청 %d/%d, 기준 %.0f%% 이상", found, total, minTop8*100)
	}
	if q.Hit.Value == nil || *q.Hit.Value < minRecall {
		t.Errorf("요청 회상(확실한 줄과 후보 줄) 적중 %d/%d, 기준 %.0f%% 이상", q.Hit.Num, q.Hit.Den, minRecall*100)
	}
}

// paddedBodies are ms with every body made about length characters: common work words around the body, the
// same for the same seed.
func paddedBodies(seed int64, ms []bench.MemorySpec, length int) []bench.MemorySpec {
	rng := rand.New(rand.NewSource(seed))
	out := slices.Clone(ms)
	for i := range out {
		var head, tail strings.Builder
		for chars := utf8.RuneCountInString(out[i].Body); chars < length; {
			w := scaleWords[rng.Intn(len(scaleWords))] + scaleTails[rng.Intn(len(scaleTails))] + " "
			if rng.Intn(2) == 0 {
				head.WriteString(w)
			} else {
				tail.WriteString(w)
			}
			chars += utf8.RuneCountInString(w)
		}
		out[i].Body = strings.TrimSpace(head.String() + out[i].Body + " " + tail.String())
	}
	return out
}

// toolHits are the tool cases of the public set, with memories as given, that brought every expected memory.
func toolHits(t *testing.T, memories func([]bench.MemorySpec) []bench.MemorySpec) []string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	set, err := bench.Read(publicSet)
	if err != nil {
		t.Fatal(err)
	}
	set.Memories = memories(set.Memories)
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rep, err := bench.Run(p, factory(t, paths.Current))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for _, c := range p.Set.Cases {
		want[c.ID] = c.Expect
	}
	var hits []string
	for _, r := range rep.Runs[0].Cases {
		if r.Tool == nil || len(want[r.ID]) == 0 {
			continue
		}
		if !slices.ContainsFunc(want[r.ID], func(id string) bool { return !slices.Contains(r.Tool.IDs, id) }) {
			hits = append(hits, r.ID)
		}
	}
	return hits
}

// 공개 묶음의 본문은 거의 비어 있어, 도구 입력 문이 본문 길이에 따라 기억을 막아도 보이지 않는다. 실제 본문 길이(약 400자)로
// 채워도 도구 직전에 정답이 오는 사례가 같아야 한다.
func TestScale_본문을_약_400자로_채워도_도구_적중이_같다(t *testing.T) {
	fixHome(t)
	plain := toolHits(t, func(ms []bench.MemorySpec) []bench.MemorySpec { return ms })
	padded := toolHits(t, func(ms []bench.MemorySpec) []bench.MemorySpec { return paddedBodies(1, ms, 400) })
	t.Logf("tool hits: %d plain, %d padded", len(plain), len(padded))
	if len(plain) == 0 || !slices.Equal(plain, padded) {
		t.Errorf("도구 적중: 채우기 전 %v, 채운 뒤 %v", plain, padded)
	}
}

// taskIDs are the expected memories the delegated recall brought, "<case> <id>" per memory, over the holdout set
// with memories as given.
func taskIDs(t *testing.T, memories func([]bench.MemorySpec) []bench.MemorySpec) []string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	set, err := bench.Read(holdoutSet)
	if err != nil {
		t.Fatal(err)
	}
	set.Memories = memories(set.Memories)
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rep, err := bench.Run(p, factory(t, paths.Current))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for _, c := range p.Set.Cases {
		want[c.ID] = c.Expect
	}
	var got []string
	for _, r := range rep.Runs[0].Cases {
		if r.Sub == nil {
			continue
		}
		for _, id := range want[r.ID] {
			if slices.Contains(r.Sub.IDs, id) {
				got = append(got, r.ID+" "+id)
			}
		}
	}
	return got
}

// 긴 본문은 그 기억의 점수를 낮춘다. 위임 회상의 점수 문턱(taskRecallMinScore)이 그 때문에 제목·본문에 걸리던 기억을 떨어뜨리면
// 안 된다: 본문 뒤에 위임 글과 겹치지 않는 낱말을 붙여 약 4,000자로 늘려도 위임에 오는 정답이 같아야 한다.
func TestScale_본문이_약_4000자로_길어져도_위임_적중이_같다(t *testing.T) {
	fixHome(t)
	long := func(ms []bench.MemorySpec) []bench.MemorySpec {
		out := slices.Clone(ms)
		for i := range out {
			if out[i].Pinned { // 상시 핵심은 글자 한도가 있다
				continue
			}
			var b strings.Builder
			b.WriteString(out[i].Body)
			for n, chars := 0, utf8.RuneCountInString(out[i].Body); chars < 4000; n++ {
				w := fmt.Sprintf(" zz%dq%d", i, n)
				b.WriteString(w)
				chars += len(w)
			}
			out[i].Body = strings.TrimSpace(b.String())
		}
		return out
	}
	plain := taskIDs(t, func(ms []bench.MemorySpec) []bench.MemorySpec { return ms })
	padded := taskIDs(t, long)
	t.Logf("delegated hits: %d plain, %d long", len(plain), len(padded))
	if len(plain) == 0 || !slices.Equal(plain, padded) {
		t.Errorf("위임 적중: 늘리기 전 %v, 늘린 뒤 %v", plain, padded)
	}
}
