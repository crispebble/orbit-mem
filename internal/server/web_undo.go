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

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
)

// 화면에서 바꾸기: 되돌리기, 모두 되돌리기, 다시 적용, 되살리기, 두 글 고르기. 웹에서 기억을 바꾸는 유일한 곳이다.
//
// 지키는 것:
//   - 저장소의 쓰기는 RevertChanges, RestoreSeen, ChooseSplit만 부른다.
//   - 사람이 보지 못한 것은 바꾸지 않는다: 단추는 본 것(첫 변경과 사슬의 끝줄의 해시, 기억의 버전)을 함께 보내고, 서버는 화면을 만든 것과
//     같은 함수로 다시 구해 견준다. 끝줄과 버전은 저장소가 트랜잭션 안에서 한 번 더 본다.
//   - 성공은 303 뒤의 화면, 거절은 409와 까닭이 든 같은 화면이다. 거절은 아무것도 바꾸지 않는다.
//   - 서버에 알림의 상태를 두지 않는다. 303의 주소는 id와 정해 둔 말만 싣고, 화면은 원장에 그 일이 방금 적힌 때에만 알린다. 남이 만든
//     링크는 글을 정하지 못하고 없는 일을 알리지도 못한다.
//   - 한 번 누름이 한 일은 원장에서 구한다: 한 트랜잭션이 이어 적은 줄의 처음과 끝만 주소와 알림의 폼에 싣는다. 알림의 수, 지나친 것,
//     알림의 「다시 적용」이 다루는 것이 모두 거기서 나온다.

// noticeFor is how long after a write its notice shows. 303 뒤의 화면은 곧 읽힌다: 새로 고친 화면에 다시 나오지 않게 짧게 둔다.
const noticeFor = 20 * time.Second

// pressRead is called, when set, after pressChange read the ledger and before the store writes. 시험만 쓴다: 두 누름이
// 그 사이에서 겹치는 때를 만든다.
var pressRead func()

// formField is a hidden field of a writeForm.
type formField struct{ Name, Value string }

// writeForm is a button that changes memories, with the form it sends (the template "write").
type writeForm struct {
	V *view // 지금 계정의 표시
	// ID is that of the button. 누른 뒤의 화면에서도 같은 자리의 단추는 같은 id다: 스크립트가 초점을 돌려놓는다.
	ID string
	// Form is the id of the form of a button that stands apart from it, "" when the form is around the button.
	// 목록은 찾기 폼 안이고 폼은 겹칠 수 없다.
	Form                            string
	Action                          string
	Class, Icon, Text, Label, Title string
	Fields                          []formField
	Off                             bool // 용량이나 디스크가 모자란다
	// Says is what stands beside the button, outside it: what it takes back and what becomes of the memory. "" for none.
	Says string
}

// apart puts the form of the button outside what holds the button.
func (f *writeForm) apart() { f.Form = "w-" + f.ID }

// apart puts the forms of the buttons of m, which may be nil, outside the message.
func (m *message) apart() {
	if m == nil {
		return
	}
	for _, f := range m.Forms {
		f.apart()
	}
}

// toastButton is the id of the button of the notice.
const toastButton = "toast-act"

// message is what a screen says of the write just made, or of why one was not made.
type message struct {
	Text  string
	Forms []*writeForm
	Links []choiceLink
}

// screenOpts is what a screen shows beside its memories: the write just made (an address) or the one refused.
type screenOpts struct {
	done    doneNote
	refusal func(p *memoriesPager, st *memory.Store, l ledger) (*message, error)
}

// doneNote is what the address after a write says was done. Every part is an id or a fixed word; what it leads to is
// checked against the ledger before it is told (notice).
type doneNote struct {
	what    string // undo, redo, restore, keep, take
	at      string // 첫 변경. 이미 되어 있었다면 바라던 대로인 것 하나다
	all     bool   // 묶음의 단추였다
	again   bool   // 이미 그렇게 되어 있었다
	wrote   string // 되돌리기와 다시 적용이 적은 처음 줄과 끝 줄(batchOf)
	of      string // 알림의 단추였으면 그 알림의 누름이 적은 것(wrote). 그 안에서만 다뤘다
	version int    // 되살린 버전
	// upto is the last ledger line of the screen a revert or a re-apply was pressed on (its through).
	upto string
	// pressed is when (ms) a press found everything as asked already: nothing was written that could say when.
	pressed int64
	// passed are the changes a refusal passed by, for its screen alone. 주소로 읽지 않는다: 남의 링크가 단추를 줄인다.
	passed []string
}

// doneOf reads the note of an address. 모르는 값은 없는 것으로 본다.
func doneOf(v url.Values) doneNote {
	d := doneNote{what: v.Get("done"), at: v.Get("at"), all: v.Get("all") == "1", again: v.Get("again") == "1", wrote: v.Get("wrote"), of: v.Get("of")}
	if !slices.Contains([]string{"undo", "redo", "restore", "keep", "take"}, d.what) || !memory.ValidOp(d.at) {
		return doneNote{}
	}
	d.upto = v.Get("upto")
	d.version, _ = strconv.Atoi(v.Get("v"))
	d.pressed, _ = strconv.ParseInt(v.Get("t"), 10, 64)
	return d
}

// passedOf is the ids of the comma list s, which the form of a group button carries.
func passedOf(s string) (out []string) {
	for _, id := range strings.Split(s, ",") {
		if memory.ValidOp(id) {
			out = append(out, id)
		}
	}
	return out
}

