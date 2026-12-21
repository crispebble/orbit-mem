package memory

import (
	"testing"
	"time"
)

// L-1(명세 · orbit-mem 기억 정확성과 회상 품질 개선): 마지막 확인 뒤 90일이 지나면 재검토 후보다. 확인은 생성, 수정,
// 다른 세션에서 다시 나옴, 사용자 확인이다. 같은 세션에서 다시 나온 것·조회·주입, 그리고 사용자 말 없는 AI의 수정은 확인이
// 아니다. 마지막 확인은 재검토일(review_at)이 기억한다: 확인일 때만 재검토일이 밀린다.

const reviewWindow = 90 * 24 * time.Hour

func reviewAtOf(t *testing.T, s *Store, id string) int64 {
	t.Helper()
	return stateOf(t, s, id).ReviewAt
}

func TestFreshness_마지막_확인_90일_뒤면_보통_기억도_재검토_후보다(t *testing.T) {
	s, c := newTestStore(t)
	cand, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "배포 전에 린트를 돌린다", ""), "sess-a"))
	conf, _ := mustSave(t, s, userSays(KindRule, "답은 한글 존댓말로", ""))
	if cand.Retention != RetentionNormal || conf.Retention != RetentionNormal {
		t.Fatal("보통 기억이어야 합니다")
	}
	for _, m := range []Memory{cand, conf} {
		got := stateOf(t, s, m.ID)
		if got.Freshness(c.t.Add(reviewWindow-time.Hour)) != FreshOK {
			t.Fatalf("%s: 90일 전인데 재검토 후보입니다", m.ID)
		}
		if got.Freshness(c.t.Add(reviewWindow+time.Hour)) != FreshReviewDue {
			t.Fatalf("%s: 90일이 지났는데 재검토 후보가 아닙니다", m.ID)
		}
	}
	// 휘발 기억은 재검토 대상이 아니다(만료가 있다).
	vol := aiLearns(KindFact, "오늘만 열린 배포 창", "")
	vol.Retention = RetentionVolatile
	v, _ := mustSave(t, s, vol)
	if got := v.Freshness(c.t.Add(reviewWindow + time.Hour)); got != FreshExpired {
		t.Fatalf("휘발 기억 = %q", got)
	}
	// 재검토일이 비어 있는 기억(후보·확정이 아닌 상태에서 돌아온 것)은 마지막으로 고친 시각 + 90일이 기본이다.
	if _, err := s.db.Exec(`UPDATE memories SET review_at=0 WHERE id=?`, conf.ID); err != nil {
		t.Fatal(err)
	}
	got := stateOf(t, s, conf.ID)
	if got.ReviewAt != 0 || got.Freshness(c.t.Add(reviewWindow-time.Hour)) != FreshOK || got.Freshness(c.t.Add(reviewWindow+time.Hour)) != FreshReviewDue {
		t.Fatalf("재검토일이 없을 때의 기본값: review=%d", got.ReviewAt)
	}
	// 시각을 모르는 기억(UpdatedAt 0)은 낡았다고 하지 않는다.
	if (Memory{}).Freshness(time.Now()) != FreshOK {
		t.Fatal("빈 기억이 재검토 후보입니다")
	}
}

// N-5(명세 · orbit-mem 2판 6절 「모든 수정·다시 저장을 확인으로 센다」): 같은 제목의 다시 저장은 세션이 같든(하위 에이전트·세션을
// 모르는 저장 포함) 다르든, 사용자 말이든 AI든 재검토일을 지금 + 90일로 민다. 조회는 밀지 않는다.
func TestSight_다시_저장은_세션과_상관없이_재검토일을_민다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 전에 린트를 돌린다", "")
	first, _ := mustSave(t, s, inSession(in, "sess-a"))
	for i, session := range []string{"sess-a", "sess-a/agent-1", "", "sess-b", "sess-b"} {
		c.t = c.t.Add(40 * 24 * time.Hour)
		mustSave(t, s, inSession(in, session))
		if got, want := reviewAtOf(t, s, first.ID), c.t.UnixMilli()+90*day; got != want {
			t.Fatalf("%d번째(%q): 재검토일 %d, want %d", i, session, got, want)
		}
	}
	at := reviewAtOf(t, s, first.ID)
	c.t = c.t.Add(time.Hour)
	if _, err := s.Get(first.ID); err != nil {
		t.Fatal(err)
	}
	if got := reviewAtOf(t, s, first.ID); got != at {
		t.Fatalf("조회가 재검토일을 밀었습니다: %d → %d", at, got)
	}
}

