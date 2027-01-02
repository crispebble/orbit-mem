package memview

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// RowKind is how a row's memory changed.
type RowKind string

const (
	RowSaved    RowKind = "saved"    // 저장
	RowEdited   RowKind = "edited"   // 고침
	RowReplaced RowKind = "replaced" // 대체
	RowMerged   RowKind = "merged"   // 합침
	RowRemoved  RowKind = "removed"  // 치움
	RowImported RowKind = "imported" // 옮겨 옴: 옮겨 온 연결과 핵심. 변경의 갈래로 거르지 않는다
)

// Block is why a row has no button of its own.
type Block string

const (
	BlockLearn     Block = "learn"     // 배우는 정리: 묶음째로만 되돌린다
	BlockForgotten Block = "forgotten" // 완전히 지운 기억
	BlockMoved     Block = "moved"     // 다른 곳으로 옮긴 기억
	BlockFile      Block = "file"      // 파일을 함께 바꾼 옛 변경
	BlockTogether  Block = "together"  // 함께 움직이는 변경 때문에
	BlockNothing   Block = "nothing"   // 바꾼 것이 없다
	BlockSame      Block = "same"      // 같은 변경의 첫 줄에 단추가 있다
	BlockOther     Block = "other"
)

var blocks = []Block{BlockLearn, BlockForgotten, BlockMoved, BlockFile, BlockTogether, BlockNothing, BlockSame, BlockOther}

// Row is one line of a group: how one memory changed, or how several changed in the same way.
type Row struct {
	Kind RowKind
	// Memory is the id of the memory, the first one of a row that stands for several, and "" when the line
	// names none.
	Memory string
	// Title is the title the change left, "" for a row of several memories, a link whose writer the line does not
	// tell (Text names both ends), a memory that is gone and one to look up.
	Title string
	// Lookup says that the line does not hold the memory (it was replaced into one that did not change): the
	// caller reads its title, and one that is not there is gone for good.
	Lookup bool
	// Gone says that the memory was deleted for good or moved to another store.
	Gone bool
	// Text is the sentence of the row. It is never empty.
	Text string
	// Words compare the text before and after, whole (Diff). A list shows them instead of Text for a RowEdited
	// row; for a replacement or a merge they compare the old memory with the one that stays.
	Words []Piece
	// Reason is the stored reason of a removal, in the language it was written in.
	Reason string
	// Count is how many memories, links or core places the row stands for.
	Count int

	// Change is the first change of the row, Changes all of them: more than one only for a row Fold made.
	Change  string
	Changes []string
	// With are the other first changes that move with Changes, and Moves is how many changes move in all.
	With  []string
	Moves int
	// Parts is how many rows the change has; its first row's button reverts, or applies again, all of them.
	Parts int
	// Reverted says that the change is not in effect, and By is then the line that took it back, for who did and when.
	Reverted bool
	By       *memory.LedgerHead
	// Button says that the row can be reverted, or applied again, by itself; Bulk that the button of the whole group
	// takes it. When Button is false, Block says why and Why is the sentence for it.
	Button, Bulk bool
	Block        Block
	Why          string

	imported    bool
	links, pins int
}

// Seen is a first change with the last line of its chain as a page showed it (memory.SeenChange).
type Seen struct{ First, Last string }

// sentence는 줄의 글 하나다. 키는 web.memory.change.<name>이고, args는 채우는 이름의 수, many면 여러 기억의 것
// (<name>.many, %d)이 따로 있다.
type sentence struct {
	name string
	args int
	many bool
}

var sentences = []sentence{
	{name: "saved"}, {name: "edited"}, {name: "retitled"}, {name: "chose"}, {name: "kept"}, {name: "nothing"},
	{name: "removed"}, {name: "file"}, {name: "lost", many: true},
	{name: "linked", args: 1}, {name: "unlinked", args: 1}, {name: "replaced", args: 1}, {name: "merged", args: 1},
	{name: "gone", many: true}, {name: "away", many: true},
	{name: "restored", many: true}, {name: "reverted", many: true}, {name: "revived", many: true},
	{name: "pinned", many: true}, {name: "unpinned", many: true}, {name: "renamed", many: true},
	{name: "moved", many: true}, {name: "scope", many: true}, {name: "tags", many: true}, {name: "kind", many: true},
	{name: "topic", many: true}, {name: "aliases", many: true}, {name: "settings", many: true},
	{name: "sourced", many: true}, {name: "unsourced", many: true}, {name: "reviewed", many: true},
	{name: "expired", many: true}, {name: "changed", many: true},
}