// addTo is back with the note.
func (d doneNote) addTo(back string) string {
	v := url.Values{"done": {d.what}, "at": {d.at}}
	if d.all {
		v.Set("all", "1")
	}
	if d.again {
		v.Set("again", "1")
		v.Set("t", strconv.FormatInt(d.pressed, 10))
	}
	if d.wrote != "" {
		v.Set("wrote", d.wrote)
	}
	if d.of != "" {
		v.Set("of", d.of)
	}
	if d.upto != "" {
		v.Set("upto", d.upto)
	}
	if d.version > 0 {
		v.Set("v", strconv.Itoa(d.version))
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	return back + sep + v.Encode()
}

// current is back without the line its list was grouped at, on the first page: what was written meanwhile shows. 뒤쪽 쪽은
// through를 둔다: 빼면 쪽의 줄이 밀린다.
func current(back string) string {
	u, err := url.Parse(back)
	if err != nil || u.Query().Get("after") != "" {
		return back
	}
	q := u.Query()
	q.Del("through")
	u.RawQuery = q.Encode()
	return u.String()
}

// ── 한 번 누름이 한 일 ──

// batch are the lines that one press wrote, as the ledger has them.
type batch struct {
	from    int             // 처음 줄의 자리(ledger.heads)
	changes map[string]bool // 그 줄들이 되돌리거나 다시 적용한 첫 변경
}

// wroteBy names the lines that reverted the lines reverted: the first and the last of them, "" for none.
func (l ledger) wroteBy(reverted []string) string {
	var first, last string
	for _, h := range l.heads {
		if h.RevertOf == "" || !slices.Contains(reverted, h.RevertOf) {
			continue
		}
		if first == "" {
			first = h.ID
		}
		last = h.ID
	}
	if first == "" {
		return ""
	}
	return first + "," + last
}

// batchOf reads the lines that wrote names (wroteBy). ok is false unless every line from the first to the last is a revert
// written over the web, as the one transaction of a press writes them.
func (l ledger) batchOf(wrote string) (b batch, ok bool) {
	first, last, _ := strings.Cut(wrote, ",")
	b.from = l.index(first)
	to := l.index(last)
	if b.from < 0 || to < b.from {
		return batch{}, false
	}
	b.changes = map[string]bool{}
	for _, h := range l.heads[b.from : to+1] {
		if h.Channel != channelWeb || h.RevertOf == "" {
			return batch{}, false
		}
		b.changes[l.firstOf(h)] = true
	}
	return b, true
}

// holds says whether the press changed the row.
func (b batch) holds(r memview.Row) bool {
	return slices.ContainsFunc(r.Changes, func(id string) bool { return b.changes[id] })
}

// passedBy are the changes of rows that the press which wrote b passed by: still as they were before it, and not written
// since. redo says that the press applied again. upto is the place of the last line the pressed screen had: a change
// made after it was not there to pass by.
func (l ledger) passedBy(rows []memview.Row, b batch, redo bool, upto int) (out []string) {
	for _, r := range rows {
		if !r.Bulk || r.Reverted != redo {
			continue
		}
		for _, id := range r.Changes {
			if !b.changes[id] && l.index(id) <= upto && l.index(l.standings[id].Last.ID) < b.from {
				out = append(out, id)
			}
		}
	}
	return out
}

// passedIn are the changes of rows that the press of d passed by, none when it did not just write.
func (p *memoriesPager) passedIn(l ledger, rows []memview.Row, d doneNote) []string {
	b, ok := l.batchOf(d.wrote)
	if !ok || !p.justWeb(l.heads[b.from]) {
		return nil
	}
	if d.of != "" { // 알림의 단추는 그 알림의 누름이 바꾼 것만 다뤘다
		before, ok := l.batchOf(d.of)
		rows = slices.DeleteFunc(slices.Clone(rows), func(r memview.Row) bool { return !ok || !before.holds(r) })
	}
	return l.passedBy(rows, b, d.what == "redo", l.index(d.upto))
}

// index is the place of the line id in the ledger, -1 for none.
func (l ledger) index(id string) int {
	if i, ok := l.at[id]; ok {
		return i
	}
	return -1
}

// places is the place of every line of heads by its id.
func places(heads []memory.LedgerHead) map[string]int {
	at := make(map[string]int, len(heads))
	for i, h := range heads {
		at[h.ID] = i
	}
	return at
}

// firstOf is the first change of the chain of the line h.
func (l ledger) firstOf(h memory.LedgerHead) string {
	for h.RevertOf != "" {
		before, ok := l.head[h.RevertOf]
		if !ok {
			break
		}
		h = before
	}
	return h.ID
}

// ── 단추 ──

// button is the button id of this screen, whose form posts to action and comes back to back.
func (p *memoriesPager) button(id, action, back string, fields ...formField) *writeForm {
	return &writeForm{V: p.view, ID: id, Action: action, Off: p.off, Fields: append([]formField{{"back", back}}, fields...)}
}

// pressForm is the button that reverts, or with redo applies again, what memview.Bulk takes of rows: those of one line,
// or with all those of a group. It is nil when it takes none. through names the ledger the groups were made of, and
// change one of the group.
func (p *memoriesPager) pressForm(id string, l ledger, change, through, back string, rows []memview.Row, redo, all bool) *writeForm {
	n, seen := memview.Bulk(rows, l.standings, redo)
	if n == 0 {
		return nil
	}
	verb := "undo"
	if redo {
		verb = "redo"
	}
	fields := []formField{{"through", through}, {"seen", memview.SeenHash(seen)}}
	if all {
		fields = append(fields, formField{"all", "1"})
	}
	return p.button(id, "/changes/"+change+"/"+verb, back, fields...)
}

// groupOf is the group of the change, as the ledger up to the line through has it.
func (p *memoriesPager) groupOf(l ledger, through, change string) (memview.Group, bool) {
	end := slices.IndexFunc(l.heads, func(h memory.LedgerHead) bool { return h.ID == through })
	if end < 0 {
		return memview.Group{}, false
	}
	groups := memview.Groups(l.heads[:end+1], p.now.Location())
	i := slices.IndexFunc(groups, func(g memview.Group) bool { return slices.Contains(g.Changes, change) })
	if i < 0 {
		return memview.Group{}, false
	}
	return groups[i], true
}

// groupRowsOf are the rows of the group g that keep takes (nil takes all), made as the page makes them.
func (p *memoriesPager) groupRowsOf(st *memory.Store, l ledger, g memview.Group, keep func(memview.Row) bool) ([]memview.Row, error) {
	found, err := l.rows(st, []memview.Group{g}, nil, keep, map[string]memory.LedgerChange{}, p.say)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return found[0].rows, nil
}

// buttonRow is the row of the change that has its button.
func buttonRow(rows []memview.Row, change string) (memview.Row, bool) {
	i := slices.IndexFunc(rows, func(r memview.Row) bool { return slices.Contains(r.Changes, change) })
	if i < 0 {
		return memview.Row{}, false
	}
	return rows[i], true
}

// changeForm is the button of the one change, as its row has it, and that row: nil when it cannot be reverted by itself.
func (p *memoriesPager) changeForm(id string, st *memory.Store, l ledger, change, through, back string) (*writeForm, memview.Row, error) {
	g, ok := p.groupOf(l, through, change)
	if !ok {
		return nil, memview.Row{}, nil
	}
	rows, err := p.groupRowsOf(st, l, g, nil)
	if err != nil {
		return nil, memview.Row{}, err
	}
	r, ok := buttonRow(rows, change)
	if !ok || !r.Button {
		return nil, memview.Row{}, nil
	}
	return p.pressForm(id, l, change, through, back, []memview.Row{r}, r.Reverted, false), r, nil
}

// paneButton is the button above the memory mid: undo, the name of the button in words (key), or apply again. A change
// that other memories change with says so, and names how many. told says that the line under the title is about the change.
func (p *memoriesPager) paneButton(st *memory.Store, l ledger, mid string, c memory.LedgerChange, back, key string, told bool) (*writeForm, error) {
	form, r, err := p.changeForm("press-memory", st, l, c.ID, l.latest(), back)
	if form == nil {
		return nil, err
	}
	left, err := p.outcomeOf(st, l, slices.Concat(r.Changes, r.With))
	if err != nil {
		return nil, err
	}
	others := left.others(mid)
	redo := "web.memory.redo"
	if others > 0 {
		key = map[string]string{"web.memory.undo.this": "web.memory.undo.this.together", "web.memory.undo.last": "web.memory.undo.last.together"}[key]
		redo = "web.memory.redo.together"
	}
	form.Class, form.Icon, form.Text = "button", "undo", p.say(key)
	if r.Reverted {
		form.Icon, form.Text = "redo", p.say(redo)
	}
	if others > 0 {
		form.Label = p.say("web.memory.together.name", form.Text, others)
		form.Title = form.Label
	}
	form.Says = p.says(c, mid, left, told)
	return form, nil
}

// askRoom turns the buttons of p off and says why on its screen when there is no room to write.
func (s *Server) askRoom(token string, p *memoriesPager) error {
	err := s.spaces.roomOwn(token)
	if key := roomKey(err); key != "" {
		p.view.Disk, p.off = key, true
		return nil
	}
	return err
}

// buttons puts on the memory opened the button above it and those of its history. change is the change it was opened
// from, "" when it was opened as itself: then the button is that of its last change. A version that the store would not
// restore (versionData.Why) has none.
func (p *memoriesPager) buttons(st *memory.Store, l ledger, m *memoryData, change, back string) error {
	for i := range m.Versions {
		if v := &m.Versions[i]; !v.Current && v.Why == "" {
			form := p.button("restore-"+strconv.Itoa(v.n), "/memories/"+m.ID+"/restore", back, formField{"version", strconv.Itoa(v.n)}, formField{"seen", strconv.Itoa(m.version)})
			form.Class, form.Text = "button small", p.say("web.memory.restore")
			name := v.Name
			if v.lost {
				name = p.say("web.memory.restore.lost")
			}
			form.Label = p.say("web.memory.button.of", form.Text, name)
			v.Restore = form
		}
	}
	if m.Split != nil || len(l.heads) == 0 {
		return nil
	}
	var err error
	if change == "" {
		c, lines, ok, err := p.lastChange(st, l, m.ID)
		if !ok || err != nil {
			return err
		}
		now := lineOf(lines, m.ID, m.version) // 제목 아래의 문장은 지금 버전을 쓴 줄의 것이다
		m.Press, err = p.paneButton(st, l, m.ID, c, back, "web.memory.undo.last", now != nil && now.ID == c.ID)
		return err
	}
	read, err := st.LedgerChanges([]string{change})
	if err != nil || len(read) == 0 {
		return err
	}
	told := slices.ContainsFunc(memview.Rows(read[0], l.standings[change], p.say), func(r memview.Row) bool { return r.Memory == m.ID })
	m.Press, err = p.paneButton(st, l, m.ID, read[0], back, "web.memory.undo.this", told)
	return err
}

// latest is the id of the newest line, "" for an empty ledger.
func (l ledger) latest() string {
	if len(l.heads) == 0 {
		return ""
	}
	return l.heads[len(l.heads)-1].ID
}

// ── 알림 ──

// justWeb says whether the line h was written over the web just now.
func (p *memoriesPager) justWeb(h memory.LedgerHead) bool {
	return h.Channel == channelWeb && p.justNow(h.At)
}

// justNow says whether the time at (ms) is within noticeFor before now.
func (p *memoriesPager) justNow(at int64) bool {
	since := p.now.UnixMilli() - at
	return since >= 0 && since < noticeFor.Milliseconds()
}

// notice is what the screen says of the write d, nil when the ledger does not have it. back is the address of the
// screen.
func (p *memoriesPager) notice(st *memory.Store, l ledger, d doneNote, back string) (*message, error) {
	head, ok := l.head[d.at]
	if !ok || d.what == "" {
		return nil, nil
	}
	switch d.what {
	case "undo", "redo":
		if head.RevertOf != "" {
			return nil, nil
		}
		return p.pressed(st, l, d, back)
	case "restore":
		return p.restored(st, l, head, d.version, back)
	}
	return p.chosen(st, l, head, d.what, back)
}

// pressed is the notice of the button that reverted or applied again.
func (p *memoriesPager) pressed(st *memory.Store, l ledger, d doneNote, back string) (*message, error) {
	redo := d.what == "redo"
	standing := l.standings[d.at]
	if d.again {
		if standing.Live != redo || !p.justNow(d.pressed) {
			return nil, nil
		}
		if redo {
			return &message{Text: p.say("web.memory.done.already_redo")}, nil
		}
		return &message{Text: p.say("web.memory.done.already_undo")}, nil
	}
	b, ok := l.batchOf(d.wrote)
	if !ok || !p.justWeb(l.heads[b.from]) || !b.changes[d.at] || standing.Live != redo {
		return nil, nil
	}
	one, many := "web.memory.done.undo", "web.memory.done.undo.many"
	if redo {
		one, many = "web.memory.done.redo", "web.memory.done.redo.many"
	}
	out := &message{Text: p.say(one)}
	displaced, err := p.displacedBy(st, l, d)
	if err != nil {
		return nil, err
	}
	g, found := p.groupOf(l, l.latest(), d.at)
	if !found {
		out.Text += displaced
		return out, nil
	}
	var keep func(memview.Row) bool
	if d.all {
		keep = shownOn(l, back, nil)
	}
	rows, err := p.groupRowsOf(st, l, g, keep)
	if err != nil {
		return nil, err
	}
	// pressed are the rows the press changed that are still as it left them.
	pressed := slices.DeleteFunc(slices.Clone(rows), func(r memview.Row) bool { return r.Reverted == redo || !b.holds(r) })
	if d.all {
		out.Text = p.say(many, max(1, len(pressed)))
		if passed := p.passedIn(l, rows, d); len(passed) > 0 {
			out.Text += ". " + p.say("web.memory.done.passed", len(passed))
		}
	}
	out.Text += displaced
	if redo {
		return out, nil
	}
	var form *writeForm
	if r, ok := buttonRow(rows, d.at); d.all {
		if form = p.pressForm(toastButton, l, d.at, l.latest(), back, pressed, true, true); form != nil {
			form.Fields = append(form.Fields, formField{"wrote", d.wrote})
		}
	} else if ok && r.Button && r.Reverted {
		form = p.pressForm(toastButton, l, d.at, l.latest(), back, []memview.Row{r}, true, false)
	}
	if form != nil {
		form.Class, form.Text = "button small", p.say("web.memory.redo")
		out.Forms = []*writeForm{form}
	}
	return out, nil
}

// webLine is the line head of a change the web made just now, of the kind kind, that is still in effect.
func (p *memoriesPager) webLine(st *memory.Store, l ledger, head memory.LedgerHead, kind string) (memory.LedgerChange, bool, error) {
	if head.Kind != kind || head.RevertOf != "" || !l.standings[head.ID].Live || !p.justWeb(head) {
		return memory.LedgerChange{}, false, nil
	}
	read, err := st.LedgerChanges([]string{head.ID})
	if err != nil || len(read) == 0 {
		return memory.LedgerChange{}, false, err
	}
	return read[0], true, nil
}

// undoNew puts on out the button that takes back the change of head.
func (p *memoriesPager) undoNew(st *memory.Store, l ledger, out *message, change, back string) error {
	form, _, err := p.changeForm(toastButton, st, l, change, l.latest(), back)
	if form != nil {
		form.Class, form.Text = "button small", p.say("web.memory.undo")
		out.Forms = []*writeForm{form}
	}
	return err
}

// displaced says which memories the line put out of use, each in a sentence after the others: "" for none. own are those the
// press was about.
func (p *memoriesPager) displaced(line memory.LedgerChange, own ...string) (out string) {
	for _, was := range line.Before.Memories {
		if now, ok := line.After[was.ID]; ok && !slices.Contains(own, was.ID) && was.State != memory.StateSuperseded && now.State == memory.StateSuperseded {
			out += ". " + p.say("web.memory.done.displaced", was.Title)
		}
	}
	return out
}

// displacedBy is displaced for the lines that the press d wrote: a memory of the change itself is not told, as its replacement is
// what was asked for. 자리는 그사이 저장되거나 옮겨 온 기억이 차지하고 있을 수 있다.
func (p *memoriesPager) displacedBy(st *memory.Store, l ledger, d doneNote) (out string, err error) {
	from, to, _ := strings.Cut(d.wrote, ",")
	var ids, firsts []string
	for _, h := range l.heads[l.index(from) : l.index(to)+1] {
		ids, firsts = append(ids, h.ID), append(firsts, l.firstOf(h))
	}
	wrote, err := st.LedgerChanges(ids)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(wrote, func(c memory.LedgerChange) bool { return p.displaced(c) != "" }) {
		return "", nil
	}
	read, err := st.LedgerChanges(firsts)
	if err != nil {
		return "", err
	}
	own := map[string][]string{}
	for _, c := range read {
		own[c.ID] = slices.Clone(c.Before.Created)
		for _, m := range c.Before.Memories {
			own[c.ID] = append(own[c.ID], m.ID)
		}
	}
	for _, c := range wrote {
		out += p.displaced(c, own[l.firstOf(l.head[c.ID])]...)
	}
	return out, nil
}

// restored is the notice of the restore of a version, by the line head.
func (p *memoriesPager) restored(st *memory.Store, l ledger, head memory.LedgerHead, version int, back string) (*message, error) {
	line, ok, err := p.webLine(st, l, head, memory.ChangeRestore)
	if !ok || err != nil || len(line.Targets) == 0 {
		return nil, err
	}
	shown := line.Targets[0] // 되살린 기억
	after, ok := line.After[shown]
	if !ok {
		return nil, nil
	}
	history, err := st.History(shown)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(history, func(v memory.Version) bool { return v.Version == version })
	if i < 0 || !looksSame(history[i].Memory, after) && (history[i].Memory.Title != after.Title || history[i].Memory.Body != after.Body) {
		return nil, nil
	}
	out := &message{Text: p.say("web.memory.done.restore", version) + p.displaced(line, shown)}
	// 이 기억이 핵심에서 빠졌거나, 핵심이던 기억을 대체하고 그 자리를 잇지 못했다
	if !after.Pinned && slices.ContainsFunc(line.Before.Memories, func(m memory.Memory) bool { return m.Pinned && m.State == memory.StateCurrent }) {
		out.Text += ". " + p.say("web.memory.done.unpinned")
	}
	return out, p.undoNew(st, l, out, head.ID, back)
}

// chosen is the notice of the choice of one of two texts. It names the computer that wrote the text the memory has.
func (p *memoriesPager) chosen(st *memory.Store, l ledger, head memory.LedgerHead, what, back string) (*message, error) {
	line, ok, err := p.webLine(st, l, head, memory.ChangeChoose)
	if !ok || err != nil || len(line.Targets) == 0 {
		return nil, err
	}
	id := line.Targets[0]
	now, ok := line.After[id]
	if !ok {
		return nil, nil
	}
	history, err := st.History(id)
	if err != nil {
		return nil, err
	}
	lines, err := st.LedgerAbout(id)
	if err != nil {
		return nil, err
	}
	name := ""
	// 같은 글의 가장 옛 버전을 쓴 줄이 그 글을 쓴 곳이다. 웹은 글을 쓰지 않고 고를 뿐이다.
	for _, v := range history {
		if v.Memory.Title != now.Title || v.Memory.Body != now.Body {
			continue
		}
		if by := lineOf(lines, id, v.Version); by != nil {
			name = p.devices[memory.ConnectionDevice(by.Connection)].Name
		}
		break
	}
	named, alone := "web.memory.done.keep", "web.memory.done.keep_alone"
	if what == "take" {
		named, alone = "web.memory.done.take", "web.memory.done.take_alone"
	}
	out := &message{Text: p.say(alone)}
	if name != "" {
		out.Text = p.say(named, name)
	}
	return out, p.undoNew(st, l, out, head.ID, back)
}

// ── 쓰기 ──

// failedKeys are the texts that say which write was not made.
var failedKeys = map[string]string{"undo": "web.memory.failed.undo", "redo": "web.memory.failed.redo",
	"restore": "web.memory.failed.restore", "choose": "web.memory.failed.choose"}

// outsideKeys are the texts that say which memory the write would leave with a text from outside (memory.BecomesOutside).
var outsideKeys = map[string]string{"undo": "web.memory.refused.outside.undo", "redo": "web.memory.refused.outside.redo"}

// allPassed says that every change the button would have acted on is at the text it would have left already.
type allPassed struct{ changes []string }

func (e allPassed) Error() string { return "every change is already as asked" }

// rowBlocked refuses a button that the page would not draw, with the reason the page gives.
type rowBlocked struct{ why string }

func (e rowBlocked) Error() string { return "the row has no button" }

// errMissing refuses a write that names a change or a memory the account does not have and did not delete. It is
// answered as the screen of an id that is not there (404): 남의 id와 지어낸 id의 답은 같다.
var errMissing = errors.New("the account has no such change or memory")

func (s *Server) undoChange(w http.ResponseWriter, r *http.Request, id Identity) {
	s.pressChange(w, r, id.User, false)
}

func (s *Server) redoChange(w http.ResponseWriter, r *http.Request, id Identity) {
	s.pressChange(w, r, id.User, true)
}

// pager is a memoriesPager for a write: it makes rows and names no memories.
func (s *Server) pager(r *http.Request, user string) (*memoriesPager, error) {
	devices, err := s.accounts.Devices(user)
	if err != nil {
		return nil, err
	}
	v := newView(r, "web.menu.changes")
	p := &memoriesPager{warn: s.logMemories, say: v.T, view: v, now: s.accounts.Now(), devices: map[string]Device{}}
	for _, d := range devices {
		p.devices[d.ID] = d
	}
	return p, nil
}

// pressChange reverts, or with redo applies again, what the button of a row or of a group showed.
func (s *Server) pressChange(w http.ResponseWriter, r *http.Request, user string, redo bool) {
	form := r.PostForm
	change, through, all := r.PathValue("change"), form.Get("through"), form.Get("all") == "1"
	if !memory.ValidOp(change) || !memory.ValidOp(through) {
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	}
	p, err := s.pager(r, user)
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	verb := "undo"
	if redo {
		verb = "redo"
	}
	back := cmp.Or(s.returnTo(form.Get("back")), "/changes")
	passed, wrote := passedOf(form.Get("passed")), form.Get("wrote")
	keep := func(l ledger) func(memview.Row) bool {
		if !all {
			return nil
		}
		shown := shownOn(l, back, passed)
		if wrote == "" {
			return shown
		}
		// 알림의 단추는 그 누름이 바꾼 것만 다룬다.
		b, ok := l.batchOf(wrote)
		return func(r memview.Row) bool { return ok && shown(r) && b.holds(r) }
	}
	// selected are the rows the button took, in the ledger l.
	selected := func(st *memory.Store, l ledger) ([]memview.Row, error) {
		g, ok := p.groupOf(l, through, change)
		if !ok {
			return nil, memory.ErrChangedSince
		}
		rows, err := p.groupRowsOf(st, l, g, keep(l))
		if err != nil || all {
			return rows, err
		}
		row, ok := buttonRow(rows, change)
		switch {
		case !ok:
			return nil, memory.ErrChangedSince
		case row.Block == memview.BlockForgotten:
			return nil, rowBlocked{p.say("web.memory.refused.forgotten")}
		case !row.Button:
			return nil, rowBlocked{row.Why}
		}
		return []memview.Row{row}, nil
	}
	done := doneNote{what: verb, at: change, all: all, of: wrote, upto: through}
	s.answerWrite(w, r, p, user, verb, back, func(st *memory.Store, who memory.Who) (doneNote, error) {
		l, err := ledgerOf(st)
		if err != nil {
			return done, err
		}
		// 완전히 지운 기억의 줄은 원장에 남는다: 없는 것은 이 계정의 것이 아니다.
		if _, ok := l.head[change]; !ok {
			return done, errMissing
		}
		rows, err := selected(st, l)
		if err != nil {
			return done, err
		}
		if pressRead != nil {
			pressRead()
		}
		n, now := memview.Bulk(rows, l.standings, redo)
		if memview.SeenHash(now) != form.Get("seen") {
			// asAsked is a row of the button that stands as asked.
			asAsked := slices.IndexFunc(rows, func(row memview.Row) bool { return row.Bulk && row.Reverted != redo })
			if n == 0 && asAsked >= 0 {
				done.again, done.at = true, rows[asAsked].Change
				return done, nil
			}
			// 한 번 더 누른 것이면 화면이 본 것은 웹이 방금 적은 줄을 뺀 원장이다. 그렇게 본 것을 그대로 주면 저장소가 가린다.
			g, _ := p.groupOf(l, through, change)
			found := false
			for _, before := range l.unpressed(g) {
				was, err := selected(st, before)
				if err != nil {
					continue
				}
				if m, then := memview.Bulk(was, before.standings, redo); m > 0 && memview.SeenHash(then) == form.Get("seen") {
					rows, now, found = was, then, true
					break
				}
			}
			if !found {
				return done, memory.ErrChangedSince
			}
		}
		in := memory.ChangesRevert{Redo: redo}
		for _, c := range now {
			in.Changes = append(in.Changes, memory.SeenChange{First: c.First, Last: c.Last})
		}
		res, err := st.RevertChanges(in, who)
		if err != nil {
			return done, err
		}
		// 읽은 뒤에 다른 누름이 썼을 수 있다: 쓴 것과 이미 된 것은 지금의 원장에서 본다.
		after, err := ledgerOf(st)
		if err != nil {
			return done, err
		}
		if res.Already {
			// 이번 청의 것 가운데 이미 바라던 대로인 것이 있으면 한 번 더 누른 것이고, 없으면 처음부터 모두 앞의 글이다. 뒤의 것은
			// 아무것도 바꾸지 않았다는 거절이다: 원장에 남은 것이 없어 303의 주소로는 확인할 길이 없다.
			i := slices.IndexFunc(now, func(c memview.Seen) bool { return after.standings[c.First].Live == redo })
			if len(res.Passed) > 0 && i < 0 {
				return done, allPassed{res.Passed}
			}
			done.again = true
			if i >= 0 {
				done.at = now[i].First
			}
			return done, nil
		}
		done.wrote = after.wroteBy(res.Reverted)
		if i := slices.IndexFunc(now, func(c memview.Seen) bool { return !slices.Contains(res.Passed, c.First) }); all && i >= 0 {
			done.at = now[i].First
		}
		return done, nil
	})
}

// shownOn takes the rows the group button of the screen at back acts on: those its filters show, without the passed.
func shownOn(l ledger, back string, passed []string) func(memview.Row) bool {
	var q changesQuery
	if u, err := url.Parse(back); err == nil {
		q = changesQueryOf(u.Query())
	}
	return func(row memview.Row) bool { return q.keeps(l.head[row.Change], row) && !isPassed(row, passed) }
}

// isPassed says whether the row stands only for changes that were passed by.
func isPassed(row memview.Row, passed []string) bool {
	return !slices.ContainsFunc(row.Changes, func(id string) bool { return !slices.Contains(passed, id) })
}

// keeps says whether the filters of q show the row, whose first change is the line h.
func (q changesQuery) keeps(h memory.LedgerHead, r memview.Row) bool {
	return (q.Type == "" || string(r.Kind) == q.Type) && (q.From == "" || q.from(h))
}

// from says whether the line h is of the connection q.From.
func (q changesQuery) from(h memory.LedgerHead) bool {
	if q.From == channelWeb {
		return h.Channel == channelWeb
	}
	return memory.ConnectionDevice(h.Connection) == q.From
}

// unpressed are the ledgers without the last one, two, … lines that the web wrote on the changes of g: what the screen of
// a button just pressed showed is one of them.
func (l ledger) unpressed(g memview.Group) (out []ledger) {
	gone := map[string]bool{}
	for _, h := range slices.Backward(l.heads) {
		if h.Channel != channelWeb || h.RevertOf == "" || !slices.Contains(g.Changes, l.firstOf(h)) {
			continue
		}
		gone[h.ID] = true
		heads := slices.DeleteFunc(slices.Clone(l.heads), func(h memory.LedgerHead) bool { return gone[h.ID] })
		out = append(out, ledger{heads: heads, standings: memory.Standings(heads), head: l.head, at: places(heads)})
	}
	return out
}

// restoreMemory puts a version of a memory back, if the memory is still at the version the screen showed.
func (s *Server) restoreMemory(w http.ResponseWriter, r *http.Request, id Identity) {
	mid := r.PathValue("id")
	version, err1 := strconv.Atoi(r.PostForm.Get("version"))
	seen, err2 := strconv.Atoi(r.PostForm.Get("seen"))
	if !memory.ValidMemoryID(mid) || err1 != nil || err2 != nil {
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	}
	s.writeMemory(w, r, id.User, "restore", mid, func(st *memory.Store, who memory.Who) (doneNote, error) {
		res, err := st.RestoreSeen(mid, version, seen, who)
		return doneNote{what: "restore", at: res.ChangeID, version: version}, err
	})
}

// chooseSplit keeps the current text of a memory with split texts, or puts the other one in its place.
func (s *Server) chooseSplit(w http.ResponseWriter, r *http.Request, id Identity) {
	mid, mark, side := r.PathValue("id"), r.PostForm.Get("mark"), r.PostForm.Get("side")
	seen, err := strconv.Atoi(r.PostForm.Get("seen"))
	if !memory.ValidMemoryID(mid) || mark == "" || side != "keep" && side != "take" || err != nil {
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	}
	s.writeMemory(w, r, id.User, "choose", mid, func(st *memory.Store, who memory.Who) (doneNote, error) {
		change, err := st.ChooseSplit(memory.SplitChoice{Mark: mark, Memory: mid, Lost: side == "take", Seen: seen}, who)
		return doneNote{what: side, at: change}, err
	})
}

// writeMemory is answerWrite for a button of the memory mid.
func (s *Server) writeMemory(w http.ResponseWriter, r *http.Request, user, verb, mid string,
	do func(st *memory.Store, who memory.Who) (doneNote, error)) {
	p, err := s.pager(r, user)
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	s.answerWrite(w, r, p, user, verb, cmp.Or(s.returnTo(r.PostForm.Get("back")), "/memories/"+mid), func(st *memory.Store, who memory.Who) (doneNote, error) {
		// 지운 기억은 「없는 기억」이 아니라 지웠다고 말한다.
		gone := func() error {
			if forgotten, err := st.IsForgotten(mid, ""); err != nil || !forgotten {
				return err
			}
			return memory.ErrForgotten
		}
		if _, err := st.Get(mid); errors.Is(err, memory.ErrNotFound) {
			return doneNote{}, cmp.Or(gone(), errMissing)
		}
		d, err := do(st, who)
		if errors.Is(err, memory.ErrNotFound) { // 묻고 쓰는 사이에 지웠다
			return d, cmp.Or(gone(), err)
		}
		return d, err
	})
}

// answerWrite runs do as the account of the page it came from and answers: the screen of back with what was done, or with why
// nothing was.
func (s *Server) answerWrite(w http.ResponseWriter, r *http.Request, p *memoriesPager, user, verb, back string,
	do func(st *memory.Store, who memory.Who) (doneNote, error)) {
	var done doneNote
	err := s.spaces.writeOwn(s.sessionToken(r), r.PostForm.Get("account"), func(st *memory.Store, who memory.Who) (err error) {
		done, err = do(st, who)
		return err
	})
	switch {
	case err == nil:
		if done.again {
			done.pressed = s.accounts.Now().UnixMilli()
		}
		http.Redirect(w, r, done.addTo(current(back)), http.StatusSeeOther)
	case errors.Is(err, ErrNoSession):
		s.loggedOut(w, r)
	case errors.Is(err, errMissing):
		list := problemData{"/memories", "web.memory.missing.back"}
		if strings.HasPrefix(r.URL.Path, "/changes") {
			list = problemData{"/changes", "web.memory.changes.back"}
		}
		s.titledProblem(w, r, http.StatusNotFound, "web.problem.title", "web.memory.missing", list)
	default:
		s.refuse(w, r, user, verb, back, err)
	}
}

// refusalText is why a write was refused. ok is false for an error that is not the person's to put right.
func refusalText(say memview.Say, err error) (why string, ok bool) {
	var blocked rowBlocked
	var passed allPassed
	var reject *memory.RejectError
	switch {
	case errors.As(err, &passed):
		return say("web.memory.refused.back"), true
	case errors.As(err, &blocked):
		return strings.TrimSuffix(blocked.why, ".") + ".", true
	case errors.Is(err, ErrOtherAccount):
		return say("web.memory.refused.account"), true
	case roomKey(err) != "":
		return say(roomKey(err)), true
	case errors.As(err, &reject):
		return say("web.memory.refused.screen"), true
	case errors.Is(err, memory.ErrForgotten), errors.Is(err, memory.ErrLedgerForgotten):
		return say("web.memory.refused.forgotten"), true
	case errors.Is(err, memory.ErrNothingToRevert):
		return say("web.memory.refused.back"), true
	case errors.Is(err, memory.ErrUntrusted):
		return say("web.memory.refused.untrusted"), true
	case errors.Is(err, memory.ErrSplitSettled):
		return say("web.memory.refused.settled"), true
	case errors.Is(err, memory.ErrNotAllowed):
		return say("web.memory.refused.topic"), true
	case errors.Is(err, memory.ErrChangedSince), errors.Is(err, memory.ErrVersionConflict), errors.Is(err, memory.ErrNotFound),
		errors.Is(err, memory.ErrMovesTogether), errors.Is(err, memory.ErrNotRevertable), errors.Is(err, memory.ErrLedgerMoved),
		errors.Is(err, memory.ErrInvalid):
		return say("web.memory.refused.since"), true
	}
	return "", false
}

// roomKey is the key of the text that says why there is no room to write, "" when err is not that.
func roomKey(err error) string {
	switch {
	case errors.Is(err, ErrFull):
		return "web.memory.room.full"
	case errors.Is(err, ErrDiskLow):
		return "web.memory.room.disk"
	case errors.Is(err, ErrNoMeasure):
		return "web.memory.room.measure"
	}
	return ""
}

// refuse answers a write that err stopped with 409 and the screen of back, which says why and what can be done now.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, user, verb, back string, err error) {
	conflict, _ := errors.AsType[*memory.RevertConflict](err)
	say := newView(r, "web.menu.changes").T
	why, known := refusalText(say, err)
	if !known && conflict == nil {
		s.memoryProblem(w, r, err)
		return
	}
	// 거절의 화면은 지금의 것이다: 처음 쪽은 그사이 적힌 줄까지 묶는다.
	u, perr := url.Parse(current(back))
	if perr != nil {
		u = &url.URL{Path: "/changes"}
	}
	screen := *u
	opts := screenOpts{refusal: func(p *memoriesPager, st *memory.Store, l ledger) (*message, error) {
		out := &message{Text: why}
		if conflict != nil {
			if err := p.conflict(st, l, conflict, screen.String(), out); err != nil {
				return nil, err
			}
		}
		if outside, ok := errors.AsType[*memory.BecomesOutside](err); ok {
			if m, err := st.Get(outside.Memory); err == nil {
				out.Text = p.say(outsideKeys[verb], m.Title)
			} else if !errors.Is(err, memory.ErrNotFound) {
				return nil, err
			}
		}
		out.Text = p.say(failedKeys[verb]) + " " + out.Text + " " + p.say("web.memory.refused.nothing")
		return out, nil
	}}
	var passed allPassed
	if errors.As(err, &passed) { // 지나친 것은 묶음의 단추에서 뺀다
		opts.done.passed = passed.changes
	}
	// 바뀐 것에서 누른 되돌리기가 막혔으면 막은 기억을 연다.
	if conflict != nil && strings.HasPrefix(u.Path, "/changes") {
		if first := s.firstChangeOf(r, conflict.Change); first != "" {
			screen.Path = "/changes/" + first + "/" + conflict.Memory
		}
	}
	v, name, serr := s.screen(r, user, &screen, opts)
	if errors.Is(serr, memory.ErrNotFound) { // 열려던 것이 없으면 그 목록이다
		list := url.URL{Path: "/memories", RawQuery: u.RawQuery}
		if strings.HasPrefix(u.Path, "/changes") {
			list.Path = "/changes"
		}
		screen = list
		v, name, serr = s.screen(r, user, &list, opts)
	}
	if serr != nil {
		s.memoryProblem(w, r, serr)
		return
	}
	// 스크립트는 부분만 끼우므로 이 화면이 어느 주소의 것인지 알아야 한다: 막은 기억을 열었거나 없는 것 대신 목록이면 다르다.
	w.Header().Set("Content-Location", screen.String())
	s.show(w, http.StatusConflict, name, v)
}

