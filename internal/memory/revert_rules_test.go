package memory

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 되돌리기가 지키는 것 다섯이다: 늦은 되돌리기는 쓴 쪽이 되돌린 줄만 되돌리고, 되돌린 글을 가리키는 표시를 닫고, 되돌릴지를 내용으로
// 정하고, 뒤에 온 남의 것을 지우지 않고, 이어진 동안의 늦은 쓰기는 Late가 없을 때와 같다.

const (
	sessionOp = "l-2222000000b1" // 세션 s-1의 변경
	laterOp   = "l-2222000000b9" // 그 뒤의 변경
)

func editIn(session string, in UpdateInput) func(*Store) error {
	in.Who = Who{Actor: ActorAI, Session: session}
	return updateAs(in)
}

func saveIn(session string, in SaveInput) func(*Store) error {
	in.Session, in.Who = session, Who{Actor: ActorAI, Session: session}
	return saveBy(in)
}

func updateAs(in UpdateInput) func(*Store) error {
	return func(s *Store) error {
		in := in
		in.Who = whoOn(s, in.Who)
		_, _, err := s.UpdateWith(in)
		return err
	}
}

func revertedBy(t *testing.T, s *Store, line string) string {
	t.Helper()
	e, err := s.LedgerEntry(line)
	if err != nil {
		t.Fatal(err)
	}
	return e.RevertedBy
}

func getNow(t *testing.T, s *Store, id string) Memory {
	t.Helper()
	m, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func textOf(body string) *string { return &body }

func TestLate_세션_되돌리기는_쓴_쪽이_되돌린_줄만_되돌린다(t *testing.T) {
	quoted := fact("새것", "B가 모르는 저장", "새 주제")
	quoted.Session, quoted.Who, quoted.Source = "s-1", Who{Actor: ActorAI, Session: "s-1"}, Source{Kind: SourceQuote, Excerpt: userWords}
	for name, later := range map[string]struct {
		run  func(*Store) error
		memo string
		id   string
	}{
		"다른 기억의 고침": {editIn("s-1", UpdateInput{ID: cID, Body: textOf("사용자가 고친 글"), Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}), "", cID},
		"새 저장":      {saveBy(quoted), aID, aID},
		"같은 기억의 태그": {editIn("s-1", UpdateInput{ID: oldID, Tags: &[]string{"뒤의 태그"}}), "", oldID},
	} {
		for _, conflict := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", 남의 글도 있다"}[conflict], func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("하나", "처음", ""))
				seedMemory(t, s, cID, fact("둘", "둘의 글", ""))
				alreadyDone(t, s, sessionOp, "", editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 고침")}))
				w := goOffline(t, s, c, 2)
				undo := w.pcs[0].writes(h13, "", []string{oldID}, revertingSession("s-1"))
				if !slices.Equal(undo.late.Undone, []string{sessionOp}) {
					t.Fatalf("되돌린 줄 %v", undo.late.Undone)
				}
				theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "남의 글"))
				c.t = c.t.Add(time.Hour)
				alreadyDone(t, s, laterOp, later.memo, later.run)
				c.t = c.t.Add(24 * time.Hour)
				if conflict {
					w.mustSend(theirs)
				}
				before := getNow(t, s, later.id)
				w.mustSend(undo)
				after := getNow(t, s, later.id)
				if by := revertedBy(t, s, laterOp); by != "" {
					t.Errorf("보지 못한 줄을 %s가 되돌렸다", by)
				}
				if later.id == oldID {
					tagsAre(oldID, "뒤의 태그")(t, s)
				} else if after.Body != before.Body || after.Trust != before.Trust || after.State != before.State || len(after.Sources) != len(before.Sources) {
					t.Errorf("보지 못한 기억이 바뀌었다: %+v\n앞 %+v", after, before)
				}
				bodyIs(oldID, "처음")(t, s)
				if revertedBy(t, s, sessionOp) == "" {
					t.Error("되돌린 줄이 되돌린 것으로 적히지 않았다")
				}
			})
		}
	}
}

func TestLate_세션의_되돌린_줄이_서버에_없으면_그것만_빼고_모두_없으면_오류다(t *testing.T) {
	for _, came := range []bool{true, false} {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("하나", "처음", ""))
		seedMemory(t, s, cID, fact("둘", "둘의 글", ""))
		w := goOffline(t, s, c, 1)
		first := w.pcs[0].writes(h10, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("하나의 고침")}))
		w.pcs[0].writes(h11, "", []string{cID}, editIn("s-1", UpdateInput{ID: cID, Body: textOf("둘의 고침")}))
		undo := w.pcs[0].writes(h12, "", []string{oldID, cID}, revertingSession("s-1"))
		c.t = c.t.Add(24 * time.Hour)
		if came {
			w.mustSend(first)
			w.mustSend(undo)
			if revertedBy(t, s, first.late.Op) == "" {
				t.Error("온 줄이 되돌려지지 않았다")
			}
		} else {
			// 그 세션이 서버에 남긴 다른 줄은 되돌릴 것이 아니다
			alreadyDone(t, s, laterOp, "", editIn("s-1", UpdateInput{ID: cID, Tags: &[]string{"태그"}}))
			before := dumpOf(t, s, lateTables...)
			if w.send(undo); !errors.Is(undo.err, ErrInvalid) || errors.Is(undo.err, ErrUnseen) {
				t.Errorf("%v", undo.err)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		}
		all(bodyIs(oldID, "처음"), bodyIs(cID, "둘의 글"))(t, s)
	}
}

// 무엇을 되돌렸는지 싣지 않은 세션 되돌리기는 쓴 쪽이 모르는 기억을 건드리게 되면 아무것도 적지 않는다.
func TestLate_되돌린_줄을_싣지_않은_세션_되돌리기는_모르는_기억을_건드리지_않는다(t *testing.T) {
	for _, mine := range []bool{false, true} {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("하나", "처음", ""))
		alreadyDone(t, s, sessionOp, "", editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 고침")}))
		w := goOffline(t, s, c, 1)
		undo := w.pcs[0].writes(h13, "", []string{oldID}, revertingSession("s-1"))
		if undo.late.Undone = nil; !mine {
			undo.late.Mine = nil
		}
		c.t = c.t.Add(time.Hour)
		seedMemory(t, s, cID, fact("둘", "둘의 글", ""))
		alreadyDone(t, s, laterOp, "", editIn("s-1", UpdateInput{ID: cID, Body: textOf("둘의 고침")}))
		c.t = c.t.Add(24 * time.Hour)
		before := dumpOf(t, s, lateTables...)
		if w.send(undo); !errors.Is(undo.err, ErrUnseen) {
			t.Errorf("결과 %v: %v", mine, undo.err)
		}
		sameDump(t, before, dumpOf(t, s, lateTables...))
	}
}

