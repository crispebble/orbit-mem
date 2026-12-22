package memory

import (
	"fmt"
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

// T5 검토 2회차 N3: 한 변경의 대표 줄과 변경의 차례는 우선순위다(이전 조정의 사용자 말 대체 > 사용자 말 대체·치움 > 사용자 말
// 고침·추가 > 상시 핵심 변경 > 나머지). 같은 우선순위 안에서는 앞선 차례(최신순)를 지킨다.
func TestGroupChanges_대표_줄과_변경_차례는_우선순위다(t *testing.T) {
	core := aiMem("m-core", "핵심 AI 기억", StateCurrent, true)
	rule := quoteMem("m-rule", "사용자 말 규칙", StateCurrent, false)
	report := line("l-report", "", ChannelLearnReport, ChangeLearnReport, []Memory{core, rule}) // 핵심 AI 고침이 먼저 기록된다
	var entries []LedgerEntry
	entries = append(entries, report)
	for i, id := range []string{"m-c1", "m-c2", "m-c3", "m-c4", "m-c5"} {
		entries = append(entries, line(fmt.Sprintf("l-core%d", i), "B", ChannelConversation, ChangeUpdate, []Memory{aiMem(id, "핵심 "+id, StateCurrent, true)}))
	}
	now := map[string]Memory{"m-core": aiMem("m-core", "핵심 AI 기억", StateCurrent, true), "m-rule": quoteMem("m-rule", "사용자 말 규칙", StateSuperseded, false)}
	for _, id := range []string{"m-c1", "m-c2", "m-c3", "m-c4", "m-c5"} {
		now[id] = aiMem(id, "핵심 "+id, StateCurrent, true)
	}
	groups := GroupChanges(PickChanges(entries, now, PickOptions{}))
	if len(groups) != 6 || groups[0].ChangeID != "l-report" {
		t.Fatalf("사용자 말 대체가 든 변경이 맨 앞이어야 한다(가장 오래됐어도): %+v", groups)
	}
	if first := groups[0].Lines[0]; first.Memory != "m-rule" || first.Label != ChangeLabelSupersede {
		t.Fatalf("대표 줄이 사용자 말 대체가 아니다: %+v", groups[0].Lines)
	}
	if groups[1].ChangeID != "l-core4" || groups[5].ChangeID != "l-core0" {
		t.Fatalf("같은 우선순위는 최신순이다: %s … %s", groups[1].ChangeID, groups[5].ChangeID)
	}
}

// N9: 사용자 말로 새로 만든 「추가」는 사용자 말 고침·추가 순위라 핵심 AI 기억의 고침보다 앞이다.
func TestGroupChanges_사용자_말로_새로_만든_추가는_핵심_변경보다_앞이다(t *testing.T) {
	core := aiMem("m-core", "핵심 AI 기억", StateCurrent, true)
	e := line("l-1", "", ChannelLearnReport, ChangeLearnReport, []Memory{core}, "m-new")
	now := map[string]Memory{"m-core": aiMem("m-core", "핵심 AI 기억", StateCurrent, true), "m-new": quoteMem("m-new", "사용자가 말한 새 규칙", StateCurrent, false)}
	g := GroupChanges(PickChanges([]LedgerEntry{e}, now, PickOptions{}))
	if len(g) != 1 || len(g[0].Lines) != 2 || g[0].Lines[0].Label != ChangeLabelAdd || g[0].Lines[0].Memory != "m-new" {
		t.Fatalf("%+v", g)
	}
}

// 대체 줄이 나온 변경의 후계는 「추가」로 다시 세지 않는다. 핵심이 아닌 기억의 대체도, 정리 보고의 대체도 같다.
func TestPickChanges_대체_줄이_나오면_후계는_추가_줄이_아니다(t *testing.T) {
	superseded := func(m Memory, heir string) Memory { m.State, m.SupersededBy = StateSuperseded, heir; return m }
	for name, c := range map[string]struct {
		channel string
		old     Memory
		heir    Memory
		want    []string
	}{
		"대화에서 사용자 말 기억을 대체": {ChannelConversation, quoteMem("m-old", "옛", StateCurrent, false),
			quoteMem("m-heir", "새", StateCurrent, false), []string{"l-1:m-old:supersede"}},
		"정리 보고가 사용자 말 기억을 대체": {ChannelLearnReport, quoteMem("m-old", "옛", StateCurrent, false),
			aiMem("m-heir", "새", StateCurrent, false), []string{"l-1:m-old:supersede"}},
		"정리 보고가 AI 기억을 대체": {ChannelLearnReport, aiMem("m-old", "옛", StateCurrent, false),
			aiMem("m-heir", "새", StateCurrent, false), []string{"l-1:m-old:supersede"}},
		// 대체 줄이 나오지 않으면 「추가」가 말한다.
		"대화에서 사용자 말 새 기억이 AI 기억을 대체": {ChannelConversation, aiMem("m-old", "옛", StateCurrent, false),
			quoteMem("m-heir", "새", StateCurrent, false), []string{"l-1:m-heir:add"}},
	} {
		entries := []LedgerEntry{line("l-1", "B", c.channel, ChangeSupersede, []Memory{c.old}, c.heir.ID)}
		now := map[string]Memory{c.old.ID: superseded(c.old, c.heir.ID), c.heir.ID: c.heir}
		if got := labelsOf(PickChanges(entries, now, PickOptions{})); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v want %v", name, got, c.want)
		}
	}
}

