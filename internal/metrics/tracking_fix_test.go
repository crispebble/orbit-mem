package metrics

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func total(t *testing.T, s *memory.Store, from, to string) Tally {
	t.Helper()
	r := must(Compute(s, from, to))
	if r.Tracking.Total == nil {
		t.Fatalf("tracking = %+v", r.Tracking)
	}
	return *r.Tracking.Total
}

func saveFact(t *testing.T, s *memory.Store, title string, who memory.Who) (memory.Memory, string) {
	t.Helper()
	m, rep, err := s.SaveWith(memory.SaveInput{Kind: memory.KindFact, Title: title, Topic: title, Scope: memory.ScopeGlobal, Who: who,
		Source: memory.Source{Kind: memory.SourceSession}})
	if err != nil {
		t.Fatal(err)
	}
	return m, rep.ChangeID
}

func host(t *testing.T, s *memory.Store, kind, h, session string, data any) {
	t.Helper()
	if err := s.RecordEvent(memory.Event{Kind: kind, Host: h, Session: session}, data); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, s *memory.Store, session string, ids ...string) {
	t.Helper()
	host(t, s, "tool.memory_get", "claude", session, map[string]any{"ok": true, "ids": ids})
}

func prompt(t *testing.T, s *memory.Store, h, session string, data map[string]any) {
	t.Helper()
	host(t, s, memory.EventInjectPrompt, h, session, data)
}

func parent(t *testing.T, s *memory.Store, session, of, via string) {
	t.Helper()
	ok, err := s.AdvanceTranscript("claude", session, nil, memory.TranscriptCursor{Path: "/x/" + session, ParentSession: of, ParentVia: via})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
}

// MCP 서버는 /clear 뒤에도 옛 세션 id A로 남고 훅은 새 id B를 쓴다: 읽은 위치 표의 clear·compact 사슬로 잇는다.
// fork는 따르지 않고 고리는 잇지 않는다.
func TestTracking_clear_뒤의_세션은_뿌리로_이어_센다(t *testing.T) {
	s := tracked(t)
	parent(t, s, "B", "A", "clear")
	parent(t, s, "B2", "B", "compact")
	parent(t, s, "F", "A", "fork")
	parent(t, s, "D", "E", "clear")
	parent(t, s, "E", "D", "clear")
	clock(s, "2026-03-01", 9, 0)
	prompt(t, s, "claude", "B2", map[string]any{"memoryIds": []string{"m-1"}, "nudge": true})
	prompt(t, s, "claude", "F", map[string]any{"memoryIds": []string{"m-f"}})
	prompt(t, s, "claude", "D", map[string]any{"memoryIds": []string{"m-d"}})
	clock(s, "2026-03-01", 9, 5)
	saveFact(t, s, "뒤의 저장", memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "A"})
	get(t, s, "A", "m-1", "m-f")
	get(t, s, "E", "m-d")
	tot := total(t, s, "2026-03-01", "2026-03-01")
	if tot.Search.Read != (Tiers{Sure: 1}) {
		t.Errorf("read %+v: m-1만 이어져야 한다", tot.Search.Read)
	}
	if tot.Nudge != (NudgeCount{Shown: 1, Followed: 1}) {
		t.Errorf("nudge %+v", tot.Nudge)
	}
}

func TestTracking_재주입은_본문을_두_번_준_것만이고_세션_키는_훅의_것이다(t *testing.T) {
	s := tracked(t)
	parent(t, s, "B", "A", "clear")
	clock(s, "2026-03-01", 9, 0)
	host(t, s, memory.EventInjectTool, "claude", "A", map[string]any{"memoryIds": []string{"m-1", "m-2"}, "titleIds": []string{"m-2"}})
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-2"}})                              // 제목만 받았던 것의 본문: 재주입 아님
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1"}, "titleIds": []string{"m-1"}}) // 본문 뒤의 제목: 아님
	prompt(t, s, "claude", "B", map[string]any{"memoryIds": []string{"m-1"}})                              // /clear 뒤의 훅 세션: 아님
	if n := total(t, s, "2026-03-01", "2026-03-01").Injection.Reinjections; n != 0 {
		t.Errorf("reinjections %d, want 0", n)
	}
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1"}})
	if n := total(t, s, "2026-03-01", "2026-03-01").Injection.Reinjections; n != 1 {
		t.Errorf("reinjections %d, want 1", n)
	}
}

