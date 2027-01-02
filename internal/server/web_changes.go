package server

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
)

// 바뀐 것(/changes)과 바뀐 것 하나(/changes/{change}/{id}). 읽기만 한다.
//
// 지키는 것:
//   - 화면과 메뉴의 수는 같은 함수(ledger.rows)로 줄을 만든다. 수를 따로 세면 화면과 어긋난다. 제목 옆의 수는 메뉴의 수다.
//   - 첫 변경은 한 묶음에 한 번 나온다. 쪽은 첫 쪽을 연 때의 마지막 줄(through)까지로 묶고, 되돌림의 상태는 지금 것이다.
//   - 완전히 지운 기억은 글과 제목을 내지 않고 여는 링크도 두지 않는다. 줄의 링크는 지금 있는 기억으로만 간다.
//   - 주소에는 id와 정해 둔 말만 싣는다(changesQuery). 찾는 말과 폴더 경로는 없다.

// channelWeb is memory.ChannelWeb. 그 이름은 웹의 쓰는 이를 만드는 spaces.go만 부른다.
const channelWeb = "web"

const (
	groupsPerPage = 20
	rowsShown     = 8 // 묶음에서 접지 않고 보이는 줄
	listAround    = 8 // 목록의 바뀐 곳 둘레에 남기는 낱말
	menuPeriod    = 7 * 24 * time.Hour
)

// changesQuery is what an address asks the changes for. The zero value is the first page as it opens.
type changesQuery struct {
	Type    string // memview.RowKind, 비면 모든 종류
	From    string // 연결의 기기 id나 "web", 비면 모든 곳
	Through string // 첫 쪽을 연 때의 마지막 원장 줄
	After   string // 앞쪽 마지막 묶음의 ID
	Split   string // 두 글을 여는 기억
}

var fromForm = regexp.MustCompile(`^[0-9A-Za-z_-]{1,64}$`) // 연결의 기기 id와 "web"

var rowKinds = []memview.RowKind{memview.RowSaved, memview.RowEdited, memview.RowReplaced, memview.RowMerged, memview.RowRemoved}

func validRowKind(s string) bool { return slices.Contains(rowKinds, memview.RowKind(s)) }

// changesQueryOf reads the query of an address. 모르는 값은 없는 것으로 본다.
func changesQueryOf(v url.Values) changesQuery {
	pick := func(name string, valid func(string) bool) string {
		if s := v.Get(name); valid(s) {
			return s
		}
		return ""
	}
	return changesQuery{
		Type:    pick("type", validRowKind),
		From:    pick("from", fromForm.MatchString),
		Through: pick("through", memory.ValidOp),
		After:   pick("after", memory.ValidOp),
		Split:   pick("split", memory.ValidMemoryID),
	}
}

