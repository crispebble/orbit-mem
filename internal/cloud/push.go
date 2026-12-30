package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// pushWait is how long one request of a push waits, tooManyWait how long a push waits when the server says it is too fast.
var (
	pushWait    = time.Minute
	tooManyWait = 15 * time.Second
)

// ErrPushCut is a push the connection became read only during: what was sent before is on the server.
var ErrPushCut = i18n.Err("cloud.err.push_cut")

// ErrNoRoom is a push of more than the account has room left for: nothing of it was sent.
var ErrNoRoom = i18n.Err("cloud.err.no_room")

// ErrPushFull is a push the server ran out of room during: what was sent before may be on the server, and every memory is
// still on the device. Run again once there is room, it goes on.
var ErrPushFull = i18n.Err("cloud.err.push_full")

// maxImportBytes is about how large the memories of one request are, well under cloudapi.MaxBody.
const maxImportBytes = 512 << 10

// PushSecret and PushDiffers are reasons a memory stays on the device, beside the server's (cloudapi.ImportOut).
const (
	PushSecret  = "secret"  // 비밀값이나 막힌 글이 들었다: 보내지 않았다
	PushDiffers = "differs" // 같은 id의 다른 글이 이미 클라우드에 있다
	PushMissing = "missing" // 보냈는데 받은 사본에 없다
)

// Pushed is what a push did.
type Pushed struct {
	Moved    []string          `json:"moved"`              // 클라우드로 옮겨 이 기기에서 뺀 것
	Stayed   map[string]string `json:"stayed,omitempty"`   // 이 기기에 남은 것과 까닭
	Unpinned []string          `json:"unpinned,omitempty"` // 상시 핵심에 자리가 없던 것
	Linked   int               `json:"linked"`
}

// ToPush are the memories of s the choice takes, whole. Those put away stay on the device.
func (c Choice) ToPush(s *memory.Store) ([]memory.Memory, error) {
	list, err := s.Export(memory.StateCurrent, memory.StateSuperseded)
	return slices.DeleteFunc(list, func(m memory.Memory) bool { return !c.Takes(m.Scope) }), err
}

// Push sends list to the space, takes the space's memories, and only then deletes from s those whose words came back
// the same. A push that stopped on the way can be run again. The caller has kept a copy of s. When the account has no
// room for list, nothing is sent: ErrNoRoom. ErrPushCut and ErrPushFull are pushes that stopped with part of it sent.
func (d Dir) Push(ctx context.Context, s *memory.Store, list []memory.Memory) (Pushed, error) {
	out := Pushed{Moved: []string{}, Stayed: map[string]string{}}
	a, ok, err := d.Account()
	if err != nil || !ok {
		return out, err
	}
	c := d.Client(a)
	if err := d.fits(ctx, c, list); err != nil {
		return out, err
	}
	var batch cloudapi.ImportIn
	size := 0
	took := false // 서버가 받은 요청이 있다
	flush := func() error {
		if len(batch.Memories)+len(batch.Links) == 0 {
			return nil
		}
		res, err := c.importIn(ctx, batch)
		if took && errors.Is(err, mcpserver.ErrReadOnly) { // 앞의 것은 이미 서버에 있다
			return ErrPushCut
		}
		var refused *cloudapi.Error
		if errors.As(err, &refused) && refused.Code == cloudapi.CodeFull { // 한 요청 안의 앞부분도 들어갔을 수 있다
			return i18n.Errorf("cloud.err.push_full_why", ErrPushFull, err)
		}
		if err != nil {
			return err
		}
		took = true
		for id, status := range res.Status {
			if status != memory.ImportDone && status != memory.ImportExists {
				out.Stayed[id] = status
			}
		}
		out.Unpinned = append(out.Unpinned, res.Unpinned...)
		out.Linked += res.Linked
		batch, size = cloudapi.ImportIn{}, 0
		return nil
	}
	var links []cloudapi.ImportLink
	seen := map[string]bool{}
	for _, m := range list {
		if !clean(m) {
			out.Stayed[m.ID] = PushSecret
			continue
		}
		for _, l := range m.Links {
			if !seen[l.ID] && memory.ScreenEntry([]string{l.Note}, nil) == nil { // 양쪽 기억에 다 있다
				seen[l.ID] = true
				links = append(links, cloudapi.ImportLink{From: m.ID, To: l.MemoryID, Kind: l.Kind, Note: l.Note, Origin: l.Origin})
			}
		}
		m.Links = nil
		b, err := json.Marshal(m)
		if err != nil {
			return out, err
		}
		if size+len(b) > maxImportBytes || len(batch.Memories) == cloudapi.MaxImport {
			if err := flush(); err != nil {
				return out, err
			}
		}
		batch.Memories, size = append(batch.Memories, m), size+len(b)
	}
	if err := flush(); err != nil {
		return out, err
	}
	for part := range slices.Chunk(links, cloudapi.MaxImport) { // 이을 기억이 다 간 다음에
		batch.Links = part
		if err := flush(); err != nil {
			return out, err
		}
	}
	if _, err := d.Sync(ctx, pushWait); err != nil {
		return out, err
	}
	got, _, err := memory.OpenRead(d.DB())
	if err != nil {
		return out, err
	}
	defer got.Close()
	for _, m := range list {
		if out.Stayed[m.ID] != "" {
			continue
		}
		there, err := got.Get(m.ID)
		switch {
		case errors.Is(err, memory.ErrNotFound):
			out.Stayed[m.ID] = PushMissing
		case err != nil:
			return out, err
		case there.Title != m.Title || there.Body != m.Body:
			out.Stayed[m.ID] = PushDiffers
		default:
			out.Moved = append(out.Moved, m.ID)
		}
	}
	out.Moved, err = s.MoveOut(out.Moved)
	return out, err
}

