package inject

import (
	"fmt"
	"maps"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Lengths of the tool recall. A memory line is its "- " title
// line with a short body line under it (the title first; memory_get has the body, 1-6 b6r). The call limits
// count the memory lines; the session sum counts the whole text the hooks gave (head, memory lines and
// pointer line, 1-6 b6r 2차), and MaxToolRunes bounds the whole text of one call.
const (
	// MaxToolRunes bounds the whole text a tool hook adds (L-4).
	MaxToolRunes = 2500
	// MaxToolMemories and MaxToolCallRunes bound the memory lines of one call.
	MaxToolMemories  = 2
	MaxToolCallRunes = 800
	// MaxToolMemoryRunes bounds one memory line; the body is cut to fit. It is short so the session sum holds
	// more memories (1-6 b6r): the line says what the memory is, memory_get gives the rest.
	MaxToolMemoryRunes = 160
	// MaxToolSessionRunes bounds the whole text one session key gets from tool calls (설계 5.2절 「세션 합계
	// 2,000자에서 멈춘다」): every call's head, memory lines and pointer line.
	MaxToolSessionRunes = 2000
	// maxToolNameRunes is how much of the tool name the head line shows: the head is paid from the session
	// sum on every call that says something.
	maxToolNameRunes = 60
	// minToolBodyRunes is the least body worth a line.
	minToolBodyRunes = 20
	// maxToolPointers, maxToolPointerRunes and toolPointerTitleRunes bound the pointer line: the memories a
	// call could not bring, by title and id, so the model can memory_get them (1-6 b6r).
	maxToolPointers       = 5
	maxToolPointerRunes   = 400
	toolPointerTitleRunes = 40
)

// toolPointerHead starts the pointer line.
const toolPointerHead = "- 이 도구에 걸린 기억 더 — "

// markToolMore marks, per session key, the tool memories the pointer line has named: the session is told
// about the same memories once. They stay candidates: a later call within the
// limits can still bring them as lines. The ones only counted ("외 N개") are not marked, so a later call
// can name them. ResetSession drops these marks with the others.
const markToolMore = "tool.more"

// markToolCall marks, per session key, every call that said something, with what it cost: the mark is
// "<runes>:<first id it marked, b for brought or p for pointed>", unique per call because a memory is
// brought once and pointed once a session. The session sum is the sum of these.
const markToolCall = "tool.call"

// ToolInjection is what a tool call brings right before it runs:
// the live current values in scope whose tool triggers name the tool or a prefix of it, each once per
// session key (RecordShown). Exact names come first, then confirmed, this product, newest. One call
// brings at most MaxToolMemories memory lines within MaxToolCallRunes; the ones it could not bring and
// the session has not been told about are pointed at by title and id on one line, maxToolPointers at
// most and the rest counted. The whole text (head, lines, pointer line) of the session key's calls stops at
// MaxToolSessionRunes: a line that does not fit stops the lines (no shorter one is taken out of order),
// and the pointer line names what still fits. Memories it could not bring or name stay candidates for a
// later call. MemoryIDs are the memories brought, then the ones named. With nothing to bring and nothing
// new to name within the session sum it adds nothing.
//
// input is the text of the call's input (host.ToolInputText; "" when the host gives none). A trigger with an input
// condition, Bash(git commit), matches only when its words are in input, whatever the settings; with no input it
// matches by the tool's name (memory.Memory.TriggeredByInput, 명세 T-2·T-4). With toolInputGate on (the default) and an input,
// a memory that is not a rule of the user's words (a lesson, fact or decision, or an inferred rule) comes only when its recall
// matched share of input (memory.ToolInputMatch.Shares) is at least toolInputMinScore (명세 T-1); rules of the user's words come by
// the tool's name. The input is read for this judgment only: it is not in the text, the marks or the result.
func ToolInjection(s *memory.Store, cfg config.Config, f place.Folder, host, session, tool, input string) Injection {
	return ToolInjectionWith(s, cfg, f, host, session, tool, input, nil)
}

// ToolInjectionWith is ToolInjection of this computer's memories and the cloud's as one list, within the same limits.
// cloud nil is none.
func ToolInjectionWith(s *memory.Store, cfg config.Config, f place.Folder, host, session, tool, input string, cloud *Cloud) Injection {
	var inj Injection
	var b strings.Builder
	if cfg.RecallMode() == config.RecallOff || strings.TrimSpace(tool) == "" {
		return inj.done(&b)
	}
	pl := place.In(f, cfg.Products)
	stores := []*memory.Store{s}
	if cloud != nil {
		stores, pl = append(stores, cloud.Store), pl.With(place.In(cloud.Folder, cfg.Products))
		inj.cloud = map[string]bool{}
	}
	// 대부분의 호출은 걸린 기억이 없다: 주제 머리와 세션 표시를 읽기 전에 끝낸다. 읽기만이라 건너뛰어도 남는 것이 같다.
	type trigger struct {
		m     memory.Memory
		exact bool
		in    int // stores의 자리
	}
	var triggered []trigger
	var active []memory.Memory
	now := s.Now()
	for i, st := range stores {
		ms, err := st.Triggered()
		if err != nil {
			continue
		}
		active = append(active, ms...)
		for _, m := range ms {
			if i > 0 {
				inj.cloud[m.ID] = true
			}
			if len(m.Tools) == 0 || !inScope(m, pl) || m.Kind == memory.KindJournal || m.HeldForReview(now) {
				continue
			}
			if exact, ok := m.TriggeredByInput(tool, input); ok {
				triggered = append(triggered, trigger{m, exact, i})
			}
		}
	}
	if len(triggered) == 0 {
		return inj.done(&b)
	}
	vws := make([]memory.Viewer, len(stores))
	given, told, asked := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, st := range stores {
		vws[i], _ = st.Viewer()
		maps.Copy(given, st.SessionMarks(host, session, memory.MarkTool))
		maps.Copy(told, st.SessionMarks(host, session, markToolMore))
		// 요청 회상·위임 회상이 본문 앞부분까지 넣은 기억은 다시 넣지 않는다(명세 목표 8, AC-33). 제목만 보인 기억은 여기서 본문을 준다.
		maps.Copy(asked, st.SessionMarks(host, session, memory.MarkBody))
	}
	seats := map[string]bool{} // 로컬의 주제 자리: 클라우드의 같은 자리는 싣지 않는다
	type hit struct {
		m     memory.Memory
		exact bool
		due   bool
	}
	var hits []hit
	// 도구 입력 문(명세 T-1)은 스위치가 켜지고 호스트가 입력을 준 호출에만 연다(T-4). 점수는 이미 읽은 기억과 입력으로만
	// 매기고, 문을 지날 기억이 있을 때 한 번만 센다.
	hasInput := strings.TrimSpace(input) != ""
	gate := cfg.ToolInputGate && hasInput
	// 문과 순서가 같은 것을 본다: 기억의 글은 한 호출에 한 번만 토큰으로 나눈다.
	match := sync.OnceValue(func() memory.ToolInputMatch {
		named := active
		for _, st := range stores { // 이어받은 별칭을 못 읽어도 기억 자신의 글로는 잰다
			if with, err := st.WithInheritedAliases(named, input); err == nil {
				named = with
			}
		}
		return memory.MatchToolInput(named, input)
	})
	inputShares := sync.OnceValue(func() map[string]float64 { return match().Shares() })
	for _, t := range triggered {
		m, exact, vis := t.m, t.exact, vws[t.in].Of(t.m)
		if !vis.Current() {
			continue
		}
		if m.Topic != "" {
			if t.in > 0 && seats[m.TopicSeat()] {
				continue
			}
			seats[m.TopicSeat()] = seats[m.TopicSeat()] || t.in == 0
		}
		if given[m.ID] || asked[m.ID] {
			continue
		}
		if gate && !userRule(m) {
			// 막힌 기억은 넣은 것도 가리킨 것도 아니다: 표시를 남기지 않아 관련 있는 입력의 호출에서 다시 후보가 된다.
			if inputShares()[m.ID] < cfg.ToolInputMinScore {
				continue
			}
		}
		hits = append(hits, hit{m, exact, vis.ReviewDue})
	}
	if len(hits) == 0 {
		return inj.done(&b)
	}
	// 순서는 이름이 정확히 맞은 것이 먼저이고, 그 안에서 순위 규칙(rankPolicy.beforeTool: 요청 회상과 같되 사용자 말 규칙은 점수 단계에서
	// 밀리지 않는다, 명세 T-2), 그다음 최근 고침, id다.
	// 순위의 점수는 도구 입력과의 점수(memory.ToolInputMatch.Scores, 입력 문이 보는 맞은 몫과 달리 길이를 본다)다. 입력이 없거나
	// rankByScore를 끄면 점수는 0이다. 켠 쪽은 사용자 말 출처에 더하는 rankScoreMargin이 칸 폭 이상이면(기본값) 그 기억이 한 칸
	// 위라 먼저이고, 끈 쪽은 늘 사용자 말 출처가 먼저다.
	policy := rankPolicyOf(cfg)
	var rankScores map[string]float64
	if policy.byScore && hasInput && len(hits) > 1 { // 하나면 가를 것이 없다: 점수를 세지 않는다
		rankScores = match().Scores()
	}
	key := func(h hit) rankKey {
		return rankKey{score: rankScores[h.m.ID], userWords: userWordsOf(h.m), reviewDue: h.due, rule: userRule(h.m),
			local: pl.Local(h.m.Scope, h.m.Project, nil)}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, c := hits[i], hits[j]
		if a.exact != c.exact {
			return a.exact
		}
		ka, kc := key(a), key(c)
		if first, decided := policy.beforeTool(ka, kc); decided {
			return first
		}
		// 점수를 끄면 policy가 점수를 가리지 않는다: 점수, 이 장소 순은 꼬리가 한다(켠 때는 위에서 이미 가렸다).
		if sa, sc := math.Round(ka.score*1e9), math.Round(kc.score*1e9); sa != sc {
			return sa > sc
		}
		if ka.local != kc.local {
			return ka.local
		}
		if a.m.UpdatedAt != c.m.UpdatedAt {
			return a.m.UpdatedAt > c.m.UpdatedAt
		}
		return a.m.ID < c.m.ID
	})
	head := toolHead(tool)
	// room is what the session sum leaves for this call's whole text (TrimSpace drops the last newline).
	room := MaxToolSessionRunes - toolSessionUsed(stores, host, session, active, given) + 1
	used := runes(head)
	if used >= room {
		return inj.done(&b)
	}
	callUsed, brought := 0, 0
	var entries strings.Builder
	// 어긋남은 줄로 실릴 수 있는 앞쪽 기억만 한 번에 읽는다(호출마다 기억 수만큼 읽지 않는다).
	var maybe []string
	for _, h := range hits[:min(len(hits), MaxToolMemories)] {
		maybe = append(maybe, h.m.ID)
	}
	conflicts := conflictsIn(stores, maybe, pl)
	marks := marksOf(stores...)
	for _, h := range hits {
		if brought == MaxToolMemories {
			break
		}
		line := toolLine(h.m, conflicts.note(h.m.ID)+marks.note(h.m.ID), h.due)
		n := runes(line)
		// 세션 합계에서 멈춘다(설계 5.2절): 순서를 건너뛰어 더 짧은 기억을 넣지 않는다.
		if callUsed+n > MaxToolCallRunes || used+n > room {
			break
		}
		entries.WriteString(line)
		callUsed += n
		used += n
		brought++
		inj.MemoryIDs = append(inj.MemoryIDs, h.m.ID)
		inj.mark(memory.MarkTool, h.m.ID)
	}
	var rest []memory.Memory
	for _, h := range hits[brought:] { // 넣은 것은 hits 앞에서부터다
		if !told[h.m.ID] {
			rest = append(rest, h.m)
		}
	}
	pointer, pointed := "", []string(nil)
	if len(rest) > 0 {
		// 가리키기 줄도 세션 합계 안에서만: 남은 자리(줄바꿈 하나 빼고)가 줄 상한보다 작으면 그만큼만 쓴다.
		pointer, pointed = toolPointerLine(rest, min(maxToolPointerRunes, room-used-1), marks)
	}
	if brought == 0 && len(pointed) == 0 {
		inj.marks = nil
		return inj.done(&b)
	}
	b.WriteString(head)
	b.WriteString(entries.String())
	if len(pointed) > 0 {
		b.WriteString(pointer + "\n")
		inj.MemoryIDs = append(inj.MemoryIDs, pointed...)
		inj.TitleIDs = append(inj.TitleIDs, pointed...)
		inj.mark(markToolMore, pointed...)
	}
	inj = inj.done(&b)
	first := "b" + inj.MemoryIDs[0]
	if brought == 0 {
		first = "p" + inj.MemoryIDs[0]
	}
	inj.mark(markToolCall, fmt.Sprintf("%d:%s", inj.Chars, first))
	return inj
}

