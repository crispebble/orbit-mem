package memory

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 출처를 적지 않고 쓴 글은 그때 기억에 붙어 있던 출처를 따른다. 그 글을 쓴 줄이 이력에 없으면 알 수 없다.
func TestSplit_글의_등급은_이력에_줄이_없을_때만_알_수_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, _ := newTestStore(t)
	m, err := s.Save(SaveInput{Kind: KindFact, Title: "배포 요일", Body: "미정", Scope: ScopeGlobal, Source: Source{Kind: SourceWork}})
	if err != nil {
		t.Fatal(err)
	}
	body := "금요일"
	if m, err = s.Update(UpdateInput{ID: m.ID, Body: &body, Who: Who{Actor: ActorAI}, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
	trust := func() string {
		text, err := otherTextTx(s.db, m.ID, m.Version)
		if err != nil {
			t.Fatal(err)
		}
		return text.Trust
	}
	if got := trust(); got != TrustAgent {
		t.Errorf("줄이 있다: %q", got)
	}
	if _, err := s.db.Exec(`DELETE FROM ledger`); err != nil {
		t.Fatal(err)
	}
	if got := trust(); got != "" {
		t.Errorf("줄이 없다: %q", got)
	}
}
