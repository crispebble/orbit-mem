package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func (w *web) lower(u User, d Device) {
	w.t.Helper()
	if err := w.accounts.SetAccess(u.ID, d.ID, AccessRead); err != nil {
		w.t.Fatal(err)
	}
}

// identity is who holds token now.
func (w *web) identity(token string) Identity {
	w.t.Helper()
	id, err := w.accounts.Authenticate(token)
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

// takesNoToken says whether a route of need n looks at no token: web_test.go asks the pages, and oauth_test.go the paths of the
// authorization server. A new need is not among them, so its routes are asked with the
// tokens of the devices until it is put here on purpose.
func takesNoToken(n need) bool {
	return n == needPublic || n == needPage || n == needWeb || n == needMemory || n == needOAuth || n == needAlways || n == needAsset || n == needSetup
}

// rowsOf is every row of every table, by "table rowid-or-place", but those skip takes away.
func rowsOf(t *testing.T, db *sql.DB, skip func(table string, row map[string]any) bool) map[string]string {
	t.Helper()
	var tables []string
	names, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	names.Close()
	out := map[string]string{}
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		cols, _ := rows.Columns()
		for n := 0; rows.Next(); n++ {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{}
			for i, c := range cols {
				row[c] = vals[i]
			}
			if skip == nil || !skip(table, row) {
				out[fmt.Sprintf("%s %d", table, n)] = fmt.Sprint(vals)
			}
		}
		rows.Close()
	}
	return out
}

func sameRows(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s: %s가 바뀌었다\n앞 %s\n뒤 %s", what, k, v, after[k])
		}
	}
	for k, v := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("%s: %s가 늘었다: %s", what, k, v)
		}
	}
}

// memories and accountRows are what a read-only connection must not change. The events a find and a read leave, and
// the time the caller's own connection was last used, are not of it.
func (w *web) memories(u User) map[string]string {
	w.t.Helper()
	out := w.memoryRows(u)
	for _, table := range []string{"memories", "memory_versions", "sources", "memory_links", "ledger"} {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(out)), func(k string) bool { return strings.HasPrefix(k, table+" ") }) {
			w.t.Fatalf("견줄 %s 줄이 없다", table)
		}
	}
	return out
}

// spaceFile is the DB of the memories of u.
func (w *web) spaceFile(u User) string {
	return filepath.Join(w.server.spaces.dir, "spaces", u.Space, "memory.db")
}

func (w *web) memoryRows(u User) map[string]string {
	w.t.Helper()
	db := openDB(w.t, w.spaceFile(u))
	defer db.Close()
	return rowsOf(w.t, db, func(table string, _ map[string]any) bool { return table == "events" })
}

func (w *web) accountRows(own string) map[string]string {
	w.t.Helper()
	return rowsOf(w.t, w.accounts.db, func(table string, row map[string]any) bool { return table == "devices" && row["id"] == own })
}

type attempt struct {
	path string
	body any
}

// callBody is a tool call of contract 3, as a device sends it for a person.
func callBody(t *testing.T, name string, args map[string]any) toolCall {
	t.Helper()
	req, err := json.Marshal(map[string]any{"contract": 3, "host": "claude", "session": "s-1", "name": name, "args": args,
		"cwd": "/home/ha/app", "where": map[string]any{"key": "github.com/acme/app", "kind": "remote", "dir": "/home/ha/app", "home": "/home/ha", "git": true}})
	if err != nil {
		t.Fatal(err)
	}
	return toolCall{Request: req, Person: true}
}

// lateBody is callBody as a late write, made and sent at once.
func lateBody(t *testing.T, name string, args map[string]any) cloudapi.WriteIn {
	t.Helper()
	return cloudapi.WriteIn{Request: callBody(t, name, args).Request, Person: true, Op: memory.NewID("l-"), Memory: memory.NewID("m-"), MadeAt: 1, SentAt: 1}
}

// learnBody is a cleanup report that adds one fact.
func learnBody(title string) cloudapi.LearnIn {
	return cloudapi.LearnIn{LearnSending: memory.LearnSending{Run: learnRun, Changes: 1, Items: []memory.LearnSendItem{
		{Item: learnedFact("세션", title, "본문"), Memory: memory.NewID("m-")}}}, Op: memory.NewID("l-"), MadeAt: 1, SentAt: 1}
}

// toolArgs are arguments with which each tool does its work on id and ledger.
func toolArgs(id, ledger string) map[string]map[string]any {
	quote := map[string]any{"kind": "quote", "excerpt": "그렇게"}
	return map[string]map[string]any{
		"memory_find":   {"query": "배포 규칙", "state": "all", "scope": "all"},
		"memory_get":    {"ids": []string{id}},
		"memory_save":   {"kind": "rule", "title": "새 규칙", "body": "새 규칙.", "topic": "새 주제", "appliesTo": "user", "source": quote},
		"memory_update": {"id": id, "body": "바뀐 글", "source": quote},
		"memory_revert": {"change": ledger},
	}
}

