package sqlitedb

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// numbered는 줄 번호에 빈 곳이 있고 지운 글이 남은 DB다.
func numbered(t *testing.T) (*sql.DB, string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "a b#1.db")
	db, err := Open(path, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE line (id TEXT PRIMARY KEY, body TEXT); CREATE TABLE plain (body TEXT); CREATE TABLE "odd ""name" ("a b" TEXT);
		CREATE TABLE pair (a TEXT PRIMARY KEY, b TEXT) WITHOUT ROWID; CREATE VIRTUAL TABLE words USING fts5(body); PRAGMA user_version=42`); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		body := fmt.Sprintf("남는글%d", i)
		if i%3 == 0 {
			body = strings.Repeat("gonewords ", 1+i*7)
		}
		if _, err := db.Exec(`INSERT INTO line VALUES(?1, ?2); INSERT INTO plain VALUES(?2); INSERT INTO "odd ""name" VALUES(?2); INSERT INTO pair VALUES(?1, ?2)`, fmt.Sprint(i), body); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`DELETE FROM line WHERE rowid%3=1; DELETE FROM plain WHERE rowid%3=1; DELETE FROM "odd ""name" WHERE rowid%3=1; DELETE FROM pair WHERE b LIKE 'gone%'`); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func numbers(t *testing.T, db *sql.DB) (all string) {
	t.Helper()
	if err := db.QueryRow(`SELECT group_concat(x, '|') FROM (SELECT 'line'||rowid||id||body x FROM line UNION ALL SELECT 'plain'||rowid||body FROM plain
		UNION ALL SELECT 'odd'||rowid||"a b" FROM "odd ""name" UNION ALL SELECT 'pair'||a||b FROM pair ORDER BY 1)`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

func mustBeClean(t *testing.T, path string) {
	t.Helper()
	for _, p := range []string{path, path + "-wal"} {
		if raw, err := os.ReadFile(p); err == nil && bytes.Contains(raw, []byte("gonewords")) {
			t.Errorf("%s에 지운 글이 남았다", filepath.Base(p))
		}
	}
	if left := rewriteCopies(filepath.Dir(path)); len(left) > 0 {
		t.Errorf("임시 사본이 남았다: %v", left)
	}
}

// onCopied는 사본을 만든 뒤 바꾸기 전에 do를 부르게 한다.
func onCopied(t *testing.T, do func()) {
	t.Helper()
	old := copied
	copied = do
	t.Cleanup(func() { copied = old })
}

func TestRewrite_지운_글이_없어지고_줄과_줄_번호는_그대로다(t *testing.T) {
	db, path := numbered(t)
	before := numbers(t, db)
	if err := Rewrite(path, time.Second); err != nil {
		t.Fatal(err)
	}
	if done, err := EmptyWAL(path, time.Second); err != nil || !done {
		t.Fatal(done, err)
	}
	mustBeClean(t, path)
	if numbers(t, db) != before {
		t.Error("줄이나 줄 번호가 바뀌었다")
	}
	var mode, check string
	var version int
	if err := db.QueryRow(`SELECT (SELECT journal_mode FROM pragma_journal_mode), (SELECT user_version FROM pragma_user_version), (SELECT integrity_check FROM pragma_integrity_check)`).
		Scan(&mode, &version, &check); err != nil || mode != "wal" || version != 42 || check != "ok" {
		t.Errorf("%s %d %s %v", mode, version, check, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("권한 %v %v", info.Mode(), err)
	}
}

func TestRewrite_사본을_만든_뒤에_들어온_쓰기를_잃지_않는다(t *testing.T) {
	db, path := numbered(t)
	times := 0
	onCopied(t, func() {
		if times++; times == 1 {
			if _, err := db.Exec(`INSERT INTO line VALUES('late', '늦게 온 줄')`); err != nil {
				t.Error(err)
			}
		}
	})
	if err := Rewrite(path, time.Second); err != nil || times != 2 {
		t.Fatalf("%v, 사본 %d번", err, times)
	}
	if !strings.Contains(numbers(t, db), "늦게 온 줄") {
		t.Error("그사이의 쓰기를 잃었다")
	}
	if _, err := EmptyWAL(path, 0); err != nil {
		t.Fatal(err)
	}
	mustBeClean(t, path)
}

func TestRewrite_쓰기가_이어지면_그만두고_아무것도_바꾸지_않는다(t *testing.T) {
	db, path := numbered(t)
	n := 0
	onCopied(t, func() {
		n++
		if _, err := db.Exec(`INSERT INTO line VALUES(?, '늦게 온 줄')`, fmt.Sprint("late", n)); err != nil {
			t.Error(err)
		}
	})
	if err := Rewrite(path, time.Second); !errors.Is(err, ErrMoved) {
		t.Fatal(err)
	}
	if got := strings.Count(numbers(t, db), "늦게 온 줄"); got != n || n != rewriteTries {
		t.Errorf("쓰기 %d번에 줄 %d개", n, got)
	}
	if left := rewriteCopies(filepath.Dir(path)); len(left) > 0 {
		t.Errorf("임시 사본이 남았다: %v", left)
	}
}

func TestRewrite_쓰는_중인_연결이_있으면_기다리다_바쁨으로_끝난다(t *testing.T) {
	db, path := numbered(t)
	before := numbers(t, db)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := Rewrite(path, 20*time.Millisecond); !IsBusy(err) {
		t.Errorf("%v", err)
	}
	tx.Rollback()
	if numbers(t, db) != before {
		t.Error("바뀌었다")
	}
}

func TestRewrite_빈_디스크가_모자라면_시작하지_않는다(t *testing.T) {
	db, path := numbered(t)
	before := numbers(t, db)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	old := freeRoom
	t.Cleanup(func() { freeRoom = old })
	freeRoom = func(string) (int64, error) { return 3*info.Size() - 1, nil }
	onCopied(t, func() { t.Error("사본을 만들었다") })
	if err := Rewrite(path, time.Second); !errors.Is(err, ErrCramped) {
		t.Error(err)
	}
	if numbers(t, db) != before {
		t.Error("바뀌었다")
	}
}

// 사본의 줄 번호가 하나라도 다르면 그 사본을 쓰지 않는다: SQLite는 VACUUM이 번호를 지킨다고 약속하지 않는다.
func TestSameRows_번호가_다른_사본을_알아본다(t *testing.T) {
	db, path := numbered(t)
	for name, spoil := range map[string]string{
		"번호가 다름": `UPDATE line SET rowid=9999 WHERE rowid=(SELECT MAX(rowid) FROM line)`,
		"값이 다름":  `UPDATE plain SET body='x' WHERE rowid=2`,
		"줄이 빠짐":  `DELETE FROM "odd ""name" WHERE rowid=2`,
		"줄이 더함":  `INSERT INTO plain VALUES('x')`,
		"같음":     ``,
	} {
		to := filepath.Join(t.TempDir(), "copy.db")
		if _, err := db.Exec(`VACUUM INTO ?`, to); err != nil {
			t.Fatal(err)
		}
		c, err := Open(to, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(spoil); err != nil {
			t.Fatal(err)
		}
		c.Close()
		if err := sameRows(db, to); (err == nil) != (spoil == "") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Rewrite(path, time.Second); err != nil { // 붙였던 사본을 뗐다
		t.Error(err)
	}
}

// 여러 연결이 쓰는 동안 되풀이해 다시 써도 답한 쓰기는 모두 남는다.
func TestRewrite_여럿이_쓰는_동안에도_쓰기를_잃지_않는다(t *testing.T) {
	_, path := numbered(t)
	const writers, each = 4, 60
	var wrote, rewrote sync.WaitGroup
	stop := make(chan struct{})
	done := 0
	rewrote.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := Rewrite(path, time.Second); err == nil {
				done++
			} else if !errors.Is(err, ErrMoved) && !IsBusy(err) {
				t.Error(err)
			}
		}
	})
	for w := range writers {
		wrote.Go(func() {
			db, err := Open(path, 10*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer db.Close()
			for i := range each {
				if _, err := db.Exec(`INSERT INTO line VALUES(?, 'many')`, fmt.Sprintf("w%d-%d", w, i)); err != nil {
					t.Error(err)
				}
				time.Sleep(time.Duration(i%5) * time.Millisecond)
			}
		})
	}
	wrote.Wait()
	close(stop)
	rewrote.Wait()
	db, err := Open(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	var check string
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM line WHERE body='many'), (SELECT integrity_check FROM pragma_integrity_check)`).Scan(&n, &check); err != nil || n != writers*each || check != "ok" {
		t.Errorf("줄 %d/%d, %s, %v", n, writers*each, check, err)
	}
	if done == 0 {
		t.Error("한 번도 다시 쓰지 못해 시험하지 못했다")
	}
	t.Logf("다시 쓰기 %d번", done)
}

