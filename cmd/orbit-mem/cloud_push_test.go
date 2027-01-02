package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func exported(t *testing.T, args ...string) map[string]memory.Memory {
	t.Helper()
	out := map[string]memory.Memory{}
	for _, line := range strings.Split(strings.TrimSpace(runOK(t, "", append([]string{"export"}, args...)...)), "\n") {
		if line == "" {
			continue
		}
		var m memory.Memory
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		out[m.ID] = m
	}
	return out
}

func pushed(t *testing.T) cloud.Pushed {
	t.Helper()
	var got cloud.Pushed
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "push", "--yes", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCloudPush_고른_것을_옮기고_글과_출처가_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c, _ := connectedHome(t)
	tl, local := ai(t)
	rule := func(body string) mcpserver.SaveIn {
		in := cloudWork("배포 시각 " + body)
		in.Kind, in.Topic, in.Tags, in.Aliases = memory.KindRule, "배포 시각", []string{"배포"}, []string{"릴리스 시간"}
		in.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "배포는 " + body}
		return in
	}
	old := mustSave(t, tl, rule("오전")).Memory.ID
	now := mustSave(t, tl, rule("오후")).Memory.ID
	linked := cloudWork("배포 담당은 두 사람이다")
	linked.Links = []mcpserver.LinkIn{{ID: now, Note: "함께 본다"}}
	other := mustSave(t, tl, linked).Memory.ID
	private := mustSave(t, tl, fact("비공개 사실", "user")).Memory.ID
	runOK(t, "", "cloud", "add")
	before := exported(t)
	c.requests()
	if out := runOK(t, "", "cloud", "push", "--dry-run"); !strings.Contains(out, now) || strings.Contains(out, private) {
		t.Errorf("미리 보기: %s", out)
	}
	if _, _, code := run(t, "", "cloud", "push"); code != 1 {
		t.Error("묻지 않고 올렸다")
	}
	if sent := c.requests(); sent != "" {
		t.Errorf("아직 보내면 안 된다: %s", sent)
	}
	got := pushed(t)
	if len(got.Moved) != 3 || len(got.Stayed) != 0 || got.Linked != 1 {
		t.Fatalf("%+v", got)
	}
	if sent := c.requests(); strings.Contains(sent, "비공개") {
		t.Errorf("고르지 않은 것을 보냈다: %s", sent)
	}
	if left := mustList(t, local); len(left) != 1 || left[0].ID != private {
		t.Errorf("이 기기에 남은 것 %+v", left)
	}
	if copies, _ := filepath.Glob(filepath.Join(paths().Backups(), "before-push-*.sqlite")); len(copies) != 1 {
		t.Errorf("옮기기 전 사본 %v", copies)
	}
	after := exported(t, "--cloud")
	for _, id := range []string{old, now, other} {
		a, b := before[id], after[id]
		if a.Title != b.Title || a.Body != b.Body || a.State != b.State || a.Topic != b.Topic || a.SupersededBy != b.SupersededBy || a.CreatedAt != b.CreatedAt ||
			!slices.Equal(a.Tags, b.Tags) || !slices.Equal(a.Aliases, b.Aliases) || len(a.Sources) != len(b.Sources) || len(a.Links) != len(b.Links) {
			t.Errorf("달라졌다\n%+v\n%+v", a, b)
			continue
		}
		for i := range a.Sources {
			if x, y := a.Sources[i], b.Sources[i]; x.Kind != y.Kind || x.Ref != y.Ref || x.Excerpt != y.Excerpt || x.Trust != y.Trust || x.At != y.At {
				t.Errorf("출처가 달라졌다 %+v %+v", x, y)
			}
		}
	}
	if again := pushed(t); len(again.Moved) != 0 {
		t.Errorf("다시 옮겼다 %+v", again)
	}
	// 끊으면서 남기면 되돌아온다
	if out := runOK(t, "", "disconnect", "--keep"); !strings.Contains(out, "3 memories") {
		t.Errorf("%s", out)
	}
	back := exported(t)
	if len(back) != 4 || back[now].Body != before[now].Body || len(back[other].Links) != 1 || back[old].SupersededBy != now {
		t.Errorf("되돌아온 것 %+v", back)
	}
	// 같은 계정에 다시 연결하면 두 곳에 다 있지만 한 번만 보이고, 올리면 하나가 된다
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	if found, err := tl.Find(mcpserver.FindIn{Query: "배포 담당"}); err != nil || len(slices.DeleteFunc(found.Items, func(m mcpserver.FindItem) bool { return m.ID != other })) != 1 {
		t.Errorf("%+v %v", found, err)
	}
	out, _, _ := run(t, `{"cwd":"`+os.Getenv("CLAUDE_PROJECT_DIR")+`","session_id":"s-7","hook_event_name":"UserPromptSubmit","prompt":"배포 담당은 몇 사람이지?"}`, "hook", "prompt")
	if strings.Count(out, other) != 1 {
		t.Errorf("회상: %s", out)
	}
	runOK(t, "", "cloud", "add")
	if got := pushed(t); len(got.Moved) != 3 {
		t.Errorf("%+v", got)
	}
}

func TestCloudPush_옮기지_못한_것은_까닭과_함께_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c, _ := connectedHome(t)
	tl, local := ai(t)
	same := mustSave(t, tl, cloudWork("제목이 같은 사실")).Memory.ID
	runOK(t, "", "cloud", "add", "--all")
	mustSave(t, tl, cloudWork("제목이 같은 사실"))
	const secret = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	m, err := local.ImportWith(memory.Memory{ID: "m-aaaaaaaaaaaa", Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent, Title: "옛 토큰", Body: secret}, "시험", false)
	if err != nil || m.Status != memory.ImportDone {
		t.Fatal(m, err)
	}
	c.requests()
	got := pushed(t)
	if len(got.Moved) != 0 || got.Stayed[same] != memory.ImportDuplicate || got.Stayed["m-aaaaaaaaaaaa"] != cloud.PushSecret {
		t.Errorf("%+v", got)
	}
	if strings.Contains(c.requests(), secret) {
		t.Error("비밀값을 보냈다")
	}
	// 서버가 꺼지면 이 기기의 기억은 그대로다
	n := len(mustList(t, local))
	c.http.Close()
	if _, _, code := run(t, "", "cloud", "push", "--yes"); code == 0 || len(mustList(t, local)) != n {
		t.Error("보내지 못했는데 뺐다")
	}
	// 꺼진 서버에서도 사본의 것은 남길 수 있다
	if out, errOut, code := run(t, "", "disconnect", "--keep"); code != 0 || !strings.Contains(out+errOut, "Skipped") {
		t.Errorf("%d %s %s", code, out, errOut)
	}
}

