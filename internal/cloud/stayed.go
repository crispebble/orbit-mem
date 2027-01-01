package cloud

import (
	"encoding/json"
	"slices"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// metaStayed keeps what the last push found of the memories it left on the device: a JSON object of stayedOf by memory id. It holds
// no words of them.
const metaStayed = "push_stayed"

type stayedOf struct {
	Version int    `json:"version"`
	Why     string `json:"why"`
}

// verdicts are the reasons of Pushed.Stayed that the server's memories give: the same text gets the same answer again.
var verdicts = []string{PushDiffers, memory.ImportDuplicate, memory.ImportForgotten, memory.ImportInvalid, cloudapi.ImportRefused}

// keepStayed keeps the verdicts of a push of list, in place of those of the push before it.
func (d Dir) keepStayed(list []memory.Memory, stayed map[string]string) error {
	kept := map[string]stayedOf{}
	for _, m := range list {
		if why := stayed[m.ID]; slices.Contains(verdicts, why) {
			kept[m.ID] = stayedOf{m.Version, why}
		}
	}
	if len(kept) == 0 && !exists(d.WaitingDB()) {
		return nil
	}
	v, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	return w.SetMeta(metaStayed, string(v))
}

// Stays gives why a push leaves a memory on the device, "" for one that it may move: PushSecret, or what the server said of this
// version of it at the last push (Pushed.Stayed). A memory that was changed since may move. The memories are given as Clean takes them.
func (d Dir) Stays() (func(memory.Memory) string, error) {
	kept := map[string]stayedOf{}
	if exists(d.WaitingDB()) {
		w, err := d.OpenWaiting()
		if err != nil {
			return nil, err
		}
		defer w.Close()
		v, err := w.Meta(metaStayed)
		if err != nil {
			return nil, err
		}
		if v != "" && json.Unmarshal([]byte(v), &kept) != nil {
			kept = nil // 못 읽으면 옮길 수 있다고 본다: 다음 push가 다시 정한다
		}
	}
	return func(m memory.Memory) string {
		if !Clean(m) {
			return PushSecret
		}
		if was, ok := kept[m.ID]; ok && was.Version == m.Version {
			return was.Why
		}
		return ""
	}, nil
}
