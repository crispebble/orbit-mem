package memory

// 웹의 두 글 고르기, 되돌리기, 다시 적용이 지키는 것: 바깥에서 온 글을 그보다 믿는 기억의 지금 글로 새로 만들지 않는다. 되살리기의
// 것은 restore_web_test.go에 있다.

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// editBy은 기억 id를 출처 없이 고치는 것이다.
func editBy(id, body string, who Who) func(*Store) error {
	return func(s *Store) error { _, err := s.Update(UpdateInput{ID: id, Body: &body, Who: who}); return err }
}

// next는 1분 뒤에 한 변경 하나다.
func (c *clock) next(t *testing.T, s *Store, run func(*Store) error) string {
	t.Helper()
	c.t = c.t.Add(time.Minute)
	return changeBy(t, s, run)
}

// webText는 바깥 글의 기억 하나와 그 저장이다.
func webText(t *testing.T, s *Store, c *clock, body string) (id, change string) {
	t.Helper()
	in := fromWebSave(body)
	in.Title = "기억 " + body
	change = c.next(t, s, func(s *Store) error { m, err := s.Save(in); id = m.ID; return err })
	return id, change
}

// outsideRefused는 in이 기억 id의 글 때문에 거절되고 아무것도 바뀌지 않는지 본다.
func outsideRefused(t *testing.T, s *Store, in ChangesRevert, id string) {
	t.Helper()
	err := refusedWhole(t, s, in)
	if b, ok := errors.AsType[*BecomesOutside](err); !ok || b.Memory != id || !errors.Is(err, ErrUntrusted) {
		t.Errorf("거절 %v, 바라는 것은 기억 %s의 것", err, id)
	}
}

// 바깥 글의 저장을 되돌리면 출처가 떨어진다. 그래도 그 글을 보고 쓴 글은 바깥 글이다.
func TestChooseSplit_떼어_낸_바깥_출처의_글을_보고_쓴_글은_고르지_못한다(t *testing.T) {
	s, c := newTestStore(t)
	id, saved := webText(t, s, c, "바깥 글")
	w := goOffline(t, s, c, 2)
	w.pcs[0].writes(h10, "", []string{id}, bodyEdit(id, lostBody))
	w.pcs[1].writes(h11, "", []string{id}, updateBy(UpdateInput{ID: id, Body: textOf(nowBody), Sources: []Source{{Kind: SourceWork, Ref: "작업"}}}))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(w.pcs[1].waiting[0])
	now := changeBy(t, s, func(*Store) error { return nil })
	version := mustGet(t, s, id).Version
	c.t = c.t.Add(time.Minute)
	w.mustSend(w.pcs[0].waiting[0])
	mark := splitOf(t, s, id)
	mustFlip(t, s, false, now, saved)
	if m := mustGet(t, s, id); len(m.Sources) != 0 || m.State != StateRemoved {
		t.Fatalf("출처가 남았다: %+v", m)
	}
	c.t = c.t.Add(time.Minute)
	m := mustGet(t, s, id)
	_, err := s.RestoreSeen(id, version, m.Version, webWho)
	must(t, err)
	open, err := s.OpenSplits([]string{id})
	if err != nil || len(open[id]) != 1 || open[id][0].ID != mark {
		t.Fatalf("표시 %+v %v", open, err)
	}
	if m = mustGet(t, s, id); m.Trust != TrustAgent || m.Body != nowBody {
		t.Fatalf("%+v", m)
	}
	if got := open[id][0].Lost; got.Body != lostBody || got.Trust != TrustUntrusted {
		t.Errorf("화면이 읽는 밀린 글 %+v", got)
	}
	choiceRefused(t, s, SplitChoice{Mark: mark, Memory: id, Lost: true, Seen: m.Version}, webWho, ErrUntrusted)
}

