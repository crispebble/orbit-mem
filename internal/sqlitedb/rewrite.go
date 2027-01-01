package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/diskfree"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"modernc.org/sqlite"
)

// 파일 다시 쓰기: 지운 줄과 고치기 전의 줄은 빈 쪽과 쪽 안의 빈자리에 바이트로 남는다. 살아 있는 줄만 담은 사본을 만들어 파일의 모든 쪽을
// 그것으로 바꾼다.
//
// VACUUM을 쓰지 않는 까닭: INTEGER PRIMARY KEY가 없는 표의 줄 번호를 바꿀 수 있다고 SQLite 문서가 말하고, 한 번에 커밋되어 바뀌었는지
// 미리 볼 수 없다. 여기서는 사본의 모든 줄이 같은 번호에 있는지 본 다음에만 바꾼다.

// ErrMoved says that other processes kept writing to the database while Rewrite worked; nothing was changed.
var ErrMoved = errors.New("the database changed while its file was being rewritten")

// ErrCramped says that the disk has too little room for Rewrite; nothing was changed.
var ErrCramped = errors.New("too little room on the disk to rewrite the database file")

// rewriteTries is how often Rewrite copies anew because another process wrote meanwhile.
const rewriteTries = 3

// ErrRewriting says that another Rewrite works in the folder; nothing was changed.
var ErrRewriting = errors.New("another process is rewriting a database file here")

// rewritePrefix begins the names of the temp copies of Rewrite: a random part and ".tmp" follow.
const rewritePrefix = ".rewrite-"

// rewriteLock is the lock file of the folder of a database: who has it is the only one with a temp copy there, so any other copy
// was left by a process that died. 사본에는 그때의 DB가 모두 들어 있어, 그 뒤에 지운 글도 읽힌다.
const rewriteLock = ".rewrite.lock"

// freeRoom is diskfree.Of; a test swaps it.
var freeRoom = diskfree.Of

// copied is called between the copy and putting it back; a test writes to the database there.
var copied = func() {}

// Rewrite replaces every page of the database file at path, which is in WAL, with those of a fresh copy, so that nothing of
// deleted or overwritten rows is left in it. The rows, their numbers (rowid) and the settings of the file stay as they are.
// What is replaced still lies in the -wal until EmptyWAL. An open connection of any process goes on and sees the same rows.
//
// It is all or nothing, and no write of another process is lost: when one comes between the copy and its use the copy is made
// again, and after a few times the error is ErrMoved. One works in a folder at a time (ErrRewriting), and deletes what one that
// died left there. busy is how long it waits for a lock. It takes room for two copies of the database next to it while it runs.
// No transaction may be open on the caller's own connection.
func Rewrite(path string, busy time.Duration) error {
	if _, err := os.Stat(path); err != nil { // 잠금이 없는 폴더를 만들지 않게 먼저 본다
		return err
	}
	unlock, ok, err := filelock.Lock(filepath.Join(filepath.Dir(path), rewriteLock), busy)
	if err != nil {
		return err
	} else if !ok {
		return ErrRewriting
	}
	defer unlock()
	RemoveRewrites(filepath.Dir(path))
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	// 사본과 -wal이 파일만큼씩 든다. 디스크를 채워 다른 프로세스의 쓰기까지 실패시키지 않는다.
	if free, err := freeRoom(filepath.Dir(path)); err == nil && free < 3*info.Size() {
		return fmt.Errorf("%w: %d bytes left", ErrCramped, free)
	}
	err = ErrMoved
	for range rewriteTries {
		if err = rewriteOnce(path, busy); !errors.Is(err, ErrMoved) {
			break
		}
	}
	return err
}

func rewriteOnce(path string, busy time.Duration) error {
	src, err := OpenWith(path, Options{Busy: busy, Existing: true})
	if err != nil {
		return err
	}
	defer src.Close()
	before, err := dataVersion(src)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), rewritePrefix+"*.tmp") // 본인만 읽는다
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := src.Exec(`VACUUM INTO ?`, tmp); err != nil { // 빈 파일에는 쓴다
		return err
	}
	if err := sameRows(src, tmp); err != nil {
		return err
	}
	copied()
	return putBack(path, tmp, busy, func() error {
		// 쓰기 잠금을 쥔 뒤에 본다: 사본을 만들기 시작한 뒤로 커밋된 것이 없으면 사본이 곧 지금의 DB다.
		now, err := dataVersion(src)
		if err == nil && now != before {
			err = ErrMoved
		}
		return err
	})
}

