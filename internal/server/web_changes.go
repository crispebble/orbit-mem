package server

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
)

// 바뀐 것(/changes)과 바뀐 것 하나(/changes/{change}/{id}). 화면은 읽기만 하고, 단추가 보내는 쓰기는 web_undo.go에 있다.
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
	Open    string // 접어 둔 줄을 펼칠 묶음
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
		Open:    pick("open", memory.ValidOp),
	}
}

// href is path with the filters and the page of q. Split and Open are not among them: a link sets them by itself.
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
	at        map[string]int               // id → heads의 자리
}

func ledgerOf(st *memory.Store) (ledger, error) {
	heads, err := st.LedgerHeads()
	if err != nil {
		return ledger{}, err
	}
	l := ledger{heads: heads, standings: memory.Standings(heads), head: map[string]memory.LedgerHead{}, at: places(heads)}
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

// back is the address the screen at path comes back to after a write: that of the filters and the page, with the
// ledger it was grouped from and what is open beside it.
func (q changesQuery) back(path string) string {
	v := url.Values{}
	for name, value := range map[string]string{"type": q.Type, "from": q.From, "through": q.Through, "after": q.After, "split": q.Split} {
		if value != "" {
			v.Set(name, value)
		}
	}
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

// rows makes the rows of groups. changes are their first changes that only says which to take (nil takes all); a row
// that keep refuses is left out, and a group with none is not returned. lines gets every line read, by id.
// 되돌리기 단추의 쓰기도 이 함수로 줄을 만들어야 화면과 같은 것을 다룬다.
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
	Notice   *message // 방금 한 일
	Refusal  *message // 하지 못한 까닭. 기억을 연 화면이면 Memory에 둔다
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
	All             *writeForm  // 묶음째 되돌리거나 다시 적용하는 단추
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
	With           string // 함께 움직이는 변경이 있다는 말
	Why            string // 단추가 없는 까닭
	Press          *writeForm
	change, memory string // Href가 여는 변경과 기억
	again          bool   // 앞의 줄이 같은 것을 연다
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
	Press                    *writeForm
	Why                      string // 이 글로 바꿀 수 없는 까닭
}

func (s *Server) changesPage(w http.ResponseWriter, r *http.Request, id Identity) {
	v, err := s.changesView(r, id.User, changesQueryOf(r.URL.Query()), "", "", screenOpts{done: doneOf(r.URL.Query())})
	s.answerChanges(w, r, v, err)
}

// oneChange is one change of one memory beside the changes.
func (s *Server) oneChange(w http.ResponseWriter, r *http.Request, id Identity) {
	change, mid := r.PathValue("change"), r.PathValue("id")
	var v *view
	err := memory.ErrNotFound
	if memory.ValidOp(change) && memory.ValidMemoryID(mid) {
		v, err = s.changesView(r, id.User, changesQueryOf(r.URL.Query()), change, mid, screenOpts{done: doneOf(r.URL.Query())})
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
func (s *Server) changesView(r *http.Request, user string, q changesQuery, change, mid string, opts screenOpts) (*view, error) {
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
	p := &changesPager{memoriesPager: memoriesPager{warn: s.logMemories, say: v.T, view: v, now: s.accounts.Now(), devices: map[string]Device{}, d: &memoriesData{}},
		q: q, change: change, mid: mid, opts: opts, c: &changesData{Show: "list"}}
	names := map[string]string{}
	for _, d := range devices {
		p.devices[d.ID], names[d.ID] = d, d.Name
	}
	if err := s.askRoom(token, &p.memoriesPager); err != nil {
		return nil, err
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
			return p.refusedHere(st, l)
		}
		p.place(u.Space, all, pairs, names)
		p.c.Places = p.d.Places
		return p.fill(st, l)
	})
	if err != nil {
		return nil, err
	}
	if p.c.Memory != nil && p.c.Show == "memory" {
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
	opts        screenOpts
	c           *changesData
	lines       map[string]memory.LedgerChange
	listed      map[string]bool // 목록에 든 주소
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
	p.openSplits(st)
	var err error
	p.lines, p.listed = map[string]memory.LedgerChange{}, map[string]bool{}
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
		c.Recent = p.view.Menu.Counts().Recent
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
	if err := p.open(st, l); err != nil {
		return err
	}
	if c.Notice, err = p.notice(st, l, p.opts.done, p.screenBack()); err != nil {
		return err
	}
	c.Notice.apart() // 목록의 알림은 찾기 폼 안이다
	return p.refusedHere(st, l)
}

// refusedHere puts the refusal of the screen where the eyes are: on the memory opened, else above the list.
func (p *changesPager) refusedHere(st *memory.Store, l ledger) error {
	if p.opts.refusal == nil {
		return nil
	}
	said, err := p.opts.refusal(&p.memoriesPager, st, l)
	if p.c.Show == "memory" && p.c.Memory != nil {
		p.c.Memory.Refusal = said
	} else {
		said.apart()
		p.c.Refusal = said
	}
	return err
}

// screenBack is the address of this screen, as a form of it comes back to it.
func (p *changesPager) screenBack() string {
	path := "/changes"
	if p.change != "" {
		path += "/" + p.change + "/" + p.mid
	}
	return p.q.back(path)
}

// page are the groups of the page with their rows, and whether more follow them.
func (p *changesPager) page(st *memory.Store, l ledger, groups []memview.Group) (out []groupRows, more bool, err error) {
	keep := func(r memview.Row) bool { return p.q.keeps(l.head[r.Change], r) }
	left := memview.Page(groups, p.q.After, 0)
	if p.q.From != "" {
		left = slices.DeleteFunc(slices.Clone(left), func(g memview.Group) bool {
			return !slices.ContainsFunc(g.Changes, func(id string) bool { return p.q.from(l.head[id]) })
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
		if h.RevertOf != "" { // 되돌린 일을 적은 줄은 줄이 아니라, 고르면 빈 화면이다
			continue
		}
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
	return p.sentence(by.Written, who, p.say("web.memory.did.reverted"))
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
	switch r.Block {
	case memview.BlockTogether, memview.BlockMoved, memview.BlockFile, memview.BlockOther:
		out.Why = r.Why
	case "":
		if len(r.With) > 0 {
			out.With = p.say("web.memory.with", r.Moves)
		}
	}
	m, here := p.byID[r.Memory]
	// 한 기억의 줄인데 제목을 남기지 않은 것(연결 하나를 옮겨 온 줄)은 줄의 글이 제목이다.
	if out.Title == "" {
		out.Title, out.Text, out.Own = r.Text, "", false
	}
	if out.Href != "" {
		// 저장하며 이은 것처럼 두 줄이 같은 것을 열면 첫 줄만 id와 선택 표시를 갖고 앞뒤 목록에 든다.
		if out.again = p.listed[out.Href]; !out.again {
			out.ID, out.change, out.memory = "ch-"+r.Change+"-"+r.Memory, r.Change, r.Memory
			out.Current = r.Change == p.change && r.Memory == p.mid
			p.listed[out.Href] = true
		}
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
	out := changeGroup{Icon: icon, Who: who, When: p.when(g.group.At), Open: slices.Contains(g.group.Changes, p.q.Open)}
	back := p.screenBack()
	for i, r := range g.rows {
		row := p.row(r)
		at := back
		if i >= rowsShown {
			folded := p.q
			folded.Open = g.group.ID
			at = p.screenBackOpen(folded)
		}
		if r.Button {
			row.Press = p.pressForm("press-"+r.Change, l, r.Change, p.q.Through, at, []memview.Row{r}, r.Reverted, false)
		}
		if row.Press != nil {
			verb := p.say("web.memory.undo")
			if r.Reverted {
				verb = p.say("web.memory.redo")
			}
			row.Press.Class, row.Press.Icon, row.Press.Title = "ic", "undo", verb
			if r.Reverted {
				row.Press.Icon = "redo"
			}
			row.Press.Label = p.say("web.memory.button.of", verb, row.Title)
			row.Press.apart()
		}
		if i < rowsShown {
			out.Rows = append(out.Rows, row)
		} else {
			out.Rest = append(out.Rest, row)
			out.Open = out.Open || row.Current
		}
	}
	if out.All = p.allForm(l, g, back); out.All != nil {
		// 글만으로는 묶음마다 같다: 읽어 주는 이름에 묶음의 머리글을 붙인다.
		out.All.Label = p.say("web.memory.button.of", out.All.Text, out.Who+" "+out.When)
	}
	return out
}

// screenBackOpen is screenBack with the rows that q folds open: the address of a button among them.
func (p *changesPager) screenBackOpen(q changesQuery) string {
	back := p.screenBack()
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	return back + sep + "open=" + q.Open
}

// allForm is the button of the group g as the screen shows it: it reverts the rows in effect, and when none is, applies
// all of them again. A group whose one row has its own button has none.
func (p *changesPager) allForm(l ledger, g groupRows, back string) *writeForm {
	passed := p.opts.done.passed
	// 방금 모두 누른 묶음은 그때 지나친 것을 세지 않는다.
	if d := p.opts.done; d.all && !d.again && slices.Contains(g.group.Changes, d.at) {
		passed = p.passedIn(l, g.rows, d)
	}
	rows := slices.DeleteFunc(slices.Clone(g.rows), func(r memview.Row) bool { return isPassed(r, passed) })
	n, _ := memview.Bulk(rows, l.standings, false)
	redo := n == 0
	if redo {
		n, _ = memview.Bulk(rows, l.standings, true)
	}
	// 줄이 하나뿐이고 그 줄에 단추가 있으면 머리의 단추는 같은 것이라 두지 않는다.
	taken, alone := 0, true
	for _, r := range rows {
		if r.Bulk {
			taken, alone = taken+1, alone && r.Button
		}
	}
	if taken < 2 && alone {
		return nil
	}
	// 묶음의 id는 가장 새 변경이라 묶음에 변경이 더해지면 달라진다: 단추의 id는 달라지지 않는 가장 옛 변경으로 만든다.
	form := p.pressForm("all-"+g.group.Changes[len(g.group.Changes)-1], l, g.group.Changes[0], p.q.Through, back, rows, redo, true)
	if form == nil {
		return nil
	}
	form.Class, form.Text = "text end", p.say("web.memory.undo.all", n)
	form.apart()
	if redo {
		form.Text = p.say("web.memory.redo.all")
	}
	if len(passed) > 0 {
		form.Fields = append(form.Fields, formField{"passed", strings.Join(passed, ",")})
	}
	return form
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
func (p *changesPager) splitTexts(id, back string) *splitView {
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
	press := func(to, key string) *writeForm {
		form := p.button("split-"+to, "/memories/"+id+"/split", back, formField{"mark", s.ID}, formField{"seen", strconv.Itoa(p.byID[id].Version)}, formField{"side", to})
		form.Class, form.Text = "button", p.say(key)
		return form
	}
	out.Sides[0].Press = press("keep", "web.memory.split.keep")
	// 믿는 출처가 없는 글로는 바꾸지 못한다: 저장소의 거절과 같은 조건이다.
	if s.Lost.Trust == "" || memory.Untrusted(s.Lost.Trust) {
		out.Sides[1].Why = p.say("web.memory.refused.untrusted")
	} else {
		out.Sides[1].Press = press("take", "web.memory.split.take")
	}
	switch n := len(marks); {
	case n >= memory.MaxSplitsShown: // 읽어 온 수에 끝이 있어 몇 개인지 모른다
		out.More = p.say("web.memory.split.more_unknown")
	case n > 1:
		out.More = p.say("web.memory.split.more", n-1)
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
				if r.Href == "" || r.again {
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
	back := p.screenBack()
	if change == "" {
		if len(p.splits[id]) > 0 {
			m.Split = p.splitTexts(id, p.q.back("/changes"))
		}
	} else {
		m.Change, m.When = view, when
	}
	if err := p.buttons(st, l, m, change, back); err != nil {
		return err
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
	} else if said := p.farEnd(c, id, rows); said != "" {
		text = said
	}
	line := l.head[change]
	when := p.sentence(line.Written, p.writer(&c), text)
	// 끊겨 있던 컴퓨터의 쓰기는 이력에는 쓴 때로, 묶음에는 닿은 때로 놓인다: 둘이 다르면 닿은 때를 따로 말한다.
	if came := p.when(line.At); came != p.when(line.Written) {
		when += " · " + p.say("web.memory.arrived", came)
	}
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

// farEnd is what the change c, with the rows of a list, did to the memory id that it has only as an end of a link, ""
// when no link of c is to id. 줄은 연결의 한 끝만 주어로 삼아 반대쪽 끝에는 제 줄이 없다. 두 끝을 함께 말하는 줄이
// 있으면 그 글을 그대로 쓰고, 없으면 같은 말에 상대의 이름을 넣는다.
func (p *changesPager) farEnd(c memory.LedgerChange, id string, rows []memview.Row) string {
	name := func(of string) string {
		title := c.After[of].Title
		if title == "" || slices.Contains(c.Before.Forgotten, of) {
			title = p.say("web.memory.gone")
		}
		return p.say("web.memory.name", title)
	}
	var made, gone []string
	for _, l := range c.Linked {
		other := l.A
		switch id {
		case l.A:
			other = l.B
		case l.B:
		default:
			continue
		}
		if slices.Contains(c.Before.LinksGone, l.ID) {
			gone = append(gone, other)
		} else {
			made = append(made, other)
		}
	}
	key, others := "web.memory.change.linked", made
	if len(others) == 0 {
		key, others = "web.memory.change.unlinked", gone
	}
	if len(others) == 0 {
		return ""
	}
	names := make([]string, len(others))
	for i, other := range others {
		names[i] = name(other)
		both := p.say(key+".both", names[i], name(id))
		if slices.ContainsFunc(rows, func(r memview.Row) bool { return r.Text == both }) {
			return both
		}
	}
	return p.say(key, strings.Join(names, ", "))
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
