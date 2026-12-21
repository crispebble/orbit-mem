package memory

// 자동 모드가 꺼져 있으면 사용자 말로 확정된 사실은 어떤 길로도 스스로 대체되지 않는다: 같은 자리(범위·주제)에 들어온 새
// 후보는 어긋남 표시가 열려 있든, 사람이 닫았든(dismiss = 옛 값 유지), 표시를 쓰지 못했든 스스로 확정해 주제의 현재 값을
// 가져가지 않는다. 새 값으로 바꾸는 것은 사용자 말로 새 쪽을 고를 때뿐이고, 그때 쌍은 한 상태로 닫힌다.

import (
	"testing"
	"time"
)

// openConflictID is the id of the open conflict mark of the pair (newID, oldID).
func openConflictID(t *testing.T, s *Store, newID, oldID string) string {
	t.Helper()
	flags, err := s.OpenFlags()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range flags {
		if f.Kind == FlagConflict && f.MemoryID == newID && f.OtherID == oldID {
			return f.ID
		}
	}
	t.Fatalf("열린 어긋남 표시가 없습니다: %s → %s", newID, oldID)
	return ""
}

// stillCurrent fails unless old is confirmed, not superseded, and the current value of its topic.
func stillCurrent(t *testing.T, s *Store, oldID string) {
	t.Helper()
	got := stateOf(t, s, oldID)
	if got.State != StateConfirmed || got.SupersededBy != "" {
		t.Fatalf("사용자 말 사실이 바뀌었습니다: %+v", got)
	}
	v, err := s.Viewer()
	if err != nil {
		t.Fatal(err)
	}
	if why := v.Of(got).Why; why != WhyCurrent {
		t.Fatalf("사용자 말 사실이 주제의 현재 값이 아닙니다: %s", why)
	}
}

// talkFact is a fact an AI learned in a conversation, in the replacement scope, saved in session.
func talkFact(title, topic, session string) SaveInput {
	return SaveInput{Kind: KindFact, Title: title, Topic: topic, Scope: replScope, Who: Who{Actor: ActorAI},
		Source: Source{Kind: SourceSession, Ref: "s"}, Session: session}
}

// N2: 새 후보를 사용자 말과 함께 확정(memory_update action=confirm + userQuote)하면 쌍이 한 상태로 닫힌다: 옛 쪽은 새 쪽으로
// 대체되고, 새 쪽은 확정되며 옛 쪽의 핵심(pin) 자리를 이어받고, 표시는 사용자 말로 닫힌다. 옛 쪽이 사용자 말 규칙이라 AI의 확정은
// 먼저 묻고(U-1, confirm_settle_test.go), 물은 뒤의 사용자 말로 다시 확정했을 때 그렇게 된다.
func TestDismiss_새_후보를_사용자_말로_확정하면_옛_쪽이_대체되고_핵심_자리가_넘어간다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "커밋 메시지는 영어로", Topic: "커밋 언어", Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "커밋 메시지는 영어로"}, Who: Who{Actor: ActorAI}})
	if _, err := s.Pin(rule.ID, Who{UserQuote: "늘 지켜"}); err != nil {
		t.Fatal(err)
	}
	cand, _ := mustSave(t, s, SaveInput{Kind: KindRule, Title: "커밋 메시지는 한글로", Topic: "커밋 언어", Scope: ScopeGlobal,
		Who: Who{Actor: ActorAI}, Source: Source{Kind: SourceSession, Ref: "s"}})
	if !hasConflictFlag(t, s, cand.ID, rule.ID) {
		t.Fatal("어긋남 표시가 열리지 않았습니다")
	}
	confirmed := StateConfirmed
	u := UpdateInput{ID: cand.ID, State: &confirmed, Action: "confirm",
		Who: Who{Actor: ActorAI, UserQuote: "이제부터 커밋 메시지는 한글로 써"}}
	if _, err := s.Update(u); err != nil { // 묻지 않고 바로 대체한다(명세 · orbit-mem 2판 6절)
		t.Fatal(err)
	}
	if got := stateOf(t, s, rule.ID); got.State != StateStale || got.SupersededBy != cand.ID {
		t.Fatalf("옛 규칙이 대체되지 않았습니다: %+v", got)
	}
	if got := stateOf(t, s, cand.ID); got.State != StateConfirmed || !got.Pinned {
		t.Fatalf("새 규칙이 확정되지 않았거나 핵심을 이어받지 못했습니다: %+v", got)
	}
	if at, res, ok := flagOf(t, s, cand.ID, rule.ID); !ok || at == 0 || res != "user_words" {
		t.Fatalf("닫힌 표시 %d %q %v", at, res, ok)
	}
}

