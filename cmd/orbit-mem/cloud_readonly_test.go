package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// readOnlyText is a part of what a refused change of a memory of the server says.
const readOnlyText = "read only"

// setAccess changes the access of this device at the server, as the person does there: the device does not know yet.
func (c *testCloud) setAccess(t *testing.T, access server.Access) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	if err := c.accounts.SetAccess(c.user.ID, statusOf(t).Device, access); err != nil {
		t.Fatal(err)
	}
}

func localMemories(t *testing.T, s *memory.Store) []string {
	t.Helper()
	var out []string
	for _, m := range mustList(t, s) {
		out = append(out, m.Title)
	}
	return out
}

func serverTitles(t *testing.T, c *testCloud) string {
	t.Helper()
	var b strings.Builder
	for _, m := range c.memories(t) {
		b.WriteString(m.Title + "|" + m.Body + "|" + m.State + "|" + m.Scope + "\n")
	}
	return b.String()
}

// startNote is what the start of the session gives the AI: each session has its own, kept.
func startNote(t *testing.T, session string) string {
	t.Helper()
	out, _, _ := run(t, `{"cwd":"/tmp","session_id":"`+session+`","hook_event_name":"SessionStart","source":"startup"}`, "hook", "session-start")
	return out
}

func TestCloudReadOnly_막_읽기_전용이_된_컴퓨터의_저장은_이_기기에_남는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--personal", "repo")
	tl, local := ai(t)
	if out := mustSave(t, tl, cloudWork("바뀌기 전의 사실")); out.Space != mcpserver.SpaceCloud {
		t.Fatalf("%+v", out)
	}
	before := serverTitles(t, c)
	c.setAccess(t, server.AccessRead)
	c.requests()
	out := mustSave(t, tl, fact("바뀐 뒤의 사실", "user"))
	if out.Space != mcpserver.SpaceDevice || out.ChangeID == "" {
		t.Errorf("%+v", out)
	}
	if warns := strings.Join(out.Warnings, "\n"); !strings.Contains(warns, "user: ") || !strings.Contains(warns, readOnlyText) {
		t.Errorf("경고: %s", warns)
	}
	if got := serverTitles(t, c); got != before {
		t.Errorf("서버가 바뀌었다:\n%s", got)
	}
	if got := localMemories(t, local); len(got) != 1 || got[0] != "바뀐 뒤의 사실" {
		t.Errorf("이 기기의 기억 %v", got)
	}
	if sent := c.requests(); !strings.Contains(sent, cloudapi.PathCall) {
		t.Errorf("서버에 묻지 않았다: %s", sent)
	}
	// 알게 된 뒤에는 서버에 보내지 않는다
	if out := mustSave(t, tl, cloudWork("알고 난 뒤의 사실")); out.Space != mcpserver.SpaceDevice {
		t.Errorf("%+v", out)
	}
	if sent := c.requests(); sent != "" {
		t.Errorf("읽기 전용인데 보냈다: %s", sent)
	}
	if st := statusOf(t); st.Access != cloudapi.AccessRead || !st.Choice.Personal || len(st.Choice.Scopes) != 1 {
		t.Errorf("%+v", st)
	}
	if note := startNote(t, "s-read"); !strings.Contains(note, readOnlyText) {
		t.Errorf("세션 시작에 알리지 않는다: %s", note)
	}
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, readOnlyText) || !strings.Contains(out, "2 ") || strings.Contains(out, "saved to the cloud:") {
		t.Errorf("status: %s", out)
	}
	// 다시 읽기·쓰기가 되면 고른 것의 새 기억은 서버로 가고, 쌓인 것은 남는다
	c.setAccess(t, server.AccessWrite)
	runOK(t, "", "cloud", "sync")
	if out := mustSave(t, tl, cloudWork("다시 쓰게 된 뒤의 사실")); out.Space != mcpserver.SpaceCloud {
		t.Errorf("%+v", out)
	}
	if st := statusOf(t); st.Access != cloudapi.AccessWrite || st.Unpushed != 2 || len(mustList(t, local)) != 2 {
		t.Errorf("%+v", st)
	}
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "orbit-mem cloud push") {
		t.Errorf("status: %s", out)
	}
	if note := startNote(t, "s-write"); strings.Contains(note, readOnlyText) {
		t.Errorf("읽기·쓰기인데 알린다: %s", note)
	}
}

