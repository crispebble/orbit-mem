package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 한 번의 읽기가 기록하는 양의 상한(검토 M1). 요청 훅의 시간 한도(recall 1초)를 넘기면 트랜잭션이 되돌려져 같은 일이 요청마다
// 되풀이되고 그 말은 끝내 기록되지 않는다. 그래서 한 번에 기록하는 발언 수와 낱말 수에 상한을 두고, 상한에 걸리면 처리한 줄까지만
// 위치를 옮겨 다음 읽기가 그 뒤를 이어 읽는다.

// 발언이 상한보다 많은 큰 기록: 읽을 때마다 상한만큼 기록하고 위치가 앞으로 가며, 다음 읽기가 바로 그 뒤부터 이어 읽어 결국 모두
// 기록된다. 마지막 읽기는 More가 false다.
func TestTranscriptRead_큰_기록은_상한만큼씩_나눠_기록하고_다음_읽기가_이어_읽는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	var lines [][]byte
	for i := range 120 {
		lines = append(lines, said(fmt.Sprintf("큰 기록의 %d 번째 요청 글이다", i), i%60), filler(200))
	}
	writeLines(t, path, lines...)
	st, _ := os.Stat(path)
	s := testStore(t)
	r := Reader{MaxHeard: 50}
	var prev int64
	for i, want := range []int{50, 50, 20} {
		res := mustRead(t, r, s, "s-1", path)
		if !res.Applied || res.Heard != want || res.From != prev || res.More != (i < 2) {
			t.Fatalf("read %d: %+v (from %d)", i, res, prev)
		}
		cur, _, _ := s.TranscriptCursor(host, "s-1")
		if cur.Offset != res.To || (i < 2 && res.To >= st.Size()) || (i == 2 && res.To != st.Size()) {
			t.Fatalf("read %d: cursor %+v result %+v size %d", i, cur, res, st.Size())
		}
		prev = res.To
	}
	if n := uttCount(t, s); n != 120 {
		t.Fatalf("utterances %d", n)
	}
	for _, i := range []int{0, 49, 50, 99, 100, 119} {
		if !matched(t, s, "s-1", fmt.Sprintf("큰 기록의 %d 번째 요청 글이다", i)) {
			t.Fatalf("utterance %d not recorded", i)
		}
	}
	if res := mustRead(t, r, s, "s-1", path); res.Applied || res.Heard != 0 || res.More {
		t.Fatalf("after all: %+v", res)
	}
}

// 첫 읽기(끝에서 거슬러 읽기)도 상한에 걸리면 나눠 기록하고, 다음 읽기가 이어 읽는다.
func TestTranscriptRead_첫_읽기도_상한에_걸리면_이어_읽는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	var lines [][]byte
	for i := range 30 {
		lines = append(lines, said(fmt.Sprintf("첫 읽기의 %d 번째 요청 글이다", i), i))
	}
	writeLines(t, path, lines...)
	s := testStore(t)
	r := Reader{MaxHeard: 10}
	total := 0
	for range 3 {
		res := mustRead(t, r, s, "s-1", path)
		total += res.Heard
	}
	if total != 30 || uttCount(t, s) != 30 {
		t.Fatalf("heard %d utterances %d", total, uttCount(t, s))
	}
}

// 낱말 상한: 상한보다 긴 발언 하나는 혼자라도 기록한다(위치가 늘 앞으로 간다). 그 뒤 발언은 다음 읽기로 넘긴다.
func TestTranscriptRead_낱말_상한을_넘는_발언도_혼자서는_기록한다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	long := strings.TrimSpace(strings.Repeat("아주 긴 요청 ", 40))
	writeLines(t, path, said(long, 1), said("뒤따르는 짧은 요청이다", 2), said("그 뒤의 짧은 요청이다", 3))
	s := testStore(t)
	r := Reader{MaxWords: 30}
	if res := mustRead(t, r, s, "s-1", path); res.Heard != 1 || !res.More || !matched(t, s, "s-1", long) {
		t.Fatalf("first %+v", res)
	}
	if res := mustRead(t, r, s, "s-1", path); res.Heard != 2 || res.More {
		t.Fatalf("second %+v", res)
	}
}

// 한 줄의 발언(여러 답이 있는 질문 카드)은 나누지 않는다: 위치는 줄 경계에만 놓인다. 카드를 부른 줄과 답 줄 사이에서 자르지
// 않도록, 자르는 곳은 마지막으로 기록한 발언의 줄 바로 뒤다.
func TestTranscriptRead_한_줄의_발언은_나누지_않는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	res := map[string]any{
		"questions": []any{question("무엇을 함께 고칠까요?", true, "로그 정리", "시험 보강", "문서 고침")},
		"answers":   map[string]any{"무엇을 함께 고칠까요?": "로그 정리, 시험 보강, 문서 고침"},
	}
	writeLines(t, path, said("카드 앞의 요청 글이다", 1), askLine("t-1"), cardAnswer("t-1", res, nil), said("카드 뒤의 요청 글이다", 3))
	s := testStore(t)
	r := Reader{MaxHeard: 2}
	if got := mustRead(t, r, s, "s-1", path); got.Heard != 1 || !got.More {
		t.Fatalf("first %+v", got)
	}
	if got := mustRead(t, r, s, "s-1", path); got.Heard != 3 || !got.More {
		t.Fatalf("second %+v", got)
	}
	if got := mustRead(t, r, s, "s-1", path); got.Heard != 1 || got.More {
		t.Fatalf("third %+v", got)
	}
	if n := uttCount(t, s); n != 5 {
		t.Fatalf("utterances %d", n)
	}
}

// 기본 상한으로 큰 기록(발언 수백 개)을 읽어도 한 번의 읽기는 요청 훅의 시간 한도(1초) 안에서 끝난다. 느린 기계를 생각해
// 한도의 절반을 기준으로 둔다.
func TestTranscriptRead_기본_상한의_한_번_읽기는_요청_훅_한도_안에_끝난다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	var lines [][]byte
	for i := range 400 {
		lines = append(lines, said(fmt.Sprintf("%d 번째 요청 ", i)+strings.Repeat("낱말 ", 200), i%60), filler(2000))
	}
	writeLines(t, path, lines...)
	s := testStore(t)
	start := time.Now()
	res := mustRead(t, Reader{}, s, "s-1", path)
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("one read took %v: %+v", took, res)
	}
	if !res.Applied || !res.More || res.Heard == 0 {
		t.Fatalf("result %+v", res)
	}
}
