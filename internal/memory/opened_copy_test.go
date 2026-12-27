package memory

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// packedCopy is a compressed daily copy of s in dir, the only form of its day.
func packedCopy(t *testing.T, s *Store, dir string) string {
	t.Helper()
	snap, err := s.Snapshot(dir, "before-test")
	if err != nil {
		t.Fatal(err)
	}
	gz := filepath.Join(dir, backup.DailyName(s.Now())+backup.PackedExt)
	if err := backup.Pack(snap, gz); err != nil {
		t.Fatal(err)
	}
	os.Remove(snap)
	return gz
}

// tempFiles are the temp files of copies in dir, their -wal and -shm included.
func tempFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, tempCopyPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// countUnpacks counts how many times a copy is unpacked while the test runs.
func countUnpacks(t *testing.T) *int {
	t.Helper()
	n, old := new(int), unpackCopy
	unpackCopy = func(path string, w io.Writer) error { *n++; return old(path, w) }
	t.Cleanup(func() { unpackCopy = old })
	return n
}

func TestRestore_압축한_사본으로_되살리면_기억_수가_같다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	for _, ti := range []string{"a", "b", "c"} {
		saveFact(t, s, ti)
	}
	gz := packedCopy(t, s, dir)
	was, _ := os.ReadFile(gz)
	saveFact(t, s, "d")
	r, err := s.Restore(gz, dir)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Count(); n != 3 || r.Info.Memories != 3 || r.From != gz || titles(t, r.Before) != "a,b,c,d" {
		t.Fatalf("restored %d memories, %+v", n, r)
	}
	if err := CheckCopy(s.path); err != nil {
		t.Fatalf("live DB after restore: %v", err)
	}
	if now, _ := os.ReadFile(gz); !bytes.Equal(now, was) {
		t.Fatal("the copy itself changed")
	}
	if l := tempFiles(t, dir); len(l) != 0 {
		t.Fatalf("left %v", l)
	}
}

