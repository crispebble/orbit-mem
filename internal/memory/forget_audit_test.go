package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func forgetHuman(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	if _, err := s.Forget(ForgetInput{IDs: ids, Who: Who{}}); err != nil {
		t.Fatal(err)
	}
}

// auditText joins every column of the ledger and the proposals, to look for a text that must be gone.
func auditText(t *testing.T, s *Store) string {
	t.Helper()
	var l, p string
	if err := s.DB().QueryRow(`SELECT COALESCE(group_concat(targets||observe||change||basis||before, char(10)),'') FROM ledger`).Scan(&l); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT COALESCE(group_concat(title||body||payload||memory_ids||note, char(10)),'') FROM proposals`).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return l + "\n" + p
}

func TestForgetAudit_지운_기억의_원장_줄은_남고_글이_비워진다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "비밀 제목 가")
	b := candidate(t, s, "남는 제목 나")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalMerge, Title: "합치기: 비밀 제목 가", Body: "비밀 본문",
		MemoryIDs: []string{a.ID, b.ID}, Payload: Payload{MergedTitle: "합친 것", MergedBody: "본문"}}))
	if err != nil {
		t.Fatal(err)
	}
	lines := countOf(t, s, `SELECT COUNT(*) FROM ledger`)
	forgetHuman(t, s, a.ID)

	if got := countOf(t, s, `SELECT COUNT(*) FROM ledger`); got != lines {
		t.Fatalf("원장 줄 %d → %d", lines, got)
	}
	e, err := s.LedgerEntry(res.LedgerID)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(forgetLedgerChange, a.ID)
	if e.Change != want || e.Basis != want {
		t.Fatalf("change=%q basis=%q", e.Change, e.Basis)
	}
	for _, m := range e.Before.Memories {
		if m.ID == a.ID {
			t.Fatal("지운 기억의 스냅숏이 남았습니다")
		}
	}
	if len(e.Before.Memories) != 1 || e.Before.Memories[0].ID != b.ID {
		t.Fatalf("남은 스냅숏 = %+v", e.Before.Memories)
	}
	if len(e.Before.Created) != 1 || !slices.Contains(e.Targets, a.ID) {
		t.Fatalf("created=%v targets=%v", e.Before.Created, e.Targets)
	}
	if !slices.Equal(e.Before.Forgotten, []string{a.ID}) {
		t.Fatalf("forgotten = %v", e.Before.Forgotten)
	}
	p, err := s.GetProposal(e.ProposalID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != fmt.Sprintf(forgetProposalTitle, a.ID) || p.Body != "" {
		t.Fatalf("title=%q body=%q", p.Title, p.Body)
	}
	if mustJSON(t, p.Payload) != "{}" {
		t.Fatalf("payload = %+v", p.Payload)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM proposals WHERE id=? AND payload='{}'`, e.ProposalID); n != 1 {
		t.Fatal("payload가 빈 JSON 객체가 아닙니다")
	}
	if text := auditText(t, s); strings.Contains(text, "비밀 제목 가") || strings.Contains(text, "비밀 본문") {
		t.Fatalf("글이 남았습니다: %s", text)
	}
}

