package memory

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 대화 기록의 읽은 위치(계획 · 묻지 않고 알아서 하는 기억 관리 D2, T2, V-6·V-9). 발언은 모두 지어낸 중립 문구다.

// 첫 읽기(읽은 위치 없음)는 위치를 만든다. 위치에는 경로·바이트 위치·줄 표지와 앞 세션만 있고 원문은 없다.
func TestAdvanceTranscript_첫_읽기는_위치를_만든다(t *testing.T) {
	s, c := newTestStore(t)
	to := TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 120, Anchor: "60:ab", ParentSession: "s-0", ParentVia: "clear"}
	ok, err := s.AdvanceTranscript("claude", "s-1", nil, to)
	if err != nil || !ok {
		t.Fatalf("advance %v %v", ok, err)
	}
	got, found, err := s.TranscriptCursor("claude", "s-1")
	if err != nil || !found {
		t.Fatalf("cursor %v %v", found, err)
	}
	want := to
	want.UpdatedAt = c.t.UnixMilli()
	if got != want {
		t.Fatalf("cursor %+v, want %+v", got, want)
	}
	// 다른 세션의 위치는 따로다.
	if _, found, err := s.TranscriptCursor("claude", "s-2"); err != nil || found {
		t.Fatalf("other session %v %v", found, err)
	}
}

// 비교 후 갱신: 읽기 시작 때 본 위치가 그대로일 때만 앞으로 간다. 이미 다른 쪽이 옮긴 위치(또는 이미 만든 위치)에 대고 쓰면
// 위치를 쓰지 않고 false다.
func TestAdvanceTranscript_본_위치가_바뀌었으면_아무것도_쓰지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	first := TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 100, Anchor: "50:aa"}
	if ok, err := s.AdvanceTranscript("claude", "s-1", nil, first); err != nil || !ok {
		t.Fatalf("first %v %v", ok, err)
	}
	// 위치가 없다고 보고 쓴 두 번째 첫 읽기
	if ok, err := s.AdvanceTranscript("claude", "s-1", nil, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"}); err != nil || ok {
		t.Fatalf("second first read %v %v", ok, err)
	}
	// 낡은 위치(offset이 다르다)에 대고 쓴 읽기
	stale := first
	stale.Offset = 90
	if ok, err := s.AdvanceTranscript("claude", "s-1", &stale, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"}); err != nil || ok {
		t.Fatalf("stale offset %v %v", ok, err)
	}
	// 표지가 다른 위치
	other := first
	other.Anchor = "50:cc"
	if ok, err := s.AdvanceTranscript("claude", "s-1", &other, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"}); err != nil || ok {
		t.Fatalf("stale anchor %v %v", ok, err)
	}
	if n := countRows(t, s, "utterances"); n != 0 {
		t.Fatalf("a losing read recorded %d utterances", n)
	}
	got, _, _ := s.TranscriptCursor("claude", "s-1")
	if got.Offset != 100 || got.Anchor != "50:aa" {
		t.Fatalf("cursor moved: %+v", got)
	}
	// 본 위치가 맞으면 옮긴다.
	if ok, err := s.AdvanceTranscript("claude", "s-1", &got, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"}); err != nil || !ok {
		t.Fatalf("advance %v %v", ok, err)
	}
	if got, _, _ := s.TranscriptCursor("claude", "s-1"); got.Offset != 300 {
		t.Fatalf("cursor %+v", got)
	}
}

// 두 프로세스(연결)가 같은 위치에서 같은 구간을 함께 읽고 쓰면 하나만 반영된다. 경합은 매번 다르게 엇갈리므로 여러 번
// 일으킨다.
func TestAdvanceTranscript_여러_연결이_같은_구간을_함께_써도_하나만_반영된다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	const n = 8
	var stores []*Store
	for range n {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stores = append(stores, s)
	}
	var from *TranscriptCursor
	for round := range 6 {
		to := TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: int64(100 * (round + 1)), Anchor: "10:r" + string(rune('a'+round))}
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ok, err := s.AdvanceTranscript("claude", "s-1", from, to)
				if err != nil {
					t.Error(err)
					return
				}
				if ok {
					wins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("round %d: %d writers won", round, wins.Load())
		}
		cur, found, err := stores[0].TranscriptCursor("claude", "s-1")
		if err != nil || !found || cur.Offset != to.Offset || cur.Anchor != to.Anchor {
			t.Fatalf("round %d: cursor %+v %v %v", round, cur, found, err)
		}
		from = &cur
	}
}

// 정리 재료가 그 세션의 대화 기록을 찾는 길: 읽은 위치의 경로다. 호스트가 비면 어느 호스트든 가장 최근에 읽은 것.
func TestTranscriptPath_읽은_위치의_경로를_준다(t *testing.T) {
	s, c := newTestStore(t)
	if p, err := s.TranscriptPath("claude", "s-1"); err != nil || p != "" {
		t.Fatalf("no cursor: %q %v", p, err)
	}
	if _, err := s.AdvanceTranscript("claude", "s-1", nil, TranscriptCursor{Path: "/w/t/a.jsonl", Offset: 1, Anchor: "1:a"}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	if _, err := s.AdvanceTranscript("other", "s-1", nil, TranscriptCursor{Path: "/w/t/b.jsonl", Offset: 1, Anchor: "1:b"}); err != nil {
		t.Fatal(err)
	}
	if p, err := s.TranscriptPath("claude", "s-1"); err != nil || p != "/w/t/a.jsonl" {
		t.Fatalf("claude: %q %v", p, err)
	}
	if p, err := s.TranscriptPath("", "s-1"); err != nil || p != "/w/t/b.jsonl" {
		t.Fatalf("any host: %q %v", p, err)
	}
}

// 세션이 빈 위치는 모든 세션이 한 줄을 나눠 쓰게 된다: 받지 않는다.
func TestAdvanceTranscript_세션이_없으면_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	if ok, err := s.AdvanceTranscript("claude", "", nil, TranscriptCursor{Path: "/w/t/a.jsonl", Offset: 1, Anchor: "1:a"}); ok || !errors.Is(err, ErrNoSession) {
		t.Fatalf("advance %v %v", ok, err)
	}
}
