package server

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 기억 화면의 단추: 「마지막 변경 되돌리기」가 되돌릴 변경을 고르고(lastChange), 누르면 무엇이 달라지는지 누르기 전에 구한다(outcomeOf).
//
// 지키는 것:
//   - 건너뛰는 변경은 하나뿐이다: 다른 기억을 쓰면서 이 기억은 연결의 끝으로만 든 것이 분명한 것. 분명하지 않으면 건너뛰지 않고 단추를
//     두지 않는다. 잘못 건너뛰면 그 앞의 저장이 되돌려져 기억이 치워지고, 단추가 없으면 이력의 「되살리기」가 남는다.
//   - 단추가 말하는 것과 눌렀을 때 바뀌는 것이 같다. 구하는 법은 저장소의 되돌리기(memory의 undoTx, undoLinksTx, 자리 맞추기)를 따른다:
//     그쪽이 바뀌면 이 파일도 바꾼다. web_last_test.go가 둘을 누른 앞뒤로 견준다.

// wrote says whether the change c gave the memory id a new version: it made it, or left another version than it found. A
// line that only linked the memory or attached a source to it did not.
func wrote(c memory.LedgerChange, id string) bool {
	return slices.Contains(c.Before.Created, id) || slices.ContainsFunc(c.Before.Memories, func(m memory.Memory) bool {
		return m.ID == id && !leftAlone(c, m)
	})
}

// leftAlone says whether the change c kept m, one of its memories before, at the version it found. 남긴 버전을 적지 않은 옛 줄은
// 바꾼 것으로 본다.
func leftAlone(c memory.LedgerChange, m memory.Memory) bool {
	after, ok := c.Before.After[m.ID]
	return ok && after == m.Version
}

// wroteOthers says whether the change c wrote a memory but id, one deleted for good since among them.
func wroteOthers(c memory.LedgerChange, id string) bool {
	return slices.ContainsFunc(slices.Concat(c.Before.Created, c.Before.Forgotten), func(other string) bool { return other != id }) ||
		slices.ContainsFunc(c.Before.Memories, func(m memory.Memory) bool { return m.ID != id && !leftAlone(c, m) })
}

// lastChange is the newest change of the memory id, which the button above it reverts; ok is false when there is none or it
// cannot be told. lines are all the lines found to be about the memory.
func (p *memoriesPager) lastChange(st *memory.Store, l ledger, id string) (c memory.LedgerChange, lines []memory.LedgerChange, ok bool, err error) {
	if lines, err = st.LedgerAbout(id); err != nil {
		return c, nil, false, err
	}
	took, err := st.LedgerReplacedBy(id)
	if err != nil {
		return c, nil, false, err
	}
	for _, t := range took {
		if !slices.ContainsFunc(lines, func(c memory.LedgerChange) bool { return c.ID == t.ID }) {
			lines = append(lines, t)
		}
	}
	// 줄의 자리는 한 번만 찾는다: 견줄 때마다 원장을 훑으면 버전이 많은 기억의 화면이 늦다.
	place := make(map[string]int, len(l.heads))
	for i, h := range l.heads {
		place[h.ID] = i
	}
	slices.SortFunc(lines, func(a, b memory.LedgerChange) int { return cmp.Compare(place[b.ID], place[a.ID]) })
	m, err := st.Get(id)
	if err != nil {
		return c, nil, false, err
	}
	for _, c := range lines {
		if c.RevertOf != "" || memview.Rows(c, l.standings[c.ID], p.say)[0].Block == memview.BlockNothing {
			continue
		}
		if wrote(c, id) || replacedOthers(&c, id) || !wroteOthers(c, id) {
			// 옮겨 온 줄의 단추는 그때 온 것 모두를 다룬다.
			return c, lines, !c.Imported && !(l.standings[c.ID].Live && p.overtaken(c, id)), nil
		}
		if only, err := linkedOnly(m, c, lines); !only || err != nil {
			return c, lines, false, err
		}
	}
	return c, lines, false, nil
}

// overtaken says whether the change c only put others out of use for the memory id, without writing it, and one of them is not
// as the change left it any more (in use again, or changed since): undoing c is always refused then, and the memory itself has
// nothing to take back.
func (p *memoriesPager) overtaken(c memory.LedgerChange, id string) bool {
	return !wrote(c, id) && slices.ContainsFunc(c.Before.Memories, func(old memory.Memory) bool {
		return old.State != memory.StateSuperseded && c.After[old.ID].SupersededBy == id && !memory.SameHeld(c.After[old.ID], p.byID[old.ID])
	})
}

