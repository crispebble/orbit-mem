package memory

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 대화 기록의 읽은 위치(계획 · 묻지 않고 알아서 하는 기억 관리 D2, T2, V-6·V-9). 발언은 모두 지어낸 중립 문구다.

func heard(text string, at time.Time) Heard { return Heard{Text: text, At: at} }

// 첫 읽기(읽은 위치 없음)는 위치를 만들고 들은 발언을 세션과 함께 남긴다. 위치에는 경로·바이트 위치·줄 표지와 앞 세션만 있고
// 원문은 없다.
func TestAdvanceTranscript_첫_읽기는_위치를_만들고_발언을_세션과_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	to := TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 120, Anchor: "60:ab", ParentSession: "s-0", ParentVia: "clear"}
	ok, err := s.AdvanceTranscript("claude", "s-1", nil, to, []Heard{heard("배포는 금요일 오후에 하지 마", c.t.Add(-time.Minute))})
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
	rows := uttRowsOf(t, s)
	if len(rows) != 1 || rows[0].host != "claude" || rows[0].session != "s-1" || rows[0].at != c.t.Add(-time.Minute).UnixMilli() {
		t.Fatalf("rows %+v", rows)
	}
	if m, _, err := s.MatchQuote("claude", "s-1", "배포는 금요일 오후에 하지 마"); err != nil || m != QuoteMatched {
		t.Fatalf("match %s %v", m, err)
	}
	// 다른 세션의 위치는 따로다.
	if _, found, err := s.TranscriptCursor("claude", "s-2"); err != nil || found {
		t.Fatalf("other session %v %v", found, err)
	}
}

// 비교 후 갱신: 읽기 시작 때 본 위치가 그대로일 때만 앞으로 간다. 이미 다른 쪽이 옮긴 위치(또는 이미 만든 위치)에 대고 쓰면
// 위치도 발언도 쓰지 않고 false다.
func TestAdvanceTranscript_본_위치가_바뀌었으면_아무것도_쓰지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	first := TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 100, Anchor: "50:aa"}
	if ok, err := s.AdvanceTranscript("claude", "s-1", nil, first, nil); err != nil || !ok {
		t.Fatalf("first %v %v", ok, err)
	}
	// 위치가 없다고 보고 쓴 두 번째 첫 읽기
	if ok, err := s.AdvanceTranscript("claude", "s-1", nil, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"},
		[]Heard{heard("첫 읽기 경합에서 진 쪽의 발언", c.t)}); err != nil || ok {
		t.Fatalf("second first read %v %v", ok, err)
	}
	// 낡은 위치(offset이 다르다)에 대고 쓴 읽기
	stale := first
	stale.Offset = 90
	if ok, err := s.AdvanceTranscript("claude", "s-1", &stale, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"},
		[]Heard{heard("낡은 위치에서 읽은 쪽의 발언", c.t)}); err != nil || ok {
		t.Fatalf("stale offset %v %v", ok, err)
	}
	// 표지가 다른 위치
	other := first
	other.Anchor = "50:cc"
	if ok, err := s.AdvanceTranscript("claude", "s-1", &other, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"}, nil); err != nil || ok {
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
	if ok, err := s.AdvanceTranscript("claude", "s-1", &got, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 300, Anchor: "70:bb"},
		[]Heard{heard("제대로 이어 읽은 발언이다", c.t)}); err != nil || !ok {
		t.Fatalf("advance %v %v", ok, err)
	}
	if got, _, _ := s.TranscriptCursor("claude", "s-1"); got.Offset != 300 {
		t.Fatalf("cursor %+v", got)
	}
}

