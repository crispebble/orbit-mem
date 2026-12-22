package main

// 여러 작업에 걸친 수용 기준(명세 · orbit-mem 2판 19절, 계획 T9)을 끝에서 끝으로 본다: 실제 저장소를 MCP 도구로 부르고 다음
// 세션은 훅 명령으로 연다. AC-1(고침 응답의 변경 id)은 internal/mcpserver/revert_tools_test.go가 도구 호출로 본다.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpOver is a conversation's MCP connection to s.
func mcpOver(t *testing.T, s *memory.Store, o mcpserver.Options) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := mcpserver.New(s, o).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// tool calls name and decodes its result into out; a tool error fails the test.
func tool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	b, _ := json.Marshal(res.StructuredContent)
	if res.IsError {
		m, _ := json.Marshal(res.Content)
		t.Fatalf("%s %v: %s", name, args, m)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s: %v (%s)", name, err, b)
		}
	}
}

// AC-9: 0.22에서 실패한 두 사례(와 그 변형)를 2판 MCP 도구로 재생하면 모두 첫 호출에 성공한다. 자료의 setup은 저장소에 바로
// 넣고, 문제였던 call만 도구로 부른다.
func TestCross_AC9_실패했던_사례는_MCP_도구_첫_호출에_성공한다(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "memory", "testdata", "t2b_failures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Cases []struct {
			Name  string
			Setup []struct {
				Ref, Kind, Scope, Topic, Title, Body string
				Source                               memory.Source
				Pin                                  bool
			}
			Call struct {
				Op, Target, Kind, Scope, Topic, Title, Body string
				Supersedes                                  []string
				Source                                      memory.Source
			}
			Expect map[string]struct {
				State, SupersededBy, Body string
				Version                   int
				Pinned                    *bool
			}
		}
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.Cases) < 2 {
		t.Fatalf("사례 %d개", len(fx.Cases))
	}
	products := place.Map{"acme": {Match: []string{"github.com/example/acme"}}, "orbit-code": {Match: []string{"github.com/example/orbit-code"}}}
	applies := func(scope string) string {
		if scope == memory.ScopeGlobal {
			return "user"
		}
		return scope
	}
	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			home(t)
			s := seed(t)
			ids := map[string]string{}
			for _, m := range c.Setup {
				saved, err := s.Save(memory.SaveInput{Kind: m.Kind, Scope: m.Scope, Topic: m.Topic, Title: m.Title, Body: m.Body, Source: m.Source, Who: memory.Who{Actor: memory.ActorAI}})
				if err != nil {
					t.Fatal(err)
				}
				ids[m.Ref] = saved.ID
				if m.Pin {
					if _, err := s.Pin(saved.ID, memory.Who{Actor: memory.ActorAI}); err != nil {
						t.Fatal(err)
					}
				}
			}
			cs := mcpOver(t, s, mcpserver.Options{Project: "project:github.com/example/app", Products: products})
			switch c.Call.Op {
			case "update":
				var out mcpserver.MemoryOut
				tool(t, cs, "memory_update", map[string]any{"id": ids[c.Call.Target], "body": c.Call.Body}, &out)
				if out.ChangeID == "" {
					t.Errorf("변경 id가 없다: %+v", out)
				}
			case "save":
				sup := []string{}
				for _, r := range c.Call.Supersedes {
					sup = append(sup, ids[r])
				}
				source := map[string]any{"kind": c.Call.Source.Kind}
				if c.Call.Source.Excerpt != "" {
					source["excerpt"] = c.Call.Source.Excerpt
				}
				if c.Call.Source.Ref != "" {
					source["ref"] = c.Call.Source.Ref
				}
				var out mcpserver.SaveOut
				tool(t, cs, "memory_save", map[string]any{"kind": c.Call.Kind, "appliesTo": applies(c.Call.Scope), "topic": c.Call.Topic,
					"title": c.Call.Title, "body": c.Call.Body, "supersedes": sup, "source": source}, &out)
				if !out.Saved || out.ChangeID == "" {
					t.Fatalf("저장되지 않았다: %+v", out)
				}
				ids["new"] = out.Memory.ID
			default:
				t.Fatalf("op %q", c.Call.Op)
			}
			for ref, want := range c.Expect {
				got, err := s.Get(ids[ref])
				if err != nil {
					t.Fatal(err)
				}
				if got.State != want.State || (want.SupersededBy != "" && got.SupersededBy != ids[want.SupersededBy]) ||
					(want.Body != "" && got.Body != want.Body) || (want.Version != 0 && got.Version != want.Version) ||
					(want.Pinned != nil && got.Pinned != *want.Pinned) {
					t.Errorf("%s: %+v, want %+v", ref, got, want)
				}
			}
		})
	}
}

