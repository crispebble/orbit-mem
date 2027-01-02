package memory

import (
	"flag"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 갈라진 되돌리기가 줄마다 무엇을 거두는지다: 상관없는 남의 변경이 끼었다고 결과가 달라지면 안 된다.

func quoting(id, words string) func(*Store) error {
	return updateBy(UpdateInput{ID: id, Sources: []Source{{Kind: SourceQuote, Excerpt: words}}})
}

func doing(t *testing.T, s *Store, run func(*Store) error) {
	t.Helper()
	if err := run(s); err != nil {
		t.Fatal(err)
	}
}

// pinnedOnly는 핵심에 있는 기억이 ids뿐인지 본다.
func pinnedOnly(ids ...string) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		var got []string
		for id, m := range currentValues(t, s) {
			if m.pinned {
				got = append(got, id)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, ids) {
			t.Errorf("핵심에 있는 기억 %q, 바라는 것 %q", got, ids)
		}
	}
}

// chain은 끊긴 컴퓨터가 옛 기억을 first로, first를 second로 대체하고 그 세션을 되돌린 것이다. 두 저장은 서버에 왔고 되돌리기는 아직이다.
func chain(t *testing.T, topic string, pin bool, first, second string) (*Store, *apart, *offlineWrite) {
	t.Helper()
	s, c := newTestStore(t)
	old := fact("옛 포트", "8080", topic)
	old.Pin = pin
	seedMemory(t, s, oldID, old)
	w := goOffline(t, s, c, 1)
	next := func(title, body, over string) func(*Store) error {
		in := fact(title, body, topic)
		in.Supersedes = []string{over}
		return saveIn("s-1", in)
	}
	a := w.pcs[0].writes(h10, first, []string{oldID}, next("중간 포트", "7070", oldID))
	b := w.pcs[0].writes(h10+time.Minute, second, []string{first}, next("새 포트", "9090", first))
	undo := w.pcs[0].writes(h11, "", []string{first, second, oldID}, revertingSession("s-1"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(a)
	w.mustSend(b)
	return s, w, undo
}

func TestLate_대체_사슬을_되돌리면_맨_앞의_기억만_다시_선다(t *testing.T) {
	for _, topic := range []string{"포트", ""} {
		for _, pin := range []bool{false, true} {
			for name, theirs := range map[string]func(*Store) error{
				"끼어든 것 없음":    nil,
				"B에 남의 태그":    tagEdit(bID, "남의 태그"),
				"A에 남의 태그":    tagEdit(aID, "남의 태그"),
				"옛 기억에 남의 태그": tagEdit(oldID, "남의 태그"),
			} {
				t.Run(fmt.Sprintf("주제=%q 핵심=%v %s", topic, pin, name), func(t *testing.T) {
					s, w, undo := chain(t, topic, pin, aID, bID)
					if theirs != nil {
						doing(t, s, theirs)
					}
					if l := w.mustSend(undo); l.Outcome != LateApplied || len(l.Notes) != 0 {
						t.Errorf("%q %v", l.Outcome, l.Notes)
					}
					all(bodyIs(oldID, "8080"), stateIs(aID, StateSuperseded, oldID))(t, s)
					if now := currentValues(t, s); len(now) != 1 {
						t.Errorf("현재값 %v", now)
					}
					if pin {
						pinnedOnly(oldID)(t, s)
					}
					if got := lostTexts(t, s); len(got) != 0 {
						t.Errorf("표시 %q", got)
					}
				})
			}
		}
	}
}

// 거둔 기억은 바로 앞의 기억이 아니라 사슬 끝에서 다시 선 기억을 가리킨다. 적는 차례(id)에 달리지 않는다.
func TestLate_되돌린_사슬의_기억은_모두_다시_선_기억을_가리킨다(t *testing.T) {
	for _, ids := range [][2]string{{aID, bID}, {bID, aID}} {
		t.Run(ids[0], func(t *testing.T) {
			s, w, undo := chain(t, "", false, ids[0], ids[1])
			doing(t, s, tagEdit(ids[1], "남의 태그"))
			w.mustSend(undo)
			all(bodyIs(oldID, "8080"), stateIs(aID, StateSuperseded, oldID), stateIs(bID, StateSuperseded, oldID))(t, s)
		})
	}
}

// 남의 근거로 남은 기억이 있으면 그것이 대체했던 옛 글은 사슬이 길어도 함께 서지 않고 그 옆에 보인다.
func TestLate_대체_사슬에서_남의_근거로_남은_기억만_선다(t *testing.T) {
	for _, topic := range []string{"포트", ""} {
		for name, k := range map[string]struct{ said, stays, words string }{
			"뒤의 기억": {bID, bID, "9090이야"},
			"앞의 기억": {aID, aID, "7070이야"},
		} {
			t.Run(fmt.Sprintf("주제=%q %s", topic, name), func(t *testing.T) {
				s, w, undo := chain(t, topic, false, aID, bID)
				doing(t, s, quoting(k.said, k.words))
				l := w.mustSend(undo)
				if l.Outcome != LateSplit || !slices.Equal(l.Notes, []LateNote{{Kind: noteKeptSaid, Memory: k.stays}}) {
					t.Errorf("%q %v", l.Outcome, l.Notes)
				}
				if now := currentValues(t, s); len(now) != 1 || now[k.stays].body == "" {
					t.Errorf("현재값 %v", now)
				}
				if got := lostTexts(t, s); !slices.ContainsFunc(got, func(x string) bool { return strings.HasPrefix(x, k.stays+": 8080 < ") }) {
					t.Errorf("표시 %q", got)
				}
			})
		}
	}
}

// 남이 B를 제 기억으로 다시 대체했으면, 되돌린 줄이 아닌 그 대체가 남는다.
func TestLate_남이_다시_대체한_뒤의_되돌리기는_남의_기억을_물리지_않는다(t *testing.T) {
	for _, topic := range []string{"포트", ""} {
		t.Run(fmt.Sprintf("주제=%q", topic), func(t *testing.T) {
			s, w, undo := chain(t, topic, false, aID, bID)
			alreadyDone(t, s, "l-3333000000c1", cID, replacing(fact("남의 포트", "6060", topic), bID))
			if l := w.mustSend(undo); l.Outcome != LateSplit {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			all(bodyIs(cID, "6060"), stateIs(bID, StateSuperseded, cID))(t, s)
			if now := currentValues(t, s); len(now) != 1 {
				t.Errorf("현재값 %v", now)
			}
			if got := lostTexts(t, s); len(got) != 1 || !strings.HasPrefix(got[0], cID+": 8080 < ") {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

func TestLate_쓴_쪽이_다시_저장한_근거는_제_되돌리기를_막지_않는다(t *testing.T) {
	for _, tag := range []bool{false, true} {
		t.Run(fmt.Sprintf("남의 태그=%v", tag), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", ""))
			w := goOffline(t, s, c, 1)
			edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "9090"))
			again := fact("포트", "9090", "")
			again.Source = Source{Kind: SourceSession, Ref: "s-own"}
			resave := w.pcs[0].writes(h10+time.Minute, bID, []string{oldID}, saveBy(again))
			undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(edit.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(edit)
			w.mustSend(resave)
			if tag {
				doing(t, s, tagEdit(oldID, "남의 태그"))
			}
			if l := w.mustSend(undo); l.Outcome != LateApplied || len(l.Notes) != 0 {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			bodyIs(oldID, "8080")(t, s)
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

func TestLate_되돌리려던_저장이_남의_근거로_남으면_알린다(t *testing.T) {
	for _, pin := range []bool{false, true} {
		t.Run(fmt.Sprintf("핵심=%v", pin), func(t *testing.T) {
			s, c := newTestStore(t)
			w := goOffline(t, s, c, 1)
			in := fact("포트", "9090", "")
			in.Pin = pin
			save := w.pcs[0].writes(h10, aID, nil, saveBy(in))
			undo := w.pcs[0].writes(h11, "", []string{aID}, reverting(save.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(save)
			doing(t, s, quoting(aID, "포트는 9090이야"))
			if l := w.mustSend(undo); l.Outcome != LateApplied || !slices.Equal(l.Notes, []LateNote{{Kind: "kept_said", Memory: aID}}) {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			all(bodyIs(aID, "9090"), pinnedOnly())(t, s)
		})
	}
}

// 저장한 글에 근거가 붙은 뒤 그 세션이 이어 고쳤으면, 남는 것은 근거가 말한 글이지 되돌린 줄만 말한 글이 아니다. 이어 고칠 때 붙인
// 제 근거는 함께 떨어진다.
func TestLate_되돌린_글의_근거는_남의_근거로_남은_글에_붙어_있지_않는다(t *testing.T) {
	for name, seeded := range map[string]bool{"고친 기억": true, "만든 기억": false} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			id, first := aID, saveIn("s-1", fact("포트", "9090", ""))
			if seeded {
				id, first = oldID, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9090")})
				seedMemory(t, s, oldID, fact("포트", "8080", ""))
			}
			w := goOffline(t, s, c, 1)
			one := w.pcs[0].writes(h10, aID, nil, first)
			two := w.pcs[0].writes(h10+time.Minute, "", []string{id}, editIn("s-1", UpdateInput{ID: id, Body: textOf("9091"),
				Sources: []Source{{Kind: SourceQuote, Excerpt: "9091이야"}}}))
			undo := w.pcs[0].writes(h11, "", []string{id}, revertingSession("s-1"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(one)
			doing(t, s, updateBy(UpdateInput{ID: id, Sources: []Source{{Kind: SourceSession, Ref: "s-9"}}}))
			w.mustSend(two)
			w.mustSend(undo)
			bodyIs(id, "9090")(t, s)
			if m := getNow(t, s, id); m.Trust != TrustAgent || slices.ContainsFunc(m.Sources, func(src Source) bool { return src.Kind == SourceQuote }) {
				t.Errorf("등급 %s, 출처 %+v", m.Trust, m.Sources)
			}
		})
	}
}

// 되살린 기억도 남의 근거가 붙었으면 거두지 않는다. 그것이 물린 기억은 함께 서지 않는다.
func TestLate_남이_근거를_붙인_되살린_기억은_거두지_않는다(t *testing.T) {
	for _, topic := range []string{"포트", ""} {
		t.Run(fmt.Sprintf("주제=%q", topic), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("옛 포트", "8080", topic))
			doing(t, s, bodyEdit(oldID, "8081"))
			if topic == "" {
				doing(t, s, removal(oldID))
			} else {
				alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("새 포트", "9090", topic)))
			}
			w := goOffline(t, s, c, 1)
			restore := w.pcs[0].writes(h10, "", []string{oldID}, restoring(oldID, 1))
			undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(restore.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(restore)
			doing(t, s, quoting(oldID, "8080이야"))
			l := w.mustSend(undo)
			if !slices.Equal(l.Notes, []LateNote{{Kind: noteKeptSaid, Memory: oldID}}) {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			bodyIs(oldID, "8080")(t, s)
			if now := currentValues(t, s); len(now) != 1 {
				t.Errorf("현재값 %v", now)
			}
			if got := lostTexts(t, s); topic != "" && !slices.ContainsFunc(got, func(x string) bool { return strings.HasPrefix(x, oldID+": 9090 < ") }) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 두 고침이 남의 글에 졌고 그 가운데 뒤의 것만 되돌리면, 쓴 쪽에서 선 글은 앞의 고침이다. 여기서는 그것이 밀린 글이다.
func TestLate_이미_진_두_고침_가운데_뒤의_것만_되돌리면_앞의_것이_밀린_글로_남는다(t *testing.T) {
	for _, tag := range []bool{false, true} {
		t.Run(fmt.Sprintf("남의 태그=%v", tag), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			one := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 첫 글"))
			two := w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, bodyEdit(oldID, "A의 둘째 글"))
			undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(two.late.Op))
			theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			for _, op := range []*offlineWrite{one, two, theirs} {
				w.mustSend(op)
			}
			if tag {
				doing(t, s, tagEdit(oldID, "남의 태그"))
			}
			stood := getNow(t, s, oldID).UpdatedAt
			w.mustSend(undo)
			if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": A의 첫 글 < 바탕"}) {
				t.Errorf("표시 %q", got)
			}
			bodyIs(oldID, "B의 글")(t, s)
			if got := getNow(t, s, oldID).UpdatedAt; got != stood {
				t.Errorf("글이 그대로인데 고친 때가 %d에서 %d로 옮겨졌다", stood, got)
			}
		})
	}
}

// 남이 기억을 다른 기억으로 대체해 고친 글이 밀렸으면, 남이 알던 공통 글은 밀린 글의 표시에 있는 것이다. 되돌린 글을 공통 글로 표시하면
// 되돌린 것을 바탕으로 합치게 된다. 돌아온 글이 그 공통 글이면 알릴 것이 없다.
func TestLate_대체되어_밀린_고침을_되돌리면_표시의_공통_글은_되돌린_글이_아니다(t *testing.T) {
	for _, both := range []bool{false, true} {
		t.Run(fmt.Sprintf("모두 되돌림=%v", both), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			mine := []*offlineWrite{
				w.pcs[0].writes(h10, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("A의 첫 글")})),
				w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("A의 둘째 글")})),
			}
			run, want := reverting(mine[1].late.Op), []string{bID + ": A의 첫 글 < 바탕"}
			if both {
				run, want = revertingSession("s-1"), nil
			}
			undo := w.pcs[0].writes(h12, "", []string{oldID}, run)
			theirs := w.pcs[1].writes(h11, bID, []string{oldID}, replacing(fact("대신", "B의 글", ""), oldID))
			c.t = c.t.Add(24 * time.Hour)
			for _, op := range append(mine, theirs, undo) {
				w.mustSend(op)
			}
			all(bodyIs(bID, "B의 글"), stateIs(oldID, StateSuperseded, bID))(t, s)
			if got := lostTexts(t, s); !slices.Equal(got, want) {
				t.Errorf("표시 %q, 바라는 것 %q", got, want)
			}
		})
	}
}

func TestLate_핵심을_물려받은_대체를_되돌리면_핵심도_돌아간다(t *testing.T) {
	for _, topic := range []string{"포트", ""} {
		t.Run(fmt.Sprintf("주제=%q", topic), func(t *testing.T) {
			s, c := newTestStore(t)
			old := fact("옛 포트", "8080", topic)
			old.Pin = true
			seedMemory(t, s, oldID, old)
			w := goOffline(t, s, c, 1)
			save := w.pcs[0].writes(h10, aID, []string{oldID}, replacing(fact("새 포트", "9090", topic), oldID))
			undo := w.pcs[0].writes(h11, "", []string{aID, oldID}, reverting(save.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(save)
			pinnedOnly(aID)(t, s)
			doing(t, s, tagEdit(aID, "남의 태그"))
			if l := w.mustSend(undo); l.Outcome != LateApplied || len(l.Notes) != 0 {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			all(bodyIs(oldID, "8080"), stateIs(aID, StateSuperseded, oldID), pinnedOnly(oldID))(t, s)
		})
	}
}

// 저장하며 스스로 핵심에 올린 기억을 거두면 그 핵심은 없던 것이 된다: 옛 기억이 물려받지 않는다.
func TestLate_스스로_핵심에_오른_저장을_되돌려도_옛_기억이_핵심을_얻지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
	w := goOffline(t, s, c, 1)
	in := fact("새 포트", "9090", "포트")
	in.Pin = true
	save := w.pcs[0].writes(h10, aID, []string{oldID}, replacing(in, oldID))
	undo := w.pcs[0].writes(h11, "", []string{aID, oldID}, reverting(save.late.Op))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(save)
	pinnedOnly(aID)(t, s)
	doing(t, s, tagEdit(aID, "남의 태그"))
	w.mustSend(undo)
	all(bodyIs(oldID, "8080"), pinnedOnly())(t, s)
}

// 남이 먼저 되돌린 줄은 그때 제 값을 거뒀다. 그 뒤에 남이 같은 글을 다시 적은 것은 이 되돌리기가 거둘 것이 아니다.
func TestLate_남이_먼저_되돌린_줄은_다시_거두지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, bodyEdit(oldID, "9090"))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(change))
	c.t = c.t.Add(time.Hour)
	doing(t, s, reverting(change))
	c.t = c.t.Add(time.Hour)
	doing(t, s, bodyEdit(oldID, "9090"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	bodyIs(oldID, "9090")(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 세션의 앞 줄을 남이 되돌려 기억이 그 줄 앞으로 갔으면, 뒷줄이 한 일도 거기 남아 있지 않다. 뒷줄을 거둔다고 되돌려진 앞 줄의 글이
// 다시 서면 안 된다.
func TestLate_남의_되돌리기가_이미_지나온_줄은_거두지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	c.t = c.t.Add(time.Minute)
	first := changeBy(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9090")}))
	c.t = c.t.Add(time.Minute)
	doing(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9091")}))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID}, revertingSession("s-1"))
	for _, theirs := range []func(*Store) error{bodyEdit(oldID, "9090"), reverting(first), tagEdit(oldID, "남의 태그")} {
		c.t = c.t.Add(time.Hour)
		doing(t, s, theirs)
	}
	bodyIs(oldID, "8080")(t, s)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	bodyIs(oldID, "8080")(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 그 기억을 대체한 남의 기억이 이미 되돌린 글이면 잃은 글이 없다.
func TestLate_대체한_기억이_이미_되돌린_글이면_표시하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, bodyEdit(oldID, "9090"))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(change))
	c.t = c.t.Add(time.Hour)
	alreadyDone(t, s, "l-3333000000c1", cID, replacing(fact("새 포트", "7070", ""), oldID))
	doing(t, s, updateBy(UpdateInput{ID: cID, Title: textOf("포트"), Body: textOf("8080")}))
	c.t = c.t.Add(24 * time.Hour)
	if l := w.mustSend(undo); l.Outcome != LateApplied || len(l.Notes) != 0 {
		t.Errorf("%q %v", l.Outcome, l.Notes)
	}
	all(bodyIs(cID, "8080"), stateIs(oldID, StateSuperseded, cID))(t, s)
	if vs, err := s.History(oldID); err != nil || slices.ContainsFunc(vs, func(v Version) bool { return v.Action == actionSplitLost }) {
		t.Errorf("밀린 글을 이력에 남겼다: %+v %v", vs, err)
	}
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

func TestLate_갈라진_되돌리기도_재검토일을_앞으로_돌리고_뒤의_확인은_지킨다(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("뒤의 확인=%v", again), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", ""))
			due := getNow(t, s, oldID).ReviewAt
			c.t = c.t.Add(24 * time.Hour)
			change := changeBy(t, s, reviewing(oldID, 30))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(change))
			c.t = c.t.Add(time.Hour)
			doing(t, s, pinning(oldID, true)) // 태그를 다는 것은 확인으로 친다
			if again {
				c.t = c.t.Add(time.Hour)
				doing(t, s, reviewing(oldID, 0))
				due = c.t.Add(DefaultReviewDays * 24 * time.Hour).UnixMilli()
			}
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(undo)
			if m := getNow(t, s, oldID); m.ReviewAt != due || reviewPeriod(m.ReviewDays) != DefaultReviewDays {
				t.Errorf("재검토일 %v (%d일마다), 바라는 것 %v", time.UnixMilli(m.ReviewAt), m.ReviewDays, time.UnixMilli(due))
			}
		})
	}
}

// 끝나는 날이 지난 임시 기억이 되살아나면, 끊김 없는 되돌리기처럼 그 수명만큼 새로 얻는다. 아니면 다음 정리가 곧 다시 치운다.
func TestLate_갈라진_되돌리기로_되살아난_임시_기억은_끝나는_날을_새로_얻는다(t *testing.T) {
	s, c := newTestStore(t)
	brief := fact("곧 끝날 기억", "임시", "")
	brief.Retention, brief.TTLDays = RetentionVolatile, 1
	seedMemory(t, s, oldID, brief)
	alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("다른 기억", "처음", "")))
	w := goOffline(t, s, c, 1)
	one := w.pcs[0].writes(h10, "", []string{oldID}, func(s *Store) error {
		state := StateRemoved
		return editIn("s-1", UpdateInput{ID: oldID, State: &state, Action: "remove"})(s)
	})
	two := w.pcs[0].writes(h11, "", []string{cID}, editIn("s-1", UpdateInput{ID: cID, Body: textOf("둘째")}))
	undo := w.pcs[0].writes(72*time.Hour, "", []string{oldID, cID}, revertingSession("s-1"))
	made := w.left.Add(72 * time.Hour)
	c.t = c.t.Add(96 * time.Hour)
	w.mustSend(one)
	w.mustSend(two)
	doing(t, s, tagEdit(cID, "남의 태그"))
	w.mustSend(undo)
	all(bodyIs(oldID, "임시"), bodyIs(cID, "처음"))(t, s)
	if got, want := getNow(t, s, oldID).ExpiresAt, made.Add(24*time.Hour).UnixMilli(); got != want {
		t.Errorf("끝나는 날 %v, 바라는 것 %v", time.UnixMilli(got), time.UnixMilli(want))
	}
}

func TestLate_되돌릴_기억이_모두_완전히_지워졌으면_남은_것이_없다고_답한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	doing(t, s, bodyEdit(oldID, "고친 글"))
	line := changeBy(t, s, tagEdit(oldID, "태그"))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(line))
	forgetNow(t, s, oldID)
	c.t = c.t.Add(24 * time.Hour)
	if l := w.mustSend(undo); l.Outcome != LateDropped || !slices.Equal(l.Notes, []LateNote{{Kind: noteForgotten, Memory: oldID}}) {
		t.Errorf("%q %v", l.Outcome, l.Notes)
	}
}