// resolutions는 표시가 닫힌 까닭이다. 열려 있으면 빈 값이다.
func resolutions(t *testing.T, s *Store) (out []string) {
	t.Helper()
	rows, err := s.db.Query(`SELECT resolution FROM audit_flags WHERE kind=?`, FlagSplit)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var how string
		if err := rows.Scan(&how); err != nil {
			t.Fatal(err)
		}
		out = append(out, how)
	}
	return out
}

func TestRevert_되돌린_글을_밀린_글로_가리키는_표시도_닫힌다(t *testing.T) {
	t.Run("새 기억, 남의 줄에 적힌 표시", func(t *testing.T) {
		s, c := newTestStore(t)
		w := goOffline(t, s, c, 2)
		save := w.pcs[0].writes(h10, aID, nil, saveBy(fact("A 값", "A의 글 8080", "포트")))
		undo := w.pcs[0].writes(h13, "", []string{aID}, reverting(save.late.Op))
		theirs := w.pcs[1].writes(h11, bID, nil, saveBy(fact("B 값", "B의 글 9090", "포트")))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(save)
		if l := w.mustSend(theirs); l.Outcome != LateSplit {
			t.Fatalf("%q", l.Outcome)
		}
		w.mustSend(undo)
		bodyIs(bID, "B의 글 9090")(t, s)
		if got := resolutions(t, s); !slices.Equal(got, []string{splitReverted}) {
			t.Errorf("표시 %q", got)
		}
	})
	// 고친 글 위에 태그를 단 버전이 밀렸어도 그 글은 고친 줄이 쓴 것이다.
	t.Run("고침 뒤에 태그", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("기억", "바탕", ""))
		w := goOffline(t, s, c, 2)
		edit := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
		tag := w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, tagEdit(oldID, "태그"))
		theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
		c.t = c.t.Add(24 * time.Hour)
		for _, op := range []*offlineWrite{edit, tag, theirs} {
			w.mustSend(op)
		}
		if got := resolutions(t, s); !slices.Equal(got, []string{""}) {
			t.Fatalf("표시 %q", got)
		}
		// B의 고침을 되돌렸다가 A의 글이 선 채로 A의 고침을 되돌린다
		if _, err := s.Revert(theirs.late.Op, ai); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Revert(tag.late.Op, ai); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Revert(edit.late.Op, ai); err != nil {
			t.Fatal(err)
		}
		bodyIs(oldID, "바탕")(t, s)
		if got := lostTexts(t, s); len(got) != 0 {
			t.Errorf("열린 표시 %q", got)
		}
	})
	for _, tagged := range []bool{false, true} {
		t.Run("받은 줄을 끊긴 채 되돌림"+map[bool]string{true: ", 그새 남의 태그"}[tagged], func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			mine := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
			theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(theirs)
			w.mustSend(mine)
			x := goOffline(t, s, c, 1)
			x.ops = 100
			undo := x.pcs[0].writes(h11, "", []string{oldID}, reverting(mine.late.Op))
			if tagged {
				if err := tagEdit(oldID, "남의 태그")(s); err != nil {
					t.Fatal(err)
				}
			}
			c.t = c.t.Add(24 * time.Hour)
			x.mustSend(undo)
			bodyIs(oldID, "B의 글")(t, s)
			if got := resolutions(t, s); !slices.Equal(got, []string{splitReverted}) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 이긴 고침이 밀어낸 남의 글을 모르는 쪽이 그 고침을 되돌렸고, 그새 태그가 달렸다. 되돌린 것은 남의 글을 말없이 버리지 않는다.
func TestLate_갈라진_되돌리기가_표시를_닫으면_그_표시의_남의_글이_선다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 3)
	edit := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
	undo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(edit.late.Op))
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	tag := w.pcs[2].writes(h12, "", []string{oldID}, tagEdit(oldID, "태그"))
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range []*offlineWrite{theirs, edit, tag, undo} {
		w.mustSend(op)
	}
	all(bodyIs(oldID, "B의 글"), tagsAre(oldID, "태그"))(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("열린 표시 %q", got)
	}
}

// 되돌린 변경과 그 되돌리기 사이에 낀 변경도 세션 되돌리기가 말없이 빠뜨리지 않는다.
func TestRevertSession_남이_되돌린_것과_섞여_앞뒤와_다르면_거절한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("하나", "처음 글", ""))
	alreadyDone(t, s, sessionOp, "", editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 글")}))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(sessionOp))
	c.t = c.t.Add(time.Hour)
	alreadyDone(t, s, laterOp, "", editIn("s-1", UpdateInput{ID: oldID, Tags: &[]string{"태그"}}))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	all(bodyIs(oldID, "처음 글"), tagsAre(oldID, "태그"))(t, s)
	before := dumpOf(t, s, lateTables...)
	var conflict *RevertConflict
	if r, err := s.RevertSession("s-1", ai); !errors.As(err, &conflict) || conflict.Change != laterOp {
		t.Errorf("%+v %v", r, err)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
}

// 그 줄 앞의 내용으로 이미 돌아간 기억에는 되돌릴 것이 없다.
func TestRevertSession_이미_앞의_내용인_줄은_건너뛰고_되돌렸다고_적지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("하나", "처음 글", ""))
	seedMemory(t, s, cID, fact("둘", "둘의 글", ""))
	c.t = c.t.Add(time.Hour)
	back := changeBy(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 글")}))
	if err := bodyEdit(oldID, "처음 글")(s); err != nil { // 다른 세션이 도로 고쳤다
		t.Fatal(err)
	}
	if r, err := s.RevertSession("s-1", ai); !errors.Is(err, ErrInvalid) {
		t.Errorf("되돌릴 것이 없는데 %+v %v", r, err)
	}
	if r, err := s.Revert(back, ai); !errors.Is(err, ErrMemoryChanged) {
		t.Errorf("되돌릴 것이 없는데 %+v %v", r, err)
	}
	stands := changeBy(t, s, editIn("s-1", UpdateInput{ID: cID, Body: textOf("둘의 고침")}))
	r, err := s.RevertSession("s-1", ai)
	if err != nil || !slices.Equal(r.Reverted, []string{stands}) {
		t.Fatalf("%+v %v", r, err)
	}
	all(bodyIs(oldID, "처음 글"), bodyIs(cID, "둘의 글"))(t, s)
	if by := revertedBy(t, s, back); by != "" {
		t.Errorf("건너뛴 줄이 되돌린 것으로 적혔다: %s", by)
	}
}