// cleanupRun makes the cleanup due and takes its ticket the way the host does.
func cleanupRun(t *testing.T, s *memory.Store) string {
	t.Helper()
	at := s.Now().Add(-time.Hour).UnixMilli()
	for i := range memory.LearnMinSessions {
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: fmt.Sprintf("due-%d", i), Prompt: "요청", At: at}); err != nil {
			t.Fatal(err)
		}
	}
	tk, err := s.LearnAcquire("claude")
	if err != nil {
		t.Fatal(err)
	}
	return tk.Ticket
}

// seeded is a memory of the user's words the cleanup report changes.
func seeded(t *testing.T, s *memory.Store, title, topic string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Scope: memory.ScopeGlobal, Topic: topic, Title: title, Body: title,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}, Who: memory.Who{Actor: memory.ActorAI}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// report sends one cleanup report through the MCP tools and returns the one change id it made.
func report(t *testing.T, cs *mcp.ClientSession, ticket string, items ...map[string]any) string {
	t.Helper()
	tool(t, cs, "memory_learn_material", map[string]any{"ticket": ticket}, nil)
	list := []any{}
	for _, it := range items {
		it["host"], it["session"] = "claude", "due-0"
		list = append(list, it)
	}
	var out memory.LearnReportResult
	tool(t, cs, "memory_learn_report", map[string]any{"ticket": ticket, "items": list}, &out)
	ids := map[string]bool{}
	for _, r := range out.Items {
		if !r.Applied || len(r.LedgerIDs) == 0 {
			t.Fatalf("적용되지 않았다: %+v", out)
		}
		for _, id := range r.LedgerIDs {
			ids[id] = true
		}
	}
	if len(out.Items) != len(items) || len(ids) != 1 {
		t.Fatalf("보고 한 번은 변경 하나여야 한다: %v %+v", ids, out)
	}
	for id := range ids {
		return id
	}
	return ""
}

