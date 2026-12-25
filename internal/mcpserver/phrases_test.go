package mcpserver

// memory_find의 다른 표현(queries): 표현 여러 개로 찾기, 한도, 사용 기록, 읽기 다리, 안내 문구.

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestMemoryFind_queries에만_있는_말로_찾고_빈_표현과_공백만_다른_표현은_결과를_바꾸지_않는다(t *testing.T) {
	cs, s := connect(t)
	a := saveFact(t, s, "zebrafinch 사육 방법", "", nil).ID
	saveFact(t, s, "mongoose 사육 방법", "", nil)
	ids := func(args map[string]any) []string {
		t.Helper()
		var out FindOut
		if res := call(t, cs, "memory_find", args, &out); res.IsError {
			t.Fatal(text(res))
		}
		got := []string{}
		for _, m := range out.Items {
			got = append(got, m.ID)
		}
		return got
	}
	want := []string{a}
	if got := ids(map[string]any{"queries": []string{"zebrafinch"}}); !slices.Equal(got, want) {
		t.Fatalf("queries만: %v, want %v", got, want)
	}
	if got := ids(map[string]any{"query": "없는낱말", "queries": []string{"zebrafinch"}}); !slices.Equal(got, want) {
		t.Fatalf("query와 queries: %v, want %v", got, want)
	}
	base := ids(map[string]any{"queries": []string{"zebrafinch 방법"}})
	more := ids(map[string]any{"queries": []string{"zebrafinch 방법", "  zebrafinch \n  방법 ", "", "   "}})
	if len(base) == 0 || !slices.Equal(base, more) {
		t.Fatalf("빈 표현·공백만 다른 표현이 결과를 바꿨다: %v / %v", base, more)
	}
}

func TestMemoryFind_표현이_한도를_넘으면_한도를_담은_오류를_낸다(t *testing.T) {
	cs, _ := connect(t)
	phrases := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "표현" + string(rune('가'+i))
		}
		return out
	}
	for _, c := range []struct {
		name    string
		queries []string
		want    string // 비면 받아야 한다
	}{
		{"9개", phrases(9), "8개"},
		{"201자", []string{strings.Repeat("가", 201)}, "200자"},
		{"200자", []string{strings.Repeat("가", 200)}, ""},
		{"빈 것을 빼면 8개", append(phrases(8), "  "), ""},
		{"공백을 줄이면 200자", []string{strings.Repeat("가", 99) + strings.Repeat(" ", 10) + strings.Repeat("나", 100)}, ""},
	} {
		res := call(t, cs, "memory_find", map[string]any{"queries": c.queries}, nil)
		switch {
		case c.want == "" && res.IsError:
			t.Errorf("%s: %s", c.name, text(res))
		case c.want != "" && (!res.IsError || !strings.Contains(text(res), "queries") || !strings.Contains(text(res), c.want)):
			t.Errorf("%s: 한도 %s를 담은 오류여야 합니다: %v %s", c.name, c.want, res.IsError, text(res))
		}
	}
}

func TestMemoryFind_배포로_찾으면_deploy만_적힌_기억이_나오고_요청_회상에는_안_나온다(t *testing.T) {
	cs, s := connect(t)
	m := saveFact(t, s, "deploy checklist", "run the deploy script", nil).ID
	for _, args := range []map[string]any{{"query": "배포"}, {"queries": []string{"배포"}}} {
		var out FindOut
		call(t, cs, "memory_find", args, &out)
		if len(out.Items) != 1 || out.Items[0].ID != m {
			t.Fatalf("%v: %+v", args, out.Items)
		}
	}
	hits, err := s.RecallHits("배포 어떻게 해")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("요청 회상에 사전이 적용됐다: %+v", hits)
	}
}