// 뒤에 붙은 근거는 지금 글의 것이다. 글이 같다고 되돌리면 옛 글이 다른 글을 말한 사용자의 말을 지닌다.
func TestRevert_그_뒤에_근거가_붙었으면_글이_같아도_거절한다(t *testing.T) {
	said := []Source{{Kind: SourceQuote, Excerpt: "포트는 9090이야"}}
	seen := []Source{{Kind: SourceSession, Ref: "s-9"}}
	for name, later := range map[string][]func(*Store) error{
		"근거만 붙임":        {updateBy(UpdateInput{ID: oldID, Sources: said})},
		"바꿨다가 말과 함께 도로": {bodyEdit(oldID, "다른 글"), updateBy(UpdateInput{ID: oldID, Body: textOf("AI의 글 9090"), Sources: said})},
		"등급은 그대로인 근거":   {bodyEdit(oldID, "다른 글"), updateBy(UpdateInput{ID: oldID, Body: textOf("AI의 글 9090"), Sources: seen})},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("하나", "옛 글 8080", ""))
			c.t = c.t.Add(time.Hour)
			change := changeBy(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("AI의 글 9090")}))
			var last string
			for _, run := range later {
				c.t = c.t.Add(time.Hour)
				last = changeBy(t, s, run)
			}
			for _, undo := range []func(*Store) error{reverting(change), revertingSession("s-1")} {
				if err := undo(s); !errors.Is(err, ErrMemoryChanged) {
					t.Errorf("%v", err)
				}
			}
			bodyIs(oldID, "AI의 글 9090")(t, s)
			// 그 근거를 거두면 다시 된다
			if err := reverting(last)(s); err != nil {
				t.Fatal(err)
			}
			if len(later) == 1 {
				if err := reverting(change)(s); err != nil {
					t.Fatal(err)
				}
				bodyIs(oldID, "옛 글 8080")(t, s)
			}
		})
	}
	// 버전이 그대로인 채 출처만 붙은 것은 전처럼 되돌린다.
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("하나", "옛 글 8080", ""))
	change := changeBy(t, s, bodyEdit(oldID, "AI의 글 9090"))
	again := fact("하나", "AI의 글 9090", "")
	again.Source = said[0]
	if err := saveBy(again)(s); err != nil {
		t.Fatal(err)
	}
	if err := reverting(change)(s); err != nil {
		t.Error(err)
	}
}

func TestRevertSession_뒤에_한_확인을_지우지_않는다(t *testing.T) {
	var kept []int64
	for _, session := range []bool{false, true} {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("하나", "처음", ""))
		c.t = c.t.Add(time.Hour)
		change := changeBy(t, s, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 고침")}))
		tag := editIn("s-1", UpdateInput{ID: oldID, Tags: &[]string{"태그"}})
		if session {
			if err := tag(s); err != nil {
				t.Fatal(err)
			}
		}
		c.t = c.t.Add(30 * 24 * time.Hour)
		if err := reviewing(oldID, 0)(s); err != nil {
			t.Fatal(err)
		}
		confirmed := getNow(t, s, oldID).ReviewAt
		undo := reverting(change)
		if session {
			undo = revertingSession("s-1")
		}
		if err := undo(s); err != nil {
			t.Fatal(err)
		}
		bodyIs(oldID, "처음")(t, s)
		if got := getNow(t, s, oldID).ReviewAt; got != confirmed {
			t.Errorf("세션 %v: 재검토일 %d, 바라는 것 %d", session, got, confirmed)
		}
		kept = append(kept, confirmed)
	}
	if kept[0] != kept[1] {
		t.Errorf("%v", kept)
	}
}

