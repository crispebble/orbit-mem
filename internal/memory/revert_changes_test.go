package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 화면의 단추가 부르는 함께 되돌리기(revert_changes.go)와 되살리기(RestoreSeen)다.

// seenNowOf는 화면이 지금 보이는 대로의 first다.
func seenNowOf(t *testing.T, s *Store, first ...string) []SeenChange {
	t.Helper()
	standings := Standings(headsOf(t, s))
	var out []SeenChange
	for _, id := range first {
		st, ok := standings[id]
		if !ok {
			t.Fatalf("%s는 첫 변경이 아니다", id)
		}
		out = append(out, SeenChange{id, st.Last.ID})
	}
	return out
}

// mustFlip은 first를 모두 되돌리거나(redo면 다시 적용하거나) 하나도 남기지 않았는지 본다.
func mustFlip(t *testing.T, s *Store, redo bool, first ...string) ChangesReverted {
	t.Helper()
	got, err := s.RevertChanges(ChangesRevert{Changes: seenNowOf(t, s, first...), Redo: redo}, webWho)
	if err != nil {
		t.Fatalf("redo=%v: %v", redo, err)
	}
	standings := Standings(headsOf(t, s))
	for _, id := range first {
		if standings[id].Live != redo {
			t.Errorf("redo=%v: %s의 Live %v", redo, id, standings[id].Live)
		}
	}
	if got.Already || len(got.Passed)+len(got.Stuck) != 0 || len(got.Changes) != len(first) {
		t.Errorf("redo=%v: %+v", redo, got)
	}
	return got
}

// refusedWhole은 in이 거절되고 DB의 어느 줄도 바뀌지 않았는지 본다.
func refusedWhole(t *testing.T, s *Store, in ChangesRevert) error {
	t.Helper()
	before := allRows(t, s)
	got, err := s.RevertChanges(in, webWho)
	if err == nil || got.Already || len(got.Changes) > 0 {
		t.Errorf("거절하지 않았다: %+v", got)
	}
	sameTables(t, "거절", before, allRows(t, s))
	return err
}

// held는 기억마다 지금 선 것이다. 번호와 때는 뺀다.
func held(t *testing.T, s *Store) map[string]string {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range ms {
		m = mustGet(t, s, m.ID)
		var links []string
		for _, l := range m.Links {
			links = append(links, l.MemoryID)
		}
		slices.Sort(links)
		out[m.ID] = fmt.Sprintf("%s/%s/%q/%q/핵심 %v/대체 %s/연결 %v/출처 %d/%s", m.State, m.Topic, m.Title, m.Body, m.Pinned, m.SupersededBy, links, len(m.Sources), m.Trust)
	}
	return out
}

func sameHeldNow(t *testing.T, what string, want, got map[string]string) {
	t.Helper()
	for id := range want {
		if got[id] != want[id] {
			t.Errorf("%s: %s\n지금   %s\n바라는 %s", what, id, got[id], want[id])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s: 기억 %d개, 바라는 것 %d개", what, len(got), len(want))
	}
}

// sessionEdit은 session이 기억 id의 본문을 고친 것이다.
func sessionEdit(session, id, body string) func(*Store) error {
	return updateAs(UpdateInput{ID: id, Body: &body, Who: aiIn(session)})
}

// savedIn은 session이 저장한 것이다.
func savedIn(session string, in SaveInput) func(*Store) error {
	in.Who = aiIn(session)
	return func(s *Store) error { _, _, err := s.SaveWith(in); return err }
}

// threeChanges는 세션 s-1의 저장, 고침, 대체다.
func threeChanges(t *testing.T, s *Store, c *clock) (first []string) {
	t.Helper()
	seedMemory(t, s, oldID, fact("배포 시간", "금요일 오후", "배포 시간"))
	seedMemory(t, s, cID, fact("빌드 서버", "b1", "빌드 서버"))
	for _, run := range []func(*Store) error{
		savedIn("s-1", fact("시험 DB", "지우지 않는다", "시험 DB")),
		sessionEdit("s-1", cID, "b2"),
		savedIn("s-1", fact("배포 시간", "화요일 오전", "배포 시간")),
	} {
		c.t = c.t.Add(time.Minute)
		first = append(first, changeBy(t, s, run))
	}
	return first
}

func TestRevertChanges_고침을_되돌리고_다시_적용하기를_되풀이해도_같다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	for range 3 {
		c.t = c.t.Add(time.Minute)
		done := mustFlip(t, s, false, edit)
		bodyIs(oldID, "바탕")(t, s)
		if e := mustLine(t, s, done.ChangeID); e.Channel != ChannelWeb || e.Connection != webWho.Connection {
			t.Errorf("줄의 통로 %q 연결 %q", e.Channel, e.Connection)
		}
		c.t = c.t.Add(time.Minute)
		mustFlip(t, s, true, edit)
		bodyIs(oldID, "고친 글")(t, s)
	}
}