func TestForgetAudit_대체_표시만_담긴_원장_줄도_찾는다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "옛 판 에이")
	b := candidate(t, s, "대체한 비")
	if _, err := s.AutoApply(auto(AutoInput{Kind: ProposalSupersede, Title: "에이를 비가 대체", MemoryIDs: []string{a.ID, b.ID}})); err != nil {
		t.Fatal(err)
	}
	edit := approveEdit(t, s, a.ID, "고친 에이") // 이 줄의 스냅숏 A에만 supersededBy가 B로 담긴다
	e, _ := s.LedgerEntry(edit)
	if !slices.Equal(e.Targets, []string{a.ID}) || !strings.Contains(mustJSON(t, e.Before), `"supersededBy":"`+b.ID+`"`) {
		t.Fatalf("준비가 어긋났습니다: targets=%v before=%s", e.Targets, mustJSON(t, e.Before))
	}
	forgetHuman(t, s, b.ID)

	e, _ = s.LedgerEntry(edit)
	if raw := mustJSON(t, e.Before); strings.Contains(raw, "supersededBy") || len(e.Before.Memories) != 0 {
		t.Fatalf("대체 표시가 남았습니다: %s", raw)
	}
	if !slices.Contains(e.Before.Forgotten, b.ID) {
		t.Fatalf("forgotten = %v", e.Before.Forgotten)
	}
	// 옛 판 A의 version은 B를 지워도 그대로다: 되돌려 superseded_by=B가 되살아나면 안 된다.
	n := countOf(t, s, `SELECT COUNT(*) FROM proposals`)
	if _, err := s.RevertChange(edit, Who{}, "되돌려"); !errors.Is(err, ErrLedgerForgotten) {
		t.Fatalf("RevertChange = %v", err)
	}
	if got := countOf(t, s, `SELECT COUNT(*) FROM proposals`); got != n {
		t.Fatal("거절했는데 제안 줄이 늘었습니다")
	}
	if got, _ := s.Get(a.ID); got.SupersededBy != "" {
		t.Fatalf("superseded_by = %q", got.SupersededBy)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestForgetAudit_되돌림_제안과_이어진_원장_줄도_비운다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "되돌릴 비밀 제목")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음: 되돌릴 비밀 제목", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	rev, err := s.RevertChange(res.LedgerID, Who{}, "비밀 제목 사유")
	if err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, a.ID)

	if text := auditText(t, s); strings.Contains(text, "되돌릴 비밀 제목") {
		t.Fatalf("제목이 남았습니다: %s", text)
	}
	for _, id := range []string{res.LedgerID, rev.LedgerID} {
		e, err := s.LedgerEntry(id)
		if err != nil || e.Change != fmt.Sprintf(forgetLedgerChange, a.ID) {
			t.Fatalf("%s: %q %v", id, e.Change, err)
		}
	}
	if first, _ := s.LedgerEntry(res.LedgerID); first.RevertedBy != rev.LedgerID {
		t.Fatalf("reverted_by = %q", first.RevertedBy)
	}
}

func TestForgetAudit_감사_목록에_지운_기억의_제목과_본문이_없다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "감사 비밀 제목")
	b := candidate(t, s, "감사 남는 제목")
	if _, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음: 감사 비밀 제목", Body: "감사 비밀 본문", MemoryIDs: []string{a.ID}})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음: 남는", MemoryIDs: []string{b.ID}})); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Audit(AuditFilter{})
	forgetHuman(t, s, a.ID)
	after, err := s.Audit(AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Changes) != len(before.Changes) || len(after.Changes) != 2 {
		t.Fatalf("항목 %d → %d", len(before.Changes), len(after.Changes))
	}
	raw := mustJSON(t, after)
	if strings.Contains(raw, "감사 비밀 제목") || strings.Contains(raw, "감사 비밀 본문") {
		t.Fatalf("감사 목록에 글이 남았습니다: %s", raw)
	}
}