func TestCloudReadOnly_서버의_기억은_고치지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	theirs := mustSave(t, tl, cloudWork("서버에 있는 사실"))
	mine := mustSave(t, tl, fact("이 기기의 사실", "user"))
	before := serverTitles(t, c)
	c.setAccess(t, server.AccessRead)
	title := "고친 제목"
	// 첫 바퀴는 컴퓨터가 모르는 때, 둘째는 아는 때
	for _, round := range []string{"모를 때", "알 때"} {
		refused := func(what string, err error) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), readOnlyText) {
				t.Errorf("%s %s: %v", round, what, err)
			}
		}
		_, err := tl.Update(mcpserver.UpdateIn{ID: theirs.Memory.ID, Title: &title})
		refused("update", err)
		_, err = tl.Update(mcpserver.UpdateIn{ID: theirs.Memory.ID, Action: "remove"})
		refused("remove", err)
		_, err = tl.Revert(mcpserver.RevertIn{Change: theirs.ChangeID})
		refused("revert", err)
		_, err = tl.Revert(mcpserver.RevertIn{Session: "s-1"}) // 두 공간에 걸친 세션
		refused("session revert", err)
		for _, args := range [][]string{{"edit", theirs.Memory.ID, "--title", title}, {"remove", theirs.Memory.ID}, {"forget", theirs.Memory.ID, "--yes"}, {"core", "--pin", theirs.Memory.ID}} {
			if _, errOut, code := run(t, "", args...); code == 0 || !strings.Contains(errOut, readOnlyText) {
				t.Errorf("%s %v: %d %s", round, args, code, errOut)
			}
		}
	}
	if got := serverTitles(t, c); got != before {
		t.Errorf("서버가 바뀌었다:\n%s", got)
	}
	got := mustList(t, local)
	if len(got) != 1 || got[0].ID != mine.Memory.ID || got[0].State != memory.StateCurrent || got[0].Version != 1 {
		t.Errorf("이 기기가 바뀌었다: %+v", got)
	}
}

func TestCloudReadOnly_서버의_기억을_가리키는_저장은_하지_않는다(t *testing.T) {
	for name, known := range map[string]bool{"403을 받을 때": false, "읽기로 알 때": true} {
		t.Run(name, func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add")
			tl, local := ai(t)
			theirs := mustSave(t, tl, cloudWork("서버에 있는 사실"))
			mine := mustSave(t, tl, fact("이 기기의 사실", "user"))
			before := serverTitles(t, c)
			c.setAccess(t, server.AccessRead)
			if known {
				runOK(t, "", "cloud", "sync")
			}
			replacing := cloudWork("서버의 것을 바꾸는 사실")
			replacing.Supersedes = []string{theirs.Memory.ID}
			linking := cloudWork("서버의 것을 잇는 사실")
			linking.Links = []mcpserver.LinkIn{{ID: theirs.Memory.ID}}
			for _, in := range []mcpserver.SaveIn{replacing, linking} {
				if _, err := tl.Save(in); err == nil || !strings.Contains(err.Error(), readOnlyText) || !strings.Contains(err.Error(), theirs.Memory.ID) {
					t.Errorf("%s: %v", in.Title, err)
				}
			}
			missing := cloudWork("없는 것을 잇는 사실")
			missing.Links = []mcpserver.LinkIn{{ID: "m-000000000000"}}
			if _, err := tl.Save(missing); err == nil {
				t.Error("없는 기억을 이었다")
			}
			if got := serverTitles(t, c); got != before || len(mustList(t, local)) != 1 {
				t.Errorf("바뀌었다: %s %v", got, localMemories(t, local))
			}
			// 이 기기의 기억은 그대로 잇는다
			ok := cloudWork("이 기기의 것을 잇는 사실")
			ok.Links = []mcpserver.LinkIn{{ID: mine.Memory.ID}}
			if out := mustSave(t, tl, ok); out.Space != mcpserver.SpaceDevice || len(out.Memory.Links) != 1 {
				t.Errorf("%+v", out)
			}
		})
	}
}

// 첫 시도의 답을 받지 못했으면 서버에 이미 적혔을 수 있다: 그 뒤의 거절을 보고 이 기기에 또 적지 않는다.
func TestCloudReadOnly_답을_못_받은_뒤의_거절은_모른다고_한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	device := statusOf(t).Device
	serve := c.http.Config.Handler
	lost := false
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathCall && !lost {
			lost = true
			serve.ServeHTTP(httptest.NewRecorder(), r)
			if err := c.accounts.SetAccess(c.user.ID, device, server.AccessRead); err != nil {
				t.Error(err)
			}
			panic(http.ErrAbortHandler)
		}
		serve.ServeHTTP(w, r)
	})
	_, err := tl.Save(cloudWork("답이 끊긴 사실"))
	if err == nil || !strings.Contains(err.Error(), "check with memory_find") {
		t.Errorf("%v", err)
	}
	if n := len(mustList(t, local)); n != 0 || len(c.memories(t)) != 1 {
		t.Errorf("이 기기에 %d개", n)
	}
}