func TestRevertChanges_세션의_변경_셋을_모두_되돌리고_다시_적용한다(t *testing.T) {
	for name, single := range map[string]bool{"그대로": false, "하나만 되돌렸다가 다시 적용한 뒤": true} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			first := threeChanges(t, s, c)
			applied, rows := held(t, s), len(Standings(headsOf(t, s)))
			if single {
				for _, id := range first {
					mustFlip(t, s, false, id)
					mustFlip(t, s, true, id)
				}
				sameHeldNow(t, "하나씩 되돌렸다가 다시 적용", applied, held(t, s))
			}
			for range 2 {
				c.t = c.t.Add(time.Minute)
				mustFlip(t, s, false, first...)
				now := currentValues(t, s)
				if len(now) != 2 || now[oldID].body != "금요일 오후" || now[cID].body != "b1" {
					t.Fatalf("되돌린 뒤 %v", now)
				}
				c.t = c.t.Add(time.Minute)
				mustFlip(t, s, true, first...)
				sameHeldNow(t, "다시 적용", applied, held(t, s))
			}
			if got := len(Standings(headsOf(t, s))); got != rows {
				t.Errorf("첫 변경이 %d개에서 %d개가 됐다", rows, got)
			}
		})
	}
}

func TestRevertChanges_같은_기억을_거듭_고친_것도_따로_되돌린_것과_함께_다시_적용한다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	one, two := changeBy(t, s, sessionEdit("s-1", oldID, "하나")), changeBy(t, s, sessionEdit("s-1", oldID, "둘"))
	mustFlip(t, s, false, two)
	bodyIs(oldID, "하나")(t, s)
	// 앞의 것만 남았다. 이미 되돌린 것을 함께 불러도 그것은 그대로 둔다
	got, err := s.RevertChanges(ChangesRevert{Changes: seenNowOf(t, s, one, two)}, webWho)
	if err != nil || !slices.Equal(got.Reverted, []string{one}) {
		t.Fatalf("%+v %v", got, err)
	}
	bodyIs(oldID, "바탕")(t, s)
	mustFlip(t, s, true, two, one) // 청에 적힌 차례는 결과를 바꾸지 않는다
	bodyIs(oldID, "둘")(t, s)
}

// 만료가 지난 뒤의 되돌리기는 만료일을 새로 준다. 그래서 따로 되돌렸다 다시 적용한 사슬은 내용만으로는 앞의 변경과 이어지지 않는다.
func TestRevertChanges_만료일이_새로_잡힌_사슬도_함께_되돌린다(t *testing.T) {
	s, c := newTestStore(t)
	in := fact("기억", "바탕", "")
	in.Retention, in.TTLDays = RetentionVolatile, 3
	seedMemory(t, s, oldID, in)
	one, two := changeBy(t, s, sessionEdit("s-1", oldID, "하나")), changeBy(t, s, sessionEdit("s-1", oldID, "둘"))
	c.t = c.t.AddDate(0, 0, 10)
	got := mustFlip(t, s, false, two)
	if !slices.Equal(got.ExpiryReset, []string{oldID}) {
		t.Fatalf("만료일이 그대로다: %+v", got)
	}
	mustFlip(t, s, true, two)
	mustFlip(t, s, false, one, two)
	bodyIs(oldID, "바탕")(t, s)
	mustFlip(t, s, true, one, two)
	bodyIs(oldID, "둘")(t, s)
}

// 이미 되돌려진 변경은 청에 없어도 그 세션의 것으로 읽는다: 그 되돌리기가 만료일이나 핵심 자리를 다르게 남겼어도 앞의 변경과 이어진다.
func TestRevertChanges_부르지_않은_되돌려진_변경이_만료일이나_핵심을_바꿔_두었어도_된다(t *testing.T) {
	for _, k := range []struct {
		name string
		run  func(t *testing.T, s *Store, c *clock) (one, two string)
	}{
		{"만료일", func(t *testing.T, s *Store, c *clock) (one, two string) {
			in := fact("기억", "바탕", "")
			in.Retention, in.TTLDays = RetentionVolatile, 3
			seedMemory(t, s, oldID, in)
			one, two = changeBy(t, s, sessionEdit("s-1", oldID, "하나")), changeBy(t, s, sessionEdit("s-1", oldID, "둘"))
			c.t = c.t.AddDate(0, 0, 10)
			if got := mustFlip(t, s, false, two); len(got.ExpiryReset) != 1 {
				t.Fatalf("만료일이 그대로다: %+v", got)
			}
			return one, two
		}},
		{"핵심", func(t *testing.T, s *Store, c *clock) (one, two string) {
			seedMemory(t, s, oldID, fact("기억", "바탕"+strings.Repeat(" 긴 글", 200), ""))
			pin := func(id string, on bool) func(*Store) error {
				return func(s *Store) error { _, _, err := s.SetPin(id, on, aiIn("s-1")); return err }
			}
			changeBy(t, s, pin(oldID, true))
			one, two = changeBy(t, s, sessionEdit("s-1", oldID, "하나"+strings.Repeat(" 긴 글", 200))), changeBy(t, s, pin(oldID, false))
			for i := range 3 {
				m, _, err := s.SaveWith(fact(fmt.Sprintf("자리 %d", i), fmt.Sprint(i)+strings.Repeat(" 긴 글", 220), ""))
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := s.SetPin(m.ID, true, aiIn("s-2")); err != nil {
					t.Fatal(err)
				}
			}
			if got := mustFlip(t, s, false, two); len(got.PinDropped) != 1 {
				t.Fatalf("핵심으로 돌아왔다: %+v", got)
			}
			return one, two
		}},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			one, _ := k.run(t, s, c)
			three := changeBy(t, s, savedIn("s-1", fact("딴 기억", "셋", "")))
			for _, ids := range [][]string{{one, three}, {one}} { // 하나만 골라도 같다
				cp := copyOf(t, s, c)
				mustFlip(t, cp, false, ids...)
				if m := mustGet(t, cp, oldID); !strings.HasPrefix(m.Body, "바탕") {
					t.Errorf("%d개: %q", len(ids), m.Body)
				}
			}
			// 그사이 남이 고쳐 둔 것은 그대로 막는다
			changeBy(t, s, sessionEdit("s-2", oldID, "남의 글"))
			refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, one, three)})
		})
	}
}

