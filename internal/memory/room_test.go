package memory

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

var errNoRoom = errors.New("자리가 없다")

// upTo is a Room of limit bytes.
func upTo(limit int64) func(int64) error {
	return func(used int64) error {
		if used > limit {
			return errNoRoom
		}
		return nil
	}
}

func usedOf(t *testing.T, s *Store) int64 {
	t.Helper()
	n, err := s.Used()
	if err != nil || n <= 0 {
		t.Fatal(n, err)
	}
	return n
}

func rowsIn(t *testing.T, s *Store, table string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// kept is what a write that was undone must leave as it is.
func kept(t *testing.T, s *Store) [6]int {
	t.Helper()
	var out [6]int
	for i, table := range []string{"memories", "memory_versions", "ledger", "sources", "memory_links", "events"} {
		out[i] = rowsIn(t, s, table)
	}
	return out
}

func TestRoom_넘치는_쓰기는_어느_길이든_되돌린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	m := quoteSave(t, s, "배포는 아침에 한다", "배포 때")
	other := quoteSave(t, s, "이을 기억", "이을 것")
	_, change, err := s.SetPin(other.ID, true, Who{})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("긴 글 ", 3000)
	writes := map[string]func() error{
		"저장": func() error {
			_, err := s.Save(SaveInput{Kind: KindFact, Title: "새 사실", Body: long, Scope: ScopeGlobal, Source: Source{Kind: SourceSession}})
			return err
		},
		"고침": func() error { _, err := s.Update(UpdateInput{ID: m.ID, Body: &long, Action: "edit"}); return err },
		"확인": func() error { _, err := s.Reviewed(m.ID, Who{}); return err },
		"핵심": func() error { _, _, err := s.SetPin(m.ID, true, Who{}); return err },
		"이음": func() error {
			_, _, err := s.Link(LinkInput{From: m.ID, To: other.ID, Origin: LinkOriginUser})
			return err
		},
		"되돌림": func() error { _, err := s.Revert(change, Who{}); return err },
		"들여오기": func() error {
			_, err := s.ImportWith(Memory{ID: NewID("m-"), Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: "들여온 사실", Body: long}, "시험", false)
			return err
		},
	}
	before, full := kept(t, s), usedOf(t, s)
	for name, write := range writes {
		s.Room = upTo(full - 1)
		if err := write(); !errors.Is(err, errNoRoom) {
			t.Errorf("찬 저장소의 %s: %v", name, err)
		}
	}
	// 쓴 뒤의 크기로 본다: 지금은 자리가 있어도 넘치게 만드는 쓰기는 남지 않는다
	s.Room = upTo(full)
	for _, name := range []string{"저장", "고침", "들여오기"} {
		if err := writes[name](); !errors.Is(err, errNoRoom) {
			t.Errorf("넘치게 만드는 %s: %v", name, err)
		}
	}
	if after := kept(t, s); after != before || usedOf(t, s) != full {
		t.Errorf("거절했는데 바뀌었다: %v → %v, %d → %d", before, after, full, usedOf(t, s))
	}
	s.Room = upTo(1 << 40)
	for _, name := range []string{"핵심", "확인", "이음", "되돌림", "저장", "들여오기", "고침"} { // 길게 고친 뒤에는 핵심에 들지 못한다
		if err := writes[name](); err != nil {
			t.Errorf("자리가 있을 때의 %s: %v", name, err)
		}
	}
}

