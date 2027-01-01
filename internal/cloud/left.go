package cloud

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// textOf is the title and body a line carries, empty when it carries none. Those of a line of the cleanup are told by item
// (itemsOf).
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
	want Want                                        // what is told when it is not held
	held func(s *memory.Store, m memory.Memory) bool // nil이면 견줄 길이 없어 남은 것으로 본다
}

// aims is what the lines of the list want of the memories: of each thing what the last line that spoke of it wants.
type aims struct {
	device string
	from   *memory.Store // what Keep copies
	lines  []Queued
	of     map[aim]wanted
	made   map[string]bool // 이 줄들이 새로 만드는 기억
	gone   map[string]bool // 마지막이 치움
}

// aimsOf gathers what lines want. A line that was run says so by what it changed, of what its writer saw (Queued.Seen) to
// what it left (Queued.Mine), whatever the write was; of one that was not run it is read from its request. What a request
// names itself, a text or a removal, is wanted also when it changed nothing. A report of the cleanup that from holds wants
// nothing more: what it was not given there, the server refused. from is what Keep copies, where the titles and the links of a
// revert are read.
func aimsOf(from *memory.Store, device string, lines []Queued) (*aims, error) {
	a := &aims{device: device, from: from, lines: lines, of: map[aim]wanted{}, made: map[string]bool{}, gone: map[string]bool{}}
	for i, q := range lines {
		if q.Kind == KindLearn {
			if there, err := applied(from, q.Op); err != nil {
				return nil, err
			} else if there {
				continue
			}
			if err := a.learned(i, q); err != nil {
				return nil, err
			}
			continue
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
		for _, id := range slices.Sorted(maps.Keys(q.Mine)) { // 같은 입력은 같은 결과
			a.changed(i, id, q.Seen[id].Content, q.Mine[id])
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
			if err := a.reverted(i, q); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

func (a *aims) set(i int, id, key string, want Want, held func(memory.Memory) bool) {
	w := wanted{line: i, id: id, want: want}
	if held != nil {
		w.held = func(_ *memory.Store, m memory.Memory) bool { return held(m) }
	}
	a.of[aim{id, key}] = w
}

func (a *aims) text(i int, id, what, want string) {
	a.set(i, id, what, Want{What: what, Value: want}, func(m memory.Memory) bool {
		got := m.Body
		if what == "title" {
			got = m.Title
		}
		return memory.BodyKey(got) == memory.BodyKey(want)
	})
}

func (a *aims) state(i int, id, want string) {
	a.gone[id] = want == memory.StateRemoved
	a.set(i, id, "state", Want{What: "state", Value: want}, func(m memory.Memory) bool { return m.State == want })
}

// replaced wants old replaced by the memory into. Keep does not make it so: it is told when what is copied does not hold it.
func (a *aims) replaced(i int, old, into string) {
	a.gone[old] = false
	a.set(i, old, "state", Want{What: "replacedBy", Memory: into}, func(m memory.Memory) bool {
		return m.State == memory.StateSuperseded && m.SupersededBy == into
	})
}

// changed adds what line i changed of memory id: every value of memory.Content that differs from before to after. A date
// counts by whether there is one, and the reason of a stale memory by whether there is one: both are made again where the
// write is made again.
func (a *aims) changed(i int, id string, before, after memory.Content) {
	differs := func(what string, different bool, value string, held func(memory.Memory) bool) {
		if different {
			a.set(i, id, what, Want{What: what, Value: value}, held)
		}
	}
	if before.Title != after.Title {
		a.text(i, id, "title", after.Title)
	}
	if before.Body != after.Body {
		a.text(i, id, "body", after.Body)
	}
	replaced := before.SupersededBy != after.SupersededBy && after.SupersededBy != ""
	if replaced {
		a.replaced(i, id, after.SupersededBy)
	} else if before.State != after.State || before.SupersededBy != after.SupersededBy {
		a.state(i, id, after.State)
	}
	differs("kind", before.Kind != after.Kind, after.Kind, func(m memory.Memory) bool { return m.Kind == after.Kind })
	differs("place", before.Scope != after.Scope || before.Project != after.Project, place.AppliesTo(after.Scope), func(m memory.Memory) bool {
		scope, project, here := place.FromDevice(after.Scope, after.Project, a.device)
		return here && m.Scope == scope && m.Project == project
	})
	differs("topic", before.Topic != after.Topic, after.Topic, func(m memory.Memory) bool { return m.Topic == after.Topic })
	differs("retention", before.Retention != after.Retention, after.Retention, func(m memory.Memory) bool { return m.Retention == after.Retention })
	if before.Pinned != after.Pinned {
		a.pinned(i, id, after.Pinned)
	}
	differs("reviewDays", before.ReviewDays != after.ReviewDays, strconv.Itoa(after.ReviewDays), func(m memory.Memory) bool { return m.ReviewDays == after.ReviewDays })
	differs("reviewDue", (before.ReviewDue == 0) != (after.ReviewDue == 0), day(after.ReviewDue), func(m memory.Memory) bool { return (m.ReviewAt == 0) == (after.ReviewDue == 0) })
	differs("expiresAt", (before.ExpiresAt == 0) != (after.ExpiresAt == 0), day(after.ExpiresAt), func(m memory.Memory) bool { return (m.ExpiresAt == 0) == (after.ExpiresAt == 0) })
	// 대체가 적는 까닭은 대체로 이미 말한다.
	differs("staleReason", !replaced && (before.StaleReason == "") != (after.StaleReason == ""), after.StaleReason, func(m memory.Memory) bool { return (m.StaleReason == "") == (after.StaleReason == "") })
	a.items(i, id, "tag", before.Tags, after.Tags, strings.TrimSpace, func(m memory.Memory) []string { return m.Tags })
	a.items(i, id, "alias", before.Aliases, after.Aliases, memory.Normalize, func(m memory.Memory) []string { return m.Aliases })
	a.items(i, id, "tool", before.Tools, after.Tools, strings.TrimSpace, func(m memory.Memory) []string { return m.Tools })
}

// day is the date of a time in Unix ms, empty for none.
func day(ms int64) string {
	if ms == 0 {
		return ""
	}
	return time.UnixMilli(ms).Format(time.DateOnly)
}

func (a *aims) pinned(i int, id string, want bool) {
	what := "unpin"
	if want {
		what = "pin"
	}
	a.set(i, id, "pin", Want{What: what}, func(m memory.Memory) bool { return m.Pinned == want })
}

// items adds the elements of a set that line i added or took out, each by itself: what others added stays beside them.
func (a *aims) items(i int, id, what string, before, after []string, key func(string) string, of func(memory.Memory) []string) {
	has := func(list []string, item string) bool {
		return slices.ContainsFunc(list, func(e string) bool { return key(e) == key(item) })
	}
	want := func(item, sign string, there bool) {
		a.set(i, id, what+" "+key(item), Want{What: what + sign, Value: item}, func(m memory.Memory) bool { return has(of(m), item) == there })
	}
	for _, item := range after {
		if !has(before, item) {
			want(item, "+", true)
		}
	}
	for _, item := range before {
		if !has(after, item) {
			want(item, "-", false)
		}
	}
}

// link wants the memories id and other linked, or not. 연결은 두 기억의 것이라 열쇠는 정렬한 쌍이다. 종류는 related 하나뿐이다.
func (a *aims) link(i int, id, other string, want bool) {
	if id == other {
		return
	}
	what := "unlink"
	if want {
		what = "link"
	}
	a.of[aim{min(id, other) + " " + max(id, other), "link"}] = wanted{line: i, id: id, want: Want{What: what, Memory: other},
		held: func(s *memory.Store, _ memory.Memory) bool {
			links, err := s.LinksOf(id)
			return err == nil && want == slices.ContainsFunc(links, func(l memory.MemoryLink) bool { return l.MemoryID == other })
		}}
}

// current says whether memory id was a current value when line q was written, as far as can be told.
func (a *aims) current(q Queued, id string) bool {
	if seen, ok := q.Seen[id]; ok {
		return seen.State == memory.StateCurrent
	}
	m, err := a.from.Get(id)
	return err != nil || m.State == memory.StateCurrent
}

func (a *aims) saved(i int, q Queued, in mcpserver.SaveIn) {
	id := cmp.Or(q.Subject, q.Memory)
	a.made[id] = a.made[id] || id == q.Memory
	c, ran := q.Mine[id]
	if !ran {
		c = memory.Content{Kind: in.Kind, Title: in.Title, Body: in.Body, State: memory.StateCurrent, Tags: in.Tags,
			Aliases: in.Aliases, Tools: in.Tools, Pinned: in.Pin, Topic: memory.TopicKey(in.Topic), Retention: in.Retention,
			ReviewDays: in.ReviewAfterDays}
		a.changed(i, id, memory.Content{Title: c.Title, Body: c.Body, State: c.State}, c)
		if in.AppliesTo != "" { // 어디에 둘지는 기억이 없을 때만 말한다
			a.set(i, id, "place", Want{What: "place", Value: in.AppliesTo}, func(memory.Memory) bool { return true })
		}
	}
	a.text(i, id, "title", c.Title)
	a.text(i, id, "body", c.Body)
	a.state(i, id, cmp.Or(c.State, memory.StateCurrent))
	// 돌려 본 줄이 대체한 것은 결과(Mine)가 말한다: 규칙이 막은 대체는 바란 것이 아니다.
	if len(q.Mine) == 0 {
		for _, old := range in.Supersedes {
			if old != id && a.current(q, old) {
				a.replaced(i, old, id)
			}
		}
	}
	for _, l := range in.Links {
		a.link(i, id, l.ID, true)
	}
}

// learned adds what the items of the cleanup's report q want, each as the call of a tool that does the same.
func (a *aims) learned(i int, q Queued) error {
	items, err := itemsOf(q)
	if err != nil {
		return err
	}
	given := func(text string) *string { // 빈 칸은 바꾸지 않는다는 뜻이다
		if text == "" {
			return nil
		}
		return &text
	}
	for _, one := range items {
		it := one.Item
		edit := mcpserver.UpdateIn{ID: it.MemoryID}
		switch it.Kind {
		case memory.LearnAdd, memory.LearnSupersede:
			a.saved(i, Queued{Memory: one.Memory}, mcpserver.SaveIn{Kind: it.MemoryKind, Title: it.Title, Body: it.Body, AppliesTo: it.AppliesTo,
				Topic: it.Topic, Tags: it.Tags, Aliases: it.Aliases, Supersedes: it.Names()})
			continue
		case memory.LearnEdit, memory.LearnResolve:
			edit.Kind, edit.Title, edit.Body, edit.AppliesTo = given(it.MemoryKind), given(it.Title), given(it.Body), it.AppliesTo
			if len(it.Tags) > 0 {
				edit.Tags = &it.Tags
			}
		case memory.LearnRemove:
			edit.Action = "remove"
		case memory.LearnPin, memory.LearnUnpin:
			edit.Action = it.Kind
		case memory.LearnMerge:
			for _, old := range it.Absorb {
				a.replaced(i, old, it.MemoryID)
			}
			continue
		case memory.LearnLink:
			a.link(i, it.MemoryID, it.OtherID, true)
			continue
		}
		a.edited(i, Queued{}, edit)
		if it.Topic != "" {
			a.set(i, it.MemoryID, "topic", Want{What: "topic", Value: it.Topic}, func(m memory.Memory) bool { return memory.TopicKey(m.Topic) == memory.TopicKey(it.Topic) })
		}
	}
	return nil
}

// words are the title and body that line q gives memory id, empty when it gives none.
func words(q Queued, id string) (title, body string) {
	if q.Kind != KindLearn {
		if c, ran := q.Mine[id]; ran {
			return c.Title, c.Body
		}
		if id == cmp.Or(q.Subject, q.Memory, updateOf(q).ID) {
			return textOf(q)
		}
		return "", ""
	}
	items, _ := itemsOf(q) // 못 읽는 줄은 aimsOf가 오류로 돌려준다
	for _, one := range items {
		if it := one.Item; one.Memory == id || !it.Makes() && it.MemoryID == id {
			title, body = cmp.Or(it.Title, title), cmp.Or(it.Body, body)
		}
	}
	return title, body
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
		a.pinned(i, in.ID, in.Action == "pin")
	case "reviewed":
		var held func(memory.Memory) bool
		if ran {
			held = func(m memory.Memory) bool { return m.ReviewAt >= c.ReviewDue }
		}
		a.set(i, in.ID, "reviewed", Want{What: "reviewed"}, held)
	}
	if !ran {
		a.unrun(i, in)
	}
	for _, l := range in.Link {
		a.link(i, in.ID, l.ID, true)
	}
	for _, l := range in.Unlink {
		a.link(i, in.ID, l.ID, false)
	}
}

// unrun adds the other values of an edit that was not seen ahead. 무엇이 될지 말할 수 없어 견주지 않고 요청한 값을 그대로 말한다.
func (a *aims) unrun(i int, in mcpserver.UpdateIn) {
	say := func(what, value string) {
		a.set(i, in.ID, "unrun "+what+" "+strconv.Itoa(i), Want{What: what, Value: value}, nil)
	}
	if in.Kind != nil {
		say("kind", *in.Kind)
	}
	if to := cmp.Or(in.AppliesTo, strings.TrimSpace(in.Scope+" "+in.Project)); in.AppliesTo != "" || in.Scope != "" {
		say("place", to)
	}
	for what, list := range map[string]*[]string{"tags": in.Tags, "tools": in.Tools, "aliases": in.Aliases} {
		if list != nil {
			say(what, strings.Join(*list, ", "))
		}
	}
	if in.ReviewAfterDays != 0 {
		say("reviewDays", strconv.Itoa(in.ReviewAfterDays))
	}
}

// reverted adds the links that the revert q put back or took away; its other changes are those of its memories (changed).
func (a *aims) reverted(i int, q Queued) error {
	unknown := func() { // 무엇을 돌이켰는지 다 읽지 못한다: 돌이킨 기억마다 남은 것으로 말한다
		ids := slices.Sorted(maps.Keys(q.Mine))
		if len(ids) == 0 {
			ids = []string{""}
		}
		for _, id := range ids {
			a.set(i, id, "revert "+strconv.Itoa(i), Want{What: "revert"}, nil)
		}
	}
	if len(q.Mine) == 0 && len(q.Undoes) == 0 {
		unknown()
	}
	for _, line := range q.Undoes { // 나중 것부터 되돌린 차례라, 먼저 한 것을 되돌린 모습이 남는다
		e, err := a.from.LedgerEntry(line)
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
				l, err := a.from.LinkByID(id)
				if errors.Is(err, memory.ErrNotFound) {
					unknown()
					continue
				} else if err != nil {
					return err
				}
				a.link(i, l.A, l.B, side.want)
			}
		}
	}
	return nil
}

// title is the title of memory id as line q wanted it, else as it is here or in what Keep copies.
func (a *aims) title(s *memory.Store, q Queued, id string) string {
	if title, _ := words(q, id); title != "" {
		return title
	}
	for _, st := range []*memory.Store{s, a.from} {
		if m, err := st.Get(id); err == nil {
			return m.Title
		}
	}
	return ""
}

// left is what the lines that wait or were turned down want and s does not hold, one for each memory of a line, in the order
// of the lines. What a later line of this device wrote over is not wanted any more, and nothing of a memory deleted for good
// is given.
func (a *aims) left(s *memory.Store) ([]Left, error) {
	type of struct {
		line int
		id   string
	}
	lost := map[of][]Want{}
	for k, w := range a.of {
		if q := a.lines[w.line]; q.State == StateSent && q.Kind == KindTool { // 정리의 줄은 미리 본 파일에 없어, 보냈어도 옮긴 것에 없을 수 있다
			continue
		}
		ids := strings.Fields(k.id)
		if w.want.Memory != "" {
			ids = append(ids, w.want.Memory)
		}
		if forgotten, err := forgottenOne(s, ids); err != nil {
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
		lost[key] = append(lost[key], w.want)
	}
	keys := slices.SortedFunc(maps.Keys(lost), func(x, y of) int { return cmp.Or(x.line-y.line, cmp.Compare(x.id, y.id)) })
	var out []Left
	for _, key := range keys {
		q := a.lines[key.line]
		l := Left{Memory: key.id, Action: actionOf(q), Title: a.title(s, q, key.id), At: q.MadeAt}
		if q.State == StateRefused {
			l.Why = q.Why
		}
		wants := lost[key]
		slices.SortFunc(wants, func(x, y Want) int {
			return cmp.Or(cmp.Compare(x.What, y.What), cmp.Compare(x.Value, y.Value), cmp.Compare(x.Memory, y.Memory))
		})
		for _, w := range wants {
			if w.What == "title" || w.What == "body" { // 잃은 글은 통째로 싣는다
				_, l.Body = words(q, key.id)
			}
			if w.What == "body" {
				continue
			}
			if w.Memory != "" {
				w.Title = a.title(s, q, w.Memory)
			}
			l.Wants = append(l.Wants, w)
		}
		out = append(out, l)
	}
	return out, nil
}

// differing adds to left the memories of list that s did not take because it holds them already, or one of the same title,
// with other text: their text would go with the connection. skipped are the ids s did not take for that.
func differing(s *memory.Store, list []memory.Memory, skipped map[string]bool, left []Left) ([]Left, error) {
	if len(skipped) == 0 {
		return left, nil
	}
	here, err := s.Export()
	if err != nil {
		return nil, err
	}
	same := func(a, b string) bool { return memory.BodyKey(a) == memory.BodyKey(b) }
	for _, m := range list {
		if !skipped[m.ID] {
			continue
		}
		held := slices.ContainsFunc(here, func(h memory.Memory) bool {
			if h.ID == m.ID {
				return same(h.Title, m.Title) && same(h.Body, m.Body)
			}
			return !s.Exists(m.ID) && h.State != memory.StateRemoved && h.Kind == m.Kind && h.Scope == m.Scope && h.Project == m.Project &&
				memory.TitleKey(h.Title) == memory.TitleKey(m.Title) && same(h.Body, m.Body)
		})
		told := slices.ContainsFunc(left, func(l Left) bool { return l.Memory == m.ID && same(l.Title, m.Title) && same(l.Body, m.Body) })
		if !held && !told {
			left = append(left, Left{Memory: m.ID, Action: "copy", Title: m.Title, Body: m.Body, At: m.UpdatedAt,
				Wants: []Want{{What: "otherText"}}})
		}
	}
	return left, nil
}

func forgottenOne(s *memory.Store, ids []string) (bool, error) {
	for _, id := range ids {
		if forgotten, err := s.IsForgotten(id, ""); err != nil || forgotten {
			return forgotten, err
		}
	}
	return false, nil
}