// 핵심만 보는 줄의 규칙은 그대로다: 핵심이 아닌 옛 기억의 대체는 정리 보고여도 나오지 않고, 핵심에 오른 새 기억은 「추가」다.
func TestPickChanges_핵심만_보는_줄은_대체된_옛_기억이_핵심이_아니면_새_핵심을_추가로_말한다(t *testing.T) {
	old := aiMem("m-old", "옛", StateCurrent, false)
	oldNow := aiMem("m-old", "옛", StateSuperseded, false)
	oldNow.SupersededBy = "m-heir"
	now := map[string]Memory{"m-old": oldNow, "m-heir": aiMem("m-heir", "새 핵심", StateCurrent, true)}
	entries := []LedgerEntry{line("l-1", "B", ChannelLearnReport, ChangeLearnReport, []Memory{old}, "m-heir")}
	got := labelsOf(PickChanges(entries, now, PickOptions{CoreOnly: true}))
	if want := []string{"l-1:m-heir:add"}; !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// 핵심 기억이 대체되면 그 자리를 이은 기억(pin만 바뀌어 「고침」)이 같은 줄에 함께 나온다. 사람이 먼저 알 것은 대체된 쪽이다.
func TestGroupChanges_핵심_기억의_대체와_치움은_자리를_이은_기억의_고침보다_앞이다(t *testing.T) {
	for _, gone := range []ChangeLabel{ChangeLabelSupersede, ChangeLabelRemove} {
		for name, words := range map[string]bool{"이은 쪽이 AI 기억": false, "이은 쪽이 사용자 말": true} {
			g := GroupChanges([]ChangeLine{
				{ChangeID: "l-1", Memory: "m-heir", Label: ChangeLabelEdit, Core: true, userWords: words},
				{ChangeID: "l-1", Memory: "m-old", Label: gone, Core: true}})
			if len(g) != 1 || g[0].Lines[0].Memory != "m-old" {
				t.Errorf("%s, %s: %+v", gone, name, g)
			}
		}
	}
	// 사용자 말의 대체는 여전히 다른 모든 줄보다 앞이다.
	g := GroupChanges([]ChangeLine{{ChangeID: "l-1", Memory: "m-core", Label: ChangeLabelSupersede, Core: true}, {ChangeID: "l-1", Memory: "m-said", Label: ChangeLabelRemove, userWords: true}})
	if g[0].Lines[0].Memory != "m-said" {
		t.Errorf("사용자 말 치움이 뒤로 갔다: %+v", g)
	}
}
