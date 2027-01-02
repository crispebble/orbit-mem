package server

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
)

// 모든 기억과 기억 하나. 읽기만 한다.
//
// 지키는 것:
//   - 찾는 말은 POST 본문으로만 받고, 화면에는 찾기 칸의 값으로만 낸다. 주소(href, action, Location)와 기록에 남기지 않는다.
//     GET은 적용 대상(in)만 읽는다.
//   - 적용 대상의 주소는 Place.ID다. 범위 값에는 폴더 경로가 들 수 있다.
//   - 기억의 글은 저장된 글자 그대로 낸다. 템플릿의 escape를 건너뛰지 않는다.
//   - 읽기 전용 저장소(readOwn)로 읽는다. 웹에서 찾고 읽은 것은 AI가 기억을 쓴 횟수에 들지 않는다.

const (
	pageSize     = 50  // 한 번에 펴는 기억
	searchMost   = 60  // 찾기가 보이는 기억. 거른 뒤에 자른다
	longestQuery = 500 // 찾는 말(글자)
	excerptRunes = 200 // 목록의 본문 조각
	diffAround   = 20  // 이력의 바뀐 곳 둘레에 남기는 낱말
	versionLost  = "split_lost"
)

// listQuery is what a request asks the list of memories for. The zero value with N of pageSize is the list as it opens.
type listQuery struct {
	Q      string
	Near   bool   // 낱말이 맞는 것이 없으면 비슷한 말까지 찾는다
	Kind   string // 비면 모든 종류
	Status string // "" 지금 쓰는 것, "past", "all"
	Only   string // "", "pinned", "owner", "outside"
	Order  string // "" 최근에 바뀐 것, "born", "title"
	In     string // memview.Place.ID
	N      int    // 펴는 수
}

// listQueryOf reads the query of a form. Of a name sent more than once the last value counts: the form carries what the
// page shows in hidden fields, and after them the button that was pressed. 모르는 값은 없는 것으로 본다.
func listQueryOf(form url.Values) listQuery {
	last := func(name string, known ...string) string {
		values := form[name]
		if len(values) == 0 {
			return ""
		}
		if v := values[len(values)-1]; len(known) == 0 || slices.Contains(known, v) {
			return v
		}
		return ""
	}
	q := listQuery{
		Q:      strings.TrimSpace(last("q")),
		Near:   last("near") == "1",
		Kind:   last("kind", memory.Kinds...),
		Status: last("status", "past", "all"),
		Only:   last("only", "pinned", "owner", "outside"),
		Order:  last("order", "born", "title"),
		N:      pageSize,
	}
	if r := []rune(q.Q); len(r) > longestQuery {
		q.Q = string(r[:longestQuery])
	}
	if in := last("in"); placeForm.MatchString(in) {
		q.In = in
	}
	if n, err := strconv.Atoi(last("n")); err == nil && n > pageSize {
		q.N = n
	}
	return q
}

// states are the states of the memories the status of q shows.
func (q listQuery) states() []string {
	switch q.Status {
	case "past":
		return []string{memory.StateSuperseded, memory.StateRemoved}
	case "all":
		return memory.States
	}
	return []string{memory.StateCurrent}
}

// keeps says whether the filters of q but the place show m.
func (q listQuery) keeps(m memory.Memory) bool {
	switch {
	case !slices.Contains(q.states(), m.State), q.Kind != "" && m.Kind != q.Kind:
		return false
	case q.Only == "pinned":
		return m.Pinned
	case q.Only == "owner":
		return m.Trust == memory.TrustOwner
	case q.Only == "outside":
		return memory.Untrusted(m.Trust)
	}
	return true
}

func (q listQuery) sort(ms []memory.Memory) {
	slices.SortStableFunc(ms, func(a, b memory.Memory) int {
		var by int
		switch q.Order {
		case "born":
			by = cmp.Compare(b.CreatedAt, a.CreatedAt)
		case "title":
			by = cmp.Compare(memory.TitleKey(a.Title), memory.TitleKey(b.Title))
		default:
			by = cmp.Compare(b.UpdatedAt, a.UpdatedAt)
		}
		return cmp.Or(by, cmp.Compare(a.ID, b.ID))
	})
}

// memoriesData is what memories.html shows.
type memoriesData struct {
	Refusal *message // 기억 없이 남은 화면의 거절

	Start  *startData // 기억이 하나도 없는 계정: 다른 것은 비어 있다
	Show   string     // 좁은 화면이 보이는 칸: "list" 또는 "memory"
	Query  listQuery
	Places []placeLink

	Heading  string
	AtPlace  bool   // 제목이 적용 대상의 이름이다
	Count    int    // 제목 옆의 수: 이 목록의 기억. 아직 펴지 않은 것도 센다
	Capped   string // 찾기의 한도에 걸렸을 때의 글
	ListHref string

	Kinds, Statuses, Onlys, Orders []choice
	Filtered                       bool // 거르기나 순서가 처음 값이 아니다
	Groups                         []dayGroup
	Left, More                     int // 남은 기억의 수와 「더 보기」가 펴는 수
	Blank                          *blankList

	Memory *memoryData
}

