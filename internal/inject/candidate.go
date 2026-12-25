package inject

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 요청 회상의 후보 단(계획 T11b). 확실한 단(planRecall)에 들지 않았지만 관련 있을 수도 있는 기억을 제목과 id만 더 보이고,
// 맞는지는 대화 중인 AI가 제목을 보고 고른다. 기억이 1,000개를 넘는 저장소에서는 정답이 1위의 0.9배 밖에 있는 일이 많아
// 확실한 단만으로는 놓친다.

const (
	// candidateHead is the line before the candidate lines: they are not the recall's answer, only titles to pick from.
	candidateHead = "아래는 관련 있을 수도 있는 기억이다. 제목이 맞아 보이면 memory_get으로 읽는다"
	// candidateTitleRunes is how much of a title a candidate line shows.
	candidateTitleRunes = 60
	// candidateMinWords and candidateMinCoverage keep out the memories one word of a request met by chance: a
	// candidate has two matched words or this share of the request's words.
	candidateMinWords    = 2
	candidateMinCoverage = 0.3
)

// candidateGate is the gate of the candidate tier. It reads nothing but a hit and the best find score of the
// request, so the recall and its diagnosis judge alike.
type candidateGate struct {
	minScore, minRelative float64
	maxLines              int // of both tiers together; maxRecallLines or less turns the tier off
}

func candidateGateOf(cfg config.Config) candidateGate {
	lines := cfg.RecallMaxLines
	if lines <= 0 {
		lines = config.DefaultRecallMaxLines
	}
	return candidateGate{minScore: orDefault(cfg.RecallCandidateMinScore, config.DefaultRecallCandidateMinScore),
		minRelative: orDefault(cfg.RecallCandidateMinRelative, config.DefaultRecallCandidateMinRelative), maxLines: lines}
}

func (g candidateGate) on() bool { return g.maxLines > maxRecallLines }

// floor is the least find score of a candidate when the best of the request is top.
func (g candidateGate) floor(top float64) float64 {
	return max(g.minScore, g.minRelative*top) - scoreSlack
}

// pass says whether h is a candidate when the best word score of the request is top.
func (g candidateGate) pass(h memory.RecallHit, top float64) bool {
	if h.Combined {
		return h.Score >= candidateCombined-scoreSlack
	}
	return h.Score > 0 && h.Score >= g.floor(top) && (len(h.Matched) >= candidateMinWords || h.Coverage >= candidateMinCoverage)
}

// topScore is the best word score (wordScore) of the memories visible here: those of byID and those the session's bundle
// holds (held). The ones the session was told count too, so the same request again does not bring out weaker ones.
func topScore(found []memory.RecallHit, byID map[string]memory.Memory, held map[string]bool) float64 {
	top := 0.0
	for _, h := range found {
		if _, ok := byID[h.Memory.ID]; ok || held[h.Memory.ID] {
			top = max(top, wordScore(h))
		}
	}
	return top
}

// candidates are the memories of byID that pass the candidate gate, less those of skip, best find score first
// (then this place's own, the newer edit, id). A domain has one line at most, and none when domains already
// has it (the sure tier named the domain).
func candidates(g candidateGate, pl place.Place, found []memory.RecallHit, byID map[string]memory.Memory, skip, domains map[string]bool, held map[string]bool) []memory.Memory {
	if !g.on() {
		return nil
	}
	top := topScore(found, byID, held)
	var hits []memory.RecallHit
	for _, h := range found {
		m, ok := byID[h.Memory.ID]
		if ok && !skip[m.ID] && g.pass(h, top) {
			h.Memory = m
			hits = append(hits, h)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if x, y := math.Round(a.Score*1e9), math.Round(b.Score*1e9); x != y {
			return x > y
		}
		if x, y := pl.Local(a.Memory.Scope, a.Memory.Project, nil), pl.Local(b.Memory.Scope, b.Memory.Project, nil); x != y {
			return x
		}
		if a.Memory.UpdatedAt != b.Memory.UpdatedAt {
			return a.Memory.UpdatedAt > b.Memory.UpdatedAt
		}
		return a.Memory.ID < b.Memory.ID
	})
	seen := map[string]bool{}
	var out []memory.Memory
	for _, h := range hits {
		if d := memory.DomainOf(h.Memory); d != "" {
			if domains[d] || seen[d] {
				continue
			}
			seen[d] = true
		}
		out = append(out, h.Memory)
	}
	return out
}

