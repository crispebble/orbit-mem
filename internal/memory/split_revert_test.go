package memory

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// 밀린 글을 가리키는 표시와 되돌리기. 한쪽이 이어 고친 둘 가운데 뒤의 것만 되돌리면, 그쪽에서 서 있던 글은 앞의 고침이다. 여기서 밀린 글도 그것이다.

const (
	firstText, secondText, theirText = "A의 첫 글", "A의 둘째 글", "B의 글"
)

// reverts는 줄 op의 되돌리기가 서버에 닿는 길이다: 끊긴 채 한 것이 늦게 오거나, 앱이 서버의 지금을 보고 한다.
var reverts = map[string]func(t *testing.T, w *apart, op string, after time.Duration) func() string{
	"늦은 되돌리기": func(t *testing.T, w *apart, op string, after time.Duration) func() string {
		undo := w.pcs[0].writes(after, "", []string{oldID}, reverting(op))
		return func() string { w.mustSend(undo); return undo.late.Op }
	},
	"앱의 되돌리기": func(t *testing.T, w *apart, op string, _ time.Duration) func() string {
		return func() string {
			t.Helper()
			w.server.Guarded = true
			defer func() { w.server.Guarded = false }()
			r, err := w.server.Revert(op, ai)
			must(t, err)
			return r.ChangeID
		}
	},
}

func TestRevert_이어_고친_둘_가운데_뒤의_것만_되돌리면_앞의_것이_밀린_글이다(t *testing.T) {
	for how, revert := range reverts {
		for name, k := range map[string]struct {
			second time.Duration // A의 둘째 글을 쓴 때. 남의 글은 h11이다
			theirs func(w *apart) *offlineWrite
			order  []string
			where  string
		}{
			"남의 글이 먼저 옴":     {h10 + time.Minute, theirEdit, []string{"남", "첫", "둘"}, oldID},
			"남의 글이 가운데 옴":    {h10 + time.Minute, theirEdit, []string{"첫", "남", "둘"}, oldID},
			"남의 글이 나중에 옴":    {h10 + time.Minute, theirEdit, []string{"첫", "둘", "남"}, oldID},
			"둘째 글이 이겼다가 되돌림": {h11 + time.Minute, theirEdit, []string{"남", "첫", "둘"}, oldID},
			"남이 새 기억으로 대체":   {h10 + time.Minute, theirReplacement, []string{"남", "첫", "둘"}, bID},
			"대체가 가운데 옴":      {h10 + time.Minute, theirReplacement, []string{"첫", "남", "둘"}, bID},
		} {
			if how == "앱의 되돌리기" && k.order[2] == "남" && k.where == oldID {
				continue // 앱의 되돌리기는 뒤에 바뀐 기억을 거절한다
			}
			for _, tag := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/남의 태그=%v", how, name, tag), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, oldID, fact("기억", "바탕", ""))
					w := goOffline(t, s, c, 2)
					ops := map[string]*offlineWrite{
						"첫": w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText)),
						"둘": w.pcs[0].writes(k.second, "", []string{oldID}, bodyEdit(oldID, secondText)),
						"남": k.theirs(w),
					}
					undo := revert(t, w, ops["둘"].late.Op, h12)
					c.t = c.t.Add(24 * time.Hour)
					for _, one := range k.order {
						w.mustSend(ops[one])
					}
					if tag && how != "앱의 되돌리기" {
						doing(t, s, tagEdit(k.where, "남의 태그"))
					}
					undo()
					soundStore(t, s)
					bodyIs(k.where, theirText)(t, s)
					if got := lostTexts(t, s); !slices.Equal(got, []string{k.where + ": " + firstText + " < 바탕"}) {
						t.Errorf("표시 %q", got)
					}
				})
			}
		}
	}
}

func theirEdit(w *apart) *offlineWrite {
	return w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, theirText))
}

func theirReplacement(w *apart) *offlineWrite {
	return w.pcs[1].writes(h11, bID, []string{oldID}, replacing(fact("대신", theirText, ""), oldID))
}

// lostPair는 남의 글이 먼저 온 뒤에 이어 고친 둘이 밀려 도착한 서버다. 고침 둘의 줄을 준다.
func lostPair(t *testing.T, second func(*Store) error, writes func(w *apart) *offlineWrite) (w *apart, one, two string) {
	t.Helper()
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w = goOffline(t, s, c, 2)
	first := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
	next := w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, second)
	theirs := writes(w)
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range []*offlineWrite{theirs, first, next} {
		w.mustSend(op)
	}
	return w, first.late.Op, next.late.Op
}

func TestRevert_이어_고친_둘을_되돌리고_다시_되돌리면_표시도_따라간다(t *testing.T) {
	w, one, two := lostPair(t, bodyEdit(oldID, secondText), theirEdit)
	s := w.server
	shows := func(when string, want ...string) {
		t.Helper()
		soundStore(t, s)
		bodyIs(oldID, theirText)(t, s)
		for i := range want {
			want[i] = oldID + ": " + want[i] + " < 바탕"
		}
		if got := lostTexts(t, s); !slices.Equal(got, want) {
			t.Errorf("%s: 표시 %q, 바라는 것 %q", when, got, want)
		}
	}
	revert := func(line string) string {
		t.Helper()
		r, err := s.Revert(line, ai)
		must(t, err)
		return r.ChangeID
	}
	shows("처음", secondText)
	undo := revert(two)
	shows("둘째를 되돌림", firstText)
	again := revert(undo)
	shows("그것을 되돌림", secondText)
	last := revert(again)
	shows("또 되돌림", firstText)
	revert(one)
	shows("첫째도 되돌림")
	revert(last)
	shows("첫째가 되돌려진 채 둘째가 돌아옴", secondText)
}

