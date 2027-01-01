package memory

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// 갈라진 되돌리기와 앞 버전으로 되살리기, 그리고 갈라진 쓰기의 되돌리기다.

func restoring(id string, version int) func(*Store) error {
	return func(s *Store) error { _, err := s.RestoreVersion(id, version, ai); return err }
}

func reverting(change string) func(*Store) error {
	return func(s *Store) error { _, err := s.Revert(change, ai); return err }
}

func revertingSession(session string) func(*Store) error {
	return func(s *Store) error { _, err := s.RevertSession(session, ai); return err }
}

// changeOf는 run이 남긴 원장 줄이다.
func changeBy(t *testing.T, s *Store, run func(*Store) error) string {
	t.Helper()
	if err := run(s); err != nil {
		t.Fatal(err)
	}
	lines, err := s.Ledger(LedgerFilter{Limit: 1})
	if err != nil || len(lines) == 0 {
		t.Fatal(lines, err)
	}
	return lines[0].ID
}

const setUpOp = "l-2222000000a1" // 끊기기 전의 변경 하나

// changed는 기억 하나와, 그것을 바꾼 변경 setUpOp이 끊기기 전에 있는 모습이다.
func changed(in SaveInput, run func(*Store) error) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		seedMemory(t, s, oldID, in)
		alreadyDone(t, s, setUpOp, bID, run)
	}
}

func alreadyDone(t *testing.T, s *Store, op, memory string, run func(*Store) error) {
	t.Helper()
	if err := asLate(s, &Late{Op: op, Memory: memory, Seen: seenNow(t, s)}, s.Now(), s.Now(), run); err != nil {
		t.Fatal(err)
	}
}

func tagsAre(id string, want ...string) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		if m, err := s.Get(id); err != nil || !slices.Equal(m.Tags, want) {
			t.Errorf("%s의 태그 %q %v, 바라는 것 %q", id, m.Tags, err, want)
		}
	}
}

// 끊긴 A가 두 번 고치고 앞 버전으로 되살린다. 그사이 B가 핵심에 올렸다 내려 서버의 번호가 어긋난다. A가 받은 답은 A의 첫 고침이다.
func TestLate_번호가_어긋나도_되살린_글은_쓴_쪽이_받은_답과_같다(t *testing.T) {
	splitCase{setup: seeded(fact("기억", "처음 글", "")), counts: []int{3, 2}, writes: func(w *apart) {
		w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 첫 고침"))
		w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "A의 둘째 고침"))
		op := w.pcs[0].writes(h12, "", []string{oldID}, restoring(oldID, 2))
		if got := op.late.Mine[oldID].Body; got != "A의 첫 고침" {
			w.t.Fatalf("A가 받은 답 %q", got)
		}
		w.pcs[1].writes(h10+time.Minute, "", []string{oldID}, pinning(oldID, true))
		w.pcs[1].writes(h10+2*time.Minute, "", []string{oldID}, pinning(oldID, false))
	}, want: bodyIs(oldID, "A의 첫 고침")}.run(t)
}

func TestLate_서버에_없는_번호로_되살려도_쓴_쪽의_글을_적는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "처음 글", ""))
	w := goOffline(t, s, c, 1)
	run := w.pcs[0]
	run.writes(h10, "", []string{oldID}, pinning(oldID, true))
	run.writes(h10+time.Minute, "", []string{oldID}, pinning(oldID, false))
	run.writes(h11, "", []string{oldID}, tagEdit(oldID, "태그"))
	restore := run.writes(h12, "", []string{oldID}, restoring(oldID, 3))
	c.t = c.t.Add(24 * time.Hour)
	// 앞의 셋은 서버에 온 적이 없다(거절됐다)
	w.mustSend(restore)
	all(bodyIs(oldID, "처음 글"), tagsAre(oldID))(t, s)
}