// userRule says whether m comes by the tool's name alone under the tool input gate (명세 T-1·T-2): a rule of the
// user's own words is a standing instruction for the tool, the rest (an AI's inferred rule too) are recalled only
// when they bear on the input.
func userRule(m memory.Memory) bool {
	return m.Kind == memory.KindRule && m.State == memory.StateCurrent && userWordsOf(m)
}

// toolHead is the head line of a tool recall, the tool name cut to maxToolNameRunes.
func toolHead(tool string) string {
	return fmt.Sprintf("["+Label+" 기억 · %s 호출 직전] 걸린 기억을 확인하고 따른다. 본문은 memory_get\n", memory.ClipRunes(tool, maxToolNameRunes))
}

// toolPointerLine points at the memories a call could not bring: title (cut to toolPointerTitleRunes) and
// id, maxToolPointers at most within limit runes, then how many more. It gives the ids it named; with none
// named the line is "" (a count alone tells nothing the model can get).
func toolPointerLine(rest []memory.Memory, limit int, marks recallMarks) (string, []string) {
	line := toolPointerHead
	var ids []string
	for i, m := range rest {
		entry := fmt.Sprintf("%s(%s%s)", clipTitle(m.Title, toolPointerTitleRunes), m.ID, marks.tail(m.ID))
		if i > 0 {
			entry = " · " + entry
		}
		more := ""
		if left := len(rest) - i - 1; left > 0 {
			more = fmt.Sprintf(" 외 %d개 — memory_find", left)
		}
		// 이 항목과(남는 것이 있으면) 「외 N개」 꼬리까지 한도 안에 들 때만 넣는다.
		if i == maxToolPointers || runes(line)+runes(entry)+runes(more) > limit {
			break
		}
		line += entry
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 {
		return "", nil
	}
	if left := len(rest) - len(ids); left > 0 {
		line += fmt.Sprintf(" 외 %d개 — memory_find", left)
	}
	return line, ids
}

// toolLine is how a tool call shows one memory: its title line and, under it, as much of the body as
// fits in MaxToolMemoryRunes, then conflict, the note line of a memory with an open conflict ("" for one
// without). The note is outside the 160 runes: it says whether the memory can be relied on, and the call's own
// limits (MaxToolCallRunes, the session sum) still bound it. The session sum redraws the memories it was given
// with it and without the note, which is not known then. due puts the review mark (L-2) in the state word; inside
// the 160 runes it takes room from the body, so the line is no longer.
func toolLine(m memory.Memory, conflict string, due bool) string {
	tail := fmt.Sprintf(" (%s · %s %s)\n", m.ID, kindName(m.Kind), toolState(m, due))
	title := m.Title
	if room := MaxToolMemoryRunes - runes(tail) - 2; runes(title) > room {
		title = memory.ClipRunes(title, room-1) // ClipRunes adds "…"
	}
	line := "- " + title + tail
	if text := strings.Join(strings.Fields(m.Body), " "); text != "" {
		// "  " + body + "\n", where a cut body ends in "…".
		if room := MaxToolMemoryRunes - runes(line) - 4; runes(text) <= room+1 {
			line += "  " + text + "\n"
		} else if room > minToolBodyRunes {
			line += "  " + memory.ClipRunes(text, room) + "\n"
		}
	}
	return line + conflict
}

// toolState is the state word of a tool memory line, with the untrusted note (D7) when the memory's
// sources are all untrusted.
func toolState(m memory.Memory, due bool) string {
	s := sourceWord(m)
	if due {
		s += " · " + reviewMark
	}
	if note := memory.TrustNoteIn(i18n.KO, m); note != "" {
		s += " · " + note
	}
	return s
}

// toolSessionUsed is how much of MaxToolSessionRunes the session key has used: the runes of every call
// that said something (markToolCall). A session marked by an older binary has memory marks with no call
// marks: then the memories it was given, drawn as they are now, are the floor (a memory that is gone or
// hidden counts as a full line). The call marks are in the first store.
func toolSessionUsed(stores []*memory.Store, host, session string, active []memory.Memory, given map[string]bool) int {
	calls := 0
	for key := range stores[0].SessionMarks(host, session, markToolCall) {
		n, _, _ := strings.Cut(key, ":")
		if v, err := strconv.Atoi(n); err == nil && v > 0 {
			calls += v
		} else {
			calls += MaxToolRunes // 알 수 없는 표시는 한 호출 최대로 센다
		}
	}
	if len(given) == 0 {
		return calls
	}
	byID := make(map[string]memory.Memory, len(active))
	for _, m := range active {
		byID[m.ID] = m
	}
	lines := 0
	for id := range given {
		m, ok := byID[id]
		if !ok {
			var got memory.Memory
			var err error
			for _, s := range stores {
				if got, err = s.Get(id); err == nil {
					break
				}
			}
			if err != nil || got.State == memory.StateRemoved {
				lines += MaxToolMemoryRunes
				continue
			}
			m = got
		}
		lines += runes(toolLine(m, "", false))
	}
	return max(calls, lines)
}
