package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// AU-6: 감사 목록 CLI, 하네스 개선 후보 읽기(실험실용), 설정의 기준 횟수, CLI의 쓰는 쪽.

func TestAudit_감사_목록과_되돌리기와_확인함(t *testing.T) {
	home(t)
	s := seed(t)
	clock := time.Now().Add(-72 * time.Hour) // 확인함은 지금 시각으로 남는다: 사건은 그 전이다
	s.Now = func() time.Time { return clock }
	// 옛 후보의 자동 확정 한 줄(감사 목록의 자동 변경). 새 저장은 늘 확정이라 후보를 직접 만든다.
	in := memory.SaveInput{Kind: "lesson", Title: "plist는 지우고 다시 건다", Source: memory.Source{Kind: "session"}, Session: "s-1", State: memory.StateCurrent}
	m, _ := s.Save(in)
	clock = clock.Add(24 * time.Hour)
	// 스키마 8에는 후보가 없어 확정 대신 재분류 자동 변경으로 감사 목록의 한 줄을 만든다.
	if _, err := s.AutoApply(memory.AutoInput{Kind: memory.ProposalReclassify, Title: "자동 재분류: " + m.Title, MemoryIDs: []string{m.ID}, Payload: memory.Payload{Kind: memory.KindFact}}); err != nil {
		t.Fatal(err)
	}
	for _, sess := range []string{"a", "b", "c"} {
		if err := s.RecordCorrection(memory.CorrectionInput{Quote: "리뷰어가 근거 없이 승인했어", Session: sess, TargetKind: memory.TargetKindRole, Target: "orbit-code:reviewer"}); err != nil {
			t.Fatal(err)
		}
	}

	out, _, code := run(t, "", "audit", "--json", "--days", "3650")
	var a memory.Audit
	if code != 0 || json.Unmarshal([]byte(out), &a) != nil || len(a.Changes) != 1 || len(a.Corrections) != 1 {
		t.Fatalf("audit json (%d): %s", code, out)
	}
	// 정책은 실제로 쓰는 값만 싣는다.
	var raw struct{ Policy map[string]any }
	if json.Unmarshal([]byte(out), &raw) != nil || len(raw.Policy) != 1 || raw.Policy["correctionRepeatSessions"] == nil {
		t.Fatalf("policy: %v", raw.Policy)
	}
	out, _, code = run(t, "", "audit", "--days", "3650")
	if code != 0 || !strings.Contains(out, a.Changes[0].LedgerID) || !strings.Contains(out, "orbit-code:reviewer") {
		t.Fatalf("audit text: %s", out)
	}

	if _, errOut, code := run(t, "", "audit", "revert", a.Changes[0].LedgerID); code != 0 {
		t.Fatalf("revert: %s", errOut)
	}
	if got, _ := s.Get(m.ID); got.State != memory.StateCurrent {
		t.Fatalf("되돌린 뒤 %s", got.State)
	}
	if _, errOut, code := run(t, "", "audit", "dismiss", a.Corrections[0].Key); code != 0 {
		t.Fatalf("dismiss: %s", errOut)
	}
	out, _, _ = run(t, "", "audit", "--json", "--days", "3650")
	if json.Unmarshal([]byte(out), &a) != nil || len(a.Corrections) != 0 {
		t.Fatalf("확인함 뒤 audit: %s", out)
	}
}

