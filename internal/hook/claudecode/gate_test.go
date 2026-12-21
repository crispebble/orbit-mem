package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/hook"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// Stop 훅과 정리 에이전트 허용 훅(계획 T3). 입력은 실측한 Claude Code 2.1.340의 훅 입력 키 그대로다(measure-a: Stop 입력 칸,
// measure-b: Agent 호출의 PreToolUse 입력). id·경로는 바꿨다.

const stopInput = `{"session_id":"s-1","transcript_path":"/u/.claude/projects/-w/s-1.jsonl","cwd":"/w","scratchpad_dir":"/tmp/x",
"prompt_id":"p-1","permission_mode":"auto","agent_type":"orbit-code:conductor","effort":{"level":"medium"},"hook_event_name":"Stop",
"stop_hook_active":false,"last_assistant_message":"done","background_tasks":[],"session_crons":[]}`

func agentInput(tool, kind, prompt string) string {
	in := map[string]any{"session_id": "s-1", "transcript_path": "/u/.claude/projects/-w/s-1.jsonl", "cwd": "/w",
		"scratchpad_dir": "/tmp/x", "prompt_id": "p-1", "permission_mode": "auto", "agent_type": "orbit-code:conductor",
		"effort": map[string]any{"level": "medium"}, "hook_event_name": "PreToolUse", "tool_name": tool,
		"tool_input":  map[string]any{"description": "orbit-mem 기억 정리", "prompt": prompt, "subagent_type": kind, "run_in_background": "True"},
		"tool_use_id": "toolu_1"}
	b, _ := json.Marshal(in)
	return string(b)
}

func TestStop_기록_경로를_trail_op로_옮긴다(t *testing.T) {
	p := New(env(nil)).Plan(hook.Stop, []byte(stopInput))
	if len(p.Steps) != 1 || p.Steps[0].Op != host.OpTrail {
		t.Fatalf("plan %+v", p)
	}
	r := p.Steps[0].Request
	if r.Host != Host || r.Session != "s-1" || r.Trail != "/u/.claude/projects/-w/s-1.jsonl" || r.Prompt != "" {
		t.Fatalf("request %+v", r)
	}
}

func TestAgentGate_Agent_호출의_종류와_프롬프트를_gate_op로_옮긴다(t *testing.T) {
	a := New(env(nil))
	for _, tool := range []string{"Agent", "Task"} {
		p := a.Plan(hook.AgentGate, []byte(agentInput(tool, "orbit-mem:cleanup", "잠금 표: abc")))
		if len(p.Steps) != 1 || p.Steps[0].Op != host.OpGate {
			t.Fatalf("%s plan %+v", tool, p)
		}
		if r := p.Steps[0].Request; r.AgentKind != "orbit-mem:cleanup" || r.Task != "잠금 표: abc" || r.Trail != "" {
			t.Fatalf("%s request %+v", tool, r)
		}
	}
	// 종류를 적지 않은 호출은 기본 에이전트로 채우지 않고 빈 종류 그대로 넘긴다(host가 허용하지 않는다).
	if r := a.Plan(hook.AgentGate, []byte(agentInput("Agent", "", "x"))).Steps[0].Request; r.AgentKind != "" {
		t.Fatalf("kind %q", r.AgentKind)
	}
	for _, in := range []string{agentInput("Bash", "orbit-mem:cleanup", "x"), `{"tool_name":"Agent","tool_input":"x"}`, "not json", ""} {
		if p := a.Plan(hook.AgentGate, []byte(in)); len(p.Steps) != 0 {
			t.Fatalf("%q: plan %+v", in, p)
		}
	}
}

// 도구 직전 주입 훅(PreToolUse의 pre-tool)은 대화 기록을 읽지 않는다(T3 끝 조건 4).
func TestPreTool은_대화_기록을_읽지_않는다(t *testing.T) {
	for _, ev := range []hook.Event{hook.PreTool, hook.AgentGate, hook.SessionStart, hook.SubagentStart, hook.SessionEnd} {
		for _, st := range New(env(nil)).Plan(ev, []byte(agentInput("Agent", "orbit-mem:cleanup", "x"))).Steps {
			if st.Request.Trail != "" {
				t.Fatalf("%s reads the record: %+v", ev, st)
			}
		}
	}
}