func TestLate_갈라진_되살리기는_어느_차례로_와도_같다(t *testing.T) {
	edited := changed(fact("기억", "처음 글", "주제"), bodyEdit(oldID, "둘째 글"))
	first := fact("기억", "글", "주제")
	first.Tags = []string{"처음"}
	retagged := changed(first, tagEdit(oldID, "둘째"))
	removed := changed(fact("기억", "글", "주제"), removal(oldID))
	for _, k := range []splitCase{
		{name: "남의 고침보다 나중", setup: edited, writes: two(h12, restoring(oldID, 1), h11, bodyEdit(oldID, "B의 글")),
			lost: []string{oldID + ": B의 글 < 둘째 글"}, want: bodyIs(oldID, "처음 글")},
		{name: "남의 고침보다 먼저", setup: edited, writes: two(h10, restoring(oldID, 1), h11, bodyEdit(oldID, "B의 글")),
			lost: []string{oldID + ": 처음 글 < 둘째 글"}, want: bodyIs(oldID, "B의 글")},
		// 되살리기가 먼저 오면 B의 글이 남는다: B는 되살린 글을 보고 고쳤고, 서버의 글은 B가 본 것과 같아 남이 고친 것이 아니다(Judge).
		{name: "글이 그대로인 버전을 나중에", setup: retagged, writes: two(h12, restoring(oldID, 1), h11, bodyEdit(oldID, "B의 글")),
			loose: "한쪽만 글을 고쳤으면 때를 견주지 않는다", ends: map[int][]string{0: {oldID + ": B의 글 < 글"}, 1: nil}, texts: []string{"B의 글", "글"},
			want: tagsAre(oldID, "처음")},
		{name: "글이 그대로인 버전을 먼저", setup: retagged, writes: two(h10, restoring(oldID, 1), h11, bodyEdit(oldID, "B의 글")),
			want: all(bodyIs(oldID, "B의 글"), tagsAre(oldID, "처음"))},
		{name: "남이 치운 뒤", setup: edited, writes: two(h12, restoring(oldID, 2), h11, removal(oldID)),
			want: bodyIs(oldID, "둘째 글")},
		{name: "치운 것을 되살린 것과 태그", setup: removed, writes: two(h11, restoring(oldID, 1), h12, tagEdit(oldID, "B")),
			want: all(bodyIs(oldID, "글"), tagsAre(oldID, "B"))},
	} {
		t.Run(k.name, k.run)
	}
}

// 대체된 기억을 되살린 쪽은 그것을 대신하던 기억을 알고 물렸다. 그 기억을 남이 고쳤어도 되살린 쪽이 남고, 고친 글은 옆에 보인다.
func TestLate_대체된_기억을_되살리면_대신하던_기억의_새_글을_표시한다(t *testing.T) {
	setup := changed(fact("옛 값", "옛 글", "주제"), saveBy(fact("새 값", "새 글", "주제")))
	for _, at := range []time.Duration{h10, h12} {
		splitCase{setup: setup, writes: two(at, restoring(oldID, 1), h11, bodyEdit(bID, "B가 고친 새 글")),
			lost: []string{oldID + ": B가 고친 새 글 < 새 글"}, want: all(bodyIs(oldID, "옛 글"), stateIs(bID, StateSuperseded, oldID))}.run(t)
	}
}