func TestForgetAudit_자동_되돌림_사건의_제목을_비우고_ledgerId는_둔다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "사건 비밀 제목")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음: 사건 비밀 제목", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	// 해로움 자동 되돌림은 2판에서 걷어냈다: 앞 판이 남긴 사건이 DB에 남아 있다.
	if err := s.RecordEvent(Event{Kind: EventAutoReverted}, map[string]any{"ledgerId": res.LedgerID, "title": "낡음: 사건 비밀 제목"}); err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, a.ID)

	evs, err := s.Events(EventFilter{FromDay: "2000-01-01", ToDay: "2100-01-01", KindPrefix: EventAutoReverted})
	if err != nil || len(evs) != 1 {
		t.Fatalf("사건 %d건 %v", len(evs), err)
	}
	var data struct {
		LedgerID string `json:"ledgerId"`
		Title    string `json:"title"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, evs[0].Data)), &data); err != nil {
		t.Fatal(err)
	}
	if data.LedgerID != res.LedgerID || strings.Contains(data.Title, "사건 비밀 제목") {
		t.Fatalf("data = %+v", data)
	}
}

func TestForgetAudit_지운_기억이_든_원장_줄을_되돌리면_까닭을_알리고_제안_줄이_안_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "거절 대상")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, a.ID)
	n := countOf(t, s, `SELECT COUNT(*) FROM proposals`)
	_, err = s.RevertChange(res.LedgerID, Who{}, "되돌려")
	if !errors.Is(err, ErrLedgerForgotten) || !strings.Contains(err.Error(), a.ID) {
		t.Fatalf("err = %v", err)
	}
	if got := countOf(t, s, `SELECT COUNT(*) FROM proposals`); got != n {
		t.Fatalf("제안 줄 %d → %d", n, got)
	}
}

// 관찰 대상으로만 담긴 기억을 지워도 그 줄이 「지운 기억이 든 줄」이 되지 않아 파일 되돌리기가 된다.
func TestForgetAudit_관찰_대상으로만_담긴_원장_줄은_지운_기억으로_막히지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	m := candidate(t, s, "관찰만 하는 기억")
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(path, []byte("옛 지침\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "지침 고치기: 관찰만 하는 기억", MemoryIDs: []string{m.ID}, Payload: Payload{Path: path, Content: "새 지침\n"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := s.LedgerEntry(res.LedgerID); !slices.Equal(e.Observe, []string{m.ID}) || slices.Contains(e.Targets, m.ID) {
		t.Fatalf("준비가 어긋났습니다: targets=%v observe=%v", e.Targets, e.Observe)
	}
	forgetHuman(t, s, m.ID)

	e, _ := s.LedgerEntry(res.LedgerID)
	if e.Change != fmt.Sprintf(forgetLedgerChange, m.ID) || len(e.Before.Forgotten) != 0 {
		t.Fatalf("change=%q forgotten=%v", e.Change, e.Before.Forgotten)
	}
	if _, err := s.RevertChange(res.LedgerID, Who{}, "되돌려"); err != nil {
		t.Fatalf("RevertChange = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "옛 지침\n" {
		t.Fatalf("파일 = %q", got)
	}
}

func TestForgetAudit_하루_정리는_끝까지_돈다(t *testing.T) {
	s, c := newTestStore(t)
	a := candidate(t, s, "정리 대상")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE ledger SET verdict=? WHERE id=?`, VerdictHarmful, res.LedgerID); err != nil {
		t.Fatal(err)
	}
	// 30일 지난 저장 재시도 줄: Tidy의 마지막 단계가 지우면 뒤 단계까지 돈 것이다.
	if _, err := s.DB().Exec(`INSERT INTO save_requests(key, args_hash, memory_id, action, at) VALUES('k','h','x','save','1')`); err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, a.ID)
	c.t = c.t.Add(time.Hour)

	// 해로움 판정·자동 되돌림은 걷어냈다: 지운 기억이 든 해로운 줄이 있어도 하루 정리는 오류 없이 끝까지 돈다.
	r := s.Tidy(TidyOptions{})
	if len(r.Errors) != 0 || r.Reverted != 0 {
		t.Fatalf("Errors = %v", r.Errors)
	}
	if e, _ := s.LedgerEntry(res.LedgerID); e.RevertedBy != "" {
		t.Fatal("하루 정리가 되돌렸다")
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM save_requests`); n != 0 {
		t.Fatalf("뒤 단계가 돌지 않았습니다: save_requests %d", n)
	}
	if again := s.Tidy(TidyOptions{}); len(again.Errors) != 0 {
		t.Fatalf("같은 줄 오류가 되풀이됩니다: %v", again.Errors)
	}
}

func TestForgetAudit_여러_기억에_걸친_제안은_남은_기억의_감사_항목이_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "함께 비밀 제목")
	b := candidate(t, s, "함께 남는 제목")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalLink, Title: "잇기: 함께 비밀 제목", MemoryIDs: []string{a.ID, b.ID}, Payload: Payload{Note: "같은 결정"}}))
	if err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, a.ID)

	audit, err := s.Audit(AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ch := range audit.Changes {
		if ch.LedgerID == res.LedgerID {
			found = slices.Contains(ch.Targets, b.ID) && !strings.Contains(ch.Title, "함께 비밀 제목")
		}
	}
	if !found {
		t.Fatalf("남은 기억의 감사 항목이 없습니다: %+v", audit.Changes)
	}
	if got := countOf(t, s, `SELECT COUNT(*) FROM proposals WHERE id=? AND instr(memory_ids, ?)>0 AND instr(memory_ids, ?)>0`, res.Proposal.ID, a.ID, b.ID); got != 1 {
		t.Fatal("제안의 memory_ids에서 id가 사라졌습니다")
	}
}

func TestForgetAudit_대기_중인_제안은_닫는다(t *testing.T) {
	s, c := newTestStore(t)
	a := candidate(t, s, "대기 비밀 제목")
	b := candidate(t, s, "대기 다른 제목")
	pa, err := s.Propose(ProposalInput{Kind: ProposalConfirm, Title: "확정: 대기 비밀 제목", MemoryIDs: []string{a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := s.Propose(ProposalInput{Kind: ProposalConfirm, Title: "확정: 대기 다른 제목", MemoryIDs: []string{b.ID}})
	if err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, a.ID)

	got, err := s.GetProposal(pa.ID)
	if err != nil || got.Status != StatusDropped || got.Title != fmt.Sprintf(forgetProposalTitle, a.ID) {
		t.Fatalf("pa = %+v %v", got, err)
	}
	if got.DecidedAt != c.now().UnixMilli() {
		t.Fatalf("decided_at = %d, 지금 %d", got.DecidedAt, c.now().UnixMilli())
	}
	if other, _ := s.GetProposal(pb.ID); other.Status != StatusPending || other.Title != "확정: 대기 다른 제목" {
		t.Fatalf("다른 제안이 건드려졌습니다: %+v", other)
	}
}

// 관찰 대상으로만 담긴 줄을 되돌린 줄은 observe가 비어 id가 글에 없다: 이어진 줄로만 대상이 된다.
func TestForgetAudit_이어진_되돌림_줄은_id가_글에_없어도_비운다(t *testing.T) {
	s, _ := newTestStore(t)
	m := candidate(t, s, "관찰 연결 비밀 제목")
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(path, []byte("옛 지침\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "지침 고치기: 관찰 연결 비밀 제목", MemoryIDs: []string{m.ID}, Payload: Payload{Path: path, Content: "새 지침\n"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	// 파일 줄의 되돌림은 앞 판이 남긴 것이다(2판은 파일 줄을 되돌리지 않는다, 계획 P-1).
	rev := DecideResult{LedgerID: "l-old-revert"}
	if err := insertLedgerTx(s.DB(), LedgerEntry{ID: rev.LedgerID, At: 1, Day: "2026-11-01", ProposalKind: ProposalRevert, TargetKind: TargetInstruction,
		Targets: []string{path}, RevertOf: res.LedgerID, Change: "파일: " + path}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE ledger SET reverted_by=? WHERE id=?`, rev.LedgerID, res.LedgerID); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM ledger WHERE id=? AND instr(targets||observe||before, ?)>0`, rev.LedgerID, m.ID); n != 0 {
		t.Fatal("준비가 어긋났습니다: 되돌림 줄에 id가 있습니다")
	}
	forgetHuman(t, s, m.ID)

	if text := auditText(t, s); strings.Contains(text, "관찰 연결 비밀 제목") {
		t.Fatalf("제목이 남았습니다: %s", text)
	}
	if e, _ := s.LedgerEntry(rev.LedgerID); e.Change != fmt.Sprintf(forgetLedgerChange, m.ID) {
		t.Fatalf("change = %q", e.Change)
	}
}

// 파일 변경 줄의 되돌림 제안은 memory_ids가 비어 있고 원장 줄 없이도 남는다(대기 중이거나 적용에 실패한 것):
// 그 줄을 가리키는 payload.ledgerId로 찾는다.
func TestForgetAudit_원장_줄_없는_되돌림_제안도_비운다(t *testing.T) {
	s, _ := newTestStore(t)
	m := candidate(t, s, "고아 비밀 제목")
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(path, []byte("옛 지침\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ap, err := s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "지침 고치기", MemoryIDs: []string{m.ID}, Payload: Payload{Path: path, Content: "새 지침\n"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(DecideInput{ID: ap.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Propose(ProposalInput{Kind: ProposalRevert, Title: "되돌림: 고아 비밀 제목", Body: "고아 비밀 본문", Payload: Payload{LedgerID: res.LedgerID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.MemoryIDs) != 0 {
		t.Fatalf("준비가 어긋났습니다: memory_ids = %v", p.MemoryIDs)
	}
	forgetHuman(t, s, m.ID)

	got, err := s.GetProposal(p.ID)
	if err != nil || got.Status != StatusDropped || got.Title != fmt.Sprintf(forgetProposalTitle, m.ID) || got.Body != "" {
		t.Fatalf("got = %+v %v", got, err)
	}
}

func TestForgetAudit_깨진_before가_든_원장_줄이_있어도_지우고_그_줄은_되돌릴_수_없다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "깨진 줄의 기억")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE ledger SET before=? WHERE id=?`, "{깨짐 "+a.ID, res.LedgerID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Forget(ForgetInput{IDs: []string{a.ID}, Who: Who{}}); err != nil {
		t.Fatalf("깨진 줄 때문에 지우지 못했습니다: %v", err)
	}
	if _, err := s.Get(a.ID); err == nil {
		t.Fatal("기억이 남았습니다")
	}
	var change, before string
	if err := s.DB().QueryRow(`SELECT change, before FROM ledger WHERE id=?`, res.LedgerID).Scan(&change, &before); err != nil {
		t.Fatal(err)
	}
	if change != fmt.Sprintf(forgetLedgerChange, a.ID) || before != `{"forgotten":["`+a.ID+`"]}` {
		t.Fatalf("change=%q before=%q", change, before)
	}
	if _, err := s.RevertChange(res.LedgerID, Who{}, "되돌려"); !errors.Is(err, ErrLedgerForgotten) {
		t.Fatalf("RevertChange = %v", err)
	}
}