// 글이 같은 앞 버전을 되살린 것은 밀린 글과 견주어 고른 것이 아니다.
func TestRestore_글이_바뀌었을_때만_갈라짐_표시를_닫는다(t *testing.T) {
	for _, k := range []struct {
		name       string
		late, text bool
		want       string
	}{
		{"태그만", false, false, ""}, {"글도", false, true, splitEdited},
		{"갈라진 채 태그만", true, false, ""}, {"갈라진 채 글도", true, true, splitEdited},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			a := w.pcs[0].writes(h12, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
			b := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(a)
			w.mustSend(b)
			before := getNow(t, s, oldID).Version
			if err := tagEdit(oldID, "태그")(s); err != nil {
				t.Fatal(err)
			}
			version := before
			if k.text {
				version = 1
			}
			if k.late {
				x := goOffline(t, s, c, 1)
				x.ops = 100
				op := x.pcs[0].writes(h11, "", []string{oldID}, restoring(oldID, version))
				if err := updateBy(UpdateInput{ID: oldID, Aliases: &[]string{"그새 붙은 말"}})(s); err != nil {
					t.Fatal(err)
				}
				c.t = c.t.Add(24 * time.Hour)
				x.mustSend(op)
			} else {
				s.Guarded = true
				err := restoring(oldID, version)(s)
				s.Guarded = false
				if err != nil {
					t.Fatal(err)
				}
			}
			if got := resolutions(t, s); !slices.Equal(got, []string{k.want}) {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 다른 저장소로 옮긴 기억의 변경은 늦게 와도, 하나든 세션이든 옮겼다는 오류다: 여기에 다시 만들면 같은 기억이 둘이 된다.
func TestLate_옮긴_기억의_되돌리기는_하나든_세션이든_거절하고_다시_만들지_않는다(t *testing.T) {
	for name, undoes := range map[string]func(*Store) error{"하나": reverting(sessionOp), "세션": revertingSession("s-1")} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("하나", "처음", ""))
			alreadyDone(t, s, sessionOp, "", editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 고침")}))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{oldID}, undoes)
			if _, err := s.MoveOut([]string{oldID}, 1<<62); err != nil {
				t.Fatal(err)
			}
			before := dumpOf(t, s, lateTables...)
			if w.send(undo); !errors.Is(undo.err, ErrLedgerMoved) {
				t.Errorf("%v", undo.err)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}

// 파일은 데이터베이스와 함께 돌아오지 않고 합칠 결과도 없다. 다른 줄이 갈라졌어도 파일 줄은 하나만 되돌릴 때와 같이 거절한다.
func TestLate_갈라진_되돌리기도_파일_줄은_거절하고_아무것도_바꾸지_않는다(t *testing.T) {
	for name, k := range map[string]struct {
		undoes func(*Store) error
		undone []string
		want   error
	}{
		"하나": {reverting("l-file"), []string{"l-file"}, ErrNoLocalFiles},
		"세션": {revertingSession("s-1"), []string{sessionOp, "l-file"}, ErrNotRevertable},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("하나", "처음", ""))
			seen := seenNow(t, s)
			alreadyDone(t, s, sessionOp, "", editIn("s-1", UpdateInput{ID: oldID, Body: textOf("s-1의 고침")}))
			if err := insertLedgerTx(s.DB(), LedgerEntry{ID: "l-file", At: s.nowMs(), Day: "2026-11-04", ProposalKind: ProposalApplyFile, TargetKind: TargetInstruction,
				Targets: []string{"AGENTS.md"}, Session: "s-1", Before: LedgerBefore{Memories: []Memory{getNow(t, s, oldID)}, After: map[string]int{oldID: 2},
					File: &FileBefore{Path: "AGENTS.md", Content: "옛\n"}}}); err != nil {
				t.Fatal(err)
			}
			if err := bodyEdit(oldID, "남의 글")(s); err != nil {
				t.Fatal(err)
			}
			s.LocalFiles = false
			before := dumpOf(t, s, lateTables...)
			l := &Late{Op: "l-2222000000c1", Named: []string{oldID}, Seen: seen, Mine: map[string]Content{oldID: seen[oldID].Content}, Undone: k.undone}
			if err := asLate(s, l, c.t, c.t, k.undoes); !errors.Is(err, k.want) || errors.Is(err, ErrUnseen) {
				t.Errorf("%v, 바라는 것 %v", err, k.want)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}

// 저장까지 되돌리면 그 기억에 세울 글이 없다. 남이 쓴 것 때문에 기억이 남거나 이미 대체됐어도, 되돌린 줄이 쓴 글을 밀린 글로 표시하지
// 않는다.
func TestLate_저장까지_되돌리면_되돌린_글을_밀린_글로_표시하지_않는다(t *testing.T) {
	for name, k := range map[string]struct {
		theirs func(*Store) error
		memo   string
		state  string
	}{
		"그 뒤에 남이 고침": {bodyEdit(aID, "남의 글"), "", StateCurrent},
		"남이 대체함":     {saveBy(fact("남의 값", "남의 글", "포트")), bID, StateSuperseded},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			alreadyDone(t, s, sessionOp, aID, saveIn("s-1", fact("값", "A의 첫 글", "포트")))
			alreadyDone(t, s, laterOp, "", editIn("s-1", UpdateInput{ID: aID, Body: textOf("A의 고친 글")}))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{aID}, revertingSession("s-1"))
			c.t = c.t.Add(24 * time.Hour)
			alreadyDone(t, s, "l-2222000000c1", k.memo, k.theirs)
			w.mustSend(undo)
			if m := getNow(t, s, aID); m.State != k.state {
				t.Errorf("상태 %s, 바라는 것 %s", m.State, k.state)
			}
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("열린 표시 %q", got)
			}
		})
	}
}

// 저장하고 고치고 새 기억으로 대체한 것을 모두 되돌렸으면, 새 기억을 남이 고쳤어도 옛 기억이 되살아나지 않는다. 새 기억은 남이 되돌린
// 뒤에 고쳤을 때만 남는다.
func TestLate_대체까지_모두_되돌린_기억은_되살아나지_않는다(t *testing.T) {
	for name, after := range map[string]bool{"되돌리기 전에 고침": false, "되돌린 뒤에 고침": true} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			alreadyDone(t, s, sessionOp, aID, saveIn("s-1", fact("값", "A의 첫 글", "포트")))
			alreadyDone(t, s, "l-2222000000b2", "", editIn("s-1", UpdateInput{ID: aID, Body: textOf("A의 고친 글")}))
			alreadyDone(t, s, laterOp, bID, saveIn("s-1", fact("새 값", "A의 새 글", "포트")))
			w := goOffline(t, s, c, 1)
			undo := w.pcs[0].writes(h11, "", []string{aID, bID}, revertingSession("s-1"))
			c.t = c.t.Add(map[bool]time.Duration{false: time.Hour, true: 24 * time.Hour}[after])
			if err := bodyEdit(bID, "남의 글")(s); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(48 * time.Hour)
			w.mustSend(undo)
			if m := getNow(t, s, aID); m.State == StateCurrent {
				t.Errorf("되돌린 기억이 되살아났다: %q", m.Body)
			}
			if m := getNow(t, s, bID); (m.State == StateCurrent) != after {
				t.Errorf("새 기억 %s %q", m.State, m.Body)
			}
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("열린 표시 %q", got)
			}
		})
	}
}

// 쓴 쪽에서는 제 고침이 남의 글에 밀려 있었고 여기서는 서 있다. 되돌려 거둔 그 글을, 쓴 쪽이 본 적 없는 글로 표시하지 않는다.
func TestLate_되돌려_거둔_글은_쓴_쪽이_못_봤어도_표시하지_않는다(t *testing.T) {
	for name, k := range map[string]struct {
		undoes func(*Store) error
		tagged bool
	}{"하나": {reverting(sessionOp), false}, "세션": {revertingSession("s-1"), true}} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			seen := seenNow(t, s)
			alreadyDone(t, s, sessionOp, "", editIn("s-1", UpdateInput{ID: oldID, Body: textOf("거둘 글")}))
			undone := []string{sessionOp}
			if k.tagged {
				alreadyDone(t, s, laterOp, "", editIn("s-1", UpdateInput{ID: oldID, Tags: &[]string{"태그"}}))
				undone = append(undone, laterOp)
			}
			c.t = c.t.Add(time.Hour)
			l := &Late{Op: "l-2222000000c1", Named: []string{oldID}, Seen: seen, Mine: map[string]Content{oldID: seen[oldID].Content}, Undone: undone}
			if err := asLate(s, l, c.t, c.t, k.undoes); err != nil {
				t.Fatal(err)
			}
			bodyIs(oldID, "바탕")(t, s)
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("열린 표시 %q", got)
			}
		})
	}
}

