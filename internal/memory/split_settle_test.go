package memory

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// flagRows는 표시마다 표에 적힌 그대로다.
func flagRows(t *testing.T, s *Store) map[string][4]string {
	t.Helper()
	rows, err := s.db.Query(`SELECT id, memory_id||'/'||other_id, note, resolved_at, resolution FROM audit_flags WHERE kind=?`, FlagSplit)
	must(t, err)
	defer rows.Close()
	out := map[string][4]string{}
	for rows.Next() {
		var id string
		var row [4]string
		must(t, rows.Scan(&id, &row[0], &row[1], &row[2], &row[3]))
		out[id] = row
	}
	must(t, rows.Err())
	return out
}

// changedSeqs는 기억마다 마지막으로 바뀐 순번이다. 순번이 오르면 모든 컴퓨터가 그 기억을 다시 받는다.
func changedSeqs(t *testing.T, s *Store) map[string]int64 {
	t.Helper()
	rows, err := s.db.Query(`SELECT id, seq FROM changed WHERE kind='memory'`)
	must(t, err)
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var seq int64
		must(t, rows.Scan(&id, &seq))
		out[id] = seq
	}
	must(t, rows.Err())
	return out
}

// 0.30.0은 표시에 밀린 글과 공통 글만 적었다.
func TestSplit_말한_줄을_적지_않던_때의_표시를_이어받는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	first := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
	second := w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, bodyEdit(oldID, secondText))
	theirs := theirEdit(w)
	undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(second.late.Op))
	third := w.pcs[0].writes(h13, "", []string{oldID}, bodyEdit(oldID, "A의 셋째 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(first)
	w.mustSend(second)
	if _, err := s.db.Exec(`UPDATE audit_flags SET note=json_remove(note,'$.by','$.said','$.ends')`); err != nil {
		t.Fatal(err)
	}
	closed, open := map[string][4]string{}, ""
	for id, row := range flagRows(t, s) {
		if row[2] == "0" {
			open = id
		} else {
			closed[id] = row
		}
	}
	if open == "" || len(closed) == 0 {
		t.Fatalf("시험 전제: 표시 %v", flagRows(t, s))
	}

	doing(t, s, tagEdit(oldID, "태그"))
	rows := flagRows(t, s)
	if by, want := rows[open][1], `"by":"`+second.late.Op+`"`; !strings.Contains(by, want) || rows[open][2] != "0" {
		t.Errorf("처음 닿은 열린 표시 %v: %s가 있어야 한다", rows[open], want)
	}
	w.mustSend(undo)
	rows = flagRows(t, s)
	if rows[open][3] != splitReverted {
		t.Errorf("그 글을 쓴 줄을 되돌린 뒤의 표시 %v", rows[open])
	}
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": " + firstText + " < 바탕"}) {
		t.Errorf("되돌려서 드러난 글의 표시 %q", got) // 닫힌 표시는 그대로 두고 이력에서 새로 만든다
	}
	w.mustSend(third) // 닫혀 있던 표시의 글을 다시 지나간다
	rows = flagRows(t, s)
	for id, was := range closed {
		if rows[id] != was {
			t.Errorf("닫혀 있던 표시가 %v에서 %v로 바뀌었다", was, rows[id])
		}
	}
}

// 앱이 고침을 되돌려 앞의 글이 다시 섰다. 그 고침에서 이어 쓴 글이 늦게 와도, 다시 선 글은 지나간 글이 아니다.
func TestRevert_되돌려_다시_선_글은_거둔_고침을_이은_글이_와도_보인다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 4)
	first := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
	theirs := theirEdit(w)
	undo := w.pcs[1].writes(h12, "", []string{oldID}, reverting(theirs.late.Op))
	second := w.pcs[0].writes(h13, "", []string{oldID}, bodyEdit(oldID, secondText))
	last := w.pcs[3].writes(40*time.Hour, "", []string{oldID}, bodyEdit(oldID, "D의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(first)
	w.mustSend(theirs)
	w.mustSend(undo)
	w.mustSend(second)
	bodyIs(oldID, secondText)(t, s)
	w.pcs[2].receive()
	after := w.pcs[2].writes(h13+time.Minute, "", []string{oldID}, bodyEdit(oldID, "C의 글"))
	reverts["앱의 되돌리기"](t, w, second.late.Op, 0)()
	bodyIs(oldID, firstText)(t, s)
	w.mustSend(after)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(last)
	soundStore(t, s)
	bodyIs(oldID, "D의 글")(t, s)
	got := lostTexts(t, s)
	if !slices.Contains(got, oldID+": "+firstText+" < 바탕") {
		t.Errorf("표시 %q", got)
	}
}

func TestSplit_달라진_것이_없는_표시는_다시_적지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
	replace := theirReplacement(w)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(replace)
	w.mustSend(edit)
	if got := lostTexts(t, s); !slices.Equal(got, []string{bID + ": " + firstText + " < 바탕"}) {
		t.Fatalf("시험 전제: 표시 %q", got)
	}

	was, rows := changedSeqs(t, s), flagRows(t, s)
	doing(t, s, tagEdit(bID, "태그"))
	if now := changedSeqs(t, s); now[oldID] != was[oldID] || now[bID] == was[bID] {
		t.Errorf("태그를 고친 뒤 순번이 %v에서 %v가 됐다: %s만 올라야 한다", was, now, bID)
	}
	was = changedSeqs(t, s)
	w.mustSend(edit)
	if now := changedSeqs(t, s); !maps.Equal(now, was) {
		t.Errorf("이미 적용한 쓰기를 다시 받은 뒤 순번이 %v에서 %v가 됐다", was, now)
	}
	if now := flagRows(t, s); !maps.Equal(now, rows) {
		t.Errorf("표시가 %v에서 %v로 바뀌었다", rows, now)
	}
}