func TestRevert_적용_직전에_원장_줄을_다시_읽어_지운_기억이_든_줄은_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	a := candidate(t, s, "지울 기억")
	res, err := s.AutoApply(auto(AutoInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{a.ID}}))
	if err != nil {
		t.Fatal(err)
	}
	// Forget이 끼어든 뒤의 되돌리기: Revert는 쓰기 트랜잭션 안에서 줄을 읽고 다시 본다.
	forgetHuman(t, s, a.ID)
	r, err := s.Revert(res.LedgerID, Who{})
	if !errors.Is(err, ErrLedgerForgotten) {
		t.Fatalf("revert = %v", err)
	}
	if len(r.Changed) != 0 {
		t.Fatalf("바뀐 기억 %v", r.Changed)
	}
}

// columnsWith are the columns of the whole DB that hold word, as table.column.
func columnsWith(t *testing.T, s *Store, word string) (found []string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	rows, err := s.DB().Query(`SELECT m.name, c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type='table' ORDER BY 1, 2`)
	must(t, err)
	var columns [][2]string
	for rows.Next() {
		var c [2]string
		must(t, rows.Scan(&c[0], &c[1]))
		columns = append(columns, c)
	}
	must(t, rows.Close())
	for _, c := range columns {
		if countOf(t, s, fmt.Sprintf(`SELECT COUNT(*) FROM "%s" WHERE instr(CAST("%s" AS TEXT), ?)>0`, c[0], c[1]), word) > 0 {
			found = append(found, c[0]+"."+c[1])
		}
	}
	return found
}

