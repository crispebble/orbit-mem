package mcpserver

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 읽기·찾기 사건에 세션을 붙이는 것은 지표를 켰을 때뿐이다: 끄면 사건은 예전 그대로다.
func TestTrack_세션은_지표를_켰을_때만_사건에_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, on := range []bool{false, true} {
		s, err := memory.Open(filepath.Join(t.TempDir(), "m.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		s.Metrics = func() bool { return on }
		srv := New(s, Options{Project: "project:github.com/me/app", Version: "test", Session: "sess-1", Host: "claude"})
		ct, st := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(context.Background(), st, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(context.Background(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		call(t, cs, "memory_find", map[string]any{"query": "배포"}, nil)
		evs, err := s.Events(memory.EventFilter{FromDay: "2000-01-01", ToDay: "2999-12-31"})
		if err != nil || len(evs) != 1 {
			t.Fatalf("events %v %v", evs, err)
		}
		want := ""
		if on {
			want = "sess-1"
		}
		if evs[0].Session != want {
			t.Errorf("on=%v session %q, want %q", on, evs[0].Session, want)
		}
	}
}
