package memory

import (
	"encoding/json"
	"sort"
)

// 「바뀐 것」 고르기. 세션 시작과 요청 훅이 알릴 변경을 원장 줄에서 고르는 판단은
// *sql.Tx도 저장소도 모르는 순수 함수(PickChanges)이고, 원장과 기억을 읽는 일은 ChangesSince 하나에 모았다.

// ChangeLabel says what became of the memory a picked change names.
type ChangeLabel string

// Labels of a picked change line. The three of the spec's line (대체·고침·치움) come first; ChangeLabelAdd is a
// new memory put into the core and ChangeLabelPinDropped a core place a change could not keep.
const (
	ChangeLabelSupersede  ChangeLabel = "supersede"
	ChangeLabelEdit       ChangeLabel = "edit"
	ChangeLabelRemove     ChangeLabel = "remove"
	ChangeLabelAdd        ChangeLabel = "add"
	ChangeLabelPin        ChangeLabel = "pin"   // 상시 핵심에 올림
	ChangeLabelUnpin      ChangeLabel = "unpin" // 상시 핵심에서 내림
	ChangeLabelPinDropped ChangeLabel = "pin_dropped"
)

// ChangeLine is one memory a change touched that the person should hear of: the change (ChangeID, the id
// memory_revert takes), the memory and its title, and what became of it.
type ChangeLine struct {
	ChangeID string
	Memory   string
	Title    string
	Label    ChangeLabel
	// Reason is why a core place was lost (PinDrop.Reason) on a ChangeLabelPinDropped line.
	Reason string
	// Core says the memory is (or was) in the always-on core.
	Core bool
	// Migration marks a line of the schema 8 migration's adjustments (ChangeMigrateSeat).
	Migration bool
	At        int64
	// userWords says the memory has the user's own words as a source (before the change).
	userWords bool
}

// PickOptions are the choices of one pick.
type PickOptions struct {
	// ExcludeSession leaves out the changes of this session: its own person watched them (not for "").
	ExcludeSession string
	// CoreOnly keeps only the changes of the always-on core (the request hook's line).
	CoreOnly bool
	// Told are the change ids a caller already told (a session's marks); a line of one is left out.
	Told map[string]bool
}

// PickChanges chooses, from ledger lines oldest first and the memories as they are now, the lines to tell, newest
// change first. A line is told when another session or the cleanup agent made the change (a conversation or a
// cleanup report, or the schema 8 migration's seat adjustment; never the person's own command or the daily
// tidy), it is not the options' own session or an already told change, and it touched a memory that
//
//   - the user's own words are the source of (a source of kind quote), or
//   - is or was in the always-on core (before or after the change), or
//   - is new and put into the core in the same change (ChangeLabelAdd).
//
// A replacement the cleanup agent reports is told whatever the old memory's source. The memory that replaced
// an old one is not told again as new when the old one's replacement line is told.
//
// A core place a change could not keep (notes.pin_dropped) is a line of its own, before the memory lines of that
// change. The migration's adjustment that put out a memory of the user's words comes before every other line: the
// first notice must show it. What the memory was after a change is the next change's before (the version it
// stood on), else what it is now, so a memory changed twice is told by what each change did.
func PickChanges(entries []LedgerEntry, now map[string]Memory, o PickOptions) []ChangeLine {
	nextBefore := map[string]Memory{}
	taken := map[string]bool{} // 앱이 바꿔 지금은 사용자 말 출처가 없는 기억: 그 변경과 그 앞의 변경에는 있었다
	said := func(id string) bool { return taken[id] || hasUserWords(now[id]) }
	var newestFirst []ChangeLine
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		after := func(id string) (Memory, bool) {
			if m, ok := nextBefore[id]; ok {
				return m, true
			}
			m, ok := now[id]
			return m, ok
		}
		for _, g := range e.Before.SourcesGone {
			taken[g.MemoryID] = taken[g.MemoryID] || g.App && g.Kind == SourceQuote
		}
		if tellableChange(e) && !(o.ExcludeSession != "" && e.Session == o.ExcludeSession) && !o.Told[e.ID] {
			newestFirst = append(newestFirst, changeLines(e, after, said, o)...)
		}
		for _, b := range e.Before.Memories {
			nextBefore[b.ID] = b
		}
	}
	var first, rest []ChangeLine
	for _, l := range newestFirst {
		if l.Migration && l.Label == ChangeLabelSupersede && l.userWords {
			first = append(first, l)
		} else {
			rest = append(rest, l)
		}
	}
	return append(first, rest...)
}

// tellableChange says whether a ledger line is a change made by another session or the cleanup agent (see
// PickChanges). A line of before schema 8 has no channel and is never one.
func tellableChange(e LedgerEntry) bool {
	switch e.Channel {
	case ChannelConversation, ChannelLearnReport:
		return true
	case ChannelDaily:
		return e.ProposalKind == ChangeMigrateSeat
	}
	return false
}

func hasUserWords(m Memory) bool {
	for _, src := range m.Sources {
		if src.Kind == SourceQuote {
			return true
		}
	}
	return false
}

