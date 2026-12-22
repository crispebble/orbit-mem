package metrics

// 실사용 지표의 집계(계획 T10, 명세 F-10·AC-32·34). 쓰기·되돌리기는 원장에서, 주입·찾기·갈무리 줄·바뀐 것은 주입과 도구 사건에서,
// 다리·정리 보고는 지표 사건에서 센다. 날짜별 원자료를 먼저 만들고 기간 합은 그것을 더한 것이다. 수집이 켜져 있던 구간
// (memory.Store.MetricPeriods)의 사건과 원장 줄만 센다. /clear·압축으로 세션 id가 바뀌어도 읽은 위치 표의 사슬로 한 대화로
// 잇는다: MCP 서버는 옛 id를, 훅은 새 id를 쓴다. 재주입 판정만은 훅의 세션 키를 그대로 쓴다.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/hook/claudecode"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/transcript"
)

// revertDays is how soon an undo counts against a change.
const revertDays = 7

// stateLookbackDays is how many days before the period asked the events are read from. What a session had been
// given, recalled and shown decides what a later event counts as, so a day's numbers are the same whichever day
// the query starts on. A session resumed after more than this is judged from what the last stateLookbackDays show.
const stateLookbackDays = 7

// maxSessionHops bounds how many /clear and compaction links a session is followed back through.
const maxSessionHops = 16

// Tracking is the usage metrics (설정 metrics, 계획 T10): off, only Enabled is set.
type Tracking struct {
	Enabled bool                  `json:"enabled"`
	Periods []memory.MetricPeriod `json:"periods,omitempty"`
	Days    []Tally               `json:"days,omitempty"` // 날짜별 원자료(지표가 있는 날만)
	Total   *Tally                `json:"total,omitempty"`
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
	Redos     int             `json:"redos"`
	Auto      map[string]int  `json:"auto,omitempty"`
	Hosts     []HostCount     `json:"hosts,omitempty"`
}

// HostCount is the part of a day that hangs on one host's session ids.
type HostCount struct {
	Host          string `json:"host"`
	Linked        bool   `json:"linked"`
	Requests      int    `json:"requests"`
	Recalled      int    `json:"recalled"`
	Shown         Tiers  `json:"shown"`
	Read          Tiers  `json:"read"`
	NudgeShown    int    `json:"nudgeShown"`
	NudgeFollowed int    `json:"nudgeFollowed"`
	Missed        int    `json:"missed"`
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
	Unlinked int `json:"unlinked"`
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
	Unlinked     Tiers          `json:"unlinked"`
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
	periods  []memory.MetricPeriod
	parents  map[string]string // 세션 → /clear·압축으로 이어받은 앞 세션
	lines    map[string]memory.LedgerEntry
}

// period is the index of the collection period at (ms), or -1 when it was off then.
func (c *counter) period(at int64) int {
	for i, p := range c.periods {
		if p.Has(at) {
			return i
		}
	}
	return -1
}

// entry is the ledger line id, whether or not the collection was on when it was written.
func (c *counter) entry(id string) (memory.LedgerEntry, bool) {
	e, ok := c.lines[id]
	if !ok {
		var err error
		if e, err = c.s.LedgerEntry(id); err != nil {
			return e, false
		}
		c.lines[id] = e
	}
	return e, true
}

// line is the ledger line id, when it was written while the collection was on.
func (c *counter) line(id string) (memory.LedgerEntry, bool) {
	e, ok := c.entry(id)
	return e, ok && c.period(e.At) >= 0
}

// conversation is the session a session key belongs to: a subagent's key "<session>/<agent>" is its session, and a
// session that carries an earlier one on is that one, back to the first. A loop or more than maxSessionHops links
// leaves the session on its own.
func (c *counter) conversation(key string) string {
	start, _, _ := strings.Cut(key, "/")
	cur, seen := start, map[string]bool{start: true}
	for hops := 0; ; hops++ {
		p, ok := c.parents[cur]
		if !ok {
			return cur
		}
		if hops == maxSessionHops || seen[p] {
			return start
		}
		cur, seen[p] = p, true
	}
}