// 비밀값이 든 기억은 올리기가 늘 남긴다. 그것까지 옮기라고 하면 아무리 올려도 같은 말이 되풀이된다.
func TestCloudStatus_올릴_수_없는_기억은_따로_세고_옮기라고_하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	can := mustSave(t, tl, fact("옮길 수 있는 사실", "user")).Memory.ID
	for id, m := range map[string]memory.Memory{
		"m-aaaaaaaaaaaa": {Title: "옛 토큰", Body: "ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
		"m-bbbbbbbbbbbb": {Title: "출처에 든 토큰", Body: "글에는 없다", Sources: []memory.Source{{Kind: memory.SourceQuote, Excerpt: "토큰을 바꿨다"}}},
	} {
		m.ID, m.Kind, m.Scope, m.State = id, memory.KindFact, memory.ScopeGlobal, memory.StateCurrent
		if got, err := local.ImportWith(m, "시험", false); err != nil || got.Status != memory.ImportDone {
			t.Fatal(got, err)
		}
	}
	// 들일 때는 출처의 비밀값을 가린다: 가리기 전의 버전이 쓴 것을 흉내 낸다
	if _, err := local.DB().Exec(`UPDATE sources SET excerpt='ghp_abcdefghijklmnopqrstuvwxyz0123456789' WHERE memory_id='m-bbbbbbbbbbbb'`); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add", "--personal")
	counts := func() (all, never int) {
		var st struct{ Unpushed, Unpushable int }
		if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "status", "--json")), &st); err != nil {
			t.Fatal(err)
		}
		return st.Unpushed, st.Unpushable
	}
	const move, never = "Move them with: orbit-mem cloud push", "2 memories stay on this device only"
	if all, stay := counts(); all != 3 || stay != 2 {
		t.Errorf("모두 %d, 올릴 수 없는 것 %d", all, stay)
	}
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "1 memories on this device are of what you chose") || !strings.Contains(out, move) || !strings.Contains(out, never) {
		t.Errorf("%s", out)
	}
	// 어느 것인지는 미리 보기가 말한다
	for line := range strings.Lines(runOK(t, "", "cloud", "push", "--dry-run")) {
		if stays := strings.Contains(line, "stayed"); strings.Contains(line, can) && stays || strings.Contains(line, "m-aaaaaaaaaaaa") && !stays {
			t.Errorf("미리 보기: %s", line)
		}
	}
	if got := pushed(t); len(got.Moved) != 1 || len(got.Stayed) != 2 {
		t.Fatalf("%+v", got)
	}
	if all, stay := counts(); all != 2 || stay != 2 {
		t.Errorf("올린 뒤 모두 %d, 올릴 수 없는 것 %d", all, stay)
	}
	if out := runOK(t, "", "cloud", "status"); strings.Contains(out, move) || !strings.Contains(out, never) {
		t.Errorf("올린 뒤: %s", out)
	}
	c.setAccess(t, server.AccessRead)
	runOK(t, "", "cloud", "sync")
	if out := runOK(t, "", "cloud", "status"); strings.Contains(out, "cloud push") || !strings.Contains(out, never) {
		t.Errorf("읽기 전용: %s", out)
	}
}

// 출처와 주제는 고칠 수 없다. 고치면 옮길 수 있다고 하면 따를 수 없는 말이고, 어느 칸인지 말하지 않으면 찾을 수도 없다.
func TestCloudPush_비밀값이_든_칸을_말하고_값은_보이지_않는다(t *testing.T) {
	connectedHome(t)
	_, local := ai(t)
	const secret = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	in := map[string]string{"m-aaaaaaaaaaaa": "title", "m-bbbbbbbbbbbb": "body", "m-cccccccccccc": "topic", "m-dddddddddddd": "tags", "m-eeeeeeeeeeee": "aliases", "m-ffffffffffff": "sources"}
	for id, place := range in {
		if got, err := local.ImportWith(memory.Memory{ID: id, Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent, Title: "사실 " + id, Body: "글",
			Sources: []memory.Source{{Kind: memory.SourceQuote, Excerpt: "말"}}}, "시험", false); err != nil || got.Status != memory.ImportDone {
			t.Fatal(got, err)
		}
		sql := map[string]string{"title": `UPDATE memories SET title='토큰 ` + secret + `' WHERE id=?`, "tags": `UPDATE memories SET tags='["` + secret + `"]' WHERE id=?`,
			"aliases": `UPDATE memories SET aliases='["` + secret + `"]' WHERE id=?`, "sources": `UPDATE sources SET excerpt='` + secret + `' WHERE memory_id=?`}[place]
		if sql == "" {
			sql = `UPDATE memories SET ` + place + `='` + secret + `' WHERE id=?`
		}
		if _, err := local.DB().Exec(sql, id); err != nil {
			t.Fatal(err)
		}
	}
	runOK(t, "", "cloud", "add", "--personal")
	for name, out := range map[string]string{"미리 보기": runOK(t, "", "cloud", "push", "--dry-run"), "옮기기": runOK(t, "", "cloud", "push", "--yes")} {
		if strings.Contains(out, secret) {
			t.Errorf("%s: 비밀값을 보였다: %s", name, out)
		}
		for id, place := range in {
			if !slices.ContainsFunc(strings.Split(out, "\n"), func(line string) bool {
				return strings.Contains(line, "stayed") && strings.Contains(line, id) && strings.HasSuffix(line, "("+place+")")
			}) {
				t.Errorf("%s: %s의 칸 %s을 말하지 않았다: %s", name, id, place, out)
			}
		}
	}
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "a topic, a source or where it applies cannot be changed") {
		t.Errorf("%s", out)
	}
}