// 사람이 사본을 고르고 되살리기까지 사본을 세 번 읽지만 푸는 것은 한 번이다.
func TestOpenCopy_한_번_풀어_확인과_대조와_복구에_쓴다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	gone := forgetQuote(t, s, "지울 기억")
	saveFact(t, s, "남길 기억")
	gz := packedCopy(t, s, dir)
	if _, err := s.Forget(ForgetInput{IDs: []string{gone.ID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	n := countUnpacks(t)
	c, err := OpenCopy(gz, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if l := tempFiles(t, dir); len(l) != 1 {
		t.Fatalf("temp files = %v", l)
	} else if st, _ := os.Stat(l[0]); os.PathSeparator == '/' && st.Mode().Perm() != 0o600 {
		t.Fatalf("temp file mode = %v", st.Mode())
	}
	if info, err := c.Info(); err != nil || info.Memories != 2 || info.SchemaVersion != SchemaVersion {
		t.Fatalf("info = %+v %v", info, err)
	}
	if f, err := s.ForgottenIn(c); err != nil || f != 1 {
		t.Fatalf("forgotten = %d %v", f, err)
	}
	if _, err := s.RestoreCopy(c, dir); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if *n != 1 || len(tempFiles(t, dir)) != 0 {
		t.Fatalf("unpacked %d times, left %v", *n, tempFiles(t, dir))
	}
}

// 경로만 받는 함수도 두 꼴을 받고 임시 파일을 남기지 않는다.
func TestReadCopyInfo와_ForgottenInCopy는_압축한_사본도_읽는다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	gone := forgetQuote(t, s, "지울 기억")
	gz := packedCopy(t, s, dir)
	if _, err := s.Forget(ForgetInput{IDs: []string{gone.ID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if info, err := ReadCopyInfo(gz); err != nil || info.Memories != 1 {
		t.Fatalf("info = %+v %v", info, err)
	}
	if n, err := s.ForgottenInCopy(gz); err != nil || n != 1 {
		t.Fatalf("forgotten = %d %v", n, err)
	}
	if err := CheckCopy(gz); err != nil {
		t.Fatal(err)
	}
	if l := tempFiles(t, dir); len(l) != 0 {
		t.Fatalf("left %v", l)
	}
}

func TestOpenCopy_압축하지_않은_이름으로도_압축한_사본을_찾는다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	saveFact(t, s, "a")
	gz := packedCopy(t, s, dir)
	c, err := OpenCopy(strings.TrimSuffix(gz, backup.PackedExt), dir)
	if err != nil || c.Path != gz {
		t.Fatalf("opened %+v %v", c, err)
	}
	c.Close()
}

func TestRestore_깨지거나_잘린_압축_사본이면_아무것도_바꾸지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	home := t.TempDir()
	dir := filepath.Join(home, "backups")
	saveFact(t, s, "a")
	gz := packedCopy(t, s, dir)
	whole, _ := os.ReadFile(gz)
	flipped := bytes.Clone(whole)
	flipped[len(whole)/2] ^= 0xFF
	// 온전한 gzip 안의 DB가 깨진 것도 있다: gzip 검사값이 아니라 무결성 검사가 막는다.
	broken := filepath.Join(home, "broken.sqlite")
	var plain bytes.Buffer
	if err := backup.Unpack(gz, &plain); err != nil {
		t.Fatal(err)
	}
	b := plain.Bytes()
	for i := 4096 * 2; i < 4096*6; i++ {
		b[i] = 0xA5
	}
	os.WriteFile(broken, b, 0o600)
	brokenGz := filepath.Join(home, "broken.gz")
	if err := backup.Pack(broken, brokenGz); err != nil {
		t.Fatal(err)
	}
	brokenDB, _ := os.ReadFile(brokenGz)
	saveFact(t, s, "b")
	for name, content := range map[string][]byte{"잘림": whole[:len(whole)/2], "끝이 없음": whole[:len(whole)-1], "가운데가 깨짐": flipped, "빈 파일": {}, "DB가 깨짐": brokenDB} {
		os.WriteFile(gz, content, 0o600)
		_, infoErr := ReadCopyInfo(gz)
		_, restoreErr := s.Restore(gz, dir)
		for what, err := range map[string]error{"ReadCopyInfo": infoErr, "Restore": restoreErr} {
			if err == nil || !strings.Contains(err.Error(), gz) || strings.Contains(err.Error(), tempCopyPrefix) {
				t.Errorf("%s: %s = %v", name, what, err)
			}
		}
		if got := titles(t, s.path); got != "a,b" {
			t.Fatalf("%s: live DB changed: %q", name, got)
		}
		if l := mustList(t, dir); len(l) != 1 { // before-restore-*도 만들지 않는다
			t.Errorf("%s: copies = %+v", name, l)
		}
		if l := tempFiles(t, dir); len(l) != 0 {
			t.Errorf("%s: left %v", name, l)
		}
	}
	if _, err := s.ForgottenInCopy(gz + ".none" + backup.PackedExt); err == nil {
		t.Error("a missing compressed copy must be an error")
	}
}

// 푸는 데는 DB만 한 빈 자리가 든다: 모자라면 쓴 만큼을 치우고 까닭을 말한다.
func TestOpenCopy_풀다가_쓰지_못하면_임시_파일을_남기지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	saveFact(t, s, "a")
	gz := packedCopy(t, s, dir)
	full := errors.New("no space left on device")
	old := unpackCopy
	t.Cleanup(func() { unpackCopy = old })
	unpackCopy = func(path string, w io.Writer) error {
		w.Write(make([]byte, 4096))
		return full
	}
	_, err := s.Restore(gz, dir)
	if !errors.Is(err, full) || !strings.Contains(err.Error(), gz) || !strings.Contains(err.Error(), "free space") {
		t.Fatalf("err = %v", err)
	}
	if l := tempFiles(t, dir); len(l) != 0 {
		t.Fatalf("left %v", l)
	}
	if l := mustList(t, dir); len(l) != 1 {
		t.Fatalf("copies = %+v", l)
	}
}

// 사람이 복구할지 묻는 자리에 오래 두면 푼 파일이 죽은 프로세스의 것처럼 보인다: 치워졌으면 다시 풀고, 아직
// 있으면 복구가 스스로 만드는 사본이 치우지 않는다.
func TestRestoreCopy_푼_파일이_오래됐거나_치워졌어도_되살린다(t *testing.T) {
	s, _ := newTestStore(t)
	dir := filepath.Join(t.TempDir(), "backups")
	saveFact(t, s, "a")
	gz := packedCopy(t, s, dir)
	saveFact(t, s, "b")
	for name, wait := range map[string]func(tmp string){
		"치워짐": func(tmp string) { os.Remove(tmp) },
		"오래됨": func(tmp string) { old := time.Now().Add(-2 * tempCopyStale); os.Chtimes(tmp, old, old) },
	} {
		c, err := OpenCopy(gz, dir)
		if err != nil {
			t.Fatal(err)
		}
		wait(tempFiles(t, dir)[0])
		r, err := s.RestoreCopy(c, dir)
		c.Close()
		if err != nil || r.Info.Memories != 1 {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
		if l := tempFiles(t, dir); len(l) != 0 {
			t.Fatalf("%s: left %v", name, l)
		}
	}
}

// 손으로 압축한 memory.db는 WAL 방식이라 읽기만 해도 곁에 -wal, -shm이 생긴다. 그것까지 치운다.
func TestOpenCopy_WAL_DB를_압축한_것도_곁_파일을_남기지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	home := t.TempDir()
	dir := filepath.Join(home, "backups")
	os.MkdirAll(dir, 0o700)
	saveFact(t, s, "a")
	snap, err := s.Snapshot(home, "before-test")
	if err != nil {
		t.Fatal(err)
	}
	db, _ := sql.Open("sqlite", sqlitedb.FileURI(snap))
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	gz := filepath.Join(home, "mine.db.gz")
	if err := backup.Pack(snap, gz); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Restore(gz, dir); err != nil || r.Info.Memories != 1 {
		t.Fatalf("restore = %+v %v", r, err)
	}
	if l := tempFiles(t, dir); len(l) != 0 {
		t.Fatalf("left %v", l)
	}
}
