package memory

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// 연결은 나중에 잇거나 뗀 쪽을 따른다. 어느 길로 온 늦은 쓰기든 links.go의 한 규칙을 지난다.

func linking(id, to string) func(*Store) error {
	return func(s *Store) error { _, err := s.Relink(id, []LinkTo{{ID: to}}, nil, ai); return err }
}

func unlinking(id, to string) func(*Store) error {
	return func(s *Store) error { _, err := s.Relink(id, nil, []UnlinkOf{{ID: to}}, ai); return err }
}

func inTurn(runs ...func(*Store) error) func(*Store) error {
	return func(s *Store) error {
		for _, run := range runs {
			if err := run(s); err != nil {
				return err
			}
		}
		return nil
	}
}

// linkedPair는 oldID와 cID를 넣는다. on이면 둘을 잇는다.
func linkedPair(on bool) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
		seedMemory(t, s, cID, fact("상대", "상대 글", "상대 주제"))
		if on {
			if err := linking(oldID, cID)(s); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func linkIs(want bool) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		if on, err := s.linked(oldID, cID); err != nil || on != want {
			t.Errorf("이어짐 %v %v, 바라는 것 %v", on, err, want)
		}
	}
}

// serverAt은 끊긴 지 after 뒤에 서버에서 바로 한 일이다(Late 없음). 서버의 시계는 거꾸로 가지 않는다.
func (w *apart) serverAt(after time.Duration, run func(*Store) error) {
	w.t.Helper()
	at := w.left.Add(after)
	if at.Before(w.c.t) {
		w.t.Fatalf("서버의 시계 %v가 이미 %v를 지났다", w.c.t, at)
	}
	w.c.t = at
	if err := run(w.server); err != nil {
		w.t.Fatal(err)
	}
}

func TestLink_늦은_쓰기의_연결은_나중에_잇거나_뗀_쪽을_따른다(t *testing.T) {
	body := "A의 글"
	again := fact("기억", "바탕", "주제")
	again.Links = []LinkTo{{ID: cID}}
	links := map[string]func(*Store) error{
		"연결만":       linking(oldID, cID),
		"고침과 함께":    updateBy(UpdateInput{ID: oldID, Body: &body, Link: []LinkTo{{ID: cID}}}),
		"다시 저장과 함께": saveBy(again),
	}
	unlinks := map[string]func(*Store) error{
		"연결만":    unlinking(oldID, cID),
		"고침과 함께": updateBy(UpdateInput{ID: oldID, Body: &body, Unlink: []UnlinkOf{{ID: cID}}}),
	}
	others := map[string]func(*Store) error{
		"바탕 그대로": func(*Store) error { return nil },
		"바탕이 다름": bodyEdit(oldID, "남의 글"),
	}
	for _, k := range []struct {
		name   string
		linked bool // 끊기기 전에 이어져 있었다
		mine   map[string]func(*Store) error
		at     time.Duration
		server func(*Store) error
		want   bool
	}{
		{"이은 뒤 서버가 이었다가 뗐다", false, links, h10, inTurn(linking(oldID, cID), unlinking(oldID, cID)), false},
		{"서버가 이었다가 뗀 뒤 이었다", false, links, h13, inTurn(linking(oldID, cID), unlinking(oldID, cID)), true},
		{"같은 때에 이었다", false, links, h12, inTurn(linking(oldID, cID), unlinking(oldID, cID)), false},
		{"뗀 뒤 서버가 뗐다가 다시 이었다", true, unlinks, h10, inTurn(unlinking(oldID, cID), linking(oldID, cID)), true},
		{"서버가 뗐다가 다시 이은 뒤 뗐다", true, unlinks, h13, inTurn(unlinking(oldID, cID), linking(oldID, cID)), false},
		{"같은 때에 뗐다", true, unlinks, h12, inTurn(unlinking(oldID, cID), linking(oldID, cID)), true},
	} {
		for how, mine := range k.mine {
			for basis, other := range others {
				t.Run(k.name+"/"+how+"/"+basis, func(t *testing.T) {
					s, c := newTestStore(t)
					linkedPair(k.linked)(t, s)
					c.t = c.t.Add(time.Hour)
					w := goOffline(t, s, c, 1)
					op := w.pcs[0].writes(k.at, aID, []string{oldID, cID}, mine)
					linkIs(!k.linked)(t, w.pcs[0].s)
					w.serverAt(h11, other)
					w.serverAt(h12, k.server)
					c.t = c.t.Add(24 * time.Hour)
					w.mustSend(op)
					linkIs(k.want)(t, s)
				})
			}
		}
	}
}

