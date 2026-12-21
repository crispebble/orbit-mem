package metrics

// 실사용 지표의 집계(계획 T10, 명세 F-10·AC-32·34). 쓰기·되돌리기는 원장에서, 주입·찾기·갈무리 줄·바뀐 것은 주입과 도구 사건에서,
// 다리·정리 보고는 지표 사건에서 센다. 날짜별 원자료를 먼저 만들고 기간 합은 그것을 더한 것이다.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// revertDays is how soon an undo counts against a change.
const revertDays = 7

// Tracking is the usage metrics (설정 metrics, 계획 T10): off, only Enabled is set.
type Tracking struct {
	Enabled bool    `json:"enabled"`
	Days    []Tally `json:"days,omitempty"` // 날짜별 원자료(지표가 있는 날만)
	Total   *Tally  `json:"total,omitempty"`
}

// Tally is what was counted on one day, or over the period (Day empty).
type Tally struct {
	Day       string          `json:"day,omitempty"`
	Writes    []WriteCount    `json:"writes,omitempty"`
	Reverts   []RevertCount   `json:"reverts,omitempty"`
	Changes   []ChangeCount   `json:"changes,omitempty"`
	Cleanup   []CleanupReport `json:"cleanup,omitempty"`
	Bridge    BridgeCount     `json:"bridge"`
	Nudge     NudgeCount      `json:"nudge"`
	Changed   ChangedCount    `json:"changed"`
	Injection InjectionCount  `json:"injection"`
	Search    SearchCount     `json:"search"`
}

// WriteCount is how many memories were written one way.
type WriteCount struct {
	Channel string `json:"channel"`
	Op      string `json:"op"`
	Kind    string `json:"kind"`
	Scope   string `json:"scope"`
	Count   int    `json:"count"`
}

// RevertCount is how many changes were undone.
type RevertCount struct {
	Channel string `json:"channel"` // 되돌려진 변경의 통로
	Change  string `json:"change"`  // 되돌려진 변경의 종류
	Within  string `json:"within"`  // 되돌리기까지: 1h·1d·7d·later
	Count   int    `json:"count"`
}

// ChangeCount is the changes made and how many of them were undone within seven days. Matured are those whose
// seven days have passed.
type ChangeCount struct {
	Channel           string `json:"channel"`
	Changes           int    `json:"changes"`
	Reverted7d        int    `json:"reverted7d"`
	Matured           int    `json:"matured"`
	MaturedReverted7d int    `json:"maturedReverted7d"`
}

// CleanupReport is one report of the cleanup agent.
type CleanupReport struct {
	Run        string        `json:"run"`
	ChangeID   string        `json:"changeId,omitempty"`
	Reverted7d bool          `json:"reverted7d"`
	Items      []CleanupItem `json:"items"`
}

// CleanupItem is one item kind of a report.
type CleanupItem struct {
	Kind     string         `json:"kind"`
	Applied  int            `json:"applied"`
	Rejected map[string]int `json:"rejected,omitempty"` // 거절 까닭 → 수
}

// BridgeCount is the host memory files the read bridge saw.
type BridgeCount struct {
	New     int `json:"new"`
	Changed int `json:"changed"`
}

// NudgeCount is the 갈무리 lines shown and those followed by a save or an update in the same session.
type NudgeCount struct {
	Shown    int `json:"shown"`
	Followed int `json:"followed"`
}

// ChangedCount is the 「바뀐 것」 blocks and changes shown, and those shown changes undone afterwards.
type ChangedCount struct {
	Blocks   int `json:"blocks"`
	Changes  int `json:"changes"`
	Reverted int `json:"reverted"`
}

// InjectionCount is what was put into sessions.
type InjectionCount struct {
	SessionStarts     int `json:"sessionStarts"`
	SessionStartChars int `json:"sessionStartChars"`
	Prompts           int `json:"prompts"`
	PromptChars       int `json:"promptChars"`
	Reinjections      int `json:"reinjections"` // 같은 세션에 같은 기억을 다시 넣은 수(0이어야 한다)
}