// collapses는 여러 기억에 똑같이 하면 한 줄로 모으는 글이다.
func collapses(name string) bool {
	return slices.ContainsFunc(sentences, func(s sentence) bool { return s.name == name && s.many })
}

// event는 줄이 한 일 하나다. 글(name)은 끝에 만든다.
type event struct {
	kind         RowKind
	name         string
	id           string
	names        []string // 글에 넣는 다른 기억의 id
	words        []Piece
	reason       string
	gone, lookup bool
	both         bool // 연결의 두 끝을 함께 말한다: names가 두 끝이다
}

// Rows are the rows of the first change c, which stands as st. Every line gives at least one row, whatever its
// kind. The main thing the change did (a save, an edit, a replacement, a removal) comes first, and of a change with
// a button only the first row has it. A memory that was deleted for good leaves neither title nor text. Rows of an imported line (Imported) are
// one per line: Fold joins those of a group. c should have gone through Held.
func Rows(c memory.LedgerChange, st memory.ChangeStanding, say Say) []Row {
	events := eventsOf(c)
	// 첫 줄에 단추가 있으니 주된 일이 연결, 출처, 확인보다 앞이다.
	slices.SortStableFunc(events, func(a, b event) int { return cmp.Compare(aside(a), aside(b)) })
	block := blockOf(c, events)
	var out []Row
	var said []event       // out과 짝: 글은 몇 기억의 줄인지 안 뒤에 만든다
	at := map[string]int{} // 모으는 갈래와 글 → out의 자리
	for _, e := range events {
		if n, ok := at[string(e.kind)+e.name]; ok {
			out[n].Count++
			out[n].Title, out[n].Lookup, out[n].Words, out[n].Reason = "", false, nil, ""
			continue
		}
		r := Row{Kind: e.kind, Memory: e.id, Gone: e.gone, Lookup: e.lookup, Words: e.words, Reason: e.reason, Count: 1,
			Change: c.ID, Changes: []string{c.ID}, With: st.With, Moves: 1 + len(st.With), Reverted: !st.Live}
		if !e.gone && !e.lookup && !e.both {
			r.Title = c.After[e.id].Title
		}
		if !st.Live {
			by := st.Last
			r.By = &by
		}
		r.setBlock(block, say)
		if c.Imported {
			r.imported, r.Kind = true, RowImported
			if c.ProposalKind == memory.ChangeLink {
				r.links = max(1, len(linksMade(c)))
			} else {
				r.pins = max(1, len(c.Before.Memories))
			}
			r.Count = r.links + r.pins
			r.Title = ""
		}
		if collapses(e.name) && !c.Imported {
			at[string(e.kind)+e.name] = len(out)
		}
		out, said = append(out, r), append(said, e)
		if c.Imported {
			break
		}
	}
	for i := range out {
		out[i].Text = textOf(c, out[i], said[i], say)
		out[i].Parts = len(out)
		if i > 0 && block == "" {
			out[i].setBlock(BlockSame, say)
		}
	}
	return out
}

// aside는 곁의 일(연결, 출처, 확인)이면 1이다.
func aside(e event) int {
	switch e.name {
	case "linked", "unlinked", "sourced", "unsourced", "reviewed":
		return 1
	}
	return 0
}

// bothKeys는 두 끝을 함께 말하는 연결의 글이다.
var bothKeys = map[string]string{"linked": "web.memory.change.linked.both", "unlinked": "web.memory.change.unlinked.both"}

// textOf는 줄 r의 글이다.
func textOf(c memory.LedgerChange, r Row, e event, say Say) string {
	key := "web.memory.change." + e.name
	switch {
	case r.imported:
		return importedText(r.links, r.pins, say)
	case len(e.names) > 0:
		quoted := make([]string, len(e.names))
		for i, id := range e.names {
			title := c.After[id].Title
			if forgotten(c, id) || title == "" {
				title = say("web.memory.gone")
			}
			quoted[i] = say("web.memory.name", title)
		}
		if e.both {
			return say(bothKeys[e.name], quoted[0], quoted[1])
		}
		return say(key, strings.Join(quoted, ", "))
	case r.Count > 1:
		return say(key+".many", r.Count)
	}
	return say(key)
}

