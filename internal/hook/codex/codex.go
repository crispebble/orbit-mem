// Package codex is the Codex adapter of the hooks (설계 · 지연 회상·호스트 계약 11절): it reads Codex's
// hook input into host contract requests and prints a context the way Codex reads it from a hook's
// stdout.
package codex

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/hook"
	"github.com/crispebble/orbit-mem/internal/host"
)

// Host is the host name the requests carry (the records' key, as the hooks have always written it).
const Host = "codex"

// Adapter reads Codex's hook input and prints its hook output.
type Adapter struct{}

// New makes the adapter.
func New() Adapter { return Adapter{} }

// input is the part of Codex's hook input the hooks read.
//
// tool_input is taken to come as Claude Code's does, the shell as Bash with tool_input.command: the Codex hook relay
// of openclaw (extensions/codex/src/app-server/native-hook-relay.ts) reads payload.tool_input, and its tests send
// {"tool_name":"Bash","tool_input":{"command":…}}. 실제 Codex 훅 입력은 확인하지 못했다. An input without it gives
// no text, and the tool recall then goes by the tool's name (명세 T-4).
type input struct {
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	Prompt    string          `json:"prompt"`
	Source    string          `json:"source"`
	ToolName  string          `json:"tool_name"`
	AgentID   string          `json:"agent_id"`
	AgentType string          `json:"agent_type"` // SubagentStart
	ToolInput json.RawMessage `json:"tool_input"` // PreToolUse: 읽기만 한다(회상할 입력 글, 위임 도구의 위임 글)
}

// delegationTools are Codex's tools that start a subagent (Codex hooks 문서의 PreToolUse matcher).
var delegationTools = []string{"spawn_agent", "Agent"}

// delegation is the part of spawn_agent's input the hooks read. 소스 기준이고 실제 훅 입력은 확인하지 못했다:
// openai/codex 8703d32 codex-rs/core/src/tools/handlers/multi_agents/spawn.rs(v1: message·items·agent_type),
// multi_agents_v2/spawn.rs(v2: message·task_name·agent_type). message가 글이 아니면(항목 목록) task_name을 쓴다.
type delegation struct {
	Message   json.RawMessage `json:"message"`
	TaskName  string          `json:"task_name"`
	AgentType string          `json:"agent_type"`
}

// defaultAgentType is the kind of a subagent spawned with no agent_type. 소스 기준이고 실제 훅 입력은 확인하지 못했다:
// openai/codex 8703d32에서 spawn_agent는 agent_type을 다듬어(trim) 비면 역할 없이 띄우고(multi_agents/spawn.rs,
// multi_agents_v2/spawn.rs), SubagentStart 훅의 agent_type은 역할이 없으면 DEFAULT_ROLE_NAME "default"다
// (core/src/hook_runtime.rs subagent_hook_context, core/src/agent/role.rs).
const defaultAgentType = "default"

// agentKind is the kind both hooks put in a request, by one rule so a delegation and its subagent pair up:
// the agent_type trimmed as Codex trims it, the default kind when that is empty.
func agentKind(agentType string) string {
	if kind := strings.TrimSpace(agentType); kind != "" {
		return kind
	}
	return defaultAgentType
}

// delegate puts the task of a delegation tool call into the request. A call without a text hands no task.
func delegate(req *host.Request, in input) {
	if !slices.Contains(delegationTools, in.ToolName) {
		return
	}
	var d delegation
	if json.Unmarshal(in.ToolInput, &d) != nil {
		return
	}
	var task string
	if json.Unmarshal(d.Message, &task) != nil || strings.TrimSpace(task) == "" {
		task = d.TaskName
	}
	if strings.TrimSpace(task) == "" {
		return
	}
	req.Task, req.AgentKind = task, agentKind(d.AgentType)
}

var sources = []string{host.SourceStartup, host.SourceResume, host.SourceFork, host.SourceCompact, host.SourceClear}

// Plan reads one hook input. Codex gives its hooks no start folder: the session folder is the
// input's cwd.
func (Adapter) Plan(ev hook.Event, b []byte) hook.Plan {
	var in input
	_ = json.Unmarshal(b, &in) // 읽지 못하는 입력은 빈 입력이다
	req := host.Request{Contract: host.Contract, Host: Host, Session: in.SessionID, Agent: in.AgentID, Cwd: in.Cwd}
	var steps []hook.Step
	switch ev {
	case hook.SessionStart:
		ctx := req
		ctx.Audience = host.AudienceMain
		if slices.Contains(sources, in.Source) {
			ctx.Source = in.Source
		}
		if in.Source == host.SourceCompact || in.Source == host.SourceClear { // 앞선 문맥이 없다: 표시를 먼저 비운다
			steps = append(steps, hook.Step{Op: host.OpReset, Request: req})
		}
		steps = append(steps, hook.Step{Op: host.OpContext, Request: ctx})
	case hook.Prompt:
		req.Prompt = in.Prompt // 사람 글 후보는 prompt 칸이다. 입력에 출처 칸이 없어 사람 요청인지는 recall op가 판정한다(origin은 비운다)
		steps = []hook.Step{{Op: host.OpRecall, Request: req}}
	case hook.PreTool:
		req.Tool = in.ToolName
		req.ToolInput = host.ToolInputText(in.ToolName, in.ToolInput)
		if t := strings.TrimSpace(in.AgentType); in.AgentID != "" && t != "" { // 서브에이전트 안에서 도는 훅: 그 에이전트의 종류(위임 대상 agentKind와 다른 칸). 종류를 주지 않으면 비운다
			req.AgentType = t
		}
		delegate(&req, in)
		steps = []hook.Step{{Op: host.OpToolContext, Request: req}}
	case hook.SubagentStart: // 서브에이전트 훅의 session_id는 부모 세션이다: 같은 세션·같은 종류의 위임 글과 짝을 맞춘다(host)
		req.Audience = host.AudienceSubagent
		req.AgentKind = agentKind(in.AgentType)
		steps = []hook.Step{{Op: host.OpContext, Request: req}}
	case hook.SessionEnd:
		steps = []hook.Step{{Op: host.OpSessionEnd, Request: req}}
	}
	return hook.Plan{Cwd: in.Cwd, Steps: steps}
}

var names = map[hook.Event]string{
	hook.SessionStart:  "SessionStart",
	hook.Prompt:        "UserPromptSubmit",
	hook.PreTool:       "PreToolUse",
	hook.SubagentStart: "SubagentStart",
	hook.SessionEnd:    "SessionEnd",
}

// Output is the hookSpecificOutput Codex reads; an empty context prints nothing.
func (Adapter) Output(ev hook.Event, text string) string {
	if text == "" {
		return ""
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": names[ev], "additionalContext": text}})
	return string(b)
}