// Tiers counts the request recall's two kinds of line.
type Tiers struct {
	Sure      int `json:"sure"`
	Candidate int `json:"candidate"`
}

// SearchCount is how the recall and memory_find were used.
type SearchCount struct {
	Requests     int            `json:"requests"`
	Recalled     int            `json:"recalled"` // 회상이 나온 요청
	Shown        Tiers          `json:"shown"`    // 회상이 보인 (세션, 기억)
	Read         Tiers          `json:"read"`     // 그 가운데 뒤에 memory_get으로 읽힌 것
	Finds        int            `json:"finds"`
	FindsEmpty   int            `json:"findsEmpty"`
	FindRank     map[string]int `json:"findRank,omitempty"` // 찾은 뒤 읽힌 기억의 순위(1·2·3·4-8·9+)
	Missed       int            `json:"missed"`             // 넣은 적 없는데 찾아서 읽은 (세션, 기억)
	UnlinkedGets int            `json:"unlinkedGets"`       // 세션을 몰라 잇지 못한 memory_get
}

// counter gathers the tallies by day.
type counter struct {
	s        *memory.Store
	from, to string
	days     map[string]*Tally
}

// day is the tally of day, or nil for a day outside the period.
func (c *counter) day(day string) *Tally {
	if day < c.from || day > c.to {
		return nil
	}
	t := c.days[day]
	if t == nil {
		t = &Tally{Day: day}
		c.days[day] = t
	}
	return t
}

func addWrite(t *Tally, w WriteCount) {
	for i := range t.Writes {
		if x := &t.Writes[i]; x.Channel == w.Channel && x.Op == w.Op && x.Kind == w.Kind && x.Scope == w.Scope {
			x.Count += w.Count
			return
		}
	}
	t.Writes = append(t.Writes, w)
}

func addRevert(t *Tally, r RevertCount) {
	for i := range t.Reverts {
		if x := &t.Reverts[i]; x.Channel == r.Channel && x.Change == r.Change && x.Within == r.Within {
			x.Count += r.Count
			return
		}
	}
	t.Reverts = append(t.Reverts, r)
}

func addChange(t *Tally, n ChangeCount) {
	for i := range t.Changes {
		if x := &t.Changes[i]; x.Channel == n.Channel {
			x.Changes += n.Changes
			x.Reverted7d += n.Reverted7d
			x.Matured += n.Matured
			x.MaturedReverted7d += n.MaturedReverted7d
			return
		}
	}
	t.Changes = append(t.Changes, n)
}

// within is the bucket of the time from a change to its undo.
func within(d time.Duration) string {
	switch {
	case d <= time.Hour:
		return "1h"
	case d <= 24*time.Hour:
		return "1d"
	case d <= revertDays*24*time.Hour:
		return "7d"
	}
	return "later"
}

// rankBucket is the bucket of a find result's place (0 is the first).
func rankBucket(i int) string {
	switch {
	case i == 0:
		return "1"
	case i == 1:
		return "2"
	case i == 2:
		return "3"
	case i < 8:
		return "4-8"
	}
	return "9+"
}