// linkedOnly says whether it is certain that the change c has the memory m only as an end of a link. lines are the lines
// about the memory.
func linkedOnly(m memory.Memory, c memory.LedgerChange, lines []memory.LedgerChange) (bool, error) {
	id := m.ID
	links := slices.Concat(c.Before.Links, c.Before.LinksGone)
	if c.Before.Link != "" {
		links = append(links, c.Before.Link)
	}
	if len(links) == 0 || !slices.Contains(c.Targets, id) || slices.ContainsFunc(c.Before.Memories, func(m memory.Memory) bool { return m.ID == id }) {
		return false, nil
	}
	// 줄의 덧말(notes)은 버전을 만들지 않고 다시 말했거나 확인한 기억을 적는다.
	if notes, err := json.Marshal(c.Notes); err != nil || strings.Contains(string(notes), id) {
		return false, err
	}
	// 줄은 단 출처의 id만 적는다: 지금 이 기억에 있거나 뗀 적이 있는 출처면 이 기억에도 달았다.
	gave := func(src string) bool {
		return slices.ContainsFunc(m.Sources, func(s memory.Source) bool { return s.ID == src }) ||
			slices.ContainsFunc(lines, func(c memory.LedgerChange) bool {
				return slices.ContainsFunc(c.Before.SourcesGone, func(g memory.GoneSource) bool { return g.MemoryID == id && g.ID == src })
			})
	}
	if slices.ContainsFunc(c.Before.SourceIDs, gave) || slices.ContainsFunc(c.Before.SourcesGone, func(g memory.GoneSource) bool { return g.MemoryID == id }) {
		return false, nil
	}
	slices.Sort(links)
	if len(c.Linked) == len(slices.Compact(links)) && !slices.ContainsFunc(c.Linked, func(l memory.Link) bool { return l.A == id || l.B == id }) {
		return false, nil
	}
	if len(c.Before.Forgotten) == 0 {
		return true, nil
	}
	// 완전 삭제는 지운 기억을 가리키던 이 기억의 앞 모습도 줄에서 뺐을 수 있다: 남긴 버전을 다른 줄이 썼을 때만 이 줄이 쓰지 않은 것이다.
	left, ok := c.Before.After[id]
	return ok && slices.ContainsFunc(lines, func(other memory.LedgerChange) bool {
		return other.ID != c.ID && other.Before.After[id] == left && wrote(other, id)
	}), nil
}

// outcome is what pressing the button of a change leaves.
type outcome struct {
	after   map[string]memory.Memory // 새 버전이 생기는 기억의 바뀐 뒤 모습(글은 빼고)
	changed map[string]bool          // 달라지는 기억 모두: 위의 것과, 연결이나 출처가 바뀌는 것
}

// others counts the memories but id that change.
func (o outcome) others(id string) int {
	n := len(o.changed)
	if o.changed[id] {
		n--
	}
	return n
}

// outcomeOf works out what reverting the changes, or applying them again, leaves: the last line of each chain is undone. They
// are all that one button moves.
func (p *memoriesPager) outcomeOf(st *memory.Store, l ledger, changes []string) (outcome, error) {
	out := outcome{after: map[string]memory.Memory{}, changed: map[string]bool{}}
	lasts := make([]string, len(changes))
	for i, id := range changes {
		lasts[i] = l.standings[id].Last.ID
	}
	// 저장소는 새 줄부터 되돌린다: 여러 줄이 쓴 기억은 가장 옛 줄의 앞 모습으로 끝난다.
	slices.SortFunc(lasts, func(a, b string) int { return cmp.Compare(l.index(b), l.index(a)) })
	lines, err := st.LedgerChanges(lasts)
	if err != nil {
		return out, err
	}
	for _, c := range lines {
		p.unwritten(c, out)
		if err := out.sources(st, p.byID, c); err != nil {
			return out, err
		}
	}
	firsts := lines // 되돌린 적이 없으면 마지막 줄이 곧 첫 변경이다
	if slices.ContainsFunc(changes, func(id string) bool { return !slices.Contains(lasts, id) }) {
		if firsts, err = st.LedgerChanges(changes); err != nil {
			return out, err
		}
	}
	return out, out.links(st, l, firsts, changes)
}