type choice struct {
	Value, Text string
	On          bool
}

type placeLink struct {
	ID, Href, Icon, Name string
	Count                int
	Sub, Current         bool
}

type dayGroup struct {
	Name string
	Rows []memoryRow
}

type memoryRow struct {
	ID, Href, Icon string
	Title, Excerpt []piece
	Kind, Place    string
	Tags           []rowTag
	Current        bool // 이 화면이 연 기억
	First          bool // 목록만 연 넓은 화면이 옆에 보이는 기억
}

type rowTag struct {
	Icon, Text string
	Warn       bool
}

// piece is a run of a text of the list, marked where a word of the search stands.
type piece struct {
	Text string
	Mark bool
}

// blankList says that the list has nothing, with a way out of it.
type blankList struct {
	Title, Text string
	Words       bool // 찾는 말을 지우는 단추를 낸다
	Past        bool // 치우거나 대체한 기억을 보는 단추를 낸다. 둘 다 아니면 조건을 지우는 링크를 낸다
}

// memoryData is what the template "memory" shows of one memory.
type memoryData struct {
	Press   *writeForm // 위의 되돌리기(다시 적용) 단추
	Notice  *message   // 모든 기억에서 방금 한 일
	Refusal *message
	version int // 지금 버전

	V                *view  // 글의 말
	ID, Back         string // Back은 목록의 주소
	Prev, Next       string // 목록의 앞뒤 기억. 없으면 빈 값
	At, Of           int    // 목록에서의 자리. 목록에 없으면 Of가 0이다
	Chips            []chip
	Title, Body      string
	When, Note, Why  string
	Said, Unverified []string
	Ties             []tie
	InGraph          bool          // 그래프 화면에 점이 있다: 작은 그래프의 자리를 낸다
	Versions         []versionData // 새것부터
	Count            int           // 쓰인 적이 있는 버전의 수
	Change           *changeView   // 바뀐 것에서 연 기억: 본문 자리에 바뀐 곳을 함께 보인다
	Split            *splitView    // 바뀐 것에서 연 두 글: 본문 자리에 두 글을 보인다
}

type chip struct {
	Icon, Text  string
	Warn, Plain bool
}

type tie struct {
	ID, Href, Icon, Title, Reason string
	Own                           bool // 까닭이 이을 때 적은 글이다
}

type versionData struct {
	Restore *writeForm // 이 버전의 글로 되살리는 단추. 지금 버전과 되살리지 못하는 버전에는 없다
	Why     string     // 되살리지 못하는 까닭
	n       int
	lost    bool // 고쳤지만 쓰이지 않은 글

	Name, Line          string
	Current             bool
	TitleDiff, BodyDiff []memview.Piece
}

// memoriesPage is all memories, at the place the address names.
func (s *Server) memoriesPage(w http.ResponseWriter, r *http.Request, id Identity) {
	v, err := s.memoriesView(r, id.User, listQueryOf(url.Values{"in": r.URL.Query()["in"]}), "", screenOpts{done: doneOf(r.URL.Query())})
	s.answerMemories(w, r, v, err)
}

// findMemories is the list as the form asks for it. The words of a search are only in the body.
func (s *Server) findMemories(w http.ResponseWriter, r *http.Request, id Identity) {
	q := listQueryOf(r.PostForm)
	var v *view
	var err error
	read := func() { v, err = s.memoriesView(r, id.User, q, "", screenOpts{}) }
	if q.Q == "" {
		read()
	} else if !s.searches.run(r.Context(), searchKey(s.sessionToken(r)), read) {
		w.WriteHeader(http.StatusNoContent) // 새 찾기가 왔다: 브라우저는 보던 화면을 둔다
		return
	}
	s.answerMemories(w, r, v, err)
}

// oneMemory is one memory beside the list.
func (s *Server) oneMemory(w http.ResponseWriter, r *http.Request, id Identity) {
	v, err := s.memoriesView(r, id.User, listQueryOf(url.Values{"in": r.URL.Query()["in"]}), r.PathValue("id"), screenOpts{done: doneOf(r.URL.Query())})
	s.answerMemories(w, r, v, err)
}

func (s *Server) answerMemories(w http.ResponseWriter, r *http.Request, v *view, err error) {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		s.titledProblem(w, r, http.StatusNotFound, "web.problem.title", "web.memory.missing", problemData{"/memories", "web.memory.missing.back"})
	case err != nil:
		s.memoryProblem(w, r, err)
	default:
		s.show(w, http.StatusOK, "memories", v)
	}
}

