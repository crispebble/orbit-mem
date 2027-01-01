package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// pairAct는 끊긴 컴퓨터 하나가 기억 oldID에 하는 일이다. 두 컴퓨터가 같은 일을 해도 글이 다르도록 session이 글에 든다.
type pairAct struct {
	name string
	run  func(session, memory string) func(*Store) error
}

var pairActs = []pairAct{
	{"글", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, Body: textOf(ses + "의 글")})
	}},
	{"둘이 같은 글", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, Body: textOf("함께 고친 글")})
	}},
	{"앞의 글로 고침", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, Body: textOf("처음 글")})
	}},
	{"태그", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, Tags: &[]string{ses}})
	}},
	{"남의 주제로", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, Topic: textOf("다른 주제")})
	}},
	{"빈 주제로", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, Topic: textOf("빈 주제")})
	}},
	{"치움", func(ses, _ string) func(*Store) error {
		return editIn(ses, UpdateInput{ID: oldID, State: textOf(StateRemoved), Action: "remove"})
	}},
	{"지목한 대체", func(ses, _ string) func(*Store) error {
		in := fact(ses+"의 새 기억", ses+"의 새 글", "")
		in.Supersedes = []string{oldID}
		return saveIn(ses, in)
	}},
	{"같은 주제", func(ses, _ string) func(*Store) error {
		return saveIn(ses, fact(ses+"의 새 기억", ses+"의 새 글", "주제"))
	}},
	{"다시 저장", func(ses, _ string) func(*Store) error { return saveIn(ses, fact("기억", "바탕", "주제")) }},
	{"고쳐 다시 저장", func(ses, _ string) func(*Store) error {
		return saveIn(ses, fact("기억", ses+"의 고쳐 저장한 글", "주제"))
	}},
	{"되살리기", func(ses, _ string) func(*Store) error {
		return func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, aiIn(ses)); return err }
	}},
	{"확인", func(ses, _ string) func(*Store) error {
		return func(s *Store) error { _, _, err := s.ReviewedWith(oldID, 90, aiIn(ses)); return err }
	}},
	{"핵심 올림", func(ses, _ string) func(*Store) error {
		return func(s *Store) error { _, _, err := s.SetPin(oldID, true, aiIn(ses)); return err }
	}},
	{"마지막 줄 되돌리기", func(ses, _ string) func(*Store) error {
		return func(s *Store) error { _, err := s.Revert("l-00000000feed", aiIn(ses)); return err }
	}},
}

// pairBases는 두 컴퓨터가 끊기기 전의 oldID다. 마지막 변경의 줄은 l-00000000feed다.
var pairBases = []struct {
	name string
	last func(*Store) error
}{
	{"고친 글", editIn("s-0", UpdateInput{ID: oldID, Body: textOf("바탕")})},
	{"태그를 단 글", editIn("s-0", UpdateInput{ID: oldID, Tags: &[]string{"처음"}})},
	{"치운 것", editIn("s-0", UpdateInput{ID: oldID, State: textOf(StateRemoved), Action: "remove"})},
	{"대체된 것", func(s *Store) error {
		in := fact("대신한 기억", "대신한 글", "주제")
		return saveIn("s-0", in)(s)
	}},
}

// pairEnds는 표의 쌍 가운데 정하는 규칙이 드러나는 것의 끝이다. 줄마다 pairStand에 있어야 한다.
var pairEnds = map[string][]string{
	// 상태는 나중에 쓴 것이 정한다
	"고친 글/치움, 지목한 대체":        {oldID + ` superseded "s-b의 새 글"`},
	"고친 글/지목한 대체, 치움":        {oldID + " removed"},
	"고친 글/지목한 대체, 같은 주제":     {oldID + ` superseded "s-b의 새 글"`},
	"대체된 것/지목한 대체, 되살리기":     {oldID + " 글이 서 있다"},
	"대체된 것/같은 주제, 되살리기":      {`현재값 "바탕"`, "표시 s-a의 새 글"},
	"대체된 것/되살리기, 같은 주제":      {`현재값 "s-b의 새 글"`, "표시 바탕"},
	"대체된 것/치움, 글":            {oldID + " removed"},
	"치운 것/되살리기, 같은 주제":       {oldID + ` superseded "s-b의 새 글"`, "표시 바탕"},
	"치운 것/되살리기, 지목한 대체":      {oldID + " 글이 서 있다"}, // b의 쪽에서는 이미 치워져 있어 대체한 것이 없다
	"고친 글/치움, 마지막 줄 되돌리기":    {oldID + " removed"}, // 글의 되돌리기는 상태를 말하지 않는다
	"고친 글/지목한 대체, 글":         {oldID + ` superseded "s-a의 새 글"`, "표시 s-b의 글"},
	"치운 것/남의 주제로, 되살리기":      {`현재값 "바탕" 주제=다른 주제`, "표시 다른 글"},
	"태그를 단 글/글, 되살리기":        {`현재값 "바탕"`, "표시 s-a의 글"}, // 되살리기는 그 글을 고른 것이다
	"고친 글/글, 다시 저장":          {`현재값 "s-a의 글"`, "표시 바탕"}, // 다시 저장은 글을 바꾸지 않는다
	"고친 글/지목한 대체, 다시 저장":     {`현재값 "s-a의 새 글"`, "표시 바탕"},
	"고친 글/다시 저장, 마지막 줄 되돌리기": {`현재값 "바탕"`, "표시 처음 글"},
	"고친 글/마지막 줄 되돌리기, 다시 저장": {`현재값 "바탕"`, "표시 처음 글"},
}