// ledger counts the writes, the changes and their undos, and gives the lines by id and, oldest first, the lines
// of the period and after.
func (c *counter) ledger() ([]memory.LedgerEntry, map[string]memory.LedgerEntry, error) {
	entries, err := c.s.Ledger(memory.LedgerFilter{FromMs: dayStart(c.from).UnixMilli()})
	if err != nil {
		return nil, nil, err
	}
	slices.Reverse(entries)
	byID := map[string]memory.LedgerEntry{}
	now := map[string]memory.Memory{}
	for _, e := range entries {
		byID[e.ID] = e
		ids := append(slices.Clone(e.Before.Created), e.Targets...)
		for _, id := range ids {
			if _, ok := now[id]; !ok {
				if m, err := c.s.Get(id); err == nil { // 영구 삭제한 기억은 세지 않는다
					now[id] = m
				}
			}
		}
	}
	for _, w := range memory.WriteEffects(entries, now) {
		if t := c.day(w.Day); t != nil {
			addWrite(t, WriteCount{Channel: w.Channel, Op: w.Op, Kind: w.Kind, Scope: w.Scope, Count: 1})
		}
	}
	entryOf := func(id string) (memory.LedgerEntry, bool) {
		if e, ok := byID[id]; ok {
			return e, true
		}
		e, err := c.s.LedgerEntry(id) // 기간 전의 변경
		return e, err == nil
	}
	matured := c.s.Now().AddDate(0, 0, -revertDays).UnixMilli()
	for _, e := range entries {
		t := c.day(e.Day)
		if t == nil || e.ProposalKind == memory.LedgerKindLab {
			continue
		}
		if e.ProposalKind == memory.ChangeRevert {
			if old, ok := entryOf(e.RevertOf); ok {
				addRevert(t, RevertCount{Channel: old.Channel, Change: old.ProposalKind, Within: within(time.Duration(e.At-old.At) * time.Millisecond), Count: 1})
			}
			continue
		}
		n := ChangeCount{Channel: e.Channel, Changes: 1}
		if soon(e, entryOf) {
			n.Reverted7d = 1
		}
		if e.At <= matured {
			n.Matured, n.MaturedReverted7d = 1, n.Reverted7d
		}
		addChange(t, n)
	}
	return entries, byID, nil
}

// soon says whether change e was undone within revertDays of being made.
func soon(e memory.LedgerEntry, entryOf func(string) (memory.LedgerEntry, bool)) bool {
	if e.RevertedBy == "" {
		return false
	}
	u, ok := entryOf(e.RevertedBy)
	return ok && u.At-e.At <= (revertDays*24*time.Hour).Milliseconds()
}

// eventData is the fields of the injection, tool and metric events the tallies read.
type eventData struct {
	MemoryIDs  []string      `json:"memoryIds"`
	Candidates []string      `json:"candidates"`
	Chars      int           `json:"chars"`
	Nudge      bool          `json:"nudge"`
	ChangeIDs  []string      `json:"changeIds"`
	IDs        []string      `json:"ids"`
	OK         *bool         `json:"ok"`
	New        int           `json:"new"`
	Changed    int           `json:"changed"`
	Run        string        `json:"run"`
	ChangeID   string        `json:"changeId"`
	Items      []CleanupItem `json:"items"`
}

// shownMemory is what the request recall showed one session.
type shownMemory struct {
	day       string
	candidate bool
	read      bool
}

// sessionLog is what the tallies follow of one session through its events.
type sessionLog struct {
	injected map[string]bool         // 어떤 주입으로든 들어간 기억
	recalled map[string]*shownMemory // 요청 회상이 보인 기억
	found    map[string]int          // 마지막 memory_find가 낸 순위(읽히면 지운다)
	missed   map[string]bool
}

// baseSession is the conversation of an event's session key (a subagent's is "<session>/<agent>").
func baseSession(key string) string {
	s, _, _ := strings.Cut(key, "/")
	return s
}

// joinable says whether a tool call's session can be matched with the hooks' session: the MCP server makes up its
// own id when the host gave none.
func joinable(session string) bool {
	return session != "" && !strings.HasPrefix(session, mcpserver.RunSessionPrefix)
}

