package cloud

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 미리 본 파일(cloud/ahead-<번호>.db): 사본을 복사해 아직 사본에 없는 쓰기를 차례로 돌린 것이다. 서버에 이어지기 전에도 이 컴퓨터가
// 제 쓰기를 읽게 한다. 지키는 것:
//   - 사본에는 서버에서 온 것만 있다. 기다리는 쓰기는 여기에만 있고, 이 파일은 언제 버려도 사본과 보낼 목록에서 다시 만들어진다.
//   - 줄은 서버와 같은 길(host.Service와 memory.Late)로 돌린다. 규칙이 한 벌이라 미리 본 것과 서버의 것이 같고, id도 같다.
//   - ahead.json은 다 만든 파일만 가리킨다. 만들다 꺼지면 앞의 파일이 그대로 쓰인다.
//   - ahead.lock을 쥔 프로세스만 파일을 만들고 고친다. 쥔 채로 서버나 다른 잠금을 기다리지 않는다. 차례는 send.lock, ahead.lock이다.
//   - 새로 만드는 동안에는 디스크를 기다리지 않는다. 대신 ahead.json이 가리키기 전에 파일을 디스크까지 내린다(OpenedOnce.Settle).
//   - 파일의 번호는 다시 쓰지 않는다. 읽는 쪽은 연 다음에 ahead.json이 그대로인지 본다: 그대로면 열 때까지 그 파일은 지워지지 않았고,
//     연 다음에 지워져도 읽던 것은 끝까지 읽는다.
//   - 결과(Mine)가 없는 줄은 여기서 채운다. 줄에 처음 적은 바탕은 바꾸지 않는다: 그새 받은 남의 글이 본 글이 되면 표시 없이 덮인다.
//   - 채운 결과는 줄을 돌린 끝에 모아 목록에 적는다. 그사이 바뀐 줄(Queued.Turn)에는 적지 않는다: 아주 지운 글이 되살아난다.
//   - 아주 지운 글은 그 뒤에 쓰이는 파일에 없다. 지우는 쪽(Dir.erase)은 ahead.lock을 쥔 채 목록과 사본에서 글을 빼고 파일을 지운다. 만드는
//     쪽은 그만두라는 번호(WaitingList.erasures)를 줄마다, 그리고 ahead.json을 쓰기 바로 앞에서 보고 잠금을 내준다.
//   - 만드는 시간이 줄의 수만큼만 늘게 한다. 파일은 한 번 열고, 줄마다 모든 기억이나 원장을 훑지 않는다.

// ahead is what ahead.json says: the file, and what it was made of.
type ahead struct {
	File string `json:"file"`
	// Epoch and Seq are where the replica was when it was copied, Rev the list whose lines were run on the copy
	// (WaitingList.Rev).
	Epoch string `json:"epoch"`
	Seq   int64  `json:"seq"`
	Rev   int64  `json:"rev"`
}

func (a ahead) at() memory.Position { return memory.Position{Epoch: a.Epoch, Seq: a.Seq} }

// unfinished is Rev of a file that a write is being run on: what the file holds may be in no line, so nothing is to be run
// after it.
const unfinished = -1

// aheadWait is how long a write waits for another process that makes the file, and how long it may take to make it (tests
// change it).
var aheadWait = 1500 * time.Millisecond

// aheadTries is how often making the file begins again because the replica or the list moved meanwhile.
const aheadTries = 3

const (
	stopFilling stop = "filling" // lines are run and the list does not have yet what they left
	stopMaking  stop = "making"  // the next file is made and ahead.json does not name it yet
	stopRan     stop = "ran"     // the write is run on the file and is no line yet
)

var (
	errMoved = errors.New("the replica or the list changed meanwhile")
	// errErased is errMoved because memories were deleted for good, or are to be and who does it waits for ahead.lock: whoever holds it
	// gives it up.
	errErased  = fmt.Errorf("%w: memories were deleted for good", errMoved)
	errCopy    = errors.New("the copy of the replica is not like it")
	errNoAhead = i18n.Err("cloud.err.no_ahead")
	// errNotReceived is a write on a device that is receiving the memories of the server for the first time.
	errNotReceived = i18n.Err("cloud.err.not_received")
	// errUnread is a write to a memory that this device changed in a way it cannot read yet.
	errUnread = i18n.Err("cloud.err.unread_change")
)

func (d Dir) aheadPath() string { return filepath.Join(string(d), "ahead.json") }

// aheadFiles are the files of the writes seen ahead, with what SQLite keeps beside them.
func (d Dir) aheadFiles() []string {
	var files []string
	entries, _ := os.ReadDir(string(d)) // 폴더 이름에 [가 있을 수 있어 Glob을 쓰지 않는다
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "ahead-") {
			files = append(files, filepath.Join(string(d), e.Name()))
		}
	}
	return files
}

func (d Dir) ahead() (ahead, bool) {
	var a ahead
	b, err := os.ReadFile(d.aheadPath())
	return a, err == nil && json.Unmarshal(b, &a) == nil && a.File != "" && filepath.Base(a.File) == a.File
}

// OpenView opens what this device reads of the account's memories: the replica with the writes of the tools that it does not
// hold yet, or the replica alone when there are none or they could not be run. It makes nothing, so a hook may call it. The
// errors are those of memory.OpenRead.
func (d Dir) OpenView() (*memory.Store, memory.SchemaInfo, error) {
	for range aheadTries {
		at, ok := d.ahead() // 없으면 목록을 열지 않는다: 보통 때 읽기의 값은 파일을 한 번 찾는 것뿐이다
		if !ok || !d.unheld() {
			break
		}
		s, info, err := memory.OpenAhead(d.DB(), filepath.Join(string(d), at.File))
		now, ok := d.ahead()
		same := ok && now.File == at.File
		if err == nil && same && info.State == memory.SchemaOK {
			return s, info, nil
		}
		if err == nil {
			s.Close()
		}
		if same {
			break
		}
	}
	return memory.OpenRead(d.DB())
}

