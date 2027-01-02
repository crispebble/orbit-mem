package cloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptrace"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// callWait is how long one call of a write tool takes at most, with what it waits for: the server, the locks, and running the
// write here (tests change it).
var callWait = 4500 * time.Millisecond

// writeWait is how long a person's delete waits for its answer (tests shorten it).
var writeWait = 10 * time.Second

// ErrSavedThere is a save that is not kept on this device because the server has it already.
var ErrSavedThere = i18n.Err("cloud.err.saved_there")

// notConnected is the error of a request that no server got: there was no connection to send it on.
type notConnected struct{ error }

func (e notConnected) Unwrap() error { return e.error }

// post is do of a request with a body, whose error is notConnected when nothing can have come of it.
func (c Client) post(ctx context.Context, path string, in, out any) error {
	var reached atomic.Bool // 이어진 다음에 끊기면 서버가 받았을 수 있다
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { reached.Store(true) }})
	err := c.do(ctx, http.MethodPost, path, in, out)
	if errors.Is(err, ErrUnreachable) && !reached.Load() {
		return notConnected{err}
	}
	return err
}

// Write sends one write of the list. An error says that the server did not say what became of it, and then the same WriteIn
// may be sent again; ErrUnauthorized and mcpserver.ErrReadOnly are the server's refusal of the connection, and a
// *cloudapi.Error its refusal of the request, both before it looked whether it has the write.
func (c Client) Write(ctx context.Context, in cloudapi.WriteIn) (cloudapi.WriteOut, error) {
	return c.late(ctx, cloudapi.PathWrite, in)
}

// late is Write of any late write: body is what path takes, and is answered with a cloudapi.WriteOut.
func (c Client) late(ctx context.Context, path string, body any) (out cloudapi.WriteOut, err error) {
	if err := c.post(ctx, path, body, &out); err != nil {
		return cloudapi.WriteOut{}, ofRequest(err)
	}
	if out.Outcome == "" && !out.Retry && out.Error == nil { // 다른 것이 200과 JSON으로 답했다. 거절로 읽으면 쓰기가 사라진다
		return cloudapi.WriteOut{}, ErrNotServer
	}
	return out, nil
}

// Forget deletes memories of the account's space for good.
func (c Client) Forget(in cloudapi.ForgetIn) (out cloudapi.ForgetOut, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	err = c.post(ctx, cloudapi.PathForget, in, &out)
	if _, never := errors.AsType[notConnected](err); never {
		return out, i18n.Errorf("cloud.err.unreachable_why", ErrNotSent, err)
	}
	if errors.Is(err, ErrUnreachable) {
		return out, i18n.Errorf("cloud.err.unreachable_why", ErrUnsure, err)
	}
	return out, err
}

// Space is the account's space for the tools and the recall, false on a device that is not connected.
func (d Dir) Space() (mcpserver.Cloud, bool) {
	a, ok, err := d.Account()
	if err == nil && !ok {
		return mcpserver.Cloud{}, false
	}
	out := mcpserver.Cloud{DB: d.DB(), Device: a.Device, Name: a.URL, Broken: err}
	choice, err := d.Choice()
	if out.Broken == nil {
		out.Broken = err
	}
	if out.Broken != nil {
		out.Fresh = func() bool { return false } // 어디까지 서버의 것인지 모른다
		return out, true
	}
	began := sync.OnceValue(time.Now) // 이 부름이 서버를 처음 찾은 때. 묻기, 받기, 보내기가 한 번의 부름의 시간을 나눠 쓴다
	takes := func(c *mcpserver.Cloud, chosen Choice) {
		c.Takes = chosen.Takes
	}
	if out.ReadOnly = d.readOnly(a); out.ReadOnly { // 고른 것은 파일에 두고, 읽기 전용인 동안에는 아무것도 서버에 두지 않는다
		takes(&out, Choice{})
		out.Confirm = func() (mcpserver.Cloud, bool) {
			began()
			if d.confirm(a) {
				return out, false
			}
			now := out
			now.ReadOnly, now.Confirm = false, nil
			takes(&now, choice)
			return now, true
		}
	} else {
		takes(&out, choice)
	}
	out.Sent = func(key string) error { return d.saved(a.Device, key) }
	out.Open = d.OpenView
	out.Early, out.Settled = d.Early, d.SettleEarly
	if !out.ReadOnly { // 읽기 전용이면 정리가 서버의 기억을 바꾸지 않는다: 받기를 기다릴 까닭이 없다
		out.Fresh = func() bool { return d.fresh(choice) }
	}
	out.Send = func(in mcpserver.Sending) (json.RawMessage, error) {
		s := newSender(d)
		s.until = began().Add(callWait)
		return s.write(a, in)
	}
	out.Learn = func(in memory.LearnSending) (memory.LearnSent, error) { return newSender(d).learn(a, in) }
	out.LearnMax = learnMax
	out.Sync = func() error {
		if d.away() { // 방금 닿지 못했다. 또 기다려도 같다
			return ErrUnreachable
		}
		ctx, cancel := context.WithDeadline(context.Background(), began().Add(toolWait))
		defer cancel()
		_, err := d.Sync(ctx, toolWait)
		return err
	}
	return out, true
}

