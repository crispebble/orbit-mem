package host_test

// 실사용 지표(설정 metrics, 계획 T10): 훅이 남기는 사건. 꺼져 있으면 새 사건도 새 칸도 없고, 켜도 글은 넣지 않는다.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/metrics"
)

// metricRun runs one session with a changed memory to tell, a recall, a nudge, a compaction and a read of the
// recalled memory, and gives the store.
func metricRun(t *testing.T, on bool) (*memory.Store, memory.Memory) {
	t.Helper()
	e := newEnv(t)
	e.cfg.Metrics = on
	s := e.store()
	m := save(t, s, memory.SaveInput{Kind: memory.KindLesson, Title: "제목표지 배포 순서 점검", Body: "본문표지 배포 순서를 점검한다", Topic: "배포 점검", Scope: memory.ScopeGlobal})
	if err := s.SetNudgeInterval(1); err != nil {
		t.Fatal(err)
	}
	// 「바뀐 것」: 먼저 이 호스트가 본 자리를 만들고, 다른 세션이 사용자 말 기억을 고친다.
	started(e.adapter("S0"), host.SourceStartup)
	body := "본문표지 고친 배포 순서를 점검한다"
	if _, err := s.Update(memory.UpdateInput{ID: m.ID, Body: &body, Action: "edit", Who: memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "other"}}); err != nil {
		t.Fatal(err)
	}
	a := e.adapter("S1")
	started(a, host.SourceStartup)
	a.recall(host.OpRecall, map[string]any{"prompt": "요청표지 배포 순서 점검해줘"})
	e.svc.Wait() // 요청의 사용 사건은 답 뒤에 쓴다: 읽기 사건보다 먼저 남게 한다
	if _, err := a.do(host.OpCall, map[string]any{"name": "memory_get", "args": map[string]any{"ids": []string{m.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.do(host.OpReset, nil); err != nil {
		t.Fatal(err)
	}
	e.svc.Wait()
	return s, m
}

func TestMetric_꺼져_있으면_새_사건도_새_칸도_없다(t *testing.T) {
	s, _ := metricRun(t, false)
	for _, ev := range events(t, s) {
		if strings.HasPrefix(ev.Kind, memory.EventMetricPrefix) {
			t.Errorf("새 사건 %s", ev.Kind)
		}
		for _, key := range []string{`"changeIds"`, `"nudge"`, `"candidates"`, `"recallTitleIds"`} {
			if strings.Contains(string(ev.Data), key) {
				t.Errorf("%s에 새 칸 %s: %s", ev.Kind, key, ev.Data)
			}
		}
	}
}

func TestMetric_켜면_바뀐것_갈무리_reset을_남기고_글은_넣지_않는다(t *testing.T) {
	s, m := metricRun(t, true)
	seen := map[string]bool{}
	for _, ev := range events(t, s) {
		if strings.Contains(string(ev.Data), "표지") {
			t.Errorf("사건에 글이 있다: %s %s", ev.Kind, ev.Data)
		}
		var d struct {
			ChangeIDs []string `json:"changeIds"`
			Nudge     bool     `json:"nudge"`
		}
		_ = json.Unmarshal(ev.Data, &d)
		if ev.Kind == memory.EventInjectSessionStart && ev.Session == "S1" && len(d.ChangeIDs) == 1 {
			seen["changes"] = true
		}
		if ev.Kind == memory.EventInjectPrompt && d.Nudge {
			seen["nudge"] = true
		}
		if ev.Kind == memory.EventMetricReset && ev.Session == "S1" {
			seen["reset"] = true
		}
	}
	if fmt.Sprint(seen) != "map[changes:true nudge:true reset:true]" {
		t.Fatalf("seen %v: %v", seen, kinds(events(t, s)))
	}
	day := memory.Day(s.Now())
	s.Metrics = func() bool { return true }
	r, err := metrics.Compute(s, day, day)
	if err != nil {
		t.Fatal(err)
	}
	tot := r.Tracking.Total
	if tot.Changed.Blocks != 1 || tot.Changed.Changes != 1 || tot.Nudge.Shown != 1 || tot.Search.Shown.Sure != 1 || tot.Search.Read.Sure != 1 {
		t.Fatalf("total %+v (memory %s)", tot, m.ID)
	}
}

// 「바뀐 것」의 변경 id는 덩이 머리 뒤에서만 읽는다: 상시 핵심 본문이 같은 꼴을 인용해도 세지 않는다.
func TestMetric_핵심_본문의_같은_꼴은_바뀐_것으로_세지_않는다(t *testing.T) {
	e := newEnv(t)
	e.cfg.Metrics = true
	s := e.store()
	pin(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "인용하는 규칙", Body: "예: - 대체 「제목」 — l-deadbeef0000", Scope: memory.ScopeGlobal})
	m := save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "바뀔 사실", Body: "처음", Scope: memory.ScopeGlobal})
	started(e.adapter("S0"), host.SourceStartup)
	body := "고침"
	if _, err := s.Update(memory.UpdateInput{ID: m.ID, Body: &body, Action: "edit", Who: memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "other"}}); err != nil {
		t.Fatal(err)
	}
	started(e.adapter("S1"), host.SourceStartup)
	e.svc.Wait()
	for _, ev := range events(t, s) {
		if strings.Contains(string(ev.Data), "deadbeef") {
			t.Fatalf("본문의 인용을 셌다: %s", ev.Data)
		}
		if ev.Session == "S1" && ev.Kind == memory.EventInjectSessionStart && !strings.Contains(string(ev.Data), `"changeIds":["l-`) {
			t.Fatalf("바뀐 것 id가 없다: %s", ev.Data)
		}
	}
}

