package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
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
	// Row is the ledger row of the change, set by CoreChangesAcross and ChangesFor (0 from PickChanges alone).
	Row int64
	// As is the Fingerprint of the memory as it is now.
	As string
	// userWords says the memory has the user's own words as a source (before the change).
	userWords bool
}

// Fingerprint stands for what a session is told of m: two memories with the same one read the same, so a change that leaves
// it as a session already has it is nothing new to that session.
func Fingerprint(m Memory) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q %t", m.Title, m.Body, m.State, m.Scope, m.Pinned))
	return hex.EncodeToString(sum[:8])
}

// PickOptions are the choices of one pick.
type PickOptions struct {
	// ExcludeSession leaves out the changes of this session: its own person watched them (not for "").
	ExcludeSession string
	// CoreOnly keeps only the changes of the always-on core (the request hook's line).
	CoreOnly bool
	// Told are the change ids a caller already told (a session's marks); a line of one is left out.
	Told   map[string]bool
	beside []*Store // 이 저장소에 없는 기억을 읽을 곳(CoreChangesAcross)
	// earlier are the ledger lines, oldest first, from before the ones to pick from, of the memories an app had taken the
	// user's words from by then (Store.appTook). Without them a later change of such a memory is not told.
	earlier []LedgerEntry
}

// PickChanges chooses, from ledger lines oldest first and the memories as they are now, the lines to tell, newest
// change first. A line is told when another session or the cleanup agent made the change (a conversation or a
// cleanup report, or the schema 8 migration's seat adjustment; never the person's own command or the daily
// tidy), it is not the options' own session or an already told change, and it touched a memory that
//
//   - the user's own words are the source of (a source of kind quote), or were until an app changed it and no computer
//     and no person gave it other words since (wordsUntil), or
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
	until := wordsUntil(slices.Concat(o.earlier, entries), now)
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
		said := func(id string) bool { return hasUserWords(now[id]) || len(o.earlier)+i < until[id] }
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
	out := append(first, rest...)
	for i := range out {
		out[i].As = Fingerprint(now[out[i].Memory])
	}
	return out
}

// wordsUntil gives, of the memories an app took the user's words from, how many of lines (oldest first) come before the end
// of what is to be told of them. The words of the user are lowered or taken off by an app's change, or by an undo that
// brought an app's text back (lowerWordsTx), but the memory is still one the user knows as their own. It stops being one
// with the change that gives it a new text on a computer, or that takes the words back there: that change is the last one
// told.
//
// 컴퓨터의 되돌리기와 버전 복원은 새 글을 주지 않는다. 앱의 앞 글로 돌아갈 뿐일 수 있다.
func wordsUntil(lines []LedgerEntry, now map[string]Memory) map[string]int {
	rewrote := make([][]string, len(lines)) // 그 줄이 제목이나 본문을 바꾼 기억
	next := map[string]Memory{}
	for i, e := range slices.Backward(lines) {
		for _, b := range e.Before.Memories {
			a, ok := next[b.ID]
			if !ok {
				a, ok = now[b.ID]
			}
			if ok && (a.Title != b.Title || a.Body != b.Body) {
				rewrote[i] = append(rewrote[i], b.ID)
			}
		}
		for _, b := range e.Before.Memories {
			next[b.ID] = b
		}
	}
	until := map[string]int{}
	taken := map[string]map[string]string{} // 기억 → 떼인 사용자의 말 출처 → 그것을 대신한 사본("" = 없음)
	for i, e := range lines {
		end := func(id, src string) {
			if delete(taken[id], src); len(taken[id]) == 0 {
				delete(taken, id)
				until[id] = i + 1
			}
		}
		if !e.Before.App {
			for id, srcs := range taken {
				for own, copied := range srcs {
					if slices.ContainsFunc(e.Before.SourcesGone, func(g GoneSource) bool { return g.ID == own || g.ID == copied }) {
						end(id, own)
					}
				}
			}
			if e.ProposalKind != ChangeRevert && e.ProposalKind != ChangeRestore {
				for _, id := range rewrote[i] {
					for own := range taken[id] {
						end(id, own)
					}
				}
			}
		}
		for _, g := range e.Before.SourcesGone {
			if g.Kind == SourceQuote && (e.Before.App || g.Lowered != "") {
				if taken[g.MemoryID] == nil {
					taken[g.MemoryID] = map[string]string{}
				}
				taken[g.MemoryID][g.ID] = g.Lowered
			}
		}
	}
	for id := range taken {
		until[id] = len(lines)
	}
	return until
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
		if unwritten(e, b) {
			continue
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

// unwritten says whether line e noted memory b and then wrote nothing to it: the cleanup closed a mark of split texts by leaving the
// current text, or a late write told only when it was made (passesTx). 버전이 그대로면 글도 상태도 핵심 자리도 쓰지 않은 것이다. 연결과 출처는 버전 없이 바뀌므로, 그런
// 것(붙인 출처, 뗀 출처, 이은 연결, 뗀 연결)이 있는 줄은 가리지 않고 말한다.
func unwritten(e LedgerEntry, b Memory) bool {
	if after, known := e.Before.After[b.ID]; !known || after != b.Version {
		return false
	}
	return e.behind(b.ID) != "" || len(e.Before.Links)+len(e.Before.LinksGone)+len(e.Before.SourceIDs) == 0 &&
		!slices.ContainsFunc(e.Before.SourcesGone, func(g GoneSource) bool { return g.MemoryID == b.ID })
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