// 공통 글은 같은데 그 글의 출처가 그사이 달라졌으면, 어느 때의 것이 바깥 것뿐이었어도 바깥 글이다.
func TestChooseSplit_공통_글을_처음_쓴_때와_본_때를_함께_본다(t *testing.T) {
	work := []Source{{Kind: SourceWork, Ref: "작업"}}
	split := func(t *testing.T, s *Store, c *clock, id string, lost, won time.Duration) (now string, version int) {
		t.Helper()
		w := goOffline(t, s, c, 2)
		w.pcs[0].writes(lost, "", []string{id}, bodyEdit(id, lostBody))
		w.pcs[1].writes(won, "", []string{id}, updateBy(UpdateInput{ID: id, Body: textOf(nowBody), Sources: work}))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(w.pcs[1].waiting[0])
		now, version = changeBy(t, s, func(*Store) error { return nil }), mustGet(t, s, id).Version
		c.t = c.t.Add(time.Minute)
		w.mustSend(w.pcs[0].waiting[0])
		bodyIs(id, nowBody)(t, s)
		return now, version
	}
	refused := func(t *testing.T, s *Store, id string) {
		t.Helper()
		if m := mustGet(t, s, id); m.Trust != TrustAgent || m.Body != nowBody {
			t.Fatalf("%+v", m)
		}
		choiceRefused(t, s, SplitChoice{Mark: splitOf(t, s, id), Memory: id, Lost: true, Seen: mustGet(t, s, id).Version}, webWho, ErrUntrusted)
	}
	t.Run("처음에는 바깥 출처뿐이었다", func(t *testing.T) {
		s, c := newTestStore(t)
		id, saved := webText(t, s, c, "바깥 글")
		words := c.next(t, s, func(s *Store) error {
			in := fact(mustGet(t, s, id).Title, "바깥 글", "")
			in.Source = byWords
			return s.changeBySave(in)
		})
		tagged := c.next(t, s, tagEdit(id, "태그"))
		now, version := split(t, s, c, id, h10, h11)
		mustFlip(t, s, false, now, tagged, words, saved)
		c.t = c.t.Add(time.Minute)
		_, err := s.RestoreSeen(id, version, mustGet(t, s, id).Version, webWho)
		must(t, err)
		refused(t, s, id)
	})
	t.Run("볼 때는 바깥 출처뿐이었다", func(t *testing.T) {
		s, c := newTestStore(t)
		mine := fact("기억", "내 글", "")
		mine.Source = byWords
		saved := c.next(t, s, func(s *Store) error { return s.changeBySave(mine) })
		id := onlyMemory(t, s)
		mustFlip(t, s, false, saved)
		c.t = c.t.Add(time.Minute)
		_, err := s.RestoreVersion(id, 1, Who{})
		must(t, err)
		must(t, s.AddSource(id, fromWeb))
		c.next(t, s, tagEdit(id, "태그"))
		if m := mustGet(t, s, id); m.Trust != TrustUntrusted {
			t.Fatalf("%+v", m)
		}
		split(t, s, c, id, h11, h10) // 밀린 글이 더 나중에 쓴 것이어도 믿는 출처가 있는 글을 이기지 못한다
		refused(t, s, id)
	})
}

// 바깥 출처가 지금 붙어 있지 않은 기억도 가린다.
func TestRevertChanges_터미널이_되살린_바깥_글을_되돌린_뒤_다시_적용하지_못한다(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, s *Store, c *clock) (id string, version int){
		"저장을 되돌려 출처를 뗐다": func(t *testing.T, s *Store, c *clock) (string, int) {
			id, saved := webText(t, s, c, "바깥 글")
			mustFlip(t, s, false, saved)
			return id, 1
		},
		"딴 기억의 바깥 글에서 온 밀린 글이다": func(t *testing.T, s *Store, c *clock) (string, int) {
			mark := twoTexts(t, s, c, nil, []Source{byWords})
			seedMemory(t, s, bID, fromWebSave("바깥 글"))
			_, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.baseOf',?,'$.base',1) WHERE id=?`, bID, mark)
			must(t, err)
			_, err = s.db.Exec(`UPDATE sources SET at=0 WHERE memory_id=?`, bID)
			must(t, err)
			return oldID, 3
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			id, version := make(t, s, c)
			back := c.next(t, s, func(s *Store) error { _, err := s.RestoreVersion(id, version, Who{}); return err })
			mustFlip(t, s, false, back)
			outsideRefused(t, s, ChangesRevert{Changes: seenNowOf(t, s, back), Redo: true}, id)
		})
	}
}

// 믿는 기억의 지금 글이 바깥 글인 채 두 쪽이 고쳤다: 그 글을 보고 출처 없이 쓴 글은 밀렸을 때 고를 수 없다.
func TestChooseSplit_믿는_기억에_서_있던_바깥_글을_보고_쓴_글은_고르지_못한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fromWebSave("바깥 글"))
	must(t, saidEdit("내 글")(s))
	c.t = c.t.Add(time.Minute)
	_, err := s.RestoreVersion(oldID, 1, Who{})
	must(t, err)
	w := goOffline(t, s, c, 2)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, lostBody))
	w.pcs[1].writes(h11, "", []string{oldID}, saidEdit(nowBody))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(w.pcs[1].waiting[0])
	w.mustSend(w.pcs[0].waiting[0])
	choiceRefused(t, s, SplitChoice{Mark: splitOf(t, s, oldID), Memory: oldID, Lost: true, Seen: mustGet(t, s, oldID).Version}, webWho, ErrUntrusted)
}