// 확실한 회상 줄도 요약이 없으면 제목만 준 것이다: 회상 수에는 들고, 뒤에 본문을 주어도 재주입이 아니다.
func TestTracking_제목만_준_회상_줄은_회상_수에_들고_재주입_판정에서는_빠진다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-03-01", 9, 0)
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1", "m-2", "m-3"}, "recallTitleIds": []string{"m-2"}, "candidates": []string{"m-3"}})
	host(t, s, memory.EventInjectTool, "claude", "A", map[string]any{"memoryIds": []string{"m-2", "m-3"}})
	tot := total(t, s, "2026-03-01", "2026-03-01")
	if tot.Search.Shown != (Tiers{Sure: 2, Candidate: 1}) || tot.Injection.Reinjections != 0 {
		t.Errorf("shown %+v reinjections %d", tot.Search.Shown, tot.Injection.Reinjections)
	}
	host(t, s, memory.EventInjectTool, "claude", "A", map[string]any{"memoryIds": []string{"m-1"}})
	if n := total(t, s, "2026-03-01", "2026-03-01").Injection.Reinjections; n != 1 {
		t.Errorf("reinjections %d, want 1", n)
	}
}

// 세션 시작에 본문이 든 핵심 규칙을 도구 직전이 다시 주는 것은 정해진 동작이다(도구를 부를 때 떠올리게 한다): 재주입이 아니다.
// 그 뒤에 또 주면 재주입이다.
func TestTracking_세션_시작의_핵심을_도구_직전이_다시_주는_것은_재주입이_아니다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-03-01", 9, 0)
	host(t, s, memory.EventInjectSessionStart, "claude", "A", map[string]any{"memoryIds": []string{"m-core"}})
	host(t, s, memory.EventInjectTool, "claude", "A", map[string]any{"memoryIds": []string{"m-core"}})
	if n := total(t, s, "2026-03-01", "2026-03-01").Injection.Reinjections; n != 0 {
		t.Errorf("reinjections %d, want 0", n)
	}
	host(t, s, memory.EventInjectTool, "claude", "A", map[string]any{"memoryIds": []string{"m-core"}})
	if n := total(t, s, "2026-03-01", "2026-03-01").Injection.Reinjections; n != 1 {
		t.Errorf("reinjections %d, want 1", n)
	}
}

func TestTracking_새_기억과_정정_줄은_회상_수에_넣지_않고_후보는_센다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-03-01", 9, 0)
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1", "m-news"}, "titleIds": []string{"m-news"}, "candidates": []string{"m-c"}})
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-news2"}, "titleIds": []string{"m-news2"}})
	get(t, s, "A", "m-news", "m-c")
	sr := total(t, s, "2026-03-01", "2026-03-01").Search
	if sr.Requests != 2 || sr.Recalled != 1 || sr.Shown != (Tiers{Sure: 1, Candidate: 1}) || sr.Read != (Tiers{Candidate: 1}) {
		t.Errorf("search %+v", sr)
	}
}

func TestTracking_세션을_이을_수_없는_호스트는_읽음_따름_분모에서_빼고_호스트별로_둔다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-03-01", 9, 0)
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1"}, "nudge": true})
	prompt(t, s, "codex", "X", map[string]any{"memoryIds": []string{"m-2", "m-3"}, "nudge": true})
	host(t, s, "tool.memory_get", "", "run-abc", map[string]any{"ok": true, "ids": []string{"m-2"}})
	r := must(Compute(s, "2026-03-01", "2026-03-01"))
	tot := r.Tracking.Total
	if tot.Search.Shown.Sure != 3 || tot.Search.Unlinked.Sure != 2 || tot.Nudge.Shown != 2 || tot.Nudge.Unlinked != 1 || tot.Search.Missed != 0 {
		t.Errorf("search %+v nudge %+v", tot.Search, tot.Nudge)
	}
	got := map[string]string{}
	for _, h := range r.Tracking.Days[0].Hosts {
		got[h.Host] = fmt.Sprintf("linked %v requests %d shown %d nudge %d", h.Linked, h.Requests, h.Shown.Sure, h.NudgeShown)
	}
	if want := "map[claude:linked true requests 1 shown 1 nudge 1 codex:linked false requests 1 shown 2 nudge 1]"; fmt.Sprint(got) != want {
		t.Errorf("hosts %v, want %v", got, want)
	}
	if text := RenderIn(r, i18n.KO); !strings.Contains(text, "세션을 이을 수 없는 호스트의 회상 2건·갈무리 줄 1번 제외") {
		t.Errorf("제외 안내가 없다:\n%s", text)
	}
}

