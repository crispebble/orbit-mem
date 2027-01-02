package memory

// 웹의 되살리기(RestoreSeen)가 지키는 둘: 바깥에서 온 글을 더 믿는 기억의 지금 글로 만들지 않고, 옛 버전이 핵심이었다고
// 기억을 상시 핵심에 올리지 않는다.

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// fromWebSave는 바깥 글을 저장하는 것이다.
func fromWebSave(body string) SaveInput {
	in := fact("기억", body, "")
	in.Source = fromWeb
	return in
}

// saidEdit는 사용자의 말을 대고 고치는 것이다.
func saidEdit(body string) func(*Store) error {
	return updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{{Kind: SourceQuote, Excerpt: body}}})
}

// shownOutside는 화면이 되살리기를 두지 않을 버전이다.
func shownOutside(t *testing.T, s *Store, id string) []int {
	t.Helper()
	out, err := s.OutsideVersions(id)
	must(t, err)
	vs, err := s.History(id)
	must(t, err)
	lines, err := s.LedgerAbout(id)
	must(t, err)
	if in, err := s.OutsideVersionsIn(mustGet(t, s, id), vs, lines); err != nil || !maps.Equal(in, out) {
		t.Errorf("읽은 이력으로 가린 것 %v %v, 저장소가 가린 것 %v", in, err, out)
	}
	return slices.Sorted(maps.Keys(out))
}

// restoresAs는 s의 사본에서 기억 id의 지금 아닌 버전을 하나씩 되살려, 거절된 것이 want인지 본다. 거절은 아무것도 바꾸지 않고, 화면이 읽는 것과
// 같다.
func restoresAs(t *testing.T, s *Store, c *clock, id string, want ...int) {
	t.Helper()
	m, shown := mustGet(t, s, id), shownOutside(t, s, id)
	vs, err := s.History(id)
	must(t, err)
	var refused []int
	for _, v := range vs {
		one := copyOf(t, s, c)
		before := dumpOf(t, one, lateTables...)
		got, err := one.RestoreSeen(id, v.Version, m.Version, webWho)
		switch {
		case errors.Is(err, ErrUntrusted):
			refused = append(refused, v.Version)
			sameTables(t, fmt.Sprintf("버전 %d의 거절", v.Version), before, dumpOf(t, one, lateTables...))
		case err != nil:
			t.Errorf("버전 %d: %v", v.Version, err)
		case got.Memory.Body != v.Memory.Body || got.Memory.State != StateCurrent:
			t.Errorf("버전 %d: %+v", v.Version, got.Memory)
		}
		one.Close()
	}
	if !slices.Equal(refused, want) || !slices.Equal(shown, want) {
		t.Errorf("거절한 버전 %v, 화면이 읽은 것 %v, 바라는 것 %v (기억 %s %q)", refused, shown, want, m.Trust, m.Body)
	}
}

