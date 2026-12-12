package memory

// 고치기(Update)와 대체(SupersedeWith)로 사용자 말 규칙·결정의 주장을 바꾸는 길도 대화 확인을 거친다(명세 U-1, 사용자 결정: 확인
// 범위를 memory_update의 본문·제목 고치기와 supersede까지 넓힌다). 사람의 고침, 정규화한 본문이 같은 고침, AI 추정(사용자 말이
// 아닌 기억)의 고침은 묻지 않는다(U-7·U-5). 어긋남 쌍 풀기의 둘째 갈래(옛 쪽에 사용자 말이 붙고 새 쪽이 확정)도 같다.
//
// 확인 문을 돌아가는 길도 닫는다(검토 재현 E7·E8, M1·M3). 사람이 아닌 쓰는 쪽은 사용자 말 규칙·결정의 종류를 바꾸지 못한다(종류를
// 사실로 낮춘 뒤 본문을 고치거나 대체하면 확인 없이 지나가므로). 본문이 있는 규칙의 제목만 다른 뜻으로 바꾸는 고침도 묻는다. 확인으로
// 대체하면 새 기억은 확정이고 옛 기억의 핵심 자리를 잇는다(U-2), 되돌리면 옛 기억이 돌아오고 새 기억은 후보다.

import (
	"errors"
	"testing"
)

// needAsk checks that err asks about exactly id.
func needAsk(t *testing.T, err error, id string) ConfirmAsk {
	t.Helper()
	var need *ConfirmNeededError
	if !errors.Is(err, ErrConfirmNeeded) || !errors.As(err, &need) || len(need.Asks) != 1 || need.Asks[0].ID != id {
		t.Fatalf("%s를 묻지 않았다: %v", id, err)
	}
	return need.Asks[0]
}

func waitOf(t *testing.T, s *Store, id string) ConfirmWait {
	t.Helper()
	w, ok, err := s.ConfirmWaitOf(confirmSession, id)
	if err != nil || !ok {
		t.Fatalf("대기 %s: %v %v", id, ok, err)
	}
	return w
}

// 검토 재현 E1: AI가 사용자 말 규칙의 본문·제목을 다른 주장으로 고치면 묻고 아무것도 바꾸지 않는다. 물기 전 말은 확인이 아니고, 물은
// 뒤의 확인을 실어 다시 고치면 바뀐다.
func TestConfirm_사용자_말_규칙의_주장을_고치면_확인한_뒤에만_고친다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		title, body := "답 말투는 존댓말", "모든 답은 존댓말로 쓴다"
		u := UpdateInput{ID: rule.ID, Title: &title, Body: &body, Who: Who{Actor: ActorAI, UserQuote: "존댓말로 해 줘"}, HostSession: confirmSession}
		_, err := s.Update(u)
		needAsk(t, err, rule.ID)
		if got := stateOf(t, s, rule.ID); got.Body != rule.Body || got.Version != rule.Version {
			t.Fatalf("묻는 고침이 썼다: %+v", got)
		}
		w := waitOf(t, s, rule.ID)
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt}
		if _, err := s.Update(u); needAsk(t, err, rule.ID).Refused != ConfirmBeforeAsk {
			t.Fatalf("물기 전 말: %v", err)
		}
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
		if _, err := s.Update(u); err != nil {
			t.Fatal(err)
		}
		if got := stateOf(t, s, rule.ID); got.Body != body || got.Title != title || got.State != StateConfirmed {
			t.Fatalf("확인 뒤: %+v", got)
		}
		if _, ok, _ := s.ConfirmWaitOf(confirmSession, rule.ID); ok {
			t.Fatal("쓴 대기가 남았다")
		}
	})
}