// href is path with the filters and the page of q. Split is not one of them: a link sets it by itself.
func (q changesQuery) href(path string) string {
	v := url.Values{}
	set := func(name, value string) {
		if value != "" {
			v.Set(name, value)
		}
	}
	set("type", q.Type)
	set("from", q.From)
	if q.After != "" {
		set("through", q.Through)
		set("after", q.After)
	}
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

// ledger is the ledger of one store as the pages group it.
type ledger struct {
	heads     []memory.LedgerHead
	standings map[string]memory.ChangeStanding
	head      map[string]memory.LedgerHead // id → 줄
}

func ledgerOf(st *memory.Store) (ledger, error) {
	heads, err := st.LedgerHeads()
	if err != nil {
		return ledger{}, err
	}
	l := ledger{heads: heads, standings: memory.Standings(heads), head: map[string]memory.LedgerHead{}}
	for _, h := range heads {
		l.head[h.ID] = h
	}
	return l, nil
}

// groupRows are the rows of one group that a page keeps, with the lines they came from.
type groupRows struct {
	group memview.Group
	rows  []memview.Row
}

// rows makes the rows of groups. changes are their first changes that only says which to take (nil takes all); a row
// that keep refuses is left out, and a group with none is not returned. lines gets every line read, by id.
// 되돌리기 단추(T13)도 같은 차례(Held, Rows, Fold)를 써야 화면과 같은 것을 다룬다.
func (l ledger) rows(st *memory.Store, groups []memview.Group, only func(id string) bool, keep func(memview.Row) bool,
	lines map[string]memory.LedgerChange, say memview.Say) ([]groupRows, error) {
	var ids []string
	for _, g := range groups {
		for _, id := range g.Changes {
			if only == nil || only(id) {
				ids = append(ids, id)
			}
		}
	}
	read, err := st.LedgerChanges(ids)
	if err != nil {
		return nil, err
	}
	for _, c := range read {
		lines[c.ID] = c
	}
	var out []groupRows
	for _, g := range groups {
		var rows []memview.Row
		for _, id := range g.Changes {
			c, ok := lines[id]
			if !ok || only != nil && !only(id) {
				continue
			}
			for _, r := range memview.Rows(memview.Held(c, l.standings[id], g), l.standings[id], say) {
				if keep == nil || keep(r) {
					rows = append(rows, r)
				}
			}
		}
		if rows = memview.Fold(rows, say); len(rows) > 0 {
			out = append(out, groupRows{g, rows})
		}
	}
	return out, nil
}

// recentRows is the number of rows the changes of the last menuPeriod have, as the page shows them.
func (l ledger) recentRows(st *memory.Store, now time.Time, say memview.Say) (int, error) {
	since := now.Add(-menuPeriod).UnixMilli()
	groups := memview.Groups(l.heads, now.Location())
	if i := slices.IndexFunc(groups, func(g memview.Group) bool { return g.At < since }); i >= 0 { // 새것부터다
		groups = groups[:i]
	}
	found, err := l.rows(st, groups, func(id string) bool { return l.head[id].At >= since }, nil, map[string]memory.LedgerChange{}, say)
	n := 0
	for _, g := range found {
		n += len(g.rows)
	}
	return n, err
}

// menuCounts are the numbers beside the changes in the menu of who is logged in with token: the rows of the last seven
// days and the memories with split texts. Both are 0 when the memories cannot be read.
func (s *Server) menuCounts(token string) (recent, splits int) {
	err := s.spaces.readOwn(token, func(st *memory.Store) error {
		l, err := ledgerOf(st)
		if err != nil {
			return err
		}
		marks, err := st.OpenSplits(nil)
		if err != nil {
			return err
		}
		// 글을 내지 않으니 어느 언어든 수는 같다.
		recent, err = l.recentRows(st, s.accounts.Now(), func(key string, _ ...any) string { return key })
		splits = len(marks)
		return err
	})
	if err != nil {
		if !errors.Is(err, ErrNoSession) {
			s.logMemories(err)
		}
		return 0, 0
	}
	return recent, splits
}

// changesData is what changes.html shows.
type changesData struct {
	Start    *startData // 기억도 변경도 없는 계정: 다른 것은 비어 있다
	Show     string     // 좁은 화면이 보이는 칸: "list" 또는 "memory"
	Places   []placeLink
	Recent   int // 제목 옆의 수(메뉴의 수). 거르면 0
	ListHref string
	Types    []choiceLink
	Froms    []choiceLink
	Filtered bool // 거른다
	Splits   []splitRow
	Groups   []changeGroup
	Older    string // 다음 쪽. 없으면 빈 값
	Newest   string // 첫 쪽으로. 첫 쪽이면 빈 값
	Empty    bool   // 보일 것이 없다
	Memory   *memoryData
}

type choiceLink struct {
	Href, Text string
	On         bool
}

type splitRow struct {
	ID, Href, Title, Why string
	Current, First       bool
}

type changeGroup struct {
	Icon, Who, When string
	Rows, Rest      []changeRow // Rest는 접어 둔다
	Open            bool        // 접어 둔 것에 연 줄이 있다
}

type changeRow struct {
	ID, Href, Icon string // Href가 비면 열 것이 없는 줄이다
	Title          string
	Own            bool // Title이 기억의 글이다
	Kind           string
	Text           string // 줄의 글. Title이 그 글이면 비어 있다
	Reason         string // 치운 까닭(저장된 언어)
	Words          []memview.Piece
	Excerpt        []piece
	Outside        string // 바깥에서 온 글이라는 표시
	Off            bool
	Current, First bool
	Changes        string // 줄이 담은 첫 변경들
	change, memory string // Href가 여는 변경과 기억
}

// changeView is what the memory pane says of the change it was opened from.
type changeView struct {
	TitleDiff, BodyDiff []memview.Piece
}

// splitView is the two texts of a memory with split texts.
type splitView struct {
	Lead  string
	Sides []splitSide
	More  string
}

type splitSide struct {
	Icon, Name, When, Source string
	Now                      bool
	Title, Body              []memview.Piece
}

func (s *Server) changesPage(w http.ResponseWriter, r *http.Request, id Identity) {
	v, err := s.changesView(r, id.User, changesQueryOf(r.URL.Query()), "", "")
	s.answerChanges(w, r, v, err)
}

// oneChange is one change of one memory beside the changes.
func (s *Server) oneChange(w http.ResponseWriter, r *http.Request, id Identity) {
	change, mid := r.PathValue("change"), r.PathValue("id")
	var v *view
	err := memory.ErrNotFound
	if memory.ValidOp(change) && memory.ValidMemoryID(mid) {
		v, err = s.changesView(r, id.User, changesQueryOf(r.URL.Query()), change, mid)
	}
	s.answerChanges(w, r, v, err)
}

func (s *Server) answerChanges(w http.ResponseWriter, r *http.Request, v *view, err error) {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		s.titledProblem(w, r, http.StatusNotFound, "web.problem.title", "web.memory.missing", problemData{"/changes", "web.memory.changes.back"})
	case err != nil:
		s.memoryProblem(w, r, err)
	default:
		s.show(w, http.StatusOK, "changes", v)
	}
}