// 어긋남을 닫은(옛 값 유지) 뒤 사용자가 마음을 바꿔 사용자 말로 새 값을 고르면 새 값이 현재 값이 된다: 막는 것은 스스로
// 확정하는 길뿐이다. 고르는 두 길(사용자 말로 확정, 사용자 말로 같은 제목 재저장)을 모두 본다.
func TestDismiss_닫은_뒤에도_사용자_말로_새_값을_고르면_새_값이_현재_값이_된다(t *testing.T) {
	pick := map[string]func(t *testing.T, s *Store, nw Memory){
		"사용자_말로_확정": func(t *testing.T, s *Store, nw Memory) {
			confirmed := StateConfirmed
			if _, err := s.Update(UpdateInput{ID: nw.ID, State: &confirmed, Action: "confirm",
				Who: Who{Actor: ActorAI, UserQuote: "배포는 이제 화요일이야"}}); err != nil {
				t.Fatal(err)
			}
		},
		"사용자_말로_재저장": func(t *testing.T, s *Store, nw Memory) {
			in := talkFact(nw.Title, nw.Topic, "z")
			in.Source = Source{Kind: SourceQuote, Excerpt: "배포는 이제 화요일이야"}
			mustSave(t, s, in)
		},
	}
	for name, choose := range pick {
		t.Run(name, func(t *testing.T) {
			s := supStore(t)
			old, _ := mustSave(t, s, userFact("배포는 금요일에 한다", "배포 요일"))
			nw, _ := mustSave(t, s, talkFact("배포는 화요일에 한다", "배포 요일", "a"))
			if err := s.ResolveFlag(openConflictID(t, s, nw.ID, old.ID), "dismissed", Who{Actor: ActorUser}); err != nil {
				t.Fatal(err)
			}
			choose(t, s, nw)
			if got := stateOf(t, s, old.ID); got.State != StateStale || got.SupersededBy != nw.ID {
				t.Fatalf("옛 사실 %+v", got)
			}
			if got := stateOf(t, s, nw.ID); got.State != StateConfirmed {
				t.Fatalf("새 사실 %+v", got)
			}
			if _, res, ok := flagOf(t, s, nw.ID, old.ID); !ok || res != "user_words" {
				t.Fatalf("닫힌 표시의 사유 %q %v", res, ok)
			}
		})
	}
}

// 자동 모드 켬의 동작은 그대로다: 저장 하나가 켬으로 오면(서버는 저장마다 설정을 다시 읽는다) 저장소 정책이 끔이어도 그 저장의
// 확정 판단은 켬으로 하고, 같은 자리 사용자 말 사실 때문에 막지 않는다.
func TestDismiss_자동_모드_켬으로_온_저장은_불변식에_걸리지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	old, _ := mustSave(t, s, userFact("배포는 금요일에 한다", "배포 요일"))
	nin := talkFact("배포는 화요일에 한다", "배포 요일", "a")
	nin.AutoMode = ptr(true)
	nw, _ := mustSave(t, s, nin)
	if err := s.ResolveFlag(openConflictID(t, s, nw.ID, old.ID), "dismissed", Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	nin.Session = "b"
	if again, _ := mustSave(t, s, nin); again.State != StateConfirmed {
		t.Fatalf("켬으로 온 저장이 저장소 정책(끔)으로 막혔습니다: %s", again.State)
	}
}

// 어긋남을 닫은 뒤 사용자가 사용자 말로 새 후보를 버리면(낡음) 옛 사실은 그대로 현재 값이다: 닫힌 쌍을 마음을 바꾼 것으로 읽는
// 길이 버린 새 쪽으로 옛 쪽을 대체하지 않는다.
func TestDismiss_닫은_뒤_사용자_말로_새_후보를_버리면_옛_사실이_그대로다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userFact("배포는 금요일에 한다", "배포 요일"))
	nw, _ := mustSave(t, s, talkFact("배포는 화요일에 한다", "배포 요일", "a"))
	if err := s.ResolveFlag(openConflictID(t, s, nw.ID, old.ID), "dismissed", Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	stale := StateStale
	if _, err := s.Update(UpdateInput{ID: nw.ID, State: &stale, Action: "stale", Reason: "틀림",
		Who: Who{Actor: ActorAI, UserQuote: "화요일은 틀렸어"}}); err != nil {
		t.Fatal(err)
	}
	if got := stateNow(t, s, nw.ID); got != StateStale {
		t.Fatalf("새 후보 %s", got)
	}
	stillCurrent(t, s, old.ID)
	if _, res, ok := flagOf(t, s, nw.ID, old.ID); !ok || res != resolutionDismissed {
		t.Fatalf("닫힌 표시의 사유가 바뀌었습니다 %q %v", res, ok)
	}
}
