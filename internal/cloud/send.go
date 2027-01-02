package cloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 보내기: 보낼 목록의 줄을 서버로 보내는 한 곳이다. 지키는 것:
//   - 한 번에 한 프로세스만 보낸다(send.lock). 받기의 잠금(sync.lock)은 첫 받기에서 30분까지 잡혀 있어 따로 둔다.
//   - 답을 받은 줄은 「서버가 적음」으로 표시하고(MarkSent), 바뀐 것을 사본에 넣고(ApplyChanges), 사본이 거기에 닿았을 때 치운다
//     (Settle). 이 차례를 바꾸면 그사이 꺼졌을 때 저장한 것이 사라지거나 사라졌다 나타난다. 어디서 꺼져도 다시 보내면 되고, 다시
//     온 것은 서버가 op로 가린다.
//   - 모르는 것은 다시 보낸다. 줄을 거절로 바꾸는 것은 서버가 그 쓰기를 보고 까닭을 댔을 때와, 서버 안의 오류나 본문이 잘렸다는 답이
//     그 줄에서만 하루 넘게 났을 때뿐이다(itsOwn). 쓰기의 길이 없는 서버, 앞에 선 웹 서버, 알아볼 수 없는 답은 닿지 않은 것과 같다: 세지 않고 기다린다.
//   - 줄을 적은 연결로만, 그 연결의 주소와 토큰으로 보낸다.
//   - 서버가 한 줄에서만 낸 오류는 닿지 않음(MetaAway)이 아니다: 적으면 상관없는 새 저장까지 1분을 기다린다. 다른 줄 둘이 잇달아
//     실패하거나 답이 아예 없을 때만 적는다. 도구는 부름마다 제 줄만 보내므로, 앞에 실패한 줄을 목록에 적어 두고 견준다(metaFaulted).
//   - 한 줄이 실패해도 겹치지 않는 줄은 간다(WaitingList.Next의 차례와 아래의 maxFaults). 정리의 줄은 이번에 더 갈 도구의 줄이 없을
//     때 간다: 자리를 만드는 치우기가, 자리를 기다리는 저장의 뒤에서 멈추면 안 된다.

// How long a send waits (tests shorten them): one that a tool waits for, with the wait for the lock, and one line sent from
// behind (sendWait).
var (
	toolWait = 3 * time.Second
	lineWait = 30 * time.Second
)

const (
	// maxFaults is after how many failures in a row, of different lines, a drain takes it that the server is the cause. A
	// line that is the cause itself is passed by; the next drain tries others (WaitingList.Next).
	maxFaults = 2
	// maxStays is after how many writes that the server answered and did not take a drain ends. The next one begins with the
	// lines tried longest ago.
	maxStays = 20
	// refuseAfter is how long the server itself fails at one line (itsOwn), and not at others, before the line is given up.
	refuseAfter = 24 * time.Hour
)

// Errors of a write that was not done.
var (
	// ErrQueued is a write the server has not answered. It stays in the list and is sent once the server can be reached.
	ErrQueued = i18n.Err("cloud.err.queued")
	// ErrWaitsBehind is a write that waits for an earlier one to the same memory.
	ErrWaitsBehind = i18n.Err("cloud.err.waits_behind")
	// ErrChangedThere is a write that was not done because a memory of it changed at the server since the replica took it.
	ErrChangedThere = i18n.Err("cloud.err.changed_there")
	// ErrLineFails is Why of a line the server kept failing at while it took others.
	ErrLineFails = i18n.Err("cloud.err.line_fails")
	// ErrLineCut and ErrLineTooLarge are ErrLineFails of a line that never came whole (ErrCutShort) and of one that something in
	// front of the server does not let through (ErrFrontLimit).
	ErrLineCut      = i18n.Err("cloud.err.line_cut")
	ErrLineTooLarge = i18n.Err("cloud.err.line_too_large")
	// ErrRevertTooBig is a revert of more memories than one request holds.
	ErrRevertTooBig = i18n.Err("cloud.err.revert_too_big")
)

// Drained is what a drain did with the lines of the list.
type Drained struct {
	Sent, Refused int
	// Away is why the server was found to be out of reach, or the connection not to be one that writes; nil when every line
	// that could go was tried.
	Away error
	// Why is why the last line that was sent and stays waiting was not taken, whether or not the server is out of reach.
	Why error
}