// saved says why a save with the caller's key must not be kept on this device: ErrSavedThere, ErrUnsure when the server may
// have it or will get it, nil when it does not have it.
//
// 지키는 문장: 부른 쪽이 준 한 멱등 키는 두 곳(계정의 공간, 이 기기)을 통틀어 한 번만 저장된다. 서버 안에서는 서버가, 이 기기 안에서는
// 로컬 DB가 지킨다. 둘 사이는 보낼 목록이 지킨다: 서버로 가는 저장은 보내기 전에 줄이 되고, 서버가 적지 않았다고 분명할 때만 줄이
// 없어지거나 거절됨이 된다. 반대 방향(이 기기에 저장한 키를 서버에 보내지 않는 것)은 저장 도구가 로컬 DB를 보고 지킨다.
func (d Dir) saved(device, key string) error {
	if key == "" || !exists(d.WaitingDB()) {
		return nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	switch q, ok, err := w.keyed(w.db, device, keyHash(key)); {
	case err != nil || !ok:
		return err
	case q.State == StateWaiting:
		return ErrUnsure
	}
	return ErrSavedThere
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// write runs a write tool in the space: the write is put in the list and sent from there. One that the server did not answer
// stays in the list and is answered with what it does here, marked as not sent yet (unsent); after an error nothing of the
// write is left, but for ErrUnsure, which says that it may be, and ErrQueued, which says that it is.
func (s sender) write(a Account, in mcpserver.Sending) (json.RawMessage, error) {
	w, err := s.open()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	if err := s.takesWrites(a.Device); err != nil { // 넣을 때 다시 본다
		return nil, err
	}
	if s.until.IsZero() {
		s.until = time.Now().Add(callWait)
	}
	// 서버를 기다린 뒤에도 이 컴퓨터에서 돌려 볼 시간을 남긴다.
	ctx, cancel := context.WithDeadline(context.Background(), earlier(time.Now().Add(toolWait), s.until.Add(-aheadWait)))
	defer cancel()
	if in.Key != "" { // 바탕을 구하기 전에 본다: 이미 간 저장은 사본이 없어도 답한다
		if was, ok, err := w.ByKey(a.Device, in.Key, in.ArgsHash); err != nil {
			return nil, err
		} else if ok {
			return s.again(ctx, a, w, was, in)
		}
	}
	added, err := s.put(ctx, w, a, in)
	if err != nil {
		return nil, err
	}
	if added.Existing { // 그사이 다른 프로세스가 같은 키를 넣었다
		return s.again(ctx, a, w, added.Line, in)
	}
	return s.sendOrKeep(ctx, w, a, added.Line)
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// put adds the call in to the list. When the server has every write of a tool and is not known to be out of reach, what the
// write leaves is the server's to say; else the write is run here first, over those that wait.
func (s sender) put(ctx context.Context, w *WaitingList, a Account, in mcpserver.Sending) (added Added, err error) {
	for range aheadTries {
		asOf, err := w.erasures()
		if err != nil {
			return Added{}, err
		}
		s.asOf = &asOf
		if added, err = s.putAsOf(ctx, w, a, in); !errors.Is(err, errErased) { // 본 글이 그사이 아주 지워졌을 수 있다
			return added, err
		}
	}
	return Added{}, ErrTurned
}

// putAsOf is put from what is read after s.asOf; errErased when that may hold the text of a memory deleted for good meanwhile.
func (s sender) putAsOf(ctx context.Context, w *WaitingList, a Account, in mcpserver.Sending) (Added, error) {
	waits, err := w.unheld(a.Device)
	if err != nil {
		return Added{}, err
	}
	if !waits && !w.away() {
		replica, at, err := s.replica(ctx)
		if err != nil {
			return Added{}, err
		}
		q, missing, err := s.lineOf(a, in, replica, at)
		if err == nil && missing {
			// 다른 기기가 방금 만든 것일 수 있다. 없는 채로 보내면 서버에는 본 적 없는 기억이다.
			if _, serr := s.receive(ctx, 0); serr == nil {
				replica.Close()
				if replica, at, err = s.replica(ctx); err != nil {
					return Added{}, err
				}
				q, _, err = s.lineOf(a, in, replica, at)
			}
		}
		if err == nil { // 보내다 끊기면 채우지 못한 채 남는다. 그 뒤에 쓴 것이 이 줄보다 먼저 나가지 않아야 한다
			q, err = w.withPlaces(replica, in, q)
		}
		replica.Close()
		if err != nil {
			return Added{}, err
		}
		if !w.away() {
			return s.add(w, q)
		}
	}
	if s.position() == (memory.Position{}) { // 받은 것이 없으면 무엇을 고치는지 모른다
		return Added{}, i18n.Errorf("cloud.err.unreachable_why", ErrNotSent, ErrUnreachable)
	}
	run, cancel := context.WithDeadline(context.Background(), earlier(time.Now().Add(aheadWait), s.until))
	defer cancel()
	added, err := s.addAhead(run, w, a, in)
	if errors.Is(err, errNoAhead) {
		return s.addUnrun(w, a, in, err)
	}
	return added, err
}

// addUnrun adds the call in without running it, which why says cannot be done now: with what this device has of the memories
// it names and may write over. An undo is refused: what it would undo cannot be told. So is, with errUnread, a write to a
// memory that an earlier write of this device dealt with, when what is read here does not hold that one.
func (s sender) addUnrun(w *WaitingList, a Account, in mcpserver.Sending, why error) (Added, error) {
	if edit, ok := in.Args.(mcpserver.UpdateIn); in.Name == "memory_revert" || ok && edit.Version != 0 {
		return Added{}, why
	}
	for until := earlier(time.Now().Add(aheadWait), s.until); ; time.Sleep(20 * time.Millisecond) {
		q, err := s.unrunLine(w, a, in)
		switch {
		case err == nil:
			return s.add(w, q)
		case !errors.Is(err, errMoved):
			return Added{}, err
		case time.Now().Before(until):
		case errors.Is(err, errUnread):
			return Added{}, errUnread
		default:
			return Added{}, why
		}
	}
}

// unrunLine is the line of the call in, made on what this device reads now. It is errMoved when that is worth another look: the file
// changed meanwhile, or another process is running a write on it.
//
// 부른 쪽이 읽는 것이 바탕이다. 그것이 제 앞의 쓰기를 담지 않았으면 바탕이 될 수 없다: 앞의 변경 전의 글을 본 것으로 적으면, 그 글로
// 되돌려 고친 것은 바꾼 것이 없는 고침이 되어 사라지고, 다른 글로 고친 것은 제 글끼리 갈라진다.
func (s sender) unrunLine(w *WaitingList, a Account, in mcpserver.Sending) (Queued, error) {
	lines, err := w.List(a.Device, StateWaiting, StateSent) // 화면보다 먼저 읽는다: 그사이 사본에 담긴 줄은 아래에서 다시 본다
	if err != nil {
		return Queued{}, err
	}
	was, _ := s.ahead()
	open, busy := s.OpenView, was.Rev == unfinished
	moved := busy && was.at() != s.position()
	if busy && !moved { // 줄이 아닌 쓰기가 그 파일에 있을 수 있다. 사본이 같은 자리면, 남의 글은 부른 쪽이 읽던 그대로다
		open = func() (*memory.Store, memory.SchemaInfo, error) { return memory.OpenRead(s.DB()) }
	}
	st, _, err := open()
	if err != nil {
		return Queued{}, err
	}
	defer st.Close()
	at, err := st.ReplicaPosition() // 사본의 지금 자리가 아니다: 사본이 이 화면보다 앞서 있으면, 그사이 받은 것은 본 적이 없다
	if err != nil {
		return Queued{}, err
	}
	q, _, err := s.lineOf(a, in, st, at)
	if err != nil {
		return Queued{}, err
	}
	unread, err := s.unread(lines, q, st)
	if err != nil {
		return Queued{}, err
	}
	if moved { // 사본에는 부른 쪽이 읽지 못한 남의 글이 있다. 그 파일을 바탕으로 하되, 줄이 아닌 쓰기가 바꾼 기억은 가린다
		if stray, err := s.stray(lines, q, st); err != nil {
			return Queued{}, err
		} else if stray {
			return Queued{}, errMoved
		}
	}
	if q, err = w.withPlaces(st, in, q); err != nil {
		return Queued{}, err
	}
	if now, _ := s.ahead(); (!busy || moved) && now != was {
		return Queued{}, errMoved
	}
	if unread && busy { // 그 파일이 다 되면 담겨 있을 수 있다
		return Queued{}, errors.Join(errMoved, errUnread)
	} else if unread {
		return Queued{}, errUnread
	}
	q.Seen, err = s.serverTimes(q.Seen)
	return q, err
}

// unread says whether this device made a change, before q, to a memory that q names, and st does not hold it: a line of lines, or a
// line that went from the list, when st is older than the replica.
//
// 담았는지는 줄의 op로 본다. 결과를 채운 줄도 그 파일을 가리키기 전에 꺼졌으면 읽는 것에는 없다.
func (s sender) unread(lines []Queued, q Queued, st *memory.Store) (bool, error) {
	ops := []string{}
	for _, l := range lines {
		if l.Kind == KindTool && slices.ContainsFunc(l.Touches, func(id string) bool { return slices.Contains(q.Touches, id) }) {
			ops = append(ops, l.Op)
		}
	}
	if q.At != s.position() {
		r, _, err := memory.OpenRead(s.DB())
		if err != nil {
			return false, err
		}
		defer r.Close()
		received, err := changesBy(r, q.Device, q.Touches)
		if err != nil {
			return false, err
		}
		ops = append(ops, received...)
	}
	for _, op := range ops {
		if there, err := applied(st, op); err != nil || !there {
			return err == nil, err
		}
	}
	return false, nil
}

// stray says whether st holds a change by this device, to a memory that q names, which is neither of lines nor in the replica: a
// write that did not become a line.
func (s sender) stray(lines []Queued, q Queued, st *memory.Store) (bool, error) {
	ops, err := changesBy(st, q.Device, q.Touches)
	if err != nil {
		return false, err
	}
	r, _, err := memory.OpenRead(s.DB())
	if err != nil {
		return false, err
	}
	defer r.Close()
	for _, op := range ops {
		if slices.ContainsFunc(lines, func(l Queued) bool { return l.Op == op }) {
			continue
		}
		if received, err := applied(r, op); err != nil || !received {
			return err == nil, err
		}
	}
	return false, nil
}

// changesBy are the writes (Queued.Op) of the connection device that changed one of ids, as far as r has them.
func changesBy(r *memory.Store, device string, ids []string) (ops []string, err error) {
	of, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return column1(r, `SELECT DISTINCT ifnull(json_extract(nullif(l.notes,''),'$.'||?), l.id) FROM ledger l, json_each(l.targets) t
		WHERE l.connection=? AND t.value IN (SELECT value FROM json_each(?))`, memory.NoteOp, memory.DeviceConnection(device), string(of))
}

// column1 are the values of a query of st that gives one text a row.
func column1(st *memory.Store, query string, args ...any) (out []string, err error) {
	rows, err := st.DB().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// sendOrKeep has the waiting line q sent, unless it cannot be now, and answers for it.
//
// 지킬 문장: 오류라고 답했으면 그 쓰기는 적용되지 않았고 앞으로도 적용되지 않는다. 오류로 들은 쪽은 같은 것을 다시 쓴다. 그래서 목록을 읽거나
// 적지 못한 것은 이 쓰기의 오류로 답하지 않는다: 답을 받았으면 그 답을, 줄이 남아 있으면 아직 보내지 않았다고, 그것도 모르면 ErrUnsure를 준다.
func (s sender) sendOrKeep(ctx context.Context, w *WaitingList, a Account, q Queued) (json.RawMessage, error) {
	keeps, err := s.waitsForUnsent(w, q)
	if err != nil {
		return s.unsent(w, q)
	}
	readOnly := s.readOnly(a)
	if !w.away() && !(readOnly && keeps) {
		answer, err := s.finish(ctx, w, a, q, keeps)
		if !errors.Is(err, ErrQueued) {
			return answer, err
		}
		readOnly = s.readOnly(a)
	}
	if readOnly && !keeps { // 답이 없으면 아는 대로다: 이 연결은 쓰지 못한다
		if gone, err := takeBack(w, q, mcpserver.ErrReadOnly); err != nil || gone {
			return nil, cmp.Or(err, error(mcpserver.ErrReadOnly))
		}
		return nil, ErrUnsure
	}
	return s.unsent(w, q)
}

// takeBack ends the wait of the line q, whose caller gets the error why. It is false when an earlier send may have reached the
// server: a save, an edit or a report of the cleanup then stays in the list. An undo goes all the same: done later, it would
// take back what its caller was told is still there.
func takeBack(w *WaitingList, q Queued, why error) (bool, error) {
	gone, err := w.Withdraw(q.Seq, why.Error())
	if gone || err != nil || q.Subject != "" || q.Kind == KindLearn {
		return gone, unsureOf(err)
	}
	if _, err = w.Drop(q.Seq, why.Error()); errors.Is(err, ErrNotWaiting) {
		err = nil
	}
	return false, unsureOf(err)
}

// unsureOf is ErrUnsure for err, an error of the list that leaves it unknown whether a line of it is still sent; nil for none.
func unsureOf(err error) error {
	if err == nil {
		return nil
	}
	return i18n.Errorf("cloud.err.unreachable_why", ErrUnsure, err)
}

// waitsForUnsent says whether q changes a memory, or undoes a change, that itself waits to be sent.
func (s sender) waitsForUnsent(w *WaitingList, q Queued) (bool, error) {
	if q.Memory != "" || q.revertedSession() != "" {
		return false, nil
	}
	lines, err := w.List(q.Device, StateWaiting)
	return slices.ContainsFunc(lines, func(l Queued) bool {
		return l.Seq < q.Seq && l.Kind == KindTool && (l.Memory != "" && l.Memory == q.Subject || q.Subject == "" && slices.Contains(q.Touches, l.Op))
	}), err
}

// unsent answers for the line q, which stays in the list, with what the write does here.
func (s sender) unsent(w *WaitingList, q Queued) (json.RawMessage, error) {
	seq, why := q.Seq, error(nil)
	for range aheadTries {
		if over, answer, err := s.read(w, q.Device, seq); over || err != nil { // 그사이 다른 프로세스가 보냈다
			return answer, err
		}
		now, ok, err := w.Get(seq)
		if err != nil || !ok {
			return nil, cmp.Or(unsureOf(err), error(ErrNotWaiting))
		}
		if q = now; q.whole() && len(q.Answer) > 0 {
			return s.marked(w, q, q.Answer, true)
		}
		_, why = s.fillInTime(context.Background(), w, q)
		if refusal := refusedBy(why); refusal != nil {
			_, err := w.Drop(seq, refusal.Error())
			return nil, cmp.Or(unsureOf(err), refusal)
		}
		if why != nil && !errors.Is(why, errMoved) {
			break
		}
	}
	answer, err := s.plainAnswer(q)
	if err != nil { // 쓰기는 줄로 남았고, 답만 만들지 못했다
		return nil, i18n.Errorf("cloud.err.unreachable_why", ErrQueued, err)
	}
	if answer != nil {
		return s.marked(w, q, answer, false)
	}
	// 되돌리기다. 무엇이 되돌려지는지 말할 수 없다.
	if gone, err := takeBack(w, q, errNoAhead); gone || err != nil {
		return nil, cmp.Or(err, i18n.Errorf("cloud.err.unreachable_why", errNoAhead, cmp.Or(why, error(ErrUnreachable))))
	}
	return nil, ErrUnsure
}

// marked is answer with the words that say it is not sent yet (mcpserver.MemoryOut.Unsent). seen is false when the write is
// not in what this device reads.
func (s sender) marked(w *WaitingList, q Queued, answer json.RawMessage, seen bool) (json.RawMessage, error) {
	var out map[string]json.RawMessage
	if err := json.Unmarshal(answer, &out); err != nil {
		return nil, err
	}
	text := i18n.T("cloud.unsent")
	if !seen {
		text += " " + i18n.T("cloud.unsent.unseen")
	}
	// 닿지 못하는 동안에는 까닭이 그것이다. 닿는데도 기다리면 앞줄이 듣고 있는 까닭을 말한다(용량이 찼다).
	lines, _ := w.before(q) // 읽지 못하면 까닭을 더하지 않을 뿐이다
	if i := slices.IndexFunc(lines, func(l Queued) bool { return l.Why != "" }); i >= 0 && !w.away() {
		text += " " + i18n.T("cloud.unsent.behind", lines[i].Why)
	}
	var err error
	if out["unsent"], err = json.Marshal(text); err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// plainAnswer is the answer of a save or an edit that could not be run here: the memory with the words of the call. It is nil
// for any other write.
func (s sender) plainAnswer(q Queued) (json.RawMessage, error) {
	var call struct {
		Args mcpserver.UpdateIn `json:"args"` // 저장의 칸 이름도 같다
	}
	if q.Subject == "" || json.Unmarshal(q.Request, &call) != nil {
		return nil, nil
	}
	in := call.Args
	st, _, err := s.OpenView()
	if err != nil {
		return nil, err
	}
	defer st.Close()
	m, err := st.Get(q.Subject)
	if errors.Is(err, memory.ErrNotFound) {
		scope, _ := place.ScopeOf(in.AppliesTo)
		m = memory.Memory{ID: q.Subject, State: memory.StateCurrent, Version: 1, CreatedAt: q.MadeAt, UpdatedAt: q.MadeAt, Scope: scope, AppliesTo: in.AppliesTo}
	} else if err != nil {
		return nil, err
	}
	for to, from := range map[*string]*string{&m.Kind: in.Kind, &m.Title: in.Title, &m.Body: in.Body} {
		if from != nil {
			*to = *from
		}
	}
	for to, from := range map[*[]string]*[]string{&m.Tags: in.Tags, &m.Aliases: in.Aliases, &m.Tools: in.Tools} {
		if from != nil {
			*to = *from
		}
	}
	if q.Memory != "" {
		return json.Marshal(mcpserver.SaveOut{Saved: true, MemoryOut: mcpserver.MemoryOut{Memory: m, ChangeID: q.Op}})
	}
	return json.Marshal(mcpserver.MemoryOut{Memory: m, ChangeID: q.Op})
}

// again answers a save whose key the list has a line of, was.
func (s sender) again(ctx context.Context, a Account, w *WaitingList, was Queued, in mcpserver.Sending) (json.RawMessage, error) {
	if was.State == StateWaiting {
		return s.sendOrKeep(ctx, w, a, was)
	}
	if len(was.Answer) > 0 {
		_ = w.Taken(was.Seq) // 답은 얻었다
		return was.Answer, nil
	}
	// 답은 이미 읽어 갔다. 서버는 같은 op에 그 기억의 지금 모습으로 답한다. 닿지 못하면 이 컴퓨터가 아는 지금 모습이다.
	if w.away() {
		return s.savedAnswer(was)
	}
	req, err := request(in)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	out, err := s.Client(a).Write(ctx, cloudapi.WriteIn{Request: req, Person: in.Person, At: s.position(), Op: was.Op, Memory: was.Memory,
		MadeAt: cmp.Or(was.MadeAt, now), SentAt: now})
	if err == nil {
		_ = s.take(ctx, out.Changes)
		if answer := resultOf(out); answer != nil && out.Outcome == memory.LateAlready {
			return answer, nil
		}
	}
	return s.savedAnswer(was)
}

// savedAnswer answers a save the server has, was, from what this device reads.
func (s sender) savedAnswer(was Queued) (json.RawMessage, error) {
	st, info, err := s.OpenView()
	if err != nil || info.State != memory.SchemaOK {
		return nil, ErrSavedThere
	}
	defer st.Close()
	st.Late = &memory.Late{Op: was.Op}
	r, m, there, err := st.Applied()
	if err != nil || !there {
		return nil, ErrSavedThere
	}
	return json.Marshal(mcpserver.SaveOut{Saved: true, MemoryOut: mcpserver.MemoryOut{Memory: m, ChangeID: r.ChangeID}})
}

// finish has the waiting line q sent, by this process or by one that is sending already, and gives the answer. ctx bounds
// the wait for the lock and the first try together. ErrQueued says that the line waits on. keeps is own.keeps.
func (s sender) finish(ctx context.Context, w *WaitingList, a Account, q Queued, keeps bool) (json.RawMessage, error) {
	me := &own{seq: q.Seq, keeps: keeps}
	var did Drained
	var trouble error // 보내다 난 목록이나 잠금의 오류. 이 줄이 어떻게 됐는지는 말하지 않는다
	for {
		over, answer, err := false, json.RawMessage(nil), error(nil)
		look := func() { over, answer, err = s.read(w, a.Device, q.Seq) }
		held, failed := s.sending(0, func() (failed error) {
			if look(); !over { // 잠금을 쥐었던 프로세스가 이 줄도 보냈을 수 있다
				did, failed = s.drain(ctx, w, q.Device, me)
			}
			return failed
		})
		told := me.answer != nil || me.err != nil
		if !held || failed != nil && !told {
			look()
		}
		if over && !told {
			return answer, err
		}
		if trouble = failed; held || failed != nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, s.overheard(w, a, q, keeps, ErrBusy)
		case <-time.After(20 * time.Millisecond):
		}
	}
	switch {
	case me.answer != nil:
		if d := s.Dir; d.received() { // 답에 다 담기지 않았거나 사본이 그 앞에 있다: 방금 쓴 것이 보이게 받는다
			_, _ = d.receive(ctx, 0)
		}
		return me.answer, nil
	case me.err != nil:
		if now, ok, err := w.Get(q.Seq); trouble == nil || err == nil && !(ok && now.State == StateWaiting) {
			return nil, me.err
		}
		trouble = me.err // 받지 않는다는 답을 들었는데 줄을 지우지 못했다: 다음에 또 나간다
	}
	if trouble != nil {
		return nil, s.overheard(w, a, q, keeps, trouble)
	}
	why := cmp.Or(me.last, did.Away)
	if why == nil || isAway(why) || keeps && errors.Is(why, mcpserver.ErrReadOnly) {
		return nil, s.overheard(w, a, q, keeps, cmp.Or(why, ErrWaitsBehind))
	}
	// 이 연결로는 쓸 수 없다는 답이다(401, 읽기 전용).
	if gone, err := takeBack(w, q, why); gone || err != nil { // 앞의 줄이 그 답을 받았고 이 줄은 닿은 적이 없다
		return nil, cmp.Or(err, why)
	}
	if errors.Is(why, mcpserver.ErrReadOnly) || q.Subject == "" { // 앞선 시도가 닿았을 수 있다. 읽기 전용이라고 답하면 이 기기에 또 적는다
		_, _ = s.receive(ctx, 0) // 적혔는지 볼 수 있게 한다
		return nil, ErrUnsure
	}
	return nil, why
}

// overheard is the error of a call whose time is up before it heard of its line q: ErrQueued with why, the line waiting on. When
// another process sent the line meanwhile and heard that the server does not write it, or that the connection a cannot, the
// line is taken back and that is the error.
func (s sender) overheard(w *WaitingList, a Account, q Queued, keeps bool, why error) error {
	if s.left(a.Device) {
		return ErrListGone
	}
	now, ok, err := w.Get(q.Seq)
	if err != nil {
		return unsureOf(err)
	}
	said := now
	if w.justFaulted(now) { // 서버가 이 쓰기를 거절한 것이 아니라 실패한 것이다: 까닭이 있어도 줄은 기다린다
		said = Queued{}
	}
	if told := s.heard(a, said); ok && told != nil && !(keeps && errors.Is(told, mcpserver.ErrReadOnly)) && (now.Tries > q.Tries || s.heard(a, Queued{}) != nil) {
		if gone, _ := w.Withdraw(q.Seq, told.Error()); gone {
			return told
		}
	}
	return i18n.Errorf("cloud.err.unreachable_why", ErrQueued, why)
}

// heard is why the server does not write the waiting line q, as another process heard it: of the connection a, or of q. It is
// nil when that is not known. 목록에는 글만 남으므로, 연결에 대한 것은 연결의 파일이 말하는 종류로 돌려준다.
func (s sender) heard(a Account, q Queued) error {
	switch {
	case s.State().Error == ProblemUnauthorized || i18n.Says(q.Why, ErrUnauthorized):
		return ErrUnauthorized
	case s.readOnly(a) || i18n.Says(q.Why, mcpserver.ErrReadOnly):
		return mcpserver.ErrReadOnly
	case i18n.Says(q.Why, ErrChangedThere):
		return ErrChangedThere
	case q.Why != "":
		return errors.New(q.Why)
	}
	return nil
}

// left says that the connection device is being ended or changed, or was: what its list held may have been moved.
func (s sender) left(device string) bool {
	a, ok, err := s.Account()
	return err == nil && (!ok || a.Device != device) || !s.mayAdd()
}

// read gives what became of the line seq when it is over: another process sent it.
func (s sender) read(w *WaitingList, device string, seq int64) (over bool, answer json.RawMessage, err error) {
	q, ok, err := w.Get(seq)
	switch {
	case (err != nil || !ok) && s.left(device): // 연결을 끊으며 목록이 비었다
		return true, nil, ErrListGone
	case err != nil:
		return true, nil, unsureOf(err)
	case !ok: // 그 기억을 완전히 지웠다
		return true, nil, ErrNotWaiting
	case q.State == StateWaiting:
		return false, nil, nil
	case q.State == StateRefused:
		_, err := w.Drop(seq, q.Why)
		return true, nil, cmp.Or(err, gaveUpFor(errors.New(q.Why)))
	case len(q.Answer) == 0:
		return true, nil, ErrUnsure
	}
	_ = w.Taken(seq) // 답은 얻었다
	return true, q.Answer, nil
}

// lineOf is the call in as a line of the list: with ids of its own, and with what st, which is at, has of each memory of it.
// missing says that st does not have one of the memories the call names.
func (s sender) lineOf(a Account, in mcpserver.Sending, st *memory.Store, at memory.Position) (q Queued, missing bool, err error) {
	q = Queued{Op: memory.NewID("l-"), Device: a.Device, Kind: KindTool, Person: in.Person, MadeAt: s.now().UnixMilli(), Key: in.Key,
		ArgsHash: in.ArgsHash, At: at, Seen: map[string]memory.Basis{}}
	if in.Name == "memory_save" {
		q.Memory = memory.NewID("m-")
	}
	edit, _ := in.Args.(mcpserver.UpdateIn)
	// 읽은 버전은 이 기기가 보는 것과 견주고 요청에서는 뺀다: 서버의 번호는 그새 올랐을 수 있고, 갈라졌는지는 바탕(Seen)이 가린다.
	expected := edit.ExpectedVersion
	if edit.ID != "" {
		edit.ExpectedVersion = 0
		in.Args = edit
	}
	if q.Request, err = request(in); err != nil {
		return Queued{}, false, err
	}
	names, err := namesOf(st, in)
	if err != nil {
		return Queued{}, false, err
	}
	for _, id := range names {
		m, err := st.Get(id)
		if errors.Is(err, memory.ErrNotFound) {
			missing = true
			continue
		} else if err != nil {
			return Queued{}, false, err
		}
		if id == edit.ID && expected != 0 && m.Version != expected {
			return Queued{}, false, memory.ErrVersionConflict
		}
		q.Seen[id] = memory.Basis{Content: memory.ContentOf(m), At: m.UpdatedAt, Trust: m.Trust}
	}
	splits, err := st.OpenSplits(names)
	if err := memory.Fault(err); err != nil {
		return Queued{}, false, err
	} // 그 밖의 오류는 깨진 표시다: 본 적이 없으니 싣지 않고, 서버에서 열린 채로 남는다
	for _, id := range names {
		for _, split := range splits[id] {
			q.Splits = append(q.Splits, split.ID)
		}
	}
	q.Touches = append(names, q.Op)
	switch args := in.Args.(type) {
	case mcpserver.UpdateIn:
		q.Subject = args.ID
	case mcpserver.RevertIn:
		q.Touches = append(q.Touches, args.Change)
		if session := q.revertedSession(); session != "" { // 무엇이 되돌려지는지는 돌려 봐야 알지만(Undoes), 이 밖의 것은 아니다
			known, err := changesOf(st, session)
			if err != nil {
				return Queued{}, false, err
			}
			q.Touches = append(q.Touches, known...)
		}
	default:
		q.Touches = append(q.Touches, q.Memory)
		if q.Subject, err = mergedInto(st, in.Save); err != nil {
			return Queued{}, false, err
		}
		q.Subject = cmp.Or(q.Subject, q.Memory)
	}
	q.Touches = slices.DeleteFunc(q.Touches, func(id string) bool { return id == "" })
	return q, missing, nil
}

// changesOf are the ids of the changes session made, as far as st has them.
func changesOf(st *memory.Store, session string) ([]string, error) {
	return column1(st, `SELECT id FROM ledger WHERE session=? ORDER BY rowid`, session)
}

// replica opens the replica and says where it is. A device that has none yet gets the memories first, or as many as come in
// time: what the replica does not have of a memory the server finds missing (memory.LateUnseen).
func (s sender) replica(ctx context.Context) (*memory.Store, memory.Position, error) {
	if s.position() == (memory.Position{}) {
		_, err := s.receive(ctx, 0)
		if errors.Is(err, ErrUnreachable) && s.position() == (memory.Position{}) {
			return nil, memory.Position{}, i18n.Errorf("cloud.err.unreachable_why", ErrNotSent, err)
		}
		if err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrUnreachable) {
			return nil, memory.Position{}, err
		}
	}
	r, info, err := memory.OpenRead(s.DB())
	if errors.Is(err, fs.ErrNotExist) { // 다른 프로세스가 처음 받는 중이다
		return nil, memory.Position{}, errNotReceived
	} else if err != nil {
		return nil, memory.Position{}, err
	}
	if info.State != memory.SchemaOK {
		r.Close()
		return nil, memory.Position{}, memory.ErrReplicaSchema
	}
	at, err := r.ReplicaPosition() // 기억보다 먼저 읽는다: 그사이 받기가 돌면 바탕이 자리보다 새롭고, 그 반대는 없다
	if err != nil {
		r.Close()
		return nil, memory.Position{}, err
	}
	return r, at, nil
}

// namesOf are the memories the call in is about, as far as the replica r can tell: those it names, those a save may write over
// (memory.Store.SavesOver), and those that may have to give up a topic seat to an edit or an undo of another.
func namesOf(r *memory.Store, in mcpserver.Sending) ([]string, error) {
	args, err := json.Marshal(in.Args)
	if err != nil {
		return nil, err
	}
	names, err := mcpserver.NewTools(r, mcpserver.Options{}).Named(in.Name, args)
	if err != nil {
		return nil, err
	}
	var more []string
	switch args := in.Args.(type) {
	case mcpserver.SaveIn:
		if in.Save != nil {
			more, err = r.SavesOver(*in.Save)
		}
	case mcpserver.UpdateIn:
		if args.Kind != nil || args.Scope != "" || args.AppliesTo != "" || args.Version != 0 {
			more, err = sameTopic(r, []string{args.ID})
		}
	default:
		more, err = sameTopic(r, names)
	}
	names = append(names, more...)
	slices.Sort(names)
	return slices.Compact(names), err
}

// sameTopic are the current memories with a topic one of ids has, wherever they apply: which of them holds the seat a write
// moves a memory to is the server's to find out.
func sameTopic(r *memory.Store, ids []string) (out []string, err error) {
	topics := map[string]bool{}
	for _, id := range ids {
		if m, err := r.Get(id); err == nil && m.Topic != "" {
			topics[m.Topic] = true
		}
	}
	if len(topics) == 0 {
		return nil, nil
	}
	all, err := r.List()
	for _, m := range all {
		if m.State == memory.StateCurrent && topics[m.Topic] {
			out = append(out, m.ID)
		}
	}
	return out, err
}

// mergedInto is the memory the save in goes into because it has its title, "" for a new one.
func mergedInto(r *memory.Store, in *memory.SaveInput) (string, error) {
	if in == nil {
		return "", nil
	}
	titled := *in
	titled.Topic, titled.Supersedes, titled.Replaces = "", nil, "" // 제목 말고는 아무것도 대체하지 않는 저장이다
	over, err := r.SavesOver(titled)
	if err != nil || len(over) == 0 {
		return "", err
	}
	return over[0], nil
}

// bodySize is the size of the request that sends q, at most.
func bodySize(q Queued) (int, error) {
	const late = 1<<63 - 1 // 보내는 때와 자리는 아직 모른다: 가장 긴 수로 잰다
	_, body, err := bodyOf(q, memory.Position{Epoch: q.At.Epoch, Seq: late}, late)
	if err != nil {
		return 0, err
	}
	b, err := json.Marshal(body)
	return len(b), err
}

// request is in as a call of host contract 3.
func request(in mcpserver.Sending) (json.RawMessage, error) {
	args, err := json.Marshal(in.Args)
	if err != nil {
		return nil, err
	}
	req := host.Request{Contract: host.Contract, Name: in.Name, Args: args, Host: in.Host, Session: in.Session, IdempotencyKey: in.Key}
	if in.Trust != "" {
		req.Trust, _ = json.Marshal(in.Trust)
	}
	if in.Folder != nil {
		req.Where, _ = json.Marshal(host.WhereOf(*in.Folder))
	}
	if e := in.Evidence; e != nil {
		req.Evidence, _ = json.Marshal(host.Evidence{Rechecked: e.Rechecked, Hash: e.Hash})
	}
	return json.Marshal(req)
}

// ErrEraseBusy says that another process works on the writes that wait, or is stopped there, and did not let go of the list or of the file
// seen ahead in time: nothing was deleted here.
var ErrEraseBusy = i18n.Err("cloud.err.erase_busy")

// errReplicaLeft says that the server deleted memories and this device could not take that in.
var errReplicaLeft = i18n.Err("cloud.err.replica_left")

// TextLeft is the error of Forget when memories are deleted where they were kept, but files of this computer may still hold their
// text, for Err. Forgetting the same ones again deals with that.
type TextLeft struct{ Err error }

func (e *TextLeft) Error() string { return e.Err.Error() }

func (e *TextLeft) Unwrap() error { return e.Err }

// Forget deletes memories for good as plan sorted them (PlanForget): first plan.Local, which the server does not have,
// from the list and from what is seen ahead, then plan.Server, after the list was sent without the writes that deal with
// any of them. Nothing else sends the list meanwhile, so the text of a memory named here does not go to the server.
//
// Without an error the text of what was deleted is in no line, not in the replica and in no file seen ahead, nor in one made later.
// The answer names what was deleted, with an error too; a *TextLeft says that text of it may be left. Without a connection only
// plan.Local is dealt with: what was left when the connection was given up (Erasing).
func (d Dir) Forget(plan ForgetPlan, reason, quote string) (out cloudapi.ForgetOut, err error) {
	a, ok, err := d.Account()
	if err != nil {
		return out, err
	}
	if !ok {
		plan.Server = nil
	}
	if len(plan.Local)+len(plan.Server) == 0 {
		return out, nil
	}
	var asked []string // 서버에 지워 달라고 한 것
	var changes *memory.Changes
	forgotten := func(ids []string) {
		for _, id := range ids {
			if !slices.Contains(out.Forgotten, id) {
				out.Forgotten = append(out.Forgotten, id)
			}
		}
	}
	held, err := d.sending(leaveWait, func() (err error) {
		if len(plan.Local) > 0 {
			err := d.dropUnsent(plan.Local)
			if _, left := errors.AsType[*TextLeft](err); err == nil || left {
				forgotten(plan.Local)
			}
			if err != nil {
				return err
			}
		}
		there, left, err := d.stripGone(plan.Server)
		forgotten(there)
		if err != nil {
			return err
		}
		if len(left) == 0 {
			return nil
		}
		if err := d.markGone("", nil); err != nil { // 서버가 지운 것을 적어 둘 수 없으면 지워 달라고도 하지 않는다
			return err
		}
		// 목록을 먼저 보낸다: 지운 뒤에 나가는 줄은 지운 기억의 글을 다시 싣는다. 지울 기억을 다루는 줄은 보내지 않는다.
		if err := d.sendBut(a.Device, slices.Concat(left, plan.Local)); err != nil {
			return err
		}
		all, had, err := d.seenToForget(left)
		if err != nil {
			return err
		}
		did, err := d.Client(a).Forget(cloudapi.ForgetIn{IDs: left, Reason: memory.MaskSecrets(reason), Quote: memory.MaskSecrets(quote), At: d.position()})
		if err != nil {
			return err
		}
		forgotten(did.Forgotten)
		asked, out.Touched, changes = left, did.Touched, did.Changes
		epoch := d.position().Epoch
		if changes != nil && changes.Epoch != "" {
			epoch = changes.Epoch
		}
		// 여기부터 무엇이 막히든 다시 할 때 서버는 모르는 id라고 한다. 적지 못해도 지우기는 해 본다.
		_ = d.markGone(epoch, did.Forgotten)
		// 답의 바뀐 것을 넣기 전에 여기서 지운다: 직접 지운 것은 「버렸다」고 다시 알리지 않는다.
		return textLeft(d.erase(all, had, false, nil))
	})
	if err == nil && !held {
		err = ErrBusy
	}
	if len(out.Forgotten) == 0 {
		return out, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	if err == nil && len(asked) > 0 {
		err = d.take(ctx, changes)
	}
	if len(plan.Server) > 0 {
		if err == nil {
			err = d.takenIn(ctx, out.Forgotten)
		} else if has, herr := d.replicaHas(out.Forgotten); has || herr != nil { // 서버가 앞서 지운 것이 사본에 남은 채 다른 일이 막혔다
			err = textLeft(err)
		}
	}
	_ = newSender(d).refresh(ctx) // 만들지 못하면 다음 받기나 쓰기가 만든다
	return out, err
}

// textLeft is err of something done to what was deleted already.
func textLeft(err error) error {
	if _, ok := errors.AsType[*TextLeft](err); err == nil || ok {
		return err
	}
	return &TextLeft{err}
}

// takenIn has the replica without the memories ids, which the server deleted: it receives once more when it has one.
func (d Dir) takenIn(ctx context.Context, ids []string) error {
	is, err := d.replicaHas(ids)
	if err == nil && is {
		if _, err = d.receive(ctx, writeWait); err == nil {
			is, err = d.replicaHas(ids)
		}
	}
	if err == nil && is {
		err = errReplicaLeft
	}
	return textLeft(err)
}

// replicaHas says whether the replica has, or may have, one of the memories ids.
func (d Dir) replicaHas(ids []string) (bool, error) {
	st, info, err := memory.OpenRead(d.DB())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	defer st.Close()
	return info.State != memory.SchemaOK || slices.ContainsFunc(ids, st.Exists), nil // 읽지 못하는 사본에는 있을 수 있다
}

// markGone is WaitingList.markGone once the list is free, ErrEraseBusy when it does not get free. 목록이 없으면 적지 않는다: 지우기가 막힐
// 것도 없다.
func (d Dir) markGone(epoch string, ids []string) error {
	if !exists(d.WaitingDB()) {
		return nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	if err = whileBusy(func() error { return w.markGone(epoch, ids) }); errors.Is(err, ErrStripBusy) {
		err = ErrEraseBusy
	}
	return err
}

// Erasing are the memories that were deleted for good and whose text may still be in files of this computer: Forget could not finish
// (TextLeft), and finishes when it is asked again.
func (d Dir) Erasing() ([]string, error) {
	if !exists(d.WaitingDB()) {
		return nil, nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	return erasingIDs(w.db)
}

// stripGone receives what there is and tells those of ids that were deleted for good already, gone, from the others, left: the replica
// heard of it, or the server said so to this device (goneIDs) and the replica did not take that in. It takes the text of gone off the
// list and what is seen ahead, which could not be done then. 받는 것이 안 되면 모르는 것은 left다: 닿지 않는 것은 뒤의 보내기와 지우기가 말한다.
func (d Dir) stripGone(ids []string) (gone, left []string, err error) {
	if len(ids) == 0 { // 서버에 지울 것이 없으면 서버를 기다리지 않는다
		return nil, nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	_, received := d.receive(ctx, 0)
	st, info, err := memory.OpenRead(d.DB())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ids, nil
	} else if err != nil {
		return nil, nil, err
	}
	defer st.Close()
	if info.State != memory.SchemaOK {
		return nil, ids, nil
	}
	said, err := d.saidGone()
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		forgotten, err := st.IsForgotten(id, "")
		if err != nil {
			return nil, nil, err
		}
		if forgotten || slices.Contains(said, id) {
			gone = append(gone, id)
		} else {
			left = append(left, id)
		}
	}
	if len(left) == 0 && errors.Is(received, ErrEraseBusy) { // 받기가 방금 끝까지 기다렸다
		return gone, nil, textLeft(ErrEraseBusy)
	}
	return gone, left, textLeft(d.erase(gone, nil, false, nil))
}

// saidGone are those of goneIDs that the server of the replica deleted. 서버를 예전 사본으로 되살리면 epoch이 바뀌고 지운 기억도 돌아온다: 앞의
// 답은 그 서버의 것이 아니다.
func (d Dir) saidGone() (ids []string, err error) {
	if !exists(d.WaitingDB()) {
		return nil, nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	gone, err := goneIDs(w.db)
	if err != nil {
		return nil, err
	}
	epoch := d.position().Epoch
	for id, of := range gone {
		if of == epoch {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// sendBut sends the list but the lines that deal with any of the memories ids. It fails when the server cannot be reached
// or does not take writes of this connection. The caller holds send.lock.
func (d Dir) sendBut(device string, ids []string) error {
	if !exists(d.WaitingDB()) {
		return nil
	}
	s := newSender(d)
	s.hold = ids
	w, err := s.open()
	if err != nil {
		return err
	}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	drained, err := s.drain(ctx, w, device, nil)
	switch {
	case err != nil:
		return err
	case errors.Is(drained.Away, mcpserver.ErrReadOnly), errors.Is(drained.Away, ErrUnauthorized):
		return drained.Away
	case drained.Away != nil:
		return i18n.Errorf("cloud.err.unreachable_why", ErrNotSent, drained.Away)
	}
	return nil
}

// dropUnsent deletes memories the server does not have (erase). It is ErrUnsure, with nothing deleted, when one of them may be on
// the server by now. The caller holds send.lock.
func (d Dir) dropUnsent(ids []string) error {
	plan, err := d.PlanForget(ids)
	if err != nil {
		return err
	}
	if len(plan.Server)+len(plan.Unsure) > 0 {
		return ErrUnsure
	}
	all, had, err := d.seenToForget(ids)
	if err != nil {
		return err
	}
	return d.erase(all, had, false, nil)
}

// seenToForget is ids with the memories that would be deleted with them (memory.Store.ForgetSet), and what this device reads
// each of them to hold.
func (d Dir) seenToForget(ids []string) (all []string, had map[string]memory.Content, err error) {
	had = map[string]memory.Content{}
	st, info, err := d.OpenView()
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.State != memory.SchemaOK {
		if err == nil {
			st.Close()
		}
		return ids, had, nil
	} else if err != nil {
		return nil, nil, err
	}
	defer st.Close()
	if all, err = st.ForgetSet(ids); err != nil {
		return nil, nil, err
	}
	for _, id := range all {
		if c, ok := contentOf(st, id); ok {
			had[id] = c
		}
	}
	return all, had, nil
}

func contentOf(st *memory.Store, id string) (memory.Content, bool) {
	m, err := st.Get(id)
	if err != nil {
		return memory.Content{}, false
	}
	return memory.Content{Kind: m.Kind, Scope: m.Scope, Project: m.Project, Topic: m.Topic, Title: m.Title, Body: m.Body}, true
}

// stripWait is how long deleting waits for another process to let go of the list, and of the file seen ahead: longer than running one
// line, or writing the finished file to the disk, takes (tests shorten it).
var stripWait = 10 * time.Second

// erase takes the text of the memories ids, deleted for good, out of the list (WaitingList.Strip) and removes what is seen ahead; then,
// when set, is what takes them out of the replica. had is what this device read each of them to hold. tell has a notice say how many
// writes that were not sent went with them (NoticeDropped). The caller holds no lock that comes after ahead.lock.
//
// After ErrEraseBusy nothing was changed. After *TextLeft the lines are without the text and the file of the list may not be. 그 이름은
// 목록에 남아(Erasing) 다시 부르면 마저 지운다.
//
// 모두 ahead.lock을 쥐고 한다. 먼저 쥐고 만들던 것은 쥐기 전에 그만두거나 여기서 지워지고, 나중에 쥐는 쪽은 글이 빠진 것을 읽는다. 잠금 없이
// 줄을 적는 쪽은 번호로 거른다(Queued.asOf).
func (d Dir) erase(ids []string, had map[string]memory.Content, tell bool, then func() error) error {
	if then == nil {
		then = func() error { return nil }
	}
	if len(ids) == 0 {
		return then()
	}
	if !exists(d.WaitingDB()) { // 목록이 없으면 미리 본 파일도 없다
		if err := then(); err != nil || !exists(d.WaitingDB()) {
			return err
		}
		return textLeft(d.erase(ids, had, tell, nil)) // 그사이 첫 쓰기가 목록을 만들었다
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	unlock, err := d.stopAhead(w)
	if err != nil {
		return err
	}
	defer unlock()
	if err := d.removeAhead(); err != nil {
		return err
	}
	strip := func(always bool) error {
		var hit bool
		if err := whileBusy(func() (err error) { _, _, hit, err = w.Strip(ids, had, always, tell); return err }); errors.Is(err, ErrStripBusy) {
			return ErrEraseBusy
		} else if err != nil {
			return err
		}
		if !always && !hit {
			return nil
		}
		return textLeft(whileBusy(w.compactLeft))
	}
	if err := strip(true); err != nil {
		return err
	}
	if err := then(); err != nil {
		return err
	}
	if err := strip(false); err != nil { // 사본에서 빠지기 전에 그 글을 읽은 줄이 그사이 들어왔을 수 있다
		return textLeft(err)
	}
	return textLeft(d.erased(w, ids))
}

// erased takes those of ids that the replica does not have off goneIDs: nothing is left to do for them.
func (d Dir) erased(w *WaitingList, ids []string) error {
	gone, err := goneIDs(w.db)
	if err != nil || len(gone) == 0 {
		return err
	}
	var done []string
	for _, id := range ids {
		if _, ok := gone[id]; !ok {
			continue
		}
		if has, err := d.replicaHas([]string{id}); err != nil {
			return err
		} else if !has {
			done = append(done, id)
		}
	}
	if len(done) == 0 {
		return nil
	}
	return whileBusy(func() error { return w.dropGone(done) })
}

// whileBusy does do again until the list is not held by another process, for stripWait.
func whileBusy(do func() error) error {
	for until := time.Now().Add(stripWait); ; time.Sleep(50 * time.Millisecond) {
		if err := do(); !errors.Is(err, ErrStripBusy) || time.Now().After(until) {
			return err
		}
	}
}

// stopAhead takes ahead.lock to delete what is seen ahead, having whoever works under it give up.
func (d Dir) stopAhead(w *WaitingList) (unlock func(), err error) {
	unlock, err = d.holdAhead(0)
	for until := time.Now().Add(stripWait); errors.Is(err, ErrBusy); {
		if time.Now().After(until) {
			return nil, ErrEraseBusy
		}
		// 기다리는 사이 다른 프로세스가 먼저 쥐고 새로 만들기 시작했을 수 있어 거듭 올린다
		if err := w.giveUp(); err != nil && !sqlitedb.IsBusy(err) {
			return nil, err
		}
		unlock, err = d.holdAhead(min(stripWait, 500*time.Millisecond))
	}
	return unlock, err
}

// removeAhead removes the files of the writes seen ahead: they are copies that may hold deleted text. The next write or sync makes one
// again. The caller holds ahead.lock.
func (d Dir) removeAhead() error {
	if err := os.Remove(d.aheadPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if d.sweep(""); len(d.aheadFiles()) > 0 {
		return ErrEraseBusy
	}
	return nil
}

// applyPage is memory.Store.ApplyChanges of the replica s. What the page says was deleted for good is taken out of the list
// and of what is seen ahead before that (erase): when it cannot be, or the process ends between the two, the page is not applied and
// the next receive does it again. Writes thrown away so are told at the next session start (NoticeDropped).
func (d Dir) applyPage(s *memory.Store, page memory.Changes) error {
	var gone []string
	had := map[string]memory.Content{}
	for _, it := range page.Items {
		if it.Kind == memory.ChangedMemory && len(it.Rows["memories"]) == 0 {
			gone = append(gone, it.ID)
			if c, ok := contentOf(s, it.ID); ok { // 넣기 전에 읽는다
				had[it.ID] = c
			}
		}
	}
	return d.erase(gone, had, true, func() error { return s.ApplyChanges(page) })
}

// ForgetPlan is what deleting memories for good takes, by memory id.
type ForgetPlan struct {
	Server []string // the server has them, or may be asked about them
	Local  []string // made by writes that the server does not have: they are deleted without it
	Unsure []string // made by writes that were sent and got no answer: they cannot be deleted until the server answers
}

// PlanForget sorts ids by where they are. It changes nothing.
func (d Dir) PlanForget(ids []string) (plan ForgetPlan, err error) {
	a, connected, err := d.Account()
	if err != nil || !exists(d.WaitingDB()) {
		return ForgetPlan{Server: ids}, err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return plan, err
	}
	defer w.Close()
	var lines []Queued
	if connected { // 끊은 뒤에도 남은 글은 마저 지운다
		if lines, err = w.List(a.Device, StateWaiting, StateSent, StateRefused, StateDone); err != nil {
			return plan, err
		}
	}
	erasing, err := erasingIDs(w.db)
	if err != nil {
		return plan, err
	}
	var replica *memory.Store
	if r, _, err := memory.OpenRead(d.DB()); err == nil {
		replica = r
		defer r.Close()
	}
	for _, id := range ids {
		made := slices.IndexFunc(lines, func(q Queued) bool { return q.Memory == id })
		switch {
		case replica != nil && replica.Exists(id):
			plan.Server = append(plan.Server, id)
		case made < 0 && slices.Contains(erasing, id): // 지워졌고 목록과 미리 본 파일의 글만 남았다
			plan.Local = append(plan.Local, id)
		case made < 0:
			plan.Server = append(plan.Server, id)
		case lines[made].State == StateRefused:
			plan.Local = append(plan.Local, id)
		case lines[made].State != StateWaiting:
			plan.Server = append(plan.Server, id)
		case lines[made].Unsure:
			plan.Unsure = append(plan.Unsure, id)
		default:
			plan.Local = append(plan.Local, id)
		}
	}
	return plan, nil
}

// position is where the replica is; the zero Position, from which the server starts over, when there is none.
func (d Dir) position() memory.Position {
	s, info, err := memory.OpenRead(d.DB())
	if err != nil {
		return memory.Position{}
	}
	defer s.Close()
	if info.State != memory.SchemaOK {
		return memory.Position{}
	}
	at, _ := s.ReplicaPosition()
	return at
}

// take is apply, and a sync for what that leaves out. The write stands whatever happens here: a later sync brings it. The error is
// only ever a *TextLeft: a later sync does not deal with that.
func (d Dir) take(ctx context.Context, c *memory.Changes) error {
	err := d.apply(c)
	if _, left := errors.AsType[*TextLeft](err); err == nil || left {
		return err
	}
	if _, err = d.receive(ctx, 0); err != nil {
		if left, ok := errors.AsType[*TextLeft](err); ok {
			return left
		}
	}
	return nil
}

// errNotWhole says that the changes of an answer are not all that there is to take.
var errNotWhole = errors.New("more changes to take")

// apply puts the changes an answer came back with into the replica. An error is for a sync to make up for: they do not go on
// from where the replica is, or are only the first of many.
func (d Dir) apply(c *memory.Changes) error {
	// 새 epoch의 첫 쪽은 받지 않는다: 사본을 비우고 시작하는 일은 받기가 잠금 안에서 한다. 그사이 다른 계정으로 바뀐 사본에 앞
	// 계정의 답이 들어가지도 않는다.
	if c == nil || c.Epoch == "" || d.position().Epoch != c.Epoch {
		return errNotWhole
	}
	s, err := memory.Open(d.DB())
	if err != nil {
		return err
	}
	defer s.Close()
	if at, err := s.ReplicaPosition(); err != nil || at.Epoch != c.Epoch {
		return cmp.Or(err, errNotWhole)
	}
	if err := d.applyPage(s, *c); err != nil {
		return err
	}
	if c.More {
		return errNotWhole
	}
	return nil
}