// memoriesView is the page of the list that q asks for, with the memory open beside it: the first of the list when open is
// empty. It is memory.ErrNotFound when the account has no memory open.
func (s *Server) memoriesView(r *http.Request, user string, q listQuery, open string, opts screenOpts) (*view, error) {
	if open != "" && !memory.ValidMemoryID(open) {
		return nil, memory.ErrNotFound
	}
	token := s.sessionToken(r)
	from, err := s.placing(token, user)
	if err != nil {
		return nil, err
	}
	v := newView(r, "web.menu.memories")
	page := &memoriesPager{warn: s.logMemories, say: v.T, view: v, now: s.accounts.Now(), devices: map[string]Device{}, q: q, open: open,
		d: &memoriesData{Show: "list", Query: q, ListHref: "/memories"}}
	for _, d := range from.devices {
		page.devices[d.ID] = d
	}
	if err := s.askRoom(token, page); err != nil {
		return nil, err
	}
	err = s.spaces.readOwn(token, func(st *memory.Store) error {
		all, err := st.List()
		if err != nil {
			return err
		}
		if len(all) == 0 && open == "" {
			start := s.start()
			page.d.Start = &start
		} else {
			page.place(from.space, all, from.pairs, from.names)
			if err := page.fill(st, all); err != nil {
				return err
			}
		}
		return page.write(st, opts)
	})
	if err != nil {
		return nil, err
	}
	if open != "" {
		v.Title = page.d.Memory.Title
	}
	v.Data = page.d
	return v, nil
}

// write puts on the screen what can be changed from it, and what was just done or refused.
func (p *memoriesPager) write(st *memory.Store, opts screenOpts) error {
	m := p.d.Memory
	if m == nil && opts.refusal == nil {
		return nil
	}
	l, err := ledgerOf(st)
	if err != nil {
		return err
	}
	if m != nil {
		back := p.href(m.ID)
		if err := p.buttons(st, l, m, "", back); err != nil {
			return err
		}
		if m.Notice, err = p.notice(st, l, opts.done, back); err != nil {
			return err
		}
	}
	if opts.refusal == nil {
		return nil
	}
	said, err := opts.refusal(p, st, l)
	if m != nil {
		m.Refusal = said
	} else if said != nil { // 목록의 칸은 찾기 폼 안이라 단추를 둘 수 없다
		p.d.Refusal = &message{Text: said.Text}
	}
	return err
}

// placing is what the places of the memories of an account are made of, beside the memories.
type placing struct {
	space        string
	devices      []Device          // 해제한 것도 있다
	pairs, names map[string]string // memview.Places
}

// placing reads what the places of user, who is logged in with token, are made of.
func (s *Server) placing(token, user string) (out placing, err error) {
	u, err := s.accounts.Session(token)
	if err != nil {
		return out, err
	}
	out = placing{space: u.Space, names: map[string]string{}}
	if out.devices, err = s.accounts.Devices(user); err != nil {
		return out, err
	}
	if out.pairs, err = s.accounts.ProductPairs(user); err != nil {
		return out, err
	}
	for _, d := range out.devices {
		out.names[d.ID] = d.Name
	}
	return out, nil
}

// memoriesPager makes a memoriesData of the memories of one store.
type memoriesPager struct {
	warn    func(error) // 화면을 막지 않는 읽기 실패를 기록한다
	say     memview.Say
	view    *view
	now     time.Time
	devices map[string]Device // id → 연결. 해제한 것도 있다: 이력의 이름이다
	q       listQuery
	open    string // 연 기억. 비면 목록만 연 것이다
	d       *memoriesData

	all    []memory.Memory          // place가 받은 모든 기억
	listed []memview.Place          // place가 만든 적용 대상
	places map[string]memview.Place // scope → 적용 대상
	byID   map[string]memory.Memory
	splits map[string][]memory.Split

	off bool // 용량이나 디스크가 모자라 단추를 끈다
}

// place fills the places of the sidebar and the heading, and gives the places it made. 색과 순서가 흔들리지 않게 치운 것과 대체된 것까지 모든 기억을 준다.
func (p *memoriesPager) place(space string, all []memory.Memory, pairs, names map[string]string) []memview.Place {
	list := memview.Identify(space, memview.Places(all, pairs, names))
	p.all, p.listed = all, list
	p.places, p.byID = map[string]memview.Place{}, map[string]memory.Memory{}
	for _, at := range list {
		p.places[at.Scope] = at
	}
	counts := map[string]int{}
	for _, m := range all {
		p.byID[m.ID] = m
		if m.State != memory.StateCurrent {
			continue
		}
		at := p.places[m.Scope]
		counts[at.ID]++
		if at.Under != "" {
			counts[at.Under]++
		}
	}
	p.d.Heading = p.say("web.menu.memories")
	found := false
	for _, at := range list {
		here := at.ID == p.q.In
		if here {
			found = true
			p.d.Heading, p.d.AtPlace = at.Label(p.say), true
		}
		if counts[at.ID] > 0 || here {
			p.d.Places = append(p.d.Places, placeLink{ID: at.ID, Href: "/memories?in=" + at.ID, Icon: placeIcon(at.Kind), Name: at.Label(p.say),
				Count: counts[at.ID], Sub: at.Under != "", Current: here})
		}
	}
	if !found {
		p.q.In, p.d.Query.In = "", ""
	} else {
		p.d.ListHref = "/memories?in=" + p.q.In
	}
	return list
}