// 늘 지켜야 할 것: 읽기 전용 연결이 보낸 요청은 어떤 길로 와도 기억과 계정을 바꾸지 않는다. 길 표와 도구 표를 돌며 확인하고,
// 같은 요청을 쓰기 연결로 보내 요청 자체는 되는 것임을 보인다. 새 길이나 도구를 더하면 여기에 요청을 적어야 통과한다.
func TestAccess_읽기_연결은_어떤_길로도_기억과_계정을_바꾸지_않는다(t *testing.T) {
	w := newPublicWeb(t)
	writer, u, _ := w.deviceOf("하영")
	reader, _, rd := w.deviceOf("하영")
	spare, _, sd := w.deviceOf("하영")
	id, _ := w.save(writer, "배포 규칙", "배포")
	other, ch := w.save(writer, "이을 기억", "이을 것")
	gone, _ := w.save(writer, "지울 기억", "지울 것")
	var ledger string
	for _, it := range ch.Items {
		if it.Kind == memory.ChangedLedger {
			ledger = it.ID
		}
	}
	link := func(title, to string) cloudapi.ImportIn {
		return cloudapi.ImportIn{Memories: []memory.Memory{{ID: memory.NewID("m-"), Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent,
			Title: title, Body: "본문", Version: 1, CreatedAt: 1, UpdatedAt: 1}},
			Links: []cloudapi.ImportLink{{From: id, To: to, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser}}}
	}
	if st, code := w.do("POST", cloudapi.PathImport, writer, link("올린 기억", other), nil); st != 200 { // memory_links에 견줄 줄을 만든다
		t.Fatal(st, code)
	}
	w.lower(u, rd)
	attempts := map[string][]attempt{
		"GET " + cloudapi.PathChanges:              {{cloudapi.PathChanges, nil}},
		"POST " + cloudapi.PathForget:              {{cloudapi.PathForget, cloudapi.ForgetIn{IDs: []string{gone}}}},
		"POST " + cloudapi.PathImport:              {{cloudapi.PathImport, link("또 올린 기억", gone)}},
		"GET " + cloudapi.PathDevices:              {{cloudapi.PathDevices, nil}},
		"GET " + cloudapi.PathRoom:                 {{cloudapi.PathRoom, nil}},
		"DELETE " + cloudapi.PathDevices + "/{id}": {{cloudapi.PathDevices + "/" + sd.ID, nil}},
		"PUT " + cloudapi.PathProducts:             {{cloudapi.PathProducts, cloudapi.ProductsIn{Pairs: []cloudapi.ProductPair{{Key: "github.com/acme/app", Product: "app"}}}}},
		"POST " + cloudapi.PathCodes:               {{cloudapi.PathCodes, nil}, {cloudapi.PathCodes, cloudapi.CodeIn{Access: "read"}}},
		"POST " + cloudapi.PathCall:                {{cloudapi.PathCall, callBody(t, "memory_save", toolArgs("", "")["memory_save"])}},
		"POST " + cloudapi.PathWrite:               {{cloudapi.PathWrite, lateBody(t, "memory_save", toolArgs("", "")["memory_save"])}},
		"POST " + cloudapi.PathLearn:               {{cloudapi.PathLearn, learnBody("정리의 사실")}},
		"POST " + pathMCP:                          {{pathMCP, rpc("tools/call", map[string]any{"name": "memory_save", "arguments": toolArgs("", "")["memory_save"]})}},
	}
	args := toolArgs(id, ledger)
	// all sends every request with token: status gives the code each of them must have.
	all := func(who, token string, status func(needsWrite bool) int) {
		w.clock.t = w.clock.t.Add(2 * time.Minute) // 마지막 사용을 적는 때와 분당 횟수를 넘긴다
		for _, rt := range w.server.routes() {
			list, known := attempts[rt.pattern]
			if takesNoToken(rt.need) {
				continue
			}
			if !known {
				t.Errorf("길 %q의 요청이 이 시험에 없다", rt.pattern)
				continue
			}
			method, _, _ := strings.Cut(rt.pattern, " ")
			for _, a := range list {
				st, code := w.do(method, a.path, token, a.body, nil)
				want := status(rt.need != needRead)
				if rt.need == needApp { // 앱의 길은 기기의 토큰을 권한과 상관없이 받지 않는다
					want = 401
				}
				if a.path == cloudapi.PathCall && want == 200 { // 올리라는 거절만 답한다
					want = 422
				}
				if st != want || st == 403 && code != cloudapi.CodeReadOnly {
					t.Errorf("%s %s: %d %s, 바라는 것 %d", who, rt.pattern, st, code, want)
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(toolNeeds)) {
			in, known := args[name]
			if !known {
				t.Errorf("도구 %s의 인자가 이 시험에 없다", name)
				continue
			}
			var out cloudapi.CallOut
			st, code := w.tool(token, callBody(t, name, in), &out)
			if want := status(toolNeeds[name] != AccessRead); st != want || st == 403 && code != cloudapi.CodeReadOnly || out.Error != nil {
				t.Errorf("%s %s: %d %s %+v, 바라는 것 %d", who, name, st, code, out.Error, want)
			}
		}
	}
	memories, accounts := w.memories(u), w.accountRows(rd.ID)
	all("읽기 연결", reader, func(needsWrite bool) int {
		if needsWrite {
			return 403
		}
		return 200
	})
	for _, path := range []string{"/d-없음", "/" + u.ID} { // 남의 것인지 없는 것인지도 알리지 않는다
		if st, _ := w.do("DELETE", cloudapi.PathDevices+path, reader, nil, nil); st != 403 {
			t.Errorf("없는 연결 끊기: %d", st)
		}
	}
	w.server.Wait()
	sameRows(t, "기억", memories, w.memories(u))
	sameRows(t, "계정", accounts, w.accountRows(rd.ID))
	if ds, err := w.accounts.Devices(u.ID); err != nil || slices.ContainsFunc(ds, func(d Device) bool { return d.RevokedAt != 0 || d.ID == rd.ID && d.Access != AccessRead }) {
		t.Errorf("연결 %+v %v", ds, err)
	}
	// 자기 연결만 끊는다: 바뀌는 것은 자기 줄과 그것을 적은 기록 한 줄이다
	if st, code := w.do("DELETE", cloudapi.PathDevices+"/"+rd.ID, reader, nil, nil); st != 200 {
		t.Errorf("자기 연결 끊기: %d %s", st, code)
	}
	after := w.accountRows(rd.ID)
	if len(after) != len(accounts)+1 {
		t.Errorf("자기 연결을 끊고 늘어난 줄: %d → %d", len(accounts), len(after))
	}
	maps.DeleteFunc(after, func(k, _ string) bool { _, ok := accounts[k]; return !ok && strings.HasPrefix(k, "audit ") })
	sameRows(t, "자기 연결 끊기", accounts, after)
	if st, _ := w.do("GET", cloudapi.PathChanges, reader, nil, nil); st != 401 {
		t.Errorf("끊은 뒤: %d", st)
	}
	all("쓰기 연결", writer, func(bool) int { return 200 })
	if st, _ := w.do("GET", cloudapi.PathChanges, spare, nil, nil); st != 401 {
		t.Error("쓰기 연결의 끊기가 듣지 않았다: 이 시험의 요청이 틀렸다")
	}
}

func TestRoutes_필요한_권한을_적지_않은_길은_서버를_만들지_못하게_한다(t *testing.T) {
	made := func(rt route) (ok bool) {
		defer func() { ok = recover() == nil }()
		(&Server{}).newMux([]route{rt})
		return
	}
	h := func(http.ResponseWriter, *http.Request, Identity) {}
	if made(route{pattern: "GET /v1/new", handle: h}) {
		t.Error("권한을 적지 않은 길이 더해졌다")
	}
	if made(route{pattern: "GET /v1/new", need: needOAuth + 1, handle: h}) {
		t.Error("모르는 권한의 길이 더해졌다")
	}
	if !made(route{pattern: "GET /v1/new", need: needRead, handle: h}) {
		t.Error("권한을 적은 길이 거절됐다")
	}
}

// 길의 확인은 처리하는 쪽의 확인과 따로 선다: 처리하는 쪽이 아무것도 보지 않아도 닿지 못한다.
func TestRoutes_권한이_모자란_연결은_처리에_닿지_않는다(t *testing.T) {
	w := newWeb(t)
	writer, u, wd := w.deviceOf("하영")
	reader, _, rd := w.deviceOf("하영")
	w.lower(u, rd)
	reached := false
	h := func(http.ResponseWriter, *http.Request, Identity) { reached = true }
	mux := w.server.newMux([]route{{"GET /read", needRead, h}, {"GET /write", needWrite, h}, {"GET /self/{id}", needSelf, h}})
	for _, c := range []struct {
		path, token string
		want        bool
	}{
		{"/read", reader, true}, {"/write", reader, false}, {"/self/" + rd.ID, reader, true}, {"/self/" + wd.ID, reader, false},
		{"/read", writer, true}, {"/write", writer, true}, {"/self/" + rd.ID, writer, true},
		{"/read", "", false}, {"/self/", "", false},
	} {
		reached = false
		r := httptest.NewRequest("GET", c.path, nil)
		r.Header.Set("Authorization", "Bearer "+c.token)
		mux.ServeHTTP(httptest.NewRecorder(), r)
		if reached != c.want {
			t.Errorf("%s(쓰기 %v): 닿음 %v", c.path, c.token == writer, reached)
		}
	}
}

// 여는 길을 넓히는 것은 실수로 하지 않는다: 토큰 없이 여는 길과 읽기 연결에 여는 길, 읽는 도구를 여기에 한 번 더 적는다.
func TestRoutes_넓게_여는_길과_읽는_도구는_이것뿐이다(t *testing.T) {
	open := map[need][]string{
		needPublic: {"POST " + cloudapi.PathConnect},
		needRead:   {"GET " + cloudapi.PathChanges, "GET " + cloudapi.PathRoom, "POST " + cloudapi.PathCall},
		needSelf:   {"DELETE " + cloudapi.PathDevices + "/{id}"},
		// 브라우저의 화면: 공개 주소가 있을 때만 있다. needPage는 로그인 없이 연다.
		needPage: {"GET /login", "GET /oauth/authorize", "GET /password", "GET /signup", "GET /{$}", "POST /login", "POST /logout",
			"POST /oauth/authorize", "POST /password", "POST /signup"},
		// 사용자와 설정의 길은 관리자가 아니면 404다(web_admin.go의 adminOnly)
		needWeb: {"GET /account", "GET /connections", "GET /connections/{id}/access", "GET /connections/{id}/revoke",
			"GET /settings", "GET /users", "GET /users/deny-all", "GET /users/new", "GET /users/{id}", "GET /users/{id}/deny",
			"GET /users/{id}/link", "GET /users/{id}/stop", "POST /account", "POST /connections/{id}/access",
			"POST /connections/{id}/revoke", "POST /settings", "POST /users/deny-all", "POST /users/new", "POST /users/{id}/approve",
			"POST /users/{id}/deny", "POST /users/{id}/link", "POST /users/{id}/resume", "POST /users/{id}/stop"},
		// 기억의 화면: 웹 로그인이 있어야 하고, 처리하는 쪽은 readOwn과 writeOwn으로만 기억을 연다
		needMemory: {"GET /changes", "GET /changes/{change}/{id}", "GET /graph", "GET /graph.json", "GET /memories", "GET /memories/{id}",
			"POST /changes/{change}/redo", "POST /changes/{change}/undo", "POST /graph/find", "POST /memories", "POST /memories/{id}/restore",
			"POST /memories/{id}/split"},
		// 상태와 상관없이 여는 길(gate.go): 살아 있는지, 화면의 꾸밈, 첫 설정. 다른 길은 사용 중일 때만 연다
		needAlways: {"GET " + cloudapi.PathHealth},
		needAsset:  {"GET /app.js", "GET /graph.js", "GET /memory.css", "GET /style.css"},
		needSetup:  {"GET /setup", "POST /setup"},
		// 앱과 컴퓨터의 프로그램이 부르는 길: 공개 주소가 있을 때만 있다. 다른 사이트 검사를 지나지 않는다
		needOAuth: {"GET /.well-known/oauth-authorization-server", "GET /.well-known/oauth-protected-resource", "GET /.well-known/oauth-protected-resource/mcp",
			"POST /oauth/revoke", "POST /oauth/token"},
		needApp: {"POST /mcp"},
	}
	got := map[need][]string{}
	for _, rt := range (&Server{}).routes() {
		if rt.need != needWrite {
			got[rt.need] = append(got[rt.need], rt.pattern)
		}
	}
	for n := range got {
		slices.Sort(got[n])
	}
	if !maps.EqualFunc(got, open, slices.Equal) {
		t.Errorf("길 %v, 바라는 것 %v", got, open)
	}
	var reads []string
	for name, a := range toolNeeds {
		if a != AccessWrite {
			reads = append(reads, name)
		}
	}
	slices.Sort(reads)
	if !slices.Equal(reads, []string{"memory_find", "memory_get"}) {
		t.Errorf("읽는 도구 %v", reads)
	}
}

// 공간을 여는 정한 길(spaces.go의 머리말) 밖에서 기억 DB를 열면 권한 확인을 지나지 않는다. 웹의 통로는
// writeOwn만 적는다. 쓰는 이(Who)를 만드는 것은 TestSource_웹에서_쓰는_이는…이 본다.
func TestSource_다른_파일은_정한_길로만_공간을_열고_계정을_바꾼다(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	inside := map[string][]string{ // 부를 수 있는 파일
		"with": {"spaces.go"}, "service": {"spaces.go"}, "openReady": {"spaces.go"}, "maintain": {"spaces.go", "upkeep.go"}, "look": {"spaces.go"},
		"memory.WebConnection": {"spaces.go"}, "memory.ChannelWeb": {"spaces.go"},
		"memory.Open": {"spaces.go"}, "memory.OpenRead": {"spaces.go"}, "memory.OpenReadOnly": {"spaces.go"}, "host.New": {"spaces.go"},
	}
	// 계정 id만 받는 메서드는 연결의 권한을 보지 않는다. 요청을 처리하는 파일은 Identity를 받는 CodeFrom과 RevokeFrom을 쓴다.
	// 웹 화면은 로그인의 토큰을 받는 ChangeAccess와 EndConnection을 쓴다. 새 파일도 처음부터 막힌다.
	for _, unchecked := range []string{"NewCode", "NewAccessCode", "Revoke", "SetAccess", "SetDisabled", "AddUser", "NewPasswordCode", "SaveSettings", "SetAdmin", "DeleteUser"} {
		if _, ok := reflect.TypeFor[*Accounts]().MethodByName(unchecked); !ok {
			t.Errorf("Accounts.%s가 없다: 이 시험이 보는 이름이 낡았다", unchecked)
		}
		inside[unchecked] = []string{"accounts.go"}
	}
	// server.db를 바로 고치는 길도 막는다. logins.go는 요청을 처리하지 않고, 사람을 비밀번호나 코드로 스스로 확인하는 곳이다:
	// 실패와 웹 로그인을 적는 데 inTx를, 쓰기 잠금 없이 읽는 데 db를 쓴다.
	// grants.go도 요청을 처리하지 않는다: 허락의 로그인, 코드, 토큰을 스스로 확인하고 그 트랜잭션 안에서 연결을 만들고 끊는다.
	inside["db"], inside["inTx"], inside["makeCode"] = []string{"accounts.go", "logins.go", "upkeep.go", "grants.go", "admin.go", "settings.go", "signup.go", "products.go"}, []string{"accounts.go", "logins.go", "grants.go", "admin.go", "settings.go", "signup.go", "products.go"}, []string{"accounts.go"}
	inside["TakeConsent"], inside["Allow"], inside["Redeem"] = []string{"grants.go"}, []string{"oauth.go"}, []string{"oauth.go"}
	inside["revokeAll"] = []string{"logins.go"} // SetPassword가 코드를 확인한 트랜잭션 안에서만
	inside["setAccess"], inside["changeAccess"], inside["checkPassword"] = []string{"accounts.go", "logins.go"}, []string{"logins.go"}, []string{"logins.go", "admin.go"}
	// 상태를 바꾸고 계정을 지우는 안쪽 함수와 첫 관리자를 만드는 메서드. 앞의 둘은 부르는 쪽이 권한을 본 뒤에만 부른다.
	inside["setState"], inside["dropUser"] = []string{"accounts.go", "admin.go", "upkeep.go"}, []string{"accounts.go", "admin.go", "upkeep.go"}
	inside["FirstAdmin"], inside["SignUp"] = []string{"web_setup.go"}, []string{"web_signup.go"}
	// 관리자가 웹에서 하는 일은 그 화면에서만 부른다. Applicants와 Users는 부른 사람을 확인하지 않는다: 다른 계정의 글과 이름을 준다.
	for _, adminOnly := range []string{"Approve", "Deny", "Invite", "LinkFor", "ChangeSettings"} {
		inside[adminOnly] = []string{"web_admin.go"}
	}
	inside["Applicants"], inside["Users"] = []string{"web_admin.go"}, []string{"http.go", "upkeep.go", "web_admin.go"}
	seen := map[string]bool{}
	for name, f := range pkgs["server"].Files {
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			called := sel.Sel.Name
			if x, ok := sel.X.(*ast.Ident); ok && (x.Name == "memory" || x.Name == "host") {
				called = x.Name + "." + called
			}
			if files, ok := inside[called]; ok {
				seen[called] = true
				if !slices.Contains(files, name) {
					t.Errorf("%s: %s는 %v에서만 부른다", fset.Position(sel.Pos()), called, files)
				}
			}
			return true
		})
	}
	if !seen["maintain"] || !seen["with"] || !seen["look"] || !seen["memory.WebConnection"] || !seen["memory.OpenReadOnly"] || !seen["db"] || !seen["inTx"] || !seen["makeCode"] || !seen["setState"] || !seen["dropUser"] {
		t.Errorf("찾은 부르기 %v: 이 시험이 보는 이름이 낡았다", seen)
	}
}

