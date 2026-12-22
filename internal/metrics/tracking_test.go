package metrics

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func clock(s *memory.Store, day string, hour, minute int) {
	d, _ := time.ParseInLocation("2006-01-02", day, time.Local)
	t := d.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
	s.Now = func() time.Time { return t }
}

func tracked(t *testing.T) *memory.Store {
	t.Helper()
	s := store(t, time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local))
	s.Metrics = func() bool { return true }
	clock(s, "2026-01-01", 0, 0)
	if err := s.MarkMetrics(true); err != nil { // 시험의 모든 시각보다 앞서 켰다
		t.Fatal(err)
	}
	clock(s, "2026-03-01", 9, 0)
	return s
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func record(t *testing.T, s *memory.Store, kind, session string, data any) {
	t.Helper()
	if err := s.RecordEvent(memory.Event{Kind: kind, Host: "claude", Session: session}, data); err != nil {
		t.Fatal(err)
	}
}

func writeLines(w []WriteCount) []string {
	var out []string
	for _, c := range w {
		out = append(out, fmt.Sprintf("%s %s %s %s %d", c.Channel, c.Op, c.Kind, c.Scope, c.Count))
	}
	slices.Sort(out)
	return out
}

func TestTracking_꺼져_있으면_집계하지_않고_켜는_법을_보인다(t *testing.T) {
	s := store(t, time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local))
	must(s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "가", Source: memory.Source{Kind: memory.SourceSession}}))
	r := must(Compute(s, "2026-03-01", "2026-03-01"))
	if r.Tracking.Enabled || r.Tracking.Total != nil || len(r.Tracking.Days) != 0 {
		t.Fatalf("tracking = %+v", r.Tracking)
	}
	text := RenderIn(r, i18n.KO)
	for _, want := range []string{"지표 수집이 꺼져 있음", "orbit-mem config set metrics true"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q가 없다:\n%s", want, text)
		}
	}
}

