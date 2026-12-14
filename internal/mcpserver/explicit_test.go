package mcpserver

// 명시 지시(명세 U-11·U-12, 계획 ORBIT-96 T3): 사람이 스킬을 직접 친 턴과, AI가 directive로 사용자의 가장 최근 말을 지시로 대는 호출은
// 사용자 말 규칙·결정의 변경(U-1·U-8·U-9·U-10)이 묻지 않고 지나간다. 표시가 낡았거나 뒤에 사람 말이 있으면 지금처럼 묻는다.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/transcript"
)

// cloneTrail is a Transcript that follows a /clear: the conversation went on in cur, and a catch-up records
// what the person said while the turn ran (words, at when) in cur. fail is what the read reports when it cannot
// read the record to its end (ErrSessionUnsure, ErrNoRecord, a read error).
type cloneTrail struct {
	cur   string
	words string
	at    time.Time
	calls int
	fail  error
}

func (f *cloneTrail) CatchUp(s *memory.Store, host, session string) (bool, error) {
	_, err := f.CatchUpConfirmed(s, host, session)
	return err == nil, err
}

func (f *cloneTrail) CatchUpConfirmed(s *memory.Store, host, session string) (string, error) {
	f.calls++
	if f.fail != nil {
		return "", f.fail
	}
	cur := f.cur
	if cur == "" {
		cur = session
	}
	if f.words != "" {
		w := f.words
		f.words = ""
		if err := s.RecordUtterance(host, cur, w, f.at); err != nil {
			return "", err
		}
	}
	return cur, nil
}

func (f *cloneTrail) Current(_ *memory.Store, _, session string) (string, string, error) {
	if f.fail != nil {
		return "", "", f.fail
	}
	if f.cur == "" {
		return session, "", nil
	}
	return f.cur, "", nil
}

// plainTrail is a Transcript with only the old catch-up (it cannot say the record was read to its end).
type plainTrail struct{ fakeTrail }

const skillWords = "/orbit-mem:memory " + newRuleWords

func explicitEnv(t *testing.T, f *cloneTrail) (*quoteEnv, memory.Memory) {
	t.Helper()
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A", Transcript: f})
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	if old.State != memory.StateConfirmed {
		t.Fatalf("old %+v", old)
	}
	return e, old
}

// skillTurn is what the request hook does for the person's typed skill call in session.
func (e *quoteEnv) skillTurn(session string) {
	e.t.Helper()
	e.later()
	if err := e.s.RecordUtterance("claude", session, skillWords, e.now); err != nil {
		e.t.Fatal(err)
	}
	if err := e.s.MarkExplicitTurn("claude", session, e.now.UnixMilli(), skillWords); err != nil {
		e.t.Fatal(err)
	}
}

func (e *quoteEnv) proposalBodies() string {
	e.t.Helper()
	var b string
	if err := e.s.DB().QueryRow(`SELECT coalesce(group_concat(body, '|'), '') FROM proposals WHERE status='approved'`).Scan(&b); err != nil {
		e.t.Fatal(err)
	}
	return b
}

func TestExplicit_스킬_턴의_저장은_묻지_않고_바꾸며_원장에_남긴다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	e.skillTurn("A")
	out := e.save(newRule())
	if !out.Saved || !contains(out.Superseded, old.ID) {
		t.Fatalf("스킬 턴이 물었다: %+v", out)
	}
	if got := e.proposalBodies(); !strings.Contains(got, "명시 지시: 스킬") {
		t.Fatalf("원장에 명시 지시가 없다: %q", got)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestExplicit_표시_뒤의_사람_발언은_대화_기록을_따라잡아서라도_다시_묻는다(t *testing.T) {
	f := &cloneTrail{cur: "A"}
	e, old := explicitEnv(t, f)
	e.skillTurn("A")
	f.words, f.at = "아 그건 하지 마", e.now.Add(30*time.Second) // 턴 도중 보낸 글: 요청 훅을 거치지 않고 기록에만 있다
	out := e.save(newRule())
	if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != old.ID {
		t.Fatalf("따라잡은 뒤의 발언이 있는데 지나갔다: %+v", out)
	}
	if f.calls == 0 {
		t.Fatal("대화 기록을 따라잡지 않고 판정했다")
	}
}

func TestExplicit_표시가_1시간을_넘으면_묻는다(t *testing.T) {
	e, _ := explicitEnv(t, &cloneTrail{})
	e.skillTurn("A")
	e.now = e.now.Add(61 * time.Minute)
	if out := e.save(newRule()); out.Saved || len(out.Confirm) != 1 {
		t.Fatalf("1시간 넘은 표시가 지나갔다: %+v", out)
	}
}

func TestExplicit_표시도_지시도_없으면_지금처럼_묻는다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	e.heardIn("A", newRuleWords)
	out := e.save(newRule())
	if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != old.ID {
		t.Fatalf("묻지 않았다: %+v", out)
	}
}

