package pack

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 벡터 파일(ORBIT_HOME/search-vectors.db)은 기억 DB와 따로 두는 SQLite 파일이고, 언제든 다시 만들 수 있다. 그래서 깨지면 치워 두지
// 않고 지운다: 치워 둔 파일에는 그 뒤에 영구 삭제한 기억의 벡터가 남는다. 만들고 지우고 쓰는 것은 Lock을 쥔 쪽만 하고, 잠금 없이
// 하는 것은 읽기(Searcher)와 기억의 줄 지우기(Forget)뿐이다. 벡터에서 기억의 글을 짐작할 수 있으므로 주인만 읽게 한다.

// The files in ORBIT_HOME that hold the vectors, and the lock of the one who writes them.
const (
	VectorsName = "search-vectors.db"
	LockName    = "search-vectors.lock"
)

// vectorsVersion is the user_version of the vector file.
const vectorsVersion = 1

const vectorsSchema = `
CREATE TABLE models(fingerprint TEXT PRIMARY KEY, name TEXT NOT NULL, version TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '', error_at INTEGER NOT NULL DEFAULT 0, told_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE vectors(fingerprint TEXT NOT NULL, memory_id TEXT NOT NULL, text_key BLOB NOT NULL, v BLOB NOT NULL,
  PRIMARY KEY(fingerprint, memory_id)) WITHOUT ROWID;
CREATE TABLE skips(fingerprint TEXT NOT NULL, memory_id TEXT NOT NULL, text_key BLOB NOT NULL, tries INTEGER NOT NULL,
  error TEXT NOT NULL, PRIMARY KEY(fingerprint, memory_id)) WITHOUT ROWID;
PRAGMA user_version=1;
`

const (
	// quickBusy is how long a find and a forget wait for another process: a find has little time, and what a
	// forget misses the next fill removes.
	quickBusy = 100 * time.Millisecond
	fillBusy  = 5 * time.Second
)

// secure_delete: 지운 벡터의 바이트가 파일의 빈자리에 남지 않게 한다.
var vectorsPragmas = []string{"synchronous(NORMAL)", "secure_delete(1)"}

var (
	errDamaged = errors.New("pack: the vector file is damaged")
	errNewer   = errors.New("pack: the vector file was made by a newer orbit-mem")
)

// Lock takes the lock that writing the vector file and moving or removing a pack folder need, waiting up to wait. ok
// is false when another holder still has it. The lock file is made when it is missing, and always stays.
func Lock(home string, wait time.Duration) (unlock func(), ok bool, err error) {
	return filelock.Lock(filepath.Join(home, LockName), wait)
}

// vectorFile is an open vector file.
type vectorFile struct{ db *sql.DB }

func (f *vectorFile) close() { f.db.Close() }

// openVectors opens the vector file that is there, without the lock. The error is fs.ErrNotExist when there is no
// file, or one that is still being made; damaged tells whether it has to be made again.
func openVectors(home string) (*vectorFile, error) { return openVectorsWithin(home, quickBusy) }