// 손으로 센 값: 저장 3(대화 2 · CLI 1), 고침 1, 대체 1, pin 1, unpin 1, 치움 1.
// 되돌리기 2: 고침을 30분 뒤(1h), 치움을 3일 뒤(7d).
func TestTracking_쓰기와_되돌리기는_원장에서_센다(t *testing.T) {
	s := tracked(t)
	chat := memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "a"}
	cli := memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}
	save := func(who memory.Who, in memory.SaveInput) memory.Memory {
		in.Who = who
		in.Source = memory.Source{Kind: memory.SourceQuote, Excerpt: in.Title}
		m, _, err := s.SaveWith(in)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	clock(s, "2026-03-01", 9, 0)
	a := save(chat, memory.SaveInput{Kind: memory.KindRule, Title: "규칙 가", Topic: "가", Scope: memory.ScopeGlobal, Body: "처음"})
	b := save(chat, memory.SaveInput{Kind: memory.KindFact, Title: "사실 나", Topic: "나", Scope: "project:github.com/me/app", Body: "처음"})
	clock(s, "2026-03-02", 9, 0)
	body := "고친 본문"
	_, up, err := s.UpdateWith(memory.UpdateInput{ID: a.ID, Body: &body, Action: "edit", Who: chat})
	if err != nil {
		t.Fatal(err)
	}
	clock(s, "2026-03-02", 9, 30)
	must(s.Revert(up.ChangeID, chat))
	clock(s, "2026-03-02", 10, 0)
	save(cli, memory.SaveInput{Kind: memory.KindFact, Title: "사실 다", Topic: "나", Scope: "project:github.com/me/app", Body: "새 값"}) // b를 대체
	must(s.Pin(a.ID, chat))
	must(s.Unpin(a.ID, chat))
	removed := memory.StateRemoved
	_, rm, err := s.UpdateWith(memory.UpdateInput{ID: a.ID, State: &removed, Action: memory.StateRemoved, Who: chat})
	if err != nil {
		t.Fatal(err)
	}
	clock(s, "2026-03-05", 10, 0)
	must(s.Revert(rm.ChangeID, chat))
	_ = b

	clock(s, "2026-03-20", 9, 0)
	r := must(Compute(s, "2026-03-01", "2026-03-10"))
	tot := r.Tracking.Total
	if !r.Tracking.Enabled || tot == nil {
		t.Fatalf("tracking = %+v", r.Tracking)
	}
	want := []string{
		"cli save fact repo 1",
		"cli supersede fact repo 1",
		"conversation edit rule user 1",
		"conversation pin rule user 1",
		"conversation remove rule user 1",
		"conversation save fact repo 1",
		"conversation save rule user 1",
		"conversation unpin rule user 1",
	}
	if got := writeLines(tot.Writes); !slices.Equal(got, want) {
		t.Errorf("writes:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var rev []string
	for _, c := range tot.Reverts {
		rev = append(rev, fmt.Sprintf("%s %s %s %d", c.Channel, c.Change, c.Within, c.Count))
	}
	slices.Sort(rev)
	if want := []string{"conversation remove 7d 1", "conversation update 1h 1"}; !slices.Equal(rev, want) {
		t.Errorf("reverts %v, want %v", rev, want)
	}
	// 변경(되돌리기 줄 제외): 대화 저장 2 · 고침 1 · pin 1 · unpin 1 · 치움 1 = 6, CLI 1. 되돌린 것 2(대화).
	got := map[string]ChangeCount{}
	for _, c := range tot.Changes {
		got[c.Channel] = c
	}
	if c := got["conversation"]; c.Changes != 6 || c.Reverted7d != 2 || c.Matured != 6 || c.MaturedReverted7d != 2 {
		t.Errorf("conversation changes %+v", c)
	}
	if c := got["cli"]; c.Changes != 1 || c.Reverted7d != 0 || c.Matured != 1 {
		t.Errorf("cli changes %+v", c)
	}
	var days []string
	for _, d := range r.Tracking.Days {
		days = append(days, d.Day)
	}
	if want := []string{"2026-03-01", "2026-03-02", "2026-03-05"}; !slices.Equal(days, want) {
		t.Errorf("days %v, want %v", days, want)
	}
	// 7일이 지나지 않은 변경은 matured에 들지 않는다.
	clock(s, "2026-03-04", 9, 0)
	r = must(Compute(s, "2026-03-01", "2026-03-04"))
	for _, c := range r.Tracking.Total.Changes {
		if c.Matured != 0 {
			t.Errorf("아직 7일이 안 됨: %+v", c)
		}
	}
}

// 손으로 센 값은 각 단언 옆에 적는다. 사건 자료의 꼴은 훅·도구가 남기는 것과 같다.
func TestTracking_주입_찾기_갈무리_바뀐것_다리_정리(t *testing.T) {
	s := tracked(t)
	ai := memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "a"}
	clock(s, "2026-03-01", 8, 0)
	// 「바뀐 것」으로 보일 변경 하나(뒤에 되돌린다)와 되돌리지 않을 변경 하나
	save := func(title string) memory.SaveReport {
		_, rep, err := s.SaveWith(memory.SaveInput{Kind: memory.KindFact, Title: title, Topic: title, Scope: memory.ScopeGlobal, Who: memory.Who{Actor: memory.ActorAI, Session: "z"},
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	c1, c2 := save("하나"), save("둘")

	clock(s, "2026-03-01", 9, 0)
	record(t, s, memory.EventInjectSessionStart, "a", map[string]any{"memoryIds": []string{"m-core"}, "chars": 1000, "changeIds": []string{c1.ChangeID, c2.ChangeID}})
	// 요청 1: 회상 m-1(확실), m-2(후보). 요청 2: 회상 없음. 요청 3: m-1 다시(재주입 1), 갈무리 줄.
	record(t, s, memory.EventInjectPrompt, "a", map[string]any{"memoryIds": []string{"m-1", "m-2"}, "candidates": []string{"m-2"}, "chars": 100})
	record(t, s, memory.EventInjectPrompt, "a", map[string]any{"memoryIds": []string{}, "chars": 0})
	record(t, s, memory.EventInjectPrompt, "a", map[string]any{"memoryIds": []string{"m-1"}, "chars": 40, "nudge": true})
	clock(s, "2026-03-01", 9, 5)
	// 갈무리 줄 뒤 같은 세션의 저장
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "남김", Scope: memory.ScopeGlobal, Who: ai, Source: memory.Source{Kind: memory.SourceSession}}); err != nil {
		t.Fatal(err)
	}
	// 찾기: 결과 [m-9 m-2 m-7], 읽음 m-2(순위 2), m-9(순위 1), m-7은 안 읽음. 빈 찾기 1.
	record(t, s, "tool.memory_find", "a", map[string]any{"ok": true, "results": 3, "ids": []string{"m-9", "m-2", "m-7"}})
	record(t, s, "tool.memory_find", "a", map[string]any{"ok": true, "results": 0, "ids": []string{}})
	record(t, s, "tool.memory_find", "a", map[string]any{"ok": false})
	record(t, s, "tool.memory_get", "a", map[string]any{"ok": true, "ids": []string{"m-2", "m-9"}})
	record(t, s, "tool.memory_get", "a", map[string]any{"ok": true, "ids": []string{"m-2"}}) // 다시 읽어도 한 번
	record(t, s, "tool.memory_get", "", map[string]any{"ok": true, "ids": []string{"m-1"}})  // 세션을 모르는 호출
	record(t, s, "tool.memory_get", "run-x", map[string]any{"ok": true, "ids": []string{"m-1"}})
	// 다른 세션: 압축(reset) 뒤 같은 기억은 재주입이 아니다. 갈무리 줄은 보였지만 뒤에 저장이 없다.
	record(t, s, memory.EventInjectPrompt, "b", map[string]any{"memoryIds": []string{"m-1"}, "chars": 60})
	record(t, s, memory.EventMetricReset, "b", map[string]any{})
	record(t, s, memory.EventInjectSessionStart, "b", map[string]any{"memoryIds": []string{"m-1"}, "chars": 500})
	record(t, s, memory.EventMetricReset, "b", map[string]any{})
	record(t, s, memory.EventInjectPrompt, "b", map[string]any{"memoryIds": []string{"m-1"}, "chars": 60})
	record(t, s, memory.EventMetricNudge, "b", map[string]any{})
	record(t, s, memory.EventMetricBridge, "", map[string]any{"new": 3, "changed": 1})
	record(t, s, memory.EventMetricBridge, "", map[string]any{"new": 0, "changed": 2})
	record(t, s, memory.EventMetricLearnReport, "", map[string]any{"run": "lr-1", "changeId": c2.ChangeID, "items": []map[string]any{
		{"kind": "add", "applied": 2}, {"kind": "remove", "applied": 0, "rejected": map[string]int{"not_live": 1}}}})

	clock(s, "2026-03-02", 9, 0)
	must(s.Revert(c2.ChangeID, ai))

	clock(s, "2026-03-03", 9, 0)
	r := must(Compute(s, "2026-03-01", "2026-03-03"))
	tot := r.Tracking.Total
	if tot == nil {
		t.Fatal("no total")
	}
	if got, want := tot.Injection, (InjectionCount{SessionStarts: 2, SessionStartChars: 1500, Prompts: 5, PromptChars: 260, Reinjections: 1}); got != want {
		t.Errorf("injection %+v, want %+v", got, want)
	}
	// 요청 5 중 회상 4. 보인 (세션,기억): a/m-1, a/m-2(후보), b/m-1 = 확실 2 · 후보 1. 읽음: a/m-2(후보).
	// 놓침: a/m-9(넣은 적 없이 찾아 읽음). 세션을 모르는 get 2.
	s0 := tot.Search
	if s0.Requests != 5 || s0.Recalled != 4 || s0.Shown != (Tiers{Sure: 2, Candidate: 1}) || s0.Read != (Tiers{Candidate: 1}) ||
		s0.Finds != 2 || s0.FindsEmpty != 1 || s0.Missed != 1 || s0.UnlinkedGets != 2 {
		t.Errorf("search %+v", s0)
	}
	if fmt.Sprint(s0.FindRank) != "map[1:1 2:1]" {
		t.Errorf("find rank %v", s0.FindRank)
	}
	if got, want := tot.Nudge, (NudgeCount{Shown: 2, Followed: 1}); got != want {
		t.Errorf("nudge %+v", got)
	}
	if got, want := tot.Changed, (ChangedCount{Blocks: 1, Changes: 2, Reverted: 1}); got != want {
		t.Errorf("changed %+v", got)
	}
	if got, want := tot.Bridge, (BridgeCount{New: 3, Changed: 3}); got != want {
		t.Errorf("bridge %+v", got)
	}
	if len(tot.Cleanup) != 1 || !tot.Cleanup[0].Reverted7d || tot.Cleanup[0].Run != "lr-1" || len(tot.Cleanup[0].Items) != 2 {
		t.Errorf("cleanup %+v", tot.Cleanup)
	}

	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"tracking":{"enabled":true,"periods":[{"from":`, `"days":[{"day":"2026-03-01"`, `"total":{`, `"injection":{"sessionStarts":2`, `"findRank":{"1":1,"2":1}`, `"cleanup":[{"run":"lr-1"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("json에 %s가 없다:\n%s", key, b)
		}
	}
	for _, lg := range []i18n.Lang{i18n.KO, i18n.EN} {
		text := RenderIn(r, lg)
		if strings.Contains(text, "metrics.") || strings.Contains(text, "%!") {
			t.Errorf("%s 글이 깨졌다:\n%s", lg, text)
		}
		t.Log("\n" + text)
	}
}