// 첫째를 먼저 되돌려 두었으면 그 글은 거둔 것이다. 둘째를 되돌려도 다시 알리지 않는다.
func TestRevert_이미_되돌린_앞의_글은_다시_밀린_글로_나오지_않는다(t *testing.T) {
	w, one, two := lostPair(t, bodyEdit(oldID, secondText), theirEdit)
	for _, line := range []string{one, two} {
		_, err := w.server.Revert(line, ai)
		must(t, err)
	}
	if got := lostTexts(t, w.server); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 둘째 고침이 남의 글과 같으면 바뀌는 글이 없다. 그래도 되돌리면 첫째가 다시 밀린 글이다.
func TestRevert_남의_글과_같아진_둘째를_되돌려도_첫째가_밀린_글이다(t *testing.T) {
	for where, k := range map[string]struct {
		second func(*Store) error
		theirs func(w *apart) *offlineWrite
	}{
		oldID: {bodyEdit(oldID, theirText), theirEdit},
		bID:   {editIn("", UpdateInput{ID: oldID, Title: textOf("대신"), Body: textOf(theirText)}), theirReplacement},
	} {
		w, _, two := lostPair(t, k.second, k.theirs)
		if got := lostTexts(t, w.server); len(got) != 0 {
			t.Fatalf("표시 %q", got)
		}
		_, err := w.server.Revert(two, ai)
		must(t, err)
		bodyIs(where, theirText)(t, w.server)
		if got := lostTexts(t, w.server); !slices.Equal(got, []string{where + ": " + firstText + " < 바탕"}) {
			t.Errorf("표시 %q", got)
		}
	}
}

// 남이 첫째 글을 그새 지금 글로 말했으면 밀린 것이 아니다.
func TestRevert_다시_선_앞의_글은_둘째를_되돌려도_표시하지_않는다(t *testing.T) {
	w, _, two := lostPair(t, bodyEdit(oldID, secondText), theirEdit)
	undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(two))
	doing(t, w.server, bodyEdit(oldID, firstText))
	w.mustSend(undo)
	bodyIs(oldID, firstText)(t, w.server)
	if got := lostTexts(t, w.server); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 이어 쓴 글의 표시를 그새 사람이 확인해 닫았으면 그 갈라짐은 끝난 것이다.
func TestRevert_확인해_닫은_갈라짐은_둘째를_되돌려도_열리지_않는다(t *testing.T) {
	w, _, two := lostPair(t, bodyEdit(oldID, secondText), theirEdit)
	s := w.server
	s.Guarded = true
	_, _, err := s.ReviewedWith(oldID, 0, ai)
	s.Guarded = false
	must(t, err)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Fatalf("표시 %q", got)
	}
	_, err = s.Revert(two, ai)
	must(t, err)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 셋을 이어 고치고 가운데의 것만 되돌려도 밀린 글은 마지막 고침이다. 통째로 되돌리면 아무것도 남지 않고, 뒤의 둘만 되돌리면 첫째다.
func TestRevert_셋을_이어_고친_뒤에도_서_있던_글만_밀린_글이다(t *testing.T) {
	const third = "A의 셋째 글"
	for name, k := range map[string]struct {
		undo []int
		want []string
	}{
		"가운데":   {[]int{1}, []string{third}},
		"뒤의 둘":  {[]int{2, 1}, []string{firstText}},
		"거꾸로 둘": {[]int{1, 2}, []string{firstText}},
		"마지막":   {[]int{2}, []string{secondText}},
		"세션":    {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			var ops []*offlineWrite
			for i, body := range []string{firstText, secondText, third} {
				ops = append(ops, w.pcs[0].writes(h10+time.Duration(i)*time.Minute, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: &body})))
			}
			theirs := theirEdit(w)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(theirs)
			for _, op := range ops {
				w.mustSend(op)
			}
			for _, i := range k.undo {
				_, err := s.Revert(ops[i].late.Op, ai)
				must(t, err)
			}
			if k.undo == nil {
				_, err := s.RevertSession("s-1", ai)
				must(t, err)
			}
			soundStore(t, s)
			bodyIs(oldID, theirText)(t, s)
			for i := range k.want {
				k.want[i] = oldID + ": " + k.want[i] + " < 바탕"
			}
			if got := lostTexts(t, s); !slices.Equal(got, k.want) {
				t.Errorf("표시 %q, 바라는 것 %q", got, k.want)
			}
		})
	}
}

