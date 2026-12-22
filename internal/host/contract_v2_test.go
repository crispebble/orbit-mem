package host_test

// 호스트 계약 2(명세 · orbit-mem 2판 14절, AC-37): 확인 필드·trail op가 없고 memory_revert가 있다. 계약 1은 한 판 동안 받는다:
// 확인 필드는 무시하고 경고, trail은 대화 기록 경로만 남기고, 옛 restore는 경고한다.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
)

func callOut(t *testing.T, a fakeAdapter, fields map[string]any, name string, args any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(args)
	f := map[string]any{"name": name, "args": json.RawMessage(b)}
	for k, v := range fields {
		f[k] = v
	}
	out, err := a.do(host.OpCall, f)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	raw, _ := json.Marshal(out.(host.CallOut).Result)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func TestContractV2_version은_부른_쪽의_판을_돌려주고_모르는_판은_계약_오류다(t *testing.T) {
	e := newEnv(t)
	a := e.adapter("s")
	for _, c := range []struct{ send, want int }{{1, 1}, {2, 2}} {
		out, err := a.do(host.OpVersion, map[string]any{"contract": c.send})
		if err != nil || out.(host.VersionOut).Contract != c.want {
			t.Fatalf("contract %d: %+v %v", c.send, out, err)
		}
	}
	if _, err := a.do(host.OpVersion, map[string]any{"contract": 3}); err == nil || err.Code != host.CodeContract || err.Detail.Args[1] != "2" {
		t.Fatalf("contract 3 = %+v", err)
	}
}

func TestContractV2_trail_op는_계약_2에_없고_계약_1은_받는다(t *testing.T) {
	e := newEnv(t)
	e.store()
	a := e.adapter("s-1")
	if _, err := a.do(host.OpTrail, map[string]any{"contract": 2, "trail": "/none.jsonl"}); err == nil || err.Code != host.CodeUsage || err.Detail.Reason != host.DetailUnknownOp {
		t.Fatalf("v2 trail = %+v", err)
	}
	if out, err := a.do(host.OpTrail, map[string]any{"contract": 1, "trail": "/none.jsonl"}); err != nil || out != (host.OK{OK: true}) {
		t.Fatalf("v1 trail = %v %v", out, err)
	}
}

// AC-37: 계약 2의 call은 memory_revert를 받는다. 저장 결과의 changeId로 되돌리고, 영구 삭제 도구는 모르는 도구다.
func TestContractV2_call은_memory_revert를_받고_영구_삭제_도구는_없다(t *testing.T) {
	e := newEnv(t)
	a := e.adapter("s-1")
	saved := callOut(t, a, map[string]any{"contract": 2}, "memory_save", map[string]any{"kind": "lesson", "title": "교훈", "source": map[string]any{"kind": "session", "ref": "t:s"}})
	change, _ := saved["changeId"].(string)
	if change == "" {
		t.Fatalf("저장 결과에 changeId가 없다: %v", saved)
	}
	rev := callOut(t, a, map[string]any{"contract": 2}, "memory_revert", map[string]any{"change": change})
	if rev["changeId"] == "" || rev["changeId"] == nil {
		t.Fatalf("revert 결과 %v", rev)
	}
	if _, err := a.do(host.OpCall, map[string]any{"contract": 2, "name": "memory_forget", "args": map[string]any{"ids": []string{"m-x"}}}); err == nil || err.Code != host.CodeUnknownTool {
		t.Fatalf("memory_forget = %v", err)
	}
	if !contains(mcpserver.HostTools, "memory_revert") {
		t.Fatal("HostTools에 memory_revert가 없다")
	}
}

// AC-37: 계약 1은 확인 필드를 무시하고 경고 한 줄을 싣는다. 계약 2에서는 같은 필드가 그냥 무시된다(스키마에 없다).
func TestContractV1_확인_필드는_무시하고_경고한다(t *testing.T) {
	e := newEnv(t)
	a := e.adapter("s-1")
	args := map[string]any{"kind": "lesson", "title": "옛 호출", "source": map[string]any{"kind": "session", "ref": "t:s"}, "confirmQuote": "응", "directive": true}
	out := callOut(t, a, map[string]any{"contract": 1}, "memory_save", args)
	w, _ := json.Marshal(out["warnings"])
	if !strings.Contains(string(w), "confirmQuote") || out["saved"] != true {
		t.Fatalf("v1 결과 %v", out)
	}
	args["title"] = "옛 호출 둘"
	out = callOut(t, a, map[string]any{"contract": 2}, "memory_save", args)
	if w, _ := json.Marshal(out["warnings"]); strings.Contains(string(w), "confirmQuote") {
		t.Fatalf("v2는 경고하지 않는다: %v", out)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