func TestEmptyWAL_읽는_중이면_나중에_하라고_한다(t *testing.T) {
	db, path := numbered(t)
	reader, err := OpenWith(path, Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM line`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO line VALUES('more', 'x')`); err != nil {
		t.Fatal(err)
	}
	if done, err := EmptyWAL(path, 0); err != nil || done {
		t.Errorf("읽는 중: %v %v", done, err)
	}
	tx.Rollback()
	if done, err := EmptyWAL(path, 0); err != nil || !done {
		t.Errorf("다 읽은 뒤: %v %v", done, err)
	}
}

// 죽은 프로세스가 남긴 사본에는 DB의 글이 모두 들어 있다: 방금 남긴 것이어도 다음에 다시 쓸 때, 또 치우라고 할 때 없어진다.
func TestRewrite_남은_사본은_나이와_상관없이_치우고_쓰는_중인_것은_둔다(t *testing.T) {
	_, path := numbered(t)
	dir := filepath.Dir(path)
	leave := func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, rewritePrefix+"1.tmp"), []byte("지운 글"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leave()
	if err := Rewrite(path, time.Second); err != nil {
		t.Fatal(err)
	}
	if left := rewriteCopies(dir); len(left) > 0 {
		t.Errorf("다시 쓴 뒤 %v", left)
	}
	leave()
	if err := SweepRewrites(dir); err != nil {
		t.Fatal(err)
	}
	if left := rewriteCopies(dir); len(left) > 0 {
		t.Errorf("치운 뒤 %v", left)
	}

	during, nested := 0, false
	onCopied(t, func() { // 다른 프로세스가 다시 쓰는 중이다
		if nested {
			t.Error("둘이 함께 다시 쓴다")
			return
		}
		nested = true
		defer func() { nested = false }()
		if err := SweepRewrites(dir); err != nil {
			t.Error(err)
		}
		if during = len(rewriteCopies(dir)); during != 1 {
			t.Errorf("쓰고 있는 사본 %d개", during)
		}
		if err := Rewrite(path, 30*time.Millisecond); !errors.Is(err, ErrRewriting) {
			t.Errorf("동시에 다시 쓴 쪽: %v", err)
		}
	})
	if err := Rewrite(path, time.Second); err != nil || during == 0 {
		t.Fatal(err, during)
	}
}