func TestRestoreSeen_바깥_글은_그보다_믿는_기억의_지금_글이_되지_않는다(t *testing.T) {
	system := fromWebSave("바깥 글")
	system.Source = Source{Kind: SourceSession, Ref: "cron", Trust: TrustSystem}
	again := fromWebSave("바깥 글")
	again.Source = byWords
	seeds := func(t *testing.T, s *Store, c *clock, in SaveInput, edits ...func(*Store) error) {
		t.Helper()
		seedMemory(t, s, oldID, in)
		for _, edit := range edits {
			c.t = c.t.Add(time.Minute)
			must(t, edit(s))
		}
	}
	undoLast := func(s *Store) error {
		lines, err := s.Ledger(LedgerFilter{Limit: 1})
		if err == nil {
			_, err = s.Revert(lines[0].ID, webWho)
		}
		return err
	}
	backTo := func(version int) func(*Store) error {
		return func(s *Store) error { _, err := s.RestoreVersion(oldID, version, Who{}); return err }
	}
	noLines := func(s *Store) error { _, err := s.db.Exec(`DELETE FROM ledger`); return err }
	for name, k := range map[string]struct {
		make func(t *testing.T, s *Store, c *clock)
		want []int
	}{
		"내가 고친 바깥 글": {func(t *testing.T, s *Store, c *clock) { seeds(t, s, c, fromWebSave("바깥 글"), saidEdit("내 글")) }, []int{1}},
		"AI가 근거를 대고 고친 자동화의 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, system, updateBy(UpdateInput{ID: oldID, Body: textOf("AI의 글"), Sources: []Source{{Kind: SourceWork, Ref: "작업"}}}))
		}, []int{1}},
		"바깥 글을 보고 근거 없이 고친 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), bodyEdit(oldID, "보고 고친 글"), saidEdit("내 글"), bodyEdit(oldID, "내 글을 보고 고친 글"))
		}, []int{1, 2}},
		"터미널에서 되살린 바깥 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), saidEdit("내 글"), backTo(1), saidEdit("내 다음 글"))
		}, []int{1, 3}},
		"앱이 되살리며 낮춘 출처가 붙은 바깥 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), saidEdit("내 글"), func(s *Store) error {
				s.Guarded = true
				defer func() { s.Guarded = false }()
				_, err := s.RestoreVersion(oldID, 1, Who{Actor: ActorAI, Channel: ChannelConversation})
				return err
			}, saidEdit("내 다음 글"))
		}, []int{1, 3}},
		"내 고침을 되돌려 둔 사이에 쓴 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"))
			mine := changeBy(t, s, saidEdit("내 글"))
			mustFlip(t, s, false, mine)
			c.t = c.t.Add(time.Minute)
			theirs := changeBy(t, s, bodyEdit(oldID, "바깥 글을 보고 고친 글"))
			mustFlip(t, s, false, theirs)
			mustFlip(t, s, true, mine)
		}, []int{1, 3, 4, 5}},
		"되돌린 저장의 바깥 글": {func(t *testing.T, s *Store, c *clock) {
			must(t, s.changeBySave(fromWebSave("바깥 글")))
			must(t, undoLast(s))
		}, []int{1, 2}},
		"밀린 바깥 글": {func(t *testing.T, s *Store, c *clock) {
			mark := twoTexts(t, s, c, nil, []Source{byWords})
			giveSource(t, s, mark, fromWeb)
		}, []int{3}},
		"누가 썼는지 모르는 밀린 글, 바깥 출처가 있던 기억": {func(t *testing.T, s *Store, c *clock) {
			splitWithin(t, s)
			_, err := s.db.Exec(`DELETE FROM ledger WHERE id='l-222200000000'`)
			must(t, err)
			must(t, s.AddSource(oldID, fromWeb))
		}, []int{2}},
		"기록이 없는 버전은 그때 붙어 있던 출처로 읽는다": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), saidEdit("내 글"), bodyEdit(oldID, "AI의 글"), noLines)
		}, []int{1}},

		"누가 썼는지 모르는 밀린 글, 바깥 출처가 없던 기억": {func(t *testing.T, s *Store, c *clock) {
			splitWithin(t, s)
			_, err := s.db.Exec(`DELETE FROM ledger WHERE id='l-222200000000'`)
			must(t, err)
		}, nil},
		"두 쪽이 고친 AI의 글": {func(t *testing.T, s *Store, c *clock) { splitWithin(t, s) }, nil},
		"지금도 바깥 글뿐이다": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), bodyEdit(oldID, "보고 고친 글"), bodyEdit(oldID, "다시 고친 글"))
		}, nil},
		"내가 다시 말한 글은 내 글이다": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), func(s *Store) error { _, err := s.Save(again); return err }, saidEdit("내 글"))
		}, nil},
		"바깥에서 다시 말한 AI의 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fact("기억", "AI의 글", ""), bodyEdit(oldID, "바깥 글"), func(s *Store) error { return s.changeBySave(fromWebSave("바깥 글")) }, saidEdit("내 글"))
		}, nil},
		"보통의 AI와 사용자의 글": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fact("기억", "AI의 글", ""), bodyEdit(oldID, "AI가 고친 글"), saidEdit("내 글"), tagEdit(oldID, "태그"), removal(oldID))
		}, nil},
		"출처도 기록도 없는 옛 기억": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fact("기억", "AI의 글", ""), bodyEdit(oldID, "AI가 고친 글"), noLines, func(s *Store) error { _, err := s.db.Exec(`DELETE FROM sources`); return err })
		}, nil},
		"되돌린 내 고침의 글은 내 글이다": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), saidEdit("내 글"), undoLast, saidEdit("내 다음 글"))
		}, []int{1, 3}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			k.make(t, s, c)
			restoresAs(t, s, c, onlyMemory(t, s), k.want...)
		})
	}
}

