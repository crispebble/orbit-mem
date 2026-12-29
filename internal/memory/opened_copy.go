package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// OpenedCopy is a copy of the memory DB made ready to read by OpenCopy. A compressed copy is unpacked once and
// everything a restore reads comes from that one file.
type OpenedCopy struct {
	Path string // 고른 사본: 말과 오류는 늘 이 이름을 쓴다
	dir  string // 푸는 폴더
	file string // 읽을 SQLite 파일: Path 자신이거나 dir에 둔 임시 파일
}

// unpackCopy is backup.Unpack; a test swaps it for one that cannot write.
var unpackCopy = backup.Unpack

// OpenCopy makes the copy at path ready to read. When path is not there and its compressed form is, that one is
// used, and Path of the result says so. A compressed copy (a name ending in .gz) is unpacked to a private temp file
// in dir, which is made when missing and needs free space of the DB's size; a damaged one is an error and leaves
// nothing. When ctx ends while it unpacks, nothing is left either and the error is ctx's. The caller calls Close.
// OpenCopy does not check that the content is an intact memory DB: Info does.
func OpenCopy(ctx context.Context, path, dir string) (*OpenedCopy, error) {
	path = backup.Find(path)
	c := &OpenedCopy{Path: path, dir: dir, file: path}
	st, err := os.Stat(path)
	if err != nil {
		return nil, i18n.Errorf("memory.err.copy_check", path, err)
	}
	if !st.Mode().IsRegular() {
		return nil, i18n.Errorf("memory.err.copy_check", path, errors.New("not a file"))
	}
	if c.packed() {
		if err := c.unpack(ctx); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *OpenedCopy) packed() bool { return filepath.Ext(c.Path) == backup.PackedExt }

func (c *OpenedCopy) unpack(ctx context.Context) error {
	f, err := newTempCopy(c.dir)
	if err != nil {
		return err
	}
	err = unpackCopy(c.Path, untilDone{ctx, f})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, backup.ErrDamaged) {
			return i18n.Errorf("memory.err.copy_damaged", c.Path, err)
		}
		return i18n.Errorf("memory.err.copy_unpack", c.Path, c.dir, err)
	}
	c.file = f.Name()
	return nil
}

// untilDone writes to w until ctx ends, and fails from then on.
type untilDone struct {
	ctx context.Context
	w   io.Writer
}

func (u untilDone) Write(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.w.Write(p)
}

// Close removes the temp file, when there is one. The copy itself stays. It may be called more than once.
func (c *OpenedCopy) Close() {
	if c.file == c.Path {
		return
	}
	// WAL 방식 DB를 압축한 것이면 읽기 전용으로 열어도 곁 파일이 생기고, 읽기 전용 연결은 그것을 지우지 못한다.
	for _, ext := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(c.file + ext)
	}
}

// renew makes the unpacked file look new again, or unpacks the copy again when the file is gone. A person may leave
// the question before a restore open for hours, and then the file looks like one a dead process left
// (sweepTempCopies), also to the copy the restore itself makes first.
func (c *OpenedCopy) renew(ctx context.Context) error {
	if c.file == c.Path {
		return nil
	}
	now := time.Now()
	if os.Chtimes(c.file, now, now) == nil {
		return nil
	}
	c.Close()
	if !c.packed() { // readyRestore가 만든 임시 파일이었다
		c.file = c.Path
		return nil
	}
	return c.unpack(ctx)
}

