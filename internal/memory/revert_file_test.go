package memory

// T3 검토 고침 3회차: 파일 줄 되돌리기가 모르는 내용을 추측해 쓰지 않는다, 세션 되돌리기는 파일 줄을 섞지 않는다, 입구 검사는
// 실제로 쓰는 판만 본다.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func fileOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("파일 %s: %v", path, err)
	}
	return string(b)
}

// 파일이 이미 옛 내용이고 되돌리기가 새 내용을 알 길이 없으면(제안 payload가 영구 삭제로 비워짐) 그 되돌리기 줄은 파일 내용을
// 남기지 않는다: 그 되돌리기를 다시 되돌리면 거절하고 사람 파일을 비우거나 지우지 않는다.
func TestRevert_제안_payload가_영구_삭제로_비워진_되돌리기는_다시_되돌리지_않고_파일을_그대로_둔다(t *testing.T) {
	s, _ := newTestStore(t)
	m := candidate(t, s, "규칙")
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("옛 지침\n"), 0o644)
	p, _ := s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "반영", MemoryIDs: []string{m.ID}, Payload: Payload{Path: path, Content: "새 지침\n"}})
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("옛 지침\n"), 0o644) // 사람이 손으로 옛 내용으로 되돌림
	forgetHuman(t, s, m.ID)
	r1, err := s.Revert(res.LedgerID, Who{})
	if err != nil {
		t.Fatalf("되돌리기: %v", err)
	}
	if mustLine(t, s, r1.ChangeID).Before.File != nil {
		t.Fatal("모르는 새 내용을 되돌리기 줄에 적었다")
	}
	if _, err := s.Revert(r1.ChangeID, Who{}); !errors.Is(err, ErrNotRevertable) {
		t.Fatalf("되돌리기를 다시 되돌림: %v", err)
	}
	if got := fileOf(t, path); got != "옛 지침\n" {
		t.Fatalf("파일 %q", got)
	}
}

// 제안이 없는 파일 줄(원장에만 남은 줄)도 같다.
func TestRevert_제안이_없는_파일_줄의_되돌리기도_다시_되돌리지_않고_파일을_그대로_둔다(t *testing.T) {
	s := supStore(t)
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("옛\n"), 0o644)
	if err := insertLedgerTx(s.DB(), LedgerEntry{ID: "l-file", At: 1, Day: "2026-11-01", ProposalKind: ProposalApplyFile, TargetKind: TargetInstruction,
		Targets: []string{path}, Before: LedgerBefore{File: &FileBefore{Path: path, Content: "옛\n", AfterHash: hashBytes([]byte("새\n"))}}}); err != nil {
		t.Fatal(err)
	}
	r1 := mustRevert(t, s, "l-file", Who{})
	if _, err := s.Revert(r1.ChangeID, Who{}); !errors.Is(err, ErrNotRevertable) {
		t.Fatalf("되돌리기를 다시 되돌림: %v", err)
	}
	if got := fileOf(t, path); got != "옛\n" {
		t.Fatalf("파일 %q", got)
	}
}

// 파일은 DB 롤백으로 돌아오지 않아 「전부 아니면 없음」을 지킬 수 없다: 파일 줄이 든 세션 되돌리기는 거절하고 아무것도 바꾸지 않는다.
func TestRevertSession_파일_줄이_든_세션은_거절하고_아무것도_바꾸지_않는다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, aiLearns(KindFact, "빌드는 make로 한다", "빌드"))
	b := "빌드는 just로 한다"
	if _, err := s.Update(UpdateInput{ID: m.ID, Body: &b, Who: aiIn("s-f")}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("새\n"), 0o644)
	if err := insertLedgerTx(s.DB(), LedgerEntry{ID: "l-sfile", At: s.nowMs(), Day: "2026-11-04", ProposalKind: ProposalApplyFile, TargetKind: TargetInstruction,
		Targets: []string{path}, Session: "s-f", Before: LedgerBefore{File: &FileBefore{Path: path, Content: "옛\n", AfterHash: hashBytes([]byte("새\n"))}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevertSession("s-f", Who{}); !errors.Is(err, ErrNotRevertable) {
		t.Fatalf("파일 줄이 든 세션: %v", err)
	}
	if fileOf(t, path) != "새\n" || mustGet(t, s, m.ID).Body != b {
		t.Fatal("거절한 세션 되돌리기가 무언가를 바꿨다")
	}
}

// 입구 검사는 되돌리기가 실제로 쓰는 판만 본다: 그 줄이 바꾸지 않은 대신하는 쪽의 판(After == Version)은 쓰지 않으니 막지 않는다.
func TestRevert_쓰지_않는_판은_입구_검사로_막지_않는다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, aiLearns(KindFact, "빌드는 make로 한다", "빌드 옛"))
	keep, _ := mustSave(t, s, aiLearns(KindFact, "빌드는 just로 한다", "빌드 새"))
	res, err := s.AutoApply(AutoInput{Kind: ProposalSupersede, Title: "대체", MemoryIDs: []string{old.ID, keep.ID}})
	if err != nil {
		t.Fatal(err)
	}
	e := mustLine(t, s, res.LedgerID)
	found := false
	for i, m := range e.Before.Memories {
		if m.ID == keep.ID && e.Before.After[keep.ID] == m.Version {
			e.Before.Memories[i].Body, found = badBody, true
		}
	}
	if !found {
		t.Fatalf("시험 전제: 대신하는 쪽의 바뀌지 않은 판이 줄에 없다 %+v", e.Before.Memories)
	}
	raw, _ := json.Marshal(e.Before)
	if _, err := s.DB().Exec(`UPDATE ledger SET before=? WHERE id=?`, string(raw), e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevertChange(res.LedgerID, Who{}, "되돌려"); err != nil {
		t.Fatalf("쓰지 않는 판 때문에 거절했다: %v", err)
	}
	if stateNow(t, s, old.ID) != StateCurrent || mustGet(t, s, keep.ID).Body == badBody {
		t.Fatal("되돌린 결과가 어긋났다")
	}
}
