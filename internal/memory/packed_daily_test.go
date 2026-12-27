package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func fileNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != backup.LockName {
			out = append(out, e.Name())
		}
	}
	return strings.Join(out, " ")
}

func swapPack(t *testing.T, f func(src, dst string) error) {
	t.Helper()
	old := packCopy
	packCopy = f
	t.Cleanup(func() { packCopy = old })
}

func mustDaily(t *testing.T, s *Store, dir string) BackupResult {
	t.Helper()
	r, err := s.DailyBackup(BackupOptions{Dir: dir, Keep: 14, Force: true})
	if err != nil || !r.Made {
		t.Fatalf("daily = %+v %v", r, err)
	}
	return r
}

func TestDailyBackup_압축한_사본_하나만_남기고_되살리면_기억_수가_같다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	for _, ti := range []string{"a", "b", "c"} {
		saveFact(t, s, ti)
	}
	r := mustDaily(t, s, dir)
	if fileNames(t, dir) != "memory-20261027.sqlite.gz" || filepath.Base(r.Memory) != "memory-20261027.sqlite.gz" || r.NotPacked != nil {
		t.Fatalf("files %q, result %+v", fileNames(t, dir), r)
	}
	if st, _ := os.Stat(r.Memory); os.PathSeparator == '/' && st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", st.Mode())
	}
	saveFact(t, s, "d")
	if rr, err := s.Restore(r.Memory, dir); err != nil || rr.Info.Memories != 3 {
		t.Fatalf("restore = %+v %v", rr, err)
	}
}

// 압축이 어디서 실패하든 다 쓴 사본은 압축하지 않은 이름으로 남고, 만든 것으로 센다.
func TestDailyBackup_압축에_실패하면_압축하지_않은_사본이_남는다(t *testing.T) {
	full := errors.New("no space left on device")
	real := packCopy
	for name, pack := range map[string]func(src, dst string) error{
		"쓰다가 실패": func(src, dst string) error { os.WriteFile(dst, []byte("반쯤"), 0o600); return full },
		"쓴 것이 원래와 다름": func(src, dst string) error { // 오류 없이 끝났지만 디스크의 것이 깨졌다
			if err := real(src, dst); err != nil {
				return err
			}
			b, _ := os.ReadFile(dst)
			b[len(b)/2] ^= 0xFF
			return os.WriteFile(dst, b, 0o600)
		},
		"다른 DB를 압축함": func(src, dst string) error {
			other := dst + ".other"
			defer os.Remove(other)
			b, _ := os.ReadFile(src)
			b[len(b)-1] ^= 1
			os.WriteFile(other, b, 0o600)
			return real(other, dst)
		},
		"압축한 파일이 사라짐": func(src, dst string) error { return os.Remove(dst) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			dir := filepath.Join(t.TempDir(), "backups")
			saveFact(t, s, "a")
			mustDaily(t, s, dir) // 같은 날의 앞 사본은 압축돼 있다
			saveFact(t, s, "b")
			swapPack(t, pack)
			r := mustDaily(t, s, dir)
			if r.NotPacked == nil || fileNames(t, dir) != "memory-20261027.sqlite" || filepath.Base(r.Memory) != "memory-20261027.sqlite" {
				t.Fatalf("files %q, result %+v", fileNames(t, dir), r)
			}
			if got := titles(t, r.Memory); got != "a,b" {
				t.Fatalf("copy = %q", got)
			}
			if backup.Due(dir, time.Now()) {
				t.Fatal("the uncompressed copy must count as today's")
			}
		})
	}
}

// 압축한 이름을 얻지 못해도(그 이름의 폴더가 있다) 사본은 남고, 그 폴더는 건드리지 않는다.
func TestDailyBackup_압축한_이름을_얻지_못하면_압축하지_않은_사본이_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	os.MkdirAll(filepath.Join(dir, "memory-20261027.sqlite.gz"), 0o700)
	saveFact(t, s, "a")
	r := mustDaily(t, s, dir)
	if r.NotPacked == nil || fileNames(t, dir) != "memory-20261027.sqlite memory-20261027.sqlite.gz" || titles(t, r.Memory) != "a" {
		t.Fatalf("files %q, result %+v", fileNames(t, dir), r)
	}
}

// 사본을 만들지 못한 실행은 있던 사본을 어느 꼴이든 그대로 둔다.
func TestDailyBackup_사본을_못_만들면_있던_사본이_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	saveFact(t, s, "a")
	r := mustDaily(t, s, dir)
	s.Close()
	if r2, err := s.DailyBackup(BackupOptions{Dir: dir, Keep: 1, Force: true}); err == nil || r2.Made {
		t.Fatalf("a closed DB made a copy: %+v", r2)
	}
	if fileNames(t, dir) != "memory-20261027.sqlite.gz" || CheckCopy(r.Memory) != nil {
		t.Fatalf("files %q", fileNames(t, dir))
	}
}