// changesView is the page of changes that q asks for, with the memory mid of the change change open beside it. Without
// one the first row that has a memory is beside it, or the split texts of q.Split.
func (s *Server) changesView(r *http.Request, user string, q changesQuery, change, mid string) (*view, error) {
	token := s.sessionToken(r)
	u, err := s.accounts.Session(token)
	if err != nil {
		return nil, err
	}
	devices, err := s.accounts.Devices(user)
	if err != nil {
		return nil, err
	}
	pairs, err := s.accounts.ProductPairs(user)
	if err != nil {
		return nil, err
	}
	v := newView(r, "web.menu.changes")
	p := &changesPager{memoriesPager: memoriesPager{say: v.T, view: v, now: s.accounts.Now(), devices: map[string]Device{}, d: &memoriesData{}},
		q: q, change: change, mid: mid, c: &changesData{Show: "list"}}
	names := map[string]string{}
	for _, d := range devices {
		p.devices[d.ID], names[d.ID] = d, d.Name
	}
	err = s.spaces.readOwn(token, func(st *memory.Store) error {
		all, err := st.List()
		if err != nil {
			return err
		}
		l, err := ledgerOf(st)
		if err != nil {
			return err
		}
		if len(all) == 0 && len(l.heads) == 0 && change == "" {
			start := s.start()
			p.c.Start = &start
			return nil
		}
		p.place(u.Space, all, pairs, names)
		p.c.Places = p.d.Places
		return p.fill(st, l)
	})
	if err != nil {
		return nil, err
	}
	if p.c.Memory != nil && change+q.Split != "" {
		v.Title = p.c.Memory.Title
	}
	v.Data = p.c
	return v, nil
}

// changesPager makes a changesData of one store.
type changesPager struct {
	memoriesPager
	q           changesQuery
	change, mid string // 연 줄. 비면 연 것이 없다
	c           *changesData
	lines       map[string]memory.LedgerChange
}

