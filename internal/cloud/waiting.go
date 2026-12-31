package cloud

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 보낼 목록(cloud/waiting.db): 서버로 가는 쓰기를 보내기 전에 적어 두는 파일이다. 지키는 것:
//   - 저장했다고 답한 쓰기는 서버가 답할 때까지 여기에 있다. 정전에도 남게 synchronous=FULL로 쓴다.
//   - 같은 기억이나 변경을 다루는 줄은 쓴 차례대로 나간다. 겹치지 않으면 앞 줄이 막혀 있어도 나간다.
//   - 줄에 처음 적은 바탕(seen), 쓴 때(made_at), 쓴 때의 사본 자리(at_epoch, at_seq)는 바꾸지 않는다. 거절된 앞 줄의 바탕을
//     물려받을 때만 예외다. 다시 돌려 얻은 바탕으로 바꾸면 그새 온 남의 글이 「본 글」이 되어 표시 없이 덮인다.
//   - 번호(seq)는 다시 쓰지 않는다. 사람이 번호로 줄을 가리킨다.
//   - 지운 글은 파일에 남기지 않는다(secure_delete, Strip).
//
// 여러 프로세스가 함께 쓴다. 바꾸는 일은 모두 한 트랜잭션이고 Begin에서 쓰기 잠금을 잡는다.

// What a line is.
const (
	KindTool  = "tool"  // one call of a write tool
	KindLearn = "learn" // the items one report of the cleanup changed
)

// Where a line stands.
const (
	StateWaiting = "waiting" // the server has not answered
	StateSent    = "sent"    // the server took it and the replica does not hold it yet
	StateRefused = "refused" // the server turned it down
	StateDone    = "done"    // over: kept while its answer is read and its key is remembered
)

// TouchesAll in Queued.Touches makes a line overlap every other line of a tool, as the revert of a whole session does.
const TouchesAll = "*"

// Keys of Meta.
const (
	MetaAway  = "away_at" // when the server was last found to be out of reach
	MetaEarly = "early"   // split flags that bring the next cleanup forward
)

// The bounds of what may wait.
const (
	MaxWaiting      = 1000
	MaxWaitingBytes = 50 << 20 // 요청, 바탕, 결과의 글
)

const (
	refusedFor = 30 * 24 * time.Hour
	keyedFor   = 30 * 24 * time.Hour
	answerFor  = 10 * time.Minute
	waitingFor = 2 * time.Second // 다른 프로세스의 잠금을 기다리는 시간. 도구의 답은 5초 안에 나와야 한다
	revKey     = "rev"
)

// Errors of the list.
var (
	ErrWaitingFull   = i18n.Err("cloud.err.waiting_full")    // MaxWaiting or MaxWaitingBytes is reached
	ErrWaitingTooBig = i18n.Err("cloud.err.waiting_too_big") // the write is larger than the server reads
	ErrNotWaiting    = i18n.Err("cloud.err.waiting_gone")    // no line of that number in a state the call changes
)

const waitingSchema = `
CREATE TABLE writes (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  op TEXT NOT NULL UNIQUE, memory TEXT, device TEXT NOT NULL,
  kind TEXT NOT NULL,
  request TEXT, person INTEGER, made_at INTEGER,
  at_epoch TEXT, at_seq INTEGER,
  seen TEXT, mine TEXT, splits TEXT,
  touches TEXT,
  key_hash TEXT, args_hash TEXT,
  state TEXT NOT NULL,
  epoch TEXT, through INTEGER,
  tries INTEGER, tried_at INTEGER, failing_since INTEGER, why TEXT, answer TEXT, ended_at INTEGER);
CREATE TABLE notices (id INTEGER PRIMARY KEY, kind TEXT, args TEXT, at INTEGER, told_at INTEGER);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT);`