// 쓴 쪽이 만든 기억은 완전히 지워졌어도, 그것이 여기서 밀어낸 남의 기억은 돌아온다. 그러면 남은 것이 없는 되돌리기가 아니다.
func TestLate_만든_기억이_완전히_지워졌어도_밀려난_남의_기억은_돌아온다(t *testing.T) {
	s, c := newTestStore(t)
	w := goOffline(t, s, c, 2)
	theirs := w.pcs[1].writes(h10-time.Minute, cID, nil, saveBy(fact("남의 포트", "6060", "포트")))
	save := w.pcs[0].writes(h10, aID, nil, saveBy(fact("새 포트", "9090", "포트")))
	undo := w.pcs[0].writes(h11, "", []string{aID}, reverting(save.late.Op))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(save)
	stateIs(cID, StateSuperseded, aID)(t, s)
	forgetNow(t, s, aID)
	if l := w.mustSend(undo); l.Outcome != LateApplied || !slices.Equal(l.Notes, []LateNote{{Kind: noteForgotten, Memory: aID}}) {
		t.Errorf("%q %v", l.Outcome, l.Notes)
	}
	bodyIs(cID, "6060")(t, s)
}

// 기억 하나가 지워졌고 다른 하나는 이미 되돌려져 있으면 할 일이 없었을 뿐이지, 되돌릴 기억이 하나도 남지 않은 것이 아니다.
func TestLate_지워지지_않은_기억이_하나라도_있으면_남은_것이_없다고_답하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("다른 기억", "처음", "")))
	doing(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9090")}))
	other := changeBy(t, s, editIn("s-1", UpdateInput{ID: cID, Body: textOf("둘째")}))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID, cID}, revertingSession("s-1"))
	c.t = c.t.Add(24 * time.Hour)
	doing(t, s, reverting(other))
	forgetNow(t, s, oldID)
	if l := w.mustSend(undo); l.Outcome != LateApplied || !slices.Equal(l.Notes, []LateNote{{Kind: noteForgotten, Memory: oldID}}) {
		t.Errorf("%q %v", l.Outcome, l.Notes)
	}
	bodyIs(cID, "처음")(t, s)
}

