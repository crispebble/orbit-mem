package memory

// 어긋남 쌍 풀기(settleConflictsAfterQuote)도 U-1을 지킨다. AI가 같은 주제로 먼저 남긴 후보가 사용자 말 규칙과 어긋남으로
// 표시된 뒤, 사람이 아닌 쓰는 쪽이 그 후보에 사용자 말을 붙이면(같은 제목의 재저장, 사용자 말로 확정·고치기) 쌍 풀기가 옛 규칙을
// 확인 없이 대체하던 길을 막는다: 후보 없이 새 규칙을 저장할 때처럼 묻고 아무것도 쓰지 않으며, 세 조건을 채운 확인만 대체한다.

import (
	"errors"
	"testing"
)

// rulingAndCandidate saves the user's rule and then the AI's candidate of the other claim on the same topic,
// which the save marks as going against the rule (it may not replace the user's words).
func rulingAndCandidate(t *testing.T, s *Store) (rule, cand Memory) {
	t.Helper()
	rule, _ = mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	cand, rep := mustSave(t, s, SaveInput{Kind: KindRule, Title: "답 말투는 존댓말", Body: "모든 답은 존댓말로 쓴다", Topic: "답 말투",
		Source: Source{Kind: SourceSession, Ref: "test:s"}, Who: Who{Actor: ActorAI}, HostSession: confirmSession})
	if cand.State != StateCandidate || len(rep.Conflicts) != 1 || rep.Conflicts[0] != rule.ID {
		t.Fatalf("후보가 어긋남으로 남지 않았다: %+v %+v", cand, rep)
	}
	return rule, cand
}

// unchanged checks that the rule is still the current value and the candidate still a candidate.
func unchanged(t *testing.T, s *Store, rule, cand Memory) {
	t.Helper()
	if got := stateOf(t, s, rule.ID); got.State != StateConfirmed || got.Version != rule.Version {
		t.Fatalf("옛 규칙이 바뀌었다: %+v", got)
	}
	if got := stateOf(t, s, cand.ID); got.State != StateCandidate {
		t.Fatalf("후보가 확정됐다: %+v", got)
	}
}

// replacedBy checks that rule was replaced by cand, which is confirmed, as a replacement the user confirmed.
func replacedBy(t *testing.T, s *Store, rule, cand Memory) {
	t.Helper()
	if got := stateOf(t, s, rule.ID); got.State != StateStale || got.SupersededBy != cand.ID {
		t.Fatalf("옛 규칙: %+v", got)
	}
	if got := stateOf(t, s, cand.ID); got.State != StateConfirmed {
		t.Fatalf("새 규칙: %+v", got)
	}
	if n := len(confirmedLines(t, s, rule.ID)); n != 1 {
		t.Fatalf("원장 줄 %d", n)
	}
	if _, ok, _ := s.ConfirmWaitOf(confirmSession, rule.ID); ok {
		t.Fatal("쓴 대기가 남았다")
	}
}

// 같은 제목의 재저장으로 후보에 사용자 말을 붙이면(검토 재현 E3) 묻고 아무것도 쓰지 않는다. 확인을 실어 다시 저장하면 대체한다.
func TestConfirm_후보에_사용자_말을_붙인_재저장은_옛_규칙을_묻고_대체한다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		rule, cand := rulingAndCandidate(t, s)
		words := userRuling(KindRule, cand.Title, cand.Body, "답 말투")
		m, rep := mustSave(t, s, words)
		if m.ID != "" || len(rep.Asks) != 1 || rep.Asks[0].ID != rule.ID || len(rep.Superseded) != 0 {
			t.Fatalf("묻지 않았다: %+v %+v", m, rep)
		}
		unchanged(t, s, rule, cand)
		w, ok, err := s.ConfirmWaitOf(confirmSession, rule.ID)
		if err != nil || !ok {
			t.Fatalf("대기 %v %v", ok, err)
		}
		words.Replaces, words.Confirm = rule.ID, &ConfirmWords{SaidAt: w.AskedAt + 1}
		m, rep = mustSave(t, s, words)
		if m.ID != cand.ID || len(rep.Asks) != 0 {
			t.Fatalf("확인 뒤: %+v %+v", m, rep)
		}
		replacedBy(t, s, rule, cand)
	})
}