// Drain sends what waits in the list, in the order WaitingList.Next gives. A drain that another process is doing is ErrBusy
// after wait. A line whose write the server did not take stays waiting; one it turned down is refused, with a notice.
func (d Dir) Drain(ctx context.Context, wait time.Duration) (Drained, error) {
	return d.drainResting(ctx, wait, 0)
}

// DrainUnasked is Drain for what nobody asked for: a hook, a command after its write and a Resender. It leaves the lines that
// the server itself failed at within resendAfter().
//
// ToSend와 보내기는 한 걸음이 아니다: 둘이 함께 보낼 것이 있다고 들었으면, 나중에 잠금을 쥔 쪽이 방금 실패한 줄을 또 보낸다. 그래서
// 잠금 안에서 한 번 더 가린다.
func (d Dir) DrainUnasked(ctx context.Context, wait time.Duration) (Drained, error) {
	return d.drainResting(ctx, wait, resendAfter())
}

func (d Dir) drainResting(ctx context.Context, wait, rest time.Duration) (Drained, error) {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return Drained{}, err
	}
	s := newSender(d)
	s.rest = rest
	w, err := s.open()
	if err != nil {
		return Drained{}, err
	}
	defer w.Close()
	if c, err := w.Count(a.Device); err != nil || c.Waiting == 0 { // 보낼 것이 없으면 잠금도 잡지 않는다
		return Drained{}, err
	}
	var did Drained
	held, err := d.sending(wait, func() (err error) { did, err = s.drain(ctx, w, a.Device, nil); return err })
	if held {
		_ = s.refresh(ctx) // 거절되거나 반영된 줄을 뺀다. 만들지 못하면 다음 받기나 쓰기가 만든다
	}
	switch {
	case err != nil:
		return did, err
	case !held:
		return did, ErrBusy
	}
	return did, w.Prune()
}

// sending does what sends from the list, as the only process that does. It is false when another one still is after wait.
func (d Dir) sending(wait time.Duration, do func() error) (bool, error) {
	unlock, ok, err := filelock.Lock(filepath.Join(string(d), "send.lock"), wait)
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	return true, do()
}

// ToSend says whether the list should be sent now unasked, however lately the replica was brought up to date: a line waits
// that was not tried within resendAfter(), and the server was not found to be out of reach within that time. A hook, a
// command after its write, and a Resender ask it.
func (d Dir) ToSend(now time.Time) bool {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return false
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return false
	}
	defer w.Close()
	away, err := w.time(MetaAway)
	lately := func(at int64) bool { return at > now.Add(-resendAfter()).UnixMilli() && at <= now.UnixMilli() }
	if err != nil || lately(away) {
		return false
	}
	q, ok, err := w.Next(a.Device, nil) // 가장 오래 안 해 본 줄이다
	return err == nil && ok && !lately(q.TriedAt)
}

// awayFor is how long the tools do not ask a server again that was found to be out of reach (tests change it).
var awayFor = time.Minute

// away says whether the server was found to be out of reach within awayFor, on the clock of the list.
func (w *WaitingList) away() bool {
	at, err := w.time(MetaAway)
	now := w.now()
	return err == nil && at != 0 && at <= now && at > now-awayFor.Milliseconds()
}

// away is WaitingList.away, false when there is no list.
func (d Dir) away() bool {
	if !exists(d.WaitingDB()) {
		return false
	}
	w, err := newSender(d).open()
	if err != nil {
		return false
	}
	defer w.Close()
	return w.away()
}

// The places a test stops a sender at, as if the process had ended there.
type stop string

const (
	stopAdded    stop = "added"    // the line is in the list
	stopSending  stop = "sending"  // the request is about to go
	stopAnswered stop = "answered" // the server has done the write and nothing of the answer is kept
	stopMarked   stop = "marked"   // the line is sent
	stopApplied  stop = "applied"  // the replica holds the write
	stopGaveUp   stop = "gaveUp"   // the wait of a report is over, and it has not looked what became of its line
)

