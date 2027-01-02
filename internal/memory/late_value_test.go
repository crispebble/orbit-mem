package memory

import (
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 여럿의 쓰기가 한 기억에 모일 때의 현재값과, 바꾼 것 없이 남는 원장 줄이다.

func webEdit(id, body string) func(*Store) error {
	return updateBy(UpdateInput{ID: id, Body: &body, Sources: []Source{fromWeb}})
}

// 대체된 기억을 사용자의 말이 받친다. 그것을 되살리거나 치운 것보다 나중에, 받지 못한 컴퓨터가 웹의 글로 고쳤다.
func TestLate_믿을_수_없는_나중_글은_되살림도_치움도_이기지_못한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	port := fact("서버의 포트", "포트는 8080이다", "포트")
	for name, act := range map[string]func(*Store) error{"되살림": restoring(oldID, 1), "치움": removal(oldID)} {
		for _, order := range orders(1, 1, 1) {
			t.Run(name+"/"+orderName(order), func(t *testing.T) {
				s, c := newTestStore(t)
				web := port
				web.Source = fromWeb
				seedMemory(t, s, oldID, web)
				w := goOffline(t, s, c, 3)
				c.t = c.t.Add(time.Minute)
				said := port
				said.Source = Source{Kind: SourceQuote, Excerpt: "8080으로 하자"}
				doing(t, s, saveBy(said))
				c.t = c.t.Add(time.Minute)
				next := fact("서버의 새 포트", "포트는 9090이다", "포트")
				next.Source = Source{Kind: SourceQuote, Excerpt: "9090으로 바꾸자"}
				doing(t, s, saveBy(next))
				if name == "되살림" { // 치움은 대체를 모르고 한 것이다
					w.pcs[0].receive()
				}
				ops := []*offlineWrite{
					w.pcs[0].writes(h10, "", []string{oldID}, act),
					w.pcs[1].writes(h11, "", []string{oldID}, webEdit(oldID, "포트는 6666이다")),
					w.pcs[2].writes(h10-time.Minute, "", []string{oldID}, tagEdit(oldID, "태그")),
				}
				c.t = c.t.Add(24 * time.Hour)
				for _, pc := range order {
					w.mustSend(ops[pc])
				}
				m := mustGet(t, s, oldID)
				if want := map[string]string{"되살림": StateCurrent, "치움": StateRemoved}[name]; m.State != want || m.Body != port.Body || m.Trust != TrustOwner {
					t.Errorf("%s %s %q, 바라는 것 %s %q", m.State, m.Trust, m.Body, want, port.Body)
				}
			})
		}
	}
}

// 이미 있던 기억에 저장해 들어가며 옛 기억을 대신한 것도 대체다.
func TestLate_있던_기억이_대신한_것도_치움과_나중_고침의_차례와_상관없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, order := range orders(1, 1, 1) {
		t.Run(orderName(order), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			seedMemory(t, s, bID, fact("대신", "있던 글", ""))
			w := goOffline(t, s, c, 3)
			ops := []*offlineWrite{
				w.pcs[0].writes(h10, "", []string{oldID, bID}, replacing(fact("대신", "있던 글", ""), oldID)),
				w.pcs[1].writes(h11, "", []string{oldID}, removal(oldID)),
				w.pcs[2].writes(h12, "", []string{oldID}, bodyEdit(oldID, "고친 글")),
			}
			c.t = c.t.Add(24 * time.Hour)
			for _, pc := range order {
				w.mustSend(ops[pc])
			}
			stateIs(oldID, StateSuperseded, bID)(t, s)
			if got := lostTexts(t, s); !slices.Equal(got, []string{bID + ": 고친 글 < 바탕"}) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 대체와 그보다 나중의 치움이 어느 차례로 왔든, 치움을 되돌리면 새 기억만 선다.
func TestRevert_치움을_되돌려도_대체된_기억은_서지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, order := range map[string][]int{"대체가 먼저": {0, 1}, "치움이 먼저": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			ops := []*offlineWrite{
				w.pcs[0].writes(h10, bID, []string{oldID}, replacing(fact("대신", theirText, ""), oldID)),
				w.pcs[1].writes(h11, "", []string{oldID}, removal(oldID)),
			}
			undo := w.pcs[1].writes(h12, "", []string{oldID}, reverting(ops[1].late.Op))
			c.t = c.t.Add(24 * time.Hour)
			for _, i := range order {
				w.mustSend(ops[i])
			}
			w.mustSend(undo)
			stateIs(oldID, StateSuperseded, bID)(t, s)
			stateIs(bID, StateCurrent, "")(t, s)
		})
	}
}

