package metrics

import (
	"fmt"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func find(t *testing.T, s *memory.Store, session string, ids ...string) {
	t.Helper()
	host(t, s, "tool.memory_find", "claude", session, map[string]any{"ok": true, "ids": ids})
}

func learn(t *testing.T, s *memory.Store, tool, session string, ok bool) {
	t.Helper()
	host(t, s, "tool.memory_learn_"+tool, "claude", session, map[string]any{"ok": ok})
}

// 정리 에이전트는 서브에이전트라 그 도구 사건의 세션이 주 대화와 같다. 재료를 받은 때부터 끝낼 때까지의
// 찾기·읽기는 대화의 수가 아니다.
func TestTracking_정리_에이전트의_찾기와_읽기는_세지_않는다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-03-01", 9, 0)
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1"}})
	learn(t, s, "material", "A", true)
	find(t, s, "A", "m-1", "m-2")
	find(t, s, "A")
	get(t, s, "A", "m-1", "m-2")
	learn(t, s, "done", "A", true)
	find(t, s, "A", "m-3")
	get(t, s, "A", "m-3")
	sr := total(t, s, "2026-03-01", "2026-03-01").Search
	if sr.Finds != 1 || sr.FindsEmpty != 0 || sr.Missed != 1 || sr.Read != (Tiers{}) || fmt.Sprint(sr.FindRank) != "map[1:1]" {
		t.Errorf("search %+v", sr)
	}
}

// 끝냄이 없는 정리(에이전트가 죽음)는 잠금 표의 만료(memory.LearnRunTTL) 뒤에는 막지 않는다. 다른 세션과
// 재료를 받지 못한 호출은 처음부터 막지 않는다.
func TestTracking_끝내지_않은_정리는_표의_만료까지만_뺀다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-03-01", 9, 0)
	learn(t, s, "material", "A", true)
	learn(t, s, "material", "F", false)
	clock(s, "2026-03-01", 10, 59)
	find(t, s, "A", "m-1")
	find(t, s, "F", "m-f")
	find(t, s, "B", "m-b")
	clock(s, "2026-03-01", 11, 0)
	find(t, s, "A", "m-2")
	get(t, s, "A", "m-2")
	sr := total(t, s, "2026-03-01", "2026-03-01").Search
	if sr.Finds != 3 || sr.Missed != 1 {
		t.Errorf("search %+v", sr)
	}
}

// 같은 날의 값은 조회를 어느 날부터 하든 같다: 앞날의 주입·회상·찾기가 그날의 세션 상태를 만든다.
func TestTracking_같은_날의_값은_조회_시작일과_무관하다(t *testing.T) {
	s := tracked(t)
	_, change := saveFact(t, s, "보인 변경", memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "z"})
	clock(s, "2026-03-01", 23, 0)
	prompt(t, s, "claude", "A", map[string]any{"memoryIds": []string{"m-1"}})
	prompt(t, s, "claude", "B", map[string]any{"memoryIds": []string{"m-b"}})
	host(t, s, memory.EventInjectSessionStart, "claude", "C", map[string]any{"changeIds": []string{change}})
	find(t, s, "D", "m-d")
	clock(s, "2026-03-02", 9, 0)
	find(t, s, "A", "m-1")
	get(t, s, "A", "m-1")
	get(t, s, "B", "m-b")
	prompt(t, s, "claude", "B", map[string]any{"memoryIds": []string{"m-b"}})
	host(t, s, memory.EventInjectSessionStart, "claude", "C2", map[string]any{"changeIds": []string{change}})
	get(t, s, "D", "m-d")
	must(s.Revert(change, memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}))
	day := func(from string) string {
		for _, d := range must(Compute(s, from, "2026-03-02")).Tracking.Days {
			if d.Day == "2026-03-02" {
				return fmt.Sprintf("search %+v changed %+v reinjections %d", d.Search, d.Changed, d.Injection.Reinjections)
			}
		}
		return ""
	}
	wide, narrow := day("2026-03-01"), day("2026-03-02")
	if wide != narrow {
		t.Errorf("3/1부터 %s\n3/2부터 %s", wide, narrow)
	}
	sr := total(t, s, "2026-03-02", "2026-03-02")
	if sr.Search.Missed != 1 || sr.Search.Finds != 1 || sr.Search.Shown != (Tiers{}) || sr.Changed.Reverted != 0 {
		t.Errorf("3/2: search %+v changed %+v", sr.Search, sr.Changed)
	}
}

// 세션을 싣는 호스트인지는 조회 기간의 사건만으로 정하지 않는다.
func TestTracking_세션을_잇는_호스트_판정은_조회_시작일과_무관하다(t *testing.T) {
	s := tracked(t)
	clock(s, "2026-02-01", 9, 0)
	host(t, s, "tool.memory_find", "codex", "X", map[string]any{"ok": true, "ids": []string{}})
	clock(s, "2026-03-01", 9, 0)
	prompt(t, s, "codex", "Y", map[string]any{"memoryIds": []string{"m-1"}})
	if sr := total(t, s, "2026-03-01", "2026-03-01").Search; sr.Unlinked != (Tiers{}) || sr.Shown.Sure != 1 {
		t.Errorf("search %+v", sr)
	}
}

// 「되돌려져 있는가」는 원장 사슬 전체로 본다. 꺼 둔 동안의 줄은 되돌리기·다시 살리기로 세지 않을 뿐이다.
func TestTracking_꺼_둔_동안의_되돌리기도_지금_상태에_든다(t *testing.T) {
	ai := memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "a"}
	// steps: 저장한 변경을 차례로 뒤집는다. true면 그 뒤집기는 꺼 둔 동안이다.
	for _, tc := range []struct {
		name                     string
		steps                    []bool
		reverted, reverts, redos int
	}{
		{"꺼 둔 동안 되돌림", []bool{true}, 1, 0, 0},
		{"되돌린 것을 꺼 둔 동안 살림", []bool{false, true}, 0, 1, 0},
		{"꺼 둔 동안 되돌린 것을 켜고 살림", []bool{true, false}, 0, 0, 1},
	} {
		s := tracked(t)
		on := true
		s.Metrics = func() bool { return on }
		clock(s, "2026-03-01", 9, 0)
		_, change := saveFact(t, s, "가", ai)
		for i, off := range tc.steps {
			minute := 10 * (i + 1)
			mark := func(at int, v bool) {
				clock(s, "2026-03-01", 9, at)
				on = v
				if err := s.MarkMetrics(v); err != nil {
					t.Fatal(err)
				}
			}
			if off {
				mark(minute-2, false)
			}
			clock(s, "2026-03-01", 9, minute)
			change = must(s.Revert(change, ai)).ChangeID
			if off {
				mark(minute+2, true)
			}
		}
		tot := total(t, s, "2026-03-01", "2026-03-01")
		reverted, reverts := 0, 0
		for _, c := range tot.Changes {
			reverted += c.Reverted7d
		}
		for _, c := range tot.Reverts {
			reverts += c.Count
		}
		if reverted != tc.reverted || reverts != tc.reverts || tot.Redos != tc.redos {
			t.Errorf("%s: reverted7d %d reverts %d redos %d, want %d %d %d", tc.name, reverted, reverts, tot.Redos, tc.reverted, tc.reverts, tc.redos)
		}
	}
}