// unheld says whether the list has writes of a tool that the replica does not hold yet.
func (d Dir) unheld() bool {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return false
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return false
	}
	defer w.Close()
	some, err := w.unheld(a.Device)
	return err == nil && some
}

// holdAhead takes ahead.lock, or is ErrBusy after wait.
func (d Dir) holdAhead(wait time.Duration) (func(), error) {
	unlock, ok, err := filelock.Lock(filepath.Join(string(d), "ahead.lock"), wait)
	if err == nil && !ok {
		err = ErrBusy
	}
	return unlock, err
}

// refresh brings the file up to the replica and the list, or removes it when no write is left to see ahead. When it cannot be
// made the one before stays.
func (s sender) refresh(ctx context.Context) error {
	a, ok, err := s.Account()
	if err != nil || !ok {
		return err
	}
	if !exists(s.WaitingDB()) {
		return nil
	}
	w, err := s.open()
	if err != nil {
		return err
	}
	defer w.Close()
	stale := func() (bool, error) {
		some, err := w.unheld(a.Device)
		if err != nil {
			return false, err
		}
		now, ok := s.ahead()
		if !some {
			return ok || len(s.aheadFiles()) > 0, nil
		}
		return !ok || !s.current(w, now), nil
	}
	if is, err := stale(); err != nil || !is {
		return err
	}
	unlock, err := s.holdAhead(aheadWait)
	if err != nil {
		return err
	}
	defer unlock()
	if some, err := w.unheld(a.Device); err != nil {
		return err
	} else if !some {
		err := os.Remove(s.aheadPath())
		s.sweep("")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	_, err = s.upToDate(ctx, w, a.Device)
	return err
}

// current says whether now holds the replica and the lines as they are.
func (s sender) current(w *WaitingList, now ahead) bool {
	rev, err := w.Rev()
	return err == nil && now.Rev == rev && now.at() == s.position() && exists(filepath.Join(string(s.Dir), now.File))
}

// upToDate is the file with every line run, made anew when the one there is not. The caller holds ahead.lock.
func (s sender) upToDate(ctx context.Context, w *WaitingList, device string) (ahead, error) {
	if now, ok := s.ahead(); ok && s.current(w, now) {
		return now, nil
	}
	now, _, err := s.make(ctx, w, device)
	return now, err
}

// sweep deletes the files but keep. One that another process still reads goes on being read; what cannot be deleted now is
// deleted the next time. The caller holds ahead.lock.
func (d Dir) sweep(keep string) {
	for _, p := range d.aheadFiles() {
		if name := filepath.Base(p); keep == "" || name != keep && name != keep+"-wal" && name != keep+"-shm" {
			_ = os.Remove(p)
		}
	}
}

// make makes the file anew and has ahead.json name it. A waiting line that does not say what it left (Queued.Mine) gets that
// here, and keeps it when the file is not finished in time, so that the next try has less to do; refused is why the tools
// refuse those that cannot get it. Lines added meanwhile are in the file too. It is errErased when memories are deleted for good
// meanwhile, and the caller is to let go of ahead.lock, which it holds: the one that deletes them waits for it.
func (s sender) make(ctx context.Context, w *WaitingList, device string) (out ahead, refused map[int64]error, err error) {
	for range aheadTries {
		if out, refused, err = s.makeOnce(ctx, w, device); !errors.Is(err, errMoved) || errors.Is(err, errErased) {
			break
		}
	}
	return out, refused, err
}

func (s sender) makeOnce(ctx context.Context, w *WaitingList, device string) (out ahead, refused map[int64]error, err error) {
	asOf, err := w.stops()
	if err != nil {
		return ahead{}, nil, err
	}
	rev, err := w.Rev() // 줄보다 먼저 읽는다: 그사이 바뀌면 이 파일이 옛것으로 보여 다시 만든다
	if err != nil {
		return ahead{}, nil, err
	}
	lines, err := w.List(device, StateWaiting, StateSent)
	if err != nil {
		return ahead{}, nil, err
	}
	out = ahead{File: fmt.Sprintf("ahead-%d.db", time.Now().UnixNano()), Rev: rev}
	path := filepath.Join(string(s.Dir), out.File)
	defer func() {
		if err != nil {
			removeDB(path)
		}
	}()
	at, err := copyReplica(s.DB(), path)
	if err != nil {
		return ahead{}, nil, err
	}
	out.Epoch, out.Seq = at.Epoch, at.Seq
	replica, _, err := memory.OpenRead(s.DB())
	if err != nil {
		return ahead{}, nil, err
	}
	defer replica.Close()
	r, err := s.runOn(w, path, true)
	if err != nil {
		return ahead{}, nil, err
	}
	r.replica, r.asOf = replica, asOf
	refused = map[int64]error{}
	for more := lines; err == nil && len(more) > 0; {
		if err = r.lines(ctx, w, more, at, refused); err == nil {
			more, out.Rev, err = w.after(device, lines, out.Rev)
			lines = append(lines, more...)
		}
	}
	if err != nil {
		return ahead{}, nil, errors.Join(err, r.file.Close())
	}
	if err := r.file.Settle(); err != nil {
		return ahead{}, nil, err
	}
	s.pause(stopMaking)
	if err := stoppedSince(w.db, asOf); err != nil {
		return ahead{}, nil, err
	}
	if err := s.writeJSON(s.aheadPath(), out); err != nil {
		return ahead{}, nil, err
	}
	s.sweep(out.File)
	return out, refused, nil
}

func removeDB(path string) {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Remove(p)
	}
}