func TestTracking_되돌리기를_되돌리면_되돌린_것이_아니다(t *testing.T) {
	s := tracked(t)
	ai := memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "a"}
	clock(s, "2026-03-01", 9, 0)
	_, change := saveFact(t, s, "가", ai)
	host(t, s, memory.EventInjectSessionStart, "claude", "b", map[string]any{"memoryIds": []string{}, "changeIds": []string{change}})
	host(t, s, memory.EventMetricLearnReport, "", "", map[string]any{"run": "lr", "changeId": change, "items": []map[string]any{{"kind": "add", "applied": 1}}})
	clock(s, "2026-03-01", 9, 10)
	undo := must(s.Revert(change, ai))
	clock(s, "2026-03-01", 9, 20)
	redo := must(s.Revert(undo.ChangeID, ai))
	check := func(reverts, redos, reverted int) {
		t.Helper()
		tot := total(t, s, "2026-03-01", "2026-03-01")
		n, r7 := 0, 0
		for _, c := range tot.Reverts {
			n += c.Count
		}
		for _, c := range tot.Changes {
			r7 += c.Reverted7d
		}
		cleanup := 0
		if len(tot.Cleanup) == 1 && tot.Cleanup[0].Reverted7d {
			cleanup = 1
		}
		if n != reverts || tot.Redos != redos || r7 != reverted || cleanup != reverted || tot.Changed.Reverted != reverted {
			t.Errorf("reverts %d redos %d reverted7d %d cleanup %d changed %d, want %d %d %d", n, tot.Redos, r7, cleanup, tot.Changed.Reverted, reverts, redos, reverted)
		}
	}
	check(1, 1, 0)
	clock(s, "2026-03-01", 9, 30)
	must(s.Revert(redo.ChangeID, ai))
	check(2, 1, 1)
}

func TestTracking_자동_정리_줄은_쓰기와_7일_비율에서_빼고_통로별로_나눈다(t *testing.T) {
	s := tracked(t)
	ai := memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "a"}
	clock(s, "2026-03-01", 9, 0)
	a, _ := saveFact(t, s, "가", ai)
	b, _ := saveFact(t, s, "나", memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI})
	if _, _, err := s.Link(memory.LinkInput{From: a.ID, To: b.ID, Origin: memory.LinkOriginUser, Who: ai}); err != nil {
		t.Fatal(err)
	}
	must(s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "이번만", Scope: memory.ScopeGlobal, Retention: memory.RetentionVolatile, TTLDays: 1, Who: ai,
		Source: memory.Source{Kind: memory.SourceSession}}))
	clock(s, "2026-03-04", 9, 0)
	if r := s.Tidy(memory.TidyOptions{}); len(r.Errors) > 0 {
		t.Fatal(r.Errors)
	}
	tot := total(t, s, "2026-03-01", "2026-03-04")
	if fmt.Sprint(tot.Auto) != "map[expire:1 link:1]" {
		t.Errorf("auto %v", tot.Auto)
	}
	want := []string{"cli save fact user 1", "conversation save fact user 2"}
	if got := writeLines(tot.Writes); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("writes %v", got)
	}
	got := map[string]int{}
	for _, c := range tot.Changes {
		got[c.Channel] = c.Changes
	}
	if fmt.Sprint(got) != "map[cli:1 conversation:2]" {
		t.Errorf("changes %v", got)
	}
}

// 켜기 전과 꺼 둔 동안의 사건·원장 줄은 세지 않는다. 같은 날이어도 그렇고, 재주입 판정도 이어지지 않는다.
func TestTracking_켜져_있던_구간만_센다(t *testing.T) {
	s := store(t, dayStart("2026-03-01"))
	on := false
	s.Metrics = func() bool { return on }
	ai := memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "a"}
	record := func(hour int) {
		clock(s, "2026-03-01", hour, 0)
		saveFact(t, s, fmt.Sprintf("%d시", hour), ai)
		prompt(t, s, "claude", "a", map[string]any{"memoryIds": []string{"m-1"}, "chars": hour})
	}
	mark := func(hour int, v bool) {
		clock(s, "2026-03-01", hour, 30)
		on = v
		if err := s.MarkMetrics(v); err != nil {
			t.Fatal(err)
		}
	}
	record(8) // 켜기 전(같은 날)
	mark(8, true)
	record(9)
	mark(9, false)
	record(10) // 꺼 둔 동안
	mark(10, true)
	record(11)
	r := must(Compute(s, "2026-03-01", "2026-03-01"))
	tot := r.Tracking.Total
	if tot.Injection.Prompts != 2 || tot.Injection.PromptChars != 20 || tot.Injection.Reinjections != 0 {
		t.Errorf("injection %+v", tot.Injection)
	}
	if got := writeLines(tot.Writes); fmt.Sprint(got) != "[conversation save fact user 2]" {
		t.Errorf("writes %v", got)
	}
	if len(tot.Changes) != 1 || tot.Changes[0].Changes != 2 {
		t.Errorf("changes %+v", tot.Changes)
	}
	b, _ := json.Marshal(r.Tracking)
	if len(r.Tracking.Periods) != 2 || !strings.Contains(string(b), `"periods":[{"from":`) {
		t.Errorf("periods %+v %s", r.Tracking.Periods, b)
	}
}