func TestRevertChanges_뒤에_다른_세션이_바꾸거나_확인한_것이_섞이면_아무것도_바꾸지_않는다(t *testing.T) {
	for name, k := range map[string]struct {
		later     func(*Store) error
		confirmed bool
	}{
		"고쳤다":     {later: sessionEdit("s-2", cID, "b3")},
		"근거만 더했다": {later: savedIn("s-2", SaveInput{Kind: KindFact, Title: "빌드 서버", Body: "b2", Scope: ScopeGlobal, Topic: "빌드 서버", Source: Source{Kind: SourceWork, Ref: "다른 일"}}), confirmed: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			first := threeChanges(t, s, c)
			c.t = c.t.Add(time.Minute)
			later := changeBy(t, s, k.later)
			for _, ids := range [][]string{first, {first[1]}} {
				err := refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, ids...)})
				conflict, ok := errors.AsType[*RevertConflict](err)
				if !ok || conflict.Memory != cID || conflict.Confirmed != k.confirmed || conflict.Back || !slices.Equal(conflict.Later, []string{later}) || conflict.Target == 0 {
					t.Errorf("%d개: %+v %v", len(ids), conflict, err)
				}
				if ok && len(conflict.Rest) > 0 {
					t.Errorf("세션 되돌리기의 답 %v", conflict.Rest)
				}
			}
			mustFlip(t, s, false, first[0], first[2]) // 막은 것을 빼면 된다
		})
	}
}

func TestRevertChanges_완전히_지운_것은_빼고_나머지를_되돌린다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	opened := seenNowOf(t, s, first...)
	if _, err := s.Forget(ForgetInput{IDs: []string{cID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.RevertChanges(ChangesRevert{Changes: opened}, webWho)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Stuck) != 1 || got.Stuck[0].Change != first[1] || !errors.Is(got.Stuck[0].Why, ErrLedgerForgotten) || len(got.Reverted) != 2 || got.Already {
		t.Errorf("%+v", got)
	}
	if now := currentValues(t, s); len(now) != 1 || now[oldID].body != "금요일 오후" {
		t.Errorf("현재값 %v", now)
	}
	// 나머지가 이미 그러면 둘째는 Already고, 뺀 것도 다시 알린다
	again, err := s.RevertChanges(ChangesRevert{Changes: opened}, webWho)
	if err != nil || !again.Already || len(again.Stuck) != 1 || len(again.Changes) != 0 {
		t.Errorf("둘째 %+v %v", again, err)
	}
	if err := refusedWhole(t, s, ChangesRevert{Changes: opened[1:2]}); !errors.Is(err, ErrLedgerForgotten) {
		t.Errorf("지운 것만: %v", err)
	}
}

func TestRevertChanges_이미_앞의_글인_것은_지나치고_알린다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	c.t = c.t.Add(time.Minute)
	changeBy(t, s, sessionEdit("s-2", cID, "b1"))

	got, err := s.RevertChanges(ChangesRevert{Changes: seenNowOf(t, s, first...)}, webWho)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Passed, []string{first[1]}) || len(got.Reverted) != 2 || len(got.Stuck) != 0 {
		t.Errorf("%+v", got)
	}
	standings := Standings(headsOf(t, s))
	if standings[first[0]].Live || !standings[first[1]].Live || standings[first[2]].Live {
		t.Errorf("Live %v %v %v", standings[first[0]].Live, standings[first[1]].Live, standings[first[2]].Live)
	}
	mustFlip(t, s, true, first[0], first[2])

	// 하나만 부르면 까닭을 말한다
	err = refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, first[1])})
	if conflict, ok := errors.AsType[*RevertConflict](err); !ok || !conflict.Back || conflict.Confirmed || conflict.Memory != cID {
		t.Errorf("%+v", err)
	}
}

func TestRevertChanges_묶음의_기억이_모두_앞의_글이면_되돌릴_것이_없다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("하나", "하나의 처음", ""))
	seedMemory(t, s, cID, fact("둘", "둘의 처음", ""))
	first := []string{changeBy(t, s, sessionEdit("s-1", oldID, "하나의 고침")), changeBy(t, s, sessionEdit("s-1", cID, "둘의 고침"))}
	changeBy(t, s, sessionEdit("s-2", oldID, "하나의 처음"))
	changeBy(t, s, sessionEdit("s-2", cID, "둘의 처음"))
	for _, in := range []ChangesRevert{{Changes: seenNowOf(t, s, first...)}, {}, {Redo: true}} {
		if err := refusedWhole(t, s, in); !errors.Is(err, ErrNothingToRevert) {
			t.Errorf("%+v: %v", in, err)
		}
	}
}

