package codex

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/hook"
)

// 서브에이전트 안에서 도는 도구 직전 훅은 그 에이전트의 종류를 요청의 agentType으로 싣는다. 메인 세션의 훅은 싣지 않는다.
func TestCodex_서브에이전트_안의_도구_직전은_에이전트_종류를_싣는다(t *testing.T) {
	a := New()
	req := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","cwd":"/w","tool_name":"Bash","tool_input":{"command":"ls"},"agent_id":"a-1","agent_type":"worker"}`)).Steps[0].Request
	if req.Agent != "a-1" || req.AgentType != "worker" {
		t.Fatalf("서브에이전트 안: agent %q agentType %q", req.Agent, req.AgentType)
	}
	main := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","cwd":"/w","tool_name":"Bash"}`)).Steps[0].Request
	if main.AgentType != "" {
		t.Fatalf("메인 세션: %+v", main)
	}
	if onlyType := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","tool_name":"Bash","agent_type":"worker"}`)).Steps[0].Request; onlyType.AgentType != "" {
		t.Fatalf("agent_id 없이 agent_type만: %q", onlyType.AgentType)
	}
	if noType := a.Plan(hook.PreTool, []byte(`{"session_id":"s-1","tool_name":"Bash","agent_id":"a-2"}`)).Steps[0].Request; noType.AgentType != "" {
		t.Fatalf("종류를 주지 않으면 비운다: %q", noType.AgentType)
	}
}