// copyDB copies the database at from into the new file to, which only the person can read.
func copyDB(from *sql.DB, to string) error {
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // VACUUM INTO는 빈 파일에도 적고, 그 권한을 지킨다
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = from.Exec(`VACUUM INTO ?`, to)
	return err
}

// copyReplica copies the replica into the new file to and says where it was. The copy has every row under the number it has
// in the replica: the order of the ledger and of the sources is that of the numbers.
func copyReplica(replica, to string) (memory.Position, error) {
	src, err := sqlitedb.OpenWith(replica, sqlitedb.Options{Busy: waitingFor, Existing: true})
	if err != nil {
		return memory.Position{}, err
	}
	defer src.Close()
	before, _, err := rowsOf(src)
	if err != nil {
		return memory.Position{}, err
	}
	if err := copyDB(src, to); err != nil {
		return memory.Position{}, err
	}
	st, err := memory.Open(to)
	if err != nil {
		return memory.Position{}, err
	}
	defer st.Close()
	copied, at, err := rowsOf(st.DB())
	if err != nil {
		return memory.Position{}, err
	}
	if copied != before {
		if now, _, err := rowsOf(src); err != nil || now != before {
			return memory.Position{}, cmp.Or(err, errMoved)
		}
		return memory.Position{}, errCopy
	}
	return at, st.MarkAhead()
}

// rowsOf sums up the rows of what a replica holds of the server, by their numbers, with where it is.
func rowsOf(db *sql.DB) (sum string, at memory.Position, err error) {
	tx, err := db.Begin()
	if err != nil {
		return "", at, err
	}
	defer tx.Rollback()
	for _, table := range []string{"ledger", "sources", "memory_versions", "memory_links", "audit_flags", "memories"} {
		var n, total, last int64
		if err := tx.QueryRow(`SELECT count(*), ifnull(sum(rowid),0), ifnull(max(rowid),0) FROM `+table).Scan(&n, &total, &last); err != nil {
			return "", at, err
		}
		sum += fmt.Sprintf("%s %d %d %d\n", table, n, total, last)
	}
	var epoch sql.NullString
	var seq sql.NullInt64
	err = tx.QueryRow(`SELECT (SELECT value FROM meta WHERE key='replica.epoch'), (SELECT CAST(value AS INTEGER) FROM meta WHERE key='replica.seq')`).
		Scan(&epoch, &seq)
	at = memory.Position{Epoch: epoch.String, Seq: seq.Int64}
	return fmt.Sprintf("%s%s %d", sum, at.Epoch, at.Seq), at, err
}

// run runs lines on one file.
type run struct {
	file *memory.OpenedOnce
	path string
	salt string                    // of the names of places (metaSalt)
	now  time.Time                 // 줄을 돌리는 때
	sent int64                     // 그때의 이 컴퓨터 시계. 줄마다 다시 읽으면 돌리는 데 걸린 만큼 쓴 때가 앞당겨진다
	left map[string]memory.Content // what the lines run so far left of each memory
	held *heldPlaces
	// replica is for fill alone.
	replica *memory.Store
	asOf    int64 // WaitingList.stops from before anything was read, for lines
	s       sender
	// unread says that the answers are thrown away (host.Options.Unread)
	unread bool
}

// runOn is the run on the file at path. Its clock is this computer's, but not behind what the server has recorded already: a
// clock that is slow would else make a write earlier than what it was made on. making says that the file is only being made
// (memory.OpenOnce). The caller closes the file.
func (s sender) runOn(w *WaitingList, path string, making bool) (run, error) {
	salt, err := w.salt()
	if err != nil {
		return run{}, err
	}
	file, _, err := memory.OpenOnce(path, making)
	if err != nil {
		return run{}, err
	}
	now := s.now()
	r := run{file: file, path: path, salt: salt, now: now, sent: now.UnixMilli(), left: map[string]memory.Content{}, held: &heldPlaces{}, s: s}
	st := file.Store()
	last, err := st.Ledger(memory.LedgerFilter{Limit: 1})
	if err = errors.Join(err, st.Close()); err != nil {
		return run{}, errors.Join(err, file.Close())
	}
	if len(last) > 0 && last[0].At > r.now.UnixMilli() {
		r.now = time.UnixMilli(last[0].At)
	}
	return r, nil
}

// refusal is the error of a write that the tools refuse by their rules, whenever it comes.
type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

// refusedBy is what err refuses the write for, nil when err is no refusal.
func refusedBy(err error) error {
	if r, ok := errors.AsType[refusal](err); ok {
		return r.error
	}
	return nil
}

// tool runs the write q on the file as the server does (server.write): with first as its writer's own (memory.Late.First, with
// named the memories it names), else held to what q says its writer saw and left. The file must not hold q yet. The error is a
// refusal, or the file's trouble.
func (r run) tool(q Queued, first bool, named []string) (json.RawMessage, *memory.Late, error) {
	req, herr := host.Decode(q.Request)
	if herr != nil {
		return nil, nil, refusal{herr}
	}
	l := &memory.Late{Op: q.Op, Memory: q.Memory, Unapplied: true, Splits: q.Splits, Made: q.MadeAt}
	if first {
		l.First, l.Named = true, named
	} else {
		l.Seen, l.Mine, l.Undone = q.Seen, q.Mine, q.Undoes
	}
	o := host.DeviceOptions(q.Device, q.Person)
	o.Late, o.Unread = l, r.unread
	st := r.file.Store()
	st.Now = func() time.Time { return r.now }
	when := *l
	when.Seen, when.Mine = q.Seen, q.Mine
	var err error
	o.At, err = r.file.LateAt(st, o.Connection, r.sent, &when)
	if err = errors.Join(err, st.Close()); err != nil {
		return nil, nil, err
	}
	svc := host.New(host.Setup{DB: r.path, Open: r.file.Store, Launcher: "ahead", Now: func() time.Time { return r.now }})
	defer svc.Wait() // 시간이 넘은 계산이 파일을 쥔 채 남지 않게 한다
	res, herr := svc.Do(host.OpCall, req, o)
	switch {
	case herr == nil:
		answer, err := json.Marshal(res.(host.CallOut).Result)
		return answer, l, err
	case herr.Code == host.CodeUsage:
		return nil, nil, refusal{herr}
	case herr.Code == host.CodeTool && l.Err != nil && memory.Fault(l.Err) == nil && !errors.Is(l.Err, memory.ErrUnseen):
		return nil, l, refusal{&host.Error{Code: herr.Code, Name: herr.Name, Message: herr.Message}}
	}
	return nil, nil, herr
}