// standing says whether change e is undone now: its chain of undos (an undo, the undo of that undo, …) has an odd
// length. first is when it was first undone. The whole chain is read: an undo made while the collection was off is
// not counted as one, but the change it undid is undone all the same.
func (c *counter) standing(e memory.LedgerEntry) (reverted bool, first int64) {
	n := 0
	for seen := map[string]bool{}; e.RevertedBy != "" && !seen[e.RevertedBy]; n++ {
		seen[e.RevertedBy] = true
		u, ok := c.entry(e.RevertedBy)
		if !ok {
			break
		}
		if n == 0 {
			first = u.At
		}
		e = u
	}
	return n%2 == 1, first
}

// soon says whether change e is undone now and was first undone within revertDays of being made.
func (c *counter) soon(e memory.LedgerEntry) bool {
	reverted, first := c.standing(e)
	return reverted && first-e.At <= (revertDays*24*time.Hour).Milliseconds()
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

// ledger counts the writes, the changes, the upkeep and the undos, and gives the lines of the period and after,
// oldest first, that were written while the collection was on.
func (c *counter) ledger() ([]memory.LedgerEntry, error) {
	entries, err := c.s.Ledger(memory.LedgerFilter{FromMs: dayStart(c.from).UnixMilli()})
	if err != nil {
		return nil, err
	}
	slices.Reverse(entries)
	now := map[string]memory.Memory{}
	for _, e := range entries {
		c.lines[e.ID] = e
		ids := append(slices.Clone(e.Before.Created), e.Targets...)
		for _, id := range ids {
			if _, ok := now[id]; !ok {
				if m, err := c.s.Get(id); err == nil { // 영구 삭제한 기억은 세지 않는다
					now[id] = m
				}
			}
		}
	}
	// 「변경 뒤의 상태」는 다음 변경의 이전 상태라, 꺼져 있던 때의 줄도 함께 읽은 뒤에 거른다.
	for _, w := range memory.WriteEffects(entries, now) {
		if t := c.day(w.Day); t != nil && c.period(w.At) >= 0 {
			addWrite(t, WriteCount{Channel: w.Channel, Op: w.Op, Kind: w.Kind, Scope: w.Scope, Count: 1})
		}
	}
	var counted []memory.LedgerEntry
	matured := c.s.Now().AddDate(0, 0, -revertDays).UnixMilli()
	for _, e := range entries {
		if c.period(e.At) < 0 {
			continue
		}
		counted = append(counted, e)
		t := c.day(e.Day)
		switch {
		case t == nil || e.ProposalKind == memory.LedgerKindLab:
		case e.ProposalKind == memory.ChangeRevert:
			c.undo(t, e)
		case memory.HousekeepingChange(e.ProposalKind):
			if t.Auto == nil {
				t.Auto = map[string]int{}
			}
			t.Auto[e.ProposalKind]++
		default:
			n := ChangeCount{Channel: e.Channel, Changes: 1}
			if c.soon(e) {
				n.Reverted7d = 1
			}
			if e.At <= matured {
				n.Matured, n.MaturedReverted7d = 1, n.Reverted7d
			}
			addChange(t, n)
		}
	}
	return counted, nil
}

// undo counts the undo line e: the undo of a change, or (an even number of links down) the redo of one.
func (c *counter) undo(t *Tally, e memory.LedgerEntry) {
	root, depth := e, 0
	for seen := map[string]bool{}; root.ProposalKind == memory.ChangeRevert && root.RevertOf != "" && !seen[root.ID]; depth++ {
		seen[root.ID] = true
		prev, ok := c.entry(root.RevertOf)
		if !ok {
			return
		}
		root = prev // 세는 것은 e다: 사슬의 앞 줄이 꺼져 있던 때의 것이어도 되돌리기·다시 살리기로 센다
	}
	switch {
	case depth == 0:
	case depth%2 == 0:
		t.Redos++
	default:
		addRevert(t, RevertCount{Channel: root.Channel, Change: root.ProposalKind, Within: within(time.Duration(e.At-root.At) * time.Millisecond), Count: 1})
	}
}

// eventData is the fields of the injection, tool and metric events the tallies read.
type eventData struct {
	MemoryIDs  []string `json:"memoryIds"`
	Candidates []string `json:"candidates"`
	TitleIDs   []string `json:"titleIds"`
	// RecallTitles are the sure lines of the request recall given by their title alone: shown by the recall, no body.
	RecallTitles []string      `json:"recallTitleIds"`
	Chars        int           `json:"chars"`
	Nudge        bool          `json:"nudge"`
	ChangeIDs    []string      `json:"changeIds"`
	IDs          []string      `json:"ids"`
	OK           *bool         `json:"ok"`
	New          int           `json:"new"`
	Changed      int           `json:"changed"`
	Run          string        `json:"run"`
	ChangeID     string        `json:"changeId"`
	Items        []CleanupItem `json:"items"`
}

// shownMemory is what the request recall showed one session.
type shownMemory struct {
	day, host string
	candidate bool
	read      bool
}

// sessionLog is what the tallies follow of one conversation through its events.
type sessionLog struct {
	host     string
	injected map[string]bool         // 어떤 주입으로든(제목만이어도) 들어간 기억
	recalled map[string]*shownMemory // 요청 회상이 보인 기억
	found    map[string]int          // 마지막 memory_find가 낸 순위(읽히면 지운다)
	missed   map[string]bool
}

// cleanupCalls follows the learning cleanup of each conversation. The cleanup agent is a subagent, so its finds and
// reads carry the session of the conversation that started it: from the material call to the done call they are
// not the conversation's. An agent that dies never calls done, so the span ends at the latest when the ticket
// expires (memory.LearnRunTTL from a moment no later than the material call). The conversation's own finds and
// reads made inside the span are left out too; the events do not tell the two apart.
type cleanupCalls map[string]int64 // 대화 → 빼기가 끝나는 시각(ms)

// skip notes the learning calls and says whether e is a find or a read made inside a cleanup.
func (k cleanupCalls) skip(e memory.Event, conv string, ok bool) bool {
	if e.Session == "" {
		return false
	}
	switch e.Kind {
	case memory.EventToolPrefix + "memory_learn_material":
		if ok {
			k[conv] = e.At + memory.LearnRunTTL.Milliseconds()
		}
	case memory.EventToolPrefix + "memory_learn_done":
		delete(k, conv)
	case memory.EventToolPrefix + "memory_find", memory.EventToolPrefix + "memory_get":
		return e.At < k[conv]
	}
	return false
}

// joinable says whether a tool call's session can be matched with the hooks' session: the MCP server makes up its
// own id when the host gave none.
func joinable(session string) bool {
	return session != "" && !strings.HasPrefix(session, mcpserver.RunSessionPrefix)
}

// hostOf is the HostCount of host in t, made when there is none.
func hostOf(t *Tally, host string, linked bool) *HostCount {
	for i := range t.Hosts {
		if t.Hosts[i].Host == host {
			return &t.Hosts[i]
		}
	}
	t.Hosts = append(t.Hosts, HostCount{Host: host, Linked: linked})
	return &t.Hosts[len(t.Hosts)-1]
}

func (t *Tiers) count(candidate bool) {
	if candidate {
		t.Candidate++
	} else {
		t.Sure++
	}
}

// without is ids less those in out.
func without(ids []string, out ...[]string) []string {
	var left []string
	for _, id := range ids {
		if !slices.ContainsFunc(out, func(o []string) bool { return slices.Contains(o, id) }) {
			left = append(left, id)
		}
	}
	return left
}

// linkedHosts are the hosts whose tool calls carry a session, so that reads and follow-ups can be joined to what
// was shown. Claude Code always gives one. All tool events tell it, not only those of the period asked.
func (c *counter) linkedHosts() (map[string]bool, error) {
	hosts, err := c.s.LinkedHosts(c.periods, mcpserver.RunSessionPrefix)
	if err != nil {
		return nil, err
	}
	linked := map[string]bool{claudecode.Host: true}
	for _, h := range hosts {
		linked[h] = true
	}
	return linked, nil
}

// events counts the injections, the recall and find use, the lines shown and the metric events. ledger are the
// lines counted. It reads from stateLookbackDays before the period: every event shapes what is known of its
// session, and only those of a day in the period (c.day) are counted.
func (c *counter) events(ledger []memory.LedgerEntry) error {
	from := dayStart(c.from).AddDate(0, 0, -stateLookbackDays).Format("2006-01-02")
	all, err := c.s.Events(memory.EventFilter{FromDay: from, ToDay: "9999-12-31"})
	if err != nil {
		return err
	}
	var evs []memory.Event
	for _, e := range all {
		if c.period(e.At) >= 0 {
			evs = append(evs, e)
		}
	}
	linkedHosts, err := c.linkedHosts()
	if err != nil {
		return err
	}
	sessions := map[string]*sessionLog{}
	of := func(conv string) *sessionLog {
		l := sessions[conv]
		if l == nil {
			l = &sessionLog{injected: map[string]bool{}, recalled: map[string]*shownMemory{}, found: map[string]int{}, missed: map[string]bool{}}
			sessions[conv] = l
		}
		return l
	}
	// 훅의 세션 키 → 본문까지 들어간 기억(압축·clear로 비운다): 재주입 판정. 값은 세션 시작 뒤에도 준 적이 있는가다: 세션 시작의
	// 핵심 규칙을 도구 직전에 한 번 더 주는 것은 정해진 동작이라 재주입이 아니다.
	given := map[string]map[string]bool{}
	// give notes what an injection put in: ids all it named, body those given with their words. count says whether
	// a body given again is a re-injection (t nil: outside the period asked).
	give := func(e memory.Event, ids, body []string, t *Tally, count bool) {
		if e.Session == "" {
			return
		}
		l := of(c.conversation(e.Session))
		l.host = e.Host
		for _, id := range ids {
			l.injected[id] = true
		}
		if given[e.Session] == nil {
			given[e.Session] = map[string]bool{}
		}
		for _, id := range body {
			later, was := given[e.Session][id]
			if was && (later || e.Kind != memory.EventInjectTool) && t != nil && count {
				t.Injection.Reinjections++
			}
			given[e.Session][id] = later || e.Kind != memory.EventInjectSessionStart
		}
	}
	changedShown := map[string]int64{} // 보인 변경 → 처음 보인 시각
	changedDay := map[string]string{}
	showChanges := func(e memory.Event, ids []string, t *Tally) {
		if len(ids) == 0 {
			return
		}
		if t != nil {
			t.Changed.Blocks++
			t.Changed.Changes += len(ids)
		}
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
		linked := linkedHosts[e.Host]
		h := hostOf(t, e.Host, linked)
		t.Nudge.Shown++
		h.NudgeShown++
		if !linked {
			t.Nudge.Unlinked++
			return
		}
		conv := c.conversation(e.Session)
		for _, l := range ledger {
			if l.Session != "" && l.At >= e.At && c.conversation(l.Session) == conv &&
				(l.ProposalKind == memory.ChangeSave || l.ProposalKind == memory.ChangeSupersede || l.ProposalKind == memory.ChangeUpdate) {
				t.Nudge.Followed++
				h.NudgeFollowed++
				return
			}
		}
	}
	cleanup := cleanupCalls{}
	period := -1
	for _, e := range evs {
		if p := c.period(e.At); p != period { // 꺼져 있던 사이의 압축·주입은 모른다: 앞 구간의 것과 견주지 않는다
			period = p
			given = map[string]map[string]bool{}
			for _, l := range sessions {
				l.found = map[string]int{}
			}
		}
		var d eventData
		_ = json.Unmarshal(e.Data, &d)
		t := c.day(e.Day)
		ok := d.OK == nil || *d.OK
		if cleanup.skip(e, c.conversation(e.Session), ok) {
			continue
		}
		switch e.Kind {
		case memory.EventInjectSessionStart:
			if t != nil {
				t.Injection.SessionStarts++
				t.Injection.SessionStartChars += d.Chars
			}
			// 재개는 저장한 묶음을 그대로 돌려주므로 세션 시작은 재주입으로 세지 않는다
			give(e, d.MemoryIDs, without(d.MemoryIDs, d.TitleIDs), t, false)
			showChanges(e, d.ChangeIDs, t)
		case memory.EventInjectTool, memory.EventInjectSubagent:
			give(e, d.MemoryIDs, without(d.MemoryIDs, d.TitleIDs), t, true)
		case memory.EventInjectPrompt:
			ids := append(slices.Clone(d.MemoryIDs), without(d.Candidates, d.MemoryIDs)...)
			give(e, ids, without(ids, d.TitleIDs, d.Candidates, d.RecallTitles), t, true)
			if d.Nudge {
				nudge(e, t)
			}
			// 정정·새 기억 줄(제목만)은 회상이 아니다. 후보 줄은 제목만이어도 회상이다.
			recall := without(ids, without(d.TitleIDs, d.Candidates))
			linked := linkedHosts[e.Host]
			var h *HostCount
			if t != nil {
				h = hostOf(t, e.Host, linked)
				t.Injection.Prompts++
				t.Injection.PromptChars += d.Chars
				t.Search.Requests++
				h.Requests++
				if len(recall) > 0 {
					t.Search.Recalled++
					h.Recalled++
				}
			}
			l := of(c.conversation(e.Session))
			for _, id := range recall {
				if l.recalled[id] != nil {
					continue
				}
				m := &shownMemory{day: e.Day, host: e.Host, candidate: slices.Contains(d.Candidates, id)}
				l.recalled[id] = m
				if t == nil {
					continue
				}
				t.Search.Shown.count(m.candidate)
				h.Shown.count(m.candidate)
				if !linked {
					t.Search.Unlinked.count(m.candidate)
				}
			}
		case memory.EventToolPrefix + "memory_find":
			if !ok {
				continue
			}
			if t != nil {
				t.Search.Finds++
				if len(d.IDs) == 0 {
					t.Search.FindsEmpty++
				}
			}
			if joinable(e.Session) {
				l := of(c.conversation(e.Session))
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
			l := of(c.conversation(e.Session))
			for _, id := range d.IDs {
				if m := l.recalled[id]; m != nil && !m.read && linkedHosts[m.host] {
					m.read = true
					if day := c.day(m.day); day != nil { // 보인 날에 센다: 같은 날의 보인 수와 견준다
						day.Search.Read.count(m.candidate)
						hostOf(day, m.host, true).Read.count(m.candidate)
					}
				}
				rank, was := l.found[id]
				if !was {
					continue
				}
				delete(l.found, id)
				missed := !l.injected[id] && !l.missed[id]
				if missed {
					l.missed[id] = true
				}
				if t == nil {
					continue
				}
				if t.Search.FindRank == nil {
					t.Search.FindRank = map[string]int{}
				}
				t.Search.FindRank[rankBucket(rank)]++
				if missed {
					t.Search.Missed++
					host := l.host
					if host == "" {
						host = e.Host
					}
					hostOf(t, host, true).Missed++
				}
			}
		case memory.EventMetricReset:
			for key := range given {
				if base, _, _ := strings.Cut(key, "/"); base == e.Session {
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
			if l, ok := c.line(d.ChangeID); ok {
				r.Reverted7d = c.soon(l)
			}
			t.Cleanup = append(t.Cleanup, r)
		}
	}
	for id, at := range changedShown {
		l, err := c.s.LedgerEntry(id)
		if err != nil {
			continue
		}
		if reverted, first := c.standing(l); reverted && first >= at {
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
	parents, err := s.SessionParents(transcript.FollowVias())
	if err != nil {
		return Tracking{}, err
	}
	c := &counter{s: s, from: from, to: to, days: map[string]*Tally{}, periods: s.MetricPeriods(), parents: parents, lines: map[string]memory.LedgerEntry{}}
	ledger, err := c.ledger()
	if err != nil {
		return Tracking{}, err
	}
	if err := c.events(ledger); err != nil {
		return Tracking{}, err
	}
	out := Tracking{Enabled: true, Periods: c.periods, Total: &Tally{}}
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
	t.Nudge.Unlinked += d.Nudge.Unlinked
	t.Redos += d.Redos
	for k, v := range d.Auto {
		if t.Auto == nil {
			t.Auto = map[string]int{}
		}
		t.Auto[k] += v
	}
	for _, h := range d.Hosts {
		x := hostOf(t, h.Host, h.Linked)
		x.Linked = x.Linked || h.Linked
		x.Requests += h.Requests
		x.Recalled += h.Recalled
		x.Shown.Sure += h.Shown.Sure
		x.Shown.Candidate += h.Shown.Candidate
		x.Read.Sure += h.Read.Sure
		x.Read.Candidate += h.Read.Candidate
		x.NudgeShown += h.NudgeShown
		x.NudgeFollowed += h.NudgeFollowed
		x.Missed += h.Missed
	}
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
	a.Unlinked.Sure += b.Unlinked.Sure
	a.Unlinked.Candidate += b.Unlinked.Candidate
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
	channel := map[string]ChangeCount{}
	for _, x := range t.Changes {
		channel[x.Channel] = x
	}
	ratio := func(matured bool) []any {
		var out []any
		for _, name := range []string{memory.ChannelConversation, memory.ChannelLearnReport, memory.ChannelCLI} {
			x := channel[name]
			if matured {
				out = append(out, x.MaturedReverted7d, x.Matured)
			} else {
				out = append(out, x.Reverted7d, x.Changes)
			}
		}
		return out
	}
	line(i18n.TIn(lg, "metrics.track.reverts", n, buckets["1h"], buckets["1d"], buckets["7d"], buckets["later"], counts(by), t.Redos))
	all, old := ratio(false), ratio(true)
	line(i18n.TIn(lg, "metrics.track.ratio", all[0], all[1], all[2], all[3], all[4], all[5], old[0], old[1], old[2], old[3], old[4], old[5]))
	auto := 0
	for _, k := range t.Auto {
		auto += k
	}
	line(i18n.TIn(lg, "metrics.track.auto", auto, counts(t.Auto)))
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
	line(i18n.TIn(lg, "metrics.track.lines", t.Nudge.Shown, t.Nudge.Followed, t.Nudge.Shown-t.Nudge.Unlinked, t.Changed.Blocks, t.Changed.Changes, t.Changed.Reverted))
	in := t.Injection
	line(i18n.TIn(lg, "metrics.track.injection", in.SessionStarts, avg(in.SessionStartChars, in.SessionStarts), in.Prompts, avg(in.PromptChars, in.Prompts), in.Reinjections))
	s := t.Search
	line(i18n.TIn(lg, "metrics.track.recall", s.Recalled, s.Requests, s.Shown.Sure+s.Shown.Candidate, s.Shown.Candidate,
		s.Read.Sure+s.Read.Candidate, s.Shown.Sure+s.Shown.Candidate-s.Unlinked.Sure-s.Unlinked.Candidate, s.Read.Candidate, s.Shown.Candidate-s.Unlinked.Candidate))
	if unlinked := s.Unlinked.Sure + s.Unlinked.Candidate; unlinked+t.Nudge.Unlinked > 0 {
		line(i18n.TIn(lg, "metrics.track.unlinked", unlinked, t.Nudge.Unlinked))
	}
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
