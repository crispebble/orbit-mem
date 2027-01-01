// Package cloud is a device's side of orbit-mem-server: who it is connected as, the replica of the account's memories
// it reads from, and how that replica is kept up to date.
package cloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 기기의 클라우드 폴더($ORBIT_HOME/cloud). 지키는 것:
//   - account.json이 있으면 연결된 것이다. 토큰이 들어 있어 본인만 읽는다(0600). 설정 파일에는 토큰을 두지 않는다.
//   - access.json은 서버가 마지막으로 알려 준 이 연결의 권한이다. access.unanswered는 그것을 물었다가 답을 못 받은 때다(access.go).
//   - waiting.db는 서버로 가는 쓰기를 보내기 전에 적어 두는 목록이다(waiting.go). 보내기는 한 번에 한 프로세스만 한다(send.lock).
//   - ahead-<번호>.db는 아직 서버에 없는 쓰기를 사본의 복사본에 미리 돌린 것이고, ahead.json이 지금 것을 가리킨다(ahead.go).
//   - memory.db는 사본이다. 언제 지워도 다시 받는다. 로컬 기억 DB와 다른 파일이라 서로 섞이지 않는다.
//   - 받기는 한 번에 한 프로세스만 한다(sync.lock). 연결을 바꾸는 일도 같은 잠금을 잡는다: 끊는 사이에 사본이 다시 생기지 않는다.

// syncEvery is how old the last sync may be before a hook starts another.
const syncEvery = time.Minute

// tidyEvery is how often a sync drops the session state of old sessions from the replica.
const tidyEvery = 24 * time.Hour

// Dir is the cloud folder of one orbit-mem home.
type Dir string

// In is the cloud folder of the orbit-mem home.
func In(home string) Dir { return Dir(filepath.Join(home, "cloud")) }

func (d Dir) account() string { return filepath.Join(string(d), "account.json") }

func (d Dir) beforePath() string { return filepath.Join(string(d), "before.json") }
func (d Dir) state() string      { return filepath.Join(string(d), "state.json") }
func (d Dir) lockFile() string {
	return filepath.Join(string(d), "sync.lock")
}

// DB is the replica's file.
func (d Dir) DB() string { return filepath.Join(string(d), "memory.db") }

// Account is the connection of this device.
type Account struct {
	URL         string `json:"url"`
	Token       string `json:"token"`
	Device      string `json:"device"`
	Name        string `json:"name"`
	ConnectedAt int64  `json:"connectedAt"`
	// User is the account's id, which only a login tells: empty for a device connected by a code and in a file written
	// before there was a login. Such a connection is told from another by Device alone.
	User string `json:"user,omitempty"`
}

// Client talks to the account's server.
func (a Account) Client() Client { return Client{URL: a.URL, Token: a.Token} }

// Before is the connection this device had before it disconnected. Connected again, it goes on with the same device id where the
// server lets it: the memories of its folders go by that id. Token is there only when the server could not be told of the end:
// it is ended with it before the next connection.
type Before struct {
	URL    string `json:"url"`
	Device string `json:"device"`
	Token  string `json:"token,omitempty"`
}

// KeepBefore writes b down for the next connection.
func (d Dir) KeepBefore(b Before) error { return d.writeJSON(d.beforePath(), b) }

// Before is what KeepBefore wrote, empty when there is none or it cannot be read: the next connection is then a new device.
func (d Dir) Before() (b Before) {
	if raw, err := os.ReadFile(d.beforePath()); err != nil || json.Unmarshal(raw, &b) != nil {
		return Before{}
	}
	return b
}

// Account reads the connection; ok is false when the device is not connected.
func (d Dir) Account() (a Account, ok bool, err error) {
	b, err := os.ReadFile(d.account())
	if errors.Is(err, fs.ErrNotExist) {
		return Account{}, false, nil
	}
	if err != nil {
		return Account{}, false, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return Account{}, false, err
	}
	return a, true, nil
}