// lines runs the lines on the file, one after another, and keeps in the list what it fills them with, also when one fails or
// the time is up. at is where the replica was when the file was made.
func (r run) lines(ctx context.Context, w *WaitingList, lines []Queued, at memory.Position, refused map[int64]error) (err error) {
	// 채운 것은 모아 한 번에 적는다: 목록은 적을 때마다 디스크의 쓰기 캐시까지 기다린다.
	var filled []replayOf
	defer func() {
		r.s.pause(stopFilling)
		kept := w.replayed(filled)
		if errors.Is(kept, ErrNotWaiting) || errors.Is(kept, ErrTurned) {
			kept = errMoved
		}
		err = cmp.Or(err, kept)
	}()
	var ops []string
	for _, q := range lines {
		ops = append(ops, q.Op)
	}
	st := r.file.Store()
	there, err := st.AppliedOf(ops)
	if err = errors.Join(err, st.Close()); err != nil {
		return err
	}
	for _, q := range lines {
		if q.Kind != KindTool || there[q.Op] { // 받기가 이미 가져온 줄이다
			continue
		}
		if err := cmp.Or(ctx.Err(), stoppedSince(w.db, r.asOf)); err != nil {
			return err
		}
		with, err := r.line(q, at)
		if with != nil {
			filled = append(filled, replayOf{q.Seq, *with})
		}
		if why := refusedBy(err); why != nil {
			refused[q.Seq] = why
		} else if err != nil {
			return err
		}
	}
	return nil
}

// line runs the line q of the list on the file, and works out first what fills it when it does not say what it left: with, nil
// when there is nothing to fill. A refusal is why the tools refuse one that cannot be filled.
func (r run) line(q Queued, at memory.Position) (with *Replay, err error) {
	again := r // 줄의 답은 이미 있다
	again.unread = true
	if !q.whole() {
		if q.State == StateSent { // 서버가 적었다: 무엇을 남겼는지 더 보낼 일이 없다
			_, _, _, err := again.first(q)
			return nil, passRefusal(err)
		}
		re, err := r.fill(q, at)
		if err != nil {
			return nil, err
		}
		if q, err = q.replayed(re); err != nil {
			return nil, err
		}
		with = &re
	}
	if _, _, err = again.tool(q, false, nil); err != nil {
		return with, passRefusal(err)
	}
	maps.Copy(r.left, q.Mine)
	return with, nil
}

// passRefusal is err without the refusals: such a line stays to be refused by the server, and is not seen ahead.
func passRefusal(err error) error {
	if refusedBy(err) != nil {
		return nil
	}
	return err
}

// first runs the write q on the file as its writer's own. touches is what it dealt with (Queued.Touches): the memories, and the
// places that one took or left.
func (r run) first(q Queued) (answer json.RawMessage, l *memory.Late, touches []string, err error) {
	if err := r.lookUp(); err != nil {
		return nil, nil, nil, err
	}
	return r.firstAfter(q, nil)
}

// firstAfter is first of a write before which aside were put away, in a file that is as lookUp found it but for that.
func (r run) firstAfter(q Queued, aside []string) (answer json.RawMessage, l *memory.Late, touches []string, err error) {
	named, err := r.named(q.Request)
	if err != nil {
		return nil, nil, nil, err
	}
	st := r.file.Store()
	from, err := st.Clock()
	if err = errors.Join(err, st.Close()); err != nil {
		return nil, nil, nil, err
	}
	if answer, l, err = r.tool(q, true, named); err != nil {
		return nil, nil, nil, err
	}
	changed, after, err := r.placesSince(from.Seq)
	if err != nil {
		return nil, nil, nil, err
	}
	before := map[string]places{}
	for _, id := range changed {
		if was, ok := r.held.of[id]; ok && !slices.Contains(aside, id) {
			before[id] = was
		}
	}
	full, err := r.unpinned(answer, l.Notes)
	if err != nil {
		return nil, nil, nil, err
	}
	touches = slices.Concat([]string{q.Op}, l.Touched, changedPlaces(before, after), passedTopics(r.salt, q, answer), full)
	slices.Sort(touches)
	return answer, l, slices.Compact(touches), nil
}

// heldPlaces are the places of the current memories of a file as it was at the change upTo; of is nil until they are read.
type heldPlaces struct {
	of   map[string]places
	upTo int64
}

// lookUp brings r.held up to the file as it is now. Only the memories changed since are read again: a line changes a few of
// thousands.
func (r run) lookUp() error {
	st := r.file.Store()
	now, err := st.Clock()
	if err = errors.Join(err, st.Close()); err != nil {
		return err
	}
	if r.held.of == nil {
		if r.held.of, err = r.places(nil); err != nil {
			return err
		}
	} else if now.Seq != r.held.upTo {
		changed, after, err := r.placesSince(r.held.upTo)
		if err != nil {
			return err
		}
		for _, id := range changed {
			delete(r.held.of, id)
		}
		maps.Copy(r.held.of, after)
	}
	r.held.upTo = now.Seq
	return nil
}