func TestLate_갈라진_되돌리기는_어느_차례로_와도_같다(t *testing.T) {
	base := fact("기억", "처음 글", "주제")
	edited := changed(base, bodyEdit(oldID, "둘째 글"))
	removed := changed(base, removal(oldID))
	replaced := changed(base, saveBy(fact("새 값", "새 글", "주제")))
	made := changed(base, saveBy(fact("만든 기억", "만든 글", "다른 주제")))
	pinned := changed(base, pinning(oldID, true))
	tagged := changed(base, tagEdit(oldID, "태그"))
	undo := reverting(setUpOp)
	for _, k := range []splitCase{
		{name: "남이 태그를 고침", setup: edited, writes: two(h12, undo, h11, tagEdit(oldID, "B")),
			want: all(bodyIs(oldID, "처음 글"), tagsAre(oldID, "B"))},
		{name: "남이 글을 먼저 고침", setup: edited, writes: two(h12, undo, h11, bodyEdit(oldID, "B의 글")),
			lost: []string{oldID + ": B의 글 < 둘째 글"}, want: bodyIs(oldID, "처음 글")},
		{name: "남이 글을 나중에 고침", setup: edited, writes: two(h10, undo, h11, bodyEdit(oldID, "B의 글")),
			lost: []string{oldID + ": 처음 글 < 둘째 글"}, want: bodyIs(oldID, "B의 글")},
		{name: "태그를 되돌리고 남이 글을 고침", setup: tagged, writes: two(h12, undo, h11, bodyEdit(oldID, "B의 글")),
			want: all(bodyIs(oldID, "B의 글"), tagsAre(oldID))},
		{name: "태그를 되돌린 것은 남이 치운 것을 되살리지 않는다", setup: tagged, writes: two(h12, undo, h11, removal(oldID)),
			want: stateIs(oldID, StateRemoved, "")},
		{name: "핵심을 되돌리고 남이 글을 고침", setup: pinned, writes: two(h12, undo, h11, bodyEdit(oldID, "B의 글")),
			want: func(t *testing.T, s *Store) {
				bodyIs(oldID, "B의 글")(t, s)
				if currentValues(t, s)[oldID].pinned {
					t.Error("핵심에 남았다")
				}
			}},
		{name: "치움을 되돌리고 남이 태그를 고침", setup: removed, writes: two(h12, undo, h11, tagEdit(oldID, "B")),
			want: all(bodyIs(oldID, "처음 글"), tagsAre(oldID, "B"))},
		{name: "대체를 되돌리고 남이 새 값을 고침", setup: replaced, writes: two(h12, undo, h11, bodyEdit(bID, "B의 새 글")),
			lost: []string{oldID + ": B의 새 글 < 새 글"}, want: all(bodyIs(oldID, "처음 글"), stateIs(bID, StateSuperseded, oldID))},
		{name: "대체를 되돌린 뒤 남이 새 값을 고침", setup: replaced, writes: two(h11, undo, h12, bodyEdit(bID, "B의 새 글")),
			lost: []string{oldID + ": B의 새 글 < 새 글"}, want: all(bodyIs(oldID, "처음 글"), stateIs(bID, StateSuperseded, oldID))},
		{name: "저장을 되돌리고 남이 그 글을 나중에 고침", setup: made, writes: two(h11, undo, h12, bodyEdit(bID, "B의 글")),
			want: bodyIs(bID, "B의 글")},
		{name: "저장을 되돌린 뒤 남이 같은 글을 다시 저장함", setup: made, writes: func(w *apart) {
			w.pcs[0].writes(h11, "", nil, undo)
			w.pcs[1].writes(h12, cID, []string{bID}, saveBy(fact("만든 기억", "만든 글", "다른 주제")))
		}, want: bodyIs(bID, "만든 글")},
		{name: "저장을 되돌리기 전에 남이 그 글을 고침", setup: made, writes: two(h12, undo, h11, bodyEdit(bID, "B의 글")),
			notes: []string{noteKeptRemoved}, texts: []string{"B의 글"}, want: stateIs(bID, StateRemoved, "")},
		{name: "두 쪽이 함께 되돌림", setup: edited, writes: two(h12, undo, h11, undo),
			want: bodyIs(oldID, "처음 글")},
	} {
		t.Run(k.name, k.run)
	}
}

// 내 고침을 되돌린 것은 없던 일이다: 그 고침이 남의 글에 졌거나 이겼어도 남의 글이 남고, 그 고침이 단 표시는 닫힌다.
func TestLate_갈라진_제_고침을_되돌리면_남의_글이_남는다(t *testing.T) {
	for name, at := range map[string]time.Duration{"진 고침": h10, "이긴 고침": h12} {
		for _, order := range [][]int{{0, 0, 1}, {0, 1, 0}, {1, 0, 0}} {
			if at == h12 && order[1] == 1 {
				continue // 내 글이 이긴 뒤에 남의 글이 진 것은 그 글이 온 쓰기의 표시다(아래의 시험)
			}
			t.Run(fmt.Sprint(name, order), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("기억", "바탕", ""))
				w := goOffline(t, s, c, 2)
				edit := w.pcs[0].writes(at, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
				w.pcs[0].writes(h13, "", []string{oldID}, reverting(edit.late.Op))
				w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
				c.t = c.t.Add(24 * time.Hour)
				next := []int{0, 0}
				for _, pc := range order {
					w.mustSend(w.pcs[pc].waiting[next[pc]])
					next[pc]++
				}
				bodyIs(oldID, "B의 글")(t, s)
				if got := lostTexts(t, s); len(got) != 0 {
					t.Errorf("열린 표시 %q", got)
				}
			})
		}
	}
}

