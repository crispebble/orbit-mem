package sqlitedb

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/crispebble/orbit-mem/internal/diskfree"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrNoRoom says that the disk was full, and not what was being done: a read opens files that need room too. Told gives errors that
// are it.
var ErrNoRoom = i18n.Err("memory.err.disk_full")

// roomError is an error that came of a full disk, in words: the text of cause in it is replaced.
type roomError struct{ err, cause error }

func (e *roomError) Error() string {
	all, cause := e.err.Error(), e.cause.Error()
	if all == cause {
		return ErrNoRoom.Error()
	}
	why := i18n.T("memory.err.disk_full_why")
	if !strings.Contains(all, cause) { // 앞에서 감싼 쪽이 까닭을 적지 않았다
		return all + ": " + why
	}
	return strings.Replace(all, cause, why, 1)
}

func (e *roomError) Unwrap() error { return e.err }

func (e *roomError) Is(target error) bool { return target == ErrNoRoom }

// Told is err in words that name the full disk when that is what it came of (NoRoom), and err itself else.
func Told(err error, dir string) error {
	if errors.Is(err, ErrNoRoom) {
		return err
	}
	if cause := noRoom(err, dir); cause != nil {
		return &roomError{err, cause}
	}
	return err
}

// NoRoom says whether err, of a file in the folder dir, came of a disk with no room left. SQLite says so itself only when a
// write found none. That it cannot open a file, or an I/O error, may be for lack of room or for anything else: then the disk is
// looked at (fullCode).
func NoRoom(err error, dir string) bool { return errors.Is(err, ErrNoRoom) || noRoom(err, dir) != nil }

// noRoom is the part of err that the full disk made, nil when it was not that.
func noRoom(err error, dir string) error {
	if se, ok := errors.AsType[*sqlite.Error](err); ok {
		if fullCode(se.Code(), dir) {
			return se
		}
		return nil
	}
	if no, ok := errors.AsType[syscall.Errno](err); ok && outOfSpace(no) {
		return no
	}
	return nil
}

// fullCode says whether an error of SQLite with this (extended) code, of a file in dir, came of a full disk.
func fullCode(code int, dir string) bool {
	switch code {
	case sqlite3.SQLITE_IOERR_WRITE, sqlite3.SQLITE_IOERR_FSYNC, sqlite3.SQLITE_IOERR_DIR_FSYNC, sqlite3.SQLITE_IOERR_TRUNCATE, sqlite3.SQLITE_IOERR_SHMSIZE:
		if diskLow(dir) { // 연 파일을 늘리거나 적다 난 것이라 권한 탓이 아니다
			return true
		}
	}
	switch code & 0xff {
	case sqlite3.SQLITE_FULL:
		return true
	case sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_IOERR:
		return DiskFull(dir)
	}
	return false
}

// outOfSpace: Windows는 자리가 없다는 오류가 둘이고(ERROR_HANDLE_DISK_FULL, ERROR_DISK_FULL), syscall.ENOSPC는 그 둘이 아니다.
func outOfSpace(no syscall.Errno) bool {
	return no == syscall.ENOSPC || runtime.GOOS == "windows" && (no == 39 || no == 112)
}

const (
	roomy   = 1 << 30   // 이만큼 비었으면 디스크를 더 보지 않는다
	tryRoom = 128 << 10 // DB를 여는 데 드는 것(-wal과 32KB의 -shm)보다 넉넉하다
	lowRoom = 16 << 20  // 이보다 적으면 적다 난 오류를 자리 탓으로 본다. 꽉 찬 40MB APFS는 2.8MB가 비었다고 하면서 -shm을 늘리지 못한다
)

// DiskFull says whether a file of tryRoom bytes cannot be written in the folder dir, or the nearest one above it that is there,
// for lack of room. A test swaps it.
var DiskFull = func(dir string) bool { return isFull(dir, diskfree.Of, tryWrite) }

// diskLow says whether the disk of dir has little room left. It is no proof that a file cannot be written: it only tells what a
// write that failed came of.
var diskLow = func(dir string) bool { return isLow(dir, diskfree.Of) }

func isLow(dir string, free func(string) (int64, error)) bool {
	n, err := free(nearest(dir))
	return err == nil && n < lowRoom
}

// nearest is dir, or the nearest folder above it that is there.
func nearest(dir string) string {
	for {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return dir
		}
		dir = filepath.Dir(dir)
	}
}

// 빈자리의 수만으로는 정하지 못한다: 꽉 찬 APFS도 1MB쯤 비었다고 답한다. 그래서 적을 때는 써 본다.
func isFull(dir string, free func(string) (int64, error), try func(string) error) bool {
	dir = nearest(dir)
	if n, err := free(dir); err == nil && n >= roomy {
		return false
	}
	no, ok := errors.AsType[syscall.Errno](try(dir))
	return ok && outOfSpace(no)
}

// tryWrite writes a file of tryRoom bytes in dir and deletes it.
func tryWrite(dir string) error {
	f, err := os.CreateTemp(dir, ".room-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(make([]byte, tryRoom))
	if err == nil {
		err = f.Sync() // 자리를 미루어 잡는 파일 시스템은 여기서 모자란다고 한다
	}
	return errors.Join(err, f.Close())
}