// placesSince are the memories changed after the change seq, and the places of those of them that are current.
func (r run) placesSince(seq int64) (changed []string, now map[string]places, err error) {
	st := r.file.Store()
	all, err := st.ChangedSince(seq, math.MaxInt)
	if err = errors.Join(err, st.Close()); err != nil {
		return nil, nil, err
	}
	for _, c := range all {
		if c.Kind == memory.ChangedMemory {
			changed = append(changed, c.ID)
		}
	}
	if len(changed) > 0 {
		now, err = r.places(changed)
	}
	return changed, now, err
}

// places are what each current memory, or each of ids when it is not nil, holds that no other may, or that a save finds it by,
// or that leaves less room to others: its topic with its seat, its title, and its core layer.
//
// 줄이 겹치는지는 기억의 id만으로 알 수 없다. 기억을 치운 뒤 같은 제목이나 주제로 새로 저장하면 두 줄이 다룬 기억이 서로 다르다. 새
// 저장이 먼저 나가면 옛 기억에 합쳐지고, 뒤따라간 치움이 그것까지 치운다. 핵심의 한도도 층마다 함께 쓴다: 하나를 내려 난 자리에 다른
// 것을 올렸는데 올림이 먼저 나가면 서버에는 자리가 없다.
func (r run) places(ids []string) (map[string]places, error) {
	query, args := `SELECT id, kind, scope, project, title, topic, topic_seat<>'', pinned,
		CASE pinned WHEN 0 THEN '' ELSE body END FROM memories WHERE state=?`, []any{memory.StateCurrent}
	if ids != nil {
		of, err := json.Marshal(ids)
		if err != nil {
			return nil, err
		}
		query, args = query+` AND id IN (SELECT value FROM json_each(?))`, append(args, string(of))
	}
	st := r.file.Store()
	defer st.Close()
	rows, err := st.DB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]places{}
	for rows.Next() {
		var m memory.Memory
		var seated bool
		if err := rows.Scan(&m.ID, &m.Kind, &m.Scope, &m.Project, &m.Title, &m.Topic, &seated, &m.Pinned, &m.Body); err != nil {
			return nil, err
		}
		out[m.ID] = placesOf(r.salt, m, seated)
	}
	return out, rows.Err()
}

// places are the keys (placeKey) of the places a memory holds. Of a pinned one core is that of its layer, and words what it
// takes the room with.
type places struct {
	keys        []string
	core, words string
}

func placesOf(salt string, m memory.Memory, seated bool) places {
	if m.Scope != place.ScopeUnknown { // 폴더마다 다른 자리인 것은 이 범위뿐이다
		m.Project = ""
	}
	out := places{keys: []string{placeKey(salt, "title", m.Kind, m.Scope, m.Project, memory.TitleKey(m.Title))}}
	if m.Topic != "" {
		out.keys = append(out.keys, placeKey(salt, "topic", m.Scope, m.Project, m.Topic))
	}
	if seated { // 주제가 같아도 믿음에 따라 자리를 얻기도 잃기도 한다
		out.keys = append(out.keys, placeKey(salt, "seat", m.TopicSeat()))
	}
	if m.Pinned && memory.CoreLimit(m.Scope) > 0 {
		out.core, out.words = placeKey(salt, "core", m.Scope), memory.CoreEntry(m)
	}
	return out
}

// placeKey names a place in Queued.Touches. It holds nothing of the words: they may have to be forgotten.
func placeKey(salt string, of ...string) string {
	sum := sha256.Sum256([]byte(salt + "\x00" + strings.Join(of, "\x00")))
	return "at-" + hex.EncodeToString(sum[:8])
}

// changedPlaces are the places that a memory holds in one of before and after and not in the other, and the core layers of
// which a memory was changed.
func changedPlaces(before, after map[string]places) (out []string) {
	gone := func(from, to map[string]places) {
		for id, was := range from {
			now := to[id]
			for _, p := range was.keys {
				if !slices.Contains(now.keys, p) {
					out = append(out, p)
				}
			}
			if was.core != "" && (was.core != now.core || was.words != now.words) {
				out = append(out, was.core)
			}
		}
	}
	gone(before, after)
	gone(after, before)
	return out
}

// passedTopics are the topics that the save q, answered with answer, found taken when a topic was made from its title: it is told
// apart from them by a number, and would have got the first of them that is free (memory.Store.Save).
func passedTopics(salt string, q Queued, answer json.RawMessage) (out []string) {
	var call struct {
		Args mcpserver.SaveIn `json:"args"`
	}
	var did struct {
		Memory memory.Memory `json:"memory"`
	}
	if q.Memory == "" || json.Unmarshal(q.Request, &call) != nil || call.Args.Topic != "" || json.Unmarshal(answer, &did) != nil || did.Memory.ID != q.Memory {
		return nil
	}
	m := did.Memory
	cut := strings.LastIndex(m.Topic, "-")
	if cut < 0 {
		return nil
	}
	base := m.Topic[:cut]
	last, err := strconv.Atoi(m.Topic[cut+1:])
	if err != nil || m.Topic == memory.TopicKey(m.Title) { // 제목에 있던 번호다
		return nil
	}
	for n := 1; n < last; n++ {
		if m.Topic = base; n > 1 {
			m.Topic = fmt.Sprintf("%s-%d", base, n)
		}
		out = append(out, placesOf(salt, m, false).keys...)
	}
	return out
}