func TestRoom_완전히_지우기는_묻지_않고_지우면_자리가_난다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	var ids []string
	for _, title := range []string{"하나", "둘", "셋", "넷", "다섯"} {
		m, err := s.Save(SaveInput{Kind: KindFact, Title: title, Body: strings.Repeat(title+" ", 3000), Scope: ScopeGlobal, Source: Source{Kind: SourceSession}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	full := usedOf(t, s)
	s.Room = upTo(full - 1)
	if _, err := s.Forget(ForgetInput{IDs: ids, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if now := usedOf(t, s); now >= full {
		t.Errorf("지웠는데 자리가 나지 않았다: %d → %d", full, now)
	}
	if _, err := s.Save(SaveInput{Kind: KindFact, Title: "다시", Scope: ScopeGlobal, Source: Source{Kind: SourceSession}}); err != nil {
		t.Errorf("지운 뒤의 저장: %v", err)
	}
}

// 사건은 버리고 그것을 남긴 일은 이어 간다: 기록하지 못했다고 찾기가 실패하면 안 된다.
func TestRoom_자리가_없으면_사건만_버린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	full := usedOf(t, s)
	s.Room = upTo(full)
	for range 20 {
		if err := s.RecordEvent(Event{Kind: "tool.memory_find", Session: strings.Repeat("가", 30000)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := rowsIn(t, s, "events"); n != 0 || usedOf(t, s) != full {
		t.Errorf("사건 %d건, 크기 %d → %d", n, full, usedOf(t, s))
	}
	s.Room = upTo(1 << 40)
	if err := s.RecordEvent(Event{Kind: "tool.memory_find"}, nil); err != nil || rowsIn(t, s, "events") != 1 {
		t.Errorf("자리가 있는데 남지 않았다: %v", err)
	}
}

func TestRemovalRoom_치우기만_따로_묻고_이미_치운_것은_저장처럼_본다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	m := quoteSave(t, s, "치울 기억", "치울 것")
	removed, asked := StateRemoved, 0
	remove := func() error {
		_, err := s.Update(UpdateInput{ID: m.ID, State: &removed, Action: "remove", Reason: "낡음"})
		return err
	}
	s.Room = upTo(0)
	if err := remove(); !errors.Is(err, errNoRoom) {
		t.Fatalf("RemovalRoom이 없을 때: %v", err)
	}
	s.RemovalRoom = func(int64) error { asked++; return errNoRoom }
	if err := remove(); !errors.Is(err, errNoRoom) || asked != 1 {
		t.Fatalf("RemovalRoom이 막을 때: %v, 물음 %d", err, asked)
	}
	s.RemovalRoom = func(int64) error { return nil }
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	before := kept(t, s)
	for range 3 { // 되풀이해 늘릴 수 없다
		if err := remove(); !errors.Is(err, errNoRoom) {
			t.Errorf("이미 치운 기억: %v", err)
		}
	}
	body := "바뀐 글"
	if _, err := s.Update(UpdateInput{ID: m.ID, Body: &body, Action: "edit"}); !errors.Is(err, errNoRoom) {
		t.Errorf("고침: %v", err)
	}
	if after := kept(t, s); after != before {
		t.Errorf("%v → %v", before, after)
	}
}

// 저마다 자리가 있다고 보고 함께 쓰는 일이 없다: 크기는 쓴 트랜잭션 안에서, 쓰기 잠금을 쥔 채 잰다.
func TestRoom_여럿이_함께_저장해도_한도를_넘지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	stores := make([]*Store, 8) // 요청마다 저장소를 따로 여는 서버처럼 연결을 나눈다
	for i := range stores {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stores[i] = s
	}
	limit := usedOf(t, stores[0]) + 300<<10
	var saved, refused atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, s := range stores {
		s.Room = upTo(limit)
		wg.Go(func() {
			<-start
			for n := range 5 {
				_, err := s.Save(SaveInput{Kind: KindFact, Title: fmt.Sprintf("사실 %d-%d", i, n), Body: strings.Repeat(fmt.Sprintf("글%d%d ", i, n), 2500),
					Scope: ScopeGlobal, Source: Source{Kind: SourceSession}})
				switch {
				case err == nil:
					saved.Add(1)
				case errors.Is(err, errNoRoom):
					refused.Add(1)
				default:
					t.Error(err)
				}
			}
		})
	}
	close(start)
	wg.Wait()
	if used := usedOf(t, stores[0]); used > limit || saved.Load() == 0 || refused.Load() == 0 || rowsIn(t, stores[0], "memories") != int(saved.Load()) {
		t.Errorf("크기 %d, 한도 %d, 저장 %d, 거절 %d, 기억 %d", used, limit, saved.Load(), refused.Load(), rowsIn(t, stores[0], "memories"))
	}
}

// 기억은 들어갔는데 어긋난다는 표시만 말없이 빠지면, 사람이 볼 목록에서 그 쌍이 사라진다.
func TestRoom_저장이_들어가면_어긋남_표시도_함께_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	rule := quoteSave(t, s, "배포는 아침에 한다", "배포 때")
	in := func(title string) SaveInput {
		return SaveInput{Kind: KindFact, Title: title, Scope: ScopeGlobal, Source: Source{Kind: SourceSession}, ConflictsWith: []string{rule.ID}}
	}
	// 저장이 한도를 꼭 채운 때를 만든다: 저장이 묻는 크기를 그대로 한도로 삼는다
	limit := int64(0)
	s.Room = func(used int64) error {
		if limit == 0 {
			limit = used
		}
		return upTo(limit)(used)
	}
	marks := 0
	for i := range 40 { // 표시가 새 쪽을 얻는 때가 적어도 한 번 있다
		limit = 0
		if _, err := s.Save(in(fmt.Sprintf("밤 배포 기록 %d", i))); err != nil {
			t.Fatal(err)
		}
		marks++
		if n := rowsIn(t, s, "audit_flags"); n != marks {
			t.Fatalf("%d번째 저장 뒤의 표시 %d", i, n)
		}
	}
	// 표시가 넘길 수 있는 만큼에는 끝이 있다
	limit = usedOf(t, s) - markSlack - 1
	if _, err := s.FlagConflict(rule.ID, anyFact(t, s), "어긋남", Who{}); !errors.Is(err, errNoRoom) {
		t.Errorf("한도를 많이 넘긴 계정의 표시: %v", err)
	}
}

// anyFact is the id of a memory that is there.
func anyFact(t *testing.T, s *Store) (id string) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT id FROM memories WHERE kind=? LIMIT 1`, KindFact).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
