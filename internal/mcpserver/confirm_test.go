package mcpserver

// 규칙·결정의 대화 확인 대체(계획 T4, 명세 U-1~U-7·D5). memory_save는 사용자 말 규칙·결정을 다른 사용자 말로 바꾸려 하면
// saved:false와 확인 지시를 돌려주고, resolve supersede:<id>와 confirmQuote가 그 대화의 대기 뒤 발언이면 대체한다. 확인 대조가
// 실패하면 대화 기록을 한 번 따라잡는다(질문 카드 답은 대화 기록에만 남는다).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/transcript"
)

const (
	oldRuleWords = "앞으로 답은 반말로 해 줘"
	newRuleWords = "아니 답은 존댓말로 해 줘"
)

func ruleArgs(title, body, words string) map[string]any {
	return map[string]any{"kind": "rule", "title": title, "body": body, "appliesTo": "user", "topic": "답 말투",
		"source": map[string]any{"kind": "quote", "excerpt": words}}
}

func oldRule() map[string]any {
	return ruleArgs("답 말투는 반말", "모든 답은 반말로 쓴다", oldRuleWords)
}
func newRule() map[string]any {
	return ruleArgs("답 말투는 존댓말", "모든 답은 존댓말로 쓴다", newRuleWords)
}

// heardIn records words the user said in session of host "claude", a minute after the last step.
func (e *quoteEnv) heardIn(session, words string) {
	e.t.Helper()
	e.later()
	if err := e.s.RecordUtterance("claude", session, words, e.s.Now()); err != nil {
		e.t.Fatal(err)
	}
}

func confirmed(args map[string]any, id, words string) map[string]any {
	return with(args, "resolve", resolveSupersede+":"+id, "confirmQuote", words)
}

func countMemories(t *testing.T, s *memory.Store) int {
	t.Helper()
	n, err := s.Count()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// startAsk saves the old rule and the new words over it in session A and checks the ask (U-1).
func startAsk(t *testing.T, e *quoteEnv) memory.Memory {
	t.Helper()
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	if old.State != memory.StateConfirmed {
		t.Fatalf("old %+v", old)
	}
	e.heardIn("A", newRuleWords)
	before := countMemories(t, e.s)
	out := e.save(newRule())
	if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != old.ID || out.Confirm[0].Title != old.Title || out.Memory.ID != "" {
		t.Fatalf("묻지 않았다: %+v", out)
	}
	ask := out.Confirm[0].Ask
	for _, want := range []string{"제가 기억하는 것", "지금 말씀이 맞습니까", old.Title, "supersede:" + old.ID, "confirmQuote", "skip"} {
		if !strings.Contains(ask, want) {
			t.Fatalf("확인 지시에 %q가 없다: %s", want, ask)
		}
	}
	if !slices.Equal(out.Choices, []string{"supersede:" + old.ID, "skip"}) {
		t.Fatalf("choices %v", out.Choices)
	}
	if countMemories(t, e.s) != before {
		t.Fatal("확인을 청한 저장이 기억을 썼다")
	}
	return old
}

// U-1·U-2: 자동 모드 켬·끔 모두, 묻고 → 그 대화에서 물은 뒤 사용자가 한 말로 확인하면 대체한다.
func TestSave_사용자_말_규칙을_바꾸려면_대화에서_확인한_뒤에만_대체한다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A",
			LoadPolicy: func() memory.Policy { p := memory.DefaultPolicy(); p.AutoMode = auto; return p }})
		old := startAsk(t, e)
		// 확인 없이 고르기만 하면 다시 묻는다(resolve는 모델이 넣는 인자다).
		if out := e.save(with(newRule(), "resolve", "supersede:"+old.ID)); out.Saved || len(out.Confirm) != 1 {
			t.Fatalf("auto %v: 확인 없는 supersede가 대체했다: %+v", auto, out)
		}
		e.heardIn("A", "네 그렇게 바꿔 주세요")
		out := e.save(confirmed(newRule(), old.ID, "네 그렇게 바꿔 주세요"))
		if !out.Saved || !slices.Contains(out.Superseded, old.ID) || out.Memory.State != memory.StateConfirmed {
			t.Fatalf("auto %v: 대체하지 않았다: %+v", auto, out)
		}
		if got, _ := e.s.Get(old.ID); got.State != memory.StateStale || got.SupersededBy != out.Memory.ID {
			t.Fatalf("auto %v: old %+v", auto, got)
		}
	}
}

