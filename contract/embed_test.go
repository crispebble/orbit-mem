package contract

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
)

// versions are the contract versions whose pair files cover every op: 2, and 1 that is still accepted. Those of version 3
// are only what it adds (TestHostV3).
var versions = []struct {
	dir      string
	load     func() ([]Pair, error)
	contract int
}{{"v1", HostV1, 1}, {"v2", HostV2, 2}}

// eachVersion runs f once per contract version.
func eachVersion(t *testing.T, f func(t *testing.T, dir string, load func() ([]Pair, error), contract int)) {
	t.Helper()
	for _, v := range versions {
		t.Run(v.dir, func(t *testing.T) { f(t, v.dir, v.load, v.contract) })
	}
}

func TestHostPairs_짝_파일을_모두_읽고_이름이_겹치지_않는다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		if len(pairs) == 0 {
			t.Fatal("no pairs")
		}
		seen := map[string]bool{}
		for _, p := range pairs {
			if p.Name == "" || p.Op == "" {
				t.Errorf("pair without name or op: %+v", p)
			}
			if seen[p.Name] {
				t.Errorf("duplicate pair name %q", p.Name)
			}
			seen[p.Name] = true
			if !slices.Contains([]string{"", "none", "empty", "memories"}, p.Setup.DB) {
				t.Errorf("%s: unknown setup.db %q", p.Name, p.Setup.DB)
			}
			if p.Output == nil {
				t.Errorf("%s: no output", p.Name)
			}
		}
	})
}

func TestHostPairs_op_열을_모두_덮는다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		covered := map[string]bool{}
		for _, p := range pairs {
			covered[p.Op] = true
		}
		for _, op := range host.Ops {
			if !covered[op] {
				t.Errorf("no pair for op %s", op)
			}
		}
	})
}

func TestHostPairs_실패_시간_초과_판_불일치_짝이_있다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		codes := map[string]bool{}
		for _, p := range pairs {
			if m, ok := p.Output.(map[string]any); ok {
				if c, ok := m["code"].(string); ok {
					codes[c] = true
				}
			}
		}
		for _, c := range []string{host.CodeUsage, host.CodeContract, host.CodeTimeout, host.CodeNoDB, host.CodeSchemaNewer, host.CodeUnknownTool} {
			if !codes[c] {
				t.Errorf("no pair with code %s", c)
			}
		}
	})
}

// 도구 입력(명세 T-4)은 계약 1의 선택 칸 toolInput이다: 짝 tool-context-input이 입력 조건이 달린 규칙(Bash(git commit))을
// 그 낱말이 든 입력으로 불러 실제로 넣는 것을 고정하고, README가 칸과 짝을 적는다.
func TestContract_tool_context_input_짝(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(pairs, func(p Pair) bool { return p.Name == "tool-context-input" })
		if i < 0 {
			t.Fatal("no pair tool-context-input")
		}
		p := pairs[i]
		req, herr := host.Decode(p.Input)
		if herr != nil || p.Op != host.OpToolContext || req.Contract != contract || req.Tool != "Bash" || req.ToolInput != "git commit -m x" {
			t.Fatalf("pair input %s (%v): %+v", p.Input, herr, req)
		}
		if len(p.Setup.Calls) != 1 || !strings.Contains(string(p.Setup.Calls[0].Input), `"Bash(git commit)"`) {
			t.Fatalf("setup does not save a rule with an input condition: %+v", p.Setup.Calls)
		}
		if m, _ := p.Output.(map[string]any); p.Setup.DB != "memories" || p.Exit != 0 || m["text"] != "$nonEmptyString" || m["memoryIds"] != "$nonEmptyArray" {
			t.Fatalf("pair must inject: db %q exit %d output %v", p.Setup.DB, p.Exit, p.Output)
		}
		b, err := os.ReadFile("host/" + dir + "/README.md")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"`toolInput`", "`tool-context-input`", "Bash(git commit)"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("README에 %s가 없다", want)
			}
		}
	})
}

