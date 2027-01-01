package server

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// unopened는 공간의 DB 자리에 폴더를 두어 SQLite가 열지 못하게(14) 한다.
func (w *web) unopened(u User, full bool) {
	w.t.Helper()
	w.server.Wait()
	old := sqlitedb.DiskFull
	w.t.Cleanup(func() { sqlitedb.DiskFull = old })
	sqlitedb.DiskFull = func(string) bool { return full }
	file := w.spaceFile(u)
	for _, p := range []string{file, file + "-wal", file + "-shm"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			w.t.Fatal(err)
		}
	}
	if err := os.Mkdir(file, 0o700); err != nil {
		w.t.Fatal(err)
	}
}

// 서버의 디스크가 차서 공간을 열지 못하면 저장은 그 까닭을 말하고, 컴퓨터는 나중에 다시 보낸다. 다른 까닭이면 전처럼 서버의 오류다.
func TestWrite_서버의_디스크가_차서_난_실패는_까닭을_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, full := range map[string]bool{"디스크가 참": true, "다른 까닭": false} {
		t.Run(name, func(t *testing.T) {
			w := newPublicWeb(t)
			a := w.appOf("하영", AccessWrite)
			c := w.computer("하영")
			w.save(c.token, "규칙", "주제")
			w.later(time.Minute)
			c.sync()
			in := c.make("memory_save", rule("새 규칙", "새 글", "새 주제"))
			w.unopened(c.user, full)
			out := c.send(in, time.Second)
			if !out.Retry || out.Outcome != "" || out.Error == nil || (out.Why == ErrDiskLow.Error()) != full || (out.Error.Code == host.CodeInternal) == full {
				t.Errorf("저장의 답 %+v %+v", out, out.Error)
			}
			st, code := w.do("POST", cloudapi.PathForget, c.token, cloudapi.ForgetIn{IDs: []string{"m-000000000001"}}, nil)
			if (code == cloudapi.CodeFull) != full || (code == cloudapi.CodeInternal) == full {
				t.Errorf("지우기의 답 %d %s", st, code)
			}
			if text, failed := a.call("memory_save", note("새 기억", "product:panel")); !failed || (text == ErrDiskLow.Error()) != full {
				t.Errorf("앱의 저장: %s", text)
			}
			if text, failed := a.call("memory_find", map[string]any{}); !failed || strings.Contains(text, ErrDiskLow.Error()) {
				t.Errorf("앱의 찾기: %s", text)
			}
		})
	}
}

// 공간은 열었는데 도구가 쓰다가 디스크가 찬 때다.
func TestWrite_도구가_쓰다가_디스크가_차도_까닭을_말한다(t *testing.T) {
	w := newWeb(t)
	c := w.computer("하영")
	w.save(c.token, "규칙", "주제")
	w.later(time.Minute)
	c.sync()
	in := c.make("memory_save", rule("새 규칙", "새 글", "새 주제"))
	folder := t.TempDir()
	old := sqlitedb.DiskFull
	t.Cleanup(func() { sqlitedb.DiskFull = old })
	sqlitedb.DiskFull = func(string) bool { return true }
	w.server.Wait()
	w.server.spaces.mu.Lock()
	w.server.spaces.services[c.user.Space] = host.New(host.Setup{DB: folder})
	w.server.spaces.mu.Unlock()
	if out := c.send(in, time.Second); !out.Retry || out.Outcome != "" || out.Why != ErrDiskLow.Error() || out.Error == nil || out.Error.Code != host.CodeTool {
		t.Errorf("늦은 저장의 답 %+v %+v", out, out.Error)
	}
	if out := w.call(c.token, "memory_save", rule("새 규칙", "새 글", "새 주제"), memory.Position{}); out.Error == nil || out.Error.Message != ErrDiskLow.Error() {
		t.Errorf("저장의 답 %+v", out.Error)
	}
	w.server.Wait()
}