func TestExplicit_clear로_이어진_대화는_두_세션을_함께_본다(t *testing.T) {
	f := &cloneTrail{cur: "B"}
	e, old := explicitEnv(t, f)
	e.skillTurn("B") // 훅은 지금 세션에만 쓴다
	if out := e.save(newRule()); !out.Saved || !contains(out.Superseded, old.ID) {
		t.Fatalf("clear 뒤 스킬 턴이 물었다: %+v", out)
	}
	// 처음 세션에 표시보다 늦은 발언이 남아 있으면(같은 대화) 닫는다.
	e2, _ := explicitEnv(t, &cloneTrail{cur: "B"})
	e2.skillTurn("B")
	e2.heardIn("A", "처음 세션의 늦은 말")
	if out := e2.save(newRule()); out.Saved {
		t.Fatalf("다른 세션의 늦은 발언을 무시했다: %+v", out)
	}
}

func TestExplicit_directive는_가장_최근_사람_말과_맞을_때만_지나간다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	e.heardIn("A", newRuleWords)
	// 최근 말이 아닌 옛 말
	e.heardIn("A", "다른 얘기인데 로그는 짧게")
	out := e.save(with(newRule(), "directive", true, "confirmQuote", newRuleWords, "resolve", resolveSupersede+":"+old.ID))
	if out.Saved || !hasWarning(out, "가장 최근") {
		t.Fatalf("옛 말이 지시로 지나갔다: %+v", out)
	}
	// 맞지 않는 문장
	out = e.save(with(newRule(), "directive", true, "confirmQuote", "아무도 안 한 말", "resolve", resolveSupersede+":"+old.ID))
	if out.Saved || !hasWarning(out, "가장 최근") {
		t.Fatalf("없는 문장이 지시로 지나갔다: %+v", out)
	}
	// 같은 말이 가장 최근이어도 directive 없이는(대기가 없으니) 묻는다. 지시 호출은 물은 적 없이도 지나간다.
	e2, old2 := explicitEnv(t, &cloneTrail{})
	e2.heardIn("A", newRuleWords)
	if out := e2.save(with(newRule(), "confirmQuote", newRuleWords, "resolve", resolveSupersede+":"+old2.ID)); out.Saved {
		t.Fatalf("directive 없이 지나갔다: %+v", out)
	}
	e, old = e2, old2
	out = e.save(with(newRule(), "directive", true, "confirmQuote", newRuleWords, "resolve", resolveSupersede+":"+old.ID))
	if !out.Saved || !contains(out.Superseded, old.ID) {
		t.Fatalf("가장 최근 말이 지나가지 못했다: %+v", out)
	}
	if got := e.proposalBodies(); !strings.Contains(got, "명시 지시: 말") {
		t.Fatalf("원장에 명시 지시가 없다: %q", got)
	}
}

func TestExplicit_directive는_따라잡은_더_늦은_말이_있으면_묻는다(t *testing.T) {
	f := &cloneTrail{cur: "A"}
	e, old := explicitEnv(t, f)
	e.heardIn("A", newRuleWords)
	f.words, f.at = "잠깐만 그건 아니야", e.now.Add(time.Minute) // 질문 카드 답: 기록에만 있다
	out := e.save(with(newRule(), "directive", true, "confirmQuote", newRuleWords, "resolve", resolveSupersede+":"+old.ID))
	if out.Saved {
		t.Fatalf("따라잡지 않아 옛 말이 최근으로 보였다: %+v", out)
	}
}

