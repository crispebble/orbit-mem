package mcpserver

// 확인 전까지 자동으로 넣지 않는 기억도 memory_find·memory_get에는 그대로 「재검토 후보」로 나온다.

import (
	"strings"
	"testing"
	"time"
)

func TestMemoryFindGet_자동으로_넣지_않는_기억도_그대로_찾는다(t *testing.T) {
	cs, s := connect(t)
	var saved MemoryOut
	res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "점검 창은 금요일 오후다", "reviewAfterDays": 8,
		"source": map[string]any{"kind": "quote", "excerpt": "점검 창은 금요일 오후다"}}, &saved)
	if res.IsError {
		t.Fatal(text(res))
	}
	advance(s, 9*24*time.Hour)
	var found FindOut
	call(t, cs, "memory_find", map[string]any{"scope": "all"}, &found)
	if len(found.Items) != 1 || found.Items[0].ID != saved.Memory.ID || found.Items[0].Note != "재검토 후보" {
		t.Fatalf("find: %+v", found)
	}
	var got GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{saved.Memory.ID}}, &got)
	if len(got.Items) != 1 || got.Items[0].Review != "재검토 후보" || got.Items[0].Notice != "" {
		t.Fatalf("get: %+v", got)
	}
}

// memory_save를 부르는 AI는 90일보다 짧은 주기의 결과를 도구 설명에서 읽는다.
func TestToolsList_재검토_주기_설명은_짧은_주기의_결과를_말한다(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "memory_save" {
			continue
		}
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("schema %T", tool.InputSchema)
		}
		d, _ := schema["properties"].(map[string]any)["reviewAfterDays"].(map[string]any)["description"].(string)
		if !strings.Contains(d, "90일 미만") || !strings.Contains(d, "넣지 않") {
			t.Fatalf("reviewAfterDays 설명: %q", d)
		}
		return
	}
	t.Fatal("memory_save가 없습니다")
}
