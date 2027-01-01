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
	"github.com/crispebble/orbit-mem/internal/i18n"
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
	if sent := c.requests(); !strings.Contains(sent, cloudapi.PathWrite) {
		t.Errorf("서버에 묻지 않았다: %s", sent)
	}
	// 알게 된 뒤에는 서버에 기억을 보내지 않는다: 아직 읽기 전용인지만 묻는다
	if out := mustSave(t, tl, cloudWork("알고 난 뒤의 사실")); out.Space != mcpserver.SpaceDevice {
		t.Errorf("%+v", out)
	}
	if sent := c.requests(); sent != cloudapi.PathDevices+" " {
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

// 답을 받지 못한 쓰기는 서버에 이미 적혔을 수 있다: 그 뒤에 읽기 전용이 돼도 목록에 두고, 이 기기에 또 적지 않는다.
func TestCloudReadOnly_답을_못_받은_뒤의_거절은_줄을_지우지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	device := statusOf(t).Device
	serve := c.http.Config.Handler
	lost := false
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathWrite && !lost {
			lost = true
			serve.ServeHTTP(httptest.NewRecorder(), r)
			if err := c.accounts.SetAccess(c.user.ID, device, server.AccessRead); err != nil {
				t.Error(err)
			}
			panic(http.ErrAbortHandler)
		}
		serve.ServeHTTP(w, r)
	})
	mustWait(t, tl, cloudWork("답이 끊긴 사실"))
	runOK(t, "", "cloud", "sync")
	if n := len(mustList(t, local)); n != 0 || len(c.memories(t)) != 1 || len(listLines(t)) != 1 {
		t.Errorf("이 기기에 %d개, 줄 %+v", n, listLines(t))
	}
	c.setAccess(t, server.AccessWrite)
	runOK(t, "", "cloud", "sync")
	if n := len(c.memories(t)); n != 1 || len(listLines(t)) != 0 {
		t.Errorf("다시 쓸 수 있게 된 뒤 서버에 %d개, 줄 %+v", n, listLines(t))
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
	if code == 0 || !strings.Contains(errOut, "nothing was changed") || strings.Contains(errOut, "run it again") {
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

// 올리기는 여러 요청으로 간다: 앞의 것이 받아진 뒤의 거절은 아무것도 바뀌지 않았다고 말하지 않는다.
func TestCloudReadOnly_올리는_도중에_읽기_전용이_되면_일부가_갔을_수_있다고_한다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	first := mustSave(t, tl, fact("먼저 올릴 사실", "user"))
	second := fact("이어 올릴 사실", "user")
	second.Links = []mcpserver.LinkIn{{ID: first.Memory.ID}}
	mustSave(t, tl, second)
	runOK(t, "", "cloud", "add", "--all")
	device := statusOf(t).Device
	serve, imports := c.http.Config.Handler, 0
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathImport {
			if imports++; imports == 2 { // 기억 다음의 연결
				if err := c.accounts.SetAccess(c.user.ID, device, server.AccessRead); err != nil {
					t.Error(err)
				}
			}
		}
		serve.ServeHTTP(w, r)
	})
	_, errOut, code := run(t, "", "cloud", "push", "--yes")
	if code == 0 || !strings.Contains(errOut, "may already be in the cloud") || strings.Contains(errOut, "nothing was changed") {
		t.Errorf("%d %s", code, errOut)
	}
	if imports != 2 || len(c.memories(t)) != 2 || len(mustList(t, local)) != 2 {
		t.Errorf("요청 %d, 서버 %d, 이 기기 %d", imports, len(c.memories(t)), len(mustList(t, local)))
	}
}

func keyed(title, key string) mcpserver.SaveIn {
	in := cloudWork(title)
	in.IdempotencyKey = key
	return in
}