// here says whether m applies to the place of the query. 제품은 그 저장소와 폴더의 것을 담는다.
func (p *memoriesPager) here(m memory.Memory) bool {
	at := p.places[m.Scope]
	return p.q.In == "" || at.ID == p.q.In || at.Under == p.q.In
}

// found are the memories the query asks for, in its order. capped says that a search found more than it shows.
func (p *memoriesPager) found(st *memory.Store, all []memory.Memory) (out []memory.Memory, capped bool, err error) {
	keep := func(m memory.Memory) bool { return p.q.keeps(m) && p.here(m) }
	if p.q.Q == "" {
		for _, m := range all {
			if keep(m) {
				out = append(out, m)
			}
		}
		p.q.sort(out)
		return out, false, nil
	}
	if out, err = p.matching(st, len(all), keep); err != nil {
		return nil, false, err
	}
	capped = len(out) > searchMost
	out = out[:min(len(out), searchMost)]
	p.q.sort(out)
	return out, capped, nil
}

// matching are the memories keep accepts that a search for the words of the query finds, the most relevant first, all of them.
// of is how many memories the store holds.
func (p *memoriesPager) matching(st *memory.Store, of int, keep func(memory.Memory) bool) (out []memory.Memory, err error) {
	// AI가 쓰는 찾기와 같은 것이다. 한도를 화면의 거르기보다 먼저 걸면 뒤에 있는 맞는 기억이 사라지므로 모두 받는다.
	// Enter(Near)는 처음부터 비슷한 말까지 보고, 치는 동안에는 낱말이 맞는 것이 없을 때만 본다.
	for _, related := range []bool{p.q.Near, true} {
		hits, err := st.Find(memory.FindInput{Query: p.q.Q, AllProjects: true, States: p.q.states(), Related: related, Limit: of + 1})
		if err != nil {
			return nil, err
		}
		for _, h := range hits {
			if m, ok := p.byID[h.ID]; ok && keep(m) {
				out = append(out, m)
			}
		}
		if len(out) > 0 || related {
			break
		}
	}
	return out, nil
}

// openSplits reads the marks of split texts. One that cannot be read is logged and left out: the page still opens.
func (p *memoriesPager) openSplits(st *memory.Store) {
	var err error
	if p.splits, err = st.OpenSplits(nil); err != nil {
		p.warn(err)
	}
}

// fill makes the list and the memory beside it.
func (p *memoriesPager) fill(st *memory.Store, all []memory.Memory) (err error) {
	found, capped, err := p.found(st, all)
	if err != nil {
		return err
	}
	p.openSplits(st)
	d := p.d
	d.Count = len(found)
	if capped {
		d.Capped = p.say("web.memory.capped", searchMost)
	}
	p.choices()
	open, at := p.open, -1
	if open == "" && len(found) > 0 {
		open = found[0].ID
	}
	at = slices.IndexFunc(found, func(m memory.Memory) bool { return m.ID == open })
	shown := p.q.N
	if p.open != "" {
		d.Show = "memory"
		shown = max(shown, (at/pageSize+1)*pageSize) // 연 기억의 줄까지 편다
	}
	shown = min(shown, len(found))
	d.Left, d.More = len(found)-shown, shown+pageSize
	words := strings.Fields(p.q.Q) // 낱말이 그대로 든 곳만 표시한다
	for _, m := range found[:shown] {
		name := p.group(m)
		if n := len(d.Groups); n == 0 || d.Groups[n-1].Name != name {
			d.Groups = append(d.Groups, dayGroup{Name: name})
		}
		g := &d.Groups[len(d.Groups)-1]
		g.Rows = append(g.Rows, p.row(m, words, open))
	}
	if len(found) == 0 {
		p.blank()
	}
	if open == "" {
		return nil
	}
	d.Memory, err = p.memory(st, open)
	if err != nil {
		return err
	}
	if at >= 0 {
		d.Memory.At, d.Memory.Of = at+1, len(found)
		if at > 0 {
			d.Memory.Prev = p.href(found[at-1].ID)
		}
		if at+1 < len(found) {
			d.Memory.Next = p.href(found[at+1].ID)
		}
	}
	return nil
}

func (p *memoriesPager) href(id string) string {
	if p.q.In != "" {
		return "/memories/" + id + "?in=" + p.q.In
	}
	return "/memories/" + id
}