// 되돌리기를 다시 되돌리면 쓴 쪽이 바꾼 것은 없다. 첫 되돌리기가 세우려던 글은 밀린 글이 아니다. 남의 글이 어느 차례로 오든, 둘째
// 되돌리기가 늦게 오든 앱이 하든 같다. 둘째도 되돌리면 첫째가 세우려던 글이 다시 밀린 글이다.
func TestRevert_되돌리기를_다시_되돌리면_그것이_세우려던_글의_표시도_닫힌다(t *testing.T) {
	for at := range 4 {
		for _, app := range []bool{false, true} {
			for _, tag := range []bool{false, true} {
				if app && (at > 0 || tag) { // 앱의 되돌리기는 그 뒤에 바뀐 기억이면 거절한다
					continue
				}
				t.Run(fmt.Sprintf("남의 글의 차례=%d 앱=%v 태그=%v", at, app, tag), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, oldID, fact("포트", "8080", ""))
					c.t = c.t.Add(time.Minute)
					change := changeBy(t, s, bodyEdit(oldID, "9090"))
					w := goOffline(t, s, c, 2)
					undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
					again := w.pcs[0].writes(h12, "", []string{oldID}, reverting(undo.late.Op))
					more := w.pcs[0].writes(h13, "", []string{oldID}, reverting(again.late.Op))
					theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "7070"))
					c.t = c.t.Add(24 * time.Hour)
					theirsAt := func(i int) {
						if i == at {
							w.mustSend(theirs)
						} else if tag && i < 3 {
							doing(t, s, tagEdit(oldID, fmt.Sprintf("태그 %d", i)))
						}
					}
					theirsAt(0)
					w.mustSend(undo)
					theirsAt(1)
					line := again.late.Op
					if app {
						line = changeBy(t, s, reverting(undo.late.Op))
					} else {
						w.mustSend(again)
					}
					theirsAt(2)
					if at <= 2 {
						bodyIs(oldID, "7070")(t, s)
						if got := lostTexts(t, s); len(got) != 0 {
							t.Fatalf("다시 되돌린 뒤 표시 %q", got)
						}
					}
					if app {
						doing(t, s, reverting(line))
					} else {
						w.mustSend(more)
					}
					theirsAt(3)
					soundStore(t, s)
					if at == 0 {
						bodyIs(oldID, "7070")(t, s)
						if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 8080 < 9090"}) {
							t.Errorf("둘째도 되돌린 뒤 표시 %q", got)
						}
					}
				})
			}
		}
	}
}

// 되돌리기가 세운 글을 남이 다시 말한 뒤에 밀렸으면 그 글은 남의 것이기도 하다. 쓴 쪽이 알던 글인지 적지 않은 옛 줄도 가릴 수 없다.
// 둘 다 그 되돌리기를 되돌려도 표시가 남는다.
func TestRevert_되돌리기를_다시_되돌려도_남이_다시_말한_글의_표시는_남는다(t *testing.T) {
	for _, c0 := range []struct {
		name              string
		again, old, first bool
		markRemains       bool
	}{
		{name: "아무도 다시 말하지 않음"},
		{name: "쓴 컴퓨터에서 처음 도는 되돌리기", first: true},
		{name: "남이 다시 저장함", again: true, markRemains: true},
		{name: "적지 않은 옛 줄", old: true, markRemains: true},
	} {
		t.Run(c0.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", ""))
			c.t = c.t.Add(time.Minute)
			change := changeBy(t, s, bodyEdit(oldID, "9090"))
			w := goOffline(t, s, c, 3)
			undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
			redo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(undo.late.Op))
			theirs := w.pcs[1].writes(h12, "", []string{oldID}, bodyEdit(oldID, "7070"))
			c.t = c.t.Add(24 * time.Hour)
			if c0.first {
				if err := asLate(s, &Late{Op: undo.late.Op, First: true}, w.left.Add(h10), s.Now(), reverting(change)); err != nil {
					t.Fatal(err)
				}
			} else {
				w.mustSend(undo)
			}
			if c0.again {
				w.pcs[2].receive()
				w.mustSend(w.pcs[2].writes(h11, "", []string{oldID}, saveBy(fact("포트", "8080", ""))))
			}
			if c0.old {
				if _, err := s.db.Exec(`UPDATE ledger SET notes=json_remove(notes,'$.stood') WHERE notes LIKE '%"stood"%'`); err != nil {
					t.Fatal(err)
				}
			}
			w.mustSend(theirs)
			bodyIs(oldID, "7070")(t, s)
			if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 8080 < 9090"}) {
				t.Fatalf("남의 글 뒤 표시 %q", got)
			}
			w.mustSend(redo)
			bodyIs(oldID, "7070")(t, s)
			if got := lostTexts(t, s); (len(got) == 1) != c0.markRemains {
				t.Errorf("다시 되돌린 뒤 표시 %q", got)
			}
		})
	}
}

// 글을 바꾸지 않은 되돌리기의 원장 줄은 세운 글을 말하지 않는다.
func TestRevert_글을_바꾼_되돌리기만_세운_글의_기억을_적는다(t *testing.T) {
	for _, late := range []bool{false, true} { // 늦은 되돌리기는 그새 바뀐 기억에 온다
		for _, text := range []bool{false, true} {
			t.Run(fmt.Sprintf("늦음=%v 글=%v", late, text), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("포트", "8080", ""))
				c.t = c.t.Add(time.Minute)
				edit := tagEdit(oldID, "태그")
				if text {
					edit = bodyEdit(oldID, "9090")
				}
				change := changeBy(t, s, edit)
				w := goOffline(t, s, c, 1)
				undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
				line := undo.late.Op
				c.t = c.t.Add(24 * time.Hour)
				if late {
					doing(t, s, tagEdit(oldID, "남의 태그"))
					w.mustSend(undo)
				} else {
					line = changeBy(t, s, reverting(change))
				}
				e, err := s.LedgerEntry(line)
				if err != nil {
					t.Fatal(err)
				}
				var want []string
				if text {
					want = []string{oldID}
				}
				if got := e.noteIDs(NoteStood); !slices.Equal(got, want) {
					t.Errorf("적은 기억 %q, 바라는 것 %q", got, want)
				}
			})
		}
	}
}