func TestRevertChanges_바깥_글을_믿는_기억의_지금_글로_만들면_모두_거절한다(t *testing.T) {
	one := aiIn("s-1")
	t.Run("고친 세션이 사용자의 말로 다시 저장한 뒤 고침만 되돌린다", func(t *testing.T) {
		s, c := newTestStore(t)
		id, _ := webText(t, s, c, "바깥 글")
		title := mustGet(t, s, id).Title
		edit := c.next(t, s, editBy(id, "고친 글", one))
		c.next(t, s, func(s *Store) error {
			in := fact(title, "고친 글", "")
			in.Source, in.Who = byWords, one
			return s.changeBySave(in)
		})
		if m := mustGet(t, s, id); m.Trust != TrustOwner {
			t.Fatalf("말이 붙지 않았다: %+v", m)
		}
		// 함께 고른 멀쩡한 기억도 그대로 남는다.
		other, _ := webText(t, s, c, "딴 글")
		fine := c.next(t, s, editBy(other, "딴 글을 고친 글", one))
		outsideRefused(t, s, ChangesRevert{Changes: seenNowOf(t, s, edit)}, id)
		outsideRefused(t, s, ChangesRevert{Changes: seenNowOf(t, s, fine, edit)}, id)
		mustFlip(t, s, false, fine)
	})
	t.Run("출처만 붙인 줄을 되돌리고 출처 없이 고친 뒤 다시 적용한다", func(t *testing.T) {
		s, c := newTestStore(t)
		id, _ := webText(t, s, c, "바깥 글")
		title := mustGet(t, s, id).Title
		words := c.next(t, s, func(s *Store) error {
			in := fact(title, "바깥 글", "")
			in.Source, in.Who = byWords, one
			return s.changeBySave(in)
		})
		mustFlip(t, s, false, words)
		mustFlip(t, s, true, words) // 그 글을 말한 말은 전처럼 다시 붙는다
		if m := mustGet(t, s, id); m.Trust != TrustOwner {
			t.Errorf("%+v", m)
		}
		mustFlip(t, s, false, words)
		c.next(t, s, editBy(id, "바깥 글을 보고 고친 글", one))
		outsideRefused(t, s, ChangesRevert{Changes: seenNowOf(t, s, words), Redo: true}, id)
	})
}

func TestRevertChanges_누르기_전에도_바깥_글이던_믿는_기억은_막지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	id, _ := webText(t, s, c, "바깥 글")
	c.next(t, s, func(s *Store) error {
		_, err := s.Update(UpdateInput{ID: id, Body: textOf("내 글"), Sources: []Source{byWords}, TrustLimit: TrustOwner})
		return err
	})
	c.next(t, s, func(s *Store) error { _, err := s.RestoreVersion(id, 1, Who{}); return err })
	tagged := c.next(t, s, tagEdit(id, "태그"))
	for _, redo := range []bool{false, true} {
		mustFlip(t, s, redo, tagged)
		if m := mustGet(t, s, id); m.Body != "바깥 글" || m.Trust != TrustOwner {
			t.Errorf("redo=%v: %+v", redo, m)
		}
	}
}

// 두 글 고르기가 받은 글이면 그 고르기를 되돌렸다가 다시 적용할 수도 있다.
func TestRevertChanges_고른_밀린_글은_바깥_출처가_있던_기억에서도_다시_적용된다(t *testing.T) {
	s, c := newTestStore(t)
	mark := twoTexts(t, s, c, nil, []Source{byWords})
	must(t, s.AddSource(oldID, fromWeb))
	c.t = c.t.Add(time.Minute)
	change := chosen(t, s, oldID, mark, true)
	for _, redo := range []bool{false, true} {
		mustFlip(t, s, redo, change)
	}
	bodyIs(oldID, lostBody)(t, s)
}