// othersStayLocal checks that a key the server may have does not keep other saves from this device.
func othersStayLocal(t *testing.T, tl mcpserver.Tools) {
	t.Helper()
	for _, in := range []mcpserver.SaveIn{keyed("다른 키의 사실", "k-other"), cloudWork("키 없는 사실")} {
		if out := mustSave(t, tl, in); out.Space != mcpserver.SpaceDevice {
			t.Errorf("%s: %+v", in.Title, out)
		}
	}
}

// 한 키는 두 곳을 통틀어 한 번만 저장된다: 서버에 적혔는지 모르는 키는 읽기 전용이 된 뒤에도 이 기기에 저장하지 않는다.
func TestCloudReadOnly_답을_못_받은_키는_다시_불러도_이_기기에_적지_않는다(t *testing.T) {
	for name, lose := range map[string]int{"다시 보낸 것이 거절됨": 1, "두 번 다 답이 없음": 2} {
		t.Run(name, func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add")
			tl, local := ai(t)
			device := statusOf(t).Device
			serve, calls := c.http.Config.Handler, 0
			c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == cloudapi.PathWrite {
					if calls++; calls <= lose {
						serve.ServeHTTP(httptest.NewRecorder(), r)
						if lose == 1 {
							if err := c.accounts.SetAccess(c.user.ID, device, server.AccessRead); err != nil {
								t.Error(err)
							}
						}
						panic(http.ErrAbortHandler)
					}
				}
				serve.ServeHTTP(w, r)
			})
			in := keyed("답이 끊긴 사실", "k-lost")
			refused := func(when, want string) {
				t.Helper()
				if out, err := tl.Save(in); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %+v %v", when, out, err)
				}
				if got := localMemories(t, local); len(got) != 0 {
					t.Fatalf("%s: 이 기기에도 적었다: %v", when, got)
				}
			}
			unsure := func(when string) { t.Helper(); refused(when, "check with memory_find") }
			first := mustWait(t, tl, in)
			if again := mustWait(t, tl, in); again.Memory.ID != first.Memory.ID || len(localMemories(t, local)) != 0 {
				t.Errorf("바로 다시: %+v", again)
			}
			minuteLater(t)
			if lose == 1 {
				unsure("모르고 다시")
				// 서버가 답했으니 확인할 수 있게 사본을 받아 둔다
				if found, err := tl.Find(mcpserver.FindIn{Query: "답이 끊긴 사실"}); err != nil || len(found.Items) != 1 {
					t.Errorf("%+v %v", found, err)
				}
			} else {
				mustWait(t, tl, in)
				minuteLater(t)
				c.setAccess(t, server.AccessRead)
				unsure("읽기 전용이 된 뒤")
			}
			unsure("알고 다시")
			othersStayLocal(t, tl)
			if n := len(c.memories(t)); n != 1 {
				t.Errorf("서버의 기억 %d개", n)
			}
			runOK(t, "", "disconnect", "--drop", "--unsent")
			if _, err := os.Stat(filepath.Join(string(cloudDir()), "sent.json")); !os.IsNotExist(err) {
				t.Errorf("끊었는데 남았다: %v", err)
			}
		})
	}
}

func TestCloudReadOnly_한_키는_두_곳을_통틀어_한_번만_저장된다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	there := keyed("서버에 저장한 사실", "k-there")
	mustSave(t, tl, there)
	c.setAccess(t, server.AccessRead)
	// 처음부터 거절된 키는 서버에 없다: 이 기기에 저장하고, 다시 부르면 그것을 답한다
	here := keyed("거절된 뒤 이 기기에 저장한 사실", "k-here")
	first := mustSave(t, tl, here)
	if again := mustSave(t, tl, here); first.Space != mcpserver.SpaceDevice || again.Memory.ID != first.Memory.ID {
		t.Errorf("%+v %+v", first, again)
	}
	if out, err := tl.Save(there); err == nil || !strings.Contains(err.Error(), "already saved in the cloud") {
		t.Errorf("서버에 있는 것을 또 저장했다: %+v %v", out, err)
	}
	c.setAccess(t, server.AccessWrite)
	runOK(t, "", "cloud", "sync")
	if again := mustSave(t, tl, here); again.Space != mcpserver.SpaceDevice || again.Memory.ID != first.Memory.ID {
		t.Errorf("이 기기에 있는 것을 서버에 또 저장했다: %+v", again)
	}
	if len(c.memories(t)) != 1 || len(mustList(t, local)) != 1 {
		t.Errorf("서버 %d, 이 기기 %v", len(c.memories(t)), localMemories(t, local))
	}
}

