package cloud

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 보낼 목록(cloud/waiting.db): 서버로 가는 쓰기를 보내기 전에 적어 두는 파일이다. 지키는 것:
//   - 저장했다고 답한 쓰기는 서버가 답할 때까지 여기에 있다. 정전에도 남게 synchronous=FULL로 쓰고, macOS에서는 fullfsync로
//     디스크의 쓰기 캐시까지 내린다.
//   - 같은 기억이나 변경을 다루는 줄은 쓴 차례대로 나간다. 겹치지 않으면 앞 줄이 막혀 있어도 나간다.
//   - 줄에 처음 적은 바탕(seen), 쓴 때(made_at), 쓴 때의 사본 자리(at_epoch, at_seq)는 바꾸지 않는다. 다시 돌려 얻은 바탕으로
//     바꾸면 그새 온 남의 글이 「본 글」이 되어 표시 없이 덮인다. 바탕의 예외는 둘이다: 앞 줄이 거절되어 그 줄의 고침만큼 옮기는 것
//     (옮기기 전의 값은 seen_was, mine_was에 두었다가 다시 보내기가 되돌린다), 사본의 자리가 그대로일 때 없던 기억의 바탕을
//     더하는 것.
//   - 거절은 값 하나씩 옮긴다. 줄이 스스로 바꾼 값(own)은 바탕이 옮겨져도 남는다.
//   - 키 칸에는 키의 해시만 둔다. 요청 글은 부른 쪽이 준 것이라 보낼 때까지 키를 담는다.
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
	toldFor    = 30 * 24 * time.Hour
	waitingFor = 2 * time.Second // 다른 프로세스의 잠금을 기다리는 시간. 도구의 답은 5초 안에 나와야 한다
	revKey     = "rev"
)

// Errors of the list.
var (
	ErrWaitingFull   = i18n.Err("cloud.err.waiting_full")    // MaxWaiting or MaxWaitingBytes is reached
	ErrWaitingTooBig = i18n.Err("cloud.err.waiting_too_big") // the write is larger than the server reads
	ErrNotWaiting    = i18n.Err("cloud.err.waiting_gone")    // no line of that number in a state the call changes
	ErrTurned        = i18n.Err("cloud.err.waiting_turned")  // the line changed while it was run: read it and run it again
	ErrStripBusy     = i18n.Err("cloud.err.waiting_busy")    // another process holds the file: deleted text may be left in it
)

