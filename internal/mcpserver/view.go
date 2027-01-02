package mcpserver

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// view.go is the one place that shapes what memory_find and memory_get show: an index
// of the hits and a size-capped view of a memory. The MCP server and `orbit-mem host
// call` both reach it through the handlers, so they give the same result. The shape is
// a matter of this surface, not of the memory domain, so it lives here and not in
// internal/memory.
//
// Every limit is on the JSON the SDK sends (its TextContent text is the structured
// content as encoding/json writes it, so `<` costs 6 runes and `"` costs 2), not on the
// raw text.

const (
	// memory_find
	findDefaultLimit = 8
	findMaxLimit     = 30
	// findItemBudget is the serialized size of one hit that keeps the default 8 hits
	// within 2,000 runes: (2,000 - `{"items":[]}` 12 - 7 commas) / 8.
	findItemBudget   = 247
	findTitleRunes   = 100
	findAppliesRunes = 60
	findSummaryRunes = 200

	// memory_get
	getBodyRunes = 2000
	// getBodyMin is the room the body keeps before other fields are cut; getTitleFloor is the
	// shortest the title is cut to.
	getBodyMin    = 1000
	getTitleFloor = 100
	// getItemBudget is the serialized size of one view that keeps a one-memory result
	// within 2,500 runes: 2,500 - `{"items":[` 10 - `]}` 2.
	getItemBudget   = 2488
	getStaleRunes   = 100
	getSources      = 2
	getRefRunes     = 60
	getExcerptRunes = 80
	getLinks        = 5
	getLinkTitle    = 40

	// bodyMore is what a body cut short ends with.
	bodyMore = "… (전문은 full: true)"
)

// Detail values of memory_find.
const (
	DetailIndex   = "index"
	DetailSummary = "summary"
)

// jsonLen is the length in runes of what encoding/json writes for v.
func jsonLen(v any) int {
	b, _ := json.Marshal(v)
	return utf8.RuneCount(b)
}

// oneLine joins the lines of s into one.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to at most n runes, the last one being "…" when something was cut.
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// fitClip is the longest clip(s, n), n in [1, max], that ok accepts; ok must be monotone
// (a longer clip is never smaller). When even one rune does not fit it gives "…" and false.
func fitClip(s string, max int, ok func(string) bool) (string, bool) {
	if utf8.RuneCountInString(s) < max {
		max = utf8.RuneCountInString(s)
	}
	lo, hi, best := 1, max, ""
	for lo <= hi {
		mid := (lo + hi) / 2
		if c := clip(s, mid); ok(c) {
			best, lo = c, mid+1
		} else {
			hi = mid - 1
		}
	}
	if best == "" {
		return "…", false
	}
	return best, true
}