func TestExplicit_수정_낡음_지우기도_같은_문을_지난다(t *testing.T) {
	// 스킬 턴
	e, old := explicitEnv(t, &cloneTrail{})
	e.skillTurn("A")
	if got := e.updateErr(map[string]any{"id": old.ID, "action": "stale", "reason": "안 씀", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("스킬 턴의 낡음이 물었다: %s", got)
	}
	if got, _ := e.s.Get(old.ID); got.State != memory.StateStale {
		t.Fatalf("%+v", got)
	}
	// 말로 지시
	e2, old2 := explicitEnv(t, &cloneTrail{})
	e2.heardIn("A", "그 규칙은 이제 지워")
	if got := e2.forgetErr(map[string]any{"ids": []string{old2.ID}, "userQuote": "그 규칙은 이제 지워"}); !strings.Contains(got, "userQuote") {
		t.Fatalf("directive 없이 지웠다: %q", got)
	}
	if got := e2.forgetErr(map[string]any{"ids": []string{old2.ID}, "userQuote": "그 규칙은 이제 지워", "directive": true}); got != "" {
		t.Fatalf("directive 지움이 물었다: %s", got)
	}
	if _, err := e2.s.Get(old2.ID); err == nil {
		t.Fatal("지우지 않았다")
	}
	// 말로 지시했지만 최근 말이 아님
	e3, old3 := explicitEnv(t, &cloneTrail{})
	e3.heardIn("A", "그 규칙은 이제 지워")
	e3.heardIn("A", "그리고 다른 얘기")
	if got := e3.updateErr(map[string]any{"id": old3.ID, "action": "stale", "reason": "x", "userQuote": "그 규칙은 이제 지워", "directive": true}); !strings.Contains(got, "가장 최근") {
		t.Fatalf("최근 말이 아닌데: %q", got)
	}
}

// H1: 대화 기록을 끝까지 읽었다고 확인되지 않으면 표시도 지시도 지나가지 못하고 묻는다(닫힌 쪽).
func TestExplicit_기록을_끝까지_읽지_못하면_스킬도_지시도_묻는다(t *testing.T) {
	for name, f := range map[string]*cloneTrail{
		"읽기 오류":         {fail: errors.New("읽기 실패")},
		"현재 세션 불확실":     {fail: transcript.ErrSessionUnsure},
		"기록 없음(트레일 없음)": {fail: transcript.ErrNoRecord},
		"한도에서 멈춤":       {fail: transcript.ErrNotCaughtUp},
	} {
		e, old := explicitEnv(t, f)
		e.heardIn("A", newRuleWords)
		e.skillTurn("A")
		e.save(newRule())
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("%s: 스킬 턴이 옛 규칙을 바꿨다: %+v", name, m)
		}
		e.save(with(newRule(), "directive", true, "confirmQuote", skillWords, "resolve", resolveSupersede+":"+old.ID))
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("%s: 지시가 옛 규칙을 바꿨다: %+v", name, m)
		}
	}
	// 읽었다고 말하지 못하는 읽는 쪽(옛 CatchUp만)과 따라잡을 수 없는 연결도 같다.
	for name, o := range map[string]Options{
		"CatchUpConfirmed 없음": {Project: "project:x", Version: "test", Host: "claude", Session: "A", Transcript: &plainTrail{}},
		"읽는 쪽 없음":             {Project: "project:x", Version: "test", Host: "claude", Session: "A"},
		"실행 id 세션":            {Project: "project:x", Version: "test", Host: "claude", Session: "run-1", Transcript: &cloneTrail{}},
	} {
		e := newQuoteEnv(t, o)
		sess := o.Session
		e.heardIn(sess, oldRuleWords)
		old := e.save(oldRule()).Memory
		e.heardIn(sess, newRuleWords)
		e.skillTurn(sess)
		e.save(newRule())
		e.save(with(newRule(), "directive", true, "confirmQuote", skillWords, "resolve", resolveSupersede+":"+old.ID))
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("%s: 옛 규칙이 바뀌었다: %+v", name, m)
		}
	}
}

func (e *quoteEnv) editLines() []string {
	e.t.Helper()
	rows, err := e.s.DB().Query(`SELECT kind || '|' || body FROM proposals WHERE status='approved' AND kind IN ('edit','stale') ORDER BY created_at`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		out = append(out, l)
	}
	return out
}

