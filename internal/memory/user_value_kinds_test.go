package memory

// 같은 자리의 사용자 말 값과 새 값: 사용자 말로 고르면 새 값이 옛 값의 핵심 자리를 잇고, 다른 자리 쌍은 확정 사유로 닫힌다.

import (
	"testing"
)

// kindPair saves the user's words of kind in the global scope with topic, then an AI candidate of the same kind
// and topic in session a, and closes their conflict as dismissed by the person.
func kindPair(t *testing.T, s *Store, kind, topic string) (old, nw Memory, nin SaveInput) {
	t.Helper()
	old, _ = mustSave(t, s, SaveInput{Kind: kind, Title: "사용자 값 " + topic, Topic: topic, Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "사용자 값 " + topic}, Who: Who{Actor: ActorAI}})
	nin = SaveInput{Kind: kind, Title: "AI 값 " + topic, Topic: topic, Scope: ScopeGlobal, Who: Who{Actor: ActorAI},
		Source: Source{Kind: SourceSession, Ref: "s"}, Session: "a"}
	nw, _ = mustSave(t, s, nin)
	if err := s.ResolveFlag(openConflictID(t, s, nw.ID, old.ID), "dismissed", Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	return old, nw, nin
}

// 어긋남을 닫은 뒤 새 후보의 제목을 사용자 말(quote)로 다시 저장하면 새 쪽이 확정되고 옛 쪽을 대체하며 핵심(pin) 자리를 잇는다.
// 옛 쪽이 사용자 말 규칙이라 AI의 재저장은 먼저 묻고(U-1), 물은 뒤의 확인을 실은 재저장이 그렇게 한다.
func TestUserValue_사용자_말_재저장은_옛_핵심_자리를_새_쪽이_잇는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "커밋 메시지는 영어로", Topic: "커밋 언어", Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "커밋 메시지는 영어로"}, Who: Who{Actor: ActorAI}})
	if _, err := s.Pin(rule.ID, Who{UserQuote: "늘 지켜"}); err != nil {
		t.Fatal(err)
	}
	cin := SaveInput{Kind: KindRule, Title: "커밋 메시지는 한글로", Topic: "커밋 언어", Scope: ScopeGlobal,
		Who: Who{Actor: ActorAI}, Source: Source{Kind: SourceSession, Ref: "s"}}
	cand, _ := mustSave(t, s, cin)
	if err := s.ResolveFlag(openConflictID(t, s, cand.ID, rule.ID), "dismissed", Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	// 같은 제목을 사용자 말로 다시 저장하면 묻지 않고 옛 규칙을 대체한다(명세 · orbit-mem 2판 6절).
	cin.Source = Source{Kind: SourceQuote, Excerpt: "커밋 메시지는 이제 한글로 써"}
	mustSave(t, s, cin)
	if got := stateOf(t, s, rule.ID); got.State != StateStale || got.SupersededBy != cand.ID {
		t.Fatalf("옛 규칙 %+v", got)
	}
	if got := stateOf(t, s, cand.ID); got.State != StateConfirmed || !got.Pinned {
		t.Fatalf("새 규칙 %+v", got)
	}
}

// 다른 자리 쌍의 새 쪽을 사용자 말로 확정하면 표시는 예전처럼 확정 사유로 닫힌다: 다른 자리의 옛 사용자 말이 「사용자가 고른
// 값」(revertedOldTx)으로 바뀌지 않는다.
func TestUserValue_다른_자리_쌍은_사용자_말_확정에서_확정_사유로_닫힌다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "답은 한글 존댓말로", Topic: "말투", Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "답은 한글 존댓말로"}, Who: Who{Actor: ActorAI}})
	cand, _ := mustSave(t, s, SaveInput{Kind: KindFact, Title: "이 프로젝트는 반말로 답한다", Topic: "말투 예외", Scope: replScope,
		ConflictsWith: []string{rule.ID}, Who: Who{Actor: ActorAI}, Source: Source{Kind: SourceSession, Ref: "s"}})
	confirmed := StateConfirmed
	if _, err := s.Update(UpdateInput{ID: cand.ID, State: &confirmed, Action: "confirm",
		Who: Who{Actor: ActorAI, UserQuote: "이 프로젝트는 반말로 해"}}); err != nil {
		t.Fatal(err)
	}
	if at, res, ok := flagOf(t, s, cand.ID, rule.ID); !ok || at == 0 || res != StateConfirmed {
		t.Fatalf("닫힌 표시 %d %q %v", at, res, ok)
	}
	if picked, err := revertedOldTx(s.DB(), rule.ID); err != nil || picked {
		t.Fatalf("다른 자리 옛 규칙이 골라진 값이 됐습니다 %v %v", picked, err)
	}
	if got := stateOf(t, s, rule.ID); got.State != StateConfirmed {
		t.Fatalf("다른 자리 옛 규칙 %+v", got)
	}
}