// candidateLine is a candidate's title (60 characters at most), id and source, with the marks of a recall line
// (recallLine). It has no kind, body or conflict note: memory_get gives them.
func candidateLine(m memory.Memory, now time.Time) string {
	state := sourceWord(m)
	if m.Freshness(now) == memory.FreshReviewDue {
		state += " · " + reviewMark
	}
	if note := memory.TrustNoteIn(i18n.KO, m); note != "" {
		state += " · " + note
	}
	return fmt.Sprintf("- %s — %s · %s\n", clipTitle(m.Title, candidateTitleRunes), m.ID, state)
}

// CandidateShare is the candidate tier's share of a request hook's ids (PromptInjectionFor): the last ids, as many
// as the lines under candidateHead. A measure that tells the tiers apart uses it (internal/bench). A text without
// candidates gives none.
func CandidateShare(text string, ids []string) []string {
	_, rest, ok := strings.Cut(text, "\n"+candidateHead+"\n")
	if !ok {
		return nil
	}
	n := 0
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "- ") {
			break
		}
		n++
	}
	return slices.Clone(ids[len(ids)-min(n, len(ids)):])
}

// recallSession is what a session has of the memories before a request.
type recallSession struct {
	told    map[string]bool // given by an earlier work recall, news line or tool call (toldInSession)
	named   map[string]bool // named by this request's session news
	offered map[string]bool // seen as candidate titles (memory.MarkCandidate)
	held    map[string]bool // the session's bundle
}

// recallPlan is what the work recall of a request decided. The recall writes it out (put) and the diagnosis
// reads why a memory is not in it (heldBack).
type recallPlan struct {
	sure      sureTier
	lines     string          // candidate lines
	listed    []string        // their memories
	spare     int             // characters the lines left of the recall's room
	passed    map[string]bool // memories the sure tier's thresholds let through, the session's own left out
	found     []memory.RecallHit
	gate      candidateGate
	eligibles func() []memory.Memory // candidates of a session shown nothing, before the line and length limits
}

// recallItem is one line of the sure tier: a memory, or a domain with the memories of it that passed.
type recallItem struct {
	m      memory.Memory
	domain string
	ids    []string
}

// recallItems are the sure lines the ranked hits ask for. A domain's memories are one item at its best one's place
// (분야 지식은 본문 대신 분야 한 줄, 가장 맞은 기억 하나의 제목·id로 든다).
func recallItems(hits []memory.RecallHit) []recallItem {
	var items []recallItem
	domainAt := map[string]int{}
	for _, h := range hits {
		d := memory.DomainOf(h.Memory)
		if d == "" {
			items = append(items, recallItem{m: h.Memory})
			continue
		}
		if i, ok := domainAt[d]; ok {
			items[i].ids = append(items[i].ids, h.Memory.ID)
			continue
		}
		domainAt[d] = len(items)
		items = append(items, recallItem{domain: d, ids: []string{h.Memory.ID}})
	}
	return items
}

// lineIDs are the memories of items that may get a memory line, whose open conflicts the lines name.
func lineIDs(items []recallItem) []string {
	var ids []string
	for _, it := range items {
		if it.domain == "" && len(ids) < maxRecallLines {
			ids = append(ids, it.m.ID)
		}
	}
	return ids
}

// recallRoom is the room and the judge of the lines of one request.
type recallRoom struct {
	budget    int
	now       time.Time
	byID      map[string]memory.Memory
	conflicts conflictReader
}

// sureTier is the sure lines of a request.
type sureTier struct {
	lines   []string
	items   []recallItem // the items the lines show
	used    int          // characters, the heading included
	first   int          // the line that gets the summary, -1 for none
	summary string       // the body of the first line's memory, "" for none
	ids     map[string]bool
	domains map[string]bool
}