// 되돌린 줄이 밀어낸 남의 글이 다시 서지 못했으면, 그 표시는 그 글이 있는 곳을 가리키는 하나뿐인 자취다.
func TestLate_되돌려도_다시_서지_못한_남의_글의_표시는_열린_채다(t *testing.T) {
	const theirs = "A의 글"
	revert := func(line string, session bool) func(*Store) error {
		if session {
			return revertingSession("s-1")
		}
		return reverting(line)
	}
	for _, session := range []bool{false, true} {
		how := map[bool]string{false: "한 줄", true: "세션"}[session]
		// 합쳐 적는 길: 그새 온 글이 남는다
		t.Run("늦은 "+how, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 3)
			a := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, theirs))
			b := w.pcs[1].writes(h11, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("B의 글")}))
			undo := w.pcs[1].writes(h12, "", []string{oldID}, revert(b.late.Op, session))
			last := w.pcs[2].writes(h13, "", []string{oldID}, bodyEdit(oldID, "C의 글"))
			c.t = c.t.Add(24 * time.Hour)
			for _, op := range []*offlineWrite{a, b, last, undo} {
				w.mustSend(op)
			}
			bodyIs(oldID, "C의 글")(t, s)
			if got := lostTexts(t, s); !slices.Contains(got, oldID+": "+theirs+" < 바탕") {
				t.Errorf("열린 표시 %q, 닫힌 까닭 %q", got, resolutions(t, s))
			}
		})
		// 보통의 길: 되돌린 줄이 밀어냈던 글이 다시 선다
		t.Run("바로 "+how, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			a := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, theirs))
			b := w.pcs[1].writes(h11, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("B의 글")}))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(a)
			w.mustSend(b)
			if err := revert(b.late.Op, session)(s); err != nil {
				t.Fatal(err)
			}
			bodyIs(oldID, theirs)(t, s)
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("다시 선 글의 열린 표시 %q", got)
			}
		})
	}
}