// 대화 기록 경로는 recall의 선택 칸 trail이다: 짝 recall-trail은 없는 파일을 가리켜도
// 결과가 recall-user와 같음(V-10)을 고정하고, README가 칸과 짝을 적는다.
func TestContract_recall_trail_짝(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]Pair{}
		for _, p := range pairs {
			byName[p.Name] = p
		}
		p, ok := byName["recall-trail"]
		if !ok {
			t.Fatal("no pair recall-trail")
		}
		req, herr := host.Decode(p.Input)
		if herr != nil || p.Op != host.OpRecall || req.Trail == "" || req.Session == "" {
			t.Fatalf("pair input %s (%v): %+v", p.Input, herr, req)
		}
		if _, err := os.Stat(req.Trail); err == nil {
			t.Fatalf("trail %s must not exist", req.Trail)
		}
		user := byName["recall-user"]
		userReq, _ := host.Decode(user.Input)
		req.Trail = ""
		if !reflect.DeepEqual(req, userReq) || !reflect.DeepEqual(p.Output, user.Output) || p.Exit != user.Exit || !reflect.DeepEqual(p.Setup, user.Setup) {
			t.Fatalf("recall-trail must be recall-user with a trail:\n%+v\n%+v", p, user)
		}
		b, err := os.ReadFile("host/" + dir + "/README.md")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"`trail`", "`recall-trail`"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("README에 %s가 없다", want)
			}
		}
	})
}

func TestMatch_자리표와_정확한_값(t *testing.T) {
	parse := func(s string) any {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	ok := []struct{ want, got string }{
		{`{"a":1,"b":"x"}`, `{"b":"x","a":1}`},
		{`{"t":"$string","n":"$number","l":"$array","z":"$any"}`, `{"t":"","n":3.5,"l":[],"z":{"k":1}}`},
		{`{"l":["$string",2]}`, `{"l":["q",2]}`},
		{`"$string"`, `"$x"`}, // 자리표는 문자열 자리에서만: 값이 문자열이면 맞는다
		{`{"t":"$nonEmptyString","l":"$nonEmptyArray"}`, `{"t":"x","l":["m-1"]}`},
		{`{"t":"$nonEmptyString"}`, `{"t":" a "}`},
	}
	for _, c := range ok {
		if err := Match(parse(c.want), parse(c.got)); err != nil {
			t.Errorf("Match(%s, %s) = %v", c.want, c.got, err)
		}
	}
	bad := []struct{ want, got, why string }{
		{`{"a":1}`, `{"a":2}`, "value"},
		{`{"a":1}`, `{"a":1,"b":2}`, "extra key"},
		{`{"a":1,"b":2}`, `{"a":1}`, "missing key"},
		{`{"t":"$string"}`, `{"t":5}`, "placeholder type"},
		{`{"n":"$number"}`, `{"n":"5"}`, "placeholder type"},
		{`{"l":"$array"}`, `{"l":{}}`, "placeholder type"},
		{`{"z":"$any"}`, `{}`, "any needs the key"},
		{`{"l":[1,2]}`, `{"l":[1]}`, "array length"},
		{`{"t":"$nonEmptyString"}`, `{"t":""}`, "empty string"},
		{`{"t":"$nonEmptyString"}`, `{"t":"  \n"}`, "blank string"},
		{`{"t":"$nonEmptyString"}`, `{"t":1}`, "placeholder type"},
		{`{"l":"$nonEmptyArray"}`, `{"l":[]}`, "empty array"},
		{`{"l":"$nonEmptyArray"}`, `{"l":"m-1"}`, "placeholder type"},
		{`{"t":"$nonEmpty"}`, `{"t":"x"}`, "unknown placeholder is exact"},
	}
	for _, c := range bad {
		if err := Match(parse(c.want), parse(c.got)); err == nil {
			t.Errorf("Match(%s, %s) passed (%s)", c.want, c.got, c.why)
		} else if !strings.Contains(err.Error(), "$") && c.why == "value" {
			t.Errorf("error without the path: %v", err)
		}
	}
}

func TestResolve_앞선_호출_결과를_가리키는_자리표(t *testing.T) {
	calls := []any{
		map[string]any{"name": "memory_save", "result": map[string]any{"memory": map[string]any{"id": "m-1"}, "list": []any{"a", "b"}}},
	}
	in := map[string]any{"args": map[string]any{"ids": []any{"$calls[0].result.memory.id"}, "x": "$calls[0].result.list[1]", "plain": "$string", "n": 3.0}}
	got, err := Resolve(in, calls)
	if err != nil {
		t.Fatal(err)
	}
	args := got.(map[string]any)["args"].(map[string]any)
	if args["ids"].([]any)[0] != "m-1" || args["x"] != "b" || args["plain"] != "$string" || args["n"] != 3.0 {
		t.Fatalf("resolved = %v", got)
	}
	for _, bad := range []string{"$calls[1].name", "$calls[0].result.nope", "$calls[0].result.list[5]", "$calls[0].result.memory.id.x", "$calls[0].name[0]"} {
		if _, err := Resolve(map[string]any{"v": bad}, calls); err == nil {
			t.Errorf("%s resolved", bad)
		}
	}
}

func TestHostPairs_자리표는_앞선_호출만_가리킨다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		var uses int
		for _, p := range pairs {
			if strings.Contains(string(p.Input), "$calls") {
				uses++
				if len(p.Setup.Calls) == 0 {
					t.Errorf("%s: $calls without setup.calls", p.Name)
				}
			}
		}
		if uses < 2 {
			t.Errorf("pairs using $calls = %d", uses)
		}
	})
}

