package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/server"
)

// refusedText is a part of what a connection the server has ended is told.
const refusedText = "refused this device"

// knownReadOnly is a connected home whose computer has been told it only reads, with repo chosen.
func knownReadOnly(t *testing.T) *testCloud {
	t.Helper()
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	c.requests()
	return c
}

// paths are the paths of what was sent since the last call, in order.
func askedPaths(sent string) []string {
	var out []string
	for line := range strings.Lines(sent) {
		if path, _, ok := strings.Cut(line, " "); ok && strings.HasPrefix(path, "/") {
			out = append(out, path)
		}
	}
	return out
}

func TestCloudAsk_다시_올린_권한은_받기_전의_저장부터_서버로_간다(t *testing.T) {
	c := knownReadOnly(t)
	tl, local := ai(t)
	c.setAccess(t, server.AccessWrite)
	out := mustSave(t, tl, cloudWork("올린 뒤의 사실"))
	if out.Space != mcpserver.SpaceCloud || strings.Contains(strings.Join(out.Warnings, "\n"), readOnlyText) {
		t.Errorf("%+v", out)
	}
	sent := c.requests()
	if got := askedPaths(sent); len(got) != 2 || got[0] != cloudapi.PathDevices || got[1] != cloudapi.PathWrite {
		t.Errorf("요청 %v", got)
	}
	if ask, _, _ := strings.Cut(sent, "\n"); strings.Contains(ask, "올린 뒤의 사실") {
		t.Errorf("묻는 데 기억의 글을 보냈다: %s", ask)
	}
	if st := statusOf(t); st.Access != cloudapi.AccessWrite || len(mustList(t, local)) != 0 || len(c.memories(t)) != 1 {
		t.Errorf("%+v", st)
	}
}

func TestCloudAsk_다시_올린_권한은_서버의_기억을_바꾸는_저장도_보낸다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	theirs := mustSave(t, tl, cloudWork("서버에 있는 사실"))
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	c.setAccess(t, server.AccessWrite)
	replacing := cloudWork("서버의 것을 바꾸는 사실")
	replacing.Supersedes = []string{theirs.Memory.ID}
	if out := mustSave(t, tl, replacing); out.Space != mcpserver.SpaceCloud || len(mustList(t, local)) != 0 {
		t.Errorf("%+v", out)
	}
}

func TestCloudAsk_읽기_전용에서_저장한_키는_올린_뒤에도_이_기기의_것이다(t *testing.T) {
	c := knownReadOnly(t)
	tl, local := ai(t)
	in := keyed("읽기 전용에서 저장한 사실", "k-kept")
	first := mustSave(t, tl, in)
	c.setAccess(t, server.AccessWrite)
	again := mustSave(t, tl, in)
	if again.Space != mcpserver.SpaceDevice || again.Memory.ID != first.Memory.ID || len(c.memories(t)) != 0 || len(mustList(t, local)) != 1 {
		t.Errorf("%+v", again)
	}
	if warns := strings.Join(again.Warnings, "\n"); strings.Contains(warns, readOnlyText) {
		t.Errorf("읽기·쓰기인데 읽기 전용이라고 한다: %s", warns)
	}
}

func TestCloudAsk_끊긴_연결은_쓰던_컴퓨터처럼_거절한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	theirs := mustSave(t, tl, cloudWork("서버에 있는 사실"))
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	device := statusOf(t).Device
	if err := c.accounts.Revoke(c.user.ID, device); err != nil {
		t.Fatal(err)
	}
	before := serverTitles(t, c)
	c.requests()
	if out, err := tl.Save(cloudWork("끊긴 뒤의 사실")); err == nil || !strings.Contains(err.Error(), refusedText) {
		t.Errorf("save: %+v %v", out, err)
	}
	if got := askedPaths(c.requests()); len(got) != 2 {
		t.Errorf("요청 %v", got)
	}
	title := "고친 제목"
	if _, err := tl.Update(mcpserver.UpdateIn{ID: theirs.Memory.ID, Title: &title}); err == nil || !strings.Contains(err.Error(), refusedText) {
		t.Errorf("update: %v", err)
	}
	for _, args := range [][]string{{"cloud", "add", "--all"}, {"cloud", "push", "--yes"}, {"cloud", "code"}, {"forget", theirs.Memory.ID, "--yes"}} {
		if _, errOut, code := run(t, "", args...); code == 0 || !strings.Contains(errOut, refusedText) || strings.Contains(errOut, readOnlyText) {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
	// 서버에 둘 것이 아닌 저장은 쓰던 컴퓨터처럼 이 기기에 남고, 읽기 전용이라고 하지 않는다
	out := mustSave(t, tl, fact("고르지 않은 사실", "user"))
	if out.Space != mcpserver.SpaceDevice || strings.Contains(strings.Join(out.Warnings, "\n"), readOnlyText) {
		t.Errorf("%+v", out)
	}
	if serverTitles(t, c) != before || len(mustList(t, local)) != 1 || statusOf(t).Choice.All {
		t.Errorf("바뀌었다: %v", localMemories(t, local))
	}
}

func TestCloudAsk_서버에_닿지_못하면_알던_대로_저장한다(t *testing.T) {
	c := knownReadOnly(t)
	tl, local := ai(t)
	c.http.Close()
	for _, title := range []string{"첫째 사실", "둘째 사실"} {
		out := mustSave(t, tl, cloudWork(title))
		if out.Space != mcpserver.SpaceDevice || !strings.Contains(strings.Join(out.Warnings, "\n"), readOnlyText) {
			t.Errorf("%+v", out)
		}
	}
	if len(mustList(t, local)) != 2 || statusOf(t).Access != cloudapi.AccessRead {
		t.Errorf("%v", localMemories(t, local))
	}
}

func TestCloudAsk_쓸_수_있는_컴퓨터는_묻지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, _ := ai(t)
	c.requests()
	mustSave(t, tl, fact("고르지 않은 사실", "user"))
	if got := askedPaths(c.requests()); len(got) != 0 {
		t.Errorf("고르지 않은 저장: %v", got)
	}
	mustSave(t, tl, cloudWork("고른 사실"))
	if got := askedPaths(c.requests()); len(got) != 1 || got[0] != cloudapi.PathWrite {
		t.Errorf("고른 저장: %v", got)
	}
}