// 정리 보고 하나는 줄 하나다. 통째로 오가고, 기억 하나를 앞으로 돌린 뒤에는 통째로 되돌리지 못한다.
func TestRevertChanges_배우는_정리는_통째로_되돌리고_하나가_앞으로_돌아갔으면_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	keep, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 먼저 돌린다", ""))
	absorb, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에 드라이런을 먼저 돌려야 한다", ""))
	old, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 옛 주소다", ""))
	before := held(t, s)
	tk, _ := materialRun(t, s, LearnOptions{})
	change := report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnMerge, MemoryID: keep.ID, Absorb: []string{absorb.ID}},
		LearnItem{Kind: LearnRemove, MemoryID: old.ID})[0].LedgerIDs[0]
	after := held(t, s)
	mustFlip(t, s, false, change)
	sameHeldNow(t, "되돌림", before, held(t, s))
	mustFlip(t, s, true, change)
	sameHeldNow(t, "다시 적용", after, held(t, s))

	m := mustGet(t, s, old.ID)
	if _, err := s.RestoreSeen(old.ID, 1, m.Version, webWho); err != nil {
		t.Fatal(err)
	}
	done := changeBy(t, s, savedIn("s-1", fact("딴 기억", "딴 글", "")))
	mustFlip(t, s, false, done)
	for _, ids := range [][]string{{change}, {done, change}} { // 이미 된 것과 함께 불러도 하나만 남는다
		err := refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, ids...)})
		if conflict, ok := errors.AsType[*RevertConflict](err); !ok || !conflict.Back || conflict.Memory != old.ID {
			t.Errorf("%v: %+v", ids, err)
		}
	}
}

func TestRevertChanges_화면이_본_뒤에_다시_적용됐으면_ErrChangedSince다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	opened := seenNowOf(t, s, first...)
	back := changeBy(t, s, reverting(first[1]))
	if err := refusedWhole(t, s, ChangesRevert{Changes: opened}); !errors.Is(err, ErrChangedSince) {
		t.Errorf("되돌린 것이 섞임: %v", err)
	}
	changeBy(t, s, reverting(back))
	for _, in := range [][]SeenChange{opened, opened[1:2], {opened[0], {first[0], "l-none"}}, {{First: first[0]}}} {
		if err := refusedWhole(t, s, ChangesRevert{Changes: in}); !errors.Is(err, ErrChangedSince) {
			t.Errorf("%v: %v", in, err)
		}
	}
	mustFlip(t, s, false, first...)
}

func TestRevertChanges_화면을_연_뒤에_그_세션이_더한_것은_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	opened := seenNowOf(t, s, first...)
	c.t = c.t.Add(time.Minute)
	added := changeBy(t, s, savedIn("s-1", fact("새 기억", "그 뒤에 배운 것", "새 주제")))
	if _, err := s.RevertChanges(ChangesRevert{Changes: opened}, webWho); err != nil {
		t.Fatal(err)
	}
	if st := Standings(headsOf(t, s))[added]; !st.Live || st.Last.ID != added {
		t.Errorf("새 변경 %+v", st)
	}
	if now := currentValues(t, s); len(now) != 3 {
		t.Errorf("현재값 %v", now)
	}
	// 본 기억에 더한 것은 지울 수 없으니 모두 거절한다
	mustFlip(t, s, true, first...)
	opened = seenNowOf(t, s, first...)
	later := changeBy(t, s, sessionEdit("s-1", cID, "b3"))
	err := refusedWhole(t, s, ChangesRevert{Changes: opened})
	if conflict, ok := errors.AsType[*RevertConflict](err); !ok || !slices.Equal(conflict.Later, []string{later}) {
		t.Errorf("%v", err)
	}
}

// movedTogether는 갈라진 늦은 세션 되돌리기 하나로 함께 되돌려진 변경 셋이다.
func movedTogether(t *testing.T, s *Store, c *clock) []string {
	t.Helper()
	first := lateSession(t, s)
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 2)
	undo := w.pcs[0].writes(h12, "", []string{oldID, cID}, revertingSession("s-1"))
	other := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(other)
	w.mustSend(undo)
	oneBlock(t, Standings(headsOf(t, s)), first)
	return first
}

func TestRevertChanges_함께_움직이는_변경은_모두_불러야_모두_움직인다(t *testing.T) {
	s, c := newTestStore(t)
	first := movedTogether(t, s, c)
	undone := held(t, s)
	for _, part := range [][]string{first[:1], first[1:], {first[0], first[2]}} {
		for _, redo := range []bool{true, false} {
			if err := refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, part...), Redo: redo}); !errors.Is(err, ErrChangedSince) {
				t.Errorf("%d개만 redo=%v: %v", len(part), redo, err)
			}
		}
	}
	var applied map[string]string
	for range 2 {
		c.t = c.t.Add(time.Minute)
		mustFlip(t, s, true, first...)
		if applied == nil {
			applied = held(t, s)
		}
		sameHeldNow(t, "다시 적용", applied, held(t, s))
		c.t = c.t.Add(time.Minute)
		mustFlip(t, s, false, first...)
		sameHeldNow(t, "되돌림", undone, held(t, s))
		oneBlock(t, Standings(headsOf(t, s)), first)
	}
}