// U-3: 「응」처럼 짧은 확인은 그 발언 전체와 같을 때만 지나간다. 더 긴 발언의 일부인 「응」은 아니다.
func TestSave_짧은_확인은_발언_전체와_같을_때만_지나간다(t *testing.T) {
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A"})
	old := startAsk(t, e)
	e.heardIn("A", "응 아니 잠깐만")
	if out := e.save(confirmed(newRule(), old.ID, "응")); out.Saved || len(out.Confirm) != 1 || !hasWarning(out, "사용자 발언 기록에 없") {
		t.Fatalf("더 긴 발언의 「응」이 지나갔다: %+v", out)
	}
	e.heardIn("A", "응")
	if out := e.save(confirmed(newRule(), old.ID, "응")); !out.Saved || !slices.Contains(out.Superseded, old.ID) {
		t.Fatalf("짧은 확인이 지나가지 못했다: %+v", out)
	}
}

func hasWarning(out SaveOut, part string) bool {
	return slices.ContainsFunc(out.Warnings, func(w string) bool { return strings.Contains(w, part) })
}

// D5: 이어받은 대화에 복사된 옛 「맞아」(물은 때보다 앞선 줄 시각)와 다른 대화의 「맞아」는 확인이 아니다.
func TestSave_물은_때보다_앞선_말과_다른_대화의_말은_확인이_아니다(t *testing.T) {
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A"})
	copied := e.now.Add(-time.Hour) // 이어받은 대화에서 다시 읽힌 옛 줄의 시각
	if err := e.s.RecordUtterance("claude", "A", "맞아", copied); err != nil {
		t.Fatal(err)
	}
	old := startAsk(t, e)
	out := e.save(confirmed(newRule(), old.ID, "맞아"))
	if out.Saved || !hasWarning(out, "확인을 청한 뒤") {
		t.Fatalf("복사된 옛 말이 확인이 됐다: %+v", out)
	}
	e.heardIn("B", "맞아 바꿔 줘")
	out = e.save(confirmed(newRule(), old.ID, "맞아 바꿔 줘"))
	if out.Saved || !hasWarning(out, "사용자 발언 기록에 없") {
		t.Fatalf("다른 대화의 말이 확인이 됐다: %+v", out)
	}
	if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed {
		t.Fatalf("old %+v", got)
	}
}

// D5·계획 T4: 서버가 대화의 세션을 모르면(세션 없음, 실행 id) 확인 지시는 주되 대기를 남기지 않고, 확인을 실어도 대체하지 않으며
// 새 말은 후보로 남아 옛 사용자 말과 어긋남으로 표시된다.
func TestSave_세션을_모르면_묻기만_하고_확인해도_새_말은_후보다(t *testing.T) {
	for _, session := range []string{"", RunSessionPrefix + "abc"} {
		e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Session: session})
		e.hear(oldRuleWords)
		old := e.save(oldRule()).Memory
		e.hear(newRuleWords)
		out := e.save(newRule())
		if out.Saved || len(out.Confirm) != 1 || !hasWarning(out, "세션을 몰라") {
			t.Fatalf("%q: %+v", session, out)
		}
		if _, ok, _ := e.s.ConfirmWaitOf(session, old.ID); ok {
			t.Fatalf("%q: 세션을 모르는데 대기를 남겼다", session)
		}
		e.hear("네 바꿔 주세요")
		out = e.save(confirmed(newRule(), old.ID, "네 바꿔 주세요"))
		if !out.Saved || out.Memory.State != memory.StateCandidate || out.Memory.Sources[0].Kind != memory.SourceSession ||
			!slices.Contains(out.Conflicts, old.ID) || !hasWarning(out, "후보") {
			t.Fatalf("%q: 후보로 남지 않았다: %+v", session, out)
		}
		if got, _ := e.s.Get(old.ID); got.State != memory.StateConfirmed {
			t.Fatalf("%q: old %+v", session, got)
		}
	}
}