// sender sends the lines of one cloud folder. Its hooks are for tests.
type sender struct {
	Dir
	now   func() time.Time
	pause func(stop)
	until time.Time     // 도구의 한 번의 부름이 끝나야 하는 때. 없으면 write가 정한다
	asOf  *int64        // WaitingList.erasures from before the texts of the line to add were read (Queued.asOf)
	hold  []string      // 이 기억들을 다루는 줄은 보내지 않는다(Forget)
	rest  time.Duration // 이 시간 안에 서버가 실패한 줄은 보내지 않는다. 도구는 따로 정한다(drain)
}

var newSender = func(d Dir) sender { return sender{Dir: d, now: time.Now, pause: func(stop) {}} }

func (s sender) open() (*WaitingList, error) {
	w, err := s.OpenWaiting()
	if err == nil {
		w.Now = s.now
		w.takesWrites = s.takesWrites
	}
	return w, err
}

// own is the line of a write whose caller waits for what becomes of it.
type own struct {
	seq    int64
	answer json.RawMessage // the tool's answer, set when the write has ended
	err    error           // why it was not done, set when it was turned down: the line is then gone
	last   error           // why it still waits, when it was tried
	// keeps says that the write waits for one that is not at the server either, so that it stays when the connection turns
	// out to be read only.
	keeps bool
}

// end is what a send did to a line.
type end int

const (
	took    end = iota // the server has the write
	refused            // the line was turned down
	stays              // the server answered and did not take the write now: another line may go
	fault              // no usable answer to this line: it may be the line's fault or the server's
	halt               // no line can go now
	gone               // the line does not wait any more: its caller took it back, or its memory was deleted
)

// holding is the waiting lines that deal with any of the memories s.hold.
func (s sender) holding(w *WaitingList, device string) (held []int64, err error) {
	if len(s.hold) == 0 {
		return nil, nil
	}
	lines, err := w.List(device, StateWaiting)
	if err != nil {
		return nil, err
	}
	for _, q := range lines {
		if slices.ContainsFunc(s.hold, q.names) {
			held = append(held, q.Seq)
		}
	}
	return held, nil
}

// drain sends the lines of the connection device, with me only the one of me and those before it. The caller holds the
// lock. The error is one of the list itself.
func (s sender) drain(ctx context.Context, w *WaitingList, device string, me *own) (did Drained, err error) {
	only := int64(0)
	if me != nil {
		only = me.seq
	}
	if err := s.fillAll(ctx, w, device, me); err != nil {
		return did, err
	}
	held, err := s.holding(w, device) // 이번에 이미 해 본 줄과 보내지 않을 줄
	if err != nil {
		return did, err
	}
	rest := s.rest
	if me != nil { // 도구가 부를 때마다 같은 실패를 기다리지 않게 한다
		rest = awayFor
	}
	if rest > 0 {
		resting, err := w.resting(device, rest)
		if err != nil {
			return did, err
		}
		held = append(held, resting...)
	}
	var failed []Queued // 마지막으로 간 줄 뒤에 실패한 줄
	var broke []int64   // 그 가운데 서버가 안에서 오류를 낸 줄
	var why error       // 마지막 실패의 까닭
	answered, streak, stayed, learnOnly := false, 0, 0, false
	for ctx.Err() == nil {
		if streak >= maxFaults || stayed >= maxStays {
			// 도구의 줄은 이번에 그만 보낸다. 무엇이든 답은 하고 있으면 정리의 줄에도 차례를 준다: 늘 막히는 줄 둘이 정리를 영영
			// 멈추지 않게 한다.
			if learnOnly || streak >= maxFaults && silent(why) {
				break
			}
			learnOnly, stayed = true, 0
		}
		q, ok, err := w.next(device, held, only, learnOnly)
		if err != nil {
			return did, err
		}
		if !ok {
			break
		}
		var mine *own
		if me != nil && q.Seq == me.seq {
			mine = me
		}
		how, cause, err := s.send(ctx, w, q, mine)
		if errors.Is(err, ErrNotWaiting) { // 답을 기다리는 사이에 다른 프로세스가 그 줄을 치웠다
			how, err = gone, nil
		}
		if err != nil {
			return did, err
		}
		held, learnOnly = append(held, q.Seq), learnOnly || q.Kind == KindLearn
		if how == fault || how == stays {
			did.Why = cause
		}
		switch how {
		case fault:
			if why, streak, failed = cause, streak+1, append(failed, q); itsOwn(cause) {
				broke = append(broke, q.Seq)
			}
			continue
		case halt:
			if did.Away = cause; !isAway(cause) {
				return did, w.SetMeta(MetaAway, "")
			}
			return did, s.keepAwayAs(ctx, w)
		case gone: // 답이 아니다
			continue
		case took:
			did.Sent++
			for _, seq := range broke { // 그 뒤에 다른 줄이 갔다: 서버가 아니라 그 줄의 탓이다
				if err := w.failsAlone(seq); err != nil && !errors.Is(err, ErrNotWaiting) {
					return did, err
				}
			}
			failed, broke = nil, nil
		case refused:
			did.Refused++
		case stays:
			stayed++
		}
		if streak = 0; !answered {
			if answered, err = true, errors.Join(w.SetMeta(MetaAway, ""), w.SetMeta(metaFaulted, "")); err != nil {
				return did, err
			}
		}
	}
	another := false               // 앞서 보낼 때도 다른 줄이 실패했고, 그 뒤로 서버가 답한 줄이 없다
	if streak > 0 && itsOwn(why) { // 실패한 줄 뒤에 서버가 답했으면 잇달아 실패한 것이 아니다
		last := failed[len(failed)-1].Seq
		before, err := w.time(metaFaulted)
		if err != nil {
			return did, err
		}
		another = before != 0 && before != last
		if err := w.SetMeta(metaFaulted, strconv.FormatInt(last, 10)); err != nil {
			return did, err
		}
	}
	// 저만 실패한다고 이미 아는 줄의 실패는 서버의 고장을 말하지 않는다.
	news := slices.ContainsFunc(failed, func(q Queued) bool { return q.FailingSince == 0 })
	if !news || answered && streak < maxFaults {
		return did, nil
	}
	if streak < maxFaults && !another {
		if itsOwn(why) { // 서버는 답하고 있다
			return did, nil
		}
		// 바로 쓴 줄만 보내는 길은 다른 줄을 해 보지 않는다. 해 볼 줄이 남았으면 누구의 탓인지 아직 모른다. 서버의 답이 아예 없었으면
		// 끊긴 것으로 본다: 도구가 부를 때마다 기다리지 않게 하고, 틀렸으면 뒤에서 보내는 쪽이 다른 줄을 보내고 지운다.
		unreached := errors.Is(why, ErrUnreachable) || errors.Is(why, ErrNotServer)
		if _, untried, err := w.Next(device, held); err != nil || untried && !unreached {
			return did, err
		}
	}
	did.Away = why
	return did, s.keepAwayAs(ctx, w)
}