// 둘째 치움은 여기서 바꾸는 것이 없어도 때를 남긴다. 그 사이에 쓴 고침이 어느 차례로 와도 나중 치움이 이긴다.
func TestLate_나중에_또_치운_것은_그_사이의_고침을_이긴다(t *testing.T) {
	for _, order := range orders(1, 1, 1) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("기억", "바탕", ""))
		w := goOffline(t, s, c, 3)
		ops := []*offlineWrite{
			w.pcs[0].writes(h10, "", []string{oldID}, removal(oldID)),
			w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, theirText)),
			w.pcs[2].writes(h12, "", []string{oldID}, removal(oldID)),
		}
		c.t = c.t.Add(24 * time.Hour)
		for _, pc := range order {
			w.mustSend(ops[pc])
		}
		soundStore(t, s)
		if got := mustGet(t, s, oldID); got.State != StateRemoved {
			t.Errorf("차례 %s: %s %q", orderName(order), got.State, got.Body)
		}
		if got := lostTexts(t, s); len(got) != 0 {
			t.Errorf("차례 %s: 표시 %q", orderName(order), got)
		}
	}
}

// 표시의 곁에 있던 기억이나 그 뒤를 이은 기억을 완전히 지운 뒤에도 늦은 쓰기는 거절되지 않는다.
func TestLate_대신하던_기억을_완전히_지웠어도_늦은_쓰기를_받는다(t *testing.T) {
	for name, late := range map[string]func(*Store) error{
		"고침":    bodyEdit(oldID, secondText),
		"태그":    tagEdit(oldID, "태그"),
		"치움":    removal(oldID),
		"다시 저장": saveBy(fact("기억", "바탕", "")),
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 3)
			edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
			replace := theirReplacement(w)
			last := w.pcs[2].writes(h12, "", []string{oldID}, late)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(replace)
			w.mustSend(edit)
			forgetNow(t, s, bID)
			w.mustSend(last)
			soundStore(t, s)
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("지운 기억 곁의 표시 %q", got)
			}
		})
	}
}

// 확인은 본 글이 맞다는 말이다. 늦게 와서 본 적 없는 글 위에 적혀도 그 글을 말한 것이 아니라서, 그 글을 쓴 쪽이 거두면 남지 않는다.
func TestLate_본_적_없는_글_위에_온_확인은_그_글을_말한_것이_아니다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 3)
	look := w.pcs[0].writes(h12, "", []string{oldID}, reviewing(oldID, 30))
	theirs := theirEdit(w)
	undo := w.pcs[1].writes(h13, "", []string{oldID}, reverting(theirs.late.Op))
	last := w.pcs[2].writes(h13, "", []string{oldID}, bodyEdit(oldID, "C의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(look)
	bodyIs(oldID, theirText)(t, s)
	w.mustSend(last)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": " + theirText + " < 바탕"}) {
		t.Fatalf("시험 전제: 표시 %q", got)
	}
	w.mustSend(undo)
	soundStore(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("표시 %q", got)
	}
}

// 두 기억을 하나로 대신했는데 그 두 기억에 밀린 글이 같다. 보이는 표시는 하나이고, 그것을 보고 고치면 남는 것이 없다.
func TestSplit_다른_기억에_있는_같은_글의_표시도_본_것을_고치면_닫힌다(t *testing.T) {
	const twinID = "m-000000000002"
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	seedMemory(t, s, twinID, fact("다른 기억", "다른 바탕", ""))
	w := goOffline(t, s, c, 3)
	title, body := "기억", firstText
	both := fact("대신", theirText, "")
	both.Supersedes = []string{oldID, twinID}
	replace := w.pcs[1].writes(h11, bID, both.Supersedes, saveBy(both))
	one := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, firstText))
	other := w.pcs[2].writes(h10+time.Minute, "", []string{twinID}, updateBy(UpdateInput{ID: twinID, Title: &title, Body: &body}))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(replace)
	w.mustSend(one)
	w.mustSend(other)
	if got := lostTexts(t, s); !slices.Equal(got, []string{bID + ": " + firstText + " < 바탕"}) {
		t.Fatalf("시험 전제: 표시 %q", got)
	}
	s.Guarded = true
	doing(t, s, bodyEdit(bID, "둘을 합친 글"))
	s.Guarded = false
	soundStore(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("보고 고친 뒤의 표시 %q", got)
	}
}