// 이어 고친 둘의 표시나 그 글의 이력이 깨졌어도 되돌리기와 그것의 되돌리기는 된다. 글을 모르는 표시는 그대로 둔다.
func TestRevert_이어_고친_글의_기록이_깨져도_되돌린다(t *testing.T) {
	for broken, breaks := range brokenMarks {
		if broken == "원장의 줄" {
			continue // 되돌리기가 스스로 읽는다
		}
		for _, which := range []int{0, 1} {
			for _, from := range []int{0, 1} { // 몇째 되돌리기 앞에서 깨지는지
				t.Run(fmt.Sprintf("%s %d %d", broken, which, from), func(t *testing.T) {
					w, _, line := lostPair(t, bodyEdit(oldID, secondText), theirEdit)
					s := w.server
					var marks []string
					rows, err := s.db.Query(`SELECT id FROM audit_flags WHERE kind=? ORDER BY resolved_at DESC`, FlagSplit)
					must(t, err)
					for rows.Next() {
						var id string
						must(t, rows.Scan(&id))
						marks = append(marks, id)
					}
					rows.Close()
					if len(marks) != 2 {
						t.Fatalf("표시 %v", marks)
					}
					for i := range 2 {
						if i == from {
							_, err := s.db.Exec(breaks, marks[which])
							must(t, err)
						}
						r, err := s.Revert(line, ai)
						if err != nil {
							t.Fatalf("%d번째 되돌리기: %v", i, err)
						}
						line = r.ChangeID
					}
					bodyIs(oldID, theirText)(t, s)
				})
			}
		}
	}
}

// 되돌리기가 세운 글을 남도 세웠으면, 그 되돌리기를 되돌려도 글은 남의 것이다. 남이 어떤 쓰기로 세웠든, 무엇이 먼저 도착하든 같다.
func TestRevert_남도_세운_글은_내_되돌리기를_다시_되돌려도_보인다(t *testing.T) {
	for _, same := range []struct {
		name string
		run  func(change string) func(*Store) error
	}{
		{"고침", func(string) func(*Store) error { return bodyEdit(oldID, "8080") }},
		{"태그도 바꾼 고침", func(string) func(*Store) error {
			body, tags := "8080", []string{"남의 태그"}
			return updateBy(UpdateInput{ID: oldID, Body: &body, Tags: &tags})
		}},
		{"같은 변경의 되돌리기", reverting},
		{"버전 복원", func(string) func(*Store) error {
			return func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, ai); return err }
		}},
		{"다시 저장", func(string) func(*Store) error { return saveBy(fact("포트", "8080", "")) }},
	} {
		for _, order := range orders(2, 1, 1) {
			t.Run(fmt.Sprintf("%s %v", same.name, order), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("포트", "8080", ""))
				c.t = c.t.Add(time.Minute)
				change := changeBy(t, s, bodyEdit(oldID, "9090"))
				w := goOffline(t, s, c, 3)
				undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
				again := w.pcs[0].writes(h13, "", []string{oldID}, reverting(undo.late.Op))
				ops := [][]*offlineWrite{{undo, again}, {w.pcs[1].writes(h11, "", []string{oldID}, same.run(change))}, {w.pcs[2].writes(h12, "", []string{oldID}, bodyEdit(oldID, "7070"))}}
				c.t = c.t.Add(24 * time.Hour)
				for _, i := range order {
					w.mustSend(ops[i][0])
					ops[i] = ops[i][1:]
				}
				soundStore(t, s)
				shown := slices.ContainsFunc(lostTexts(t, s), func(l string) bool { return strings.Contains(l, ": 8080 < ") })
				for _, v := range currentValues(t, s) {
					shown = shown || v.body == "8080"
				}
				if !shown {
					t.Errorf("8080이 보이지 않는다: %v %q", currentValues(t, s), lostTexts(t, s))
				}
			})
		}
	}
}

// 서 있는 글을 보고 그것이 맞다고 고르면, 바뀐 글이 없어도 그 글은 고른 쪽의 것이기도 하다. 앱이 하든, 받은 컴퓨터의 것이 늦게 오든,
// 그새 태그가 바뀌었든 같다.
func TestRevert_남이_고른_글은_그것을_세운_되돌리기를_다시_되돌려도_보인다(t *testing.T) {
	sourced := UpdateInput{ID: oldID, Sources: []Source{{Kind: SourceWork, Ref: "app"}}}
	for name, run := range map[string]func(*Store) error{
		"태그만":   tagEdit(oldID, "태그"),
		"버전 복원": func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, ai); return err },
		"확인":    func(s *Store) error { _, err := s.Reviewed(oldID, ai); return err },
		"근거":    updateBy(sourced),
	} {
		for _, how := range []string{"앱", "늦음", "태그 뒤에 늦음"} {
			t.Run(name+" "+how, func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("포트", "8080", ""))
				c.t = c.t.Add(time.Minute)
				change := changeBy(t, s, bodyEdit(oldID, "9090"))
				w := goOffline(t, s, c, 3)
				undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
				again := w.pcs[0].writes(h13, "", []string{oldID}, reverting(undo.late.Op))
				theirs := w.pcs[1].writes(h12, "", []string{oldID}, bodyEdit(oldID, "7070"))
				c.t = w.left.Add(h11)
				w.mustSend(undo)
				if how == "앱" {
					must(t, run(s))
				} else {
					w.pcs[2].receive()
					late := w.pcs[2].writes(h11, "", []string{oldID}, run)
					if how != "늦음" {
						doing(t, s, tagEdit(oldID, "또 다른 태그"))
					}
					w.mustSend(late)
				}
				c.t = c.t.Add(24 * time.Hour)
				w.mustSend(theirs)
				bodyIs(oldID, "7070")(t, s)
				if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 8080 < 9090"}) {
					t.Fatalf("남의 글 뒤 표시 %q", got)
				}
				w.mustSend(again)
				if got := lostTexts(t, s); (len(got) > 0) != (name != "태그만") {
					t.Errorf("다시 되돌린 뒤 표시 %q", got)
				}
			})
		}
	}
}

