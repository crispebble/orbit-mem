package memory

import (
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"modernc.org/sqlite"
)

// 늦은 쓰기: 서버가 끊긴 동안 컴퓨터가 적어 둔 쓰기는 나중에, 때로는 두 번 온다. 쓴 쪽이 미리 정한 id(op)를 쓰기와 같은
// 트랜잭션에 남겨 몇 번 오든 한 번만 적용한다. 쓴 쪽이 본 내용(Seen)이 지금과 다르면, 결과(Mine)를 싣고 온 것은 지금과 합쳐
// 적고(late_write.go) 싣지 않은 것은 아무것도 쓰지 않는다.
//
// op를 적는 곳은 둘이다. 원장의 줄(첫 줄의 id, 다음 줄의 notes.op)과 save_requests의 op 줄이다. 줄을 남기지 않는 쓰기(바뀐 것 없는
// 고침, 이미 된 pin)는 원장에 없고, 서버의 사본에는 save_requests가 없어서 둘 다 본다. 알림(Late.Notes)도 두 곳에 함께 적어, 처음의
// 답을 받지 못하고 다시 보낸 쪽이 어디에서 답을 얻든 같은 알림을 받는다.

// Late is one write made earlier than now, perhaps while the server was away, and perhaps sent more than once
// (Store.Late). A store with one is for that write alone: every way to write a memory then records the write under Op
// and applies it once, however often it comes. The first group of fields is given; the store fills the second when the
// write has ended (Outcome also when it was refused as unseen), and a caller that did not wait for the end must not
// read them.
type Late struct {
	// Op is the id of the write: its first ledger line gets it ("l-" and 12 hex digits). Memory is the id of the memory
	// the write makes, if it makes one (ValidMemoryID); empty is an id of its own.
	Op, Memory string
	// Unapplied says that the caller knows Op to be recorded nowhere in the DB, so that it is not looked for in all the lines.
	// If it is there all the same, the write fails.
	Unapplied bool
	// Recorded is the server's clock, for the ledger, save_requests and the marks: Store.Now is when the write was made.
	// nil is Store.Now.
	Recorded func() time.Time
	// First says that the write runs for the first time, on the copy its writer sees: nothing is compared, and the store
	// fills Seen, Mine and Touched from what the write found and left.
	First bool
	// Named are the memories the call names (mcpserver.Tools.Named), read before a First run.
	Named []string
	// Seen is each memory of the write as its writer saw it. Mine is each as the write left it there, nil when it is not
	// known. With First both are filled by the store.
	Seen map[string]Basis
	Mine map[string]Content
	// Splits are the open marks of split texts the writer was shown at the time.
	Splits []string
	// Undone are the ledger lines the write undid there, filled by the store with First: a session revert undoes these and no
	// others, as the session may have written on since (RevertSession).
	Undone []string
	// Made is when the write was made on the clock of the computer that wrote it (Unix ms), the clock the end dates in Mine
	// come from; 0 says that it is the same as that of Store.Now.
	Made int64

	// Touched are the ids the write is about: the memories named, changed and made, and its ledger lines with the ones
	// they undo.
	Touched []string
	// Outcome is how the write ended: LateApplied, LateAlready, LateSplit, LateDropped or LateUnseen; empty after any
	// other error.
	Outcome string
	// Notes are what the write could not do as asked; with LateAlready, what it could not do when it was applied.
	Notes []LateNote
	// Err is the error of the call before it was made a text (mcpserver.Tools).
	Err error

	applied SaveRequest // LateAlready일 때, 처음 적용된 것
	run     *lateRun    // 이 쓰기의 트랜잭션이 도는 동안만 있다
}

// The outcomes of a late write (Late.Outcome).
const (
	LateApplied = "applied" // written now
	LateAlready = "already" // written before under the same Op: nothing is written now
	LateSplit   = "split"   // written with a text that lost kept beside it
	LateDropped = "dropped" // recorded, with nothing left of it to write
	LateUnseen  = "unseen"  // not written: the memories are not as its writer saw them
)

// LateNote is one thing a late write could not do as asked: Kind is forgotten (the memory was deleted for good, so that part
// was left out), core_full (it was not pinned), kept_removed (the memory stays put away, with a text only its history has) or
// kept_said (a revert left in place a memory it would have taken back, because others gave its text a source of their own),
// and Memory the id of the memory. It never holds the text of one.
type LateNote struct {
	Kind   string `json:"kind"`
	Memory string `json:"memory"`
}

// NoteMade is the notes key of a ledger line of a late write: when the write was made (Unix ms), as the line's own time is
// when it was recorded. NoteOp is the notes key that names the write (Late.Op) on its lines whose id is not the op itself.
// NoteUnmet is the notes key of its first line that holds Late.Notes.
const (
	NoteMade  = "made"
	NoteOp    = "op"
	NoteUnmet = "unmet"
)

// ErrUnseen refuses a late write because the memories are not as its writer saw them: nothing was written, and the same
// write may come again.
var ErrUnseen = errors.New("the memories are not as the writer saw them")

// lateRun은 늦은 쓰기의 트랜잭션 하나가 도는 동안 모은 것이다.
type lateRun struct {
	tx      *sql.Tx
	each    bool             // 되돌리는 줄마다 원장 줄을 남기는 쓰기(세션 되돌리기): op를 id로 쓰는 줄이 없다
	lines   []Change         // 이 쓰기가 남긴 원장 줄
	main    string           // 이 쓰기의 답이 되는 기억
	order   []string         // 건드린 기억
	was     map[string]Basis // 건드린 기억의 쓰기 전 내용
	created []string
	notes   []LateNote
	asked   []askedSplit        // 이 쓰기가 밀리게 둔 글의 표시
	marked  []string            // 그 가운데 끝에 열린 것(tellSplitsTx)
	links   []string            // 잇거나 뗀 연결(links.go)
	dropped bool                // 적을 것이 남지 않았다
	outdone bool                // 이 쓰기의 기억이 고친 때로 견준 자리에서 밀렸다(settleSeatTx)
	undoes  []LedgerEntry       // 되돌리기면 그것이 되돌리는 줄
	bases   map[string]lostBase // 쓴 쪽이 기억마다 그 글을 어디까지 알았는지(late_write.go)
}

