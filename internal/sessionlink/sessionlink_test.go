package sessionlink

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestCalls_세션이_없으면_폴더로_잇는다(t *testing.T) {
	ttl := memory.LearnRunTTL.Milliseconds()
	var c Calls
	for i, step := range []struct {
		tool, session, data string
		at                  int64
		want                string
	}{
		{"memory_find", "s/agent", `{}`, 1, "s"},
		{"memory_find", "", `{}`, 1, ""},
		{"memory_find", "run-1", `{}`, 1, "run-1"},
		{"memory_learn_material", "s", `{"ok":false}`, 1, "s"},
		{"memory_get", "s", `{}`, 2, "s"},
		{"memory_learn_material", "s", `{"ok":true}`, 10, "s"},
		{"memory_get", "s/agent", `{}`, 11, ""},
		{"memory_get", "other", `{}`, 11, "other"},
		{"memory_find", "s", `{}`, 10 + ttl, "s"},
		{"memory_learn_material", "s", `{}`, 20 + ttl, "s"},
		{"memory_learn_done", "s", `{}`, 21 + ttl, "s"},
		{"memory_find", "s", `{}`, 22 + ttl, "s"},
	} {
		e := memory.Event{Kind: memory.EventToolPrefix + step.tool, Session: step.session, At: step.at, Data: []byte(step.data)}
		if got := c.Key(e); got != step.want {
			t.Errorf("%d번째: %q, want %q", i, got, step.want)
		}
	}

	in := func(session, scope, tool string, at int64) string {
		return c.Key(memory.Event{Kind: memory.EventToolPrefix + tool, Session: session, Scope: scope, At: at, Data: []byte(`{"ok":true}`)})
	}
	const here, there = "project:github.com/a/here", "path:/a/there"
	key := in("", here, "memory_find", 1)
	if key == "" || key != in("", here, "memory_get", 2) || key == in("", there, "memory_get", 2) {
		t.Errorf("폴더의 열쇠 %q", key)
	}
	if in("", "global", "memory_find", 1) == in("global", "", "memory_get", 2) {
		t.Error("폴더의 열쇠가 세션과 겹친다")
	}
	if got := in("s", here, "memory_find", 23+ttl); got != "s" {
		t.Errorf("세션이 있는데 %q", got)
	}
	in("", here, "memory_learn_material", 3)
	if in("", here, "memory_find", 4) != "" || in("", there, "memory_find", 4) == "" || in("", here, "memory_find", 3+ttl) != key {
		t.Error("정리하는 동안의 찾기를 그 폴더에서만 빼지 않았다")
	}
}
