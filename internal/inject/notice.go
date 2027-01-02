package inject

// 세션 시작의 알림: 「바뀐 것」 한 덩이와 재검토 후보 줄, 보관의 줄(retention.go), 정리의 줄(learn.go). 알림은 새
// 세션을 만드는 세션 시작(buildBundle)에서만 쓰고, 묶음이 확정된 뒤에 알린 것으로 센다. 「최근 결정」·넘어간 어긋남·해로운
// 변경 되돌림·감사 목록 안내 줄은 걷어냈다: 뒤집힌 결정이 계속 주입된 길이었고, 바뀐 것은 이 덩이가 대신 알린다.

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

const (
	// maxChangeLines is how many changes the block names; the rest are counted (명세 12절).
	maxChangeLines = 5
	// changeTitleRunes is how much of a title a change line shows (명세 12절: 40자).
	changeTitleRunes = 40
	// changedHead heads the block of the session start.
	changedHead = "[" + Label + " 기억 · 바뀐 것] 지난 세션 뒤 다른 세션·정리 에이전트가 바꾼 것이다."
	// changedTail ends it: what the person can say.
	changedTail = "되돌리려면 말씀하세요(변경 id로 memory_revert)."
	// maxHeldIDs is how many ids a line about held memories names (of the memories in the count line, of their
	// changes in the block); the rest are counted.
	maxHeldIDs = 3
)

// reviewNoticeFormat is the session start's count line of the memories due for review (명세 L-3). Its second verb is
// reviewHeldFormat when some of them are held back until confirmed, with their ids (heldIDs), and nothing otherwise.
const (
	reviewNoticeFormat = reviewMark + " %d건%s — 쓰기 전에 맞는지 보고, 맞으면 memory_update action=reviewed"
	reviewHeldFormat   = "(%d건은 확인 전까지 넣지 않음: %s)"
)

// noticeTold is what a session start's notice lines keep once the bundle is settled: the changes block, the lines of split
// memories, the retention line and the cleanup's lines.
type noticeTold struct {
	changes   changesTold
	splits    splitsTold
	retention retentionNotice
	learn     learnNotice
	// fewer는 갈라짐 줄을 앞의 n개만 둔 「바뀐 것」 덩이다.
	fewer func(n int) changesTold
}

// fitChanges makes the changes block again with fewer lines of split memories, dropped from the last on, so that it takes room
// runes at most, and has it told in place of the one it was. "" when there are none to drop or the block is too long without
// them. A dropped line is not told (splitsTold.keep): the next session start has it.
func (t *noticeTold) fitChanges(room int) string {
	for n := len(t.splits.lines) - 1; n >= 0; n-- {
		if c := t.fewer(n); c.block != "" && runes(c.block) <= room {
			t.changes = c
			return c.block
		}
	}
	return ""
}

// changesTold is the changes block of a session start and where its viewer stands after it.
type changesTold struct {
	viewer, session string
	seen            memory.ChangeSeen // 이 세션 시작 전의 표시
	head            int64
	report          bool   // 이전 보고를 이 덩이가 싣는다
	block           string // 덩이 글. 알릴 것이 없으면 ""
	shown, rest     int
}