func newLateRun(tx *sql.Tx) *lateRun {
	return &lateRun{tx: tx, was: map[string]Basis{}}
}

var opForm = regexp.MustCompile(`^l-[0-9a-f]{12}$`)

// OpLine is the id of a further ledger line of the late write op: of is the line it undoes, or its place among the lines of
// the write (2, 3, ...). The same op and of always give the same id, so two databases that apply one write have the same
// lines.
func OpLine(op, of string) string {
	sum := sha256.Sum256([]byte(op + "|" + of))
	return "l-" + hex.EncodeToString(sum[:])[:12]
}

// MadeAt is when a write was made on the clock of the server (Unix ms): now less the time between made and sent, both on
// the clock of the computer that wrote it, which may be wrong. It is not after now, and not before the last change among
// the memories the writer saw (Basis.At, on the server's clock; 0 is a memory not sent yet): a write is later than what it
// was made on, even when that is after now.
func MadeAt(now, sent, made int64, seen map[string]Basis) int64 {
	at := max(now-max(0, sent-made), 0)
	for _, b := range seen {
		at = max(at, b.At)
	}
	return at
}

// LateAt is when the late write l of connection was made (Unix ms), for the server that is about to apply it: MadeAt of the
// store's clock now, held to what the server knows itself. It is after every change connection has made here to a memory
// of l (its Seen, Mine and Memory): a computer sends its writes to one memory in the order it made them, but the time each
// takes to arrive is counted into its MadeAt, so a slow one would else be later than the one after it, which would lose to
// it. Whatever the computer says it saw, it is after now only by what that takes: when the server's clock went back since
// the change before, or has not moved. sent is when the computer sent l, on the clock of l.Made.
//
// 앞 쓰기를 원장에서 읽고 나서 l을 적기까지는 한 트랜잭션이 아니다. 컴퓨터는 앞의 것에 답을 받은 다음에야 같은 기억의 다음 것을 보낸다.
func (s *Store) LateAt(connection string, sent int64, l *Late) (int64, error) {
	return s.lateAfter(sent, l, l.about(), `connection=?`, connection)
}

// about are the memories of l whose changes by its writer l comes after (LateAt).
func (l *Late) about() []string {
	return slices.Concat([]string{l.Memory}, slices.Collect(maps.Keys(l.Seen)), slices.Collect(maps.Keys(l.Mine)))
}

// LearnAt is LateAt for a report of the cleanup that connection made at made, on material read when this DB was at since. ids are
// the memories its items name or make. It is after the earlier reports of connection, and after what the material held, whoever
// wrote it; not after what connection wrote since.
//
// 보고는 도구의 쓰기 뒤에 나가므로 보고보다 나중에 한 쓰기가 먼저 와 있을 수 있다. 그 뒤로 당기면 묶음의 다른 기억까지 늦은 것이 되어
// 남의 더 새 글을 밀어낸다. 그 쓰기가 고친 기억의 항목은 재료 뒤에 바뀐 것이라 ApplyLearn이 버린다.
func (s *Store) LearnAt(connection string, sent, made int64, since Position, ids []string) (int64, error) {
	now, err := s.Clock()
	if err != nil {
		return 0, err
	}
	if since.Epoch != now.Epoch { // 모르는 자리다: 재료에 무엇이 있었는지 말할 수 없다
		since.Seq = 0
	}
	return s.lateAfter(sent, &Late{Made: made}, ids, `(connection=? AND proposal_kind=? OR id IN (SELECT id FROM changed WHERE kind=? AND seq<=?))`,
		connection, ChangeLearnReport, ChangedLedger, since.Seq)
}

// lateAfter is when l was made, held to after every line of the ledger that cond says and that changed one of ids.
func (s *Store) lateAfter(sent int64, l *Late, ids []string, cond string, args ...any) (int64, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return 0, err
	}
	lines, err := ledgerLinesTx(s.db, cond+` AND EXISTS (SELECT 1 FROM json_each(targets) WHERE value IN (SELECT value FROM json_each(?)))`,
		append(args, string(list))...)
	if err != nil {
		return 0, err
	}
	var last int64
	for _, e := range lines {
		last = max(last, e.madeAt())
	}
	return s.lateAt(sent, l, last), nil
}

// lateAt is when l was made, held to after last.
func (s *Store) lateAt(sent int64, l *Late, last int64) int64 {
	now := s.nowMs()
	return max(min(MadeAt(now, sent, l.Made, l.Seen), now), last+1) // 같은 때면 먼저 온 것이 이기므로 하나 더한다
}

// ValidOp tells whether op has the form of Late.Op.
func ValidOp(op string) bool { return opForm.MatchString(op) }

// Fault is the error of the database or its file that err wraps, without the text err puts around it, nil when there is
// none: err is then a refusal, which the same write gets again. After a fault the write may well succeed.
func Fault(err error) error {
	if e, ok := errors.AsType[*sqlite.Error](err); ok {
		return e
	}
	if e, ok := errors.AsType[*fs.PathError](err); ok {
		return e
	}
	for _, e := range []error{sql.ErrNoRows, sql.ErrTxDone, sql.ErrConnDone, driver.ErrBadConn} {
		if errors.Is(err, e) {
			return e
		}
	}
	return nil
}