// itsOwn says of an error of Client.late that the server answered and failed at this line, or did not get it whole for what the line
// is: another line may go all the same.
func itsOwn(err error) bool {
	return errors.Is(err, ErrServer) || errors.Is(err, ErrCutShort) || errors.Is(err, ErrFrontLimit)
}

// resting are the waiting lines of the connection device that the server itself failed at (itsOwn) at their last send, within the
// given time.
func (w *WaitingList) resting(device string, within time.Duration) (seqs []int64, err error) {
	faults, err := readFaults(w.db)
	if err != nil || len(faults) == 0 {
		return nil, err
	}
	rows, err := w.db.Query(`SELECT seq, tried_at FROM writes WHERE device=? AND state=? AND tried_at>? AND tried_at<=?`,
		device, StateWaiting, w.now()-within.Milliseconds(), w.now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq, tried int64
		if err := rows.Scan(&seq, &tried); err != nil {
			return nil, err
		}
		if faults[seq] == tried {
			seqs = append(seqs, seq)
		}
	}
	return seqs, rows.Err()
}

// silent says of an error of Client.late that nothing at all answered, neither the server nor what stands in front of it.
func silent(err error) bool {
	_, front := errors.AsType[frontStatus](err)
	return errors.Is(err, ErrUnreachable) && !front
}

// keepAwayAs records that the server is out of reach, unless this process ended the sending itself.
func (s sender) keepAwayAs(ctx context.Context, w *WaitingList) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return w.setTime(MetaAway)
}

// fillAll has the waiting lines that do not say what they left filled (sender.fill), but for the one of me: what such a line
// touches is not known, so neither is what must go after it, and the server cannot tell it from what others wrote. When it
// cannot be done they are sent as they are.
func (s sender) fillAll(ctx context.Context, w *WaitingList, device string, me *own) error {
	lines, err := w.List(device, StateWaiting)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(lines, func(q Queued) bool { return q.Kind == KindTool && !q.whole() && (me == nil || q.Seq != me.seq) }) {
		if unlock, err := s.holdAhead(aheadWait); err == nil {
			defer unlock()
			_, _, _ = s.make(ctx, w, device)
		}
	}
	return nil
}