// H2: 확인이나 명시 지시로 지나간 고침·옮김·낡음은 모두 원장에 한 줄을 남기고(명시 지시 사유와 함께), 낡음과 옮김이 함께여도 한 줄이다.
func TestExplicit_지나간_고침과_옮김은_원장에_한_줄을_남긴다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	e.skillTurn("A")
	if got := e.updateErr(map[string]any{"id": old.ID, "body": "모든 답은 존댓말로 쓴다", "title": "답 말투는 존댓말", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("스킬 턴의 고침이 물었다: %s", got)
	}
	lines := e.editLines()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "edit|명시 지시: 스킬") {
		t.Fatalf("원장 줄 = %v", lines)
	}
	// 옮김
	e2, old2 := explicitEnv(t, &cloneTrail{})
	e2.skillTurn("A")
	if got := e2.updateErr(map[string]any{"id": old2.ID, "appliesTo": "repo", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("스킬 턴의 옮김이 물었다: %s", got)
	}
	if lines := e2.editLines(); len(lines) != 1 || !strings.Contains(lines[0], "명시 지시: 스킬") {
		t.Fatalf("옮김의 원장 줄 = %v", lines)
	}
	// 낡음과 옮김을 함께: 한 줄
	e3, old3 := explicitEnv(t, &cloneTrail{})
	e3.skillTurn("A")
	if got := e3.updateErr(map[string]any{"id": old3.ID, "action": "stale", "reason": "x", "appliesTo": "repo", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("낡음+옮김: %s", got)
	}
	if lines := e3.editLines(); len(lines) != 1 || !strings.HasPrefix(lines[0], "stale|명시 지시: 스킬") {
		t.Fatalf("낡음+옮김의 원장 줄 = %v", lines)
	}
}

// H2: 일반 대화 확인(U-9)으로 지나간 고침도 같은 줄을 남긴다.
func TestUpdate_대화_확인으로_지나간_고침도_원장에_한_줄을_남긴다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	e.heardIn("A", newRuleWords)
	edit := func(words string) string {
		return e.updateErr(map[string]any{"id": old.ID, "body": "모든 답은 존댓말로 쓴다", "title": "답 말투는 존댓말", "userQuote": words})
	}
	asksUpdate(t, edit(newRuleWords))
	e.heardIn("A", "네 바꿔 주세요")
	if got := edit("네 바꿔 주세요"); got != "" {
		t.Fatalf("확인 뒤: %s", got)
	}
	if lines := e.editLines(); len(lines) != 1 || !strings.HasPrefix(lines[0], "edit|사용자가 대화에서 확인함") {
		t.Fatalf("원장 줄 = %v", lines)
	}
}

// M1: proposal_decide 승인도 명시 지시로 묻지 않고 지나간다. 묶음(ids)은 그대로 하나씩 부르라고 한다.
func TestExplicit_proposal_decide_승인도_같은_문을_지난다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	stale, err := e.s.Propose(memory.ProposalInput{Kind: memory.ProposalStale, Title: "낡음", MemoryIDs: []string{old.ID}})
	if err != nil {
		t.Fatal(err)
	}
	e.heardIn("A", newRuleWords)
	if got := e.decideErr(map[string]any{"id": stale.ID, "decision": "approve", "userQuote": newRuleWords}); got == "" {
		t.Fatal("표시도 지시도 없는데 승인이 지나갔다")
	}
	e.skillTurn("A")
	e.later()
	res := call(t, e.cs, "proposal_decide", map[string]any{"ids": []string{stale.ID}, "decision": "approve", "userQuote": newRuleWords}, nil)
	if !strings.Contains(text(res), "하나씩") {
		t.Fatalf("묶음이 지나갔다: %q", text(res))
	}
	if got := e.decideErr(map[string]any{"id": stale.ID, "decision": "approve", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("스킬 턴의 승인이 물었다: %s", got)
	}
	if m, _ := e.s.Get(old.ID); m.State != memory.StateStale {
		t.Fatalf("%+v", m)
	}
	// directive
	e2, old2 := explicitEnv(t, &cloneTrail{})
	stale2, _ := e2.s.Propose(memory.ProposalInput{Kind: memory.ProposalStale, Title: "낡음", MemoryIDs: []string{old2.ID}})
	e2.heardIn("A", "그 제안 승인해")
	if got := e2.decideErr(map[string]any{"id": stale2.ID, "decision": "approve", "userQuote": "그 제안 승인해", "directive": true}); got != "" {
		t.Fatalf("directive 승인이 물었다: %s", got)
	}
}