// 되돌리려던 저장을 남이 먼저 치웠으면 그대로 치워져 있다. 그것이 대체했던 기억만 돌아온다.
func TestLate_남이_먼저_치운_저장을_되돌리면_치워진_채로_옛_기억만_돌아온다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
	w := goOffline(t, s, c, 1)
	save := w.pcs[0].writes(h10, aID, []string{oldID}, replacing(fact("새 포트", "9090", "포트"), oldID))
	undo := w.pcs[0].writes(h11, "", []string{aID, oldID}, reverting(save.late.Op))
	w.mustSend(save)
	c.t = w.left.Add(h10 + time.Minute)
	doing(t, s, removal(aID))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	all(bodyIs(oldID, "8080"), stateIs(aID, StateRemoved, ""))(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 되돌려 앞의 자리로 간 기억이 거기서는 핵심에 오를 수 없으면 핵심에서 빠진다. 그새 남이 핵심에 올렸어도 그렇다.
func TestLate_되돌려_핵심에_오를_수_없는_자리로_가면_핵심에서_빠진다(t *testing.T) {
	s, c := newTestStore(t)
	in := fact("포트", "8080", "")
	in.Scope = "project:demo"
	seedMemory(t, s, oldID, in)
	w := goOffline(t, s, c, 1)
	global := ScopeGlobal
	move := w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Scope: &global}))
	undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(move.late.Op))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(move)
	doing(t, s, pinning(oldID, true))
	w.mustSend(undo)
	if m := getNow(t, s, oldID); m.Scope != "project:demo" || m.Pinned {
		t.Errorf("적용 대상 %s, 핵심 %v", m.Scope, m.Pinned)
	}
}

// 되돌아온 긴 글이 그새 다른 기억이 들어온 핵심에 들지 않으면 핵심에서 빠지고 알린다.
func TestLate_되돌아온_글이_핵심에_들지_않으면_빠지고_알린다(t *testing.T) {
	s, c := newTestStore(t)
	long := func(title string) SaveInput {
		in := fact(title, strings.Repeat("가", UserCoreRunes/3), "")
		in.Pin = true
		return in
	}
	seedMemory(t, s, oldID, long("긴 글"))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, bodyEdit(oldID, "짧은 글"))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(change))
	c.t = c.t.Add(24 * time.Hour)
	alreadyDone(t, s, "l-3333000000a1", aID, saveBy(long("남의 긴 글")))
	alreadyDone(t, s, "l-3333000000b1", bID, saveBy(long("남의 다른 긴 글")))
	doing(t, s, tagEdit(oldID, "남의 태그"))
	pinnedOnly(oldID, aID, bID)(t, s)
	if l := w.mustSend(undo); !slices.Equal(l.Notes, []LateNote{{Kind: noteCoreFull, Memory: oldID}}) {
		t.Errorf("%q %v", l.Outcome, l.Notes)
	}
	all(bodyIs(oldID, strings.Repeat("가", UserCoreRunes/3)), pinnedOnly(aID, bID))(t, s)
}

