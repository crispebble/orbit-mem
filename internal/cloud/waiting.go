package cloud

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
//     바꾸면 그새 온 남의 글이 「본 글」이 되어 표시 없이 덮인다. 바탕의 예외는 하나다: 사본의 자리가 그대로일 때 없던 기억의
//     바탕을 더하는 것. 거절은 다른 줄의 바탕과 결과를 바꾸지 않는다.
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

// Keys of Meta.
const (
	MetaAway  = "away_at" // when the server was last found to be out of reach (Unix ms); none once it answers
	MetaEarly = "early"   // split flags that bring the next cleanup forward

	metaReached = "reached_at" // 받기가 마지막으로 끝까지 된 때: 서버가 살아 있었다
	// metaSalt is mixed into the names of places (placeKey): a title cannot be looked up in a table made in advance. It does
	// not change while the file lasts, as lines are compared to each other by it.
	metaSalt = "salt"
	// metaErased is the number erasures gives.
	metaErased = "erased"
	// metaStop is how often giveUp was called.
	metaStop = "give_up"
	// metaLeft are the ids, as JSON, of memories that were taken out of the lines while the file may still hold their bytes.
	metaLeft = "erase_left"
	// metaGone is what goneIDs gives, as JSON.
	metaGone = "erase_gone"
)

// The bounds of what may wait of one connection.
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
	metaTaken  = "taken_at" // 서버가 마지막으로 줄을 받은 때
	// metaNoWrites is when a write was last answered by something that does not take writes; none once the server answers one.
	metaNoWrites = "no_writes_at"
	// metaFaulted is the number of the line the server itself last failed at; none once it answers a line.
	metaFaulted = "faulted_line"
	// metaFaults are the lines whose last send the server itself failed at, as JSON: Queued.TriedAt of that send by number. Only
	// those of the last faultsFor() are kept.
	metaFaults = "server_faults"
)

// Errors of the list.
var (
	ErrWaitingFull   = i18n.Err("cloud.err.waiting_full")    // MaxWaiting or MaxWaitingBytes is reached
	ErrWaitingTooBig = i18n.Err("cloud.err.waiting_too_big") // the write is larger than the server reads
	ErrNotWaiting    = i18n.Err("cloud.err.waiting_gone")    // no line of that number in a state the call changes
	ErrTurned        = i18n.Err("cloud.err.waiting_turned")  // the line changed while it was run: read it and run it again
	ErrStripBusy     = i18n.Err("cloud.err.waiting_busy")    // another process holds the file: deleted text may be left in it
	ErrMakerGone     = i18n.Err("cloud.err.maker_gone")      // Why of a line refused by Strip: what it deals with will not be made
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
  undoes TEXT, -- 되돌리기가 이 컴퓨터에서 되돌린 원장 줄
  touches TEXT,
  key_hash TEXT, args_hash TEXT,
  state TEXT NOT NULL,
  lost INTEGER, -- 이 줄이 다루는 것을 만들 줄이 없어져, 다시 보내지 않는다
  epoch TEXT, through INTEGER,
  unsure INTEGER, -- 서버에 이미 적혔을 수 있다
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
	Turn   int
	Splits []string
	// Undoes are the ledger lines a revert undid on the device (memory.Late.Undone): it undoes these and no others at the
	// server.
	Undoes  []string
	Touches []string // ids of the memories and changes the write deals with, and the places it moved memories in and out of (placeKey)
	// Key is the caller's idempotency key. Only Add reads it: the list keeps KeyHash, never the key.
	Key, KeyHash, ArgsHash string

	State                 string
	Through               memory.Position // the server's answer: the replica holds the write once it is there
	Tries                 int
	TriedAt, FailingSince int64
	// Unsure says of a waiting line that the server may have the write: a send of it began and no answer said that the write
	// was not done (Trying, NotDone).
	Unsure  bool
	Why     string
	Answer  json.RawMessage // the answer for whoever asked for the write
	EndedAt int64           // when it was refused or done
	// Lost says of a refused line that Retry will never bring it back: what it deals with was to be made by a line that is
	// gone.
	Lost bool

	// asOf, when set, is erasures from before the texts of the line were read. Add does not take the line when it has grown
	// (errErased): the texts may be of a memory deleted for good since.
	asOf *int64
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
	// Own is what Seen is, of the memories that only this device has written: its writer had them wherever the replica is now.
	Own  map[string]memory.Basis
	Mine map[string]memory.Content
	// Undoes is Queued.Undoes.
	Undoes []string
	// Subject, when not empty, is the memory the write turned out to be merged into.
	Subject string
	Touches []string
	Answer  json.RawMessage
}

// NoticeRefused is the kind of the notice of a line that was refused. The notices of what a write could not do as asked
// have the kinds of memory.LateNote.
const NoticeRefused = "refused"

// NoticeDropped is the kind of the notice of writes that were thrown away unsent, as their memory was deleted for good
// elsewhere; its Args are {"count": n}.
const NoticeDropped = "dropped"

// noticeForgotten is the kind of memory.LateNote for a write to a memory that was deleted for good.
const noticeForgotten = "forgotten"