// N-5: 고침은 누가 하든(AI의 별칭·태그·도구·본문 고침, 사용자 말과 함께 준 고침, 사람의 고침) 재검토일을 지금 + 90일로 민다.
// 바뀐 것이 없는 고침은 판을 올리지 않으므로 밀지 않는다.
func TestUpdate_모든_수정은_재검토일을_민다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "배포 전에 린트를 돌린다", ""), "sess-a"))
	aliases, tags, tools, body := []string{"lint"}, []string{"배포"}, []string{"Bash"}, "배포 전 린트와 포맷을 돌린다"
	title := "배포 전에 린트와 포맷을 돌린다"
	for i, u := range []UpdateInput{
		{ID: m.ID, Aliases: &aliases, Who: Who{Actor: ActorAI}},
		{ID: m.ID, Tags: &tags, Who: Who{Actor: ActorAI}},
		{ID: m.ID, Tools: &tools, Who: Who{Actor: ActorAI}},
		{ID: m.ID, Body: &body, Who: Who{Actor: ActorAI}},
		{ID: m.ID, Title: &title, Who: Who{Actor: ActorAI, UserQuote: "린트와 포맷 둘 다 돌려"}},
		{ID: m.ID, Body: &title, Who: Who{Actor: ActorUser}},
	} {
		c.t = c.t.Add(20 * 24 * time.Hour)
		if _, err := s.Update(u); err != nil {
			t.Fatal(err)
		}
		if got, want := reviewAtOf(t, s, m.ID), c.t.UnixMilli()+90*day; got != want {
			t.Fatalf("%d번째 고침: 재검토일 %d, want %d", i, got, want)
		}
	}
	at := reviewAtOf(t, s, m.ID)
	c.t = c.t.Add(20 * 24 * time.Hour)
	if _, err := s.Update(UpdateInput{ID: m.ID, Body: &title, Who: Who{Actor: ActorAI}}); err != nil {
		t.Fatal(err)
	}
	if got := reviewAtOf(t, s, m.ID); got != at {
		t.Fatalf("바뀐 것 없는 고침이 재검토일을 밀었습니다: %d → %d", at, got)
	}
}

