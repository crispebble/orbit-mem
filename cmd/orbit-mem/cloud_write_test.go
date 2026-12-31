package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/project"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const testRepo = "github.com/acme/shop"

// connected is a home connected to a new server, whose session folder is a clone of testRepo.
func connectedHome(t *testing.T) (*testCloud, string) {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c := newCloud(t)
	home(t)
	dir := filepath.Join(t.TempDir(), "shop")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = https://" + testRepo + ".git\n"} {
		if err := os.WriteFile(filepath.Join(dir, ".git", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, ".git", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := project.Resolve(dir).Scope; got != "project:"+testRepo {
		t.Fatalf("시험 저장소의 범위 %q", got)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", dir)
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	return c, dir
}

// ai are the tools as an AI's MCP server has them.
func ai(t *testing.T) (mcpserver.Tools, *memory.Store) {
	t.Helper()
	s := seed(t)
	o := mcpOptions(sessionProject(), memory.ActorAI, nil)
	o.Session = "s-1"
	return mcpserver.NewTools(s, o), s
}

func fact(title, applies string) mcpserver.SaveIn {
	return mcpserver.SaveIn{Kind: memory.KindFact, Title: title, Body: title, AppliesTo: applies, Source: mcpserver.SourceIn{Kind: memory.SourceWork}}
}

func mustSave(t *testing.T, tl mcpserver.Tools, in mcpserver.SaveIn) mcpserver.SaveOut {
	t.Helper()
	out, err := tl.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// 고르지 않은 기억은 요청에 하나도 들어가지 않는다.
func TestCloudWrite_고른_것만_서버로_간다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	c.requests()
	for _, in := range []mcpserver.SaveIn{fact("비공개 하나", "user"), fact("비공개 둘", "repo"), fact("비공개 셋", "product:shop"), fact("비공개 넷", "product:?")} {
		if out := mustSave(t, tl, in); out.Space != mcpserver.SpaceDevice {
			t.Errorf("%s: 공간 %q", in.Title, out.Space)
		}
	}
	if got := c.requests(); got != "" {
		t.Errorf("고르지 않았는데 보냈다: %s", got)
	}
	runOK(t, "", "cloud", "add") // 이 폴더의 저장소
	in := cloudWork("주문 번호는 열두 자리다")
	out := mustSave(t, tl, in)
	if out.Space != mcpserver.SpaceCloud || out.Memory.Scope != "project:"+testRepo || out.ChangeID == "" {
		t.Errorf("%+v", out)
	}
	mustSave(t, tl, fact("비공개 다섯", "user"))
	mustSave(t, tl, fact("비공개 여섯", "repo:github.com/acme/other"))
	sent := c.requests()
	if !strings.Contains(sent, in.Title) || strings.Contains(sent, "비공개") {
		t.Errorf("보낸 것: %s", sent)
	}
	if dir := os.Getenv("CLAUDE_PROJECT_DIR"); strings.Contains(sent, dir) {
		t.Errorf("저장소 기억에 이 기기의 경로를 보냈다: %s", sent)
	}
	if n := len(c.memories(t)); n != 1 {
		t.Errorf("서버의 기억 %d개", n)
	}
	if n := len(mustList(t, local)); n != 6 {
		t.Errorf("이 기기의 기억 %d개", n)
	}
	// 호스트 계약의 call도 같은 길로 간다
	c.requests()
	args := `{"kind":"fact","title":"계약으로 저장한 사실","appliesTo":"repo","source":{"kind":"work"}}`
	if out := runOK(t, args, "tool", "memory_save", "--host", "claude", "--session", "s-9"); !strings.Contains(out, `"space": "cloud"`) && !strings.Contains(out, `"space":"cloud"`) {
		t.Errorf("host call: %s", out)
	}
	if sent := c.requests(); !strings.Contains(sent, "계약으로 저장한 사실") {
		t.Errorf("보낸 것: %s", sent)
	}
	runOK(t, "", "cloud", "add", "--personal", "product:shop")
	c.requests()
	var id, change string
	for _, in := range []mcpserver.SaveIn{fact("모든 일의 사실", "user"), fact("제품의 사실", "product:shop")} {
		out := mustSave(t, tl, in)
		if out.Space != mcpserver.SpaceCloud {
			t.Errorf("%s: 공간 %q", in.Title, out.Space)
		}
		id, change = out.Memory.ID, out.ChangeID
	}
	body := "고친 글"
	if _, err := tl.Update(mcpserver.UpdateIn{ID: id, Body: &body}); err != nil {
		t.Fatal(err)
	}
	if _, err := tl.Revert(mcpserver.RevertIn{Change: change}); err != nil && !strings.Contains(err.Error(), "changed again") {
		t.Fatal(err)
	}
	if sent := c.requests(); !strings.Contains(sent, body) || strings.Contains(sent, os.Getenv("CLAUDE_PROJECT_DIR")) || strings.Contains(sent, `"where"`) {
		t.Errorf("폴더에 묶이지 않은 기억의 요청에 이 기기의 폴더가 있다: %s", sent)
	}
	runOK(t, "", "cloud", "remove", "--personal", "repo")
	if st := statusOf(t); st.Choice.Personal || !slices.Equal(st.Choice.Scopes, []string{"product:shop"}) {
		t.Errorf("고른 것 %+v", st.Choice)
	}
	if out := mustSave(t, tl, cloudWork("뺀 뒤의 사실")); out.Space != mcpserver.SpaceDevice {
		t.Errorf("뺐는데 서버로 갔다")
	}
	if _, _, code := run(t, "", "cloud", "add", "repo:/home/me/notes"); code == 0 {
		t.Error("폴더를 골랐다")
	}
}

// cloudWork is a fact of this folder's repository. It says so: a folder under the temporary one is not a repository by default.
func cloudWork(title string) mcpserver.SaveIn { return fact(title, "repo") }

func TestCloudWrite_모두면_폴더_기억도_이_기기의_이름으로_간다(t *testing.T) {
	c, dir := connectedHome(t)
	runOK(t, "", "cloud", "add", "--all")
	tl, _ := ai(t)
	out := mustSave(t, tl, fact("이 폴더에서만 쓰는 사실", "product:?"))
	if dev := statusOf(t).Device; out.Space != mcpserver.SpaceCloud || !strings.HasPrefix(out.Memory.Project, "@"+dev+"/") || !strings.HasSuffix(out.Memory.Project, filepath.Base(dir)) {
		t.Errorf("%+v", out.Memory)
	}
	found, err := tl.Find(mcpserver.FindIn{Query: "폴더에서만 쓰는 사실"})
	if err != nil || len(found.Items) != 1 {
		t.Errorf("%+v %v", found, err)
	}
	if n := len(c.memories(t)); n != 1 {
		t.Errorf("서버의 기억 %d개", n)
	}
}

func TestCloudWrite_찾고_읽고_고치고_되돌린다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	mine := mustSave(t, tl, cloudWork("배포는 스크립트로 한다"))
	runOK(t, "", "cloud", "add")
	theirs := mustSave(t, tl, cloudWork("배포는 두 사람이 확인한다"))
	found, err := tl.Find(mcpserver.FindIn{Query: "배포"})
	if err != nil || len(found.Items) != 2 {
		t.Fatalf("%+v %v", found, err)
	}
	got, err := tl.Get(mcpserver.GetIn{IDs: []string{mine.Memory.ID, theirs.Memory.ID}, History: true})
	if err != nil || got.Items[0].Space != "" || got.Items[1].Space != mcpserver.SpaceCloud || got.History[theirs.Memory.ID][0].ChangeID != theirs.ChangeID {
		t.Fatalf("%+v %v", got, err)
	}
	// 고른 것이 달라져도 있는 곳에서 고친다
	runOK(t, "", "cloud", "remove")
	c.requests()
	body := "배포는 두 사람이 확인하고 기록한다"
	up, err := tl.Update(mcpserver.UpdateIn{ID: theirs.Memory.ID, Body: &body})
	if err != nil || up.Space != mcpserver.SpaceCloud || up.Memory.Body != body || up.Memory.Version != 2 {
		t.Fatalf("%+v %v", up, err)
	}
	private := "비공개 배포 방법"
	if up, err := tl.Update(mcpserver.UpdateIn{ID: mine.Memory.ID, Body: &private}); err != nil || up.Space != mcpserver.SpaceDevice {
		t.Fatalf("%+v %v", up, err)
	}
	if _, err := tl.Update(mcpserver.UpdateIn{ID: "m-000000000000", Body: &private}); err == nil {
		t.Error("없는 기억을 고쳤다")
	}
	if sent := c.requests(); strings.Contains(sent, private) {
		t.Errorf("이 기기의 글을 보냈다: %s", sent)
	}
	if _, err := tl.Revert(mcpserver.RevertIn{Change: up.ChangeID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := tl.Get(mcpserver.GetIn{IDs: []string{theirs.Memory.ID}}); got.Items[0].Body != theirs.Memory.Body {
		t.Errorf("되돌린 뒤 %q", got.Items[0].Body)
	}
	// 세션 하나의 변경이 두 곳에 있다
	if _, err := tl.Revert(mcpserver.RevertIn{Session: "s-1"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range append(c.memories(t), mustList(t, local)...) {
		if m.State == memory.StateCurrent {
			t.Errorf("세션을 되돌렸는데 남았다: %s", m.Title)
		}
	}
}

func TestCloudWrite_비밀값은_보내기_전에_막거나_가린다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--all")
	tl, _ := ai(t)
	ok := mustSave(t, tl, cloudWork("결제 서버의 주소는 내부망이다"))
	const secret = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	c.requests()
	in := cloudWork("결제 서버 토큰")
	in.Body = "토큰은 " + secret
	if _, err := tl.Save(in); err == nil {
		t.Error("비밀값을 저장했다")
	}
	body := in.Body
	if _, err := tl.Update(mcpserver.UpdateIn{ID: ok.Memory.ID, Body: &body}); err == nil {
		t.Error("비밀값으로 고쳤다")
	}
	in = cloudWork("결제 서버는 토큰을 받는다")
	in.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "토큰은 " + secret + "야"}
	if _, err := tl.Save(in); err == nil {
		t.Error("비밀값이 든 말을 저장했다")
	}
	in.Source = mcpserver.SourceIn{Kind: memory.SourceCommand, Ref: "curl -H 'Authorization: Bearer " + secret + "'"}
	_, _ = tl.Save(in) // 막든 가리든 나가지 않으면 된다
	if sent := c.requests(); strings.Contains(sent, secret) {
		t.Errorf("비밀값이 나갔다: %s", sent)
	}
}

// listLines are the lines of the list of what goes to the server.
func listLines(t *testing.T) []cloud.Queued {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	d := cloudDir()
	a, _, err := d.Account()
	if err != nil {
		t.Fatal(err)
	}
	w, err := d.OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	out, err := w.List(a.Device, cloud.StateWaiting, cloud.StateSent, cloud.StateRefused)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// has says whether the store at path holds a memory of the title.
func has(t *testing.T, path, title string) bool {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, _, err := memory.OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return slices.ContainsFunc(mustList(t, s), func(m memory.Memory) bool { return m.Title == title })
}

// mustWait saves what cannot be sent now: it is answered as saved, and as not at the server yet.
func mustWait(t *testing.T, tl mcpserver.Tools, in mcpserver.SaveIn) mcpserver.SaveOut {
	t.Helper()
	out, err := tl.Save(in)
	if err != nil || !out.Saved || out.Memory.Title != in.Title || out.Space != mcpserver.SpaceCloud ||
		!strings.Contains(out.Unsent, "not on the server yet") || !strings.Contains(out.Unsent, "other computers do not see it") {
		t.Fatalf("%+v %v", out, err)
	}
	return out
}

// minuteLater ends the time in which a server that was out of reach is not asked again.
func minuteLater(t *testing.T) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	w, err := cloudDir().OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.SetMeta(cloud.MetaAway, ""); err != nil {
		t.Fatal(err)
	}
}

func TestCloudWrite_서버에_닿지_못해도_저장하고_찾고_이어지면_한_번_적힌다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, local := ai(t)
	// 하고 나서 답이 끊기면 줄이 남고, 다시 보내 한 번만 적힌다
	c.lose = 1
	if out := mustWait(t, tl, cloudWork("답이 끊긴 사실")); !strings.Contains(out.Unsent, "do not save or change the same thing again") {
		t.Errorf("다시 하지 말라고 하지 않는다: %q", out.Unsent)
	}
	if n := len(listLines(t)); n != 1 || has(t, cloudDir().DB(), "답이 끊긴 사실") {
		t.Errorf("줄 %d개", n)
	}
	runOK(t, "", "cloud", "sync")
	if n := len(c.memories(t)); n != 1 || len(listLines(t)) != 0 || !has(t, cloudDir().DB(), "답이 끊긴 사실") {
		t.Errorf("서버의 기억 %d개, 줄 %+v", n, listLines(t))
	}
	c.http.Close()
	unsent := mustWait(t, tl, cloudWork("못 보낸 사실")).Memory.ID
	if n := len(mustList(t, local)); n != 0 || has(t, cloudDir().DB(), "못 보낸 사실") {
		t.Errorf("이 기기에 대신 적었다: %d개", n)
	}
	if got := listLines(t); len(got) != 1 || !strings.Contains(string(got[0].Request), "못 보낸 사실") {
		t.Errorf("줄 %+v", got)
	}
	// 못 보낸 것과 받아 둔 것을 함께 읽고, 못 보낸 것에만 표시가 있다
	found, err := tl.Find(mcpserver.FindIn{Query: "사실"})
	if err != nil || len(found.Items) != 2 {
		t.Fatalf("%+v %v", found, err)
	}
	for _, it := range found.Items {
		if it.Unsent != (it.ID == unsent) {
			t.Errorf("%+v", it)
		}
	}
	if got, err := tl.Get(mcpserver.GetIn{IDs: []string{unsent}}); err != nil || !got.Items[0].Unsent || got.Items[0].Title != "못 보낸 사실" {
		t.Errorf("%+v %v", got, err)
	}
	// 고른 것을 읽지 못하면 어디에 둘지 모르므로 적지 않는다
	if err := os.WriteFile(filepath.Join(string(cloudDir()), "choice.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tl.Save(fact("갈 곳 모를 사실", "user")); err == nil {
		t.Error("고른 것을 읽지 못했는데 저장했다")
	}
}

// lostHour leaves a save in the list whose only try was an hour ago.
func lostHour(t *testing.T, c *testCloud, tl mcpserver.Tools, title string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	c.lose = 1
	mustWait(t, tl, cloudWork(title))
	w, err := cloudDir().OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Now = func() time.Time { return time.Now().Add(-time.Hour) }
	for _, q := range listLines(t) {
		if err := errors.Join(w.Tried(q.Seq, "x", false), w.SetMeta(cloud.MetaAway, "")); err != nil {
			t.Fatal(err)
		}
	}
}

// 훅은 방금 받았어도 보낼 것이 있으면 뒤에서 보내기를 띄우고, 그 명령이 보내고 받는다.
func TestCloudWrite_남은_줄은_훅이_띄운_명령이_보낸다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, _ := ai(t)
	var started []string
	old := startBackground
	t.Cleanup(func() { startBackground = old })
	startBackground = func(args ...string) error {
		if args[0] == "cloud" {
			started = append(started, strings.Join(args, " "))
		}
		return nil
	}
	hook := func() {
		run(t, `{"cwd":"/tmp","session_id":"s-1","hook_event_name":"UserPromptSubmit","prompt":"배포 해도 돼?"}`, "hook", "prompt")
	}
	if hook(); len(started) != 0 {
		t.Fatalf("보낼 것도 받을 것도 없는데 띄운다: %v", started)
	}
	lostHour(t, c, tl, "답이 끊긴 사실")
	if hook(); !slices.Equal(started, []string{"cloud sync --auto"}) {
		t.Fatalf("%v", started)
	}
	runOK(t, "", "cloud", "sync", "--auto")
	if n := len(c.memories(t)); n != 1 || len(listLines(t)) != 0 || !has(t, cloudDir().DB(), "답이 끊긴 사실") {
		t.Errorf("서버의 기억 %d개, 줄 %+v", n, listLines(t))
	}
	if hook(); len(started) != 1 {
		t.Errorf("다 보냈는데 띄운다: %v", started)
	}
	// 한 번 돌고 끝나는 명령의 쓰기도 앞에 남은 것을 뒤에서 보내게 한다
	lostHour(t, c, tl, "또 끊긴 사실")
	started = nil
	runOK(t, `{"kind":"fact","title":"명령으로 저장한 사실","appliesTo":"repo","source":{"kind":"work"}}`, "tool", "memory_save", "--host", "claude", "--session", "s-9")
	if !slices.Equal(started, []string{"cloud sync --auto"}) {
		t.Errorf("%v", started)
	}
	// 사람의 명령도 그렇다
	runOK(t, "", "cloud", "sync")
	out := mustSave(t, tl, cloudWork("사람이 되돌릴 사실"))
	lostHour(t, c, tl, "셋째로 끊긴 사실")
	started = nil
	runOK(t, "", "revert", out.ChangeID)
	if !slices.Equal(started, []string{"cloud sync --auto"}) {
		t.Errorf("%v", started)
	}
}

// MCP 프로세스는 남은 줄을 스스로 보내고, 보내는 중이라도 연결이 닫히면 끝난다.
func TestCloudWrite_MCP_프로세스가_남은_줄을_보내고_끝난다(t *testing.T) {
	c, _ := connectedHome(t)
	testtier.Heavy(t, "go build, 하위 프로세스")
	runOK(t, "", "cloud", "add")
	tl, _ := ai(t)
	bin := filepath.Join(t.TempDir(), "orbit-mem")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	mcp := func() (stop func()) {
		cmd := exec.Command(bin, "mcp")
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return func() {
			in.Close()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				t.Error("연결을 닫았는데 끝나지 않는다")
			}
		}
	}
	lostHour(t, c, tl, "답이 끊긴 사실")
	stop := mcp()
	for deadline := time.Now().Add(20 * time.Second); len(listLines(t)) != 0 && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	stop()
	if n := len(c.memories(t)); n != 1 || len(listLines(t)) != 0 {
		t.Errorf("서버의 기억 %d개, 줄 %+v", n, listLines(t))
	}
	lostHour(t, c, tl, "또 끊긴 사실")
	asked := make(chan struct{}, 10)
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathWrite { // 답하지 않는 서버
			_, _ = io.Copy(io.Discard, r.Body)
			asked <- struct{}{}
			<-r.Context().Done()
			return
		}
		serve.ServeHTTP(w, r)
	})
	stop = mcp()
	select {
	case <-asked:
	case <-time.After(20 * time.Second):
		t.Error("보내지 않는다")
	}
	stop()
	if got := listLines(t); len(got) != 1 || got[0].State != cloud.StateWaiting {
		t.Errorf("줄 %+v", got)
	}
}