// confirmQuote는 resolve supersede:<id>와 함께만 받는다: 다른 고르기에 붙으면 거절한다(무엇을 확인했는지 모른다).
func TestSave_confirmQuote는_supersede와_함께만_받는다(t *testing.T) {
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A"})
	for _, resolve := range []string{"", "add", "skip", "update:m-1"} {
		_, res := e.try(with(newRule(), "resolve", resolve, "confirmQuote", "응"))
		if !res.IsError || !strings.Contains(text(res), "confirmQuote") {
			t.Fatalf("resolve %q: %s", resolve, text(res))
		}
	}
}

// U-4: 사용자가 아니라고 하면 resolve skip: 아무것도 바뀌지 않고 그 대화의 대기가 닫혀 뒤늦은 「응」이 확인이 되지 않는다.
func TestSave_건너뛰면_아무것도_바뀌지_않고_대기가_닫힌다(t *testing.T) {
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A"})
	old := startAsk(t, e)
	before := countMemories(t, e.s)
	out := e.save(with(newRule(), "resolve", "skip"))
	if out.Saved || out.Memory.ID != old.ID || countMemories(t, e.s) != before {
		t.Fatalf("skip %+v", out)
	}
	if _, ok, _ := e.s.ConfirmWaitOf("A", old.ID); ok {
		t.Fatal("대기가 남았다")
	}
	e.heardIn("A", "응")
	if out := e.save(confirmed(newRule(), old.ID, "응")); out.Saved {
		t.Fatalf("닫힌 대기로 대체됐다: %+v", out)
	}
}

// U-7: 사람 통로(TrustOwner)와 사람(actor user)의 저장, 정규화한 본문이 같은 재저장은 묻지 않는다.
func TestSave_사람_통로와_같은_본문은_묻지_않는다(t *testing.T) {
	for name, o := range map[string]Options{
		"사람_통로": {TrustLimit: memory.TrustOwner},
		"사람":    {Actor: memory.ActorUser},
	} {
		o.Project, o.Version, o.Host, o.Session = "project:x", "test", "claude", "A"
		e := newQuoteEnv(t, o)
		e.heardIn("A", oldRuleWords)
		old := e.save(oldRule()).Memory
		e.heardIn("A", newRuleWords)
		if out := e.save(newRule()); !out.Saved || !slices.Contains(out.Superseded, old.ID) {
			t.Fatalf("%s: %+v", name, out)
		}
	}
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A"})
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	same := ruleArgs("답 말투 반말", "모든 답은  반말로 쓴다.", oldRuleWords)
	if out := e.save(same); !out.Saved || !slices.Contains(out.Superseded, old.ID) {
		t.Fatalf("같은 본문: %+v", out)
	}
}

// resolve update:<id>로 사용자 말 규칙의 본문을 다른 사용자 말로 고치는 것도 같은 확인을 거친다(U-1의 우회를 막는다).
func TestSave_update로_사용자_말_규칙을_고쳐도_묻는다(t *testing.T) {
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A"})
	e.heardIn("A", oldRuleWords)
	old := e.save(oldRule()).Memory
	e.heardIn("A", newRuleWords)
	out := e.save(with(newRule(), "resolve", "update:"+old.ID))
	if out.Saved || len(out.Confirm) != 1 || out.Confirm[0].ID != old.ID {
		t.Fatalf("update가 묻지 않았다: %+v", out)
	}
	if got, _ := e.s.Get(old.ID); got.Body != "모든 답은 반말로 쓴다" || got.Version != old.Version {
		t.Fatalf("old %+v", got)
	}
	// 그 확인은 supersede 길로 마무리된다.
	e.heardIn("A", "네 바꿔 주세요")
	if out := e.save(confirmed(newRule(), old.ID, "네 바꿔 주세요")); !out.Saved || !slices.Contains(out.Superseded, old.ID) {
		t.Fatalf("확인 뒤: %+v", out)
	}
}