// M2: directive 저장은 resolve supersede:<id>가 지목한 기억만 묻지 않고 대체한다. 지목이 없거나 다른 기억은 묻는다.
func TestExplicit_directive_저장은_지목한_기억만_대체한다(t *testing.T) {
	e, first := explicitEnv(t, &cloneTrail{})
	other := ruleArgs("로그 출력 길이", "로그는 한 줄로 출력한다", "로그는 한 줄로 찍어 줘")
	other["topic"] = "로그 길이"
	e.heardIn("A", "로그는 한 줄로 찍어 줘")
	second := e.save(other).Memory
	if second.State != memory.StateConfirmed {
		t.Fatalf("second %+v", second)
	}
	e.heardIn("A", newRuleWords)
	nw := newRule()
	nw["supersedes"] = []string{second.ID}
	// 지목 없이는 묻는다
	if out := e.save(with(nw, "directive", true, "confirmQuote", newRuleWords)); out.Saved {
		t.Fatalf("지목 없는 directive가 지나갔다: %+v", out)
	}
	// 첫째만 지목하면 둘째는 여전히 묻는다(아무것도 쓰지 않는다)
	out := e.save(with(nw, "directive", true, "confirmQuote", newRuleWords, "resolve", resolveSupersede+":"+first.ID))
	if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != second.ID || !hasWarning(out, "지목한 기억만") {
		t.Fatalf("지목하지 않은 기억이 묻지 않고 지나갔다: %+v", out)
	}
	for _, id := range []string{first.ID, second.ID} {
		if m, _ := e.s.Get(id); m.State != memory.StateConfirmed {
			t.Fatalf("%s가 바뀌었다: %+v", id, m)
		}
	}
}

// 명시 지시로 변경이 실제로 일어나면 그 기억의 열린 대기는 쓰인 것으로 닫힌다: 되돌린 뒤 물은 앞의 옛 답으로는 다시 지나가지 못한다.
// (바뀌지 않으면 대기를 지우지 않는 것은 지우는 곳이 변경을 적은 줄(record*Tx)뿐이라는 짜임이 지킨다.)
func TestExplicit_명시_지시로_바뀌면_대기가_닫히고_되돌린_뒤_옛_답은_다시_묻는다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	e.heardIn("A", newRuleWords)
	if out := e.save(newRule()); out.Saved {
		t.Fatal("물어야 한다")
	}
	if !e.waits(old.ID) {
		t.Fatal("대기가 없다")
	}
	e.skillTurn("A")
	out := e.save(newRule())
	if !out.Saved {
		t.Fatalf("스킬 턴이 물었다: %+v", out)
	}
	if e.waits(old.ID) {
		t.Fatal("바뀐 뒤에도 대기가 남았다")
	}
	entries, _ := e.s.Ledger(memory.LedgerFilter{})
	var lid string
	for _, le := range entries {
		if le.ProposalKind == memory.ProposalSupersede {
			lid = le.ID
		}
	}
	if _, err := e.s.RevertChange(lid, memory.Who{Actor: memory.ActorUser}, "되돌림"); err != nil {
		t.Fatal(err)
	}
	// 같은 대화에서 물은 뒤 한 옛 답(newRuleWords가 다시 가장 최근)을 확인으로 다시 실어도 묻는다.
	e.heardIn("A", "네 그렇게 해 주세요")
	out = e.save(confirmed(newRule(), old.ID, "네 그렇게 해 주세요"))
	if out.Saved || !hasWarning(out, "확인을 청한 적이 없") {
		t.Fatalf("옛 답이 다시 지나갔다: %+v", out)
	}
}