// 덩어리의 줄 하나가 지나칠 것이 되면, 나머지만 움직여 영영 되돌릴 수 없는 덩어리를 만들지 않고 거절한다.
func TestRevertChanges_함께_움직이는_변경의_하나가_이미_앞의_글이면_모두_거절한다(t *testing.T) {
	s, c := newTestStore(t)
	first := lateSession(t, s)
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID, cID}, revertingSession("s-1"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	alone := changeBy(t, s, savedIn("s-3", fact("딴 일", "딴 글", "딴 주제")))
	mustFlip(t, s, false, alone)
	mustFlip(t, s, true, first...)
	// 셋째 변경의 기억만 앞의 글로 돌려놓는다
	e := mustLine(t, s, first[2])
	if _, err := s.RestoreVersion(cID, e.Before.Memories[0].Version, aiIn("s-2")); err != nil {
		t.Fatal(err)
	}
	mustFlip(t, s, true, alone)
	for _, ids := range [][]string{first, append(slices.Clone(first), alone)} {
		err := refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, ids...)})
		if conflict, ok := errors.AsType[*RevertConflict](err); !ok || !conflict.Back || conflict.Memory != cID {
			t.Errorf("%d개: %+v", len(ids), err)
		}
	}
	mustFlip(t, s, false, alone)
}

func TestRevertChanges_되돌릴_수_없는_덩어리와_빈_되돌리기는_어떻게_불러도_그대로다(t *testing.T) {
	any := func(t *testing.T, s *Store, why error, ids ...string) {
		t.Helper()
		for _, redo := range []bool{false, true} {
			if err := refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, ids...), Redo: redo}); !errors.Is(err, why) {
				t.Errorf("%v redo=%v: %v", ids, redo, err)
			}
		}
	}
	t.Run("일부만 살아 있는 덩어리", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("하나", "하나의 처음", ""))
		seedMemory(t, s, cID, fact("둘", "둘의 처음", ""))
		const before, own = "l-2222000000c1", "l-2222000000c2"
		alreadyDone(t, s, before, "", sessionEdit("s-0", cID, "앞 세션의 고침"))
		alreadyDone(t, s, own, "", sessionEdit("s-1", oldID, "제 고침"))
		alreadyDone(t, s, "l-2222000000c3", "", func(s *Store) error { _, err := s.Revert(before, aiIn("s-1")); return err })
		c.t = c.t.Add(time.Hour)
		w := goOffline(t, s, c, 1)
		undo := w.pcs[0].writes(h12, "", []string{oldID, cID}, revertingSession("s-1"))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(undo)
		any(t, s, ErrMovesTogether, before, own)
		any(t, s, ErrChangedSince, own)
		any(t, s, ErrChangedSince, before)
	})
	t.Run("아무것도 바꾸지 않은 늦은 되돌리기", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("기억", "바탕", ""))
		edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
		c.t = c.t.Add(time.Hour)
		w := goOffline(t, s, c, 1)
		undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(edit))
		c.t = c.t.Add(time.Hour)
		changeBy(t, s, reverting(edit))
		changeBy(t, s, bodyEdit(oldID, "또 고친 글"))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(undo)
		heads := headsOf(t, s)
		any(t, s, ErrNotRevertable, heads[len(heads)-1].ID)
	})
}

func TestRevertChanges_두_번_부르면_둘째는_Already다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	for _, redo := range []bool{false, true} {
		for _, ids := range [][]string{first[:1], first} {
			in := ChangesRevert{Changes: seenNowOf(t, s, ids...), Redo: redo}
			if _, err := s.RevertChanges(in, webWho); err != nil {
				t.Fatal(err)
			}
			before := allRows(t, s)
			got, err := s.RevertChanges(in, webWho)
			if err != nil || !got.Already || len(got.Changes)+len(got.Stuck)+len(got.Passed) != 0 {
				t.Errorf("redo=%v %d개: %+v %v", redo, len(ids), got, err)
			}
			sameTables(t, "둘째", before, allRows(t, s))
		}
	}
}

// 고르지 않은 살아 있는 변경은 같은 세션의 것이어도 뒤의 변경이다. 바꾼 뒤의 버전을 적지 않은 옛 줄은 그것으로만 막힌다.
func TestRevertChanges_고르지_않은_살아_있는_변경은_같은_세션의_것이어도_막는다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	one, two := changeBy(t, s, sessionEdit("s-1", oldID, "하나")), changeBy(t, s, sessionEdit("s-1", oldID, "둘"))
	three := changeBy(t, s, savedIn("s-1", fact("딴 기억", "셋", "")))
	setLedger(t, s, `before=json_remove(before,'$.after')`, one)
	err := refusedWhole(t, s, ChangesRevert{Changes: seenNowOf(t, s, one, three)})
	if c, ok := errors.AsType[*RevertConflict](err); !ok || c.Change != one || !slices.Equal(c.Later, []string{two}) {
		t.Errorf("%+v", err)
	}
	mustFlip(t, s, false, one, two, three)
	bodyIs(oldID, "바탕")(t, s)
}