// events counts the injections, the recall and find use, the lines shown and the metric events.
func (c *counter) events(ledger []memory.LedgerEntry, byID map[string]memory.LedgerEntry) error {
	evs, err := c.s.Events(memory.EventFilter{FromDay: c.from, ToDay: "9999-12-31"})
	if err != nil {
		return err
	}
	sessions := map[string]*sessionLog{}
	of := func(key string) *sessionLog {
		l := sessions[key]
		if l == nil {
			l = &sessionLog{injected: map[string]bool{}, recalled: map[string]*shownMemory{}, found: map[string]int{}, missed: map[string]bool{}}
			sessions[key] = l
		}
		return l
	}
	given := map[string]map[string]bool{} // 세션 키 → 그 세션에 지금까지 들어간 기억(압축·clear로 비운다): 재주입 판정
	give := func(key string, ids []string, t *Tally) {
		if key == "" {
			return
		}
		if given[key] == nil {
			given[key] = map[string]bool{}
		}
		for _, id := range ids {
			if given[key][id] && t != nil {
				t.Injection.Reinjections++
			}
			given[key][id] = true
			of(baseSession(key)).injected[id] = true
		}
	}
	changedShown := map[string]int64{} // 보인 변경 → 처음 보인 시각
	changedDay := map[string]string{}
	showChanges := func(e memory.Event, ids []string, t *Tally) {
		if t == nil || len(ids) == 0 {
			return
		}
		t.Changed.Blocks++
		t.Changed.Changes += len(ids)
		for _, id := range ids {
			if _, ok := changedShown[id]; !ok {
				changedShown[id], changedDay[id] = e.At, e.Day
			}
		}
	}
	nudge := func(e memory.Event, t *Tally) {
		if t == nil {
			return
		}
		t.Nudge.Shown++
		for _, l := range ledger {
			if l.Session == e.Session && l.At >= e.At && (l.ProposalKind == memory.ChangeSave || l.ProposalKind == memory.ChangeSupersede || l.ProposalKind == memory.ChangeUpdate) {
				t.Nudge.Followed++
				return
			}
		}
	}
	for _, e := range evs {
		var d eventData
		_ = json.Unmarshal(e.Data, &d)
		t := c.day(e.Day)
		ok := d.OK == nil || *d.OK
		switch e.Kind {
		case memory.EventInjectSessionStart:
			if t != nil {
				t.Injection.SessionStarts++
				t.Injection.SessionStartChars += d.Chars
			}
			give(e.Session, d.MemoryIDs, nil) // 재개는 저장한 묶음을 그대로 돌려주므로 세션 시작은 재주입으로 세지 않는다
			showChanges(e, d.ChangeIDs, t)
		case memory.EventInjectTool, memory.EventInjectSubagent:
			give(e.Session, d.MemoryIDs, t)
		case memory.EventInjectPrompt:
			ids := slices.Clone(d.MemoryIDs)
			for _, id := range d.Candidates {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			give(e.Session, ids, t)
			if d.Nudge {
				nudge(e, t)
			}
			if t == nil {
				continue
			}
			t.Injection.Prompts++
			t.Injection.PromptChars += d.Chars
			t.Search.Requests++
			if len(ids) > 0 {
				t.Search.Recalled++
			}
			l := of(baseSession(e.Session))
			for _, id := range ids {
				if l.recalled[id] != nil {
					continue
				}
				m := &shownMemory{day: e.Day, candidate: slices.Contains(d.Candidates, id)}
				l.recalled[id] = m
				if m.candidate {
					t.Search.Shown.Candidate++
				} else {
					t.Search.Shown.Sure++
				}
			}
		case memory.EventToolPrefix + "memory_find":
			if !ok || t == nil {
				continue
			}
			t.Search.Finds++
			if len(d.IDs) == 0 {
				t.Search.FindsEmpty++
			}
			if joinable(e.Session) {
				l := of(baseSession(e.Session))
				for i, id := range d.IDs {
					l.found[id] = i
				}
			}
		case memory.EventToolPrefix + "memory_get":
			if !ok {
				continue
			}
			if !joinable(e.Session) {
				if t != nil {
					t.Search.UnlinkedGets++
				}
				continue
			}
			l := of(baseSession(e.Session))
			for _, id := range d.IDs {
				if m := l.recalled[id]; m != nil && !m.read {
					m.read = true
					day := c.day(m.day) // 보인 날에 센다: 같은 날의 보인 수와 견준다
					if m.candidate {
						day.Search.Read.Candidate++
					} else {
						day.Search.Read.Sure++
					}
				}
				rank, was := l.found[id]
				if !was || t == nil {
					continue
				}
				delete(l.found, id)
				if t.Search.FindRank == nil {
					t.Search.FindRank = map[string]int{}
				}
				t.Search.FindRank[rankBucket(rank)]++
				if !l.injected[id] && !l.missed[id] {
					l.missed[id] = true
					t.Search.Missed++
				}
			}
		case memory.EventMetricReset:
			for key := range given {
				if baseSession(key) == e.Session {
					delete(given, key)
				}
			}
		case memory.EventMetricNudge:
			nudge(e, t)
		case memory.EventMetricChanges:
			showChanges(e, d.ChangeIDs, t)
		case memory.EventMetricBridge:
			if t != nil {
				t.Bridge.New += d.New
				t.Bridge.Changed += d.Changed
			}
		case memory.EventMetricLearnReport:
			if t == nil {
				continue
			}
			r := CleanupReport{Run: d.Run, ChangeID: d.ChangeID, Items: d.Items}
			if l, ok := byID[d.ChangeID]; ok {
				r.Reverted7d = soon(l, func(id string) (memory.LedgerEntry, bool) { u, ok := byID[id]; return u, ok })
			}
			t.Cleanup = append(t.Cleanup, r)
		}
	}
	for id, at := range changedShown {
		l, err := c.s.LedgerEntry(id)
		if err != nil || l.RevertedBy == "" {
			continue
		}
		if u, ok := byID[l.RevertedBy]; ok && u.At >= at {
			if t := c.day(changedDay[id]); t != nil {
				t.Changed.Reverted++
			}
		}
	}
	return nil
}

// track reads the usage metrics of the days from..to. Off, it reads nothing.
func track(s *memory.Store, from, to string) (Tracking, error) {
	if !s.MetricsEnabled() {
		return Tracking{}, nil
	}
	c := &counter{s: s, from: from, to: to, days: map[string]*Tally{}}
	ledger, byID, err := c.ledger()
	if err != nil {
		return Tracking{}, err
	}
	if err := c.events(ledger, byID); err != nil {
		return Tracking{}, err
	}
	out := Tracking{Enabled: true, Total: &Tally{}}
	names := make([]string, 0, len(c.days))
	for d := range c.days {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, name := range names {
		d := c.days[name]
		out.Days = append(out.Days, *d)
		out.Total.add(*d)
	}
	return out, nil
}

// add puts the counts of d into t.
func (t *Tally) add(d Tally) {
	for _, w := range d.Writes {
		addWrite(t, w)
	}
	for _, r := range d.Reverts {
		addRevert(t, r)
	}
	for _, n := range d.Changes {
		addChange(t, n)
	}
	t.Cleanup = append(t.Cleanup, d.Cleanup...)
	t.Bridge.New += d.Bridge.New
	t.Bridge.Changed += d.Bridge.Changed
	t.Nudge.Shown += d.Nudge.Shown
	t.Nudge.Followed += d.Nudge.Followed
	t.Changed.Blocks += d.Changed.Blocks
	t.Changed.Changes += d.Changed.Changes
	t.Changed.Reverted += d.Changed.Reverted
	t.Injection.SessionStarts += d.Injection.SessionStarts
	t.Injection.SessionStartChars += d.Injection.SessionStartChars
	t.Injection.Prompts += d.Injection.Prompts
	t.Injection.PromptChars += d.Injection.PromptChars
	t.Injection.Reinjections += d.Injection.Reinjections
	a, b := &t.Search, d.Search
	a.Requests += b.Requests
	a.Recalled += b.Recalled
	a.Shown.Sure += b.Shown.Sure
	a.Shown.Candidate += b.Shown.Candidate
	a.Read.Sure += b.Read.Sure
	a.Read.Candidate += b.Read.Candidate
	a.Finds += b.Finds
	a.FindsEmpty += b.FindsEmpty
	a.Missed += b.Missed
	a.UnlinkedGets += b.UnlinkedGets
	for k, v := range b.FindRank {
		if a.FindRank == nil {
			a.FindRank = map[string]int{}
		}
		a.FindRank[k] += v
	}
}

// renderTracking is the usage metrics as a person reads them.
func renderTracking(b *strings.Builder, lg i18n.Lang, tr Tracking) {
	line := func(text string) { b.WriteString(text + "\n") }
	if !tr.Enabled {
		line(i18n.TIn(lg, "metrics.track.off"))
		return
	}
	line(i18n.TIn(lg, "metrics.track.head"))
	t := tr.Total
	ops, channels := map[string]int{}, map[string]int{}
	for _, w := range t.Writes {
		ops[w.Op] += w.Count
		channels[w.Channel] += w.Count
	}
	line(i18n.TIn(lg, "metrics.track.writes", ops[memory.WriteSave], ops[memory.WriteEdit], ops[memory.WriteSupersede], ops[memory.WriteRemove], ops[memory.WriteRestore],
		ops[memory.WritePin], ops[memory.WriteUnpin], counts(channels)))
	n, buckets, by := 0, map[string]int{}, map[string]int{}
	for _, r := range t.Reverts {
		n += r.Count
		buckets[r.Within] += r.Count
		by[r.Channel] += r.Count
	}
	var ch ChangeCount
	for _, x := range t.Changes {
		ch.Changes += x.Changes
		ch.Reverted7d += x.Reverted7d
		ch.Matured += x.Matured
		ch.MaturedReverted7d += x.MaturedReverted7d
	}
	line(i18n.TIn(lg, "metrics.track.reverts", n, buckets["1h"], buckets["1d"], buckets["7d"], buckets["later"], counts(by),
		ch.Reverted7d, ch.Changes, pct(rate(ch.Reverted7d, ch.Changes)), ch.MaturedReverted7d, ch.Matured, pct(rate(ch.MaturedReverted7d, ch.Matured))))
	applied, rejected, undone := map[string]int{}, map[string]int{}, 0
	for _, r := range t.Cleanup {
		for _, it := range r.Items {
			if it.Applied > 0 {
				applied[it.Kind] += it.Applied
				if r.Reverted7d && it.Kind != memory.LearnCorrection { // 교정은 기억을 바꾸지 않아 되돌릴 것이 없다
					undone += it.Applied
				}
			}
			for reason, k := range it.Rejected {
				rejected[it.Kind+"/"+reason] += k
			}
		}
	}
	line(i18n.TIn(lg, "metrics.track.cleanup", len(t.Cleanup), counts(applied), counts(rejected), undone))
	line(i18n.TIn(lg, "metrics.track.bridge", t.Bridge.New, t.Bridge.Changed, ops[memory.WriteSave]))
	line(i18n.TIn(lg, "metrics.track.lines", t.Nudge.Shown, t.Nudge.Followed, t.Changed.Blocks, t.Changed.Changes, t.Changed.Reverted))
	in := t.Injection
	line(i18n.TIn(lg, "metrics.track.injection", in.SessionStarts, avg(in.SessionStartChars, in.SessionStarts), in.Prompts, avg(in.PromptChars, in.Prompts), in.Reinjections))
	s := t.Search
	line(i18n.TIn(lg, "metrics.track.recall", s.Recalled, s.Requests, s.Shown.Sure+s.Shown.Candidate, s.Shown.Candidate, s.Read.Sure+s.Read.Candidate, s.Read.Candidate))
	line(i18n.TIn(lg, "metrics.track.find", s.Finds, s.FindsEmpty, s.FindRank["1"], s.FindRank["2"], s.FindRank["3"], s.FindRank["4-8"], s.FindRank["9+"], s.Missed, s.UnlinkedGets))
}

// counts is "name n · …" in name order, "-" for none.
func counts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		name := k
		if name == "" {
			name = "?"
		}
		parts = append(parts, fmt.Sprintf("%s %d", name, m[k]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " · ")
}

func avg(sum, n int) int {
	if n == 0 {
		return 0
	}
	return sum / n
}
