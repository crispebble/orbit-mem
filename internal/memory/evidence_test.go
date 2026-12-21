package memory

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// AU-6(ONID-131) 증거 확정: 사용자 인용 보호, 증거 ①②③, 자동 변경의 원장과 되돌리기,
// 어긋남 표시, 반복 교정 집계, 감사 목록.

func quoted(t *testing.T, s *Store, title string) Memory {
	t.Helper()
	m, err := s.Save(SaveInput{Kind: KindRule, Title: title, Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: title + " 해"}})
	if err != nil || m.State != StateConfirmed {
		t.Fatalf("quoted %+v %v", m, err)
	}
	return m
}

func ledgerOf(t *testing.T, s *Store, proposalID string) LedgerEntry {
	t.Helper()
	all, err := s.Ledger(LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.ProposalID == proposalID {
			return e
		}
	}
	t.Fatalf("원장에 %s 줄이 없습니다", proposalID)
	return LedgerEntry{}
}

func auto(in AutoInput) AutoInput {
	in.Who = Who{Actor: ActorAutomation}
	return in
}

func mustLedger(t *testing.T, s *Store) []LedgerEntry {
	t.Helper()
	all, err := s.Ledger(LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// AC-3: 반복 교정이 기준을 넘으면 표시되고, 스킬·역할이면 하네스 개선 후보로 읽힌다.
func TestAC3_반복_교정이_기준을_넘으면_표시되고_스킬은_하네스_개선_후보(t *testing.T) {
	s, c := newTestStore(t)
	s.Policy.CorrectionSessions = 3
	m := quoted(t, s, "모든 답변 한글")
	add := func(session, kind, target string) {
		t.Helper()
		if err := s.RecordCorrection(CorrectionInput{Quote: "한글로 하라고", Session: session, TargetKind: kind, Target: target}); err != nil {
			t.Fatal(err)
		}
	}
	add("s1", TargetKindMemory, m.ID)
	add("s1", TargetKindMemory, m.ID) // 같은 세션은 한 번
	add("s2", TargetKindMemory, m.ID)
	add("s1", TargetKindSkill, "orbit-code:tdd")
	add("s2", TargetKindSkill, "orbit-code:tdd")
	if over, _ := s.RepeatedCorrections(false); len(over) != 0 {
		t.Fatalf("기준 전인데 표시: %+v", over)
	}
	c.t = c.t.Add(time.Hour)
	add("s3", TargetKindMemory, m.ID)
	add("s3", TargetKindSkill, "orbit-code:tdd")
	add("s4", TargetKindRole, "orbit-code:reviewer")
	over, err := s.RepeatedCorrections(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(over) != 2 {
		t.Fatalf("over = %+v", over)
	}
	byTarget := map[string]RepeatedCorrection{}
	for _, r := range over {
		byTarget[r.Target] = r
	}
	if r := byTarget[m.ID]; r.Sessions != 3 || r.Harness || r.Title != m.Title || !r.Over {
		t.Fatalf("memory = %+v", r)
	}
	if r := byTarget["orbit-code:tdd"]; r.Sessions != 3 || !r.Harness || r.TargetKind != TargetKindSkill {
		t.Fatalf("skill = %+v", r)
	}
	// 확인함을 누르면 그 뒤 교정만 다시 센다.
	if err := s.Acknowledge(byTarget[m.ID].Key, Who{}); err != nil {
		t.Fatal(err)
	}
	if over, _ := s.RepeatedCorrections(false); len(over) != 1 || over[0].Target != "orbit-code:tdd" {
		t.Fatalf("확인 뒤 over = %+v", over)
	}
}

// 옛 교정 사건(대상 없이 memoryId만)도 기억 대상으로 센다.
func TestAC3_옛_교정_사건도_기억_대상으로_센다(t *testing.T) {
	s, _ := newTestStore(t)
	s.Policy.CorrectionSessions = 2
	m := quoted(t, s, "옛 규칙")
	for _, sess := range []string{"a", "b"} {
		if err := s.RecordEvent(Event{Kind: EventCorrection, Session: sess}, map[string]any{"quote": "아니야", "memoryId": m.ID}); err != nil {
			t.Fatal(err)
		}
	}
	over, err := s.RepeatedCorrections(false)
	if err != nil || len(over) != 1 || over[0].TargetKind != TargetKindMemory || over[0].Target != m.ID {
		t.Fatalf("over = %+v %v", over, err)
	}
}

// AC-4: 효과 원장이 해로움으로 판정한 자동 변경은 스스로 되돌리고 알린다.
func TestAC4_해로움_판정_자동_변경은_되돌리고_알린다(t *testing.T) {
	s, c := newTestStore(t)
	a := candidate(t, s, "가")
	b := candidate(t, s, "나")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음: 가", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	userLine := approveEdit(t, s, b.ID, "사람이 고친 나")
	if _, err := s.DB().Exec(`UPDATE ledger SET verdict=? WHERE id IN (?,?)`, VerdictHarmful, res.LedgerID, userLine); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	reverted, err := s.RevertHarmfulAuto()
	if err != nil {
		t.Fatal(err)
	}
	if len(reverted) != 1 || reverted[0].LedgerID != res.LedgerID || reverted[0].Error != "" {
		t.Fatalf("reverted = %+v", reverted)
	}
	if got, _ := s.Get(a.ID); got.State != StateCandidate {
		t.Fatalf("되돌린 뒤 %s", got.State)
	}
	if e, _ := s.LedgerEntry(userLine); e.RevertedBy != "" {
		t.Fatal("사람이 승인한 변경은 자동으로 되돌리지 않는다")
	}
	evs, _ := s.Events(EventFilter{FromDay: "2000-01-01", ToDay: "2100-01-01", KindPrefix: EventAutoReverted})
	if len(evs) != 1 {
		t.Fatalf("알림 사건 %d건", len(evs))
	}
	audit, _ := s.Audit(AuditFilter{})
	found := false
	for _, ch := range audit.Changes {
		if ch.LedgerID == res.LedgerID && ch.RevertedBy != "" && ch.AutoReverted {
			found = true
		}
	}
	if !found {
		t.Fatalf("감사 목록에 자동 되돌림이 없습니다: %+v", audit.Changes)
	}
	// 두 번 돌려도 다시 되돌리지 않는다.
	if again, _ := s.RevertHarmfulAuto(); len(again) != 0 {
		t.Fatalf("again = %+v", again)
	}
}

// 자동 변경 종류마다 원장에 남고 되돌릴 수 있다.
func TestAutoApply_정리_변경은_원장에_남고_되돌린다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "가")
	b := candidate(t, s, "나")
	cc := candidate(t, s, "다")

	link, err := s.AutoApply(auto(AutoInput{Kind: ProposalLink, Title: "잇기", MemoryIDs: []string{a.ID, b.ID}, Payload: Payload{Note: "basis: 같은 결정"}}))
	if err != nil || link.Link == "" || link.LedgerID == "" {
		t.Fatalf("link %+v %v", link, err)
	}
	sup, err := s.AutoApply(auto(AutoInput{Kind: ProposalSupersede, Title: "다를 나가 대체", MemoryIDs: []string{cc.ID, b.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(cc.ID); got.State != StateStale || got.SupersededBy != b.ID {
		t.Fatalf("supersede: %+v", got)
	}
	if _, err := s.RevertChange(sup.LedgerID, Who{}, "틀림"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(cc.ID); got.State != StateCandidate || got.SupersededBy != "" {
		t.Fatalf("되돌린 supersede: %+v", got)
	}
	if _, err := s.RevertChange(link.Proposal.ID, Who{}, "틀림"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(a.ID); len(got.Links) != 0 {
		t.Fatalf("되돌린 link가 남았습니다: %+v", got.Links)
	}
	// 후보의 자동 확정은 증거 없이 된다(증거 확정을 걷어냄, 명세 · orbit-mem 2판 6절). 다시 하면 할 일이 없다.
	if _, err := s.AutoApply(auto(AutoInput{Kind: ProposalConfirm, Title: "확정", MemoryIDs: []string{a.ID}})); err != nil || stateOf(t, s, a.ID).State != StateConfirmed {
		t.Fatalf("후보의 확정: %v", err)
	}
	if _, err := s.AutoApply(auto(AutoInput{Kind: ProposalConfirm, Title: "확정", MemoryIDs: []string{a.ID}})); !errors.Is(err, ErrAutoSkip) {
		t.Fatalf("확정된 기억의 확정: %v", err)
	}
	// 파일 반영은 자동 종류가 아니다(실험실이 도움됨으로 판정한 하네스 변경만 따로 적용된다).
	if _, err := s.AutoApply(auto(AutoInput{Kind: ProposalApplyFile, Title: "반영", Payload: Payload{Path: "/x/AGENTS.md", Content: "x"}})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("apply_file: %v", err)
	}
	// 자동화는 사람이 승인한 변경을 되돌리지 못한다.
	userLine := approveEdit(t, s, a.ID, "사람이 고친 가")
	if _, err := s.RevertChange(userLine, Who{Actor: ActorAutomation}, "자동"); !errors.Is(err, ErrProtected) {
		t.Fatalf("자동화가 사람 변경을 되돌림: %v", err)
	}
}

// AC-6: 회상에서 후보는 확정 뒤에 온다(memory_find 정렬).
func TestAC6_찾기에서_같은_점수면_확정이_후보보다_앞선다(t *testing.T) {
	s, c := newTestStore(t)
	cand := candidate(t, s, "배포 순서 메모")
	c.t = c.t.Add(time.Hour)
	_ = cand
	conf := quoted(t, s, "배포 순서 규칙")
	c.t = c.t.Add(time.Hour)
	if _, err := s.Update(UpdateInput{ID: cand.ID, Body: ptr("최근 고침")}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Find(FindInput{Query: "배포 순서"})
	if err != nil || len(got) != 2 {
		t.Fatalf("find %+v %v", got, err)
	}
	if got[0].ID != conf.ID {
		t.Fatalf("확정이 먼저가 아닙니다: %s, %s", got[0].Title, got[1].Title)
	}
}

func ptr[T any](v T) *T { return &v }

// AC-8: 스키마 3 → 4 이전은 행을 그대로 두고 새 표를 더한다.
func TestAC8_스키마_3을_4로_올린다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := s.Save(SaveInput{Kind: KindFact, Title: "하나", Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: "하나"}})
	_ = s.RecordEvent(Event{Kind: EventCorrection, Session: "x"}, map[string]any{"memoryId": m.ID})
	if _, err := s.DB().Exec(`DROP TABLE audit_flags; DROP TABLE audit_acks; PRAGMA user_version=3`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var v, n int
	if err := s.DB().QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != SchemaVersion { // 3 → 4(감사 표) → 지금 판
		t.Fatalf("user_version %d %v", v, err)
	}
	for _, table := range []string{"audit_flags", "audit_acks"} {
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	if c, _ := s.Count(); c != 1 {
		t.Fatalf("기억 수 %d", c)
	}
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("사건 수 %d %v", n, err)
	}
	var check string
	if err := s.DB().QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity %q %v", check, err)
	}
}

// 검토 L-2: 자동 대체를 되돌릴 때 바뀌지 않은 쪽(대신하는 기억)이 사용자 인용이어도 막히지 않는다.
func TestReview_대신하는_기억이_인용이어도_자동_대체를_되돌린다(t *testing.T) {
	s, _ := newTestStore(t)
	old := candidate(t, s, "옛 후보")
	rule := quoted(t, s, "사용자 규칙")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalSupersede, Title: "대체", MemoryIDs: []string{old.ID, rule.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevertChange(res.LedgerID, Who{Actor: ActorAutomation}, "해로움"); err != nil {
		t.Fatalf("자동 되돌림: %v", err)
	}
	if got, _ := s.Get(old.ID); got.State != StateCandidate {
		t.Fatalf("state %s", got.State)
	}
}

// 검토 Nit: 사람·AI가 되돌린 자동 변경은 「해로움 자동 되돌림」이 아니다.
func TestReview_사람이_되돌린_것은_자동_되돌림이_아니다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "가")
	res, _ := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{a.ID}}))
	if _, err := s.RevertChange(res.LedgerID, Who{Actor: ActorAI}, "사용자가 되돌리라 함"); err != nil {
		t.Fatal(err)
	}
	au, _ := s.Audit(AuditFilter{})
	for _, ch := range au.Changes {
		if ch.LedgerID == res.LedgerID && (ch.RevertedBy == "" || ch.AutoReverted) {
			t.Fatalf("change = %+v", ch)
		}
	}
}
