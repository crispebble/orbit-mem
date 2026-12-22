package memory

// 사용자 말로 어긋남 쌍을 풀 때(settleConflictsAfterQuote)의 약속: 옛 쪽을 대체하는 것은 같은 자리(범위·주제)일 때뿐이고,
// 사용자가 옛 값을 유지한 쌍의 새 쪽은 스스로 확정하지 않으며, 가려진 옛 값은 사용자 말로 되살아난다.

import (
	"testing"
)

const userWords = "그건 내가 정한 거야"

// quoteUpdate adds the user's words to memory id (an edit that carries a quote source).
func quoteUpdate(t *testing.T, s *Store, id string) {
	t.Helper()
	body := "사용자가 확인한 본문"
	if _, err := s.Update(UpdateInput{ID: id, Body: &body, Who: Who{Actor: ActorAI, UserQuote: userWords},
		Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}); err != nil {
		t.Fatal(err)
	}
}

// flagOf reads the (open or closed) conflict mark of a pair.
func flagOf(t *testing.T, s *Store, newID, oldID string) (resolvedAt int64, resolution string, found bool) {
	t.Helper()
	err := s.DB().QueryRow(`SELECT resolved_at, resolution FROM audit_flags WHERE kind=? AND memory_id=? AND other_id=? ORDER BY at DESC, rowid DESC LIMIT 1`,
		FlagConflict, newID, oldID).Scan(&resolvedAt, &resolution)
	return resolvedAt, resolution, err == nil
}

// 다른 자리 쌍은 둘 다 현재 값이라 옛 쪽에 사용자 말이 붙어도 새 쪽을 막지 않는다.
func TestSettle_다른_자리_쌍은_옛_쪽을_풀어도_새_쪽을_막지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "답은 한글 존댓말로", Topic: "말투", Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "답은 한글 존댓말로"}, Who: Who{Actor: ActorAI}})
	cand, _ := mustSave(t, s, SaveInput{Kind: KindFact, Title: "이 프로젝트는 반말로 답한다", Topic: "말투 예외", Scope: replScope,
		ConflictsWith: []string{rule.ID}, Who: Who{Actor: ActorAI}, Source: Source{Kind: SourceSession, Ref: "s"}, State: StateCurrent})
	// 옛 쪽(사용자 말 규칙)에 사용자 말만 붙인다: 주장을 바꾸는 고침은 먼저 묻는다(U-1, confirm_edit_test.go).
	tags := []string{"말투"}
	if _, err := s.Update(UpdateInput{ID: rule.ID, Tags: &tags, Who: Who{Actor: ActorAI, UserQuote: userWords},
		Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}); err != nil {
		t.Fatal(err)
	}
	if at, res, ok := flagOf(t, s, cand.ID, rule.ID); !ok || at == 0 || res != "user_words" {
		t.Fatalf("닫힌 표시 %d %q %v", at, res, ok)
	}
}
