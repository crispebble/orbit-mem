package mcpserver

// memory_update로 사용자 말 규칙·결정을 낡게 하거나(action stale) 적용 대상을 옮기는 길, memory_forget으로 지우는 길도 대화 확인을
// 거친다(명세 U-9·U-10, 계획 ORBIT-96 T2). 묻는 답은 도구 오류이고 기억의 제목과 바뀔 것(낡음·옮길 곳·지움)을 말한다. 물은 뒤
// 사용자가 한 답을 userQuote로 다시 부르면 바뀌고, 사용자가 아니라고 하면 resolve skip이 그 대기를 닫고 아무것도 바꾸지 않는다.

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// forgetErr calls memory_forget and gives the tool error text, "" when it succeeded.
func (e *quoteEnv) forgetErr(args map[string]any) string {
	e.t.Helper()
	if res := call(e.t, e.cs, "memory_forget", args, nil); res.IsError {
		return text(res)
	}
	return ""
}

func asksAbout(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, p := range append([]string{"userQuote", "resolve skip"}, parts...) {
		if !strings.Contains(got, p) {
			t.Fatalf("묻는 답에 %q가 없다: %q", p, got)
		}
	}
}

func (e *quoteEnv) waits(id string) bool {
	e.t.Helper()
	_, ok, err := e.s.ConfirmWaitOf("A", id)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

// U-9: action stale.
func TestUpdate_AI가_사용자_말_규칙을_낡게_하면_물은_뒤의_답으로만_낡는다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, autoModes(auto))
		e.heardIn("A", oldRuleWords)
		old := e.save(oldRule()).Memory
		e.heardIn("A", "그 규칙 이제 안 써")
		stale := func(words string) string {
			return e.updateErr(map[string]any{"id": old.ID, "action": "stale", "reason": "안 씀", "userQuote": words})
		}
		asksAbout(t, stale("그 규칙 이제 안 써"), old.Title, "낡음")
		if stale("그 규칙 이제 안 써") == "" {
			t.Fatalf("auto %v: 물기 전 말이 확인이 됐다", auto)
		}
		if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed {
			t.Fatalf("auto %v: 묻는 낡음이 썼다: %+v", auto, got)
		}
		e.heardIn("A", "네 낡게 해 주세요")
		if got := stale("네 낡게 해 주세요"); got != "" {
			t.Fatalf("auto %v: 확인 뒤: %s", auto, got)
		}
		if got, _ := e.s.Get(old.ID); got.State != memory.StateStale {
			t.Fatalf("auto %v: %+v", auto, got)
		}
	}
}

// U-9: appliesTo 옮기기. 묻는 답은 옮길 곳을 말하고, 확인 뒤 옮김은 원장에 남는다.
func TestUpdate_AI가_사용자_말_규칙의_적용_대상을_옮기면_물은_뒤의_답으로만_옮긴다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	e.heardIn("A", "그건 이 저장소에서만")
	move := func(words string) (*MemoryOut, string) {
		var out MemoryOut
		res := call(t, e.cs, "memory_update", map[string]any{"id": old.ID, "appliesTo": "repo", "userQuote": words}, &out)
		if res.IsError {
			return nil, text(res)
		}
		return &out, ""
	}
	_, got := move("그건 이 저장소에서만")
	asksAbout(t, got, old.Title, "repo:x")
	if m, _ := e.s.Get(old.ID); m.Scope != memory.ScopeGlobal {
		t.Fatalf("묻는 옮김이 썼다: %+v", m)
	}
	e.heardIn("A", "네 옮겨 주세요")
	out, got := move("네 옮겨 주세요")
	if got != "" {
		t.Fatalf("확인 뒤: %s", got)
	}
	if out.Memory.Scope != "project:x" || !strings.Contains(strings.Join(out.Warnings, "\n"), "원장") {
		t.Fatalf("옮김·원장: %+v", out)
	}
}

// 사용자가 아니라고 하면 resolve skip: 대기를 닫고 아무것도 바꾸지 않는다. 뒤늦은 답은 다시 묻는다.
func TestUpdate_건너뛰면_대기가_닫히고_아무것도_바뀌지_않는다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	e.heardIn("A", "그 규칙 이제 안 써")
	args := map[string]any{"id": old.ID, "action": "stale", "userQuote": "그 규칙 이제 안 써"}
	asksAbout(t, e.updateErr(args), old.Title)
	if !e.waits(old.ID) {
		t.Fatal("대기가 없다")
	}
	if got := e.updateErr(with(args, "resolve", "skip")); got != "" {
		t.Fatalf("건너뛰기: %s", got)
	}
	if e.waits(old.ID) {
		t.Fatal("건너뛰기가 대기를 닫지 않았다")
	}
	if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed || got.Version != old.Version {
		t.Fatalf("건너뛰기가 바꿨다: %+v", got)
	}
	e.heardIn("A", "네")
	asksAbout(t, e.updateErr(with(args, "userQuote", "네")), old.Title)
	if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed {
		t.Fatalf("닫힌 대기 뒤의 답이 바꿨다: %+v", got)
	}
}