// AC-12·13: 정리 보고 한 번의 추가·대체·치움·상시 핵심 올리기는 변경 하나이고, 대화 AI의 memory_revert 한 번으로 모두 돌아간다.
func TestCross_AC12_AC13_정리_보고의_대체와_치움을_대화_AI가_한_번에_되돌린다(t *testing.T) {
	home(t)
	s := seed(t)
	old := seeded(t, s, "릴리스 노트는 영어로 쓴다", "릴리스 노트 언어")
	gone := seeded(t, s, "금요일에는 배포하지 않는다", "배포 요일")
	pinned := seeded(t, s, "답은 존댓말로 쓴다", "답 말투")
	options := mcpserver.Options{Project: "project:github.com/example/app"}
	change := report(t, mcpOver(t, s, options), cleanupRun(t, s),
		map[string]any{"kind": "supersede", "memoryId": old.ID, "memoryKind": "rule", "appliesTo": "user", "topic": "릴리스 노트 언어",
			"title": "릴리스 노트는 한국어로 쓴다", "body": "영어로 쓰지 않는다"},
		map[string]any{"kind": "remove", "memoryId": gone.ID},
		map[string]any{"kind": "add", "memoryKind": "fact", "appliesTo": "user", "title": "릴리스 노트는 Atlas에 둔다", "body": "위치는 Atlas다"},
		map[string]any{"kind": "pin", "memoryId": pinned.ID})

	state := func() map[string]string {
		t.Helper()
		ms, err := s.List(memory.StateCurrent, memory.StateSuperseded, memory.StateRemoved)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, m := range ms {
			out[m.Title] = fmt.Sprintf("%s pin=%v", m.State, m.Pinned)
		}
		return out
	}
	want := func(at string, w map[string]string) {
		t.Helper()
		got := state()
		for title, v := range w {
			if got[title] != v {
				t.Errorf("%s: %q = %q, want %q", at, title, got[title], v)
			}
		}
	}
	want("보고 뒤", map[string]string{old.Title: "superseded pin=false", gone.Title: "removed pin=false", pinned.Title: "current pin=true",
		"릴리스 노트는 한국어로 쓴다": "current pin=false", "릴리스 노트는 Atlas에 둔다": "current pin=false"})

	var r memory.RevertResult
	tool(t, mcpOver(t, s, options), "memory_revert", map[string]any{"change": change}, &r)
	if r.ChangeID == "" {
		t.Fatalf("되돌리기의 변경 id가 없다: %+v", r)
	}
	want("되돌린 뒤", map[string]string{old.Title: "current pin=false", gone.Title: "current pin=false", pinned.Title: "current pin=false",
		"릴리스 노트는 한국어로 쓴다": "superseded pin=false", "릴리스 노트는 Atlas에 둔다": "removed pin=false"})
}

// AC-28: 정리 보고의 추가·대체·상시 핵심 올리기는 actor automation으로 남고 다음 사람 세션 시작 훅의 「바뀐 것」에 나온다.
func TestCross_AC28_정리_보고는_다음_세션_시작의_바뀐_것에_나온다(t *testing.T) {
	home(t)
	s := seed(t)
	old := seeded(t, s, "릴리스 노트는 영어로 쓴다", "릴리스 노트 언어")
	pinned := seeded(t, s, "답은 존댓말로 쓴다", "답 말투")
	start := func(session string) string {
		t.Helper()
		out, errOut, code := run(t, fmt.Sprintf(`{"cwd":"/tmp","session_id":%q,"source":"startup"}`, session), "hook", "session-start", "--host", "claude")
		if code != 0 {
			t.Fatalf("hook %d: %s", code, errOut)
		}
		return eventContext(t, out, "SessionStart")
	}
	start("before")
	change := report(t, mcpOver(t, s, mcpserver.Options{Project: "project:github.com/example/app"}), cleanupRun(t, s),
		map[string]any{"kind": "supersede", "memoryId": old.ID, "memoryKind": "rule", "appliesTo": "user", "topic": "릴리스 노트 언어",
			"title": "릴리스 노트는 한국어로 쓴다", "body": "영어로 쓰지 않는다"},
		map[string]any{"kind": "add", "memoryKind": "fact", "appliesTo": "user", "title": "릴리스 노트는 Atlas에 둔다", "body": "위치는 Atlas다"},
		map[string]any{"kind": "pin", "memoryId": pinned.ID})
	entry, err := s.LedgerEntry(change)
	if err != nil || entry.Actor != memory.ActorAutomation {
		t.Fatalf("원장 %+v %v", entry, err)
	}
	ctx := start("after")
	_, changed, ok := strings.Cut(ctx, "바뀐 것]")
	if !ok {
		t.Fatalf("「바뀐 것」이 없다:\n%s", ctx)
	}
	// 변경 하나는 한 줄이다: 첫 항목(대체)의 제목과 변경 id, 나머지(추가 1, 상시 핵심에 올린 고침 1)는 수로 온다. 대체로 생긴 새 기억은 「추가」가 아니다.
	for _, want := range []string{"- 대체 「릴리스 노트는 영어로 쓴다」 — " + change, "고침 1", "추가 1"} {
		if !strings.Contains(changed, want) {
			t.Errorf("바뀐 것에 %q가 없다:\n%s", want, changed)
		}
	}
}