// noticeOf is Notice.Args: ids alone, never a title or a text.
type noticeOf struct {
	Seq    int64  `json:"seq,omitempty"`    // the line refused
	Memory string `json:"memory,omitempty"` // the memory it is about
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
	// takesWrites, when set, is asked inside the transaction of Add whether a write of a connection may still be added.
	takesWrites func(device string) error
	splitsOf    func(ops []string) []string // 쓰기들이 남긴 갈라짐 표시. nil이면 앞당기기를 적지 않는다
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
	w := &WaitingList{Now: time.Now, db: db, splitsOf: d.splitsLeft}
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
	err := w.write(func(tx *sql.Tx) (err error) {
		if err := w.prune(tx); err != nil {
			return err
		}
		// 찾기와 넣기 사이에 다른 프로세스가 같은 키를 넣었을 수 있어 같은 트랜잭션에서 다시 본다.
		if out, err = w.takes(tx, q); err != nil || out.Existing {
			return err
		}
		if w.takesWrites != nil {
			if err := w.takesWrites(q.Device); err != nil {
				return err
			}
		}
		if q.asOf != nil {
			if err := erasedSince(tx, *q.asOf); err != nil {
				return err
			}
		}
		seen, mine := column(q.Seen), column(q.Mine)
		res, err := tx.Exec(`INSERT INTO writes (subject, op, memory, device, kind, request, person, made_at, at_epoch, at_seq, seen, mine,
			splits, undoes, touches, key_hash, args_hash, state, answer) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			text(q.Subject), q.Op, text(q.Memory), q.Device, q.Kind, text(string(q.Request)), q.Person, q.MadeAt, q.At.Epoch, q.At.Seq, seen, mine,
			column(q.Splits), column(q.Undoes), column(q.Touches), text(q.KeyHash), text(q.ArgsHash), q.State, text(string(q.Answer)))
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

// Takes is what Add would say of q now, without adding it: the line of its key, ErrWaitingFull or
// memory.ErrIdempotencyConflict. It does not look at the size of the request.
func (w *WaitingList) Takes(q Queued) (Added, error) {
	if q.Key != "" {
		q.KeyHash = keyHash(q.Key)
	}
	return w.takes(w.db, q)
}

func (w *WaitingList) takes(on querier, q Queued) (out Added, err error) {
	was, ok, err := w.byHash(on, q.Device, q.KeyHash, q.ArgsHash)
	if err != nil {
		return Added{}, err
	}
	if ok {
		rev, err := readRev(on)
		return Added{Line: was, Existing: true, Rev: rev}, err
	}
	var n, size int
	err = on.QueryRow(`SELECT count(*), ifnull(sum(ifnull(length(CAST(request AS BLOB)),0)+ifnull(length(CAST(seen AS BLOB)),0)
		+ifnull(length(CAST(mine AS BLOB)),0)),0) FROM writes WHERE device=? AND state=?`, q.Device, StateWaiting).Scan(&n, &size)
	if err == nil && (n >= MaxWaiting || size+len(q.Request)+len(column(q.Seen).String)+len(column(q.Mine).String) > MaxWaitingBytes) {
		err = ErrWaitingFull
	}
	return Added{}, err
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
// A line of a tool goes after every earlier waiting one it shares an id with. Of those free to go, the one tried longest
// ago is first, and those never tried before it, in their order: a line that keeps failing is not in the way of the rest.
//
// The lines of the cleanup go, in their order, when no line of a tool can. One that shares an id with a line of a tool that waits
// stays behind it, and a later one of the cleanup behind that one in the same way. So does every one while a line of a tool was not
// run on this computer: what such a line deals with is not known.
func (w *WaitingList) Next(device string, held []int64) (Queued, bool, error) {
	return w.next(device, held, 0, false)
}

// NextFor is Next of only the waiting line seq and the lines that must go before it: for one of the cleanup every line of a tool
// and the earlier ones of the cleanup.
func (w *WaitingList) NextFor(device string, seq int64, held []int64) (Queued, bool, error) {
	return w.next(device, held, seq, false)
}

// next is Next, or with only NextFor that line. learnOnly gives lines of the cleanup alone, as if no line of a tool could go now.
func (w *WaitingList) next(device string, held []int64, only int64, learnOnly bool) (out Queued, ok bool, err error) {
	// 고른 뒤에 다른 프로세스가 그 줄을 끝내거나 거절하지 않게 한 트랜잭션에서 읽는다.
	err = w.write(func(tx *sql.Tx) error {
		tools, learn, err := waitingTx(tx, device)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(learn, func(t turnOf) bool { return t.seq == only }); i >= 0 {
			learn = learn[:i+1]
		} else if only != 0 {
			tools, learn = beforeAnd(tools, only), nil
		}
		pick := pickOf(tools, held)
		if pick == 0 || learnOnly {
			pick = pickLearn(tools, learn, held)
		}
		if pick == 0 {
			return nil
		}
		out, ok, err = first(lines(tx, `WHERE seq=? AND state=?`, pick, StateWaiting))
		return err
	})
	if err != nil {
		return Queued{}, false, err
	}
	return out, ok, nil
}

// turnOf is what the turn of a waiting line is decided by.
type turnOf struct {
	seq, tried int64
	touches    []string
	known      bool // it was run on this computer (Queued.Mine), so touches is all it deals with
}

// overlaps says whether the lines may not change places: they share an id.
func (t turnOf) overlaps(o turnOf) bool {
	return slices.ContainsFunc(t.touches, func(id string) bool { return slices.Contains(o.touches, id) })
}

// waitingTx are the waiting lines of the connection device in the order they were written: those of a tool, and those of the
// cleanup. 글은 읽지 않는다: 기다리는 글이 50MB까지 된다.
func waitingTx(tx *sql.Tx, device string) (tools, learn []turnOf, err error) {
	rows, err := tx.Query(`SELECT seq, kind, touches, ifnull(tried_at,0), mine IS NOT NULL FROM writes WHERE device=? AND state=? ORDER BY seq`, device, StateWaiting)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t turnOf
		var kind string
		var col sql.NullString
		if err := errors.Join(rows.Scan(&t.seq, &kind, &col, &t.tried, &t.known), parse(col, &t.touches)); err != nil {
			return nil, nil, err
		}
		if kind == KindLearn {
			learn = append(learn, t)
			continue
		}
		tools = append(tools, t)
	}
	return tools, learn, errors.Join(rows.Err(), rows.Close())
}

// beforeAnd is the line seq of tools with those that must go before it, and before those.
func beforeAnd(tools []turnOf, seq int64) (out []turnOf) {
	for _, t := range slices.Backward(tools) {
		if t.seq == seq || t.seq < seq && slices.ContainsFunc(out, t.overlaps) {
			out = append(out, t)
		}
	}
	slices.Reverse(out)
	return out
}

// pickOf is the number of the line of a tool Next gives, 0 when there is none.
func pickOf(tools []turnOf, held []int64) (seq int64) {
	ahead, tried := map[string]bool{}, int64(0)
	for _, t := range tools {
		behind := slices.ContainsFunc(t.touches, func(id string) bool { return ahead[id] })
		if !behind && !slices.Contains(held, t.seq) && (seq == 0 || t.tried < tried) {
			seq, tried = t.seq, t.tried
		}
		for _, id := range t.touches {
			ahead[id] = true
		}
	}
	return seq
}

// pickLearn is the number of the line of the cleanup that goes while tools wait, 0 when there is none.
func pickLearn(tools, learn []turnOf, held []int64) int64 {
	if slices.ContainsFunc(tools, func(t turnOf) bool { return !t.known }) {
		return 0
	}
	blocked := slices.Clone(tools)
	for _, l := range learn {
		if slices.ContainsFunc(blocked, l.overlaps) {
			blocked = append(blocked, l) // 뒤의 정리가 이것을 앞지르면 먼저 쓴 글이 나중 글을 덮는다
		} else if !slices.Contains(held, l.seq) {
			return l.seq
		}
	}
	return 0
}

// Trying records, before the waiting line seq is sent, that a send of it begins: from then on the line is Unsure, whatever
// becomes of this process.
func (w *WaitingList) Trying(seq int64) error {
	return changed(w.db.Exec(`UPDATE writes SET tried_at=?, unsure=1 WHERE seq=? AND state=?`, w.now(), seq, StateWaiting))
}

// MarkSent records that the server took the waiting line seq: it stays until the replica is at through. answer is kept
// for whoever asked for the write; nil when the caller is that one. notes, what the write could not do as asked, become
// notices of the kinds of memory.LateNote.
func (w *WaitingList) MarkSent(seq int64, through memory.Position, answer json.RawMessage, notes ...memory.LateNote) error {
	return w.write(func(tx *sql.Tx) error {
		if err := changed(tx.Exec(`UPDATE writes SET state=?, epoch=?, through=?, answer=?, why=NULL, failing_since=NULL
			WHERE seq=? AND state=?`, StateSent, through.Epoch, through.Seq, text(string(answer)), seq, StateWaiting)); err != nil {
			return err
		}
		for _, n := range notes {
			if err := w.notice(tx, n.Kind, noticeOf{Memory: n.Memory}); err != nil {
				return err
			}
		}
		return setMeta(tx, metaTaken, strconv.FormatInt(w.now(), 10))
	})
}

// TakenAt is when the server last took a line (MarkSent), 0 when it never did.
func (w *WaitingList) TakenAt() (int64, error) { return w.time(metaTaken) }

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
		_, err = tx.Exec(`UPDATE writes SET state=?, request=NULL, seen=NULL, mine=NULL, splits=NULL,
			undoes=NULL, touches=NULL, why=NULL, answer=NULL, ended_at=? WHERE seq=?`, StateDone, q.EndedAt, q.Seq)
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
		var ops []string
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
			ops = append(ops, q.Op)
		}
		// 사본이 쓰기를 지녔으니 그 원장 줄에 남긴 갈라짐이 있다. 서버의 답을 잃고 「이미 적었다」를 받은 쓰기도 이 길이다. 줄을 끝내는
		// 트랜잭션에서 적어, 한 줄의 갈라짐은 한 번만 앞당긴다.
		if err := w.keepEarly(tx, ops); err != nil {
			return err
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

// Tried records a send of the waiting line seq that did not end it. failing says that the server fails at this line and
// not at others: FailingSince then keeps when that began, and is cleared otherwise.
func (w *WaitingList) Tried(seq int64, why string, failing bool) error {
	return changed(w.db.Exec(triedSQL, w.now(), why, failing, w.now(), seq, StateWaiting))
}

const triedSQL = `UPDATE writes SET tries=ifnull(tries,0)+1, tried_at=?, why=?,
	failing_since=CASE WHEN ? THEN ifnull(failing_since, ?) END WHERE seq=? AND state=?`

// faulted is Tried of a line that the server itself failed at, which it keeps too (resting). unsure says whether the server may
// have the write (Queued.Unsure).
func (w *WaitingList) faulted(seq int64, why string, failing, unsure bool) error {
	return w.write(func(tx *sql.Tx) error {
		now := w.now()
		if err := changed(tx.Exec(triedSQL, now, why, failing, now, seq, StateWaiting)); err != nil {
			return err
		}
		if !unsure {
			if _, err := tx.Exec(`UPDATE writes SET unsure=NULL WHERE seq=?`, seq); err != nil {
				return err
			}
		}
		faults, err := readFaults(tx)
		if err != nil {
			return err
		}
		maps.DeleteFunc(faults, func(_, at int64) bool { return at <= now-faultsFor().Milliseconds() })
		faults[seq] = now
		b, err := json.Marshal(faults)
		if err != nil {
			return err
		}
		return setMeta(tx, metaFaults, string(b))
	})
}

// faultsFor is the longest time resting is asked about.
func faultsFor() time.Duration { return max(awayFor, resendAfter()) }

// readFaults reads metaFaults. 같은 줄이 다른 까닭으로 다시 실패하면 마지막으로 해 본 때가 달라져, 지우지 않아도 맞지 않게 된다.
func readFaults(q querier) (map[int64]int64, error) {
	out := map[int64]int64{}
	var v string
	err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, metaFaults).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err == nil && json.Unmarshal([]byte(v), &out) != nil {
		out = map[int64]int64{} // 못 읽으면 한 번 더 보낼 뿐이다
	}
	return out, err
}

// justFaulted says whether the last send of q ended with the server itself failing at it, a moment ago.
func (w *WaitingList) justFaulted(q Queued) bool {
	faults, err := readFaults(w.db)
	at, ok := faults[q.Seq]
	return err == nil && ok && at == q.TriedAt
}

// NotDone records that the server answered a send of the waiting line q and did not write it, for why, and that q stays. q is
// as it was before that send (Trying): the answer says nothing of an earlier send that got none. failing is as in Tried.
func (w *WaitingList) NotDone(q Queued, why string, failing bool) error {
	return changed(w.db.Exec(`UPDATE writes SET tries=ifnull(tries,0)+1, tried_at=?, why=?, failing_since=CASE WHEN ? THEN ifnull(failing_since, ?) END,
		unsure=CASE WHEN ? THEN 1 END WHERE seq=? AND state=?`, w.now(), why, failing, w.now(), q.Unsure, q.Seq, StateWaiting))
}

// failsAlone says of the waiting line seq that the server took another line after its last send: FailingSince keeps when that
// was, or an earlier time it has.
func (w *WaitingList) failsAlone(seq int64) error {
	return changed(w.db.Exec(`UPDATE writes SET failing_since=ifnull(failing_since, tried_at) WHERE seq=? AND state=?`, seq, StateWaiting))
}

// Refuse keeps the waiting line seq as turned down by the server, for why. A later waiting line that deals with the
// memory or the change the refused one would have made is refused with it, and so on with what that one would have
// made; the numbers of those are given. No line's Seen or Mine changes: a later line goes as its writer saw things. Every
// line that is refused becomes a notice (NoticeRefused).
func (w *WaitingList) Refuse(seq int64, why string) ([]int64, error) {
	return w.turnDown(seq, why, true)
}

// Drop is Refuse of a write whose caller is told at once, so that the line itself is deleted. What would be made by it
// never is: Retry does not bring back the lines refused with it. A line that another process has had refused meanwhile is
// deleted too, with its notice.
func (w *WaitingList) Drop(seq int64, why string) ([]int64, error) {
	return w.turnDown(seq, why, false)
}

// Withdraw is Drop of a waiting line that the server cannot have. It is false, and the line stays, when the line is Unsure or
// no longer waits: another process may be sending it.
func (w *WaitingList) Withdraw(seq int64, why string) (bool, error) {
	_, err := w.turnDown(seq, why, false, func(q Queued) bool { return q.State == StateWaiting && !q.Unsure })
	if errors.Is(err, ErrNotWaiting) {
		return false, nil
	}
	return err == nil, err
}

// turnDown does Refuse (keep) and Drop, only when the line is as every one of only says.
func (w *WaitingList) turnDown(seq int64, why string, keep bool, only ...func(Queued) bool) (also []int64, err error) {
	err = w.write(func(tx *sql.Tx) error {
		q, ok, err := first(lines(tx, `WHERE seq=?`, seq))
		if err != nil {
			return err
		}
		ok = ok && !slices.ContainsFunc(only, func(is func(Queued) bool) bool { return !is(q) })
		if !ok || q.State != StateWaiting && (keep || q.State != StateRefused) {
			return ErrNotWaiting
		}
		if keep {
			err = w.refuse(tx, q, why)
		} else if _, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, seq); err == nil {
			_, err = tx.Exec(`DELETE FROM notices WHERE kind=? AND json_extract(args,'$.seq')=?`, NoticeRefused, seq)
		}
		if err != nil {
			return err
		}
		if also, err = w.orphan(tx, q, []string{q.Memory, q.Op}, why, !keep); err != nil {
			return err
		}
		_, err = bump(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return also, nil
}

func (w *WaitingList) refuse(tx *sql.Tx, q Queued, why string) error {
	_, err := tx.Exec(`UPDATE writes SET state=?, why=?, ended_at=?, turn=turn+1 WHERE seq=?`, StateRefused, why, w.now(), q.Seq)
	if err != nil {
		return err
	}
	return w.notice(tx, NoticeRefused, noticeOf{Seq: q.Seq, Memory: cmp.Or(q.Subject, q.Memory)})
}

// orphan refuses the waiting lines written after q that deal with made, what q would have made, and those that deal
// with what these would have made; it gives their numbers. lost says that q is gone and will never be made, so that
// none of them, refused before or now, is to be sent again.
func (w *WaitingList) orphan(tx *sql.Tx, q Queued, made []string, why string, lost bool) (refused []int64, err error) {
	later, err := lines(tx, `WHERE device=? AND state IN (?,?) AND seq>? ORDER BY seq`, q.Device, StateWaiting, StateRefused, q.Seq)
	if err != nil {
		return nil, err
	}
	for _, l := range later {
		// 정리의 묶음은 항목마다 따로 적용된다. 한 항목이 다루는 기억이 없다고 나머지까지 거절하지 않는다.
		if l.Kind == KindLearn || !dealsWith(l, made) {
			continue
		}
		made = append(made, l.Memory, l.Op)
		if l.State == StateWaiting {
			if err := w.refuse(tx, l, why); err != nil {
				return nil, err
			}
			refused = append(refused, l.Seq)
		}
		if lost {
			if _, err := tx.Exec(`UPDATE writes SET lost=1 WHERE seq=?`, l.Seq); err != nil {
				return nil, err
			}
		}
	}
	return refused, nil
}

// dealsWith says whether l can only be done once one of made is there. The revert of a session can be done with what there is
// of the session.
func dealsWith(l Queued, made []string) bool {
	return slices.ContainsFunc(l.Touches, func(id string) bool { return id != "" && slices.Contains(made, id) }) && l.revertedSession() == ""
}

// revertedSession is the session the line reverts as a whole, "" for any other line.
func (q Queued) revertedSession() string {
	var call struct {
		Name string `json:"name"`
		Args struct {
			Session string `json:"session"`
		} `json:"args"`
	}
	if json.Unmarshal(q.Request, &call) != nil || call.Name != "memory_revert" {
		return ""
	}
	return strings.TrimSpace(call.Args.Session)
}

// Retry makes the refused lines of the connection device waiting again, and says how many. A refused line stays
// refused when another line has its key (a waiting, sent or done one, or a later refused one), when what it deals with
// was to be made by a line that stays refused, or when that line is gone.
func (w *WaitingList) Retry(device string) (n int, err error) {
	err = w.write(func(tx *sql.Tx) error {
		if err := w.prune(tx); err != nil {
			return err
		}
		refused, err := lines(tx, `WHERE device=? AND state=? ORDER BY seq`, device, StateRefused)
		if err != nil {
			return err
		}
		var stays []string // 거절된 채인 줄이 만들 것
		for _, q := range refused {
			// 같은 키로 다시 온 저장이 있으면 그 줄이 그 저장이다.
			var blocked bool
			if err := tx.QueryRow(`SELECT lost IS NOT NULL OR EXISTS (SELECT 1 FROM writes o WHERE o.device=r.device
				AND o.key_hash=r.key_hash AND (o.state<>r.state OR o.seq>r.seq)) FROM writes r WHERE seq=?`, q.Seq).Scan(&blocked); err != nil {
				return err
			}
			if blocked || dealsWith(q, stays) {
				stays = append(stays, q.Memory, q.Op)
				continue
			}
			if _, err := tx.Exec(`UPDATE writes SET state=?, why=NULL, tries=NULL, tried_at=NULL, failing_since=NULL, answer=NULL,
				ended_at=NULL, turn=turn+1 WHERE seq=?`, StateWaiting, q.Seq); err != nil {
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

// Replayed records what running the waiting line seq again gave: Mine, Undoes, further Touches and, when given, Answer and
// Subject. It is ErrTurned, with nothing written, when the line was refused, sent again or stripped since it was read.
// Its Seen only grows, by the memories it did not have: by Replay.Own, and by Replay.Seen only while the replica is where it was
// when the line was written, as after that what the device has now is not what the writer saw.
func (w *WaitingList) Replayed(seq int64, r Replay) error {
	return w.replayed([]replayOf{{seq, r}})
}

// replayOf is what running the line seq again gave.
type replayOf struct {
	seq int64
	Replay
}

// replayed is Replayed of many lines in one transaction. Those that can be written are, whatever the error says of others.
func (w *WaitingList) replayed(all []replayOf) (left error) {
	if len(all) == 0 {
		return nil
	}
	err := w.write(func(tx *sql.Tx) error {
		left = nil
		for _, r := range all {
			q, ok, err := first(lines(tx, `WHERE seq=? AND state=?`, r.seq, StateWaiting))
			if err != nil {
				return err
			}
			if !ok {
				left = ErrNotWaiting
				continue
			}
			if r.Turn != q.Turn {
				left = ErrTurned
				continue
			}
			if q, err = q.replayed(r.Replay); err != nil {
				return err
			}
			if _, err = tx.Exec(`UPDATE writes SET seen=?, mine=?, undoes=?, touches=?, answer=?, subject=? WHERE seq=?`,
				column(q.Seen), column(q.Mine), column(q.Undoes), column(q.Touches), text(string(q.Answer)), text(q.Subject), r.seq); err != nil {
				return err
			}
		}
		return nil
	})
	return cmp.Or(err, left)
}

// replayed is the line q with what r gave, as the list gives it after Replayed.
func (q Queued) replayed(r Replay) (Queued, error) {
	switch {
	case r.Subject != "":
		q.Subject = r.Subject
	case len(r.Mine) > 0 && q.Memory != "":
		// 합친 기억이 없어졌으면 이 줄의 기억은 만드는 것이다. 옛 기억이 남으면 그 기억을 지울 때 새 저장이 함께 사라진다.
		q.Subject = q.Memory
	}
	more := map[string]memory.Basis{}
	if r.At == q.At {
		maps.Copy(more, r.Seen)
	}
	maps.Copy(more, r.Own)
	seen := maps.Clone(q.Seen)
	for id, basis := range more {
		if _, has := seen[id]; has {
			continue
		}
		if seen == nil {
			seen = map[string]memory.Basis{}
		}
		seen[id] = basis
	}
	touches := slices.Clone(q.Touches)
	for _, id := range r.Touches {
		if !slices.Contains(touches, id) {
			touches = append(touches, id)
		}
	}
	if r.Answer != nil {
		q.Answer = r.Answer
	}
	// 빈 묶음이 없음이 되는 것까지 목록에서 읽은 것과 같게 한다.
	q.Seen, q.Mine, q.Undoes, q.Touches = nil, nil, nil, nil
	return q, errors.Join(parse(column(seen), &q.Seen), parse(column(r.Mine), &q.Mine), parse(column(r.Undoes), &q.Undoes), parse(column(touches), &q.Touches))
}

// after are the lines of the connection device that were added after lines, all there were at rev, with Rev of the list that has
// them. There are none, and rev stays, when none was added or something else changed too.
func (w *WaitingList) after(device string, lines []Queued, rev int64) (more []Queued, now int64, err error) {
	now, err = w.Rev() // 줄보다 먼저 읽는다: 그사이 더 들어온 줄은 다음에 또 본다
	if err != nil || now == rev {
		return nil, rev, err
	}
	all, err := w.List(device, StateWaiting, StateSent)
	if err != nil || len(all) <= len(lines) {
		return nil, rev, err
	}
	for i, q := range lines {
		if all[i].Seq != q.Seq || all[i].Turn != q.Turn {
			return nil, rev, nil
		}
	}
	return all[len(lines):], now, nil
}

// keyHash is what the list keeps of an idempotency key.
func keyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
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
	line, ok, err := w.keyed(q, device, hash)
	if err != nil || !ok {
		return Queued{}, false, err
	}
	if line.ArgsHash != argsHash {
		return Queued{}, false, memory.ErrIdempotencyConflict
	}
	return line, true, nil
}

// keyed is the line of a key's hash that the server has or may have.
func (w *WaitingList) keyed(q querier, device, hash string) (Queued, bool, error) {
	return first(lines(q, `WHERE device=? AND key_hash=? AND state<>? AND (state<>? OR ended_at>?) ORDER BY seq DESC LIMIT 1`,
		device, hash, StateRefused, StateDone, w.Now().Add(-keyedFor).UnixMilli()))
}

// stripBusy is err, and ErrStripBusy for a list that another process holds.
func stripBusy(err error) error {
	if sqlitedb.IsBusy(err) {
		return ErrStripBusy
	}
	return err
}

// Strip takes the text of the memories ids, which were deleted for good, out of every line of every connection, all in one go. What is
// left in the bytes of the file is for compactLeft, and until then metaLeft names the ids. The caller holds ahead.lock.
//
// A line of a tool whose Subject or Memory is such a memory goes (one the server took is ended as Finish does). Any other loses what it
// has of the memory: its Seen and Mine, and the links and replacements in its request that name it. Of a line of the cleanup the items
// that make it go, and the items that name it, but for a supersede, whose words are the new memory's. The answer and why of a line that
// names it are emptied, a done one is ended, and notices that name it are deleted.
//
// The names of the places that only that memory held (placeKey) are taken out of every line too; had are what the caller knows the
// memories held, beside what the lines say of them.
//
// gone are the numbers of the lines that went before they were sent, and refused those of the waiting lines refused with them, for
// ErrMakerGone: what they deal with was to be made by one that went. With tell a notice says how many they are (NoticeDropped). hit says
// that a line or a notice was changed; unless it was, or always is set, compactLeft has nothing to do. ErrStripBusy says that another
// process holds the list and nothing was done.
func (w *WaitingList) Strip(ids []string, had map[string]memory.Content, always, tell bool) (gone, refused []int64, hit bool, err error) {
	salt, err := w.salt()
	if err != nil {
		return nil, nil, false, err
	}
	err = w.write(func(tx *sql.Tx) error {
		gone, refused, hit = nil, nil, false
		for _, id := range ids {
			var was []memory.Content
			if c, ok := had[id]; ok {
				was = append(was, c)
			}
			went, with, some, err := w.stripTx(tx, salt, id, was)
			if err != nil {
				return err
			}
			gone, refused, hit = append(gone, went...), append(refused, with...), hit || some
		}
		if dropped := len(gone) + len(refused); tell && dropped > 0 {
			if err := w.addNotice(tx, NoticeDropped, fmt.Appendf(nil, `{"count":%d}`, dropped)); err != nil {
				return err
			}
		}
		if !hit && !always {
			return nil
		}
		left, err := leftIDs(tx)
		if err != nil {
			return err
		}
		return setLeft(tx, append(left, ids...))
	})
	if err != nil {
		return nil, nil, false, stripBusy(err)
	}
	return gone, refused, hit, nil
}

// compactLeft rewrites the file, so that no bytes are left of what Strip took out, now or before. The caller holds ahead.lock, as
// that of Strip does.
func (w *WaitingList) compactLeft() error {
	if err := w.compact(); err != nil {
		return stripBusy(err)
	}
	return stripBusy(w.SetMeta(metaLeft, ""))
}

// leftIDs are the memories whose text Strip took out of the lines and that compactLeft has not dealt with.
func leftIDs(q querier) (ids []string, err error) {
	var v string
	err = q.QueryRow(`SELECT value FROM meta WHERE key=?`, metaLeft).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return ids, json.Unmarshal([]byte(v), &ids)
}

// setLeft has leftIDs give ids.
func setLeft(q querier, ids []string) error {
	if len(ids) == 0 {
		return setMeta(q, metaLeft, "")
	}
	slices.Sort(ids)
	b, err := json.Marshal(slices.Compact(ids))
	if err != nil {
		return err
	}
	return setMeta(q, metaLeft, string(b))
}

// goneIDs are the memories that the server said it deleted for good while this device may still have them, each with the epoch the
// server was in. Forgetting one again does not ask the server, which does not know it any more.
func goneIDs(q querier) (map[string]string, error) {
	gone := map[string]string{}
	var v string
	err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, metaGone).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return gone, nil
	} else if err != nil {
		return nil, err
	}
	return gone, json.Unmarshal([]byte(v), &gone)
}

// markGone adds ids to goneIDs. Without ids it only finds out whether the list can be written to.
func (w *WaitingList) markGone(epoch string, ids []string) error {
	return w.changeGone(func(gone map[string]string) {
		for _, id := range ids {
			gone[id] = epoch
		}
	})
}

// dropGone takes ids off goneIDs: this device does not have them any more.
func (w *WaitingList) dropGone(ids []string) error {
	return w.changeGone(func(gone map[string]string) {
		for _, id := range ids {
			delete(gone, id)
		}
	})
}

func (w *WaitingList) changeGone(change func(map[string]string)) error {
	return stripBusy(w.write(func(tx *sql.Tx) error {
		gone, err := goneIDs(tx)
		if err != nil {
			return err
		}
		if change(gone); len(gone) == 0 {
			return setMeta(tx, metaGone, "")
		}
		b, err := json.Marshal(gone)
		if err != nil {
			return err
		}
		return setMeta(tx, metaGone, string(b))
	}))
}

// erasingIDs are leftIDs and goneIDs together.
func erasingIDs(q querier) ([]string, error) {
	ids, err := leftIDs(q)
	if err != nil {
		return nil, err
	}
	gone, err := goneIDs(q)
	if err != nil {
		return nil, err
	}
	ids = slices.AppendSeq(ids, maps.Keys(gone))
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// erasures is a number that grows when memories are deleted for good. Whoever reads texts of memories to keep them in the list reads it
// first, and throws them away when it has grown by then (erasedSince): one of the memories may have been deleted meanwhile.
func (w *WaitingList) erasures() (int64, error) { return numbers(w.db, metaErased) }

// erasedSince is errErased when erasures is not asOf any more.
func erasedSince(q querier, asOf int64) error { return changedSince(q, asOf, metaErased) }

// stops is a number that grows with erasures, and when giveUp is called. Whoever makes the file seen ahead reads it first, and throws the
// file away when it has grown by then (stoppedSince).
//
// 줄을 적는 쪽은 이것을 보지 않는다: 지우려는 쪽이 멈춘 프로세스를 기다리며 거듭 올리는 동안 상관없는 저장까지 거절하게 된다.
func (w *WaitingList) stops() (int64, error) { return numbers(w.db, metaErased, metaStop) }

// stoppedSince is errErased when stops is not asOf any more.
func stoppedSince(q querier, asOf int64) error { return changedSince(q, asOf, metaErased, metaStop) }

// numbers is the sum of the numbers under keys, each of which only grows.
func numbers(q querier, keys ...string) (sum int64, err error) {
	for _, key := range keys {
		var n int64
		if err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		sum += n
	}
	return sum, nil
}

func changedSince(q querier, asOf int64, keys ...string) error {
	now, err := numbers(q, keys...)
	if err == nil && now != asOf {
		err = errErased
	}
	return err
}

// giveUp has stops grow: whoever makes the file seen ahead stops, to let go of ahead.lock.
func (w *WaitingList) giveUp() error { return raise(w.db, metaStop) }

func raise(q querier, key string) error {
	_, err := q.Exec(`INSERT INTO meta (key, value) VALUES (?, 1) ON CONFLICT(key) DO UPDATE SET value=value+1`, key)
	return err
}

// stripTx is Strip of one memory, without compactLeft and the notice.
func (w *WaitingList) stripTx(tx *sql.Tx, salt, id string, had []memory.Content) (gone, refused []int64, hit bool, err error) {
	all, err := lines(tx, ``)
	if err != nil {
		return nil, nil, false, err
	}
	places := placesOnlyOf(salt, id, all, had)
	var unsent []Queued // 없앤, 아직 보내지 않은 줄
	for _, q := range all {
		_, seen := q.Seen[id]
		_, mine := q.Mine[id]
		held := len(q.Request) > 0 || q.Seen != nil || q.Mine != nil || len(q.Answer) > 0 || q.Why != ""
		named := q.Subject == id || q.Memory == id || seen || mine || slices.Contains(q.Touches, id) ||
			bytes.Contains(q.Request, []byte(id)) || bytes.Contains(q.Answer, []byte(id)) || strings.Contains(q.Why, id)
		if !held || !named {
			continue
		}
		hit = true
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
			return nil, nil, false, err
		}
		switch {
		case q.State == StateDone || whole && q.State == StateSent:
			// 끝난 줄은 바로 끝낸다. 글이 키와 함께 30일 남지 않는다.
			err = w.end(tx, q, nil)
		case whole:
			if q.State == StateWaiting || q.State == StateRefused {
				unsent, gone = append(unsent, q), append(gone, q.Seq)
			}
			_, err = tx.Exec(`DELETE FROM writes WHERE seq=?`, q.Seq)
		default:
			delete(q.Seen, id)
			delete(q.Mine, id)
			// 답과 까닭은 글을 옮겨 담을 수 있는 자유 글이라 통째로 지운다.
			_, err = tx.Exec(`UPDATE writes SET request=?, seen=?, mine=?, answer=NULL, why=NULL WHERE seq=?`,
				text(string(request)), column(q.Seen), column(q.Mine), q.Seq)
		}
		if err != nil {
			return nil, nil, false, err
		}
	}
	// 「지운 기억이라 적지 않았다」는 알림은 id만 담고, 사람은 그것으로 버려진 것을 안다.
	res, err := tx.Exec(`DELETE FROM notices WHERE instr(args, ?)>0 AND kind<>?`, id, noticeForgotten)
	if err != nil {
		return nil, nil, false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, nil, false, err
	} else if n > 0 {
		hit = true
	}
	// 그 기억을 모르는 줄도, 돌리고 있는 결과에는 지운 글이 들어 있을 수 있다.
	if _, err := tx.Exec(`UPDATE writes SET turn=turn+1 WHERE state=? AND kind=?`, StateWaiting, KindTool); err != nil {
		return nil, nil, false, err
	}
	// 없앤 줄이 만들려던 것은 생기지 않는다. 지운 기억 자체는 뺀다: 그것을 가리키던 연결은 요청에서 이미 뺐다.
	for _, q := range unsent {
		made := slices.DeleteFunc([]string{q.Memory, q.Op}, func(v string) bool { return v == id })
		with, err := w.orphan(tx, q, made, ErrMakerGone.Error(), true)
		if err != nil {
			return nil, nil, false, err
		}
		refused = append(refused, with...)
	}
	if err := dropPlaces(tx, places); err != nil {
		return nil, nil, false, err
	}
	if err := raise(tx, metaErased); err != nil {
		return nil, nil, false, err
	}
	_, err = bump(tx)
	return gone, refused, hit, err
}

// placesOnlyOf are the names of the places that the memory id held, by what lines and had say of it, and that no other
// memory of lines held.
func placesOnlyOf(salt, id string, lines []Queued, had []memory.Content) (only []string) {
	of := func(c memory.Content) []string {
		return placesOf(salt, memory.Memory{Kind: c.Kind, Scope: c.Scope, Project: c.Project, Title: c.Title, Topic: c.Topic}, true).keys
	}
	var theirs []string
	mine := slices.Clone(had)
	for _, q := range lines {
		for other, basis := range q.Seen {
			if other == id {
				mine = append(mine, basis.Content)
			} else {
				theirs = append(theirs, of(basis.Content)...)
			}
		}
		for other, c := range q.Mine {
			if other == id {
				mine = append(mine, c)
			} else {
				theirs = append(theirs, of(c)...)
			}
		}
	}
	for _, c := range mine {
		for _, key := range of(c) {
			if !slices.Contains(theirs, key) && !slices.Contains(only, key) {
				only = append(only, key)
			}
		}
	}
	return only
}

func dropPlaces(tx *sql.Tx, places []string) error {
	if len(places) == 0 {
		return nil
	}
	all, err := lines(tx, `WHERE touches IS NOT NULL`)
	if err != nil {
		return err
	}
	for _, q := range all {
		kept := slices.DeleteFunc(slices.Clone(q.Touches), func(p string) bool { return slices.Contains(places, p) })
		if len(kept) == len(q.Touches) {
			continue
		}
		if _, err := tx.Exec(`UPDATE writes SET touches=? WHERE seq=?`, column(kept), q.Seq); err != nil {
			return err
		}
	}
	return nil
}

// salt is the value of metaSalt, made at the first call.
func (w *WaitingList) salt() (string, error) {
	salt, err := w.Meta(metaSalt)
	if err != nil || salt != "" {
		return salt, err
	}
	// 동시에 만들어도 먼저 적은 것이 남고 모두 그것을 읽는다.
	if _, err := w.db.Exec(`INSERT INTO meta (key, value) VALUES (?, lower(hex(randomblob(16)))) ON CONFLICT(key) DO NOTHING`, metaSalt); err != nil {
		return "", err
	}
	return w.Meta(metaSalt)
}

// settledCount is Count taken in a write transaction: after every Add under way has ended.
func (w *WaitingList) settledCount(device string) (c Counts, err error) {
	err = w.write(func(tx *sql.Tx) error {
		return tx.QueryRow(countSQL, StateWaiting, StateRefused, device).Scan(&c.Waiting, &c.Refused, &c.Oldest)
	})
	return c, err
}

// empty deletes every line and notice, and what is kept of the server. The numbers of the lines go on. When another process reads the
// file, so that the bytes stay, leftIDs goes on naming the memories whose text was to go: the caller deletes the replica and what is seen
// ahead, and what goneIDs named is then left in this file alone.
func (w *WaitingList) empty() error {
	err := w.write(func(tx *sql.Tx) error {
		for _, q := range []string{`DELETE FROM writes`, `DELETE FROM notices`} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		left, err := erasingIDs(tx)
		if err != nil {
			return err
		}
		// 번호는 남긴다. 줄어들면 그만둘 것을 모르고 지나칠 수 있다.
		if _, err := tx.Exec(`DELETE FROM meta WHERE key NOT IN (?,?,?,?)`, revKey, metaSalt, metaErased, metaStop); err != nil {
			return err
		}
		if err := setLeft(tx, left); err != nil {
			return err
		}
		if err := raise(tx, metaErased); err != nil { // 만드는 중이던 미리 본 파일이 지운 폴더에 남지 않는다
			return err
		}
		_, err = bump(tx)
		return err
	})
	if err != nil {
		return err
	}
	if err := w.compactLeft(); err != nil && !errors.Is(err, ErrStripBusy) {
		return err
	}
	return nil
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

func (w *WaitingList) notice(tx *sql.Tx, kind string, args noticeOf) error {
	b, err := json.Marshal(args)
	if err == nil {
		_, err = tx.Exec(`INSERT INTO notices (kind, args, at) VALUES (?,?,?)`, kind, string(b), w.now())
	}
	return err
}

// AddNotice keeps something to tell the person at the start of a session.
func (w *WaitingList) AddNotice(kind string, args json.RawMessage) error {
	return w.addNotice(w.db, kind, args)
}

func (w *WaitingList) addNotice(q querier, kind string, args json.RawMessage) error {
	_, err := q.Exec(`INSERT INTO notices (kind, args, at) VALUES (?,?,?)`, kind, text(string(args)), w.now())
	return err
}

// Untold gives what has not been told, oldest first. It marks nothing (MarkTold).
func (w *WaitingList) Untold() (out []Notice, err error) {
	rows, err := w.db.Query(`SELECT id, kind, args, at FROM notices WHERE told_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n Notice
		var args sql.NullString
		if err := rows.Scan(&n.ID, &n.Kind, &args, &n.At); err != nil {
			return nil, err
		}
		if args.Valid {
			n.Args = json.RawMessage(args.String)
		}
		out = append(out, n)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// MarkTold marks the notices ids told.
func (w *WaitingList) MarkTold(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	return w.write(func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.Exec(`UPDATE notices SET told_at=? WHERE id=? AND told_at IS NULL`, w.now(), id); err != nil {
				return err
			}
		}
		return nil
	})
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
func (w *WaitingList) SetMeta(key, value string) error { return setMeta(w.db, key, value) }

func setMeta(q querier, key, value string) error {
	var err error
	if value == "" {
		_, err = q.Exec(`DELETE FROM meta WHERE key=?`, key)
	} else {
		_, err = q.Exec(`INSERT INTO meta (key, value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	}
	return err
}

// Count counts the lines of the connection device that are not on the server.
func (w *WaitingList) Count(device string) (c Counts, err error) {
	err = w.db.QueryRow(countSQL, StateWaiting, StateRefused, device).Scan(&c.Waiting, &c.Refused, &c.Oldest)
	return c, err
}

const countSQL = `SELECT count(*) FILTER (WHERE state=?1), count(*) FILTER (WHERE state=?2),
	ifnull(min(made_at) FILTER (WHERE state=?1),0) FROM writes WHERE device=?3`

// has says whether the connection device has a line in one of states.
func (w *WaitingList) has(device string, states ...string) (some bool, err error) {
	args := []any{device}
	for _, s := range states {
		args = append(args, s)
	}
	err = w.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM writes WHERE device=? AND state IN (?`+strings.Repeat(",?", len(states)-1)+`))`, args...).Scan(&some)
	return some, err
}

// before are the waiting lines that must go before the waiting line q, in their order.
func (w *WaitingList) before(q Queued) ([]Queued, error) {
	lines, err := w.List(q.Device, StateWaiting)
	if err != nil {
		return nil, err
	}
	var tools []turnOf
	for _, l := range lines {
		if l.Kind == KindTool {
			tools = append(tools, turnOf{seq: l.Seq, touches: l.Touches})
		}
	}
	first := beforeAnd(tools, q.Seq)
	return slices.DeleteFunc(lines, func(l Queued) bool {
		return l.Seq == q.Seq || !slices.ContainsFunc(first, func(t turnOf) bool { return t.seq == l.Seq })
	}), nil
}

// unheld says whether the connection device has writes of a tool that the replica does not hold yet.
func (w *WaitingList) unheld(device string) (some bool, err error) {
	err = w.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM writes WHERE device=? AND kind=? AND state IN (?,?))`,
		device, KindTool, StateWaiting, StateSent).Scan(&some)
	return some, err
}

// time is the time (Unix ms) kept under key, 0 when there is none.
func (w *WaitingList) time(key string) (int64, error) {
	v, err := w.Meta(key)
	if err != nil || v == "" {
		return 0, err
	}
	at, _ := strconv.ParseInt(v, 10, 64)
	return at, nil
}

// setTime keeps now under key.
func (w *WaitingList) setTime(key string) error {
	return w.SetMeta(key, strconv.FormatInt(w.now(), 10))
}

// Prune deletes what is too old: refused lines, the answers and text of done ones, keys and told notices. Add and Retry do it too.
func (w *WaitingList) Prune() error { return w.write(w.prune) }

func (w *WaitingList) prune(tx *sql.Tx) error {
	ago := func(d time.Duration) int64 { return w.Now().Add(-d).UnixMilli() }
	if _, err := tx.Exec(`DELETE FROM writes WHERE state=? AND ended_at<=? OR state=? AND ended_at<=?`,
		StateRefused, ago(refusedFor), StateDone, ago(keyedFor)); err != nil {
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
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// lines reads the rows of writes that tail picks.
func lines(q querier, tail string, args ...any) ([]Queued, error) {
	rows, err := q.Query(`SELECT subject, turn, seq, op, memory, device, kind, request, person, made_at, at_epoch, at_seq, seen, mine, splits, undoes,
		touches, key_hash, args_hash, state, epoch, through, tries, tried_at, failing_since, why, answer, ended_at,
		lost IS NOT NULL, unsure IS NOT NULL FROM writes `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Queued
	for rows.Next() {
		var l Queued
		var subject, mem, request, atEpoch, seen, mine, splits, undoes, touches, keyHashed, argsHash, epoch, why, answer sql.NullString
		var madeAt, atSeq, through, tries, triedAt, failing, ended sql.NullInt64
		var person sql.NullBool
		if err := rows.Scan(&subject, &l.Turn, &l.Seq, &l.Op, &mem, &l.Device, &l.Kind, &request, &person, &madeAt, &atEpoch, &atSeq, &seen, &mine,
			&splits, &undoes, &touches, &keyHashed, &argsHash, &l.State, &epoch, &through, &tries, &triedAt, &failing, &why, &answer,
			&ended, &l.Lost, &l.Unsure); err != nil {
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
		if err := errors.Join(parse(seen, &l.Seen), parse(mine, &l.Mine),
			parse(splits, &l.Splits), parse(undoes, &l.Undoes), parse(touches, &l.Touches)); err != nil {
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
func column[T []string | map[string]memory.Basis | map[string]memory.Content](v T) sql.NullString {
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

// Unsent is one write that the server does not have, as a person is told about it.
type Unsent struct {
	Number int64  `json:"number"`
	At     int64  `json:"at"`     // when it was written (Unix ms)
	Action string `json:"action"` // save, edit, remove, restore, pin, unpin, reviewed, link, revert or learn
	Memory string `json:"memory,omitempty"`
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
	// Refused says that the server turned it down, for Why; otherwise it waits to be sent.
	Refused bool   `json:"refused"`
	Why     string `json:"why,omitempty"`
	// Items are what a report of the cleanup holds (Action learn). Title is then the first one that an item has.
	Items []UnsentItem `json:"items,omitempty"`
}

// UnsentItem is one item of a report of the cleanup, as a person is told about it. Memory is the memory it is for, or the one
// it makes, and Title the title it gives it, else the one this device reads.
type UnsentItem struct {
	Kind   string `json:"kind"` // memory.LearnKinds
	Memory string `json:"memory,omitempty"`
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
}

// UnsentWrites are the writes of this connection that wait or were turned down, in the order they were written.
func (d Dir) UnsentWrites() ([]Unsent, error) {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return nil, err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	lines, err := w.List(a.Device, StateWaiting, StateRefused)
	if err != nil {
		return nil, err
	}
	st, info, err := d.OpenView()
	if err == nil {
		defer st.Close()
		if info.State != memory.SchemaOK {
			st = nil
		}
	} else {
		st = nil // 제목을 읽을 곳이 없다: 줄에 있는 것만 보인다
	}
	titleOf := func(id string) string {
		if st != nil && id != "" {
			if m, err := st.Get(id); err == nil {
				return m.Title
			}
		}
		return ""
	}
	var out []Unsent
	for _, q := range lines {
		title, body := textOf(q)
		u := Unsent{Number: q.Seq, At: q.MadeAt, Action: actionOf(q), Memory: cmp.Or(q.Subject, q.Memory), Title: title, Body: body,
			Refused: q.State == StateRefused, Why: q.Why}
		if u.Title == "" {
			u.Title = q.Seen[u.Memory].Content.Title
		}
		if u.Title == "" {
			u.Title = titleOf(u.Memory)
		}
		if q.Kind == KindLearn {
			items, _ := itemsOf(q) // 못 읽는 줄도 줄로는 보인다
			for _, one := range items {
				of := UnsentItem{Kind: one.Item.Kind, Memory: cmp.Or(one.Memory, one.Item.MemoryID), Title: one.Item.Title, Body: one.Item.Body}
				of.Title = cmp.Or(of.Title, titleOf(of.Memory))
				u.Title, u.Items = cmp.Or(u.Title, of.Title), append(u.Items, of)
			}
		}
		out = append(out, u)
	}
	return out, nil
}

// actionOf is the Unsent.Action of a line.
func actionOf(q Queued) string {
	if q.Kind == KindLearn {
		return "learn"
	}
	var call struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(q.Request, &call)
	switch call.Name {
	case "memory_save":
		return "save"
	case "memory_revert":
		return "revert"
	}
	switch action := updateOf(q).Action; action {
	case "":
		return "edit"
	default:
		return action
	}
}

// RetryRefused has the refused writes of this connection wait to be sent again. retried are those that do, stays those the
// server cannot be asked about again.
func (d Dir) RetryRefused() (retried, stays []Unsent, err error) {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return nil, nil, err
	}
	before, err := d.UnsentWrites()
	if err != nil {
		return nil, nil, err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return nil, nil, err
	}
	defer w.Close()
	if _, err := w.Retry(a.Device); err != nil {
		return nil, nil, err
	}
	now, err := w.List(a.Device, StateRefused)
	if err != nil {
		return nil, nil, err
	}
	refused := map[int64]bool{}
	for _, q := range now {
		refused[q.Seq] = true
	}
	for _, u := range before {
		switch {
		case !u.Refused:
		case refused[u.Number]:
			stays = append(stays, u)
		default:
			retried = append(retried, u)
		}
	}
	return retried, stays, nil
}

// Reach is how the writes of this connection stand with the server.
type Reach struct {
	// Away says that the server was last found out of reach, LastReached when it last answered (Unix ms, 0 never).
	Away        bool
	LastReached int64
	Counts      Counts
	// NoWrites says that writes wait and the server gives its memories but does not know how to take writes: it has not been upgraded,
	// or something in front of it answers them. It stays so until the server answers a write.
	NoWrites bool
}

// Reached reads how the writes of this connection stand.
func (d Dir) Reached() (Reach, error) {
	a, ok, err := d.Account()
	if err != nil || !ok {
		return Reach{}, err
	}
	st := d.State()
	out := Reach{LastReached: st.OK}
	if !exists(d.WaitingDB()) {
		return out, nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return out, err
	}
	defer w.Close()
	away, err := w.time(MetaAway)
	if err != nil {
		return out, err
	}
	out.Away = away != 0
	for _, key := range []string{metaReached, metaTaken} {
		at, err := w.time(key)
		if err != nil {
			return out, err
		}
		out.LastReached = max(out.LastReached, at)
	}
	if out.Counts, err = w.Count(a.Device); err != nil {
		return out, err
	}
	refused, err := w.time(metaNoWrites)
	if err != nil {
		return out, err
	}
	out.NoWrites = refused != 0 && out.Counts.Waiting > 0 && st.Error == "" && st.OK > 0 // 받기는 되는데 쓰기의 길만 다른 것이 답한다
	return out, nil
}

// Told is what a session's start says about writes that are not on the server.
type Told struct {
	Refused []Unsent // turned down and not told yet
	// Waiting are the writes made more than the given time ago that still wait, Oldest the time of the first of them.
	Waiting int
	Oldest  int64
	// Dropped is how many writes were thrown away unsent because their memory was deleted for good elsewhere.
	Dropped int
	// Notes are what writes that were sent could not do as asked.
	Notes []memory.LateNote
	// The notices behind what is told here, for MarkTold: of each line of Refused by its Number, of Dropped, and of the
	// Notes by their kind.
	RefusedNotices map[int64]int64
	DroppedNotices []int64
	NoteNotices    map[string][]int64
}

// Tell gives what has not been told. The caller marks what it has said (MarkTold); what there is nothing to say of is
// marked here. Waiting writes are not marked: they are told as long as they wait. It makes no file.
func (d Dir) Tell(older time.Duration) (Told, error) {
	_, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return Told{}, err
	}
	writes, err := d.UnsentWrites()
	if err != nil {
		return Told{}, err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return Told{}, err
	}
	defer w.Close()
	out := Told{RefusedNotices: map[int64]int64{}, NoteNotices: map[string][]int64{}}
	limit := w.Now().Add(-older).UnixMilli()
	refused := map[int64]Unsent{}
	for _, u := range writes {
		if u.Refused {
			refused[u.Number] = u
		} else if u.At <= limit {
			if out.Waiting++; out.Oldest == 0 || u.At < out.Oldest {
				out.Oldest = u.At
			}
		}
	}
	notices, err := w.Untold()
	if err != nil {
		return out, err
	}
	var nothing []int64
	for _, n := range notices {
		var args struct {
			Seq    int64  `json:"seq"`
			Memory string `json:"memory"`
			Count  int    `json:"count"`
		}
		if json.Unmarshal(n.Args, &args) != nil {
			nothing = append(nothing, n.ID)
			continue
		}
		switch n.Kind {
		case NoticeRefused:
			if u, still := refused[args.Seq]; still {
				out.Refused, out.RefusedNotices[u.Number] = append(out.Refused, u), n.ID
			} else {
				nothing = append(nothing, n.ID)
			}
		case NoticeDropped:
			out.Dropped, out.DroppedNotices = out.Dropped+args.Count, append(out.DroppedNotices, n.ID)
		case noticeForgotten:
			out.Dropped, out.DroppedNotices = out.Dropped+1, append(out.DroppedNotices, n.ID)
		default:
			out.Notes = append(out.Notes, memory.LateNote{Kind: n.Kind, Memory: args.Memory})
			out.NoteNotices[n.Kind] = append(out.NoteNotices[n.Kind], n.ID)
		}
	}
	return out, w.MarkTold(nothing)
}

// MarkTold marks the notices ids of Tell told.
func (d Dir) MarkTold(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	return w.MarkTold(ids)
}

// CopyList copies the list of writes into the file to, which only the person can read. false when there is no list.
func (d Dir) CopyList(to string) (bool, error) {
	if !exists(d.WaitingDB()) {
		return false, nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return false, err
	}
	defer w.Close()
	next := to + ".tmp"
	removeDB(next)
	if err := copyDB(w.db, next); err != nil {
		removeDB(next)
		return false, err
	}
	return true, os.Rename(next, to)
}