// unwritten puts into out the memories that undoing the line c writes.
func (p *memoriesPager) unwritten(c memory.LedgerChange, out outcome) {
	now := func(id string) (memory.Memory, bool) {
		if m, ok := out.after[id]; ok {
			return m, true
		}
		m, ok := p.byID[id]
		return m, ok
	}
	put := func(m memory.Memory) { out.after[m.ID], out.changed[m.ID] = m, true }
	for _, id := range c.Before.Created {
		m, ok := now(id)
		if !ok || slices.ContainsFunc(c.Before.Memories, func(b memory.Memory) bool { return b.ID == id }) {
			continue
		}
		m.SupersededBy = ""
		for _, b := range c.Before.Memories {
			if old, ok := now(b.ID); ok && b.State == memory.StateCurrent && old.State == memory.StateSuperseded && old.SupersededBy == id {
				m.SupersededBy = b.ID
			}
		}
		switch {
		case m.SupersededBy != "":
			m.State = memory.StateSuperseded
		case m.State != memory.StateCurrent:
			continue
		default:
			m.State = memory.StateRemoved
		}
		put(m)
	}
	// 현재값으로 돌아가는 기억이 자리를 얻게 나중에 쓴다.
	olds := slices.Clone(c.Before.Memories)
	slices.SortStableFunc(olds, func(a, b memory.Memory) int { return cmp.Compare(standsLast(a), standsLast(b)) })
	for _, old := range olds {
		m, ok := now(old.ID)
		if !ok || leftAlone(c, old) {
			continue
		}
		m.Kind, m.Scope, m.Project, m.Topic, m.Retention = old.Kind, old.Scope, old.Project, old.Topic, old.Retention
		m.State, m.SupersededBy = old.State, old.SupersededBy
		put(m)
		for id := range p.byID {
			if other, _ := now(id); id != m.ID && sameSeat(m, other) {
				other.State, other.SupersededBy = memory.StateSuperseded, m.ID
				put(other)
			}
		}
	}
}

func standsLast(m memory.Memory) int {
	if m.State == memory.StateCurrent {
		return 1
	}
	return 0
}

// sameSeat says whether a and b cannot both be in use: one topic has one memory (memory의 seatOf).
func sameSeat(a, b memory.Memory) bool {
	seated := func(m memory.Memory) bool {
		return m.State == memory.StateCurrent && m.Topic != "" && m.Retention != memory.RetentionVolatile && memory.KindGroup(m.Kind) != "" && !memory.Untrusted(m.Trust)
	}
	return seated(a) && seated(b) && a.Topic == b.Topic && a.Scope == b.Scope && memory.KindGroup(a.Kind) == memory.KindGroup(b.Kind) &&
		(a.Scope != place.ScopeUnknown || a.Project == b.Project)
}

// sources adds the memories that lose or get back a source when the line c is undone.
func (o outcome) sources(st *memory.Store, here map[string]memory.Memory, c memory.LedgerChange) error {
	for _, g := range c.Before.SourcesGone {
		if _, ok := here[g.MemoryID]; ok {
			o.changed[g.MemoryID] = true
		}
	}
	if len(c.Before.SourceIDs) == 0 {
		return nil
	}
	for _, id := range c.Targets {
		if _, ok := here[id]; !ok || o.changed[id] {
			continue
		}
		m, err := st.Get(id)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(m.Sources, func(s memory.Source) bool { return slices.Contains(c.Before.SourceIDs, s.ID) }) {
			o.changed[id] = true
		}
	}
	return nil
}

// linkEnds are the two memories and the kind of a link: one link of them is live at most.
type linkEnds struct{ a, b, kind string }

func endsOf(l memory.Link) linkEnds { return linkEnds{l.A, l.B, l.Kind} }

