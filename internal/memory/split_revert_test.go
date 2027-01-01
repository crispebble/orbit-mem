package memory

import (
	"fmt"
	"slices"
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
	shows("첫째가 되돌려진 채 둘째가 돌아옴")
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
