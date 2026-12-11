package mcpserver

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 저장 순간 따라잡기와 발췌 목록·userQuote 대조(계획 T3, 명세 V-5·V-7·V-8·V-10). 따라잡기는 가짜 포트로 본다: 실제 기록 읽기와
// 세션 따라가기는 internal/transcript가 시험한다.

// fakeTrail is a catch-up that records words under the session the conversation moved to.
type fakeTrail struct {
	calls []string
	words string // 따라잡으면 기록에서 읽혀 남는 말
}

func (f *fakeTrail) CatchUp(s *memory.Store, host, session string) (bool, error) {
	f.calls = append(f.calls, host+"/"+session)
	if f.words == "" {
		return false, nil
	}
	return true, s.RecordUtterance(host, "B", f.words, s.Now())
}

func trailEnv(t *testing.T, f *fakeTrail, hostName, session string) *quoteEnv {
	t.Helper()
	return newQuoteEnv(t, Options{Project: "project:x", Version: "test", Host: hostName, Session: session, Transcript: f})
}

func factQuote(title string, src map[string]any) map[string]any {
	return map[string]any{"kind": "fact", "title": title, "appliesTo": "user", "source": src}
}

// V-5: 대조가 실패하면 그 대화의 기록을 따라잡고 한 번 더 대조해 통과한다.
func TestSave_대조가_실패하면_따라잡고_다시_대조한다(t *testing.T) {
	f := &fakeTrail{words: "배포 전에는 꼭 시험을 돌려 줘"}
	e := trailEnv(t, f, "claude", "A")
	e.hear(heardWords)
	out := e.save(factQuote("배포 전 시험", map[string]any{"kind": "quote", "excerpt": "배포 전에는 꼭 시험을 돌려 줘"}))
	if len(f.calls) != 1 || f.calls[0] != "claude/A" {
		t.Fatalf("catch-up calls %v", f.calls)
	}
	if out.Memory.State != memory.StateConfirmed || out.Memory.Sources[0].Kind != memory.SourceQuote {
		t.Fatalf("not the user's words after the catch-up: %+v %v", out.Memory, out.Warnings)
	}
	// 이미 맞는 인용은 따라잡지 않는다.
	e.save(factQuote("로그 보관", map[string]any{"kind": "quote", "excerpt": heardWords}))
	if len(f.calls) != 1 {
		t.Fatalf("caught up for a matched quote: %v", f.calls)
	}
}

// V-10·M-2: 대화를 모르면(호스트 없음, 실행 id 세션) 따라잡지 않고 후보로 내린다.
func TestSave_대화를_모르면_따라잡지_않고_후보로_내린다(t *testing.T) {
	for _, c := range []struct{ host, session string }{{"", "A"}, {"claude", RunSessionPrefix + "abc"}, {"claude", ""}} {
		f := &fakeTrail{words: "배포 전에는 꼭 시험을 돌려 줘"}
		e := trailEnv(t, f, c.host, c.session)
		e.hear(heardWords)
		out := e.save(factQuote("배포 전 시험", map[string]any{"kind": "quote", "excerpt": "배포 전에는 꼭 시험을 돌려 줘"}))
		if len(f.calls) != 0 {
			t.Fatalf("%+v: caught up %v", c, f.calls)
		}
		if out.Memory.State != memory.StateCandidate || out.Memory.Sources[0].Kind != memory.SourceSession {
			t.Fatalf("%+v: %+v", c, out.Memory)
		}
	}
}

// V-7: 발췌 목록은 각각 대조되고 모두 통과해야 사용자 말이다. 실패한 발췌를 답에 적는다.
func TestSave_발췌_목록은_모두_맞아야_사용자_말이다(t *testing.T) {
	e := trailEnv(t, &fakeTrail{}, "claude", "A")
	e.hear(heardWords)
	e.hear("시험은 실제 경합을 일으켜야 해")
	out := e.save(factQuote("둘 다 맞음", map[string]any{"kind": "quote", "excerpt": heardWords, "excerpts": []string{"시험은 실제 경합을 일으켜야 해"}}))
	if out.Memory.State != memory.StateConfirmed || out.Memory.Sources[0].Excerpt != heardWords+"\n시험은 실제 경합을 일으켜야 해" {
		t.Fatalf("all matched: %+v", out.Memory)
	}
	missing := "사용자가 한 적 없는 말을 지어냈다"
	out = e.save(factQuote("하나 틀림", map[string]any{"kind": "quote", "excerpts": []string{heardWords, missing}}))
	if out.Memory.State != memory.StateCandidate || out.Memory.Sources[0].Kind != memory.SourceSession {
		t.Fatalf("one missing: %+v", out.Memory)
	}
	w := strings.Join(out.Warnings, " ")
	if !strings.Contains(w, "「"+missing+"」") || strings.Contains(w, "「"+heardWords+"」") {
		t.Fatalf("warnings %v", out.Warnings)
	}
	for _, args := range []map[string]any{
		factQuote("비어 있음", map[string]any{"kind": "quote", "excerpts": []string{" ", ""}}),
		factQuote("다른 출처", map[string]any{"kind": "file", "ref": "/w/a", "excerpts": []string{heardWords}}),
		factQuote("너무 많음", map[string]any{"kind": "quote", "excerpts": make([]string, maxExcerpts+1)}),
	} {
		if _, res := e.try(args); !res.IsError {
			t.Fatalf("accepted %v", args)
		}
	}
}