// choices are the buttons of the filters, with the ones of the query pressed.
func (p *memoriesPager) choices() {
	pick := func(on string, values ...string) (out []choice) { // 값과 글의 키를 번갈아 받는다
		for i := 0; i+1 < len(values); i += 2 {
			out = append(out, choice{Value: values[i], Text: p.say(values[i+1]), On: values[i] == on})
		}
		return out
	}
	d, q := p.d, p.q
	d.Kinds = pick(q.Kind, "", "web.memory.kind.all")
	for _, k := range []string{memory.KindRule, memory.KindDecision, memory.KindFact, memory.KindLesson, memory.KindJournal} {
		d.Kinds = append(d.Kinds, choice{Value: k, Text: kindName(p.say, k), On: k == q.Kind})
	}
	d.Statuses = pick(q.Status, "", "web.memory.status.current", "past", "web.memory.status.past", "all", "web.memory.status.all")
	d.Onlys = pick(q.Only, "", "web.memory.only.none", "pinned", "web.memory.only.pinned", "owner", "web.memory.only.owner", "outside", "web.memory.only.outside")
	d.Orders = pick(q.Order, "", "web.memory.order.recent", "born", "web.memory.order.born", "title", "web.memory.order.title")
	d.Filtered = q.Status != "" || q.Only != "" || q.Order != ""
}

func (p *memoriesPager) blank() {
	if p.q.Q != "" {
		p.d.Blank = &blankList{Title: p.say("web.memory.none.query", p.q.Q), Text: p.say("web.memory.none.query_text"), Words: true}
		return
	}
	if p.q.Kind == "" && p.q.Status == "" && p.q.Only == "" {
		// 거르지 않았는데 비었으면 지울 조건이 없다: 남은 것은 치우거나 대체한 기억이다.
		p.d.Blank = &blankList{Title: p.say("web.memory.none.current"), Text: p.say("web.memory.none.current_text"), Past: true}
		return
	}
	p.d.Blank = &blankList{Title: p.say("web.memory.none.filter"), Text: p.say("web.memory.none.filter_text")}
}

// group is the heading m stands under in the order of the query.
func (p *memoriesPager) group(m memory.Memory) string {
	at := m.UpdatedAt
	switch p.q.Order {
	case "title":
		return p.say("web.memory.order.title")
	case "born":
		at = m.CreatedAt
	}
	t := time.UnixMilli(at).In(p.now.Location())
	switch {
	case sameDay(t, p.now):
		return p.say("web.memory.day.today")
	case sameDay(t, p.now.AddDate(0, 0, -1)):
		return p.say("web.day.yesterday")
	case t.Year() == p.now.Year():
		return t.Format(p.say("web.memory.day.layout"))
	}
	return t.Format(p.say("web.date_layout"))
}

// when is the date and time of at in the zone of the server, which is named when it is UTC.
func (p *memoriesPager) when(at int64) (out string) {
	t := time.UnixMilli(at).In(p.now.Location())
	switch {
	case sameDay(t, p.now):
		out = p.say("web.day.today", t.Format(p.say("web.day.clock")))
	case sameDay(t, p.now.AddDate(0, 0, -1)):
		out = p.say("web.memory.time.yesterday", t.Format(p.say("web.day.clock")))
	case t.Year() == p.now.Year():
		out = t.Format(p.say("web.memory.time.day"))
	default:
		out = t.Format(p.say("web.memory.time.year"))
	}
	if zone, _ := t.Zone(); zone == "UTC" {
		out += " UTC"
	}
	return out
}

func sameDay(a, b time.Time) bool {
	y, m, d := a.Date()
	yy, mm, dd := b.Date()
	return y == yy && m == mm && d == dd
}

func (p *memoriesPager) row(m memory.Memory, words []string, open string) memoryRow {
	r := memoryRow{ID: m.ID, Href: p.href(m.ID), Icon: m.Kind, Title: marked(m.Title, words),
		Kind: kindName(p.say, m.Kind), Place: p.places[m.Scope].Label(p.say),
		Current: m.ID == p.open, First: p.open == "" && m.ID == open}
	if p.q.Q != "" {
		r.Excerpt = excerpt(m.Body, words)
	}
	tag := func(on bool, icon, key string, warn bool) {
		if on {
			r.Tags = append(r.Tags, rowTag{icon, p.say(key), warn})
		}
	}
	tag(len(p.splits[m.ID]) > 0, "split", "web.memory.tag.split", false)
	tag(m.Pinned, "pin", "web.memory.tag.pinned", false)
	tag(memory.Untrusted(m.Trust), "", "web.memory.tag.outside", true)
	tag(m.State == memory.StateSuperseded, "", "web.memory.tag.superseded", false)
	tag(m.State == memory.StateRemoved, "", "web.memory.tag.removed", false)
	tag(expired(m, p.now), "", "web.memory.tag.expired", true)
	return r
}

// expired says that the days of m, which is still in use, ran out: the daily cleanup has not removed it yet.
func expired(m memory.Memory, now time.Time) bool {
	return m.State == memory.StateCurrent && m.Freshness(now) == memory.FreshExpired
}

// marked cuts text where one of words stands in it, ignoring case.
func marked(text string, words []string) (out []piece) {
	runes := []rune(text)
	hit := hits(runes, words)
	from := 0
	for i := 1; i <= len(runes); i++ {
		if i == len(runes) || hit[i] != hit[from] {
			out = append(out, piece{string(runes[from:i]), hit[from]})
			from = i
		}
	}
	return out
}

