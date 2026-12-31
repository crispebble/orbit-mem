package main

import (
	"os"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// hookOf runs a hook of a session in the session's folder.
func hookOf(t *testing.T, session, event, prompt string) string {
	t.Helper()
	in := `{"cwd":"` + os.Getenv("CLAUDE_PROJECT_DIR") + `","session_id":"` + session + `","source":"resume","prompt":"` + prompt + `"}`
	return strings.TrimSpace(runOK(t, in, "hook", event, "--host", "claude"))
}

// userRule is a rule the user said, pinned or not.
func userRule(title string, pin bool) mcpserver.SaveIn {
	in := cloudWork(title)
	in.Kind, in.Topic, in.Pin = memory.KindRule, title, pin
	in.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: title}
	if pin {
		in.AppliesTo = "user"
	}
	return in
}

// 서버에서 핵심 하나를 치운 뒤 이어 연 세션은 남은 핵심을 그대로 받는다.
func TestCloudPush_옮긴_핵심_하나를_서버에서_치우고_이어_열면_남은_핵심이_들어간다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	tl, _ := ai(t)
	stays := mustSave(t, tl, userRule("답은 존댓말로 한다", true)).Memory.ID
	goes := mustSave(t, tl, userRule("보고는 한글로 쓴다", true)).Memory.ID
	if start := hookOf(t, "s-open", "session-start", ""); !strings.Contains(start, stays) || !strings.Contains(start, goes) {
		t.Fatalf("세션 시작: %s", start)
	}
	runOK(t, "", "cloud", "add", "--all")
	if got := pushed(t); len(got.Moved) != 2 {
		t.Fatalf("%+v", got)
	}
	server, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if _, err := server.SetState(goes, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "sync")
	for i := range 2 {
		out := hookOf(t, "s-open", "session-start", "")
		if !strings.Contains(out, stays) || strings.Contains(out, goes) {
			t.Fatalf("이어 열기 %d: %q", i+1, out)
		}
	}
}

// 열려 있던 세션이 받은 기억을 올려도 그 세션은 지워졌다고도, 새로 생겼다고도 듣지 않는다.
func TestCloudPush_열려_있던_세션은_옮긴_기억을_지웠다고_듣지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	// s-1은 기억을 저장하는 세션이다(ai). 자기가 저장한 것을 옮긴 세션도 새 기억이라고 듣지 않는다.
	for _, session := range []string{"s-open", "s-1"} {
		t.Run(session, func(t *testing.T) { movedIsQuiet(t, session) })
	}
}

func movedIsQuiet(t *testing.T, session string) {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	tl, _ := ai(t)
	core := mustSave(t, tl, userRule("답은 존댓말로 한다", true)).Memory.ID
	saved := mustSave(t, tl, userRule("배포 시각은 오전으로 한다", false))
	asked := saved.Memory.ID
	unseen := mustSave(t, tl, userRule("우산 꽂이는 현관 왼쪽에 둔다", false)).Memory.ID
	start := hookOf(t, session, "session-start", "")
	if !strings.Contains(start, core) {
		t.Fatalf("세션 시작: %s", start)
	}
	if out := hookOf(t, session, "prompt", "배포 시각이 언제지?"); !strings.Contains(out, asked) {
		t.Fatalf("회상: %s", out)
	}
	moving := 3
	if session == "s-1" { // 세션이 시작한 뒤에 자기가 저장한 것
		mustSave(t, tl, userRule("회의록은 그날 올린다", false))
		moving = 4
	}
	runOK(t, "", "cloud", "add", "--all")
	if got := pushed(t); len(got.Moved) != moving {
		t.Fatalf("%+v", got)
	}
	for i := range 2 {
		if out := hookOf(t, session, "prompt", "오늘 점심 뭐 먹지"); out != "" {
			t.Errorf("옮긴 뒤 %d번째 요청: %s", i+1, out)
		}
	}
	if out := hookOf(t, session, "session-start", ""); !strings.Contains(out, core) {
		t.Errorf("이어 연 세션: %s", out)
	}
	if out := hookOf(t, session, "prompt", "오늘 점심 뭐 먹지"); out != "" {
		t.Errorf("이어 연 뒤: %s", out)
	}
	// 옮긴 기억은 읽고 고칠 수 있다
	if got, err := tl.Get(mcpserver.GetIn{IDs: []string{asked}}); err != nil || len(got.Items) != 1 || got.Items[0].Space != mcpserver.SpaceCloud {
		t.Errorf("읽기: %+v %v", got, err)
	}
	title := "배포 시각은 오후로 한다"
	if got, err := tl.Update(mcpserver.UpdateIn{ID: unseen, Title: &title}); err != nil || got.Space != mcpserver.SpaceCloud {
		t.Errorf("고치기: %+v %v", got, err)
	}
	// 옮긴 기억의 옛 변경은 되돌리지 못하지만, 지운 것이라고 하지 않는다
	for _, in := range []mcpserver.RevertIn{{Change: saved.ChangeID}, {Session: "s-1"}} {
		_, err := tl.Revert(in)
		if err == nil || strings.Contains(err.Error(), memory.ErrLedgerForgotten.Error()) || !strings.Contains(err.Error(), memory.ErrLedgerMoved.Error()) {
			t.Errorf("%+v 되돌리기: %v", in, err)
		}
	}
	// 서버에서 완전히 지우면 사본이 지운 기록을 받아, 지웠다고 알린다
	server, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if _, err := server.Forget(memory.ForgetInput{IDs: []string{asked}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "sync")
	if out := hookOf(t, session, "prompt", "오늘 점심 뭐 먹지"); !strings.Contains(out, "무효(지움): "+asked) {
		t.Errorf("서버에서 지운 뒤: %s", out)
	}
}
