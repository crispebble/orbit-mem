package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

// 이 연결이 서버에서 할 수 있는 일은 서버가 답마다 알려 주고, 기기는 access.json에 적어 둔다. state.json에 두지 않는다:
// 받기는 긴 일 끝에 그 파일을 다시 쓰므로, 그동안 다른 프로세스가 알게 된 권한이 지워진다. 권한을 지키는 것은 서버다.
// 이 파일은 서버에 둘 것을 이 기기에 두고, 사람과 AI에게 알리는 데만 쓴다.
//
// 적어 둔 것은 사람이 그새 바꿨을 수 있다. 읽기 전용이라고 아는 기기는 쓰기에서 그것을 따르기 전에 서버에 묻는다(StillReadOnly,
// confirm). 쓸 수 있다고 아는 기기와 읽기만 하는 일(회상, 찾기, 읽기, 훅)은 묻지 않는다.

// AskWait is how long a save waits for the server to say what the connection may do, and askQuiet how long saves do not
// ask again after a server that let AskWait pass: of saves in a row without a network only the first waits. Tests change
// them.
var (
	AskWait  = 2 * time.Second
	askQuiet = time.Minute
)

type accessFile struct {
	Device string `json:"device"` // 어느 연결의 권한인가. 다른 연결의 것은 없는 것으로 본다
	Access string `json:"access"`
}

func (d Dir) accessPath() string { return filepath.Join(string(d), "access.json") }

// quietPath is a file whose time is when the server last let AskWait pass.
func (d Dir) quietPath() string { return filepath.Join(string(d), "access.unanswered") }

// KeepAccess records what the server said the connection device may do (Client.Answered).
func (d Dir) KeepAccess(device, access string) error {
	_ = os.Remove(d.quietPath()) // 답이 왔다
	now := accessFile{Device: device, Access: access}
	if d.kept() == now {
		return nil
	}
	return d.writeJSON(d.accessPath(), now)
}

// kept is what the file says; the zero accessFile when there is none that can be read.
func (d Dir) kept() accessFile {
	var f accessFile
	if b, err := os.ReadFile(d.accessPath()); err == nil && json.Unmarshal(b, &f) != nil {
		return accessFile{}
	}
	return f
}

// ReadOnly says whether this device's connection is known to be read only. A device that was never told, as with a server
// of before 0.28, is not.
func (d Dir) ReadOnly() bool {
	a, ok, err := d.Account()
	return ok && err == nil && d.readOnly(a)
}

func (d Dir) readOnly(a Account) bool {
	return d.kept() == accessFile{Device: a.Device, Access: cloudapi.AccessRead}
}

// StillReadOnly asks the server before a write acts on the belief that this connection only reads. It is false, with no
// request, when the device does not believe that, and false when the server says that the connection may write now. The
// error is ErrUnauthorized for a connection that was ended. With no answer the belief stands.
func (d Dir) StillReadOnly(ctx context.Context) (bool, error) {
	a, ok, err := d.Account()
	if err != nil || !ok || !d.readOnly(a) {
		return false, err
	}
	readOnly, err := d.ask(ctx, a)
	if !errors.Is(err, ErrUnauthorized) {
		err = nil
	}
	return readOnly, err
}

// ask is StillReadOnly's request: the list of devices, which the server gives only to a connection that may write. Its
// answer says the access either way, and it sends nothing of what is to be written. The error is that of the request.
func (d Dir) ask(ctx context.Context, a Account) (bool, error) {
	_, err := d.Client(a).Devices(ctx)
	switch {
	case err == nil: // 권한을 말하지 않는 예전 서버의 연결은 모두 쓴다
		_ = d.KeepAccess(a.Device, cloudapi.AccessWrite)
		return false, nil
	case errors.Is(err, ErrUnauthorized):
		return false, err
	}
	return d.readOnly(a), err // 거절이나 다른 답이 알려 준 권한은 Client가 적었다
}

// confirm is StillReadOnly for a save, which an AI waits on: it waits AskWait at most, and not at all for askQuiet after
// that was not enough or the server was found to be out of reach. A connection that was ended is not read only: what it sends is refused with that reason.
func (d Dir) confirm(a Account) bool {
	if d.away() {
		return true
	}
	if f, err := os.Stat(d.quietPath()); err == nil {
		if age := time.Since(f.ModTime()); age >= 0 && age < askQuiet {
			return true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), AskWait)
	defer cancel()
	readOnly, err := d.ask(ctx, a)
	if readOnly && unanswered(err) {
		_ = d.keepAway()
	}
	if readOnly && errors.Is(ctx.Err(), context.DeadlineExceeded) { // 바로 실패한 것은 기다린 것이 없어 적지 않는다
		_ = d.writeJSON(d.quietPath(), struct{}{})
	}
	return readOnly
}

// Client is a.Client that records what each answer says the connection may do, and that the server refused it.
func (d Dir) Client(a Account) Client {
	c := a.Client()
	c.Answered = func(access string) { _ = d.KeepAccess(a.Device, access) } // 적지 못하면 서버의 거절로 다시 안다
	c.Refused = func() { d.keepRefused(a) }
	return c
}