// unpinned are the core layers in which the write that was run, with its answer and notes, found no room: whether it does at the
// server hangs on what else is in them.
func (r run) unpinned(answer json.RawMessage, notes []memory.LateNote) (out []string, err error) {
	var said struct {
		PinDropped []memory.PinDrop `json:"pinDropped"`
	}
	_ = json.Unmarshal(answer, &said)
	var ids []string
	for _, d := range said.PinDropped {
		ids = append(ids, cmp.Or(d.Heir, d.Memory))
	}
	for _, n := range notes {
		if n.Kind == memory.PinReasonCoreFull {
			ids = append(ids, n.Memory)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	st := r.file.Store()
	defer st.Close()
	for _, id := range ids {
		m, err := st.Get(id)
		if err != nil && !errors.Is(err, memory.ErrNotFound) {
			return nil, err
		}
		if memory.CoreLimit(m.Scope) > 0 {
			out = append(out, placeKey(r.salt, "core", m.Scope))
		}
	}
	return out, nil
}

// placesHeld are the places that the call in, of which q is the line, may take or leave, as far as st tells without running it.
func placesHeld(st *memory.Store, salt string, in mcpserver.Sending, q Queued) (out []string, err error) {
	add := func(m memory.Memory) {
		p := placesOf(salt, m, m.Topic != "")
		if out = append(out, p.keys...); p.core != "" {
			out = append(out, p.core)
		}
	}
	var linked []string
	switch args := in.Args.(type) {
	case mcpserver.UpdateIn:
		m, err := st.Get(args.ID)
		if err != nil { // 여기 없는 기억은 그것을 만든 줄과 id로 겹친다
			break
		}
		m.Pinned = m.Pinned || args.Action == "pin" // 내린 것은 아래에서 지금 모습으로 센다
		if args.Kind != nil {
			m.Kind = *args.Kind
		}
		if args.Title != nil {
			m.Title = *args.Title
		}
		if scope, ok := place.ScopeOf(args.AppliesTo); ok {
			m.Scope = scope
		}
		add(m)
		for _, l := range args.Link {
			linked = append(linked, l.ID)
		}
		for _, l := range args.Unlink {
			linked = append(linked, l.ID)
		}
		linked = slices.DeleteFunc(linked, func(id string) bool { return id == args.ID })
	case mcpserver.SaveIn:
		if s := in.Save; s != nil {
			m := memory.Memory{Kind: s.Kind, Scope: s.Scope, Project: s.Project, Title: s.Title, Topic: memory.TopicKey(s.Topic), Pinned: s.Pin}
			if m.Topic == "" && memory.KindGroup(m.Kind) == memory.GroupRule { // 제목으로 짓는다
				m.Topic = memory.TopicKey(m.Title)
			}
			add(m)
		}
		for _, l := range args.Links {
			linked = append(linked, l.ID)
		}
	}
	for id := range q.Seen {
		if slices.Contains(linked, id) { // 잇기만 하는 기억의 자리는 그대로다
			continue
		}
		m, err := st.Get(id)
		if err != nil {
			return nil, err
		}
		if m.State == memory.StateCurrent {
			add(m)
		}
	}
	return out, nil
}

// withPlaces is q, the line of the call in, touching also the places that it may take or leave as far as st tells (placesHeld).
func (w *WaitingList) withPlaces(st *memory.Store, in mcpserver.Sending, q Queued) (Queued, error) {
	salt, err := w.salt()
	if err != nil {
		return Queued{}, err
	}
	places, err := placesHeld(st, salt, in, q)
	if err != nil {
		return Queued{}, err
	}
	q.Touches = append(q.Touches, places...)
	slices.Sort(q.Touches)
	q.Touches = slices.Compact(q.Touches)
	return q, nil
}

func (r run) named(request json.RawMessage) ([]string, error) {
	req, herr := host.Decode(request)
	if herr != nil {
		return nil, refusal{herr}
	}
	st := r.file.Store()
	defer st.Close()
	named, err := mcpserver.NewTools(st, mcpserver.Options{}).Named(req.Name, req.Args)
	if err != nil && memory.Fault(err) == nil {
		err = refusal{&host.Error{Code: host.CodeTool, Name: req.Name, Message: err.Error()}}
	}
	return named, err
}

// fill works out what the write of q left (Queued.Mine and Undoes) by running it as its writer's own on the file, of which
// nothing is left there. at is where the replica is.
//
// 사본이 쓴 때의 자리에 그대로면 이 파일이 쓴 쪽이 보던 것이라, 바탕에 없던 기억도 본 것이다. 그새 움직였으면 본 적 없는 것이 섞여
// 있다: 바탕에 없는 기억은 결과에서도 빼 서버가 갈라짐으로 다루게 하고, 바탕에 있는 기억은 이 쓰기가 바꾼 것만 처음 바탕에 옮긴다.
// 바탕에 없어도 이 컴퓨터가 쓴 그대로인 기억(own)은 본 것이다: 앞의 줄을 못 돌린 채 이 줄을 받았을 뿐이다.
func (r run) fill(q Queued, at memory.Position) (Replay, error) {
	var aside []string // 치워 둘, 쓴 쪽이 본 적 없는 기억
	for {
		answer, l, touches, err := r.trial(q, aside)
		if err != nil {
			return Replay{}, err
		}
		same := at == q.At
		own := map[string]bool{}
		for id, found := range l.Seen {
			if _, had := q.Seen[id]; !had && !same {
				if own[id], err = r.own(q.Device, id, found.Content); err != nil {
					return Replay{}, err
				}
			}
		}
		into := answerMemory(answer)
		if _, seen := q.Seen[into]; q.Memory != "" && into != q.Memory && !seen && !same && !own[into] && !slices.Contains(aside, into) {
			// 제목이 같은 남의 새 기억에 합쳐졌다. 쓴 쪽에는 없던 기억이니 새 기억이 된 것으로 다시 돌린다.
			aside = append(aside, into)
			continue
		}
		seen, ours, mine := map[string]memory.Basis{}, map[string]memory.Basis{}, map[string]memory.Content{}
		for id, left := range l.Mine {
			found, was := l.Seen[id]
			if basis, had := q.Seen[id]; had {
				mine[id] = memory.Carry(basis.Content, found.Content, left)
				continue
			}
			if !was { // 이 쓰기가 만든 것이다
				mine[id] = left
			} else if same {
				seen[id], mine[id] = found, left
			} else if own[id] {
				ours[id], mine[id] = found, left
			}
		}
		if len(mine) == 0 { // 비면 보낼 때 빠져, 서버가 결과가 없는 것으로 본다
			for id, basis := range q.Seen {
				mine[id] = basis.Content
			}
		}
		if seen, err = timesIn(r.replica, seen); err != nil {
			return Replay{}, err
		}
		if ours, err = timesIn(r.replica, ours); err != nil {
			return Replay{}, err
		}
		re := Replay{Turn: q.Turn, At: at, Seen: seen, Own: ours, Mine: mine, Undoes: l.Undone, Touches: touches, Answer: answer}
		if q.Memory != "" && into != q.Memory {
			re.Subject = into
		}
		full := q
		full.Seen, full.Mine, full.Undoes = maps.Clone(q.Seen), mine, l.Undone
		if full.Seen == nil {
			full.Seen = map[string]memory.Basis{}
		}
		maps.Copy(full.Seen, seen)
		maps.Copy(full.Seen, ours)
		if size, err := bodySize(full); err != nil {
			return Replay{}, err
		} else if size > cloudapi.MaxBody {
			return Replay{}, refusal{tooBig(q)}
		}
		return re, nil
	}
}

// own says whether the file has the memory id, which it holds as found, only as the connection device wrote it: a line of the list
// left it so, or no other connection ever changed it.
func (r run) own(device, id string, found memory.Content) (own bool, err error) {
	if left, ok := r.left[id]; ok {
		a, aerr := json.Marshal(left) // 목록에 적혔던 것은 빈 묶음이 nil이다
		b, berr := json.Marshal(found)
		if err := errors.Join(aerr, berr); err != nil || bytes.Equal(a, b) {
			return err == nil, err
		}
	}
	st := r.file.Store()
	defer st.Close()
	err = st.DB().QueryRow(`SELECT count(*)>0 AND count(*)=count(*) FILTER (WHERE connection=?) FROM ledger WHERE instr(targets||before, ?)>0`,
		memory.DeviceConnection(device), id).Scan(&own)
	return own, err
}

// trial runs q as its writer's own on the file, from which aside are put away, and throws away all that it writes. The revert of
// a session deals only with the changes its writer had of the session (Queued.Touches).
func (r run) trial(q Queued, aside []string) (answer json.RawMessage, l *memory.Late, touches []string, err error) {
	known, err := json.Marshal(q.Touches)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := r.lookUp(); err != nil { // 무를 것을 읽어 두지 않게 해 보기 전에 읽는다
		return nil, nil, nil, err
	}
	var ran error
	if err := r.file.Try(func() error {
		st := r.file.Store()
		for _, id := range aside { // 무를 것이라 기억의 규칙을 거치지 않는다
			_, werr := st.DB().Exec(`UPDATE memories SET state=? WHERE id=?`, memory.StateRemoved, id)
			ran = errors.Join(ran, werr)
		}
		if session := q.revertedSession(); session != "" { // 쓴 뒤에 받은 같은 세션의 변경은 쓴 쪽이 본 적 없다: 이 세션의 것이 아닌 것으로 둔다
			_, werr := st.DB().Exec(`UPDATE ledger SET session='' WHERE session=? AND id NOT IN (SELECT value FROM json_each(?))`, session, string(known))
			ran = errors.Join(ran, werr)
		}
		if ran = errors.Join(ran, st.Close()); ran == nil {
			answer, l, touches, ran = r.firstAfter(q, aside)
		}
		return nil // 거절은 여기서 알리지 않는다: 무르지 못한 오류에 섞이면 상한 파일에 다음 줄을 돌린다
	}); err != nil {
		return nil, nil, nil, err
	}
	return answer, l, touches, ran
}

// answerMemory is the id of the memory in the answer of a save or an update, "" when it has none.
func answerMemory(answer json.RawMessage) string {
	var out struct {
		Memory struct {
			ID string `json:"id"`
		} `json:"memory"`
	}
	_ = json.Unmarshal(answer, &out)
	return out.Memory.ID
}

// serverTimes is seen with the times of the server (memory.Basis.At): when the replica has the memory changed, 0 for one the
// server has not given a time to. What a write not sent yet did to a memory has the time of this computer, and the server looks
// for the text both sides knew by it.
func (s sender) serverTimes(seen map[string]memory.Basis) (map[string]memory.Basis, error) {
	r, _, err := memory.OpenRead(s.DB())
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return timesIn(r, seen)
}

// timesIn is sender.serverTimes by the replica r.
func timesIn(r *memory.Store, seen map[string]memory.Basis) (map[string]memory.Basis, error) {
	out := map[string]memory.Basis{}
	for id, basis := range seen {
		m, err := r.Get(id)
		if err != nil && !errors.Is(err, memory.ErrNotFound) {
			return nil, err
		}
		basis.At = m.UpdatedAt
		out[id] = basis
	}
	return out, nil
}

// whole says whether the line says what its write left, so that the server can put it together with what others wrote.
func (q Queued) whole() bool {
	return len(q.Mine) > 0 && (len(q.Undoes) > 0 || q.revertedSession() == "")
}

// fill makes the file with the line q filled (run.fill) and gives the line as it is then. The error refuses the write
// (refusedBy), is errMoved when the line is no longer the one to send, or says that the file cannot be made.
func (s sender) fill(ctx context.Context, w *WaitingList, q Queued) (Queued, error) {
	unlock, err := s.holdAhead(aheadWait)
	if err != nil {
		return Queued{}, err
	}
	defer unlock()
	_, refused, err := s.make(ctx, w, q.Device)
	if err != nil {
		return Queued{}, err
	}
	if why := refused[q.Seq]; why != nil {
		return Queued{}, refusal{why}
	}
	now, ok, err := w.Get(q.Seq)
	if err == nil && (!ok || now.State != StateWaiting || !now.whole()) {
		err = errMoved
	}
	return now, err
}

// fillInTime is fill for a write whose caller waits, until the call has to end (sender.until), whatever is left of ctx, which
// bounds the request.
func (s sender) fillInTime(ctx context.Context, w *WaitingList, q Queued) (Queued, error) {
	if !s.until.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(context.WithoutCancel(ctx), s.until)
		defer cancel()
	}
	return s.fill(ctx, w, q)
}

// addAhead runs the call in on the file as this device's own and puts it in the list with what it saw and left. The error is a
// refusal of the tools or of the list, with nothing kept; errNoAhead wraps why the file cannot be made or written.
func (s sender) addAhead(ctx context.Context, w *WaitingList, a Account, in mcpserver.Sending) (Added, error) {
	unlock, err := s.holdAhead(aheadWait)
	if err != nil {
		return Added{}, noAhead(err)
	}
	defer unlock()
	now, err := s.upToDate(ctx, w, a.Device)
	if err != nil {
		return Added{}, noAhead(err)
	}
	path := filepath.Join(string(s.Dir), now.File)
	st, _, err := memory.OpenRead(path)
	if err != nil {
		return Added{}, noAhead(err)
	}
	q, _, err := s.lineOf(a, in, st, now.at())
	st.Close()
	if err != nil {
		return Added{}, err
	}
	if was, err := s.takes(w, q); err != nil || was.Existing { // 줄이 못 될 쓰기는 돌리지 않는다
		return was, err
	}
	// 돌린 것이 줄이 되기 전에 꺼지면 이 파일에는 어느 줄에도 없는 쓰기가 남는다: 다음에 새로 만들게 먼저 적어 둔다.
	open := now
	open.Rev = unfinished
	if err := s.writeJSON(s.aheadPath(), open); err != nil {
		return Added{}, noAhead(err)
	}
	added, err := s.runAndAdd(w, path, q)
	if err != nil || added.Existing {
		s.takeOff(ctx, w, now, q)
		return added, err
	}
	if added.Rev == now.Rev+1 { // 아니면 그사이 목록이 바뀌었다
		now.Rev = added.Rev
		_ = s.writeJSON(s.aheadPath(), now) // 적지 못하면 다음에 새로 만든다
	}
	return added, nil
}

// noAhead is errNoAhead for why.
func noAhead(why error) error {
	return i18n.Errorf("cloud.err.unreachable_why", errNoAhead, why)
}

// runAndAdd is addAhead of q on the file at path. After an error the write may be in the file.
func (s sender) runAndAdd(w *WaitingList, path string, q Queued) (Added, error) {
	r, err := s.runOn(w, path, false)
	if err != nil {
		return Added{}, noAhead(err)
	}
	answer, l, touches, err := r.first(q)
	err = cmp.Or(err, r.file.Close())
	if why := refusedBy(err); why != nil {
		return Added{}, why
	} else if err != nil {
		return Added{}, noAhead(err)
	}
	if q.Seen, err = s.serverTimes(l.Seen); err != nil {
		return Added{}, noAhead(err)
	}
	q.Mine, q.Undoes, q.Answer = l.Mine, l.Undone, answer
	q.Touches = append(q.Touches, touches...)
	slices.Sort(q.Touches)
	q.Touches = slices.Compact(q.Touches)
	if into := answerMemory(answer); q.Memory != "" && into != "" {
		q.Subject = into
	}
	s.pause(stopRan)
	return s.add(w, q)
}

// takeOff has the file that now names not read with the write q in it, which was run on it and became no line: its caller was told
// that it is not saved. The caller holds ahead.lock.
//
// 새로 만들지도 못하면 ahead.json을 지운다. 그동안 앞의 줄들이 보이지 않지만 목록에는 있고, 다음 받기나 쓰기가 다시 만든다.
func (s sender) takeOff(ctx context.Context, w *WaitingList, now ahead, q Queued) {
	st, _, err := memory.OpenRead(filepath.Join(string(s.Dir), now.File))
	if err == nil {
		there, aerr := applied(st, q.Op)
		if err = errors.Join(aerr, st.Close()); err == nil && !there { // 거절되거나 실패한 쓰기는 파일에 아무것도 남기지 않는다
			_ = s.writeJSON(s.aheadPath(), now)
			return
		}
	}
	remake, cancel := context.WithTimeout(context.WithoutCancel(ctx), aheadWait)
	defer cancel()
	if _, _, err := s.make(remake, w, q.Device); err != nil {
		_ = os.Remove(s.aheadPath())
	}
}

// applied says whether st holds the write op.
func applied(st *memory.Store, op string) (bool, error) {
	defer func(was *memory.Late) { st.Late = was }(st.Late)
	st.Late = &memory.Late{Op: op}
	_, _, there, err := st.Applied()
	return there, err
}

// takes is what add would say of q now, without adding it: the line of its key, or why there is no room for it.
func (s sender) takes(w *WaitingList, q Queued) (Added, error) {
	size, err := bodySize(q)
	if err != nil {
		return Added{}, err
	}
	if size > cloudapi.MaxBody {
		return Added{}, tooBig(q)
	}
	return w.Takes(q)
}

// add is WaitingList.Add of q with its size.
func (s sender) add(w *WaitingList, q Queued) (Added, error) {
	size, err := bodySize(q)
	if err != nil {
		return Added{}, err
	}
	q.asOf = s.asOf
	added, err := w.Add(q, size)
	if errors.Is(err, ErrWaitingTooBig) {
		err = tooBig(q)
	}
	if err == nil && !added.Existing {
		s.pause(stopAdded)
	}
	return added, err
}