// 내 글이 이긴 뒤 남의 밀린 글이 도착해도 내 변경을 되돌릴 수 있다. 밀린 글의 표시는 그대로 열려 있다.
func TestRevert_밀린_글이_이력에_든_뒤에도_이긴_변경을_되돌린다(t *testing.T) {
	for name, late := range map[string]bool{"바로 되돌림": false, "끊긴 채 되돌림": true} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			edit := w.pcs[0].writes(h12, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
			undo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(edit.late.Op))
			lost := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(edit)
			w.mustSend(lost)
			if late {
				w.mustSend(undo)
			} else if err := reverting(edit.late.Op)(s); err != nil {
				t.Fatal(err)
			}
			bodyIs(oldID, "바탕")(t, s)
			if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": B의 글 < 바탕"}) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 갈라진 쓰기의 원장 줄을 되돌리면 그 쓰기 앞의 현재값이고, 그 쓰기가 단 표시가 닫힌다. 밀린 글은 이력에 남는다.
func TestRevert_갈라진_쓰기의_줄을_되돌리면_그_쓰기가_단_표시가_닫힌다(t *testing.T) {
	for name, at := range map[string]time.Duration{"진 쪽": h10, "이긴 쪽": h12} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			mine := w.pcs[0].writes(at, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
			theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(theirs)
			if l := w.mustSend(mine); l.Outcome != LateSplit {
				t.Fatalf("%q", l.Outcome)
			}
			r, err := s.Revert(mine.late.Op, ai)
			if err != nil {
				t.Fatal(err)
			}
			bodyIs(oldID, "B의 글")(t, s)
			if n, err := s.SplitCount(); err != nil || n != 0 {
				t.Errorf("열린 표시 %d %v", n, err)
			}
			if !textKeptIn(t, s, "A의 글") {
				t.Error("밀린 글이 이력에 없다")
			}
			soundStore(t, s)
			// 되돌리기를 되돌리면 진 글은 다시 밀린 글이다. 그 사이에 섰던 남의 글도 그렇다
			if _, err := s.Revert(r.ChangeID, ai); err != nil {
				t.Fatal(err)
			}
			want := []string{oldID + ": A의 글 < 바탕"}
			if name == "이긴 쪽" {
				want = []string{oldID + ": B의 글 < 바탕"}
			}
			if got := lostTexts(t, s); !slices.Equal(got, want) {
				t.Errorf("다시 되돌린 뒤 표시 %q, 바라는 것 %q", got, want)
			}
		})
	}
}

// 이긴 고침을 되돌리고 그 되돌리기를 또 되돌린 것이 남의 글을 모른 채면, 남의 글은 표시 없이 덮이지 않는다.
func TestLate_되돌리기의_되돌리기가_덮는_남의_글에_표시가_있다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	edit := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
	undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(edit.late.Op))
	w.pcs[0].writes(h13, "", []string{oldID}, reverting(undo.late.Op))
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	for _, op := range w.pcs[0].waiting {
		w.mustSend(op)
	}
	bodyIs(oldID, "A의 글")(t, s)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": B의 글 < 바탕"}) {
		t.Errorf("표시 %q", got)
	}
}

