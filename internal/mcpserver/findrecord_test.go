package mcpserver

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestFindData_거름은_수만_남기고_값은_남기지_않는다(t *testing.T) {
	in := FindIn{Query: "계약", Scope: "global", Tags: []string{"비밀태그", "다른태그"}, Kinds: []string{memory.KindDecision},
		States: []string{memory.StateRemoved}, Limit: 3}
	d := findData(in)
	if d["scope"] != "global" || d["tags"] != 2 || d["kinds"] != 1 || d["states"] != 1 {
		t.Fatalf("%v", d)
	}
	if _, ok := d["limit"]; ok {
		t.Fatalf("%v", d)
	}
	for k, v := range d {
		if s, ok := v.(string); ok && k != "scope" && k != "query" {
			t.Errorf("%s: %q", k, s)
		}
	}
	// 거르지 않은 검색에도 tags와 scope 칸은 있다(MCP 사건의 꼴).
	plain := findData(FindIn{Query: "계약"})
	if plain["tags"] != 0 || plain["scope"] != "" || len(plain) != 3 {
		t.Fatalf("%v", plain)
	}
}

func TestFindData_호스트_호출과_MCP가_같은_칸을_남긴다(t *testing.T) {
	cs, s := connect(t)
	args := map[string]any{"query": "계약", "tags": []string{"비밀태그"}, "kinds": []string{memory.KindFact}, "states": []string{memory.StateCurrent}, "scope": "all"}
	call(t, cs, "memory_find", args, nil)
	if _, err := NewTools(s, Options{}).Call("memory_find", []byte(`{"query":"계약","tags":["비밀태그"],"kinds":["fact"],"states":["current"],"scope":"all"}`), "host", "s"); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(memory.EventFilter{FromDay: "0000-00-00", ToDay: "9999-99-99", KindPrefix: memory.EventToolPrefix})
	if err != nil || len(events) != 2 {
		t.Fatalf("%d %v", len(events), err)
	}
	for _, e := range events {
		data := string(e.Data)
		for _, want := range []string{`"scope":"all"`, `"tags":1`, `"kinds":1`, `"states":1`} {
			if !strings.Contains(data, want) {
				t.Errorf("%s에 %s가 없다", data, want)
			}
		}
		if strings.Contains(data, "비밀태그") {
			t.Errorf("거름의 값이 남았다: %s", data)
		}
	}
}