// send sends the line q and does what its answer says. mine, when set, is the caller who waits for q: it is told what became
// of the write, and a write that was not done leaves no line. why goes with stays, fault and halt.
//
// q는 이번에 보내기 전의 모습이다: q.Unsure가 아니면, 적지 않았다는 답으로 서버에 없는 것이 분명하다. 서버에 없는 기억을 다룬다는
// 답(LateUnseen)에는 그 줄을 채워 한 번 더 보낸다.
func (s sender) send(ctx context.Context, w *WaitingList, q Queued, mine *own) (how end, why, err error) {
	a, ok, err := s.Account() // 줄마다 읽는다: 그사이 끊었거나 다른 연결이 됐을 수 있다
	if err != nil {
		return halt, nil, err
	}
	if !ok || a.Device != q.Device {
		return halt, ErrUnauthorized, nil
	}
	line, cancel := context.WithTimeout(ctx, sendWait(q))
	defer cancel()
	var out cloudapi.WriteOut
	for again := false; ; again = true {
		if err := w.Trying(q.Seq); errors.Is(err, ErrNotWaiting) {
			return gone, nil, nil
		} else if err != nil { // 이 프로세스가 죽어도 서버에 닿았을 수 있는 줄로 남는다
			return halt, nil, err
		}
		s.pause(stopSending)
		path, body, unread := bodyOf(q, s.position(), s.now().UnixMilli())
		if unread != nil { // 목록의 글이 상했다
			return s.turnDown(w, q, unread, mine)
		}
		out, err = s.Client(a).late(line, path, body)
		s.pause(stopAnswered)
		if err != nil || out.Outcome != memory.LateUnseen || again || q.Kind != KindTool {
			break
		}
		// 답의 바뀐 것을 사본에 넣기 전에 채운다: 넣고 나면 남의 새 글이 쓴 쪽이 본 글처럼 보인다.
		full, why := s.fillInTime(ctx, w, q)
		if refusedBy(why) != nil { // 서버가 아직 적지 않은 것은 분명하다
			_ = s.apply(out.Changes)
			return s.turnDown(w, q, refusedBy(why), mine)
		} else if why != nil {
			return s.unfilled(w, q, out, why, mine)
		}
		full.Unsure = q.Unsure
		q = full
	}
	if err := w.heardOfWrites(err); err != nil {
		return halt, nil, err
	}
	switch {
	case err == nil:
		return s.answered(w, q, out, mine)
	case refusedRequest(err):
		if e, ok := errors.AsType[*cloudapi.Error](err); ok && e.Code == cloudapi.CodeTooLarge {
			err = tooBig(q)
		}
		return s.turnDown(w, q, err, mine)
	case !isAway(err): // 연결이 끊겼거나 읽기 전용이다. 쓰기를 보기 전의 답이라 앞선 시도가 닿았는지는 말하지 않는다
		if mine != nil && !q.Unsure && !(mine.keeps && errors.Is(err, mcpserver.ErrReadOnly)) {
			return s.turnDown(w, q, err, mine)
		}
		if mine != nil {
			mine.last = err
		}
		return halt, err, w.NotDone(q, err.Error(), false)
	case haltsAll(err):
	default:
		return s.fault(ctx, w, q, err, mine)
	}
	if mine != nil {
		mine.last = err
	}
	if _, never := errors.AsType[notConnected](err); never { // 서버가 받지 못한 것이 분명하다: 답을 못 받은 줄로 남기지 않는다
		return halt, err, w.NotDone(q, "", false) // 까닭을 적지 않는다: 서버가 한 말이 아니다(heard)
	}
	return halt, err, w.Tried(q.Seq, err.Error(), false)
}

