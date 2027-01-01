package sqlitedb

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// failures는 SQLite가 실제로 낸 오류다: 쪽을 더 늘리지 못함(13), 파일을 열지 못함(14), 쓰기 금지(8), 없는 표(1).
func failures(t *testing.T) (full, cantOpen, readOnly, other error) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "a.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE line (body TEXT); PRAGMA max_page_count=2`); err != nil {
		t.Fatal(err)
	}
	_, full = db.Exec(`INSERT INTO line VALUES(hex(zeroblob(99999)))`)
	_, other = db.Exec(`INSERT INTO nothing VALUES(1)`)
	_, err = db.Exec(`PRAGMA query_only=1`)
	if err != nil {
		t.Fatal(err)
	}
	_, readOnly = db.Exec(`INSERT INTO line VALUES('x')`)
	if err := os.Mkdir(filepath.Join(dir, "folder.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, cantOpen = Open(filepath.Join(dir, "folder.db"), time.Second)
	for name, pair := range map[string]struct {
		err  error
		code string
	}{"full": {full, "(13)"}, "cantOpen": {cantOpen, "(14)"}, "readOnly": {readOnly, "(8)"}, "other": {other, "(1)"}} {
		if pair.err == nil || !strings.Contains(pair.err.Error(), pair.code) {
			t.Fatalf("%s: %v", name, pair.err)
		}
	}
	return full, cantOpen, readOnly, other
}

// fullDisk는 시험하는 동안 디스크가 찼는지를 full로 답하게 한다.
func fullDisk(t *testing.T, full bool) {
	t.Helper()
	old := DiskFull
	t.Cleanup(func() { DiskFull = old })
	DiskFull = func(string) bool { return full }
}

func TestNoRoom_열지_못한_까닭은_디스크를_보고_정하고_다른_까닭은_디스크_탓이_아니다(t *testing.T) {
	full, cantOpen, readOnly, other := failures(t)
	noSpace := &fs.PathError{Op: "mkdir", Path: "/x", Err: syscall.ENOSPC}
	denied := &fs.PathError{Op: "open", Path: "/x", Err: syscall.EACCES}
	for _, c := range []struct {
		name            string
		err             error
		onFull, onRoomy bool
	}{
		{"SQLite가 꽉 찼다고 함", full, true, true},
		{"쓰다가 ENOSPC", noSpace, true, true},
		{"열지 못함", cantOpen, true, false},
		{"감싼 것", fmt.Errorf("앞: %w", cantOpen), true, false},
		{"쓰기 금지", readOnly, false, false},
		{"권한 없음", denied, false, false},
		{"없는 표", other, false, false},
		{"SQLite가 아닌 것", errors.New("unable to open database file (14)"), false, false},
		{"없음", nil, false, false},
	} {
		for _, disk := range []bool{true, false} {
			fullDisk(t, disk)
			want := c.onRoomy
			if disk {
				want = c.onFull
			}
			if got := NoRoom(c.err, "/x"); got != want {
				t.Errorf("%s, 디스크가 참 %v: %v", c.name, disk, got)
			}
			told := Told(c.err, "/x")
			if errors.Is(told, ErrNoRoom) != want || !want && told != c.err || want && !errors.Is(told, c.err) {
				t.Errorf("%s, 디스크가 참 %v: %v", c.name, disk, told)
			}
		}
	}
}

func TestTold_디스크_이야기를_하고_앞의_말은_남긴다(t *testing.T) {
	was := i18n.Current()
	t.Cleanup(func() { i18n.Set(was) })
	i18n.Set(i18n.KO)
	full, cantOpen, _, _ := failures(t)
	fullDisk(t, true)
	for _, c := range []struct {
		err  error
		want string
	}{
		{full, "디스크에 남은 공간이 없어 저장하지 못했습니다. 공간을 만든 뒤 다시 하세요"},
		{i18n.Errorf("memory.err.db_open", cantOpen), "기억 DB를 열 수 없습니다: 디스크에 남은 공간이 없습니다. 공간을 만든 뒤 다시 하세요"},
		{&fs.PathError{Op: "mkdir", Path: "/x", Err: syscall.ENOSPC}, "mkdir /x: 디스크에 남은 공간이 없습니다. 공간을 만든 뒤 다시 하세요"},
	} {
		told := Told(c.err, "/x")
		if told.Error() != c.want || Told(told, "/x") != told {
			t.Errorf("%q\n바라는 것 %q", told, c.want)
		}
	}
	i18n.Set(i18n.EN)
	if got := Told(full, "/x").Error(); got != "There is no room left on the disk, so this could not be saved. Free some space and try again" {
		t.Errorf("%q", got)
	}
}

// 빈자리의 수만으로는 모른다: 꽉 찬 APFS도 1MB쯤 비었다고 답한다. 넉넉하면 묻지 않고, 적으면 써 본다.
func TestIsFull_빈자리가_적을_때만_써_보고_정한다(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name string
		free int64
		ferr error
		try  error
		want bool
		asks bool
	}{
		{"넉넉함", 10 << 30, nil, syscall.ENOSPC, false, false},
		{"적고 써지지 않음", 1 << 20, nil, &fs.PathError{Err: syscall.ENOSPC}, true, true},
		{"없고 써지지 않음", 0, nil, syscall.ENOSPC, true, true},
		{"적지만 써짐", 1 << 20, nil, nil, false, true},
		{"적고 권한이 없음", 0, nil, syscall.EACCES, false, true},
		{"잴 수 없고 써지지 않음", 0, errors.ErrUnsupported, syscall.ENOSPC, true, true},
	} {
		asked := ""
		got := isFull(filepath.Join(dir, "없는", "폴더"), func(string) (int64, error) { return c.free, c.ferr }, func(d string) error { asked = d; return c.try })
		if got != c.want || (asked != "") != c.asks || asked != "" && asked != dir {
			t.Errorf("%s: %v, 써 본 곳 %q", c.name, got, asked)
		}
	}
	if DiskFull(dir) {
		t.Error("이 컴퓨터의 디스크가 찼다고 한다")
	}
	if err := tryWrite(dir); err != nil {
		t.Error(err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("써 본 파일이 남았다: %v %v", left, err)
	}
}

// 꽉 찬 APFS에는 128KB 파일은 써지는데 -shm을 늘리지 못하는 구간이 있다(SQLITE_IOERR_SHMSIZE). 써 보는 검사만으로는 그것을 모른다.
func TestFullCode_쓰다_난_입출력_오류는_빈자리가_적으면_디스크_탓이고_나머지는_써_보고_정한다(t *testing.T) {
	const (
		never = iota // 디스크 탓이 아니다
		tried        // 써지지 않을 때만
		low          // 빈자리가 적기만 해도
	)
	oldFull, oldLow := DiskFull, diskLow
	t.Cleanup(func() { DiskFull, diskLow = oldFull, oldLow })
	for name, c := range map[string]struct{ code, blames int }{
		"IOERR_SHMSIZE":   {4874, low},
		"IOERR_WRITE":     {778, low},
		"IOERR_FSYNC":     {1034, low},
		"IOERR_DIR_FSYNC": {1290, low},
		"IOERR_TRUNCATE":  {1546, low},
		"IOERR":           {10, tried},
		"IOERR_READ":      {266, tried},
		"IOERR_ACCESS":    {3338, tried},
		"IOERR_SHMOPEN":   {4618, tried}, // 권한이 없어도 난다
		"CANTOPEN":        {14, tried},
		"READONLY":        {8, never},
		"AUTH":            {23, never},
		"CORRUPT":         {11, never},
	} {
		for _, disk := range []int{never, low, tried} { // 넉넉함, 적지만 써짐, 적고 써지지 않음
			DiskFull = func(string) bool { return disk == tried }
			diskLow = func(string) bool { return disk != never }
			want := c.blames == low && disk != never || c.blames == tried && disk == tried
			if got := fullCode(c.code, "/x"); got != want {
				t.Errorf("%s, 디스크 %d: %v", name, disk, got)
			}
		}
	}
	if !fullCode(13, "/x") {
		t.Error("SQLite가 꽉 찼다고 했다")
	}
}

func TestIsLow_빈자리의_수로_정하고_재지_못하면_아니다(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		free int64
		err  error
		want bool
	}{{0, nil, true}, {2848 << 10, nil, true}, {lowRoom, nil, false}, {1 << 40, nil, false}, {0, errors.ErrUnsupported, false}} {
		asked := ""
		if got := isLow(filepath.Join(dir, "없는", "폴더"), func(d string) (int64, error) { asked = d; return c.free, c.err }); got != c.want || asked != dir {
			t.Errorf("%d %v: %v, 본 곳 %q", c.free, c.err, got, asked)
		}
	}
}