// 밀린 고침 하나를 되돌리면 그 글은 거둔 것이고, 그 되돌리기를 되돌리면 다시 밀린 글이다. offline은 끊긴 채 쓴 되돌리기의 수고, 나머지는
// 앱이 되돌린다.
func TestRevert_밀린_고침_하나도_다시_되돌리면_표시가_돌아온다(t *testing.T) {
	for name, k := range map[string]struct {
		theirsLast bool
		offline    int
	}{
		"앱의 되돌리기":            {false, 0},
		"늦은 되돌리기 하나":         {false, 1},
		"늦은 되돌리기 둘":          {false, 2},
		"남의 글이 나중에 옴, 늦은 하나": {true, 1},
		"남의 글이 나중에 옴, 늦은 둘":  {true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			mine, theirs := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText)), theirEdit(w)
			line := mine.late.Op
			var late []*offlineWrite
			for i := range k.offline {
				late = append(late, w.pcs[0].writes(h12+time.Duration(i)*time.Minute, "", []string{oldID}, reverting(line)))
				line = late[i].late.Op
			}
			c.t = c.t.Add(24 * time.Hour)
			ops := []*offlineWrite{theirs, mine}
			if k.theirsLast {
				slices.Reverse(ops)
			}
			w.mustSend(ops[0])
			w.mustSend(ops[1])
			for i := range 5 { // i번 되돌린 뒤
				if i > 0 && i <= len(late) {
					w.mustSend(late[i-1])
				} else if i > 0 {
					r, err := s.Revert(line, ai)
					must(t, err)
					line = r.ChangeID
				}
				var want []string
				if i%2 == 0 {
					want = []string{oldID + ": " + firstText + " < 바탕"}
				}
				bodyIs(oldID, theirText)(t, s)
				if got := lostTexts(t, s); !slices.Equal(got, want) {
					t.Errorf("%d번 되돌린 뒤 표시 %q, 바라는 것 %q", i, got, want)
				}
			}
			soundStore(t, s)
		})
	}
}

// 둘째를 되돌린 사이에 사람이 남의 글을 맞다고 한 것은 그때 보이던 첫째 글을 두고 한 말이다. 다시 되돌린 둘째 글은 그 뒤에 돌아왔다.
func TestRevert_그_사이에_남의_글을_확인해도_다시_되돌린_글은_보인다(t *testing.T) {
	w, _, two := lostPair(t, bodyEdit(oldID, secondText), theirEdit)
	s := w.server
	r, err := s.Revert(two, ai)
	must(t, err)
	s.Guarded = true
	_, _, err = s.ReviewedWith(oldID, 0, ai)
	s.Guarded = false
	must(t, err)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Fatalf("확인한 뒤 표시 %q", got)
	}
	_, err = s.Revert(r.ChangeID, ai)
	must(t, err)
	bodyIs(oldID, theirText)(t, s)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": " + secondText + " < 바탕"}) {
		t.Errorf("표시 %q", got)
	}
}