func TestCloudReadOnly_읽기_전용_코드로_연결하면_처음부터_안다(t *testing.T) {
	c := newCloud(t)
	home(t)
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	var next cloudapi.CodeOut
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "code", "--read-only", "--json")), &next); err != nil {
		t.Fatal(err)
	}
	if next.Access != cloudapi.AccessRead {
		t.Fatalf("%+v", next)
	}
	if out := runOK(t, "", "cloud", "code", "--read-only"); !strings.Contains(out, readOnlyText) {
		t.Errorf("읽기 전용 코드라고 말하지 않는다: %s", out)
	}
	runOK(t, "", "disconnect")
	if _, err := os.Stat(filepath.Join(string(cloudDir()), "access.json")); !os.IsNotExist(err) {
		t.Errorf("끊었는데 권한 파일이 남았다: %v", err)
	}
	// 끊은 기기가 만든 코드는 함께 사라진다: 서버에서 새로 만든 것으로 다른 기기를 연결한다
	code, _, err := c.accounts.NewAccessCode(c.user.ID, server.AccessRead)
	if err != nil {
		t.Fatal(err)
	}
	home(t)
	if out := runOK(t, "", "connect", c.url, "--code", code); !strings.Contains(out, readOnlyText) || strings.Contains(out, "cloud add") {
		t.Errorf("연결: %s", out)
	}
	if st := statusOf(t); st.Access != cloudapi.AccessRead {
		t.Errorf("%+v", st)
	}
	for _, args := range [][]string{{"cloud", "add", "--all"}, {"cloud", "push", "--yes"}, {"cloud", "code"}, {"cloud", "code", "--read-only"}} {
		if _, errOut, code := run(t, "", args...); code == 0 || !strings.Contains(errOut, readOnlyText) {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
	if st := statusOf(t); st.Choice.All {
		t.Errorf("골랐다: %+v", st.Choice)
	}
	if _, _, code := run(t, "", "cloud", "status", "--read-only"); code == 0 {
		t.Error("--read-only를 다른 명령에 받았다")
	}
}

// 올렸다는 것을 아직 받지 못한 컴퓨터에서 고르거나 올리면, 서버에 다시 물어보고 한다.
func TestCloudReadOnly_다시_올린_권한은_고를_때_확인한다(t *testing.T) {
	c, _ := connectedHome(t)
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	c.setAccess(t, server.AccessWrite)
	runOK(t, "", "cloud", "add", "--all")
	if st := statusOf(t); st.Access != cloudapi.AccessWrite || !st.Choice.All {
		t.Errorf("%+v", st)
	}
}

func TestCloudReadOnly_올리기는_모르고_시작해도_읽기_전용이라고_끝난다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	mustSave(t, tl, fact("올릴 사실", "user"))
	runOK(t, "", "cloud", "add", "--all")
	c.setAccess(t, server.AccessRead)
	_, errOut, code := run(t, "", "cloud", "push", "--yes")
	if code == 0 || !strings.Contains(errOut, readOnlyText) || strings.Contains(errOut, "run it again") {
		t.Errorf("%d %s", code, errOut)
	}
	if len(mustList(t, local)) != 1 || len(c.memories(t)) != 0 || statusOf(t).Access != cloudapi.AccessRead {
		t.Errorf("옮겼다: %v", localMemories(t, local))
	}
}

// oldServer answers as a server of 0.27.0 does: no access header, and the body of a request for a code is not read.
func oldServer(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathCodes {
			r.Body, r.ContentLength = http.NoBody, 0
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		b, _ := io.ReadAll(rec.Body)
		if r.URL.Path == cloudapi.PathCodes {
			var out map[string]any
			if json.Unmarshal(b, &out) == nil {
				delete(out, "access")
				b, _ = json.Marshal(out)
			}
		}
		for k, v := range rec.Header() {
			if k != cloudapi.HeaderAccess {
				w.Header()[k] = v
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(b)
	})
}

func TestCloudReadOnly_예전_서버는_읽기_쓰기이고_읽기_전용_코드를_만들지_못한다(t *testing.T) {
	c, _ := connectedHome(t)
	c.http.Config.Handler = oldServer(c.http.Config.Handler)
	runOK(t, "", "disconnect")
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add")
	tl, _ := ai(t)
	if out := mustSave(t, tl, cloudWork("예전 서버에 적는 사실")); out.Space != mcpserver.SpaceCloud {
		t.Errorf("%+v", out)
	}
	if st := statusOf(t); st.Access != cloudapi.AccessWrite {
		t.Errorf("%+v", st)
	}
	var made cloudapi.CodeOut
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "code", "--json")), &made); err != nil || made.Code == "" {
		t.Fatalf("%+v %v", made, err)
	}
	for _, args := range [][]string{{"cloud", "code", "--read-only"}, {"cloud", "code", "--read-only", "--json"}} {
		out, errOut, code := run(t, "", args...)
		if code == 0 || out != "" || !strings.Contains(errOut, "too old") || !strings.Contains(errOut, "can write") {
			t.Errorf("%v: %d %q %s", args, code, out, errOut)
		}
	}
}

// 스키마가 달라 받지 않는 서버에 연결해도, 연결의 답이 알려 준 권한은 안다.
func TestCloudReadOnly_받지_못하는_연결에서도_권한을_안다(t *testing.T) {
	c := newCloud(t)
	home(t)
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		serve.ServeHTTP(rec, r)
		var out cloudapi.ConnectOut
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Error(err)
		}
		out.Schema++
		w.Header().Set(cloudapi.HeaderAccess, rec.Header().Get(cloudapi.HeaderAccess))
		_ = json.NewEncoder(w).Encode(out)
	})
	code, _, err := c.accounts.NewAccessCode(c.user.ID, server.AccessRead)
	if err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "connect", c.url, "--code", code)
	if st := statusOf(t); st.Access != cloudapi.AccessRead {
		t.Errorf("%+v", st)
	}
}