// Queued is one write of the list. Times are Unix milliseconds. What is empty is zero.
type Queued struct {
	Seq int64 // set by the list
	// Op is the write's id, the same at every send. Memory is the id of the memory the write makes, empty when it makes
	// none: a later line that touches it is refused with this one.
	Op, Memory string
	Device     string // the connection the write was made on; only that one sends it
	Kind       string // KindTool or KindLearn
	Request    json.RawMessage
	Person     bool
	MadeAt     int64
	At         memory.Position // where the replica was when the write was made
	// Seen is what the device had of each memory when it wrote, Mine what the write made of it, both by memory id.
	Seen, Mine map[string]json.RawMessage
	Splits     []string
	Touches    []string // ids of the memories and changes the write deals with, or TouchesAll
	// Key is the caller's idempotency key. Only Add reads it: the list keeps KeyHash, never the key.
	Key, KeyHash, ArgsHash string

	State                 string
	Through               memory.Position // the server's answer: the replica holds the write once it is there
	Tries                 int
	TriedAt, FailingSince int64
	Why                   string
	Answer                json.RawMessage // the answer for whoever asked for the write
	EndedAt               int64           // when it was refused or done
}

// Added is what Add did.
type Added struct {
	Line     Queued
	Existing bool  // the line of the same key, which was there: nothing was added
	Rev      int64 // Rev after the call
}

// Replay is what running a waiting write again gave.
type Replay struct {
	At         memory.Position // where the replica is now
	Seen, Mine map[string]json.RawMessage
	Touches    []string
	Answer     json.RawMessage
}

// Notice is something to tell the person once. Args name memories by id, so that Strip finds them.
type Notice struct {
	ID   int64
	Kind string
	Args json.RawMessage
	At   int64
}

// Counts are how much of one connection is not on the server.
type Counts struct {
	Waiting, Refused int
	Oldest           int64 // MadeAt of the oldest waiting line, 0 when none waits
}

// WaitingList is the list of writes to send, one connection to its file. Its methods may be called by many processes at
// once, each with its own WaitingList.
type WaitingList struct {
	// Now tells the time of everything the list stamps and ages.
	Now func() time.Time
	db  *sql.DB
}

// WaitingDB is the file of the list of writes to send.
func (d Dir) WaitingDB() string { return filepath.Join(string(d), "waiting.db") }

// OpenWaiting opens the list, making the file (read by the person alone) when there is none.
func (d Dir) OpenWaiting() (*WaitingList, error) {
	// 폴더는 0700, 파일은 0600으로 만들어진다. SQLite 파일은 여기서 따로 열지 않는다: 닫을 때 이 프로세스의 다른 연결이 쥔
	// 잠금이 풀린다.
	path := d.WaitingDB()
	db, err := sqlitedb.Open(path, waitingFor, "synchronous(2)", "secure_delete(1)")
	if err != nil {
		return nil, err
	}
	w := &WaitingList{Now: time.Now, db: db}
	if err := w.create(); err != nil {
		db.Close()
		return nil, err
	}
	return w, nil
}

// Close closes the file.
func (w *WaitingList) Close() error { return w.db.Close() }

// create makes the tables, all in one transaction, when they are not there.
func (w *WaitingList) create() error {
	const there = `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='meta'`
	var n int
	if err := w.db.QueryRow(there).Scan(&n); err != nil || n > 0 {
		return err
	}
	return w.write(func(tx *sql.Tx) error {
		// 그사이 다른 프로세스가 만들었을 수 있다
		if err := tx.QueryRow(there).Scan(&n); err != nil || n > 0 {
			return err
		}
		_, err := tx.Exec(waitingSchema)
		return err
	})
}