// 웹의 쓰기는 되돌리기, 되살리기, 두 글 고르기뿐이다(web_undo.go). 서버가 부르는 저장소의 메서드는 모두 여기에 적는다: 읽는 것이거나,
// 정한 파일에서만 부르는 쓰기다. 형을 보고 고른다: 부르지 않고 값으로 넘기는 것과, 인터페이스를 거친 쓰기의 이름도 본다.
func TestSource_웹의_길은_정한_저장소_쓰기만_부른다(t *testing.T) {
	writes := map[string][]string{
		"RevertChanges": {"web_undo.go"}, "RestoreSeen": {"web_undo.go"}, "ChooseSplit": {"web_undo.go"},
		// 기기의 토큰을 받는 길
		"Forget": {"http.go"}, "SetPin": {"import.go"}, "Link": {"import.go"}, "ImportWith": {"import.go"}, "ApplyLearn": {"learn.go"},
		// 하루 손질과 백업(사람의 글을 바꾸는 길이 아니다)
		"Tidy": {"upkeep.go"}, "ClaimDay": {"upkeep.go"}, "DailyBackup": {"upkeep.go"}, "RestoreCopy": {"upkeep.go"},
		"EraseLeft": {"upkeep.go"}, "PruneToolRecords": {"upkeep.go"},
	}
	reads := []string{"Changes", "Clock", "Close", "Core", "Count", "CurrentCount", "Exists", "Find", "Get", "History", "IsForgotten",
		"LateAt", "LearnAt", "LedgerAbout", "LedgerChanges", "LedgerHeads", "LedgerLinking", "LedgerReplacedBy", "Links", "List", "OpenSplits", "OutsideVersions", "OutsideVersionsIn", "Used", "Viewer"}
	store, who := reflect.TypeFor[*memory.Store](), reflect.TypeFor[memory.Who]()
	takesWho := func(m reflect.Method) bool {
		for i := range m.Type.NumIn() {
			in := m.Type.In(i)
			if in == who {
				return true
			}
			if in.Kind() == reflect.Struct {
				for j := range in.NumField() {
					if in.Field(j).Type == who {
						return true
					}
				}
			}
		}
		return false
	}
	// 이 시험이 쓰는 이를 알아보는지: 직접 받는 것과 칸에 싣는 것.
	for name, want := range map[string]bool{"RevertChange": true, "Unpin": true, "Unlink": true, "UpdateWith": true, "SaveWith": true,
		"Decide": true, "Forget": true, "LedgerHeads": false} {
		if m, ok := store.MethodByName(name); !ok || takesWho(m) != want {
			t.Errorf("memory.Store.%s: 있는가 %v, 쓰는 이를 받는가가 %v여야 한다", name, ok, want)
		}
	}
	for _, name := range reads {
		if m, ok := store.MethodByName(name); !ok || takesWho(m) {
			t.Errorf("읽는 것의 memory.Store.%s: 없거나 쓰는 이를 받는다", name)
		}
	}
	seen := map[string]bool{}
	for _, use := range storeUses(t, writes) {
		seen[use.name] = true
		if files, write := writes[use.name]; write {
			if !slices.Contains(files, use.file) {
				t.Errorf("%s: %s는 %v에서만 부른다", use.at, use.name, files)
			}
		} else if !slices.Contains(reads, use.name) {
			t.Errorf("%s: 저장소의 %s는 적어 두지 않은 메서드다", use.at, use.name)
		}
	}
	for _, name := range append(slices.Collect(maps.Keys(writes)), reads...) {
		if !seen[name] {
			t.Errorf("%s를 부르는 곳이 없다: 이 시험이 보는 이름이 낡았다", name)
		}
	}
}

