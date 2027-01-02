package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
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

// PushSecret and the others are reasons a memory stays on the device, beside the server's (cloudapi.ImportOut).
const (
	PushSecret    = "secret"    // 비밀값이나 막힌 글이 들었다: 보내지 않았다
	PushDiffers   = "differs"   // 같은 id의 기억이 다른 내용으로 이미 클라우드에 있다
	PushMissing   = "missing"   // 보냈는데 받은 사본에 없다
	PushWaits     = "waits"     // 아직 보내지 못한 쓰기와 겹친다(PushBehind): 보내지 않았다
	PushElsewhere = "elsewhere" // 클라우드에서는 다른 연결의 폴더에 묶여 있다
	PushChanged   = "changed"   // 옮기는 사이에 이 기기에서 바뀌었다: 클라우드에는 바뀌기 전의 것이 있다
)

// Pushed is what a push did.
type Pushed struct {
	Moved    []string          `json:"moved"`              // 클라우드로 옮겨 이 기기에서 뺀 것
	Stayed   map[string]string `json:"stayed,omitempty"`   // 이 기기에 남은 것과 까닭
	Unpinned []string          `json:"unpinned,omitempty"` // 상시 핵심에 자리가 없던 것
	Linked   int               `json:"linked"`
	Unlinked int               `json:"unlinked,omitempty"` // 한쪽만 옮겨져 없어진 연결
	Erased   []string          `json:"erased,omitempty"`   // 옮기는 사이에 이 기기에서 영구 삭제한 것: 클라우드에는 있다
}

// ToPush are the memories of s the choice takes, whole. Those put away stay on the device. read is where the ledger of s stood
// before they were read, for Push.
func (c Choice) ToPush(s *memory.Store) (list []memory.Memory, read int64, err error) {
	if read, err = s.LedgerHead(); err != nil { // 기억보다 먼저 읽는다: 그사이 바뀐 것은 바뀐 것으로 본다
		return nil, 0, err
	}
	list, err = s.Export(memory.StateCurrent, memory.StateSuperseded)
	return slices.DeleteFunc(list, func(m memory.Memory) bool { return !c.Takes(m.Scope) }), read, err
}

