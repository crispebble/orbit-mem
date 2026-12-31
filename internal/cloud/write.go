package cloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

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
func (c Client) Write(ctx context.Context, in cloudapi.WriteIn) (out cloudapi.WriteOut, err error) {
	if err := c.post(ctx, cloudapi.PathWrite, in, &out); err != nil {
		return cloudapi.WriteOut{}, err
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

// Space is the account's space for the tools and the recall, false on a device that is not connected. products is the
// device's product map: a session's folder is left to the space by the product it belongs to.
func (d Dir) Space(products func() place.Map) (mcpserver.Cloud, bool) {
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
		return out, true
	}
	takes := func(c *mcpserver.Cloud, chosen Choice) {
		c.Takes = chosen.Takes
		// 배우기 정리는 마지막으로 안 권한을 따르고 묻지 않는다: 훅이 부르는 길이라 네트워크를 기다리지 않는다. 권한이 올랐으면
		// 다음 저장이나 받기가 알려 주고, 그때부터 고른 폴더를 건너뛴다.
		c.LearnSkips = func(scope string) bool {
			return chosen.Takes(scope) || chosen.Takes("product:"+place.In(place.Folder{Scope: scope, Machine: place.ThisMachine()}, products()).Product())
		}
	}
	if out.ReadOnly = d.readOnly(a); out.ReadOnly { // 고른 것은 파일에 두고, 읽기 전용인 동안에는 아무것도 서버에 두지 않는다
		takes(&out, Choice{})
		out.Confirm = func() (mcpserver.Cloud, bool) {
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
	out.Send = func(in mcpserver.Sending) (json.RawMessage, error) { return newSender(d).write(a, in) }
	out.Sync = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), toolWait)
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

// write runs a write tool in the space: the write is put in the list and sent from there. The error says what became of a
// write that was not answered: ErrQueued has it still in the list, with any other nothing of it is left.
func (s sender) write(a Account, in mcpserver.Sending) (json.RawMessage, error) {
	w, err := s.open()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), toolWait)
	defer cancel()
	if in.Key != "" { // 바탕을 구하기 전에 본다: 이미 간 저장은 사본이 없어도 답한다
		if was, ok, err := w.ByKey(a.Device, in.Key, in.ArgsHash); err != nil {
			return nil, err
		} else if ok {
			return s.again(ctx, a, w, was, in)
		}
	}
	q, err := s.queued(ctx, a, in)
	if err != nil {
		return nil, err
	}
	size, err := bodySize(q)
	if err != nil {
		return nil, err
	}
	added, err := w.Add(q, size)
	if errors.Is(err, ErrWaitingTooBig) {
		return nil, tooBig(q)
	}
	if err != nil {
		return nil, err
	}
	if added.Existing { // 그사이 다른 프로세스가 같은 키를 넣었다
		return s.again(ctx, a, w, added.Line, in)
	}
	s.pause(stopAdded)
	return s.finish(ctx, w, added.Line)
}

// again answers a save whose key the list has a line of, was.
func (s sender) again(ctx context.Context, a Account, w *WaitingList, was Queued, in mcpserver.Sending) (json.RawMessage, error) {
	if was.State == StateWaiting {
		out, err := s.finish(ctx, w, was)
		if errors.Is(err, ErrQueued) { // 앞의 시도가 닿았을 수 있다
			err = i18n.Errorf("cloud.err.unreachable_why", ErrQueued, ErrUnsure)
		}
		return out, err
	}
	if len(was.Answer) > 0 {
		return was.Answer, w.Taken(was.Seq)
	}
	// 답은 이미 읽어 갔다. 서버는 같은 op에 그 기억의 지금 모습으로 답한다.
	req, err := request(in)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	out, err := s.Client(a).Write(ctx, cloudapi.WriteIn{Request: req, Person: in.Person, At: s.position(), Op: was.Op, Memory: was.Memory,
		MadeAt: cmp.Or(was.MadeAt, now), SentAt: now})
	if err == nil {
		s.take(ctx, out.Changes)
		if answer := resultOf(out); answer != nil && out.Outcome == memory.LateAlready {
			return answer, nil
		}
	}
	return nil, ErrSavedThere
}