// 되돌리기가 되살린 연결은 처음 이은 때를 그대로 지닌다. 다시 이어진 것은 되돌린 때다.
func TestLink_되돌리기가_되살린_연결은_되살린_때로_견준다(t *testing.T) {
	for at, want := range map[time.Duration]bool{h10: true, h13: false} {
		s, c := newTestStore(t)
		linkedPair(true)(t, s)
		c.t = c.t.Add(time.Hour)
		w := goOffline(t, s, c, 1)
		op := w.pcs[0].writes(at, aID, []string{oldID, cID}, unlinking(oldID, cID))
		w.serverAt(h12, func(s *Store) error {
			change, err := s.Relink(oldID, nil, []UnlinkOf{{ID: cID}}, ai)
			if err != nil {
				return err
			}
			_, err = s.Revert(change, ai)
			return err
		})
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(op)
		linkIs(want)(t, s)
	}
}

// 한 요청 안에서 잇고 뗀 것은 저희끼리 때를 견주지 않는다: 쓴 쪽에서 난 결과 그대로다.
func TestLink_한_쓰기가_잇고_뗀_것은_쓴_쪽의_결과_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	linkedPair(false)(t, s)
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h10, aID, []string{oldID, cID}, func(s *Store) error {
		_, err := s.Relink(oldID, []LinkTo{{ID: cID}}, []UnlinkOf{{ID: cID}}, ai)
		return err
	})
	linkIs(false)(t, w.pcs[0].s)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	linkIs(false)(t, s)
}

func TestLink_바탕이_달라도_연결만_바꾼_쓰기는_글을_두고_적는다(t *testing.T) {
	for _, linked := range []bool{false, true} {
		run := linking(oldID, cID)
		if linked {
			run = unlinking(oldID, cID)
		}
		splitCase{setup: linkedPair(linked),
			writes: func(w *apart) {
				w.pcs[0].writes(h11, aID, []string{oldID, cID}, run)
				w.pcs[1].writes(h10, bID, []string{oldID}, bodyEdit(oldID, "B의 글"))
			},
			want: all(bodyIs(oldID, "B의 글"), linkIs(!linked))}.run(t)
	}
}

func TestLink_완전히_지운_기억과의_연결만_뺀다(t *testing.T) {
	s, c := newTestStore(t)
	linkedPair(false)(t, s)
	seedMemory(t, s, bID, fact("다른 상대", "글", "다른 주제"))
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h10, aID, []string{oldID, cID, bID}, func(s *Store) error {
		_, err := s.Relink(oldID, []LinkTo{{ID: cID}, {ID: bID}}, nil, ai)
		return err
	})
	forgetNow(t, s, cID)
	l := w.mustSend(op)
	if on, err := s.linked(oldID, bID); err != nil || !on {
		t.Errorf("남은 기억과의 연결 %v %v", on, err)
	}
	if !slices.Equal(l.Notes, []LateNote{{Kind: noteForgotten, Memory: cID}}) {
		t.Errorf("알림 %v", l.Notes)
	}
	if _, err := s.Get(cID); !errors.Is(err, ErrNotFound) {
		t.Errorf("지운 기억이 돌아왔다: %v", err)
	}
}
