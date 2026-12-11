// Package claudecode is the Claude Code adapter of the hooks (설계 · 지연 회상·호스트 계약 11절): it reads
// Claude Code's hook input into host contract requests and prints a context the way Claude Code reads
// it from a hook's stdout.
package claudecode

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/hook"
	"github.com/crispebble/orbit-mem/internal/host"
)

// Host is the host name the requests carry (the records' key, as the hooks have always written it).
const Host = "claude"

// projectDirEnv is the folder the session started in, which Claude Code gives its hooks and its
// MCP servers alike.
const projectDirEnv = "CLAUDE_PROJECT_DIR"

// Adapter reads Claude Code's hook input and prints its hook output.
type Adapter struct {
	getenv func(string) string
}

// New makes the adapter. getenv reads the hook's environment (os.Getenv; tests give their own).
func New(getenv func(string) string) Adapter { return Adapter{getenv: getenv} }

// input is the part of Claude Code's hook input the hooks read.
type input struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	// TranscriptPath is the session's conversation record (JSONL) that every hook input carries; the file
	// may not exist yet at the session's first prompt. Only its path is passed on (recall's trail): the
	// record's format is known to internal/transcript, which the reader the assembly point gives uses.
	TranscriptPath string `json:"transcript_path"`
	Prompt         string `json:"prompt"`     // UserPromptSubmit
	Source         string `json:"source"`     // SessionStart: startup·resume·fork·clear·compact
	ToolName       string `json:"tool_name"`  // PreToolUse
	AgentID        string `json:"agent_id"`   // SubagentStart, 서브에이전트 안의 훅
	AgentType      string `json:"agent_type"` // SubagentStart: 서브에이전트 종류
	// ToolInput is the tool's input (PreToolUse). It is read, never changed: its text for the recall
	// (host.ToolInputText) and a delegation tool's task.
	ToolInput json.RawMessage `json:"tool_input"`
}

// delegationTools are Claude Code's tools that start a subagent: Agent, and Task, its name before 2.1.
var delegationTools = []string{"Agent", "Task"}

// defaultAgentType is the subagent Claude Code starts when the Agent tool names none.
const defaultAgentType = "general-purpose"

// agentKind is the kind both hooks put in a request, by one rule so a delegation and its subagent pair up:
// the type given, the default subagent when it is empty.
func agentKind(agentType string) string {
	if strings.TrimSpace(agentType) == "" {
		return defaultAgentType
	}
	return agentType
}