// webUnder는 바깥 글의 기억 W와, 그것과 어긋난다고 표시된 사용자의 규칙 A다: W의 저장이 A를 대체하려다 거절됐다.
func webUnder(t *testing.T, s *Store, c *clock) (web, rule string) {
	t.Helper()
	mine := fact("내 규칙", "내 글", "주제")
	mine.Source = byWords
	a, err := s.Save(mine)
	must(t, err)
	c.t = c.t.Add(time.Minute)
	in := fromWebSave("바깥 글")
	in.Topic, in.Supersedes = "주제", []string{a.ID}
	w, err := s.Save(in)
	must(t, err)
	if got := mustGet(t, s, a.ID); got.State != StateCurrent {
		t.Fatalf("바깥 글이 대체했다: %+v", got)
	}
	c.t = c.t.Add(time.Minute)
	return w.ID, a.ID
}

// 사용자의 말은 기억을 대체하거나 치우면서도, 태그를 바꾸면서도 그 기억에 붙는다. 그 말은 그 글을 말한 것이 아니다.
func TestRestoreSeen_다른_일을_시킨_사용자의_말은_그_글을_말한_것이_아니다(t *testing.T) {
	quoted := Who{Actor: ActorAI, UserQuote: "내 규칙이 맞다"}
	removed := StateRemoved
	asked := func(s *Store, in UpdateInput) error { in.Who = quoted; _, err := s.Update(in); return err }
	for name, k := range map[string]struct {
		run  func(s *Store, c *clock, web, rule string) error
		want []int
	}{
		"내 규칙을 다시 저장해 대체": {func(s *Store, _ *clock, _, rule string) error {
			again := fact("내 규칙", "내 글", "주제")
			again.Source = byWords
			return s.changeBySave(again)
		}, []int{1, 2}},
		"지목한 대체": {func(s *Store, _ *clock, web, rule string) error {
			_, err := s.SupersedeAs(web, rule, "낡음", quoted)
			return err
		}, []int{1, 2}},
		"원장 줄 밖에서 말을 붙이는 대체": {func(s *Store, _ *clock, web, rule string) error {
			_, err := s.AutoApply(AutoInput{Kind: ProposalSupersede, Title: "낡음", MemoryIDs: []string{web, rule}, Who: quoted})
			return err
		}, []int{1, 2}},
		"치움": {func(s *Store, _ *clock, web, _ string) error { return asked(s, UpdateInput{ID: web, State: &removed}) }, []int{1, 2}},
		"태그": {func(s *Store, _ *clock, web, _ string) error {
			return asked(s, UpdateInput{ID: web, Tags: &[]string{"태그"}})
		}, []int{1, 2}},
		"대체한 뒤 출처 없이 고침": {func(s *Store, _ *clock, web, rule string) error {
			if _, err := s.SupersedeAs(web, rule, "낡음", quoted); err != nil {
				return err
			}
			return bodyEdit(web, "바깥 글을 보고 고친 글")(s)
		}, []int{1, 2, 3}},
		"잇기를 시킨 뒤 출처 없이 고침": {func(s *Store, c *clock, web, rule string) error {
			if _, err := s.AutoApply(AutoInput{Kind: ProposalLink, Title: "함께 읽기", MemoryIDs: []string{web, rule}, Who: quoted}); err != nil {
				return err
			}
			c.t = c.t.Add(time.Second)
			return bodyEdit(web, "바깥 글을 보고 고친 글")(s)
		}, []int{1, 2}},
		"기록이 없던 때에 대체한 뒤 출처 없이 고침": {func(s *Store, _ *clock, web, rule string) error {
			if _, err := s.SupersedeAs(web, rule, "낡음", quoted); err != nil {
				return err
			}
			if err := bodyEdit(web, "바깥 글을 보고 고친 글")(s); err != nil {
				return err
			}
			_, err := s.db.Exec(`DELETE FROM ledger`)
			return err
		}, []int{1, 2, 3}},

		"글을 바꾸며 치움": {func(s *Store, _ *clock, web, _ string) error {
			return asked(s, UpdateInput{ID: web, Body: textOf("내가 바꾼 글"), State: &removed})
		}, []int{1}},
		"그 글을 다시 저장하며 딴 기억을 대체": {func(s *Store, _ *clock, _, rule string) error {
			again := fromWebSave("바깥 글")
			again.Source, again.Supersedes, again.Topic = byWords, []string{rule}, "주제"
			return s.changeBySave(again)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			web, rule := webUnder(t, s, c)
			must(t, k.run(s, c, web, rule))
			c.t = c.t.Add(time.Minute)
			if m := mustGet(t, s, web); m.Trust != TrustOwner {
				t.Fatalf("사용자의 말이 붙지 않았다: %+v", m)
			}
			restoresAs(t, s, c, web, k.want...)
		})
	}
}