// 세션의 줄을 남이 되돌렸다가 다시 살렸고 글도 이미 앞의 것이면 적을 것이 없다. 그래도 제 주제의 자리는 지킨다: 잃으면 뒤에 같은
// 주제로 저장한 기억과 함께 현재값이 된다.
func TestLate_적을_것이_없는_되돌리기도_주제의_자리를_비워_두지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", "포트"))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9090")}))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h11, "", []string{oldID}, revertingSession("s-1"))
	c.t = c.t.Add(time.Hour)
	back := changeBy(t, s, func(s *Store) error { _, err := s.Revert(change, Who{Actor: ActorAI, Session: "s-2"}); return err })
	doing(t, s, func(s *Store) error { _, err := s.Revert(back, Who{Actor: ActorAI, Session: "s-3"}); return err })
	doing(t, s, bodyEdit(oldID, "8080"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	bodyIs(oldID, "8080")(t, s)
	doing(t, s, saveBy(fact("새 포트", "7070", "포트")))
	if now := currentValues(t, s); len(now) != 1 {
		t.Errorf("현재값 %v", now)
	}
}

// 도착하자마자 남의 기억에 밀린 저장은 이미 물러나 있다: 되돌려도 무엇에 대체됐는지는 그대로다.
func TestLate_오자마자_밀린_저장을_되돌려도_그_상태는_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	w := goOffline(t, s, c, 2)
	save := w.pcs[0].writes(h10-time.Minute, aID, nil, saveBy(fact("새 포트", "9090", "포트")))
	undo := w.pcs[0].writes(h11, "", []string{aID}, reverting(save.late.Op))
	theirs := w.pcs[1].writes(h10, cID, nil, saveBy(fact("남의 포트", "6060", "포트")))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(save)
	stateIs(aID, StateSuperseded, cID)(t, s)
	doing(t, s, tagEdit(aID, "남의 태그"))
	w.mustSend(undo)
	all(bodyIs(cID, "6060"), stateIs(aID, StateSuperseded, cID))(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 되돌리기의 되돌리기로 쓴 쪽이 바꾼 것은 없던 일이 된다. 첫 되돌리기가 세운 글이 이미 남의 글에 졌으면, 남의 글이 남는다.
func TestLate_되돌리기의_되돌리기는_그새_이긴_남의_글을_덮지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, bodyEdit(oldID, "9090"))
	w := goOffline(t, s, c, 2)
	undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
	again := w.pcs[0].writes(h12, "", []string{oldID}, reverting(undo.late.Op))
	theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "7070"))
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range []*offlineWrite{undo, theirs, again} {
		w.mustSend(op)
	}
	bodyIs(oldID, "7070")(t, s)
}

// 첫 되돌리기가 도착하면서 이미 졌어도 남의 글은 남는다. 그것이 남긴 표시의 글은 쓴 쪽이 세우려다 도로 거둔 글이라 함께 닫힌다.
func TestLate_진_되돌리기가_남긴_표시는_그_되돌리기를_되돌리면_닫힌다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, bodyEdit(oldID, "9090"))
	w := goOffline(t, s, c, 2)
	undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
	again := w.pcs[0].writes(h12, "", []string{oldID}, reverting(undo.late.Op))
	theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "7070"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(undo)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 8080 < 9090"}) {
		t.Fatalf("진 되돌리기 뒤 표시 %q", got)
	}
	w.mustSend(again)
	bodyIs(oldID, "7070")(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 진 글을 셋째가 이어 고쳐 이긴 것이면 그 글은 돌아온 것이다. 그것을 되돌리면, 진 적이 없을 때와 같이 때가 늦은 쪽이 선다.
func TestLate_이어_고쳐_돌아온_글을_되돌리면_진_적이_없을_때와_같다(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("진 적=%v", lost), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", ""))
			w := goOffline(t, s, c, 3)
			edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "9090"))
			undo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(edit.late.Op))
			theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "7070"))
			w.mustSend(edit)
			w.pcs[2].receive()
			more := w.pcs[2].writes(h12, "", []string{oldID}, bodyEdit(oldID, "9292"))
			c.t = c.t.Add(24 * time.Hour)
			if lost {
				w.mustSend(theirs)
			}
			w.mustSend(more)
			bodyIs(oldID, "9292")(t, s)
			w.mustSend(undo)
			bodyIs(oldID, "8080")(t, s)
			if got := lostTexts(t, s); !slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, oldID+": 9292 < ") }) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 첫 되돌리기가 여기서 세운 것이 쓴 쪽이 모르는 남의 글이면, 그 되돌리기를 거두며 덮는 그 글에는 표시가 있다.
func TestLate_되돌리기의_되돌리기가_덮은_남의_글은_태그가_끼어도_표시한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	edit := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
	undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(edit.late.Op))
	again := w.pcs[0].writes(h13, "", []string{oldID}, reverting(undo.late.Op))
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range []*offlineWrite{theirs, edit, undo} {
		w.mustSend(op)
	}
	bodyIs(oldID, "B의 글")(t, s)
	doing(t, s, tagEdit(oldID, "남의 태그"))
	w.mustSend(again)
	bodyIs(oldID, "A의 글")(t, s)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": B의 글 < 바탕"}) {
		t.Errorf("표시 %q", got)
	}
}

// 핵심에 올린 것을 되돌리면, 그 핵심을 물려받은 기억도 내려온다. 그 전에 이미 핵심이던 기억은 물려받은 것이 아니다.
func TestLate_핵심에_올린_것을_되돌리면_물려받은_기억도_내려온다(t *testing.T) {
	for _, k := range []struct {
		name string
		own  bool
		take func(t *testing.T, s *Store)
	}{
		{"같은 주제로 저장", false, func(t *testing.T, s *Store) { doing(t, s, saveBy(fact("새 포트", "9090", "포트"))) }},
		{"지목해 대체", false, func(t *testing.T, s *Store) { doing(t, s, replacing(fact("새 포트", "9090", ""), oldID)) }},
		{"대체한 것을 또 대체", false, func(t *testing.T, s *Store) {
			doing(t, s, saveBy(fact("새 포트", "9090", "포트")))
			doing(t, s, saveBy(fact("더 새 포트", "9191", "포트")))
		}},
		{"대체한 것의 자리에 이미 핵심이던 기억이 옮겨 옴", true, func(t *testing.T, s *Store) {
			doing(t, s, saveBy(fact("새 포트", "9090", "포트")))
			doing(t, s, pinning(cID, true))
			doing(t, s, topicEdit(cID, "포트"))
		}},
		{"이미 핵심이던 기억이 옮겨 옴", true, func(t *testing.T, s *Store) {
			doing(t, s, pinning(cID, true))
			doing(t, s, topicEdit(cID, "포트"))
		}},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", "포트"))
			alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("다른 포트", "7070", "")))
			w := goOffline(t, s, c, 1)
			pin := w.pcs[0].writes(h10, "", []string{oldID}, pinning(oldID, true))
			undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(pin.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(pin)
			k.take(t, s)
			by := getNow(t, s, oldID).SupersededBy
			for m := getNow(t, s, by); m.State == StateSuperseded; m = getNow(t, s, by) {
				by = m.SupersededBy
			}
			pinnedOnly(by)(t, s)
			w.mustSend(undo)
			if k.own {
				pinnedOnly(by)(t, s)
			} else {
				pinnedOnly()(t, s)
			}
		})
	}
}