func TestLate_세션_되돌리기가_갈라져도_줄마다_원장에_남고_남의_글을_덮지_않는다(t *testing.T) {
	in := func(run UpdateInput) func(*Store) error {
		run.Who = Who{Actor: ActorAI, Session: "s-1"}
		return func(s *Store) error { _, _, err := s.UpdateWith(run); return err }
	}
	setup := func(t *testing.T, s *Store) {
		t.Helper()
		seedMemory(t, s, oldID, fact("하나", "하나의 처음", "주제 하나"))
		seedMemory(t, s, cID, fact("둘", "둘의 처음", "주제 둘"))
		one, two, moved, taken := "하나의 고침", "둘의 고침", "주제 셋", "주제 하나"
		alreadyDone(t, s, "l-2222000000b1", "", in(UpdateInput{ID: oldID, Body: &one, Link: []LinkTo{{ID: cID}}}))
		alreadyDone(t, s, "l-2222000000b2", "", in(UpdateInput{ID: oldID, Topic: &moved}))
		alreadyDone(t, s, "l-2222000000b3", "", in(UpdateInput{ID: cID, Body: &two, Topic: &taken}))
	}
	for name, k := range map[string]struct {
		at   time.Duration
		body string
		lost []string
	}{
		"나중에 되돌림": {h12, "하나의 처음", []string{oldID + ": B의 글 < 하나의 고침"}},
		"먼저 되돌림":  {h10, "B의 글", []string{oldID + ": 하나의 처음 < 하나의 고침"}},
	} {
		t.Run(name, splitCase{setup: setup, lost: k.lost, writes: func(w *apart) {
			w.pcs[0].writes(k.at, "", []string{oldID, cID}, revertingSession("s-1"))
			w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
		}, want: func(t *testing.T, s *Store) {
			all(bodyIs(oldID, k.body), bodyIs(cID, "둘의 처음"), linkIs(false))(t, s)
			if now := currentValues(t, s); now[oldID].topic != "주제 하나" || now[cID].topic != "주제 둘" {
				t.Errorf("주제 %q %q", now[oldID].topic, now[cID].topic)
			}
			for _, id := range []string{"l-2222000000b1", "l-2222000000b2", "l-2222000000b3"} {
				if e, err := s.LedgerEntry(id); err != nil || e.RevertedBy == "" {
					t.Errorf("%s가 되돌린 것으로 적히지 않았다: %v", id, err)
				}
			}
		}}.run)
	}
}

func TestLate_되돌릴_변경이_서버에_없으면_없다는_오류고_아무것도_적지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
	undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(edit.late.Op))
	c.t = c.t.Add(24 * time.Hour)
	before := dumpOf(t, s, lateTables...)
	if w.send(undo); !errors.Is(undo.err, ErrInvalid) || errors.Is(undo.err, ErrUnseen) {
		t.Fatalf("%v", undo.err)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
}

// 쓴 쪽에서는 바뀌었지만 여기서는 이미 그렇게 되어 있어 원장에 줄이 없는 쓰기를 쓴 쪽이 되돌린다. 여기서 한 일이 없으니 거둘 것도 없다.
func TestLate_여기서_바꾼_것이_없던_쓰기의_되돌리기는_받고_아무것도_바꾸지_않는다(t *testing.T) {
	for name, x := range map[string]struct {
		mine  func(s *Store) error
		other func(s *Store) error
		want  func(t *testing.T, s *Store)
		notes []LateNote // 되돌리기의 것
	}{
		"남도 핵심에 올렸다": {pinning(oldID, true), pinning(oldID, true), func(t *testing.T, s *Store) {
			if !pinned(t, s, oldID) {
				t.Error("핵심에서 내려갔다")
			}
		}, nil},
		"남이 먼저 치웠다": {removal(oldID), removal(oldID), stateIs(oldID, StateRemoved, ""), []LateNote{{Kind: noteKeptRemoved, Memory: oldID}}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 1)
			did := w.pcs[0].writes(h10, "", []string{oldID}, x.mine)
			undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(did.late.Op))
			again := w.pcs[0].writes(h12, "", []string{oldID}, reverting(undo.late.Op))
			c.t = c.t.Add(time.Hour)
			if err := x.other(s); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(did)
			if _, err := s.LedgerEntry(did.late.Op); err == nil {
				t.Fatal("원장에 적힌 쓰기다")
			}
			before := dumpOf(t, s, "memories", "ledger", "memory_versions", "proposals")
			for i, op := range []*offlineWrite{undo, again} {
				notes := [][]LateNote{x.notes, nil}[i]
				if l := w.mustSend(op); l.Outcome != LateApplied || !slices.Equal(l.Notes, notes) {
					t.Errorf("%d: %s %v", i, l.Outcome, l.Notes)
				}
				if l := w.send(op); l.Outcome != LateAlready || op.err != nil { // 다시 와도 한 번이다
					t.Errorf("다시 온 %d: %s %v", i, l.Outcome, op.err)
				}
			}
			sameDump(t, before, dumpOf(t, s, "memories", "ledger", "memory_versions", "proposals"))
			x.want(t, s)
		})
	}
}