var lateWrites sync.Map // *sql.Tx → *Late

// lateOf is Store.late for a function that has no Store: the late write whose transaction tx is, else nil.
func lateOf(tx *sql.Tx) *Late {
	if l, ok := lateWrites.Load(tx); ok {
		return l.(*Late)
	}
	return nil
}

// relinked keeps that the write itself linked or unlinked with link id.
func (l *Late) relinked(id string) {
	if l != nil {
		l.run.links = append(l.run.links, id)
	}
}

// late는 tx가 늦은 쓰기의 트랜잭션이면 그 쓰기다. 아니면 nil이고, nil에 부르는 아래의 함수는 아무것도 하지 않는다. 다른 트랜잭션은
// s.Late가 있어도 여기서 nil을 받는다: op는 그 쓰기의 트랜잭션에서만 쓴다.
func (s *Store) late(tx any) *Late {
	if t, ok := tx.(*sql.Tx); ok && s.Late != nil && s.Late.run != nil && s.Late.run.tx == t {
		return s.Late
	}
	return nil
}

// recordedAt is the time a write made at now is recorded at: that of the server's clock for a late write, else now itself.
func (s *Store) recordedAt(now int64) int64 {
	if s.Late != nil && s.Late.Recorded != nil {
		return s.Late.Recorded().UnixMilli()
	}
	return now
}

// changeTx is inTx for a change of memories a tool asks for. Without a late write (Store.Late) the two are the same. A late
// write is applied once (onceTx), and only when the memories are as its writer saw them: each it names, before fn, and each
// fn in fact touched, after it, the ones it put out of their topic seat too. Else it is refused with ErrUnseen.
func (s *Store) changeTx(fn func(tx *sql.Tx) error, instead ...func(used int64) error) error {
	return s.changeThenTx(fn, func(*sql.Tx) error { return nil }, nil, instead...)
}

// changeThenTx is changeTx with then, what the change does beside what was asked for (besideTx), run in the same transaction
// once fn is written and there is room for it: both are kept or neither is. What then touches of a late write is held to
// what its writer saw as well.
//
// judged writes in the place of fn, of which nothing is left, a late write whose memories are not as its writer saw them
// (writeJudgedTx), that outdates a text said again after the write was made (outdatesSaidSince), or that fn or then refuses:
// one that says what it left (Late.Mine) was accepted where it was made, so a refusal here is only final when judged refuses
// it too. then follows judged as well. It fills anew whatever fn filled. nil, or a write that does not say what it left,
// refuses the first kind with ErrUnseen and leaves the others to fn.
func (s *Store) changeThenTx(fn, then, judged func(tx *sql.Tx) error, instead ...func(used int64) error) error {
	return s.onceCheckedTx(func(tx *sql.Tx, done func() error) error {
		l := s.Late
		if l == nil {
			if err := fn(tx); err != nil {
				return err
			}
			if err := done(); err != nil {
				return err
			}
			return then(tx)
		}
		merges, said := judged != nil && l.Mine != nil && !l.First, false
		if merges {
			same, err := l.sameAsSeen() // 다르면 asSeenTx가 그치니, 원장을 훑어 물을 것이 없다
			if err == nil && same {
				said, err = l.outdatesSaidSince(s.nowMs())
			}
			if err != nil {
				return err
			}
		}
		if !said {
			if same, err := s.asSeenTx(tx, fn, then, done, merges); err != nil || same {
				return err
			}
		}
		if !merges {
			return ErrUnseen
		}
		if err := judged(tx); err != nil {
			return err
		}
		if err := done(); err != nil {
			return err
		}
		asked := len(l.run.lines)
		if err := then(tx); err != nil {
			return err
		}
		// 딸린 일이 밀어낸 기억에도 쓴 쪽이 본 적 없는 글이 있을 수 있다.
		_, err := s.besideTx(tx, func() error { return s.markLinesTx(tx, asked) }, s.markRoom)
		return err
	}, instead...)
}

// asSeenTx is the write of changeThenTx for a late write whose memories are as its writer saw them. When they are not, before
// or after it, or when it is refused and merges says that it can be written another way, nothing of it is left in tx and same
// is false.
func (s *Store) asSeenTx(tx *sql.Tx, fn, then func(tx *sql.Tx) error, done func() error, merges bool) (same bool, err error) {
	l := s.Late
	if l.First {
		for _, id := range l.Named { // 바뀐 것이 없어 원장 줄이 없는 고침도 바탕을 갖게 쓰기 전에 읽는다
			if err := l.touch(id); err != nil {
				return false, err
			}
		}
	}
	if same, err := l.sameAsSeen(); err != nil || !same {
		return false, err
	}
	if _, err := tx.Exec(`SAVEPOINT late`); err != nil {
		return false, err
	}
	refusal := func(err error) bool { return merges && !mayPass(err) } // 쓴 쪽에서는 받아들인 쓰기다
	// fn이 건드린 것은 자리를 묻기 전에 본다: 본 적 없는 기억이면 자리가 나도 이대로는 적을 수 없다. then이 건드린 것은 자리를 물은 뒤에
	// sameAsMine이 본다.
	if err = fn(tx); err != nil {
		if !refusal(err) {
			return false, err
		}
		err = nil
	} else if same, err = l.onlySeen(); err == nil && same {
		if err = done(); err != nil {
			return false, err
		}
		if err = then(tx); err == nil {
			same, err = l.sameAsMine()
		} else if refusal(err) {
			same, err = false, nil
		}
	}
	if err != nil || same {
		return same, err
	}
	if _, err := tx.Exec(`ROLLBACK TO late`); err != nil {
		return false, err
	}
	l.run = newLateRun(tx)
	return false, nil
}

