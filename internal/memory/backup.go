package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"modernc.org/sqlite"
)

// 백업. 사본은 VACUUM INTO로 만든다: 읽기 트랜잭션 하나의 일관된 모습을 새 파일로 쓰고,
// WAL에서 쓰는 쪽을 막지 않으며, 읽기 전용으로 연 옛 work.db에도 그대로 쓴다. 하루 사본은 그것을 압축해
// 두고(copyDaily), 이름을 정한 사본은 압축하지 않는다: 옛 실행 파일로 돌아갈 때 그대로 복사해 쓴다. 복구만 SQLite 온라인
// 백업 API(sqlite3_backup, 사본→살아 있는 DB)를 쓴다: 다른 프로세스(MCP 서버·훅)가 연 DB 파일을 갈아
// 끼우지 않고 SQLite 잠금 안에서 한 트랜잭션으로 바꾸므로, 열린 연결은 바뀐 내용을 그대로 본다.

// SchemaVersion is the schema version this binary migrates to: migrate writes it to
// meta schema.version (and the schema still sets user_version to it for older binaries).
const SchemaVersion = 8

// Why a daily backup made no copy.
const (
	SkipFresh = "fresh" // 마지막 사본이 24시간 안이다
	SkipBusy  = "busy"  // 다른 프로세스가 지금 사본을 만든다
)

// BackupOptions are the inputs of a daily backup.
type BackupOptions struct {
	Dir   string        // 백업 폴더
	Keep  int           // 남길 하루 사본 수
	Force bool          // 24시간 규칙과 관계없이 만든다
	Wait  time.Duration // 다른 프로세스가 잠금을 쥐고 있으면 기다리는 시간(0이면 바로 건너뛴다)
}

// BackupResult is what a daily backup did. Memory is the copy made, or the newest
// existing one when it was skipped.
type BackupResult struct {
	Memory    string
	Made      bool
	Skipped   string
	NotPacked error    // 만든 사본을 압축하지 못한 까닭. 사본은 압축하지 않은 꼴로 온전하다
	Removed   []string // 지운 하루 사본: 보관 날수를 넘은 것과, 앞 실행이 한 날에 남긴 두 꼴 가운데 하나
}

// DailyBackup makes the daily copy of the memory DB under the backups folder's lock.
// Without Force it does nothing while the last memory copy is less than 24 hours old.
// The old work log (work.db) is no longer copied.
func (s *Store) DailyBackup(o BackupOptions) (BackupResult, error) {
	var r BackupResult
	unlock, ok, err := backup.Lock(o.Dir, o.Wait)
	if err != nil {
		return r, i18n.Errorf("memory.err.backup", err)
	}
	if !ok {
		r.Skipped = SkipBusy
		r.Memory = lastCopy(o.Dir)
		return r, nil
	}
	defer unlock()
	// 잠금을 잡은 뒤에 다시 본다: 기다리는 동안 앞 프로세스가 만들었으면 건너뛴다.
	if !o.Force && !backup.Due(o.Dir, s.Now()) {
		r.Skipped = SkipFresh
		r.Memory = lastCopy(o.Dir)
		return r, nil
	}
	if r.Memory, r.NotPacked, err = s.copyDaily(o.Dir); err != nil {
		return r, err
	}
	r.Made = true
	// 지우지 못한 것은 다음 하루 사본이 다시 지운다.
	old, _ := backup.Prune(o.Dir, backup.PrefixMemory, o.Keep)
	pairs, _ := backup.SettlePairs(o.Dir)
	r.Removed = append(old, pairs...)
	return r, nil
}

func lastCopy(dir string) string {
	if c, ok := backup.Last(dir, backup.PrefixMemory); ok {
		return c.Path
	}
	return ""
}

// Backup writes a consistent copy into dir (memory-YYYYMMDD.sqlite.gz, one per day; a
// second copy the same day replaces the first, whatever its form) and keeps the daily
// copies of the newest keep days. A copy that cannot be compressed stays as
// memory-YYYYMMDD.sqlite. It copies whatever the time of the last copy and takes no
// lock: DailyBackup does both.
func (s *Store) Backup(dir string, keep int) (string, error) {
	dst, _, err := s.copyDaily(dir)
	if err != nil {
		return "", err
	}
	_, _ = backup.Prune(dir, backup.PrefixMemory, keep)
	return dst, nil
}

