package main

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func TestServerCLI_끊을_때_사본은_컴퓨터에만_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	do := runner(t, map[string]string{dataEnv: dir, "ORBIT_LANG": "ko"})
	do("user", "add", "하영")
	if r := do("device", "list", "하영"); !strings.Contains(r.out, "연결이 없습니다") {
		t.Errorf("빈 목록: %+v", r)
	}
	s, err := server.OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, err := s.UserNamed("하영")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []server.Kind{server.KindDevice, server.KindApp} {
		code, _, err := s.NewCode(u.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, d, err := s.Connect(code, "연결할 것")
		if err != nil {
			t.Fatal(err)
		}
		db, err := sqlitedb.Open(dir+"/server.db", 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE devices SET kind=? WHERE id=?`, kind, d.ID); err != nil {
			t.Fatal(err)
		}
		db.Close()
		r := do("device", "revoke", "하영", d.ID)
		if r.code != 0 || !strings.Contains(r.out, "연결 "+d.ID) {
			t.Errorf("%s: %+v", kind, r)
		}
		if got := strings.Contains(r.out, "사본"); got != (kind == server.KindDevice) {
			t.Errorf("%s: %q", kind, r.out)
		}
	}
}