// screen is the page of the memories at u.
func (s *Server) screen(r *http.Request, user string, u *url.URL, opts screenOpts) (*view, string, error) {
	parts := strings.Split(u.Path, "/")
	at := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}
	if at(1) == "memories" {
		v, err := s.memoriesView(r, user, listQueryOf(url.Values{"in": u.Query()["in"]}), at(2), opts)
		return v, "memories", err
	}
	v, err := s.changesView(r, user, changesQueryOf(u.Query()), at(2), at(3), opts)
	return v, "changes", err
}

// firstChangeOf is the first change whose chain ends with the line id, "" when there is none.
func (s *Server) firstChangeOf(r *http.Request, id string) (first string) {
	err := s.spaces.readOwn(s.sessionToken(r), func(st *memory.Store) error {
		l, err := ledgerOf(st)
		if err != nil {
			return err
		}
		for change, standing := range l.standings {
			if standing.Last.ID == id || change == id {
				first = change
			}
		}
		return nil
	})
	if err != nil {
		s.logMemories(err)
	}
	return first
}

// conflict says in out what stands against the revert c and what can be done instead.
func (p *memoriesPager) conflict(st *memory.Store, l ledger, c *memory.RevertConflict, back string, out *message) error {
	m, err := st.Get(c.Memory)
	if errors.Is(err, memory.ErrNotFound) {
		out.Text = p.say("web.memory.refused.forgotten")
		return nil
	} else if err != nil {
		return err
	}
	// 나중 줄 가운데 가장 새것
	var later memory.LedgerHead
	for _, h := range l.heads {
		if slices.Contains(c.Later, h.ID) {
			later = h
		}
	}
	switch {
	case c.Back:
		out.Text = p.say("web.memory.refused.back")
	case c.Confirmed && c.SameSession:
		out.Text = p.say("web.memory.refused.confirmed_same", m.Title)
	case c.Confirmed:
		out.Text = p.say("web.memory.refused.confirmed", m.Title)
	case c.Target == 0:
		out.Text = p.say("web.memory.refused.made", m.Title)
	default:
		who := p.writer(&memory.LedgerChange{LedgerEntry: memory.LedgerEntry{Channel: later.Channel, Connection: later.Connection, Host: later.Host}})
		wrote := p.when(later.Written) // 닿은 때(At)가 아니다: 다른 화면처럼 글을 쓴 때다
		switch {
		case later.ID == "":
			out.Text = p.say("web.memory.refused.later_alone", m.Title)
		case who == "":
			out.Text = p.say("web.memory.refused.later_when", m.Title, wrote)
		default:
			out.Text = p.say("web.memory.refused.later", m.Title, wrote, who)
		}
	}
	here := "/memories/" + c.Memory
	outside, err := st.OutsideVersions(c.Memory)
	if err != nil {
		return err
	}
	if c.Target > 0 && !c.Back && !outside[c.Target] {
		form := p.button("refused-restore", here+"/restore", back, formField{"version", strconv.Itoa(c.Target)}, formField{"seen", strconv.Itoa(c.Now)})
		key := "web.memory.restore.version"
		if n := c.Target % 10; n == 0 || n == 3 || n == 6 { // 영, 삼, 육에는 「으로」가 붙는다
			key = "web.memory.restore.version.eu"
		}
		form.Class, form.Text = "button", p.say(key, c.Target)
		out.Forms = append(out.Forms, form)
	} else {
		out.Links = append(out.Links, choiceLink{Href: here, Text: p.say("web.memory.open_memory")})
	}
	// 뒤의 줄이 첫 변경이면 그 변경을 연다.
	if !c.Back && later.ID != "" && later.RevertOf == "" {
		out.Links = append(out.Links, choiceLink{Href: "/changes/" + later.ID + "/" + c.Memory, Text: p.say("web.memory.later")})
	}
	return nil
}