// 청에 든 것이 이미 되어 있으면 다른 세션의 것이어도 읽는다.
func TestRevertChanges_이미_된_것은_다른_세션의_것이어도_앞의_변경과_이어진다(t *testing.T) {
	s, c := newTestStore(t)
	in := fact("기억", "바탕", "")
	in.Retention, in.TTLDays = RetentionVolatile, 3
	seedMemory(t, s, oldID, in)
	one, two := changeBy(t, s, sessionEdit("s-1", oldID, "하나")), changeBy(t, s, sessionEdit("s-2", oldID, "둘"))
	c.t = c.t.AddDate(0, 0, 10)
	if got := mustFlip(t, s, false, two); len(got.ExpiryReset) != 1 {
		t.Fatalf("만료일이 그대로다: %+v", got)
	}
	got, err := s.RevertChanges(ChangesRevert{Changes: seenNowOf(t, s, one, two)}, webWho)
	if err != nil || !slices.Equal(got.Reverted, []string{one}) {
		t.Fatalf("%+v %v", got, err)
	}
	bodyIs(oldID, "바탕")(t, s)
}

func TestRevertChanges_지나칠_것만_여럿_남아도_Already다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("하나", "하나의 처음", ""))
	seedMemory(t, s, cID, fact("둘", "둘의 처음", ""))
	done := changeBy(t, s, savedIn("s-1", fact("딴 기억", "셋", "")))
	first := []string{changeBy(t, s, sessionEdit("s-1", oldID, "하나의 고침")), changeBy(t, s, sessionEdit("s-1", cID, "둘의 고침"))}
	changeBy(t, s, sessionEdit("s-2", oldID, "하나의 처음"))
	changeBy(t, s, sessionEdit("s-2", cID, "둘의 처음"))
	mustFlip(t, s, false, done)
	before := allRows(t, s)
	got, err := s.RevertChanges(ChangesRevert{Changes: seenNowOf(t, s, append(first, done)...)}, webWho)
	if err != nil || !got.Already || !slices.Equal(got.Passed, first) {
		t.Errorf("%+v %v", got, err)
	}
	sameTables(t, "Already", before, allRows(t, s))
}

// 첫 번째가 지나친 것을 남겼어도, 같은 것을 또 부르면 이미 된 것이다.
func TestRevertChanges_지나친_것이_남은_뒤에_또_불러도_Already다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	changeBy(t, s, sessionEdit("s-2", cID, mustLine(t, s, first[1]).Before.Memories[0].Body))
	seen := ChangesRevert{Changes: seenNowOf(t, s, first...)}
	got, err := s.RevertChanges(seen, webWho)
	if err != nil || !slices.Equal(got.Passed, first[1:2]) {
		t.Fatalf("%+v %v", got, err)
	}
	before := allRows(t, s)
	for what, in := range map[string]ChangesRevert{"같은 단추": seen, "새로 연 화면": {Changes: seenNowOf(t, s, first...)}} {
		again, err := s.RevertChanges(in, webWho)
		if err != nil || !again.Already || !slices.Equal(again.Passed, first[1:2]) {
			t.Errorf("%s: %+v %v", what, again, err)
		}
	}
	sameTables(t, "둘째", before, allRows(t, s))

	// 지나친 것이 그 뒤에 정말 바뀌었으면 본 것과 다르다
	changeBy(t, s, sessionEdit("s-2", cID, "또 바꾼 글"))
	if err := refusedWhole(t, s, seen); !errors.Is(err, ErrChangedSince) {
		t.Errorf("바뀐 뒤: %v", err)
	}
}

// 내린 핵심을 남이 도로 올려 두었으면 내린 것은 지나친다. 올린 것까지 물러난 뒤에는 내린 것도 되돌릴 수 있게 되지만, 같은 단추는 이미 된 것이다.
func TestRevertChanges_지나친_것을_이제_되돌릴_수_있어도_같은_단추는_Already다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "하나", ""))
	pin := func(session string, on bool) string {
		return changeBy(t, s, func(s *Store) error { _, _, err := s.SetPin(oldID, on, aiIn(session)); return err })
	}
	on, off := pin("s-1", true), pin("s-1", false)
	pin("s-2", true)
	seen := ChangesRevert{Changes: seenNowOf(t, s, on, off)}
	got, err := s.RevertChanges(seen, webWho)
	if err != nil || !slices.Equal(got.Passed, []string{off}) || mustGet(t, s, oldID).Pinned {
		t.Fatalf("%+v %v", got, err)
	}
	before := allRows(t, s)
	if again, err := s.RevertChanges(seen, webWho); err != nil || !again.Already || !slices.Equal(again.Passed, []string{off}) {
		t.Errorf("%+v %v", again, err)
	}
	sameTables(t, "둘째", before, allRows(t, s))
}