func (r *Row) setBlock(b Block, say Say) {
	r.Block, r.Button, r.Bulk = b, b == "", b == "" || b == BlockLearn || b == BlockSame
	if b != "" {
		r.Why = say("web.memory.block." + string(b))
	}
}

func blockOf(c memory.LedgerChange, events []event) Block {
	switch {
	case errors.Is(c.Stuck, memory.ErrMovesTogether): // ErrNotRevertable이기도 해서 먼저 본다
		return BlockTogether
	case errors.Is(c.Stuck, memory.ErrLedgerForgotten):
		return BlockForgotten
	case errors.Is(c.Stuck, memory.ErrLedgerMoved):
		return BlockMoved
	case len(events) == 1 && events[0].name == "nothing":
		return BlockNothing
	case c.Stuck != nil && c.Before.File != nil:
		return BlockFile
	case c.Stuck != nil:
		return BlockOther
	case c.Channel == memory.ChannelLearnReport || c.ProposalKind == memory.ChangeLearnReport:
		return BlockLearn
	}
	return ""
}

func forgotten(c memory.LedgerChange, id string) bool { return slices.Contains(c.Before.Forgotten, id) }

// linksMade는 줄이 이은 연결이다. schema 8 전의 줄은 Link 하나를 적었다.
func linksMade(c memory.LedgerChange) []string {
	made := slices.Clone(c.Before.Links)
	if c.Before.Link != "" && !slices.Contains(made, c.Before.Link) {
		made = append(made, c.Before.Link)
	}
	return made
}