// U-10: 여러 id 가운데 사용자 말 규칙이 있으면 아무것도 지우지 않고 그 id를 알린다. 물은 뒤의 답이면 모두 지운다.
func TestForget_사용자_말_규칙이_섞이면_물은_뒤의_답으로만_지운다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	rule := e.save(oldRule()).Memory
	guess := ruleArgs("커밋은 작게", "커밋은 작게 나눈다", "")
	guess["topic"], guess["source"] = "커밋 크기", map[string]any{"kind": "session", "ref": "test:s"}
	g := e.save(guess).Memory
	e.heardIn("A", "그 둘 다 지워")
	forget := func(words string) string {
		return e.forgetErr(map[string]any{"ids": []string{g.ID, rule.ID}, "userQuote": words})
	}
	got := forget("그 둘 다 지워")
	asksAbout(t, got, rule.Title, rule.ID)
	if strings.Contains(got, g.ID) {
		t.Fatalf("확인이 필요 없는 id까지 알렸다: %q", got)
	}
	for _, id := range []string{g.ID, rule.ID} {
		if _, err := e.s.Get(id); err != nil {
			t.Fatalf("묻는 지우기가 %s를 지웠다: %v", id, err)
		}
	}
	if forget("그 둘 다 지워") == "" {
		t.Fatal("물기 전 말이 확인이 됐다")
	}
	e.heardIn("A", "네 지워 주세요")
	if got := forget("네 지워 주세요"); got != "" {
		t.Fatalf("확인 뒤: %s", got)
	}
	for _, id := range []string{g.ID, rule.ID} {
		if _, err := e.s.Get(id); err == nil {
			t.Fatalf("%s가 남았다", id)
		}
	}
}

// 지우기의 건너뛰기도 대기를 닫고 아무것도 지우지 않는다.
func TestForget_건너뛰면_대기가_닫히고_지우지_않는다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	rule := e.save(oldRule()).Memory
	e.heardIn("A", "그거 지워")
	args := map[string]any{"ids": []string{rule.ID}, "userQuote": "그거 지워"}
	asksAbout(t, e.forgetErr(args), rule.Title)
	if got := e.forgetErr(with(args, "resolve", "skip")); got != "" {
		t.Fatalf("건너뛰기: %s", got)
	}
	if e.waits(rule.ID) {
		t.Fatal("건너뛰기가 대기를 닫지 않았다")
	}
	if _, err := e.s.Get(rule.ID); err != nil {
		t.Fatalf("건너뛰기가 지웠다: %v", err)
	}
}

// 세션을 모르는 연결(세션 없음, 실행 id)에서는 고침·지우기의 확인이 지나갈 수 없다: 묻는 답이 그것을 알리고 사람이 직접 할 CLI
// 명령을 일러, 부른 AI가 묻고 「응」으로 다시 부르는 고리를 돌지 않게 한다. 확인을 실어 다시 불러도 바뀌지 않는다.
func TestUpdate_세션을_모르면_묻는_답이_사람이_직접_할_길을_알린다(t *testing.T) {
	for _, session := range []string{"", RunSessionPrefix + "abc"} {
		e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Session: session})
		e.hear(oldRuleWords)
		old := e.save(oldRule()).Memory
		e.hear("그 규칙 이제 안 써")
		stale := map[string]any{"id": old.ID, "action": "stale", "userQuote": "그 규칙 이제 안 써"}
		asksAbout(t, e.updateErr(stale), old.Title, "세션을 몰라", "orbit-mem stale "+"<id>")
		got := e.forgetErr(map[string]any{"ids": []string{old.ID}, "userQuote": "그 규칙 이제 안 써"})
		asksAbout(t, got, old.Title, "세션을 몰라", "orbit-mem forget <id>")
		if strings.Contains(got, "confirmQuote") {
			t.Fatalf("%q: 지우기의 답이 memory_save의 입력을 일렀다: %q", session, got)
		}
		e.hear("네")
		if e.updateErr(with(stale, "userQuote", "네")) == "" || e.forgetErr(map[string]any{"ids": []string{old.ID}, "userQuote": "네"}) == "" {
			t.Fatalf("%q: 세션을 모르는데 확인이 지나갔다", session)
		}
		if m, err := e.s.Get(old.ID); err != nil || m.State != memory.StateConfirmed {
			t.Fatalf("%q: 바뀌었다: %+v %v", session, m, err)
		}
	}
}

// 고침·지우기에서 확인이 지나가지 않은 까닭은 그 도구의 답 입력(userQuote)을 이르고, memory_save의 confirmQuote를 이르지 않는다.
func TestUpdate_확인이_거절된_까닭은_userQuote를_이른다(t *testing.T) {
	e := newQuoteEnv(t, autoModes(false))
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	e.heardIn("A", "그 규칙 이제 안 써")
	args := map[string]any{"id": old.ID, "action": "stale", "userQuote": "그 규칙 이제 안 써"}
	e.updateErr(args)
	got := e.updateErr(args) // 물기 전 말로 다시 부른다: before_ask
	if !strings.Contains(got, "userQuote는 확인을 청한 뒤") || strings.Contains(got, "confirmQuote") {
		t.Fatalf("거절 까닭: %q", got)
	}
}