// finish has the waiting line q sent, by this process or by one that is sending already, and gives the answer. ctx bounds
// the wait for the lock and the first try together.
func (s sender) finish(ctx context.Context, w *WaitingList, q Queued) (json.RawMessage, error) {
	me := &own{seq: q.Seq}
	var did Drained
	for {
		var over bool
		var answer json.RawMessage
		look := func() (err error) { over, answer, err = s.read(w, q.Seq); return err }
		held, err := s.sending(0, func() error {
			if err := look(); over || err != nil { // 잠금을 쥐었던 프로세스가 이 줄도 보냈다
				return err
			}
			var err error
			did, err = s.drain(ctx, w, q.Device, me)
			return err
		})
		if !held && err == nil {
			err = look()
		}
		if over || err != nil {
			return answer, err
		}
		if held {
			break
		}
		select {
		case <-ctx.Done():
			// 잠금을 쥔 프로세스가 이 줄을 보내 적지 않았다는 답을 들었으면, 여기서 듣고 끝낸다.
			if now, ok, err := w.Get(q.Seq); err != nil {
				return nil, err
			} else if ok && now.Tries > q.Tries {
				if gone, err := w.Withdraw(q.Seq, now.Why); gone || err != nil {
					return nil, cmp.Or(err, errors.New(now.Why))
				}
			}
			return nil, i18n.Errorf("cloud.err.unreachable_why", ErrQueued, ErrBusy)
		case <-time.After(20 * time.Millisecond):
		}
	}
	switch {
	case me.answer != nil:
		if d := s.Dir; d.received() { // 답에 다 담기지 않았거나 사본이 그 앞에 있다: 방금 쓴 것이 보이게 받는다
			_, _ = d.Sync(ctx, 0)
		}
		return me.answer, nil
	case me.err != nil:
		return nil, me.err
	}
	why := cmp.Or(me.last, did.Away)
	if why == nil || isAway(why) {
		return nil, i18n.Errorf("cloud.err.unreachable_why", ErrQueued, cmp.Or(why, ErrWaitsBehind))
	}
	// 이 연결로는 쓸 수 없다는 답이다(401, 읽기 전용).
	if gone, err := w.Withdraw(q.Seq, why.Error()); gone || err != nil { // 앞의 줄이 그 답을 받았고 이 줄은 닿은 적이 없다
		return nil, cmp.Or(err, why)
	}
	if errors.Is(why, mcpserver.ErrReadOnly) { // 앞선 시도가 닿았을 수 있다. 읽기 전용이라고 답하면 이 기기에 또 적는다
		_, _ = s.Sync(ctx, 0) // 적혔는지 볼 수 있게 한다
		return nil, ErrUnsure
	}
	return nil, why
}

// read gives what became of the line seq when it is over: another process sent it.
func (s sender) read(w *WaitingList, seq int64) (over bool, answer json.RawMessage, err error) {
	q, ok, err := w.Get(seq)
	switch {
	case err != nil:
		return true, nil, err
	case !ok: // 그 기억을 완전히 지웠다
		return true, nil, ErrNotWaiting
	case q.State == StateWaiting:
		return false, nil, nil
	case q.State == StateRefused:
		_, err := w.Drop(seq, q.Why)
		return true, nil, cmp.Or(err, errors.New(q.Why))
	case len(q.Answer) == 0:
		return true, nil, ErrUnsure
	}
	return true, q.Answer, w.Taken(seq)
}