// 핵심을 물려받은 기억도 같은 세션이 고쳤으면, 되돌리기는 그 글도 핵심도 되돌린다.
func TestLate_되돌리는_세션이_고친_기억이_핵심을_물려받았어도_내려온다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", "포트"))
	alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("다른 포트", "7070", "")))
	w := goOffline(t, s, c, 1)
	pin := w.pcs[0].writes(h10, "", []string{oldID}, func(s *Store) error {
		_, _, err := s.SetPin(oldID, true, Who{Actor: ActorAI, Session: "s-1"})
		return err
	})
	edit := w.pcs[0].writes(h11, "", []string{cID}, editIn("s-1", UpdateInput{ID: cID, Body: textOf("6060")}))
	undo := w.pcs[0].writes(h12, "", []string{oldID, cID}, revertingSession("s-1"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(pin)
	w.mustSend(edit)
	doing(t, s, topicEdit(cID, "포트"))
	pinnedOnly(cID)(t, s)
	w.mustSend(undo)
	all(bodyIs(cID, "7070"), stateIs(oldID, StateSuperseded, cID), pinnedOnly())(t, s)
}

// 졌던 글의 표시를 누가 확인해 닫았어도, 그 글을 되돌리는 것이 이긴 글을 덮을 까닭은 생기지 않는다.
func TestLate_남의_글을_확인한_뒤에_온_되돌리기도_그_글을_덮지_않는다(t *testing.T) {
	for _, session := range []bool{false, true} {
		for name, confirm := range map[string]func(t *testing.T, s *Store, w *apart){
			"확인 없음": func(*testing.T, *Store, *apart) {},
			"앱에서 확인": func(t *testing.T, s *Store, _ *apart) {
				s.Guarded = true
				doing(t, s, reviewing(oldID, 0))
				s.Guarded = false
			},
			"앱에서 고침": func(t *testing.T, s *Store, _ *apart) {
				s.Guarded = true
				doing(t, s, bodyEdit(oldID, "6060"))
				s.Guarded = false
			},
			"표시를 본 컴퓨터에서 확인": func(t *testing.T, _ *Store, w *apart) {
				w.pcs[1].receive()
				w.mustSend(w.pcs[1].writes(h12+24*time.Hour, "", []string{oldID}, reviewing(oldID, 0)))
			},
		} {
			t.Run(fmt.Sprintf("세션=%v %s", session, name), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("포트", "8080", ""))
				w := goOffline(t, s, c, 2)
				edit := w.pcs[0].writes(h10, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9090")}))
				back := reverting(edit.late.Op)
				if session {
					back = revertingSession("s-1")
				}
				undo := w.pcs[0].writes(h12, "", []string{oldID}, back)
				theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "7070"))
				c.t = c.t.Add(24 * time.Hour)
				w.mustSend(edit)
				w.mustSend(theirs)
				confirm(t, s, w)
				stands := getNow(t, s, oldID).Body
				w.mustSend(undo)
				bodyIs(oldID, stands)(t, s)
				if got := lostTexts(t, s); len(got) != 0 {
					t.Errorf("표시 %q", got)
				}
			})
		}
	}
}

// 되돌리면 핵심으로 돌아올 기억이 끝내 다시 서지 못하면, 물러난 기억에 남은 핵심 표시는 그대로다. 나중에 되살리면 그 핵심이 돌아온다.
func TestLate_다시_서지_못한_기억의_핵심_표시는_그대로다(t *testing.T) {
	for _, k := range []struct {
		name   string
		theirs []func(*Store) error
		state  string
	}{
		{"다시 섬", []func(*Store) error{tagEdit(cID, "남의 태그")}, StateCurrent},
		{"자리에 남의 기억이 섬", []func(*Store) error{topicEdit(cID, "딴 주제"), saveBy(fact("남의 규칙", "6060", "규칙"))}, StateSuperseded},
		{"그새 치워짐", []func(*Store) error{removal(oldID)}, StateRemoved},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("옛 규칙", "8080", "규칙"))
			alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("새 규칙", "9090", "")))
			doing(t, s, pinning(oldID, true))
			w := goOffline(t, s, c, 1)
			move := w.pcs[0].writes(h10, "", []string{cID}, topicEdit(cID, "규칙"))
			undo := w.pcs[0].writes(h12, "", []string{cID, oldID}, reverting(move.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(move)
			for _, run := range k.theirs {
				doing(t, s, run)
			}
			w.mustSend(undo)
			if m := getNow(t, s, oldID); m.State != k.state || !m.Pinned {
				t.Errorf("%s, 핵심 %v", m.State, m.Pinned)
			}
		})
	}
}

// 되돌리면 없어질 대체를 거쳐 닿는 기억은, 되돌아올 기억을 대신한 것이 아니다. 그것을 남이 또 대체했는지에 달리지 않는다.
func TestLate_없어질_대체의_너머에_있는_기억은_되돌아올_기억을_막지_않는다(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("남이 대체=%v", replaced), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("하나", "하나의 글", "주제"))
			alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("둘", "둘의 글", "")))
			c.t = c.t.Add(time.Minute)
			doing(t, s, saveIn("s-1", fact("새 것", "새 글", "주제")))
			c.t = c.t.Add(time.Minute)
			topic := "주제"
			doing(t, s, editIn("s-1", UpdateInput{ID: cID, Topic: &topic}))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{cID, oldID}, revertingSession("s-1"))
			c.t = c.t.Add(time.Hour)
			if replaced {
				doing(t, s, replacing(fact("남의 것", "남의 글", ""), cID))
			} else {
				doing(t, s, tagEdit(cID, "남의 태그"))
			}
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(undo)
			bodyIs(oldID, "하나의 글")(t, s)
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 남이 옮겨 온 기억이 돌아올 기억의 자리에 서 있으면, 그 기억의 글을 이 되돌리기가 거두더라도 자리는 그것의 것이다.
func TestLate_남이_옮겨_온_기억의_자리는_어느_id로도_되돌아오는_기억이_얻지_않는다(t *testing.T) {
	for _, k := range []struct {
		gone, moved string
		back        bool // 글은 남이 먼저 되돌려 놓아 그 기억에 적을 것이 없다
	}{{aID, bID, false}, {bID, aID, false}, {aID, bID, true}, {bID, aID, true}} {
		t.Run(fmt.Sprintf("치운 기억 %s 적을 것 없음=%v", k.gone, k.back), func(t *testing.T) {
			gone, moved := k.gone, k.moved
			s, c := newTestStore(t)
			seedMemory(t, s, gone, fact("치운 것", "치운 글", "주제"))
			alreadyDone(t, s, "l-3333000000c1", moved, saveBy(fact("옮긴 것", "처음 글", "다른 주제")))
			c.t = c.t.Add(time.Minute)
			state := StateRemoved
			doing(t, s, editIn("s-1", UpdateInput{ID: gone, State: &state, Action: "remove"}))
			c.t = c.t.Add(time.Minute)
			doing(t, s, editIn("s-1", UpdateInput{ID: moved, Body: textOf("고친 글")}))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{moved, gone}, revertingSession("s-1"))
			c.t = c.t.Add(time.Hour)
			doing(t, s, topicEdit(moved, "주제"))
			if k.back {
				doing(t, s, bodyEdit(moved, "처음 글"))
			}
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(undo)
			all(bodyIs(moved, "처음 글"), stateIs(gone, StateSuperseded, moved))(t, s)
			if got := lostTexts(t, s); len(got) != 1 || !strings.HasPrefix(got[0], moved+": 치운 글 < ") {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 현재값인 채로 주제만 옮긴 기억이 돌아갈 자리에 남이 옮겨 온 기억이 서 있으면, 그 글도 이 되돌리기가 거두더라도 자리는 하나만 갖고
// 밀린 쪽이 보인다. 어느 쪽의 id가 앞서는지에 달리지 않는다.
func TestLate_주제를_되돌릴_자리에_남이_옮겨_온_기억이_있어도_되돌린다(t *testing.T) {
	for _, ids := range [][2]string{{aID, bID}, {bID, aID}} {
		t.Run("주제를 옮긴 기억 "+ids[0], func(t *testing.T) {
			left, came := ids[0], ids[1]
			s, c := newTestStore(t)
			seedMemory(t, s, left, fact("떠난 것", "떠난 글", "주제"))
			alreadyDone(t, s, "l-3333000000c1", came, saveBy(fact("옮긴 것", "처음 글", "다른 주제")))
			c.t = c.t.Add(time.Minute)
			topic := "새 주제"
			doing(t, s, editIn("s-1", UpdateInput{ID: left, Topic: &topic}))
			c.t = c.t.Add(time.Minute)
			doing(t, s, editIn("s-1", UpdateInput{ID: came, Body: textOf("고친 글")}))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{came, left}, revertingSession("s-1"))
			c.t = c.t.Add(time.Hour)
			doing(t, s, topicEdit(came, "주제"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(undo)
			all(bodyIs(left, "떠난 글"), stateIs(came, StateSuperseded, left))(t, s)
			if got := lostTexts(t, s); len(got) != 1 || !strings.HasPrefix(got[0], left+": 처음 글 < ") {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 치워진 기억의 글을 고친 세션을 되돌리는 사이에 남이 그 기억을 되살려, 세션이 떠난 주제에 두었다. 되돌리기는 거절되지 않고 자리는 하나만
// 갖는다.
func TestLate_남이_되살려_옮겨_온_기억의_자리로_돌아와도_되돌린다(t *testing.T) {
	for _, ids := range [][2]string{{aID, bID}, {bID, aID}} {
		for _, removed := range []bool{true, false} {
			t.Run(fmt.Sprintf("주제를 옮긴 기억 %s 치움=%v", ids[0], removed), func(t *testing.T) {
				left, came := ids[0], ids[1]
				s, c := newTestStore(t)
				seedMemory(t, s, left, fact("떠난 것", "떠난 글", "주제"))
				alreadyDone(t, s, "l-3333000000c1", came, saveBy(fact("온 것", "처음 글", "")))
				if removed {
					doing(t, s, removal(came))
				} else {
					doing(t, s, replacing(fact("대신한 것", "대신한 글", ""), came))
				}
				c.t = c.t.Add(time.Minute)
				topic, state := "새 주제", StateCurrent
				doing(t, s, editIn("s-1", UpdateInput{ID: left, Topic: &topic}))
				c.t = c.t.Add(time.Minute)
				doing(t, s, editIn("s-1", UpdateInput{ID: came, Body: textOf("고친 글")}))
				w := goOffline(t, s, c, 1)
				undo := w.pcs[0].writes(h11, "", []string{came, left}, revertingSession("s-1"))
				c.t = c.t.Add(time.Hour)
				doing(t, s, updateBy(UpdateInput{ID: came, State: &state, Action: "restore"}))
				doing(t, s, topicEdit(came, "주제"))
				c.t = c.t.Add(24 * time.Hour)
				w.mustSend(undo)
				all(bodyIs(left, "떠난 글"), stateIs(came, StateSuperseded, left))(t, s)
				if m := getNow(t, s, came); m.Body != "처음 글" {
					t.Errorf("되돌린 글 %q", m.Body)
				}
			})
		}
	}
}

// 핵심에 올린 것을 되돌려도, 남이 따로 핵심에 올린 기억은 그 기억을 대신해 서 있을 뿐이면 핵심에 남는다.
func TestLate_물려받지_않은_핵심은_올린_것을_되돌려도_남는다(t *testing.T) {
	t.Run("되돌리면서 비로소 그 기억에 밀려남", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("규칙", "8080", "규칙"))
		doing(t, s, func(s *Store) error {
			_, _, err := s.SetPin(oldID, true, Who{Actor: ActorAI, Session: "s-1"})
			return err
		})
		c.t = c.t.Add(time.Minute)
		topic := "딴 주제"
		doing(t, s, editIn("s-1", UpdateInput{ID: oldID, Topic: &topic}))
		w := goOffline(t, s, c, 1)
		undo := w.pcs[0].writes(h11, "", []string{oldID}, revertingSession("s-1"))
		c.t = c.t.Add(24 * time.Hour)
		alreadyDone(t, s, "l-3333000000a1", aID, saveBy(fact("남의 규칙", "6060", "규칙")))
		doing(t, s, pinning(aID, true))
		doing(t, s, tagEdit(oldID, "남의 태그"))
		w.mustSend(undo)
		all(stateIs(oldID, StateSuperseded, aID), pinnedOnly(aID))(t, s)
	})
	t.Run("핵심이던 기억을 다시 저장하며 대체", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("포트", "8080", ""))
		alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("다른 포트", "7070", "")))
		doing(t, s, pinning(cID, true))
		w := goOffline(t, s, c, 1)
		pin := w.pcs[0].writes(h10, "", []string{oldID}, pinning(oldID, true))
		undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(pin.late.Op))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(pin)
		doing(t, s, replacing(fact("다른 포트", "7070", ""), oldID))
		all(stateIs(oldID, StateSuperseded, cID), pinnedOnly(cID))(t, s)
		w.mustSend(undo)
		pinnedOnly(cID)(t, s)
	})
	t.Run("자리가 모자라 물려받지 못한 것을 나중에 올림", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("포트", "8080", ""))
		for _, r := range []string{"가", "나", "다"} { // 셋이 핵심의 한도(UserCoreRunes)를 거의 채운다
			doing(t, s, saveBy(fact("규칙 "+r, strings.Repeat(r, 900), "")))
		}
		w := goOffline(t, s, c, 1)
		pin := w.pcs[0].writes(h10, "", []string{oldID}, pinning(oldID, true))
		undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(pin.late.Op))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(pin)
		var full []string
		ms, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			if m.ID != oldID {
				full = append(full, m.ID)
				doing(t, s, pinning(m.ID, true))
			}
		}
		doing(t, s, replacing(fact("새 포트", strings.Repeat("9", 900), ""), oldID))
		by := getNow(t, s, oldID).SupersededBy
		slices.Sort(full)
		pinnedOnly(full...)(t, s)
		doing(t, s, pinning(full[0], false))
		doing(t, s, pinning(by, true))
		w.mustSend(undo)
		pinnedOnly(slices.Sorted(slices.Values(append(full[1:], by)))...)(t, s)
	})
}