// pairsKnown은 아직 차례에 따라 공통 글이 「바탕」이나 「없음」으로 갈리는 쌍이다. 줄기만 한다.
var pairsKnown = []string{
	"치운 것/같은 주제, 되살리기", "치운 것/같은 주제, 마지막 줄 되돌리기", "치운 것/고쳐 다시 저장, 되살리기", "치운 것/고쳐 다시 저장, 마지막 줄 되돌리기",
	"치운 것/되살리기, 같은 주제", "치운 것/되살리기, 고쳐 다시 저장", "치운 것/마지막 줄 되돌리기, 같은 주제", "치운 것/마지막 줄 되돌리기, 고쳐 다시 저장",
	"대체된 것/같은 주제, 마지막 줄 되돌리기", "대체된 것/고쳐 다시 저장, 마지막 줄 되돌리기",
	"대체된 것/마지막 줄 되돌리기, 같은 주제", "대체된 것/마지막 줄 되돌리기, 고쳐 다시 저장",
}

// TestLate_두_쓰기의_어느_쌍이든_온_차례가_달라도_같다는 한 기억에 두 컴퓨터가 하는 일의 모든 쌍을 두 차례로 보낸다. 나중에 쓴 것이 상태를
// 정하고, 진 글마다 표시가 하나다.
func TestLate_두_쓰기의_어느_쌍이든_온_차례가_달라도_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, base := range pairBases {
		for _, first := range pairActs {
			for _, second := range pairActs {
				t.Run(fmt.Sprintf("%s/%s, %s", base.name, first.name, second.name), func(t *testing.T) {
					var got [2]string
					for i, order := range [][]int{{0, 1}, {1, 0}} {
						s, c := newTestStore(t)
						text := "처음 글"
						if base.name != "고친 글" {
							text = "바탕"
						}
						seedMemory(t, s, cID, fact("다른 기억", "다른 글", "다른 주제"))
						seedMemory(t, s, oldID, fact("기억", text, "주제"))
						c.t = c.t.Add(time.Hour)
						alreadyDone(t, s, "l-00000000feed", "m-00000000000d", base.last)
						c.t = c.t.Add(time.Hour)
						w := goOffline(t, s, c, 2)
						var ops []*offlineWrite
						for pc, act := range []pairAct{first, second} {
							id := []string{aID, bID}[pc]
							l := Late{Op: fmt.Sprintf("l-%012x", pc+1), Memory: id, First: true, Named: []string{oldID}}
							at := w.left.Add([]time.Duration{h10, h11}[pc])
							run := act.run([]string{"s-a", "s-b"}[pc], id)
							if err := asLate(w.pcs[pc].s, &l, at, at, run); err != nil {
								t.Skipf("이 바탕에서 하지 못한다: %v", err)
							}
							for id, b := range l.Seen {
								b.At = w.pcs[pc].received[id]
								l.Seen[id] = b
							}
							ops = append(ops, &offlineWrite{late: l, made: at, pc: w.pcs[pc], run: run})
						}
						c.t = c.t.Add(24 * time.Hour)
						for _, pc := range order {
							if w.send(ops[pc]); ops[pc].err != nil && !(strings.Contains(first.name+second.name, "치움") && strings.Contains(ops[pc].err.Error(), "go into the core")) {
								t.Fatalf("서버로 보낸 쓰기: %v", ops[pc].err) // 치운 것을 핵심에 올리는 쓰기만은 거절이 맞다: 어느 차례든 치워진 채 끝난다
							}
						}
						got[i] = pairStand(t, s)
					}
					name := base.name + "/" + first.name + ", " + second.name
					for _, want := range pairEnds[name] {
						if !strings.Contains(got[0], want) {
							t.Errorf("%q가 없다:\n%s", want, got[0])
						}
					}
					if slices.Contains(pairsKnown, name) {
						if got[0] == got[1] {
							t.Errorf("이제 같다: pairsKnown에서 뺀다")
						}
					} else if got[0] != got[1] {
						t.Errorf("먼저 쓴 것이 먼저 오면\n%s\n나중에 쓴 것이 먼저 오면\n%s", got[0], got[1])
					}
				})
			}
		}
	}
}