// 글의 등급은 그 글을 쓴 줄과, 지금 글로 둔 채 다시 저장한 줄이 붙인 출처로 읽는다.
func TestSourcesOfText_같은_글로_다시_저장한_말만_그_글의_출처다(t *testing.T) {
	quoted := Who{Actor: ActorAI, UserQuote: "태그를 달아 줘"}
	for name, k := range map[string]struct {
		say   func(s *Store, id, title string) error
		words bool
	}{
		"다시 저장": {func(s *Store, _, title string) error {
			in := fact(title, "바깥 글", "")
			in.Source = byWords
			return s.changeBySave(in)
		}, true},
		"태그": {func(s *Store, id, _ string) error {
			_, err := s.Update(UpdateInput{ID: id, Tags: &[]string{"태그"}, Who: quoted})
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			id, _ := webText(t, s, c, "바깥 글")
			c.next(t, s, func(s *Store) error { return k.say(s, id, mustGet(t, s, id).Title) })
			m := mustGet(t, s, id)
			if m.Trust != TrustOwner {
				t.Fatalf("말이 붙지 않았다: %+v", m)
			}
			want := map[bool]string{true: TrustOwner, false: TrustUntrusted}[k.words]
			if got, err := otherTextTx(s.db, id, m.Version); err != nil || got.UserWords != k.words || got.Trust != want {
				t.Errorf("%+v %v, 바라는 것 %v %s", got, err, k.words, want)
			}
		})
	}
}

// 태그를 시킨 말이 붙은 바깥 글이 나중에 온 고침에 밀리면, 그 말 덕에 고를 수 있게 되지 않는다.
func TestChooseSplit_태그를_시킨_말이_붙은_바깥_글은_고르지_못한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fromWebSave("바깥 글"))
	w := goOffline(t, s, c, 1)
	w.pcs[0].writes(h11, "", []string{oldID}, saidEdit(nowBody))
	must(t, bodyEdit(oldID, lostBody)(s))
	_, err := s.Update(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Who: Who{Actor: ActorAI, UserQuote: "태그를 달아 줘"}})
	must(t, err)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(w.pcs[0].waiting[0])
	bodyIs(oldID, nowBody)(t, s)
	choiceRefused(t, s, SplitChoice{Mark: splitOf(t, s, oldID), Memory: oldID, Lost: true, Seen: mustGet(t, s, oldID).Version}, webWho, ErrUntrusted)
}

// 바깥 출처가 없던 기억이라도 딴 기억의 바깥 글에서 온 밀린 글이 있으면, 그 뒤의 쓰이지 않은 글은 무엇을 보고 썼는지 모르는 한 막는다.
func TestRestoreSeen_막힌_밀린_글_뒤의_바탕을_모르는_글도_바깥_글이다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	seedMemory(t, s, bID, fromWebSave("바깥 글"))
	w := goOffline(t, s, c, 3)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "밀린 글"))
	w.pcs[1].writes(h10+time.Minute, "", []string{oldID}, bodyEdit(oldID, "또 밀린 글"))
	w.pcs[2].writes(h11, "", []string{oldID}, saidEdit(nowBody))
	c.t = c.t.Add(24 * time.Hour)
	for _, i := range []int{2, 0, 1} {
		w.mustSend(w.pcs[i].waiting[0])
	}
	restoresAs(t, s, c, oldID)
	for body, note := range map[string]string{"밀린 글": `json_set(note,'$.baseOf','` + bID + `','$.base',1)`, "또 밀린 글": `json_set(note,'$.base',-1)`} {
		_, err := s.db.Exec(`UPDATE audit_flags SET note=`+note+` WHERE json_extract(note,'$.lost')=
			(SELECT version FROM memory_versions WHERE memory_id=? AND action=? AND json_extract(snapshot,'$.body')=?)`, oldID, actionSplitLost, body)
		must(t, err)
	}
	restoresAs(t, s, c, oldID, 3, 5)
}

// 나눈 조각에는 원래 기억의 출처가 모두 옮겨 붙어, 어느 것이 그 글을 말한 것인지 모른다.
func TestRestoreSeen_바깥_출처와_내_말이_섞인_기억을_나눈_조각은_바깥_글이다(t *testing.T) {
	for name, k := range map[string]struct {
		srcs []Source
		want []int
	}{"섞였다": {[]Source{fromWeb, byWords}, []int{1}}, "내 말뿐이다": {[]Source{byWords}, nil}} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("긴 기억", "첫째. 둘째.", ""))
			_, err := s.db.Exec(`DELETE FROM sources`)
			must(t, err)
			for _, src := range k.srcs {
				must(t, s.AddSource(oldID, src))
			}
			ids, _, err := s.splitTx(mustGet(t, s, oldID), []PlanPart{{Title: "첫째", Body: "첫째."}, {Title: "둘째", Body: "둘째."}}, ScopeGlobal, "", ProposalInput{Kind: ProposalSplit, MemoryIDs: []string{oldID}})
			must(t, err)
			c.t = c.t.Add(time.Minute)
			_, err = s.Update(UpdateInput{ID: ids[0], Body: textOf("내 글"), Sources: []Source{byWords}, TrustLimit: TrustOwner})
			must(t, err)
			restoresAs(t, s, c, ids[0], k.want...)
		})
	}
}