// storeUse is a method of *memory.Store that a file of this package names.
type storeUse struct{ name, file, at string }

// storeUses type checks this package and gives every use of a method of *memory.Store, and every method of an interface
// whose name is one of writes.
func storeUses(t *testing.T, writes map[string][]string) (out []storeUse) {
	testtier.Heavy(t, "go list")
	t.Helper()
	list, err := exec.Command("go", "list", "-export", "-deps", "-f", "{{.ImportPath}}={{.Export}}", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]string{}
	for _, line := range strings.Fields(string(list)) {
		path, file, _ := strings.Cut(line, "=")
		exports[path] = file
	}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	files := slices.Collect(maps.Values(pkgs["server"].Files))
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
	config := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })}
	if _, err := config.Check("github.com/crispebble/orbit-mem/internal/server", fset, files, info); err != nil {
		t.Fatal(err)
	}
	for sel, chosen := range info.Selections {
		if chosen.Kind() == types.FieldVal {
			continue
		}
		recv := chosen.Obj().Type().(*types.Signature).Recv().Type()
		_, write := writes[sel.Sel.Name]
		if recv.String() != "*github.com/crispebble/orbit-mem/internal/memory.Store" && !(write && types.IsInterface(recv)) {
			continue
		}
		at := fset.Position(sel.Pos())
		out = append(out, storeUse{sel.Sel.Name, filepath.Base(at.Filename), at.String()})
	}
	return out
}

// whoMade are the places of f that make a memory.Who of their own instead of writing with the one they were given: a writer that
// says no channel is a person at a terminal, who may forget a memory for good. The type may be named only as that of a parameter.
// carriers are the structs of package memory with a field Who: one is made only with that field, since leaving it out makes an
// empty writer too. 이름으로 보는 시험이라, 받은 who의 칸을 고치는 것과 Who를 받지 않는 저장소의 함수(SetState 같은 것)는 잡지 못한다.
func whoMade(f *ast.File, carriers map[string]bool) (out []ast.Node) {
	allowed := map[ast.Expr]bool{}
	named := func(e ast.Expr) string {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "memory" {
				return sel.Sel.Name
			}
		}
		return ""
	}
	ast.Inspect(f, func(n ast.Node) bool { // 겉의 마디를 먼저 지난다
		switch n := n.(type) {
		case *ast.FuncType:
			for _, in := range n.Params.List {
				allowed[in.Type] = named(in.Type) == "Who"
			}
		case *ast.CompositeLit:
			allowed[n.Type] = carriers[named(n.Type)] && slices.ContainsFunc(n.Elts, func(e ast.Expr) bool {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					return false
				}
				key, ok := kv.Key.(*ast.Ident)
				return ok && key.Name == "Who"
			})
		case *ast.SelectorExpr:
			if name := named(n); (name == "Who" || carriers[name]) && !allowed[n] {
				out = append(out, n)
			}
		}
		return true
	})
	return out
}

// whoCarriers are the exported structs of package memory with a field Who.
func whoCarriers(t *testing.T) map[string]bool {
	t.Helper()
	pkgs, err := parser.ParseDir(token.NewFileSet(), "../memory", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, f := range pkgs["memory"].Files {
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if st, ok := spec.Type.(*ast.StructType); ok && spec.Name.IsExported() {
				for _, field := range st.Fields.List {
					if slices.ContainsFunc(field.Names, func(id *ast.Ident) bool { return id.Name == "Who" }) {
						out[spec.Name.Name] = true
					}
				}
			}
			return true
		})
	}
	if !out["ForgetInput"] || !out["SaveInput"] || !out["UpdateInput"] {
		t.Fatalf("Who를 싣는 것 %v: 이 시험이 보는 이름이 낡았다", out)
	}
	return out
}

// 웹에서 쓰는 이는 writeOwn만 만든다. 기기의 이름으로 쓰는 두 파일(http.go, import.go)은 기기의 토큰을 받는 길만 처리한다.
func TestSource_웹에서_쓰는_이는_writeOwn만_만든다(t *testing.T) {
	carriers := whoCarriers(t)
	for code, want := range map[string]bool{
		`func f(st *memory.Store, who memory.Who) error { return st.Revert("l", who) }`:                                      false,
		`var f = func(st *memory.Store, who memory.Who) { st.Forget(memory.ForgetInput{IDs: nil, Who: who}) }`:               false,
		`func f(st *memory.Store, _ memory.Who) { st.Forget(memory.ForgetInput{Who: memory.Who{Actor: memory.ActorUser}}) }`: true,
		`var x = memory.Who{}`:                   true,
		`var x = &memory.Who{}`:                  true,
		`var x = []memory.Who{{Actor: "user"}}`:  true,
		`var x = []*memory.Who{{}}`:              true,
		`var x = map[string]memory.Who{"a": {}}`: true,
		`var x memory.Who`:                       true,
		`var x = new(memory.Who)`:                true,
		`func f() (who memory.Who) { return }`:   true,
		`type w memory.Who`:                      true,
		`type w struct{ memory.Who }`:            true,
		`func f(st *memory.Store) { st.Forget(memory.ForgetInput{IDs: nil}) }`: true,
		`var in memory.ForgetInput`: true,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "web_x.go", "package server\n"+code, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(whoMade(f, carriers)) > 0; got != want {
			t.Errorf("%s: 막음 %v, 바라는 것 %v", code, got, want)
		}
	}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"spaces.go", "http.go", "import.go"} {
		if len(whoMade(pkgs["server"].Files[name], carriers)) == 0 {
			t.Errorf("%s는 이제 Who를 만들지 않는다: 허용한 파일에서 뺀다", name)
		}
		delete(pkgs["server"].Files, name)
	}
	for _, f := range pkgs["server"].Files {
		for _, n := range whoMade(f, carriers) {
			t.Errorf("%s: 쓰는 이를 만든다. writeOwn이 준 who로 쓴다", fset.Position(n.Pos()))
		}
	}
}

