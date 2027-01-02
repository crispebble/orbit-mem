package memory

// 웹에서 쓸 수 있는 일은 되돌리기(판 복원 포함)와 두 글 고르기뿐이다. 화면을 잘못 만들어도 저장소가 막는다.

import (
	"errors"
	"testing"
)

var webWho = Who{Actor: ActorUser, Connection: WebConnection("u-1")}

// Who를 받는 쓰기는 웹에서 모두 거절되고 DB의 어느 줄도 바뀌지 않는다.
func TestPolicy_웹에서는_저장소의_쓰기가_모두_거절되고_아무것도_바뀌지_않는다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, aiLearns(KindRule, "답은 짧게 쓴다", "답 길이"))
	b, _ := mustSave(t, s, aiLearns(KindRule, "답은 표로 쓴다", "답 꼴"))
	c, _ := mustSave(t, s, aiLearns(KindFact, "빌드는 make", "빌드"))
	pinned, _ := mustSave(t, s, userSays(KindRule, "커밋은 나눠서 한다", "커밋"))
	if _, err := s.Pin(pinned.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Link(LinkInput{From: a.ID, To: b.ID, Origin: LinkOriginAI}); err != nil {
		t.Fatal(err)
	}
	flag, err := s.FlagConflict(a.ID, b.ID, "어긋남", Who{})
	if err != nil {
		t.Fatal(err)
	}
	body, removed := "답은 길게 쓴다", StateRemoved
	add := aiLearns(KindFact, "웹에서 새로 만든다", "새")
	add.Who = webWho
	over := aiLearns(KindFact, "빌드는 go build", "빌드 도구")
	over.Who, over.Supersedes = webWho, []string{c.ID}
	before := allRows(t, s)
	for _, w := range []struct {
		name string
		do   func() error
	}{
		{"Save", func() error { _, err := s.Save(add); return err }},
		{"Save supersedes", func() error { _, err := s.Save(over); return err }},
		{"Update", func() error { _, err := s.Update(UpdateInput{ID: a.ID, Body: &body, Who: webWho}); return err }},
		{"Update 치우기", func() error { _, err := s.Update(UpdateInput{ID: a.ID, State: &removed, Who: webWho}); return err }},
		{"Update 잇기", func() error {
			_, err := s.Update(UpdateInput{ID: a.ID, Link: []LinkTo{{ID: c.ID}}, Who: webWho})
			return err
		}},
		{"SupersedeAs", func() error { _, err := s.SupersedeAs(a.ID, b.ID, "웹", webWho); return err }},
		{"Forget", func() error { _, err := s.Forget(ForgetInput{IDs: []string{a.ID}, Who: webWho}); return err }},
		{"Forget 사용자 말", func() error {
			who := webWho
			who.UserQuote = "지워"
			_, err := s.Forget(ForgetInput{IDs: []string{a.ID}, Who: who})
			return err
		}},
		{"Pin", func() error { _, err := s.Pin(a.ID, webWho); return err }},
		{"Unpin", func() error { _, err := s.Unpin(pinned.ID, webWho); return err }},
		{"SetPin 이미 그런 것", func() error { _, _, err := s.SetPin(a.ID, false, webWho); return err }},
		{"Link", func() error {
			_, _, err := s.Link(LinkInput{From: a.ID, To: c.ID, Origin: LinkOriginAI, Who: webWho})
			return err
		}},
		{"LinkSaved", func() error { return s.LinkSaved(a.ID, []LinkTo{{ID: c.ID}}, webWho) }},
		{"Unlink", func() error { _, err := s.Unlink(a.ID, b.ID, LinkOriginUser, "웹", webWho); return err }},
		{"Unlink 없는 연결", func() error { _, err := s.Unlink(a.ID, c.ID, LinkOriginUser, "웹", webWho); return err }},
		{"Relink", func() error { _, err := s.Relink(a.ID, []LinkTo{{ID: c.ID}}, nil, webWho); return err }},
		{"Reviewed", func() error { _, err := s.Reviewed(a.ID, webWho); return err }},
		{"ReviewedWith", func() error { _, _, err := s.ReviewedWith(a.ID, 30, webWho); return err }},
		{"FlagConflict", func() error { _, err := s.FlagConflict(c.ID, b.ID, "웹", webWho); return err }},
		{"ResolveFlag", func() error { return s.ResolveFlag(flag.ID, "dismissed", webWho) }},
		{"Acknowledge", func() error { return s.Acknowledge("correction:답", webWho) }},
	} {
		if err := w.do(); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: err %v, want ErrNotAllowed", w.name, err)
		}
		sameTables(t, w.name, before, allRows(t, s))
	}
}

// 웹의 되돌리기와 판 복원은 되고, 그 줄에는 웹 통로와 웹 연결이 남는다.
func TestPolicy_웹에서_되돌리기와_판_복원은_되고_원장에_웹이_남는다(t *testing.T) {
	s := supStore(t)
	m, rep := mustSave(t, s, aiLearns(KindFact, "문서는 Folio에 둔다", "문서"))
	body := "문서는 Folio 개인 Space에 둔다"
	_, up, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &body, Who: Who{}})
	if err != nil {
		t.Fatal(err)
	}
	line := func(id string) {
		t.Helper()
		if e := mustLine(t, s, id); e.Channel != ChannelWeb || e.Connection != "web:u-1" {
			t.Errorf("줄 통로 %q 연결 %q", e.Channel, e.Connection)
		}
	}
	line(mustRevert(t, s, up.ChangeID, webWho).ChangeID)
	restored, err := s.RestoreVersion(m.ID, 2, webWho)
	if err != nil {
		t.Fatal(err)
	}
	line(restored.ChangeID)
	if got := mustGet(t, s, m.ID).Body; got != body {
		t.Errorf("복원한 글 %q", got)
	}
	if _, err := s.RevertSession("s-none", webWho); !errors.Is(err, ErrNothingToRevert) {
		t.Errorf("세션 되돌리기는 통로를 통과해야 한다: %v", err)
	}
	// 웹의 변경은 다른 세션에 알리지 않는다.
	if tellableChange(mustLine(t, s, restored.ChangeID)) || !tellableChange(mustLine(t, s, rep.ChangeID)) {
		t.Error("웹의 변경을 알린다")
	}
}

// 두 글 고르기의 고침은 op로 표를 본다: 웹은 고치기는 못 해도 고르기는 한다.
func TestPolicy_웹은_고르기의_고침만_한다(t *testing.T) {
	if _, _, err := (UpdateInput{Who: webWho}).permitted(); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("웹의 고침: %v", err)
	}
	if _, _, err := (UpdateInput{Who: webWho, op: OpChoose}).permitted(); err != nil {
		t.Errorf("웹의 고르기: %v", err)
	}
	if _, _, err := (UpdateInput{op: OpChoose}).permitted(); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("터미널의 고르기: %v", err)
	}
}