// U-13: update·decide의 directive는 대상 기억에만 닿는다. 사용자 말을 붙인 후보 A의 확정이 다른 사용자 말 규칙 B를 낡게 하는 쌍 풀기는
// directive로 묻지 않고 지나가지 못하고(B는 묻는다), 사용자가 스킬을 직접 친 차례는 모두 지나간다.
func TestExplicit_update의_directive는_쌍_풀기로_닿는_다른_사용자_규칙은_묻는다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	old, cand := candidateOver(t, e)
	e.heardIn("A", newRuleWords)
	got := e.updateErr(map[string]any{"id": cand.ID, "action": "confirm", "userQuote": newRuleWords, "directive": true})
	asksUpdate(t, got)
	stillAsIs(t, e, old, cand)
	// 스킬 차례는 사용자가 직접 시킨 것이라 둘 다 지나간다.
	o := autoModes(false)
	o.Transcript = &cloneTrail{}
	e2 := newQuoteEnv(t, o)
	old2, cand2 := candidateOver(t, e2)
	e2.heardIn("A", newRuleWords)
	e2.skillTurn("A")
	if got := e2.updateErr(map[string]any{"id": cand2.ID, "action": "confirm", "userQuote": newRuleWords}); got != "" {
		t.Fatalf("스킬 차례가 물었다: %s", got)
	}
	replacedByCand(t, e2, old2, cand2)
}

// 명시 지시 변경의 원장 제목은 「명시 지시 …」, 대화 확인은 「사용자 확인 …」이라 `orbit-mem ledger`의 첫 줄만 봐도 알 수 있다.
func TestExplicit_원장_제목이_명시_지시와_대화_확인을_가른다(t *testing.T) {
	titles := func(e *quoteEnv) string {
		var b string
		if err := e.s.DB().QueryRow(`SELECT coalesce(group_concat(title, '|'), '') FROM proposals WHERE status='approved'`).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	e, old := explicitEnv(t, &cloneTrail{})
	e.skillTurn("A")
	e.save(newRule())
	if got := titles(e); !strings.Contains(got, "명시 지시 대체: ") || strings.Contains(got, "사용자 확인") {
		t.Fatalf("제목 = %q", got)
	}
	e2, old2 := explicitEnv(t, &cloneTrail{})
	e2.skillTurn("A")
	e2.updateErr(map[string]any{"id": old2.ID, "action": "stale", "reason": "x", "userQuote": newRuleWords})
	if got := titles(e2); !strings.Contains(got, "명시 지시 낡음: ") {
		t.Fatalf("제목 = %q", got)
	}
	e3 := newQuoteEnv(t, autoModes(false))
	e3.heardIn("A", oldRuleWords)
	old3 := e3.save(oldRule()).Memory
	e3.heardIn("A", newRuleWords)
	e3.save(newRule())
	e3.heardIn("A", "네 바꿔 주세요")
	e3.save(confirmed(newRule(), old3.ID, "네 바꿔 주세요"))
	if got := titles(e3); !strings.Contains(got, "사용자 확인 대체: ") || strings.Contains(got, "명시 지시") {
		t.Fatalf("제목 = %q", got)
	}
	_ = old
}

// 지시가 지나가지 못한 까닭과 대기 쪽 까닭이 함께 해당하면 둘 다 알린다.
func TestExplicit_directive가_막힌_까닭과_대기_까닭을_함께_알린다(t *testing.T) {
	e, old := explicitEnv(t, &cloneTrail{})
	e.heardIn("A", newRuleWords)
	e.heardIn("A", "다른 얘기인데 로그는 짧게")
	out := e.save(with(newRule(), "directive", true, "confirmQuote", newRuleWords, "resolve", resolveSupersede+":"+old.ID))
	if out.Saved || !hasWarning(out, "가장 최근") || !hasWarning(out, "확인을 청한 적이 없") {
		t.Fatalf("두 까닭이 모두 있어야 한다: %+v", out.Warnings)
	}
}

// H1(2차): 진짜 읽는 쪽이 읽지 않고 건너뛴 바이트가 있으면(읽은 위치가 너무 뒤처짐, 기록이 다시 쓰여 앵커가 어긋남) 그 안의 사람 말을 모르니
// 스킬 표시도 directive도 묻는다.
func hostLine(at time.Time, text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "isSidechain": false, "uuid": "u", "timestamp": at.UTC().Format(time.RFC3339Nano),
		"origin": map[string]any{"kind": "human"}, "turnOrigin": "human", "promptSource": "sdk",
		"message": map[string]any{"role": "user", "content": text}})
	return string(b) + "\n"
}

func fillerLines(n int) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "toolUseResult": "x", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": strings.Repeat("x", 200)}}}})
	return strings.Repeat(string(b)+"\n", n)
}

