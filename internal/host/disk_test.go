package host_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// DB를 열지 못했을 때, 디스크가 찼으면 그렇다고 말하고 아니면 SQLite의 말을 그대로 둔다.
func TestDo_열지_못한_까닭이_찬_디스크면_그렇다고_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	was, full := i18n.Current(), sqlitedb.DiskFull
	t.Cleanup(func() { i18n.Set(was); sqlitedb.DiskFull = full })
	i18n.Set(i18n.KO)
	db := filepath.Join(t.TempDir(), "memory.db")
	if err := os.Mkdir(db, 0o700); err != nil { // 폴더는 DB로 열리지 않는다(14)
		t.Fatal(err)
	}
	f := fakeAdapter{t: t, svc: host.New(host.Setup{DB: db, LocalFiles: true}), name: "host-x", session: "s"}
	save := map[string]any{"name": "memory_save", "args": map[string]any{"kind": "fact", "title": "기억", "appliesTo": "user", "source": map[string]any{"kind": "work", "ref": "r"}}}
	find := map[string]any{"name": "memory_find", "args": map[string]any{"query": "기억"}}
	for _, disk := range []bool{true, false} {
		sqlitedb.DiskFull = func(string) bool { return disk }
		for name, in := range map[string]map[string]any{"저장": save, "찾기": find} {
			_, err := f.do(host.OpCall, in)
			if err == nil || err.Code != host.CodeInternal || err.NoRoom != disk || strings.Contains(err.Message, "디스크에 남은 공간이 없습니다") != disk || strings.Contains(err.Message, "(14)") == disk {
				t.Errorf("%s, 디스크가 참 %v: %+v", name, disk, err)
			}
		}
	}
}