// standingOutside는 바깥 글을 지금 글로 지닌 믿는 기억 id다(버전 3). 터미널에서 되살리면 그렇게 된다.
func standingOutside(t *testing.T, s *Store, c *clock, id string) {
	t.Helper()
	in := fromWebSave("바깥 글")
	in.Title = "기억 " + id
	seedMemory(t, s, id, in)
	c.t = c.t.Add(time.Minute)
	_, err := s.Update(UpdateInput{ID: id, Body: textOf("내 글 " + id), Sources: []Source{byWords}, TrustLimit: TrustOwner})
	must(t, err)
	c.t = c.t.Add(time.Minute)
	_, err = s.RestoreVersion(id, 1, Who{})
	must(t, err)
	if m := mustGet(t, s, id); m.Trust != TrustOwner || m.Version != 3 {
		t.Fatalf("%+v", m)
	}
}

// basedOn은 표시 mark의 공통 글을 기억 id의 버전 version으로 바꾼다.
func basedOn(t *testing.T, s *Store, mark, id string, version int) {
	t.Helper()
	_, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.baseOf',?,'$.base',?) WHERE id=?`, id, version, mark)
	must(t, err)
}

// 되살리기와 두 글 고르기는 밀린 글을 같게 가린다: 고를 수 있으면 되살릴 수도, 고른 것을 되돌렸다가 다시 적용할 수도 있다.
func TestChooseSplit_되살리기와_같은_밀린_글을_받는다(t *testing.T) {
	for name, k := range map[string]struct {
		make    func(t *testing.T, s *Store, c *clock) (mark string)
		refused bool
	}{
		"딴 믿는 기억에 서 있던 바깥 글에서 온 글": {func(t *testing.T, s *Store, c *clock) string {
			mark := twoTexts(t, s, c, nil, []Source{byWords})
			standingOutside(t, s, c, bID)
			basedOn(t, s, mark, bID, 3)
			return mark
		}, true},
		// 그 번호의 버전이 이 기억에서는 바깥 글이다.
		"딴 기억의 내 글에서 온 글": {func(t *testing.T, s *Store, c *clock) string {
			standingOutside(t, s, c, bID)
			c.t = c.t.Add(time.Minute)
			standingOutside(t, s, c, oldID)
			w := goOffline(t, s, c, 2)
			w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, lostBody))
			w.pcs[1].writes(h11, "", []string{oldID}, saidEdit(nowBody))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(w.pcs[1].waiting[0])
			w.mustSend(w.pcs[0].waiting[0])
			mark := splitOf(t, s, oldID)
			_, err := s.Update(UpdateInput{ID: bID, Body: textOf("내 다음 글"), Sources: []Source{byWords}, TrustLimit: TrustOwner})
			must(t, err)
			basedOn(t, s, mark, bID, 2)
			_, err = s.db.Exec(`UPDATE memory_versions SET version=version+10 WHERE memory_id=? AND version<>2`, bID)
			must(t, err)
			return mark
		}, false},
		"딴 기억의 바깥 글을 보고 누가 썼는지 모르는 글": {func(t *testing.T, s *Store, c *clock) string {
			mark := twoTexts(t, s, c, nil, nil)
			seedMemory(t, s, bID, fromWebSave("바깥 글"))
			basedOn(t, s, mark, bID, 1)
			lines, err := s.LedgerAbout(oldID)
			must(t, err)
			_, err = s.db.Exec(`DELETE FROM ledger WHERE id=?`, lines[1].ID) // 밀린 글을 쓴 줄
			must(t, err)
			return mark
		}, true},
		"바탕을 모르고 바깥 출처가 있던 기억의 글": {func(t *testing.T, s *Store, c *clock) string {
			mark := twoTexts(t, s, c, nil, []Source{byWords})
			must(t, s.AddSource(oldID, fromWeb))
			basedOn(t, s, mark, "", baseUnknown)
			return mark
		}, true},
		"바탕을 모르고 바깥 출처가 없던 기억의 글": {func(t *testing.T, s *Store, c *clock) string {
			mark := twoTexts(t, s, c, nil, []Source{byWords})
			basedOn(t, s, mark, "", baseUnknown)
			return mark
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			mark := k.make(t, s, c)
			m := mustGet(t, s, oldID)
			vs, err := s.History(oldID)
			must(t, err)
			lost := vs[slices.IndexFunc(vs, func(v Version) bool { return v.Memory.Body == lostBody })].Version
			if got := slices.Contains(shownOutside(t, s, oldID), lost); got != k.refused {
				t.Errorf("되살리기가 막는다 %v, 바라는 것 %v", got, k.refused)
			}
			if k.refused {
				choiceRefused(t, s, SplitChoice{Mark: mark, Memory: oldID, Lost: true, Seen: m.Version}, webWho, ErrUntrusted)
				// 터미널에서 되살려 새 버전에 서도 같은 글이다.
				c.t = c.t.Add(time.Minute)
				back, err := s.RestoreVersion(oldID, lost, Who{})
				must(t, err)
				if got := shownOutside(t, s, oldID); !slices.Contains(got, back.Memory.Version) {
					t.Errorf("다시 선 버전 %d를 막지 않는다: %v", back.Memory.Version, got)
				}
				return
			}
			c.t = c.t.Add(time.Minute)
			change := chosen(t, s, oldID, mark, true)
			mustFlip(t, s, false, change)
			mustFlip(t, s, true, change)
		})
	}
}