// noticeLines are the notice lines of a session start that is making a bundle, and what to keep once the bundle
// is settled. A line that did not fit in the bundle, or a bundle that was thrown away, keeps nothing: the next
// session start tells it. Every element is kept whole; the changes block is one element.
//
//   - 바뀐 것: 이 보는 곳(호스트)의 지난 사람 세션 시작 뒤 다른 세션·정리 에이전트가 바꾼 사용자 말 출처 기억·상시 핵심
//     변경(memory.PickChanges). 첫 덩이는 스키마 8 이전 보고도 싣는다.
//   - 갈라진 기억: 열린 표시마다가 아니라 기억마다 한 줄이고, 이 컴퓨터가 아직 알리지 않은 것만이다(splitLines). 사용자
//     말이나 상시 핵심이 아니어도 나온다. 「바뀐 것」 덩이 안에 들고, 덩이가 없으면 같은 머리말로 만든다.
//   - 재검토 후보: 마지막 확인 뒤 90일이 지난 기억이 이 자리에서 보이는 범위에 있으면 개수 한 줄(L-3). 0건이면 줄이 없다.
//     한도가 모자라 줄을 자르면 뒤 줄부터 빠지므로 바뀐 것 다음, 호출한 쪽의 안내 줄(버전·갱신·겹침) 앞이다.
//
// With the recall off no memory is put in, and no notice of them is told. The lines that do not depend on it, of old
// records about to be removed and of the cleanup, come last in this order.
//
// Of the cloud space only the first three are told: its old records and its cleanup are the server's.
func noticeLines(s *memory.Store, cfg config.Config, pl place.Place, host, session string, cloud bool) ([]string, noticeTold) {
	var told noticeTold
	if cfg.RecallMode() == config.RecallOff {
		if cloud {
			return nil, told
		}
		return ownLines(s, cfg, nil, &told), told
	}
	var lines []string
	// 재검토 후보를 한 번 읽어 개수 줄과 「바뀐 것」에서 뺄 기억에 같이 쓴다. 읽지 못하면 개수 줄이 없다.
	all, _ := s.ReviewDueMemories(nil)
	now := s.Now()
	held := map[string]bool{}
	due := 0
	var dueHeld []string
	for _, m := range all {
		wait := m.HeldForReview(now)
		if wait {
			held[m.ID] = true
		}
		if !pl.Sees(m.Scope, m.Project) {
			continue
		}
		due++
		if wait {
			dueHeld = append(dueHeld, m.ID)
		}
	}
	told.splits = splitLines(s, merges(cfg, host))
	told.fewer = func(n int) changesTold { return changesBlock(s, host, session, held, told.splits.first(n)) }
	told.changes = told.fewer(len(told.splits.lines))
	if told.changes.block != "" {
		lines = append(lines, told.changes.block)
	}
	if due > 0 {
		note := ""
		if len(dueHeld) > 0 {
			note = fmt.Sprintf(reviewHeldFormat, len(dueHeld), heldIDs(dueHeld))
		}
		lines = append(lines, fmt.Sprintf(reviewNoticeFormat, due, note))
	}
	if cloud {
		return lines, told
	}
	return ownLines(s, cfg, lines, &told), told
}

// ChangedHead is the first line of the 「바뀐 것」 block, for a reader of the injected text (the metrics).
const ChangedHead = changedHead