func TestLate_되돌릴_기억_하나가_완전히_지워졌으면_나머지만_되돌린다(t *testing.T) {
	s, c := newTestStore(t)
	changed(fact("옛 값", "옛 글", "주제"), saveBy(fact("새 값", "새 글", "주제")))(t, s)
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID, bID}, reverting(setUpOp))
	c.t = c.t.Add(h10)
	forgetNow(t, s, bID)
	c.t = c.t.Add(24 * time.Hour)
	l := w.mustSend(undo)
	bodyIs(oldID, "옛 글")(t, s)
	if !slices.Equal(l.Notes, []LateNote{{Kind: noteForgotten, Memory: bID}}) {
		t.Errorf("알림 %v", l.Notes)
	}
	if _, err := s.Get(bID); !errors.Is(err, ErrNotFound) {
		t.Errorf("지운 기억이 돌아왔다: %v", err)
	}
}

// 되돌린 변경이 붙인 말은 갈라져도 함께 떨어진다: 되돌아온 글이 그 말의 등급을 지니면 안 된다.
func TestLate_갈라진_되돌리기도_붙였던_출처를_뗀다(t *testing.T) {
	body := "사용자가 고친 글"
	setup := changed(fact("기억", "처음 글", "주제"), updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}))
	splitCase{setup: setup, writes: two(h12, reverting(setUpOp), h11, tagEdit(oldID, "B")), want: func(t *testing.T, s *Store) {
		all(bodyIs(oldID, "처음 글"), tagsAre(oldID, "B"))(t, s)
		if m, err := s.Get(oldID); err != nil || m.Trust != TrustAgent {
			t.Errorf("등급 %s %v, 출처 %+v", m.Trust, err, m.Sources)
		}
	}}.run(t)
}

// 되살린 날은 서버가 준 날이면 그대로고, 시계가 틀린 컴퓨터가 새로 잡은 날이면 서버의 시계로 옮긴다.
func TestLate_되살린_끝나는_날은_한_번만_서버의_시계로_옮긴다(t *testing.T) {
	brief := fact("곧 끝날 기억", "처음 글", "")
	brief.Retention, brief.TTLDays = RetentionVolatile, 7
	for _, skew := range []time.Duration{-3 * time.Hour, 3 * time.Hour} {
		for _, k := range []struct {
			name  string
			after time.Duration
			want  func(start, sent time.Time) time.Time
		}{
			{"아직 남은 날", h12, func(start, _ time.Time) time.Time { return start.Add(7 * 24 * time.Hour) }},
			{"지난 날", 10 * 24 * time.Hour, func(_, made time.Time) time.Time { return made.Add(7 * 24 * time.Hour) }},
		} {
			t.Run(fmt.Sprint(k.name, skew), func(t *testing.T) {
				s, c := newTestStore(t)
				start := c.t
				changed(brief, bodyEdit(oldID, "둘째 글"))(t, s)
				w := goOffline(t, s, c, 2)
				w.pcs[0].skew = skew
				op := w.pcs[0].writes(k.after, "", []string{oldID}, restoring(oldID, 1))
				theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
				made := w.left.Add(k.after)
				c.t = c.t.Add(k.after + time.Hour)
				w.mustSend(theirs)
				w.mustSend(op)
				m, err := s.Get(oldID)
				if want := k.want(start, made); err != nil || m.Body != "처음 글" || m.ExpiresAt != want.UnixMilli() {
					t.Errorf("%q가 끝나는 날 %v %v, 바라는 것 %v", m.Body, time.UnixMilli(m.ExpiresAt), err, want)
				}
			})
		}
	}
}