// eventsOf는 줄 c가 기억마다 한 일이다. 하나도 찾지 못해도 하나를 낸다.
func eventsOf(c memory.LedgerChange) []event {
	revert := c.ProposalKind == memory.ChangeRevert && c.RevertOf == ""
	before := map[string]memory.Memory{}
	for _, m := range c.Before.Memories {
		before[m.ID] = m
	}
	var out []event
	done := map[string]bool{} // 줄에 나왔거나 다른 줄의 글에 든 기억
	add := func(e event) {
		done[e.id] = true
		out = append(out, e)
	}
	// 지운 것과 옮긴 것은 글 없이 적는다.
	missing := func(id string, kind RowKind) bool {
		if _, ok := c.After[id]; ok && !forgotten(c, id) {
			return false
		}
		name := "gone"
		if !forgotten(c, id) && errors.Is(c.Stuck, memory.ErrLedgerMoved) {
			name = "away"
		}
		add(event{kind: kind, name: name, id: id, gone: true})
		return true
	}

	// 이 줄이 대체한 기억은 대신한 기억의 줄에 든다.
	olds := map[string][]string{}
	var successors []string
	for _, m := range c.Before.Memories {
		a, ok := c.After[m.ID]
		if !ok || forgotten(c, m.ID) || m.State == memory.StateSuperseded || a.State != memory.StateSuperseded || a.SupersededBy == "" {
			continue
		}
		if olds[a.SupersededBy] == nil {
			successors = append(successors, a.SupersededBy)
		}
		olds[a.SupersededBy] = append(olds[a.SupersededBy], m.ID)
	}
	for _, id := range successors {
		created := slices.Contains(c.Before.Created, id)
		e := event{kind: RowReplaced, name: "replaced", id: id, names: olds[id]}
		if c.Channel == memory.ChannelLearnReport && (!created || len(olds[id]) > 1) {
			e.kind, e.name = RowMerged, "merged"
		}
		a, here := c.After[id]
		switch {
		case forgotten(c, id):
			e.name, e.names, e.gone = "gone", nil, true // 남은 기억이 없으니 다른 기억의 제목도 말하지 않는다
		case !here:
			e.lookup = true
		default:
			if b, ok := before[id]; ok && (a.Body != b.Body || a.Title != b.Title) {
				e.words = textWords(b, a)
			} else if created && len(olds[id]) == 1 {
				e.words = textWords(before[olds[id][0]], a)
			}
		}
		for _, old := range olds[id] {
			done[old] = true
		}
		add(e)
	}

	for _, id := range c.Before.Created {
		if done[id] || missing(id, RowSaved) {
			continue
		}
		if a := c.After[id]; a.State == memory.StateRemoved {
			add(event{kind: RowRemoved, name: "removed", id: id, reason: reasonOf(c, id)})
		} else {
			add(event{kind: RowSaved, name: "saved", id: id})
		}
	}
	for _, b := range c.Before.Memories {
		if done[b.ID] || missing(b.ID, RowEdited) {
			continue
		}
		a := c.After[b.ID]
		// 버전이 그대로면 이 줄이 고치지 않은 기억이다(연결, 출처, 확인은 아래에서 본다). 고르기의 그대로 두기만 줄이 된다.
		if a.Version == b.Version && c.ProposalKind != memory.ChangeChoose {
			continue
		}
		if e, ok := changed(c, b, a, revert); ok {
			add(e)
		}
	}
	for _, id := range c.Before.Forgotten {
		if !done[id] {
			add(event{kind: RowEdited, name: "gone", id: id, gone: true})
		}
	}

	// 글이 없던 줄(출처, 연결)의 기억은 Forgotten에 남지 않고 After에서만 빠진다.
	lost := errors.Is(c.Stuck, memory.ErrLedgerForgotten) || errors.Is(c.Stuck, memory.ErrLedgerMoved)
	if lost && (c.TargetKind == "" || c.TargetKind == memory.TargetMemory) {
		for _, id := range c.Targets {
			if !done[id] {
				missing(id, RowEdited)
			}
		}
	}

	// 버전이 바뀌지 않은 일: 연결, 출처, 확인.
	wrote := map[string]bool{} // 연결 말고도 이 줄에 제 일이 있는 기억
	for _, e := range out {
		wrote[e.id] = true
	}
	linkEvents(c, linksMade(c), "linked", wrote, done, &out)
	linkEvents(c, c.Before.LinksGone, "unlinked", wrote, done, &out)
	for _, g := range c.Before.SourcesGone {
		if _, ok := c.After[g.MemoryID]; ok && !done[g.MemoryID] {
			add(event{kind: RowEdited, name: "unsourced", id: g.MemoryID})
		}
	}
	for _, id := range c.Targets {
		if _, ok := c.After[id]; !ok || done[id] {
			continue
		}
		_, moved := c.Notes[memory.NoteReviewMoved]
		_, said := c.Notes[memory.NoteSaidAgain]
		switch {
		case len(c.Before.SourceIDs) > 0 && len(out) == 0:
			add(event{kind: RowEdited, name: "sourced", id: id})
		case (moved || said || c.ProposalKind == memory.ChangeReviewed) && len(out) == 0:
			add(event{kind: RowEdited, name: "reviewed", id: id})
		}
	}

	if revert && len(c.Before.Created)+len(linksMade(c))+len(c.Before.LinksGone) == 0 {
		if len(out) == 0 || !slices.ContainsFunc(out, func(e event) bool { return e.name != "nothing" }) {
			id := ""
			if len(out) > 0 {
				id = out[0].id
			} else if len(c.Targets) > 0 {
				id = c.Targets[0]
			}
			return []event{{kind: RowEdited, name: "nothing", id: id}}
		}
		out = slices.DeleteFunc(out, func(e event) bool { return e.name == "nothing" })
	}
	if len(out) == 0 {
		e := event{kind: RowEdited, name: "changed"}
		if c.TargetKind != "" && c.TargetKind != memory.TargetMemory {
			e.name = "file" // Targets는 파일 경로다: 내지 않는다
		} else if len(c.Targets) > 0 {
			e.id = c.Targets[0]
			if _, ok := c.After[e.id]; !ok {
				e.lookup = true
			}
		}
		out = append(out, e)
	}
	return out
}