// 사용자 말로 후보를 확정하면(검토 재현 E2, memory_update confirm) 그 말이 이 변경의 확인이 아니어도 옛 규칙을 대체하던 길을 막는다:
// 묻는 오류(ErrConfirmNeeded)로 아무것도 쓰지 않고 대기를 남긴다. 물은 뒤의 사용자 말로 다시 확정하면 대체한다.
func TestConfirm_사용자_말로_후보를_확정해도_옛_규칙은_확인한_뒤에만_바뀐다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		rule, cand := rulingAndCandidate(t, s)
		confirmed := StateConfirmed
		u := UpdateInput{ID: cand.ID, State: &confirmed, Action: "confirm", Who: Who{Actor: ActorAI, UserQuote: "존댓말로 해 줘"}, HostSession: confirmSession}
		_, err := s.Update(u)
		var need *ConfirmNeededError
		if !errors.Is(err, ErrConfirmNeeded) || !errors.As(err, &need) || len(need.Asks) != 1 || need.Asks[0].ID != rule.ID {
			t.Fatalf("묻지 않았다: %v", err)
		}
		unchanged(t, s, rule, cand)
		w, ok, _ := s.ConfirmWaitOf(confirmSession, rule.ID)
		if !ok {
			t.Fatal("대기가 없다")
		}
		// 물은 때보다 앞선 말은 확인이 아니다.
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt}
		if _, err := s.Update(u); !errors.As(err, &need) || need.Asks[0].Refused != ConfirmBeforeAsk {
			t.Fatalf("물기 전 말: %v", err)
		}
		unchanged(t, s, rule, cand)
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
		if _, err := s.Update(u); err != nil {
			t.Fatal(err)
		}
		replacedBy(t, s, rule, cand)
	})
}

// 세션을 모르는 확정은 묻기만 하고 대기를 남기지 않으며 확인을 실어도 대체하지 않는다(no_session).
func TestConfirm_세션을_모르는_후보_확정은_대기_없이_묻는다(t *testing.T) {
	s := supStore(t)
	rule, cand := rulingAndCandidate(t, s)
	confirmed := StateConfirmed
	u := UpdateInput{ID: cand.ID, State: &confirmed, Who: Who{Actor: ActorAI, UserQuote: "존댓말로 해 줘"}, Confirm: &ConfirmWords{SaidAt: 1 << 50}}
	var need *ConfirmNeededError
	if _, err := s.Update(u); !errors.As(err, &need) || need.Asks[0].Refused != ConfirmNoSession {
		t.Fatalf("세션 없음: %v", err)
	}
	if n, _ := s.confirmWaitCount(); n != 0 {
		t.Fatalf("대기 %d", n)
	}
	unchanged(t, s, rule, cand)
}

// U-7: 사람의 확정과 사람 통로(TrustOwner)는 묻지 않고 지금처럼 쌍을 풀어 옛 규칙을 대체한다.
func TestConfirm_사람이_후보를_확정하면_묻지_않고_대체한다(t *testing.T) {
	for name, u := range map[string]UpdateInput{
		"사람":    {Who: Who{Actor: ActorUser, UserQuote: "존댓말로 해 줘"}},
		"사람_통로": {Who: Who{Actor: ActorAI, UserQuote: "존댓말로 해 줘"}, TrustLimit: TrustOwner},
	} {
		s := supStore(t)
		rule, cand := rulingAndCandidate(t, s)
		confirmed := StateConfirmed
		u.ID, u.State = cand.ID, &confirmed
		if _, err := s.Update(u); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := stateOf(t, s, rule.ID); got.State != StateStale || got.SupersededBy != cand.ID {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

// Store.Save는 확인을 청한 저장을 빈 기억과 성공으로 돌려주지 않고 ErrConfirmNeeded로 알린다(빈 id를 성공으로 읽지 않게).
func TestConfirm_Save는_확인을_청하면_오류다(t *testing.T) {
	s := supStore(t)
	mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	_, err := s.Save(userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "답 말투"))
	var need *ConfirmNeededError
	if !errors.Is(err, ErrConfirmNeeded) || !errors.As(err, &need) || len(need.Asks) != 1 {
		t.Fatalf("Save: %v", err)
	}
}