// changeLines are the lines of one tellable change. after reads what a memory was right after it; words says whether it had
// the user's words as a source (a version snapshot does not carry the sources).
func changeLines(e LedgerEntry, after func(string) (Memory, bool), words func(string) bool, o PickOptions) []ChangeLine {
	var out []ChangeLine
	for _, d := range pinDropsOf(e.Notes) {
		id := d.Heir
		if id == "" {
			id = d.Memory
		}
		if m, ok := after(id); ok {
			out = append(out, ChangeLine{ChangeID: e.ID, Memory: id, Title: m.Title, Label: ChangeLabelPinDropped, Reason: d.Reason, Core: true, At: e.At})
		}
	}
	seen := map[string]bool{}
	heirOf := map[string]bool{} // 「대체」 줄이 나온 옛 기억의 후계
	for _, b := range e.Before.Memories {
		a, ok := after(b.ID)
		if !ok || seen[b.ID] {
			continue
		}
		seen[b.ID] = true
		core := b.Pinned || a.Pinned
		said := words(b.ID)
		replaced := a.State == StateSuperseded && b.State == StateCurrent
		// 정리 에이전트가 보고한 대체는 사용자 말이 아닌 기억이어도 알린다(AC-28).
		if !core && (o.CoreOnly || !said && !(replaced && e.Channel == ChannelLearnReport)) {
			continue
		}
		label := ChangeLabelEdit
		switch {
		case e.ProposalKind == ChangePin && !b.Pinned && a.Pinned:
			label = ChangeLabelPin
		case e.ProposalKind == ChangeUnpin && b.Pinned && !a.Pinned:
			label = ChangeLabelUnpin
		case replaced:
			label = ChangeLabelSupersede
		case a.State == StateRemoved && b.State != StateRemoved:
			label = ChangeLabelRemove
		}
		if label == ChangeLabelSupersede && a.SupersededBy != "" {
			heirOf[a.SupersededBy] = true
		}
		out = append(out, ChangeLine{ChangeID: e.ID, Memory: b.ID, Title: a.Title, Label: label, Core: core,
			Migration: e.ProposalKind == ChangeMigrateSeat, userWords: said, At: e.At})
	}
	for _, id := range e.Before.Created {
		if seen[id] {
			continue
		}
		a, ok := after(id)
		if !ok || heirOf[id] {
			continue // 대체로 생긴 새 기억은 대체한 줄이 말한다
		}
		// 사용자 말로 새로 만든 기억, 정리 에이전트가 보고로 더한 기억, 상시 핵심에 오른 새 기억이 「추가」 줄이다(AC-28).
		// 핵심만 보는 줄은 핵심만이다.
		if a.Pinned || (!o.CoreOnly && (words(id) || e.Channel == ChannelLearnReport)) {
			out = append(out, ChangeLine{ChangeID: e.ID, Memory: id, Title: a.Title, Label: ChangeLabelAdd, Core: a.Pinned, userWords: words(id), At: e.At})
		}
	}
	return out
}

// pinDropsOf reads notes.pin_dropped of a ledger line, whatever form JSON gave it back in.
func pinDropsOf(notes map[string]any) []PinDrop {
	raw, ok := notes[NotePinDropped]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var drops []PinDrop
	if json.Unmarshal(b, &drops) != nil {
		return nil
	}
	return drops
}

// ChangeGroup is the lines of one change: a change counts once however many memories it touched (a cleanup report,
// a replacement with the core place it passed on). Lines[0] is the one a person reads first.
type ChangeGroup struct {
	ChangeID string
	Lines    []ChangeLine
}

// lineRank is how much a person should hear of a line first: the migration's replacement of the user's words, then
// a replacement or put-away of the user's words, then one of a core memory, then another change of the user's words,
// then another change of the core, then the rest. A line that says a core place was lost goes after the lines of the
// memory itself (the last rank). A core memory's replacement comes before the user's words because the memory that
// took its core place has a line too, as an edit: the person must read first what was replaced, not what took over.
func lineRank(l ChangeLine) int {
	gone := l.Label == ChangeLabelSupersede || l.Label == ChangeLabelRemove
	switch {
	case l.Label == ChangeLabelPinDropped:
		return 6
	case l.Migration && l.Label == ChangeLabelSupersede && l.userWords:
		return 0
	case l.userWords && gone:
		return 1
	case l.Core && gone:
		return 2
	case l.userWords:
		return 3
	case l.Core:
		return 4
	}
	return 5
}

// GroupChanges gathers lines (PickChanges's order, newest change first) by change. Inside a change the lines go by
// lineRank (the first is the one a person reads), the order of the lines kept among equals; the changes go by the
// rank of their first line, then newest first, so what a person most wants to hear is not pushed past the lines
// shown by newer changes of less weight.
func GroupChanges(lines []ChangeLine) []ChangeGroup {
	var out []ChangeGroup
	at := map[string]int{}
	for _, l := range lines {
		i, ok := at[l.ChangeID]
		if !ok {
			i = len(out)
			at[l.ChangeID] = i
			out = append(out, ChangeGroup{ChangeID: l.ChangeID})
		}
		out[i].Lines = append(out[i].Lines, l)
	}
	for i := range out {
		ls := out[i].Lines
		sort.SliceStable(ls, func(a, b int) bool { return lineRank(ls[a]) < lineRank(ls[b]) })
	}
	sort.SliceStable(out, func(a, b int) bool { return lineRank(out[a].Lines[0]) < lineRank(out[b].Lines[0]) })
	return out
}