// linkEvents는 줄의 연결 ids를 연결의 줄로 더한다. 연결은 id가 작은 쪽이 앞이라 어느 끝이든 주어일 수 있으니, 가장
// 많은 연결에 공통인 끝을, 수가 같으면 이 변경의 줄이 이미 있는 기억을 주어로 삼아 남은 끝의 이름을 모은다. 이미 다른 일의 줄이 있는 기억이어도 연결은 따로 적는다.
// 어느 연결도 빠지지 않는다.
//
// 원장은 연결을 어느 쪽에서 썼는지 적지 않는다. 연결이 하나이고 두 끝에 가릴 것이 없으면(둘 다 이 줄에 제 일이 있거나(wrote)
// 둘 다 없으면) 한 끝의 줄로 보이지 않게 두 기억을 함께 말한다. 저장하거나 고치며 이은 줄과 한 기억에 연결이 모인 줄은 그 기억의 것이다.
func linkEvents(c memory.LedgerChange, ids []string, name string, wrote, done map[string]bool, out *[]event) {
	var left []memory.Link
	for _, l := range c.Linked {
		if slices.Contains(ids, l.ID) {
			left = append(left, l)
		}
	}
	for len(left) > 0 {
		degree := map[string]int{}
		for _, l := range left {
			degree[l.A]++
			degree[l.B]++
		}
		subject := left[0].A
		listed := func(id string) bool { return slices.ContainsFunc(*out, func(e event) bool { return e.id == id }) }
		for _, l := range left {
			for _, id := range []string{l.A, l.B} {
				// 완전히 지운 기억은 이름을 말할 수 없으니 주어는 남은 기억이 먼저다.
				x, y := forgotten(c, id), forgotten(c, subject)
				more := degree[id] > degree[subject] || degree[id] == degree[subject] && listed(id) && !listed(subject)
				if x != y && y || x == y && more {
					subject = id
				}
			}
		}
		e := event{kind: RowEdited, name: name, id: subject}
		left = slices.DeleteFunc(left, func(l memory.Link) bool {
			switch subject {
			case l.A:
				e.names = append(e.names, l.B)
			case l.B:
				e.names = append(e.names, l.A)
			default:
				return false
			}
			return true
		})
		if _, ok := c.After[subject]; !ok || forgotten(c, subject) {
			e.gone = forgotten(c, subject)
			e.lookup = !e.gone
		}
		if e.gone {
			if done[subject] {
				continue // 이미 지운 기억이라고 적은 줄이 있다
			}
			e.name, e.names = "gone", nil
		}
		named := func(id string) bool { return !forgotten(c, id) && c.After[id].Title != "" }
		if len(e.names) == 1 && wrote[subject] == wrote[e.names[0]] && named(subject) && named(e.names[0]) {
			e.both, e.names = true, []string{subject, e.names[0]}
		}
		done[subject] = true
		for _, id := range e.names {
			done[id] = true
		}
		*out = append(*out, e)
	}
}

// changed는 줄 c가 버전을 올린(또는 고른) 기억의 일이다. 아무것도 다르지 않은 가리키지 않는 되돌리기는 nothing이다.
func changed(c memory.LedgerChange, b, a memory.Memory, revert bool) (event, bool) {
	e := event{kind: RowEdited, name: "changed", id: b.ID}
	text := a.Body != b.Body || a.Title != b.Title
	if text {
		e.words = textWords(b, a)
	}
	switch {
	case a.State == memory.StateRemoved && b.State != memory.StateRemoved:
		e.kind, e.name, e.reason = RowRemoved, "removed", reasonOf(c, b.ID)
	case a.State == memory.StateCurrent && b.State != memory.StateCurrent:
		e.name = "revived"
	case text && a.Body != b.Body:
		e.name = "edited"
	case text:
		e.name = "retitled"
	case a.Pinned != b.Pinned:
		e.name = "unpinned"
		if a.Pinned {
			e.name = "pinned"
		}
	case a.Scope != b.Scope:
		e.name = "scope"
		switch c.ProposalKind {
		case memory.ChangeProductRename:
			e.name = "renamed"
		case memory.ChangeMapMove:
			e.name = "moved"
		}
	case !slices.Equal(a.Tags, b.Tags):
		e.name = "tags"
	case a.Kind != b.Kind:
		e.name = "kind"
	case a.Topic != b.Topic:
		e.name = "topic"
	case !slices.Equal(a.Aliases, b.Aliases):
		e.name = "aliases"
	case a.Retention != b.Retention || a.ReviewDays != b.ReviewDays || a.ExpiresAt != b.ExpiresAt || !slices.Equal(a.Tools, b.Tools):
		e.name = "settings"
	case len(c.Before.SourceIDs) > 0:
		e.name = "sourced"
	case len(c.Before.SourcesGone) > 0:
		e.name = "unsourced"
	case a.ReviewAt != b.ReviewAt:
		e.name = "reviewed"
	}
	switch c.ProposalKind {
	case memory.ChangeExpire:
		if e.kind == RowRemoved {
			e.name = "expired"
		}
	case memory.ChangeReviewed:
		e.name = "reviewed"
	case memory.ChangeRestore:
		e.name = "restored"
	case memory.ChangeChoose:
		if e.name = "kept"; text {
			e.name = "chose"
		}
	case memory.ChangeRevert:
		if revert && e.name == "changed" && a.State == b.State && a.SupersededBy == b.SupersededBy {
			e.name = "nothing"
		} else {
			e.name = "reverted"
		}
	}
	// 밀린 쓰기는 지금 글 그대로의 버전을 남긴다: 이력과 같이 그 글이 쓰이지 않았다고 적는다.
	if slices.Contains(c.Lost, b.ID) && (e.name == "changed" || e.name == "sourced" || e.name == "reviewed") {
		e.name = "lost"
	}
	return e, true
}