// 앱의 고침은 사용자의 말을 AI의 것으로 낮추고, 그 고침을 되돌린 줄은 옛 글을 쓰면서 그 말을 도로 붙인다. 그 말이 다른 일을 시킨 것이면
// 그 글을 말한 것이 아니다.
func TestRestoreSeen_되돌린_줄이_도로_붙인_말은_그_글을_말한_것이_아니다(t *testing.T) {
	s, c := newTestStore(t)
	web, _ := webUnder(t, s, c)
	_, err := s.Update(UpdateInput{ID: web, Tags: &[]string{"태그"}, Who: Who{Actor: ActorAI, UserQuote: "태그를 달아 줘"}})
	must(t, err)
	c.t = c.t.Add(time.Minute)
	s.Guarded = true
	edit := changeBy(t, s, bodyEdit(web, "앱이 고친 글"))
	s.Guarded = false
	c.t = c.t.Add(time.Minute)
	back, err := s.Revert(edit, Who{})
	must(t, err)
	if m := mustGet(t, s, web); m.Body != "바깥 글" || m.Trust != TrustOwner || len(mustLine(t, s, back.ChangeID).Before.SourceIDs) == 0 {
		t.Fatalf("말이 도로 붙지 않았다: %+v", m)
	}
	restoresAs(t, s, c, web, 1, 2, 3, 4)
}

// 대체하며 붙은 사용자의 말은 두 글 고르기와 정리가 읽는 그 글의 출처도 아니다.
func TestSourcesOfText_대체하며_붙은_말은_그_글의_출처가_아니다(t *testing.T) {
	s, c := newTestStore(t)
	web, rule := webUnder(t, s, c)
	_, err := s.SupersedeAs(web, rule, "낡음", Who{Actor: ActorAI, UserQuote: "내 규칙이 맞다"})
	must(t, err)
	for version := 1; version <= 2; version++ {
		if got, err := otherTextTx(s.db, web, version); err != nil || got.UserWords || got.Trust != TrustUntrusted {
			t.Errorf("버전 %d: %+v %v", version, got, err)
		}
	}
}

// 들여온 기억은 원장 줄이 없고, 출처의 때는 보낸 컴퓨터의 시계다.
func TestRestoreSeen_들여온_버전은_함께_들어온_출처로_가린다(t *testing.T) {
	old := fromWeb
	for _, skew := range []time.Duration{-time.Hour, 0, 5 * time.Second, time.Hour} {
		at := func(src Source, now time.Time, later time.Duration) Source {
			src.At = now.Add(skew + later).UnixMilli()
			return src
		}
		for name, k := range map[string]struct {
			state string
			srcs  []Source
			want  []int
		}{
			"바깥 글":             {StateCurrent, []Source{old}, []int{1}},
			"내가 고친 바깥 글":       {StateCurrent, []Source{old, byWords}, nil},
			"내 글":              {StateCurrent, []Source{byWords}, nil},
			"출처가 없는 글":         {StateCurrent, nil, nil},
			"내 말로 대체됐을 수 있는 글": {StateSuperseded, []Source{old, byWords}, []int{1}},
			"대체된 내 글":          {StateSuperseded, []Source{byWords}, nil},
		} {
			t.Run(fmt.Sprintf("%s/%v", name, skew), func(t *testing.T) {
				s, c := newTestStore(t)
				m := Memory{ID: oldID, Kind: KindFact, Scope: ScopeGlobal, State: k.state, Title: "기억", Body: "들여온 글", Version: 1}
				for i, src := range k.srcs {
					m.Sources = append(m.Sources, at(src, c.t, time.Duration(i)*time.Second))
				}
				if status, err := s.Import(m, "시험", false); err != nil || status != ImportDone {
					t.Fatal(status, err)
				}
				c.t = c.t.Add(time.Second)
				must(t, bodyEdit(oldID, "보고 고친 글")(s))
				c.t = c.t.Add(time.Second)
				must(t, saidEdit("내 다음 글")(s))
				want := k.want
				if want != nil { // 바깥 글을 보고 출처 없이 고친 글도 바깥 글이다
					want = []int{1, 2}
				}
				restoresAs(t, s, c, oldID, want...)
			})
		}
	}
}