// U-7·U-5: 같은 주장(정규화한 본문이 같음)의 고침, 사람·사람 통로의 고침, AI 추정의 고침은 묻지 않는다.
func TestConfirm_같은_주장_사람_AI_추정의_고침은_묻지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	same := "모든 답은  반말로 쓴다."
	if _, err := s.Update(UpdateInput{ID: rule.ID, Body: &same, Who: Who{Actor: ActorAI, UserQuote: "반말로 해"}, HostSession: confirmSession}); err != nil {
		t.Fatalf("같은 주장: %v", err)
	}
	for name, u := range map[string]UpdateInput{
		"사람":    {Who: Who{Actor: ActorUser}},
		"사람_통로": {Who: Who{Actor: ActorAI, UserQuote: "존댓말로 해 줘"}, TrustLimit: TrustOwner},
	} {
		s := supStore(t)
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		body := "모든 답은 존댓말로 쓴다"
		u.ID, u.Body = rule.ID, &body
		if _, err := s.Update(u); err != nil || stateOf(t, s, rule.ID).Body != body {
			t.Fatalf("%s: %v", name, err)
		}
	}
	guess, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "커밋은 작게", Body: "커밋은 작게 나눈다", Topic: "커밋 크기",
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: Who{Actor: ActorAI}, HostSession: confirmSession})
	body := "커밋은 한 주제로 나눈다"
	if _, err := s.Update(UpdateInput{ID: guess.ID, Body: &body, Who: Who{Actor: ActorAI, UserQuote: "커밋은 주제별로"},
		Sources: []Source{{Kind: SourceQuote, Excerpt: "커밋은 주제별로"}}, HostSession: confirmSession}); err != nil {
		t.Fatalf("AI 추정의 고침: %v", err)
	}
}

// 검토 재현 E5: AI가 사용자 말 규칙을 다른 기억으로 대체(supersede)하면 묻고, 물은 뒤의 확인이면 대체해 원장에 남긴다. 사람과 AI
// 추정의 대체는 묻지 않는다.
func TestConfirm_사용자_말_규칙을_supersede로_바꾸면_확인한_뒤에만_바뀐다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		nw, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "답은 존댓말", Body: "모든 답은 존댓말로 쓴다", Topic: "답 존댓말",
			Source: Source{Kind: SourceSession, Ref: "s"}, Who: Who{Actor: ActorAI}})
		in := SupersedeInput{OldID: rule.ID, NewID: nw.ID, Reason: "사용자가 바꿈", Who: Who{Actor: ActorAI, UserQuote: "존댓말로 해 줘"}, HostSession: confirmSession}
		_, err := s.SupersedeWith(in)
		needAsk(t, err, rule.ID)
		if got := stateOf(t, s, rule.ID); got.State != StateConfirmed {
			t.Fatalf("묻는 대체가 썼다: %+v", got)
		}
		w := waitOf(t, s, rule.ID)
		in.Confirm = &ConfirmWords{SaidAt: w.AskedAt}
		if _, err := s.SupersedeWith(in); needAsk(t, err, rule.ID).Refused != ConfirmBeforeAsk {
			t.Fatalf("물기 전 말: %v", err)
		}
		in.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
		if _, err := s.SupersedeWith(in); err != nil {
			t.Fatal(err)
		}
		if got := stateOf(t, s, rule.ID); got.State != StateStale || got.SupersededBy != nw.ID {
			t.Fatalf("확인 뒤: %+v", got)
		}
		if n := len(confirmedLines(t, s, rule.ID)); n != 1 {
			t.Fatalf("원장 줄 %d", n)
		}
	})
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	guess, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "커밋은 작게", Body: "커밋은 작게 나눈다", Topic: "커밋 크기",
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: Who{Actor: ActorAI}})
	if _, err := s.SupersedeWith(SupersedeInput{OldID: guess.ID, NewID: rule.ID, Who: Who{Actor: ActorAI}}); err != nil {
		t.Fatalf("AI 추정의 대체: %v", err)
	}
	if _, err := s.SupersedeWith(SupersedeInput{OldID: rule.ID, NewID: guess.ID, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatalf("사람의 대체: %v", err)
	}
}