func (p *changesPager) fill(st *memory.Store, l ledger) error {
	// through까지로 묶는다. 그 줄이 없으면 첫 쪽이다.
	through := slices.IndexFunc(l.heads, func(h memory.LedgerHead) bool { return h.ID == p.q.Through })
	if through < 0 {
		through, p.q.After, p.q.Through = len(l.heads)-1, "", ""
		if through >= 0 {
			p.q.Through = l.heads[through].ID
		}
	}
	groups := memview.Groups(l.heads[:through+1], p.now.Location())
	p.choose(l)
	var err error
	if p.splits, err = st.OpenSplits(nil); err != nil {
		return err
	}
	p.lines = map[string]memory.LedgerChange{}
	page, more, err := p.page(st, l, groups)
	if err != nil {
		return err
	}
	c := p.c
	c.ListHref = p.q.href("/changes")
	c.Filtered = p.q.Type != "" || p.q.From != ""
	if p.q.After != "" {
		first := p.q
		first.After = ""
		c.Newest = first.href("/changes")
	} else if !c.Filtered {
		p.splitRows()
	}
	if !c.Filtered && p.view.Menu != nil {
		c.Recent = p.view.Menu.Recent // 메뉴의 수를 다시 세지 않는다: 원장이 크면 그만큼 느리다
	}
	if more {
		next := p.q
		next.After = page[len(page)-1].group.ID
		c.Older = next.href("/changes")
	}
	for _, g := range page {
		c.Groups = append(c.Groups, p.changeGroup(l, g))
	}
	c.Empty = len(c.Groups) == 0 && len(c.Splits) == 0
	return p.open(st, l)
}

// page are the groups of the page with their rows, and whether more follow them.
func (p *changesPager) page(st *memory.Store, l ledger, groups []memview.Group) (out []groupRows, more bool, err error) {
	matches := func(h memory.LedgerHead) bool {
		if p.q.From == channelWeb {
			return h.Channel == channelWeb
		}
		return memory.ConnectionDevice(h.Connection) == p.q.From
	}
	keep := func(r memview.Row) bool {
		return (p.q.Type == "" || string(r.Kind) == p.q.Type) && (p.q.From == "" || matches(l.head[r.Change]))
	}
	left := memview.Page(groups, p.q.After, 0)
	if p.q.From != "" {
		left = slices.DeleteFunc(slices.Clone(left), func(g memview.Group) bool {
			return !slices.ContainsFunc(g.Changes, func(id string) bool { return matches(l.head[id]) })
		})
	}
	// 거르면 줄이 남는 묶음이 드물 수 있어 읽는 묶음을 늘려 간다: 한 번 읽을 때마다 원장의 머리를 다시 읽는다.
	for size := groupsPerPage + 1; len(left) > 0 && len(out) <= groupsPerPage; size *= 4 {
		batch := left[:min(size, len(left))]
		left = left[len(batch):]
		found, err := l.rows(st, batch, nil, keep, p.lines, p.say)
		if err != nil {
			return nil, false, err
		}
		out = append(out, found...)
	}
	if len(out) > groupsPerPage {
		return out[:groupsPerPage], true, nil
	}
	return out, false, nil
}

// choose makes the buttons of the filters. 어느 연결은 원장에 나온 것만 고를 수 있다: 모르는 값은 버린다.
func (p *changesPager) choose(l ledger) {
	var froms []string
	for _, h := range l.heads {
		from := memory.ConnectionDevice(h.Connection)
		if h.Channel == channelWeb {
			from = channelWeb
		}
		if from != "" && !slices.Contains(froms, from) {
			froms = append(froms, from)
		}
	}
	name := func(from string) string {
		if from == channelWeb {
			return p.say("web.memory.who.web")
		}
		return cmp.Or(p.devices[from].Name, p.say("web.memory.from.unknown"))
	}
	if !slices.Contains(froms, p.q.From) {
		p.q.From = ""
	}
	link := func(q changesQuery, text string, on bool) choiceLink {
		q.Through, q.After = "", ""
		return choiceLink{q.href("/changes"), text, on}
	}
	q := p.q
	q.Type = ""
	p.c.Types = []choiceLink{link(q, p.say("web.memory.type.all"), p.q.Type == "")}
	for _, k := range rowKinds {
		q.Type = string(k)
		p.c.Types = append(p.c.Types, link(q, kindOfRow(p.say, k), p.q.Type == string(k)))
	}
	q = p.q
	q.From = ""
	p.c.Froms = []choiceLink{link(q, p.say("web.memory.from.all"), p.q.From == "")}
	slices.SortStableFunc(froms, func(a, b string) int { return cmp.Compare(name(a), name(b)) })
	for _, from := range froms {
		q.From = from
		p.c.Froms = append(p.c.Froms, link(q, name(from), p.q.From == from))
	}
}