func TestMemoryFind_조사_떼기는_표현마다_적용한다(t *testing.T) {
	var id string
	cs := strip(t, true, func(s *memory.Store) { id = saveFact(t, s, "꼴은 이상한 점검", "", nil).ID })
	var out FindOut
	call(t, cs, "memory_find", map[string]any{"queries": []string{"꼴이"}}, &out)
	if len(out.Items) != 1 || out.Items[0].ID != id {
		t.Fatalf("켜면 queries의 꼴이도 꼴은을 찾는다: %+v", out.Items)
	}
}

// 사용 기록의 queries: 비밀값을 가리고 200자에서 자른다. 남는 표현이 없으면 칸이 없다. MCP와 호스트 call이 같다.
func TestMemoryFind_사용_기록에_queries를_가리고_잘라_남긴다(t *testing.T) {
	long := "password=a " + strings.Repeat("가", 189) // 200자: 가리면 길어져 잘린다
	key := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	args := []struct {
		name string
		in   map[string]any
		want []any // nil이면 칸이 없다
	}{
		{"가리고 자른다", map[string]any{"queries": []string{" 키는  " + key, "", long}},
			[]any{"키는 [가림]", memory.ClipRunes(memory.MaskSecrets(long), 200)}},
		{"query만", map[string]any{"query": "점검"}, nil},
		{"빈 표현뿐", map[string]any{"query": "점검", "queries": []string{"", "  "}}, nil},
	}
	if n := len([]rune(args[0].want[1].(string))); n != 201 { // 200자와 「…」
		t.Fatalf("시험 자료가 잘리지 않는다: %d자", n)
	}
	cs, s := connect(t)
	tools := NewTools(s, Options{Project: "project:github.com/me/app"})
	var n int
	last := func() map[string]any {
		t.Helper()
		evs, err := s.Events(memory.EventFilter{FromDay: "2000-01-01", ToDay: "2999-12-31", KindPrefix: memory.EventToolPrefix + "memory_find"})
		if err != nil || len(evs) != n {
			t.Fatalf("events %d, want %d (%v)", len(evs), n, err)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(evs[len(evs)-1].Data), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, c := range args {
		for _, path := range []string{"mcp", "host"} {
			if path == "mcp" {
				call(t, cs, "memory_find", c.in, nil)
			} else {
				b, _ := json.Marshal(c.in)
				if _, err := tools.Call("memory_find", b, "test", "s-1"); err != nil {
					t.Fatal(err)
				}
			}
			n++
			d := last()
			got, ok := d["queries"]
			if ok != (c.want != nil) || (ok && !reflect.DeepEqual(got, c.want)) {
				t.Errorf("%s %s: queries %#v, want %#v", path, c.name, got, c.want)
			}
			if _, ok := d["query"]; !ok {
				t.Errorf("%s %s: query 칸이 없다: %v", path, c.name, d)
			}
		}
	}
}

func TestMemoryFind_Bridge_표현마다_찾고_같은_파일은_한_번만_준다(t *testing.T) {
	cfg := resolvedTemp(t)
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	putHostFile(t, cfg, "-w-app", "a.md", "# 첫 메모\nzebrafinch 설명\n", 1e9)
	putHostFile(t, cfg, "-w-app", "b.md", "# 둘째 메모\nmongoose 설명\n", 2e9)
	putHostFile(t, cfg, "-w-app", "c.md", "# 두루 메모\nzebrafinch mongoose 설명\n", 3e9)
	if _, err := hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}}); err != nil {
		t.Fatal(err)
	}
	titles := func(args map[string]any) []string {
		t.Helper()
		var out FindOut
		call(t, cs, "memory_find", args, &out)
		got := []string{}
		for _, it := range out.Items {
			got = append(got, it.Title)
		}
		return got
	}
	// 앞 표현의 결과가 앞서고, 둘째에만 맞는 파일이 뒤를 잇는다.
	want := []string{"첫 메모", "두루 메모", "둘째 메모"}
	if got := titles(map[string]any{"query": "zebrafinch", "queries": []string{"mongoose"}}); !slices.Equal(got, want) {
		t.Errorf("query+queries: %v, want %v", got, want)
	}
	if got := titles(map[string]any{"queries": []string{"zebrafinch", "mongoose"}}); !slices.Equal(got, want) {
		t.Errorf("queries만: %v, want %v", got, want)
	}
	// 낱말이 없는 표현은 파일 전부를 불러오지 않는다.
	if got := titles(map[string]any{"queries": []string{"zebrafinch", "??"}}); !slices.Equal(got, []string{"첫 메모", "두루 메모"}) {
		t.Errorf("낱말 없는 표현: %v", got)
	}
	if got := titles(map[string]any{"query": "zebrafinch"}); !slices.Equal(got, []string{"첫 메모", "두루 메모"}) {
		t.Errorf("query만: %v", got)
	}
	if got := titles(map[string]any{"queries": []string{"zebrafinch", "mongoose"}, "limit": 2}); !slices.Equal(got, []string{"첫 메모", "두루 메모"}) {
		t.Errorf("한도: %v", got)
	}
}