// 두 프로세스(연결)가 같은 위치에서 같은 구간을 함께 읽고 쓰면 하나만 반영된다. 경합은 매번 다르게 엇갈리므로 여러 번
// 일으킨다. 진 쪽의 발언은 하나도 남지 않는다(발언과 위치가 한 트랜잭션이다).
func TestAdvanceTranscript_여러_연결이_같은_구간을_함께_써도_하나만_반영된다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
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
	at := time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)
	var from *TranscriptCursor
	for round := range 6 {
		to := TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: int64(100 * (round + 1)), Anchor: "10:r" + string(rune('a'+round))}
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				text := "경합 회차 " + string(rune('가'+round)) + " 연결 " + string(rune('A'+i)) + " 의 발언"
				ok, err := s.AdvanceTranscript("claude", "s-1", from, to, []Heard{heard(text, at)})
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
		if got := countRows(t, stores[0], "utterances"); got != round+1 {
			t.Fatalf("round %d: utterances %d", round, got)
		}
		cur, found, err := stores[0].TranscriptCursor("claude", "s-1")
		if err != nil || !found || cur.Offset != to.Offset || cur.Anchor != to.Anchor {
			t.Fatalf("round %d: cursor %+v %v %v", round, cur, found, err)
		}
		from = &cur
	}
}

// 발언 하나를 쓰지 못하면 위치도 옮기지 않는다(한 트랜잭션): 다음 읽기가 같은 구간을 다시 읽는다.
func TestAdvanceTranscript_발언을_못_쓰면_위치도_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	if _, err := s.DB().Exec(`CREATE TRIGGER no_utt BEFORE INSERT ON utterances WHEN NEW.full_hash <> '' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	ok, err := s.AdvanceTranscript("claude", "s-1", nil, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 100, Anchor: "50:aa"},
		[]Heard{heard("기록되지 못할 발언 하나", c.t)})
	if err == nil || ok || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("advance %v %v", ok, err)
	}
	if _, found, err := s.TranscriptCursor("claude", "s-1"); err != nil || found {
		t.Fatalf("cursor written without its utterances: %v %v", found, err)
	}
}

// 같은 세션에서 요청 훅이 이미 기록한 발언을 대화 기록에서 다시 읽으면 한 행이다(V-6). 줄 시각이 더 늦으면 at만 늦춘다.
func TestAdvanceTranscript_요청_훅이_기록한_발언은_한_행이다(t *testing.T) {
	s, c := newTestStore(t)
	record(t, s, "claude", "s-1", "로그 파일은 7일 지나면 지워도 돼", c.t)
	if ok, err := s.AdvanceTranscript("claude", "s-1", nil, TranscriptCursor{Path: "/w/t/s-1.jsonl", Offset: 10, Anchor: "10:aa"},
		[]Heard{heard("로그 파일은 7일 지나면 지워도 돼", c.t.Add(-time.Second)), heard("로그 파일은 7일 지나면 지워도 돼", c.t.Add(-2*time.Second))}); err != nil || !ok {
		t.Fatalf("advance %v %v", ok, err)
	}
	rows := uttRowsOf(t, s)
	if len(rows) != 1 || rows[0].at != c.t.UnixMilli() {
		t.Fatalf("rows %+v", rows)
	}
}

// 정리 재료가 그 세션의 대화 기록을 찾는 길: 읽은 위치의 경로다. 호스트가 비면 어느 호스트든 가장 최근에 읽은 것.
func TestTranscriptPath_읽은_위치의_경로를_준다(t *testing.T) {
	s, c := newTestStore(t)
	if p, err := s.TranscriptPath("claude", "s-1"); err != nil || p != "" {
		t.Fatalf("no cursor: %q %v", p, err)
	}
	if _, err := s.AdvanceTranscript("claude", "s-1", nil, TranscriptCursor{Path: "/w/t/a.jsonl", Offset: 1, Anchor: "1:a"}, nil); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	if _, err := s.AdvanceTranscript("other", "s-1", nil, TranscriptCursor{Path: "/w/t/b.jsonl", Offset: 1, Anchor: "1:b"}, nil); err != nil {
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
	if ok, err := s.AdvanceTranscript("claude", "", nil, TranscriptCursor{Path: "/w/t/a.jsonl", Offset: 1, Anchor: "1:a"}, nil); ok || !errors.Is(err, ErrNoSession) {
		t.Fatalf("advance %v %v", ok, err)
	}
}
