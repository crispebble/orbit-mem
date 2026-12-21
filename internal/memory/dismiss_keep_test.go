package memory

// 자동 모드가 꺼져 있으면 사용자 말로 확정된 사실은 어떤 길로도 스스로 대체되지 않는다: 같은 자리(범위·주제)에 들어온 새
// 후보는 어긋남 표시가 열려 있든, 사람이 닫았든(dismiss = 옛 값 유지), 표시를 쓰지 못했든 스스로 확정해 주제의 현재 값을
// 가져가지 않는다. 새 값으로 바꾸는 것은 사용자 말로 새 쪽을 고를 때뿐이고, 그때 쌍은 한 상태로 닫힌다.

import (
	"testing"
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
	if got.State != StateCurrent || got.SupersededBy != "" {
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
