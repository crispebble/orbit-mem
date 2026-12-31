package cloud

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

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

// aim is one thing wanted of a memory: its title, one tag, its link with another memory...
type aim struct{ id, what string }

type wanted struct {
	line int                                         // in aims.lines: the last that spoke of it
	id   string                                      // the memory it is told of
	held func(s *memory.Store, m memory.Memory) bool // nil이면 견줄 길이 없어 남은 것으로 본다
	// bring, when set, makes it so in a store that does not hold it: what a save replaced or linked.
	bring func(s *memory.Store, reason string, who memory.Who) error
}

// aims is what the lines of the list want of the memories: of each thing what the last line that spoke of it wants.
type aims struct {
	device string
	lines  []Queued
	of     map[aim]wanted
	made   map[string]bool // 이 줄들이 새로 만드는 기억
	gone   map[string]bool // 마지막이 치움
}

// aimsOf gathers what lines want. A line that was run says so by what it changed, of what its writer saw (Queued.Seen) to
// what it left (Queued.Mine), whatever the write was; of one that was not run it is read from its request. What a request
// names itself, a text or a removal, is wanted also when it changed nothing. from is what Keep copies, where the links of a
// revert are read.
func aimsOf(from *memory.Store, device string, lines []Queued) (*aims, error) {
	a := &aims{device: device, lines: lines, of: map[aim]wanted{}, made: map[string]bool{}, gone: map[string]bool{}}
	for i, q := range lines {
		if q.Kind != KindTool {
			continue // 정리 줄은 여기서 다루지 않는다
		}
		var call struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		}
		if len(q.Request) > 0 {
			if err := json.Unmarshal(q.Request, &call); err != nil {
				return nil, err
			}
		}
		for id, c := range q.Mine {
			a.changed(i, id, q.Seen[id].Content, c)
		}
		switch call.Name {
		case "memory_save":
			var in mcpserver.SaveIn
			if err := json.Unmarshal(call.Args, &in); err != nil {
				return nil, err
			}
			a.saved(i, q, in)
		case "memory_update":
			var in mcpserver.UpdateIn
			if err := json.Unmarshal(call.Args, &in); err != nil {
				return nil, err
			}
			a.edited(i, q, in)
		default:
			if err := a.reverted(i, q, from); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

func (a *aims) set(i int, id, what string, held func(memory.Memory) bool) {
	w := wanted{line: i, id: id}
	if held != nil {
		w.held = func(_ *memory.Store, m memory.Memory) bool { return held(m) }
	}
	a.of[aim{id, what}] = w
}

func (a *aims) text(i int, id, what, want string) {
	a.set(i, id, what, func(m memory.Memory) bool {
		got := m.Body
		if what == "title" {
			got = m.Title
		}
		return memory.BodyKey(got) == memory.BodyKey(want)
	})
}

func (a *aims) state(i int, id, want string) {
	a.gone[id] = want == memory.StateRemoved
	a.set(i, id, "state", func(m memory.Memory) bool { return m.State == want })
}

// changed adds what line i changed of memory id: every value of memory.Content that differs from before to after. A date
// counts by whether there is one, and the reason of a stale memory by whether there is one: both are made again where the
// write is made again.
func (a *aims) changed(i int, id string, before, after memory.Content) {
	differs := func(what string, different bool, held func(memory.Memory) bool) {
		if different {
			a.set(i, id, what, held)
		}
	}
	if before.Title != after.Title {
		a.text(i, id, "title", after.Title)
	}
	if before.Body != after.Body {
		a.text(i, id, "body", after.Body)
	}
	if before.State != after.State {
		a.state(i, id, after.State)
	}
	differs("kind", before.Kind != after.Kind, func(m memory.Memory) bool { return m.Kind == after.Kind })
	differs("place", before.Scope != after.Scope || before.Project != after.Project, func(m memory.Memory) bool {
		scope, project, here := place.FromDevice(after.Scope, after.Project, a.device)
		return here && m.Scope == scope && m.Project == project
	})
	differs("topic", before.Topic != after.Topic, func(m memory.Memory) bool { return m.Topic == after.Topic })
	differs("supersededBy", before.SupersededBy != after.SupersededBy, func(m memory.Memory) bool { return m.SupersededBy == after.SupersededBy })
	differs("retention", before.Retention != after.Retention, func(m memory.Memory) bool { return m.Retention == after.Retention })
	differs("pin", before.Pinned != after.Pinned, func(m memory.Memory) bool { return m.Pinned == after.Pinned })
	differs("reviewDays", before.ReviewDays != after.ReviewDays, func(m memory.Memory) bool { return m.ReviewDays == after.ReviewDays })
	differs("reviewDue", (before.ReviewDue == 0) != (after.ReviewDue == 0), func(m memory.Memory) bool { return (m.ReviewAt == 0) == (after.ReviewDue == 0) })
	differs("expiresAt", (before.ExpiresAt == 0) != (after.ExpiresAt == 0), func(m memory.Memory) bool { return (m.ExpiresAt == 0) == (after.ExpiresAt == 0) })
	differs("staleReason", (before.StaleReason == "") != (after.StaleReason == ""), func(m memory.Memory) bool { return (m.StaleReason == "") == (after.StaleReason == "") })
	a.items(i, id, "tag", before.Tags, after.Tags, strings.TrimSpace, func(m memory.Memory) []string { return m.Tags })
	a.items(i, id, "alias", before.Aliases, after.Aliases, memory.Normalize, func(m memory.Memory) []string { return m.Aliases })
	a.items(i, id, "tool", before.Tools, after.Tools, strings.TrimSpace, func(m memory.Memory) []string { return m.Tools })
}

// items adds the elements of a set that line i added or took out, each by itself: what others added stays beside them.
func (a *aims) items(i int, id, what string, before, after []string, key func(string) string, of func(memory.Memory) []string) {
	has := func(list []string, item string) bool {
		return slices.ContainsFunc(list, func(e string) bool { return key(e) == key(item) })
	}
	want := func(item string, there bool) {
		a.set(i, id, what+" "+key(item), func(m memory.Memory) bool { return has(of(m), item) == there })
	}
	for _, item := range after {
		if !has(before, item) {
			want(item, true)
		}
	}
	for _, item := range before {
		if !has(after, item) {
			want(item, false)
		}
	}
}

// link wants the memories id and other linked, or not. 연결은 두 기억의 것이라 열쇠는 정렬한 쌍이다. 종류는 related 하나뿐이다.
func (a *aims) link(i int, id, other string, want bool, note string) {
	if id == other {
		return
	}
	w := wanted{line: i, id: id, held: func(s *memory.Store, _ memory.Memory) bool {
		links, err := s.LinksOf(id)
		return err == nil && want == slices.ContainsFunc(links, func(l memory.MemoryLink) bool { return l.MemoryID == other })
	}}
	if want && a.lines[i].Memory != "" { // 저장이 이은 것은 옮길 수 있으면 옮긴다
		w.bring = func(s *memory.Store, _ string, who memory.Who) error {
			if !current(s, id) || !current(s, other) {
				return nil
			}
			return s.LinkSaved(id, []memory.LinkTo{{ID: other, Note: note}}, who)
		}
	}
	a.of[aim{min(id, other) + " " + max(id, other), "link"}] = w
}

func current(s *memory.Store, id string) bool {
	m, err := s.Get(id)
	return err == nil && m.State == memory.StateCurrent
}

// replaced wants old replaced by the memory into, which a save did.
func (a *aims) replaced(i int, old, into string) {
	bring := func(s *memory.Store, reason string, who memory.Who) error {
		if !current(s, old) || !current(s, into) {
			return nil
		}
		_, err := s.SupersedeAs(old, into, reason, who)
		if errors.Is(err, memory.ErrUntrusted) { // 남은 것으로 말한다
			return nil
		}
		return err
	}
	a.of[aim{old, "state"}] = wanted{line: i, id: old, bring: bring,
		held: func(_ *memory.Store, m memory.Memory) bool { return m.State == memory.StateSuperseded }}
	a.of[aim{old, "supersededBy"}] = wanted{line: i, id: old,
		held: func(_ *memory.Store, m memory.Memory) bool { return m.SupersededBy == into }}
	a.gone[old] = false
}

func (a *aims) saved(i int, q Queued, in mcpserver.SaveIn) {
	id := cmp.Or(q.Subject, q.Memory)
	a.made[id] = a.made[id] || id == q.Memory
	c, ran := q.Mine[id]
	if !ran {
		c = memory.Content{Kind: in.Kind, Title: in.Title, Body: in.Body, State: memory.StateCurrent, Tags: in.Tags,
			Aliases: in.Aliases, Tools: in.Tools, Pinned: in.Pin}
		a.changed(i, id, memory.Content{Title: c.Title, Body: c.Body, State: c.State}, c)
	}
	a.text(i, id, "title", c.Title)
	a.text(i, id, "body", c.Body)
	a.state(i, id, cmp.Or(c.State, memory.StateCurrent))
	for _, old := range in.Supersedes {
		a.replaced(i, old, id)
	}
	for old, left := range q.Mine { // 같은 주제라 저절로 대체한 것
		if old != id && left.State == memory.StateSuperseded && left.SupersededBy == id && q.Seen[old].State == memory.StateCurrent {
			a.replaced(i, old, id)
		}
	}
	for _, l := range in.Links {
		a.link(i, id, l.ID, true, l.Note)
	}
}

func (a *aims) edited(i int, q Queued, in mcpserver.UpdateIn) {
	c, ran := q.Mine[in.ID]
	if in.Title != nil {
		a.text(i, in.ID, "title", cmp.Or(c.Title, *in.Title))
	}
	if in.Body != nil {
		want := *in.Body
		if ran {
			want = c.Body
		}
		a.text(i, in.ID, "body", want)
	}
	switch in.Action {
	case "remove":
		a.state(i, in.ID, memory.StateRemoved)
	case "restore":
		if ran {
			a.text(i, in.ID, "title", c.Title)
			a.text(i, in.ID, "body", c.Body)
		}
		a.state(i, in.ID, memory.StateCurrent)
	case "pin", "unpin":
		want := in.Action == "pin"
		a.set(i, in.ID, "pin", func(m memory.Memory) bool { return m.Pinned == want })
	case "reviewed":
		var held func(memory.Memory) bool
		if ran {
			held = func(m memory.Memory) bool { return m.ReviewAt >= c.ReviewDue }
		}
		a.set(i, in.ID, "reviewed", held)
	}
	// 돌려 보지 못한 고침의 그 밖의 값은 무엇이 될지 말할 수 없다.
	if !ran && (in.Kind != nil || in.AppliesTo != "" || in.Scope != "" || in.Tags != nil || in.Tools != nil || in.Aliases != nil || in.ReviewAfterDays != 0) {
		a.set(i, in.ID, "unrun "+strconv.Itoa(i), nil)
	}
	for _, l := range in.Link {
		a.link(i, in.ID, l.ID, true, l.Note)
	}
	for _, l := range in.Unlink {
		a.link(i, in.ID, l.ID, false, "")
	}
}

// reverted adds the links that the revert q put back or took away; its other changes are those of its memories (changed).
func (a *aims) reverted(i int, q Queued, from *memory.Store) error {
	unknown := func() { // 무엇을 돌이켰는지 다 읽지 못한다: 돌이킨 기억마다 남은 것으로 말한다
		for id := range q.Mine {
			a.set(i, id, "revert "+strconv.Itoa(i), nil)
		}
		if len(q.Mine) == 0 {
			a.set(i, "", "revert "+strconv.Itoa(i), nil)
		}
	}
	if len(q.Mine) == 0 && len(q.Undoes) == 0 {
		unknown()
	}
	for _, line := range q.Undoes { // 나중 것부터 되돌린 차례라, 먼저 한 것을 되돌린 모습이 남는다
		e, err := from.LedgerEntry(line)
		if errors.Is(err, memory.ErrNotFound) || errors.Is(err, memory.ErrInvalid) { // 읽는 것에 그 줄이 없다
			unknown()
			continue
		} else if err != nil {
			return err
		}
		for _, side := range []struct {
			ids  []string
			want bool
		}{{e.Before.Links, false}, {e.Before.LinksGone, true}} {
			for _, id := range side.ids {
				l, err := from.LinkByID(id)
				if errors.Is(err, memory.ErrNotFound) {
					unknown()
					continue
				} else if err != nil {
					return err
				}
				a.link(i, l.A, l.B, side.want, l.Note)
			}
		}
	}
	return nil
}

// bring makes in s what the saves wanted of memories that were already there, or were made of a line.
func (a *aims) bring(s *memory.Store, reason string, who memory.Who) error {
	for k, w := range a.of {
		if w.bring == nil || a.lines[w.line].State == StateSent {
			continue
		}
		if m, err := s.Get(w.id); err == nil && k.what != "link" && w.held(s, m) {
			continue
		}
		if err := w.bring(s, reason, who); err != nil {
			return err
		}
	}
	return nil
}

// left is what the lines that wait or were turned down want and s does not hold, one for each memory of a line. What a
// later line of this device wrote over is not wanted any more, and nothing of a memory deleted for good is given.
func (a *aims) left(s *memory.Store) ([]Left, error) {
	type of struct {
		line int
		id   string
	}
	lost := map[of]bool{} // 참이면 글을 잃었다
	for k, w := range a.of {
		if a.lines[w.line].State == StateSent {
			continue
		}
		if forgotten, err := forgottenOne(s, strings.Fields(k.id)); err != nil {
			return nil, err
		} else if forgotten {
			continue
		}
		m, err := s.Get(w.id)
		there := err == nil
		if err != nil && !errors.Is(err, memory.ErrNotFound) {
			return nil, err
		}
		if !there && a.gone[w.id] && (a.made[w.id] || k.what == "state") { // 치운 것이 없는 것은 바란 대로다
			continue
		}
		if k.what == "link" {
			if w.held(s, m) {
				continue
			}
		} else if there && w.held != nil && w.held(s, m) {
			continue
		}
		key := of{w.line, w.id}
		lost[key] = lost[key] || k.what == "title" || k.what == "body"
	}
	keys := make([]of, 0, len(lost))
	for k := range lost {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y of) int { return cmp.Or(x.line-y.line, cmp.Compare(x.id, y.id)) })
	var out []Left
	for _, key := range keys {
		q := a.lines[key.line]
		c, ran := q.Mine[key.id]
		if !ran {
			c.Title, c.Body = textOf(q)
		}
		if c.Title == "" {
			if m, err := s.Get(key.id); err == nil {
				c.Title = m.Title
			}
		}
		l := Left{Memory: key.id, Action: actionOf(q), Title: c.Title, At: q.MadeAt}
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

func forgottenOne(s *memory.Store, ids []string) (bool, error) {
	for _, id := range ids {
		if forgotten, err := s.IsForgotten(id, ""); err != nil || forgotten {
			return forgotten, err
		}
	}
	return false, nil
}
