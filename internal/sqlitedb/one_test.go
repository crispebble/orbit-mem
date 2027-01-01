package sqlitedb

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func openOne(t *testing.T, pragmas ...string) (*One, string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "one.db")
	db, err := OpenWith(path, Options{Busy: time.Second, Pragmas: []string{"journal_mode(WAL)"}})
	must(t, err)
	_, err = db.Exec(`CREATE TABLE t(v TEXT)`)
	must(t, errors.Join(err, db.Close()))
	o, err := OpenOne(path, Options{Busy: time.Second, Pragmas: pragmas})
	must(t, err)
	return o, path
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(db *sql.DB, v string) error { _, err := db.Exec(`INSERT INTO t VALUES(?)`, v); return err }

func values(t *testing.T, db *sql.DB) (out string) {
	t.Helper()
	must(t, db.QueryRow(`SELECT ifnull(group_concat(v, ' '),'') FROM (SELECT v FROM t ORDER BY rowid)`).Scan(&out))
	return out
}

func TestOne_해_본_것은_그_안에서_끝낸_트랜잭션까지_모두_무른다(t *testing.T) {
	for name, pragmas := range map[string][]string{"WAL": nil, "만드는 파일": Making} {
		t.Run(name, func(t *testing.T) {
			o, _ := openOne(t, pragmas...)
			defer o.Close()
			db := o.DB()
			must(t, errors.Join(put(db, "앞"), db.Close()))
			asked := errors.New("하는 일의 오류")
			err := o.Try(func() error {
				db := o.DB()
				defer db.Close()
				must(t, put(db, "바로"))
				kept, err := db.Begin()
				must(t, err)
				_, err = kept.Exec(`INSERT INTO t VALUES('끝냄')`)
				must(t, errors.Join(err, kept.Commit()))
				undone, err := db.Begin()
				must(t, err)
				_, err = undone.Exec(`INSERT INTO t VALUES('물림')`)
				must(t, errors.Join(err, undone.Rollback()))
				if got := values(t, db); got != "앞 바로 끝냄" {
					t.Errorf("하는 동안 %q", got)
				}
				return asked
			})
			if err != asked {
				t.Errorf("%v", err)
			}
			db = o.DB()
			defer db.Close()
			if got := values(t, db); got != "앞" {
				t.Errorf("무른 뒤 %q", got)
			}
		})
	}
}

// 디스크가 차면 SQLite가 바깥 트랜잭션까지 무르고, 그 뒤의 쓰기는 파일에 남는다. 그것을 모르고 다음 일을 하면 해 본 것이 섞인다.
func TestOne_해_보는_중에_바깥_트랜잭션이_끝났으면_알린다(t *testing.T) {
	o, _ := openOne(t)
	defer o.Close()
	if err := o.Try(func() error {
		db := o.DB()
		defer db.Close()
		_, err := db.Exec(`ROLLBACK`)
		return errors.Join(err, put(db, "남는 것"))
	}); !errors.Is(err, errOver) {
		t.Errorf("%v", err)
	}
}

func TestOne_앞의_것을_닫기_전에는_다음_것을_쓰지_못한다(t *testing.T) {
	o, _ := openOne(t)
	defer o.Close()
	first, second := o.DB(), o.DB()
	defer second.Close()
	must(t, put(first, "하나"))
	if err := put(second, "둘"); !errors.Is(err, ErrLent) {
		t.Errorf("%v", err)
	}
	if err := o.Try(func() error { t.Error("돌렸다"); return nil }); !errors.Is(err, ErrLent) {
		t.Errorf("%v", err)
	}
	must(t, errors.Join(first.Close(), put(second, "둘")))
}

func TestOne_다_만든_파일은_혼자서도_모두_있고_WAL로_열린다(t *testing.T) {
	o, path := openOne(t, Making...)
	db := o.DB()
	must(t, errors.Join(put(db, "적은 것"), db.Close()))
	must(t, o.Settle())
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Errorf("%v %v", files, err)
	}
	db, err := OpenWith(path, Options{Busy: time.Second, ReadOnly: true})
	must(t, err)
	defer db.Close()
	var mode string
	must(t, db.QueryRow(`PRAGMA journal_mode`).Scan(&mode))
	if got := values(t, db); got != "적은 것" || mode != "wal" {
		t.Errorf("%q %s", got, mode)
	}
}

func TestOne_없는_파일은_만들지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "none.db")
	if o, err := OpenOne(path, Options{Busy: time.Second}); err == nil {
		o.Close()
		t.Error("없는 파일을 열었다")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%v", err)
	}
}