// 표시를 닫은 변경을 되돌리면 그 표시도 다시 열리고, 그 되돌리기를 되돌리면 다시 닫힌다. 밀린 글을 알리는 길은 그 표시뿐이다.
func TestRevert_표시를_닫은_변경을_되돌리면_표시가_다시_열린다(t *testing.T) {
	shown := []string{oldID + ": 포트는 8080이다. 시간 제한은 30초다 < 포트는 8080이다"}
	resolve := func(it LearnItem) func(t *testing.T, s *Store, mark string) string {
		return func(t *testing.T, s *Store, mark string) string {
			it.Kind, it.MemoryID, it.Split = LearnResolve, oldID, mark
			got, _ := applyLearn(t, s, learnRoomy(), it)
			wantResult(t, got[0], true, "")
			return got[0].LedgerIDs[0]
		}
	}
	by := func(run func(*Store) error) func(*testing.T, *Store, string) string {
		return func(t *testing.T, s *Store, _ string) string { return changeBy(t, s, run) }
	}
	for name, closes := range map[string]func(t *testing.T, s *Store, mark string) string{
		"정리의 합침":      resolve(LearnItem{Body: "포트는 9090이다. 시간 제한은 30초다"}),
		"정리가 그대로 둠":   resolve(LearnItem{Keep: true}),
		"대체":          by(replacing(fact("대신", "포트는 7070이다", ""), oldID)),
		"치움":          by(removal(oldID)),
		"밀린 글과 같게 고침": by(bodyEdit(oldID, "포트는 8080이다. 시간 제한은 30초다")),
	} {
		for _, how := range []string{"앱", "늦음", "세션"} {
			t.Run(name+"/"+how, func(t *testing.T) {
				s, c := newTestStore(t)
				mark := splitWithin(t, s)
				c.t = c.t.Add(time.Hour)
				line := closes(t, s, mark)
				closed, was := flagState(t, s, mark)
				if !closed {
					t.Fatal("표시가 닫히지 않았다")
				}
				if how == "세션" { // 변경 하나를 되돌린 뒤 세션의 되돌리기로 다시 되돌린다
					undo, err := s.Revert(line, aiIn("s-x"))
					must(t, err)
					line = undo.ChangeID
				}
				for i := range 4 {
					c.t = c.t.Add(time.Hour)
					if how == "세션" && i == 0 {
						if got := lostTexts(t, s); !slices.Equal(got, shown) {
							t.Errorf("먼저 되돌린 뒤 표시 %q", got)
						}
						must(t, revertingSession("s-x")(s))
						lines, err := s.Ledger(LedgerFilter{Limit: 1})
						must(t, err)
						line = lines[0].ID
					} else if how == "늦음" {
						w := goOffline(t, s, c, 1)
						w.ops = i // op의 id가 앞의 것과 겹치지 않게 한다
						undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(line))
						c.t = c.t.Add(24 * time.Hour)
						doing(t, s, saveBy(fact("상관없는 기억", fmt.Sprint(i), "")))
						w.mustSend(undo)
						line = undo.late.Op
					} else {
						r, err := s.Revert(line, aiIn("s-1"))
						must(t, err)
						line = r.ChangeID
					}
					soundStore(t, s)
					open := i%2 == 0
					if how == "세션" {
						open = !open
					}
					if got := lostTexts(t, s); open && !slices.Equal(got, shown) || !open && len(got) != 0 {
						t.Errorf("%d번 되돌린 뒤 표시 %q, 열려야 하나 %v", i+1, got, open)
					}
					if _, now := flagState(t, s, mark); !open && now != was {
						t.Errorf("%d번 되돌린 뒤 닫힌 까닭 %q, 처음 %q", i+1, now, was)
					}
				}
			})
		}
	}
}

// 표시를 닫은 대체를 되돌려도 그 기억이 다른 까닭으로 현재값이 아니면 표시는 닫힌 채다. 그새 사람이 글을 확인한 것도 그대로다.
func TestRevert_표시를_닫은_변경을_되돌려도_그새_끝난_갈라짐은_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	mark := splitWithin(t, s)
	c.t = c.t.Add(time.Hour)
	gone := changeBy(t, s, removal(oldID))
	back := changeBy(t, s, reverting(gone))
	if closed, _ := flagState(t, s, mark); closed {
		t.Fatal("표시가 다시 열리지 않았다")
	}
	s.Guarded = true
	_, _, err := s.ReviewedWith(oldID, 0, ai)
	s.Guarded = false
	must(t, err)
	again := changeBy(t, s, reverting(back))
	stateIs(oldID, StateRemoved, "")(t, s)
	doing(t, s, reverting(again))
	stateIs(oldID, StateCurrent, "")(t, s)
	if closed, how := flagState(t, s, mark); !closed || how != splitReviewed {
		t.Errorf("표시 %v %q", closed, how)
	}
}

// 표시를 닫은 대체를 되돌려도 그새 또 다른 기억이 그 자리를 이었으면 갈라짐은 그 기억의 일이 아니다.
func TestRevert_그새_다른_기억이_대신한_기억의_표시는_열리지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	mark := splitWithin(t, s)
	c.t = c.t.Add(time.Hour)
	line := changeBy(t, s, replacing(fact("대신", "포트는 7070이다", ""), oldID))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(line))
	c.t = c.t.Add(24 * time.Hour)
	again := fact("또 대신", "포트는 6060이다", "")
	again.Supersedes = slices.Collect(maps.Keys(currentValues(t, s)))
	doing(t, s, saveBy(again))
	w.mustSend(undo)
	soundStore(t, s)
	if got := mustGet(t, s, oldID); got.State == StateCurrent {
		t.Fatalf("시험 전제: %+v", got)
	}
	if closed, _ := flagState(t, s, mark); !closed {
		t.Errorf("표시 %q", lostTexts(t, s))
	}
}

