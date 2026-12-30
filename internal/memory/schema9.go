package memory

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/crispebble/orbit-mem/internal/place"
)

// 스키마 9. 기억이나 원장 줄이 바뀔 때마다 순번을 하나 올리고, 그 기억·줄의 마지막 순번을 적는다. 다른 컴퓨터는 「N번 뒤에
// 바뀐 것」만 받아 갈 수 있다(ChangedSince).
//
// 지키는 것:
//   - 순번은 DB 트리거가 올린다. 기억을 쓰는 코드가 여러 파일에 흩어져 있어, 코드마다 올리게 하면 빠뜨리기 쉽다. 이미 떠 있던
//     옛 판 프로세스의 쓰기도 잡힌다. 트리거가 걸린 표는 changeSources이고, 기억 id를 담는 표가 새로 생기면 시험이 먼저
//     깨진다(schema9_guard_test.go).
//   - 순번은 바꾼 트랜잭션과 함께 남거나 함께 없어진다. SQLite의 쓰기는 한 번에 하나라, 더 작은 순번이 나중에 나타나지 않는다.
//   - changed의 줄 수는 바뀐 횟수가 아니라 기억과 원장 줄의 수만큼이다. 영구 삭제한 기억은 changed에만 남는다: 그것이 삭제의 표시다.
//   - epoch는 순번이 이어지는 한 같다. 사본으로 되살리면 순번이 뒤로 가므로 새 값이 된다(OpenedCopy.readyRestore). epoch가 다르면
//     처음부터 다시 받아야 한다.
//
// 함께 고치는 것: product:?(이 폴더에서만) 기억의 주제 자리에 폴더를 넣는다(seatOf). 스키마 8까지는 모든 폴더가 한 자리를 써서,
// 다른 폴더에서 같은 주제로 저장하면 앞의 기억이 대체됐다. 이미 대체된 기억은 건드리지 않는다: 사람이 정말 바꾼 것과 가릴 수 없다.
//
// 되돌리는 법은 스키마 8과 같다(schema8.go): 이전 전에 남긴 before-schema-v8 사본을 옛 실행 파일로 쓴다.

const schema9Tables = `
CREATE TABLE IF NOT EXISTS space_clock (id INTEGER PRIMARY KEY CHECK(id=1), seq INTEGER NOT NULL, epoch TEXT NOT NULL);
INSERT INTO space_clock(id, seq, epoch) SELECT 1, 0, lower(hex(randomblob(16))) WHERE NOT EXISTS (SELECT 1 FROM space_clock);
CREATE TABLE IF NOT EXISTS changed (kind TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY(kind, id)) WITHOUT ROWID;
CREATE UNIQUE INDEX IF NOT EXISTS changed_seq ON changed(seq);
`

const newEpochSQL = `UPDATE space_clock SET epoch=lower(hex(randomblob(16)))`

// Kinds of a Changed.
const (
	ChangedMemory = "memory"
	ChangedLedger = "ledger"
)

// changeSource is a table whose rows are part of what a Changed names: the id is in each of columns.
type changeSource struct {
	table, kind string
	columns     []string
}

// changeSources are the tables with the triggers that number changes.
var changeSources = []changeSource{
	{"memories", ChangedMemory, []string{"id"}},
	{"memory_versions", ChangedMemory, []string{"memory_id"}},
	{"sources", ChangedMemory, []string{"memory_id"}},
	{"memory_links", ChangedMemory, []string{"a", "b"}},
	{"audit_flags", ChangedMemory, []string{"memory_id", "other_id"}},
	{"ledger", ChangedLedger, []string{"id"}},
}

// schema9Guards are the triggers (idempotent), made after the rows of before schema 9 got their numbers.
var schema9Guards = changeTriggers() + `PRAGMA user_version=9;
`