func kindOfRow(say memview.Say, k memview.RowKind) string {
	switch k {
	case memview.RowSaved:
		return say("web.memory.type.saved")
	case memview.RowReplaced:
		return say("web.memory.type.replaced")
	case memview.RowMerged:
		return say("web.memory.type.merged")
	case memview.RowRemoved:
		return say("web.memory.type.removed")
	}
	if k == memview.RowImported {
		return say("web.memory.type.imported")
	}
	return say("web.memory.type.edited")
}

// rowIcon is the icon of a row (memory.html의 "micon").
func rowIcon(k memview.RowKind) string {
	switch k {
	case memview.RowRemoved:
		return "remove"
	case memview.RowImported:
		return "saved"
	}
	return string(k)
}

// groupHead is the icon and the name of who made the group.
func (p *changesPager) groupHead(g memview.Group) (icon, who string) {
	device := p.devices[memory.ConnectionDevice(g.Connection)]
	switch {
	case g.By == memview.ByUnknown:
		return "fact", p.say("web.memory.head.unknown")
	case g.Channel == channelWeb:
		return "account", p.say("web.memory.head.web")
	case g.Channel == memory.ChannelCLI && device.Name != "":
		return "laptop", p.say("web.memory.head.terminal", device.Name)
	case g.Channel == memory.ChannelCLI:
		return "laptop", p.say("web.memory.head.terminal_alone")
	}
	icon = "laptop"
	if device.Kind == KindApp {
		icon = "chat"
	}
	who = p.writer(&memory.LedgerChange{LedgerEntry: memory.LedgerEntry{Channel: g.Channel, Connection: g.Connection, Host: g.Host}})
	switch {
	case who == "":
		return "fact", p.say("web.memory.head.unknown")
	case strings.Contains(g.Session, "/"): // 서브에이전트의 세션 키는 <세션>/<agent>다
		who = p.say("web.memory.head.subagent", who)
	}
	return icon, who
}

// undone says who took the change back and when.
func (p *changesPager) undone(by memory.LedgerHead) string {
	who := p.writer(&memory.LedgerChange{LedgerEntry: memory.LedgerEntry{Channel: by.Channel, Connection: by.Connection, Host: by.Host}})
	return p.sentence(by.At, who, p.say("web.memory.did.reverted"))
}

// rowHref is the address of the change of r, "" for a row with no one memory to open: one of several memories, one
// that is gone and one that names none.
func (p *changesPager) rowHref(r memview.Row) string {
	if _, ok := p.byID[r.Memory]; !ok || r.Gone || r.Count > 1 {
		return ""
	}
	return p.q.href("/changes/" + r.Change + "/" + r.Memory)
}

func (p *changesPager) row(r memview.Row) changeRow {
	if r.Lookup {
		m, found := p.byID[r.Memory]
		r = memview.LookedUp(r, m.Title, found, p.say)
	}
	out := changeRow{Href: p.rowHref(r), Icon: rowIcon(r.Kind), Title: r.Title, Own: true, Kind: kindOfRow(p.say, r.Kind), Text: r.Text,
		Off: r.Reverted, Changes: strings.Join(r.Changes, " ")}
	m, here := p.byID[r.Memory]
	// 한 기억의 줄인데 제목을 남기지 않은 것(연결 하나를 옮겨 온 줄)은 줄의 글이 제목이다.
	if out.Title == "" {
		out.Title, out.Text, out.Own = r.Text, "", false
	}
	if out.Href != "" {
		out.ID, out.change, out.memory = "ch-"+r.Change+"-"+r.Memory, r.Change, r.Memory
		out.Current = r.Change == p.change && r.Memory == p.mid
	}
	if here && !r.Gone && r.Count == 1 && memory.Untrusted(m.Trust) {
		out.Outside = p.say("web.memory.tag.outside")
	}
	switch {
	case r.Reverted:
		out.Kind, out.Text = p.say("web.memory.undone"), p.undone(*r.By)
	case r.Kind == memview.RowEdited && r.Words != nil:
		out.Words, out.Text = memview.Around(r.Words, listAround), ""
	case r.Kind == memview.RowSaved && out.Href != "":
		if after, ok := p.lines[r.Change].After[r.Memory]; ok {
			out.Excerpt, out.Text = excerpt(after.Body, nil), ""
		}
	case r.Kind == memview.RowRemoved && r.Reason != "":
		out.Reason, out.Text = r.Reason, ""
	}
	return out
}