// copyDaily makes today's copy and removes the other form of it. Nothing that has a name is touched before the new
// copy is whole and has its own. notPacked is why the copy made is not compressed.
func (s *Store) copyDaily(dir string) (dst string, notPacked, err error) {
	tmp, err := copyToTemp(s.db, dir)
	if err != nil {
		return "", nil, i18n.Errorf("memory.err.backup", err)
	}
	defer os.Remove(tmp) // 압축하지 못해 이름을 얻은 뒤에는 이미 없다
	dst = filepath.Join(dir, backup.DailyName(s.Now()))
	if notPacked = packDaily(tmp, dst+backup.PackedExt); notPacked == nil {
		dst += backup.PackedExt
	} else if err := os.Rename(tmp, dst); err != nil {
		return "", nil, i18n.Errorf("memory.err.backup", err)
	}
	backup.RemoveOther(dst)
	return dst, notPacked, nil
}

// packCopy is backup.Pack; a test swaps it for one that fails or writes something else.
var packCopy = backup.Pack

// packDaily gives the compressed form of the whole copy at tmp the name dst, once what was written unpacks to the
// same bytes. After an error dst is as it was and tmp is still there.
func packDaily(tmp, dst string) error {
	f, err := newTempCopy(filepath.Dir(dst))
	if err != nil {
		return err
	}
	gz := f.Name()
	defer os.Remove(gz) // 이름을 얻은 뒤에는 이미 없다
	if err := f.Close(); err != nil {
		return err
	}
	if err := packCopy(tmp, gz); err != nil {
		return err
	}
	if err := backup.SamePacked(gz, tmp); err != nil {
		return err
	}
	return os.Rename(gz, dst)
}

// Snapshot writes a named copy (<name>-YYYYMMDDTHHMMSS.sqlite) into dir that
// daily backup rotation never removes, e.g. before a migration.
func (s *Store) Snapshot(dir, name string) (string, error) {
	return snapshot(s.db, dir, name, s.Now())
}

// snapshot writes the copy under a temp name of its own and gives it its name only when it is whole (placeCopy), so
// nobody ever sees or removes a half-written copy. It never overwrites: two copies in the same second (two
// processes included) get -2, -3…
func snapshot(db *sql.DB, dir, name string, now time.Time) (string, error) {
	tmp, err := copyToTemp(db, dir)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp) // 이름을 얻은 뒤에는 이미 없다
	return nameCopy(tmp, dir, name, now)
}

// Temp files of copies being written: tempCopyPrefix, a random part, ".tmp". No listing or rotation of the copies
// (internal/backup) knows the form. One that is tempCopyStale old was left by a process that died.
const (
	tempCopyPrefix = ".snapshot-"
	tempCopyStale  = time.Hour
)

// copyToTemp writes a consistent copy of db to a new temp file in dir (made when missing), readable by the user only.
// The caller removes the file it is given.
func copyToTemp(db *sql.DB, dir string) (string, error) {
	f, err := newTempCopy(dir)
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	err = f.Close()
	if err == nil {
		_, err = db.Exec(`VACUUM INTO ?`, tmp) // 빈 파일에는 쓴다
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", i18n.Errorf("memory.err.copy", err)
	}
	return tmp, nil
}

// newTempCopy makes an empty temp file for a copy in dir (made when missing): the name is this call's alone and only
// the user can read it. It first clears the temp files dead processes left (sweepTempCopies), which also frees the
// room they take. The caller closes and removes the file.
func newTempCopy(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, i18n.Errorf("memory.err.copy", err)
	}
	sweepTempCopies(dir)
	f, err := os.CreateTemp(dir, tempCopyPrefix+"*.tmp")
	if err != nil {
		return nil, i18n.Errorf("memory.err.copy", err)
	}
	return f, nil
}