// 질문 카드로 한 확인은 요청 훅을 거치지 않고 대화 기록에만 남는다: 대조가 실패하면 실제 기록 읽기로 한 번 따라잡고 다시 대조해
// 지나간다(카드 답 줄은 internal/transcript 고정 자료의 꼴).
func TestSave_카드로_한_확인은_대화_기록을_따라잡아_대조한다(t *testing.T) {
	dir := t.TempDir()
	trail := filepath.Join(dir, "A.jsonl")
	writeLines(t, trail, map[string]any{"type": "assistant", "isSidechain": false, "uuid": "a-0", "timestamp": "2026-11-02T00:00:00.000Z",
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "시작"}}}})
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A", Transcript: transcript.Reader{}})
	if _, err := (transcript.Reader{}).Read(e.s, "claude", "A", trail); err != nil { // 요청 훅이 읽은 위치를 남겨 둔 상태
		t.Fatal(err)
	}
	old := startAsk(t, e)
	label := "네, 존댓말로 바꿔 주세요"
	at := e.now.Add(30 * time.Second).UTC().Format(time.RFC3339Nano)
	writeLines(t, trail,
		map[string]any{"type": "assistant", "isSidechain": false, "uuid": "a-t1", "timestamp": at,
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t-1", "name": "AskUserQuestion",
				"input": map[string]any{"questions": []any{}}}}}},
		map[string]any{"type": "user", "isSidechain": false, "uuid": "c-t1", "timestamp": at,
			"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t-1", "content": "The user answered."}}},
			"toolUseResult": map[string]any{
				"questions": []any{map[string]any{"question": "바꿀까요?", "header": "말투", "multiSelect": false,
					"options": []any{map[string]any{"label": label, "description": "d"}, map[string]any{"label": "아니요", "description": "d"}}}},
				"answers": map[string]any{"바꿀까요?": label}}})
	out := e.save(confirmed(newRule(), old.ID, label))
	if !out.Saved || !slices.Contains(out.Superseded, old.ID) {
		t.Fatalf("카드 답 확인이 지나가지 못했다: %+v", out)
	}
}

func writeLines(t *testing.T, path string, lines ...map[string]any) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		b, _ := json.Marshal(l)
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

// followTrail is a catch-up that knows the conversation went on under session B (after /clear).
type followTrail struct{ fakeTrail }

func (f *followTrail) Current(s *memory.Store, host, session string) (string, string, error) {
	return "B", "", nil
}

// /clear 뒤에는 서버의 세션 id(A)가 그대로이고 훅은 새 세션(B)에 발언을 남긴다: 이어진 세션의 발언도 이 대화의 확인이다.
func TestSave_clear_뒤_이어진_세션의_말도_확인이다(t *testing.T) {
	f := &followTrail{}
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: "claude", Session: "A", Transcript: f})
	old := startAsk(t, e)
	e.heardIn("B", "네 바꿔 주세요")
	if out := e.save(confirmed(newRule(), old.ID, "네 바꿔 주세요")); !out.Saved || !slices.Contains(out.Superseded, old.ID) {
		t.Fatalf("이어진 세션의 확인: %+v", out)
	}
}

// saveHash는 새 칸 confirmQuote를 포함한다. 그 칸이 없는 호출의 해시는 칸을 더하기 전과 같아, 옛 실행 파일이 남긴 멱등 기록에
// 같은 호출로 다시 와도 겹침 오류가 나지 않는다(재시도 호환).
func TestSaveHash_confirmQuote를_포함하고_없는_호출은_예전과_같다(t *testing.T) {
	in := SaveIn{Kind: "rule", Title: "답은 존댓말로", Body: "모든 답은 존댓말로 쓴다", AppliesTo: "user", Topic: "답 말투",
		Source: SourceIn{Kind: "quote", Excerpt: "답은 존댓말로 해"}, Resolve: " supersede:m-1 ", IdempotencyKey: "k"}
	const before = "sha256:eabcb90ed32b0bfb528dcb2af6bdd0344c94a1a69287d8959f201259e287a0ad" // confirmQuote를 더하기 전 버전이 낸 값
	if got := saveHash(in); got != before {
		t.Fatalf("confirmQuote 없는 해시가 바뀌었다: %s", got)
	}
	in.ConfirmQuote = "응"
	if saveHash(in) == before {
		t.Fatal("confirmQuote가 해시에 들지 않는다")
	}
}
