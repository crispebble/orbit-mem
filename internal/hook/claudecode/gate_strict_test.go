package claudecode

import (
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/hook"
)

// H1·M2: 허용 훅은 정확한 키만 읽는다. 대소문자·유니코드 접기로 같은 키, 중복 키, 측정한 꼴 밖의 도구 입력 칸, 칸의 꼴이 다른
// 입력은 모두 결정 없음이다. 살아 있는 표가 있는 DB에서 본다(느슨하게 읽으면 허용이 나가는 입력들이다).
func TestAgentGate_정확한_키와_측정한_칸만_허용한다(t *testing.T) {
	db := filepath.Join(t.TempDir(), "memory.db")
	tk := liveTicket(t, db)
	allow := New(env(nil)).Allow(hook.AgentGate) + "\n"
	wrap := func(top, ti string) string {
		return `{"session_id":"s-1","hook_event_name":"PreToolUse",` + top + `"tool_input":{` + ti + `}}`
	}
	good := `"subagent_type":"orbit-mem:cleanup","prompt":"잠금 표: ` + tk + `"`
	for _, in := range []string{
		wrap(`"tool_name":"Agent",`, good+`,"description":"정리","run_in_background":true`),
		wrap(`"tool_name":"Task",`, good+`,"run_in_background":"True","name":"cleanup"`),
		agentInput("Agent", "orbit-mem:cleanup", "잠금 표: "+tk),
	} {
		if out := runHook(t, db, hook.AgentGate, in); out != allow {
			t.Fatalf("measured shape not allowed: %s -> %q", in, out)
		}
	}
	bad := map[string]string{
		"종류 키 대소문자 변형":  wrap(`"tool_name":"Agent",`, `"subagent_type":"general-purpose","Subagent_Type":"orbit-mem:cleanup","prompt":"잠금 표: `+tk+`"`),
		"종류 키 변형만":      wrap(`"tool_name":"Agent",`, `"Subagent_Type":"orbit-mem:cleanup","prompt":"잠금 표: `+tk+`"`),
		"프롬프트 키 대문자":    wrap(`"tool_name":"Agent",`, `"subagent_type":"orbit-mem:cleanup","prompt":"x","PROMPT":"잠금 표: `+tk+`"`),
		"종류 키 중복":       wrap(`"tool_name":"Agent",`, `"subagent_type":"general-purpose","subagent_type":"orbit-mem:cleanup","prompt":"잠금 표: `+tk+`"`),
		"프롬프트 키 중복":     wrap(`"tool_name":"Agent",`, `"subagent_type":"orbit-mem:cleanup","prompt":"x","prompt":"잠금 표: `+tk+`"`),
		"유니코드 비슷한 키(ſ)": wrap(`"tool_name":"Agent",`, `"subagent_type":"general-purpose","ſubagent_type":"orbit-mem:cleanup","prompt":"잠금 표: `+tk+`"`),
		"유니코드 비슷한 키(K)": wrap(`"tool_name":"Agent",`, good+`,"tasK":"x"`),
		"도구 이름 키 변형":    wrap(`"tool_name":"Bash","Tool_Name":"Agent",`, good),
		"도구 이름 키 변형만":   wrap(`"TOOL_NAME":"Agent",`, good),
		"도구 이름 중복":      wrap(`"tool_name":"Bash","tool_name":"Agent",`, good),
		"도구 입력 키 변형":    `{"tool_name":"Agent","tool_input":{"subagent_type":"x"},"Tool_Input":{` + good + `}}`,
		"도구 입력 중복":      `{"tool_name":"Agent","tool_input":{"subagent_type":"x"},"tool_input":{` + good + `}}`,
		"model 칸":       wrap(`"tool_name":"Agent",`, good+`,"model":"opus"`),
		"isolation 칸":   wrap(`"tool_name":"Agent",`, good+`,"isolation":"worktree"`),
		"cwd 칸":         wrap(`"tool_name":"Agent",`, good+`,"cwd":"/"`),
		"mode 칸":        wrap(`"tool_name":"Agent",`, good+`,"mode":"bypassPermissions"`),
		"tools 칸":       wrap(`"tool_name":"Agent",`, good+`,"tools":["Bash"]`),
		"프롬프트가 글이 아님":   wrap(`"tool_name":"Agent",`, `"subagent_type":"orbit-mem:cleanup","prompt":["잠금 표: `+tk+`"]`),
		"종류가 글이 아님":     wrap(`"tool_name":"Agent",`, `"subagent_type":["orbit-mem:cleanup"],"prompt":"잠금 표: `+tk+`"`),
		"백그라운드 칸이 객체":   wrap(`"tool_name":"Agent",`, good+`,"run_in_background":{}`),
		"도구 이름이 글이 아님":  wrap(`"tool_name":["Agent"],`, good),
		"객체 뒤에 값":       wrap(`"tool_name":"Agent",`, good) + `{}`,
		"객체 뒤에 깨진 글":    wrap(`"tool_name":"Agent",`, good) + ` garbage`,
		"도구 입력이 객체가 아님": `{"tool_name":"Agent","tool_input":"` + tk + `"}`,
		"도구 입력이 없음":     `{"tool_name":"Agent","prompt":"잠금 표: ` + tk + `","subagent_type":"orbit-mem:cleanup"}`,
	}
	for name, in := range bad {
		if p := New(env(nil)).Plan(hook.AgentGate, []byte(in)); len(p.Steps) != 0 {
			t.Errorf("%s: plan %+v", name, p.Steps)
		}
		if out := runHook(t, db, hook.AgentGate, in); out != "" {
			t.Errorf("%s: allowed %q", name, out)
		}
	}
}