func TestCloudReadOnly_거절된_연결은_거절만_알린다(t *testing.T) {
	c, _ := connectedHome(t)
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	if err := c.accounts.Revoke(c.user.ID, statusOf(t).Device); err != nil {
		t.Fatal(err)
	}
	run(t, "", "cloud", "sync")
	if note := startNote(t, "s-revoked"); !strings.Contains(note, "refuses this device") || strings.Contains(note, readOnlyText) {
		t.Errorf("%s", note)
	}
}

func TestCloudReadOnly_빼기는_새_기억이_클라우드로_간다고_말하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--personal", "repo")
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	out := runOK(t, "", "cloud", "remove", "--personal")
	if !strings.Contains(out, readOnlyText) || strings.Contains(out, "saved to the cloud:") || strings.Contains(out, "from now on") {
		t.Errorf("%s", out)
	}
	if st := statusOf(t); st.Choice.Personal || len(st.Choice.Scopes) != 1 {
		t.Errorf("%+v", st.Choice)
	}
}

func TestCloudReadOnly_기기_목록은_볼_수_없다고_한다(t *testing.T) {
	c, _ := connectedHome(t)
	c.setAccess(t, server.AccessRead)
	_, errOut, code := run(t, "", "cloud", "devices")
	if code == 0 || !strings.Contains(errOut, "cannot see the list of devices") || strings.Contains(errOut, "nothing was changed") {
		t.Errorf("%d %s", code, errOut)
	}
}

// 연결하지 않은 컴퓨터는 앞선 것과 같은 차례로 확인하고 알린다.
func TestSave_연결하지_않은_컴퓨터의_확인_차례(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	home(t)
	tl, _ := ai(t)
	bad := fact("없는 것을 잇는 사실", "user")
	bad.Links = []mcpserver.LinkIn{{ID: "m-000000000000"}}
	bad.Aliases = []string{"ghp_abcdefghijklmnopqrstuvwxyz0123456789"}
	bad.Kind = "없는 종류"
	if _, err := tl.Save(bad); err == nil || !strings.Contains(err.Error(), "m-000000000000") {
		t.Errorf("연결을 먼저 본다: %v", err)
	}
	long := fact("긴 재검토 주기의 사실", "user")
	long.ReviewAfterDays = 3000
	warns := strings.Join(mustSave(t, tl, long).Warnings, "\n")
	if user, review := strings.Index(warns, "user: "), strings.Index(warns, "reviewAfterDays"); user < 0 || review < 0 || user > review {
		t.Errorf("경고 차례:\n%s", warns)
	}
}

// 공개 주소가 없는 서버에는 웹도 login도 없다: 권한은 서버의 명령으로 바꾼다.
func TestCloudReadOnly_Connect_웹이_없는_서버는_서버_명령을_알린다(t *testing.T) {
	c := newCloud(t)
	home(t)
	code, _, err := c.accounts.NewAccessCode(c.user.ID, server.AccessRead)
	if err != nil {
		t.Fatal(err)
	}
	out := runOK(t, "", "connect", c.url, "--code", code)
	id := account(t).Device
	if !strings.Contains(out, i18n.T("cli.cloud.pick.read_only_no_web", id)) || strings.Contains(out, i18n.T("cli.cloud.pick.read_only", c.url)) {
		t.Errorf("%s", out)
	}
	// 알린 대로 하면 쓸 수 있게 된다
	if err := c.accounts.SetAccess(c.user.ID, id, server.AccessWrite); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "sync")
	if st := statusOf(t); st.Access != cloudapi.AccessWrite {
		t.Errorf("%+v", st)
	}
}