// 되밟아 볼 때 도로 적용하는 것은 처음 누른 차례의 반대다: 기억 둘의 것이 섞이면 차례가 틀린 것이 드러난다.
func TestRevertChanges_기억_둘의_올림과_내림이_섞여도_같은_단추는_Already다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억 A", "하나", ""))
	seedMemory(t, s, cID, fact("기억 C", "둘", ""))
	pin := func(session, id string, on bool) string {
		return changeBy(t, s, func(s *Store) error { _, _, err := s.SetPin(id, on, aiIn(session)); return err })
	}
	first := []string{pin("s-1", oldID, true), pin("s-1", cID, true), pin("s-1", oldID, false), pin("s-1", cID, false)}
	pin("s-2", oldID, true)
	seen := ChangesRevert{Changes: seenNowOf(t, s, first...)}
	got, err := s.RevertChanges(seen, webWho)
	if err != nil || len(got.Reverted) != 3 || !slices.Equal(got.Passed, first[2:3]) {
		t.Fatalf("%+v %v", got, err)
	}
	before := allRows(t, s)
	if again, err := s.RevertChanges(seen, webWho); err != nil || !again.Already || !slices.Equal(again.Passed, got.Passed) {
		t.Errorf("%+v %v", again, err)
	}
	sameTables(t, "둘째", before, allRows(t, s))
}

func TestRevertChanges_없는_변경과_되돌리기_줄은_첫_변경이_아니다(t *testing.T) {
	s, c := newTestStore(t)
	first := threeChanges(t, s, c)
	back := changeBy(t, s, reverting(first[1]))
	for _, id := range []string{"l-none", "", back} {
		err := refusedWhole(t, s, ChangesRevert{Changes: append(seenNowOf(t, s, first[0]), SeenChange{id, id})})
		if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrNothingToRevert) {
			t.Errorf("%q: %v", id, err)
		}
	}
	before := allRows(t, s)
	if _, err := s.RevertChanges(ChangesRevert{Changes: seenNowOf(t, s, first[0])}, Who{Actor: ActorAutomation}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("하루 정리: %v", err)
	}
	if err := asLate(s, &Late{Op: "l-0000000000aa", First: true}, s.Now(), s.Now(), func(s *Store) error {
		_, err := s.RevertChanges(ChangesRevert{Changes: []SeenChange{{first[0], first[0]}}}, webWho)
		return err
	}); !errors.Is(err, ErrUnseen) {
		t.Errorf("늦은 쓰기: %v", err)
	}
	sameTables(t, "거절", before, allRows(t, s))
}

// 웹에서 막힌 일(잇기, 떼기, 핵심 올리기와 내리기, 치우기)을 한 변경도 웹에서 되돌리고 다시 적용한다.
func TestRevertChanges_웹에서_막힌_일을_한_변경도_웹에서_오간다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, userSays(KindRule, "답은 짧게 쓴다", "답 길이"))
	b, _ := mustSave(t, s, aiLearns(KindRule, "답은 표로 쓴다", "답 꼴"))
	c, _ := mustSave(t, s, aiLearns(KindFact, "빌드는 make", "빌드"))
	removed, title := StateRemoved, "답은 세 줄로 쓴다"
	var first []string
	before := held(t, s)
	for _, run := range []func(*Store) error{
		func(s *Store) error { _, err := s.Pin(a.ID, aiIn("s-1")); return err },
		func(s *Store) error {
			_, _, err := s.Link(LinkInput{From: a.ID, To: b.ID, Origin: LinkOriginAI, Who: aiIn("s-1")})
			return err
		},
		func(s *Store) error { _, err := s.Unlink(a.ID, b.ID, LinkOriginAI, "뗌", aiIn("s-1")); return err },
		updateAs(UpdateInput{ID: c.ID, State: &removed, Who: aiIn("s-1")}),
		savedIn("s-1", userSays(KindRule, title, "답 길이")), // 핵심인 기억을 대체한다
	} {
		first = append(first, changeBy(t, s, run))
	}
	after := held(t, s)
	for range 2 {
		mustFlip(t, s, false, first...)
		got := held(t, s)
		for id := range before {
			if got[id] != before[id] {
				t.Errorf("되돌림 %s\n지금   %s\n바라는 %s", id, got[id], before[id])
			}
		}
		mustFlip(t, s, true, first...)
		sameHeldNow(t, "다시 적용", after, held(t, s))
		for _, id := range slices.Backward(first) {
			mustFlip(t, s, false, id)
		}
		for _, id := range first {
			mustFlip(t, s, true, id)
		}
		sameHeldNow(t, "하나씩 다시 적용", after, held(t, s))
	}
}

func openedTwice(t *testing.T) (a, b *Store) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	var out []*Store
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		out = append(out, s)
	}
	return out[0], out[1]
}