// onceTx is inTx that applies a late write once: when its op is recorded already nothing is written and fn does not run
// (LateAlready), else fn runs and the op is recorded with what it wrote. It compares nothing (changeTx does).
func (s *Store) onceTx(fn func(tx *sql.Tx) error, instead ...func(used int64) error) error {
	return s.onceCheckedTx(func(tx *sql.Tx, done func() error) error {
		if err := fn(tx); err != nil {
			return err
		}
		return done()
	}, instead...)
}

// onceCheckedTx is onceTx for an fn that says itself when what was asked for is written: done then records the op and is the
// check of inCheckedTx. The op goes first, so a write that keeps nothing else asks for room too.
func (s *Store) onceCheckedTx(fn func(tx *sql.Tx, done func() error) error, instead ...func(used int64) error) error {
	l := s.Late
	if l == nil {
		return s.inCheckedTx(fn, instead...)
	}
	l.Outcome, l.Notes, l.applied = "", nil, SaveRequest{}
	var ran *lateRun
	var applied SaveRequest
	var mine map[string]Content
	err := s.inCheckedTx(func(tx *sql.Tx, check func() error) error {
		var already bool
		var err error
		if !l.Unapplied {
			applied, already, err = opTx(tx, l.Op)
		} else if !ValidOp(l.Op) {
			err = fmt.Errorf("%w: op %q", ErrInvalid, l.Op)
		}
		if err != nil || already {
			return err
		}
		l.run = newLateRun(tx)
		lateWrites.Store(tx, l)
		defer func() { l.run = nil; lateWrites.Delete(tx) }()
		if err := fn(tx, func() error {
			if err := l.recordOpTx(s.recordedAt(s.nowMs())); err != nil {
				return err
			}
			return check()
		}); err != nil {
			return err
		}
		if err := s.tellSplitsTx(tx); err != nil {
			return err
		}
		if err := l.recordNotesTx(); err != nil {
			return err
		}
		ran = l.run
		mine, err = ran.left()
		return err
	}, instead...)
	switch {
	case errors.Is(err, ErrUnseen):
		l.Outcome = LateUnseen
		return err
	case err != nil:
		if full, ok := errors.AsType[noRoom](err); ok {
			return full.error
		}
		return err
	case ran == nil:
		l.alreadyAs(applied)
		return nil
	}
	switch {
	case len(ran.marked) > 0:
		l.Outcome = LateSplit
	case ran.dropped:
		l.Outcome = LateDropped
	default:
		l.Outcome = LateApplied
	}
	l.Notes, l.Touched = ran.notes, ran.ids(l.Named)
	if l.First {
		l.Seen, l.Mine, l.Undone = ran.was, mine, nil
		for _, c := range ran.lines {
			if c.RevertOf != "" {
				l.Undone = append(l.Undone, c.RevertOf)
			}
		}
	}
	return nil
}

// opKey는 save_requests에서 op의 줄이 갖는 키다. 부른 쪽의 키도 같은 꼴일 수 있어 action(ApplyLate)으로도 가린다.
const opKey = "op:"

// opTx is the earlier application of the late write op, wherever it left its name.
func opTx(q querier, op string) (SaveRequest, bool, error) {
	if !ValidOp(op) { // 원장 줄의 id가 되고 아래에서 LIKE로 찾는다
		return SaveRequest{}, false, fmt.Errorf("%w: op %q", ErrInvalid, op)
	}
	r, ok, err := saveRequestTx(q, opKey+op)
	if err != nil {
		return r, false, err
	}
	if ok && r.Action == ApplyLate {
		if r.Hash != "" {
			err = json.Unmarshal([]byte(r.Hash), &r.notes)
		}
		r.Hash = ""
		return r, err == nil, err
	}
	lines, err := opLinesTx(q, op)
	if err != nil || len(lines) == 0 {
		return SaveRequest{}, false, err
	}
	e := lines[0]
	r = SaveRequest{Key: opKey + op, Action: ApplyLate, At: e.At, ChangeID: e.ID}
	if r.notes, err = unmetOf(e.Notes); err != nil {
		return SaveRequest{}, false, err
	}
	r.MemoryID, err = answerOf(q, e)
	return r, true, err
}