// 감사 목록의 dismiss는 어긋남에서는 옛 값 유지로, 반복 교정에서는 확인함으로 닫는다: 알리는 글도 그 뜻을 따른다.
func TestAudit_어긋남_dismiss는_옛_값_유지로_알린다(t *testing.T) {
	home(t)
	s := seed(t)
	old, err := s.Save(memory.SaveInput{Kind: "fact", Title: "배포는 금요일에 한다", Topic: "배포 요일", Scope: "project:github.com/o/r",
		Source: memory.Source{Kind: "quote", Excerpt: "배포는 금요일에 한다"}})
	if err != nil {
		t.Fatal(err)
	}
	// 새 쪽은 믿을 수 없는 출처이고 옛 쪽을 supersedes로 지목한다: 쓰기 규칙 표가 대체를 막아 어긋남으로 남는다(믿을 수 있는
	// 저장은 대체한다).
	nw, _, err := s.SaveWith(memory.SaveInput{Kind: "fact", Title: "배포는 화요일에 한다", Topic: "배포 요일", Scope: "project:github.com/o/r",
		Source: memory.Source{Kind: "session", Ref: "s", Trust: memory.TrustUntrusted}, Supersedes: []string{old.ID}})
	if err != nil {
		t.Fatal(err)
	}
	flags, _ := s.OpenFlags()
	if len(flags) != 1 || flags[0].MemoryID != nw.ID || flags[0].OtherID != old.ID {
		t.Fatalf("어긋남 표시 %+v", flags)
	}
	out, errOut, code := run(t, "", "audit", "dismiss", flags[0].ID)
	if code != 0 || !strings.Contains(out, i18n.T("cli.audit.dismissed_conflict", flags[0].ID)) {
		t.Fatalf("dismiss (%d): %q %q", code, out, errOut)
	}
}

func TestConfig_기준_횟수는_설정으로_받는다(t *testing.T) {
	home(t)
	if _, errOut, code := run(t, "", "config", "set", "correctionRepeatSessions", "4"); code != 0 {
		t.Fatalf("set: %s", errOut)
	}
	if _, _, code := run(t, "", "config", "set", "correctionRepeatSessions", "0"); code == 0 {
		t.Fatal("0을 받았습니다")
	}
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Policy.CorrectionSessions != 4 {
		t.Fatalf("policy = %+v", s.Policy)
	}
}

// AU-5: 서로 다른 작업 셋에서 나온 절차 교훈은 반복 절차로 감사 목록에 보이고, 확인함으로 닫힌다.
func TestAudit_작업_셋에서_나온_절차는_감사_목록에_보인다(t *testing.T) {
	home(t)
	s := seed(t)
	clock := time.Now().Add(-time.Hour)
	s.Now = func() time.Time { return clock }
	m, err := s.Save(memory.SaveInput{Kind: "lesson", Title: "마이그레이션은 dry-run부터", Tags: []string{"procedure"}, Source: memory.Source{Kind: memory.SourceWork, Ref: "w-1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"w-2", "w-3"} {
		clock = clock.Add(time.Minute)
		s.AddSource(m.ID, memory.Source{Kind: memory.SourceWork, Ref: ref})
	}
	out, _, code := run(t, "", "audit", "--json", "--days", "3650")
	var au memory.Audit
	if code != 0 || json.Unmarshal([]byte(out), &au) != nil || len(au.Corrections) != 1 {
		t.Fatalf("audit json: %s", out)
	}
	hc := au.Corrections
	if hc[0].TargetKind != "procedure" || hc[0].Target != m.ID || hc[0].Sessions != 3 || !hc[0].Harness {
		t.Fatalf("procedure: %+v", hc[0])
	}
	out, _, code = run(t, "", "audit")
	if code != 0 || !strings.Contains(out, "correction:procedure:"+m.ID) || !strings.Contains(out, "마이그레이션은 dry-run부터") || !strings.Contains(out, i18n.T("cli.audit.works", 3)) {
		t.Fatalf("audit text: %s", out)
	}
	if _, errOut, code := run(t, "", "audit", "dismiss", hc[0].Key); code != 0 {
		t.Fatalf("dismiss: %s", errOut)
	}
	out, _, _ = run(t, "", "audit", "--json", "--days", "3650")
	if json.Unmarshal([]byte(out), &au) != nil || len(au.Corrections) != 0 {
		t.Fatalf("확인함 뒤 audit: %s", out)
	}
	if _, _, code := run(t, "", "audit", "harness", "--json"); code == 0 {
		t.Fatal("audit harness가 남았다")
	}
}