// 짝 파일 옆 README가 Go 없이 짝을 재현하는 데 필요한 것을 적는다(검토 M4): 모든 자리표,
// setup.db 값마다 만드는 법, meta·config가 쓰이는 곳, 종료 코드.
func TestHostPairs_README가_짝_꼴과_자리표와_setup을_적는다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		b, err := os.ReadFile("host/" + dir + "/README.md")
		if err != nil {
			t.Fatal(err)
		}
		doc := string(b)
		for _, want := range append(slices.Clone(Placeholders),
			"$calls[N]", `"none"`, `"empty"`, `"memories"`, "orbit-mem migrate", "meta(key, value)", "$ORBIT_HOME/config.json",
			"mayHaveApplied", "`0`", "`1`", "`2`") {
			if !strings.Contains(doc, want) {
				t.Errorf("README에 %q가 없다", want)
			}
		}
		for _, p := range Placeholders {
			if err := Match(p, "x"); p != "$number" && p != "$array" && p != "$nonEmptyArray" && err != nil {
				t.Errorf("%s가 Match에서 자리표가 아니다: %v", p, err)
			}
		}
	})
}

// 기억이 있는 짝(setup.db memories)의 회상 결과는 건너뛴 까닭(skipped)이 없으면 빈 결과로 통과하지 않는다: 글과 memoryIds가 비지 않아야 한다(검토 M4).
func TestHostPairs_기억이_있는_회상_짝은_실제_주입을_요구한다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		var n int
		for _, p := range pairs {
			m, _ := p.Output.(map[string]any)
			if p.Setup.DB != "memories" || (p.Op != host.OpContext && p.Op != host.OpRecall) || p.Exit != 0 || m["skipped"] != nil {
				continue
			}
			n++
			if m["text"] != "$nonEmptyString" || m["memoryIds"] != "$nonEmptyArray" {
				t.Errorf("%s: text %v memoryIds %v", p.Name, m["text"], m["memoryIds"])
			}
		}
		if n < 3 {
			t.Fatalf("기억이 있는 회상 짝 = %d", n)
		}
	})
}

// 쓰기 도구의 timeout 짝이 mayHaveApplied를 고정한다(검토 M3).
func TestHostPairs_쓰기_도구_timeout_짝이_있다(t *testing.T) {
	eachVersion(t, func(t *testing.T, dir string, load func() ([]Pair, error), contract int) {
		pairs, err := load()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pairs {
			if m, ok := p.Output.(map[string]any); ok && m["code"] == host.CodeTimeout && m["mayHaveApplied"] == true {
				return
			}
		}
		t.Fatal("no write tool timeout pair with mayHaveApplied")
	})
}

// 계약 3의 짝은 더한 칸만 다룬다: 모두 계약 3을 말하고, README가 칸을 적는다.
func TestHostV3_더한_칸의_짝과_설명이_있다(t *testing.T) {
	pairs, err := HostV3()
	if err != nil || len(pairs) == 0 {
		t.Fatalf("%d pairs, %v", len(pairs), err)
	}
	all := ""
	for _, p := range pairs {
		req, herr := host.Decode(p.Input)
		if herr != nil || req.Contract != 3 {
			t.Errorf("%s: contract %d %v", p.Name, req.Contract, herr)
		}
		all += string(p.Input)
	}
	b, err := os.ReadFile("host/v3/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"where", "evidence"} {
		if !strings.Contains(all, `"`+field+`"`) || !strings.Contains(string(b), "## "+field) {
			t.Errorf("no pair or no section for %s", field)
		}
	}
}