// changesBlock makes the 「바뀐 것」 block for the viewer a session start belongs to (its host). It is the one place
// the block is made, so what is shown (changesTold.shown) is counted here and nowhere else. A change of a memory
// of held (held for review) has no line of its own, as that would put its title in; a change of such memories only
// is told by its id (heldChangesLine), as the viewer's place moves past it. The lines of split end the block, and the edit a
// split line is about has no line of its own. The block is made for them even when there is nothing else to tell.
func changesBlock(s *memory.Store, host, session string, held map[string]bool, split splitsTold) changesTold {
	viewer := strings.TrimSpace(host)
	if viewer == "" {
		viewer = "default"
	}
	var splits strings.Builder
	says := map[string]bool{}
	for i, line := range split.lines {
		splits.WriteString(line + "\n")
		for _, edit := range split.says[i] {
			says[edit] = true
		}
	}
	view, err := s.ChangesFor(viewer)
	if err != nil { // 읽지 못하면 알리지도, 표시를 옮기지도 않는다: 다음 세션 시작이 다시 본다
		if splits.Len() == 0 {
			return changesTold{}
		}
		return changesTold{block: changedHead + "\n" + splits.String() + changedTail}
	}
	seen, _ := s.ChangeSeenOf(viewer)
	c := changesTold{viewer: viewer, session: session, seen: seen, head: view.Head, report: view.Report != nil}
	view.Lines = slices.DeleteFunc(view.Lines, func(l memory.ChangeLine) bool {
		return l.Label == memory.ChangeLabelEdit && says[l.ChangeID+"|"+l.Memory]
	})
	var hidden []memory.ChangeLine
	view.Lines = slices.DeleteFunc(view.Lines, func(l memory.ChangeLine) bool {
		if held[l.Memory] {
			hidden = append(hidden, l)
		}
		return held[l.Memory]
	})
	told := map[string]bool{} // 보이는 줄이 이미 말하는 변경
	for _, l := range view.Lines {
		told[l.ChangeID] = true
	}
	var unsaid []string
	for _, g := range memory.GroupChanges(hidden) {
		if !told[g.ChangeID] {
			unsaid = append(unsaid, g.ChangeID)
		}
	}
	if len(view.Lines) == 0 && view.Report == nil && len(unsaid) == 0 && splits.Len() == 0 {
		return c
	}
	groups := memory.GroupChanges(view.Lines) // 변경 하나가 한 줄이다: 기억이 여럿이어도 한 줄로 센다
	var b strings.Builder
	b.WriteString(changedHead + "\n")
	var shownMigration int
	var lines strings.Builder
	for i, g := range groups {
		if i == maxChangeLines {
			break
		}
		lines.WriteString(changeLine(g) + "\n")
		c.shown++
		if g.Lines[0].Migration {
			shownMigration++
		}
	}
	if view.Report != nil {
		b.WriteString(reportLine(*view.Report, shownMigration) + "\n")
	}
	b.WriteString(lines.String())
	if c.rest = len(groups) - c.shown; c.rest > 0 {
		fmt.Fprintf(&b, "- 외 %d건\n", c.rest)
	}
	if len(unsaid) > 0 {
		b.WriteString(heldChangesLine(unsaid) + "\n")
	}
	b.WriteString(splits.String())
	b.WriteString(changedTail)
	c.block = b.String()
	return c
}

// heldChangesLine tells the changes of held memories without their text: how many, and the ids by which a person
// can look at them and revert.
func heldChangesLine(ids []string) string {
	return fmt.Sprintf("- 확인 전까지 넣지 않는 기억의 변경 %d건(본문 생략): %s", len(ids), heldIDs(ids))
}

// heldIDs names the first maxHeldIDs of ids and counts the rest.
func heldIDs(ids []string) string {
	named := strings.Join(ids[:min(len(ids), maxHeldIDs)], "·")
	if rest := len(ids) - maxHeldIDs; rest > 0 {
		named += fmt.Sprintf(" 외 %d건", rest)
	}
	return named
}

// reportLine is the schema 8 migration's report in the first block (명세 13절): how many memories it moved, the
// same-place current values it settled (and how many of them the lines below show), how to read the rest, and the
// way back.
func reportLine(r memory.Schema8Report, shown int) string {
	moved := 0
	for _, n := range r.Before {
		moved += n
	}
	line := fmt.Sprintf("- 2판 이전: 기억 %d개를 새 상태로 옮겼다.", moved)
	if n := len(r.Adjusted); n > 0 {
		line += fmt.Sprintf(" 겹친 현재값 %d건은 가장 최근 쪽만 남겼다(%d건 중 아래에 %d건, 나머지는 orbit-mem ledger로 본다).", n, n, min(shown, n))
	}
	return line + " 열린 세션은 다시 시작한다. 옛 판으로 돌아가려면 세션을 모두 닫고 backups의 before-schema 사본을 memory.db 자리에 복사한 뒤 옛 판을 설치한다(backup restore로는 돌아가지 않는다)."
}