// heardOfWrites keeps what an answer to a write, of Client.late, says of the server: that it does not know how to take writes, or
// something in front of it answers them (Reach.NoWrites), until it answers one itself. An error that no answer came with says
// nothing of that.
func (w *WaitingList) heardOfWrites(answer error) error {
	_, front := errors.AsType[frontStatus](answer)
	_, coded := errors.AsType[*cloudapi.Error](answer)
	switch {
	case errors.Is(answer, ErrMisdirected), silent(answer), errors.Is(answer, ErrFrontLimit), errors.Is(answer, ErrCutShort) && !coded: // 앞단이 막았다
		return nil
	case front, errors.Is(answer, ErrNotServer), coded && !refusedRequest(answer) && !haltsAll(answer) && !itsOwn(answer): // 처음 보는 code도 쓰기를 본 답이 아니다
		return w.setTime(metaNoWrites)
	}
	if at, err := w.time(metaNoWrites); err != nil || at == 0 {
		return err
	}
	return w.SetMeta(metaNoWrites, "")
}

// answered does what the server's answer to q says (cloudapi.WriteOut).
func (s sender) answered(w *WaitingList, q Queued, out cloudapi.WriteOut, mine *own) (end, error, error) {
	switch {
	case out.Outcome != "" && out.Outcome != memory.LateUnseen:
		return s.took(w, q, out, mine)
	case out.Outcome == memory.LateUnseen:
		// 채운 것도 받지 않았다.
		_ = s.apply(out.Changes) // 다시 읽을 때 바뀐 것이 보이게 한다
		if mine != nil {
			return s.turnDown(w, q, ErrChangedThere, mine)
		}
		// 들을 사람이 없다. 바로 거절하면 쓴 사람이 모르는 새 글이 사라진다.
		if s.failedLong(q) {
			return s.turnDown(w, q, ErrLineFails, nil)
		}
		return stays, ErrChangedThere, w.NotDone(q, ErrChangedThere.Error(), true)
	case !out.Retry:
		if mine != nil {
			return s.turnDown(w, q, out.Error, mine)
		}
		return s.turnDown(w, q, errors.New(cmp.Or(out.Why, out.Error.Error())), nil)
	}
	why := error(ErrServer)
	if out.Error != nil && out.Error.Code == host.CodeTool { // 자리가 없다
		if why = out.Error; mine != nil && !q.Unsure { // 남겨 두면 자리가 난 뒤 쓴 사람이 모르는 새 적힌다
			return s.turnDown(w, q, why, mine)
		}
		if mine != nil {
			mine.last = why
		}
		return stays, why, w.NotDone(q, cmp.Or(out.Why, why.Error()), false)
	}
	return s.fault(context.Background(), w, q, why, mine)
}

// unfilled does what is left when the server found that q's writer had not seen a memory of it, and this computer could not fill the
// line for local. The line is not at fault and waits on. Only a caller who waits gets the write back, to read again and change
// again, and not when the lock or the time was all that was missing.
func (s sender) unfilled(w *WaitingList, q Queued, out cloudapi.WriteOut, local error, mine *own) (end, error, error) {
	if mine != nil {
		if !passes(local) {
			_ = s.apply(out.Changes) // 다시 읽을 때 바뀐 것이 보이게 한다
			return s.turnDown(w, q, ErrChangedThere, mine)
		}
		mine.last = local
	}
	// 바뀐 것은 넣지 않는다: 사본이 쓴 때의 자리에 있을수록 쓴 쪽이 본 것이 분명하다. 까닭도 적지 않는다: 서버가 한 말이 아니다.
	return stays, local, w.NotDone(q, "", false)
}

// passes says of why a line could not be filled that it passes by itself: another process holds a lock, or the time was up.
func passes(why error) bool {
	return errors.Is(why, ErrBusy) || errors.Is(why, errMoved) || errors.Is(why, context.DeadlineExceeded) || errors.Is(why, context.Canceled) ||
		sqlitedb.IsBusy(why)
}

// took ends the line q, which the server has.
func (s sender) took(w *WaitingList, q Queued, out cloudapi.WriteOut, mine *own) (end, error, error) {
	answer := resultOf(out)
	if mine != nil {
		if mine.answer = answer; answer == nil {
			mine.err = ErrUnsure
		}
		answer = nil
	}
	through := out.Through
	if c := out.Changes; through == (memory.Position{}) && c != nil && !c.More { // 서버가 제 시계를 읽지 못했다
		through = memory.Position{Epoch: c.Epoch, Seq: c.Next}
	}
	if through == (memory.Position{}) { // 언제 치울지 모른다. 다시 보내면 이미 적었다는 답에 자리가 온다
		return took, nil, w.Tried(q.Seq, "", false)
	}
	if err := w.MarkSent(q.Seq, through, answer, out.Notes...); err != nil {
		return took, nil, err
	}
	s.pause(stopMarked)
	if err := s.apply(out.Changes); err != nil {
		return took, nil, nil // 받기가 사본을 맞추고 줄을 치운다
	}
	s.pause(stopApplied)
	_, err := w.Settle(s.position(), false)
	return took, nil, err
}

