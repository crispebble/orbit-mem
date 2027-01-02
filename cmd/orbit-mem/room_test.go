package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 명령이 DB를 열지 못했을 때, 디스크가 찼으면 그 말만 하고 아니면 SQLite의 말을 그대로 보인다.
func TestCommands_디스크가_차면_공간이_없다고_말한다(t *testing.T) {
	h := home(t)
	full := sqlitedb.DiskFull
	t.Cleanup(func() { sqlitedb.DiskFull = full })
	if err := os.Mkdir(filepath.Join(h, "memory.db"), 0o700); err != nil { // 폴더는 DB로 열리지 않는다(14)
		t.Fatal(err)
	}
	const save = `{"kind":"fact","title":"memory","appliesTo":"user","source":{"kind":"work","ref":"r"}}`
	for _, disk := range []bool{true, false} {
		sqlitedb.DiskFull = func(string) bool { return disk }
		for _, c := range []struct {
			stdin string
			args  []string
		}{
			{"", []string{"list"}},
			{"", []string{"forget", "m-000000000001", "--yes"}},
			{save, []string{"tool", "memory_save", "--host", "claude"}},
		} {
			out, errOut, code := run(t, c.stdin, c.args...)
			said := out + errOut
			if code == 0 || strings.Contains(said, "no room left on the disk") != disk || strings.Contains(said, "(14)") == disk || disk && strings.Contains(said, "internal error") {
				t.Errorf("%v, 디스크가 참 %v: 코드 %d %q", c.args, disk, code, said)
			}
		}
	}
}
