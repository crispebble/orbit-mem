package memory

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// pile adds n events of kind, each with size bytes of data, as a server that kept them all did.
func pile(t *testing.T, s *Store, kind string, n, size int) {
	t.Helper()
	if _, err := s.db.Exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM i WHERE n<?)
		INSERT INTO events(at,day,kind,host,session,data) SELECT n,'2026-10-01',?,'h','s-'||n,? FROM i`, n, kind, `{"q":"`+strings.Repeat("a", size)+`"}`); err != nil {
		t.Fatal(err)
	}
}

func recordsOf(t *testing.T, s *Store, kind string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const findKind = EventToolPrefix + "memory_find"

func TestRoomEvents_부르기의_기록은_최근_것만_남고_크기가_멈춘다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	s.Room = upTo(1 << 40)
	record := func(kind string, n int) {
		t.Helper()
		for range n {
			if err := s.RecordEvent(Event{Kind: kind, Host: "h", Session: strings.Repeat("s", 200)}, map[string]any{"ok": true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	others := []string{EventMemoryLinked, EventMemoryUnlinked, EventProposalDecided, EventCorrection, EventMemoryUsed, "toolbox"}
	for _, kind := range others {
		record(kind, 3)
	}
	record(EventHostFail, 10)
	record(findKind, keptToolRecords)
	if got := recordsOf(t, s, findKind); got != keptToolRecords {
		t.Errorf("한도까지의 기록 %d", got)
	}
	if got := recordsOf(t, s, EventHostFail); got != 0 {
		t.Errorf("오래된 실패 기록 %d", got)
	}
	full := usedOf(t, s)
	record(findKind, 1500)
	if got := recordsOf(t, s, findKind); got != keptToolRecords {
		t.Errorf("한도를 넘긴 뒤의 기록 %d", got)
	}
	if now := usedOf(t, s); now > full+64<<10 {
		t.Errorf("크기가 멈추지 않았다: %d → %d", full, now)
	}
	var newest, last int64
	if err := s.db.QueryRow(`SELECT MIN(id), MAX(id) FROM events WHERE kind=?`, findKind).Scan(&newest, &last); err != nil || last-newest != keptToolRecords-1 {
		t.Errorf("남은 것이 최근 것이 아니다: %d~%d %v", newest, last, err)
	}
	for _, kind := range others {
		if got := recordsOf(t, s, kind); got != 3 {
			t.Errorf("%s가 %d건 남았다", kind, got)
		}
	}
}

func TestRoomEvents_로컬_저장소는_기록을_지우지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	pile(t, s, findKind, keptToolRecords+100, 10)
	if err := s.RecordEvent(Event{Kind: findKind}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(SaveInput{Kind: KindFact, Title: "사실", Scope: ScopeGlobal, Source: Source{Kind: SourceSession}}); err != nil {
		t.Fatal(err)
	}
	if got := recordsOf(t, s, findKind); got != keptToolRecords+101 {
		t.Errorf("남은 기록 %d", got)
	}
}

// 앞의 서버에서 쌓인 많은 기록: 한 번에 다 지우지 않고, 새 기록이 들어가지 못해도 지운 것은 남는다.
func TestRoomEvents_쌓인_기록은_나누어_지우고_찬_계정이_자리를_되찾는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	pile(t, s, EventMemoryLinked, 7000, 10) // 앞쪽이 지우지 않는 것뿐이어도 멈추지 않는다
	const piled = 12000
	pile(t, s, findKind, piled, 1000)
	full := usedOf(t, s)
	s.Room = upTo(full - 4<<20)
	save := func() error {
		_, err := s.Save(SaveInput{Kind: KindFact, Title: "새 사실", Scope: ScopeGlobal, Source: Source{Kind: SourceSession}})
		return err
	}
	if err := save(); !errors.Is(err, errNoRoom) {
		t.Fatalf("처음의 저장: %v", err)
	}
	last, calls := piled, 0
	for ; save() != nil; calls++ {
		if calls == 10 {
			t.Fatal("자리가 나지 않는다")
		}
		if err := s.RecordEvent(Event{Kind: findKind}, nil); err != nil {
			t.Fatal(err)
		}
		now := recordsOf(t, s, findKind)
		if last-now > toolRecordsBatch {
			t.Errorf("한 번에 %d건을 지웠다", last-now)
		}
		last = now
	}
	if calls == 0 {
		t.Error("저장 하나가 쌓인 것을 다 훑었다")
	}
	for range 5 {
		if err := s.RecordEvent(Event{Kind: findKind}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := recordsOf(t, s, findKind); got > keptToolRecords || got == 0 {
		t.Errorf("남은 기록 %d", got)
	}
	if got := recordsOf(t, s, EventMemoryLinked); got != 7000 {
		t.Errorf("다른 사건 %d", got)
	}
}

func TestRoomEvents_찬_계정에서도_옛_기록이_비킨_자리에_새_기록이_들어간다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	pile(t, s, findKind, keptToolRecords+500, 1000)
	s.Room = upTo(usedOf(t, s) - 100<<10)
	if err := s.RecordEvent(Event{Kind: EventToolPrefix + "memory_get"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := recordsOf(t, s, EventToolPrefix+"memory_get"); got != 1 {
		t.Errorf("새 기록 %d", got)
	}
}

// 최근 기록만으로도 작은 계정은 찬다. 기억을 쓸 자리가 없으면 기록이 비킨다.
func TestRoomEvents_기록은_기억의_자리를_먹지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	m := quoteSave(t, s, "배포는 아침에 한다", "배포 때")
	pile(t, s, EventMemoryLinked, 5, 10)
	long, n := strings.Repeat("긴 글 ", 3000), 0
	title := func() string { n++; return fmt.Sprintf("사실 %d", n) }
	for name, write := range map[string]func() error{
		"저장": func() error {
			_, err := s.Save(SaveInput{Kind: KindFact, Title: title(), Body: long, Scope: ScopeGlobal, Source: Source{Kind: SourceSession}})
			return err
		},
		"고침": func() error {
			body := title() + long
			_, err := s.Update(UpdateInput{ID: m.ID, Body: &body, Action: "edit"})
			return err
		},
		"들여오기": func() error {
			_, err := s.ImportWith(Memory{ID: NewID("m-"), Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: title(), Body: long}, "시험", false)
			return err
		},
	} {
		pile(t, s, findKind, 1000, 1000)
		s.Room = upTo(usedOf(t, s))
		if err := write(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		// 비켜도 모자라면 거절하고, 그때는 기록도 그대로다
		s.Room = upTo(1)
		before := recordsOf(t, s, findKind)
		pile(t, s, findKind, 10, 10)
		if err := write(); !errors.Is(err, errNoRoom) || recordsOf(t, s, findKind) != before+10 {
			t.Errorf("모자란 %s: %v, 기록 %d → %d", name, err, before, recordsOf(t, s, findKind))
		}
	}
	if got := recordsOf(t, s, EventMemoryLinked); got != 5 {
		t.Errorf("다른 사건 %d", got)
	}
}

func TestPruneToolRecords_끝까지_이어_부르면_최근_것만_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	pile(t, s, findKind, 12000, 10)
	pile(t, s, EventMemoryLinked, 5, 10)
	calls := 0
	for more := true; more; calls++ {
		var err error
		if more, err = s.PruneToolRecords(); err != nil || calls > 10 {
			t.Fatal(calls, err)
		}
	}
	if got := recordsOf(t, s, findKind); calls != 3 || got == 0 || got > keptToolRecords || recordsOf(t, s, EventMemoryLinked) != 5 {
		t.Errorf("%d번 부름, 남은 기록 %d", calls, got)
	}
	if more, err := s.PruneToolRecords(); more || err != nil {
		t.Error("더 지울 것이 없다", more, err)
	}
}