// 거쳐 가는 기억은 제자리로 돌아가더라도, 그것을 대신한 기억이 남의 근거로 남으면 옛 글이 그 옆에 함께 서지 않는다.
func TestLate_거쳐_간_기억이_돌아가도_너머에_남는_기억이_옛_글을_막는다(t *testing.T) {
	for _, topicless := range []bool{false, true} {
		t.Run(fmt.Sprintf("지목해 대체=%v", topicless), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("하나", "하나의 글", "주제"))
			alreadyDone(t, s, "l-3333000000c1", cID, saveBy(fact("둘", "둘의 글", "")))
			c.t = c.t.Add(time.Minute)
			topic, in := "주제", fact("셋", "셋의 글", "주제")
			doing(t, s, editIn("s-1", UpdateInput{ID: cID, Topic: &topic}))
			c.t = c.t.Add(time.Minute)
			if topicless {
				in.Topic, in.Supersedes = "", []string{cID}
			}
			alreadyDone(t, s, "l-3333000000a1", aID, saveIn("s-1", in))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{aID, cID, oldID}, revertingSession("s-1"))
			c.t = c.t.Add(24 * time.Hour)
			doing(t, s, quoting(aID, "셋의 글이 맞아"))
			w.mustSend(undo)
			bodyIs(aID, "셋의 글")(t, s)
			if m := getNow(t, s, oldID); m.State == StateCurrent {
				t.Errorf("옛 글 %q도 현재값이다", m.Body)
			}
			if got := lostTexts(t, s); !slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, aID+": 하나의 글 < ") }) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 되돌리기가 세웠던 남의 글이 셋째의 글에 또 밀렸으면, 그 되돌리기를 되돌려도 남의 글의 표시는 남는다.
func TestLate_되돌리기가_세웠던_남의_글의_표시는_그것을_되돌려도_남는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", ""))
	w := goOffline(t, s, c, 3)
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "7070"))
	edit := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "9090"))
	undo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(edit.late.Op))
	again := w.pcs[0].writes(h13+time.Hour, "", []string{oldID}, reverting(undo.late.Op))
	third := w.pcs[2].writes(h13+2*time.Hour, "", []string{oldID}, bodyEdit(oldID, "6060"))
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range []*offlineWrite{theirs, edit, undo, third, again} {
		w.mustSend(op)
	}
	bodyIs(oldID, "6060")(t, s)
	if got := lostTexts(t, s); !slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, oldID+": 7070 < ") }) {
		t.Errorf("표시 %q", got)
	}
}

var metaSeeds = flag.Int("meta.seeds", 40, "상관없는 태그를 끼워 견주는 무작위 시험의 씨앗 수")

// 이어진 쓰기를 섞고 되돌리기 하나를 고른다. 컴퓨터에서는 그대로 되돌리고, 서버에서는 그새 남이 현재값마다 태그를 하나씩 단 뒤에 그
// 되돌리기가 늦게 온다. 그 태그 말고는 둘이 같아야 한다.
//
// 받아들인 어긋남이 하나 있다: 돌아올 기억의 주제 자리에 되돌리지 않는 기억이 서 있고 그것을 남이 고쳤으면(여기서는 태그) 돌아오지 않는다.
// 보통의 되돌리기도 이때 거절한다. 씨앗 767이 이것이다.
func TestLate_상관없는_태그가_끼어도_되돌리기의_결과가_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for seed := range *metaSeeds {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			t.Parallel()
			takeBackBesideTags(t, rand.New(rand.NewSource(int64(seed))))
		})
	}
}

const besideTag = "남의 태그"

