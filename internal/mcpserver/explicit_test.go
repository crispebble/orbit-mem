package mcpserver

// 명시 지시(명세 U-11·U-12, 계획 ORBIT-96 T3): 사람이 스킬을 직접 친 턴과, AI가 directive로 사용자의 가장 최근 말을 지시로 대는 호출은
// 사용자 말 규칙·결정의 변경(U-1·U-8·U-9·U-10)이 묻지 않고 지나간다. 표시가 낡았거나 뒤에 사람 말이 있으면 지금처럼 묻는다.

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// cloneTrail is a Transcript that follows a /clear: the conversation went on in cur, and a catch-up records
// what the person said while the turn ran (words, at when) in cur.
type cloneTrail struct {
	cur   string
	words string
	at    time.Time
	calls int
}

func (f *cloneTrail) CatchUp(s *memory.Store, host, session string) (bool, error) {
	f.calls++
	if f.words == "" {
		return false, nil
	}
	w := f.words
	f.words = ""
	return true, s.RecordUtterance(host, f.cur, w, f.at)
}

func (f *cloneTrail) Current(_ *memory.Store, _, session string) (string, string, error) {
	if f.cur == "" {
		return session, "", nil
	}
	return f.cur, "", nil
}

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
