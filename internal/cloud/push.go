package cloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	// Left are the writes the server does not have that did not end up in the memories here, whatever kept them out: the
	// list goes with the connection, so the caller keeps them for the person first.
	Left []Left `json:"left,omitempty"`
}

// Left is what one write wanted of a memory and Keep did not leave in this device's memories.
type Left struct {
	Action string `json:"action"` // Unsent.Action
	Title  string `json:"title"`
	Body   string `json:"body,omitempty"` // empty when the write wrote no text
	At     int64  `json:"at"`             // when it was written (Unix ms)
	Why    string `json:"why,omitempty"`  // why the server turned it down
}

// Keep copies the memories of the account into s, for a device that goes on without the server: the replica with the writes
// that are not on the server. A new memory that the server turned down, or that could not be seen ahead, is made of the
// last text written of it, unless that write put it away. What the writes wanted is then compared with s (Kept.Left).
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
	var unseen []Queued // 읽는 것에 담기지 않은 줄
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

	reason := "import: " + a.URL
	who := memory.Who{Actor: memory.ActorUser}
	var came []memory.Memory
	for _, m := range list {
		scope, project, here := place.FromDevice(m.Scope, m.Project, a.Device)
		if !here {
			out.Elsewhere++
			continue
		}
		m.Scope, m.Project = scope, project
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
		out.Kept, came = append(out.Kept, m.ID), append(came, m)
	}
	for _, m := range came {
		for _, l := range m.Links {
			if s.Exists(l.MemoryID) {
				_, _, _ = s.Link(memory.LinkInput{From: m.ID, To: l.MemoryID, Kind: l.Kind, Note: l.Note, Origin: l.Origin, OriginRef: reason})
			}
		}
	}
	// 들인 뒤에 견준다: 빠지는 까닭이 무엇이든 여기에 없으면 남은 것이다.
	out.Left, err = lostOf(s, a.Device, lines)
	return out, err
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
		if waiting, err = w.List(a.Device, StateWaiting, StateSent, StateRefused); err != nil {
			return nil, nil, err
		}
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
	at := time.UnixMilli(q.MadeAt)
	r := run{path: path, now: at, sent: q.MadeAt, left: map[string]memory.Content{}, s: newSender(d)}
	made := q
	made.Request = request
	if _, _, err := r.tool(made, true, nil); refusedBy(err) != nil {
		return memory.Memory{}, false, nil // 들이지 않은 글은 lostOf가 남긴다
	} else if err != nil {
		return memory.Memory{}, false, err
	}
	st, _, err := memory.OpenRead(path)
	if err != nil {
		return memory.Memory{}, false, err
	}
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

// textOf is the title and body a line carries, empty when it carries none.
func textOf(q Queued) (title, body string) {
	if c, ok := q.Mine[q.Subject]; ok {
		return c.Title, c.Body
	}
	var call struct {
		Args struct{ Title, Body string } `json:"args"`
	}
	_ = json.Unmarshal(q.Request, &call)
	return call.Args.Title, call.Args.Body
}

// aim is one thing that the last of the lines to speak of it wants of a memory: the title, the body, the state, a link...
type aim struct{ id, what string }

type wanted struct {
	line int                        // in the lines
	held func(m memory.Memory) bool // nil이면 견줄 길이 없어 남은 것으로 본다
}