func TestProposal_감사_목록에서_유지로_정하면_재검토일이_밀린다(t *testing.T) {
	s, c := newTestStore(t)
	old, _ := mustSave(t, s, userSays(KindFact, "릴리스는 금요일 오후에 나간다", "릴리스 요일"))
	cand, _ := mustSave(t, s, inSession(aiLearns(KindFact, "릴리스는 화요일에 나간다", "릴리스 화요일"), "sess-a"))
	start := reviewAtOf(t, s, old.ID)
	c.t = c.t.Add(60 * 24 * time.Hour)
	flag, err := s.FlagConflict(cand.ID, old.ID, "시험", Who{Actor: ActorAI})
	if err != nil {
		t.Fatal(err)
	}
	// 사람이 아닌 쪽이 사용자 말 없이 닫으면 확인이 아니다.
	if err := s.ResolveFlag(flag.ID, "dismissed", Who{Actor: ActorAI}); err != nil {
		t.Fatal(err)
	}
	if got := reviewAtOf(t, s, old.ID); got != start {
		t.Fatalf("AI가 닫은 표시가 재검토일을 밀었습니다: %d → %d", start, got)
	}
	flag2, err := s.FlagConflict(cand.ID, old.ID, "또", Who{Actor: ActorAI})
	if err != nil {
		t.Fatal(err)
	}
	// 사용자가 유지로 닫으면 유지하기로 한 쪽(어긋나는 새 것이 아닌 옛 기억)의 재검토일이 밀린다.
	candBefore := reviewAtOf(t, s, cand.ID)
	if err := s.ResolveFlag(flag2.ID, "dismissed", Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	if got, want := reviewAtOf(t, s, old.ID), c.t.UnixMilli()+90*day; got != want {
		t.Fatalf("유지로 정함: 재검토일 %d, want %d", got, want)
	}
	if got := reviewAtOf(t, s, cand.ID); got != candBefore {
		t.Fatal("어긋나는 새 후보까지 확인으로 셌습니다")
	}
}

func TestProposal_낡음_제안을_거절하면_그_기억을_유지한_것이라_재검토일이_밀린다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := mustSave(t, s, userSays(KindFact, "릴리스는 금요일 오후에 나간다", ""))
	c.t = c.t.Add(60 * 24 * time.Hour)
	p, err := s.Propose(ProposalInput{Kind: ProposalStale, Title: "낡았나", MemoryIDs: []string{m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(DecideInput{ID: p.ID, Decision: "reject", Note: "아직 맞다"}); err != nil {
		t.Fatal(err)
	}
	if got, want := reviewAtOf(t, s, m.ID), c.t.UnixMilli()+90*day; got != want {
		t.Fatalf("재검토일 %d, want %d", got, want)
	}
	if got := stateNow(t, s, m.ID); got != StateCurrent {
		t.Fatalf("상태 %s", got)
	}
}

// 상태를 바꾸는 기계적 쓰기(낡음 표시, 되살림)는 확인이 아니다.
func TestReviewAt_기계적_쓰기는_재검토일을_밀지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "배포 전에 린트를 돌린다", ""), "sess-a"))
	start := reviewAtOf(t, s, m.ID)
	c.t = c.t.Add(40 * 24 * time.Hour)
	if _, err := s.SetState(m.ID, StateSuperseded, "시험"); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(10 * 24 * time.Hour)
	if _, err := s.SetState(m.ID, StateCurrent, "되살림"); err != nil {
		t.Fatal(err)
	}
	if got := reviewAtOf(t, s, m.ID); got != start {
		t.Fatalf("상태 전이가 재검토일을 밀었습니다: %d → %d", start, got)
	}
}

// L-1: 재검토함(Reviewed)은 사용자 확인이다. 사람이 아니고 사용자 말도 없으면 거절하고, 사용자 말 기억이어도 마찬가지다.
// reviewed는 아무나 한다(명세 · orbit-mem 2판 6절): AI가 사용자 말 없이 해도 재검토일이 밀린다.
func TestReviewed_AI도_사용자_말_없이_한다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := mustSave(t, s, userSays(KindFact, "릴리스는 금요일 오후에 나간다", ""))
	c.t = c.t.Add(95 * 24 * time.Hour)
	if got := stateOf(t, s, m.ID); got.Freshness(c.t) != FreshReviewDue {
		t.Fatalf("재검토 후보가 아닙니다: %s", got.Freshness(c.t))
	}
	if _, err := s.Reviewed(m.ID, Who{Actor: ActorAI}); err != nil {
		t.Fatalf("AI의 reviewed: %v", err)
	}
	if got, want := reviewAtOf(t, s, m.ID), c.t.UnixMilli()+90*day; got != want {
		t.Fatalf("재검토일 %d, want %d", got, want)
	}
}