// 밀린 글을 쓴 쪽이 그것을 되돌린 것과, 그 기억을 남이 치우거나 대체했다가 되돌린 것은 어느 것이 먼저 와도 같다: 쓴 쪽에 서 있는 글만
// 밀린 글이다. 되돌리기 줄을 또 되돌리면 그것이 거둔 글이 다시 밀린 글이다.
func TestRevert_치운_사이에_온_되돌리기도_치움을_되돌리면_그_뒤의_표시를_남긴다(t *testing.T) {
	kinds := map[string]func(*Store) error{"치움": removal(oldID), "지목한 대체": replacing(fact("대신", "C의 글", ""), oldID)}
	for name, away := range kinds {
		for _, edits := range orders(2, 1) {
			for _, rest := range orders(2, 2) {
				t.Run(fmt.Sprintf("%s %v %v", name, edits, rest), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, oldID, fact("기억", "바탕", ""))
					w := goOffline(t, s, c, 3)
					w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
					second := w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, bodyEdit(oldID, secondText))
					undo := w.pcs[0].writes(h10+2*time.Minute, "", []string{oldID}, reverting(second.late.Op))
					w.pcs[0].writes(h10+3*time.Minute, "", []string{oldID}, reverting(undo.late.Op))
					theirEdit(w)
					gone := w.pcs[2].writes(h12, cID, []string{oldID}, away)
					w.pcs[2].writes(h13, "", []string{oldID}, reverting(gone.late.Op))
					c.t = c.t.Add(24 * time.Hour)
					next := make([]int, 3)
					send := func(pc int) {
						w.mustSend(w.pcs[pc].waiting[next[pc]])
						next[pc]++
					}
					for _, pc := range edits {
						send(pc)
					}
					for _, pc := range rest {
						send(2 * pc)
						if next[2] == 1 {
							continue // 치워진 동안에는 열린 표시가 없다
						}
						want := []string{secondText, secondText, firstText, secondText}[next[0]-1]
						bodyIs(oldID, theirText)(t, s)
						if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": " + want + " < 바탕"}) {
							t.Errorf("A의 쓰기 %d, C의 쓰기 %d 뒤 표시 %q, 밀린 글은 %q", next[0], next[2], got, want)
						}
					}
				})
			}
		}
	}
}

// 치우거나 대체한 기억에 늦게 온 글은 이력에만 남는다. 그 치움을 되돌리면 그 글이 밀린 글로 보이고, 그 되돌리기를 다시 되돌렸다가 또
// 되돌려도 같다.
func TestRevert_치워진_기억에_온_글은_치움을_되돌리면_표시로_보인다(t *testing.T) {
	for name, k := range map[string]struct {
		away func(*Store) error
		gone []string // 치워진 동안의 표시
	}{
		"치움":     {removal(oldID), nil},
		"지목한 대체": {replacing(fact("대신", "C의 글", ""), oldID), []string{cID + ": " + firstText + " < 바탕"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			mine := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
			gone := w.pcs[1].writes(h11, cID, []string{oldID}, k.away)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(gone)
			w.mustSend(mine)
			line := gone.late.Op
			for i := range 4 {
				if got := lostTexts(t, s); !slices.Equal(got, k.gone) {
					t.Errorf("%d번 되돌린 뒤 표시 %q, 바라는 것 %q", 2*i, got, k.gone)
				}
				line = changeBy(t, s, reverting(line))
				bodyIs(oldID, "바탕")(t, s)
				if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": " + firstText + " < 바탕"}) {
					t.Errorf("%d번 되돌린 뒤 표시 %q", 2*i+1, got)
				}
				line = changeBy(t, s, reverting(line))
				soundStore(t, s)
			}
		})
	}
}

// 밀린 글이 남의 되돌리기로 다시 서면 표시가 닫힌다. 그 되돌리기를 되돌리면 글이 또 현재값이 아니게 되니 표시도 돌아온다: 쓴 쪽은 그것이
// 물러난 것을 모른다.
func TestRevert_남의_되돌리기로_섰던_글은_그것을_되돌리면_다시_밀린_글이다(t *testing.T) {
	for _, how := range []string{"앱", "늦음"} {
		t.Run(how, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			mine := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "T"))
			c.t = w.left.Add(h11)
			doing(t, s, bodyEdit(oldID, "T"))
			c.t = w.left.Add(h12)
			line := changeBy(t, s, bodyEdit(oldID, "V"))
			w.pcs[1].receive()
			c.t = c.t.Add(time.Hour)
			w.mustSend(mine)
			for i := range 5 {
				want, now := []string{oldID + ": T < 바탕"}, "V"
				if i%2 == 1 {
					want, now = nil, "T"
				}
				bodyIs(oldID, now)(t, s)
				if got := lostTexts(t, s); !slices.Equal(got, want) {
					t.Errorf("%d번 되돌린 뒤 표시 %q, 바라는 것 %q", i, got, want)
				}
				if how == "앱" {
					line = changeBy(t, s, reverting(line))
					continue
				}
				w.pcs[1].receive()
				undo := w.pcs[1].writes(h13+time.Duration(i)*time.Minute, "", []string{oldID}, reverting(line))
				doing(t, s, tagEdit(oldID, fmt.Sprint(i)))
				w.mustSend(undo)
				line = undo.late.Op
			}
		})
	}
}

