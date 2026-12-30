package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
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

func TestCloudPush_폴더_기억은_이_기기의_이름으로_갔다가_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	c, dir := connectedHome(t)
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