// 두 글 고르기도 들여온 출처의 때를 믿지 않는다: 바깥 글을 보고 여기서 출처 없이 고친 글은 밀렸을 때 고를 수 없다.
func TestChooseSplit_시계가_빠른_컴퓨터에서_들여온_바깥_글을_보고_고친_글은_고르지_못한다(t *testing.T) {
	s, c := newTestStore(t)
	src := fromWeb
	src.At = c.t.Add(48 * time.Hour).UnixMilli()
	_, err := s.Import(Memory{ID: oldID, Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: "기억", Body: "들여온 글", Version: 1, Sources: []Source{src}}, "시험", false)
	must(t, err)
	w := goOffline(t, s, c, 2)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, lostBody))
	w.pcs[1].writes(h11, "", []string{oldID}, saidEdit(nowBody))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(w.pcs[0].waiting[0])
	c.t = c.t.Add(time.Minute)
	w.mustSend(w.pcs[1].waiting[0])
	choiceRefused(t, s, SplitChoice{Mark: splitOf(t, s, oldID), Memory: oldID, Lost: true, Seen: mustGet(t, s, oldID).Version}, webWho, ErrUntrusted)
}

// 쓰이지 않은 버전이 지닌 출처는 표시보다 앞선다: 표시가 없어도 바깥 글이고, 바깥 글에서 갈라졌어도 내가 말했으면 내 글이다.
func TestRestoreSeen_쓰이지_않은_글은_그_버전이_지닌_출처로_가린다(t *testing.T) {
	t.Run("표시가 없는 바깥 글", func(t *testing.T) {
		s, c := newTestStore(t)
		giveSource(t, s, twoTexts(t, s, c, nil, []Source{byWords}), fromWeb)
		_, err := s.db.Exec(`DELETE FROM audit_flags`)
		must(t, err)
		restoresAs(t, s, c, oldID, 3)
	})
	t.Run("표시도 출처도 없는 글", func(t *testing.T) { // 바깥에서 다시 말한 기억을 보고 쓴 것일 수 있다
		s, c := newTestStore(t)
		twoTexts(t, s, c, nil, []Source{byWords})
		_, err := s.db.Exec(`DELETE FROM audit_flags`)
		must(t, err)
		restoresAs(t, s, c, oldID)
		must(t, s.AddSource(oldID, fromWeb))
		restoresAs(t, s, c, oldID, 3)
	})
	t.Run("바깥 글에서 갈라진 내 글", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fromWebSave("바깥 글"))
		w := goOffline(t, s, c, 2)
		w.pcs[0].writes(h10, "", []string{oldID}, saidEdit("밀린 내 글"))
		w.pcs[1].writes(h11, "", []string{oldID}, saidEdit("내 글"))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(w.pcs[1].waiting[0])
		w.mustSend(w.pcs[0].waiting[0])
		vs, err := s.History(oldID)
		must(t, err)
		if !slices.ContainsFunc(vs, func(v Version) bool { return v.Action == actionSplitLost && v.Memory.Body == "밀린 내 글" }) {
			t.Fatalf("밀린 글이 없다: %+v", vs)
		}
		restoresAs(t, s, c, oldID, 1)
	})
}

// 출처 없이 쓴 글의 등급은 쓸 때의 것이다. 그 버전이 지금 글인 동안 출처가 붙고 떨어진 것은 세지 않는다.
func TestRestoreSeen_글을_쓴_뒤에_되돌리거나_다시_적용한_출처는_그_글의_것이_아니다(t *testing.T) {
	again := fromWebSave("바깥 글")
	again.Source = byWords
	for _, k := range []struct {
		name   string
		undone bool // 내 말을 되돌려 둔 사이에 쓴다
		want   []int
	}{{"내 말이 붙어 있을 때 쓴 글", false, nil}, {"내 말을 되돌려 둔 사이에 쓴 글", true, []int{2}}} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fromWebSave("바깥 글"))
			c.t = c.t.Add(time.Minute)
			words := changeBy(t, s, func(s *Store) error { return s.changeBySave(again) })
			if k.undone {
				mustFlip(t, s, false, words)
			}
			c.t = c.t.Add(time.Minute)
			must(t, bodyEdit(oldID, "보고 고친 글")(s))
			c.t = c.t.Add(time.Minute)
			if k.undone { // 웹의 다시 적용은 이것을 거절한다(BecomesOutside)
				_, err := s.Revert(Standings(headsOf(t, s))[words].Last.ID, Who{})
				must(t, err)
			} else {
				mustFlip(t, s, false, words)
			}
			c.t = c.t.Add(time.Minute)
			must(t, saidEdit("내 글")(s))
			restoresAs(t, s, c, oldID, k.want...)
		})
	}
}