// 다른 기억을 치우면서 잇기만 뗀 것은 이 기억을 또 치운 것이 아니다.
func TestLate_잇기만_뗀_치움은_이_기억의_치움이_아니다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	seedMemory(t, s, bID, fact("다른 기억", "다른 글", ""))
	doing(t, s, updateBy(UpdateInput{ID: bID, Link: []LinkTo{{ID: oldID}}}))
	w := goOffline(t, s, c, 1)
	c.t = w.left.Add(h10)
	doing(t, s, removal(oldID))
	edit := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "고친 글"))
	c.t = w.left.Add(h12)
	state := StateRemoved
	doing(t, s, updateBy(UpdateInput{ID: bID, State: &state, Action: "remove", Unlink: []UnlinkOf{{ID: oldID}}}))
	doing(t, s, tagEdit(oldID, "태그"))
	c.t = w.left.Add(24 * time.Hour)
	w.mustSend(edit)
	stateIs(oldID, StateCurrent, "")(t, s)
	bodyIs(oldID, "고친 글")(t, s)
}

// 바꾼 것 없이 때만 남긴 줄은 알릴 것이 없고, 되돌려도 바뀌는 기억이 없다.
func TestLate_바꾼_것_없이_남긴_줄은_소식이_아니다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	said := fact("기억", "바탕", "")
	said.Source = Source{Kind: SourceQuote, Excerpt: "이렇게 하자"}
	for name, late := range map[string]func(w *apart) []*offlineWrite{
		"두 번 치움": func(w *apart) []*offlineWrite {
			return []*offlineWrite{w.pcs[0].writes(h10, "", []string{oldID}, removal(oldID)), w.pcs[1].writes(h11, "", []string{oldID}, removal(oldID))}
		},
		"치움에 진 대체": func(w *apart) []*offlineWrite {
			return []*offlineWrite{w.pcs[0].writes(h11, "", []string{oldID}, removal(oldID)),
				w.pcs[1].writes(h10, bID, []string{oldID}, replacing(fact("대신", theirText, ""), oldID))}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, said)
			w := goOffline(t, s, c, 2)
			ops := late(w)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(ops[0])
			row, err := s.LedgerHead()
			must(t, err)
			w.mustSend(ops[1])
			entries, _, err := s.ledgerAfterRow(row)
			must(t, err)
			if len(entries) == 0 {
				t.Fatal("시험 전제: 줄이 남지 않았다")
			}
			lines, err := s.pick(entries, PickOptions{})
			must(t, err)
			for _, l := range lines {
				if l.Memory == oldID {
					t.Errorf("바뀌지 않은 기억의 소식 %+v", l)
				}
			}
			if name != "두 번 치움" {
				return // 대체는 새 기억을 만들었다
			}
			res, err := s.Revert(ops[1].late.Op, ai)
			must(t, err)
			if !res.Unchanged || len(res.Changed) != 0 {
				t.Errorf("되돌린 답 %+v", res)
			}
			if res, err = s.Revert(ops[0].late.Op, ai); err != nil || res.Unchanged {
				t.Errorf("첫 치움을 되돌린 답 %+v %v", res, err)
			}
			stateIs(oldID, StateCurrent, "")(t, s)
		})
	}
}

// 쓴 쪽이 보지 못한 글이 치움과 함께 안 보이게 되면, 어느 차례로 와도 누군가는 그것을 안다.
func TestLate_대체와_고침과_치움이_어느_차례로_와도_안_보이게_된_글을_알린다(t *testing.T) {
	for _, order := range orders(1, 1, 1) {
		t.Run(orderName(order), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 3)
			ops := []*offlineWrite{
				w.pcs[0].writes(h10, bID, []string{oldID}, replacing(fact("대신", "대신하는 글", ""), oldID)),
				w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "고친 글")),
				w.pcs[2].writes(h12, "", []string{oldID}, removal(oldID)),
			}
			c.t = c.t.Add(24 * time.Hour)
			told := 0
			for _, pc := range order {
				if l := w.mustSend(ops[pc]); slices.Contains(l.Notes, LateNote{Kind: noteKeptRemoved, Memory: oldID}) {
					told++
				}
			}
			stateIs(oldID, StateRemoved, "")(t, s)
			if told != 1 {
				t.Errorf("알림 %d번, 표시 %v", told, flagRows(t, s))
			}
		})
	}
}
