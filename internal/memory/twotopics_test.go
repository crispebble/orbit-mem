package memory

// S4-12: 제목이 「A — B」 꼴로 두 주제를 붙인 규칙·결정을 감사 목록에 보인다. 앞뒤가 다른 제품을 말하거나
// 앞뒤에 같은 낱말이 하나도 없으면 두 주장이 한 기억에 붙은 것으로 본다. 같은 주제를 풀어 쓴 꼬리는 보이지 않는다.

import "testing"

func TestTwoTopics_A_B_제목에서_다른_주제를_붙인_규칙과_결정만_보인다(t *testing.T) {
	s := supStore(t)
	save := func(kind, title string) Memory { m, _ := mustSave(t, s, aiLearns(kind, title, title)); return m }
	desk := save(KindDecision, "결제 알림(PaymentNotice)은 앱 카드로 보여 주고 메일에는 요약만 보낸다 — 승인은 항상 담당자 둘")
	prod := save(KindRule, "Folio 문서는 globex Space에 쓴다 — Glyph 부품은 생성기에서 고친다")
	save(KindDecision, "보고서 앱은 Studio와 상관없는 별도 앱 — Studio 호환을 기준으로 삼지 않는다") // 같은 낱말 studio
	save(KindRule, "답은 존댓말로 한다")                                            // 대시 없음
	save(KindLesson, "교훈은 보지 않는다 — 다른 주제 둘")                                // 규칙·결정만
	save(KindRule, "Folio 알림 — 별표")                                         // 뒤가 한 낱말: 꼬리
	got, err := s.TwoTopicTitles([]string{"folio", "glyph", "panel-studio"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	why := map[string]string{}
	for _, g := range got {
		why[g.ID] = g.Why
	}
	if why[desk.ID] != TwoTopicsNoSharedWord || why[prod.ID] != TwoTopicsProducts {
		t.Fatalf("why %+v", why)
	}
	a, err := s.Audit(AuditFilter{Products: []string{"folio", "glyph"}})
	if err != nil || len(a.TwoTopics) != 2 {
		t.Fatalf("audit %+v %v", a.TwoTopics, err)
	}
}
