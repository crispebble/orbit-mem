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
	if n, err := s.OpenConflictCount(); err != nil || n != 2 {
		t.Fatalf("개수 %d %v", n, err)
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
	if n, _ := s.OpenConflictCount(); n != 0 {
		t.Fatalf("개수 %d", n)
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

func TestAutoSupersedesSince는_알림_표시_뒤의_자동_대체만_주고_되돌린_것은_뺀다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userFact("빌드는 make all", "빌드 명령"))
	cur := autoReplace(t, s, checkedFact("빌드는 go build", "빌드 명령"), old)
	if got, err := s.AutoSupersedesSince(0); err != nil || len(got) != 1 || got[0].OldID != old.ID || got[0].NewID != cur.ID ||
		got[0].OldTitle != "빌드는 make all" || got[0].NewTitle != "빌드는 go build" {
		t.Fatalf("got %+v %v", got, err)
	}
	if s.AutoNoticeAt(replScope) != 0 {
		t.Fatalf("처음 표시는 0이어야 합니다: %d", s.AutoNoticeAt(replScope))
	}
	at := s.nowMs()
	if err := s.SetAutoNoticeAt(replScope, at); err != nil {
		t.Fatal(err)
	}
	if s.AutoNoticeAt(replScope) != at || s.AutoNoticeAt(otherScope) != 0 {
		t.Fatalf("표시 %d %d", s.AutoNoticeAt(replScope), s.AutoNoticeAt(otherScope))
	}
	if got, _ := s.AutoSupersedesSince(s.AutoNoticeAt(replScope)); len(got) != 0 {
		t.Fatalf("알린 것이 또 나옵니다: %+v", got)
	}
	// 알리기 전에 사람이 되돌린 대체는 알릴 것이 아니다.
	old2, _ := mustSave(t, s, userFact("시험은 make test", "시험 명령"))
	autoReplace(t, s, checkedFact("시험은 go test", "시험 명령"), old2)
	lines := autoReplaceLines(t, s, old2.ID)
	if len(lines) != 1 {
		t.Fatalf("원장 %d", len(lines))
	}
	if _, err := s.RevertChange(lines[0].ID, Who{}, "되돌림"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.AutoSupersedesSince(0); len(got) != 1 || got[0].OldID != old.ID {
		t.Fatalf("되돌린 대체가 남았습니다: %+v", got)
	}
}

const otherScope = "project:github.com/o/other"

// autoReplace saves nw, which takes old's topic seat, and keeps the replacement as an automatic change the way the
// auto mode of before 2판 did: an auto supersede proposal naming the new memory and its ledger line holding old as
// it was. Saves no longer write such lines, but a database keeps them, and the session start still tells them
// (AutoSupersedesUnnoticed), so its readers are tested on lines made this way.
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

func TestAutoSupersedesUnnoticed_범위마다_표시점이_따로여서_한_범위가_받아도_다른_범위는_받는다(t *testing.T) {
	s := supStore(t)
	oldA, _ := mustSave(t, s, userFact("빌드는 make all", "빌드 명령"))
	autoReplace(t, s, checkedFact("빌드는 go build", "빌드 명령"), oldA)
	oldB, _ := mustSave(t, s, inScope(userFact("시험은 make test", "시험 명령"), otherScope))
	autoReplace(t, s, inScope(checkedFact("시험은 go test", "시험 명령"), otherScope), oldB)
	seesA := func(scope, _ string) bool { return scope == replScope }
	seesB := func(scope, _ string) bool { return scope == otherScope }
	got, err := s.AutoSupersedesUnnoticed(seesA)
	if err != nil || len(got) != 1 || got[0].OldID != oldA.ID || got[0].Scope != replScope {
		t.Fatalf("A 자리: %+v %v", got, err)
	}
	if err := s.SetAutoNoticeAt(replScope, got[0].At); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.AutoSupersedesUnnoticed(seesA); len(again) != 0 {
		t.Fatalf("A가 받은 것이 또 나옵니다: %+v", again)
	}
	// A 자리가 받았어도 B 범위의 대체는 B 자리가 받는다.
	if got, _ := s.AutoSupersedesUnnoticed(seesB); len(got) != 1 || got[0].OldID != oldB.ID {
		t.Fatalf("B 자리: %+v", got)
	}
	// 둘 다 보이는 자리는 아직 받지 않은 B 것만 받는다.
	if got, _ := s.AutoSupersedesUnnoticed(func(string, string) bool { return true }); len(got) != 1 || got[0].OldID != oldB.ID {
		t.Fatalf("둘 다 보이는 자리: %+v", got)
	}
}

func TestAutoSupersedesUnnoticed_자동_대체가_하나도_없으면_표시점을_앞으로_옮겨_원장을_다시_훑지_않는다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userFact("빌드는 make all", "빌드 명령"))
	if got, err := s.AutoSupersedesUnnoticed(func(string, string) bool { return true }); err != nil || len(got) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if s.Meta(metaAutoNoticeFloor) == "" {
		t.Fatal("읽은 자리 표시가 없습니다")
	}
	// 그 뒤 생긴 자동 대체는 그대로 받는다.
	autoReplace(t, s, checkedFact("빌드는 go build", "빌드 명령"), old)
	if got, _ := s.AutoSupersedesUnnoticed(func(string, string) bool { return true }); len(got) != 1 {
		t.Fatalf("표시점 뒤의 대체를 놓쳤습니다: %+v", got)
	}
}

func TestOpenConflictCount_옛_쪽이_낡음이_되면_세지_않는다(t *testing.T) {
	s := supStore(t)
	old, _ := conflictPair(t, s, "배포 요일")
	if n, _ := s.OpenConflictCount(); n != 1 {
		t.Fatalf("개수 %d", n)
	}
	if _, err := s.SetState(old.ID, StateSuperseded, "낡음"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.OpenConflictCount(); n != 0 {
		t.Fatalf("옛 쪽이 낡은 뒤에도 셉니다: %d", n)
	}
	if got, _ := s.OpenConflictsOf([]string{old.ID}); len(got) != 0 {
		t.Fatalf("옛 쪽이 낡은 뒤에도 열려 있습니다: %v", got)
	}
}