// 도구 직전의 가리킴 줄은 제목만 준 것이다: 지표를 켰을 때만 주입 사건에 그 id를 따로 남긴다.
func TestMetric_제목만_준_id는_켰을_때만_사건에_남는다(t *testing.T) {
	for _, on := range []bool{false, true} {
		e := newEnv(t)
		e.cfg.Metrics = on
		s := e.store()
		for i := 0; i < 4; i++ {
			save(t, s, memory.SaveInput{Kind: memory.KindRule, Title: fmt.Sprintf("도구 규칙 %d", i), Topic: fmt.Sprintf("도구 %d", i), Scope: memory.ScopeGlobal, Tools: []string{"Deploy"}})
		}
		e.adapter("S1").recall(host.OpToolContext, map[string]any{"tool": "Deploy"})
		e.svc.Wait()
		var data string
		for _, ev := range events(t, s) {
			if ev.Kind == memory.EventInjectTool {
				data = string(ev.Data)
			}
		}
		var d struct {
			MemoryIDs []string `json:"memoryIds"`
			TitleIDs  []string `json:"titleIds"`
		}
		if err := json.Unmarshal([]byte(data), &d); err != nil {
			t.Fatal(data, err)
		}
		want := 0
		if on {
			want = 2 // 본문 2개(MaxToolMemories), 나머지 2개는 가리킴 줄
		}
		if len(d.MemoryIDs) != 4 || len(d.TitleIDs) != want {
			t.Fatalf("on=%v data %s", on, data)
		}
	}
}

// 요청 회상의 두 단: 후보 줄의 id와 제목만 준 확실한 줄의 id를 지표를 켰을 때만 따로 남긴다.
func TestMetric_회상의_후보와_제목_줄은_켰을_때만_사건에_남는다(t *testing.T) {
	for _, on := range []bool{false, true} {
		e := newEnv(t)
		e.cfg.Metrics = on
		s := e.store()
		for i := 0; i < 5; i++ {
			save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: fmt.Sprintf("kafka consumer lag alert %d", i), Topic: fmt.Sprintf("lag %d", i), Body: "Page the on call person when the lag stays high.", Scope: memory.ScopeGlobal})
		}
		e.adapter("S1").recall(host.OpRecall, map[string]any{"prompt": "kafka consumer lag alert"})
		e.svc.Wait()
		var data string
		for _, ev := range events(t, s) {
			if ev.Kind == memory.EventInjectPrompt {
				data = string(ev.Data)
			}
		}
		var d struct {
			MemoryIDs    []string `json:"memoryIds"`
			Candidates   []string `json:"candidates"`
			RecallTitles []string `json:"recallTitleIds"`
		}
		if err := json.Unmarshal([]byte(data), &d); err != nil {
			t.Fatal(data, err)
		}
		if len(d.MemoryIDs) != 5 {
			t.Fatalf("on=%v data %s", on, data)
		}
		var titles, candidates []string
		if on {
			titles, candidates = d.MemoryIDs[1:3], d.MemoryIDs[3:] // 확실한 줄 3(요약은 첫 줄), 후보 2
		}
		if !slices.Equal(d.RecallTitles, titles) || !slices.Equal(d.Candidates, candidates) {
			t.Errorf("on=%v data %s", on, data)
		}
	}
}