// 낡음 제안 거절은 지금 규칙대로 되고, 유지로 치는 것(재검토일을 미는 것)은 사람이거나 사용자 말이 있을 때뿐이다.
func TestProposal_낡음_제안_거절은_AI가_사용자_말_없이_하면_재검토일을_밀지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := mustSave(t, s, userSays(KindFact, "릴리스는 금요일 오후에 나간다", ""))
	start := reviewAtOf(t, s, m.ID)
	c.t = c.t.Add(60 * 24 * time.Hour)
	p, err := s.Propose(ProposalInput{Kind: ProposalStale, Title: "낡았나", MemoryIDs: []string{m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "reject", Note: "아니다", Who: Who{Actor: ActorAI}})
	if err != nil || res.Proposal.Status != StatusRejected {
		t.Fatalf("거절 자체는 그대로여야 합니다: %v %+v", err, res.Proposal)
	}
	if got := reviewAtOf(t, s, m.ID); got != start {
		t.Fatalf("AI의 거절이 재검토일을 밀었습니다: %d → %d", start, got)
	}
	m2, _ := mustSave(t, s, userSays(KindFact, "배포는 화요일에도 한다", ""))
	c.t = c.t.Add(40 * 24 * time.Hour)
	p2, err := s.Propose(ProposalInput{Kind: ProposalStale, Title: "또 낡았나", MemoryIDs: []string{m2.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(DecideInput{ID: p2.ID, Decision: "reject", Who: Who{Actor: ActorAI, UserQuote: "아직 맞아"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := reviewAtOf(t, s, m2.ID), c.t.UnixMilli()+90*day; got != want {
		t.Fatalf("사용자 말이 있는 거절: %d, want %d", got, want)
	}
}

// 합치기 승인으로 만든 새 기억: 자동 적용이면 원본의 가장 이른 재검토일을 잇고, 사람이 승인하면 확인이라 새 90일이다.
func TestProposal_합치기로_만든_기억의_재검토일은_자동이면_원본에서_잇고_사람이_승인하면_새로_센다(t *testing.T) {
	s, c := newTestStore(t)
	a, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "첫째 교훈은 린트다", ""), "s1"))
	c.t = c.t.Add(20 * 24 * time.Hour)
	b, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "둘째 교훈은 시험이다", ""), "s1"))
	x, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "셋째 교훈은 포맷이다", ""), "s1"))
	y, _ := mustSave(t, s, inSession(aiLearns(KindLesson, "넷째 교훈은 벤치다", ""), "s1"))
	c.t = c.t.Add(40 * 24 * time.Hour)
	res, err := s.AutoApply(AutoInput{Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{a.ID, b.ID},
		Payload: Payload{MergedTitle: "린트와 시험", MergedBody: "합친 본문"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := reviewAtOf(t, s, res.Created), reviewAtOf(t, s, a.ID); got != want || want >= c.t.UnixMilli()+90*day {
		t.Fatalf("자동 합치기: 재검토일 %d, want 원본의 가장 이른 %d", got, want)
	}
	p, _ := s.Propose(ProposalInput{Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{x.ID, y.ID},
		Payload: Payload{MergedTitle: "포맷과 벤치", MergedBody: "합친 본문"}})
	res, err = s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := reviewAtOf(t, s, res.Created), c.t.UnixMilli()+90*day; got != want {
		t.Fatalf("사람의 승인: 재검토일 %d, want %d", got, want)
	}
}

// L-3: 세션 시작의 개수 줄이 가리키는 감사 목록에 재검토 후보가 보인다. 확인하면 빠진다.
func TestAudit_재검토_후보가_감사_목록에_보인다(t *testing.T) {
	s, c := newTestStore(t)
	a, _ := mustSave(t, s, userSays(KindRule, "답은 한글 존댓말로", ""))
	if got, err := s.Audit(AuditFilter{}); err != nil || got.ReviewDueCount != 0 || len(got.ReviewDue) != 0 {
		t.Fatalf("0건이어야 합니다: %+v %v", got.ReviewDue, err)
	}
	c.t = c.t.Add(reviewWindow + time.Hour)
	got, err := s.Audit(AuditFilter{})
	if err != nil || got.ReviewDueCount != 1 || len(got.ReviewDue) != 1 || got.ReviewDue[0].ID != a.ID || got.ReviewDue[0].ReviewAt != a.ReviewAt {
		t.Fatalf("재검토 후보 목록 %+v %v", got.ReviewDue, err)
	}
	if _, err := s.Reviewed(a.ID, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Audit(AuditFilter{}); got.ReviewDueCount != 0 {
		t.Fatalf("확인한 뒤에도 남았습니다: %+v", got.ReviewDue)
	}
}
