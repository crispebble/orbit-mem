package memory

// 웹의 두 글 고르기, 되돌리기, 다시 적용이 지키는 것: 바깥에서 온 글을 그보다 믿는 기억의 지금 글로 새로 만들지 않는다. 되살리기의
// 것은 restore_web_test.go에 있다.

import (
	"testing"
	"time"
)

func (c *clock) next(t *testing.T, s *Store, run func(*Store) error) string {
	t.Helper()
	c.t = c.t.Add(time.Minute)
	return changeBy(t, s, run)
}

func webText(t *testing.T, s *Store, c *clock, body string) (id, change string) {
	t.Helper()
	in := fromWebSave(body)
	in.Title = "기억 " + body
	change = c.next(t, s, func(s *Store) error { m, err := s.Save(in); id = m.ID; return err })
	return id, change
}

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
