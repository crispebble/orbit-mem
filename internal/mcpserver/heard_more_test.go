package mcpserver

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// userQuote 대조가 오류를 내면 닫힌 쪽이다: 그 말을 사용자 말로 쓰지 않아 사용자 말 기억을 고치지 못한다.
func TestUpdate_userQuote_대조_오류는_사용자_말로_쓰지_않는다(t *testing.T) {
	e := trailEnv(t, &fakeTrail{}, "claude", "A")
	e.hear(heardWords)
	m := e.save(factQuote("로그 보관", map[string]any{"kind": "quote", "excerpt": heardWords})).Memory
	if _, err := e.s.DB().Exec(`DROP TABLE utterances`); err != nil { // 대조 쿼리가 실패하게 한다
		t.Fatal(err)
	}
	res := call(t, e.cs, "memory_update", map[string]any{"id": m.ID, "title": "로그 보관 14일", "userQuote": heardWords}, nil)
	if !res.IsError || !strings.Contains(text(res), i18n.T("trail.user_quote.error")) {
		t.Fatalf("check error let the quote through: %v %s", res.IsError, text(res))
	}
	if got, _ := e.s.Get(m.ID); got.Title != "로그 보관" {
		t.Fatalf("changed: %s", got.Title)
	}
}

// 대조를 면하는 것은 사람 통로(actor user)뿐이다: AI 통로는 같은 말이 기록에 없으면 거절된다.
func TestUpdate_userQuote_대조는_사람_통로만_면한다(t *testing.T) {
	for _, c := range []struct {
		actor string
		ok    bool
	}{{memory.ActorUser, true}, {memory.ActorAI, false}, {"", false}} {
		f := &fakeTrail{}
		e := newQuoteEnv(t, Options{Project: "project:x", Version: "test", Actor: c.actor, Host: "claude", Session: "A", Transcript: f})
		e.hear(heardWords)
		m := e.save(factQuote("로그 보관", map[string]any{"kind": "quote", "excerpt": heardWords})).Memory
		res := call(t, e.cs, "memory_update", map[string]any{"id": m.ID, "title": "로그 보관 14일", "userQuote": "기록에 없는 말로 바꿔 줘"}, nil)
		if res.IsError == c.ok {
			t.Fatalf("actor %q: error %v %s", c.actor, res.IsError, text(res))
		}
		if c.ok && len(f.calls) != 0 {
			t.Fatalf("actor %q: caught up %v", c.actor, f.calls)
		}
	}
}