// queued is the call in as a line of the list: with ids of its own, and with what this device has of each memory of it.
func (s sender) queued(ctx context.Context, a Account, in mcpserver.Sending) (Queued, error) {
	q := Queued{Op: memory.NewID("l-"), Device: a.Device, Kind: KindTool, Person: in.Person, MadeAt: s.now().UnixMilli(), Key: in.Key,
		ArgsHash: in.ArgsHash}
	if in.Name == "memory_save" {
		q.Memory = memory.NewID("m-")
	}
	replica, at, err := s.replica(ctx)
	if err != nil {
		return Queued{}, err
	}
	defer func() { replica.Close() }()
	edit, _ := in.Args.(mcpserver.UpdateIn)
	// 읽은 버전은 이 기기의 사본과 견주고 요청에서는 뺀다: 서버의 번호는 그새 올랐을 수 있고, 갈라졌는지는 바탕(Seen)이 가린다.
	expected := edit.ExpectedVersion
	if edit.ID != "" {
		edit.ExpectedVersion = 0
		in.Args = edit
	}
	if q.Request, err = request(in); err != nil {
		return Queued{}, err
	}
	names, err := namesOf(replica, in)
	if err == nil && slices.ContainsFunc(names, func(id string) bool { _, err := replica.Get(id); return errors.Is(err, memory.ErrNotFound) }) {
		// 다른 기기가 방금 만든 것일 수 있다. 없는 채로 보내면 서버에는 본 적 없는 기억이다.
		if _, err := s.Sync(ctx, 0); err == nil {
			again, where, err := s.replica(ctx)
			if err != nil {
				return Queued{}, err
			}
			replica.Close()
			replica, at = again, where
		}
		names, err = namesOf(replica, in)
	}
	if err != nil {
		return Queued{}, err
	}
	q.At, q.Seen = at, map[string]memory.Basis{}
	for _, id := range names {
		m, err := replica.Get(id)
		if errors.Is(err, memory.ErrNotFound) {
			continue
		} else if err != nil {
			return Queued{}, err
		}
		if id == edit.ID && expected != 0 && m.Version != expected {
			return Queued{}, memory.ErrVersionConflict
		}
		q.Seen[id] = memory.Basis{Content: memory.ContentOf(m), At: m.UpdatedAt} // 사본의 것이라 서버의 시각이다
	}
	splits, err := replica.OpenSplits(names)
	if err != nil {
		return Queued{}, err
	}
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
		if q.Touches = append(q.Touches, args.Change); args.Session != "" {
			q.Touches = append(q.Touches, TouchesAll)
		}
	default:
		q.Touches = append(q.Touches, q.Memory)
		if q.Subject, err = mergedInto(replica, in.Save); err != nil {
			return Queued{}, err
		}
		q.Subject = cmp.Or(q.Subject, q.Memory)
	}
	q.Touches = slices.DeleteFunc(q.Touches, func(id string) bool { return id == "" })
	return q, nil
}

// replica opens the replica and says where it is. A device that has none yet gets the memories first, or as many as come in
// time: what the replica does not have of a memory the server finds missing (memory.LateUnseen).
func (s sender) replica(ctx context.Context) (*memory.Store, memory.Position, error) {
	if s.position() == (memory.Position{}) {
		_, err := s.Sync(ctx, 0)
		if errors.Is(err, ErrUnreachable) && s.position() == (memory.Position{}) {
			return nil, memory.Position{}, i18n.Errorf("cloud.err.unreachable_why", ErrNotSent, err)
		}
		if err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrUnreachable) {
			return nil, memory.Position{}, err
		}
	}
	r, info, err := memory.OpenRead(s.DB())
	if err != nil {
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
	b, err := json.Marshal(cloudapi.WriteIn{Request: q.Request, Person: q.Person, At: memory.Position{Epoch: q.At.Epoch, Seq: late}, Op: q.Op,
		Memory: q.Memory, MadeAt: q.MadeAt, SentAt: late, Seen: q.Seen, Mine: q.Mine, Splits: q.Splits})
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

// Forget deletes memories of the space for good.
func (d Dir) Forget(ids []string, reason, quote string) (cloudapi.ForgetOut, error) {
	a, ok, err := d.Account()
	if err != nil || !ok {
		return cloudapi.ForgetOut{}, err
	}
	out, err := d.Client(a).Forget(cloudapi.ForgetIn{IDs: ids, Reason: memory.MaskSecrets(reason), Quote: memory.MaskSecrets(quote), At: d.position()})
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), writeWait)
		defer cancel()
		d.take(ctx, out.Changes)
	}
	return out, err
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

// take is apply, and a sync for what that leaves out. The write stands whatever happens here: a later sync brings it.
func (d Dir) take(ctx context.Context, c *memory.Changes) {
	if d.apply(c) == nil {
		return
	}
	_, _ = d.Sync(ctx, 0)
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
	if err := s.ApplyChanges(*c); err != nil {
		return err
	}
	if c.More {
		return errNotWhole
	}
	return nil
}