// Push sends list to the space, takes the space's memories, and only then deletes from s those whose words came back
// the same and that were not changed here since they were read (ToPush gives list and read). A push that stopped on the way can be run again. The caller has kept a copy of s. When the account has no
// room for list, nothing is sent: ErrNoRoom. Those that a write which waits deals with stay (PushBehind). ErrPushCut
// and ErrPushFull are pushes that stopped with part of it sent.
func (d Dir) Push(ctx context.Context, s *memory.Store, list []memory.Memory, read int64) (Pushed, error) {
	out := Pushed{Moved: []string{}, Stayed: map[string]string{}}
	a, ok, err := d.Account()
	if err != nil || !ok {
		return out, err
	}
	behind, err := d.PushBehind(list)
	if err != nil {
		return out, err
	}
	all := list
	list = nil
	for _, m := range all {
		switch {
		case !behind[m.ID]:
			list = append(list, m)
		case !Clean(m): // 저장이 간 뒤에도 남는다
			out.Stayed[m.ID] = PushSecret
		default:
			out.Stayed[m.ID] = PushWaits
		}
	}
	c := d.Client(a)
	if err := d.fits(ctx, c, list); err != nil {
		return out, err
	}
	var batch cloudapi.ImportIn
	size := 0
	took := false             // 서버가 받은 요청이 있다
	made := map[string]bool{} // 지금 들어간 것: 서버의 것이 곧 보낸 것이다
	epoch, err := d.epoch()
	if err != nil {
		return out, err
	}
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
		shared := map[string]memory.SharedAt{}
		for _, m := range batch.Memories {
			switch status := res.Status[m.ID]; status {
			case memory.ImportDone:
				shared[m.ID], made[m.ID] = memory.SharedAt{Row: read, Epoch: epoch, Version: m.Version}, true
			case memory.ImportExists, "":
			default:
				out.Stayed[m.ID] = status
			}
		}
		if err := s.MarkShared(shared); err != nil {
			return err
		}
		out.Unpinned = append(out.Unpinned, res.Unpinned...)
		out.Linked += res.Linked
		batch, size = cloudapi.ImportIn{}, 0
		return nil
	}
	var links []cloudapi.ImportLink
	seen := map[string]bool{}
	for _, m := range list {
		if !Clean(m) {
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
	unchanged, err := s.Unchanged()
	if err != nil {
		return out, err
	}
	now, err := got.ReplicaPosition()
	if err != nil {
		return out, err
	}
	linked := map[string]bool{} // 클라우드의 연결: 두 기억의 id
	for _, m := range list {
		if out.Stayed[m.ID] != "" {
			continue
		}
		there, err := got.Get(m.ID)
		if errors.Is(err, memory.ErrNotFound) {
			out.Stayed[m.ID] = PushMissing
			continue
		}
		if err != nil {
			return out, err
		}
		if slices.Contains(out.Unpinned, m.ID) {
			there.Pinned = m.Pinned // 자리가 없던 것은 따로 말한다
		}
		if !made[m.ID] && elsewhere(there, m, a.Device) { // 서버의 것이 나중 것이어도, 여기서 빼면 이 폴더에서는 보이지 않는다
			out.Stayed[m.ID] = PushElsewhere
			continue
		}
		if then, ok := unchanged[m.ID]; !made[m.ID] && !mayGo(there, asThere(m, a.Device), then, ok && then.Epoch == now.Epoch, s.Exists) {
			out.Stayed[m.ID] = PushDiffers
			continue
		}
		out.Moved = append(out.Moved, m.ID)
		for _, l := range there.Links {
			linked[pairOf(m.ID, l.MemoryID)] = true
		}
	}
	gone, err := s.MoveOut(out.Moved, read)
	if err != nil {
		return out, err
	}
	out.Moved, out.Erased = append([]string{}, gone.Moved...), gone.Forgotten
	for _, id := range gone.Changed {
		out.Stayed[id] = PushChanged
	}
	out.Unlinked = cutLinks(list, out.Moved, linked)
	_ = d.keepStayed(all, out.Stayed) // 옮기기는 끝났다: 못 적으면 cloud status가 옮길 수 있는 것으로 셀 뿐이다
	return out, nil
}

// mayGo says whether m, a memory of this device, may go for there, the one that the server had already: they are the same, or m was
// not changed since they were (unchanged, as then says) and the server's was. here says which memories this device has.
//
// 서버의 버전이 그때보다 높지 않은데 다르면 옛 사본으로 되살린 서버다: 이 기기의 것이 나중 것이다.
func mayGo(there, m memory.Memory, then memory.SharedAt, unchanged bool, here func(id string) bool) bool {
	if unchanged && then.Unpinned {
		there.Pinned = m.Pinned // 자리가 없어 못 올린 것이지 사람이 내린 것이 아니다
	}
	if unchanged && there.Version > then.Version {
		return true
	}
	return memory.Same(there, m) && (unchanged || !slices.ContainsFunc(there.Links, func(l memory.MemoryLink) bool { // 여기서 뗀 연결
		return here(l.MemoryID) && !slices.ContainsFunc(m.Links, func(own memory.MemoryLink) bool { return own.MemoryID == l.MemoryID })
	}))
}

// elsewhere says whether there is of a folder of another device than device that has the path of the folder of m.
func elsewhere(there, m memory.Memory, device string) bool {
	old := place.DeviceOf(there.Scope, there.Project)
	scope, project, _ := place.FromDevice(there.Scope, there.Project, old)
	return old != "" && old != device && scope == m.Scope && project == m.Project
}

// epoch names the store that the replica is of.
func (d Dir) epoch() (string, error) {
	s, _, err := memory.OpenRead(d.DB())
	if err != nil {
		return "", err
	}
	defer s.Close()
	at, err := s.ReplicaPosition()
	return at.Epoch, err
}

// asThere is m with the names the server has for where it applies.
func asThere(m memory.Memory, device string) memory.Memory {
	m.Scope, m.Project = place.ToDevice(m.Scope, m.Project, device)
	return m
}

func pairOf(a, b string) string { return min(a, b) + " " + max(a, b) }

// cutLinks is how many links of list MoveOut deleted with one end, moved, while the server (linked) has none for them.
func cutLinks(list []memory.Memory, moved []string, linked map[string]bool) int {
	went, cut := map[string]bool{}, map[string]bool{}
	for _, id := range moved {
		went[id] = true
	}
	for _, m := range list {
		for _, l := range m.Links {
			if went[m.ID] != went[l.MemoryID] && !linked[pairOf(m.ID, l.MemoryID)] {
				cut[l.ID] = true
			}
		}
	}
	return len(cut)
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
// That DB is in memory only: no file holds the memories, also when the program dies on the way.
func (d Dir) sizeOfNew(list []memory.Memory) (int64, error) {
	have, _, err := memory.OpenRead(d.DB())
	if err != nil {
		return 0, err
	}
	defer have.Close()
	s, err := memory.Open(":memory:")
	if err != nil {
		return 0, err
	}
	defer s.Close()
	empty, err := s.Used()
	if err != nil {
		return 0, err
	}
	for _, m := range list {
		if !Clean(m) || have.Exists(m.ID) {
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

// Clean says whether m may leave the device: the check a save has. Push leaves every other memory where it is (PushSecret),
// however often it is run. m has its sources, as Store.Get and Store.Export give it.
func Clean(m memory.Memory) bool {
	texts := append([]string{m.Title, m.Body, m.Topic}, m.Tags...)
	if memory.ScreenEntry(append(texts, m.Aliases...), m.Sources) != nil || memory.ScreenScope(m.Scope, m.Project) != nil {
		return false
	}
	return !slices.ContainsFunc(m.Sources, func(src memory.Source) bool {
		return memory.MaskSecrets(src.Excerpt) != src.Excerpt || memory.MaskSecrets(src.Ref) != src.Ref
	})
}

// The parts of a memory Unclean names. A topic, the sources and where it applies cannot be edited.
const (
	PartTitle   = "title"
	PartBody    = "body"
	PartTopic   = "topic"
	PartTags    = "tags"
	PartAliases = "aliases"
	PartSources = "sources"
	PartScope   = "scope"
)

// Unclean are the parts of m, which is not Clean, that hold what keeps it on the device. It is empty when no part does by itself.
func Unclean(m memory.Memory) (parts []string) {
	for _, p := range []struct {
		name string
		only memory.Memory
	}{{PartTitle, memory.Memory{Title: m.Title}}, {PartBody, memory.Memory{Body: m.Body}}, {PartTopic, memory.Memory{Topic: m.Topic}},
		{PartTags, memory.Memory{Tags: m.Tags}}, {PartAliases, memory.Memory{Aliases: m.Aliases}}, {PartSources, memory.Memory{Sources: m.Sources}},
		{PartScope, memory.Memory{Scope: m.Scope, Project: m.Project}}} {
		if !Clean(p.only) {
			parts = append(parts, p.name)
		}
	}
	return parts
}

func (c Client) importIn(ctx context.Context, in cloudapi.ImportIn) (out cloudapi.ImportOut, err error) {
	for try := 0; ; try++ {
		err = func() error {
			ctx, cancel := context.WithTimeout(ctx, pushWait)
			defer cancel()
			return ofRequest(c.do(ctx, http.MethodPost, cloudapi.PathImport, in, &out))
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
	Unpinned  []string `json:"unpinned,omitempty"`  // in the core there and not in this device's
	// Left are the writes the server does not have that did not end up in the memories here, whatever kept them out: the
	// list goes with the connection, so the caller keeps them for the person first.
	Left []Left `json:"left,omitempty"`
}

// Left is what one write wanted of a memory and Keep did not leave in this device's memories.
type Left struct {
	Memory string `json:"memory,omitempty"`
	Action string `json:"action"` // Unsent.Action, or "copy" for a memory that was not copied
	Title  string `json:"title"`
	Body   string `json:"body,omitempty"` // empty when the write wrote no text
	At     int64  `json:"at"`             // when it was written (Unix ms)
	Why    string `json:"why,omitempty"`  // why the server turned it down
	Wants  []Want `json:"wants,omitempty"`
}

// Want is one thing of a Left, said so that a person can do it again. What is "title", "state", "kind", "place", "topic",
// "retention", "pin", "unpin", "reviewDays", "reviewDue", "expiresAt", "staleReason" or "reviewed"; "tag+", "tag-",
// "alias+", "alias-", "tool+" or "tool-" for one element; "tags", "aliases" or "tools" for a whole list; "replacedBy",
// "link" or "unlink" with the other memory; "revert" for a revert that could not be read; or "otherText" for a memory
// whose text here is another one.
type Want struct {
	What   string `json:"what"`
	Value  string `json:"value,omitempty"`
	Memory string `json:"memory,omitempty"` // the other memory
	Title  string `json:"title,omitempty"`  // the title of the other memory
}

// Keep copies the memories of the account into s, for a device that goes on without the server: the replica with the writes
// that are not on the server. A new memory that the server turned down, or that could not be seen ahead, is made of the
// last text written of it, unless that write put it away. It does not change the text or the state of a memory that s holds
// already, but for the rule of ImportWith on a topic, and replaces or links nothing by itself: what the writes wanted, and
// the text s did not take, is compared with s (Kept.Left). Called again it gives the same.
// The caller has kept a copy of s, and holds the list and what is seen ahead still (Leave).
func (d Dir) Keep(s *memory.Store) (Kept, error) {
	out := Kept{Kept: []string{}}
	a, ok, err := d.Account()
	if err != nil || !ok {
		return out, err
	}
	from, lines, err := d.keptFrom(a)
	if err != nil {
		return out, err
	}
	defer from.Close()
	list, err := from.Export()
	if err != nil {
		return out, err
	}
	erasing, err := d.Erasing()
	if err != nil {
		return out, err
	}
	list = slices.DeleteFunc(list, func(m memory.Memory) bool { return slices.Contains(erasing, m.ID) }) // 완전히 지웠는데 사본에서 못 뺀 것이다
	var unseen []Queued                                                                                  // 읽는 것에 담기지 않은 줄
	for _, q := range lines {
		if there, err := applied(from, q.Op); err != nil {
			return out, err
		} else if !there && q.Kind == KindTool && q.State != StateSent {
			unseen = append(unseen, q)
		}
	}
	added := map[string]bool{}
	for _, q := range unseen {
		if q.Memory == "" || from.Exists(q.Memory) || added[q.Memory] {
			continue
		}
		added[q.Memory] = true // 치운 것도 다시 보지 않는다
		m, ok, err := d.madeBy(q, unseen)
		if err != nil {
			return out, err
		}
		if ok {
			list = append(list, m)
		}
	}

	reason := memory.ImportReason(a.URL)
	who := memory.Who{Actor: memory.ActorUser}
	differs := map[string]bool{}
	var taken []memory.Memory
	for _, m := range list {
		scope, project, here := place.FromDevice(m.Scope, m.Project, a.Device)
		if !here {
			out.Elsewhere++
			continue
		}
		m.Scope, m.Project = scope, project
		taken = append(taken, m)
		res, err := s.ImportWith(m, reason, false)
		if err != nil {
			return out, err
		}
		if res.Status != memory.ImportDone {
			out.Skipped = append(out.Skipped, m.ID)
			differs[m.ID] = res.Status == memory.ImportExists || res.Status == memory.ImportDuplicate
			continue
		}
		if m.Pinned {
			_, _, _ = s.SetPin(m.ID, true, who) // 자리가 없으면 아래에서 말한다
		}
		out.Kept = append(out.Kept, m.ID)
	}
	// 앞서 그친 Keep이 들이기만 한 것도 여기서 드러난다. 사람이 이 기기에서 내린 것일 수도 있어 올리지는 않는다.
	for _, m := range taken {
		if !m.Pinned {
			continue
		}
		if here, err := s.Get(m.ID); err == nil && !here.Pinned {
			out.Unpinned = append(out.Unpinned, m.ID)
		} else if err != nil && !errors.Is(err, memory.ErrNotFound) {
			return out, err
		}
	}
	// 앞서 그친 Keep이 들인 것까지 잇는다.
	for _, m := range taken {
		for _, l := range m.Links {
			if s.Exists(m.ID) && s.Exists(l.MemoryID) {
				_, _, _ = s.Link(memory.LinkInput{From: m.ID, To: l.MemoryID, Kind: l.Kind, Note: l.Note, Origin: l.Origin, OriginRef: reason})
			}
		}
	}
	if err := d.markKept(s, taken, out.Kept, a.Device); err != nil {
		return out, err
	}
	aims, err := aimsOf(from, a.Device, lines)
	if err != nil {
		return out, err
	}
	// 들인 뒤에 견준다: 빠지는 까닭이 무엇이든 여기에 없으면 남은 것이다.
	if out.Left, err = aims.left(s); err != nil {
		return out, err
	}
	out.Left, err = differing(s, taken, differs, out.Left)
	return out, err
}

// markKept keeps, for a push to the same server later, which memories of taken s has as the server has them: not those with a write
// that is not there, nor those that s had already with other contents. added are the ids that were not in s before.
func (d Dir) markKept(s *memory.Store, taken []memory.Memory, added []string, device string) error {
	server, _, err := memory.OpenRead(d.DB())
	if err != nil {
		return err
	}
	defer server.Close()
	at, err := server.ReplicaPosition()
	if err != nil {
		return err
	}
	row, err := s.LedgerHead() // 견주기 전에 읽는다: 그 뒤에 바뀐 것은 바뀐 것으로 본다
	if err != nil {
		return err
	}
	shared := map[string]memory.SharedAt{}
	for _, m := range taken {
		there, err := server.Get(m.ID)
		if errors.Is(err, memory.ErrNotFound) || err == nil && !memory.Same(there, asThere(m, device)) { // 보내지 못한 쓰기가 들었다
			continue
		}
		if err != nil {
			return err
		}
		here, err := s.Get(m.ID)
		if errors.Is(err, memory.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		unpinned := m.Pinned && !here.Pinned && slices.Contains(added, m.ID)
		if m.Pinned = m.Pinned && !unpinned; memory.Same(here, m) {
			shared[m.ID] = memory.SharedAt{Row: row, Epoch: at.Epoch, Version: there.Version, Unpinned: unpinned}
		}
	}
	return s.MarkShared(shared)
}

// keptFrom opens what Keep copies and gives the lines that wait, were sent or were turned down. It does not fall back to the replica
// alone when the writes cannot be seen ahead: they would be lost with the connection.
func (d Dir) keptFrom(a Account) (*memory.Store, []Queued, error) {
	var waiting []Queued
	file := ""
	if exists(d.WaitingDB()) {
		sender := newSender(d)
		w, err := sender.open()
		if err != nil {
			return nil, nil, err
		}
		defer w.Close()
		unheld, err := w.unheld(a.Device)
		if err != nil {
			return nil, nil, err
		}
		if unheld {
			ctx, cancel := context.WithTimeout(context.Background(), writeWait)
			defer cancel()
			now, err := sender.upToDate(ctx, w, a.Device)
			if err != nil {
				return nil, nil, noAhead(err)
			}
			file = filepath.Join(string(d), now.File)
		}
		if waiting, err = w.List(a.Device, StateWaiting, StateSent, StateRefused); err != nil { // 그 파일을 만들며 줄의 결과가 채워진다
			return nil, nil, err
		}
	}
	if file != "" {
		st, _, err := memory.OpenAhead(d.DB(), file)
		return st, waiting, err
	}
	st, _, err := memory.OpenRead(d.DB())
	return st, waiting, err
}

// madeBy is the memory that the line q was to make, with what the later of lines left of it; false when the last of them put
// it away, or the tools do not take the save. The save is run by the tool itself on an empty file, so that its sources
// and their trust are those a save gets.
func (d Dir) madeBy(q Queued, lines []Queued) (memory.Memory, bool, error) {
	// 빈 파일에는 잇거나 대체할 기억이 없다.
	request, err := rewritten(q.Request, func(v any) {
		if req, ok := v.(map[string]any); ok {
			if args, ok := req["args"].(map[string]any); ok {
				delete(args, "links")
				delete(args, "supersedes")
				delete(args, "idempotencyKey")
			}
		}
	})
	if err != nil {
		return memory.Memory{}, false, err
	}
	path := filepath.Join(string(d), "ahead-keep.db") // 도중에 꺼지면 미리 본 파일과 함께 치워진다
	removeDB(path)
	defer removeDB(path)
	empty, err := memory.Open(path)
	if err != nil {
		return memory.Memory{}, false, err
	}
	if err := empty.Close(); err != nil {
		return memory.Memory{}, false, err
	}
	file, _, err := memory.OpenOnce(path, true)
	if err != nil {
		return memory.Memory{}, false, err
	}
	defer file.Close()
	at := time.UnixMilli(q.MadeAt)
	r := run{file: file, path: path, now: at, sent: q.MadeAt, left: map[string]memory.Content{}, s: newSender(d)}
	made := q
	made.Request = request
	if _, _, err := r.tool(made, true, nil); refusedBy(err) != nil {
		return memory.Memory{}, false, nil // 들이지 않은 글은 lostOf가 남긴다
	} else if err != nil {
		return memory.Memory{}, false, err
	}
	st := file.Store()
	defer st.Close()
	m, err := st.Get(q.Memory)
	if err != nil {
		return memory.Memory{}, false, err
	}
	removed := false
	for _, l := range lines {
		if l.Seq < q.Seq || l.Memory != q.Memory && !slices.Contains(l.Touches, q.Memory) {
			continue
		}
		edit := updateOf(l)
		if edit.ID == q.Memory {
			removed = edit.Action == "remove" || removed && edit.Action != "restore"
			if edit.Title != nil {
				m.Title = *edit.Title
			}
			if edit.Body != nil {
				m.Body = *edit.Body
			}
		}
		if left, ok := l.Mine[q.Memory]; ok {
			removed = left.State == memory.StateRemoved
			m.Kind, m.Scope, m.Project, m.Topic, m.Title, m.Body = left.Kind, left.Scope, left.Project, left.Topic, left.Title, left.Body
			m.Tags, m.Aliases, m.Tools, m.Pinned, m.Retention = left.Tags, left.Aliases, left.Tools, left.Pinned, left.Retention
			m.ReviewDays, m.ExpiresAt = left.ReviewDays, left.ExpiresAt
		}
	}
	return m, !removed, nil
}

// updateOf is the arguments of a line of memory_update, the zero value for any other.
func updateOf(q Queued) (out mcpserver.UpdateIn) {
	if req, herr := host.Decode(q.Request); herr == nil && req.Name == "memory_update" {
		_ = json.Unmarshal(req.Args, &out)
	}
	return out
}