// 등급만 오른 기억도 제 주제의 자리를 얻는다. 얻지 못하면 뒤의 새 기억이 그것을 대체하지 못해 한 주제에 현재값이 둘이다.
func TestLate_갈라진_쓰기로_등급만_오른_기억도_자리를_얻는다(t *testing.T) {
	web := fact("기억", "바탕", "주제")
	web.Source = Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
	words := []Source{{Kind: SourceQuote, Excerpt: userWords}}
	for name, run := range map[string]func(*Store) error{
		"다시 저장": saveBy(fact("기억", "바탕", "주제")),
		"태그 고침": updateBy(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Sources: words}),
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, web)
			w := goOffline(t, s, c, 2)
			op := w.pcs[0].writes(h10, "", []string{oldID}, run)
			other := w.pcs[1].writes(h11, "", []string{oldID}, tagEdit(oldID, "태그"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(other)
			w.mustSend(op)
			neu, _ := savedAs(t, s, fact("새 값", "새 글", "주제"))
			stateIs(oldID, StateSuperseded, neu.ID)(t, s)
			soundStore(t, s)
		})
	}
	t.Run("같은 글의 새 기억이 남은 기억에 합쳐짐", func(t *testing.T) {
		s, c := newTestStore(t)
		w := goOffline(t, s, c, 1)
		op := w.pcs[0].writes(h10, aID, nil, saveBy(fact("기억", "바탕", "주제")))
		c.t = c.t.Add(h10)
		seedMemory(t, s, oldID, web)
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(op)
		neu, _ := savedAs(t, s, fact("새 값", "새 글", "주제"))
		stateIs(oldID, StateSuperseded, neu.ID)(t, s)
		soundStore(t, s)
	})
}

// Late가 없는 되돌리기도 번호가 아니라 내용으로 확인한다. 내용이 다르면 지금처럼 거절한다.
func TestRevert_번호가_달라도_내용이_그대로면_되돌린다(t *testing.T) {
	other := "남의 글"
	for _, k := range []struct {
		name  string
		since func(*Store) error
		ok    bool
	}{
		{"핵심에 올렸다 내림", inTurn(pinning(oldID, true), pinning(oldID, false)), true},
		{"고쳤다가 도로 고침", inTurn(bodyEdit(oldID, other), bodyEdit(oldID, "A의 글")), true},
		{"확인함", reviewing(oldID, 0), true},
		{"글을 고침", bodyEdit(oldID, other), false},
		{"태그를 고침", tagEdit(oldID, "태그"), false},
		{"핵심에 올림", pinning(oldID, true), false},
		{"주기를 바꾼 확인", reviewing(oldID, 7), false},
		{"치움", removal(oldID), false},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
			change := changeBy(t, s, bodyEdit(oldID, "A의 글"))
			c.t = c.t.Add(time.Hour)
			if err := k.since(s); err != nil {
				t.Fatal(err)
			}
			was, err := s.Get(oldID)
			if err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(time.Hour)
			_, err = s.Revert(change, ai)
			if k.ok {
				if err != nil {
					t.Fatal(err)
				}
				bodyIs(oldID, "바탕")(t, s)
				if m, _ := s.Get(oldID); k.name == "확인함" && m.ReviewAt != was.ReviewAt {
					t.Errorf("뒤의 확인이 사라졌다: %d, 확인한 날 %d", m.ReviewAt, was.ReviewAt)
				}
				return
			}
			var conflict *RevertConflict
			if now, _ := s.Get(oldID); !errors.As(err, &conflict) || now.Version != was.Version {
				t.Errorf("%v, 버전 %d", err, now.Version)
			}
		})
	}
}