// sweepTempCopies removes the temp copies in dir that no living process can still be writing. If one were (a machine
// asleep in the middle of a copy), that copy fails to get its name and its caller changes nothing.
func sweepTempCopies(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), tempCopyPrefix) || !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > tempCopyStale {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// nameCopy gives the whole copy at tmp the first free name <name>-YYYYMMDDTHHMMSS[-N].sqlite in dir.
func nameCopy(tmp, dir, name string, now time.Time) (string, error) {
	base := filepath.Join(dir, name+"-"+now.Local().Format("20060102T150405"))
	for i := 1; i <= 100; i++ {
		dst := base + ".sqlite"
		if i > 1 {
			dst = fmt.Sprintf("%s-%d.sqlite", base, i)
		}
		err := placeCopy(tmp, dst)
		if errors.Is(err, os.ErrExist) {
			continue // 다른 사본이 가진 이름이다
		}
		if err != nil {
			return "", i18n.Errorf("memory.err.copy", err)
		}
		return dst, nil
	}
	return "", i18n.Errorf("memory.err.copy", errors.New("too many copies in one second"))
}

// linkFile is os.Link; a test swaps it for a file system without hard links.
var linkFile = os.Link

// placeCopy moves tmp to dst, or fails with os.ErrExist when dst is there: a rename alone would overwrite another
// process's copy. A hard link does it in one step on macOS, Linux and Windows. On a file system without hard links
// the name is taken first with an empty file only this call can have made, which the rename then replaces.
func placeCopy(tmp, dst string) error {
	err := linkFile(tmp, dst)
	if err == nil {
		_ = os.Remove(tmp) // 남아도 임시 이름이라 나중에 치워진다
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Close()
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(dst) // 이 호출이 만든 빈 파일이다
	}
	return err
}

// --- 스키마 이전 전 사본 ---

type schemaShape struct {
	version int
	objects map[string]bool // type:name
	columns map[string]bool // table.column
}

var wantShape struct {
	once  sync.Once
	shape schemaShape
	err   error
}

// expectedShape is the shape migrate gives, read once from an in-memory DB.
func expectedShape() (schemaShape, error) {
	wantShape.once.Do(func() {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			wantShape.err = err
			return
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		if wantShape.err = migrate(db); wantShape.err == nil {
			wantShape.shape, wantShape.err = readShape(db)
		}
	})
	return wantShape.shape, wantShape.err
}

func readShape(db *sql.DB) (schemaShape, error) {
	sh := schemaShape{objects: map[string]bool{}, columns: map[string]bool{}}
	var err error
	if sh.version, err = dbVersion(db); err != nil {
		return sh, err
	}
	rows, err := db.Query(`SELECT m.type || ':' || m.name, ifnull(p.name, '') FROM sqlite_master m
		LEFT JOIN pragma_table_info(m.name) p ON m.type = 'table'
		WHERE m.type IN ('table','index','trigger','view') AND m.name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return sh, err
	}
	defer rows.Close()
	for rows.Next() {
		var obj, col string
		if err := rows.Scan(&obj, &col); err != nil {
			return sh, err
		}
		sh.objects[obj] = true
		if col != "" {
			sh.columns[strings.TrimPrefix(obj, "table:")+"."+col] = true
		}
	}
	return sh, rows.Err()
}

// needsSchemaChange says whether migrate would change an existing DB: it has tables
// and an older schema version (meta schema.version, see dbVersion) or a missing
// table, index or column. A new empty file has nothing to keep, and a DB a newer
// orbit-mem made is not migrated at all.
func needsSchemaChange(db *sql.DB) (bool, error) {
	info, err := schemaInfo(db)
	return info.State == SchemaOlder, err
}

// schemaBackupDir is where Open keeps the copy before a schema change: the backups
// folder next to the DB (config.Paths.Backups for the PC's memory.db).
func schemaBackupDir(path string) string { return filepath.Join(filepath.Dir(path), "backups") }

// schemaLockWait is how long Open waits for another process that is copying or changing the schema now.
var schemaLockWait = writeBusy

// migrateWithCopy changes the schema of the DB at path (older than this binary) after a copy of it is kept in the
// backups folder. No copy, no change: any failure to make the copy or give it its name is returned before migrate.
//
// The processes that open an old DB together take turns by the lock of the backups folder, and the ones after the
// first find the schema changed, so there is one copy. The lock only saves copies: when it cannot be taken (held too
// long, a file system without locks) every process still makes its own copy first, and migrate converts once by
// the DB's own write lock.
func migrateWithCopy(db *sql.DB, path string) error {
	dir := schemaBackupDir(path)
	if unlock, ok, err := backup.Lock(dir, schemaLockWait); err == nil && ok {
		defer unlock()
	}
	info, err := schemaInfo(db) // 기다리는 동안 앞 프로세스가 바꿨을 수 있다
	if err != nil {
		return i18n.Errorf("memory.err.db_open", err)
	}
	if info.State == SchemaOlder {
		if err := copyBeforeSchema(db, dir, info.DB); err != nil {
			return i18n.Errorf("memory.err.schema_backup", err)
		}
	}
	return migrate(db)
}

// copyBeforeSchema keeps a copy of db, read as schema version from, as before-schema-v<N>-….sqlite: N is the version
// the copy really holds (backup list shows it by the name). The copy is made outside the DB's write lock (VACUUM
// INTO does not run in a transaction), so another process may have changed the schema since from was read. A copy
// that already has this binary's schema is no copy of before: it is dropped while it still has its temp name, so no
// named copy, this process's or another's, is ever removed.
func copyBeforeSchema(db *sql.DB, dir string, from int) error {
	tmp, err := copyToTemp(db, dir)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) // 이름을 얻은 뒤에는 이미 없다
	v, err := copyVersion(tmp)
	if err != nil {
		return i18n.Errorf("memory.err.copy", err)
	}
	if v > from && v >= SchemaVersion {
		return nil
	}
	_, err = nameCopy(tmp, dir, fmt.Sprintf("before-schema-v%d", v), time.Now())
	return err
}

// copyVersion is the schema version of the copy at path, opened read only.
func copyVersion(path string) (int, error) {
	db, err := sql.Open("sqlite", sqlitedb.FileURI(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return dbVersion(db)
}

// --- 복구 ---

// CopyInfo describes a copy that passed the integrity check.
type CopyInfo struct {
	Memories      int `json:"memories"`
	SchemaVersion int `json:"schemaVersion"`
}

// RestoreResult is what a restore did.
type RestoreResult struct {
	From   string   `json:"from"`
	Before string   `json:"before"` // 바꾸기 전 DB의 사본
	Info   CopyInfo `json:"info"`   // 바꾼 뒤의 DB
}

// restoreWait is how long a restore waits for a running backup.
var restoreWait = time.Minute

// Restore is OpenCopy and RestoreCopy: src may be compressed.
func (s *Store) Restore(src, dir string) (RestoreResult, error) {
	ctx := context.Background()
	c, err := OpenCopy(ctx, src, dir)
	if err != nil {
		return RestoreResult{From: src}, err
	}
	defer c.Close()
	return s.RestoreCopy(ctx, c, dir)
}

// RestoreCopy replaces the memory DB with the copy: it checks the copy's
// integrity, keeps the DB as it is now in dir (before-restore-*.sqlite) and copies
// it in with SQLite's online backup in one transaction, then checks the DB again.
// If that check fails the kept copy is put back. Nothing changes when the copy is
// not an intact memory DB or the before copy cannot be made. When ctx ends before the DB as it is now is copied,
// nothing changes and the error is ctx's; from then on the restore goes on to its end, so that whoever stopped it is
// never left unsure whether the DB was replaced. The restored DB has no state of the telling of old records
// (retention.go), whatever the copy held: they are told of again before a tidy removes them, and when the state
// cannot be cleared nothing changes. The caller still closes c.
func (s *Store) RestoreCopy(ctx context.Context, c *OpenedCopy, dir string) (RestoreResult, error) {
	r := RestoreResult{From: c.Path}
	if err := c.renew(ctx); err != nil {
		return r, err
	}
	if _, err := c.Info(); err != nil {
		return r, err
	}
	unlock, ok, err := lockUntilDone(ctx, dir, restoreWait)
	if err != nil {
		return r, i18n.Errorf("memory.err.restore", err)
	}
	if ok {
		defer unlock()
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if !ok {
		return r, i18n.Errorf("memory.err.restore", errors.New("another backup is running"))
	}
	// 바꾼 뒤에 비우면 그 사이에 하루 정리가 되살린 기록을 지울 수 있다: 넣기 전에 비워 한 트랜잭션으로 함께 바꾼다.
	if err := c.clearTelling(); err != nil {
		return r, i18n.Errorf("memory.err.restore", i18n.Errorf("memory.err.restore_telling", err))
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if r.Before, err = s.Snapshot(dir, "before-restore"); err != nil {
		return r, i18n.Errorf("memory.err.restore", err)
	}
	if err := s.restoreFrom(c.file); err != nil {
		return r, i18n.Errorf("memory.err.restore", err)
	}
	if r.Info, err = readCopyInfo(s.path, s.path); err != nil {
		if berr := s.restoreFrom(r.Before); berr != nil {
			return r, i18n.Errorf("memory.err.restore_back", err, r.Before, berr)
		}
		return r, i18n.Errorf("memory.err.restore", err)
	}
	return r, nil
}

// lockUntilDone is backup.Lock that also stops waiting, without the lock, when ctx ends.
func lockUntilDone(ctx context.Context, dir string, wait time.Duration) (unlock func(), ok bool, err error) {
	const piece = 100 * time.Millisecond
	for deadline := time.Now().Add(wait); ; {
		left := max(time.Until(deadline), 0)
		unlock, ok, err = backup.Lock(dir, min(left, piece))
		if ok || err != nil || left <= piece || ctx.Err() != nil {
			return unlock, ok, err
		}
	}
}

type restorer interface {
	NewRestore(srcURI string) (*sqlite.Backup, error)
}

// restoreFrom copies every page of src into the open DB in one step (one write transaction).
func (s *Store) restoreFrom(src string) error {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		rs, ok := dc.(restorer)
		if !ok {
			return errors.New("the SQLite driver cannot restore")
		}
		b, err := rs.NewRestore(sqlitedb.FileURI(src) + "?mode=ro")
		if err != nil {
			return err
		}
		for {
			more, err := b.Step(-1)
			if err != nil {
				_ = b.Finish()
				return err
			}
			if !more {
				break
			}
		}
		return b.Finish()
	})
}