// delegation is the part of a delegation tool's input the hooks read (Claude Code hooks 문서, 2.1.319 확인).
type delegation struct {
	Prompt       string `json:"prompt"`
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`
}

// delegate puts the task of a delegation tool call into the request: the description, then the prompt.
// A call without a prompt hands no task.
func delegate(req *host.Request, in input) {
	if !slices.Contains(delegationTools, in.ToolName) {
		return
	}
	var d delegation
	if json.Unmarshal(in.ToolInput, &d) != nil || strings.TrimSpace(d.Prompt) == "" {
		return
	}
	req.Task = d.Prompt
	if desc := strings.TrimSpace(d.Description); desc != "" && !strings.HasPrefix(d.Prompt, desc) {
		req.Task = desc + "\n" + d.Prompt
	}
	req.AgentKind = agentKind(d.SubagentType)
}

// sources are the session start sources the contract takes; another one is left out.
var sources = []string{host.SourceStartup, host.SourceResume, host.SourceFork, host.SourceCompact, host.SourceClear}

// Plan reads one hook input. The session folder is where the session started (CLAUDE_PROJECT_DIR),
// so recall looks from the same folder as the MCP server even after the session moves; without it,
// the input's cwd.
func (a Adapter) Plan(ev hook.Event, b []byte) hook.Plan {
	if ev == hook.AgentGate { // 허용은 권한 판정을 건너뛰게 한다: 느슨한 읽기(대소문자 무시·중복 키)를 쓰지 않는다
		return a.gatePlan(b)
	}
	var in input
	_ = json.Unmarshal(b, &in) // 읽지 못하는 입력은 빈 입력이다
	dir := ""
	if a.getenv != nil {
		dir = a.getenv(projectDirEnv)
	}
	if dir == "" {
		dir = in.Cwd
	}
	req := host.Request{Contract: host.Contract, Host: Host, Session: in.SessionID, Agent: in.AgentID, Cwd: dir}
	return hook.Plan{Cwd: in.Cwd, Steps: steps(ev, req, in)}
}

func steps(ev hook.Event, req host.Request, in input) []hook.Step {
	switch ev {
	case hook.SessionStart:
		ctx := req
		ctx.Audience = host.AudienceMain
		if slices.Contains(sources, in.Source) {
			ctx.Source = in.Source
		}
		if in.Source == host.SourceCompact || in.Source == host.SourceClear { // 앞선 문맥이 없다: 표시를 먼저 비운다
			return []hook.Step{{Op: host.OpReset, Request: req}, {Op: host.OpContext, Request: ctx}}
		}
		return []hook.Step{{Op: host.OpContext, Request: ctx}}
	case hook.Prompt:
		req.Prompt = in.Prompt        // 사람 글 후보는 prompt 칸이다. 이 훅은 예약 작업·서브에이전트 보고·다른 세션 메시지에도 돌고 입력에 출처 칸이 없어, 사람 요청인지는 recall op가 판정한다(origin은 비운다)
		req.Trail = in.TranscriptPath // 작업 도중 메시지·질문 카드 답은 이 훅의 prompt로 오지 않는다: recall이 기록에서 읽는다
		return []hook.Step{{Op: host.OpRecall, Request: req}}
	case hook.PreTool:
		req.Tool = in.ToolName // 도구 입력은 바꾸지 않고 읽기만 한다
		req.ToolInput = host.ToolInputText(in.ToolName, in.ToolInput)
		if t := strings.TrimSpace(in.AgentType); in.AgentID != "" && t != "" { // 서브에이전트 안에서 도는 훅: 그 에이전트의 종류(위임 대상 agentKind와 다른 칸). 종류를 주지 않으면 비운다
			req.AgentType = t
		}
		delegate(&req, in)
		return []hook.Step{{Op: host.OpToolContext, Request: req}}
	case hook.SubagentStart: // 입력에 위임 글이 없다: 같은 세션·같은 종류의 먼저 온 위임 글과 짝을 맞춘다(host)
		req.Audience = host.AudienceSubagent
		req.AgentKind = agentKind(in.AgentType)
		return []hook.Step{{Op: host.OpContext, Request: req}}
	case hook.SessionEnd:
		return []hook.Step{{Op: host.OpSessionEnd, Request: req}}
	case hook.Stop: // 턴 끝: 작업 도중 보낸 글은 이때 기록에 있다(요청 훅 때는 아직 없다). 출력은 없다
		req.Trail = in.TranscriptPath
		return []hook.Step{{Op: host.OpTrail, Request: req}}
	}
	return nil
}

// gateInputKeys are the only keys the tool input of an allowed agent call may have. The first four are the
// ones measured in the Agent calls the hook allowed (measure-b, Claude Code 2.1.340); name is the agent's
// optional name. Any other key (model, isolation, cwd, mode, tools...) leaves the call undecided: the allowance
// is safe only because the cleanup agent's own definition limits its tools, and a call that may change how the
// agent runs is not the call that was measured.
var gateInputKeys = []string{"description", "prompt", "subagent_type", "run_in_background", "name"}

// exactObject reads one JSON object into its members by their exact keys. It fails (ok false) when b is not one
// object, when a key comes twice, or when two keys are equal under Unicode case folding (strings.EqualFold:
// what encoding/json would match a struct field by), so no spelling of a key can stand in for another or
// override it.
func exactObject(b []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	var keys []string
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return nil, false
		}
		for _, seen := range keys {
			if strings.EqualFold(seen, k) {
				return nil, false
			}
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		keys, out[k] = append(keys, k), v
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF { // 객체 뒤에 다른 값이나 깨진 글이 있다: 끝이어야만 읽은 것으로 본다
		return nil, false
	}
	return out, true
}

// stringOf is the member k of m when it is a JSON string; ok is false for another JSON value. A missing member
// is "" and ok.
func stringOf(m map[string]json.RawMessage, k string) (string, bool) {
	raw, found := m[k]
	if !found {
		return "", true
	}
	var s string
	return s, json.Unmarshal(raw, &s) == nil
}

// gatePlan reads the hook input of an agent-starting tool call for the gate op, by exact keys only (exactObject),
// both the input and its tool_input. The step carries the agent type exactly as the call names it (no default: a
// call that names none is not the cleanup agent) and the prompt as the task the ticket is looked for in. Another
// tool, a tool input with a key outside gateInputKeys, a member of the wrong JSON type or an input that cannot be
// read this way has no step, so the hook prints nothing. Only the measured tool-input shape is allowed: the
// allowance leans on the cleanup agent's own tools list.
func (a Adapter) gatePlan(b []byte) hook.Plan {
	in, ok := exactObject(b)
	if !ok {
		return hook.Plan{}
	}
	var fields [3]string
	for i, k := range []string{"tool_name", "session_id", "cwd"} {
		if fields[i], ok = stringOf(in, k); !ok {
			return hook.Plan{}
		}
	}
	tool, session, cwd := fields[0], fields[1], fields[2]
	if !slices.Contains(delegationTools, tool) {
		return hook.Plan{}
	}
	ti, ok := exactObject(in["tool_input"])
	if !ok {
		return hook.Plan{}
	}
	for k := range ti {
		if !slices.Contains(gateInputKeys, k) {
			return hook.Plan{}
		}
	}
	var call [4]string
	for i, k := range []string{"subagent_type", "prompt", "description", "name"} {
		if call[i], ok = stringOf(ti, k); !ok {
			return hook.Plan{}
		}
	}
	if raw, found := ti["run_in_background"]; found {
		var v any
		if json.Unmarshal(raw, &v) != nil {
			return hook.Plan{}
		}
		switch v.(type) {
		case bool, string:
		default:
			return hook.Plan{}
		}
	}
	dir := ""
	if a.getenv != nil {
		dir = a.getenv(projectDirEnv)
	}
	if dir == "" {
		dir = cwd
	}
	req := host.Request{Contract: host.Contract, Host: Host, Session: session, Cwd: dir, AgentKind: call[0], Task: call[1]}
	return hook.Plan{Cwd: cwd, Steps: []hook.Step{{Op: host.OpGate, Request: req}}}
}

// names are Claude Code's hook event names.
var names = map[hook.Event]string{
	hook.SessionStart:  "SessionStart",
	hook.Prompt:        "UserPromptSubmit",
	hook.PreTool:       "PreToolUse",
	hook.SubagentStart: "SubagentStart",
	hook.SessionEnd:    "SessionEnd",
	hook.Stop:          "Stop",
	hook.AgentGate:     "PreToolUse",
}

// allowReason is the reason Claude Code shows with a hook's allowance. It names no ticket.
const allowReason = "orbit-mem cleanup agent with a live orbit-mem lock ticket"

// Allow is the PreToolUse output that lets the tool call run without the permission check (permissionDecision
// allow; measured: Claude Code's auto mode classifier let such a call through). Only AgentGate allows.
func (a Adapter) Allow(ev hook.Event) string {
	if ev != hook.AgentGate {
		return ""
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": names[ev],
		"permissionDecision": "allow", "permissionDecisionReason": allowReason}})
	return string(b)
}

// Output is the hookSpecificOutput Claude Code reads; an empty context prints nothing.
func (a Adapter) Output(ev hook.Event, text string) string {
	if text == "" {
		return ""
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": names[ev], "additionalContext": text}})
	return string(b)
}
