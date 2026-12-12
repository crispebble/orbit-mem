package mcpserver

// 어긋남 쌍 풀기로 사용자 말 규칙을 대체하던 길도 대화 확인을 거친다(명세 U-1, 검토 재현 E2·E3·E4). AI가 같은 주제로 먼저 남긴
// 후보에 사용자 말을 붙이는 세 길(같은 제목 재저장, resolve update, memory_update confirm)은 후보 없이 새 규칙을 저장할 때처럼
// 묻고, 물은 뒤의 사용자 말로만 대체한다. 사람 통로는 묻지 않는다(U-7).

import (
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// candidateOver saves the user's rule, then the AI's candidate of the new rule on the same topic (session
// source), which the save leaves as going against the rule.
func candidateOver(t *testing.T, e *quoteEnv) (old, cand memory.Memory) {
	t.Helper()
	e.heardIn("A", oldRuleWords)
	old = e.save(oldRule()).Memory
	nr := newRule()
	nr["source"] = map[string]any{"kind": "session", "ref": "test:s"}
	out := e.save(nr)
	if !out.Saved || out.Memory.State != memory.StateCandidate || !slices.Contains(out.Conflicts, old.ID) {
		t.Fatalf("후보 %+v", out)
	}
	return old, out.Memory
}

func stillAsIs(t *testing.T, e *quoteEnv, old, cand memory.Memory) {
	t.Helper()
	if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed {
		t.Fatalf("옛 규칙이 바뀌었다: %+v", got)
	}
	if got, _ := e.s.Get(cand.ID); got.State != memory.StateCandidate {
		t.Fatalf("후보가 확정됐다: %+v", got)
	}
}

func replacedByCand(t *testing.T, e *quoteEnv, old, cand memory.Memory) {
	t.Helper()
	if got, _ := e.s.Get(old.ID); got.State != memory.StateStale || got.SupersededBy != cand.ID {
		t.Fatalf("옛 규칙: %+v", got)
	}
	if got, _ := e.s.Get(cand.ID); got.State != memory.StateConfirmed {
		t.Fatalf("새 규칙: %+v", got)
	}
}

func autoModes(auto bool) Options {
	return Options{Project: "project:x", Version: "test", Host: "claude", Session: "A",
		LoadPolicy: func() memory.Policy { p := memory.DefaultPolicy(); p.AutoMode = auto; return p }}
}

// 검토 재현 E3: AI 후보와 같은 제목을 사용자 말로 다시 저장해도 옛 사용자 말 규칙은 확인한 뒤에만 바뀐다.
func TestSave_같은_제목_후보에_사용자_말을_붙여도_확인한_뒤에만_대체한다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		old, cand := candidateOver(t, e)
		e.heardIn("A", newRuleWords)
		out := e.save(newRule())
		if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != old.ID || !strings.Contains(out.Confirm[0].Ask, "confirmQuote") {
			t.Fatalf("auto %v: 묻지 않았다: %+v", auto, out)
		}
		stillAsIs(t, e, old, cand)
		e.heardIn("A", "네 바꿔 주세요")
		if out := e.save(confirmed(newRule(), old.ID, "네 바꿔 주세요")); !out.Saved || out.Memory.ID != cand.ID {
			t.Fatalf("auto %v: 확인 뒤: %+v", auto, out)
		}
		replacedByCand(t, e, old, cand)
	}
}

// 검토 재현 E4: resolve update:<후보>로 사용자 말을 붙여도 묻는다. 사용자가 아니라고 하면 skip으로 대기가 닫힌다.
func TestSave_resolve_update로_후보에_사용자_말을_붙여도_묻는다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		old, cand := candidateOver(t, e)
		e.heardIn("A", newRuleWords)
		out := e.save(with(newRule(), "resolve", "update:"+cand.ID))
		if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != old.ID {
			t.Fatalf("auto %v: 묻지 않았다: %+v", auto, out)
		}
		stillAsIs(t, e, old, cand)
		if _, ok, _ := e.s.ConfirmWaitOf("A", old.ID); !ok {
			t.Fatalf("auto %v: 대기가 없다", auto)
		}
		e.save(with(newRule(), "resolve", "skip"))
		if _, ok, _ := e.s.ConfirmWaitOf("A", old.ID); ok {
			t.Fatalf("auto %v: skip 뒤 대기가 남았다", auto)
		}
		stillAsIs(t, e, old, cand)
	}
}

