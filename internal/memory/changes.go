package memory

import "encoding/json"

// 「바뀐 것」 고르기(명세 · orbit-mem 2판 12절, 계획 T5·P-10). 세션 시작과 요청 훅이 알릴 변경을 원장 줄에서 고르는 판단은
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
	ChangeLabelPinDropped ChangeLabel = "pin_dropped"
)

// ChangeLine is one memory a change touched that the person should hear of: the change (ChangeID, the id
// memory_revert takes), the memory and its title, and what became of it.
type ChangeLine struct {
	ChangeID string
	Memory   string
	Title    string
	Label    ChangeLabel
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
// A core place a change could not keep (notes.pin_dropped) is a line of its own, before the memory lines of that
// change. The migration's adjustment that put out a memory of the user's words comes before every other line: the
// first notice must show it. What the memory was after a change is the next change's before (the version it
// stood on), else what it is now, so a memory changed twice is told by what each change did.
func PickChanges(entries []LedgerEntry, now map[string]Memory, o PickOptions) []ChangeLine {
	nextBefore := map[string]Memory{}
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
		if tellableChange(e) && !(o.ExcludeSession != "" && e.Session == o.ExcludeSession) && !o.Told[e.ID] {
			newestFirst = append(newestFirst, changeLines(e, after, now, o)...)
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

// changeLines are the lines of one tellable change. after reads what a memory was right after it; now has the
// sources (a version snapshot does not carry them).
func changeLines(e LedgerEntry, after func(string) (Memory, bool), now map[string]Memory, o PickOptions) []ChangeLine {
	var out []ChangeLine
	for _, d := range pinDropsOf(e.Notes) {
		id := d.Heir
		if id == "" {
			id = d.Memory
		}
		if m, ok := after(id); ok {
			out = append(out, ChangeLine{ChangeID: e.ID, Memory: id, Title: m.Title, Label: ChangeLabelPinDropped, Core: true, At: e.At})
		}
	}
	seen := map[string]bool{}
	for _, b := range e.Before.Memories {
		a, ok := after(b.ID)
		if !ok || seen[b.ID] {
			continue
		}
		seen[b.ID] = true
		core := b.Pinned || a.Pinned
		words := hasUserWords(now[b.ID]) // 판 스냅숏은 출처를 싣지 않는다: 지금 기억의 출처로 본다
		if !core && (o.CoreOnly || !words) {
			continue
		}
		label := ChangeLabelEdit
		switch {
		case a.State == StateSuperseded && b.State == StateCurrent:
			label = ChangeLabelSupersede
		case a.State == StateRemoved && b.State != StateRemoved:
			label = ChangeLabelRemove
		}
		out = append(out, ChangeLine{ChangeID: e.ID, Memory: b.ID, Title: a.Title, Label: label, Core: core,
			Migration: e.ProposalKind == ChangeMigrateSeat, userWords: words, At: e.At})
	}
	for _, id := range e.Before.Created {
		if seen[id] {
			continue
		}
		if a, ok := after(id); ok && a.Pinned {
			out = append(out, ChangeLine{ChangeID: e.ID, Memory: id, Title: a.Title, Label: ChangeLabelAdd, Core: true, At: e.At})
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