// hits says which runes are part of one of words.
func hits(text []rune, words []string) []bool {
	lower := func(r []rune) []rune {
		out := make([]rune, len(r))
		for i, c := range r {
			out[i] = unicode.ToLower(c)
		}
		return out
	}
	low, hit := lower(text), make([]bool, len(text))
	for _, w := range words {
		word := lower([]rune(w))
		for i := 0; len(word) > 0 && i+len(word) <= len(low); i++ {
			if slices.Equal(low[i:i+len(word)], word) {
				for j := range word {
					hit[i+j] = true
				}
			}
		}
	}
	return hit
}

// excerpt is the part of body a search shows: from a little before the first of words, on one line.
func excerpt(body string, words []string) []piece {
	runes := []rune(strings.Join(strings.Fields(body), " "))
	lead := ""
	if first := slices.Index(hits(runes, words), true); first > 24 {
		runes, lead = runes[first-16:], "… "
	}
	return marked(lead+string(runes[:min(len(runes), excerptRunes)]), words)
}

func kindName(say memview.Say, kind string) string {
	switch kind {
	case memory.KindRule:
		return say("web.memory.kind.rule")
	case memory.KindDecision:
		return say("web.memory.kind.decision")
	case memory.KindLesson:
		return say("web.memory.kind.lesson")
	case memory.KindJournal:
		return say("web.memory.kind.journal")
	}
	return say("web.memory.kind.fact")
}

// placeIcon is the icon of a place (memory.html의 "micon").
func placeIcon(kind memview.PlaceKind) string {
	switch kind {
	case memview.PlaceAll:
		return "globe"
	case memview.PlaceProduct:
		return "product"
	case memview.PlaceUnknown:
		return "fact"
	}
	return "repo"
}

// memory is the memory id with its sources, the memories tied to it and its history.
func (p *memoriesPager) memory(st *memory.Store, id string) (*memoryData, error) {
	m, err := st.Get(id)
	if err != nil {
		return nil, err
	}
	m.Trust = p.byID[id].Trust
	history, err := st.History(id)
	if err != nil {
		return nil, err
	}
	lines, err := st.LedgerAbout(id)
	if err != nil {
		return nil, err
	}
	d := &memoryData{V: p.view, ID: id, Back: p.d.ListHref, Title: m.Title, Body: m.Body, version: m.Version,
		InGraph: memview.InGraph(p.all, p.listed, id)}
	p.chips(d, m)
	switch m.State {
	case memory.StateSuperseded:
		d.Note = p.say("web.memory.note.superseded")
	case memory.StateRemoved:
		d.Note, d.Why = p.say("web.memory.note.removed"), memory.RemovalNote(m.StaleReason)
	}
	sources(d, m, p.say)
	var olds []memory.Memory // 이 기억이 바로 대신한 것
	for _, other := range p.byID {
		if other.State == memory.StateSuperseded && other.SupersededBy == id {
			olds = append(olds, other)
		}
	}
	p.ties(d, m, olds)
	p.versions(d, m, history, lines)
	outside, err := st.OutsideVersionsIn(m, history, lines)
	if err != nil {
		return nil, err
	}
	why := p.say("web.memory.refused.untrusted")
	for i := range d.Versions {
		if v := &d.Versions[i]; !v.Current && outside[v.n] {
			v.Why = why
		}
	}
	return d, nil
}

func (p *memoriesPager) chips(d *memoryData, m memory.Memory) {
	at := p.places[m.Scope]
	d.Chips = []chip{{Icon: m.Kind, Text: kindName(p.say, m.Kind)}, {Icon: placeIcon(at.Kind), Text: at.Label(p.say)}}
	if m.Pinned {
		d.Chips = append(d.Chips, chip{Icon: "pin", Text: p.say("web.memory.core")})
	}
	if memory.Untrusted(m.Trust) {
		d.Chips = append(d.Chips, chip{Icon: "alert", Text: p.say("web.memory.outside"), Warn: true})
	}
	if expired(m, p.now) {
		d.Chips = append(d.Chips, chip{Icon: "alert", Text: p.say("web.memory.tag.expired"), Warn: true})
	}
	for _, t := range m.Tags {
		d.Chips = append(d.Chips, chip{Text: "#" + t, Plain: true})
	}
}

