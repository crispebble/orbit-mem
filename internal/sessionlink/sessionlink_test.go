package sessionlink

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestCalls_이을_수_있는_호출에만_세션을_준다(t *testing.T) {
	ttl := memory.LearnRunTTL.Milliseconds()
	var c Calls
	for i, step := range []struct {
		tool, session, data string
		at                  int64
		want                string
	}{
		{"memory_find", "s/agent", `{}`, 1, "s"},
		{"memory_find", "", `{}`, 1, ""},
		{"memory_find", "run-1", `{}`, 1, ""},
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
}