var anyID = regexp.MustCompile(`[lm]-[0-9a-f]{12}`)

// whatIs is what a step that gave err left in the store that open gives, with names in the place of the ids.
func whatIs(t *testing.T, open func() (*memory.Store, memory.SchemaInfo, error), step string, err error, names *strings.Replacer) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, _, oerr := open()
	if oerr != nil {
		t.Fatal(oerr)
	}
	defer s.Close()
	var state []string
	for _, m := range mustList(t, s) {
		links := 0
		if whole, err := s.Get(m.ID); err == nil {
			links = len(whole.Links)
		}
		state = append(state, names.Replace(fmt.Sprintf("%s(%s %s v%d pin=%v links=%d by=%s %s)", m.Title, m.State, m.Body, m.Version, m.Pinned, links, m.SupersededBy, m.Scope)))
	}
	slices.Sort(state)
	said := ""
	if err != nil {
		said = err.Error()
	}
	return anyID.ReplaceAllString(step+": "+names.Replace(said)+"\n  "+strings.Join(state, "\n  "), "<id>")
}

func openAt(path string) func() (*memory.Store, memory.SchemaInfo, error) {
	return func() (*memory.Store, memory.SchemaInfo, error) { return memory.OpenRead(path) }
}

// writer is what an AI writes with, whichever way it calls the tools.
type writer interface {
	Save(mcpserver.SaveIn) (mcpserver.SaveOut, error)
	Update(mcpserver.UpdateIn) (mcpserver.MemoryOut, error)
	Revert(mcpserver.RevertIn) (mcpserver.RevertOut, error)
}

