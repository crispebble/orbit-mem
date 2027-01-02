package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 지운 글을 파일에서도 없애기. 줄을 지워도 그 글의 바이트는 빈 쪽, 쪽 안의 빈자리, 검색 색인의 옛 조각, -wal에 남는다.
//
// 지키는 것:
//   - 지우는 트랜잭션이 색인을 새로 만들고 「비울 것이 있다」는 표시(metaErase)를 함께 남긴다. 꺼지거나 실패해도 표시가 남아 다음 명령이나
//     MCP 서버의 시작, 사본의 다음 받기, 서버의 돌보기가 이어 한다.
//   - 진행 중인 세션의 묶음과 위임은 지운 기억의 글을 든 채 남는다(keepTables). 지울 때 있던 그 줄을 바꾸거나 지우는 트랜잭션이 표시를
//     남긴다. 어느 줄에 그 글이 들었는지는 가리지 않는다: 글은 잘리고 바뀌어 들어가고, memory_ids에는 핵심만 있다.
//   - 비우지 못한 것은 지우기의 실패가 아니다. 읽는 중인 다른 프로세스가 있으면 -wal은 그것이 끝난 뒤에야 비울 수 있다.
//   - 표시에는 지울 때마다 다른 이름이 붙는다. 비우는 사이에 다른 프로세스가 또 지웠으면 이름이 달라, 그 표시를 걷지 않는다.
//   - 줄 번호(rowid)는 그대로다(sqlitedb.Rewrite). 원장의 줄 번호는 세션과 사본이 어디까지 보았는지의 기준이다.
//
// secure_delete만으로는 모자란다: 켜기 전에 남은 조각, 쪽을 나누며 옮긴 자리, 색인의 옛 조각에는 미치지 않는다. 파일을 다시 쓰면 그것까지
// 없어지므로 따로 켜지 않는다. 색인의 secure-delete 설정은 SQLite 3.42 앞의 실행 파일이 그 색인을 읽지 못하게 해서 쓰지 않는다.

// metaErase is the meta key that says deleted text may still be in the file: eraseRewrite or eraseWAL and a name of its own.
const metaErase = "erase.pending"

// metaEraseBundles is the meta key of the time (Unix ms) up to which a session bundle or delegation may hold deleted text: that
// of the last delete for good, and never before the newest bundle there was then, whatever the clock said.
const metaEraseBundles = "erase.bundles"

// bundleGrace is how much later than the delete a hook may still keep a bundle it made from what was there before.
const bundleGrace = time.Minute

const (
	eraseRewrite = "rewrite " // 파일을 다시 써야 한다
	eraseWAL     = "wal "     // 다시 썼고 -wal을 비워야 한다
)

// eraseWait is how long erasing waits for the locks of others right after a delete. A later try does not wait.
const eraseWait = 300 * time.Millisecond

// rewriteFile is sqlitedb.Rewrite; a test swaps it for one that fails.
var rewriteFile = sqlitedb.Rewrite

// markEraseTx notes, in the transaction that deletes memories at now, that their text is to be erased from the file, now and once
// more when a session bundle there is goes (markEraseBundlesTx), and makes the search index anew: an old part of it keeps the
// words of deleted rows, and copying the file would keep them too.
func markEraseTx(tx *sql.Tx, now int64) error {
	if _, err := tx.Exec(`INSERT INTO memory_fts(memory_fts) VALUES('rebuild')`); err != nil && !noIndexTable(err) {
		return err
	}
	var until int64
	if err := tx.QueryRow(`SELECT MAX(?, COALESCE((SELECT MAX(at) FROM session_bundles),0))`, now).Scan(&until); err != nil {
		return err
	}
	if err := setMetaTx(tx, metaEraseBundles, strconv.FormatInt(until, 10)); err != nil {
		return err
	}
	return setMetaTx(tx, metaErase, NewID(eraseRewrite))
}

