package memory

// 어긋남 표시의 저장 쪽(명세 C-5·C-6·C-2): 열린 어긋남 쌍을 옛 기억 기준으로 한 번에 묶어 읽고, 사용자 말이 어느 쪽이든 닿으면
// 쌍이 풀리고, 자동 대체는 알린 뒤 다시 나오지 않는다.

import (
	"slices"
	"testing"
)

// conflictPair makes an old user fact and a new fact from an untrusted source (a web page) that names it in
// supersedes: the write policy does not let it replace a trusted memory (writePolicy), so the two stay as a
// conflict mark — the only way a save still leaves one. A trusted save of the same place replaces the old value
// instead (최신이 이긴다, seat.go).
func conflictPair(t *testing.T, s *Store, topic string) (old, nw Memory) {
	t.Helper()
	old, _ = mustSave(t, s, userFact("배포는 금요일에 한다 "+topic, topic))
	nw, rep := mustSave(t, s, SaveInput{Kind: KindFact, Title: "배포는 화요일에 한다 " + topic, Topic: topic, Scope: replScope,
		Who: Who{Actor: ActorAI}, Source: Source{Kind: SourceSession, Ref: "s", Trust: TrustUntrusted}, Supersedes: []string{old.ID}})
	if !slices.Contains(rep.Conflicts, old.ID) || !hasConflictFlag(t, s, nw.ID, old.ID) {
		t.Fatalf("어긋남이 남지 않았습니다: %+v", rep)
	}
	return old, nw
}

func TestOpenConflictsOf_옛_기억_기준으로_새_쪽을_한_번에_묶어_준다(t *testing.T) {
	s := supStore(t)
	old1, new1 := conflictPair(t, s, "배포 요일")
	old2, new2 := conflictPair(t, s, "점검 요일")
	other, _ := mustSave(t, s, userFact("무관한 사실", "무관"))
	got, err := s.OpenConflictsOf([]string{old1.ID, old2.ID, other.ID, "m-없음"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.Equal(got[old1.ID], []string{new1.ID}) || !slices.Equal(got[old2.ID], []string{new2.ID}) {
		t.Fatalf("got %v", got)
	}
	if got, _ := s.OpenConflictsOf(nil); len(got) != 0 {
		t.Fatalf("빈 입력에 %v", got)
	}
	all, err := s.OpenConflicts()
	if err != nil || len(all) != 2 {
		t.Fatalf("전체 %v %v", all, err)
	}
}

func TestOpenConflictsOf_새_쪽이_더_이상_살아_있지_않으면_빠진다(t *testing.T) {
	s := supStore(t)
	old, nw := conflictPair(t, s, "배포 요일")
	if _, err := s.SetState(nw.ID, StateRemoved, "거절"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.OpenConflictsOf([]string{old.ID}); len(got) != 0 {
		t.Fatalf("거절한 새 쪽이 남았습니다: %v", got)
	}
}

func TestViewer_WithConflicts는_현재_값의_Conflicts만_채우고_DB를_더_읽지_않는다(t *testing.T) {
	s := supStore(t)
	old, nw := conflictPair(t, s, "배포 요일")
	vw, err := s.Viewer()
	if err != nil {
		t.Fatal(err)
	}
	if v := vw.Of(old); len(v.Conflicts) != 0 {
		t.Fatalf("WithConflicts 전에는 채우지 않는다: %v", v.Conflicts)
	}
	vw, err = vw.WithConflicts([]string{old.ID, nw.ID})
	if err != nil {
		t.Fatal(err)
	}
	if v := vw.Of(old); !slices.Equal(v.Conflicts, []string{nw.ID}) || !v.Current() {
		t.Fatalf("old %+v", v)
	}
	if v := vw.Of(nw); len(v.Conflicts) != 0 {
		t.Fatalf("새 쪽에는 붙지 않는다: %+v", v)
	}
}

const otherScope = "project:github.com/o/other"

// autoReplace saves nw, which takes old's topic seat, and keeps the replacement as an automatic change the way the
// auto mode of before 2판 did: an auto supersede proposal naming the new memory and its ledger line holding old as
// it was. Saves no longer write such lines, but a database keeps them and they are still reverted, so they are
// tested on lines made this way.
func autoReplace(t *testing.T, s *Store, nw SaveInput, old Memory) Memory {
	t.Helper()
	m, rep := mustSave(t, s, nw)
	if !slices.Contains(rep.Superseded, old.ID) {
		t.Fatalf("자리를 잇지 않았습니다: %+v", rep)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	p, err := s.insertProposalTx(tx, ProposalInput{Kind: ProposalSupersede, Title: "자동 대체: " + old.Title + " → " + m.Title,
		MemoryIDs: []string{old.ID, m.ID}, Payload: Payload{Actor: ActorAI, NewID: m.ID}}, StatusAuto)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.recordLedgerTx(tx, p, LedgerBefore{Memories: []Memory{old}}, DecideResult{}, Who{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return m
}

func inScope(in SaveInput, scope string) SaveInput { in.Scope = scope; return in }

func TestOpenConflictsOf_옛_쪽이_낡음이_되면_주지_않는다(t *testing.T) {
	s := supStore(t)
	old, _ := conflictPair(t, s, "배포 요일")
	if got, _ := s.OpenConflictsOf([]string{old.ID}); len(got) != 1 {
		t.Fatalf("열린 쌍 %v", got)
	}
	if _, err := s.SetState(old.ID, StateSuperseded, "낡음"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.OpenConflictsOf([]string{old.ID}); len(got) != 0 {
		t.Fatalf("옛 쪽이 낡은 뒤에도 열려 있습니다: %v", got)
	}
}