// 서버의 답으로 남은 기억은 다시 올려도 같은 답을 받는다. 그 답을 들은 버전인 동안에는 옮기라고 하지 않고 까닭을 말한다.
func TestCloudStatus_서버가_받지_않아_남은_기억을_계속_옮기라고_하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	same := mustSave(t, tl, fact("제목이 같은 사실", "user")).Memory.ID
	moved := mustSave(t, tl, fact("옮겨 갈 사실", "user")).Memory.ID
	gone := mustSave(t, tl, fact("서버에서 지운 사실", "user")).Memory.ID
	differs := mustSave(t, tl, fact("글이 다른 사실", "user")).Memory.ID
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	for id, title := range map[string]string{gone: "서버의 것 하나", differs: "서버의 것 둘", "m-aaaaaaaaaaaa": "제목이 같은 사실"} {
		if got, err := there.ImportWith(memory.Memory{ID: id, Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent, Title: title, Body: "서버의 글 " + id}, "시험", false); err != nil || got.Status != memory.ImportDone {
			t.Fatal(got, err)
		}
	}
	if _, err := there.Forget(memory.ForgetInput{IDs: []string{gone}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}}); err != nil {
		t.Fatal(err)
	}
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add", "--personal")
	type counted struct {
		Unpushed, Unpushable int
		UnpushableWhy        map[string]int
	}
	counts := func() (st counted) {
		t.Helper()
		if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "status", "--json")), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	const move = "Move them with: orbit-mem cloud push"
	if got := counts(); got.Unpushed != 4 || got.Unpushable != 0 {
		t.Errorf("올리기 전 %+v", got)
	}
	got := pushed(t)
	if len(got.Moved) != 1 || got.Moved[0] != moved || got.Stayed[same] != memory.ImportDuplicate || got.Stayed[gone] != memory.ImportForgotten || got.Stayed[differs] != cloud.PushDiffers {
		t.Fatalf("%+v", got)
	}
	if got := counts(); got.Unpushed != 3 || got.Unpushable != 3 || got.UnpushableWhy[memory.ImportDuplicate] != 1 || got.UnpushableWhy[memory.ImportForgotten] != 1 || got.UnpushableWhy[cloud.PushDiffers] != 1 {
		t.Errorf("올린 뒤 %+v", got)
	}
	out := runOK(t, "", "cloud", "status")
	for _, why := range []string{"a memory with this title", "permanently deleted in the cloud", "this memory with other contents"} {
		if !strings.Contains(out, why) {
			t.Errorf("까닭 %q가 없다: %s", why, out)
		}
	}
	if strings.Contains(out, move) {
		t.Errorf("옮기라고 했다: %s", out)
	}
	// 적어 둔 것에는 글이 없다
	if b, err := os.ReadFile(cloudDir().WaitingDB()); err != nil || strings.Contains(string(b), "제목이 같은 사실") || strings.Contains(string(b), "글이 다른 사실") {
		t.Errorf("목록에 글이 있다: %v", err)
	}
	// 바뀐 기억은 다시 옮길 수 있는 것이다
	if _, err := local.Update(memory.UpdateInput{ID: same, Title: new("제목을 바꾼 사실"), Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if got := counts(); got.Unpushed != 3 || got.Unpushable != 2 {
		t.Errorf("고친 뒤 %+v", got)
	}
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "1 memories on this device are of what you chose") || !strings.Contains(out, move) {
		t.Errorf("고친 뒤: %s", out)
	}
	if got := pushed(t); len(got.Moved) != 1 || len(got.Stayed) != 2 {
		t.Errorf("%+v", got)
	}
	// 다시 올리면 새로 정한다
	if got := counts(); got.Unpushed != 2 || got.Unpushable != 2 {
		t.Errorf("다시 올린 뒤 %+v", got)
	}
	// 연결이 바뀌면 그 서버의 답은 남지 않는다
	runOK(t, "", "disconnect", "--drop")
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	if got := counts(); got.Unpushed != 2 || got.Unpushable != 0 {
		t.Errorf("새 연결에서 %+v", got)
	}
}

// fillCore leaves no place in the personal core of s, not for a short memory either.
func fillCore(t *testing.T, s *memory.Store) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	for i, size := 0, 100; i < 300; i++ {
		m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: fmt.Sprint("핵심", i), Body: fmt.Sprint(i, strings.Repeat(" 긴 글", size)), Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceWork}})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = s.SetPin(m.ID, true, memory.Who{Actor: memory.ActorUser}); err != nil {
			if size == 0 {
				return
			}
			size = 0
		}
	}
	t.Fatal("핵심이 차지 않는다")
}

// midway runs fn once, when the first memories of a push have left the device and the server has not taken them yet.
func (c *testCloud) midway(t *testing.T, fn func()) {
	t.Helper()
	serve := c.http.Config.Handler
	var once sync.Once
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathImport {
			once.Do(fn)
		}
		serve.ServeHTTP(w, r)
	})
}

