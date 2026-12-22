package memory

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 스키마를 바꾸기 전의 사본은 여러 프로세스가 함께 처음 열어도 하나이고, 온전히 제 이름을 얻은 뒤에만 스키마를 바꾼다.

// openTogether opens path from n connections at once and gives their errors.
func openTogether(path string, n int) []error {
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, n)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s, err := Open(path)
			if err == nil {
				s.Close()
			}
			errs[i] = err
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

// noSchemaTurns makes the opens of the test go on together when one has the lock of the backups folder, as when the
// lock cannot be taken: all of them reach the copy and migrate at once.
func noSchemaTurns(t *testing.T) {
	t.Helper()
	was := schemaLockWait
	schemaLockWait = 0
	t.Cleanup(func() { schemaLockWait = was })
}

// schema7File is a schema 7 DB to copy for each round, and how many memories it holds.
func schema7File(t *testing.T) (db []byte, memories int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b, f.memories
}

func putDB(t *testing.T, db []byte) (path, dir string) {
	t.Helper()
	home := t.TempDir()
	path = filepath.Join(home, "memory.db")
	if err := os.WriteFile(path, db, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, filepath.Join(home, "backups")
}

// wantSchema7Copies checks every copy in dir (an intact schema 7 DB of n memories, private, named by its version) and
// that nothing else but the lock file is there, and gives how many copies there are.
func wantSchema7Copies(t *testing.T, dir string, n int) int {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	list := mustList(t, dir)
	for _, c := range list {
		ci, err := ReadCopyInfo(c.Path)
		if err != nil || ci.SchemaVersion != 7 || ci.Memories != n || !strings.HasPrefix(c.Name, "before-schema-v7-") {
			t.Fatalf("%s: %+v %v", c.Name, ci, err)
		}
		if st, err := os.Stat(c.Path); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
			t.Fatalf("%s의 권한 %v %v", c.Name, st.Mode(), err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "before-schema-v7-") && e.Name() != backup.LockName {
			t.Fatalf("남은 파일 %s", e.Name())
		}
	}
	return len(list)
}

func TestOpen_함께_처음_열어도_모두_열리고_이전_전_사본은_정확히_하나다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	db, n := schema7File(t)
	for round := range 30 {
		path, dir := putDB(t, db)
		for i, err := range openTogether(path, 4) {
			if err != nil {
				t.Fatalf("round %d 열기 %d: %v", round, i, err)
			}
		}
		if got := wantSchema7Copies(t, dir, n); got != 1 {
			t.Fatalf("round %d: 사본 %d개", round, got)
		}
		if v, err := dbVersion(rawDB(t, path)); err != nil || v != SchemaVersion {
			t.Fatalf("round %d: 판 %d %v", round, v, err)
		}
	}
}

// 잠금은 사본을 하나로 줄일 뿐이다. 다른 일이 잠금을 오래 쥐어도 각자 사본을 먼저 뜨고, 이미 바뀐 DB를 뜬 사본은 이름을 얻지 않는다.
func TestOpen_백업_잠금을_못_잡아도_사본을_먼저_남기고_이전_전_사본만_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	noSchemaTurns(t)
	db, n := schema7File(t)
	for round := range 20 {
		path, dir := putDB(t, db)
		unlock, ok, err := backup.Lock(dir, 0)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		errs := openTogether(path, 4)
		unlock()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d 열기 %d: %v", round, i, err)
			}
		}
		if got := wantSchema7Copies(t, dir, n); got < 1 {
			t.Fatalf("round %d: 이전 전 사본이 없다", round)
		}
		var adjusted int // 차례를 지키지 못해도 변환은 DB 쓰기 잠금으로 한 번이다: v7DB의 겹침 둘이 한 줄씩
		if err := rawDB(t, path).QueryRow(`SELECT COUNT(*) FROM ledger WHERE proposal_kind=?`, ChangeMigrateSeat).Scan(&adjusted); err != nil || adjusted != 2 {
			t.Fatalf("round %d: 조정 줄 %d %v", round, adjusted, err)
		}
	}
}

