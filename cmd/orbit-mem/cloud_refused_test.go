package main

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func (c *testCloud) end(t *testing.T) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	if err := c.accounts.Revoke(c.user.ID, statusOf(t).Device); err != nil {
		t.Fatal(err)
	}
}

// wantRefused is how the status is of a connection the server refused: nothing of what it may do or sends.
func wantRefused(t *testing.T) {
	t.Helper()
	out := runOK(t, "", "cloud", "status")
	if !strings.Contains(out, i18n.T("cli.cloud.note.unauthorized")) {
		t.Errorf("거절을 말하지 않는다:\n%s", out)
	}
	for _, not := range []string{i18n.T("cli.cloud.status.access_write"), i18n.T("cli.cloud.status.access_read"), i18n.T("cli.cloud.choice.some", i18n.T("cli.cloud.choice.personal"))} {
		if strings.Contains(out, not) {
			t.Errorf("거절된 연결에 %q를 말한다:\n%s", not, out)
		}
	}
	if js := runOK(t, "", "cloud", "status", "--json"); strings.Contains(js, `"access"`) || statusOf(t).Problem != cloud.ProblemUnauthorized {
		t.Errorf("%s", js)
	}
}

func TestCloudRefused_받아서_안_거절은_권한과_보내는_것을_말하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--personal")
	c.end(t)
	run(t, "", "cloud", "sync")
	wantRefused(t)
}

func TestCloudRefused_명령이_거절되면_받기_전에도_상태와_세션_시작이_안다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--personal")
	c.end(t)
	if _, errOut, code := run(t, "", "cloud", "devices"); code != 1 {
		t.Fatalf("끊긴 연결: %d %s", code, errOut)
	}
	wantRefused(t)
	if note := startNote(t, "s-refused"); !strings.Contains(note, "refuses this device") {
		t.Errorf("%s", note)
	}
}

func TestCloudRefused_저장이_거절되면_받기_전에도_상태가_안다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--personal")
	tl, _ := ai(t)
	c.end(t)
	if out, err := tl.Save(fact("거절될 저장", "user")); err == nil {
		t.Fatalf("끊긴 연결에 저장했다: %+v", out)
	}
	wantRefused(t)
}

func TestCloudReadOnly_고른_것이_있을_때만_남아_있다고_한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	const kept = "What you chose is kept"
	c, _ := connectedHome(t)
	c.setAccess(t, "read")
	runOK(t, "", "cloud", "sync")
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, readOnlyText) || strings.Contains(out, kept) {
		t.Errorf("고른 것이 없다:\n%s", out)
	}
	if out := runOK(t, "", "cloud", "remove", "--personal"); !strings.Contains(out, readOnlyText) || strings.Contains(out, kept) {
		t.Errorf("고른 것이 없다:\n%s", out)
	}
	c.setAccess(t, "write")
	runOK(t, "", "cloud", "sync")
	runOK(t, "", "cloud", "add", "--personal", "repo")
	c.setAccess(t, "read")
	runOK(t, "", "cloud", "sync")
	for _, args := range [][]string{{"cloud", "status"}, {"cloud", "remove", "--personal"}} {
		if out := runOK(t, "", args...); !strings.Contains(out, kept) {
			t.Errorf("%v: 고른 것이 남아 있다:\n%s", args, out)
		}
	}
}

func TestCloudDevices_끊기는_연결이라고_하고_사본은_컴퓨터의_것만_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	_, other, err := c.accounts.Connect(c.code(t), "다른 연결")
	if err != nil {
		t.Fatal(err)
	}
	out := runOK(t, "", "cloud", "devices", "revoke", other.ID)
	if !strings.Contains(out, "connection "+other.ID) || !strings.Contains(out, "If it was a computer") {
		t.Errorf("%s", out)
	}
}