// State is how the last sync went. Error is also set, between syncs, when the server refuses the connection to another
// request made through Dir.Client.
type State struct {
	At    int64  `json:"at"`              // 마지막으로 해 본 때
	OK    int64  `json:"ok,omitempty"`    // 마지막으로 다 받은 때
	Error string `json:"error,omitempty"` // 마지막에 실패한 까닭(Problem…)
	Tidy  int64  `json:"tidy,omitempty"`  // 마지막으로 끝난 세션의 표시를 치운 때
}

// Received says whether the replica has ever been brought up to date. Until it has, what is in it is no count of the memories of
// the server: a sync makes the file, empty, before it asks.
func (s State) Received() bool { return s.OK != 0 }

// Problems of a State: those a person has to do something about, and the rest.
const (
	ProblemUnauthorized = "unauthorized"
	ProblemSchema       = "schema"
	ProblemAddress      = "address" // 서버가 적힌 주소로는 답하지 않는다(421)
	ProblemOther        = "other"
)

func problemOf(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrUnauthorized):
		return ProblemUnauthorized
	case errors.Is(err, memory.ErrReplicaSchema):
		return ProblemSchema
	case errors.Is(err, ErrMisdirected):
		return ProblemAddress
	}
	return ProblemOther
}

// State reads how the last sync went; the zero State when there was none.
func (d Dir) State() State {
	var s State
	if b, err := os.ReadFile(d.state()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// KeepSchemaDiffers records in State that no sync can be done because the server's memories are of another schema, so
// that what an earlier sync said, a refusal of an old token included, is not read as how things are now.
func (d Dir) KeepSchemaDiffers() error {
	unlock, err := d.lock(10 * time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	st := d.State()
	st.At, st.Error = time.Now().UnixMilli(), ProblemSchema
	return d.writeJSON(d.state(), st)
}

// keepRefused records in State that the server refused the connection a, so that it is known before the next sync.
func (d Dir) keepRefused(a Account) {
	// 기다리지 않는다: 잠금을 쥔 받기는 끝에 State를 다시 쓴다. 받기 자신의 요청이 거절된 때는 그 잠금이 자기 것이다.
	unlock, err := d.lock(0)
	if err != nil {
		return
	}
	defer unlock()
	// 그새 다시 로그인했거나 다른 연결이 됐으면 앞 토큰의 거절이다
	if now, ok, err := d.Account(); err != nil || !ok || now.Token != a.Token {
		return
	}
	if st := d.State(); st.Error != ProblemUnauthorized {
		st.Error = ProblemUnauthorized // At은 마지막으로 받아 본 때라 그대로 둔다
		_ = d.writeJSON(d.state(), st) // 적지 못하면 다음 받기가 안다
	}
}

func (d Dir) writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	return config.ReplaceFile(path, append(b, '\n'))
}

// ErrBusy says another process holds the cloud folder.
var ErrBusy = errors.New("another process is syncing")

func (d Dir) lock(wait time.Duration) (func(), error) {
	unlock, ok, err := filelock.Lock(d.lockFile(), wait)
	if err == nil && !ok {
		err = ErrBusy
	}
	return unlock, err
}

// Connect keeps the connection a and starts with an empty replica: the one of an earlier account must not stay. While the
// connection that is there has writes the server does not have, it is *UnsentError and nothing changes.
func (d Dir) Connect(a Account) error {
	return d.leaving(false, nil, func() error {
		err := d.writeJSON(d.account(), a)
		if err == nil {
			_ = os.Remove(d.beforePath())
		}
		return err
	})
}

// Disconnect is Leave of nothing: it forgets the connection and deletes the replica, unless writes are not on the server.
func (d Dir) Disconnect() error { return d.Leave(false, nil) }

// Leave forgets the connection and deletes the replica and the list of writes. The token stays good until the server is told
// (Client.Revoke). With writes that the server does not have it is *UnsentError and nothing changes, unless drop says to
// throw them away or keep is given, which takes them over first. keep runs while no write can be added to the list and
// none is sent; its error stops the leaving.
func (d Dir) Leave(drop bool, keep func() error) error {
	return d.leaving(drop, keep, func() error { return nil })
}

// Words says how many writes wait and were turned down, leaving out a number that is none; "" when both are.
func (c Counts) Words() string {
	var said []string
	if c.Waiting > 0 {
		said = append(said, i18n.T("cloud.count.waiting", c.Waiting))
	}
	if c.Refused > 0 {
		said = append(said, i18n.T("cloud.count.refused", c.Refused))
	}
	return strings.Join(said, ", ")
}

// UnsentError is a connection that was not ended or replaced, as writes of it are not on the server.
type UnsentError struct{ Counts Counts }

func (e *UnsentError) Error() string {
	return i18n.T("cloud.err.unsent_left", e.Counts.Words())
}

// Unsent counts the writes of this connection that the server does not have: those that wait and those it turned down.
// Zero when the device is not connected.
//
// 연결을 끊거나 바꾸는 모든 길이 지우기 전에 묻는 한 곳이다. 쓰기 트랜잭션에서 세어, 넣는 중인 줄은 끝난 뒤에 센다.
func (d Dir) Unsent() (Counts, error) {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return Counts{}, err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return Counts{}, err
	}
	defer w.Close()
	return w.settledCount(a.Device)
}

// ErrLeaving is a write that was not kept, as the connection is ending or has ended.
var ErrLeaving = i18n.Err("cloud.err.leaving")

// ErrListGone is a write that was in the list when the connection was ended or changed: whether it was moved to this
// computer's memories is not known to its caller.
var ErrListGone = i18n.Err("cloud.err.list_gone")

func (d Dir) leaveLock() string { return filepath.Join(string(d), "leave.lock") }

// leaveProbe is how long mayAdd waits for the lock. The writes that ask hold it only for a moment each.
const leaveProbe = 200 * time.Millisecond

// mayAdd says whether no one is ending the connection.
func (d Dir) mayAdd() bool {
	// 바로 포기하지 않는다: 같은 때에 묻는 다른 저장이 쥐고 있을 수 있다.
	unlock, ok, err := filelock.Lock(d.leaveLock(), leaveProbe)
	if ok {
		unlock()
	}
	return err == nil && ok
}

// takesWrites says whether a write made on the connection device may still go in the list. It is asked inside the
// transaction that adds the line: leaving takes leave.lock first and counts in a transaction after, so that a line is
// either counted or not added.
func (d Dir) takesWrites(device string) error {
	if !d.mayAdd() {
		return ErrLeaving
	}
	if a, ok, err := d.Account(); err != nil || !ok || a.Device != device {
		return cmp.Or(err, error(staleConnection{}))
	}
	return nil
}

// staleConnection is ErrLeaving of a write made on a connection that is gone: for its caller it is also a refused one.
type staleConnection struct{}

func (staleConnection) Error() string { return ErrLeaving.Error() }

func (staleConnection) Is(target error) bool {
	return target == ErrLeaving || target == ErrUnauthorized
}

// leaveWait is how long ending the connection waits for a send under way: longer than any one line may take (sendWait).
const leaveWait = 70 * time.Second

// leaving empties the folder of the connection that is there and then does next, all under the locks. 잠금 차례는
// leave.lock, send.lock, sync.lock, ahead.lock이다.
func (d Dir) leaving(drop bool, keep, next func() error) error {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	unlock, ok, err := filelock.Lock(d.leaveLock(), leaveWait)
	if err == nil && !ok {
		err = ErrBusy
	}
	if err != nil {
		return err
	}
	defer unlock()
	gate := func() error {
		if drop || keep != nil {
			return nil
		}
		left, err := d.Unsent()
		if err == nil && left.Waiting+left.Refused > 0 {
			err = &UnsentError{left}
		}
		return err
	}
	if err := gate(); err != nil {
		return err
	}
	var did error
	held, err := d.sending(leaveWait, func() error {
		// 옮기기 전에 다 쥔다: 옮긴 뒤에 잠금을 못 쥐어 그만두면, 옮긴 것과 목록이 둘 다 남아 다시 나간다.
		release, err := d.lock(10 * time.Second)
		if err != nil {
			return err
		}
		defer release()
		unhold, err := d.holdAhead(leaveWait)
		if err != nil {
			return err
		}
		defer unhold()
		if keep != nil {
			if did = keep(); did != nil {
				return nil
			}
		}
		if err := d.clearHeld(drop || keep != nil); err != nil {
			return err
		}
		return next()
	})
	if err == nil && !held {
		err = ErrBusy
	}
	return errors.Join(did, err)
}

// clear deletes what the folder holds of the connection, the list of writes included. Without drop it refuses a connection
// with writes the server does not have. The caller holds leave.lock and sync.lock.
func (d Dir) clear(drop bool) error {
	// 만드는 중인 미리 본 파일이 지운 뒤에 남지 않게 한다. 쥐지 못하면 그냥 지운다: 남은 것은 다음에 만드는 쪽이 지운다.
	if unlock, err := d.holdAhead(aheadWait); err == nil {
		defer unlock()
	}
	return d.clearHeld(drop)
}

// clearHeld is clear for a caller that holds ahead.lock too.
func (d Dir) clearHeld(drop bool) error {
	_, connected, err := d.Account()
	if err != nil && !drop {
		return err
	}
	if !drop {
		if left, err := d.Unsent(); err != nil {
			return err
		} else if left.Waiting+left.Refused > 0 {
			return &UnsentError{left}
		}
	}
	var errs []error
	if connected && exists(d.WaitingDB()) {
		if err := d.emptyList(); err != nil && !drop {
			return err
		} else if err != nil { // 읽지 못하는 목록은 버리겠다고 한 것이라 파일째 지운다
			removeDB(d.WaitingDB())
		}
	}
	for _, p := range slices.Concat([]string{d.account(), d.accessPath(), d.quietPath(), d.oldSent(), d.choice(), d.state(), d.aheadPath()},
		d.aheadFiles(), []string{d.DB(), d.DB() + "-wal", d.DB() + "-shm"}) { // 연결을 먼저 지운다
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	sqlitedb.RemoveRewrites(string(d)) // 사본을 다시 쓰다 꺼진 프로세스가 남긴 것
	return errors.Join(errs...)
}

// emptyList deletes every line and notice of the list, but not the file: its numbers are not given again.
func (d Dir) emptyList() error {
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	return w.empty()
}

// Due says whether a hook should start a sync now: the device is connected, and the last try is a while ago or there is
// something to send (ToSend).
func (d Dir) Due(now time.Time) bool {
	if _, err := os.Stat(d.account()); err != nil {
		return false
	}
	age := now.Sub(time.UnixMilli(d.State().At))
	return age < 0 || age >= syncEvery || d.ToSend(now)
}

// Synced is what a sync did.
type Synced struct {
	Changes int // 받은 기억과 원장 줄
}

// Sync brings the replica up to date, and with it what is read of the writes that wait (OpenView). A sync that another
// process is doing is ErrBusy after wait.
func (d Dir) Sync(ctx context.Context, wait time.Duration) (Synced, error) {
	did, err := d.receive(ctx, wait)
	if err == nil {
		_ = newSender(d).refresh(ctx) // 만들지 못하면 앞의 파일이 남고, 다음 받기나 쓰기가 다시 만든다
	}
	return did, err
}

// receive is Sync of the replica alone. Whether the server answered is kept for the writes of the next minute (WaitingList.away).
func (d Dir) receive(ctx context.Context, wait time.Duration) (Synced, error) {
	unlock, err := d.lock(wait)
	if err != nil {
		return Synced{}, err
	}
	defer unlock()
	a, ok, err := d.Account() // 잠금 안에서 읽는다: 그사이 끊었거나 다른 계정으로 바꿨을 수 있다
	if err != nil || !ok {
		return Synced{}, err
	}
	st := d.State()
	tidy := time.Since(time.UnixMilli(st.Tidy)) > tidyEvery
	did, err := d.pull(ctx, d.Client(a), tidy)
	var listed error // 목록의 탈은 받기의 탈로 적지 않는다: 사본은 새것이다
	switch {
	case err == nil:
		listed = d.settle()
	case did.Changes == 0 && unanswered(err) && !errors.Is(ctx.Err(), context.Canceled):
		listed = d.keepAway()
	}
	st.At, st.Error = time.Now().UnixMilli(), problemOf(err)
	if err == nil {
		st.OK = st.At
		if tidy {
			st.Tidy = st.At
		}
	}
	return did, errors.Join(err, listed, d.writeJSON(d.state(), st))
}

// settle takes the sent writes the replica now holds off the list, and what is too old, at the end of a pull.
func (d Dir) settle() error {
	_ = os.Remove(d.oldSent())
	if !exists(d.WaitingDB()) {
		return nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	_, err = w.Settle(d.position(), true)
	return errors.Join(err, w.SetMeta(MetaAway, ""), w.setTime(metaReached), w.Prune())
}

// keepAway records that the server did not answer (MetaAway).
func (d Dir) keepAway() error {
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	return w.setTime(MetaAway)
}

// unanswered says of an error of a request that no answer of the server came: it is not one of this computer's own.
func unanswered(err error) bool {
	e, ok := errors.AsType[*cloudapi.Error](err)
	return errors.Is(err, ErrUnreachable) || errors.Is(err, ErrNotServer) || errors.Is(err, ErrServer) || errors.Is(err, ErrMisdirected) ||
		errors.Is(err, ErrTooMany) || ok && (e.Code == cloudapi.CodeNotReady || e.Code == cloudapi.CodeTooMany)
}

// oldSent is the file that kept the keys of saves before there was a list. Nothing reads it.
func (d Dir) oldSent() string { return filepath.Join(string(d), "sent.json") }

// receive is Changes with the names of the account's connections, when they are not those of the tag names. A server that
// gives no names leaves them out.
func (c Client) receive(ctx context.Context, at memory.Position, names string) (out cloudapi.ChangesOut, err error) {
	q := url.Values{cloudapi.QueryEpoch: {at.Epoch}, cloudapi.QueryAfter: {strconv.FormatInt(at.Seq, 10)}, cloudapi.QueryNames: {names}}
	return out, c.do(ctx, http.MethodGet, cloudapi.PathChanges+"?"+q.Encode(), nil, &out)
}

// pull takes the changes to the end; tidy also drops the session state of old sessions.
func (d Dir) pull(ctx context.Context, c Client, tidy bool) (Synced, error) {
	var did Synced
	s, err := memory.Open(d.DB())
	if err != nil {
		return did, err
	}
	defer s.Close()
	for {
		at, err := s.ReplicaPosition()
		if err != nil {
			return did, err
		}
		page, err := c.receive(ctx, at, s.ConnectionNames().Tag)
		if err != nil {
			return did, err
		}
		if err := d.applyPage(s, page.Changes); errors.Is(err, memory.ErrReplicaGap) { // 저장의 답이 먼저 들어왔다: 새 위치에서 다시
			if ctx.Err() != nil {
				return did, ctx.Err()
			}
			continue
		} else if err != nil {
			return did, err
		}
		if page.Connections != nil {
			_ = s.SetConnectionNames(*page.Connections) // 적지 못해도 기억은 받았다: Tag가 그대로라 다음 받기에서 다시 온다
		}
		did.Changes += len(page.Items)
		if !page.More {
			if tidy {
				return did, s.PruneReplica()
			}
			return did, nil
		}
	}
}