func TestDailyBackup_같은_날_다시_만들면_다른_꼴을_바꿔_놓는다(t *testing.T) {
	s, c := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	os.MkdirAll(dir, 0o700)
	saveFact(t, s, "a")
	// 압축을 모르는 옛 판이 오늘 만든 사본과, 다른 날에 만든 사본
	for _, day := range []time.Time{c.t, c.t.AddDate(0, 0, -1)} {
		snap, err := s.Snapshot(dir, "x")
		if err != nil {
			t.Fatal(err)
		}
		os.Rename(snap, filepath.Join(dir, backup.DailyName(day)))
	}
	saveFact(t, s, "b")
	r := mustDaily(t, s, dir)
	if fileNames(t, dir) != "memory-20261026.sqlite memory-20261027.sqlite.gz" || titles(t, r.Memory) != "a,b" {
		t.Fatalf("files %q", fileNames(t, dir))
	}
	mustDaily(t, s, dir) // 같은 꼴끼리도 바꿔 놓는다
	if fileNames(t, dir) != "memory-20261026.sqlite memory-20261027.sqlite.gz" {
		t.Fatalf("files %q", fileNames(t, dir))
	}
}

// 이름을 준 뒤 다른 꼴을 지우기 전에 죽은 실행: 다음 하루 사본이 온전한 쪽을 남기고 정리한다.
func TestDailyBackup_앞_실행이_남긴_두_꼴을_정리한다(t *testing.T) {
	s, c := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	saveFact(t, s, "a")
	pair := func(day time.Time, damage bool) {
		snap, err := s.Snapshot(dir, "x")
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, backup.DailyName(day))
		os.Rename(snap, p)
		if err := backup.Pack(p, p+backup.PackedExt); err != nil {
			t.Fatal(err)
		}
		if damage {
			b, _ := os.ReadFile(p + backup.PackedExt)
			os.WriteFile(p+backup.PackedExt, b[:len(b)-20], 0o600)
		}
	}
	pair(c.t.AddDate(0, 0, -2), false)
	pair(c.t.AddDate(0, 0, -1), true)
	r := mustDaily(t, s, dir)
	if got := fileNames(t, dir); got != "memory-20261025.sqlite.gz memory-20261026.sqlite memory-20261027.sqlite.gz" {
		t.Fatalf("files %q", got)
	}
	if strings.Join(r.Removed, " ") != "memory-20261026.sqlite.gz memory-20261025.sqlite" && strings.Join(r.Removed, " ") != "memory-20261025.sqlite memory-20261026.sqlite.gz" {
		t.Fatalf("removed = %v", r.Removed)
	}
	for _, cp := range mustList(t, dir) {
		if err := CheckCopy(cp.Path); err != nil {
			t.Errorf("%s: %v", cp.Name, err)
		}
	}
}

func TestDailyBackup_두_꼴이_섞여도_보관_날수를_지킨다(t *testing.T) {
	s, c := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	real := packCopy
	fail := false
	swapPack(t, func(src, dst string) error {
		if fail {
			return errors.New("fails on this day")
		}
		return real(src, dst)
	})
	for i := 0; i < 6; i++ { // 하루 걸러 압축에 실패한다
		fail = i%2 == 1
		if _, err := s.DailyBackup(BackupOptions{Dir: dir, Keep: 3, Force: true}); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(24 * time.Hour)
	}
	if got := fileNames(t, dir); got != "memory-20261030.sqlite memory-20261031.sqlite.gz memory-20261101.sqlite" {
		t.Fatalf("files %q", got)
	}
}

// 모두가 꼭 만들어야 하는 때(사람의 backup)도 차례로 만들어, 어느 때 보아도 이름을 가진 사본은 온전하다.
func TestDailyBackup_함께_여러_번_만드는_동안에도_온전한_사본이_늘_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	home := t.TempDir()
	path, dir := filepath.Join(home, "memory.db"), filepath.Join(home, "backups")
	stores := make([]*Store, 4)
	for i := range stores {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.Now = func() time.Time { return time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local) }
		stores[i] = s
	}
	saveFact(t, stores[0], "a")
	mustDaily(t, stores[0], dir)
	stop, watched := make(chan struct{}), make(chan int)
	go func() { // 지켜보는 쪽은 잠금 없이 이름으로 읽는다: 복구할 사본을 고르는 사람과 같다
		n := 0
		defer func() { watched <- n }()
		for {
			select {
			case <-stop:
				return
			default:
			}
			cp, ok := backup.Last(dir, backup.PrefixMemory)
			if !ok {
				t.Error("no copy at some moment")
				return
			}
			if err := CheckCopy(cp.Path); err != nil {
				t.Errorf("a named copy is not whole: %v", err)
				return
			}
			n++
		}
	}()
	var wg sync.WaitGroup
	for _, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				if r, err := s.DailyBackup(BackupOptions{Dir: dir, Keep: 14, Force: true, Wait: time.Minute}); err != nil || !r.Made || r.NotPacked != nil {
					t.Errorf("daily = %+v %v", r, err)
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	if n := <-watched; n == 0 {
		t.Error("the watcher never read a copy")
	}
	if got := fileNames(t, dir); got != "memory-20261027.sqlite.gz" {
		t.Fatalf("files %q", got)
	}
}