func TestSpaces_권한이_모자라거나_모르는_도구는_공간을_열기_전에_거절한다(t *testing.T) {
	w := newWeb(t)
	token, u, d := w.deviceOf("하영")
	w.save(token, "하나", "주제")
	write := w.identity(token)
	w.lower(u, d)
	read := w.identity(token)
	call := func(id Identity, contract int, name string) error {
		_, herr, err := w.server.spaces.call(id, host.Request{Contract: contract, Name: name}, host.Options{})
		if err != nil && herr != nil {
			t.Errorf("%s: 오류가 둘이다", name)
		}
		return err
	}
	nothing := Identity{User: write.User, Space: write.Space, Device: write.Device, Kind: KindDevice}
	odd := nothing
	odd.Access = "admin"
	for _, c := range []struct {
		name string
		got  error
		want error
	}{
		{"읽기 연결의 저장", call(read, 3, "memory_save"), ErrReadOnly},
		{"읽기 연결의 되돌리기", call(read, 3, "memory_revert"), ErrReadOnly},
		{"표에 없는 도구", call(write, 3, "activity_find"), ErrNoTool},
		{"정리 에이전트의 도구", call(write, 3, "memory_learn_report"), ErrNoTool},
		{"도구 이름 없음", call(write, 3, ""), ErrNoTool},
		{"옛 계약", call(write, 2, "memory_find"), ErrNoTool},
		{"권한이 빈 연결의 찾기", call(nothing, 3, "memory_find"), ErrReadOnly},
		{"모르는 권한의 저장", call(odd, 3, "memory_save"), ErrReadOnly},
		{"읽기 연결의 쓰기로 열기", w.server.spaces.write(read, func(*memory.Store) error { t.Error("열렸다"); return nil }), ErrReadOnly},
		{"권한이 빈 연결의 읽기", w.server.spaces.read(nothing, func(*memory.Store) error { t.Error("열렸다"); return nil }), ErrUnauthorized},
	} {
		if !errors.Is(c.got, c.want) {
			t.Errorf("%s: %v, 바라는 것 %v", c.name, c.got, c.want)
		}
	}
	// 지금의 권한을 물을 곳이 없으면 쓰지 않는다
	blind := &spaces{dir: w.server.spaces.dir, services: map[string]*host.Service{}}
	if err := blind.write(write, func(*memory.Store) error { t.Error("열렸다"); return nil }); !errors.Is(err, ErrReadOnly) {
		t.Errorf("권한을 물을 곳이 없는 쓰기: %v", err)
	}
	if _, _, err := blind.call(write, host.Request{Contract: contractVersion, Name: "memory_save"}, host.Options{}); !errors.Is(err, ErrReadOnly) {
		t.Errorf("권한을 물을 곳이 없는 저장: %v", err)
	}
	// 읽기로 연 저장소는 스스로도 쓰지 못한다
	if err := w.server.spaces.read(write, func(st *memory.Store) error {
		_, err := st.DB().Exec(`UPDATE memories SET title='바뀜'`)
		return err
	}); err == nil {
		t.Error("읽기로 연 저장소가 썼다")
	}
}

