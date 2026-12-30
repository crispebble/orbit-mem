package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// readdressed is the server of c started again with another public address: what still asks it by the old one gets 421.
func (c *testCloud) readdressed(t *testing.T) string {
	t.Helper()
	testtier.Heavy(t, "SQLite, localhost 서버")
	public, err := server.ParsePublicURL("http://192.168.0.10:8787")
	if err != nil {
		t.Fatal(err)
	}
	dir, _, _ := strings.Cut(c.db, "/spaces/")
	h := server.New(dir, c.accounts, nil, server.WithPublicURL(public))
	ts := httptest.NewServer(h)
	t.Cleanup(func() { ts.Close(); h.Wait() })
	return ts.URL
}

// pointAt makes the connection of this device ask address.
func pointAt(t *testing.T, address string) {
	t.Helper()
	a := account(t)
	a.URL = address
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(string(cloudDir()), "account.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCloudMoved_옛_주소의_받기는_할_일을_말하고_연결은_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add", "--personal")
	old := c.readdressed(t)
	pointAt(t, old)
	before := account(t)
	said := i18n.Errorf("cloud.err.misdirected_how", cloud.ErrMisdirected, old).Error()

	if _, errOut, code := run(t, "", "cloud", "sync"); code != 1 || !strings.Contains(errOut, said) || strings.Contains(errOut, "bad-request") {
		t.Errorf("%d %s", code, errOut)
	}
	out := runOK(t, "", "cloud", "status")
	if !strings.Contains(out, said) || !strings.Contains(out, i18n.T("cli.cloud.status.access_write")) {
		t.Errorf("%s", out)
	}
	if st := statusOf(t); st.Problem != cloud.ProblemAddress {
		t.Errorf("%+v", st)
	}
	// 훅이 띄운 받기와 세션 시작은 조용하다
	if out, errOut, code := run(t, "", "cloud", "sync", "--auto"); code != 0 || out+errOut != "" {
		t.Errorf("%d %s %s", code, out, errOut)
	}
	if note := startNote(t, "s-moved"); strings.Contains(note, "orbit-mem cloud:") || strings.Contains(note, old) {
		t.Errorf("%s", note)
	}
	if account(t) != before {
		t.Errorf("연결이 바뀌었다 %+v", account(t))
	}
	// 끊은 뒤에는 주소를 옮기라고 하지 않는다
	_, errOut, code := run(t, "", "disconnect", "--drop")
	if code != 0 || !strings.Contains(errOut, cloud.ErrMisdirected.Error()) || strings.Contains(errOut, "orbit-mem login") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestCloudMoved_옛_주소로_connect하면_새_주소를_받으라고_한다(t *testing.T) {
	c := newCloud(t)
	home(t)
	old := c.readdressed(t)
	_, errOut, code := run(t, "", "connect", old, "--code", c.code(t))
	if code != 1 || !strings.Contains(errOut, i18n.T("cli.cloud.connect.misdirected", old)) || strings.Contains(errOut, "orbit-mem login") {
		t.Errorf("%d %s", code, errOut)
	}
	if statusOf(t).Connected {
		t.Error("연결했다")
	}
}