// turnDown ends the line q, which the server did not write, for why.
func (s sender) turnDown(w *WaitingList, q Queued, why error, mine *own) (end, error, error) {
	if mine == nil {
		_, err := w.Refuse(q.Seq, why.Error())
		return refused, why, err
	}
	mine.err = why
	_, err := w.Drop(q.Seq, why.Error())
	return refused, why, err
}

// fault records that q got no usable answer. A line that the server itself has failed at for long (itsOwn) while it took others
// is refused: it would hold up what must go after it for ever. While it takes no other the server is the cause, and after any other
// error it has not seen the line: the line waits on, however long.
func (s sender) fault(ctx context.Context, w *WaitingList, q Queued, why error, mine *own) (end, error, error) {
	if mine != nil {
		mine.last = why
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return halt, why, nil
	}
	if !itsOwn(why) {
		return fault, why, w.Tried(q.Seq, why.Error(), false)
	}
	taken, err := w.TakenAt()
	if err != nil {
		return fault, why, err
	}
	// 앞의 시도 뒤에 서버가 다른 줄을 받았으면 서버가 아니라 이 줄의 탓이다. 받기가 되는 것은 증거가 아니다: 디스크에 쓰지 못하는 서버도
	// 바뀐 것은 준다. 보낼 다른 줄이 없으면 이 줄과 그 뒤의 것은 다른 저장이 하나 갈 때까지 기다린다.
	specific := q.TriedAt != 0 && taken >= q.TriedAt
	if specific && s.failedLong(q) {
		given := gaveUp(why)
		if mine != nil {
			given = gaveUpFor(given)
		}
		return s.turnDown(w, q, given, mine)
	}
	// 서버의 408은 본문을 읽다 그친 것이라 적은 것이 없다. 앞단이 직접 막은 것은 서버에 닿았는지 말하지 않는다.
	_, coded := errors.AsType[*cloudapi.Error](why)
	unsure := q.Unsure || !(coded && errors.Is(why, ErrCutShort))
	return fault, why, w.faulted(q.Seq, why.Error(), specific || q.FailingSince != 0, unsure)
}

// gaveUp is Why of a line that is no longer sent, as why kept coming of it alone.
func gaveUp(why error) error {
	switch {
	case errors.Is(why, ErrCutShort):
		return ErrLineCut
	case errors.Is(why, ErrFrontLimit):
		return ErrLineTooLarge
	}
	return ErrLineFails
}

// gaveUpFor is gaveUp for a caller who waits. 그 줄은 지워진다: 다시 보내라고 하면, 남지 않은 것을 남았다고 여긴다.
func gaveUpFor(why error) error {
	switch text := why.Error(); { // 목록에서 읽은 까닭은 글뿐이고, 그 글은 거절을 적은 프로세스의 언어다
	case i18n.Says(text, ErrLineCut):
		return ErrCutShort
	case i18n.Says(text, ErrLineTooLarge):
		return ErrFrontLimit
	}
	return why
}

// failedLong says whether the server has failed at q alone for refuseAfter.
func (s sender) failedLong(q Queued) bool {
	return q.FailingSince != 0 && s.now().Sub(time.UnixMilli(q.FailingSince)) >= refuseAfter
}

// refusedRequest says of an error of Client.Write that the server will never take the request.
func refusedRequest(err error) bool {
	e, ok := errors.AsType[*cloudapi.Error](err)
	return ok && (e.Code == cloudapi.CodeBadRequest || e.Code == cloudapi.CodeTooLarge || e.Code == cloudapi.CodeRefused)
}

// isAway says of an error of Client.Write that it is no answer of the server to this connection: it was not reached or in
// time, something else answered, or it says that it cannot answer now.
func isAway(err error) bool {
	return !errors.Is(err, ErrUnauthorized) && !errors.Is(err, mcpserver.ErrReadOnly) && !refusedRequest(err)
}