func TestOpen_사본이_제_이름을_얻지_못하면_스키마를_바꾸지_않고_다음_열기가_다시_한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	db, n := schema7File(t)
	path, dir := putDB(t, db)
	before := pinStates(t, rawDB(t, path))
	t.Cleanup(func() { linkFile = os.Link })
	linkFile = func(tmp, _ string) error { // 링크도 이름 바꾸기도 되지 않는다
		_ = os.Remove(tmp)
		return errors.ErrUnsupported
	}
	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("사본 없이 이전했다")
	}
	raw := rawDB(t, path)
	if v, err := dbVersion(raw); err != nil || v != 7 || !mapsEqual(pinStates(t, raw), before) {
		t.Fatalf("판 %d %v", v, err)
	}
	if got := wantSchema7Copies(t, dir, n); got != 0 {
		t.Fatalf("실패한 사본이 이름을 얻었다: %d", got)
	}
	linkFile = os.Link
	if errs := openTogether(path, 1); errs[0] != nil {
		t.Fatal(errs[0])
	}
	if got := wantSchema7Copies(t, dir, n); got != 1 {
		t.Fatalf("다시 연 뒤 사본 %d개", got)
	}
}

func TestCopyBeforeSchema_이름은_사본의_실제_판이고_이미_바뀐_DB의_사본은_남기지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	db, n := schema7File(t)
	path, dir := putDB(t, db)
	// 판 6을 읽은 뒤 옛 실행 파일이 7로 올렸다: 7이 8로 가기 전 모습이므로 7로 남긴다.
	if err := copyBeforeSchema(rawDB(t, path), dir, 6); err != nil {
		t.Fatal(err)
	}
	if got := wantSchema7Copies(t, dir, n); got != 1 {
		t.Fatalf("사본 %d개", got)
	}
	cur, _ := newTestStore(t)
	if err := copyBeforeSchema(cur.DB(), dir, 7); err != nil {
		t.Fatal(err)
	}
	if got := wantSchema7Copies(t, dir, n); got != 1 {
		t.Fatalf("이미 바뀐 DB의 사본이 남았거나 다른 사본이 지워졌다: %d개", got)
	}
}

func TestPlaceCopy_이미_있는_사본을_덮어쓰지_않는다(t *testing.T) {
	t.Cleanup(func() { linkFile = os.Link })
	for name, link := range map[string]func(string, string) error{
		"하드 링크":       os.Link,
		"하드 링크가 없는 곳": func(string, string) error { return errors.ErrUnsupported },
	} {
		t.Run(name, func(t *testing.T) {
			linkFile = link
			dir := t.TempDir()
			tmp, taken, free := filepath.Join(dir, "tmp"), filepath.Join(dir, "taken"), filepath.Join(dir, "free")
			for p, text := range map[string]string{tmp: "새 사본", taken: "다른 사본"} {
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := placeCopy(tmp, taken); !errors.Is(err, os.ErrExist) {
				t.Fatalf("있는 이름: %v", err)
			}
			if b, _ := os.ReadFile(taken); string(b) != "다른 사본" {
				t.Fatalf("다른 사본이 바뀌었다: %q", b)
			}
			if err := placeCopy(tmp, free); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(free); string(b) != "새 사본" {
				t.Fatalf("옮긴 사본 %q", b)
			}
			if _, err := os.Stat(tmp); !os.IsNotExist(err) {
				t.Fatalf("임시 파일이 남았다: %v", err)
			}
		})
	}
}

func TestSnapshot_죽은_프로세스의_임시_파일은_사본으로_세지_않고_다음_사본_때_치운다(t *testing.T) {
	s, _ := newTestStore(t)
	for name, copyNow := range map[string]func(dir string) error{
		"이름을 정한 사본": func(dir string) error { _, err := s.Snapshot(dir, "before-import"); return err },
		"하루 사본": func(dir string) error {
			_, err := s.DailyBackup(BackupOptions{Dir: dir, Keep: 14, Force: true})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			put := func(name string, age time.Duration) string {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, []byte("쓰다 만 사본"), 0o600); err != nil {
					t.Fatal(err)
				}
				at := time.Now().Add(-age)
				if err := os.Chtimes(p, at, at); err != nil {
					t.Fatal(err)
				}
				return p
			}
			dead := put(tempCopyPrefix+"1.tmp", 2*tempCopyStale)
			live := put(tempCopyPrefix+"2.tmp", 0) // 다른 프로세스가 지금 쓰는 것일 수 있다
			mine := put("notes.tmp", 2*tempCopyStale)
			if l := mustList(t, dir); len(l) != 0 {
				t.Fatalf("임시 파일이 사본으로 보인다: %+v", l)
			}
			if err := copyNow(dir); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dead); !os.IsNotExist(err) {
				t.Errorf("죽은 임시 파일이 남았다: %v", err)
			}
			for _, p := range []string{live, mine} {
				if _, err := os.Stat(p); err != nil {
					t.Errorf("치우면 안 되는 파일: %v", err)
				}
			}
			if l := mustList(t, dir); len(l) != 1 {
				t.Fatalf("사본 %+v", l)
			}
		})
	}
}