func changeTriggers() string {
	var b strings.Builder
	for _, src := range changeSources {
		for _, op := range []string{"insert", "update", "delete"} {
			row := "NEW"
			if op == "delete" {
				row = "OLD"
			}
			fmt.Fprintf(&b, "CREATE TRIGGER IF NOT EXISTS changed_%s_%s AFTER %s ON %s BEGIN\n", src.table, op, strings.ToUpper(op), src.table)
			for _, col := range src.columns {
				id := row + "." + col
				// changed.seq는 유일하므로 고치지 않고 지우고 넣는다. 짝이 없는 표시(other_id 빈 값)는 순번만 하나 건너뛴다.
				fmt.Fprintf(&b, "  UPDATE space_clock SET seq=seq+1 WHERE id=1;\n")
				fmt.Fprintf(&b, "  DELETE FROM changed WHERE kind='%s' AND id=%s;\n", src.kind, id)
				fmt.Fprintf(&b, "  INSERT INTO changed(kind, id, seq) SELECT '%s', %s, seq FROM space_clock WHERE id=1 AND %s<>'';\n", src.kind, id, id)
			}
			b.WriteString("END;\n")
		}
	}
	return b.String()
}

// migrate9Tx makes the change numbers and, coming from a version before 9, numbers what there is in the order it was
// made and gives the product:? memories the seats of their folders.
func migrate9Tx(tx *sql.Tx, from int) error {
	if _, err := tx.Exec(schema9Tables); err != nil {
		return err
	}
	if from < 9 {
		if err := splitUnknownSeatsTx(tx); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM changed`, // 판 번호만 낮은 DB에 전의 순번이 남아 있을 수 있다
			`INSERT INTO changed(kind, id, seq) SELECT 'memory', id, ROW_NUMBER() OVER (ORDER BY created_at, id) FROM memories`,
			`INSERT INTO changed(kind, id, seq) SELECT 'ledger', id, ROW_NUMBER() OVER (ORDER BY rowid) + (SELECT COUNT(*) FROM memories) FROM ledger`,
			`UPDATE space_clock SET seq=(SELECT COUNT(*) FROM changed)`, newEpochSQL,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec(schema9Guards)
	return err
}

// splitUnknownSeatsTx rewrites the seats of the product:? memories that hold one. No two can meet: each new seat is an
// old one, which had one holder, with the holder's folder added.
func splitUnknownSeatsTx(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT id FROM memories WHERE scope=? AND topic_seat<>''`, place.ScopeUnknown)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		m, err := getTx(tx, id)
		if err != nil {
			return err
		}
		if err := setSeatTx(tx, id, seatOf(m, m.Trust)); err != nil {
			return err
		}
	}
	return nil
}

// Clock is where the changes of a DB are: the number of the last one and the epoch the numbers belong to.
type Clock struct {
	Seq   int64  `json:"seq"`
	Epoch string `json:"epoch"`
}

// Clock reads the clock now.
func (s *Store) Clock() (Clock, error) {
	var c Clock
	err := s.db.QueryRow(`SELECT seq, epoch FROM space_clock WHERE id=1`).Scan(&c.Seq, &c.Epoch)
	return c, err
}

// Changed is a memory (with its sources, versions, links and marks) or a ledger line and the number of its last change.
// One that is no longer in its table was deleted for good.
type Changed struct {
	Kind string `json:"kind"` // ChangedMemory, ChangedLedger
	ID   string `json:"id"`
	Seq  int64  `json:"seq"`
}

// ChangedSince gives what changed after number seq, oldest change first, at most limit: the last one's Seq is where the
// next call goes on. What changed several times comes once, at its last change. The numbers mean something only within
// one Clock.Epoch.
func (s *Store) ChangedSince(seq int64, limit int) ([]Changed, error) {
	return changedAfterSeq(s.db, seq, limit)
}

func changedAfterSeq(q interface {
	Query(query string, args ...any) (*sql.Rows, error)
}, seq int64, limit int) ([]Changed, error) {
	rows, err := q.Query(`SELECT kind, id, seq FROM changed WHERE seq>? ORDER BY seq LIMIT ?`, seq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Changed
	for rows.Next() {
		var c Changed
		if err := rows.Scan(&c.Kind, &c.ID, &c.Seq); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