func (w *WaitingList) write(fn func(*sql.Tx) error) error {
	tx, err := w.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (w *WaitingList) now() int64 { return w.Now().UnixMilli() }

// Add keeps a new write as waiting. bodySize is the size of the body that will be sent for it, which the caller
// measures. A write whose Key already has a line that the server has not turned down is not added again: that line is
// given, or memory.ErrIdempotencyConflict when its ArgsHash differs.
func (w *WaitingList) Add(q Queued, bodySize int) (Added, error) {
	if bodySize > cloudapi.MaxBody {
		return Added{}, ErrWaitingTooBig
	}
	if q.Key != "" {
		q.KeyHash, q.Key = keyHash(q.Key), ""
	}
	if len(q.Request) > 0 && !json.Valid(q.Request) {
		return Added{}, errors.New("request is not JSON")
	}
	if err := asJSON(q.Seen, q.Mine); err != nil {
		return Added{}, err
	}
	q.State = StateWaiting
	var out Added
	err := w.write(func(tx *sql.Tx) error {
		if err := w.prune(tx); err != nil {
			return err
		}
		// 찾기와 넣기 사이에 다른 프로세스가 같은 키를 넣었을 수 있어 같은 트랜잭션에서 다시 본다.
		was, ok, err := w.byHash(tx, q.Device, q.KeyHash, q.ArgsHash)
		if err != nil {
			return err
		}
		if ok {
			out.Line, out.Existing = was, true
			out.Rev, err = readRev(tx)
			return err
		}
		seen, mine := column(q.Seen), column(q.Mine)
		var n, size int
		err = tx.QueryRow(`SELECT count(*), ifnull(sum(ifnull(length(CAST(request AS BLOB)),0)+ifnull(length(CAST(seen AS BLOB)),0)
			+ifnull(length(CAST(mine AS BLOB)),0)),0) FROM writes WHERE state=?`, StateWaiting).Scan(&n, &size)
		if err != nil {
			return err
		}
		if n >= MaxWaiting || size+len(q.Request)+len(seen.String)+len(mine.String) > MaxWaitingBytes {
			return ErrWaitingFull
		}
		res, err := tx.Exec(`INSERT INTO writes (op, memory, device, kind, request, person, made_at, at_epoch, at_seq, seen, mine,
			splits, touches, key_hash, args_hash, state, answer) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			q.Op, text(q.Memory), q.Device, q.Kind, text(string(q.Request)), q.Person, q.MadeAt, q.At.Epoch, q.At.Seq, seen, mine,
			column(q.Splits), column(q.Touches), text(q.KeyHash), text(q.ArgsHash), q.State, text(string(q.Answer)))
		if err != nil {
			return err
		}
		if q.Seq, err = res.LastInsertId(); err != nil {
			return err
		}
		out.Line = q
		out.Rev, err = bump(tx)
		return err
	})
	if err != nil {
		return Added{}, err
	}
	return out, nil
}

// Get is the line of the number seq.
func (w *WaitingList) Get(seq int64) (Queued, bool, error) {
	return first(lines(w.db, `WHERE seq=?`, seq))
}

// List are the lines of the connection device in the given states, in the order they were written.
func (w *WaitingList) List(device string, states ...string) ([]Queued, error) {
	if len(states) == 0 {
		return nil, nil
	}
	args := []any{device}
	for _, s := range states {
		args = append(args, s)
	}
	return lines(w.db, `WHERE device=? AND state IN (?`+strings.Repeat(",?", len(states)-1)+`) ORDER BY seq`, args...)
}

// Next is the line of the connection device to send now; ok is false when there is none. held are lines the caller
// leaves waiting for later: they are passed over, and so is every line that must go after one of them.
//
// A line of a tool goes after every earlier waiting one it shares an id with. The lines of the cleanup go, in their
// order, once no line of a tool waits.
func (w *WaitingList) Next(device string, held []int64) (Queued, bool, error) {
	// 글은 읽지 않고 고른 줄만 읽는다: 기다리는 글이 50MB까지 된다.
	rows, err := w.db.Query(`SELECT seq, kind, touches FROM writes WHERE device=? AND state=? ORDER BY seq`, device, StateWaiting)
	if err != nil {
		return Queued{}, false, err
	}
	defer rows.Close()
	var pick, learn int64
	var tools, all bool
	ahead := map[string]bool{}
	for rows.Next() {
		var seq int64
		var kind string
		var col sql.NullString
		if err := rows.Scan(&seq, &kind, &col); err != nil {
			return Queued{}, false, err
		}
		free := !slices.Contains(held, seq)
		if kind == KindLearn {
			if learn == 0 && free {
				learn = seq
			}
			continue
		}
		var touches []string
		if err := parse(col, &touches); err != nil {
			return Queued{}, false, err
		}
		whole := slices.Contains(touches, TouchesAll)
		behind := all || whole && tools || slices.ContainsFunc(touches, func(id string) bool { return ahead[id] })
		if !behind && free && pick == 0 {
			pick = seq
		}
		tools, all = true, all || whole
		for _, id := range touches {
			ahead[id] = true
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return Queued{}, false, err
	}
	if !tools {
		pick = learn
	}
	if pick == 0 {
		return Queued{}, false, nil
	}
	return w.Get(pick)
}

// MarkSent records that the server took the waiting line seq: it stays until the replica is at through. answer is kept
// for whoever asked for the write; nil when the caller is that one.
func (w *WaitingList) MarkSent(seq int64, through memory.Position, answer json.RawMessage) error {
	return changed(w.db.Exec(`UPDATE writes SET state=?, epoch=?, through=?, answer=?, why=NULL, failing_since=NULL
		WHERE seq=? AND state=?`, StateSent, through.Epoch, through.Seq, text(string(answer)), seq, StateWaiting))
}

// Finish ends the line seq: the write is on the server and in the replica. With an answer the line keeps it and its text
// for a while, for whoever asked for the write. With none the line goes, or keeps only the hashes of its key.
func (w *WaitingList) Finish(seq int64, answer json.RawMessage) error {
	return w.write(func(tx *sql.Tx) error {
		q, ok, err := first(lines(tx, `WHERE seq=? AND state<>?`, seq, StateRefused))
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotWaiting
		}
		if err := w.end(tx, q, answer); err != nil {
			return err
		}
		if q.State == StateDone {
			return nil
		}
		_, err = bump(tx)
		return err
	})
}

// Taken says that whoever asked for the write of line seq has read the answer.
func (w *WaitingList) Taken(seq int64) error {
	return w.write(func(tx *sql.Tx) error {
		q, ok, err := first(lines(tx, `WHERE seq=? AND state IN (?,?)`, seq, StateSent, StateDone))
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotWaiting
		}
		if q.State == StateDone {
			return w.end(tx, q, nil)
		}
		_, err = tx.Exec(`UPDATE writes SET answer=NULL WHERE seq=?`, seq)
		return err
	})
}

// end makes q done, as Finish says.
func (w *WaitingList) end(tx *sql.Tx, q Queued, answer json.RawMessage) error {
	if q.EndedAt == 0 {
		q.EndedAt = w.now()
	}
	var err error
	switch {
	case len(answer) > 0:
		_, err = tx.Exec(`UPDATE writes SET state=?, answer=?, ended_at=? WHERE seq=?`, StateDone, string(answer), q.EndedAt, q.Seq)
	case q.KeyHash != "":
		_, err = tx.Exec(`UPDATE writes SET state=?, request=NULL, seen=NULL, mine=NULL, splits=NULL, touches=NULL, why=NULL,
			answer=NULL, ended_at=? WHERE seq=?`, StateDone, q.EndedAt, q.Seq)
	default:
		_, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, q.Seq)
	}
	return err
}

// Settle ends the sent lines whose writes the replica now holds, and says how many: it is at or past where the server's
// answer was, or it was received anew from another epoch. at is where the replica is, and caughtUp that a pull has
// finished, without which a new epoch says nothing.
func (w *WaitingList) Settle(at memory.Position, caughtUp bool) (n int, err error) {
	err = w.write(func(tx *sql.Tx) error {
		sent, err := lines(tx, `WHERE state=?`, StateSent)
		if err != nil {
			return err
		}
		for _, q := range sent {
			held := q.Through.Epoch == at.Epoch && at.Seq >= q.Through.Seq || q.Through.Epoch != at.Epoch && caughtUp
			if !held {
				continue
			}
			if err := w.end(tx, q, q.Answer); err != nil {
				return err
			}
			n++
		}
		if n > 0 {
			_, err = bump(tx)
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Tried records a send of the waiting line seq that did not end it. failing says that the server failed at this line
// while it could be reached: FailingSince then keeps when that began, and is cleared otherwise.
func (w *WaitingList) Tried(seq int64, why string, failing bool) error {
	return changed(w.db.Exec(`UPDATE writes SET tries=ifnull(tries,0)+1, tried_at=?, why=?,
		failing_since=CASE WHEN ? THEN ifnull(failing_since, ?) END WHERE seq=? AND state=?`,
		w.now(), why, failing, w.now(), seq, StateWaiting))
}

// Refuse keeps the waiting line seq as turned down by the server, for why. Later waiting lines that rest on it change
// with it: one that deals with the memory it would have made is refused too (their numbers are given), and one that
// wrote over its edit takes its Seen as its own and loses its Mine, which held the refused text.
func (w *WaitingList) Refuse(seq int64, why string) ([]int64, error) {
	return w.turnDown(seq, why, true)
}

// Drop is Refuse of a write whose caller is told at once, so that the line itself is deleted.
func (w *WaitingList) Drop(seq int64, why string) ([]int64, error) {
	return w.turnDown(seq, why, false)
}

func (w *WaitingList) turnDown(seq int64, why string, keep bool) (also []int64, err error) {
	err = w.write(func(tx *sql.Tx) error {
		q, ok, err := first(lines(tx, `WHERE seq=? AND state=?`, seq, StateWaiting))
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotWaiting
		}
		refuse := func(seq int64) error {
			_, err := tx.Exec(`UPDATE writes SET state=?, why=?, ended_at=? WHERE seq=?`, StateRefused, why, w.now(), seq)
			return err
		}
		if keep {
			err = refuse(seq)
		} else {
			_, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, seq)
		}
		if err != nil {
			return err
		}
		later, err := lines(tx, `WHERE device=? AND state=? AND kind=? AND seq>? ORDER BY seq`, q.Device, StateWaiting, KindTool, seq)
		if err != nil {
			return err
		}
		gone := []Queued{q} // 거절된 줄, 쓴 차례
		for _, l := range later {
			dead := slices.ContainsFunc(gone, func(g Queued) bool { return g.Memory != "" && slices.Contains(l.Touches, g.Memory) })
			if !dead && !slices.ContainsFunc(gone, func(g Queued) bool { return overlaps(g, l) }) {
				continue
			}
			// 거절된 줄이 여럿이면 가장 앞의 바탕이 서버에 있는 것에 가깝다.
			taken := map[string]bool{}
			for _, g := range gone {
				for id, basis := range g.Seen {
					if _, has := l.Seen[id]; taken[id] || !has && !slices.Contains(l.Touches, id) {
						continue
					}
					if l.Seen == nil {
						l.Seen = map[string]json.RawMessage{}
					}
					l.Seen[id], taken[id] = basis, true
				}
			}
			if _, err := tx.Exec(`UPDATE writes SET seen=? WHERE seq=?`, column(l.Seen), l.Seq); err != nil {
				return err
			}
			if dead {
				// 결과는 둔다: 사람이 거절된 글을 읽는다.
				if err := refuse(l.Seq); err != nil {
					return err
				}
				also = append(also, l.Seq)
				gone = append(gone, l)
			} else if _, err := tx.Exec(`UPDATE writes SET mine=NULL WHERE seq=?`, l.Seq); err != nil {
				return err
			}
		}
		_, err = bump(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return also, nil
}

// overlaps says whether two lines of tools deal with the same memory or change.
func overlaps(a, b Queued) bool {
	if slices.Contains(a.Touches, TouchesAll) || slices.Contains(b.Touches, TouchesAll) {
		return true
	}
	ids := slices.Concat(a.Touches, slices.Collect(maps.Keys(a.Seen)))
	return slices.ContainsFunc(ids, func(id string) bool {
		_, seen := b.Seen[id]
		return seen || slices.Contains(b.Touches, id)
	})
}

// Retry makes every refused line of the connection device waiting again, and says how many.
func (w *WaitingList) Retry(device string) (n int, err error) {
	err = w.write(func(tx *sql.Tx) error {
		if err := w.prune(tx); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE writes SET state=?, why=NULL, tries=NULL, tried_at=NULL, failing_since=NULL, answer=NULL,
			ended_at=NULL WHERE state=? AND device=?`, StateWaiting, StateRefused, device)
		if err != nil {
			return err
		}
		rows, err := res.RowsAffected()
		if err != nil || rows == 0 {
			return err
		}
		n = int(rows)
		_, err = bump(tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Replayed records what running the waiting line seq again gave: Mine, further Touches and, when not nil, Answer. Its
// Seen only grows, by the memories it did not have, and only while the replica is where it was when the line was
// written: after that, what the device has now is not what the writer saw.
func (w *WaitingList) Replayed(seq int64, r Replay) error {
	if err := asJSON(r.Seen, r.Mine); err != nil {
		return err
	}
	return w.write(func(tx *sql.Tx) error {
		q, ok, err := first(lines(tx, `WHERE seq=? AND state=?`, seq, StateWaiting))
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotWaiting
		}
		if r.At == q.At {
			for id, basis := range r.Seen {
				if _, has := q.Seen[id]; has {
					continue
				}
				if q.Seen == nil {
					q.Seen = map[string]json.RawMessage{}
				}
				q.Seen[id] = basis
			}
		}
		for _, id := range r.Touches {
			if !slices.Contains(q.Touches, id) {
				q.Touches = append(q.Touches, id)
			}
		}
		if r.Answer != nil {
			q.Answer = r.Answer
		}
		_, err = tx.Exec(`UPDATE writes SET seen=?, mine=?, touches=?, answer=? WHERE seq=?`,
			column(q.Seen), column(r.Mine), column(q.Touches), text(string(q.Answer)), seq)
		return err
	})
}

// ByKey is the line of the caller's idempotency key on the connection device; ok is false when the server cannot have
// the write. A waiting line holds the answer to give again; a sent or done one is on the server. The same key with
// another argsHash is memory.ErrIdempotencyConflict.
func (w *WaitingList) ByKey(device, key, argsHash string) (Queued, bool, error) {
	if key == "" {
		return Queued{}, false, nil
	}
	return w.byHash(w.db, device, keyHash(key), argsHash)
}

func (w *WaitingList) byHash(q querier, device, hash, argsHash string) (Queued, bool, error) {
	if hash == "" {
		return Queued{}, false, nil
	}
	line, ok, err := first(lines(q, `WHERE device=? AND key_hash=? AND state<>? AND (state<>? OR ended_at>?) ORDER BY seq DESC LIMIT 1`,
		device, hash, StateRefused, StateDone, w.Now().Add(-keyedFor).UnixMilli()))
	if err != nil || !ok {
		return Queued{}, false, err
	}
	if line.ArgsHash != argsHash {
		return Queued{}, false, memory.ErrIdempotencyConflict
	}
	return line, true, nil
}

var memoryID = regexp.MustCompile(`m-[0-9a-f]{12}`)

// Strip takes the text of the memory id, which was deleted for good, out of every line of every connection, and rewrites
// the file so that the text is not left in its bytes. A line that deals with nothing else goes (one the server took is
// ended as Finish does); of one that deals with more only that memory's text goes. Notices that name id go too. An error
// after the lines were changed (the file is busy) leaves text in the file: call again.
func (w *WaitingList) Strip(id string) error {
	err := w.write(func(tx *sql.Tx) error {
		all, err := lines(tx, ``)
		if err != nil {
			return err
		}
		did := false
		for _, q := range all {
			_, seen := q.Seen[id]
			_, mine := q.Mine[id]
			held := len(q.Request) > 0 || q.Seen != nil || q.Mine != nil || len(q.Answer) > 0 || q.Why != ""
			named := q.Memory == id || seen || mine || slices.Contains(q.Touches, id) ||
				bytes.Contains(q.Request, []byte(id)) || bytes.Contains(q.Answer, []byte(id)) || strings.Contains(q.Why, id)
			if !held || !named {
				continue
			}
			did = true
			request, hasText, err := scrub(q.Request, id, q.Memory == id)
			if err != nil {
				return err
			}
			q.Request = request // 지운 글 안에 적혀 있던 다른 id는 세지 않는다
			if !hasText && !dealsWithOthers(q, id) {
				if q.State == StateSent || q.State == StateDone {
					err = w.end(tx, q, nil)
				} else {
					_, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, q.Seq)
				}
			} else {
				delete(q.Seen, id)
				delete(q.Mine, id)
				// 답과 까닭은 글을 옮겨 담을 수 있는 자유 글이라 통째로 지운다.
				_, err = tx.Exec(`UPDATE writes SET request=?, seen=?, mine=?, answer=NULL, why=NULL WHERE seq=?`,
					text(string(q.Request)), column(q.Seen), column(q.Mine), q.Seq)
			}
			if err != nil {
				return err
			}
		}
		res, err := tx.Exec(`DELETE FROM notices WHERE instr(args, ?)>0`, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if did || n > 0 {
			_, err = bump(tx)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	// secure_delete가 지운 자리를 덮어도 -wal에는 앞의 쪽이 남는다.
	if _, err := w.db.Exec(`VACUUM`); err != nil {
		return err
	}
	var busy, log, moved int
	if err := w.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &moved); err != nil {
		return err
	}
	if busy != 0 {
		return ErrBusy
	}
	return nil
}

func dealsWithOthers(q Queued, id string) bool {
	if slices.Contains(q.Touches, TouchesAll) {
		return true
	}
	ids := slices.Concat(q.Touches, slices.Collect(maps.Keys(q.Seen)), slices.Collect(maps.Keys(q.Mine)),
		memoryID.FindAllString(string(q.Request), -1))
	return slices.ContainsFunc(ids, func(other string) bool { return other != id && strings.HasPrefix(other, "m-") })
}

// textFields are the fields of a request that carry a memory's own words.
var textFields = []string{"title", "body", "aliases", "tags", "tools", "topic", "note", "reason", "quote"}

// scrub takes the text of the memory id out of a request: of every object that names it, and, when the request makes
// that memory (own), of its arguments. hasText says that a title or a body is left, which is another memory's.
func scrub(request json.RawMessage, id string, own bool) (out json.RawMessage, hasText bool, err error) {
	if len(request) == 0 {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(request))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false, err
	}
	cut := func(m map[string]any) {
		for _, f := range textFields {
			delete(m, f)
		}
	}
	if top, ok := v.(map[string]any); ok && own {
		if args, ok := top["args"].(map[string]any); ok {
			top = args
		}
		cut(top)
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			absorb, _ := v["absorb"].([]any)
			if v["id"] == id || v["memoryId"] == id || v["otherId"] == id || slices.Contains(absorb, any(id)) {
				cut(v)
			}
			for _, f := range []string{"title", "body"} {
				if s, ok := v[f].(string); ok && s != "" {
					hasText = true
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(v)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, false, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), hasText, nil
}

// AddNotice keeps something to tell the person at the start of a session.
func (w *WaitingList) AddNotice(kind string, args json.RawMessage) error {
	_, err := w.db.Exec(`INSERT INTO notices (kind, args, at) VALUES (?,?,?)`, kind, text(string(args)), w.now())
	return err
}

// TakeNotices gives what has not been told, oldest first, and marks it told: each notice is given to one caller, once.
func (w *WaitingList) TakeNotices() (out []Notice, err error) {
	err = w.write(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, kind, args, at FROM notices WHERE told_at IS NULL ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n Notice
			var args sql.NullString
			if err := rows.Scan(&n.ID, &n.Kind, &args, &n.At); err != nil {
				return err
			}
			if args.Valid {
				n.Args = json.RawMessage(args.String)
			}
			out = append(out, n)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE notices SET told_at=? WHERE told_at IS NULL`, w.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Rev grows whenever the writes to run over the replica, or what they rest on, change. What a send only records about a
// line does not count, nor does Replayed, which is the outcome of such a run.
func (w *WaitingList) Rev() (int64, error) { return readRev(w.db) }

func readRev(q querier) (rev int64, err error) {
	err = q.QueryRow(`SELECT value FROM meta WHERE key=?`, revKey).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
}

func bump(tx *sql.Tx) (rev int64, err error) {
	err = tx.QueryRow(`INSERT INTO meta (key, value) VALUES (?, 1) ON CONFLICT(key) DO UPDATE SET value=value+1 RETURNING value`,
		revKey).Scan(&rev)
	return rev, err
}

// Meta is the value kept under key, "" when there is none.
func (w *WaitingList) Meta(key string) (value string, err error) {
	err = w.db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// SetMeta keeps value under key; "" removes it.
func (w *WaitingList) SetMeta(key, value string) error {
	var err error
	if value == "" {
		_, err = w.db.Exec(`DELETE FROM meta WHERE key=?`, key)
	} else {
		_, err = w.db.Exec(`INSERT INTO meta (key, value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	}
	return err
}

// Count counts the lines of the connection device that are not on the server.
func (w *WaitingList) Count(device string) (c Counts, err error) {
	err = w.db.QueryRow(`SELECT count(*) FILTER (WHERE state=?1), count(*) FILTER (WHERE state=?2),
		ifnull(min(made_at) FILTER (WHERE state=?1),0) FROM writes WHERE device=?3`,
		StateWaiting, StateRefused, device).Scan(&c.Waiting, &c.Refused, &c.Oldest)
	return c, err
}

// Prune deletes what is too old: refused lines, the answers and text of done ones, and the keys. Add and Retry do it too.
func (w *WaitingList) Prune() error { return w.write(w.prune) }

func (w *WaitingList) prune(tx *sql.Tx) error {
	ago := func(d time.Duration) int64 { return w.Now().Add(-d).UnixMilli() }
	if _, err := tx.Exec(`DELETE FROM writes WHERE state=? AND ended_at<=? OR state=? AND ended_at<=?`,
		StateRefused, ago(refusedFor), StateDone, ago(keyedFor)); err != nil {
		return err
	}
	read, err := lines(tx, `WHERE state=? AND answer IS NOT NULL AND ended_at<=?`, StateDone, ago(answerFor))
	if err != nil {
		return err
	}
	for _, q := range read {
		if err := w.end(tx, q, nil); err != nil {
			return err
		}
	}
	return nil
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// lines reads the rows of writes that tail picks.
func lines(q querier, tail string, args ...any) ([]Queued, error) {
	rows, err := q.Query(`SELECT seq, op, memory, device, kind, request, person, made_at, at_epoch, at_seq, seen, mine, splits,
		touches, key_hash, args_hash, state, epoch, through, tries, tried_at, failing_since, why, answer, ended_at
		FROM writes `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Queued
	for rows.Next() {
		var l Queued
		var mem, request, atEpoch, seen, mine, splits, touches, keyHashed, argsHash, epoch, why, answer sql.NullString
		var madeAt, atSeq, through, tries, triedAt, failing, ended sql.NullInt64
		var person sql.NullBool
		if err := rows.Scan(&l.Seq, &l.Op, &mem, &l.Device, &l.Kind, &request, &person, &madeAt, &atEpoch, &atSeq, &seen, &mine,
			&splits, &touches, &keyHashed, &argsHash, &l.State, &epoch, &through, &tries, &triedAt, &failing, &why, &answer,
			&ended); err != nil {
			return nil, err
		}
		l.Memory, l.Person, l.MadeAt = mem.String, person.Bool, madeAt.Int64
		l.At = memory.Position{Epoch: atEpoch.String, Seq: atSeq.Int64}
		l.KeyHash, l.ArgsHash, l.Why = keyHashed.String, argsHash.String, why.String
		l.Through = memory.Position{Epoch: epoch.String, Seq: through.Int64}
		l.Tries, l.TriedAt, l.FailingSince, l.EndedAt = int(tries.Int64), triedAt.Int64, failing.Int64, ended.Int64
		if request.Valid {
			l.Request = json.RawMessage(request.String)
		}
		if answer.Valid {
			l.Answer = json.RawMessage(answer.String)
		}
		if err := errors.Join(parse(seen, &l.Seen), parse(mine, &l.Mine), parse(splits, &l.Splits), parse(touches, &l.Touches)); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func first(all []Queued, err error) (Queued, bool, error) {
	if err != nil || len(all) == 0 {
		return Queued{}, false, err
	}
	return all[0], true, nil
}

// changed is ErrNotWaiting when a statement matched no line.
func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		err = ErrNotWaiting
	}
	return err
}

// text is s as a column: NULL when empty.
func text(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// asJSON refuses values that are not JSON: stored as a column, one would make the whole list unreadable.
func asJSON(maps ...map[string]json.RawMessage) error {
	_, err := json.Marshal(maps)
	return err
}

// column is a list or a map as its JSON column: NULL when empty.
func column[T []string | map[string]json.RawMessage](v T) sql.NullString {
	if len(v) == 0 {
		return sql.NullString{}
	}
	b, _ := json.Marshal(v) // 밖에서 받은 값은 적기 전에 asJSON이 본다
	return text(string(b))
}

func parse(col sql.NullString, v any) error {
	if !col.Valid {
		return nil
	}
	return json.Unmarshal([]byte(col.String), v)
}
