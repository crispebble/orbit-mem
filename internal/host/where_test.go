package host_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// serverEnv is a Service assembled like a server's: it may read no file and resolve no folder of the caller.
func serverEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.svc = host.New(host.Setup{DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }})
	t.Cleanup(e.svc.Wait)
	return e
}

func remoteAt(dir string) map[string]any {
	return map[string]any{"key": "github.com/acme/app", "kind": "remote", "dir": dir, "home": "/home/ha", "git": true}
}

func with(fields map[string]any, more ...map[string]any) map[string]any {
	out := map[string]any{"contract": 3}
	for _, m := range append([]map[string]any{fields}, more...) {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// tool runs a memory tool from a folder and gives its result.
func tool[T any](t *testing.T, a fakeAdapter, fields map[string]any, name string, args map[string]any) (T, *host.Error) {
	t.Helper()
	b, _ := json.Marshal(args)
	out, err := a.do(host.OpCall, with(fields, map[string]any{"name": name, "args": json.RawMessage(b)}))
	if err != nil {
		var none T
		return none, err
	}
	return out.(host.CallOut).Result.(T), nil
}

func portFact(applies string) map[string]any {
	return map[string]any{"kind": "fact", "title": "개발 서버 포트는 8123", "body": "개발 서버는 8123 포트를 쓴다", "appliesTo": applies,
		"source": map[string]any{"kind": "quote", "excerpt": "개발 서버 포트는 8123"}}
}

const portAsk = "개발 서버 포트가 뭐였지?"

// 서버는 cwd를 자기 디스크의 폴더로 추측하지 않는다: where가 없으면 사용법 오류다. 폴더가 없는 요청은 된다.
func TestWhere_서버에서_cwd만_주면_빠진_칸_오류다(t *testing.T) {
	e := serverEnv(t)
	e.store()
	a := e.adapter("s-1")
	for _, op := range []string{host.OpContext, host.OpRecall, host.OpToolContext, host.OpCall, host.OpSessionEnd} {
		for _, contract := range []int{1, 2, 3} {
			f := map[string]any{"contract": contract, "name": "memory_find", "prompt": portAsk, "tool": "Bash"}
			if contract < 3 {
				f["where"] = remoteAt("/home/ha/app") // 계약 1·2에는 없는 칸이다
			}
			_, err := a.do(op, f)
			if err == nil || err.Code != host.CodeUsage || err.Detail.Reason != host.DetailMissing || err.Detail.Args[0] != "where" {
				t.Errorf("%s 계약 %d: %+v", op, contract, err)
			}
		}
	}
	if _, err := a.do(host.OpContext, map[string]any{"contract": 3, "cwd": ""}); err != nil {
		t.Errorf("폴더가 없는 세션: %v", err)
	}
}

// 두 컴퓨터가 같은 저장소를 다른 폴더에 받아도 원격 키가 같으면 기억을 함께 본다. 다른 저장소에서는 보이지 않는다.
func TestWhere_원격_키가_같으면_다른_컴퓨터에서도_회상된다(t *testing.T) {
	e := serverEnv(t)
	saved, err := tool[mcpserver.SaveOut](t, e.adapter("mac"), map[string]any{"where": remoteAt("/home/ha/app/web")}, "memory_save", portFact("repo"))
	if err != nil || saved.Memory.AppliesTo != "repo:github.com/acme/app" {
		t.Fatalf("%+v %v", saved.Memory, err)
	}
	win := remoteAt(`C:\src\app`)
	win["home"], win["foldCase"] = `C:\Users\ha`, true
	other := remoteAt("/home/ha/api")
	other["key"] = "github.com/acme/api"
	for name, c := range map[string]struct {
		where map[string]any
		want  bool
	}{"같은 저장소": {win, true}, "다른 저장소": {other, false}} {
		out, err := e.adapter("다른 "+name).do(host.OpRecall, with(map[string]any{"where": c.where, "prompt": portAsk}))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.(host.Recall).Text, "8123"); got != c.want {
			t.Errorf("%s: 회상 %v\n%s", name, got, out.(host.Recall).Text)
		}
	}
}

// 폴더 키는 그 폴더와 그 아래에서 보이고, 대소문자는 부른 쪽 컴퓨터의 규칙으로 견준다.
func TestWhere_폴더_키는_아래_폴더에서_보이고_대소문자는_그_컴퓨터를_따른다(t *testing.T) {
	e := serverEnv(t)
	at := func(key string, fold bool) map[string]any {
		return map[string]any{"where": map[string]any{"key": key, "kind": "folder", "home": "/Users/ha", "foldCase": fold}}
	}
	if _, err := tool[mcpserver.SaveOut](t, e.adapter("a"), at("/Users/ha/Notes", true), "memory_save", portFact("repo")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key  string
		fold bool
		want int
	}{{"/Users/ha/Notes/sub", false, 1}, {"/Users/ha/notes/sub", true, 1}, {"/Users/ha/notes/sub", false, 0}, {"/Users/ha", true, 0}} {
		out, err := tool[mcpserver.FindOut](t, e.adapter("b"), at(c.key, c.fold), "memory_find", map[string]any{"query": "포트"})
		if err != nil || len(out.Items) != c.want {
			t.Errorf("%+v: %d건 %v", c, len(out.Items), err)
		}
	}
}

// 기기가 정한 제품이 받는 쪽의 제품 지도보다 먼저다. 빈 목록은 제품이 없다는 뜻이고, 칸이 없으면 지도로 정한다.
func TestWhere_기기가_정한_제품을_쓴다(t *testing.T) {
	e := serverEnv(t)
	e.cfg.Products = place.Map{"map": {Match: []string{"github.com/acme/app"}}}
	acme := []any{map[string]any{"name": "acme", "names": []string{"에크미"}}}
	for name, c := range map[string]struct {
		products any
		want     string
	}{"기기의 제품": {acme, "product:acme"}, "제품 없음": {[]any{}, "product:?"}, "칸 없음": {nil, "product:map"}} {
		w := remoteAt("/home/ha/app")
		if c.products != nil {
			w["products"] = c.products
		}
		out, err := tool[mcpserver.SaveOut](t, e.adapter(name), map[string]any{"where": w}, "memory_save", portFact("product"))
		if err != nil || out.Memory.AppliesTo != c.want {
			t.Errorf("%s: %q %v", name, out.Memory.AppliesTo, err)
		}
		for _, warn := range out.Warnings { // 기기의 지도는 여기 없으므로 없는 제품이라고 경고하지 않는다
			if strings.Contains(warn, "제품 지도(config products)에 없어") {
				t.Errorf("%s: %s", name, warn)
			}
		}
	}
}

// 파일을 읽지 못하는 서버는 기기가 읽어 본 결과를 출처에 남긴다. 직접 읽을 수 있는 쪽은 그 말을 쓰지 않는다.
func TestEvidence_서버는_기기의_근거를_쓰고_로컬은_직접_본다(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	for name, c := range map[string]struct {
		e    *env
		want bool
	}{"서버": {serverEnv(t), true}, "로컬": {newEnv(t), false}} {
		s := c.e.store()
		a := c.e.adapter("s-1")
		save := func(kind, title string, evidence map[string]any) memory.Memory {
			t.Helper()
			in := portFact("repo")
			in["title"], in["source"] = title, map[string]any{"kind": kind, "ref": "/none/app/Makefile", "excerpt": "PORT=8123 으로 띄운다"}
			out, err := tool[mcpserver.SaveOut](t, a, map[string]any{"where": remoteAt("/none/app"), "evidence": evidence}, "memory_save", in)
			if err != nil {
				t.Fatal(err)
			}
			m, gerr := s.Get(out.Memory.ID)
			if gerr != nil || len(m.Sources) != 1 {
				t.Fatalf("%v %+v", gerr, m.Sources)
			}
			return m
		}
		if m := save("verification", "포트 확인", map[string]any{"rechecked": true}); recheckedOf(t, s, m.ID) != c.want {
			t.Errorf("%s: 재확인 %v", name, !c.want)
		}
		if m := save("file", "포트 파일", map[string]any{"hash": hash}); (m.Sources[0].Hash == hash) != c.want {
			t.Errorf("%s: 해시 %q", name, m.Sources[0].Hash)
		}
	}
}

// 근거는 멱등 비교에 들지 않는다: 파일이 바뀐 뒤 다시 보낸 같은 저장은 같은 저장이다.
func TestEvidence_멱등_비교에_들지_않는다(t *testing.T) {
	e := serverEnv(t)
	a := e.adapter("s-1")
	in := portFact("repo")
	in["source"] = map[string]any{"kind": "file", "ref": "/none/app/Makefile"}
	var ids []string
	for _, h := range []string{"ab", "cd"} {
		out, err := tool[mcpserver.SaveOut](t, a, map[string]any{"where": remoteAt("/none/app"), "idempotencyKey": "k-1",
			"evidence": map[string]any{"hash": strings.Repeat(h, 32)}}, "memory_save", in)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, out.Memory.ID)
	}
	if ids[0] != ids[1] {
		t.Fatalf("두 번 저장됐다: %v", ids)
	}
}

