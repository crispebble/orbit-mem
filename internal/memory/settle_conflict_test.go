package memory

// 사용자 말로 어긋남 쌍을 풀 때(settleConflictsAfterQuote)의 약속: 옛 쪽을 대체하는 것은 같은 자리(범위·주제)일 때뿐이고,
// 사용자가 옛 값을 유지한 쌍의 새 쪽은 스스로 확정하지 않으며, 가려진 옛 값은 사용자 말로 되살아난다.

import (
	"slices"
	"testing"
	"time"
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

// 가려짐 쌍은 가리는 쪽이 실제 현재 값(주제 머리)일 때만 연다: 후보는 확정을 가리지 못한다.
func TestRevert_가리는_쪽이_후보면_가려짐_쌍을_열지_않는다(t *testing.T) {
	s := supStore(t)
	s.Policy.AutoMode = true
	old, _ := mustSave(t, s, userFact("빌드 명령은 make all", "빌드 명령"))
	mustSave(t, s, checkedFact("빌드 명령은 go build", "빌드 명령"))
	cand, _ := mustSave(t, s, SaveInput{Kind: KindFact, Title: "빌드 명령은 task build", Topic: "빌드 명령", Scope: replScope,
		Who: Who{Actor: ActorAI}, Source: Source{Kind: SourceSession, Ref: "s"}, State: StateCurrent})
	if cand.State != StateCurrent {
		t.Fatalf("후보여야 합니다: %+v", cand)
	}
	revertAuto(t, s, old.ID)
	flags, err := s.OpenFlags()
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(flags, func(f Flag) bool { return f.OtherID == old.ID && f.MemoryID == cand.ID }); i >= 0 {
		t.Fatalf("후보가 확정을 가린다며 쌍을 열었습니다: %+v", flags[i])
	}
}

// 알림 floor는 읽기 전에 잡은 시각으로 옮긴다. 시각을 부르는 순간 다른 쪽이 자동 대체를 썼다고 하면(그 쓰기가 시각보다 먼저다),
// 읽기 뒤에 시각을 잡는 구현은 그 줄을 floor 밑으로 묻어 알림이 영영 나오지 않는다.
func TestAutoSupersedesUnnoticed_시각은_읽기_전에_잡는다(t *testing.T) {
	s := supStore(t)
	s.Policy.AutoMode = true
	old, _ := mustSave(t, s, userFact("빌드 명령은 make all", "빌드 명령"))
	base, armed := s.Now, true
	s.Now = func() time.Time {
		if armed {
			armed = false
			mustSave(t, s, checkedFact("빌드 명령은 go build", "빌드 명령")) // 자동 대체 한 줄이 원장에 쓰인다
		}
		return base()
	}
	got, err := s.AutoSupersedesUnnoticed(func(string, string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OldID != old.ID {
		t.Fatalf("알림 %+v: 시각을 부르는 사이에 쓰인 자동 대체가 묻혔습니다", got)
	}
}