// haltsAll says of an error that isAway that any other line would get it too.
func haltsAll(err error) bool {
	if _, ok := errors.AsType[notConnected](err); ok {
		return true
	}
	if errors.Is(err, ErrCutShort) { // code는 서버가 답할 수 없다는 것과 같다
		return false
	}
	e, ok := errors.AsType[*cloudapi.Error](err)
	return errors.Is(err, ErrMisdirected) || errors.Is(err, ErrTooMany) || ok && (e.Code == cloudapi.CodeNotReady || e.Code == cloudapi.CodeTooMany)
}

// tooBig is why q is larger than the server reads.
func tooBig(q Queued) error {
	if q.Kind == KindTool && q.Subject == "" { // 되돌리기는 다루는 기억마다 본 글을 싣는다
		return ErrRevertTooBig
	}
	return ErrWaitingTooBig
}

// resultOf is the tool's own answer, nil when there is none.
func resultOf(out cloudapi.WriteOut) json.RawMessage {
	var res struct {
		Result json.RawMessage `json:"result"`
	}
	if out.Error != nil || json.Unmarshal(out.Result, &res) != nil || len(res.Result) == 0 {
		return nil
	}
	return res.Result
}

// Resender sends the list again every resendEvery for a process that lives long, in one goroutine that is there only while
// anything is left to send or to receive. It also makes the file seen ahead (ahead.go) that a write could not wait for, so
// that the write is soon found.
type Resender struct {
	d      Dir
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	running bool
	woken   chan struct{} // 도는 중에 온 Wake
	done    sync.WaitGroup
}

// resendEvery is how often a Resender sends (tests shorten it).
var resendEvery = time.Minute

// resendAfter is how long what was just tried is left alone by the hooks and the Resender, of every process together: a
// little less than resendEvery, so that no round of it is lost.
func resendAfter() time.Duration { return resendEvery * 5 / 6 }

// NewResender is a Resender of the folder d, asleep until Wake.
func (d Dir) NewResender() *Resender {
	r := &Resender{d: d, woken: make(chan struct{}, 1)}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r
}

// Wake has the list seen ahead and sent in the background when something is left in it. It does not wait. What was tried a
// while ago is not sent any sooner for it.
func (r *Resender) Wake() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	if r.running {
		select {
		case r.woken <- struct{}{}:
		default:
		}
		return
	}
	r.running = true
	r.done.Go(r.run)
}

// Close ends the sending, a request under way with it, and waits for the goroutine. A line whose answer did not come is sent
// again by the next process.
func (r *Resender) Close() {
	r.mu.Lock() // Wake가 그사이 고루틴을 새로 띄우지 않게 한다
	r.cancel()
	r.mu.Unlock()
	r.done.Wait()
}

func (r *Resender) run() {
	for {
		if !r.left() {
			return
		}
		r.see()
		if r.d.ToSend(time.Now()) {
			_, _ = r.d.DrainUnasked(r.ctx, 0)
		}
		if r.d.received() {
			ctx, cancel := context.WithTimeout(r.ctx, lineWait)
			_, _ = r.d.Sync(ctx, 0)
			cancel()
		}
		if !r.left() {
			return
		}
		for next := time.After(resendEvery); next != nil; {
			select {
			case <-r.ctx.Done():
				next = nil
			case <-next:
				next = nil
			case <-r.woken:
				r.see()
			}
		}
	}
}

// see makes the file seen ahead when it is not as the list is.
func (r *Resender) see() {
	ctx, cancel := context.WithTimeout(r.ctx, lineWait)
	defer cancel()
	_ = newSender(r.d).refresh(ctx) // 만들지 못하면 다음 받기나 쓰기가 만든다
}

// left says whether the goroutine goes on, and if not, takes it off: a Wake from then on starts another.
func (r *Resender) left() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running = r.ctx.Err() == nil && r.d.holds(StateWaiting, StateSent)
	return r.running
}

// received says whether the server has writes that the replica does not hold yet.
func (d Dir) received() bool { return d.holds(StateSent) }

// holds says whether the list has lines of this connection in one of states.
func (d Dir) holds(states ...string) bool {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return false
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return false
	}
	defer w.Close()
	some, err := w.has(a.Device, states...)
	return err == nil && some
}