func TestExplicit_읽지_않고_건너뛴_기록이_있으면_스킬도_지시도_묻는다(t *testing.T) {
	for name, rewrite := range map[string]bool{"읽은 위치가 너무 뒤처짐": false, "기록이 다시 쓰여 앵커가 어긋남": true} {
		path := filepath.Join(t.TempDir(), "A.jsonl")
		r := transcript.Reader{ReadBytes: 3000, FirstBytes: 3000}
		e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A", Transcript: r})
		e.heardIn("A", oldRuleWords)
		old := e.save(oldRule()).Memory
		e.heardIn("A", newRuleWords)
		start := hostLine(e.now.Add(-time.Hour), "예전 말")
		if err := os.WriteFile(path, []byte(start), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Read(e.s, "claude", "A", path); err != nil { // 훅이 남긴 읽은 위치
			t.Fatal(err)
		}
		e.skillTurn("A")
		said := hostLine(e.now.Add(time.Minute), "아니 잠깐 그건 빼 줘") // 표시 뒤 턴 도중 보낸 글
		body := said + fillerLines(40)                           // 뒤에 상한보다 큰 채움이 붙는다
		if rewrite {
			body = "{}\n" + body // 앞이 바뀌어 읽은 위치의 앵커가 어긋난다
		} else {
			body = start + body
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		e.save(newRule())
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("%s: 건너뛴 기록이 있는데 스킬 턴이 바꿨다: %+v", name, m)
		}
		e.save(with(newRule(), "directive", true, "confirmQuote", skillWords, "resolve", resolveSupersede+":"+old.ID))
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("%s: 건너뛴 기록이 있는데 지시가 바꿨다: %+v", name, m)
		}
		if !e.s.ExplicitGapAfter("claude", []string{"A"}, e.now.UnixMilli()) {
			t.Fatalf("%s: 건너뛴 구멍이 남지 않았다", name)
		}
		// 앞의 확인 대조가 따라잡느라 읽은 위치를 건너뛴 곳 너머로 옮겼다. 그 구멍은 남아 있어 그 뒤의 스킬 턴도 묻는다.
		if _, err := r.Read(e.s, "claude", "A", path); err != nil {
			t.Fatal(err)
		}
		e.save(newRule())
		if m, _ := e.s.Get(old.ID); m.State != memory.StateConfirmed {
			t.Fatalf("%s: 건너뛴 구멍을 덮은 뒤 스킬 턴이 바꿨다: %+v", name, m)
		}
	}
}

// 새 edit 원장 줄도 되돌려진다: audit revert가 쓰는 RevertChange가 본문·제목과 적용 대상을 이전 판으로 돌린다.
func TestExplicit_고침과_옮김의_원장_줄을_되돌리면_이전_판이_돌아온다(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"본문·제목": {"body": "모든 답은 존댓말로 쓴다", "title": "답 말투는 존댓말", "userQuote": newRuleWords},
		"적용 대상": {"appliesTo": "repo", "userQuote": newRuleWords},
	} {
		e, old := explicitEnv(t, &cloneTrail{})
		e.skillTurn("A")
		args["id"] = old.ID
		if got := e.updateErr(args); got != "" {
			t.Fatalf("%s: %s", name, got)
		}
		changed, _ := e.s.Get(old.ID)
		if changed.Version != old.Version+1 && changed.Version <= old.Version {
			t.Fatalf("%s: 바뀌지 않았다: %+v", name, changed)
		}
		entries, err := e.s.Ledger(memory.LedgerFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var lid string
		for _, le := range entries {
			if le.ProposalKind == memory.ProposalEdit && len(le.Targets) == 1 && le.Targets[0] == old.ID {
				lid = le.ID
			}
		}
		if lid == "" {
			t.Fatalf("%s: 원장 줄이 없다: %+v", name, entries)
		}
		if _, err := e.s.RevertChange(lid, memory.Who{Actor: memory.ActorUser}, "되돌림 시험"); err != nil {
			t.Fatalf("%s: 되돌리기: %v", name, err)
		}
		back, _ := e.s.Get(old.ID)
		if back.Title != old.Title || back.Body != old.Body || back.Scope != old.Scope || back.Project != old.Project || back.State != memory.StateConfirmed {
			t.Fatalf("%s: 이전 판이 아니다:\n되돌린 %+v\n이전 %+v", name, back, old)
		}
	}
}