// badWrite makes the server fail at the write of every line that says words, until the returned func.
func (c *testCloud) badWrite(t *testing.T, words string) (mend func()) {
	t.Helper()
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if (r.URL.Path == cloudapi.PathWrite || r.URL.Path == cloudapi.PathLearn) && strings.Contains(string(b), words) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"code":"internal"}`)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		serve.ServeHTTP(w, r)
	})
	return func() { c.http.Config.Handler = serve }
}

// 한 저장이 늘 실패한다고 그것과 상관없는 기억까지 못 옮기지 않는다. 겹치는 것을 옮기면 뒤따라간 저장이 그것을 대체하거나 그것에 합쳐진다.
func TestCloudPush_기다리는_저장과_겹치지_않는_기억만_옮긴다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	with := func(title, topic string, pin bool, links ...mcpserver.LinkIn) string {
		t.Helper()
		in := fact(title, "user")
		in.Topic, in.Pin, in.Links = topic, pin, links
		return mustSave(t, tl, in).Memory.ID
	}
	overlap := map[string]string{
		"주제": with("같은 주제의 옛 사실", "겹치는 주제", false),
		"제목": with("나쁜 사실", "다른 주제 하나", false),
		"핵심": with("핵심의 사실", "다른 주제 둘", true),
	}
	overlap["이어짐"] = with("겹친 것과 이은 사실", "다른 주제 셋", false, mcpserver.LinkIn{ID: overlap["주제"], Note: "함께 본다"})
	free := []string{with("상관없는 사실", "상관없는 주제", false), with("상관없는 다른 사실", "상관없는 다른 주제", false)}
	runOK(t, "", "cloud", "add", "--personal")
	mend := c.badWrite(t, "나쁜 사실")
	bad := fact("나쁜 사실", "user")
	bad.Topic, bad.Pin = "겹치는 주제", true
	waiting := mustWait(t, tl, bad).Memory.ID
	out := runOK(t, "", "cloud", "push", "--yes")
	for _, want := range []string{"1 saves", "The server had an error"} {
		if !strings.Contains(out, want) {
			t.Errorf("기다리는 저장과 까닭을 말하지 않았다(%q): %s", want, out)
		}
	}
	there := c.memories(t)
	for _, id := range free {
		if !slices.ContainsFunc(there, func(m memory.Memory) bool { return m.ID == id }) || local.Exists(id) {
			t.Errorf("상관없는 기억 %s을 옮기지 않았다: %s", id, out)
		}
	}
	for name, id := range overlap {
		if slices.ContainsFunc(there, func(m memory.Memory) bool { return m.ID == id }) || !local.Exists(id) {
			t.Errorf("%s이 겹치는 %s을 옮겼다", name, id)
		}
		if !slices.ContainsFunc(strings.Split(out, "\n"), func(line string) bool {
			return strings.Contains(line, id) && strings.Contains(line, "a save that waits")
		}) {
			t.Errorf("%s이 겹치는 %s이 남은 까닭이 없다: %s", name, id, out)
		}
	}
	if m, err := local.Get(overlap["이어짐"]); err != nil || len(m.Links) != 1 {
		t.Errorf("연결을 잃었다: %+v %v", m, err)
	}
	if st := statusOf(t); st.Unpushed != 4 || st.Unpushable != 0 || st.Waiting != 1 {
		t.Errorf("%+v", st)
	}
	// 기다리던 저장이 가도 옮긴 것은 그대로다
	mend()
	runOK(t, "", "cloud", "sync")
	there = c.memories(t)
	for _, id := range append(free, waiting) {
		if !slices.ContainsFunc(there, func(m memory.Memory) bool {
			return m.ID == id && m.State == memory.StateCurrent && (id == waiting || m.Version == 1)
		}) {
			t.Errorf("%s이 그대로가 아니다: %+v", id, there)
		}
	}
	if got := pushed(t); len(got.Moved)+len(got.Stayed) != 4 || got.Stayed[overlap["제목"]] != memory.ImportDuplicate || len(got.Moved) != 3 {
		t.Errorf("저장이 간 뒤 %+v", got)
	}
}

// 폴더의 기억은 서버에서 이 기기의 이름이 붙은 자리에 놓인다. 기다리는 저장도 그 이름으로 적혀 있다.
func TestCloudPush_폴더의_기억도_기다리는_저장과_겹치면_남긴다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	same := mustSave(t, tl, fact("나쁜 사실", "product:?")).Memory.ID
	free := mustSave(t, tl, fact("상관없는 사실", "product:?")).Memory.ID
	runOK(t, "", "cloud", "add", "--all")
	c.badWrite(t, "나쁜 사실")
	mustWait(t, tl, fact("나쁜 사실", "product:?"))
	if got := pushed(t); !slices.Equal(got.Moved, []string{free}) || got.Stayed[same] != cloud.PushWaits || !local.Exists(same) {
		t.Errorf("%+v", got)
	}
}

// 쓰기의 길에 닿지 않는 동안에는 겹치지 않는 것도 옮기지 않는다.
func TestCloudPush_서버에_닿지_않으면_겹치지_않아도_옮기지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	free := mustSave(t, tl, fact("상관없는 사실", "user")).Memory.ID
	runOK(t, "", "cloud", "add", "--personal")
	c.writesGet(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	mustWait(t, tl, fact("기다리는 사실", "user"))
	if _, errOut, code := run(t, "", "cloud", "push", "--yes"); code == 0 || !strings.Contains(errOut, "Nothing was moved: 1 saves") || !local.Exists(free) {
		t.Errorf("%d %s", code, errOut)
	}
}

// 모두 겹치거나, 겹치는지 알 수 없는 줄이 있으면 전처럼 아무것도 옮기지 않는다.
func TestCloudPush_겹침을_가를_수_없으면_아무것도_옮기지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	id := mustSave(t, tl, fact("나쁜 사실", "user")).Memory.ID
	runOK(t, "", "cloud", "add", "--personal")
	c.badWrite(t, "")
	mustWait(t, tl, fact("나쁜 사실", "user"))
	stops := func(name string) {
		t.Helper()
		out, errOut, code := run(t, "", "cloud", "push", "--yes")
		if code == 0 || !strings.Contains(errOut, "Nothing was moved: 1 saves") && !strings.Contains(errOut, "Nothing was moved: 2 saves") || !local.Exists(id) {
			t.Errorf("%s: %d %s%s", name, code, out, errOut)
		}
	}
	stops("모두 겹칠 때")
	if _, err := local.ImportWith(memory.Memory{ID: "m-aaaaaaaaaaaa", Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent, Title: "상관없는 사실", Body: "글"}, "시험", false); err != nil {
		t.Fatal(err)
	}
	list, err := sql.Open("sqlite", cloudDir().WaitingDB())
	if err != nil {
		t.Fatal(err)
	}
	defer list.Close()
	if _, err := list.Exec(`UPDATE writes SET kind=?`, cloud.KindLearn); err != nil {
		t.Fatal(err)
	}
	stops("배우는 정리의 줄이 기다릴 때")
	if !local.Exists("m-aaaaaaaaaaaa") {
		t.Error("옮겼다")
	}
}

func TestCloudPush_폴더_기억은_이_기기의_이름으로_갔다가_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c, dir := connectedHome(t)
	dir, err := filepath.EvalSymlinks(dir) // 기억은 푼 경로에 묶인다. macOS의 기본 임시 폴더는 심볼릭 링크를 지난다
	if err != nil {
		t.Fatal(err)
	}
	tl, _ := ai(t)
	id := mustSave(t, tl, fact("이 폴더만의 사실", "product:?")).Memory.ID
	runOK(t, "", "cloud", "add", "--all")
	pushed(t)
	if ms := c.memories(t); len(ms) != 1 || ms[0].Project != "@"+statusOf(t).Device+dir {
		t.Fatalf("%+v", ms)
	}
	if found, err := tl.Find(mcpserver.FindIn{Query: "폴더만의 사실"}); err != nil || len(found.Items) != 1 {
		t.Errorf("%+v %v", found, err)
	}
	runOK(t, "", "disconnect", "--keep")
	if m := exported(t)[id]; m.Project != dir {
		t.Errorf("%+v", m)
	}
}

// 옮기기는 글을 읽어 보내고, 서버의 것을 본 다음에 이 기기에서 뺀다. 그사이 다른 프로세스가 바꾼 기억을 빼면 바뀐 것은 서버에도 여기에도 없다.
func TestCloudPush_옮기는_사이에_바뀐_기억은_바뀐_채로_이_기기에_남는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	id := map[string]string{}
	for _, name := range []string{"본문", "태그", "연결", "그대로"} {
		id[name] = mustSave(t, tl, fact(name+" 이야기", "user")).Memory.ID
	}
	runOK(t, "", "cloud", "add", "--personal")
	changed := false
	c.midway(t, func() {
		changed = true
		person := memory.Who{Actor: memory.ActorUser}
		if _, err := local.Update(memory.UpdateInput{ID: id["본문"], Body: new("그사이 고친 글"), Who: person}); err != nil {
			t.Error(err)
		}
		if _, err := local.Update(memory.UpdateInput{ID: id["태그"], Tags: &[]string{"그사이"}, Who: person}); err != nil {
			t.Error(err)
		}
		if _, _, err := local.Link(memory.LinkInput{From: id["연결"], To: id["본문"], Kind: memory.LinkRelated, Origin: memory.LinkOriginUser, Who: person}); err != nil {
			t.Error(err)
		}
	})
	kept := func(when string) {
		t.Helper()
		if m, err := local.Get(id["본문"]); err != nil || m.Body != "그사이 고친 글" {
			t.Errorf("%s: 고친 글이 없다: %q %v", when, m.Body, err)
		}
		if m, err := local.Get(id["태그"]); err != nil || !slices.Equal(m.Tags, []string{"그사이"}) {
			t.Errorf("%s: 고친 태그가 없다: %q %v", when, m.Tags, err)
		}
	}
	got := pushed(t)
	if !changed || !slices.Equal(got.Moved, []string{id["그대로"]}) || len(got.Stayed) != 3 {
		t.Errorf("%+v", got)
	}
	for _, name := range []string{"본문", "태그", "연결"} {
		if got.Stayed[id[name]] != cloud.PushChanged {
			t.Errorf("%s: 까닭 %q", name, got.Stayed[id[name]])
		}
	}
	kept("옮긴 뒤")
	// 다시 옮겨도 서버의 옛 글을 보고 빼지 않는다
	if got := pushed(t); got.Stayed[id["본문"]] != cloud.PushDiffers || got.Stayed[id["태그"]] != cloud.PushDiffers {
		t.Errorf("다시: %+v", got)
	}
	kept("다시 옮긴 뒤")
}

// 글과 버전이 같아도 서버에 없는 것이 있을 수 있다. 핵심은 서버가 들인 뒤에 고정해 서버의 것이 더 나중에 바뀐 것이 되고, 같은 글의 다시 저장은
// 버전을 올리지 않는다.
func TestCloudPush_옮기는_사이에_바뀐_것은_시각이나_버전으로_드러나지_않아도_남는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	core, said := fact("핵심 이야기", "user"), fact("다시 들은 이야기", "user")
	core.Pin = true
	pinned, heard := mustSave(t, tl, core).Memory.ID, mustSave(t, tl, said).Memory.ID
	folder := mustSave(t, tl, fact("이 폴더의 이야기", "product:?")).Memory.ID // 서버에서는 적용 대상의 이름이 다르다
	tagged, unpinned := fact("태그를 뺄 이야기", "user"), fact("핵심에서 내릴 이야기", "user")
	tagged.Tags, unpinned.Pin = []string{"뺄 것"}, true
	less := []string{mustSave(t, tl, tagged).Memory.ID, mustSave(t, tl, unpinned).Memory.ID}
	runOK(t, "", "cloud", "add", "--all")
	c.midway(t, func() {
		for _, id := range []string{pinned, folder} {
			if _, err := local.Update(memory.UpdateInput{ID: id, Tags: &[]string{"그사이"}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
				t.Error(err)
			}
		}
		if _, err := local.Update(memory.UpdateInput{ID: less[0], Tags: &[]string{}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
			t.Error(err)
		}
		if _, _, err := local.SetPin(less[1], false, memory.Who{Actor: memory.ActorUser}); err != nil {
			t.Error(err)
		}
		if out, err := local.Save(memory.SaveInput{Kind: said.Kind, Title: said.Title, Body: said.Body, Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "그사이 한 말"}}); err != nil || out.ID != heard {
			t.Errorf("다른 기억이 됐다: %+v %v", out, err)
		}
	})
	for _, want := range []string{cloud.PushChanged, cloud.PushDiffers} {
		if got := pushed(t); len(got.Moved) != 0 || got.Stayed[pinned] != want || got.Stayed[heard] != want || got.Stayed[folder] != want || got.Stayed[less[0]] != want || got.Stayed[less[1]] != want {
			t.Errorf("%s: %+v", want, got)
		}
	}
	if m, err := local.Get(pinned); err != nil || !slices.Equal(m.Tags, []string{"그사이"}) {
		t.Errorf("태그 %q %v", m.Tags, err)
	}
	if m, err := local.Get(heard); err != nil || len(m.Sources) != 1 || m.Sources[0].Excerpt != "그사이 한 말" {
		t.Errorf("출처 %+v %v", m.Sources, err)
	}
	// 그사이 바뀐 것을 서버의 것과 같게 되돌리면 옮긴다
	for _, id := range []string{pinned, folder} {
		if _, err := local.Update(memory.UpdateInput{ID: id, Tags: &[]string{}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := pushed(t); len(got.Moved) != 2 || got.Stayed[heard] != cloud.PushDiffers {
		t.Errorf("되돌린 뒤 %+v", got)
	}
}

// 서버에서 가져온 기억은 들인 때가 서버의 것보다 나중이다. 이 기기에서 바꾸지 않았으면 그것만으로 남기지 않는다.
func TestCloudPush_연결을_끊으며_가져온_기억은_다시_연결하면_모두_옮긴다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	core := fact("핵심 이야기", "user")
	core.Pin = true
	mustSave(t, tl, core)
	mustSave(t, tl, fact("보통 이야기", "user"))
	mustSave(t, tl, fact("이 폴더의 이야기", "product:?")) // 서버에서는 연결마다 이름이 다르다
	runOK(t, "", "cloud", "add", "--all")
	if got := pushed(t); len(got.Moved) != 3 {
		t.Fatalf("%+v", got)
	}
	if left := local.Meta("shared"); left != "" {
		t.Errorf("옮긴 뒤에도 표시가 남았다: %s", left)
	}
	runOK(t, "", "disconnect", "--keep")
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--all")
	if got := pushed(t); len(got.Moved) != 3 || len(got.Stayed) != 0 {
		t.Errorf("%+v", got)
	}
	for _, title := range []string{"핵심 이야기", "보통 이야기", "이 폴더의 이야기"} {
		if out := runOK(t, "", "search", title); !strings.Contains(out, title) {
			t.Errorf("옮긴 뒤 보이지 않는다: %s\n%s", title, out)
		}
	}
}

// 이 컴퓨터가 아닌 연결의 폴더에 묶인 것은 여기서 보이지 않는다. 서버의 것이 나중 것이어도 이 기기에서 빼지 않는다.
func TestCloudPush_다른_연결의_폴더에_묶인_기억은_이_기기에_남긴다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, _ := ai(t)
	id := mustSave(t, tl, fact("이 폴더의 이야기", "product:?")).Memory.ID
	runOK(t, "", "cloud", "add", "--all")
	pushed(t)
	before := c.memories(t)[0].Project
	runOK(t, "", "disconnect", "--keep")
	if err := os.Remove(filepath.Join(filepath.Dir(cloudDir().DB()), "before.json")); err != nil { // 앞의 연결을 모르는 컴퓨터
		t.Fatal(err)
	}
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := there.Update(memory.UpdateInput{ID: id, Tags: &[]string{"웹에서"}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--all")
	if got := pushed(t); got.Stayed[id] != cloud.PushElsewhere {
		t.Errorf("%+v", got)
	}
	if now := c.memories(t)[0].Project; now != before {
		t.Errorf("%s, 전에는 %s", now, before)
	}
	if out := runOK(t, "", "search", "이 폴더의 이야기"); !strings.Contains(out, "이 폴더의 이야기") {
		t.Errorf("보이지 않는다: %s", out)
	}
	if out := runOK(t, "", "cloud", "status"); strings.Contains(out, "other contents") || strings.Contains(out, "orbit-mem remove") || !strings.Contains(out, "folder of another connection") {
		t.Errorf("%s", out)
	}
}

// 다시 이은 컴퓨터가 옮기는 옛 기억은 그사이 같은 주제로 저장한 새 기억을 이기지 못한다.
func TestCloudPush_다시_이어도_옛_폴더_기억이_새것을_대체하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, _ := ai(t)
	in := func(body string) mcpserver.SaveIn {
		out := fact("배포는 "+body, "product:?")
		out.Kind, out.Topic, out.Source = memory.KindRule, "배포 시각", mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: body}
		return out
	}
	old := mustSave(t, tl, in("오전")).Memory.ID
	runOK(t, "", "cloud", "add", "--all")
	pushed(t)
	runOK(t, "", "disconnect", "--keep")
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--all")
	now := mustSave(t, tl, in("오후")).Memory.ID
	pushed(t)
	for _, m := range c.memories(t) {
		if want := map[string]string{old: memory.StateSuperseded, now: memory.StateCurrent}[m.ID]; m.State != want {
			t.Errorf("%s: %s, 바라는 것 %s", m.Title, m.State, want)
		}
	}
}

// 이 기기의 핵심에 자리가 없어 내려 둔 것은 사람이 내린 것이 아니다.
func TestCloudPush_자리가_없어_내려서_가져온_핵심도_옮긴다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	core := fact("핵심 이야기", "user")
	core.Pin = true
	id := mustSave(t, tl, core).Memory.ID
	runOK(t, "", "cloud", "add", "--personal")
	pushed(t)
	fillCore(t, local)
	runOK(t, "", "disconnect", "--keep")
	if m, err := local.Get(id); err != nil || m.Pinned {
		t.Fatalf("준비: %+v %v", m, err)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	if got := pushed(t); !slices.Contains(got.Moved, id) {
		t.Errorf("%+v", got)
	}
}

// 연결을 뗀 것도 바꾼 것이다.
func TestCloudPush_끊은_동안_뗀_연결은_말없이_되살아나지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	person := memory.Who{Actor: memory.ActorUser}
	a, b := mustSave(t, tl, fact("하나", "user")).Memory.ID, mustSave(t, tl, fact("둘", "user")).Memory.ID
	if _, _, err := local.Link(memory.LinkInput{From: a, To: b, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser, Who: person}); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add", "--personal")
	pushed(t)
	runOK(t, "", "disconnect", "--keep")
	runOK(t, "", "edit", a, "--unlink", b)
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	if got := pushed(t); got.Stayed[a] != cloud.PushDiffers || got.Stayed[b] != cloud.PushDiffers {
		t.Errorf("%+v", got)
	}
}

// 다시 연결하면 같은 기억이 두 곳에 있다. 이 기기에서 바꾼 것은 잃지 않고, 바꾸지 않은 것은 서버에서 그 뒤에 바뀐 것을 따른다.
func TestCloudPush_끊은_동안_바뀐_기억은_바꾼_쪽의_것이_남는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	person := memory.Who{Actor: memory.ActorUser}
	id := map[string]string{}
	for _, name := range []string{"내린 핵심", "붙인 태그", "들은 말", "서버가 고친 것", "서버가 되돌아간 것", "둘 다 고친 것"} {
		in := fact(name, "user")
		in.Pin = name == "내린 핵심"
		id[name] = mustSave(t, tl, in).Memory.ID
		if _, err := local.Update(memory.UpdateInput{ID: id[name], Body: new(name + "의 글"), Who: person}); err != nil { // 버전을 2로
			t.Fatal(err)
		}
	}
	runOK(t, "", "cloud", "add", "--personal")
	if got := pushed(t); len(got.Moved) != len(id) {
		t.Fatalf("%+v", got)
	}
	runOK(t, "", "disconnect", "--keep")
	if _, _, err := local.SetPin(id["내린 핵심"], false, person); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Update(memory.UpdateInput{ID: id["붙인 태그"], Tags: &[]string{"끊은 동안"}, Who: person}); err != nil {
		t.Fatal(err)
	}
	if m, err := local.Save(memory.SaveInput{Kind: memory.KindFact, Title: "들은 말", Body: "들은 말의 글", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "끊은 동안 한 말"}}); err != nil || m.ID != id["들은 말"] {
		t.Fatal(m, err)
	}
	if _, err := local.Update(memory.UpdateInput{ID: id["둘 다 고친 것"], Tags: &[]string{"끊은 동안"}, Who: person}); err != nil {
		t.Fatal(err)
	}
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"서버가 고친 것", "둘 다 고친 것"} {
		if _, err := there.Update(memory.UpdateInput{ID: id[name], Body: new("서버에서 고친 글"), Who: person}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := there.DB().Exec(`UPDATE memories SET body='옛 글', version=1 WHERE id=?`, id["서버가 되돌아간 것"]); err != nil { // 옛 사본으로 되살린 서버
		t.Fatal(err)
	}
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	got := pushed(t)
	if !slices.Equal(got.Moved, []string{id["서버가 고친 것"]}) || len(got.Stayed) != len(id)-1 {
		t.Errorf("%+v", got)
	}
	for name, id := range id {
		if name != "서버가 고친 것" && got.Stayed[id] != cloud.PushDiffers {
			t.Errorf("%s: %q", name, got.Stayed[id])
		}
	}
	if m, err := local.Get(id["내린 핵심"]); err != nil || m.Pinned {
		t.Errorf("%+v %v", m, err)
	}
	// 서버의 것이 맞으면 안내대로 이 기기의 것을 치운다
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "orbit-mem remove") {
		t.Errorf("%s", out)
	}
	for id := range got.Stayed {
		runOK(t, "", "remove", id)
	}
	if out := runOK(t, "", "cloud", "status", "--json"); strings.Contains(out, "unpushed") {
		t.Errorf("치운 뒤에도 센다: %s", out)
	}
}

// 버전은 한 원본의 이력 안에서만 견줄 수 있다: 되살린 원본의 높은 버전은 나중 것이라는 뜻이 아니다.
func TestCloudPush_서버의_원본이_바뀌었으면_버전으로_정하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	id := mustSave(t, tl, fact("사실", "user")).Memory.ID
	runOK(t, "", "cloud", "add", "--personal")
	pushed(t)
	runOK(t, "", "disconnect", "--keep")
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE space_clock SET epoch='other'`, `UPDATE memories SET body='다른 원본의 글', version=version+5`} {
		if _, err := there.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	if got := pushed(t); got.Stayed[id] != cloud.PushDiffers || !local.Exists(id) {
		t.Errorf("%+v", got)
	}
}