// changeLine is one line of the block: one change, what happened to its first memory, the title and the change id,
// with the other memories it touched counted and a core place it could not keep said.
func changeLine(g memory.ChangeGroup) string {
	first := g.Lines[0]
	line := fmt.Sprintf("- %s 「%s」 — %s", changeWhat(first), clipTitle(first.Title, changeTitleRunes), g.ChangeID)
	counts := map[memory.ChangeLabel]int{}
	dropped := ""
	for _, l := range g.Lines[1:] {
		if l.Label == memory.ChangeLabelPinDropped {
			dropped = pinDropWord(l.Reason)
		} else {
			counts[l.Label]++
		}
	}
	var rest []string
	for _, lab := range []memory.ChangeLabel{memory.ChangeLabelSupersede, memory.ChangeLabelRemove, memory.ChangeLabelEdit, memory.ChangeLabelAdd, memory.ChangeLabelPin, memory.ChangeLabelUnpin} {
		if n := counts[lab]; n > 0 {
			rest = append(rest, fmt.Sprintf("%s %d", changeWhat(memory.ChangeLine{Label: lab}), n))
		}
	}
	if len(rest) > 0 {
		line += " 외 " + strings.Join(rest, "·")
	}
	if dropped != "" {
		line += " · 상시 핵심에서 빠짐(" + dropped + ")"
	}
	return line
}

// changeWhat is what happened to the memory of line l, as the block says it.
func changeWhat(l memory.ChangeLine) string {
	switch l.Label {
	case memory.ChangeLabelSupersede:
		return "대체"
	case memory.ChangeLabelRemove:
		return "치움"
	case memory.ChangeLabelAdd:
		if l.Core {
			return "상시 핵심 추가"
		}
		return "추가"
	case memory.ChangeLabelPin:
		return "상시 핵심에 올림"
	case memory.ChangeLabelUnpin:
		return "상시 핵심에서 내림"
	case memory.ChangeLabelPinDropped:
		return "상시 핵심에서 빠짐(" + pinDropWord(l.Reason) + ")"
	}
	return "고침"
}

// pinDropWord is why a core place was lost, in a person's words.
func pinDropWord(reason string) string {
	switch reason {
	case memory.PinReasonCoreFull:
		return "한도 초과"
	case memory.PinReasonNotPinnable:
		return "올릴 수 없는 기억"
	case memory.PinReasonWeb:
		return "웹에서 되살린 기억으로 대체"
	}
	return "까닭 미상"
}

// metaSplitTold is the setting (memory.Store.StateMeta) with the ids of the open marks of split texts that this computer's
// sessions were told.
const metaSplitTold = "split.told"

// splitsTold is what the lines of split memories keep once the bundle is settled.
type splitsTold struct {
	open  map[string]bool // 읽었을 때 열린 표시. nil이면 하나도 읽지 못했다
	part  bool            // 읽지 못한 표시가 있다: 알린 것이 닫혔는지 알 수 없다
	lines []string
	ids   [][]string // lines[i]가 말한 표시
	says  [][]string // lines[i]가 이름 붙인 "<change id>|<memory id>"
}

// first is t with its first n lines only.
func (t splitsTold) first(n int) splitsTold {
	t.lines, t.ids, t.says = t.lines[:n], t.ids[:n], t.says[:n]
	return t
}

// merges says whether the learning cleanup, which puts a split memory's two texts together, runs on this computer. Only
// Claude Code ("claude") starts it.
func merges(cfg config.Config, host string) bool { return cfg.AutoLearn && host == "claude" }