func TestSurface_안내와_입력_설명이_별칭과_다른_표현을_안내한다(t *testing.T) {
	cs, _ := connect(t)
	ins := cs.InitializeResult().Instructions
	for _, want := range []string{"memory_find로 먼저 찾고(queries에 다른 표현 3~4개를 함께)", "바로 남기고(aliases에 본문에 없는 다른 말 4~6개, "} {
		if !strings.Contains(ins, want) {
			t.Errorf("안내에 %q가 없습니다:\n%s", want, ins)
		}
	}
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"memory_find": "query와 같은 것을 찾는 다른 표현 3~4개(함께 찾는다): 쉬운 말과 전문 용어, 한국어와 영어. 다른 주제는 따로 찾는다. 8개 이하, 각 200자 이하",
		"memory_save": "새 기억이면 적는다. 나중에 다른 말로 물어도 찾도록, 제목·본문에 없는 다른 말 4~6개: 사용자가 실제로 쓴 표현, 쉬운 말과 전문 용어, 한국어와 영어. 10개 이하, 각 50자 이하",
	}
	field := map[string]string{"memory_find": "queries", "memory_save": "aliases"}
	for _, tl := range res.Tools {
		if want[tl.Name] == "" {
			continue
		}
		b, err := json.Marshal(tl.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(b, &schema); err != nil {
			t.Fatal(err)
		}
		if got := schema.Properties[field[tl.Name]].Description; got != want[tl.Name] {
			t.Errorf("%s.%s 설명 %q", tl.Name, field[tl.Name], got)
		}
	}
}

func TestMemoryFind_Bridge_낱말_없는_query는_파일을_주지_않고_빈_query는_표현만_찾는다(t *testing.T) {
	cfg := resolvedTemp(t)
	cs, s := connectWith(t, Options{Project: "project:/w/app", ProjectLabel: "/w/app", Dir: "/w/app", Version: "t"})
	putHostFile(t, cfg, "-w-app", "a.md", "# 첫 메모\nzebrafinch 설명\n", 1e9)
	putHostFile(t, cfg, "-w-app", "b.md", "# 둘째 메모\nmongoose 설명\n", 2e9)
	if _, err := hostbridge.Rescan(s, hostbridge.Options{ConfigDir: cfg, Known: []string{"/w/app"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"기호 query", map[string]any{"query": "??"}, []string{}},
		{"기호 queries", map[string]any{"queries": []string{"??"}}, []string{}},
		{"빈 query와 표현", map[string]any{"query": "  ", "queries": []string{"zebrafinch"}}, []string{"첫 메모"}},
		{"찾는 말 없음", map[string]any{}, []string{"첫 메모", "둘째 메모"}},
		{"빈 표현뿐", map[string]any{"queries": []string{"  "}}, []string{"첫 메모", "둘째 메모"}},
	} {
		var out FindOut
		if res := call(t, cs, "memory_find", c.args, &out); res.IsError {
			t.Fatal(text(res))
		}
		got := []string{}
		for _, it := range out.Items {
			got = append(got, it.Title)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