// fits refuses, before anything is sent, a push that the account has no room for. The replica is brought up to date
// first: only what the server does not have takes room.
func (d Dir) fits(ctx context.Context, c Client, list []memory.Memory) error {
	if _, err := d.Sync(ctx, pushWait); err != nil {
		return err
	}
	room, err := c.room(ctx)
	if errors.Is(err, ErrNotServer) { // 0.29 전의 서버에는 이 길이 없다
		return nil
	}
	if err != nil || room.Limit == 0 {
		return err
	}
	need, err := d.sizeOfNew(list)
	if err != nil {
		return err
	}
	if need > room.Left {
		return i18n.Errorf("cloud.err.no_room_sizes", ErrNoRoom, sizeText(need), sizeText(room.Left))
	}
	return nil
}

// sizeOfNew is about how much the server's DB grows by the memories of list that it does not have. They are put into a
// DB of their own and measured, as their JSON says too little of it (the DB was 4.6 times as large); a tenth is added.
func (d Dir) sizeOfNew(list []memory.Memory) (int64, error) {
	have, _, err := memory.OpenRead(d.DB())
	if err != nil {
		return 0, err
	}
	defer have.Close()
	// 기억의 글이 든 파일이라 본인만 읽는 클라우드 폴더에 둔다
	dir, err := os.MkdirTemp(string(d), "room-*")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	s, err := memory.Open(filepath.Join(dir, "memory.db"))
	if err != nil {
		return 0, err
	}
	defer s.Close()
	empty, err := s.Used()
	if err != nil {
		return 0, err
	}
	for _, m := range list {
		if !clean(m) || have.Exists(m.ID) {
			continue
		}
		if _, err := s.ImportWith(m, "room", false); err != nil {
			return 0, err
		}
	}
	used, err := s.Used()
	return (used - empty) * 11 / 10, err
}

func sizeText(bytes int64) string {
	if bytes < 1<<20 {
		return fmt.Sprintf("%dKB", bytes>>10)
	}
	return fmt.Sprintf("%.1fMB", float64(bytes)/(1<<20))
}

// clean says whether m may leave the device: the check a save has.
func clean(m memory.Memory) bool {
	texts := append([]string{m.Title, m.Body, m.Topic}, m.Tags...)
	if memory.ScreenEntry(append(texts, m.Aliases...), m.Sources) != nil {
		return false
	}
	return !slices.ContainsFunc(m.Sources, func(src memory.Source) bool {
		return memory.MaskSecrets(src.Excerpt) != src.Excerpt || memory.MaskSecrets(src.Ref) != src.Ref
	})
}

func (c Client) importIn(ctx context.Context, in cloudapi.ImportIn) (out cloudapi.ImportOut, err error) {
	for try := 0; ; try++ {
		err = func() error {
			ctx, cancel := context.WithTimeout(ctx, pushWait)
			defer cancel()
			return c.do(ctx, http.MethodPost, cloudapi.PathImport, in, &out)
		}()
		if !errors.Is(err, ErrTooMany) || try == 5 {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(tooManyWait):
		}
	}
}

// Kept is what Keep did.
type Kept struct {
	Kept      []string `json:"kept"`
	Skipped   []string `json:"skipped,omitempty"`   // 이미 있거나 이 기기에서 지운 것
	Elsewhere int      `json:"elsewhere,omitempty"` // 다른 기기의 폴더에 묶인 것
	Unpinned  []string `json:"unpinned,omitempty"`
}

// Keep copies the memories of the replica into s, for a device that goes on without the server. The caller has kept a
// copy of s.
func (d Dir) Keep(s *memory.Store) (Kept, error) {
	out := Kept{Kept: []string{}}
	a, ok, err := d.Account()
	if err != nil || !ok {
		return out, err
	}
	from, _, err := memory.OpenRead(d.DB())
	if err != nil {
		return out, err
	}
	defer from.Close()
	list, err := from.Export()
	if err != nil {
		return out, err
	}
	reason := "import: " + a.URL
	who := memory.Who{Actor: memory.ActorUser}
	var added []memory.Memory
	for _, m := range list {
		if m.Scope, m.Project, ok = place.FromDevice(m.Scope, m.Project, a.Device); !ok {
			out.Elsewhere++
			continue
		}
		res, err := s.ImportWith(m, reason, false)
		if err != nil {
			return out, err
		}
		if res.Status != memory.ImportDone {
			out.Skipped = append(out.Skipped, m.ID)
			continue
		}
		if m.Pinned {
			if _, _, err := s.SetPin(m.ID, true, who); err != nil {
				out.Unpinned = append(out.Unpinned, m.ID)
			}
		}
		out.Kept, added = append(out.Kept, m.ID), append(added, m)
	}
	for _, m := range added {
		for _, l := range m.Links {
			if s.Exists(l.MemoryID) {
				_, _, _ = s.Link(memory.LinkInput{From: m.ID, To: l.MemoryID, Kind: l.Kind, Note: l.Note, Origin: l.Origin, OriginRef: reason})
			}
		}
	}
	return out, nil
}
