package memory

// 웹의 되살리기(RestoreSeen)가 지키는 것: 바깥에서 온 글을 더 믿는 기억의 지금 글로 만들지 않는다.

import (
	"errors"
	"fmt"
	"maps"
	"slices"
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
		"누가 썼는지 모르는 밀린 글": {func(t *testing.T, s *Store, c *clock) {
			splitWithin(t, s)
			_, err := s.db.Exec(`DELETE FROM ledger WHERE id='l-222200000000'`)
			must(t, err)
		}, []int{2}},
		"기록이 없는 버전은 그때 붙어 있던 출처로 읽는다": {func(t *testing.T, s *Store, c *clock) {
			seeds(t, s, c, fromWebSave("바깥 글"), saidEdit("내 글"), bodyEdit(oldID, "AI의 글"), noLines)
		}, []int{1}},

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