// 사용자의 말이 어긋남을 풀며 밀어낸 남의 글은 다른 기억의 것이라, 되돌려 다시 서도 표시가 달린 기억의 글과는 다르다.
func TestRevert_다른_기억에서_다시_선_글의_표시도_닫힌다(t *testing.T) {
	s, c := newTestStore(t)
	neu, old := openPair(t, s)
	w := goOffline(t, s, c, 2)
	mine := w.pcs[0].writes(h12, "", []string{neu.ID}, updateBy(quoteEdit(neu)))
	theirs := w.pcs[1].writes(h11, "", []string{old.ID}, bodyEdit(old.ID, "남이 고친 옛 규칙"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(mine)
	if got := resolutions(t, s); !slices.Equal(got, []string{""}) {
		t.Fatalf("표시 %q", got)
	}
	lines, err := s.Ledger(LedgerFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(lines, func(e LedgerEntry) bool { return e.Notes[NoteSplits] != nil })
	if err := reverting(lines[i].ID)(s); err != nil {
		t.Fatal(err)
	}
	all(bodyIs(old.ID, "남이 고친 옛 규칙"), bodyIs(neu.ID, neu.Body))(t, s)
	if got := resolutions(t, s); !slices.Equal(got, []string{splitSame}) {
		t.Errorf("표시 %q", got)
	}
}

// 자리에서 밀려난 남의 기억을 쓴 쪽이 몰랐어도, 밀어낸 줄을 되돌리면 그 자리로 돌아온다. 상관없는 태그가 끼었는지에 달리지 않는다.
func TestLate_되돌리면_쓴_쪽이_모르던_밀려난_기억도_제_자리로_돌아온다(t *testing.T) {
	for _, tag := range []bool{false, true} {
		t.Run(fmt.Sprintf("남의 태그=%v", tag), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "옮긴 글", "주제 하나"))
			w := goOffline(t, s, c, 2)
			to := "주제 둘"
			a := w.pcs[0].writes(h10, aID, nil, saveBy(fact("A 값", "A의 글", to)))
			move := w.pcs[1].writes(h11, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Topic: &to}))
			undo := w.pcs[1].writes(h12, "", []string{oldID}, reverting(move.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(a)
			w.mustSend(move)
			if tag {
				if err := tagEdit(oldID, "남의 태그")(s); err != nil {
					t.Fatal(err)
				}
			}
			w.mustSend(undo)
			all(bodyIs(aID, "A의 글"), bodyIs(oldID, "옮긴 글"))(t, s)
			if now := currentValues(t, s); now[aID].topic != to || now[oldID].topic != "주제 하나" {
				t.Errorf("주제 %q %q", now[aID].topic, now[oldID].topic)
			}
			if got := lostTexts(t, s); len(got) != 0 {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 되돌리는 글에 그 줄 뒤로 남이 근거를 붙였으면 그 글은 남이 다시 말한 것이다. 되돌리면 옛 글이 다른 글을 말한 근거의 등급을 얻는다.
func TestLate_남이_근거를_붙인_글은_늦은_되돌리기가_거두지_않는다(t *testing.T) {
	words := Source{Kind: SourceQuote, Excerpt: "포트는 9090이야"}
	said := updateBy(UpdateInput{ID: oldID, Sources: []Source{words}})
	again := fact("포트", "9090", "")
	again.Source = words
	for name, k := range map[string]struct {
		later   []func(*Store) error
		session bool
		next    *UpdateInput // 끊긴 채 이어 고친 것. 근거는 그 앞에 붙었다
		body    string       // 되돌린 뒤에 남는 글. 비우면 되돌리기 앞의 글이다
	}{
		"한 줄":           {later: []func(*Store) error{said}},
		"세션":            {later: []func(*Store) error{said}, session: true},
		"세션의 두 줄 사이":    {later: []func(*Store) error{said}, session: true, next: &UpdateInput{ID: oldID, Tags: &[]string{"태그"}}},
		"세션의 두 글 사이":    {later: []func(*Store) error{said}, session: true, next: &UpdateInput{ID: oldID, Body: textOf("9091")}, body: "9090"}, // 9091은 되돌린 줄만 말했다
		"태그까지 바뀜":       {later: []func(*Store) error{said, tagEdit(oldID, "남의 태그")}},
		"같은 글로 다시 저장":   {later: []func(*Store) error{saveBy(again)}},
		"AI가 붙인 근거":     {later: []func(*Store) error{updateBy(UpdateInput{ID: oldID, Sources: []Source{{Kind: SourceSession, Ref: "s-9"}}})}},
		"글을 바꿨다가 도로 말함": {later: []func(*Store) error{bodyEdit(oldID, "7070"), updateBy(UpdateInput{ID: oldID, Body: textOf("9090"), Sources: []Source{words}})}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("포트", "8080", ""))
			w := goOffline(t, s, c, 1)
			edit := w.pcs[0].writes(h10, "", []string{oldID}, editIn("s-1", UpdateInput{ID: oldID, Body: textOf("9090")}))
			var next *offlineWrite
			if k.next != nil {
				next = w.pcs[0].writes(h10+time.Minute, "", []string{oldID}, editIn("s-1", *k.next))
			}
			run := reverting(edit.late.Op)
			if k.session {
				run = revertingSession("s-1")
			}
			undo := w.pcs[0].writes(h11, "", []string{oldID}, run)
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(edit)
			for _, later := range k.later {
				c.t = c.t.Add(time.Hour)
				if err := later(s); err != nil {
					t.Fatal(err)
				}
			}
			if next != nil {
				w.mustSend(next)
			}
			was := getNow(t, s, oldID)
			if l := w.mustSend(undo); l.Outcome != LateSplit || len(l.Notes) != 0 {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			if m := getNow(t, s, oldID); m.Body != cmp.Or(k.body, was.Body) || m.Trust != was.Trust || len(m.Sources) != len(was.Sources) {
				t.Errorf("글 %q, 등급 %s, 출처 %d개, 되돌리기 앞 %q %s %d개", m.Body, m.Trust, len(m.Sources), was.Body, was.Trust, len(was.Sources))
			}
			if got := lostTexts(t, s); len(got) != 1 || !strings.HasPrefix(got[0], oldID+": 8080 < ") {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

// 저장을 거두는 되돌리기도 같다: 그 기억에 남의 말이 붙었으면 치우지 않고, 그것이 대체한 옛 글은 밀린 글로 남는다.
func TestLate_남이_근거를_붙인_저장은_늦은_되돌리기가_치우지_않는다(t *testing.T) {
	for name, topic := range map[string]string{"같은 주제": "포트", "지목한 대체": ""} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("옛 포트", "8080", topic))
			w := goOffline(t, s, c, 1)
			save := w.pcs[0].writes(h10, aID, []string{oldID}, replacing(fact("새 포트", "9090", topic), oldID))
			undo := w.pcs[0].writes(h11, "", []string{aID, oldID}, reverting(save.late.Op))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(save)
			if err := updateBy(UpdateInput{ID: aID, Sources: []Source{{Kind: SourceQuote, Excerpt: "포트는 9090이야"}}})(s); err != nil {
				t.Fatal(err)
			}
			was := getNow(t, s, aID)
			if l := w.mustSend(undo); l.Outcome != LateSplit {
				t.Errorf("%q %v", l.Outcome, l.Notes)
			}
			all(bodyIs(aID, "9090"), stateIs(aID, StateCurrent, ""), stateIs(oldID, StateSuperseded, aID))(t, s)
			if m := getNow(t, s, aID); m.Trust != TrustOwner || len(m.Sources) != len(was.Sources) {
				t.Errorf("등급 %s, 출처 %d개, 되돌리기 앞 %d개", m.Trust, len(m.Sources), len(was.Sources))
			}
			if got := lostTexts(t, s); len(got) != 1 || !strings.HasPrefix(got[0], aID+": 8080 < ") {
				t.Errorf("표시 %q", got)
			}
		})
	}
}

func TestLate_남이_근거를_붙인_새_기억도_늦은_되돌리기가_치우지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	w := goOffline(t, s, c, 1)
	save := w.pcs[0].writes(h10, aID, nil, saveBy(fact("포트", "9090", "")))
	undo := w.pcs[0].writes(h11, "", []string{aID}, reverting(save.late.Op))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(save)
	if err := updateBy(UpdateInput{ID: aID, Sources: []Source{{Kind: SourceQuote, Excerpt: "포트는 9090이야"}}})(s); err != nil {
		t.Fatal(err)
	}
	w.mustSend(undo)
	bodyIs(aID, "9090")(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Errorf("되돌린 글이 없는데 표시 %q", got)
	}
}

// connected는 이어져 있는 동안의 쓰기 하나를 세 저장소에 적는다. plain은 Late 없이, pc는 컴퓨터가 처음 돌리듯이, server는 그
// 컴퓨터가 본 것과 남긴 것을 바로 받듯이 적는다. 끼어든 쓰기가 없으니 셋은 늘 같아야 한다.
type connected struct {
	t                 *testing.T
	plain, pc, server *Store
	c                 *clock
	n                 int
	ids               [2][]string // 기억의 id: plain의 것과, pc와 server의 것
}

func newConnected(t *testing.T) *connected {
	w := &connected{t: t}
	w.plain, w.c = newTestStore(t)
	for _, s := range []**Store{&w.pc, &w.server} {
		*s, _ = newTestStore(t)
		(*s).Now = w.c.now
	}
	return w
}

// do는 write를 적고 plain이 준 오류를 준다. write는 저장소에 맞는 id를 at으로 고르고, 만든 기억이 있으면 그 id를 준다.
func (w *connected) do(what string, write func(s *Store, at int) (made string, err error)) error {
	w.t.Helper()
	w.n++
	op, id := fmt.Sprintf("l-%012x", w.n), fmt.Sprintf("m-%012x", w.n)
	var made [2]string
	var err error
	made[0], err = write(w.plain, 0)
	first := &Late{Op: op, Memory: id, First: true}
	firstErr := asLate(w.pc, first, w.c.now(), w.c.now(), func(s *Store) (err error) { made[1], err = write(s, 1); return err })
	if (err == nil) != (firstErr == nil) {
		w.t.Fatalf("%s: Late 없이 %v, 처음 돌린 늦은 쓰기 %v", what, err, firstErr)
	}
	if err != nil {
		return err
	}
	sent := &Late{Op: op, Memory: id, Seen: first.Seen, Mine: first.Mine, Undone: first.Undone, Touched: first.Touched}
	if err := asLate(w.server, sent, w.c.now(), w.c.now(), func(s *Store) error { _, err := write(s, 1); return err }); err != nil || sent.Outcome != LateApplied {
		w.t.Fatalf("%s: Late 없이는 됐는데 서버로 보낸 쓰기는 %q %v", what, sent.Outcome, err)
	}
	if made[0] != "" && !slices.Contains(w.ids[0], made[0]) {
		w.ids[0], w.ids[1] = append(w.ids[0], made[0]), append(w.ids[1], made[1])
	}
	// 재검토일은 두 늦은 쓰기끼리만 견준다: 늦은 되돌리기는 버전을 올리지 않은 확인도 남이 했을 수 있어 남긴다(undoneReviewTx).
	if want, got := w.dump(w.plain, 0, false), w.dump(w.pc, 1, false); got != want {
		w.t.Fatalf("%s 뒤: Late 없이\n%s처음 돌린 늦은 쓰기\n%s", what, want, got)
	}
	if want, got := w.dump(w.pc, 1, true), w.dump(w.server, 1, true); got != want {
		w.t.Fatalf("%s 뒤: 처음 돌린 늦은 쓰기\n%s서버\n%s", what, want, got)
	}
	return nil
}

func (w *connected) dump(s *Store, at int, dates bool) string {
	var b strings.Builder
	for i, id := range w.ids[at] {
		m := getNow(w.t, s, id)
		var sources []string
		for _, src := range m.Sources {
			sources = append(sources, src.Kind+" "+src.Excerpt)
		}
		slices.Sort(sources)
		if !dates {
			m.ReviewAt = 0
		}
		links, err := s.LinksOf(id)
		if err != nil {
			w.t.Fatal(err)
		}
		fmt.Fprintf(&b, "  %d: %s %q %q %q 핵심=%v 재검토=%d 등급=%s 출처=%q 대체=%d 연결=%d\n", i, m.State, m.Body, m.Tags, m.Topic, m.Pinned,
			m.ReviewAt, m.Trust, sources, slices.Index(w.ids[at], m.SupersededBy), len(links))
	}
	return b.String()
}

// line은 원장의 새것부터 n번째 줄이다. 세 저장소는 같은 차례로 줄을 남긴다.
func (w *connected) line(s *Store, n int) string {
	w.t.Helper()
	lines, err := s.Ledger(LedgerFilter{Limit: n + 1})
	if err != nil || len(lines) <= n {
		w.t.Fatalf("줄 %d개 %v", len(lines), err)
	}
	return lines[n].ID
}

// 되돌린 줄과 그 되돌리기 사이의 확인은 내용을 바꾸지 않았고, 되돌리기 뒤에 붙은 근거는 그 되돌리기가 한 일과 상관없다. 다만 그 근거가
// 다른 세션의 것이면, 되돌리기로 다시 선 앞 줄의 글도 그 세션의 것이 되어 세션 되돌리기가 거두지 않는다.
func TestRevertSession_줄_하나를_되돌린_뒤에도_이어진_쓰기는_Late가_없을_때와_같다(t *testing.T) {
	type step = func(w *connected, s *Store, at int) (string, error)
	who := Who{Actor: ActorAI, Session: "s-1"}
	save := func(session string, in SaveInput, over bool) step {
		return func(w *connected, s *Store, at int) (string, error) {
			in := in
			if over {
				in.Supersedes = []string{w.ids[at][0]}
			}
			in.Session, in.Who = session, Who{Actor: ActorAI, Session: session}
			m, _, err := s.SaveWith(in)
			return m.ID, err
		}
	}
	edit := func(body string) step {
		return func(w *connected, s *Store, at int) (string, error) {
			_, _, err := s.UpdateWith(UpdateInput{ID: w.ids[at][0], Body: &body, Who: who})
			return "", err
		}
	}
	confirm := func(i int) step {
		return func(w *connected, s *Store, at int) (string, error) {
			_, _, err := s.ReviewedWith(w.ids[at][i], 0, Who{Actor: ActorAI, Session: "s-0"})
			return "", err
		}
	}
	undo := func(session string, line int) step { // line은 새것부터 센다
		return func(w *connected, s *Store, at int) (string, error) {
			_, err := s.Revert(w.line(s, line), Who{Actor: ActorAI, Session: session})
			return "", err
		}
	}
	quoted := func(session, body string) step { // 같은 글을 사용자의 말과 함께 다시 저장한다: 버전은 그대로고 출처만 붙는다
		in := fact("첫 사실", body, "")
		in.Source = Source{Kind: SourceQuote, Excerpt: "그렇게 해"}
		return save(session, in, false)
	}
	for name, c := range map[string]struct {
		steps []step
		said  bool // 세션 되돌리기가 거둘 글에 다른 세션의 근거가 있다
	}{
		"대체를 확인하고 되돌림":    {[]step{save("s-1", fact("첫 사실", "바탕", ""), false), save("s-1", fact("둘째 사실", "둘째", "검사"), true), confirm(1), undo("s-1", 1)}, false},
		"되돌린 뒤에 붙은 근거":    {[]step{save("s-0", fact("첫 사실", "바탕", ""), false), edit("하나"), edit("둘"), confirm(0), undo("s-1", 1), quoted("s-0", "하나")}, true},
		"되돌린 뒤에 붙은 제 근거":  {[]step{save("s-0", fact("첫 사실", "바탕", ""), false), edit("하나"), edit("둘"), confirm(0), undo("s-1", 1), quoted("s-1", "하나")}, false},
		"되돌린 뒤에 거둔 남의 근거": {[]step{save("s-0", fact("첫 사실", "바탕", ""), false), edit("하나"), edit("둘"), confirm(0), undo("s-1", 1), quoted("s-0", "하나"), undo("s-0", 0)}, false},
		"떼었다가 되돌린 뒤에 도로 붙인 근거": {[]step{save("s-0", fact("첫 사실", "바탕", ""), false), edit("하나"), edit("둘"), confirm(0), quoted("s-0", "둘"), undo("s-0", 0),
			undo("s-1", 3), undo("s-0", 1)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newConnected(t)
			for i, step := range append(c.steps, func(w *connected, s *Store, at int) (string, error) {
				_, err := s.RevertSession(who.Session, who)
				return "", err
			}) {
				w.c.t = w.c.t.Add(time.Hour)
				err := w.do(fmt.Sprintf("걸음 %d", i), func(s *Store, at int) (string, error) { return step(w, s, at) })
				if c.said && i == len(c.steps) {
					var conflict *RevertConflict
					if !errors.As(err, &conflict) || !conflict.Confirmed {
						t.Errorf("세션 되돌리기가 %v, 거절이어야 한다", err)
					}
				} else if err != nil {
					t.Fatalf("걸음 %d: %v", i, err)
				}
			}
		})
	}
}

// 남의 글이 섞인 되돌리기는 그 줄 앞의 버전을 대신하지 않는다: 남의 말이 붙은 기억을 세션 되돌리기가 말없이 거두면 안 된다.
func TestRevertSession_남의_것과_합쳐진_되돌리기는_앞의_버전을_대신하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	body := func(b string) UpdateInput { return UpdateInput{ID: oldID, Body: &b} }
	if err := editIn("s-1", body("하나"))(s); err != nil {
		t.Fatal(err)
	}
	last := changeBy(t, s, editIn("s-1", body("둘")))
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h12, "", []string{oldID}, reverting(last))
	c.t = c.t.Add(time.Hour)
	theirs := body("남의 글")
	theirs.Sources = []Source{{Kind: SourceQuote, Excerpt: "남의 글로 해"}}
	if err := editIn("s-2", theirs)(s); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	bodyIs(oldID, "하나")(t, s)
	if err := revertingSession("s-1")(s); !errors.Is(err, ErrMemoryChanged) {
		t.Errorf("세션 되돌리기: %v", err)
	}
	bodyIs(oldID, "하나")(t, s)
}

var connectedSeeds = flag.Int("connected.seeds", 25, "이어진 쓰기를 견주는 무작위 시험의 씨앗 수")

func TestRevert_이어진_쓰기를_무작위로_섞어도_Late가_없을_때와_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for seed := range *connectedSeeds {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			t.Parallel()
			w := newConnected(t)
			r := rand.New(rand.NewSource(int64(seed)))
			for step := range 16 {
				w.c.t = w.c.t.Add(time.Duration(1+r.Intn(50)) * time.Hour)
				what, write := w.pick(r)
				w.do(fmt.Sprintf("걸음 %d %s", step, what), write)
			}
		})
	}
}