func (p *changesPager) changeGroup(l ledger, g groupRows) changeGroup {
	icon, who := p.groupHead(g.group)
	out := changeGroup{Icon: icon, Who: who, When: p.when(g.group.At)}
	for i, r := range g.rows {
		row := p.row(r)
		if i < rowsShown {
			out.Rows = append(out.Rows, row)
		} else {
			out.Rest = append(out.Rest, row)
			out.Open = out.Open || row.Current
		}
	}
	return out
}

// textName is the name of the connection that wrote one of two texts.
func (p *changesPager) textName(t memory.OtherText) (icon, name string) {
	device := p.devices[memory.ConnectionDevice(t.Connection)]
	switch {
	case device.Name != "" && device.Kind == KindApp:
		return "chat", device.Name
	case device.Name != "":
		return "laptop", device.Name
	case strings.HasPrefix(t.Connection, channelWeb+":"): // 웹의 연결(memory.WebConnection)
		return "account", p.say("web.memory.who.web")
	}
	return "fact", p.say("web.memory.split.unknown")
}

func (p *changesPager) splitRows() {
	type found struct {
		m memory.Memory
		s memory.Split
	}
	var out []found
	for id, marks := range p.splits {
		if m, ok := p.byID[id]; ok && len(marks) > 0 {
			out = append(out, found{m, marks[0]})
		}
	}
	slices.SortFunc(out, func(a, b found) int { return cmp.Or(cmp.Compare(b.s.At, a.s.At), cmp.Compare(a.m.ID, b.m.ID)) })
	for _, f := range out {
		_, now := p.textName(f.s.Now)
		_, lost := p.textName(f.s.Lost)
		why := p.say("web.memory.split.why", now, lost)
		if now == lost {
			why = p.say("web.memory.split.why_alone")
		}
		p.c.Splits = append(p.c.Splits, splitRow{ID: f.m.ID, Href: "/changes?split=" + f.m.ID, Title: f.m.Title, Why: why, Current: f.m.ID == p.q.Split})
	}
}

// splitTexts are the two texts of the newest mark of the memory id, with the words that differ marked.
func (p *changesPager) splitTexts(id string) *splitView {
	marks := p.splits[id]
	s := marks[0]
	side := func(t memory.OtherText, now bool, other memory.OtherText) splitSide {
		icon, name := p.textName(t)
		out := splitSide{Icon: icon, Name: name, When: p.when(t.At), Now: now}
		switch {
		case t.UserWords || t.Trust == memory.TrustOwner:
			out.Source = p.say("web.memory.split.source.owner")
		case memory.Untrusted(t.Trust):
			out.Source = p.say("web.memory.split.source.outside")
		case t.Trust != "":
			out.Source = p.say("web.memory.split.source.ai")
		}
		// 두 글에 같은 표시를 쓴다: 어느 쪽도 지운 글이 아니다.
		pieces := func(mine, theirs string) (out []memview.Piece) {
			keep := memview.Gone // mine이 앞글이면 뺀 말이 mine에만 있는 말이다
			a, b := mine, theirs
			if now {
				keep, a, b = memview.Added, theirs, mine
			}
			for _, x := range memview.Diff(a, b) {
				if x.Mark == memview.Same || x.Mark == keep {
					out = append(out, x)
				}
			}
			return out
		}
		out.Body = pieces(t.Body, other.Body)
		if t.Title != other.Title {
			out.Title = pieces(t.Title, other.Title)
		}
		return out
	}
	_, now := p.textName(s.Now)
	out := &splitView{Lead: p.say("web.memory.split.lead", now), Sides: []splitSide{side(s.Now, true, s.Lost), side(s.Lost, false, s.Now)}}
	if len(marks) > 1 {
		out.More = p.say("web.memory.split.more", len(marks)-1)
	}
	return out
}