// 검토 재현 E2: memory_update confirm + userQuote도 사용자 말 하나로 확인 질문을 건너뛰지 못한다. 묻는 오류로 아무것도 바꾸지 않고,
// 물은 뒤 사용자가 한 답을 userQuote로 다시 부르면 대체한다.
func TestUpdate_사용자_말로_후보를_확정해도_옛_규칙은_확인한_뒤에만_바뀐다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		old, cand := candidateOver(t, e)
		e.heardIn("A", newRuleWords)
		confirmCall := func(words string) string {
			res := call(t, e.cs, "memory_update", map[string]any{"id": cand.ID, "action": "confirm", "userQuote": words}, nil)
			if !res.IsError {
				return ""
			}
			return text(res)
		}
		if got := confirmCall(newRuleWords); !strings.Contains(got, "제가 기억하는 것") || !strings.Contains(got, "userQuote") {
			t.Fatalf("auto %v: 묻지 않았다: %q", auto, got)
		}
		stillAsIs(t, e, old, cand)
		if got := confirmCall(newRuleWords); got == "" { // 물기 전 말로 다시 불러도 지나가지 않는다
			t.Fatalf("auto %v: 물기 전 말이 확인이 됐다", auto)
		}
		stillAsIs(t, e, old, cand)
		e.heardIn("A", "네 바꿔 주세요")
		if got := confirmCall("네 바꿔 주세요"); got != "" {
			t.Fatalf("auto %v: 확인 뒤: %s", auto, got)
		}
		replacedByCand(t, e, old, cand)
	}
}

// skip이 대기를 닫지 못하면 건너뛰기를 기록하지 않고 오류로 알린다: 열린 채 남은 대기에 뒤늦은 「응」이 확인으로 쓰이지 않게
// 다시 부르게 한다(같은 멱등 키로 다시 불러도 겹침 오류가 나지 않는다).
func TestSave_skip이_대기를_닫지_못하면_오류다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	startAsk(t, e)
	if _, err := e.s.DB().Exec(`DROP TABLE confirm_waits`); err != nil {
		t.Fatal(err)
	}
	if _, res := e.try(with(newRule(), "resolve", "skip", "idempotencyKey", "k-skip")); !res.IsError {
		t.Fatalf("닫지 못한 skip이 성공했다: %s", text(res))
	}
	if _, err := e.s.DB().Exec(`CREATE TABLE confirm_waits(session TEXT NOT NULL, old_id TEXT NOT NULL, new_hash TEXT NOT NULL,
		asked_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, PRIMARY KEY(session, old_id))`); err != nil {
		t.Fatal(err)
	}
	if _, res := e.try(with(newRule(), "resolve", "skip", "idempotencyKey", "k-skip")); res.IsError {
		t.Fatalf("다시 부른 skip: %s", text(res))
	}
}

// U-7: 사람 통로(TrustOwner)의 사용자 말 확정은 묻지 않고 지금처럼 쌍을 풀어 대체한다.
func TestUpdate_사람_통로의_후보_확정은_묻지_않는다(t *testing.T) {
	o := autoModes(false)
	o.TrustLimit = memory.TrustOwner
	e := newQuoteEnv(t, o)
	old, cand := candidateOver(t, e)
	e.heardIn("A", newRuleWords)
	if res := call(t, e.cs, "memory_update", map[string]any{"id": cand.ID, "action": "confirm", "userQuote": newRuleWords}, nil); res.IsError {
		t.Fatal(text(res))
	}
	replacedByCand(t, e, old, cand)
}