// world is what the steps of everyWrite have made so far.
type world struct {
	tl  writer
	ids map[string]string // 제목 → id
	ch  map[string]string // 단계 → 변경
}

type writeStep struct {
	name string
	do   func(w *world) (string, error)
}

// take does a step and says what it left in the store.
func (w *world) take(t *testing.T, open func() (*memory.Store, memory.SchemaInfo, error), step writeStep) string {
	t.Helper()
	ch, err := step.do(w)
	w.ch[step.name] = ch
	return whatIs(t, open, step.name, err, w.names())
}

// names puts the titles in the place of the ids.
func (w *world) names() *strings.Replacer {
	var pairs []string
	for title, id := range w.ids {
		pairs = append(pairs, id, "<"+title+">")
	}
	return strings.NewReplacer(pairs...)
}

func newWorld(tl writer) *world {
	return &world{tl: tl, ids: map[string]string{}, ch: map[string]string{"저장을 되돌린 것": "l-000000000000"}}
}

// everyWrite is every kind of write a tool makes, one after another.
func everyWrite() []writeStep {
	quoted := func(title, topic string) mcpserver.SaveIn {
		return mcpserver.SaveIn{Kind: memory.KindRule, Title: title, Body: title, Topic: topic, AppliesTo: "user",
			Source: mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: title}}
	}
	learned := func(title, topic string) mcpserver.SaveIn {
		in := fact(title, "user")
		in.Topic = topic
		return in
	}
	save := func(in mcpserver.SaveIn, change func(w *world, in *mcpserver.SaveIn)) func(w *world) (string, error) {
		return func(w *world) (string, error) {
			if change != nil {
				change(w, &in)
			}
			out, err := w.tl.Save(in)
			if err == nil {
				w.ids[in.Title] = out.Memory.ID
			}
			return out.ChangeID, err
		}
	}
	update := func(title string, change func(w *world, in *mcpserver.UpdateIn)) func(w *world) (string, error) {
		return func(w *world) (string, error) {
			in := mcpserver.UpdateIn{ID: w.ids[title]}
			change(w, &in)
			out, err := w.tl.Update(in)
			return out.ChangeID, err
		}
	}
	action := func(name string) func(*world, *mcpserver.UpdateIn) {
		return func(_ *world, in *mcpserver.UpdateIn) { in.Action = name }
	}
	text := func(s string) *string { return &s }
	revert := func(step string) func(w *world) (string, error) {
		return func(w *world) (string, error) {
			_, err := w.tl.Revert(mcpserver.RevertIn{Change: w.ch[step]})
			return "", err
		}
	}
	return []writeStep{
		{"새 규칙", save(quoted("첫 규칙", "배포"), nil)},
		{"새 사실", save(learned("첫 사실", ""), nil)},
		{"같은 제목", save(func() mcpserver.SaveIn { in := learned("첫 사실", ""); in.Body = "더 새 글"; return in }(), nil)},
		{"같은 주제", save(quoted("둘째 규칙", "배포"), nil)},
		{"대체", save(quoted("셋째 규칙", "검사"), func(w *world, in *mcpserver.SaveIn) { in.Supersedes = []string{w.ids["첫 사실"]} })},
		{"연결한 저장", save(learned("이은 사실", ""), func(w *world, in *mcpserver.SaveIn) { in.Links = []mcpserver.LinkIn{{ID: w.ids["셋째 규칙"]}} })},
		{"고침", update("이은 사실", func(_ *world, in *mcpserver.UpdateIn) { in.Body = text("고친 글") })},
		{"버전을 준 고침", update("이은 사실", func(_ *world, in *mcpserver.UpdateIn) { in.Body, in.ExpectedVersion = text("또 고친 글"), 2 })},
		{"어긋난 버전", update("이은 사실", func(_ *world, in *mcpserver.UpdateIn) { in.Body, in.ExpectedVersion = text("안 될 글"), 1 })},
		{"핵심으로", update("셋째 규칙", action("pin"))},
		{"핵심에서", update("셋째 규칙", action("unpin"))},
		{"확인", update("셋째 규칙", action("reviewed"))},
		{"연결만", update("둘째 규칙", func(w *world, in *mcpserver.UpdateIn) { in.Link = []mcpserver.LinkIn{{ID: w.ids["이은 사실"]}} })},
		{"연결만 뗌", update("둘째 규칙", func(w *world, in *mcpserver.UpdateIn) {
			in.Unlink = []mcpserver.UnlinkIn{{ID: w.ids["이은 사실"], Reason: "상관없다"}}
		})},
		{"앞 버전으로", update("이은 사실", func(_ *world, in *mcpserver.UpdateIn) { in.Action, in.Version = "restore", 1 })},
		{"치움", update("이은 사실", action("remove"))},
		{"치운 것 되살림", update("이은 사실", func(_ *world, in *mcpserver.UpdateIn) { in.Action, in.Version = "restore", 2 })},
		{"자리가 있는 되살림", update("첫 규칙", func(_ *world, in *mcpserver.UpdateIn) { in.Action, in.Version = "restore", 1 })},
		{"폴더의 규칙", save(func() mcpserver.SaveIn { in := quoted("저장소 규칙", "배포"); in.AppliesTo = "repo"; return in }(), nil)},
		{"자리로 옮김", update("저장소 규칙", func(_ *world, in *mcpserver.UpdateIn) { in.AppliesTo = "user" })},
		{"제품을 모르는 저장", save(func() mcpserver.SaveIn {
			in := quoted("제품의 규칙", "제품의 주제")
			in.AppliesTo = "product:?"
			return in
		}(), nil)},
		{"제품을 모르는 저장 다시", save(func() mcpserver.SaveIn {
			in := quoted("제품의 새 규칙", "제품의 주제")
			in.AppliesTo = "product:?"
			return in
		}(), nil)},
		{"제품을 모르는 같은 저장", save(func() mcpserver.SaveIn {
			in := quoted("제품의 새 규칙", "제품의 주제")
			in.AppliesTo = "product:?"
			return in
		}(), nil)},
		{"저장을 되돌림", revert("연결한 저장")},
		{"고침을 되돌림", revert("자리로 옮김")},
		{"자리를 가진 규칙", save(quoted("자리를 가진 규칙", "비운 자리"), nil)},
		{"자리를 비움", update("자리를 가진 규칙", func(_ *world, in *mcpserver.UpdateIn) { in.AppliesTo = "repo" })},
		{"빈 자리에 앉음", save(quoted("나중에 앉은 규칙", "비운 자리"), nil)},
		{"자리로 되돌림", revert("자리를 비움")},
		{"또 대체", save(quoted("넷째 규칙", "또 검사"), func(w *world, in *mcpserver.SaveIn) { in.Supersedes = []string{w.ids["셋째 규칙"]} })},
		{"또 대체를 되돌림", revert("또 대체")},
		{"대체될 규칙", save(quoted("대체될 규칙", "확인할 것"), nil)},
		{"대체하는 규칙", save(quoted("대체하는 규칙", "확인할 새것"), func(w *world, in *mcpserver.SaveIn) { in.Supersedes = []string{w.ids["대체될 규칙"]} })},
		{"대체한 것을 확인", update("대체하는 규칙", action("reviewed"))},
		{"확인한 대체를 되돌림", revert("대체하는 규칙")},
		{"없는 것을 고침", update("없는 것", func(_ *world, in *mcpserver.UpdateIn) { in.ID, in.Body = "m-000000000000", text("글") })},
		{"없는 것을 대체", save(learned("없는 것을 대체한 사실", ""), func(_ *world, in *mcpserver.SaveIn) { in.Supersedes = []string{"m-000000000000"} })},
		{"두 번 되돌림", revert("저장을 되돌린 것")},
		{"세션을 되돌림", func(w *world) (string, error) {
			_, err := w.tl.Revert(mcpserver.RevertIn{Session: "s-1"})
			return "", err
		}},
		{"되돌린 뒤의 저장", save(learned("첫 사실", ""), nil)},
	}
}