// 쌍 풀기 둘째 갈래(검토 M1): 되돌린 뒤 가려진 옛 쪽의 모양 — 옛 사용자 말 규칙과, 그것을 가리는 확정된 사용자 말 규칙이 같은 자리에
// 열린 어긋남 쌍으로 있다. 옛 쪽에 사용자 말을 붙이면 새 쪽을 낡게 하는 대신 먼저 묻고, 물은 뒤의 확인이면 새 쪽이 낡는다.
func TestConfirm_가려진_옛_규칙에_사용자_말을_붙여도_새_규칙은_확인한_뒤에만_낡는다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	masking, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "다른 주제"))
	if _, err := s.DB().Exec(`UPDATE memories SET topic=? WHERE id=?`, old.Topic, masking.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO audit_flags(id, kind, memory_id, other_id, note, actor, at) VALUES('f-mask', ?, ?, ?, '되돌린 자동 대체', 'ai', ?)`,
		FlagConflict, masking.ID, old.ID, s.nowMs()); err != nil {
		t.Fatal(err)
	}
	tags := []string{"말투"}
	u := UpdateInput{ID: old.ID, Tags: &tags, Who: Who{Actor: ActorAI, UserQuote: "반말이 맞아"}, HostSession: confirmSession}
	_, err := s.Update(u)
	needAsk(t, err, masking.ID)
	if got := stateOf(t, s, masking.ID); got.State != StateConfirmed {
		t.Fatalf("가리던 규칙이 바뀌었다: %+v", got)
	}
	if got := stateOf(t, s, old.ID); got.Version != old.Version {
		t.Fatalf("옛 규칙이 고쳐졌다: %+v", got)
	}
	u.Confirm = &ConfirmWords{SaidAt: waitOf(t, s, masking.ID).AskedAt + 1}
	if _, err := s.Update(u); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, masking.ID); got.State != StateStale || got.SupersededBy != old.ID {
		t.Fatalf("확인 뒤 가리던 규칙: %+v", got)
	}
}

// 검토 M2: 사용자 말 없는 고침(AI의 단순 편집)은 어긋남 쌍을 풀지 않으므로 묻지 않는다.
func TestConfirm_사용자_말_없는_후보_고침은_묻지_않는다(t *testing.T) {
	s := supStore(t)
	rule, cand := rulingAndCandidate(t, s)
	body := "모든 답은 존댓말로 정중하게 쓴다"
	if _, err := s.Update(UpdateInput{ID: cand.ID, Body: &body, Who: Who{Actor: ActorAI}, HostSession: confirmSession}); err != nil {
		t.Fatalf("묻거나 막았다: %v", err)
	}
	if n, _ := s.confirmWaitCount(); n != 0 {
		t.Fatalf("대기 %d", n)
	}
	unchanged(t, s, rule, cand)
}

// 검토 L2: 확인으로 대체한 쪽이 새 쪽으로 걸린 다른 어긋남 표시도 낡음으로 닫힌다(closeFlagsOf: 저장의 대체와 같다). 가려진 옛
// 규칙의 모양에서, 가리던 규칙에 다른 기억과의 표시가 하나 더 열려 있다.
func TestConfirm_확인으로_대체한_쪽의_다른_표시도_닫힌다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	masking, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "다른 주제"))
	third, _ := mustSave(t, s, userRuling(KindRule, "답은 짧게", "답은 세 줄 안으로 쓴다", "답 길이"))
	if _, err := s.DB().Exec(`UPDATE memories SET topic=? WHERE id=?`, old.Topic, masking.ID); err != nil {
		t.Fatal(err)
	}
	for id, other := range map[string]string{"f-mask": old.ID, "f-other": third.ID} {
		if _, err := s.DB().Exec(`INSERT INTO audit_flags(id, kind, memory_id, other_id, note, actor, at) VALUES(?, ?, ?, ?, '', 'ai', ?)`,
			id, FlagConflict, masking.ID, other, s.nowMs()); err != nil {
			t.Fatal(err)
		}
	}
	tags := []string{"말투"}
	u := UpdateInput{ID: old.ID, Tags: &tags, Who: Who{Actor: ActorAI, UserQuote: "반말이 맞아"}, HostSession: confirmSession}
	_, err := s.Update(u)
	needAsk(t, err, masking.ID)
	u.Confirm = &ConfirmWords{SaidAt: waitOf(t, s, masking.ID).AskedAt + 1}
	if _, err := s.Update(u); err != nil {
		t.Fatal(err)
	}
	if at, res, ok := flagOf(t, s, masking.ID, third.ID); !ok || at == 0 || res != StateStale {
		t.Fatalf("대체한 쪽의 다른 표시: %d %q %v", at, res, ok)
	}
	if _, res, _ := flagOf(t, s, masking.ID, old.ID); res != "user_words" {
		t.Fatalf("확인한 쌍의 사유 %q", res)
	}
}

// 검토 재현 E7: 종류를 사실로 낮추는 고침은 거절한다. 다른 칸과 함께 보내도 아무것도 바뀌지 않는다. 사람과 AI 추정은 지금처럼 바꾼다.
func TestConfirm_AI는_사용자_말_규칙의_종류를_바꾸지_못한다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	fact := KindFact
	words := Who{Actor: ActorAI, UserQuote: "아무 말"}
	if _, err := s.Update(UpdateInput{ID: rule.ID, Kind: &fact, Who: words, HostSession: confirmSession}); !errors.Is(err, ErrRulingKind) {
		t.Fatalf("종류만: %v", err)
	}
	body, title := "모든 답은 존댓말로 쓴다", "답 말투는 존댓말"
	if _, err := s.Update(UpdateInput{ID: rule.ID, Kind: &fact, Title: &title, Body: &body, Who: words, HostSession: confirmSession}); !errors.Is(err, ErrRulingKind) {
		t.Fatalf("종류와 본문·제목: %v", err)
	}
	if got := stateOf(t, s, rule.ID); got.Kind != KindRule || got.Version != rule.Version || got.Body != rule.Body {
		t.Fatalf("규칙이 바뀌었다: %+v", got)
	}
	if n, _ := s.confirmWaitCount(); n != 0 {
		t.Fatalf("대기 %d", n)
	}
	for name, u := range map[string]UpdateInput{"사람": {Who: Who{Actor: ActorUser}}, "사람_통로": {Who: words, TrustLimit: TrustOwner}} {
		s := supStore(t)
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		u.ID, u.Kind = rule.ID, &fact
		if got, err := s.Update(u); err != nil || got.Kind != KindFact {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	guess, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "커밋은 작게", Body: "커밋은 작게 나눈다", Topic: "커밋 크기",
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: Who{Actor: ActorAI}})
	lesson := KindLesson
	if got, err := s.Update(UpdateInput{ID: guess.ID, Kind: &lesson, Who: Who{Actor: ActorAI}}); err != nil || got.Kind != KindLesson {
		t.Fatalf("AI 추정의 종류: %+v %v", got, err)
	}
}

// 검토 재현 E8: 종류를 낮추지 못하므로 그 뒤의 supersede도 확인 문을 지난다.
func TestConfirm_종류를_낮춰_supersede를_돌아가지_못한다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	nw, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "답은 존댓말", Body: "모든 답은 존댓말로 쓴다", Topic: "답 존댓말",
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: Who{Actor: ActorAI}})
	words := Who{Actor: ActorAI, UserQuote: "아무 말"}
	fact := KindFact
	if _, err := s.Update(UpdateInput{ID: rule.ID, Kind: &fact, Who: words, HostSession: confirmSession}); !errors.Is(err, ErrRulingKind) {
		t.Fatalf("종류: %v", err)
	}
	_, err := s.SupersedeWith(SupersedeInput{OldID: rule.ID, NewID: nw.ID, Who: words, HostSession: confirmSession})
	needAsk(t, err, rule.ID)
	if got := stateOf(t, s, rule.ID); got.State != StateConfirmed {
		t.Fatalf("규칙이 낡았다: %+v", got)
	}
}

// 검토 M1: 본문이 있는 사용자 말 규칙의 제목만 다른 뜻으로 바꾸어도 묻는다(본문과 제목이 어긋나지 않게). 정규화한 제목이 같은
// 고침(띄어쓰기·끝 문장부호)은 묻지 않는다.
func TestConfirm_사용자_말_규칙의_제목만_바꿔도_묻는다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		same := "답 말투는  반말."
		if _, err := s.Update(UpdateInput{ID: rule.ID, Title: &same, Who: Who{Actor: ActorAI, UserQuote: "반말로"}, HostSession: confirmSession}); err != nil {
			t.Fatalf("같은 제목: %v", err)
		}
		title := "답 말투는 존댓말"
		u := UpdateInput{ID: rule.ID, Title: &title, Who: Who{Actor: ActorAI, UserQuote: "존댓말로"}, HostSession: confirmSession}
		_, err := s.Update(u)
		needAsk(t, err, rule.ID)
		if got := stateOf(t, s, rule.ID); got.Title != same {
			t.Fatalf("묻는 고침이 썼다: %+v", got)
		}
		// 다른 제목으로 청한 확인은 이 제목의 확인이 아니다.
		other := "답 말투는 섞어서"
		u2 := u
		u2.Title, u2.Confirm = &other, &ConfirmWords{SaidAt: waitOf(t, s, rule.ID).AskedAt + 1}
		if _, err := s.Update(u2); needAsk(t, err, rule.ID).Refused != ConfirmOtherBody {
			t.Fatalf("다른 제목의 확인: %v", err)
		}
		// 그 고침이 대기를 다른 제목으로 바꿨으니 이 제목으로 다시 묻고, 그 뒤의 답으로 고친다.
		_, err = s.Update(u)
		needAsk(t, err, rule.ID)
		u.Confirm = &ConfirmWords{SaidAt: waitOf(t, s, rule.ID).AskedAt + 1}
		if _, err := s.Update(u); err != nil {
			t.Fatal(err)
		}
		if got := stateOf(t, s, rule.ID); got.Title != title {
			t.Fatalf("확인 뒤: %+v", got)
		}
	})
}

// 검토 M3(U-2): 확인으로 대체하면 후보였던 새 기억은 확정되고 옛 기억의 핵심 자리를 잇는다. 원장에서 되돌리면 옛 기억이 돌아오고
// 새 기억은 후보다. 이미 확정된 새 기억은 그대로다.
func TestConfirm_확인으로_supersede하면_새_기억이_확정되고_되돌릴_수_있다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	if _, err := s.Pin(rule.ID, Who{UserQuote: "늘 지켜"}); err != nil {
		t.Fatal(err)
	}
	nw, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "답은 존댓말", Body: "모든 답은 존댓말로 쓴다", Topic: "답 존댓말",
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: Who{Actor: ActorAI}})
	in := SupersedeInput{OldID: rule.ID, NewID: nw.ID, Who: Who{Actor: ActorAI, UserQuote: "존댓말로"}, HostSession: confirmSession}
	_, err := s.SupersedeWith(in)
	needAsk(t, err, rule.ID)
	in.Confirm = &ConfirmWords{SaidAt: waitOf(t, s, rule.ID).AskedAt + 1}
	if _, err := s.SupersedeWith(in); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, nw.ID); got.State != StateConfirmed || !got.Pinned {
		t.Fatalf("새 기억이 확정·핵심 승계되지 않았다: %+v", got)
	}
	lines := confirmedLines(t, s, rule.ID)
	if len(lines) != 1 {
		t.Fatalf("원장 %d줄", len(lines))
	}
	if _, err := s.RevertChange(lines[0].ID, Who{}, "잘못 확인함"); err != nil {
		t.Fatal(err)
	}
	if stateOf(t, s, rule.ID).State != StateConfirmed || stateOf(t, s, nw.ID).State != StateCandidate {
		t.Fatalf("되돌림: old %s new %s", stateOf(t, s, rule.ID).State, stateOf(t, s, nw.ID).State)
	}

	// 이미 확정된 새 기억은 그대로 확정이다(버전만 대체로 바뀌지 않는다).
	s = supStore(t)
	rule, _ = mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	done, _ := mustSave(t, s, userRuling(KindRule, "답은 존댓말", "모든 답은 존댓말로 쓴다", "답 존댓말"))
	in = SupersedeInput{OldID: rule.ID, NewID: done.ID, Who: Who{Actor: ActorAI, UserQuote: "존댓말로"}, HostSession: confirmSession}
	_, err = s.SupersedeWith(in)
	needAsk(t, err, rule.ID)
	in.Confirm = &ConfirmWords{SaidAt: waitOf(t, s, rule.ID).AskedAt + 1}
	if _, err := s.SupersedeWith(in); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, done.ID); got.State != StateConfirmed || got.Version != done.Version {
		t.Fatalf("확정된 새 기억: %+v", got)
	}
}