func TestCloudAsk_찾고_읽고_훅은_묻지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, _ := ai(t)
	theirs := mustSave(t, tl, cloudWork("서버에 있는 사실"))
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	c.http.Config.Handler = c.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("물었다: %s", r.URL.Path)
		httptest.NewRecorder()
	}))
	if _, err := tl.Find(mcpserver.FindIn{Query: "서버에 있는 사실"}); err != nil {
		t.Error(err)
	}
	if _, err := tl.Get(mcpserver.GetIn{IDs: []string{theirs.Memory.ID}}); err != nil {
		t.Error(err)
	}
	startNote(t, "s-quiet")
	run(t, `{"cwd":"/tmp","session_id":"s-quiet","hook_event_name":"UserPromptSubmit","prompt":"서버에 있는 사실"}`, "hook", "user-prompt-submit")
}

func TestCloudAsk_읽기_전용이면_forget은_묻기_전에_끝난다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	theirs := mustSave(t, tl, cloudWork("서버에 있는 사실"))
	mine := mustSave(t, tl, fact("이 기기의 사실", "user"))
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	onTerminal(t)
	out, errOut, code := run(t, "y\n", "forget", theirs.Memory.ID, mine.Memory.ID)
	if code == 0 || !strings.Contains(errOut, readOnlyText) || strings.Contains(out, "[y/N]") {
		t.Errorf("%d %q %s", code, out, errOut)
	}
	if len(mustList(t, local)) != 1 || len(c.memories(t)) != 1 {
		t.Error("지웠다")
	}
	// 다시 올리면 받기 전에도 지운다
	c.setAccess(t, server.AccessWrite)
	runOK(t, "", "forget", theirs.Memory.ID, "--yes")
	if len(c.memories(t)) != 0 {
		t.Error("지우지 않았다")
	}
}

func TestCloudAsk_빼기는_다시_올린_권한을_읽기_전용이라고_하지_않는다(t *testing.T) {
	c := knownReadOnly(t)
	c.setAccess(t, server.AccessWrite)
	if out := runOK(t, "", "cloud", "remove"); strings.Contains(out, readOnlyText) {
		t.Errorf("%s", out)
	}
}

func TestCloudDevices_종류와_권한을_보인다(t *testing.T) {
	c, _ := connectedHome(t)
	if _, _, err := c.accounts.Connect(c.code(t), "다른 연결"); err != nil {
		t.Fatal(err)
	}
	serve := c.http.Config.Handler
	rewrite := func(edit func(map[string]any)) {
		c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			serve.ServeHTTP(rec, r)
			var out []map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Error(err)
			}
			for _, d := range out {
				edit(d)
			}
			_ = json.NewEncoder(w).Encode(out)
		})
	}
	rewrite(func(d map[string]any) {
		if d["name"] == "다른 연결" {
			d["kind"], d["access"] = "app", "read"
		}
	})
	var app, computer string
	for line := range strings.Lines(runOK(t, "", "cloud", "devices")) {
		if strings.Contains(line, "다른 연결") {
			app = line
		} else {
			computer = line
		}
	}
	if !strings.Contains(app, "app") || !strings.Contains(app, "read-only") {
		t.Errorf("앱: %q", app)
	}
	if !strings.Contains(computer, "device") || !strings.Contains(computer, "read and write") || !strings.Contains(computer, "this device") {
		t.Errorf("컴퓨터: %q", computer)
	}
	var ds []map[string]any
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "devices", "--json")), &ds); err != nil || len(ds) != 2 || ds[0]["kind"] != "device" || ds[0]["access"] != "write" || ds[1]["kind"] != "app" || ds[1]["access"] != "read" {
		t.Errorf("%v %v", ds, err)
	}
	// 예전 서버는 종류와 권한을 말하지 않는다: 칸을 뺀다
	rewrite(func(d map[string]any) { delete(d, "kind"); delete(d, "access") })
	if out := runOK(t, "", "cloud", "devices"); strings.Contains(out, "read") || strings.Contains(out, "  device  ") {
		t.Errorf("예전 서버: %s", out)
	}
	if out := runOK(t, "", "cloud", "devices", "--json"); strings.Contains(out, "kind") || strings.Contains(out, "access") {
		t.Errorf("예전 서버: %s", out)
	}
}
