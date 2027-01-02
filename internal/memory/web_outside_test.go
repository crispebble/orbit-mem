package memory

// 웹의 두 글 고르기, 되돌리기, 다시 적용이 지키는 것: 바깥에서 온 글을 그보다 믿는 기억의 지금 글로 새로 만들지 않는다. 되살리기의
// 것은 restore_web_test.go에 있다.

import (
	"testing"
	"time"
)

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
