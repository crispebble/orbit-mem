package claudecode

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/hook"
)

// 서브에이전트 안에서 도는 도구 직전 훅은 그 에이전트의 종류(agent_type)를 요청의 agentType으로 싣는다. 메인 세션의 훅은 싣지 않는다.
// 위임 도구 호출의 agentKind(일을 맡길 대상)와는 다른 칸이다.
func TestClaudeCode_서브에이전트_안의_도구_직전은_에이전트_종류를_싣는다(t *testing.T) {
	a := New(env(nil))
	in := []byte(`{"session_id":"s-1","cwd":"/w","tool_name":"Bash","tool_input":{"command":"git status"},"agent_id":"a-1","agent_type":"orbit-mem:cleanup"}`)
	req := a.Plan(hook.PreTool, in).Steps[0].Request
	if req.Agent != "a-1" || req.AgentType != "orbit-mem:cleanup" {
		t.Fatalf("서브에이전트 안: agent %q agentType %q", req.Agent, req.AgentType)
	}
	main := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","cwd":"/w","tool_name":"Bash","tool_input":{"command":"git status"}}`)).Steps[0].Request
	if main.AgentType != "" || main.Agent != "" {
		t.Fatalf("메인 세션: %+v", main)
	}
	noType := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","tool_name":"Bash","agent_id":"a-2"}`)).Steps[0].Request
	if noType.AgentType != "" {
		t.Fatalf("종류를 주지 않으면 비운다: %q", noType.AgentType)
	}
	// agent_type만 있고 agent_id가 없는 입력(메인 세션이 --agent로 뜬 경우)은 서브에이전트 안이 아니다.
	onlyType := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","tool_name":"Bash","agent_type":"orbit-mem:cleanup"}`)).Steps[0].Request
	if onlyType.AgentType != "" {
		t.Fatalf("agent_id 없이 agent_type만: %q", onlyType.AgentType)
	}
	deleg := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","tool_name":"Agent","agent_id":"a-1","agent_type":"worker","tool_input":{"prompt":"일","subagent_type":"reviewer"}}`)).Steps[0].Request
	if deleg.AgentType != "worker" || deleg.AgentKind != "reviewer" {
		t.Fatalf("위임 호출: 실행하는 쪽 %q, 맡기는 대상 %q", deleg.AgentType, deleg.AgentKind)
	}
}