func TestRevertSession_밖에서_바뀌었다가_내용이_돌아온_기억은_되돌린다(t *testing.T) {
	mine := func(body string) func(*Store) error {
		return func(s *Store) error {
			_, _, err := s.UpdateWith(UpdateInput{ID: oldID, Body: &body, Who: Who{Actor: ActorAI, Session: "s-1"}})
			return err
		}
	}
	neutral := inTurn(pinning(oldID, true), pinning(oldID, false))
	for _, k := range []struct {
		name  string
		steps []func(*Store) error
		ok    bool
	}{
		{"끝에서 돌아옴", []func(*Store) error{mine("하나"), mine("둘"), neutral}, true},
		{"사이에서 돌아옴", []func(*Store) error{mine("하나"), neutral, mine("둘")}, true},
		{"사이에서 바뀐 태그가 남음", []func(*Store) error{mine("하나"), tagEdit(oldID, "태그"), mine("둘")}, false},
		{"끝에서 바뀐 글이 남음", []func(*Store) error{mine("하나"), mine("둘"), bodyEdit(oldID, "남의 글")}, false},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, _ := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
			if err := inTurn(k.steps...)(s); err != nil {
				t.Fatal(err)
			}
			_, err := s.RevertSession("s-1", ai)
			var c *RevertConflict
			if k.ok {
				if err != nil {
					t.Fatal(err)
				}
				bodyIs(oldID, "바탕")(t, s)
			} else if !errors.As(err, &c) {
				t.Errorf("%v", err)
			}
		})
	}
}

// 되돌리기가 치워진 기억을 되살리는 것은 그 변경이 치운 것이었을 때뿐이다. 글을 고친 것을 되돌렸으면 남이 치운 채로 두고 알린다.
func TestLate_글을_되돌린_것은_그새_치워진_기억을_되살리지_않는다(t *testing.T) {
	for name, k := range map[string]struct {
		change, theirs func(*Store) error
		state          string
	}{
		"글을 고친 것": {bodyEdit(oldID, "둘째 글"), removal(oldID), StateRemoved},
		"치운 것":    {removal(oldID), tagEdit(oldID, "B"), StateCurrent},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			changed(fact("기억", "처음 글", "주제"), k.change)(t, s)
			w := goOffline(t, s, c, 2)
			undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(setUpOp))
			theirs := w.pcs[1].writes(h11, "", []string{oldID}, k.theirs)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(theirs)
			l := w.mustSend(undo)
			stateIs(oldID, k.state, "")(t, s)
			if noted := slices.Contains(l.Notes, LateNote{Kind: noteKeptRemoved, Memory: oldID}); noted != (k.state == StateRemoved) {
				t.Errorf("알림 %v", l.Notes)
			}
			if !textKeptIn(t, s, "처음 글") {
				t.Error("되돌린 글이 이력에 없다")
			}
		})
	}
}

// 서버에 끝나는 날이 둘 있었으면(지난 뒤 두 번 되살림) 되살린 버전의 날은 이미 서버의 시계의 것이라 옮기지 않는다.
func TestLate_서버에_있던_다른_끝나는_날로_되살리면_그날_그대로다(t *testing.T) {
	brief := fact("곧 끝날 기억", "처음 글", "")
	brief.Retention, brief.TTLDays = RetentionVolatile, 7
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, brief)
	c.t = c.t.Add(8 * 24 * time.Hour)
	for range 2 {
		if err := restoring(oldID, 1)(s); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(24 * time.Hour)
	}
	vs, err := s.History(oldID)
	if err != nil || len(vs) != 3 || vs[1].Memory.ExpiresAt == vs[2].Memory.ExpiresAt || vs[1].Memory.ExpiresAt <= c.t.UnixMilli() {
		t.Fatalf("%+v %v", vs, err)
	}
	w := goOffline(t, s, c, 2)
	w.pcs[0].skew = 3 * time.Hour
	op := w.pcs[0].writes(h12, "", []string{oldID}, restoring(oldID, 2))
	theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	c.t = c.t.Add(h13)
	w.mustSend(theirs)
	w.mustSend(op)
	if m, err := s.Get(oldID); err != nil || m.ExpiresAt != vs[1].Memory.ExpiresAt {
		t.Errorf("끝나는 날 %v %v, 바라는 것 %v", time.UnixMilli(m.ExpiresAt), err, time.UnixMilli(vs[1].Memory.ExpiresAt))
	}
}