const waitingSchema = `
CREATE TABLE writes (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  op TEXT NOT NULL UNIQUE, memory TEXT, device TEXT NOT NULL,
  kind TEXT NOT NULL,
  subject TEXT, turn INTEGER NOT NULL DEFAULT 0,
  request TEXT, person INTEGER, made_at INTEGER,
  at_epoch TEXT, at_seq INTEGER,
  seen TEXT, mine TEXT, splits TEXT,
  seen_was TEXT, mine_was TEXT, own TEXT,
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
	Seen map[string]memory.Basis
	Mine map[string]memory.Content
	// Subject is the memory whose words the request carries: the one it makes, edits or is merged into; empty when the
	// request has none. Strip deletes the line of a deleted subject.
	Subject string
	// Turn grows when the list itself changes the line: a turn-down, Retry or Strip. Replayed wants the one it was read with.
	Turn    int
	Splits  []string
	Touches []string // ids of the memories and changes the write deals with, or TouchesAll
	// Key is the caller's idempotency key. Only Add reads it: the list keeps KeyHash, never the key.
	Key, KeyHash, ArgsHash string

	State                 string
	Through               memory.Position // the server's answer: the replica holds the write once it is there
	Tries                 int
	TriedAt, FailingSince int64
	Why                   string
	Answer                json.RawMessage // the answer for whoever asked for the write
	EndedAt               int64           // when it was refused or done

	// 거절이 옮기기 전의 Seen과 Mine. 옮긴 적이 없으면 비어 있다. Retry가 되돌린다.
	seenWas map[string]memory.Basis
	mineWas map[string]memory.Content
	// 이 줄이 쓰면서 바꾼 값. 바탕이 옮겨져도 이 값들은 그대로다.
	own map[string]change
}

// change is what a line changed of a memory: only the values that differ are set, Before holding what they were, and
// the sets hold what was removed (Before) and added (After).
type change struct {
	Before memory.Content `json:"before"`
	After  memory.Content `json:"after"`
}

// Added is what Add did.
type Added struct {
	Line     Queued
	Existing bool  // the line of the same key, which was there: nothing was added
	Rev      int64 // Rev after the call
}

// Replay is what running a waiting write again gave.
type Replay struct {
	Turn int             // Queued.Turn of the line that was run
	At   memory.Position // where the replica is now
	Seen map[string]memory.Basis
	Mine map[string]memory.Content
	// Subject, when not empty, is the memory the write turned out to be merged into.
	Subject string
	Touches []string
	Answer  json.RawMessage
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
	db, err := sqlitedb.Open(path, waitingFor, "synchronous(2)", "fullfsync(1)", "secure_delete(1)")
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
		res, err := tx.Exec(`INSERT INTO writes (subject, op, memory, device, kind, request, person, made_at, at_epoch, at_seq, seen, mine,
			splits, touches, key_hash, args_hash, state, answer, own) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			text(q.Subject), q.Op, text(q.Memory), q.Device, q.Kind, text(string(q.Request)), q.Person, q.MadeAt, q.At.Epoch, q.At.Seq, seen, mine,
			column(q.Splits), column(q.Touches), text(q.KeyHash), text(q.ArgsHash), q.State, text(string(q.Answer)),
			column(changesOf(q.Seen, q.Mine)))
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
func (w *WaitingList) Next(device string, held []int64) (out Queued, ok bool, err error) {
	// 고른 뒤에 다른 프로세스가 그 줄을 끝내거나 거절하지 않게 한 트랜잭션에서 읽는다.
	err = w.write(func(tx *sql.Tx) error {
		out, ok, err = next(tx, device, held)
		return err
	})
	if err != nil {
		return Queued{}, false, err
	}
	return out, ok, nil
}

func next(tx *sql.Tx, device string, held []int64) (Queued, bool, error) {
	// 글은 읽지 않고 고른 줄만 읽는다: 기다리는 글이 50MB까지 된다.
	rows, err := tx.Query(`SELECT seq, kind, touches FROM writes WHERE device=? AND state=? ORDER BY seq`, device, StateWaiting)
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
	return first(lines(tx, `WHERE seq=? AND state=?`, pick, StateWaiting))
}