// openVectorsWithin is openVectors for one who can wait for other processes up to busy.
func openVectorsWithin(home string, busy time.Duration) (*vectorFile, error) {
	db, err := sqlitedb.OpenWith(filepath.Join(home, VectorsName),
		sqlitedb.Options{Busy: busy, Pragmas: vectorsPragmas, Existing: true})
	if err != nil {
		return nil, err
	}
	made, err := checkVectors(db)
	if err == nil && !made {
		err = fs.ErrNotExist
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &vectorFile{db}, nil
}

// makeVectors opens the vector file for a fill. It makes the file when it is missing, and makes it anew when it is
// damaged. The caller holds Lock.
func makeVectors(home string) (*vectorFile, error) {
	f, err := tryMakeVectors(home)
	if !damaged(err) {
		return f, err
	}
	if err := removeVectors(home); err != nil {
		return nil, err
	}
	return tryMakeVectors(home)
}

func tryMakeVectors(home string) (*vectorFile, error) {
	path := filepath.Join(home, VectorsName)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		// 지우다 멈춘 자리에는 옛 WAL만 남아 있을 수 있다. 새 파일이 그것을 제 것으로 읽지 않게 한다.
		if err := removeVectors(home); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	// SQLite가 -wal과 -shm에 이 파일의 권한을 물려주므로, 열기 전에 파일을 만들고 권한을 맞춘다.
	made, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	made.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	db, err := sqlitedb.OpenWith(path, sqlitedb.Options{Busy: fillBusy, Pragmas: vectorsPragmas})
	if err != nil {
		return nil, err
	}
	if err := prepareVectors(db); err != nil {
		db.Close()
		return nil, err
	}
	return &vectorFile{db}, nil
}

func prepareVectors(db *sql.DB) error {
	made, err := checkVectors(db)
	if err != nil {
		return err
	}
	if !made {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(vectorsSchema); err != nil {
			return err
		}
		return tx.Commit()
	}
	var found string
	if err := db.QueryRow(`PRAGMA quick_check(1)`).Scan(&found); err != nil {
		return err
	}
	if found != "ok" {
		return errDamaged
	}
	return nil
}

// checkVectors says whether db has the tables of this version; made is false for an empty file.
func checkVectors(db *sql.DB) (made bool, err error) {
	// 한 문장으로 읽는다. 따로 읽으면 그 사이에 만드는 쪽이 커밋해, 표는 있는데 판은 0인 깨진 파일로 보인다.
	var version, tables, all int
	err = db.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version),
		COUNT(*) FILTER (WHERE type='table' AND name IN ('models','vectors','skips')), COUNT(*) FROM sqlite_master`).Scan(&version, &tables, &all)
	switch {
	case err != nil:
		return false, err
	case version > vectorsVersion:
		return false, errNewer
	case version == vectorsVersion && tables == 3:
		return true, nil
	case version == 0 && all == 0:
		return false, nil
	}
	return false, errDamaged
}

// removeVectors removes the vector file and the files SQLite keeps beside it. The caller holds Lock.
func removeVectors(home string) error {
	path := filepath.Join(home, VectorsName)
	// 본 파일이 먼저다: 도중에 여는 쪽이 WAL을 잃은 파일이 아니라 없는 파일을 본다.
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// damaged says whether err means that the file is no whole database of vectors, which waiting does not mend.
func damaged(err error) bool {
	const corrupt, notADatabase = 11, 26 // SQLITE_CORRUPT, SQLITE_NOTADB
	var code interface{ Code() int }
	if errors.As(err, &code) {
		c := code.Code() & 0xff
		return c == corrupt || c == notADatabase
	}
	return errors.Is(err, errDamaged)
}

// each visits the vectors of one fingerprint. Every read of vectors goes through it, so vectors of two fingerprints
// never meet. v is valid only during the visit.
func (f *vectorFile) each(fingerprint string, visit func(id, textKey string, v []byte)) error {
	rows, err := f.db.Query(`SELECT memory_id, text_key, v FROM vectors WHERE fingerprint=?`, fingerprint)
	if err != nil {
		return err
	}
	defer rows.Close()
	var id, key, v sql.RawBytes
	for rows.Next() {
		if err := rows.Scan(&id, &key, &v); err != nil {
			return err
		}
		visit(string(id), string(key), v)
	}
	return rows.Err()
}

// skip is a memory whose text could not be encoded.
type skip struct {
	textKey string
	tries   int
}

func (f *vectorFile) skips(fingerprint string) (map[string]skip, error) {
	rows, err := f.db.Query(`SELECT memory_id, text_key, tries FROM skips WHERE fingerprint=?`, fingerprint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]skip{}
	for rows.Next() {
		var id string
		var key []byte
		var tries int
		if err := rows.Scan(&id, &key, &tries); err != nil {
			return nil, err
		}
		out[id] = skip{string(key), tries}
	}
	return out, rows.Err()
}

// ids are the memories with a vector or a failure of any fingerprint.
func (f *vectorFile) ids() ([]string, error) {
	rows, err := f.db.Query(`SELECT memory_id FROM vectors UNION SELECT memory_id FROM skips`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// statement is one SQL statement with its arguments.
type statement struct {
	query string
	args  []any
}

// write runs statements in one transaction, so that a killed process leaves all of them or none.
func (f *vectorFile) write(statements ...statement) error {
	tx, err := f.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range statements {
		if _, err := tx.Exec(s.query, s.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// use enters the pack of fingerprint. fresh forgets the failures of earlier fills.
func (f *vectorFile) use(fingerprint, name, version string, fresh bool) error {
	s := []statement{{`INSERT INTO models(fingerprint, name, version) VALUES(?,?,?) ON CONFLICT DO NOTHING`, []any{fingerprint, name, version}}}
	if fresh {
		s = append(s, statement{`DELETE FROM skips WHERE fingerprint=?`, []any{fingerprint}}, clearFault(fingerprint))
	}
	return f.write(s...)
}

func clearFault(fingerprint string) statement {
	return statement{`UPDATE models SET error='', error_at=0 WHERE fingerprint=? AND error<>''`, []any{fingerprint}}
}

// setFault keeps why the encoder does not work. error_at is when the trouble began: a fault that goes on is one
// error, which the user is told once (told_at).
func (f *vectorFile) setFault(fingerprint, text string, now time.Time) error {
	return f.write(statement{`UPDATE models SET error=?, error_at=CASE WHEN error='' THEN ? ELSE error_at END WHERE fingerprint=?`,
		[]any{text, now.UnixMilli(), fingerprint}})
}

// put stores a vector. One that was made shows that the encoder works and that the memory can be encoded, but not that
// what it computes is right: a ScoreError stays until the check of the pack passes (use).
func (f *vectorFile) put(fingerprint, id, textKey string, v []byte) error {
	return f.write(
		statement{`INSERT INTO vectors(fingerprint, memory_id, text_key, v) VALUES(?,?,?,?)
			ON CONFLICT(fingerprint, memory_id) DO UPDATE SET text_key=excluded.text_key, v=excluded.v`, []any{fingerprint, id, []byte(textKey), v}},
		statement{`DELETE FROM skips WHERE fingerprint=? AND memory_id=?`, []any{fingerprint, id}},
		statement{`UPDATE models SET error='', error_at=0 WHERE fingerprint=? AND error<>'' AND substr(error, 1, ?)<>?`,
			[]any{fingerprint, len(scoreMark), scoreMark}})
}

// putFailure counts a failure of the memory. Failures of another text do not count.
func (f *vectorFile) putFailure(fingerprint, id, textKey, reason string) error {
	return f.write(statement{`INSERT INTO skips(fingerprint, memory_id, text_key, tries, error) VALUES(?,?,?,1,?)
		ON CONFLICT(fingerprint, memory_id) DO UPDATE SET
		  tries=CASE WHEN text_key=excluded.text_key THEN tries+1 ELSE 1 END, text_key=excluded.text_key, error=excluded.error`,
		[]any{fingerprint, id, []byte(textKey), reason}})
}

// drop removes the rows of memories: those of one fingerprint, or of all when it is empty.
func (f *vectorFile) drop(fingerprint string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	where, args := ` WHERE memory_id IN (SELECT value FROM json_each(?))`, []any{string(list)}
	if fingerprint != "" {
		where, args = where+` AND fingerprint=?`, append(args, fingerprint)
	}
	return f.write(statement{`DELETE FROM vectors` + where, args}, statement{`DELETE FROM skips` + where, args})
}

// Forget removes the vectors of memories that were removed for good, those of every pack, whether or not a pack is
// in use. Call it after the memories are gone. It does not wait for a fill that is running: a fill looks again
// whether the memory is there after it wrote its vector. Without a vector file it does nothing. After an error the
// vectors may still be there; the next Work removes them.
func Forget(home string, ids []string) error {
	err := forget(home, ids)
	if !damaged(err) {
		return err
	}
	// 깨진 파일에는 지울 벡터가 남아 있을 수 있고, 확장팩이 꺼져 있으면 고쳐 줄 채우기가 없다. 그사이 누가 새로 만들었을 수
	// 있으니 잠금을 쥐고 한 번 더 본다.
	unlock, ok, lockErr := Lock(home, 0)
	if lockErr != nil || !ok {
		return err
	}
	defer unlock()
	if err := forget(home, ids); !damaged(err) {
		return err
	}
	return removeVectors(home)
}

func forget(home string, ids []string) error {
	f, err := openVectors(home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("pack: forget vectors: %w", err)
	}
	defer f.close()
	return f.drop("", ids)
}