// splitLines are a line a memory for the split texts this computer has not been told of, maxChangeLines at most and the
// rest counted: they are read from the open marks, not from the ledger, where they are mostly the changes of the very
// session that was told last. A memory held for review is not named, and stays untold. They are in Korean whatever the
// setting is, as the recall text is.
func splitLines(s *memory.Store, merging bool) splitsTold {
	news, err := s.SplitNews()
	if err != nil && len(news) == 0 {
		return splitsTold{}
	}
	told := splitsTold{open: map[string]bool{}, part: err != nil} // 읽지 못한 표시는 건너뛰고 나머지를 알린다
	seen := toldSplits(s)
	var order []string
	byMemory := map[string][]memory.SplitNews{}
	for _, n := range news {
		told.open[n.ID] = true
		if n.Held || seen[n.ID] {
			continue
		}
		if byMemory[n.Memory] == nil {
			order = append(order, n.Memory)
		}
		byMemory[n.Memory] = append(byMemory[n.Memory], n)
	}
	for i, id := range order {
		if i == maxChangeLines {
			told.lines, told.ids = append(told.lines, i18n.TIn(i18n.KO, "memory.split.more", len(order)-i)), append(told.ids, nil)
			told.says = append(told.says, nil)
			break
		}
		marks := byMemory[id]
		first := marks[0]
		at := splitTime(s.Now(), first.At)
		follow := i18n.TIn(i18n.KO, "memory.split.follow_later", at)
		if !first.Later {
			follow = i18n.TIn(i18n.KO, "memory.split.follow_now", at)
		}
		trust := memory.TrustNoteIn(i18n.KO, memory.Memory{Trust: first.Trust})
		if trust != "" {
			trust = "(" + trust + ")"
		}
		then := i18n.TIn(i18n.KO, "memory.split.both")
		if merging && !slices.ContainsFunc(marks, func(n memory.SplitNews) bool { return !n.Merges }) {
			then = i18n.TIn(i18n.KO, "memory.split.merge")
		}
		line := "- " + i18n.TIn(i18n.KO, "memory.split.notice", clipTitle(first.Title, changeTitleRunes), trust, follow, then)
		if first.Change != "" {
			line += " — " + first.Change
		}
		var ids, says []string
		for _, n := range marks {
			ids, says = append(ids, n.ID), append(says, n.Change+"|"+n.Memory)
		}
		told.lines, told.ids, told.says = append(told.lines, line), append(told.ids, ids), append(told.says, says)
	}
	return told
}

// splitTime is the time of day of at, with the day when it is not today's.
func splitTime(now time.Time, at int64) string {
	t := time.UnixMilli(at).In(now.Location())
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format(i18n.TIn(i18n.KO, "memory.split.day_layout"))
}

func toldSplits(s *memory.Store) map[string]bool {
	var ids []string
	_ = json.Unmarshal([]byte(s.StateMeta(metaSplitTold)), &ids)
	return idSet(ids)
}

// keep adds the marks of the lines the text holds to those told and drops the closed ones. A write that fails is dropped:
// the line comes once more, never the other way round.
func (t splitsTold) keep(s *memory.Store, text string) {
	if t.open == nil {
		return
	}
	had := toldSplits(s)
	now := map[string]bool{}
	for id := range had {
		if t.open[id] || t.part {
			now[id] = true
		}
	}
	for i, line := range t.lines {
		if strings.Contains(text, line) {
			for _, id := range t.ids[i] {
				now[id] = true
			}
		}
	}
	if maps.Equal(had, now) {
		return
	}
	b, _ := json.Marshal(slices.AppendSeq([]string{}, maps.Keys(now)))
	_ = s.SetStateMeta(metaSplitTold, string(b))
}

// ownLines puts the lines that do not depend on the recall setting after the notice lines.
func ownLines(s *memory.Store, cfg config.Config, lines []string, told *noticeTold) []string {
	return learnLines(s, cfg, retentionLines(s, cfg, lines, told), told)
}

// learnLines puts the learning cleanup's lines (learn.go) after the notice lines, so a bundle too long for all of
// them drops them first, and keeps what they need to be marked in told. They do not depend on the recall setting.
func learnLines(s *memory.Store, cfg config.Config, lines []string, told *noticeTold) []string {
	more, learn := learnNoticeLines(s, cfg.AutoLearn)
	told.learn = learn
	return append(lines, more...)
}

// keep records what the bundle's text told: the viewer's place in the ledger when the block is in the text (or
// there was nothing to tell), and the retention and cleanup lines.
func (t noticeTold) keep(s *memory.Store, text string) {
	t.splits.keep(s, text)
	t.retention.keep(s, text)
	t.learn.keep(s, text)
	c := t.changes
	if c.viewer == "" || (c.block != "" && !strings.Contains(text, c.block)) {
		return
	}
	_ = s.SetChangeSeen(c.viewer, memory.ChangeSeen{Row: c.head, Session: c.session, Report: c.seen.Report || c.report})
}

// shownIn is how many change lines the text shows (0 when the block did not make it into the bundle).
func (c changesTold) shownIn(text string) int {
	if c.block == "" || !strings.Contains(text, c.block) {
		return 0
	}
	return c.shown
}