// 쓰이지 않은 글이 보고 쓴 글은, 그것이 밀릴 때 아직 서 있던 글일 수 있다.
func TestRestoreSeen_서_있는_바깥_글을_보고_쓴_쓰이지_않은_글도_바깥_글이다(t *testing.T) {
	s, c := newTestStore(t)
	standingOutside(t, s, c, oldID)
	w := goOffline(t, s, c, 1)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, lostBody))
	c.t = c.t.Add(h11)
	must(t, removal(oldID)(s))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(w.pcs[0].waiting[0])
	vs, err := s.History(oldID)
	must(t, err)
	if v := vs[4]; v.Action != actionSplitLost || v.Memory.Body != lostBody || vs[5].Memory.Body != "바깥 글" {
		t.Fatalf("밀린 글이 서 있는 글의 사이에 있지 않다: %+v", vs)
	}
	restoresAs(t, s, c, oldID, 1, 3, 4, 5, 6)
}

// 쓴 이를 모를 뿐 바깥 출처가 한 번도 없던 글은, 늦은 쓰기에 밀렸다가 그 쓰기를 되돌려도 다시 선다.
func TestRevertChanges_쓴_이를_모르는_옛_글에_밀린_늦은_쓰기를_되돌린다(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, s *Store){
		"원장이 생기기 전의 글": func(t *testing.T, s *Store) {
			seedMemory(t, s, oldID, fact("기억", "옛 글", ""))
			for _, table := range []string{"ledger", "sources"} {
				_, err := s.db.Exec(`DELETE FROM ` + table)
				must(t, err)
			}
		},
		"출처 없이 들여온 글": func(t *testing.T, s *Store) {
			m := Memory{ID: oldID, Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: "기억", Body: "옛 글", Version: 1}
			if status, err := s.Import(m, "시험", false); err != nil || status != ImportDone {
				t.Fatal(status, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			make(t, s)
			seen := ContentOf(mustGet(t, s, oldID))
			mine := seen
			seen.Body, mine.Body = "그 컴퓨터가 보던 글", "늦은 글"
			c.t = c.t.Add(time.Hour)
			late := changeBy(t, s, func(s *Store) error {
				return asLate(s, &Late{Op: "l-222200000000", Seen: map[string]Basis{oldID: {Content: seen}}, Mine: map[string]Content{oldID: mine}}, c.t, c.t, bodyEdit(oldID, "늦은 글"))
			})
			bodyIs(oldID, "늦은 글")(t, s)
			// 두 글 고르기는 쓴 이를 모르는 글을 받지 않는다.
			choiceRefused(t, s, SplitChoice{Mark: splitOf(t, s, oldID), Memory: oldID, Lost: true, Seen: mustGet(t, s, oldID).Version}, webWho, ErrUntrusted)
			restoresAs(t, s, c, oldID)
			c.t = c.t.Add(time.Minute)
			mustFlip(t, s, false, late)
			bodyIs(oldID, "옛 글")(t, s)
			mustFlip(t, s, true, late)
		})
	}
}