// reasonOf는 기억 id를 치운 까닭이다. 기한 만료의 것은 저장된 설명이고, 완전 삭제를 겪은 줄의 것은 지운 글을 담을 수 있다.
func reasonOf(c memory.LedgerChange, id string) string {
	if c.ProposalKind == memory.ChangeExpire || len(c.Before.Forgotten) > 0 {
		return ""
	}
	return memory.RemovalNote(c.Reasons[id])
}

// textWords는 본문을 견주고, 본문이 같으면 제목을 견준다.
func textWords(b, a memory.Memory) []Piece {
	if a.Body == b.Body {
		return Diff(b.Title, a.Title)
	}
	return Diff(b.Body, a.Body)
}

func importedText(links, pins int, say Say) string {
	switch {
	case pins == 0:
		return say("web.memory.change.imported.links", links)
	case links == 0:
		return say("web.memory.change.imported.pins", pins)
	}
	return say("web.memory.change.imported.both", links, pins)
}

// LookedUp completes a row that says Lookup with what the caller read: title is the title of its memory and found
// says that the memory is there. Without it the row says only that the memory is gone for good. A row that does not
// say Lookup is returned as it is.
func LookedUp(r Row, title string, found bool, say Say) Row {
	if !r.Lookup {
		return r
	}
	r.Lookup = false
	if found {
		r.Title = title
		return r
	}
	r.Gone, r.Title, r.Words, r.Reason = true, "", nil, ""
	r.Text = say("web.memory.change.gone")
	return r
}

// Fold joins the rows of a group that came with the move of memories into one, at the place of the first. Those that
// differ in whether they are reverted or can be stay apart.
func Fold(rows []Row, say Say) []Row {
	type key struct {
		reverted bool
		block    Block
	}
	at := map[key]int{}
	var out []Row
	for _, r := range rows {
		k := key{r.Reverted, r.Block}
		n, ok := at[k]
		if !r.imported || !ok {
			if r.imported {
				at[k] = len(out)
				r.Changes, r.With = slices.Clone(r.Changes), slices.Clone(r.With)
			}
			out = append(out, r)
			continue
		}
		f := &out[n]
		f.Changes = append(f.Changes, r.Changes...)
		f.With = append(f.With, r.With...)
		f.links, f.pins = f.links+r.links, f.pins+r.pins
		f.Count, f.Moves = f.links+f.pins, len(f.Changes)+len(f.With)
		f.Text = importedText(f.links, f.pins, say)
	}
	return out
}

// Held marks the change c stuck (memory.ErrMovesTogether) when one of those it moves with (st.With) is not in its
// group g: a button of one group does not change another. Pages and the writes behind their buttons both pass
// each change of a group through it before Rows.
func Held(c memory.LedgerChange, st memory.ChangeStanding, g Group) memory.LedgerChange {
	if c.Stuck == nil && slices.ContainsFunc(st.With, func(id string) bool { return !slices.Contains(g.Changes, id) }) {
		c.Stuck = memory.ErrMovesTogether
	}
	return c
}

// Bulk is what the button of a group takes of its rows: the number of rows it shows and the first changes it acts on,
// each with the last line of its chain, sorted. redo picks the rows that are reverted ("apply all again") instead of
// those in effect. The button of one row takes Bulk of that row alone.
func Bulk(rows []Row, standings map[string]memory.ChangeStanding, redo bool) (int, []Seen) {
	n := 0
	var seen []Seen
	have := map[string]bool{}
	for _, r := range rows {
		if !r.Bulk || r.Reverted != redo {
			continue
		}
		n++
		for _, id := range slices.Concat(r.Changes, r.With) {
			if !have[id] {
				have[id] = true
				seen = append(seen, Seen{First: id, Last: standings[id].Last.ID})
			}
		}
	}
	slices.SortFunc(seen, func(a, b Seen) int { return cmp.Compare(a.First, b.First) })
	return n, seen
}

// SeenHash is the hash a form carries to say what it showed. It does not depend on the order of seen.
func SeenHash(seen []Seen) string {
	lines := make([]string, len(seen))
	for i, s := range seen {
		lines[i] = s.First + "\x00" + s.Last + "\n"
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	return hex.EncodeToString(sum[:])
}
