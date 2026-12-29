package host_test

// 호스트 계약의 회상과 도구가 뜻 점수(Setup.Meaning)를 쓰는 때와, 바뀐 것을 알리는(Setup.Changed) 때.

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// meaningEnv is newEnv with a service that uses mean and counts the changes it is told of.
func meaningEnv(t *testing.T, mean memory.MeaningFunc) (*env, *atomic.Int32) {
	t.Helper()
	e := newEnv(t)
	changed := &atomic.Int32{}
	e.svc = host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }, Upkeep: e.upkeep,
		Launcher: "human", Parent: "p-default", Meaning: mean, Changed: func() { changed.Add(1) }})
	t.Cleanup(e.svc.Wait)
	return e, changed
}

const meaningPrompt = "커피 기계를 고치려면 어디에 말하나"

func contractMemory(t *testing.T, e *env) memory.Memory {
	return save(t, e.store(), memory.SaveInput{Kind: memory.KindFact, Title: "계약 해지 절차", Scope: memory.ScopeGlobal})
}

func scoresOf(m memory.Memory) *memory.Meaning {
	return &memory.Meaning{Scores: map[string]memory.MeaningScore{m.ID: {Value: 12, TextKey: memory.MeaningTextKey(m)}}, Keyword: 4, Sure: 10.17, Candidate: 8.14,
		Recall: &memory.MeaningRecall{Sure: 7.5, Candidate: 6, Floor: 4}}
}

func TestMeaning_요청_회상과_찾기만_뜻_점수를_부른다(t *testing.T) {
	var asked atomic.Int32
	var m memory.Memory
	e, _ := meaningEnv(t, func([]string) *memory.Meaning { asked.Add(1); return scoresOf(m) })
	m = contractMemory(t, e)
	a := e.adapter("s-1")

	// 부르지 않는 길: 세션 시작, 위임(글을 남기고 하위 에이전트가 시작), 도구 직전, 사소한 요청, 사람이 쓰지 않은 요청, 저장, 읽기.
	a.recall(host.OpContext, map[string]any{"source": "startup"})
	a.recall(host.OpToolContext, map[string]any{"tool": "Bash", "toolInput": meaningPrompt, "task": meaningPrompt, "agentKind": "worker"})
	sub := a
	sub.agent = "ag-1"
	sub.recall(host.OpContext, map[string]any{"audience": "subagent", "agentKind": "worker"})
	a.recall(host.OpRecall, map[string]any{"prompt": "네"})
	a.recall(host.OpRecall, map[string]any{"prompt": meaningPrompt, "origin": "system"})
	for name, args := range map[string]any{
		"memory_save": map[string]any{"kind": "fact", "title": "다른 사실", "appliesTo": "user", "source": map[string]any{"kind": "session", "ref": "x"}},
		"memory_get":  map[string]any{"ids": []string{m.ID}},
	} {
		if _, err := a.do(host.OpCall, map[string]any{"name": name, "args": args}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, mode := range []string{config.RecallOff, config.RecallOnDemand} {
		e.cfg.Recall = mode
		a.recall(host.OpRecall, map[string]any{"prompt": meaningPrompt})
	}
	e.cfg.Recall = ""
	if n := asked.Load(); n != 0 {
		t.Fatalf("뜻 점수를 쓰지 않는 길이 %d번 불렀다", n)
	}

	if r := a.recall(host.OpRecall, map[string]any{"prompt": meaningPrompt}); !strings.Contains(r.Text, m.ID) || asked.Load() != 1 {
		t.Fatalf("asked %d, recall %q", asked.Load(), r.Text)
	}
	out, err := a.do(host.OpCall, map[string]any{"name": "memory_find", "args": map[string]any{"query": "커피 기계"}})
	if err != nil || asked.Load() != 2 || !strings.Contains(jsonOf(t, out), m.ID) {
		t.Fatalf("asked %d, err %v, found %s", asked.Load(), err, jsonOf(t, out))
	}
}

// 확장팩이 느리거나 터져도 훅은 한도 안에서 키워드로 답한다. 점수 함수는 시험이 끝날 때까지 돌아오지 않는다. 시계는 모든 고루틴이
// 멈췄을 때만 가는 가짜라, 컴퓨터가 느려도 결과가 같다.
func TestMeaning_늦거나_터지면_키워드로_답한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, name := range []string{"늦음", "터짐"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stuck := make(chan struct{})
				e, _ := meaningEnv(t, func([]string) *memory.Meaning {
					if name == "터짐" {
						panic("broken pack")
					}
					<-stuck
					return nil
				})
				t.Cleanup(func() { close(stuck) })
				m := contractMemory(t, e)
				a := e.adapter("s-1")
				if r := a.recall(host.OpRecall, map[string]any{"prompt": "계약 해지 절차 알려줘"}); !strings.Contains(r.Text, m.ID) {
					t.Fatalf("recall %q", r.Text)
				}
				out, err := a.do(host.OpCall, map[string]any{"name": "memory_find", "args": map[string]any{"query": "계약 해지"}})
				if err != nil || !strings.Contains(jsonOf(t, out), m.ID) {
					t.Fatalf("err %v, found %s", err, jsonOf(t, out))
				}
			})
		})
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestChanged_호스트의_쓰기_도구가_성공하면_한_번(t *testing.T) {
	e, changed := meaningEnv(t, nil)
	m := contractMemory(t, e)
	a := e.adapter("s-1")
	do := func(name string, args map[string]any) *host.Error {
		_, err := a.do(host.OpCall, map[string]any{"name": name, "args": args})
		return err
	}
	if err := do("memory_update", map[string]any{"id": m.ID, "action": "edit", "body": "고침"}); err != nil || changed.Load() != 1 {
		t.Fatalf("update: %v, changed %d", err, changed.Load())
	}
	if err := do("memory_update", map[string]any{"id": "m-none", "action": "edit", "body": "고침"}); err == nil || changed.Load() != 1 {
		t.Fatalf("실패한 고침: %v, changed %d", err, changed.Load())
	}
	if err := do("memory_find", map[string]any{"query": "계약"}); err != nil || changed.Load() != 1 {
		t.Fatalf("find: %v, changed %d", err, changed.Load())
	}
}