// FindItem is one hit of memory_find. By default it is an index line: enough to pick
// what to read with memory_get. detail "summary" adds the excerpt, tags and pin.
type FindItem struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	AppliesTo string   `json:"appliesTo"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Pinned    bool     `json:"pinned,omitempty"`
	Trust     string   `json:"trust,omitempty"` // 믿을 수 없는 기억(untrusted·system)만
	// Source is "host_memory" for a line of the read bridge (a Claude auto memory file, id h-…, bridge.go), empty for
	// orbit-mem's own memories.
	Source string `json:"source,omitempty"`
	// Note marks a line that is not a current value ("폐기됨"·"만료됨"·"옛 버전"), or a current one due for review
	// (reviewNote). A current line otherwise has none.
	Note string `json:"note,omitempty"`
	// Conflict is the newer value that disagrees with this current memory (conflictNote), or "".
	Conflict string `json:"conflict,omitempty"`
	// Locked says why the caller, an app, may not change this memory (memory.Store.GuardOf). A computer never gets it.
	Locked string `json:"locked,omitempty"`
	// Unsent marks a memory with a write of this computer that is not at the server yet: no other computer has it.
	Unsent bool `json:"unsent,omitempty"`
	// Split says that another text of this memory lost to the one here, "" for none. memory_get gives both.
	Split string `json:"split,omitempty"`
}

// findDetail checks the detail argument of memory_find.
func findDetail(d string) (string, error) {
	switch d {
	case "", DetailIndex:
		return DetailIndex, nil
	case DetailSummary:
		return DetailSummary, nil
	}
	return "", fmt.Errorf("detail은 index·summary입니다")
}

// findLimit is the number of hits asked for: 8 by default, 30 at most.
func findLimit(n int) int {
	switch {
	case n <= 0:
		return findDefaultLimit
	case n > findMaxLimit:
		return findMaxLimit
	}
	return n
}

// findItem shapes one hit with note (what whyNote gives, "" for a current value). The index line is
// held to findItemBudget serialized runes, whatever the characters are, the note included: the title is cut
// first, then the applies-to.
func findItem(m memory.Memory, detail, note string) FindItem {
	return findItemWith(m, detail, note, "")
}

// findItemWith is findItem with conflict, the note of a memory with an open conflict (conflictNote, "" for none),
// held to the same budget.
func findItemWith(m memory.Memory, detail, note, conflict string) FindItem {
	return findItemLocked(m, detail, note, conflict, "", false)
}

// findItemLocked is findItemWith with locked, why the caller may not change m ("" when it may), and FindItem.Unsent, held to the
// same budget.
func findItemLocked(m memory.Memory, detail, note, conflict, locked string, unsent bool) FindItem {
	return findItemSplit(m, detail, note, conflict, locked, unsent, "")
}

// findItemSplit is findItemLocked with FindItem.Split, held to the same budget.
func findItemSplit(m memory.Memory, detail, note, conflict, locked string, unsent bool, split string) FindItem {
	it := FindItem{ID: m.ID, Kind: m.Kind, State: m.State, Note: note, Conflict: conflict, Locked: locked, Unsent: unsent, Split: split,
		AppliesTo: clip(oneLine(m.AppliesTo), findAppliesRunes), Title: clip(oneLine(m.Title), findTitleRunes), Trust: untrustedOf(m)}
	if detail == DetailSummary {
		it.Summary = clip(oneLine(m.Body), findSummaryRunes)
		it.Tags = m.Tags
		it.Pinned = m.Pinned
		return it
	}
	if jsonLen(it) <= findItemBudget {
		return it
	}
	// 어긋남 칸이 먼저 줄어든다(제목은 기억을 가리키는 것이라 나중이다). 칸의 앞 conflictFloor룬은 남긴다.
	if conflict != "" {
		c, ok := fitClip(conflict, utf8Count(conflict), func(c string) bool { it.Conflict = c; return jsonLen(it) <= findItemBudget })
		if ok && utf8Count(c) >= conflictFloor {
			it.Conflict = c
			return it
		}
		it.Conflict = clip(conflict, conflictFloor)
	}
	title := it.Title
	fits, ok := fitClip(title, findTitleRunes, func(c string) bool { it.Title = c; return jsonLen(it) <= findItemBudget })
	it.Title = fits
	if ok {
		return it
	}
	// 제목이 한 글자도 못 들면 어긋남 칸을 바닥 아래로 더 줄인다. 그래도 안 들면 칸을 뺀다(색인 줄의 크기가 앞선다).
	if it.Conflict != "" {
		c, ok := fitClip(conflict, utf8Count(conflict), func(c string) bool { it.Conflict = c; return jsonLen(it) <= findItemBudget })
		if ok {
			it.Conflict = c
			return it
		}
		it.Conflict = ""
	}
	applies := it.AppliesTo
	it.AppliesTo, _ = fitClip(applies, findAppliesRunes, func(c string) bool { it.AppliesTo = c; return jsonLen(it) <= findItemBudget })
	return it
}

// whyNote is the short mark of a memory that is not a current value; "" for a current one. A removed memory
// reads as discarded, like a superseded one.
func whyNote(w memory.Why) string {
	switch w {
	case memory.WhyStale, memory.WhyRemoved:
		return "폐기됨"
	case memory.WhyExpired:
		return "만료됨"
	case memory.WhyOlder:
		return "옛 버전"
	}
	return ""
}

const (
	// conflictTitleRunes is how much of the newer value's title a conflict note shows.
	conflictTitleRunes = 40
	// conflictFloor is the least of a conflict note a size cut leaves: the words and the start of the title.
	conflictFloor = 40
)

// conflictNote is what memory_find and memory_get say beside a current memory that has open conflicts (명세
// C-5): the newer value that disagrees with it, by title and id, and how many more there are. sides are the
// newer values already judged shown (memory.Viewer.ShownSides). "" when there are none.
func conflictNote(sides []memory.Memory) string {
	if len(sides) == 0 {
		return ""
	}
	note := fmt.Sprintf("어긋나는 새 사실: 「%s」(%s)", clip(oneLine(sides[0].Title), conflictTitleRunes), sides[0].ID)
	if n := len(sides) - 1; n > 0 {
		note += fmt.Sprintf(" 외 %d건", n)
	}
	return note
}

// peerNote is whyNote with the successor, for the other end of a link: "폐기됨, 후계 m-…".
func peerNote(w memory.Why, successor string) string {
	n := whyNote(w)
	if n != "" && successor != "" {
		n += ", 후계 " + successor
	}
	return n
}

// noticeOf is the warning head memory_get puts before a memory that is not a current value: the state, the
// reason and the successor ("" for a current one). successor is the live replacement, or for an older value
// the newer value of its topic.
func noticeOf(m memory.Memory, w memory.Why, successor string) string {
	n := whyNote(w)
	if n == "" {
		return ""
	}
	if r := clip(oneLine(m.StaleReason), getStaleRunes); r != "" && (w == memory.WhyStale || w == memory.WhyRemoved) {
		n += " (사유: " + r + ")"
	}
	if successor != "" {
		n += ", 후계 " + successor
	}
	return n + ": 지금 값으로 쓰지 마세요"
}

// SourceView is a source as memory_get shows it.
type SourceView struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
}

// MemoryView is a memory as memory_get shows it. By default it is held to about 2,500
// serialized runes (a body of 2,000 runes at most); full: true gives the whole body, every
// source and every link.
type MemoryView struct {
	// Notice is the warning head of a memory that is not a current value: its state, the reason and the
	// successor. It is the first field so it comes before the body. A current memory has none.
	Notice string `json:"notice,omitempty"`
	// Conflict is the newer value that disagrees with this current memory (conflictNote), or "".
	Conflict string `json:"conflict,omitempty"`
	// Review is reviewNote for a current memory due for review (90 days past its last confirmation), or "".
	Review       string       `json:"review,omitempty"`
	ID           string       `json:"id"`
	Space        string       `json:"space,omitempty"` // SpaceCloud, 이 기기의 기억이면 비운다
	Kind         string       `json:"kind"`
	State        string       `json:"state"`
	AppliesTo    string       `json:"appliesTo"`
	Title        string       `json:"title"`
	Topic        string       `json:"topic,omitempty"`
	Body         string       `json:"body"`
	Tags         []string     `json:"tags"`
	Version      int          `json:"version"`
	UpdatedAt    int64        `json:"updatedAt"`
	Pinned       bool         `json:"pinned,omitempty"`
	Retention    string       `json:"retention,omitempty"`
	ReviewAt     int64        `json:"reviewAt,omitempty"`
	ExpiresAt    int64        `json:"expiresAt,omitempty"`
	Tools        []string     `json:"tools,omitempty"`
	SupersededBy string       `json:"supersededBy,omitempty"`
	StaleReason  string       `json:"staleReason,omitempty"`
	Sources      []SourceView `json:"sources,omitempty"`
	SourcesMore  int          `json:"sourcesMore,omitempty"` // 보이지 않은 출처 수
	// Links are lines "〈상대 제목〉 — 〈상대 id〉" (full: with " · 〈note〉"). By default at most
	// 5 lines, then "외 N개".
	Links []string `json:"links,omitempty"`
	Trust string   `json:"trust,omitempty"` // 믿을 수 없는 기억(untrusted·system)만
	// Locked says why the caller, an app, may not change this memory (memory.Store.GuardOf). A computer never gets it.
	Locked string `json:"locked,omitempty"`
	// Unsent is FindItem.Unsent.
	Unsent bool `json:"unsent,omitempty"`
	// Split is the texts that lost to the one shown, nil when there is none.
	Split *SplitView `json:"split,omitempty"`
}

// SplitView is a memory two sides changed without seeing each other, as memory_get shows it: the text shown in Body and
// the ones that lost to it, three at most.
type SplitView struct {
	Current TextView   `json:"current"`
	Others  []TextView `json:"others"`
}

// TextView is one text of a split memory: when it was written (Unix ms), over which connection, and whether the user's
// words stand behind it. Title and Body are empty for the current one, which the view itself holds.
type TextView struct {
	Title     string `json:"title,omitempty"`
	Body      string `json:"body,omitempty"`
	At        int64  `json:"at"`
	From      string `json:"from,omitempty"`
	UserWords bool   `json:"userWords,omitempty"`
	// Trust and Note are given only for a text that is not to be believed (memory.OtherText.Trust is untrusted or system) or
	// whose trust the history does not say ("unknown"), as the other views carry trust (untrustedOf).
	Trust string `json:"trust,omitempty"`
	Note  string `json:"note,omitempty"`
}

// trustUnknown is TextView.Trust of a text whose sources the history does not have.
const trustUnknown = "unknown"

// splitView shapes the open marks of m, newest first, for device, this computer's id at the server. names are those of the
// other connections, by id.
func splitView(m memory.Memory, marks []memory.Split, device string, names map[string]string) *SplitView {
	text := func(t memory.OtherText) TextView {
		out := TextView{At: t.At, From: connectionWords(t.Connection, device, names), UserWords: t.UserWords}
		switch {
		case t.Trust == "": // 모르는 것은 믿는 것으로 보이지 않게 한다
			out.Trust, out.Note = trustUnknown, i18n.T("memory.split.trust_unknown")
		case memory.Untrusted(t.Trust):
			out.Trust, out.Note = t.Trust, i18n.T("memory.trust.note")
		}
		return out
	}
	out := &SplitView{Current: text(marks[0].Now)}
	for _, mark := range marks {
		one := text(mark.Lost)
		if mark.Lost.Title != m.Title {
			one.Title = mark.Lost.Title
		}
		one.Body = mark.Lost.Body
		out.Others = append(out.Others, one)
	}
	return out
}

// connectionNameRunes is how much of the name of a connection is shown.
const connectionNameRunes = 40

// connectionName is a name a person gave a connection, as one short line of letters that show. "" when nothing is left.
func connectionName(name string) string {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) { // 줄바꿈, 제어 문자, 글의 방향을 바꾸는 문자
			return ' '
		}
		return r
	}, name)
	return clip(oneLine(name), connectionNameRunes)
}

// connectionWords says which connection wrote a text: another one by its name, or by its id when names does not have it (a
// server that gives none, a connection that was ended).
func connectionWords(connection, device string, names map[string]string) string {
	switch id := memory.ConnectionDevice(connection); {
	case connection == "":
		return ""
	case connection == memory.ConnectionLocal || id != "" && id == device:
		return i18n.T("memory.split.from_here")
	case id != "":
		return i18n.T("memory.split.from_other", cmp.Or(connectionName(names[id]), id))
	}
	return i18n.T("memory.split.from_web")
}

// untrustedOf is the trust of m when it is not to be believed, else "": the views carry it only then.
func untrustedOf(m memory.Memory) string {
	if memory.Untrusted(m.Trust) {
		return m.Trust
	}
	return ""
}

// linkPeers gives the title of the memory at the other end of a link and, when that memory is not a current
// value, its note (peerNote). The note is "" for a current one, so its line gets nothing added.
type linkPeers func(id string) (title, note string)

// linkLines writes the links of m. Cut, it lists the first getLinks with titles of getLinkTitle
// runes and counts the rest. A peer that is not a current value gets its note in parentheses.
func linkLines(links []memory.MemoryLink, peer linkPeers, full bool) []string {
	if len(links) == 0 {
		return nil
	}
	shown := links
	if !full && len(shown) > getLinks {
		shown = shown[:getLinks]
	}
	out := make([]string, 0, len(shown)+1)
	for _, l := range shown {
		title, note := peer(l.MemoryID)
		t := oneLine(title)
		if !full {
			t = clip(t, getLinkTitle)
		}
		line := l.MemoryID
		if t != "" {
			line = t + " — " + l.MemoryID
		}
		if note != "" {
			line += " (" + note + ")"
		}
		if full && l.Note != "" {
			line += " · " + oneLine(l.Note)
		}
		out = append(out, line)
	}
	if len(shown) < len(links) {
		out = append(out, fmt.Sprintf("외 %d개", len(links)-len(shown)))
	}
	return out
}

// memoryView shapes m. With full the body, sources and links come whole; without it the
// result is held to getItemBudget serialized runes, leaving out the least needed parts
// by cutting the body (at most 2,000 runes) to the room left. Only when that room is under
// 1,000 runes are other parts left out, in this order: links, sources, tags and tools,
// stale reason and topic, title (not below 100 runes); the body then takes the room left.
// notice is the warning head (noticeOf, "" for a current value) and title gives the peers' titles and notes
// on the links. The notice counts toward the budget like any other field, so the body gives way to it.
func memoryView(m memory.Memory, notice string, title linkPeers, full bool) MemoryView {
	return memoryViewWith(m, notice, "", title, full)
}

// memoryViewWith is memoryView with conflict, the note of a memory with an open conflict (conflictNote, "" for
// none). It counts toward the budget like the notice, so the body gives way to it.
func memoryViewWith(m memory.Memory, notice, conflict string, title linkPeers, full bool) MemoryView {
	return memoryViewReview(m, notice, conflict, "", title, full)
}

// reviewNote is the mark of a current memory that is due for review (L-2): the memory is not left out, and its state
// stays as it is. memory_find puts it in the line's note, memory_get in the review field.
const reviewNote = "재검토 후보"

// memoryViewReview is memoryViewWith with review, reviewNote for a memory due for review ("" for another). It counts
// toward the budget like the notice, so the body gives way to it.
func memoryViewReview(m memory.Memory, notice, conflict, review string, title linkPeers, full bool) MemoryView {
	return memoryViewSplit(m, notice, conflict, review, nil, title, full)
}

// The most of each lost text a cut view shows, by how many there are, and the least a view short of room leaves of it.
var splitBodyRunes = [...]int{1: 600, 2: 350, 3: 250}

const splitBodyFloor = 100

// memoryViewSplit is memoryViewReview with split, the texts that lost to m's (nil for none). Without full they are cut, and
// count toward the budget, so the body gives way to them.
func memoryViewSplit(m memory.Memory, notice, conflict, review string, split *SplitView, title linkPeers, full bool) MemoryView {
	v := MemoryView{Notice: notice, Conflict: conflict, Review: review, Split: split, ID: m.ID, Kind: m.Kind, State: m.State, AppliesTo: m.AppliesTo, Title: m.Title, Topic: m.Topic,
		Body: m.Body, Tags: m.Tags, Version: m.Version, UpdatedAt: m.UpdatedAt, Pinned: m.Pinned, Retention: m.Retention,
		ReviewAt: m.ReviewAt, ExpiresAt: m.ExpiresAt, Tools: m.Tools, SupersededBy: m.SupersededBy, StaleReason: m.StaleReason, Trust: untrustedOf(m)}
	if v.Tags == nil {
		v.Tags = []string{}
	}
	if full {
		for _, s := range m.Sources {
			v.Sources = append(v.Sources, SourceView{Kind: s.Kind, Ref: s.Ref, Excerpt: s.Excerpt})
		}
		v.Links = linkLines(m.Links, title, true)
		return v
	}

	cutSplit := func(body int) {
		if split == nil {
			return
		}
		cut := SplitView{Current: split.Current, Others: slices.Clone(split.Others)}
		for i := range cut.Others {
			o := &cut.Others[i]
			o.Title = clip(oneLine(o.Title), getTitleFloor)
			if utf8Count(o.Body) > body {
				o.Body = string([]rune(o.Body)[:body]) + bodyMore
			}
		}
		v.Split = &cut
	}
	if split != nil {
		cutSplit(splitBodyRunes[min(len(split.Others), len(splitBodyRunes)-1)])
	}
	// appliesTo와 topic은 키라서 자르지 않는다. topic은 줄이기 단계에서 통째로만 뺀다.
	v.StaleReason = clip(oneLine(v.StaleReason), getStaleRunes)
	srcs := m.Sources
	if len(srcs) > getSources { // 최근 것
		srcs = srcs[len(srcs)-getSources:]
	}
	for _, s := range srcs {
		v.Sources = append(v.Sources, SourceView{Kind: s.Kind, Ref: clip(oneLine(s.Ref), getRefRunes), Excerpt: clip(oneLine(s.Excerpt), getExcerptRunes)})
	}
	v.SourcesMore = len(m.Sources) - len(srcs)
	v.Links = linkLines(m.Links, title, false)

	// 본문은 나머지 칸을 그대로 둔 채 남은 자리(최대 2,000룬)까지 보인다.
	head := []rune(m.Body)
	if len(head) > getBodyRunes {
		head = head[:getBodyRunes]
	}
	cut := len([]rune(m.Body)) > len(head)
	withBody := func(w MemoryView, n int) MemoryView {
		if n < len(head) || cut {
			w.Body = string(head[:n]) + bodyMore
		} else {
			w.Body = string(head)
		}
		return w
	}
	// 예산 안에 드는 가장 긴 본문 룬 수. 빈 본문도 안 들면 0.
	room := func(w MemoryView) int {
		n := sort.Search(len(head)+1, func(n int) bool { return jsonLen(withBody(w, n)) > getItemBudget })
		if n > 0 {
			n--
		}
		return n
	}
	// 본문 자리가 1,000룬보다 작을 때만 나머지 칸을 차례로 줄인다.
	need := len(head)
	if need > getBodyMin {
		need = getBodyMin
	}
	steps := []func(){
		func() {
			if len(m.Links) > 0 {
				v.Links = []string{fmt.Sprintf("외 %d개", len(m.Links))}
			}
		},
		func() { v.Sources, v.SourcesMore = nil, len(m.Sources) },
		func() { v.Tags, v.Tools = []string{}, nil },
		func() { v.StaleReason, v.Topic = "", "" },
		func() { v.Conflict = clip(v.Conflict, conflictFloor) },
		func() { cutSplit(splitBodyFloor) },
		func() {
			v.Title, _ = fitClip(oneLine(m.Title), utf8Count(m.Title), func(c string) bool {
				w := v
				w.Title = c
				return utf8Count(c) <= getTitleFloor || room(w) >= need
			})
		},
	}
	n := room(v)
	for _, step := range steps {
		if n >= need {
			break
		}
		step()
		n = room(v)
	}
	// 모든 칸을 줄이고 본문을 0까지 줄여도 넘는 비정상 자료에서만 appliesTo를 자른다.
	if jsonLen(withBody(v, 0)) > getItemBudget {
		applies := oneLine(m.AppliesTo)
		v.AppliesTo, _ = fitClip(applies, utf8Count(applies), func(c string) bool {
			w := v
			w.AppliesTo = c
			return jsonLen(withBody(w, 0)) <= getItemBudget
		})
		n = room(v)
	}
	return withBody(v, n)
}

func utf8Count(s string) int { return utf8.RuneCountInString(s) }