// 표시의 공통 글은 다른 기억의 버전일 수 있다(splitNote.BaseOf): 그 기억의 이력으로 가린다.
func TestRestoreSeen_다른_기억의_바깥_글에서_시작한_밀린_글도_바깥_글이다(t *testing.T) {
	for _, k := range []struct {
		base SaveInput
		want []int
	}{{fact("딴 기억", "AI의 글", ""), nil}, {fromWebSave("바깥 글"), []int{2}}} {
		s, _ := newTestStore(t)
		mark := splitWithin(t, s)
		seedMemory(t, s, bID, k.base)
		for i := range 4 { // 그 버전이 표시를 든 기억에는 없게 한다
			must(t, tagEdit(bID, fmt.Sprint("태그", i))(s))
		}
		_, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.baseOf',?,'$.base',5) WHERE id=?`, bID, mark)
		must(t, err)
		_, err = s.db.Exec(`UPDATE sources SET at=0 WHERE memory_id=?`, bID) // 공통 글이 생길 때 이미 붙어 있었다
		must(t, err)
		if got := shownOutside(t, s, oldID); !slices.Equal(got, k.want) {
			t.Errorf("%s: 막힌 버전 %v, 바라는 것 %v", k.base.Body, got, k.want)
		}
	}
}

func onlyMemory(t *testing.T, s *Store) string {
	t.Helper()
	ms, err := s.List()
	if err != nil || len(ms) != 1 {
		t.Fatal(ms, err)
	}
	return ms[0].ID
}

func (s *Store) changeBySave(in SaveInput) error { _, err := s.Save(in); return err }

// 터미널과 MCP의 되살리기는 사람이나 AI가 그 글을 대고 하는 것이라 이 규칙을 받지 않는다.
func TestRestoreVersion_바깥_글도_전처럼_되살린다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fromWebSave("바깥 글"))
	must(t, saidEdit("내 글")(s))
	if got, err := s.RestoreVersion(oldID, 1, Who{}); err != nil || got.Memory.Body != "바깥 글" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestRevertChanges_바깥_글을_고친_것을_되돌리면_그_고침의_출처도_떨어진다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fromWebSave("바깥 글"))
	change := changeBy(t, s, saidEdit("내 글"))
	for _, redo := range []bool{false, true, false} {
		mustFlip(t, s, redo, change)
		want := map[bool]string{false: "바깥 글 " + TrustUntrusted, true: "내 글 " + TrustOwner}[redo]
		if m := mustGet(t, s, oldID); m.Body+" "+m.Trust != want {
			t.Errorf("redo=%v: %q %s, 바라는 것 %s", redo, m.Body, m.Trust, want)
		}
	}
}

// 웹에서 되살려도 상시 핵심은 되살리기 직전 그대로다: 그 버전이 핵심이었는지는 보지 않는다.
func TestRestoreSeen_상시_핵심은_되살리기_직전_그대로다(t *testing.T) {
	for _, was := range []bool{false, true} {
		for _, now := range []bool{false, true} {
			t.Run(fmt.Sprintf("그 버전 %v/지금 %v", was, now), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("기억", "처음", "주제"))
				if was {
					must(t, pinning(oldID, true)(s))
				}
				version := mustGet(t, s, oldID).Version
				must(t, bodyEdit(oldID, "다음")(s))
				if was != now {
					must(t, pinning(oldID, now)(s))
				}
				before := held(t, s)
				c.t = c.t.Add(time.Minute)
				seen := mustGet(t, s, oldID).Version
				got, err := s.RestoreSeen(oldID, version, seen, webWho)
				if err != nil || got.Memory.Version != seen+1 || got.Pinned != now || got.Memory.Body != "처음" || got.PinReason != "" {
					t.Fatalf("%+v %v", got, err)
				}
				after := held(t, s)
				back := mustFlip(t, s, false, got.ChangeID)
				sameHeldNow(t, "되살리기를 되돌림", before, held(t, s))
				if len(back.PinDropped) > 0 {
					t.Errorf("잃은 핵심 %+v", back.PinDropped)
				}
				mustFlip(t, s, true, got.ChangeID)
				sameHeldNow(t, "다시 적용", after, held(t, s))
			})
		}
	}
}