// sureOf packs items into at most maxRecallLines lines of the room.
func (r recallRoom) sureOf(items []recallItem) sureTier {
	t := sureTier{used: runes(recallHead + "\n"), first: -1, ids: map[string]bool{}, domains: map[string]bool{}}
	var top memory.Memory
	for _, it := range items {
		if len(t.lines) == maxRecallLines {
			break
		}
		var line string
		if it.domain != "" {
			n := 0
			for _, m := range r.byID {
				if memory.DomainOf(m) == it.domain {
					n++
				}
			}
			best := r.byID[it.ids[0]] // 그 분야에서 가장 앞선(가장 맞은) 기억: 제목과 id만, 본문은 넣지 않는다
			line = fmt.Sprintf("- 분야 「%s」 신호 %d개 · 가장 맞은 것 「%s」 %s — memory_find tags=%s%s\n",
				it.domain, n, clipTitle(best.Title, newsTitleRunes), best.ID, memory.DomainPrefix, it.domain)
		} else {
			line = recallLine(it.m, r.now, r.conflicts.note(it.m.ID))
		}
		if t.used+runes(line) > r.budget {
			break
		}
		t.used += runes(line)
		t.lines = append(t.lines, line)
		t.items = append(t.items, it)
		if it.domain != "" {
			t.domains[it.domain] = true
			for _, id := range it.ids {
				t.ids[id] = true
			}
			continue
		}
		t.ids[it.m.ID] = true
		if t.first < 0 {
			t.first, top = len(t.lines)-1, it.m
		}
	}
	// 가장 맞은 기억 하나만 요약 한 줄(본문 앞부분)을 남는 글자 수 안에서 붙인다.
	if t.first >= 0 && r.budget-t.used-3 >= minSummaryRunes {
		t.summary = strings.Join(strings.Fields(top.Body), " ")
	}
	return t
}

// listOf takes the candidates of pool in order, after the sure lines, while the line count and the room allow.
// The summary keeps minSummaryRunes of the room.
func (r recallRoom) listOf(sure sureTier, pool []memory.Memory, maxLines int) (lines string, ids []string, used int) {
	keep := 0
	if sure.summary != "" {
		keep = minSummaryRunes + 3
	}
	used = sure.used
	var b strings.Builder
	for _, m := range pool {
		if len(sure.lines)+len(ids) >= maxLines {
			break
		}
		line := candidateLine(m, r.now)
		cost := runes(line)
		if len(ids) == 0 {
			cost += runes(candidateHead) + 1
		}
		if used+cost > r.budget-keep {
			break
		}
		used += cost
		b.WriteString(line)
		ids = append(ids, m.ID)
	}
	return b.String(), ids, used
}

