package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// roomHome is a computer connected as an account that has a limit (the first account of a server, its admin, has none),
// with n local memories of about 20 KB each and all of them chosen.
func roomHome(t *testing.T, n int) (*testCloud, *memory.Store) {
	t.Helper()
	c := newCloud(t)
	u, err := c.accounts.AddUser("다온")
	if err != nil {
		t.Fatal(err)
	}
	c.db = strings.Replace(c.db, c.user.Space, u.Space, 1)
	c.user = u
	home(t)
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	runOK(t, "", "cloud", "add", "--all")
	s := seed(t)
	for i := range n {
		m := memory.Memory{ID: fmt.Sprintf("m-%012d", i), Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent,
			Title: fmt.Sprintf("긴 사실 %d", i), Body: strings.Repeat(fmt.Sprintf("기억%d ", i), 2000)}
		if res, err := s.ImportWith(m, "시험", false); err != nil || res.Status != memory.ImportDone {
			t.Fatal(res, err)
		}
	}
	c.requests()
	return c, s
}

// limit sets the storage of an account. 설정이 받는 가장 작은 값(10MB)보다 작게 두려고 표에 바로 쓴다.
func (c *testCloud) limit(t *testing.T, bytes int64) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir, _, _ := strings.Cut(c.db, "/spaces/")
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT OR REPLACE INTO settings(key,value) VALUES('max_bytes',?)`, strconv.FormatInt(bytes, 10)); err != nil {
		t.Fatal(err)
	}
}

// AC-23
func TestCloudPushRoom_남은_용량보다_크면_하나도_보내지_않는다(t *testing.T) {
	c, local := roomHome(t, 20)
	c.limit(t, 700<<10) // 빈 DB(약 389KB)에 20개(글만 400KB가 넘는다)는 들어가지 않는다
	_, errOut, code := run(t, "", "cloud", "push", "--yes")
	if code != 1 || !strings.Contains(errOut, strings.SplitN(i18n.T("cloud.err.no_room"), "%", 2)[0]) || strings.Contains(errOut, i18n.T("cli.cloud.push.stopped")) {
		t.Errorf("%d %s", code, errOut)
	}
	if sent := c.requests(); strings.Contains(sent, cloudapi.PathImport) {
		t.Errorf("보냈다: %s", sent)
	}
	if len(mustList(t, local)) != 20 || len(c.memories(t)) != 0 {
		t.Error("기억이 옮겨졌다")
	}
	if kept, _ := filepath.Glob(filepath.Join(string(cloudDir()), "room-*")); len(kept) != 0 {
		t.Errorf("재던 DB가 남았다 %v", kept)
	}
	c.limit(t, 20<<20)
	if got := pushed(t); len(got.Moved) != 20 {
		t.Errorf("%+v", got)
	}
}

func TestCloudPushRoom_서버에_이미_있는_것은_세지_않는다(t *testing.T) {
	c, local := roomHome(t, 3)
	all := mustExport(t, local)
	pushed(t)
	for _, m := range all {
		if _, err := local.ImportWith(m, "시험", false); err != nil {
			t.Fatal(err)
		}
	}
	c.limit(t, 1) // 꽉 찼다
	if got := pushed(t); len(got.Moved) != 3 || len(mustList(t, local)) != 0 {
		t.Errorf("%+v", got)
	}
}

func mustExport(t *testing.T, s *memory.Store) []memory.Memory {
	t.Helper()
	list, err := s.Export()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// 0.28.0 서버에는 남은 자리를 묻는 길이 없다.
func TestCloudPushRoom_남은_자리를_모르는_서버에는_전처럼_보낸다(t *testing.T) {
	c, local := roomHome(t, 2)
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathRoom {
			http.NotFound(w, r)
			return
		}
		serve.ServeHTTP(w, r)
	})
	if got := pushed(t); len(got.Moved) != 2 || len(mustList(t, local)) != 0 {
		t.Errorf("%+v", got)
	}
}

// 어림이 틀려(여기서는 남은 자리를 모르는 서버) 도중에 막혀도 이 기기의 기억은 빠지지 않고, 자리를 만든 뒤 다시 돌리면 이어진다.
func TestCloudPushRoom_도중에_용량이_차면_기억이_남고_다시_돌리면_이어진다(t *testing.T) {
	c, local := roomHome(t, 20)
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathRoom {
			http.NotFound(w, r)
			return
		}
		serve.ServeHTTP(w, r)
	})
	c.limit(t, 700<<10)
	_, errOut, code := run(t, "", "cloud", "push", "--yes")
	if code != 1 || !strings.Contains(errOut, cloud.ErrPushFull.Error()) || !strings.Contains(errOut, server.ErrFull.Error()) || strings.Contains(errOut, i18n.T("cli.cloud.push.stopped")) {
		t.Errorf("%d %s", code, errOut)
	}
	if n := len(c.memories(t)); n == 0 || n == 20 || len(mustList(t, local)) != 20 {
		t.Errorf("서버 %d개, 이 기기 %d개", n, len(mustList(t, local)))
	}
	c.limit(t, 20<<20)
	if got := pushed(t); len(got.Moved) != 20 || len(c.memories(t)) != 20 || len(mustList(t, local)) != 0 {
		t.Errorf("%+v", got)
	}
}

// AC-23: 읽기 전용과 달리 이 기기에 대신 저장하지 않는다.
func TestCloudWrite_용량이_차면_까닭을_답하고_이_기기에_저장하지_않는다(t *testing.T) {
	c, local := roomHome(t, 0)
	c.limit(t, 1)
	tl, _ := ai(t)
	_, err := tl.Save(cloudWork("못 들어가는 사실"))
	if err == nil || !strings.Contains(err.Error(), server.ErrFull.Error()) {
		t.Errorf("%v", err)
	}
	if len(mustList(t, local)) != 0 || len(c.memories(t)) != 0 {
		t.Error("어딘가에 저장됐다")
	}
}