func TestRestoreSeen_자리가_모자라면_핵심에서_내리고_까닭을_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", strings.Repeat("라", 900), ""))
	must(t, bodyEdit(oldID, "짧은 글")(s))
	must(t, pinning(oldID, true)(s))
	for i := range 3 {
		m, err := s.Save(fact(fmt.Sprintf("채움 %d", i), strings.Repeat("가", 780), ""))
		must(t, err)
		must(t, pinning(m.ID, true)(s))
	}
	before := held(t, s)
	c.t = c.t.Add(time.Minute)
	got, err := s.RestoreSeen(oldID, 1, mustGet(t, s, oldID).Version, webWho)
	if err != nil || got.Pinned || got.PinReason != PinReasonCoreFull {
		t.Fatalf("%v %v %q", err, got.Pinned, got.PinReason)
	}
	if e := mustLine(t, s, got.ChangeID); len(pinDropsOf(e.Notes)) != 1 {
		t.Errorf("원장의 까닭 %v", e.Notes)
	}
	mustFlip(t, s, false, got.ChangeID)
	sameHeldNow(t, "되돌림", before, held(t, s))
}

// 치운 기억은 핵심이 아니다: 그 버전이 핵심이었어도 되살린다고 오르지 않는다. 그 주제의 핵심을 대체하면 저장이 대체할 때처럼 그 자리를
// 잇고, 자리가 모자라면 까닭을 남긴다.
func TestRestoreSeen_치운_기억은_대체한_핵심의_자리만_잇는다(t *testing.T) {
	for _, k := range []struct {
		name              string
		holds, core, full bool // 딴 기억이 그 주제에 있다, 그것이 핵심이다, 되살릴 글은 한도를 넘는다
		drops             int
	}{
		{name: "빈 주제"},
		{name: "핵심이 아닌 기억", holds: true},
		{name: "핵심", holds: true, core: true},
		{name: "핵심인데 한도를 넘는다", holds: true, core: true, full: true, drops: 1},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			body := "처음"
			if k.full {
				body = strings.Repeat("라", 900)
			}
			seedMemory(t, s, oldID, fact("기억", body, "주제"))
			must(t, pinning(oldID, true)(s))
			must(t, removal(oldID)(s))
			holder := ""
			if k.holds {
				c.t = c.t.Add(time.Minute)
				m, err := s.Save(fact("딴 기억", "자리를 얻은 글", "주제"))
				must(t, err)
				holder = m.ID
			}
			if k.core {
				must(t, pinning(holder, true)(s))
			}
			for i := range 3 {
				if k.full {
					m, err := s.Save(fact(fmt.Sprintf("채움 %d", i), strings.Repeat("가", 780), ""))
					must(t, err)
					must(t, pinning(m.ID, true)(s))
				}
			}
			before := held(t, s)
			c.t = c.t.Add(time.Minute)
			got, err := s.RestoreSeen(oldID, 2, mustGet(t, s, oldID).Version, webWho)
			if want := k.core && !k.full; err != nil || got.Pinned != want || got.Memory.State != StateCurrent || got.Memory.Pinned != want {
				t.Fatalf("%+v %v", got, err)
			}
			if k.holds && mustGet(t, s, holder).SupersededBy != oldID {
				t.Errorf("대체되지 않았다: %+v", mustGet(t, s, holder))
			}
			drops := pinDropsOf(mustLine(t, s, got.ChangeID).Notes)
			if len(drops) != k.drops || k.full && drops[0] != (PinDrop{Memory: holder, Heir: oldID, Reason: PinReasonCoreFull}) {
				t.Errorf("원장의 까닭 %+v", drops)
			}
			after := held(t, s)
			mustFlip(t, s, false, got.ChangeID)
			sameHeldNow(t, "되돌림", before, held(t, s))
			mustFlip(t, s, true, got.ChangeID)
			sameHeldNow(t, "다시 적용", after, held(t, s))
		})
	}
}
