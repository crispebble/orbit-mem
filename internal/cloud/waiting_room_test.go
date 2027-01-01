package cloud

import (
	"os"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 서버에 닿지 않아 보낼 목록에 적다가 디스크가 찼으면 그렇다고 말한다.
func TestOffline_디스크가_차서_목록에_적지_못하면_까닭을_말한다(t *testing.T) {
	korean(t)
	s := newSending(t)
	must(t, s.sync())
	_, err := s.d.Choose(func(c *Choice) error { c.All = true; return nil })
	must(t, err)
	s.off()
	full := sqlitedb.DiskFull
	t.Cleanup(func() { sqlitedb.DiskFull = full })
	for _, name := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(s.d.WaitingDB() + name); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	must(t, os.Mkdir(s.d.WaitingDB(), 0o700)) // 폴더는 DB로 열리지 않는다(14)
	local, err := memory.Open(t.TempDir() + "/memory.db")
	must(t, err)
	defer local.Close()
	tools := mcpserver.NewTools(local, mcpserver.Options{Cloud: s.d.Space})
	for _, disk := range []bool{true, false} {
		sqlitedb.DiskFull = func(string) bool { return disk }
		_, err := tools.Save(mcpserver.SaveIn{Kind: memory.KindFact, Title: "새 기억", AppliesTo: "user", Source: mcpserver.SourceIn{Kind: memory.SourceWork, Ref: "r"}})
		if err == nil || strings.Contains(err.Error(), "디스크에 남은 공간이 없어 저장하지 못했습니다") != disk {
			t.Errorf("디스크가 참 %v: %v", disk, err)
		}
	}
}