// MarkSent records that the server took the waiting line seq: it stays until the replica is at through. answer is kept
// for whoever asked for the write; nil when the caller is that one.
func (w *WaitingList) MarkSent(seq int64, through memory.Position, answer json.RawMessage) error {
	return changed(w.db.Exec(`UPDATE writes SET state=?, epoch=?, through=?, answer=?, why=NULL, failing_since=NULL,
		seen_was=NULL, mine_was=NULL, own=NULL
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
		_, err = tx.Exec(`UPDATE writes SET state=?, request=NULL, seen=NULL, mine=NULL, seen_was=NULL, mine_was=NULL, own=NULL, splits=NULL,
			touches=NULL, why=NULL, answer=NULL, ended_at=? WHERE seq=?`, StateDone, q.EndedAt, q.Seq)
	default:
		_, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, q.Seq)
	}
	return err
}

// Settle ends the sent lines whose writes the replica now holds, and says how many: it is at or past where the server's
// answer was, or it was received anew from an epoch that is neither the answer's nor the one it was in when the line was
// written (a replica still in that one is behind the server). at is where the replica is, and caughtUp that a pull has
// finished, without which a new epoch says nothing.
func (w *WaitingList) Settle(at memory.Position, caughtUp bool) (n int, err error) {
	err = w.write(func(tx *sql.Tx) error {
		sent, err := lines(tx, `WHERE state=?`, StateSent)
		if err != nil {
			return err
		}
		for _, q := range sent {
			held := q.Through.Epoch == at.Epoch && at.Seq >= q.Through.Seq ||
				q.Through.Epoch != at.Epoch && q.At.Epoch != at.Epoch && caughtUp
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

// Refuse keeps the waiting line seq as turned down by the server, for why. The waiting lines after it become what they
// would be without it: what it changed of a memory is taken out of their Seen and Mine (a line without a Mine for that
// memory is left as it is). Values move one by one, and what a line itself changed stays. A line that deals with the memory the refused one would have made is refused too, and its
// own change is taken out of the lines after it in the same way; the numbers of those are given. A refused line keeps
// its Seen and Mine, which the person can read.
func (w *WaitingList) Refuse(seq int64, why string) ([]int64, error) {
	return w.turnDown(seq, why, true)
}

// Drop is Refuse of a write whose caller is told at once, so that the line itself is deleted.
func (w *WaitingList) Drop(seq int64, why string) ([]int64, error) {
	return w.turnDown(seq, why, false)
}

// 앞 줄이 사라지면 뒤 줄의 바탕과 결과가 그 줄의 몫만큼 달라져야 한다. 기억마다 「앞 줄이 남긴 것」을 (전, 후)로 들고 뒤
// 줄을 차례로 지나가며, 한 줄을 지날 때마다 그 줄의 옛 결과와 새 결과로 바꿔 든다. 거꾸로 옮기면 그 줄에서 되돌려 놓은 값이
// 「바뀐 것 없음」이 되어 잃으므로, 다시 보내기는 옮기지 않고 처음 값을 되돌려 놓는다.
type shift struct{ from, to memory.Content }

// changesOf is what a write of mine on seen changed.
func changesOf(seen map[string]memory.Basis, mine map[string]memory.Content) map[string]change {
	out := map[string]change{}
	for id, after := range mine {
		basis, ok := seen[id]
		if !ok {
			continue
		}
		var c change
		was, is := reflect.ValueOf(basis.Content), reflect.ValueOf(after)
		before, set := reflect.ValueOf(&c.Before).Elem(), reflect.ValueOf(&c.After).Elem()
		for i := range was.NumField() {
			a, b := was.Field(i), is.Field(i)
			switch {
			case a.Kind() == reflect.Slice:
				old, now := a.Interface().([]string), b.Interface().([]string)
				before.Field(i).Set(reflect.ValueOf(without(old, now)))
				set.Field(i).Set(reflect.ValueOf(without(now, old)))
			case !a.Equal(b):
				before.Field(i).Set(a)
				set.Field(i).Set(b)
			}
		}
		out[id] = c
	}
	return out
}

func without(list, drop []string) (out []string) {
	for _, v := range list {
		if !slices.Contains(drop, v) {
			out = append(out, v)
		}
	}
	return out
}

// applied is base with c made on it.
func applied(base memory.Content, c change) memory.Content {
	out := base
	to := reflect.ValueOf(&out).Elem()
	before, after := reflect.ValueOf(c.Before), reflect.ValueOf(c.After)
	for i := range to.NumField() {
		if to.Field(i).Kind() != reflect.Slice && !before.Field(i).Equal(after.Field(i)) {
			to.Field(i).Set(after.Field(i))
		}
	}
	sets := memory.Rebase(base, c.Before, c.After)
	out.Tags, out.Aliases, out.Tools = sets.Tags, sets.Aliases, sets.Tools
	return out
}

// pass moves what l has of the shifted memories: its base by memory.Rebase and its result along with the base. When
// onward, pass then holds what l's own move means to the lines after it. l's maps are not changed: moved ones are
// returned. A memory l has no result of is left alone.
func pass(shifts map[string]shift, l Queued, onward bool) (seen map[string]memory.Basis, mine map[string]memory.Content) {
	seen, mine = maps.Clone(l.Seen), maps.Clone(l.Mine)
	for id, s := range shifts {
		basis, hasSeen := l.Seen[id]
		was, hasMine := l.Mine[id]
		if !hasSeen || !hasMine {
			continue
		}
		base := memory.Rebase(basis.Content, s.from, s.to)
		now := was
		if !reflect.DeepEqual(base, basis.Content) {
			// 옛 바탕과 견주면 되돌려 놓은 값이 「바꾼 것 없음」이 된다. 줄이 바꾼 값은 따로 있다.
			now = applied(base, l.own[id])
		}
		seen[id], mine[id] = memory.Basis{Content: base, At: basis.At}, now
		if onward {
			shifts[id] = shift{was, now}
		}
	}
	return seen, mine
}

// shiftsOf is what q changed, to be taken out of the lines after it.
func shiftsOf(q Queued) map[string]shift {
	out := map[string]shift{}
	for id, after := range q.Mine {
		if before, ok := q.Seen[id]; ok {
			out[id] = shift{after, before.Content}
		}
	}
	return out
}

// written is q with the Seen and Mine it had before any refusal moved them.
func written(q Queued) Queued {
	if q.seenWas != nil {
		q.Seen, q.Mine = q.seenWas, q.mineWas
	}
	return q
}

// linesAfter are the lines of tools that may still be sent and were written after q.
func linesAfter(tx *sql.Tx, q Queued) ([]Queued, error) {
	return lines(tx, `WHERE device=? AND kind=? AND state IN (?,?) AND seq>? ORDER BY seq`,
		q.Device, KindTool, StateWaiting, StateRefused, q.Seq)
}

// forget takes what the deleted line r changed out of the refused lines after it, and out of the values the other lines
// after it go back to when a refusal is taken back, so that going back does not bring r's words with it.
func forget(tx *sql.Tx, r Queued) error {
	later, err := linesAfter(tx, r)
	if err != nil {
		return err
	}
	// 거절한 뒤에 쓴 줄의 바탕은 거절 줄을 건너뛴다. 그래서 바탕이 어느 줄의 결과였는지를 찾아 그 옮김을 따른다. 못 찾으면
	// r의 것을 따른다.
	history := map[string][]shift{}
	for id, s := range shiftsOf(written(r)) {
		history[id] = []shift{s}
	}
	for _, l := range later {
		was := written(l)
		picked := map[string]shift{}
		for id, past := range history {
			picked[id] = past[0]
			for _, s := range past {
				if reflect.DeepEqual(s.from, was.Seen[id].Content) {
					picked[id] = s
				}
			}
		}
		seen, mine := pass(picked, was, true)
		for id, s := range picked {
			if _, ok := was.Mine[id]; ok {
				history[id] = append(history[id], s)
			}
		}
		if reflect.DeepEqual(seen, was.Seen) && reflect.DeepEqual(mine, was.Mine) {
			continue
		}
		var err error
		if l.State == StateRefused && l.seenWas == nil {
			_, err = tx.Exec(`UPDATE writes SET seen=?, mine=?, turn=turn+1 WHERE seq=?`, column(seen), column(mine), l.Seq)
		} else {
			// 지운 줄이 지금 값에서는 바꾼 것이 없었어도, 앞의 거절이 돌아오면 돌아갈 값은 달라진다. 옮긴 적 없는 줄에도 둔다.
			_, err = tx.Exec(`UPDATE writes SET seen_was=?, mine_was=? WHERE seq=?`, column(seen), column(mine), l.Seq)
		}
		if err != nil {
			return err
		}
	}
	return nil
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
			_, err := tx.Exec(`UPDATE writes SET state=?, why=?, ended_at=?, turn=turn+1 WHERE seq=?`, StateRefused, why, w.now(), seq)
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
		shifts := shiftsOf(q)
		for _, l := range later {
			dead := slices.ContainsFunc(gone, func(g Queued) bool { return g.Memory != "" && slices.Contains(l.Touches, g.Memory) })
			if !dead && !slices.ContainsFunc(gone, func(g Queued) bool { return overlaps(g, l) }) {
				continue
			}
			if dead {
				// 거절된 줄의 바탕과 결과는 그대로 둔다. 사람이 읽고, 다시 보낼 때 처음 것이어야 한다. 이 줄의 고침도 뒤 줄에서
				// 빠지도록 바탕만 옮겨 본 것을 다음에 넘긴다.
				base, _ := pass(shifts, l, false)
				for id, was := range l.Mine {
					if b, ok := base[id]; ok {
						shifts[id] = shift{was, b.Content}
					}
				}
				if err := refuse(l.Seq); err != nil {
					return err
				}
				also = append(also, l.Seq)
				gone = append(gone, l)
				continue
			}
			// 결과가 없어 옮길 것이 없어도 버전은 올린다: 이 줄을 돌리던 결과에는 거절된 글이 들어 있다.
			seen, mine := pass(shifts, l, true)
			// 지울 때도 둔다: 앞의 거절을 다시 보낼 때 돌아갈 값이다. 지운 줄의 몫은 아래에서 뺀다.
			if l.seenWas == nil && !(reflect.DeepEqual(seen, l.Seen) && reflect.DeepEqual(mine, l.Mine)) {
				l.seenWas, l.mineWas = l.Seen, l.Mine
			}
			l.Seen, l.Mine = seen, mine
			if err := rebase(tx, l); err != nil {
				return err
			}
		}
		if !keep {
			if err := forget(tx, q); err != nil {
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

// rebase writes the Seen and Mine the list moved or put back, with what they were, and turns the line.
func rebase(tx *sql.Tx, q Queued) error {
	_, err := tx.Exec(`UPDATE writes SET seen=?, mine=?, seen_was=?, mine_was=?, turn=turn+1 WHERE seq=?`,
		column(q.Seen), column(q.Mine), column(q.seenWas), column(q.mineWas), q.Seq)
	return err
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

// Retry makes the refused lines of the connection device waiting again, and says how many. A waiting line that a
// refusal moved gets the Seen and Mine it had before, once no line before it that deals with the same memory is still
// refused. A refused line stays refused when another line has its key: a waiting, sent or done one, or a later refused
// one.
func (w *WaitingList) Retry(device string) (n int, err error) {
	err = w.write(func(tx *sql.Tx) error {
		if err := w.prune(tx); err != nil {
			return err
		}
		// 같은 키로 다시 온 저장이 있으면 그 줄이 그 저장이다.
		refused, err := lines(tx, `AS r WHERE device=? AND state=? AND (key_hash IS NULL OR NOT EXISTS (SELECT 1 FROM writes o
			WHERE o.device=r.device AND o.key_hash=r.key_hash AND (o.state<>r.state OR o.seq>r.seq))) ORDER BY seq`,
			device, StateRefused)
		if err != nil || len(refused) == 0 {
			return err
		}
		returned := map[int64]bool{}
		for _, q := range refused {
			if _, err := tx.Exec(`UPDATE writes SET state=?, why=NULL, tries=NULL, tried_at=NULL, failing_since=NULL, answer=NULL,
				ended_at=NULL, turn=turn+1 WHERE seq=?`, StateWaiting, q.Seq); err != nil {
				return err
			}
			returned[q.Seq] = true
		}
		n = len(refused)
		all, err := lines(tx, `WHERE device=? AND kind=? AND state IN (?,?) ORDER BY seq`, device, KindTool, StateWaiting, StateRefused)
		if err != nil {
			return err
		}
		var back, still []Queued // 앞의 줄 가운데 돌아온 것과 아직 거절된 것
		for _, l := range all {
			over := func(r Queued) bool { return overlaps(r, l) }
			switch {
			case l.State == StateRefused:
				still = append(still, l)
				continue
			case l.seenWas != nil && !slices.ContainsFunc(still, over):
				l = written(l)
				l.seenWas, l.mineWas = nil, nil
				err = rebase(tx, l)
			case !returned[l.Seq] && slices.ContainsFunc(back, over):
				// 값은 그대로여도 앞 줄이 돌아왔으므로 돌리던 결과는 낡았다.
				err = rebase(tx, l)
			}
			if err != nil {
				return err
			}
			if returned[l.Seq] {
				back = append(back, l)
			}
		}
		_, err = bump(tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Replayed records what running the waiting line seq again gave: Mine, further Touches and, when given, Answer and
// Subject. It is ErrTurned, with nothing written, when the list changed the line since it was read. A new Mine
// replaces what a refusal had moved, so Retry no longer puts that back. Seen only grows, by the memories it did not
// have, and only while the replica is where it was when the line was written: after that, what the device has now is
// not what the writer saw.
func (w *WaitingList) Replayed(seq int64, r Replay) error {
	return w.write(func(tx *sql.Tx) error {
		q, ok, err := first(lines(tx, `WHERE seq=? AND state=?`, seq, StateWaiting))
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotWaiting
		}
		if r.Turn != q.Turn {
			return ErrTurned
		}
		switch {
		case r.Subject != "":
			q.Subject = r.Subject
		case len(r.Mine) > 0 && q.Memory != "":
			// 합친 기억이 없어졌으면 이 줄의 기억은 만드는 것이다. 옛 기억이 남으면 그 기억을 지울 때 새 저장이 함께 사라진다.
			q.Subject = q.Memory
		}
		if r.At == q.At {
			for id, basis := range r.Seen {
				if _, has := q.Seen[id]; has {
					continue
				}
				if q.Seen == nil {
					q.Seen = map[string]memory.Basis{}
				}
				q.Seen[id] = basis
				// 결과 없이 바탕만 더했으면 다시 보내기가 되돌릴 값에도 있어야 한다.
				if q.seenWas != nil {
					q.seenWas[id] = basis
				}
			}
		}
		if len(r.Mine) > 0 {
			q.seenWas, q.mineWas = nil, nil
			q.own = changesOf(q.Seen, r.Mine)
		}
		for _, id := range r.Touches {
			if !slices.Contains(q.Touches, id) {
				q.Touches = append(q.Touches, id)
			}
		}
		if r.Answer != nil {
			q.Answer = r.Answer
		}
		_, err = tx.Exec(`UPDATE writes SET seen=?, mine=?, seen_was=?, mine_was=?, own=?, touches=?, answer=?, subject=? WHERE seq=?`,
			column(q.Seen), column(r.Mine), column(q.seenWas), column(q.mineWas), column(q.own), column(q.Touches),
			text(string(q.Answer)), text(q.Subject), seq)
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

// Strip takes the text of the memory id, which was deleted for good, out of every line of every connection, and rewrites
// the file so that it is not left in its bytes. A line of a tool whose Subject or Memory is id goes (one the server took
// is ended as Finish does). Any other loses what it has of the memory: its Seen and Mine, and the links and replacements
// in its request that name it. Of a line of the cleanup the items that make it go, and the items that name it, but for
// a supersede, whose words are the new memory's. The answer and why of a line that names id are emptied, a done one is ended, and notices that name
// id are deleted. ErrStripBusy says that another process holds the file and text may be left in it: call again.
func (w *WaitingList) Strip(id string) error {
	err := w.write(func(tx *sql.Tx) error {
		all, err := lines(tx, ``)
		if err != nil {
			return err
		}
		var erased []Queued // 지운 거절 줄
		for _, q := range all {
			_, seen := q.Seen[id]
			_, mine := q.Mine[id]
			_, seenWas := q.seenWas[id]
			held := len(q.Request) > 0 || q.Seen != nil || q.Mine != nil || len(q.Answer) > 0 || q.Why != ""
			named := q.Subject == id || q.Memory == id || seen || mine || seenWas || slices.Contains(q.Touches, id) ||
				bytes.Contains(q.Request, []byte(id)) || bytes.Contains(q.Answer, []byte(id)) || strings.Contains(q.Why, id)
			if !held || !named {
				continue
			}
			var request json.RawMessage
			whole := false
			switch {
			case q.Kind == KindLearn:
				request, whole, err = withoutItems(q.Request, id)
			case q.Subject == id || q.Memory == id:
				whole = true
			default:
				request, err = withoutLinks(q.Request, id)
			}
			if err != nil {
				return err
			}
			switch {
			case q.State == StateDone || whole && q.State == StateSent:
				// 끝난 줄은 바로 끝낸다. 글이 키와 함께 30일 남지 않는다.
				err = w.end(tx, q, nil)
			case whole:
				if q.State == StateRefused && q.Kind == KindTool {
					erased = append(erased, q)
				}
				_, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, q.Seq)
			default:
				delete(q.Seen, id)
				delete(q.Mine, id)
				delete(q.seenWas, id)
				delete(q.mineWas, id)
				delete(q.own, id)
				// 답과 까닭은 글을 옮겨 담을 수 있는 자유 글이라 통째로 지운다.
				_, err = tx.Exec(`UPDATE writes SET request=?, seen=?, mine=?, seen_was=?, mine_was=?, own=?, answer=NULL, why=NULL
					WHERE seq=?`, text(string(request)), column(q.Seen), column(q.Mine), column(q.seenWas), column(q.mineWas),
					column(q.own), q.Seq)
			}
			if err != nil {
				return err
			}
		}
		// 지운 거절 줄이 다른 기억에 한 고침도 뒤 줄의 처음 값에서 뺀다. 위에서 바꾼 줄을 다시 읽는다.
		for _, r := range erased {
			if err := forget(tx, r); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM notices WHERE instr(args, ?)>0`, id); err != nil {
			return err
		}
		// 그 기억을 모르는 줄도, 돌리고 있는 결과에는 지운 글이 들어 있을 수 있다.
		if _, err := tx.Exec(`UPDATE writes SET turn=turn+1 WHERE state=? AND kind=?`, StateWaiting, KindTool); err != nil {
			return err
		}
		_, err = bump(tx)
		return err
	})
	if err == nil {
		err = w.compact()
	}
	if sqlitedb.IsBusy(err) {
		return ErrStripBusy
	}
	return err
}

