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
		made, before := w.c.now(), besideTagDump(w, w.pc)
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
		if want, got := besideTagDump(w, w.pc), besideTagDump(w, w.server); want != got {
			t.Fatalf("%s\n%s (%s)\n앞\n%s태그 없이\n%s태그가 끼어\n%s", strings.Join(trace, "\n"), what, sent.Outcome, before, want, got)
		}
		return
	}
}

// besideTagDump는 남이 단 태그를 뺀 기억의 모습이다. 현재값이 아닌 것은 그것만 적는다: 거둔 기억을 치울지 무엇에 대체됐다고 적을지는
// 갈라졌을 때 다를 수 있다.
func besideTagDump(w *connected, s *Store) string {
	var b strings.Builder
	for i, id := range w.ids[1] {
		m := getNow(w.t, s, id)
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
			w.t.Fatal(err)
		}
		fmt.Fprintf(&b, "  %d: %q %q %q 핵심=%v 등급=%s 출처=%q 연결=%d\n", i, m.Body, m.Tags, m.Topic, m.Pinned, m.Trust, sources, len(links))
	}
	return b.String()
}