// 이어져 있으면 서버로 가는 쓰기도 이 컴퓨터에서와 같은 결과다: 바탕을 덜 실으면 서버가 「그새 바뀌었다」고 돌려보낸다.
func TestCloudWrite_이어져_있으면_모든_쓰기가_이_컴퓨터에서와_같게_된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	steps := everyWrite()
	run := func(there bool) (out []string) {
		_, _ = connectedHome(t)
		path := paths().DB()
		if there {
			runOK(t, "", "cloud", "add", "--all")
			path = cloudDir().DB()
		}
		tl, _ := ai(t)
		w := newWorld(tl)
		for _, step := range steps {
			out = append(out, w.take(t, openAt(path), step))
		}
		if there {
			if got := listLines(t); len(got) != 0 {
				t.Errorf("목록에 남았다: %+v", got)
			}
		}
		return out
	}
	want, got := run(false), run(true)
	for i := range steps {
		if got[i] != want[i] {
			t.Errorf("서버로 간 쓰기가 다르다\n이 컴퓨터: %s\n서버: %s", want[i], got[i])
		}
	}
}

var alikeSeeds = flag.Int("alike.seeds", 3, "seeds TestCloudWrite_이어져_있으면_무작위_쓰기도_같게_된다 runs")

// 이름을 댄 차례에 없는 것을 찾는다. 컴퓨터가 하나이고 이어져 있으면 「그새 바뀌었다」는 답은 언제나 바탕을 덜 실은 탓이다.
func TestCloudWrite_이어져_있으면_무작위_쓰기도_같게_된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const steps = 50
	run := func(seed int, there bool) (out []string) {
		connectedHome(t)
		path := paths().DB()
		if there {
			runOK(t, "", "cloud", "add", "--all")
			path = cloudDir().DB()
		}
		tl, _ := ai(t)
		rng := rand.New(rand.NewPCG(uint64(seed+3), 1))
		var ids, changes, names []string
		title := func() string { return []string{"가", "나", "다", "라", "마"}[rng.IntN(5)] }
		for n := range steps {
			var what, change, id string
			var err error
			at := 0
			if len(ids) > 0 {
				at = rng.IntN(len(ids))
				id = ids[at]
			}
			switch k := rng.IntN(16); {
			case k < 4 || len(ids) < 2:
				in := mcpserver.SaveIn{Kind: memory.KindRule, Title: title(), Body: fmt.Sprint("글", rng.IntN(4)), AppliesTo: "user",
					Topic: []string{"포트", "배포", "시험"}[rng.IntN(3)], Source: mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "말"}}
				if rng.IntN(3) == 0 {
					in.Kind, in.Topic = memory.KindFact, ""
				}
				if rng.IntN(3) == 0 && id != "" {
					in.Supersedes = []string{id}
				}
				what = fmt.Sprintf("저장 %s %q %d 대체 %v", in.Title, in.Topic, at, in.Supersedes != nil)
				var made mcpserver.SaveOut
				made, err = tl.Save(in)
				change = made.ChangeID
				if m := made.Memory.ID; err == nil && !slices.Contains(ids, m) {
					names = append(names, m, fmt.Sprintf("<%d>", len(ids)))
					ids = append(ids, m)
				}
			case k < 11:
				in := mcpserver.UpdateIn{ID: id}
				body, name, tags := fmt.Sprint("고친 글", rng.IntN(5)), title(), []string{"꼬리표"}
				version, other := 1+rng.IntN(3), ids[rng.IntN(len(ids))]
				switch what = []string{"본문", "꼬리표", "제목", "연결", "연결 뗌", "remove", "pin", "unpin", "reviewed", "restore", "restore"}[rng.IntN(11)]; what {
				case "본문":
					in.Body = &body
				case "꼬리표":
					in.Tags = &tags
				case "제목":
					in.Title = &name
				case "연결":
					in.Link = []mcpserver.LinkIn{{ID: other}}
				case "연결 뗌":
					in.Unlink = []mcpserver.UnlinkIn{{ID: other, Reason: "까닭"}}
				case "restore":
					in.Action, in.Version = what, version
				default:
					in.Action = what
				}
				what = fmt.Sprintf("고침 %d %s %d", at, what, version)
				var made mcpserver.MemoryOut
				made, err = tl.Update(in)
				change = made.ChangeID
			case k < 15 && len(changes) > 0:
				back := len(changes) - 1 - rng.IntN(min(len(changes), 4))
				what = fmt.Sprint("되돌리기 ", back)
				var did mcpserver.RevertOut
				did, err = tl.Revert(mcpserver.RevertIn{Change: changes[back]})
				change = did.ChangeID
			default:
				what = "세션 되돌리기"
				var did mcpserver.RevertOut
				did, err = tl.Revert(mcpserver.RevertIn{Session: "s-1"})
				change = did.ChangeID
			}
			if change != "" {
				changes = append(changes, change)
			}
			out = append(out, whatIs(t, openAt(path), fmt.Sprintf("%d %s", n, what), err, strings.NewReplacer(names...)))
			if there && err != nil && strings.Contains(err.Error(), cloud.ErrChangedThere.Error()) {
				t.Errorf("씨앗 %d: 혼자 쓰는데 그새 바뀌었다고 한다: %s", seed, out[n])
			}
		}
		return out
	}
	same := 0
	for seed := range *alikeSeeds {
		want, got := run(seed, false), run(seed, true)
		for i := range want {
			if got[i] == want[i] {
				same++
				continue
			}
			t.Errorf("씨앗 %d: 서버로 간 쓰기가 다르다\n앞: %s\n이 컴퓨터: %s\n서버: %s", seed, want[max(i-1, 0)], want[i], got[i])
			break
		}
	}
	t.Logf("견준 쓰기 %d개", same)
}