// 파일을 다시 쓰고 -wal을 비운다: secure_delete가 지운 자리를 덮어도 -wal에는 앞의 쪽이 남는다.
func (w *WaitingList) compact() error {
	if _, err := w.db.Exec(`VACUUM`); err != nil {
		return err
	}
	var busy, log, moved int
	if err := w.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &moved); err != nil {
		return err
	}
	if busy != 0 {
		return ErrStripBusy
	}
	return nil
}

// withoutItems takes the items that name the memory id out of the body of a report of the cleanup, {"items":
// [{"item": memory.LearnItem, "memory": the id of the memory the item makes, …}]}. An item that makes id goes whatever
// its kind. empty says that none is left.
func withoutItems(request json.RawMessage, id string) (out json.RawMessage, empty bool, err error) {
	out, err = rewritten(request, func(v any) {
		top, _ := v.(map[string]any)
		items, ok := top["items"].([]any)
		if !ok {
			return
		}
		kept := slices.DeleteFunc(slices.Clone(items), func(e any) bool {
			entry, _ := e.(map[string]any)
			item, _ := entry["item"].(map[string]any)
			if entry["memory"] == id {
				return true
			}
			// 대체의 memoryId는 대체당하는 옛 기억이고 글은 새 기억의 것이다.
			absorb, _ := item["absorb"].([]any)
			// 교정의 대상은 target에 있다.
			corrects := item["targetKind"] == memory.TargetKindMemory && item["target"] == id
			return item["kind"] != memory.LearnSupersede &&
				(item["memoryId"] == id || item["otherId"] == id || corrects || slices.Contains(absorb, any(id)))
		})
		top["items"], empty = kept, len(kept) == 0 && len(items) > 0
	})
	return out, empty, err
}