func TestRevertChanges_둘이_동시에_불러도_한_번만_적용된다(t *testing.T) {
	a, b := openedTwice(t)
	m, _ := mustSave(t, a, aiLearns(KindFact, "빌드 서버", "빌드"))
	n, _ := mustSave(t, a, aiLearns(KindFact, "시험 서버", "시험"))
	first := []string{changeBy(t, a, sessionEdit("s-1", m.ID, "b2")), changeBy(t, a, sessionEdit("s-1", n.ID, "t2"))}
	for round := range 10 {
		redo := round%2 == 1
		in := ChangesRevert{Changes: seenNowOf(t, a, first...), Redo: redo}
		lines := ledgerLines(t, a)
		var wg sync.WaitGroup
		var got [2]ChangesReverted
		var errs [2]error
		start := make(chan struct{})
		for i, s := range []*Store{a, b} {
			wg.Go(func() {
				<-start
				got[i], errs[i] = s.RevertChanges(in, webWho)
			})
		}
		close(start)
		wg.Wait()
		if errs[0] != nil || errs[1] != nil || got[0].Already == got[1].Already {
			t.Fatalf("%d: %+v %v", round, got, errs)
		}
		if n := ledgerLines(t, a); n != lines+2 {
			t.Fatalf("%d: 줄이 %d개 늘었다", round, n-lines)
		}
	}
}

// 많은 줄을 되돌리는 동안 온 저장은 실패하지 않고 기다렸다가 된다.
func TestRevertChanges_300줄을_되돌리는_동안의_저장은_기다렸다가_된다(t *testing.T) {
	a, b := openedTwice(t)
	var first []string
	for i := range 300 {
		first = append(first, changeBy(t, a, savedIn("s-1", fact(fmt.Sprintf("기억 %d", i), fmt.Sprintf("글 %d", i), fmt.Sprintf("주제 %d", i)))))
	}
	in := ChangesRevert{Changes: seenNowOf(t, a, first...)}
	inside, done := make(chan struct{}), make(chan error, 1)
	// 되돌리기가 쓰기 자리를 잡은 뒤에 저장을 시작한다
	a.commitStep = func(*sql.Tx) error {
		close(inside)
		time.Sleep(200 * time.Millisecond)
		return nil
	}
	go func() {
		<-inside
		_, _, err := b.SaveWith(fact("기다린 기억", "기다린 글", "기다린 주제"))
		done <- err
	}()
	if _, err := a.RevertChanges(in, webWho); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if now := currentValues(t, b); len(now) != 1 {
		t.Errorf("현재값 %d개", len(now))
	}
}

func TestRestoreSeen_본_버전과_다르면_아무것도_바꾸지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "하나", ""))
	changeBy(t, s, bodyEdit(oldID, "둘"))
	changeBy(t, s, bodyEdit(oldID, "셋"))
	before := allRows(t, s)
	for _, seen := range []int{2, 4, 0, -1} {
		if _, err := s.RestoreSeen(oldID, 1, seen, webWho); !errors.Is(err, ErrVersionConflict) {
			t.Errorf("본 버전 %d: %v", seen, err)
		}
	}
	if _, err := s.RestoreSeen(oldID, 9, 3, webWho); !errors.Is(err, ErrInvalid) {
		t.Errorf("없는 버전: %v", err)
	}
	if _, err := s.RestoreSeen("m-none", 1, 1, webWho); !errors.Is(err, ErrNotFound) {
		t.Errorf("없는 기억: %v", err)
	}
	if _, err := s.RestoreSeen(oldID, 1, 3, Who{Actor: ActorAutomation}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("하루 정리: %v", err)
	}
	if err := asLate(s, &Late{Op: "l-0000000000aa", First: true}, s.Now(), s.Now(), func(s *Store) error {
		_, err := s.RestoreSeen(oldID, 1, 3, webWho)
		return err
	}); !errors.Is(err, ErrUnseen) {
		t.Errorf("늦은 쓰기: %v", err)
	}
	sameTables(t, "거절", before, allRows(t, s))

	was := held(t, s)
	c.t = c.t.Add(time.Minute)
	got, err := s.RestoreSeen(oldID, 1, 3, webWho)
	if err != nil || got.Memory.Version != 4 || got.Memory.Body != "하나" {
		t.Fatalf("%+v %v", got, err)
	}
	if vs, err := s.History(oldID); err != nil || len(vs) != 4 {
		t.Errorf("이력 %d개 %v", len(vs), err)
	}
	if _, err := s.RestoreSeen(oldID, 2, 3, webWho); !errors.Is(err, ErrVersionConflict) {
		t.Errorf("둘째 탭: %v", err)
	}
	mustFlip(t, s, false, got.ChangeID)
	sameHeldNow(t, "되살리기를 되돌림", was, held(t, s))
}

func TestRestoreSeen_치운_기억은_돌아오고_지운_기억은_없다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "하나", "주제"))
	removed := StateRemoved
	changeBy(t, s, updateAs(UpdateInput{ID: oldID, State: &removed, Who: aiIn("s-1")}))
	holder := changeBy(t, s, savedIn("s-2", fact("딴 기억", "자리를 얻은 글", "주제")))
	id := mustLine(t, s, holder).Before.Created[0]
	got, err := s.RestoreSeen(oldID, 1, mustGet(t, s, oldID).Version, webWho)
	if err != nil || got.Memory.State != StateCurrent || !slices.Equal(got.Displaced, []string{id}) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.Forget(ForgetInput{IDs: []string{oldID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	before := allRows(t, s)
	if _, err := s.RestoreSeen(oldID, 1, got.Memory.Version, webWho); !errors.Is(err, ErrNotFound) {
		t.Errorf("지운 기억: %v", err)
	}
	sameTables(t, "지운 기억", before, allRows(t, s))
}
