package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 설계 · orbit-mem 2판 18절 「사람 승인 대기열 없애기」: 자동화가 낸 변경은 바로 적용하거나(원장에 남아
// 되돌릴 수 있다) 적용하지 않고 까닭을 돌려준다. 대기 제안(status pending)은 만들지 않는다.

func noPending(t *testing.T, s *Store) {
	t.Helper()
	if n := s.PendingCount(); n != 0 {
		ps, _ := s.Proposals(StatusPending)
		t.Fatalf("대기 제안이 생겼습니다(%d): %+v", n, ps)
	}
}

// Q-3: 보호 기억이 아닌 고치기·재분류는 바로 적용되고 원장에 남아 되돌릴 수 있다.
func TestQ3_고치기와_재분류는_바로_적용되고_되돌린다(t *testing.T) {
	s, _ := newTestStore(t)
	c := candidate(t, s, "옛 제목")
	out, err := s.SubmitChange(ProposalInput{Kind: ProposalEdit, Title: "고치기", MemoryIDs: []string{c.ID}, Payload: Payload{Title: "새 제목"}}, Who{Actor: ActorAutomation})
	if err != nil || !out.Applied || out.LedgerID == "" {
		t.Fatalf("edit %+v %v", out, err)
	}
	if got, _ := s.Get(c.ID); got.Title != "새 제목" || got.State != StateCurrent {
		t.Fatalf("edit: %+v", got)
	}
	if _, err := s.RevertChange(out.LedgerID, Who{}, "틀림"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(c.ID); got.Title != "옛 제목" {
		t.Fatalf("되돌린 edit: %+v", got)
	}
	out, err = s.SubmitChange(ProposalInput{Kind: ProposalReclassify, Title: "재분류", MemoryIDs: []string{c.ID}, Payload: Payload{Kind: KindFact}}, Who{Actor: ActorAutomation})
	if err != nil || !out.Applied || out.LedgerID == "" {
		t.Fatalf("reclassify %+v %v", out, err)
	}
	if got, _ := s.Get(c.ID); got.Kind != KindFact {
		t.Fatalf("reclassify: %+v", got)
	}
	noPending(t, s)
}

// Q-4: 방향은 받지 않고, 지침 파일 반영은 묻게 하고, 되돌리기는 자동 변경만 한다.
func TestQ4_방향_지침파일_되돌리기(t *testing.T) {
	s, _ := newTestStore(t)
	out, err := s.SubmitChange(ProposalInput{Kind: ProposalDirection, Title: "다음 주엔 시험부터"}, Who{Actor: ActorAutomation})
	if err != nil || out.Applied || out.AskUser || out.Reason == "" {
		t.Fatalf("direction %+v %v", out, err)
	}
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("옛 지침\n"), 0o644)
	out, err = s.SubmitChange(ProposalInput{Kind: ProposalApplyFile, Title: "지침 고치기", Payload: Payload{Path: path, Content: "새 지침\n"}}, Who{Actor: ActorAutomation})
	if err != nil || out.Applied || !out.AskUser || out.Reason == "" {
		t.Fatalf("apply_file %+v %v", out, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "옛 지침\n" {
		t.Fatalf("지침 파일이 바뀌었습니다: %q", b)
	}

	c := candidate(t, s, "가")
	stale, err := s.SubmitChange(ProposalInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{c.ID}}, Who{Actor: ActorAutomation})
	if err != nil || !stale.Applied {
		t.Fatal(stale, err)
	}
	// 하루 정리 통로의 자동화는 되돌리지 못한다(쓰기 정책 표의 되돌리기 칸). 사람이 부른 대기열 정리는 된다.
	out, err = s.SubmitChange(ProposalInput{Kind: ProposalRevert, Title: "되돌리기", Payload: Payload{LedgerID: stale.LedgerID}}, Who{Actor: ActorAutomation})
	if err != nil || out.Applied || out.Reason == "" {
		t.Fatalf("revert by the daily channel %+v %v", out, err)
	}
	out, err = s.SubmitChange(ProposalInput{Kind: ProposalRevert, Title: "되돌리기", Payload: Payload{LedgerID: stale.LedgerID}}, Who{Actor: ActorAutomation, Channel: ChannelCLI})
	if err != nil || !out.Applied {
		t.Fatalf("revert auto %+v %v", out, err)
	}
	if got, _ := s.Get(c.ID); got.State != StateCurrent {
		t.Fatalf("되돌린 낡음: %s", got.State)
	}
	userLine := approveEdit(t, s, c.ID, "사람이 고친 가")
	// 사람이 한 변경도 정책이 허락한 통로면 되돌린다(「사람만 되돌림」 제한을 걷어냄, 명세 10절).
	out, err = s.SubmitChange(ProposalInput{Kind: ProposalRevert, Title: "되돌리기", Payload: Payload{LedgerID: userLine}}, Who{Actor: ActorAutomation, Channel: ChannelCLI})
	if err != nil || !out.Applied || out.AskUser {
		t.Fatalf("revert human %+v %v", out, err)
	}
	noPending(t, s)
}

// Q-5: 재검토일이 지나도 대기 제안을 만들지 않는다. 날 지난 휘발 기억은 사용자 말이어도 자동 낡음이다(사용자 말 보호를
// 걷어냄, 명세 · orbit-mem 2판 6절).
func TestQ5_재검토와_휘발은_대기_제안을_만들지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	v, _ := s.Save(SaveInput{Kind: KindFact, Title: "이번 주 배포 동결", Retention: RetentionVolatile, TTLDays: 1, Source: Source{Kind: SourceSession}})
	d, _ := s.Save(SaveInput{Kind: KindRule, Title: "릴리스는 지시가 있을 때만", Topic: "릴리스", Retention: RetentionDurable, ReviewAfterDays: 5,
		Source: Source{Kind: SourceQuote, Excerpt: "릴리스는 내가 지시할게"}})
	vq, _ := s.Save(SaveInput{Kind: KindRule, Title: "오늘만 영어로", Topic: "답 언어", Retention: RetentionVolatile, TTLDays: 1,
		Source: Source{Kind: SourceQuote, Excerpt: "오늘만 영어로 답해"}})
	c.t = c.t.Add(6 * 24 * time.Hour)
	got, err := s.ReviewDue()
	if err != nil {
		t.Fatal(err)
	}
	if got.Expired != 2 {
		t.Fatalf("got %+v", got)
	}
	for _, id := range []string{v.ID, vq.ID} {
		if m, _ := s.Get(id); m.State != StateRemoved {
			t.Fatalf("volatile %s = %s", id, m.State)
		}
	}
	if m, _ := s.Get(d.ID); m.State != StateCurrent {
		t.Fatalf("%s = %s", d.ID, m.State)
	}
	noPending(t, s)
}

// Q-8: 쌓인 대기 제안을 모두 닫는다. 자동 규칙에 맞으면 적용하고(settled), 아니면 메모를 남겨 닫는다(dropped). 행은 남는다.
// 후보 확정과 사용자 말 규칙의 낡음도 자동 규칙에 맞는다(증거 확정·사용자 말 보호를 걷어냄, 명세 · orbit-mem 2판 6절).
func TestQ8_쌓인_대기를_정리한다(t *testing.T) {
	s, _ := newTestStore(t)
	rule := quoted(t, s, "사용자 규칙")
	a := candidate(t, s, "가")
	b := candidate(t, s, "나")
	pConfirm, _ := s.Propose(ProposalInput{Kind: ProposalConfirm, Title: "가 확정", MemoryIDs: []string{a.ID}})
	pLink, _ := s.Propose(ProposalInput{Kind: ProposalLink, Title: "잇기", MemoryIDs: []string{a.ID, b.ID}, Payload: Payload{Note: "basis: 같은 결정"}})
	pStale, _ := s.Propose(ProposalInput{Kind: ProposalStale, Title: "규칙 낡음", MemoryIDs: []string{rule.ID}})
	pDir, _ := s.Propose(ProposalInput{Kind: ProposalDirection, Title: "방향"})
	pRe, _ := s.Propose(ProposalInput{Kind: ProposalReclassify, Title: "나 재분류", MemoryIDs: []string{b.ID}, Payload: Payload{Kind: KindFact}})
	before, _ := s.Proposals("")

	res, err := s.DrainPending()
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 3 || res.Dropped != 2 || len(res.Items) != 5 { // 확정 제안은 스키마 8에서 할 것이 없어 닫힌다
		t.Fatalf("res %+v", res)
	}
	noPending(t, s)
	want := map[string]string{pConfirm.ID: StatusDropped, pLink.ID: StatusSettled, pStale.ID: StatusSettled, pDir.ID: StatusDropped, pRe.ID: StatusSettled}
	for id, st := range want {
		p, _ := s.GetProposal(id)
		if p.Status != st || !strings.HasPrefix(p.Note, "대기열 정리") {
			t.Fatalf("%s(%s): %s %q", id, p.Kind, p.Status, p.Note)
		}
	}
	if got, _ := s.Get(a.ID); got.State != StateCurrent || len(got.Links) != 1 {
		t.Fatalf("a %+v", got)
	}
	if got, _ := s.Get(b.ID); got.Kind != KindFact {
		t.Fatalf("b %+v", got)
	}
	if got, _ := s.Get(rule.ID); got.State != StateRemoved {
		t.Fatalf("rule %+v", got)
	}
	after, _ := s.Proposals("")
	if len(after) != len(before)+3 { // 옛 행은 남고, 적용한 셋은 자동 변경 행이 새로 생긴다(확정 제안은 닫힘)
		t.Fatalf("rows %d → %d", len(before), len(after))
	}
	again, err := s.DrainPending()
	if err != nil || len(again.Items) != 0 {
		t.Fatalf("again %+v %v", again, err)
	}
}

// 검토 지적 1: 미리 보기는 파일을 쓰는 되돌리기를 돌리지 않는다(사본 DB라도 파일은 실제 것이다).
func TestQ8_미리_보기는_파일을_되돌리지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	path := filepath.Join(t.TempDir(), "skills", "x", "SKILL.md")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte("옛\n"), 0o644)
	p, err := s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "스킬", Payload: Payload{Path: path, Content: "새\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	line := ledgerOf(t, s, p.ID)
	rp, err := s.Propose(ProposalInput{Kind: ProposalRevert, Title: "되돌리기", Payload: Payload{LedgerID: line.ID}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.DrainPendingWith(DrainOptions{Preview: true})
	if err != nil || len(res.Items) != 1 || res.Items[0].Status != DrainSkipped {
		t.Fatalf("res %+v %v", res, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "새\n" {
		t.Fatalf("미리 보기가 파일을 바꿨습니다: %q", b)
	}
	if p, _ := s.GetProposal(rp.ID); p.Status != StatusPending {
		t.Fatalf("미리 보기에서 건너뛴 것은 대기로 남는다: %+v", p)
	}
}

// 검토 지적 9: 대기 제안을 낸 뒤 바뀐 기억은 옛 고치기로 덮지 않는다.
func TestQ8_그_뒤_바뀐_기억은_옛_고치기로_덮지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	m := candidate(t, s, "옛 제목")
	p, _ := s.Propose(ProposalInput{Kind: ProposalEdit, Title: "고치기", MemoryIDs: []string{m.ID}, Payload: Payload{Title: "제안 제목"}})
	c.t = c.t.Add(time.Hour)
	title := "사람이 고친 제목"
	if _, err := s.Update(UpdateInput{ID: m.ID, Title: &title, Reason: "손으로"}); err != nil {
		t.Fatal(err)
	}
	res, err := s.DrainPending()
	if err != nil || res.Dropped != 1 {
		t.Fatalf("res %+v %v", res, err)
	}
	if got, _ := s.Get(m.ID); got.Title != title {
		t.Fatalf("덮었습니다: %s", got.Title)
	}
	if got, _ := s.GetProposal(p.ID); got.Status != StatusDropped {
		t.Fatalf("p %+v", got)
	}
}