// dataVersion changes when a connection other than db's commits to the file.
func dataVersion(db *sql.DB) (v int64, err error) {
	err = db.QueryRow(`PRAGMA data_version`).Scan(&v)
	return v, err
}

// putBack copies every page of the file tmp into the database at path in one write transaction, if still, asked once the
// transaction has the lock, gives no error.
func putBack(path, tmp string, busy time.Duration, still func() error) error {
	db, err := OpenWith(path, Options{Busy: busy, Existing: true})
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		to, ok := dc.(interface {
			NewRestore(srcURI string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("the SQLite driver cannot restore")
		}
		b, err := to.NewRestore(FileURI(tmp) + "?mode=ro")
		if err != nil {
			return err
		}
		more, err := b.Step(1) // 첫 걸음이 쓰기 잠금을 잡고, 끝까지 쥔다
		if err == nil && !more {
			err = errors.New("a database of one page")
		}
		if err == nil {
			err = still()
		}
		for err == nil && more {
			more, err = b.Step(-1)
		}
		return errors.Join(err, b.Finish()) // 다 넣지 못하고 끝내면 되돌려진다
	})
}

// sameRows says with an error that the copy at path does not have every row of db under the same number.
func sameRows(db *sql.DB, path string) (err error) {
	if _, err := db.Exec(`ATTACH ? AS copied`, FileURI(path)+"?mode=ro"); err != nil {
		return err
	}
	defer func() {
		_, derr := db.Exec(`DETACH copied`)
		err = errors.Join(err, derr)
	}()
	columns := map[string][]string{}
	rows, err := db.Query(`SELECT t.name, c.name FROM pragma_table_list t JOIN pragma_table_info(t.name) c
		WHERE t.schema='main' AND t.type IN ('table','shadow') AND t.wr=0 AND t.name NOT LIKE 'sqlite_schema' AND t.name NOT LIKE 'sqlite_temp%'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return err
		}
		columns[table] = append(columns[table], column)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for table, cols := range columns {
		differ := []string{`b.rowid IS NULL`}
		for _, c := range cols {
			differ = append(differ, `a.`+quoted(c)+` IS NOT b.`+quoted(c))
		}
		var same bool
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM main.` + quoted(table) + `)=(SELECT COUNT(*) FROM copied.` + quoted(table) + `)
			AND NOT EXISTS (SELECT 1 FROM main.` + quoted(table) + ` a LEFT JOIN copied.` + quoted(table) + ` b ON b.rowid=a.rowid WHERE ` +
			strings.Join(differ, " OR ") + `)`).Scan(&same); err != nil {
			return err
		}
		if !same { // 그사이 다른 프로세스가 썼거나, 줄 번호가 바뀌었다: 어느 쪽이든 이 사본은 쓰지 않는다
			return fmt.Errorf("%w: %s", ErrMoved, table)
		}
	}
	return nil
}

func quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// SweepRewrites deletes the temp copies that a Rewrite which died left in dir. It leaves those of one that works, without waiting.
func SweepRewrites(dir string) error {
	if len(rewriteCopies(dir)) == 0 { // 보통 때는 폴더를 한 번 읽는 것뿐이다
		return nil
	}
	unlock, ok, err := filelock.Lock(filepath.Join(dir, rewriteLock), 0)
	if err != nil || !ok {
		return err
	}
	defer unlock()
	RemoveRewrites(dir)
	return nil
}

// RemoveRewrites deletes the temp copies of Rewrite in dir, for one who deletes the database there.
func RemoveRewrites(dir string) {
	for _, p := range rewriteCopies(dir) {
		_ = os.Remove(p)
	}
}

func rewriteCopies(dir string) (out []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), rewritePrefix) && e.Type().IsRegular() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// EmptyWAL writes what is in the -wal of the database at path into its file and empties the -wal. done is false when another
// connection still reads what was there before, or writes: it is then to be called again later. busy is how long it waits for
// them, and nobody can write while it waits.
func EmptyWAL(path string, busy time.Duration) (done bool, err error) {
	db, err := OpenWith(path, Options{Busy: busy, Existing: true})
	if err != nil {
		return false, err
	}
	defer db.Close()
	var stuck, log, moved int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&stuck, &log, &moved); err != nil {
		return false, err
	}
	return stuck == 0, nil
}