// links adds the ends of the links that come or go when the first changes firsts, which are all of ids, turn over.
// 연결은 마지막 줄이 정하지 않는다: 두 기억 사이에 일어난 일 가운데 서 있는 것만 차례로 적용한 대로 남는다(memory의 linkLeft).
func (o outcome) links(st *memory.Store, l ledger, firsts []memory.LedgerChange, ids []string) error {
	pairs, ends := map[linkEnds]bool{}, map[string]bool{}
	for _, c := range firsts {
		for _, link := range c.Linked {
			pairs[endsOf(link)], ends[link.A] = true, true
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	links, err := st.Links()
	if err != nil {
		return err
	}
	live := map[linkEnds]string{}
	for _, link := range links {
		live[endsOf(link)] = link.ID
	}
	lines, err := st.LedgerLinking(slices.Collect(maps.Keys(ends)))
	if err != nil {
		return err
	}
	slices.SortFunc(lines, func(a, b memory.LedgerChange) int { return cmp.Compare(l.index(a.ID), l.index(b.ID)) })
	for pair := range pairs {
		if l.linkAfter(lines, pair, live[pair], ids) != live[pair] {
			o.changed[pair.a], o.changed[pair.b] = true, true
		}
	}
	return nil
}

// linkAfter is the link of the pair that is live once the changes flipped turn over, "" for none. lines are those that may
// have made or removed one, oldest first, and live is the live one now.
func (l ledger) linkAfter(lines []memory.LedgerChange, pair linkEnds, live string, flipped []string) string {
	left := ""
	named, removed := map[string]bool{}, map[string]bool{}
	for _, c := range lines {
		made, touched := "", false
		for _, link := range c.Linked {
			if endsOf(link) != pair {
				continue
			}
			gone := slices.Contains(c.Before.LinksGone, link.ID)
			if !gone {
				made = link.ID
			} else if !named[link.ID] && !slices.Contains(c.Before.Links, link.ID) {
				left = link.ID // 원장이 처음 말하기 전부터 있던 연결이다
			}
			named[link.ID], removed[link.ID], touched = true, gone, true
		}
		if touched && c.RevertOf == "" && l.standings[c.ID].Live != slices.Contains(flipped, c.ID) {
			left = made
		}
	}
	switch {
	case live != "" && !named[live]:
		return live // 원장 밖에서 이었다
	case left != live && !removed[left]:
		return "" // 원장 밖에서 뗀 것은 돌아오지 않는다
	}
	return left
}

// says is the small text beside the button of the change c above the memory id: when the change was made and what it did to
// the memory, and what becomes of a memory in use. told says that the line under the title is about the change already.
func (p *memoriesPager) says(c memory.LedgerChange, id string, o outcome, told bool) string {
	did := p.didTo(c, id)
	var out []string
	if !told {
		// 이력은 버전을 쓴 때를 적는다: 늦게 온 쓰기의 줄은 그보다 나중에 적힌다.
		out = append(out, p.say("web.memory.press.change", p.when(c.Written()), strings.Join(did, ", ")))
	} else if len(did) > 1 {
		out = append(out, strings.Join(did, ", "))
	}
	if left, ok := o.after[id]; ok && p.byID[id].State == memory.StateCurrent {
		switch left.State {
		case memory.StateRemoved:
			out = append(out, p.say("web.memory.press.removed"))
		case memory.StateSuperseded:
			out = append(out, p.say("web.memory.press.replaced"))
		}
	}
	return strings.Join(out, " · ")
}

// didTo names in a word or two each what the change c did to the memory id. It is never empty.
func (p *memoriesPager) didTo(c memory.LedgerChange, id string) []string {
	var out []string
	replaced := replacedOthers(&c, id)
	switch {
	case slices.Contains(c.Before.Created, id):
		if !replaced { // 대신해 저장한 것은 대체라는 말이 저장을 담는다
			out = append(out, p.say("web.memory.press.did.saved"))
		}
	case c.ProposalKind == memory.ChangeChoose:
		out = append(out, p.say("web.memory.press.did.chose"))
	case wrote(c, id):
		i := slices.IndexFunc(c.Before.Memories, func(m memory.Memory) bool { return m.ID == id })
		out = append(out, p.say(rewroteAs(c, c.Before.Memories[i], c.After[id])))
	}
	if replaced {
		out = append(out, p.say("web.memory.press.did.replaced"))
	}
	if slices.ContainsFunc(c.Linked, func(l memory.Link) bool { return l.A == id || l.B == id }) {
		out = append(out, p.say("web.memory.press.did.linked"))
	}
	_, reviewed := c.Notes[memory.NoteReviewMoved]
	_, said := c.Notes[memory.NoteSaidAgain]
	switch {
	case len(out) > 0:
	case len(c.Before.SourceIDs)+len(c.Before.SourcesGone) > 0:
		out = append(out, p.say("web.memory.press.did.sourced"))
	case reviewed || said || c.ProposalKind == memory.ChangeReviewed:
		out = append(out, p.say("web.memory.press.did.reviewed"))
	default:
		out = append(out, p.say("web.memory.press.did.edited"))
	}
	return out
}

// rewroteAs is the key of the word for a change c that left the memory was as now.
func rewroteAs(c memory.LedgerChange, was, now memory.Memory) string {
	switch {
	case was.State != memory.StateRemoved && now.State == memory.StateRemoved:
		return "web.memory.press.did.removed"
	case was.State != memory.StateSuperseded && now.State == memory.StateSuperseded:
		return "web.memory.press.did.succeeded"
	case c.ProposalKind == memory.ChangeRestore || was.State != memory.StateCurrent && now.State == memory.StateCurrent:
		return "web.memory.press.did.restored"
	case c.ProposalKind == memory.ChangeReviewed:
		return "web.memory.press.did.reviewed"
	case was.Title == now.Title && was.Body == now.Body && was.Pinned != now.Pinned:
		return "web.memory.press.did.pinned"
	}
	return "web.memory.press.did.edited"
}