// 서버는 도구 인자로 온 폴더 경로도 풀지 않는다.
func TestWhere_서버는_도구_인자의_폴더_경로를_거절한다(t *testing.T) {
	e := serverEnv(t)
	e.store()
	a := e.adapter("s-1")
	at := map[string]any{"where": remoteAt("/home/ha/app")}
	in := portFact("repo")
	in["project"] = t.TempDir()
	if _, err := tool[mcpserver.SaveOut](t, a, at, "memory_save", in); err == nil || err.Code != host.CodeTool {
		t.Errorf("memory_save: %v", err)
	}
	if _, err := tool[any](t, a, at, "activity_find", map[string]any{"project": t.TempDir()}); err == nil || err.Code != host.CodeTool {
		t.Errorf("activity_find: %v", err)
	}
}

func TestWhere_틀린_값은_사용법_오류다(t *testing.T) {
	e := serverEnv(t)
	a := e.adapter("s-1")
	for name, w := range map[string]any{
		"글":            "github.com/acme/app",
		"키 없음":         map[string]any{"kind": "remote"},
		"종류 없음":        map[string]any{"key": "github.com/acme/app"},
		"모르는 종류":       map[string]any{"key": "github.com/acme/app", "kind": "svn"},
		"원격 자리에 폴더":    map[string]any{"key": "/srv/app", "kind": "remote"},
		"폴더 자리에 원격":    map[string]any{"key": "github.com/acme/app", "kind": "folder"},
		"물결표 폴더":       map[string]any{"key": "~/app", "kind": "folder"},
		"남의 기기 폴더":     map[string]any{"key": "@dev-2/home/ha/app", "kind": "remote"},
		"제어 글자":        map[string]any{"key": "github.com/acme/app\nx", "kind": "remote"},
		"상대 경로인 세션 폴더": map[string]any{"key": "github.com/acme/app", "kind": "remote", "dir": "app"},
		"틀린 제품 이름":     map[string]any{"key": "github.com/acme/app", "kind": "remote", "products": []any{map[string]any{"name": "Acme App"}}},
	} {
		if _, err := a.do(host.OpContext, map[string]any{"contract": 3, "where": w}); err == nil || err.Code != host.CodeUsage {
			t.Errorf("%s: %+v", name, err)
		}
	}
}