// planRecall is the work recall of a request (B1, 설계 5.1 5단계, 계획 T11b) in two tiers under one heading. The
// sure tier: at most maxRecallLines lines in rank order of the memories that pass both thresholds (floorOf), a
// domain's memories as one line that counts its signals and says how to find them, and under the first memory
// line one summary line (its body's start). The candidate tier: under candidateHead, the titles and ids of the
// memories that may bear on the request (candidates), cfg.RecallMaxLines lines with the sure ones at most. All of
// it stays within cfg.PromptRecallChars and limit: the sure lines take their room first, the summary gives way to
// the candidates down to minSummaryRunes, and a candidate that still does not fit is left out.
//
// The sure lines leave out what the session was told, so the same request again brings the next ones. The
// candidate tier does not: its places are those a session shown nothing would get (same limits), and only the
// memories of those places the session has not seen are listed. A place already seen is not passed on to a
// weaker memory, which would come out one request later each time.
//
// mean (Options.Meaning) scores the memories by meaning. One with a usable vector is judged by its combined score
// alone (sureCombined, candidateCombined); every other is judged as if there were no vectors at all.
func planRecall(s *memory.Store, cfg config.Config, mean memory.MeaningFunc, pl place.Place, prompt string, byID map[string]memory.Memory, se recallSession, limit int) recallPlan {
	skip := map[string]bool{}
	for _, ids := range []map[string]bool{se.told, se.named} {
		for id := range ids {
			skip[id] = true
		}
	}
	th := requestThresholds(cfg)
	th.mean = mean
	gate := candidateGateOf(cfg)
	found := th.found(s, prompt)
	passing, floor := floorOf(th, found, byID, se.held)
	var all, kept []memory.RecallHit
	p := recallPlan{passed: map[string]bool{}, found: found, gate: gate}
	for _, h := range passing {
		if !reaches(h, floor) {
			continue
		}
		all = append(all, h)
		if !skip[h.Memory.ID] {
			kept = append(kept, h)
			p.passed[h.Memory.ID] = true
		}
	}
	offered := map[string]bool{}
	for _, ids := range []map[string]bool{skip, se.offered} {
		for id := range ids {
			offered[id] = true
		}
	}
	// 남은 후보가 없으면 「아무것도 안 보인 세션」의 자리를 따질 것이 없다: 전체 순위를 매기지 않는다.
	// 전체를 한 번 순위 매겨 거르면 순위 질의는 요청마다 한 번이다(rankHits의 순서는 거른 것과 무관하다).
	open := len(candidates(gate, pl, found, byID, offered, nil, se.held)) > 0
	room := recallRoom{budget: min(cfg.PromptRecallChars(), limit), now: s.Now(), byID: byID}
	var items, fresh []recallItem
	if open && len(skip) > 0 {
		ranked := rankHits(s, cfg, memory.Viewer{}, pl, prompt, all) // 순위는 Viewer를 읽지 않는다(rankHits): 요청마다 주제 표를 읽지 않는다
		var told []memory.RecallHit
		for _, h := range ranked {
			if !skip[h.Memory.ID] {
				told = append(told, h)
			}
		}
		items, fresh = recallItems(told), recallItems(ranked)
	} else {
		items = recallItems(rankHits(s, cfg, memory.Viewer{}, pl, prompt, kept))
		fresh = items
	}
	// 어긋남은 줄로 실릴 기억만 한 번에 읽는다: 어긋남이 없으면 질의 하나가 늘 뿐이다.
	ids := lineIDs(items)
	if open {
		for _, id := range lineIDs(fresh) {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	room.conflicts = newConflictReader(s, ids, pl)
	p.sure = room.sureOf(items)
	p.spare = room.budget - p.sure.used
	first := p.sure
	if open && len(skip) > 0 {
		first = room.sureOf(fresh)
	}
	p.eligibles = func() []memory.Memory {
		return candidates(gate, pl, found, byID, first.ids, first.domains, se.held)
	}
	if !open || !gate.on() {
		return p
	}
	_, places, _ := room.listOf(first, p.eligibles(), gate.maxLines)
	var pool []memory.Memory
	for _, id := range places {
		m := byID[id]
		if d := memory.DomainOf(m); !offered[id] && !p.sure.ids[id] && !(d != "" && p.sure.domains[d]) {
			pool = append(pool, m)
		}
	}
	var used int
	p.lines, p.listed, used = room.listOf(p.sure, pool, gate.maxLines)
	p.spare = room.budget - used
	return p
}

// put writes the recall's text and records in inj what it brought: what a sure line brought is marked shown, and the
// memory whose summary it gave memory.MarkBody too (the tool recall brings the body of the others); a
// candidate is marked memory.MarkCandidate, so it is not offered as a candidate again, a sure line of a later
// request and the tool recall can still bring its body.
func (p recallPlan) put(inj *Injection) string {
	for i, it := range p.sure.items {
		if it.domain != "" {
			inj.MemoryIDs = append(inj.MemoryIDs, it.ids[0]) // 줄이 제목과 id를 든 기억
			inj.RecallTitleIDs = append(inj.RecallTitleIDs, it.ids[0])
			inj.mark(memory.MarkShown, it.ids...) // 분야 줄이 가리킨 기억: 같은 세션에 같은 줄을 다시 내지 않는다
			continue
		}
		inj.MemoryIDs = append(inj.MemoryIDs, it.m.ID)
		inj.mark(memory.MarkShown, it.m.ID)
		if p.sure.summary == "" || i != p.sure.first {
			inj.RecallTitleIDs = append(inj.RecallTitleIDs, it.m.ID)
		} else {
			inj.mark(memory.MarkBody, it.m.ID)
		}
	}
	for _, id := range p.listed {
		inj.CandidateIDs = append(inj.CandidateIDs, id)
		inj.MemoryIDs = append(inj.MemoryIDs, id)
		inj.mark(memory.MarkCandidate, id)
	}
	inj.SureLines, inj.CandidateLines = len(p.sure.lines), len(p.listed)
	if inj.SureLines+inj.CandidateLines == 0 {
		return ""
	}
	lines := slices.Clone(p.sure.lines)
	if p.sure.summary != "" {
		lines[p.sure.first] += "  " + clipTitle(p.sure.summary, min(recallSummaryRunes, p.spare-3)) + "\n"
	}
	out := recallHead + "\n" + strings.Join(lines, "")
	if inj.CandidateLines > 0 {
		out += candidateHead + "\n" + p.lines
	}
	return out
}

// heldBack is why the recall left m out, which its selection took and the session was not given otherwise:
// already_shown (its title was listed before, and no sure line wants it now), domain_line (its domain has its one
// line) or over_budget (the line or length limits). listed says whether the session saw m as a candidate.
func (p recallPlan) heldBack(m memory.Memory, listed bool) string {
	if listed && !p.passed[m.ID] {
		return "already_shown"
	}
	if d := memory.DomainOf(m); d != "" && p.eligibles != nil {
		if p.sure.domains[d] || slices.ContainsFunc(p.eligibles(), func(o memory.Memory) bool { return o.ID != m.ID && memory.DomainOf(o) == d }) {
			return "domain_line"
		}
	}
	return "over_budget"
}
