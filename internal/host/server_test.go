package host_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 서버처럼 조립한 Service(파일도 폴더도 못 보고, 기기의 연결로 부른다)에서 계약의 모든 op와 도구가 돈다.
func TestServer_모든_op와_도구가_돈다(t *testing.T) {
	e := serverEnv(t)
	a := e.adapter("s-1").over(memory.DeviceConnection("dev-1"))
	at := map[string]any{"where": remoteAt("/home/ha/app"), "evidence": map[string]any{"rechecked": true}}
	var tools []string
	use := func(name string, args map[string]any) any {
		t.Helper()
		tools = append(tools, name)
		out, err := tool[any](t, a, at, name, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	in := portFact("repo")
	in["source"] = map[string]any{"kind": "verification", "ref": "/home/ha/app/Makefile", "excerpt": "PORT=8123 으로 띄운다"}
	saved := use("memory_save", in).(mcpserver.SaveOut)
	id := saved.Memory.ID
	body := "개발 서버는 8123, 시험 서버는 8124 포트를 쓴다"
	updated := use("memory_update", map[string]any{"id": id, "body": body}).(mcpserver.MemoryOut)
	use("memory_revert", map[string]any{"change": updated.ChangeID})
	if out := use("memory_find", map[string]any{"query": "포트"}).(mcpserver.FindOut); len(out.Items) != 1 {
		t.Errorf("memory_find: %+v", out.Items)
	}
	use("memory_get", map[string]any{"ids": []string{id}})
	use("activity_find", map[string]any{})
	for _, name := range mcpserver.HostTools {
		if !slices.Contains(tools, name) {
			t.Errorf("도구 %s를 부르지 않았다", name)
		}
	}

	fields := map[string]map[string]any{
		host.OpContext:     {"source": host.SourceStartup},
		host.OpRecall:      {"prompt": portAsk},
		host.OpToolContext: {"tool": "Bash", "toolInput": "make run"},
		host.OpDelivered:   {"memoryIds": []string{id}},
		host.OpGate:        {"agentKind": "general", "task": "일"},
	}
	for _, op := range host.Ops {
		if op == host.OpCall || op == host.OpTrail { // call은 위에서 보았고 trail은 계약 1에만 있다
			continue
		}
		out, err := a.do(op, with(at, fields[op]))
		if err != nil {
			t.Errorf("%s: %v", op, err)
			continue
		}
		if r, ok := out.(host.Recall); ok && op == host.OpRecall && !slices.Contains(r.MemoryIDs, id) {
			b, _ := json.Marshal(r)
			t.Errorf("recall이 기억을 넣지 않았다: %s", b)
		}
	}
}
