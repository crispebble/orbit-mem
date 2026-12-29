package memory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 새로 연 저장소는 파일을 만지지 않는다: 켜는 것은 로컬 제품의 조립 지점뿐이다.
func TestLocalFiles_기본은_꺼짐이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.LocalFiles {
		t.Fatal("켜져 있다")
	}
}

// 끈 저장소는 파일 반영을 제안받지도 승인하지도 않고, 파일 줄을 되돌리지도 않는다. 파일과 원장은 그대로다.
func TestLocalFiles_끄면_파일_반영과_파일_줄_되돌리기를_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(path, []byte("옛\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	propose := func(content string) (Proposal, error) {
		return s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "반영", Payload: Payload{Path: path, Content: content}})
	}
	done, err := propose("새\n")
	if err != nil {
		t.Fatal(err)
	}
	applied, err := s.Decide(DecideInput{ID: done.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := propose("더 새\n")
	if err != nil {
		t.Fatal(err)
	}

	s.LocalFiles = false
	if _, err := propose("또\n"); !errors.Is(err, ErrNoLocalFiles) {
		t.Errorf("제안: %v", err)
	}
	if _, err := s.Decide(DecideInput{ID: waiting.ID, Decision: "approve"}); !errors.Is(err, ErrNoLocalFiles) {
		t.Errorf("승인: %v", err)
	}
	if _, err := s.Revert(applied.LedgerID, Who{}); !errors.Is(err, ErrNoLocalFiles) {
		t.Errorf("되돌리기: %v", err)
	}
	if got := fileOf(t, path); got != "새\n" {
		t.Errorf("파일이 바뀌었다: %q", got)
	}
	if l := mustLine(t, s, applied.LedgerID); l.RevertedBy != "" {
		t.Errorf("되돌린 것으로 남았다: %+v", l)
	}
	// 거절은 파일을 만지지 않으므로 된다.
	if _, err := s.Decide(DecideInput{ID: waiting.ID, Decision: "reject"}); err != nil {
		t.Errorf("거절: %v", err)
	}
}

// 기억만 바꾼 줄은 끈 저장소에서도 되돌린다.
func TestLocalFiles_꺼도_기억_줄은_되돌린다(t *testing.T) {
	s, _ := newTestStore(t)
	s.LocalFiles = false
	m := quoteSave(t, s, "포트는 8080", "포트")
	editBody(t, s, m.ID, "바꾼 본문", Who{Actor: ActorUser})
	mustRevert(t, s, lastLedger(t, s), Who{})
	if got := mustGet(t, s, m.ID); got.Body != m.Body {
		t.Fatalf("본문 %q", got.Body)
	}
}