// readyRestore takes the state of the telling of old records (retention.go) out of what a restore reads, so the
// records it brings back are told of anew before a tidy removes them, and gives it a new epoch (schema9.go). The restore then replaces the DB in one
// transaction, and no tidy ever sees the restored records with the old state. The copy at Path is never written: an
// uncompressed one that has either is copied to a temp file first, which needs free space of the DB's size.
func (c *OpenedCopy) readyRestore() error {
	db, err := sql.Open("sqlite", sqlitedb.FileURI(c.file)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='meta'`).Scan(&n); err != nil || n == 0 {
		return err // meta가 없는 아주 옛 사본에는 상태도 없다
	}
	var clock int
	if err := db.QueryRow(`SELECT COUNT(*), (SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='space_clock') FROM meta WHERE key=?`,
		metaRetention).Scan(&n, &clock); err != nil || n+clock == 0 {
		return err // 순번 표가 없는 사본은 스키마 9로 올릴 때 새 epoch를 얻는다
	}
	if c.file == c.Path {
		tmp, err := copyToTemp(db, c.dir)
		if err != nil {
			return err
		}
		c.file = tmp
	}
	db.Close() // 같은 파일을 쓰기 전에 닫는다: WAL 방식이면 마지막 연결이 닫힐 때 곁 파일이 합쳐진다
	w, err := sql.Open("sqlite", sqlitedb.FileURI(c.file)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	_, err = w.Exec(`DELETE FROM meta WHERE key=?`, metaRetention)
	if err == nil && clock > 0 {
		_, err = w.Exec(newEpochSQL)
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}

// Info runs the integrity check on the copy and reads what a person needs to choose it. A copy that is not an
// intact memory DB is an error.
func (c *OpenedCopy) Info() (CopyInfo, error) { return readCopyInfo(c.file, c.Path) }

// readCopyInfo reads the SQLite file at path, opened read only; name is what an error calls it.
func readCopyInfo(path, name string) (CopyInfo, error) {
	var info CopyInfo
	st, err := os.Stat(path)
	if err != nil {
		return info, i18n.Errorf("memory.err.copy_check", name, err)
	}
	if !st.Mode().IsRegular() {
		return info, i18n.Errorf("memory.err.copy_check", name, errors.New("not a file"))
	}
	db, err := sql.Open("sqlite", sqlitedb.FileURI(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return info, i18n.Errorf("memory.err.copy_check", name, err)
	}
	defer db.Close()
	rows, err := db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return info, i18n.Errorf("memory.err.copy_check", name, err)
	}
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			return info, i18n.Errorf("memory.err.copy_check", name, err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return info, i18n.Errorf("memory.err.copy_check", name, err)
	}
	if len(problems) > 0 {
		if len(problems) > 3 {
			problems = append(problems[:3], "…")
		}
		return info, i18n.Errorf("memory.err.copy_check", name, errors.New(strings.Join(problems, "; ")))
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&info.Memories); err != nil {
		return info, i18n.Errorf("memory.err.copy_check", name, err)
	}
	// 판의 정본은 meta schema.version이다(옛 실행 파일은 user_version을 자기 판으로 되돌린다).
	if info.SchemaVersion, err = dbVersion(db); err != nil {
		return info, i18n.Errorf("memory.err.copy_check", name, err)
	}
	return info, nil
}

// ForgottenIn counts the memories in the copy whose ids are in forgotten now: the ones a restore would bring back
// although they were forgotten after the copy was made. The copy is opened read only; a copy that holds no memory
// the live DB forgot gives 0.
func (s *Store) ForgottenIn(c *OpenedCopy) (int, error) {
	db, err := sql.Open("sqlite", sqlitedb.FileURI(c.file)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, i18n.Errorf("memory.err.copy_check", c.Path, err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id FROM memories`)
	if err != nil {
		return 0, i18n.Errorf("memory.err.copy_check", c.Path, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, i18n.Errorf("memory.err.copy_check", c.Path, err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, i18n.Errorf("memory.err.copy_check", c.Path, err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	list, _ := json.Marshal(ids)
	var n int
	// 사본의 id를 한 목록으로 넘겨 이 DB의 forgotten에서 센다(사본을 ATTACH하지 않아 읽기 전용으로 둔다).
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM forgotten WHERE id IN (SELECT value FROM json_each(?))`, string(list)).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}