// lostOf is what the lines that wait or were turned down want of the memories and s does not hold. What a later line of
// this device wrote over is not wanted any more, and nothing of a memory deleted for good is given.
func lostOf(s *memory.Store, device string, lines []Queued) ([]Left, error) {
	aims := map[aim]wanted{}
	made := map[string]bool{} // 이 줄들이 새로 만드는 기억
	gone := map[string]bool{} // 마지막이 치움
	for i, q := range lines {
		if q.Kind != KindTool {
			continue // 정리 줄은 여기서 다루지 않는다
		}
		var call struct {
			Name string `json:"name"`
			Args struct {
				Title, Body string
			} `json:"args"`
		}
		if len(q.Request) > 0 {
			if err := json.Unmarshal(q.Request, &call); err != nil {
				return nil, err
			}
		}
		set := func(id, what string, held func(memory.Memory) bool) { aims[aim{id, what}] = wanted{i, held} }
		text := func(id, what, want string) {
			set(id, what, func(m memory.Memory) bool {
				got := m.Body
				if what == "title" {
					got = m.Title
				}
				return strings.TrimSpace(got) == strings.TrimSpace(want)
			})
		}
		state := func(id, want string) {
			gone[id] = want == memory.StateRemoved
			set(id, "state", func(m memory.Memory) bool { return m.State == want })
		}
		switch call.Name {
		case "memory_save":
			id := cmp.Or(q.Subject, q.Memory)
			made[id] = made[id] || id == q.Memory
			c, ran := q.Mine[id]
			if !ran {
				c = memory.Content{Title: call.Args.Title, Body: call.Args.Body, State: memory.StateCurrent}
			}
			text(id, "title", c.Title)
			text(id, "body", c.Body)
			state(id, cmp.Or(c.State, memory.StateCurrent))
			for other := range q.Mine { // 이 저장이 대체한 기억은 앞의 줄이 바란 모습이 아니어도 된다
				if other != id {
					delete(aims, aim{other, "state"})
				}
			}
		case "memory_update":
			edit := updateOf(q)
			c, ran := q.Mine[edit.ID]
			if edit.Title != nil {
				text(edit.ID, "title", cmp.Or(c.Title, *edit.Title))
			}
			if edit.Body != nil {
				want := *edit.Body
				if ran {
					want = c.Body
				}
				text(edit.ID, "body", want)
			}
			field := func(what string, held func(memory.Memory) bool) {
				if !ran {
					held = nil
				}
				set(edit.ID, what, held)
			}
			switch edit.Action {
			case "remove":
				state(edit.ID, memory.StateRemoved)
			case "restore":
				if ran {
					text(edit.ID, "title", c.Title)
					text(edit.ID, "body", c.Body)
				}
				state(edit.ID, memory.StateCurrent)
			case "pin":
				set(edit.ID, "pin", func(m memory.Memory) bool { return m.Pinned })
			case "unpin":
				set(edit.ID, "pin", func(m memory.Memory) bool { return !m.Pinned })
			case "reviewed":
				field("reviewed", func(m memory.Memory) bool { return m.ReviewAt >= c.ReviewDue })
			}
			if edit.Kind != nil {
				field("kind", func(m memory.Memory) bool { return m.Kind == c.Kind })
			}
			if edit.AppliesTo != "" || edit.Scope != "" {
				field("place", func(m memory.Memory) bool {
					scope, project, here := place.FromDevice(c.Scope, c.Project, device)
					return here && m.Scope == scope && m.Project == project
				})
			}
			if edit.Tags != nil {
				field("tags", func(m memory.Memory) bool { return sameSet(m.Tags, c.Tags) })
			}
			if edit.Tools != nil {
				field("tools", func(m memory.Memory) bool { return sameSet(m.Tools, c.Tools) })
			}
			if edit.Aliases != nil {
				field("aliases", func(m memory.Memory) bool { return sameSet(m.Aliases, c.Aliases) })
			}
			if edit.ReviewAfterDays != 0 {
				field("reviewDays", func(m memory.Memory) bool { return m.ReviewDays == c.ReviewDays })
			}
			link := func(other string, want bool) {
				set(edit.ID, "link "+other, func(m memory.Memory) bool {
					links, err := s.LinksOf(m.ID)
					return err == nil && want == slices.ContainsFunc(links, func(l memory.MemoryLink) bool { return l.MemoryID == other })
				})
			}
			for _, l := range edit.Link {
				link(l.ID, true)
			}
			for _, l := range edit.Unlink {
				link(l.ID, false)
			}
		default: // 되돌리기: 되돌린 뒤의 모습을 바란다
			if len(q.Mine) == 0 {
				set("", fmt.Sprint("revert ", q.Seq), nil)
			}
			for id, c := range q.Mine {
				text(id, "title", c.Title)
				text(id, "body", c.Body)
				state(id, cmp.Or(c.State, memory.StateCurrent))
			}
		}
	}

	lost := map[aim]bool{} // {id, 줄} 마다 한 번. 참이면 글을 잃었다
	var order []aim
	of := map[aim]int{}
	for a, w := range aims {
		if q := lines[w.line]; q.State == StateSent {
			continue
		}
		if forgotten, err := s.IsForgotten(a.id, ""); err != nil {
			return nil, err
		} else if forgotten {
			continue
		}
		m, err := s.Get(a.id)
		there := err == nil
		if err != nil && !errors.Is(err, memory.ErrNotFound) {
			return nil, err
		}
		if !there && gone[a.id] && (made[a.id] || a.what == "state") { // 치운 것이 없는 것은 바란 대로다
			continue
		}
		if there && w.held != nil && w.held(m) {
			continue
		}
		key := aim{a.id, strconv.Itoa(w.line)}
		if _, seen := of[key]; !seen {
			of[key] = w.line
			order = append(order, key)
		}
		lost[key] = lost[key] || a.what == "title" || a.what == "body"
	}
	slices.SortFunc(order, func(x, y aim) int { return cmp.Or(of[x]-of[y], cmp.Compare(x.id, y.id)) })
	var out []Left
	for _, key := range order {
		q := lines[of[key]]
		c, ran := q.Mine[key.id]
		if !ran {
			c.Title, c.Body = textOf(q)
		}
		if c.Title == "" {
			if m, err := s.Get(key.id); err == nil {
				c.Title = m.Title
			}
		}
		l := Left{Action: actionOf(q), Title: c.Title, At: q.MadeAt}
		if q.State == StateRefused {
			l.Why = q.Why
		}
		if lost[key] {
			l.Body = c.Body
		}
		out = append(out, l)
	}
	return out, nil
}

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}