// open puts beside the list what was asked for, or else the first thing of the list, and counts where it stands.
func (p *changesPager) open(st *memory.Store, l ledger) error {
	c := p.c
	type item struct {
		href     string
		id       string // 기억
		change   string // 비면 두 글
		first    *bool
		selected bool
	}
	var items []item
	for i := range c.Splits {
		s := &c.Splits[i]
		items = append(items, item{href: s.Href, id: s.ID, first: &s.First, selected: s.Current})
	}
	for i := range c.Groups {
		for _, rows := range [][]changeRow{c.Groups[i].Rows, c.Groups[i].Rest} {
			for j := range rows {
				r := &rows[j]
				if r.Href == "" {
					continue
				}
				items = append(items, item{href: r.Href, id: r.memory, change: r.change, first: &r.First, selected: r.Current})
			}
		}
	}
	at := slices.IndexFunc(items, func(i item) bool { return i.selected })
	id, change := p.mid, p.change
	switch {
	case change != "":
		c.Show = "memory"
	case p.q.Split != "" && len(p.splits[p.q.Split]) > 0:
		c.Show, id = "memory", p.q.Split
	case len(items) > 0:
		at, id, change = 0, items[0].id, items[0].change
		*items[0].first = true
	default:
		return nil
	}
	var view *changeView
	var when string
	if change != "" {
		var err error
		if view, when, err = p.changed(st, l, change, id); err != nil {
			return err
		}
	}
	m, err := p.memory(st, id)
	if err != nil {
		return err
	}
	c.Memory = m
	m.Back = c.ListHref
	if change == "" {
		if len(p.splits[id]) > 0 {
			m.Split = p.splitTexts(id)
		}
	} else {
		m.Change, m.When = view, when
	}
	if at >= 0 {
		m.At, m.Of = at+1, len(items)
		if at > 0 {
			m.Prev = items[at-1].href
		}
		if at+1 < len(items) {
			m.Next = items[at+1].href
		}
	}
	return nil
}

// changed is what the line change did to the memory id, and the sentence of when and where it did. It is
// memory.ErrNotFound for a line that is not there, that reverts another or that has nothing of that memory.
func (p *changesPager) changed(st *memory.Store, l ledger, change, id string) (*changeView, string, error) {
	if h, ok := l.head[change]; !ok || h.RevertOf != "" {
		return nil, "", memory.ErrNotFound
	}
	read, err := st.LedgerChanges([]string{change})
	if err != nil {
		return nil, "", err
	}
	if len(read) == 0 {
		return nil, "", memory.ErrNotFound
	}
	c, standing := read[0], l.standings[change]
	rows := memview.Rows(c, standing, p.say)
	at := slices.IndexFunc(rows, func(r memview.Row) bool { return r.Memory == id && !r.Gone })
	if _, here := p.byID[id]; !here || at < 0 && !slices.Contains(c.Targets, id) {
		return nil, "", memory.ErrNotFound
	}
	text := p.say("web.memory.change.changed")
	if at >= 0 {
		text = rows[at].Text
	}
	line := l.head[change]
	when := p.sentence(line.At, p.writer(&c), text)
	view := &changeView{}
	if !standing.Live {
		// 되돌린 변경의 바뀐 곳은 지금 글에 없다: 지금 글과 누가 되돌렸는지만 보인다.
		return view, when + " · " + p.undone(standing.Last), nil
	}
	after, here := c.After[id]
	was, had := before(c, id)
	if here && had {
		view.TitleDiff, view.BodyDiff = fullDiff(was.Title, after.Title), fullDiff(was.Body, after.Body)
		if view.TitleDiff != nil && view.BodyDiff == nil {
			view.BodyDiff = []memview.Piece{{Text: after.Body, Mark: memview.Same}}
		}
	}
	return view, when, nil
}

// before is the memory the change of id started from: its own earlier version, or for a new memory that replaced just
// one, that one.
func before(c memory.LedgerChange, id string) (memory.Memory, bool) {
	var olds []memory.Memory
	for _, m := range c.Before.Memories {
		if m.ID == id {
			return m, true
		}
		if a, ok := c.After[m.ID]; ok && m.State != memory.StateSuperseded && a.State == memory.StateSuperseded && a.SupersededBy == id {
			olds = append(olds, m)
		}
	}
	if len(olds) == 1 && slices.Contains(c.Before.Created, id) {
		return olds[0], true
	}
	return memory.Memory{}, false
}

// fullDiff is nil when a and b are the same text.
func fullDiff(a, b string) []memview.Piece {
	if a == b {
		return nil
	}
	return memview.Diff(a, b)
}