// pick은 무작위 쓰기 하나를 고른다. 거절될 수도 있다.
func (w *connected) pick(r *rand.Rand) (string, func(s *Store, at int) (string, error)) {
	who := Who{Actor: ActorAI, Session: fmt.Sprintf("s-%d", r.Intn(2))}
	kind, a, b, n := r.Intn(16), 0, 0, r.Intn(4)
	if len(w.ids[0]) == 0 {
		kind = 0
	} else {
		a, b = r.Intn(len(w.ids[0])), r.Intn(len(w.ids[0]))
	}
	edit := func(what string, in UpdateInput) (string, func(*Store, int) (string, error)) {
		if r.Intn(4) == 0 {
			in.Sources = []Source{{Kind: SourceQuote, Excerpt: fmt.Sprintf("말 %d", r.Intn(3))}}
		}
		return fmt.Sprintf("%s: %s %d %d", who.Session, what, a, n), func(s *Store, at int) (string, error) {
			in := in
			in.ID, in.Who = w.ids[at][a], who
			_, _, err := s.UpdateWith(in)
			return "", err
		}
	}
	switch kind {
	case 0, 1, 2:
		in := fact(fmt.Sprintf("제목 %d", n), fmt.Sprintf("글 %d", r.Intn(4)), []string{"", "가", "나"}[r.Intn(3)])
		in.Session, in.Who, in.Pin = who.Session, who, r.Intn(5) == 0
		if r.Intn(3) == 0 {
			in.Source = Source{Kind: SourceQuote, Excerpt: fmt.Sprintf("말 %d", r.Intn(3))}
		}
		over := len(w.ids[0]) > 0 && r.Intn(3) == 0
		return fmt.Sprintf("%s: 저장 %q %q %q 대체 %v %d", who.Session, in.Title, in.Body, in.Topic, over, a), func(s *Store, at int) (string, error) {
			in := in
			if over {
				in.Supersedes = []string{w.ids[at][a]}
			}
			m, _, err := s.SaveWith(in)
			return m.ID, err
		}
	case 3:
		body := fmt.Sprintf("글 %d", n)
		return edit("글", UpdateInput{Body: &body})
	case 4:
		return edit("태그", UpdateInput{Tags: &[]string{fmt.Sprintf("t%d", n)}})
	case 5:
		state := StateRemoved
		return edit("치움", UpdateInput{State: &state})
	case 6:
		return fmt.Sprintf("핵심 %d %v", a, n > 1), func(s *Store, at int) (string, error) {
			_, _, err := s.SetPin(w.ids[at][a], n > 1, who)
			return "", err
		}
	case 7, 8:
		return fmt.Sprintf("확인 %d %d", a, n), func(s *Store, at int) (string, error) {
			_, _, err := s.ReviewedWith(w.ids[at][a], []int{0, 0, 7, 30}[n], who)
			return "", err
		}
	case 9, 10, 11:
		lines, err := w.plain.Ledger(LedgerFilter{Limit: 6})
		if err != nil || len(lines) == 0 {
			w.t.Fatalf("줄 %d개 %v", len(lines), err)
		}
		i := r.Intn(len(lines))
		return fmt.Sprintf("%s: 줄 %d 되돌리기", who.Session, i), func(s *Store, at int) (string, error) {
			_, err := s.Revert(w.line(s, i), who)
			return "", err
		}
	case 12, 13:
		session := fmt.Sprintf("s-%d", n%2)
		return fmt.Sprintf("%s: %s 세션 되돌리기", who.Session, session), func(s *Store, at int) (string, error) {
			_, err := s.RevertSession(session, who)
			return "", err
		}
	case 14:
		return fmt.Sprintf("되살리기 %d %d", a, n+1), func(s *Store, at int) (string, error) {
			_, err := s.RestoreVersion(w.ids[at][a], n+1, who)
			return "", err
		}
	default:
		return fmt.Sprintf("연결 %d %d", a, b), func(s *Store, at int) (string, error) {
			_, err := s.Relink(w.ids[at][a], []LinkTo{{ID: w.ids[at][b]}}, nil, who)
			return "", err
		}
	}
}