// 지운 기억의 글은 일부러 두는 칸에만 남는다: 다른 기억의 판 이력에 적힌 제목(README.md 「지우지 않는 것」).
func TestForget_지운_기억의_글은_다른_기억의_판_이력에만_남는다(t *testing.T) {
	const word = "쀍쓩뙗"
	s, c := newTestStore(t)
	quoteSave(t, s, "옛 글", "자리")
	other := quoteSave(t, s, "다른 글", "다른 자리")
	w := Who{Actor: ActorAI, Session: "S", Host: "claude"}
	c.t = c.t.Add(time.Minute)
	m, err := s.Save(SaveInput{Kind: KindRule, Title: word + " 제목", Body: word + " 본문", Topic: "자리", Tags: []string{word}, Aliases: []string{word + " 별칭"},
		Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: word + " 발췌"}, Who: w, Session: "S"})
	must(t, err)
	body := word + " 고친 본문"
	_, err = s.Update(UpdateInput{ID: m.ID, Body: &body, Who: w, Action: "edit", Reason: word + " 까닭"})
	must(t, err)
	_, _, err = s.Link(LinkInput{From: m.ID, To: other.ID, Origin: LinkOriginAI, Note: word})
	must(t, err)
	_, err = s.FlagConflict(other.ID, m.ID, word, w)
	must(t, err)
	must(t, s.RecordCorrection(CorrectionInput{Quote: word, TargetKind: TargetKindMemory, Target: m.ID}))
	for _, decision := range []string{"reject", ""} {
		p, err := s.Propose(ProposalInput{Kind: ProposalEdit, Title: word + decision, Body: word, MemoryIDs: []string{m.ID}, Payload: Payload{Body: word + decision}})
		must(t, err)
		if decision != "" {
			_, err = s.Decide(DecideInput{ID: p.ID, Decision: decision, Note: word + " 메모"})
			must(t, err)
		}
	}
	if found := columnsWith(t, s, word); len(found) < 15 {
		t.Fatalf("준비: 글이 든 칸이 모자라다: %q", found)
	}
	forgetHuman(t, s, m.ID)
	if found := columnsWith(t, s, word); !slices.Equal(found, []string{"memory_versions.reason", "memory_versions.snapshot"}) {
		t.Errorf("지운 글이 남은 칸: %q", found)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM proposals WHERE status=? AND note<>''`, StatusRejected); n != 1 {
		t.Errorf("결정의 메모가 있었다는 것도 없어졌다")
	}
}