func TestRunTool_사람이라는_표시는_기기에서만_따른다(t *testing.T) {
	w := newWeb(t)
	token, _, _ := w.deviceOf("하영")
	appToken, _, ad := w.deviceOf("하영")
	if _, err := w.accounts.db.Exec(`UPDATE devices SET kind='app' WHERE id=?`, ad.ID); err != nil {
		t.Fatal(err)
	}
	device, app := w.identity(token), w.identity(appToken)
	actor := func(id Identity, title string) string {
		req, herr := host.Decode(callBody(t, "memory_save", map[string]any{"kind": "fact", "title": title, "body": title, "appliesTo": "user",
			"source": map[string]any{"kind": "quote", "excerpt": title}}).Request)
		if herr != nil {
			t.Fatal(herr)
		}
		if _, herr, err := w.server.runTool(id, req, true); herr != nil || err != nil {
			t.Fatal(herr, err)
		}
		var who string
		if err := w.server.spaces.read(id, func(st *memory.Store) error {
			lines, err := st.Ledger(memory.LedgerFilter{Limit: 1})
			if err == nil && len(lines) == 1 {
				who = lines[0].Actor
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return who
	}
	if got := actor(device, "기기가 저장"); got != memory.ActorUser {
		t.Errorf("기기: %q", got)
	}
	if got := actor(app, "앱이 저장"); got != memory.ActorAI {
		t.Errorf("앱: %q", got)
	}
}

func TestHTTP_답의_머리글이_권한을_알린다(t *testing.T) {
	w := newWeb(t)
	token, u, d := w.deviceOf("하영")
	header := func(method, path, token string, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, w.url+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode, res.Header.Get(cloudapi.HeaderAccess)
	}
	if st, got := header("GET", cloudapi.PathChanges, token, ""); st != 200 || got != cloudapi.AccessWrite {
		t.Errorf("쓰기: %d %q", st, got)
	}
	if st, got := header("POST", cloudapi.PathWrite, token, "{"); st != 400 || got != cloudapi.AccessWrite {
		t.Errorf("틀린 요청: %d %q", st, got)
	}
	w.lower(u, d)
	if st, got := header("GET", cloudapi.PathChanges, token, ""); st != 200 || got != cloudapi.AccessRead {
		t.Errorf("바꾼 다음 요청: %d %q", st, got)
	}
	if st, got := header("POST", cloudapi.PathCodes, token, ""); st != 403 || got != cloudapi.AccessRead {
		t.Errorf("거절한 답: %d %q", st, got)
	}
	if st, got := header("GET", cloudapi.PathChanges, token+"x", ""); st != 401 || got != "" {
		t.Errorf("틀린 토큰: %d %q", st, got)
	}
	code, _, err := w.accounts.NewAccessCode(u.ID, AccessRead)
	if err != nil {
		t.Fatal(err)
	}
	if st, got := header("POST", cloudapi.PathConnect, "", `{"code":"`+code+`","name":"새 기기"}`); st != 200 || got != cloudapi.AccessRead {
		t.Errorf("연결의 답: %d %q", st, got)
	}
	for range callsPerMinute {
		header("GET", cloudapi.PathDevices, token, "")
	}
	if st, got := header("GET", cloudapi.PathDevices, token, ""); st != 429 || got != cloudapi.AccessRead {
		t.Errorf("횟수를 넘긴 답: %d %q", st, got)
	}
}

func TestHTTP_읽기_연결이_새_계정에서_찾으면_빈_답이다(t *testing.T) {
	w := newWeb(t)
	for i, path := range []string{"찾기", "받기"} {
		u := addUser(t, w.accounts, path)
		code, _, err := w.accounts.NewAccessCode(u.ID, AccessRead)
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := w.accounts.Connect(code, "기기")
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			var c memory.Changes
			if st, code := w.do("GET", cloudapi.PathChanges, token, nil, &c); st != 200 || c.Epoch == "" {
				t.Errorf("받기: %d %s %+v", st, code, c)
			}
			continue
		}
		out := w.call(token, "memory_find", map[string]any{"query": "아무것"}, memory.Position{})
		var res struct{ Result struct{ Items []any } }
		if out.Error != nil || json.Unmarshal(out.Result, &res) != nil || len(res.Result.Items) != 0 || out.Changes == nil {
			t.Errorf("찾기: %+v %s", out.Error, out.Result)
		}
	}
}

func TestCodes_본문이_비면_쓰기이고_읽기로도_만든다(t *testing.T) {
	w := newWeb(t)
	token, _, _ := w.deviceOf("하영")
	for name, c := range map[string]struct {
		body any
		want Access
	}{"빈 본문": {nil, AccessWrite}, "빈 객체": {map[string]any{}, AccessWrite}, "읽기": {cloudapi.CodeIn{Access: "read"}, AccessRead}, "쓰기": {cloudapi.CodeIn{Access: "write"}, AccessWrite}} {
		var out cloudapi.CodeOut
		if st, code := w.do("POST", cloudapi.PathCodes, token, c.body, &out); st != 200 || out.Access != string(c.want) {
			t.Fatalf("%s: %d %s %+v", name, st, code, out)
		}
		made, d, err := w.accounts.Connect(out.Code, name)
		if err != nil || d.Access != c.want || w.identity(made).Access != c.want {
			t.Errorf("%s: %+v %v", name, d, err)
		}
	}
	for _, bad := range []any{"{", map[string]any{"access": "admin"}, map[string]any{"access": 1}} {
		if st, _ := w.do("POST", cloudapi.PathCodes, token, bad, nil); st != 400 {
			t.Errorf("%v: %d", bad, st)
		}
	}
}

func TestSetAccess_낮추거나_끊은_기기의_코드는_쓸_수_없다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	token := func() (string, Identity) {
		tk, _ := connect(t, a, u.ID, "기기")
		id, err := a.Authenticate(tk)
		if err != nil {
			t.Fatal(err)
		}
		return tk, id
	}
	_, keeper := token()
	kept, _, err := a.CodeFrom(keeper, AccessWrite)
	if err != nil {
		t.Fatal(err)
	}
	server := newCode(t, a, u.ID)
	for name, end := range map[string]func(id Identity) error{
		"낮춤":   func(id Identity) error { return a.SetAccess(u.ID, id.Device, AccessRead) },
		"명령":   func(id Identity) error { return a.Revoke(u.ID, id.Device) },
		"다른 이": func(id Identity) error { return a.RevokeFrom(keeper, id.Device) },
		"스스로":  func(id Identity) error { return a.RevokeFrom(id, id.Device) },
	} {
		_, id := token()
		code, _, err := a.CodeFrom(id, AccessWrite)
		if err != nil {
			t.Fatal(err)
		}
		if err := end(id); err != nil {
			t.Fatal(name, err)
		}
		if _, _, err := a.Connect(code, "새 기기"); !errors.Is(err, ErrBadCode) {
			t.Errorf("%s: 만들어 둔 코드가 통한다: %v", name, err)
		}
		// 요청을 확인한 뒤에 권한이 바뀐 경우: 앞서 읽은 Identity로는 아무것도 하지 못한다
		if _, _, err := a.CodeFrom(id, AccessWrite); err == nil {
			t.Errorf("%s: 권한이 바뀐 뒤에 코드를 만들었다", name)
		}
		if err := a.RevokeFrom(id, keeper.Device); err == nil {
			t.Errorf("%s: 권한이 바뀐 뒤에 남을 끊었다", name)
		}
	}
	for name, code := range map[string]string{"다른 기기의 코드": kept, "명령으로 만든 코드": server} {
		if _, _, err := a.Connect(code, "새 기기"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// 코드 만들기와 권한 낮추기가 겹쳐도, 낮춘 뒤에 쓸 수 있는 코드가 남지 않는다.
func TestSetAccess_코드_만들기와_겹쳐도_코드가_남지_않는다(t *testing.T) {
	a, _, dir := newAccounts(t)
	b, err := OpenAccounts(dir) // 서버의 명령은 다른 프로세스다: 연결도 따로다
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.Now = a.Now
	u := addUser(t, a, "하영")
	made := 0
	for range 20 {
		token, d := connect(t, a, u.ID, "기기")
		id, err := a.Authenticate(token)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var codes []string
		var wg sync.WaitGroup
		first := make(chan struct{})
		var once sync.Once
		for range 2 {
			wg.Go(func() {
				for range 1000 { // 권한을 다시 보지 않는 잘못이면 끝나지 않는다
					code, _, err := a.CodeFrom(id, AccessWrite)
					once.Do(func() { close(first) })
					if errors.Is(err, ErrReadOnly) {
						return
					}
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					codes = append(codes, code)
					mu.Unlock()
					time.Sleep(10 * time.Millisecond) // 쉬지 않고 쓰면 다른 연결이 SQLite의 잠금을 얻지 못한 채 기한을 넘긴다
				}
				t.Error("낮춘 뒤에도 코드를 계속 만든다")
			})
		}
		<-first
		err = b.SetAccess(u.ID, d.ID, AccessRead)
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		made += len(codes)
		for _, code := range codes {
			if _, _, err := a.Connect(code, "몰래"); !errors.Is(err, ErrBadCode) {
				t.Fatalf("낮춘 기기의 코드가 통한다: %v", err)
			}
		}
	}
	if made == 0 {
		t.Error("겹치지 않았다: 만들어진 코드가 없다")
	}
}

func TestHTTP_낮추거나_끊은_기기가_만든_코드로_연결하지_못한다(t *testing.T) {
	w := newWeb(t)
	for name, end := range map[string]func(u User, d Device) error{
		"낮춤": func(u User, d Device) error { return w.accounts.SetAccess(u.ID, d.ID, AccessRead) },
		"끊음": func(u User, d Device) error { return w.accounts.Revoke(u.ID, d.ID) },
	} {
		token, u, d := w.deviceOf("하영")
		var out cloudapi.CodeOut
		if st, code := w.do("POST", cloudapi.PathCodes, token, nil, &out); st != 200 {
			t.Fatal(name, st, code)
		}
		if err := end(u, d); err != nil {
			t.Fatal(name, err)
		}
		if st, code := w.do("POST", cloudapi.PathConnect, "", cloudapi.ConnectIn{Code: out.Code, Name: "몰래"}, nil); st != 403 || code != cloudapi.CodeBadCode {
			t.Errorf("%s: %d %s", name, st, code)
		}
	}
}

func TestAccounts_멈춘_계정은_앞서_확인한_연결로도_바꾸지_못한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	u := addUser(t, a, "하영")
	token, _ := connect(t, a, u.ID, "노트북")
	_, other := connect(t, a, u.ID, "데스크톱")
	id, err := a.Authenticate(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.CodeFrom(id, AccessWrite); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("코드: %v", err)
	}
	if err := a.RevokeFrom(id, other.ID); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("끊기: %v", err)
	}
}

// onRead runs do when it is first read, and then gives the text.
type onRead struct {
	do   func()
	text *strings.Reader
}

func (r *onRead) Read(p []byte) (int, error) {
	if r.do != nil {
		r.do()
		r.do = nil
	}
	return r.text.Read(p)
}

// sendHeld sends body only once the server asks for it, which it does after it checked the token, and runs meanwhile in
// between.
func (w *web) sendHeld(path, token string, body any, meanwhile func()) (status int, code, access string) {
	w.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	asked := false
	trace := &httptrace.ClientTrace{Got100Continue: func() { asked = true }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(w.t.Context(), trace), "POST", w.url+path,
		&onRead{do: func() {
			if !asked {
				w.t.Error("서버가 본문을 기다리기 전에 보냈다")
			}
			meanwhile()
		}, text: strings.NewReader(string(b))})
	if err != nil {
		w.t.Fatal(err)
	}
	req.ContentLength = int64(len(b))
	req.Header.Set("Expect", "100-continue")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Transport: &http.Transport{ExpectContinueTimeout: time.Minute, DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	var e cloudapi.Error
	_ = json.NewDecoder(res.Body).Decode(&e)
	return res.StatusCode, e.Code, res.Header.Get(cloudapi.HeaderAccess)
}

// 본문은 늦게 올 수 있다. 토큰을 확인한 뒤 본문이 오기 전에 권한이 바뀌었으면 쓰지 않는다.
func TestHTTP_본문을_기다리는_동안_권한이_바뀌면_쓰지_않는다(t *testing.T) {
	w := newWeb(t)
	addUser(t, w.accounts, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	keeper, u, _ := w.deviceOf("하영")
	id, _ := w.save(keeper, "지울 뻔한 기억", "주제")
	bodies := map[string]struct {
		path string
		body any
	}{
		"영구 삭제": {cloudapi.PathForget, cloudapi.ForgetIn{IDs: []string{id}}},
		"올리기": {cloudapi.PathImport, cloudapi.ImportIn{Memories: []memory.Memory{{ID: memory.NewID("m-"), Kind: memory.KindFact, Scope: memory.ScopeGlobal,
			State: memory.StateCurrent, Title: "올릴 뻔한 기억", Body: "본문", Version: 1, CreatedAt: 1, UpdatedAt: 1}}}},
		"저장": {cloudapi.PathWrite, lateBody(t, "memory_save", rule("늦은 규칙", "늦은 글", "늦은 주제"))},
		"정리": {cloudapi.PathLearn, learnBody("늦은 사실")},
	}
	changes := []struct {
		name         string
		do           func(d Device) error
		status       int
		code, access string
	}{
		{"낮춤", func(d Device) error { return w.accounts.SetAccess(u.ID, d.ID, AccessRead) }, 403, cloudapi.CodeReadOnly, cloudapi.AccessRead},
		{"끊음", func(d Device) error { return w.accounts.Revoke(u.ID, d.ID) }, 401, cloudapi.CodeUnauthorized, ""},
		{"멈춤", func(Device) error { return w.accounts.SetDisabled(u.ID, true) }, 401, cloudapi.CodeUnauthorized, ""},
		{"그대로", func(Device) error { return nil }, 200, "", cloudapi.AccessWrite}, // 요청 자체는 되는 것이다. 맨 뒤에 둔다
	}
	for _, c := range changes {
		for _, name := range []string{"저장", "정리", "올리기", "영구 삭제"} {
			token, d := connect(t, w.accounts, u.ID, "기기")
			before := w.memoryRows(u)
			status, code, access := w.sendHeld(bodies[name].path, token, bodies[name].body, func() {
				if err := c.do(d); err != nil {
					t.Error(err)
				}
			})
			if status != c.status || code != c.code || access != c.access {
				t.Errorf("%s, %s: %d %q %q, 바라는 것 %d %q %q", name, c.name, status, code, access, c.status, c.code, c.access)
			}
			w.server.Wait()
			if after := w.memoryRows(u); c.status != 200 {
				sameRows(t, name+", "+c.name, before, after)
			} else if maps.Equal(before, after) {
				t.Errorf("%s: 되어야 할 요청이 아무것도 바꾸지 않았다", name)
			}
			if err := w.accounts.SetDisabled(u.ID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAccounts_다른_계정과_앱은_연결을_다루지_못한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	ha, min := addUser(t, a, "하영"), addUser(t, a, "민")
	t1, d1 := connect(t, a, ha.ID, "노트북")
	t2, d2 := connect(t, a, ha.ID, "데스크톱")
	t3, _ := connect(t, a, min.ID, "노트북")
	mine, err := a.Authenticate(t1)
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.Authenticate(t3)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetAccess(min.ID, d1.ID, AccessRead); !errors.Is(err, ErrNoDevice) {
		t.Errorf("남의 권한 바꾸기: %v", err)
	}
	if err := a.RevokeFrom(other, d1.ID); !errors.Is(err, ErrNoDevice) {
		t.Errorf("남의 연결 끊기: %v", err)
	}
	if err := a.SetAccess(ha.ID, d1.ID, "admin"); !errors.Is(err, ErrBadAccess) {
		t.Errorf("모르는 권한: %v", err)
	}
	if err := a.SetAccess(ha.ID, d1.ID, ""); !errors.Is(err, ErrBadAccess) {
		t.Errorf("빈 권한: %v", err)
	}
	if _, _, err := a.NewAccessCode(ha.ID, "admin"); !errors.Is(err, ErrBadAccess) {
		t.Errorf("모르는 권한의 코드: %v", err)
	}
	// 앱은 읽기·쓰기여도 코드를 만들거나 남을 끊지 못하고, 자기 연결만 끊는다
	if _, err := a.db.Exec(`UPDATE devices SET kind='app' WHERE id=?`, d2.ID); err != nil {
		t.Fatal(err)
	}
	app, err := a.Authenticate(t2)
	if err != nil || app.Kind != KindApp || app.Access != AccessWrite {
		t.Fatalf("%+v %v", app, err)
	}
	if _, _, err := a.CodeFrom(app, AccessRead); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("앱의 코드: %v", err)
	}
	if err := a.RevokeFrom(app, d1.ID); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("앱의 끊기: %v", err)
	}
	if err := a.RevokeFrom(app, d2.ID); err != nil {
		t.Errorf("앱이 자기를 끊기: %v", err)
	}
	if err := a.RevokeFrom(mine, d2.ID); !errors.Is(err, ErrNoDevice) {
		t.Errorf("이미 끊긴 연결: %v", err)
	}
	if err := a.SetAccess(ha.ID, d2.ID, AccessWrite); !errors.Is(err, ErrNoDevice) {
		t.Errorf("끊긴 연결의 권한: %v", err)
	}
	if got, err := a.Authenticate(t1); err != nil || got != mine {
		t.Errorf("그대로여야 할 연결: %+v %v", got, err)
	}
	// 바꾼 일이 기록에 남는다
	if err := a.SetAccess(ha.ID, d1.ID, AccessRead); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM audit WHERE what='device.access' AND user_id=? AND device_id=?`, ha.ID, d1.ID).Scan(&n); err != nil || n != 1 {
		t.Errorf("기록 %d %v", n, err)
	}
}

func TestHTTP_앱의_토큰은_기기의_길을_지나지_못한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newPublicWeb(t)
	token, _, d := w.deviceOf("하영")
	if _, err := w.accounts.db.Exec(`UPDATE devices SET kind='app' WHERE id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	for _, rt := range w.server.routes() {
		if takesNoToken(rt.need) {
			continue
		}
		method, path, _ := strings.Cut(rt.pattern, " ")
		if st, code := w.do(method, strings.ReplaceAll(path, "{id}", d.ID), token, map[string]any{}, nil); st != 401 || code != cloudapi.CodeUnauthorized {
			t.Errorf("%s: %d %s", rt.pattern, st, code)
		}
	}
}

// 도구의 내부 오류에는 기억의 글이 들 수 있다(host가 되살린 panic의 값).
func TestHTTP_도구의_내부_오류는_글_없이_적는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	token, u, d := w.deviceOf("하영")
	w.save(token, "하나", "주제")
	file, err := w.server.spaces.file(u.Space)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "기록에 없어야 할 기억의 글"
	w.server.spaces.mu.Lock()
	w.server.spaces.services[u.Space] = host.New(host.Setup{DB: file, Cloud: func() (host.Cloud, bool) { panic(marker) }})
	w.server.spaces.mu.Unlock()
	out := w.call(token, "memory_find", map[string]any{"query": "하나"}, memory.Position{})
	if out.Error == nil || out.Error.Code != host.CodeInternal || out.Error.Message != "" {
		t.Fatalf("내부 오류가 아니다: %+v", out.Error)
	}
	if st, code := w.do("GET", cloudapi.PathChanges, token, nil, nil); st != 200 {
		t.Error(st, code)
	}
	w.server.Wait()
	s := w.log.String()
	if strings.Contains(s, marker) {
		t.Errorf("기록에 글이 있다:\n%s", s)
	}
	if !regexp.MustCompile(`(?m)^call memory_find: internal ` + d.ID + `$`).MatchString(s) {
		t.Errorf("무엇이 실패했는지 기록에 없다:\n%s", s)
	}
}

// 컴퓨터가 만드는 코드마다 지워지지 않는 감사 줄이 남는다. 살아 있는 코드의 수로 막는다.
func TestCodeFrom_살아_있는_코드가_10개면_컴퓨터는_더_만들지_못한다(t *testing.T) {
	a, clock, _ := newAccounts(t)
	u := addUser(t, a, "하영")
	tk, _ := connect(t, a, u.ID, "기기")
	id, err := a.Authenticate(tk)
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for range 10 {
		code, _, err := a.CodeFrom(id, AccessWrite)
		if err != nil {
			t.Fatal(err)
		}
		codes = append(codes, code)
	}
	before := rowsOf(t, a.db, nil)
	if _, _, err := a.CodeFrom(id, AccessRead); !errors.Is(err, ErrTooManyCodes) {
		t.Fatalf("11번째: %v", err)
	}
	sameRows(t, "거절", before, rowsOf(t, a.db, nil))

	other := addUser(t, a, "민지")
	otherToken, _ := connect(t, a, other.ID, "기기")
	otherID, err := a.Authenticate(otherToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.CodeFrom(otherID, AccessWrite); err != nil {
		t.Errorf("다른 계정: %v", err)
	}
	if _, _, err := a.NewCode(u.ID); err != nil {
		t.Errorf("서버의 명령: %v", err)
	}
	// 서버의 명령이 만든 것도 살아 있는 코드다: 11개에서 둘을 써야 하나를 더 만든다
	connect := func(code string) {
		t.Helper()
		if _, _, err := a.Connect(code, "새 기기"); err != nil {
			t.Fatal(err)
		}
	}
	connect(codes[0])
	if _, _, err := a.CodeFrom(id, AccessWrite); !errors.Is(err, ErrTooManyCodes) {
		t.Errorf("살아 있는 것 10개: %v", err)
	}
	connect(codes[1])
	if _, _, err := a.CodeFrom(id, AccessWrite); err != nil {
		t.Errorf("살아 있는 것 9개: %v", err)
	}
	clock.t = clock.t.Add(codeLife + time.Second)
	if _, _, err := a.CodeFrom(id, AccessWrite); err != nil {
		t.Errorf("기한이 지난 뒤: %v", err)
	}
}

func TestCodeFrom_함께_불러도_10개를_넘지_않는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	u := addUser(t, a, "하영")
	tk, _ := connect(t, a, u.ID, "기기")
	id, err := a.Authenticate(tk)
	if err != nil {
		t.Fatal(err)
	}
	for range 9 {
		if _, _, err := a.CodeFrom(id, AccessWrite); err != nil {
			t.Fatal(err)
		}
	}
	var errA, errB error
	together(func() { _, _, errA = a.CodeFrom(id, AccessWrite) }, func() { _, _, errB = b.CodeFrom(id, AccessWrite) })
	if errors.Is(errA, ErrTooManyCodes) == errors.Is(errB, ErrTooManyCodes) || errA != nil && errB != nil {
		t.Errorf("하나만 만들어야 한다: %v / %v", errA, errB)
	}
}

func TestCodes_11번째는_429_too_many와_까닭을_답한다(t *testing.T) {
	w := newWeb(t)
	token, _, _ := w.deviceOf("하영")
	for range 10 {
		if st, code := w.do("POST", cloudapi.PathCodes, token, nil, nil); st != 200 {
			t.Fatal(st, code)
		}
	}
	req, err := http.NewRequest("POST", w.url+cloudapi.PathCodes, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = w.host
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out cloudapi.Error
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 429 || out.Code != cloudapi.CodeTooMany || out.Message != ErrTooManyCodes.Error() {
		t.Errorf("%d %+v", res.StatusCode, out)
	}
}

// 스크립트 태그는 기억 화면에만 한 번 나오고, 화면만의 스크립트(graph.js)보다 앞이다: 그것이 window.orbitMem을 쓴다.
func TestScripts_app_js는_기억_화면에만_한_번_있고_화면의_것보다_앞이다(t *testing.T) {
	const tag = `<script src="/app.js" defer></script>`
	w, _, a, _ := peopleWith(t, fact("기억"))
	p := w.browser()
	for _, at := range []string{"/memories", "/changes"} {
		got := p.get(at, a.cookie)
		if got.Code != 200 || strings.Count(got.Body.String(), tag) != 1 {
			t.Errorf("%s: %d, 태그 %d개", at, got.Code, strings.Count(got.Body.String(), tag))
		}
		noInline(t, at, got.Body.String())
	}
	for _, at := range []string{"/connections", "/account", "/login"} {
		if got := p.get(at, a.cookie); strings.Contains(got.Body.String(), "<script") {
			t.Errorf("%s: 스크립트가 있다", at)
		}
	}
	old := pageTemplates["memories"]
	defer func() { pageTemplates["memories"] = old }()
	pageTemplates["memories"] = memoriesTemplate(t, `{{define "scripts"}}<script src="/graph.js" defer></script>{{end}}`)
	body := p.get("/memories", a.cookie).Body.String()
	if at, of := strings.Index(body, tag), strings.Index(body, `<script src="/graph.js"`); at < 0 || of < 0 || at > of {
		t.Errorf("app.js %d, graph.js %d", at, of)
	}
}

func TestScripts_app_js는_내용의_해시로_낸다(t *testing.T) {
	p := newPages(t, publicURL)
	got := p.get("/app.js", nil)
	tag := got.Header().Get("ETag")
	if got.Code != 200 || got.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || got.Header().Get("Cache-Control") != "no-cache" || len(tag) < 10 {
		t.Fatalf("%d %v", got.Code, got.Header())
	}
	again := p.do(ask{method: "GET", path: "/app.js", change: func(r *http.Request) { r.Header.Set("If-None-Match", tag) }})
	if again.Code != 304 {
		t.Errorf("같은 내용에 %d", again.Code)
	}
}

// 기억의 글은 글자로만 나온다: 스크립트는 글을 HTML로 읽히지 않고, HTML을 읽는 곳은 부분을 꺼내는 한 곳이다. 사람이 읽는
// 글은 화면의 #words에서 읽고 스크립트에 두지 않는다. 보안 설정이 막는 style 속성도 만들지 않는다.
func TestSource_스크립트는_글을_HTML로_넣지_않고_글을_갖지_않는다(t *testing.T) {
	files, err := filepath.Glob("web/*.js")
	if err != nil || !slices.Contains(files, filepath.Join("web", "app.js")) {
		t.Fatal("볼 파일이 없다:", files, err)
	}
	banned := regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|createContextualFragment|setAttribute\(\s*['"]style['"]`)
	comments := regexp.MustCompile(`(?s)/\*.*?\*/|(?m)(^|\s)//.*?$`)
	parsers := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		code := comments.ReplaceAllString(string(b), "$1")
		for _, use := range banned.FindAllString(code, -1) {
			t.Errorf("%s: %s", f, use)
		}
		parsers += strings.Count(code, "DOMParser")
		if strings.ContainsFunc(code, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) {
			t.Errorf("%s: 사람이 읽는 글이 있다", f)
		}
	}
	if parsers != 1 {
		t.Errorf("DOMParser를 %d곳에서 쓴다", parsers)
	}
}

// 스크립트가 넣는 글은 그 화면의 #words에 있고, 찾기 폼만 다시 보낼 수 있다고 적는다: 스크립트는 그 폼만 저장해 두었다가 다시
// 보낸다. 쓰는 폼이 다시 나가면 사람이 누르지 않은 일이 된다.
func TestScripts_화면은_스크립트가_쓸_글과_다시_보낼_폼을_적는다(t *testing.T) {
	w, _, a, _ := peopleWith(t, fact("기억"))
	p := w.browser()
	for at, swap := range map[string]string{"/memories": "list notice", "/changes": "nav list notice"} {
		body := p.get(at, a.cookie).Body.String()
		has(t, body, `<form class="finder" method="post" action="/memories" data-swap="`+swap+`" data-resend>`,
			`data-failed="`, `data-unsure="서버의 답을 받지 못했습니다. 바뀌었는지는 새로 고쳐 확인해 주십시오."`, `data-prev="앞 기억"`, `data-next="다음 기억"`, `data-ties="이어진 기억"`)
		if n := strings.Count(body, "data-resend"); n != 1 {
			t.Errorf("%s: 다시 보내는 폼 %d개", at, n)
		}
	}
}