// 사람의 명령은 어느 쪽 기억이든 그대로 통한다.
func TestCloudWrite_명령이_클라우드_기억을_다룬다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--all")
	tl, local := ai(t)
	in := fact("답은 존댓말로 쓴다", "user")
	id := mustSave(t, tl, in).Memory.ID
	runOK(t, "", "edit", id, "--body", "답은 늘 존댓말로 쓴다")
	runOK(t, "", "core", "--pin", id)
	runOK(t, "", "restore", id, "1")
	if out := runOK(t, "", "show", id); !strings.Contains(out, `"space": "cloud"`) || !strings.Contains(out, in.Body) {
		t.Errorf("show: %s", out)
	}
	var h struct {
		Versions []memory.Version
		Changes  []memory.LedgerEntry
	}
	if err := json.Unmarshal([]byte(runOK(t, "", "history", id, "--json")), &h); err != nil {
		t.Fatal(err)
	}
	if len(h.Versions) != 4 || len(h.Changes) != 4 || h.Changes[0].Actor != memory.ActorUser {
		t.Fatalf("%+v", h)
	}
	if _, _, code := run(t, "", "revert", h.Changes[0].ID, "--note", "x"); code == 0 {
		t.Error("남기지 못할 이유를 받았다")
	}
	runOK(t, "", "revert", h.Changes[0].ID)
	if out := runOK(t, "", "why", id, "존댓말로 답해 줘"); strings.Contains(out, "not_found") {
		t.Errorf("why: %s", out)
	}
	runOK(t, "", "remove", id)
	runOK(t, "", "forget", id, "--yes")
	if n := len(c.memories(t)); n != 0 {
		t.Errorf("서버에 %d개가 남았다", n)
	}
	if _, _, code := run(t, "", "show", id); code == 0 {
		t.Error("사본에 남았다")
	}
	if n := len(mustList(t, local)); n != 0 {
		t.Errorf("이 기기의 기억 %d개", n)
	}
}

func TestCloudWrite_정리는_클라우드로_가는_폴더의_세션을_건너뛴다(t *testing.T) {
	_, dir := connectedHome(t)
	s := seed(t)
	hook := func(session, cwd string) {
		t.Setenv("CLAUDE_PROJECT_DIR", cwd)
		run(t, `{"cwd":"`+cwd+`","session_id":"`+session+`","hook_event_name":"UserPromptSubmit","prompt":"주문 화면을 고쳐 줘"}`, "hook", "prompt")
	}
	hook("s-shop", dir)
	hook("s-else", t.TempDir())
	count := func() int {
		d, err := s.LearnDueReadOnly("")
		if err != nil {
			t.Fatal(err)
		}
		return d.Sessions
	}
	t.Setenv("CLAUDE_PROJECT_DIR", dir)
	s.Now = laterClock
	before := count()
	runOK(t, "", "cloud", "add")
	if after := count(); before != 2 || after != 1 {
		t.Errorf("고르기 전 %d, 뒤 %d", before, after)
	}
}

// laterClock is a clock an hour ahead: the cleanup leaves the sessions of the last minutes alone.
func laterClock() time.Time { return time.Now().Add(time.Hour) }
