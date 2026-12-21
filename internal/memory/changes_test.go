package memory

import (
	"slices"
	"testing"
)

func quoteMem(id, title, state string, pinned bool) Memory {
	return Memory{ID: id, Title: title, State: state, Pinned: pinned, Kind: KindRule, Scope: ScopeGlobal,
		Sources: []Source{{Kind: SourceQuote, Excerpt: title}}}
}

func aiMem(id, title, state string, pinned bool) Memory {
	return Memory{ID: id, Title: title, State: state, Pinned: pinned, Kind: KindFact, Scope: ScopeGlobal,
		Sources: []Source{{Kind: SourceSession, Ref: "x"}}}
}

func line(id, session, channel, kind string, before []Memory, created ...string) LedgerEntry {
	e := LedgerEntry{ID: id, Session: session, Channel: channel, Actor: "ai", ProposalKind: kind,
		Before: LedgerBefore{Memories: before, Created: created}}
	for _, m := range before {
		e.Targets = append(e.Targets, m.ID)
	}
	e.Targets = append(e.Targets, created...)
	return e
}

func labelsOf(lines []ChangeLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.ChangeID+":"+l.Memory+":"+string(l.Label))
	}
	return out
}

func TestPickChanges_다른_세션이_바꾼_사용자_말_기억만_대체_고침_치움으로_고른다(t *testing.T) {
	oldRule := quoteMem("m-old", "규칙 하나", StateCurrent, false)
	editRule := quoteMem("m-edit", "규칙 둘", StateCurrent, false)
	goneRule := quoteMem("m-gone", "규칙 셋", StateCurrent, false)
	aiFact := aiMem("m-ai", "AI 사실", StateCurrent, false)
	entries := []LedgerEntry{
		line("l-1", "B", ChannelConversation, ChangeSave, []Memory{oldRule}, "m-new"),
		line("l-2", "B", ChannelConversation, ChangeUpdate, []Memory{editRule}),
		line("l-3", "B", ChannelLearnReport, ChangeLearnReport, []Memory{goneRule}),
		line("l-4", "B", ChannelConversation, ChangeUpdate, []Memory{aiFact}),
	}
	now := map[string]Memory{
		"m-old":  quoteMem("m-old", "규칙 하나", StateSuperseded, false),
		"m-new":  aiMem("m-new", "새 규칙", StateCurrent, false),
		"m-edit": quoteMem("m-edit", "규칙 둘 고침", StateCurrent, false),
		"m-gone": quoteMem("m-gone", "규칙 셋", StateRemoved, false),
		"m-ai":   aiMem("m-ai", "AI 사실 고침", StateCurrent, false),
	}
	got := labelsOf(PickChanges(entries, now, PickOptions{ExcludeSession: "A"}))
	want := []string{"l-3:m-gone:remove", "l-2:m-edit:edit", "l-1:m-old:supersede"} // 새것부터
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPickChanges_사람_명령과_이_세션의_변경과_이미_알린_변경은_뺀다(t *testing.T) {
	r := quoteMem("m-1", "규칙", StateCurrent, false)
	entries := []LedgerEntry{
		line("l-cli", "", ChannelCLI, ChangeUpdate, []Memory{r}),
		line("l-own", "A", ChannelConversation, ChangeUpdate, []Memory{r}),
		line("l-told", "B", ChannelConversation, ChangeUpdate, []Memory{r}),
		line("l-daily", "", ChannelDaily, ChangeExpire, []Memory{r}),
		line("l-old", "", "", ChangeUpdate, []Memory{r}), // 스키마 8 앞 줄: channel이 비었다
	}
	now := map[string]Memory{"m-1": quoteMem("m-1", "규칙", StateCurrent, false)}
	got := PickChanges(entries, now, PickOptions{ExcludeSession: "A", Told: map[string]bool{"l-told": true}})
	if len(got) != 0 {
		t.Fatalf("got %v", labelsOf(got))
	}
}

func TestPickChanges_상시_핵심_변경은_사용자_말이_아니어도_고르고_새_핵심과_pin_dropped도_고른다(t *testing.T) {
	core := aiMem("m-core", "핵심 사실", StateCurrent, true)
	unpinned := aiMem("m-un", "내린 사실", StateCurrent, true)
	dropEntry := line("l-drop", "B", ChannelConversation, ChangeSupersede, []Memory{quoteMem("m-p", "핵심 규칙", StateCurrent, true)}, "m-heir")
	dropEntry.Notes = map[string]any{NotePinDropped: []any{map[string]any{"memory": "m-p", "heir": "m-heir", "reason": PinReasonCoreFull}}}
	entries := []LedgerEntry{
		line("l-edit", "B", ChannelConversation, ChangeUpdate, []Memory{core}),
		line("l-unpin", "B", ChannelConversation, ChangeUnpin, []Memory{unpinned}),
		line("l-add", "B", ChannelConversation, ChangeSave, nil, "m-addcore"),
		dropEntry,
	}
	now := map[string]Memory{
		"m-core":    aiMem("m-core", "핵심 사실 고침", StateCurrent, true),
		"m-un":      aiMem("m-un", "내린 사실", StateCurrent, false),
		"m-addcore": aiMem("m-addcore", "새 핵심", StateCurrent, true),
		"m-p":       quoteMem("m-p", "핵심 규칙", StateSuperseded, false),
		"m-heir":    aiMem("m-heir", "후계 규칙", StateCurrent, false),
	}
	got := labelsOf(PickChanges(entries, now, PickOptions{CoreOnly: true}))
	want := []string{"l-drop:m-heir:pin_dropped", "l-drop:m-p:supersede", "l-add:m-addcore:add", "l-unpin:m-un:unpin", "l-edit:m-core:edit"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPickChanges_같은_기억을_뒤에_또_바꿨으면_그_줄의_뒤_모습은_다음_줄의_앞_모습이다(t *testing.T) {
	v1 := quoteMem("m-1", "규칙", StateCurrent, false)
	removed := quoteMem("m-1", "규칙", StateRemoved, false)
	entries := []LedgerEntry{
		line("l-1", "B", ChannelConversation, ChangeRemove, []Memory{v1}),
		line("l-2", "B", ChannelConversation, ChangeRestore, []Memory{removed}),
	}
	now := map[string]Memory{"m-1": quoteMem("m-1", "규칙", StateCurrent, false)}
	got := labelsOf(PickChanges(entries, now, PickOptions{}))
	want := []string{"l-2:m-1:edit", "l-1:m-1:remove"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPickChanges_이전_조정은_사용자_말이_대체된_줄을_먼저_둔다(t *testing.T) {
	q := quoteMem("m-q", "사용자 말 규칙", StateCurrent, false)
	other := quoteMem("m-o", "다른 규칙", StateCurrent, false)
	mig := line("l-mig", "", ChannelDaily, ChangeMigrateSeat, []Memory{q})
	later := line("l-late", "B", ChannelConversation, ChangeUpdate, []Memory{other})
	now := map[string]Memory{
		"m-q": quoteMem("m-q", "사용자 말 규칙", StateSuperseded, false),
		"m-o": quoteMem("m-o", "다른 규칙", StateCurrent, false),
	}
	got := PickChanges([]LedgerEntry{mig, later}, now, PickOptions{})
	if len(got) != 2 || got[0].ChangeID != "l-mig" || !got[0].Migration {
		t.Fatalf("got %v", labelsOf(got))
	}
}

func TestPickChanges_사용자_말로_새로_만든_기억도_추가_줄이고_대체의_후계와_AI_기억은_아니다(t *testing.T) {
	old := quoteMem("m-old", "옛 규칙", StateCurrent, true)
	entries := []LedgerEntry{
		line("l-user", "B", ChannelConversation, ChangeSave, nil, "m-said"),
		line("l-ai", "B", ChannelConversation, ChangeSave, nil, "m-inferred"),
		line("l-report", "", ChannelLearnReport, ChangeLearnReport, nil, "m-report"),
		line("l-sup", "B", ChannelConversation, ChangeSupersede, []Memory{old}, "m-heir"),
	}
	oldNow := quoteMem("m-old", "옛 규칙", StateSuperseded, false)
	oldNow.SupersededBy = "m-heir"
	now := map[string]Memory{
		"m-said": quoteMem("m-said", "사용자가 말한 새 규칙", StateCurrent, false), "m-inferred": aiMem("m-inferred", "AI 추론", StateCurrent, false),
		"m-report": quoteMem("m-report", "보고가 낸 사용자 말 기억", StateCurrent, false), "m-old": oldNow, "m-heir": aiMem("m-heir", "후계", StateCurrent, true),
	}
	got := labelsOf(PickChanges(entries, now, PickOptions{}))
	want := []string{"l-sup:m-old:supersede", "l-report:m-report:add", "l-user:m-said:add"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if got := PickChanges(entries[:2], now, PickOptions{CoreOnly: true}); len(got) != 0 {
		t.Fatalf("핵심만 보는 줄에 핵심이 아닌 추가가 나왔다: %v", labelsOf(got))
	}
}

func TestPickChanges_pin과_pin_dropped는_올림_내림_까닭을_구분한다(t *testing.T) {
	m := aiMem("m-1", "핵심 후보", StateCurrent, false)
	pinned := aiMem("m-1", "핵심 후보", StateCurrent, true)
	e := line("l-pin", "B", ChannelConversation, ChangePin, []Memory{m})
	e.Notes = map[string]any{NotePinDropped: []any{map[string]any{"memory": "m-1", "reason": PinReasonCoreFull}}}
	got := PickChanges([]LedgerEntry{e}, map[string]Memory{"m-1": pinned}, PickOptions{})
	if len(got) != 2 || got[0].Label != ChangeLabelPinDropped || got[0].Reason != PinReasonCoreFull || got[1].Label != ChangeLabelPin {
		t.Fatalf("%+v", got)
	}
}

func TestGroupChanges_변경_하나는_기억이_여럿이어도_한_묶음이고_핵심에서_빠짐은_뒤다(t *testing.T) {
	lines := []ChangeLine{{ChangeID: "l-2", Label: ChangeLabelPinDropped}, {ChangeID: "l-2", Label: ChangeLabelSupersede}, {ChangeID: "l-1", Label: ChangeLabelEdit}, {ChangeID: "l-2", Label: ChangeLabelRemove}}
	g := GroupChanges(lines)
	if len(g) != 2 || g[0].ChangeID != "l-2" || len(g[0].Lines) != 3 || g[0].Lines[0].Label != ChangeLabelSupersede || g[0].Lines[2].Label != ChangeLabelPinDropped || g[1].ChangeID != "l-1" {
		t.Fatalf("%+v", g)
	}
}