// sources tells the words of the user and the text from outside that m stands on. 같은 출처(종류, 가리키는 것, 인용)가
// 여럿이면 한 번만 보인다. AI가 확인한 파일이나 명령은 사람에게 말할 것이 없어 보이지 않는다.
func sources(d *memoryData, m memory.Memory, say memview.Say) {
	seen := map[[3]string]bool{}
	refs := map[string]bool{}
	for _, src := range m.Sources {
		key := [3]string{src.Kind, src.Ref, src.Excerpt}
		if seen[key] {
			continue
		}
		seen[key] = true
		switch {
		case src.Kind == memory.SourceQuote:
			if src.Excerpt != "" {
				d.Said = append(d.Said, src.Excerpt)
			}
		case memory.Untrusted(memory.SourceTrust(src)) && src.Ref != "" && !refs[src.Ref]:
			refs[src.Ref] = true
			d.Unverified = append(d.Unverified, say("web.memory.source.unchecked", src.Ref))
		}
	}
	if len(d.Unverified) == 0 && memory.Untrusted(m.Trust) {
		d.Unverified = []string{say("web.memory.source.unchecked_unknown")}
	}
}

// ties are the memories beside m: the current one that replaced it, the current ones it is linked with and the old ones it
// replaced. 치운 것과 완전히 지운 것은 나오지 않는다.
func (p *memoriesPager) ties(d *memoryData, m memory.Memory, olds []memory.Memory) {
	seen := map[string]bool{m.ID: true}
	add := func(other memory.Memory, reason string, own bool) {
		if !seen[other.ID] {
			seen[other.ID] = true
			d.Ties = append(d.Ties, tie{ID: other.ID, Href: p.href(other.ID), Icon: other.Kind, Title: other.Title, Reason: reason, Own: own})
		}
	}
	// 대신한 기억도 다시 대체됐을 수 있어 지금 것까지 따라간다.
	passed := map[string]bool{m.ID: true}
	for next := m.SupersededBy; next != "" && !passed[next]; {
		passed[next] = true
		after, ok := p.byID[next]
		if !ok {
			break
		}
		if after.State == memory.StateCurrent {
			add(after, p.say("web.memory.tie.now"), false)
			break
		}
		next = after.SupersededBy
	}
	for _, l := range m.Links {
		if other, ok := p.byID[l.MemoryID]; ok && other.State == memory.StateCurrent {
			add(other, cmp.Or(l.Note, p.say("web.memory.tie.linked")), l.Note != "")
		}
	}
	slices.SortFunc(olds, func(a, b memory.Memory) int {
		return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	for _, old := range olds {
		add(old, p.say("web.memory.tie.old"), false)
	}
}

// versions are the history of m, the newest first, and the line under its title.
func (p *memoriesPager) versions(d *memoryData, m memory.Memory, history []memory.Version, lines []memory.LedgerChange) {
	var was *memory.Version // 앞의, 현재값이었던 버전
	current := -1           // 지금 버전의 d.Versions 자리. 숨긴 버전이 있어 이력의 자리와 다르다
	wrote := linesByVersion(lines, m.ID)
	for i, v := range history {
		lost := v.Action == versionLost
		// 밀린 쓰기는 밀린 글의 버전 뒤에 지금 글 그대로인 버전을 같은 때로 하나 더 남긴다. 아무것도 바꾸지 않은 그 버전을 보이면
		// 지금 글을 그 컴퓨터가 쓴 것처럼 읽힌다.
		if !lost && i > 0 && history[i-1].Action == versionLost && history[i-1].At == v.At && was != nil && looksSame(was.Memory, v.Memory) {
			continue
		}
		var line *memory.LedgerChange
		if v.Action != memory.VersionImport { // 옮겨 온 버전을 쓴 줄은 이 저장소에 없다
			line = wrote[v.Version]
		}
		did := didText(p.say, v.Action)
		switch {
		case v.Action == "create" && replacedOthers(line, m.ID):
			did = p.say("web.memory.did.succeeded")
		case lost:
			did = p.say("web.memory.did.edited")
		case did != "":
		case was != nil && was.Memory.Title == v.Memory.Title && was.Memory.Body == v.Memory.Body && was.Memory.SupersededBy == v.Memory.SupersededBy:
			did = changedWhat(p.say, was.Memory, v.Memory)
		default:
			did = p.say("web.memory.did.edited")
		}
		out := versionData{Name: p.say("web.memory.version", v.Version), Line: p.sentence(v.At, p.writer(line), did), n: v.Version}
		if lost {
			out.Name, out.lost = p.say("web.memory.did.lost"), true
		}
		if was != nil {
			out.TitleDiff = changedWords(was.Memory.Title, v.Memory.Title)
			out.BodyDiff = changedWords(was.Memory.Body, v.Memory.Body)
		}
		if !lost {
			was, current = &history[i], len(d.Versions)
			d.Count++
			d.When = out.Line
		}
		d.Versions = append(d.Versions, out)
	}
	if current >= 0 {
		d.Versions[current].Current = true
	}
	slices.Reverse(d.Versions)
	if d.When == "" { // 이력이 없는 옛 기억
		d.When = p.sentence(m.UpdatedAt, "", p.say("web.memory.did.saved"))
	}
}

// looksSame says whether a person sees no difference between two versions of a memory. memory.Same leaves out why it is
// stale, and reads texts that differ only in spacing as one.
func looksSame(a, b memory.Memory) bool {
	return a.Title == b.Title && a.Body == b.Body && a.StaleReason == b.StaleReason && memory.Same(a, b)
}

// changedWhat says what differs between two versions with the same text, in the words of the changes (memview).
func changedWhat(say memview.Say, was, now memory.Memory) string {
	c := memory.LedgerChange{LedgerEntry: memory.LedgerEntry{Before: memory.LedgerBefore{Memories: []memory.Memory{was}}},
		After: map[string]memory.Memory{was.ID: now}}
	return memview.Rows(c, memory.ChangeStanding{Live: true}, say)[0].Text
}

// replacedOthers says whether the line that made the memory id also put another out of use for it. nil is no line.
func replacedOthers(line *memory.LedgerChange, id string) bool {
	return line != nil && slices.ContainsFunc(line.Before.Memories, func(old memory.Memory) bool {
		now, ok := line.After[old.ID]
		return ok && old.State != memory.StateSuperseded && now.State == memory.StateSuperseded && now.SupersededBy == id
	})
}

// changedWords is nil when a and b are the same text.
func changedWords(a, b string) []memview.Piece {
	if a == b {
		return nil
	}
	return memview.Around(memview.Diff(a, b), diffAround)
}

func (p *memoriesPager) sentence(at int64, who, did string) string {
	if who == "" {
		return p.say("web.memory.when_alone", p.when(at), did)
	}
	return p.say("web.memory.when", p.when(at), who, did)
}

// lineOf is the ledger line that wrote the version of the memory id, nil when none did (linesByVersion). To ask about many
// versions of one memory, ask linesByVersion once.
func lineOf(lines []memory.LedgerChange, id string, version int) *memory.LedgerChange {
	return linesByVersion(lines, id)[version]
}

// linesByVersion gives for each version of the memory id the ledger line that wrote it. A version no line wrote is not in
// the map: a memory moved here has no line, and a line that only linked it or attached a source to it wrote no version. 줄은
// 고치기 전의 버전 뒤부터 남긴 버전까지를 썼다. 완전 삭제는 지운 기억의 앞 값을 줄에서 비운다(Before.Forgotten). 비운 줄이 쓴
// 버전은 못 찾으므로, 그 버전을 남긴 가장 오래된 비운 줄로 본다.
func linesByVersion(lines []memory.LedgerChange, id string) map[int]*memory.LedgerChange {
	out := map[int]*memory.LedgerChange{}
	for i := range lines { // lines는 새것부터다: 먼저 적은 줄을 두고 간다
		l := &lines[i]
		after, ok := l.After[id]
		if !ok {
			continue
		}
		from := after.Version + 1 // 이 줄이 쓴 가장 앞 버전
		if slices.Contains(l.Before.Created, id) {
			from = 1
		}
		for j := range l.Before.Memories {
			if m := &l.Before.Memories[j]; m.ID == id {
				from = min(from, m.Version+1)
			}
		}
		for v := from; v <= after.Version; v++ {
			if out[v] == nil {
				out[v] = l
			}
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if after, ok := lines[i].After[id]; ok && len(lines[i].Before.Forgotten) > 0 && out[after.Version] == nil {
			out[after.Version] = &lines[i]
		}
	}
	return out
}

// writer names where the change of line was made, "" when the ledger does not say.
func (p *memoriesPager) writer(line *memory.LedgerChange) string {
	if line == nil {
		return ""
	}
	device := p.devices[memory.ConnectionDevice(line.Connection)]
	switch line.Channel {
	case "web": // memory.ChannelWeb: 그 이름은 웹의 쓰는 이를 만드는 spaces.go만 부른다
		return p.say("web.memory.who.web")
	case memory.ChannelLearnReport, memory.ChannelDaily:
		if device.Name != "" {
			return p.say("web.memory.who.cleanup", device.Name)
		}
		return p.say("web.memory.who.cleanup_alone")
	}
	tool := map[string]string{"claude": "Claude Code", "codex": "Codex"}[line.Host] // 훅이 적는 호스트의 이름
	switch {
	case device.Kind == KindApp || tool == "": // 앱의 연결은 이름이 곧 앱이다
		return device.Name
	case device.Name == "":
		return tool
	}
	return p.say("web.memory.who.tool", device.Name, tool)
}

// didText is what the version action did, "" for an edit, which has no name of its own.
func didText(say memview.Say, action string) string {
	switch action {
	case "create":
		return say("web.memory.did.saved")
	case "merge":
		return say("web.memory.did.merged")
	case "supersede", "same_text":
		return say("web.memory.did.replaced")
	case "remove":
		return say("web.memory.did.removed")
	case "restore":
		return say("web.memory.did.restored")
	case "revert":
		return say("web.memory.did.reverted")
	case "pin":
		return say("web.memory.did.pinned")
	case "unpin":
		return say("web.memory.did.unpinned")
	case "reviewed", "confirm":
		return say("web.memory.did.reviewed")
	case memory.VersionImport:
		return say("web.memory.did.imported")
	}
	return ""
}