// 끊을 때 이 기기의 것이 서버의 것과 다르면, 그 뒤로 바꾸지 않았다는 것이 서버의 것을 따를 까닭이 되지 않는다.
func TestCloudPush_끊을_때_서버에_없던_것은_서버가_나중에_바뀌어도_남는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	person := memory.Who{Actor: memory.ActorUser}
	here, unsent := mustSave(t, tl, fact("옮기는 사이에 바뀐 것", "user")).Memory.ID, mustSave(t, tl, fact("못 보낸 고침이 있는 것", "user")).Memory.ID
	again := fact("못 보낸 다시 저장이 있는 것", "user")
	heard := mustSave(t, tl, again).Memory.ID
	runOK(t, "", "cloud", "add", "--personal")
	c.midway(t, func() {
		if _, err := local.Update(memory.UpdateInput{ID: here, Tags: &[]string{"이 기기의 것"}, Who: person}); err != nil {
			t.Error(err)
		}
	})
	if got := pushed(t); len(got.Moved) != 2 || got.Stayed[here] != cloud.PushChanged {
		t.Fatalf("%+v", got)
	}
	serve := c.http.Config.Handler
	c.writesGet(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	if _, err := tl.Update(mcpserver.UpdateIn{ID: unsent, Tags: &[]string{"못 보낸 것"}}); err != nil {
		t.Fatal(err)
	}
	again.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "못 보낸 말"} // 버전은 오르지 않는다
	if out := mustSave(t, tl, again); out.Memory.ID != heard {
		t.Fatalf("%+v", out)
	}
	runOK(t, "", "disconnect", "--keep")
	c.http.Config.Handler = serve
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{here, unsent, heard} {
		for _, body := range []string{"서버의 고침 하나", "서버의 고침 둘", "서버의 고침 셋"} {
			if _, err := there.Update(memory.UpdateInput{ID: id, Body: &body, Who: person}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--personal")
	if got := pushed(t); len(got.Moved) != 0 || got.Stayed[here] != cloud.PushDiffers || got.Stayed[unsent] != cloud.PushDiffers || got.Stayed[heard] != cloud.PushDiffers {
		t.Errorf("%+v", got)
	}
	for id, tag := range map[string]string{here: "이 기기의 것", unsent: "못 보낸 것"} {
		if m, err := local.Get(id); err != nil || !slices.Equal(m.Tags, []string{tag}) {
			t.Errorf("%s: %q %v", tag, m.Tags, err)
		}
	}
}

// 답을 받지 못했으면 서버에 간 것이 지금의 것인지 모른다: 내용이 같을 때만 뺀다.
func TestCloudPush_답을_못_받고_그친_뒤_바뀐_기억은_다시_옮겨도_남는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	same, changed := fact("그대로인 이야기", "user"), fact("바뀔 이야기", "user")
	same.Pin = true
	ids := []string{mustSave(t, tl, same).Memory.ID, mustSave(t, tl, changed).Memory.ID}
	runOK(t, "", "cloud", "add", "--personal")
	// 서버의 핵심이 찼다: 자리가 없는 것은 따로 말하고, 그 때문에 남기지 않는다
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	fillCore(t, there)
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	serve, cut := c.http.Config.Handler, true
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathImport && cut {
			serve.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		serve.ServeHTTP(w, r)
	})
	if _, _, code := run(t, "", "cloud", "push", "--yes"); code == 0 {
		t.Fatal("답을 못 받았는데 됐다고 했다")
	}
	cut = false
	if _, err := local.Update(memory.UpdateInput{ID: ids[1], Tags: &[]string{"그친 뒤"}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if got := pushed(t); !slices.Equal(got.Moved, ids[:1]) || !slices.Equal(got.Unpinned, ids[:1]) || got.Stayed[ids[1]] != cloud.PushDiffers {
		t.Errorf("%+v", got)
	}
}

// 서버가 들이며 맞춘 것은 서버의 것이 된 것이지 다른 것이 아니다.
func TestCloudPush_서버가_들이며_맞춘_기억도_옮긴다(t *testing.T) {
	c, _ := connectedHome(t)
	_, local := ai(t)
	var ids []string
	for _, body := range []string{"옛 값", "새 값"} { // 같은 주제라 뒤의 것이 앞의 것을 대체한다
		m, err := local.Save(memory.SaveInput{Kind: memory.KindFact, Title: body, Body: body, Topic: "포트", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: body}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := there.ImportWith(memory.Memory{ID: ids[1], Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent, Title: "지울 것", Body: "글"}, "시험", false); err != nil || got.Status != memory.ImportDone {
		t.Fatal(got, err)
	}
	if _, err := there.Forget(memory.ForgetInput{IDs: ids[1:], Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}}); err != nil {
		t.Fatal(err)
	}
	if err := there.Close(); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add", "--personal")
	if got := pushed(t); !slices.Equal(got.Moved, ids[:1]) || got.Stayed[ids[1]] != memory.ImportForgotten {
		t.Errorf("%+v", got)
	}
}

// 지웠다고 여긴 글이 서버에 남는 것을 말하지 않으면, 지울 길을 모른다.
func TestCloudPush_옮기는_사이에_영구_삭제한_기억이_서버에_남았다고_말한다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	id := mustSave(t, tl, fact("지울 이야기", "user")).Memory.ID
	runOK(t, "", "cloud", "add", "--personal")
	c.midway(t, func() {
		if _, err := local.Forget(memory.ForgetInput{IDs: []string{id}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}}); err != nil {
			t.Error(err)
		}
	})
	if out := runOK(t, "", "cloud", "push", "--yes"); !strings.Contains(out, "orbit-mem forget "+id) {
		t.Errorf("%s", out)
	}
	runOK(t, "", "forget", id, "--yes")
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer there.Close()
	if there.Exists(id) {
		t.Error("안내대로 해도 서버에 남았다")
	}
}

// 한쪽만 옮겨진 연결은 이을 곳이 없어 없어진다: 말없이 없애지 않는다.
func TestCloudPush_한쪽만_옮겨_없어진_연결을_말한다(t *testing.T) {
	connectedHome(t)
	tl, local := ai(t)
	goes, also := mustSave(t, tl, fact("옮길 사실", "user")).Memory.ID, mustSave(t, tl, fact("함께 옮길 사실", "user")).Memory.ID
	stays := mustSave(t, tl, fact("남을 사실", "user")).Memory.ID
	person := memory.Who{Actor: memory.ActorUser}
	for _, to := range []string{also, stays} {
		if _, _, err := local.Link(memory.LinkInput{From: goes, To: to, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser, Who: person}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := local.DB().Exec(`UPDATE memories SET body='ghp_abcdefghijklmnopqrstuvwxyz0123456789' WHERE id=?`, stays); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add", "--personal")
	out := runOK(t, "", "cloud", "push", "--yes")
	if !strings.Contains(out, "Links made: 1") || !strings.Contains(out, "1 links are gone") {
		t.Errorf("%s", out)
	}
}

// 남은 쪽의 기억이 서버에도 있으면 서버가 연결을 만든다.
func TestCloudPush_서버가_만든_연결은_없어졌다고_하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, local := ai(t)
	goes, stays := mustSave(t, tl, fact("옮길 사실", "user")).Memory.ID, mustSave(t, tl, fact("남을 사실", "user")).Memory.ID
	person := memory.Who{Actor: memory.ActorUser}
	if _, _, err := local.Link(memory.LinkInput{From: goes, To: stays, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser, Who: person}); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add", "--personal")
	c.midway(t, func() {
		if _, err := local.Update(memory.UpdateInput{ID: stays, Body: new("그사이 고친 글"), Who: person}); err != nil {
			t.Error(err)
		}
	})
	out := runOK(t, "", "cloud", "push", "--yes")
	if !strings.Contains(out, "Links made: 1") || strings.Contains(out, "links are gone") {
		t.Errorf("%s", out)
	}
}

// 적용 대상에도 비밀값이 들 수 있다: 저장이 막는 것을 옮기기도 막는다.
func TestCloudPush_적용_대상의_비밀값도_보내지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	_, local := ai(t)
	const secret = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	m := memory.Memory{ID: "m-aaaaaaaaaaaa", Kind: memory.KindFact, Scope: "product:" + secret, State: memory.StateCurrent, Title: "사실", Body: "글",
		Sources: []memory.Source{{Kind: memory.SourceWork}}}
	if got, err := local.ImportWith(m, "시험", false); err != nil || got.Status != memory.ImportDone {
		t.Fatal(got, err)
	}
	runOK(t, "", "cloud", "add", "--all")
	if got := pushed(t); got.Stayed[m.ID] != cloud.PushSecret {
		t.Errorf("%+v", got)
	}
	out := runOK(t, "", "cloud", "push", "--dry-run")
	if strings.Contains(out, secret) || !strings.Contains(out, "(applies to)") {
		t.Errorf("%s", out)
	}
	there, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer there.Close()
	if there.Exists(m.ID) {
		t.Error("서버로 갔다")
	}
}

// 앞에 선 웹 서버가 큰 요청을 막으면 그렇게 말한다.
func TestCloudPush_앞단이_크기로_막으면_주소가_틀렸다고_하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	tl, _ := ai(t)
	mustSave(t, tl, fact("사실", "user"))
	runOK(t, "", "cloud", "add", "--personal")
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathImport {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = io.WriteString(w, "<html>413</html>")
			return
		}
		serve.ServeHTTP(w, r)
	})
	_, errs, code := run(t, "", "cloud", "push", "--yes")
	if code == 0 || strings.Contains(errs, cloud.ErrNotServer.Error()) || !strings.Contains(errs, cloud.ErrFrontLimit.Error()) {
		t.Errorf("종료 %d: %s", code, errs)
	}
}

func TestStayedWhy_모든_까닭을_말로_한다(t *testing.T) {
	for _, code := range []string{cloud.PushSecret, cloud.PushDiffers, cloud.PushMissing, cloud.PushWaits, cloud.PushChanged, cloud.PushElsewhere,
		memory.ImportDuplicate, memory.ImportForgotten, memory.ImportInvalid, cloudapi.ImportRefused} {
		if stayedWhy(code) == code {
			t.Errorf("%s: 글이 없다", code)
		}
	}
}
