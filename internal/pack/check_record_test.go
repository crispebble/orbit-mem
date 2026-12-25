package pack_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 아래 시험은 사건을 손으로 만들지 않고, 두 기록 경로(MCP 서버와 호스트 호출)가 남긴 것을 다시 찾는다.

const recordProject = "project:github.com/a/here"

func recordStore(t *testing.T) *memory.Store {
	t.Helper()
	testtier.Heavy(t, "file SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.Metrics = func() bool { return true } // MCP 사건의 세션은 수집이 켜져 있을 때만 남는다
	return s
}

func recordSave(t *testing.T, s *memory.Store, in memory.SaveInput) memory.Memory {
	t.Helper()
	in.Source = memory.Source{Kind: memory.SourceSession}
	m, err := s.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// caller calls a tool in a session of its own through one of the record paths.
type caller func(t *testing.T, s *memory.Store, session, name string, args map[string]any)

var recordPaths = map[string]caller{
	"호스트 호출": func(t *testing.T, s *memory.Store, session, name string, args map[string]any) {
		t.Helper()
		b, _ := json.Marshal(args)
		if _, err := mcpserver.NewTools(s, mcpserver.Options{Project: recordProject}).Call(name, b, "host", session); err != nil {
			t.Fatal(err)
		}
	},
	"MCP": func(t *testing.T, s *memory.Store, session, name string, args map[string]any) {
		t.Helper()
		ctx := context.Background()
		ct, st := mcp.NewInMemoryTransports()
		server, err := mcpserver.New(s, mcpserver.Options{Project: recordProject, Session: session}).Connect(ctx, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		client, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args}); err != nil || res.IsError {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	},
}

func TestCheck_거른_검색의_기록은_세지_않는다(t *testing.T) {
	for path, call := range recordPaths {
		for name, c := range map[string]struct {
			filter map[string]any
			want   int
		}{
			"거르지 않음": {nil, 1},
			"tags":   {map[string]any{"tags": []string{"정답"}}, 0},
			"kinds":  {map[string]any{"kinds": []string{memory.KindDecision}}, 0},
			"states": {map[string]any{"states": []string{memory.StateCurrent}}, 0},
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				s := recordStore(t)
				m := recordSave(t, s, memory.SaveInput{Kind: memory.KindDecision, Title: "계약 결정", Body: "본문", Tags: []string{"정답"}, Scope: memory.ScopeGlobal})
				find := map[string]any{"query": "계약"}
				for k, v := range c.filter {
					find[k] = v
				}
				call(t, s, "s", "memory_find", find)
				call(t, s, "s", "memory_get", map[string]any{"ids": []string{m.ID}})
				got, err := pack.Check(s, nil, false)
				if err != nil || got.Searches != c.want {
					t.Fatalf("%+v %v, want %d", got, err, c.want)
				}
			})
		}
	}
}

func TestCheck_global로_찾은_기록은_global로_다시_찾는다(t *testing.T) {
	for path, call := range recordPaths {
		t.Run(path, func(t *testing.T) {
			s := recordStore(t)
			m := recordSave(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "계약 9", Scope: memory.ScopeGlobal})
			// 그 폴더에서 다시 찾으면 더 새 기억 8개가 정답을 8위 밖으로 민다.
			for i := range 8 {
				recordSave(t, s, memory.SaveInput{Kind: memory.KindFact, Title: fmt.Sprintf("계약 %d", i), Scope: recordProject})
			}
			const searches = 30
			for i := range searches {
				session := fmt.Sprint(i)
				call(t, s, session, "memory_find", map[string]any{"query": "계약", "scope": "global"})
				call(t, s, session, "memory_get", map[string]any{"ids": []string{m.ID}})
			}
			got, err := pack.Check(s, nil, false)
			if err != nil || got.Searches != searches || got.Without != searches {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}