// unmetOf reads NoteUnmet of a ledger line, whatever form JSON gave it back in.
func unmetOf(notes map[string]any) (out []LateNote, err error) {
	raw, ok := notes[NoteUnmet]
	if !ok {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	return out, err
}

// SplitsLeft are the ids of the marks of split texts the late write op left, by its ledger lines here (NoteSplits).
func (s *Store) SplitsLeft(op string) ([]string, error) {
	lines, err := opLinesTx(s.db, op)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range lines {
		left, _ := e.Notes[NoteSplits].([]any)
		for _, one := range left {
			if id, ok := one.(string); ok && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out, nil
}

// opLinesTx are the ledger lines of the late write op, in the order they were written.
func opLinesTx(q querier, op string) ([]LedgerEntry, error) {
	lines, err := ledgerLinesTx(q, `id=? OR notes LIKE ?`, op, `%"`+NoteOp+`":"`+op+`"%`)
	slices.Reverse(lines)
	return lines, err
}

// answerOf는 줄 e만 남은 쓰기의 답이 되는 기억이다: 새로 만든 것, 저장한 글의 출처가 붙은 것, 고친 것의 차례로 본다.
func answerOf(q querier, e LedgerEntry) (string, error) {
	if len(e.Before.Created) > 0 {
		return e.Before.Created[0], nil
	}
	if owners, err := sourceOwners(q, e.Before.SourceIDs); err != nil || len(owners) > 0 {
		return append(owners, "")[0], err
	}
	if len(e.Before.Memories) > 0 {
		return e.Before.Memories[0].ID, nil
	}
	return append(slices.Clone(e.Targets), "")[0], nil
}

// sourceOwners are the memories the sources ids are attached to now.
func sourceOwners(q querier, ids []string) ([]string, error) {
	var out []string
	for _, id := range ids {
		var owner string
		err := q.QueryRow(`SELECT memory_id FROM sources WHERE id=?`, id).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return nil, err
		}
		out = append(out, owner)
	}
	return out, nil
}

// recordOpTx는 이 쓰기가 적용됐다고 남긴다. 표가 없으면 실패한다: 다시 온 것을 알아볼 수 없는 채 적용하면 두 번 적힌다.
func (l *Late) recordOpTx(at int64) error {
	r, change := l.run, ""
	if len(r.lines) > 0 {
		change = r.lines[0].id
	}
	if r.main == "" {
		r.main = append(slices.Concat(r.order, r.created), "")[0]
	}
	_, err := r.tx.Exec(`INSERT INTO save_requests(key, args_hash, memory_id, action, at, change_id) VALUES(?,'',?,?,?,?)`,
		opKey+l.Op, r.main, ApplyLate, strconv.FormatInt(at, 10), change)
	return err
}

// recordNotesTx는 이 쓰기의 알림을 op가 적힌 두 곳에 적는다. 핵심이 가득 찬 것과 딸린 일의 알림은 줄을 적은 뒤에야 알아서, 쓰기의
// 맨 끝에 덧붙인다. 새 칸을 두지 않으려고 save_requests에서는 op의 줄이 쓰지 않는 인자 해시의 칸에 둔다.
func (l *Late) recordNotesTx() error {
	r := l.run
	if len(r.notes) == 0 {
		return nil
	}
	notes, err := json.Marshal(r.notes)
	if err != nil {
		return err
	}
	if _, err := r.tx.Exec(`UPDATE save_requests SET args_hash=? WHERE key=?`, string(notes), opKey+l.Op); err != nil || len(r.lines) == 0 {
		return err
	}
	_, err = r.tx.Exec(`UPDATE ledger SET notes=json_set(notes,'$.`+NoteUnmet+`',json(?)) WHERE id=?`, string(notes), r.lines[0].id)
	return err
}

// alreadyAs ends the write as one applied before: r is the record of it.
func (l *Late) alreadyAs(r SaveRequest) { l.Outcome, l.Notes, l.applied = LateAlready, r.notes, r }

// line은 이 쓰기의 원장 줄 c에 정해진 id와 쓴 때를 준다. 첫 줄의 id는 op이고, 다음 줄은 되돌리는 줄이나 차례로 정한다.
func (l *Late) line(c *Change, made int64) {
	if l == nil {
		return
	}
	r := l.run
	c.Notes = maps.Clone(c.Notes)
	if c.Notes == nil {
		c.Notes = map[string]any{}
	}
	c.Notes[NoteMade] = made
	if c.id = l.Op; r.each || len(r.lines) > 0 {
		of := c.RevertOf
		if of == "" {
			of = strconv.Itoa(len(r.lines) + 1)
		}
		c.id = OpLine(l.Op, of)
		c.Notes[NoteOp] = l.Op
	}
	r.lines = append(r.lines, *c)
}

// mark gives what forgets the ledger lines written after now: their writes were rolled back (besideTx), and the place of a
// line among those of the write makes the id of the next.
func (l *Late) mark() func() {
	if l == nil {
		return func() {}
	}
	n := len(l.run.lines)
	return func() { l.run.lines = l.run.lines[:n] }
}

// linePerRevert says that the write keeps a line for each line it undoes, none of them the write's first.
func (l *Late) linePerRevert() {
	if l != nil {
		l.run.each = true
	}
}

// answers says that the answer of the write is memory id, which it need not have touched.
func (l *Late) answers(id string) {
	if l != nil {
		l.run.main = id
	}
}

// touch keeps memory id as it is now, before the write changes it. A memory that is not there is left out.
func (l *Late) touch(id string) error {
	if l == nil {
		return nil
	}
	m, err := getTx(l.run.tx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	l.run.keep(m)
	return nil
}

// outdoneBy says that memory id kept its topic seat against the one the write changes. Nothing of it changed, so no ledger line
// tells of it: it is kept as one the write saw, since on the server's clock the write may be the later one.
func (l *Late) outdoneBy(id string) error {
	if l == nil {
		return nil
	}
	l.run.outdone = true
	return l.touch(id)
}

// edits says that the write is an edit of memory id: a request that does not say how its writer saw it is a wrong one, not
// one made without seeing the memory.
func (l *Late) edits(id string) error {
	if l == nil {
		return nil
	}
	if _, ok := l.Seen[id]; !ok && !l.First {
		return fmt.Errorf("%w: no basis for %s", ErrInvalid, id)
	}
	l.answers(id)
	return l.touch(id)
}

// confirmed is when a confirmation made at now counts from, for a write that makes after of m: the later of now and the last
// confirmation of m, which someone else may have made after this late write was. A confirmation of a text that after does not say
// is not counted. The caller adds the review period that stays, so that whichever of two writes comes first the review date is the
// last time anyone confirmed or wrote the text that stays, and the period that stays.
//
// A review date that does not fit the period (the memory was put away with a shorter one, or a longer one was undone) says
// a time still to come, which confirms nothing: no confirmation is later than the clock of the store.
//
// 남이 확인했는지는 바탕의 재검토일(Late.Seen)로 가리지 않는다: 제 쓰기에 이어 쓴 바탕에는 컴퓨터의 시계에서 나온 날이 있다.
func (l *Late) confirmed(m, after Memory, now int64) int64 {
	if l == nil || !SameText(ContentOf(m), ContentOf(after)) {
		return now
	}
	recorded := now
	if l.Recorded != nil {
		recorded = l.Recorded().UnixMilli()
	}
	return max(now, min(lastConfirmed(m), recorded))
}

// lastConfirmed is when m was last confirmed, read back from its review date (Memory.confirm); 0 for a volatile memory and
// for one without a review date.
func lastConfirmed(m Memory) int64 {
	if m.Retention == RetentionVolatile || m.ReviewAt == 0 {
		return 0
	}
	return m.ReviewAt - int64(reviewPeriod(m.ReviewDays))*dayMs
}

// reviewPeriod is the review period in days: a memory with none of its own has the default one.
func reviewPeriod(days int) int {
	if days <= 0 {
		return DefaultReviewDays
	}
	return days
}

// undoneReviewTx is the review date the undo of line e gives m, back as it was before e, from cur, as it is now: that of m,
// unless someone confirmed the memory after e. Then that confirmation stands, with the period of m. What a line the same late
// write undoes confirmed goes with that line.
func undoneReviewTx(tx *sql.Tx, e LedgerEntry, cur, m Memory) (int64, error) {
	if lastConfirmed(m) == 0 {
		return m.ReviewAt, nil
	}
	_, left, _, err := reviewMoveOfTx(tx, e, m.ID)
	if err != nil {
		return 0, err
	}
	if left.ID == "" || left.ReviewAt == cur.ReviewAt || lastConfirmed(cur) <= lastConfirmed(m) {
		return m.ReviewAt, nil
	}
	if own, err := lateOf(tx).undoesConfirmation(e, cur); err != nil || own {
		return m.ReviewAt, err
	}
	return lastConfirmed(cur) + int64(reviewPeriod(m.ReviewDays))*dayMs, nil
}

// undoesConfirmation says whether the last confirmation of cur was made by one of the lines this write undoes, and no one else
// confirmed the memory since line e.
//
// 같은 글의 다시 저장은 버전을 남기지 않아, 그 줄의 때로만 누구의 확인인지 안다. 그 앞에 남이 확인한 때는 덮여서 알 수 없다: 그때는
// 남의 확인으로 둔다.
func (l *Late) undoesConfirmation(e LedgerEntry, cur Memory) (bool, error) {
	if l == nil {
		return false, nil
	}
	r, last := l.run, lastConfirmed(cur)
	if !slices.ContainsFunc(r.undoes, func(u LedgerEntry) bool { return u.madeAt() == last && slices.Contains(u.Targets, cur.ID) }) {
		return false, nil
	}
	later, err := laterLinesTx(r.tx, e.ID, cur.ID)
	if err != nil {
		return false, err
	}
	for _, id := range later {
		if slices.ContainsFunc(r.undoes, func(u LedgerEntry) bool { return u.ID == id }) || slices.ContainsFunc(r.lines, func(c Change) bool { return c.id == id }) {
			continue
		}
		line, err := ledgerLineTx(r.tx, id)
		if err != nil {
			return false, err
		}
		if _, _, moved, err := reviewMoveOfTx(r.tx, line, cur.ID); err != nil || moved || len(line.Before.SourceIDs) > 0 {
			return false, err
		}
	}
	return true, nil
}

// keep adds m, as it was before the write, to what the write touched.
func (r *lateRun) keep(m Memory) {
	if _, ok := r.was[m.ID]; ok || slices.Contains(r.created, m.ID) {
		return
	}
	r.was[m.ID] = Basis{Content: ContentOf(m), At: m.UpdatedAt, Trust: m.Trust}
	r.order = append(r.order, m.ID)
}

// collect는 원장 줄에서 실제로 건드린 기억을 모은다. 자리에서 밀려난 기억은 부른 쪽이 이름을 댄 적이 없어 여기서만 보인다. 출처를
// 떼거나 붙이고 재검토일만 옮긴 기억은 버전이 그대로라 줄의 Before.Memories에 없으므로 따로 읽는다.
func (r *lateRun) collect() error {
	for _, c := range r.lines {
		for _, id := range c.Before.Created {
			if _, ok := r.was[id]; !ok && !slices.Contains(r.created, id) {
				r.created = append(r.created, id)
			}
		}
		for _, m := range c.Before.Memories {
			r.keep(m)
		}
	}
	for _, c := range r.lines {
		owners, err := sourceOwners(r.tx, c.Before.SourceIDs)
		if err != nil {
			return err
		}
		for _, g := range c.Before.SourcesGone {
			owners = append(owners, g.MemoryID)
		}
		moves, err := movesOf(c.Notes)
		if err != nil {
			return err
		}
		for _, v := range moves {
			owners = append(owners, v.Memory)
		}
		for _, id := range owners {
			m, err := getTx(r.tx, id)
			if errors.Is(err, ErrNotFound) {
				continue
			} else if err != nil {
				return err
			}
			if i := slices.IndexFunc(moves, func(v reviewMove) bool { return v.Memory == id }); i >= 0 {
				m.ReviewAt = moves[i].From
			}
			r.keep(m)
		}
	}
	return nil
}

// left is each memory the write touched or made as it is now.
func (r *lateRun) left() (map[string]Content, error) {
	out := map[string]Content{}
	for _, id := range slices.Concat(r.order, r.created) {
		m, err := getTx(r.tx, id)
		if err != nil {
			return nil, err
		}
		out[id] = ContentOf(m)
	}
	return out, nil
}

// ids are the ids of Late.Touched.
func (r *lateRun) ids(named []string) []string {
	out := slices.Concat(named, r.order, r.created)
	for _, c := range r.lines {
		out = append(out, c.id)
		if c.RevertOf != "" {
			out = append(out, c.RevertOf)
		}
	}
	return uniq(out)
}

// sameAsSeen says whether every memory the writer saw is still as it was then. A First run is the one that sees them.
func (l *Late) sameAsSeen() (bool, error) {
	if l.First {
		return true, nil
	}
	for id, b := range l.Seen {
		m, err := getTx(l.run.tx, id)
		if errors.Is(err, ErrNotFound) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if !sameWritten(b.Content, ContentOf(m)) {
			return false, nil
		}
	}
	return true, nil
}

// outdatesSaidSince says whether the write, made at now, puts another text in the place of one that was said again later than that,
// or puts the memory of it away. Saving the same text again changes nothing sameAsSeen compares, and neither must win over a
// later word for the text, unnoticed, just because it came after it.
func (l *Late) outdatesSaidSince(now int64) (bool, error) {
	for id, mine := range l.Mine {
		if seen := l.Seen[id]; seen.State != StateCurrent || mine.State == StateCurrent && SameText(mine, seen.Content) {
			continue
		}
		// 글의 때를 읽으면 원장 전체를 훑는다. 그 뒤에 이 기억을 두고 적은 줄이 없으면 아무도 말하지 않았다(ledger_at,
		// 쓴 때는 적은 때보다 늦지 않다).
		var wrote bool
		if err := l.run.tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM ledger WHERE at>? AND targets LIKE ?)`,
			now, `%"`+id+`"%`).Scan(&wrote); err != nil {
			return false, err
		} else if !wrote {
			continue
		}
		m, err := getTx(l.run.tx, id)
		if missing(err) {
			continue
		} else if err != nil {
			return false, err
		}
		if times, err := bundleTimesTx(l.run.tx, m); err != nil || times.TextAt > now {
			return err == nil, err
		}
	}
	return false, nil
}

// sawUnbelieved says whether text, written without a source on memory id, would stand in place of a believed one of now though
// its writer saw the memory as one that is not believed. Such a text has the trust its writer saw: it does not win.
//
// 등급을 말하지 않는 쪽(Basis.Trust가 빈 것)의 글은 믿는다: 그쪽이 무엇을 보았는지 모르는 채 사용자의 고침을 밀어낼 수는 없다.
func (l *Late) sawUnbelieved(id string, now Memory, text Content) bool {
	return l != nil && Untrusted(l.Seen[id].Trust) && !Untrusted(now.Trust) && !SameText(text, ContentOf(now))
}

// onlySeen says whether the write has so far touched only memories its writer saw, and gathers the ones it touched.
func (l *Late) onlySeen() (bool, error) {
	if err := l.run.collect(); err != nil || l.First {
		return err == nil, err
	}
	if l.run.outdone { // 쓴 쪽의 늦은 시계로도 밀렸으면 그 결과와 같아 보인다: 누가 나중인지는 서버의 시각으로 다시 정한다
		return false, nil
	}
	knows := func(id string) bool { _, ok := l.Seen[id]; return ok || slices.Contains(l.run.created, id) }
	for _, id := range l.run.order {
		if !knows(id) {
			return false, nil
		}
	}
	left, err := l.run.left()
	if err != nil {
		return false, err
	}
	for id, c := range left {
		// 본 적 없는 기억이 자리에서 이겨 이 쓰기의 기억이 밀려난 것도 갈라진 것이다: 말없이 밀리면 저장이 사라진 것으로 보인다.
		if c.SupersededBy != "" && c.SupersededBy != l.Seen[id].SupersededBy && !knows(c.SupersededBy) {
			return false, nil
		}
	}
	return true, nil
}

// sameAsMine says, after the write, whether it touched only memories its writer saw (onlySeen) and left them as it did there,
// when that is known (Late.Mine).
func (l *Late) sameAsMine() (bool, error) {
	if same, err := l.onlySeen(); err != nil || !same || l.First || l.Mine == nil {
		return same, err
	}
	left, err := l.run.left()
	if err != nil {
		return false, err
	}
	for id, c := range left {
		if mine, ok := l.Mine[id]; !ok || !sameWritten(mine, c) {
			return false, nil
		}
	}
	for id, mine := range l.Mine {
		if _, ok := left[id]; ok {
			continue
		}
		m, err := getTx(l.run.tx, id)
		if errors.Is(err, ErrNotFound) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if !sameWritten(mine, ContentOf(m)) {
			return false, nil
		}
	}
	return true, nil
}

// sameWritten says whether a and b are one memory as its writers left it. The review date and the end date do not count:
// they come from a clock, and the writer's is not the server's. So someone who only confirmed the memory, or saved the same
// text again, changed nothing of it. A memory with no review period has the default one, which a confirmation writes down.
func sameWritten(a, b Content) bool {
	return SameText(a, b) && placeBundle(a) == placeBundle(b) && stateWithReason(a) == stateWithReason(b) &&
		a.Pinned == b.Pinned && a.Retention == b.Retention && reviewPeriod(a.ReviewDays) == reviewPeriod(b.ReviewDays) &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Aliases, b.Aliases) && slices.Equal(a.Tools, b.Tools)
}

// again is the earlier application of the late write whose transaction has just ended, nil when it was written now or there
// is no late write.
func (l *Late) again() *SaveRequest {
	if l == nil || l.Outcome != LateAlready {
		return nil
	}
	r := l.applied
	return &r
}

// getWritten is Get of the memory a write has ended with. A late write that was applied before may find it forgotten since,
// and one that was dropped may have had none: that is no error, and there is no memory to give.
func (s *Store) getWritten(id string) (Memory, error) {
	mayMiss := s.Late != nil && (s.Late.Outcome == LateAlready || s.Late.Outcome == LateDropped)
	if mayMiss && id == "" {
		return Memory{}, nil
	}
	m, err := s.Get(id)
	if mayMiss && errors.Is(err, ErrNotFound) {
		return Memory{}, nil
	}
	return m, err
}

// Applied says whether the late write of the store (Store.Late) was applied before, and gives the record of it with the
// memory as it is now, empty when that is gone. Late.Notes are then those of the first time. A caller asks it before its own
// checks of the arguments, which the write itself or a later one may have made fail. Without a late write it is false.
func (s *Store) Applied() (SaveRequest, Memory, bool, error) {
	l := s.Late
	if l == nil || l.Unapplied {
		return SaveRequest{}, Memory{}, false, nil
	}
	r, ok, err := opTx(s.db, l.Op)
	if err != nil || !ok {
		return SaveRequest{}, Memory{}, false, err
	}
	l.alreadyAs(r)
	m, err := s.getWritten(r.MemoryID)
	return r, m, err == nil, err
}

// appliedReverts is the result of the revert this late write is, read again from the lines it left when it was applied.
func (s *Store) appliedReverts() (RevertResult, error) {
	var res RevertResult
	lines, err := opLinesTx(s.db, s.Late.Op)
	if err != nil {
		return res, err
	}
	for _, e := range lines {
		if e.RevertOf == "" {
			continue
		}
		moves, err := movesOf(e.Notes)
		if err != nil {
			return res, err
		}
		res.ChangeID = e.ID
		res.Changes = append(res.Changes, e.ID)
		res.Reverted = append(res.Reverted, e.RevertOf)
		res.Changed = append(res.Changed, writtenMemories(e)...)
		for _, v := range moves {
			res.Changed = append(res.Changed, v.Memory)
		}
		res.PinDropped = append(res.PinDropped, pinDropsOf(e.Notes)...)
		res.Unlinked = append(res.Unlinked, e.Before.LinksGone...)
		if f := e.Before.File; f != nil {
			res.File = f.Path
		}
	}
	res.Changed = uniq(res.Changed)
	return res, nil
}

// RevertNames are the memories that undoing ledger line change is about, or with no change every change of session that is
// in effect: the ones the lines changed, made, linked or gave a source, and the ones that a memory they changed had been
// replaced by, as undoing them has it replaced again. One that is gone is among them.
func (s *Store) RevertNames(change, session string) ([]string, error) {
	var set []LedgerEntry
	if change != "" {
		e, err := s.LedgerEntry(change)
		if err != nil {
			return nil, err
		}
		set = append(set, e)
	} else {
		read, err := sessionChainsTx(s.db, session)
		if err != nil {
			return nil, err
		}
		set, _ = sessionLines(read, session)
	}
	var ids []string
	for _, e := range set {
		ids = append(ids, lineMemories(e)...)
		for _, m := range e.Before.Memories {
			ids = append(ids, m.SupersededBy)
		}
	}
	return uniq(ids), nil
}

// SavesOver are the current memories that saving in may write over or replace: the one it takes by its title, the one in the
// topic seat it comes to, the ones it names (Supersedes, Replaces) and those the user's words put out of date with it
// (settleConflictsAfterQuote). It writes nothing. A device asks it which memories to say it has seen before it sends the save.
func (s *Store) SavesOver(in SaveInput) ([]string, error) {
	if _, err := in.prepare(); err != nil {
		return nil, err
	}
	over, err := sameTitleTx(s.db, in, TitleKey(in.Title))
	if err != nil {
		return nil, err
	}
	m, trust := in.newMemory(0, 0), in.saveTrust()
	if over != "" {
		// 들어가는 기억은 주제를 지키지만 이 저장의 출처로 등급이 오를 수 있다: 자리가 없던 믿을 수 없는 기억이 자리를 얻는다.
		if m, err = getTx(s.db, over); err != nil {
			return nil, err
		}
		if trust = m.Trust; in.Source.points() {
			trust = higherTrust(trust, in.Source.Trust)
		}
	}
	holder, err := seatHolderTx(s.db, seatOf(m, trust), over)
	if err != nil {
		return nil, err
	}
	ids := append(append([]string{over, holder}, in.Supersedes...), in.Replaces)
	if over != "" && in.Source.Kind == SourceQuote {
		settled, err := s.settledByQuote(over)
		if err != nil {
			return nil, err
		}
		ids = append(ids, settled...)
	}
	return uniq(ids), nil
}

// newID is the id of the memory the write makes: the one its writer gave it (Late.Memory), else one of its own. An id that
// is taken, or was forgotten, makes none.
func (l *Late) newID() (string, error) {
	if l == nil || l.Memory == "" {
		return NewID("m-"), nil
	}
	if !ValidMemoryID(l.Memory) {
		return "", fmt.Errorf("%w: memory id %q", ErrInvalid, l.Memory)
	}
	if forgotten, err := forgottenTx(l.run.tx, l.Memory, ""); err != nil {
		return "", err
	} else if forgotten {
		return "", ErrForgotten
	}
	if _, err := getTx(l.run.tx, l.Memory); err == nil {
		return "", fmt.Errorf("%w: %s exists", ErrInvalid, l.Memory)
	} else if !errors.Is(err, ErrNotFound) {
		return "", err
	}
	return l.Memory, nil
}