func takeBackBesideTags(t *testing.T, r *rand.Rand) {
	w := newConnected(t)
	var trace []string
	for step := range 14 {
		w.c.t = w.c.t.Add(time.Duration(1+r.Intn(50)) * time.Hour)
		what, write := w.pick(r)
		err := w.do(what, write)
		trace = append(trace, fmt.Sprintf("%d %s (거절 %v)", step, what, err != nil))
	}
	who := Who{Actor: ActorAI, Session: "s-0"}
	for try := range 30 {
		what, write := w.pick(r)
		if !strings.Contains(what, "되돌리기") {
			continue
		}
		w.c.t = w.c.t.Add(time.Hour)
		made, before := w.c.now(), besideTagDump(t, w.pc, w.ids[1])
		first := &Late{Op: fmt.Sprintf("l-ffff%08x", try), Memory: "m-ffffffffffff", First: true}
		if asLate(w.pc, first, made, made, func(s *Store) error { _, err := write(s, 1); return err }) != nil {
			continue // 여기서도 거절되는 되돌리기다
		}
		w.c.t = made.Add(-time.Minute)
		for _, id := range w.ids[1] {
			if m := getNow(t, w.server, id); m.State == StateCurrent {
				tags := append(slices.Clone(m.Tags), besideTag)
				if _, _, err := w.server.UpdateWith(UpdateInput{ID: id, Tags: &tags, Who: Who{Actor: ActorAI, Session: "s-other"}}); err != nil {
					t.Fatal(err)
				}
			}
		}
		w.c.t = made.Add(time.Hour)
		// 되돌릴 줄을 번호가 아니라 id로 댄다: 태그의 줄이 원장에 끼었다
		again := func(s *Store) error {
			if call, ok := strings.CutSuffix(what, " 세션 되돌리기"); ok {
				_, session, _ := strings.Cut(call, ": ")
				_, err := s.RevertSession(session, who)
				return err
			}
			_, err := s.Revert(first.Undone[0], who)
			return err
		}
		sent := &Late{Op: first.Op, Memory: first.Memory, Seen: first.Seen, Mine: first.Mine, Undone: first.Undone}
		if err := asLate(w.server, sent, made, w.c.now(), again); err != nil {
			t.Fatalf("%s\n%s: %v", strings.Join(trace, "\n"), what, err)
		}
		if want, got := besideTagDump(t, w.pc, w.ids[1]), besideTagDump(t, w.server, w.ids[1]); want != got {
			t.Fatalf("%s\n%s (%s)\n앞\n%s태그 없이\n%s태그가 끼어\n%s", strings.Join(trace, "\n"), what, sent.Outcome, before, want, got)
		}
		return
	}
}

// besideTagDump는 남이 단 태그를 뺀 기억의 모습이다. 현재값이 아닌 것은 그것만 적는다: 거둔 기억을 치울지 무엇에 대체됐다고 적을지는
// 갈라졌을 때 다를 수 있다.
func besideTagDump(t *testing.T, s *Store, ids []string) string {
	t.Helper()
	var b strings.Builder
	for i, id := range ids {
		m := getNow(t, s, id)
		if m.State != StateCurrent {
			fmt.Fprintf(&b, "  %d: 현재값이 아님\n", i)
			continue
		}
		m.Tags = slices.DeleteFunc(m.Tags, func(tag string) bool { return tag == besideTag })
		var sources []string
		for _, src := range m.Sources {
			sources = append(sources, src.Kind+" "+src.Excerpt)
		}
		slices.Sort(sources)
		links, err := s.LinksOf(id)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "  %d: %q %q %q 핵심=%v 등급=%s 출처=%q 연결=%d\n", i, m.Body, m.Tags, m.Topic, m.Pinned, m.Trust, sources, len(links))
	}
	return b.String()
}

// 컴퓨터 둘이 끊긴 채 쓴 것이 섞여 도착하고, 맨 끝에 한쪽의 되돌리기가 온다. 그 바로 앞에 남이 태그를 달거나 「지금 글이 맞다」고
// 확인했어도 그 태그 말고는 끼지 않았을 때와 같다. 되돌리는 글이 다른 컴퓨터의 글에 이미 졌으면 그 글을 덮지 않고, 아니면 덮은 글에
// 표시가 있다.
//
// 알려진 어긋남이 하나 있다: 바탕이 그대로인 보통의 되돌리기(undoTx)는 되돌릴 기억끼리도 고친 때로 자리를 정한다. 자리를 내놓을 기억을 남이
// 그 뒤에 확인했으면, 돌아올 기억이 그 자리를 얻지 못한다. 씨앗 724가 이것이다.
func TestLate_끊긴_둘의_글이_섞인_뒤에도_되돌리기의_결과가_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for seed := range *metaSeeds {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			t.Parallel()
			takeBackAfterMerge(t, rand.New(rand.NewSource(int64(seed))))
		})
	}
}

func takeBackAfterMerge(t *testing.T, r *rand.Rand) {
	s, c := newTestStore(t)
	ids := []string{oldID, cID}
	seedMemory(t, s, oldID, fact("하나", "하나 바탕", "가"))
	seedMemory(t, s, cID, fact("둘", "둘 바탕", ""))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, editIn("s-0", UpdateInput{ID: oldID, Body: textOf("하나를 고침")})) // 끊기기 전의 변경도 끊긴 채 되돌린다
	w := goOffline(t, s, c, 2)
	var queues [2][]*offlineWrite
	what := map[string]string{}
	for n := range 2 {
		known, sent, last := []string{oldID, cID}, []string{change}, 2+r.Intn(4)
		for step := range last {
			after := time.Duration(step*3+1+r.Intn(3))*time.Hour + time.Duration(r.Intn(50))*time.Minute
			pc := w.pcs[n]
			text, say, memory, run := mergedPick(r, pc, n, step, known, sent, n == 0 && step == last-1)
			w.ops++
			op := &offlineWrite{late: Late{Op: fmt.Sprintf("l-%012x", w.ops), Memory: memory, First: true, Named: known, Splits: pc.splits}, made: w.left.Add(after), pc: pc, run: run}
			if asLate(pc.s, &op.late, op.made, op.made, run) != nil {
				continue // 그 컴퓨터에서도 거절되는 쓰기다
			}
			for id, b := range op.late.Seen {
				b.At = pc.received[id]
				op.late.Seen[id] = b
			}
			if memory != "" {
				known = append(known, memory)
				ids = append(ids, memory)
			}
			sent = append(sent, op.late.Op)
			queues[n], what[op.late.Op] = append(queues[n], op), fmt.Sprintf("컴퓨터 %d %v %s %s", n, after, say, text)
		}
	}
	at := len(queues[0]) - 1
	for at >= 0 && len(queues[0][at].late.Undone) == 0 {
		at--
	}
	if at < 0 {
		return
	}
	undo := queues[0][at]
	queues[0] = queues[0][:at]
	c.t = c.t.Add(48 * time.Hour)
	var trace []string
	for len(queues[0])+len(queues[1]) > 0 {
		n := r.Intn(2)
		if len(queues[n]) == 0 {
			n = 1 - n
		}
		w.send(queues[n][0])
		trace, queues[n] = append(trace, what[queues[n][0].late.Op]), queues[n][1:]
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { _, err := s.Get(id); return err != nil })
	before, plain := besideTagDump(t, s, ids), copyOf(t, s, c)
	stood, lost := map[string]Memory{}, lostTexts(t, s)
	for _, id := range ids {
		m := getNow(t, s, id)
		if stood[id] = m; m.State != StateCurrent {
			continue
		}
		kind, other := r.Intn(4), Who{Actor: ActorAI, Session: "s-other"}
		if kind == 0 || kind == 3 {
			tags := append(slices.Clone(m.Tags), besideTag)
			if _, _, err := s.UpdateWith(UpdateInput{ID: id, Tags: &tags, Who: other}); err != nil {
				t.Fatal(err)
			}
		}
		if kind > 0 {
			s.Guarded = kind == 1 && !m.Pinned // 앱은 핵심을 고치지 못한다
			if _, _, err := s.ReviewedWith(id, 0, other); err != nil {
				t.Fatal(err)
			}
			s.Guarded = false
		}
		trace = append(trace, fmt.Sprintf("남이 %s에 %d", id, kind))
	}
	trace = append(trace, what[undo.late.Op])
	w.send(undo)
	got := besideTagDump(t, s, ids)
	w.server = plain
	w.send(undo)
	if want := besideTagDump(t, plain, ids); want != got {
		t.Fatalf("%s\n앞\n%s끼지 않고\n%s끼어\n%s", strings.Join(trace, "\n"), before, want, got)
	}
	for _, id := range ids {
		was, m := stood[id], getNow(t, plain, id)
		if was.State != StateCurrent || !strings.HasPrefix(was.Body, "글 1-") || m.State != StateCurrent || m.Body == was.Body {
			continue
		}
		vs, err := plain.History(id)
		if err != nil {
			t.Fatal(err)
		}
		gone, brought := false, false // 되돌리는 글이 이미 졌는지, 서 있던 글이 되돌리는 되돌리기가 세운 것인지
		for _, line := range undo.late.Undone {
			e, err := plain.LedgerEntry(line)
			after := e.Before.After[id]
			if err != nil || after == 0 {
				continue
			}
			wrote := vs[after-1].Memory.Body
			gone = gone || slices.ContainsFunc(lost, func(l string) bool { return strings.HasPrefix(l, id+": "+wrote+" < ") })
			brought = brought || e.RevertOf != "" && wrote == was.Body
		}
		marked := slices.ContainsFunc(lostTexts(t, plain), func(l string) bool { return strings.HasPrefix(l, id+": "+was.Body+" < ") })
		if gone && !brought || !marked {
			t.Fatalf("%s\n%s의 글 %q을 %q으로 덮었다(이미 진 글=%v, 표시=%v)\n앞\n%s", strings.Join(trace, "\n"), id, was.Body, m.Body, gone, marked, before)
		}
	}
}

