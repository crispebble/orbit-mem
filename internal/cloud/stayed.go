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
var verdicts = []string{PushDiffers, PushElsewhere, memory.ImportDuplicate, memory.ImportForgotten, memory.ImportInvalid, cloudapi.ImportRefused}

// keepStayed keeps the verdicts of a push of list, in place of those of the push before it but for the memories it did not ask the
// server about (PushWaits).
func (d Dir) keepStayed(list []memory.Memory, stayed map[string]string) error {
	kept := map[string]stayedOf{}
	waits := false
	for _, m := range list {
		why := stayed[m.ID]
		if slices.Contains(verdicts, why) {
			kept[m.ID] = stayedOf{m.Version, why}
		}
		waits = waits || why == PushWaits
	}
	if len(kept) == 0 && !exists(d.WaitingDB()) {
		return nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return err
	}
	defer w.Close()
	if waits {
		before, err := w.stayed()
		if err != nil {
			return err
		}
		for id, was := range before {
			if stayed[id] == PushWaits {
				kept[id] = was
			}
		}
	}
	v, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return w.SetMeta(metaStayed, string(v))
}

// stayed reads metaStayed.
func (w *WaitingList) stayed() (map[string]stayedOf, error) {
	v, err := w.Meta(metaStayed)
	kept := map[string]stayedOf{}
	if err == nil && v != "" && json.Unmarshal([]byte(v), &kept) != nil {
		kept = nil // 못 읽으면 옮길 수 있다고 본다: 다음 push가 다시 정한다
	}
	return kept, err
}

// Stays gives why a push leaves a memory on the device, "" for one that it may move: PushSecret, or what the server said of this
// version of it at the last push (Pushed.Stayed). A memory that was changed since may move. The memories are given as Clean takes them.
func (d Dir) Stays() (func(memory.Memory) string, error) {
	var kept map[string]stayedOf
	if exists(d.WaitingDB()) {
		w, err := d.OpenWaiting()
		if err != nil {
			return nil, err
		}
		defer w.Close()
		if kept, err = w.stayed(); err != nil {
			return nil, err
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