// markEraseBundlesTx notes, before the session bundles that where picks are changed or deleted, that their text is to be erased
// from the file when one of them was there at a delete for good. Only the note is left: hooks call it, and the file is rewritten
// at the next EraseLeft.
func markEraseBundlesTx(tx *sql.Tx, where string, args ...any) error {
	var held bool
	// forgotten의 때도 본다: metaEraseBundles를 모르는 버전이 지웠을 수 있다.
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM session_bundles WHERE (`+where+`) AND at <= ? +
		MAX(COALESCE((SELECT CAST(value AS INTEGER) FROM meta WHERE key=?),0), COALESCE((SELECT MAX(at) FROM forgotten),0)))`,
		append(slices.Clone(args), bundleGrace.Milliseconds(), metaEraseBundles)...).Scan(&held); err != nil || !held {
		return err
	}
	return setMetaTx(tx, metaErase, NewID(eraseRewrite))
}

// DeletedElsewhere notes that memories this store does not hold now were deleted for good: their text may be in its session
// bundles, and in the file where they were before they moved or as writes not sent yet. EraseLeft then erases it.
func (s *Store) DeletedElsewhere() error {
	return s.stateTx(func(tx *sql.Tx) error { return markEraseTx(tx, s.nowMs()) })
}

// erasedBeside is the reason, in the forgotten table of a replica, of the memories that EraseBeside has taken to the store beside
// it. A replica has no reason of its own there (putRowsTx).
const erasedBeside = "beside"

// EraseBeside blanks what this store still says of the memories that replica heard were deleted for good since the last call: a
// memory that moved (MoveOut) leaves its text in the ledger and the proposals here, and session bundles and delegations may have
// that of any. A memory this store holds is left as it is. EraseLeft then erases the text from the file.
//
// 이 컴퓨터의 저장소는 서버의 지움을 받지 않는다. 사본에 적힌 것을 저장소를 여는 쪽이 옮긴다. 옮긴 것은 그 줄에 적는다: 되살아났다가 다시
// 지워진 기억이나 다시 쓰인 줄 번호도 가린다.
func (s *Store) EraseBeside(replica *Store) error {
	rows, err := replica.db.Query(`SELECT id FROM forgotten WHERE reason<>?`, erasedBeside)
	if noForgottenTable(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return err
	}
	if err := s.inTx(func(tx *sql.Tx) error { return blankTx(tx, ids, s.nowMs()) }); err != nil {
		return err
	}
	list, _ := json.Marshal(ids)
	return replica.inTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE forgotten SET reason=? WHERE id IN (SELECT value FROM json_each(?))`, erasedBeside, string(list))
		return err
	})
}

// blankTx blanks what this store says of those of ids that it does not hold, and marks the file to be erased.
func blankTx(tx *sql.Tx, ids []string, now int64) error {
	var away []string
	for _, id := range ids {
		if _, err := getTx(tx, id); errors.Is(err, ErrNotFound) {
			away = append(away, id)
		} else if err != nil {
			return err
		}
	}
	if err := scrubAuditTx(tx, away, now); err != nil {
		return err
	}
	return markEraseTx(tx, now)
}

// EraseLeft erases from the file what deleted memories left there, when an earlier try could not, and deletes the temp copies of
// a try that died (sqlitedb.SweepRewrites): nothing when there is none.
// An error, or a reader that is still there, leaves the rest to the next time. It may take as long as copying the file, and
// waits for no lock.
func (s *Store) EraseLeft() error { return s.erase(0) }

func (s *Store) erase(wait time.Duration) error {
	if s.path == "" {
		return nil
	}
	swept := sqlitedb.SweepRewrites(filepath.Dir(s.path)) // 표시를 걷은 뒤에 남은 것도 있다
	mark := s.Meta(metaErase)
	if mark == "" {
		return swept
	}
	if name, ok := strings.CutPrefix(mark, eraseRewrite); ok {
		if err := rewriteFile(s.path, wait); err != nil {
			return err
		}
		next := eraseWAL + name
		if err := s.markErased(`UPDATE meta SET value=? WHERE key=? AND value=?`, next, metaErase, mark); err != nil {
			return err
		}
		mark = next
	}
	done, err := sqlitedb.EmptyWAL(s.path, wait)
	if err != nil || !done {
		return err
	}
	return s.markErased(`DELETE FROM meta WHERE key=? AND value=?`, metaErase, mark)
}

// markErased changes the mark with q.
func (s *Store) markErased(q string, args ...any) error {
	return s.inTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(q, args...)
		return err
	}, func(int64) error { return nil }) // 자리를 묻지 않는다: 한도를 넘은 계정의 표시가 걷히지 않으면 돌볼 때마다 파일을 다시 쓴다
}

// eraseNow is erase right after a delete, which stands whatever becomes of this: what is not done stays marked.
func (s *Store) eraseNow() { _ = s.erase(eraseWait) }
