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

// 폴더가 없는 요청(where 없음)은 앱에서 온다: 서버의 빈 제품 지도로 「회상되지 않는다」고 알리지 않고, 서버의 폴더도 읽지 않는다.
func TestServer_폴더_없는_저장에_제품_지도를_말하지_않는다(t *testing.T) {
	e := serverEnv(t)
	a := e.adapter("").over(memory.DeviceConnection("app-1"))
	a.cwd, a.name = "", ""
	out, err := tool[mcpserver.SaveOut](t, a, nil, "memory_save", portFact("product:panel"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Memory.AppliesTo != "product:panel" || len(out.Warnings) != 0 {
		t.Errorf("%q %q", out.Memory.AppliesTo, out.Warnings)
	}
}

// KeepCore는 부르기마다의 것이다: 켠 부르기만 핵심을 바꾸지 못하고, 같은 Service의 다른 부르기는 그대로 된다.
func TestServer_KeepCore를_켠_부르기만_핵심을_바꾸지_못한다(t *testing.T) {
	e := serverEnv(t)
	person := e.adapter("s-1").over(memory.DeviceConnection("dev-1"))
	app := e.adapter("").over(memory.DeviceConnection("app-1"))
	app.cwd, app.name, app.opts.KeepCore = "", "", true
	at := map[string]any{"where": remoteAt("/home/ha/app")}
	saved, err := tool[mcpserver.SaveOut](t, person, at, "memory_save", portFact("user"))
	if err != nil {
		t.Fatal(err)
	}
	id := saved.Memory.ID
	if _, err := tool[any](t, person, at, "memory_update", map[string]any{"id": id, "action": "pin"}); err != nil {
		t.Fatal(err)
	}
	change := map[string]any{"id": id, "body": "개발 서버는 9000 포트를 쓴다"}
	if _, err := tool[any](t, app, nil, "memory_update", change); err == nil || err.Code != host.CodeTool || err.Message != memory.ErrKeepCore.Error() {
		t.Errorf("앱의 고침: %+v", err)
	}
	if _, err := tool[any](t, person, at, "memory_update", change); err != nil {
		t.Errorf("컴퓨터의 고침: %+v", err)
	}
}
