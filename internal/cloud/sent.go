package cloud

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 지키는 문장: 부른 쪽이 준 한 멱등 키는 두 곳(계정의 공간, 이 기기)을 통틀어 한 번만 저장된다. 서버 안에서는 서버가, 이 기기
// 안에서는 로컬 DB가 지킨다. 둘 사이는 sent.json이 지킨다: 서버에 적혔거나 적혔을 수 있는 키를 보내기 전에 적어 두고, 이 기기에
// 저장하기 전에 묻는다(Cloud.Sent). 서버가 적지 않았다고 분명히 답하면 지운다. 반대 방향(이 기기에 저장한 키를 서버에 보내지
// 않는 것)은 저장 도구가 로컬 DB를 보고 지킨다. 키 자체는 두지 않고 해시만 둔다.

// The bounds of what is kept: a caller repeats a save soon or never.
const (
	sentMax = 200
	sentFor = 30 * 24 * time.Hour
)

// ErrSavedThere is a save that is not kept on this device because the server has it already.
var ErrSavedThere = i18n.Err("cloud.err.saved_there")

type sentFile struct {
	Device string    `json:"device"` // 다른 연결의 것은 없는 것으로 본다
	Keys   []sentKey `json:"keys"`
}

type sentKey struct {
	Hash  string `json:"hash"`
	At    int64  `json:"at"`
	Saved bool   `json:"saved,omitempty"` // 서버가 저장했다고 답했다. 아니면 모른다
}

func (d Dir) sentPath() string { return filepath.Join(string(d), "sent.json") }

func keyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// sentKeys are the keys kept for the connection device that are not too old. A file that says nothing that can be read, as
// one left empty by a power loss, holds none: an error here would refuse every save with a key until the connection is
// ended. One that cannot be opened is an error, as its keys may still be there.
func (d Dir) sentKeys(device string) ([]sentKey, error) {
	b, err := os.ReadFile(d.sentPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f sentFile
	if json.Unmarshal(b, &f) != nil || f.Device != device {
		return nil, nil
	}
	old := time.Now().Add(-sentFor).UnixMilli()
	return slices.DeleteFunc(f.Keys, func(k sentKey) bool { return k.At < old }), nil
}

// sent says why a save with key must not be kept on this device: ErrSavedThere, ErrUnsure when it is not known whether the
// server has it, nil when the server does not.
func (d Dir) sent(device, key string) error {
	keys, err := d.sentKeys(device)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(keys, func(k sentKey) bool { return k.Hash == keyHash(key) })
	switch {
	case i < 0:
		return nil
	case keys[i].Saved:
		return ErrSavedThere
	}
	return ErrUnsure
}

// setSent changes what is kept of key: change gets what there is (nil when nothing) and gives what to keep (nil: nothing).
func (d Dir) setSent(device, key string, change func(*sentKey) *sentKey) error {
	// 받기의 잠금(sync.lock)은 오래 잡힐 수 있어 따로 둔다.
	unlock, ok, err := filelock.Lock(d.sentPath()+".lock", 10*time.Second)
	if err == nil && !ok {
		err = ErrBusy
	}
	if err != nil {
		return err
	}
	defer unlock()
	keys, err := d.sentKeys(device)
	if err != nil {
		return err
	}
	hash := keyHash(key)
	var was *sentKey
	if i := slices.IndexFunc(keys, func(k sentKey) bool { return k.Hash == hash }); i >= 0 {
		k := keys[i]
		was, keys = &k, slices.Delete(keys, i, i+1)
	}
	if now := change(was); now != nil {
		now.Hash, now.At = hash, time.Now().UnixMilli()
		keys = append(keys, *now)
	}
	return d.writeJSON(d.sentPath(), sentFile{Device: device, Keys: keys[max(0, len(keys)-sentMax):]})
}
