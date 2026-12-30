package cloud

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

// 이 연결이 서버에서 할 수 있는 일은 서버가 답마다 알려 주고, 기기는 access.json에 적어 둔다. state.json에 두지 않는다:
// 받기는 긴 일 끝에 그 파일을 다시 쓰므로, 그동안 다른 프로세스가 알게 된 권한이 지워진다. 권한을 지키는 것은 서버다.
// 이 파일은 서버에 둘 것을 이 기기에 두고, 사람과 AI에게 알리는 데만 쓴다.

type accessFile struct {
	Device string `json:"device"` // 어느 연결의 권한인가. 다른 연결의 것은 없는 것으로 본다
	Access string `json:"access"`
}

func (d Dir) accessPath() string { return filepath.Join(string(d), "access.json") }

// KeepAccess records what the server said the connection device may do (Client.Answered).
func (d Dir) KeepAccess(device, access string) error {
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

// Client is a.Client that records what each answer says the connection may do.
func (d Dir) Client(a Account) Client {
	c := a.Client()
	c.Answered = func(access string) { _ = d.KeepAccess(a.Device, access) } // 적지 못하면 서버의 거절로 다시 안다
	return c
}
