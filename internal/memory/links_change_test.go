package memory

// 저장·고침에 딸린 연결은 저장·고침과 같은 변경 하나다(계획 T3이 T6으로 넘긴 것).

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSave_연결은_저장과_같은_변경_하나이고_되돌리면_함께_사라진다(t *testing.T) {
	s := supStore(t)
	peer, _ := mustSave(t, s, aiLearns(KindFact, "릴리스 노트는 Folio", "노트"))
	n := ledgerLines(t, s)
	in := aiLearns(KindFact, "배포는 화요일", "배포")
	in.Who = aiIn("s-1")
	in.Links = []LinkTo{{ID: peer.ID, Note: "같이 본다"}}
	m, rep := mustSave(t, s, in)
	if ledgerLines(t, s) != n+1 || rep.ChangeID == "" {
		t.Fatalf("변경 줄 %d개 늘었다(1이어야 함), id %q", ledgerLines(t, s)-n, rep.ChangeID)
	}
	if e := mustLine(t, s, rep.ChangeID); e.ProposalKind == ChangeLink || len(e.Before.Links) != 1 {
		t.Fatalf("저장 줄이 연결을 담지 않았다 %+v", e)
	}
	if got := mustGet(t, s, m.ID).Links; len(got) != 1 || got[0].Note != "같이 본다" {
		t.Fatalf("연결 %+v", got)
	}
	mustRevert(t, s, rep.ChangeID, aiIn("s-1"))
	if len(mustGet(t, s, peer.ID).Links) != 0 {
		t.Fatal("저장을 되돌려도 연결이 남았다")
	}
}

func TestUpdate_잇고_떼는_일이_고침과_같은_변경_하나이고_연결만_바꿔도_변경_하나다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, aiLearns(KindFact, "배포는 화요일", "배포"))
	b, _ := mustSave(t, s, aiLearns(KindFact, "릴리스 노트는 Folio", "노트"))
	c, _ := mustSave(t, s, aiLearns(KindFact, "승인은 사람이", "승인"))
	n := ledgerLines(t, s)
	body := "배포는 수요일"
	_, rep, err := s.UpdateWith(UpdateInput{ID: a.ID, Body: &body, Who: aiIn("s-2"), Link: []LinkTo{{ID: b.ID}, {ID: c.ID}}})
	if err != nil || ledgerLines(t, s) != n+1 || rep.ChangeID == "" {
		t.Fatalf("고침+연결 %v 줄 +%d", err, ledgerLines(t, s)-n)
	}
	if len(mustGet(t, s, a.ID).Links) != 2 {
		t.Fatal("연결 둘이 안 걸렸다")
	}
	// 연결만 바꾸는 것도 변경 하나: c를 떼고 자기 자신은 건너뛴다.
	n = ledgerLines(t, s)
	id, err := s.Relink(a.ID, []LinkTo{{ID: a.ID}}, []UnlinkOf{{ID: c.ID, Reason: "관련 없음"}}, aiIn("s-2"))
	if err != nil || id == "" || ledgerLines(t, s) != n+1 {
		t.Fatalf("Relink %q %v 줄 +%d", id, err, ledgerLines(t, s)-n)
	}
	ids := []string{}
	for _, l := range mustGet(t, s, a.ID).Links {
		ids = append(ids, l.MemoryID)
	}
	if !slices.Equal(ids, []string{b.ID}) {
		t.Fatalf("남은 연결 %v", ids)
	}
	mustRevert(t, s, id, aiIn("s-2"))
	if len(mustGet(t, s, a.ID).Links) != 2 {
		t.Fatal("떼기 되돌림이 연결을 되살리지 않았다")
	}
	// 바뀐 것이 없으면 줄도 없다.
	n = ledgerLines(t, s)
	if id, err := s.Relink(a.ID, []LinkTo{{ID: b.ID}}, nil, aiIn("s-2")); err != nil || id != "" || ledgerLines(t, s) != n {
		t.Fatalf("이미 이어진 쌍: id %q err %v", id, err)
	}
}

func TestSave_연결_이음이_실패하면_저장도_남지_않는다(t *testing.T) {
	s := supStore(t)
	n, lines := 0, ledgerLines(t, s)
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&n)
	in := aiLearns(KindFact, "배포는 화요일", "배포")
	in.Links = []LinkTo{{ID: "m-없는기억"}}
	if _, _, err := s.SaveWith(in); err == nil {
		t.Fatal("없는 기억에 이은 저장이 성공했다")
	}
	var after int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&after)
	if after != n || ledgerLines(t, s) != lines {
		t.Fatalf("저장이 남았다: 기억 %d→%d, 줄 %d→%d", n, after, lines, ledgerLines(t, s))
	}
}

func TestLink_id가_비면_자기_자신이_아니라_비었다고_말한다(t *testing.T) {
	s, _ := newTestStore(t)
	m, err := s.Save(fact("기억", "본문", ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"잇기":  func() error { _, _, err := s.Link(LinkInput{From: m.ID, Origin: LinkOriginAI}); return err },
		"둘 다": func() error { _, _, err := s.Link(LinkInput{Origin: LinkOriginAI}); return err },
		"저장": func() error {
			in := fact("다른 기억", "본문", "")
			in.Links = []LinkTo{{}}
			_, err := s.Save(in)
			return err
		},
	} {
		if err := run(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "to link is empty") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