// mergedPick는 끊긴 컴퓨터 n의 step째 쓰기다. undo면 되돌리기만 고른다.
func mergedPick(r *rand.Rand, pc *offlinePC, n, step int, known, sent []string, undo bool) (text, say, memory string, run func(*Store) error) {
	session, id := fmt.Sprintf("s-%d", n), known[r.Intn(len(known))]
	text = fmt.Sprintf("글 %d-%d", n, step)
	if r.Intn(2) == 0 {
		id = oldID // 두 컴퓨터가 같은 기억에서 자주 만나게 한다
	}
	kind, topic := r.Intn(12), []string{"가", "", "나"}[r.Intn(3)]
	if undo {
		kind = 10 + r.Intn(2)
	}
	switch kind {
	case 0, 1, 2:
		return text, "글 " + id, "", editIn(session, UpdateInput{ID: id, Body: &text})
	case 3:
		tags := []string{text}
		return text, "태그 " + id, "", editIn(session, UpdateInput{ID: id, Tags: &tags})
	case 4:
		state := StateRemoved
		return "", "치움 " + id, "", editIn(session, UpdateInput{ID: id, State: &state, Action: "remove"})
	case 5:
		return "", "확인 " + id, "", reviewing(id, 0)
	case 6:
		return topic, "주제 " + id, "", editIn(session, UpdateInput{ID: id, Topic: &topic})
	case 7:
		return "", "핵심 " + id, "", pinning(id, r.Intn(3) > 0)
	case 8, 9:
		memory = fmt.Sprintf("m-0000000%d%04d", n+1, step)
		in := fact("새 "+memory, text, topic)
		if say = "저장 " + memory + " " + topic; kind == 9 {
			in.Supersedes, say = []string{id}, say+" 대체 "+id
		}
		return text, say, memory, saveIn(session, in)
	case 10:
		op := sent[len(sent)-1-r.Intn(min(2, len(sent)))]
		return op, "되돌리기", "", reverting(op)
	default:
		return session, "세션 되돌리기", "", revertingSession(session)
	}
}

// 치워졌거나 대체된 기억을 되살린 뒤에 다른 세션이 그 글을 말한 것이 왔으면, 되살리기를 되돌려도 기억이 남는다. 치우기 전에 한 말이면
// 뒤늦게 왔을 뿐 그 뒤의 치움이나 대체가 이긴 것이라 물러난다.
func TestLate_되살리기를_되돌려도_그새_남이_말한_기억은_남는다(t *testing.T) {
	port := fact("포트", "8080", "")
	for name, away := range map[string]func(*Store) error{"치움": removal(oldID), "대체": replacing(fact("새 포트", "9090", ""), oldID)} {
		for when, k := range map[string]struct {
			at    time.Duration
			stays bool
		}{"치우기 전": {time.Minute, false}, "되살리기 전": {h10, true}, "되살린 뒤": {h11 + 30*time.Minute, true}} {
			t.Run(name+" "+when, func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, port)
				w := goOffline(t, s, c, 2)
				theirs := w.pcs[1].writes(k.at, cID, nil, saveIn("s-b", port))
				c.t = w.left.Add(h10 - 30*time.Minute)
				doing(t, s, away)
				w.pcs[0].receive()
				restore := w.pcs[0].writes(h11, "", []string{oldID}, restoring(oldID, 1))
				undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(restore.late.Op))
				c.t = w.left.Add(24 * time.Hour)
				w.mustSend(restore)
				w.mustSend(theirs)
				l := w.mustSend(undo)
				if _, is := currentValues(t, s)[oldID]; is != k.stays {
					t.Errorf("남았는지 %v, 바라는 것 %v", is, k.stays)
				}
				if noted := slices.Contains(l.Notes, LateNote{Kind: noteKeptSaid, Memory: oldID}); noted != k.stays {
					t.Errorf("알림 %v", l.Notes)
				}
			})
		}
	}
}

// 본 글이 고쳐졌다가 도로 그 글이 되어 있으면 서버의 기억은 본 것과 같아 보이지만 더 새롭다. 시계가 늦은 컴퓨터의 저장이 제 쪽에서 그
// 기억에 밀렸으면 결과까지 같아 보인다. 그래도 그것을 대체한 저장이 도리어 말없이 밀리지 않는다.
func TestLate_되돌아온_글의_자리에_저장한_것이_말없이_밀리지_않는다(t *testing.T) {
	for _, skew := range []time.Duration{0, -3 * time.Hour} {
		t.Run(fmt.Sprint(skew), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", "포트"))
			w := goOffline(t, s, c, 2)
			w.pcs[1].skew = skew
			edits := []*offlineWrite{w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "7070")), w.pcs[0].writes(h12, "", []string{oldID}, bodyEdit(oldID, "8080"))}
			save := w.pcs[1].writes(h11, bID, nil, saveBy(fact("새 포트", "9090", "포트")))
			c.t = c.t.Add(24 * time.Hour)
			for _, op := range append(edits, save) {
				w.mustSend(op)
			}
			all(bodyIs(bID, "9090"), stateIs(oldID, StateSuperseded, bID))(t, s)
		})
	}
}

// 세션이 고쳤다가 처음 글로 도로 고친 것을 통째로 되돌리는 사이에, 앞의 고침만 남이 먼저 되돌렸다. 처음 글을 다른 세션도 말했으면 그
// 기억은 남는다.
func TestLate_남이_먼저_되돌린_줄이_끼어도_남도_말한_기억은_거두지_않는다(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprintf("남이 먼저=%v", first), func(t *testing.T) {
			s, c := newTestStore(t)
			port := fact("포트", "8080", "포트")
			alreadyDone(t, s, "l-3333000000c1", oldID, saveIn("s-a", port))
			w := goOffline(t, s, c, 2)
			edit := w.pcs[0].writes(time.Minute, "", []string{oldID}, editIn("s-a", UpdateInput{ID: oldID, Body: textOf("9090")}))
			w.mustSend(w.pcs[1].writes(2*time.Minute, "", nil, saidBy("s-b", port)))
			w.mustSend(edit)
			w.pcs[1].receive()
			back := w.pcs[0].writes(h10, "", []string{oldID}, editIn("s-a", UpdateInput{ID: oldID, Body: textOf("8080")}))
			undo := w.pcs[0].writes(h11, "", []string{oldID}, revertingSession("s-a"))
			theirs := w.pcs[1].writes(h12, "", []string{oldID}, reverting(edit.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			ops := []*offlineWrite{back, undo}
			if first {
				ops = []*offlineWrite{back, theirs, undo}
			}
			for _, op := range ops {
				w.mustSend(op)
			}
			bodyIs(oldID, "8080")(t, s)
		})
	}
}

// 되돌리는 세션이 세웠던 글을 남도 말했으면, 그 글이 다른 되돌리기와 부딪쳐 표시가 생긴 뒤에도 기억은 남는다.
func TestLate_진_표시가_있어도_남도_말한_글의_기억은_거두지_않는다(t *testing.T) {
	for _, order := range orders(1, 1) {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			s, c := newTestStore(t)
			port := fact("포트", "8080", "포트")
			alreadyDone(t, s, "l-3333000000c1", oldID, saveIn("s-a", port))
			c.t = c.t.Add(time.Minute)
			alreadyDone(t, s, "l-3333000000c2", "", editIn("s-a", UpdateInput{ID: oldID, Body: textOf("9090")}))
			c.t = c.t.Add(time.Minute)
			alreadyDone(t, s, "l-3333000000c3", "", func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, aiIn("s-a")); return err })
			w := goOffline(t, s, c, 3)
			w.mustSend(w.pcs[2].writes(time.Minute, "", nil, saidBy("s-b", port)))
			ops := []*offlineWrite{
				w.pcs[0].writes(h10, "", []string{oldID}, revertingSession("s-a")),
				w.pcs[1].writes(h11, "", []string{oldID}, reverting("l-3333000000c3")),
			}
			c.t = c.t.Add(24 * time.Hour)
			for _, pc := range order {
				w.mustSend(ops[pc])
			}
			bodyIs(oldID, "8080")(t, s)
		})
	}
}