// pairStand는 현재값들과 기억마다의 상태, 열린 표시(밀린 글과 공통 글, 그 곁의 현재값)다. 대체된 기억은 지금 그 자리에 서 있는 글로 견준다: 사이에 물러난 기억을 거쳐
// 가리키든 바로 가리키든 같다. 글이 같은 두 기억 가운데 어느 id가 남았는지도 가리지 않는다(actionSameText는 먼저 온 것을 남긴다).
func pairStand(t *testing.T, s *Store) string {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		line := m.ID + " " + m.State
		if m.State == StateCurrent {
			out = append(out, fmt.Sprintf("현재값 %q 주제=%s 태그=%v 핵심=%v", m.Body, m.Topic, slices.Sorted(slices.Values(m.Tags)), m.Pinned))
			line = m.ID + " 글이 서 있다"
		} else if m.State == StateSuperseded {
			heir := m
			for range ms {
				if heir.State == StateSuperseded {
					if heir, err = s.Get(heir.SupersededBy); err != nil {
						t.Fatal(err)
					}
				}
			}
			if heir.State != StateCurrent {
				line += " 선 것 없음"
			} else if line += fmt.Sprintf(" %q", heir.Body); SameText(ContentOf(heir), ContentOf(m)) {
				line = m.ID + " 글이 서 있다"
			}
		}
		out = append(out, line)
	}
	slices.Sort(out)
	for _, l := range lostTexts(t, s) {
		beside, text, _ := strings.Cut(l, ": ")
		out = append(out, fmt.Sprintf("표시 %s, 곁 %q", text, mustGet(t, s, beside).Body))
	}
	return strings.Join(out, "\n")
}

// 다시 저장이 되돌리기보다 앞선 때에 되돌린 세션의 것이면 남의 말이 아니다: 늦게 와도 되돌린 글을 도로 세우지 않는다.
func TestLate_되돌린_세션이_앞서_다시_저장한_글은_되돌리기를_이기지_않는다(t *testing.T) {
	for _, k := range []struct {
		session string
		want    string
	}{{"s-0", "처음 글"}, {"s-b", "바탕"}} {
		for _, order := range orders(1, 1) {
			t.Run(fmt.Sprint(k.session, order), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("기억", "처음 글", "주제"))
				c.t = c.t.Add(time.Hour)
				alreadyDone(t, s, "l-00000000feed", "", editIn("s-0", UpdateInput{ID: oldID, Body: textOf("바탕")}))
				c.t = c.t.Add(time.Hour)
				w := goOffline(t, s, c, 2)
				ops := []*offlineWrite{
					w.pcs[0].writes(h10, aID, []string{oldID}, saveIn(k.session, fact("기억", "바탕", "주제"))),
					w.pcs[1].writes(h11, "", []string{oldID}, func(s *Store) error { _, err := s.Revert("l-00000000feed", aiIn("s-a")); return err }),
				}
				c.t = c.t.Add(24 * time.Hour)
				for _, pc := range order {
					w.mustSend(ops[pc])
				}
				bodyIs(oldID, k.want)(t, s)
			})
		}
	}
}

// 되돌린 되살리기는 자리를 얻은 때가 아니다. 다른 길로 돌아온 기억의 자리는 되살리기 앞에 저장한 새 글이 늦게 와도 그 글의 것이다.
func TestLate_되돌린_되살리기의_때는_주제의_자리를_지키지_않는다(t *testing.T) {
	for _, undone := range []bool{false, true} {
		t.Run(fmt.Sprintf("되돌림=%v", undone), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
			c.t = c.t.Add(time.Hour)
			alreadyDone(t, s, "l-00000000feed", cID, saveIn("s-0", fact("대신한 기억", "대신한 글", "주제")))
			c.t = c.t.Add(time.Hour)
			w := goOffline(t, s, c, 1)
			save := w.pcs[0].writes(h10, aID, nil, saveIn("s-a", fact("새 기억", "새 글", "주제")))
			c.t = w.left.Add(h11)
			restored := changeBy(t, s, restoring(oldID, 1))
			if undone {
				c.t = c.t.Add(time.Minute)
				doing(t, s, reverting(restored))
				c.t = c.t.Add(time.Minute)
				doing(t, s, reverting("l-00000000feed"))
			}
			bodyIs(oldID, "바탕")(t, s)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(save)
			if undone {
				bodyIs(aID, "새 글")(t, s)
			} else {
				bodyIs(oldID, "바탕")(t, s)
			}
		})
	}
}