// 허용 출력은 측정에서 분류기를 통과한 꼴(hookSpecificOutput.hookEventName·permissionDecision·permissionDecisionReason)이다.
func TestAllow_PreToolUse_허용_출력(t *testing.T) {
	a := New(env(nil))
	want := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","permissionDecisionReason":"` + allowReason + `"}}`
	if got := a.Allow(hook.AgentGate); got != want {
		t.Fatalf("got %s", got)
	}
	for _, ev := range []hook.Event{hook.PreTool, hook.Stop, hook.Prompt} {
		if got := a.Allow(ev); got != "" {
			t.Fatalf("%s allows: %s", ev, got)
		}
	}
}

// runner runs one hook of the adapter on a Service over db.
func runHook(t *testing.T, db string, ev hook.Event, input string) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	svc := host.New(host.Setup{DB: db, LoadConfig: func() (config.Config, error) { return config.Default(), nil }})
	var out bytes.Buffer
	hook.Runner{Service: svc}.Run(New(env(nil)), ev, []byte(input), &out)
	svc.Wait()
	return out.String()
}

func liveTicket(t *testing.T, db string) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UnixMilli()
	for i := range memory.LearnMinSessions {
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: Host, Session: fmt.Sprintf("d-%d", i), Prompt: "요청",
			At: now - time.Hour.Milliseconds() - int64(memory.LearnMinSessions-i)*time.Minute.Milliseconds()}); err != nil {
			t.Fatal(err)
		}
	}
	tk, err := s.LearnAcquire(Host)
	if err != nil {
		t.Fatal(err)
	}
	return tk.Ticket
}

func TestAgentGate_훅은_허용만_내고_그_밖에는_아무것도_내지_않는다(t *testing.T) {
	db := filepath.Join(t.TempDir(), "memory.db")
	if out := runHook(t, db, hook.AgentGate, agentInput("Agent", "orbit-mem:cleanup", "잠금 표: "+string(bytes.Repeat([]byte("A"), 43)))); out != "" {
		t.Fatalf("no DB: %q", out)
	}
	tk := liveTicket(t, db)
	allow := New(env(nil)).Allow(hook.AgentGate) + "\n"
	if out := runHook(t, db, hook.AgentGate, agentInput("Agent", "orbit-mem:cleanup", "잠금 표: "+tk)); out != allow {
		t.Fatalf("live ticket: %q", out)
	}
	for _, in := range []string{
		agentInput("Agent", "orbit-mem:cleanup2", "잠금 표: "+tk),
		agentInput("Agent", "x:orbit-mem:cleanup", "잠금 표: "+tk),
		agentInput("Agent", "general-purpose", "잠금 표: "+tk),
		agentInput("Agent", "orbit-mem:cleanup", "잠금 표 없음"),
		agentInput("Bash", "orbit-mem:cleanup", "잠금 표: "+tk),
		"not json",
	} {
		if out := runHook(t, db, hook.AgentGate, in); out != "" {
			t.Fatalf("%s: %q", in, out)
		}
	}
	// 같은 호출이 도구 직전 주입 훅(pre-tool)으로 오면 허용을 내지 않는다: 두 훅은 섞이지 않는다.
	if out := runHook(t, db, hook.PreTool, agentInput("Agent", "orbit-mem:cleanup", "잠금 표: "+tk)); bytes.Contains([]byte(out), []byte("permissionDecision")) {
		t.Fatalf("pre-tool allowed: %q", out)
	}
}

func TestStop_훅은_아무것도_내지_않는다(t *testing.T) {
	db := filepath.Join(t.TempDir(), "memory.db")
	liveTicket(t, db) // 기억 DB가 있다
	if out := runHook(t, db, hook.Stop, stopInput); out != "" {
		t.Fatalf("out %q", out)
	}
}