// withoutLinks takes what a write tool's request says of the memory id out of it: the links to it, with their notes, and
// its place among the memories replaced.
func withoutLinks(request json.RawMessage, id string) (json.RawMessage, error) {
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, child := range v {
				if list, ok := child.([]any); ok && slices.Contains([]string{"links", "link", "unlink", "supersedes"}, key) {
					v[key] = slices.DeleteFunc(list, func(e any) bool {
						link, _ := e.(map[string]any)
						return e == id || link["id"] == id
					})
				}
				walk(v[key])
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	return rewritten(request, walk)
}

// rewritten is request after change, which edits the decoded value in place.
func rewritten(request json.RawMessage, change func(any)) (json.RawMessage, error) {
	if len(request) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(request))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	change(v)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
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

// Prune deletes what is too old: refused lines, the answers and text of done ones, keys and told notices. Add and Retry do it too.
func (w *WaitingList) Prune() error { return w.write(w.prune) }

func (w *WaitingList) prune(tx *sql.Tx) error {
	ago := func(d time.Duration) int64 { return w.Now().Add(-d).UnixMilli() }
	// 지워지는 거절 줄의 글은 뒤 줄의 처음 값에서도 뺀다.
	expired, err := lines(tx, `WHERE state=? AND ended_at<=? ORDER BY seq`, StateRefused, ago(refusedFor))
	if err != nil {
		return err
	}
	for _, r := range expired {
		if r.Kind == KindTool {
			if err := forget(tx, r); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM writes WHERE seq=?`, r.Seq); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM writes WHERE state=? AND ended_at<=?`, StateDone, ago(keyedFor)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM notices WHERE told_at<=?`, ago(toldFor)); err != nil {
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
	rows, err := q.Query(`SELECT own, seen_was, mine_was, subject, turn, seq, op, memory, device, kind, request, person, made_at, at_epoch, at_seq, seen, mine, splits,
		touches, key_hash, args_hash, state, epoch, through, tries, tried_at, failing_since, why, answer, ended_at
		FROM writes `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Queued
	for rows.Next() {
		var l Queued
		var own, seenWas, mineWas, subject, mem, request, atEpoch, seen, mine, splits, touches, keyHashed, argsHash, epoch, why, answer sql.NullString
		var madeAt, atSeq, through, tries, triedAt, failing, ended sql.NullInt64
		var person sql.NullBool
		if err := rows.Scan(&own, &seenWas, &mineWas, &subject, &l.Turn, &l.Seq, &l.Op, &mem, &l.Device, &l.Kind, &request, &person, &madeAt, &atEpoch, &atSeq, &seen, &mine,
			&splits, &touches, &keyHashed, &argsHash, &l.State, &epoch, &through, &tries, &triedAt, &failing, &why, &answer,
			&ended); err != nil {
			return nil, err
		}
		l.Subject = subject.String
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
		if err := errors.Join(parse(own, &l.own), parse(seenWas, &l.seenWas), parse(mineWas, &l.mineWas), parse(seen, &l.Seen), parse(mine, &l.Mine),
			parse(splits, &l.Splits), parse(touches, &l.Touches)); err != nil {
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

// column is a list or a map as its JSON column: NULL when empty.
func column[T []string | map[string]memory.Basis | map[string]memory.Content | map[string]change](v T) sql.NullString {
	if len(v) == 0 {
		return sql.NullString{}
	}
	b, _ := json.Marshal(v) // 문자열과 값만 담긴 것이라 실패하지 않는다
	return text(string(b))
}

func parse(col sql.NullString, v any) error {
	if !col.Valid {
		return nil
	}
	return json.Unmarshal([]byte(col.String), v)
}