// 되돌리기가 세운 글 위에 남이 모르고 같은 글을 쓰면 바뀌는 것이 없어 표시도 없다. 그 되돌리기를 되돌려 글이 물러나는 때에 표시가 생긴다.
func TestRevert_되돌리기가_세운_글을_남도_썼으면_물러나는_때에_표시한다(t *testing.T) {
	for _, app := range []bool{false, true} {
		for name, same := range map[string]func(line string) func(*Store) error{
			"고침": func(string) func(*Store) error { return bodyEdit(oldID, "8080") }, "같은 변경의 되돌리기": reverting,
		} {
			t.Run(fmt.Sprintf("%s 앱=%v", name, app), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("포트", "8080", ""))
				c.t = c.t.Add(time.Minute)
				change := changeBy(t, s, bodyEdit(oldID, "9090"))
				w := goOffline(t, s, c, 2)
				undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
				again := w.pcs[0].writes(h12, "", []string{oldID}, reverting(undo.late.Op))
				theirs := w.pcs[1].writes(h11, "", []string{oldID}, same(change))
				c.t = c.t.Add(24 * time.Hour)
				w.mustSend(undo)
				w.mustSend(theirs)
				if got := lostTexts(t, s); len(got) != 0 {
					t.Fatalf("글이 서 있는 동안의 표시 %q", got)
				}
				line := again.late.Op
				if app {
					line = changeBy(t, s, reverting(undo.late.Op))
				} else {
					w.mustSend(again)
				}
				for i := range 3 {
					body, want := "9090", []string{oldID + ": 8080 < 9090"}
					if i%2 == 1 {
						body, want = "8080", nil
					}
					bodyIs(oldID, body)(t, s)
					if got := lostTexts(t, s); !slices.Equal(got, want) {
						t.Errorf("%d번 더 되돌린 뒤 표시 %q, 바라는 것 %q", i, got, want)
					}
					line = changeBy(t, s, reverting(line))
				}
			})
		}
	}
}

// 되돌리기가 세운 글을 보고 맞다고만 한 쪽은 그 글을 쓴 것이 아니다. 되돌리기를 되돌려도 표시가 없다: 앱에서 확인한 것과 같다.
func TestRevert_되돌리기가_세운_글을_확인만_했으면_물러나도_표시가_없다(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("늦음=%v", late), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", ""))
			c.t = c.t.Add(time.Minute)
			change := changeBy(t, s, bodyEdit(oldID, "9090"))
			c.t = c.t.Add(time.Minute)
			undo := changeBy(t, s, reverting(change))
			w := goOffline(t, s, c, 2)
			redo := w.pcs[1].writes(h12, "", []string{oldID}, reverting(undo))
			c.t = c.t.Add(24 * time.Hour)
			if late {
				review := w.pcs[0].writes(h10, "", []string{oldID}, reviewing(oldID, 90))
				doing(t, s, tagEdit(oldID, "남의 태그")) // 본 그대로가 아니어야 서버가 견주어 정한다
				w.mustSend(review)
			} else {
				doing(t, s, reviewing(oldID, 90))
			}
			w.mustSend(redo)
			bodyIs(oldID, "9090")(t, s)
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 같은 글의 표시가 열려 있어 다시 열지 않은 표시는, 열려 있던 것이 되돌리기로 닫혀도 그 글이 보이게 한다.
func TestRevert_같은_글의_표시_하나가_닫혀도_남도_쓴_글은_보인다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "하나", ""))
	c.t = c.t.Add(time.Minute)
	change := changeBy(t, s, bodyEdit(oldID, "둘"))
	w := goOffline(t, s, c, 2)
	first := w.pcs[0].writes(h10, "", []string{oldID}, reverting(change))
	theirs := w.pcs[1].writes(h10+time.Minute, "", []string{oldID}, reverting(change))
	redo := w.pcs[0].writes(h11, "", []string{oldID}, reverting(first.late.Op))
	again := w.pcs[0].writes(h12, "", []string{oldID}, reverting(redo.late.Op))
	last := w.pcs[0].writes(h13+2*time.Minute, "", []string{oldID}, reverting(again.late.Op))
	edit := w.pcs[1].writes(h13, "", []string{oldID}, bodyEdit(oldID, "아홉"))
	undone := w.pcs[1].writes(h13+time.Minute, "", []string{oldID}, reverting(edit.late.Op))
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range []*offlineWrite{first, theirs, redo, edit, again, undone} {
		w.mustSend(op)
	}
	bodyIs(oldID, "둘")(t, s)
	visible := func(what string) {
		t.Helper()
		if got := lostTexts(t, s); len(got) != 1 || !strings.HasPrefix(got[0], oldID+": 하나 < ") {
			t.Errorf("%s 표시 %q", what, got)
		}
	}
	visible("다 보낸 뒤")
	w.mustSend(last)
	bodyIs(oldID, "둘")(t, s)
	visible("첫 컴퓨터의 되돌리기를 되돌린 뒤")
}

// 되돌리기가 세운 적 없는 글을 확인하거나 고칠 때는 원장을 훑지 않는다. 원장은 지우지 않고 쌓이므로 확인 하나가 점점 느려진다. 읽으면
// 걸리는 줄을 넣어 훑었는지 가린다.
func TestRevert_되돌리기가_세운_적_없는_글의_확인과_고침은_원장을_훑지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("포트", "8080", "포트"))
	change := changeBy(t, s, tagEdit(oldID, "태그"))
	w := goOffline(t, s, c, 1)
	edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "9090"))
	look := w.pcs[0].writes(h11, "", []string{oldID}, reviewing(oldID, 90))
	c.t = c.t.Add(24 * time.Hour)
	if _, err := s.db.Exec(`INSERT INTO ledger(id,at,day,proposal_kind,target_kind,targets,verdict,revert_of,notes,before)
		SELECT 'l-eeee00000001','깨진 때',day,'revert',target_kind,'[]',verdict,'l-eeee00000000',json_object('stood',json_array(?)),'{}' FROM ledger WHERE id=?`, oldID, change); err != nil {
		t.Fatal(err)
	}
	doing(t, s, reviewing(oldID, 30))
	w.mustSend(edit)
	w.mustSend(look)
	doing(t, s, restoring(oldID, 1))
	doing(t, s, reviewing(oldID, 30))
}