// V-8: userQuote가 발언 기록에 없으면 사용자 말 기억을 고칠 수 없다. 따라잡아 찾으면 고친다.
func TestUpdate_userQuote는_발언_기록과_대조한다(t *testing.T) {
	f := &fakeTrail{}
	e := trailEnv(t, f, "claude", "A")
	e.hear(heardWords)
	m := e.save(factQuote("로그 보관", map[string]any{"kind": "quote", "excerpt": heardWords})).Memory
	var out MemoryOut
	res := call(t, e.cs, "memory_update", map[string]any{"id": m.ID, "title": "로그 보관 14일", "userQuote": "14일로 바꿔 줘 정말로"}, &out)
	if !res.IsError || !strings.Contains(text(res), i18n.T("trail.user_quote.not_found", memory.UtteranceDays)) {
		t.Fatalf("not found quote changed it: %v %s", res.IsError, text(res))
	}
	if got, _ := e.s.Get(m.ID); got.Title != "로그 보관" {
		t.Fatalf("changed: %s", got.Title)
	}
	f.words = "14일로 바꿔 줘 정말로"
	if res := call(t, e.cs, "memory_update", map[string]any{"id": m.ID, "title": "로그 보관 14일", "userQuote": "14일로 바꿔 줘 정말로"}, &out); res.IsError {
		t.Fatalf("caught-up quote refused: %s", text(res))
	}
	if len(f.calls) != 2 {
		t.Fatalf("catch-up calls %v", f.calls)
	}
}

// 기록을 남기지 않는 호스트(30일 안 발언이 하나도 없음)에서는 지금처럼 받고 「대조 못 함」을 알린다.
func TestUpdate_발언_기록이_없으면_받고_대조_못_함을_알린다(t *testing.T) {
	e := newQuoteEnv(t, Options{Project: "project:x", Version: "test"})
	m := e.save(factQuote("로그 보관", map[string]any{"kind": "quote", "excerpt": heardWords})).Memory
	var out MemoryOut
	if res := call(t, e.cs, "memory_update", map[string]any{"id": m.ID, "title": "로그 보관 14일", "userQuote": "14일로 바꿔"}, &out); res.IsError {
		t.Fatalf("refused: %s", text(res))
	}
	if !strings.Contains(strings.Join(out.Warnings, " "), i18n.T("trail.user_quote.unchecked", memory.UtteranceDays)) {
		t.Fatalf("warnings %v", out.Warnings)
	}
}

func TestForget와_Decide도_userQuote를_대조한다(t *testing.T) {
	e := trailEnv(t, &fakeTrail{}, "claude", "A")
	e.hear(heardWords)
	m := e.save(factQuote("로그 보관", map[string]any{"kind": "quote", "excerpt": heardWords})).Memory
	note := i18n.T("trail.user_quote.not_found", memory.UtteranceDays)
	res := call(t, e.cs, "memory_forget", map[string]any{"ids": []string{m.ID}, "userQuote": "그 기억은 지워 버려"}, nil)
	if !res.IsError || !strings.Contains(text(res), note) {
		t.Fatalf("forget: %v %s", res.IsError, text(res))
	}
	if _, err := e.s.Get(m.ID); err != nil {
		t.Fatalf("forgotten: %v", err)
	}
	res = call(t, e.cs, "proposal_decide", map[string]any{"id": "conflict:x", "decision": "dismiss", "userQuote": "그 어긋남은 닫아"}, nil)
	if !res.IsError || !strings.Contains(text(res), note) {
		t.Fatalf("decide: %v %s", res.IsError, text(res))
	}
	e.hear("그 기억은 지워 버려")
	if res := call(t, e.cs, "memory_forget", map[string]any{"ids": []string{m.ID}, "userQuote": "그 기억은 지워 버려"}, nil); res.IsError {
		t.Fatalf("heard quote refused: %s", text(res))
	}
}
