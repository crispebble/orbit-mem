package memory

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

// 갈라짐 표시의 자리를 정하는 한 곳이다. 지키는 것은 하나다: 쓴 쪽에 지금 서 있는 글은 서버의 현재값이거나 열린 표시가 꼭 하나 있고, 그
// 밖의 표시는 없다. 쓰기들이 어느 차례로 와도 그렇다.
//
// 표시에는 바뀌지 않는 사실만 더해 적는다: 그 글을 말한 원장 줄(splitNote.By)과, 그 글을 알고 지나간 줄들(splitNote.Ends). 열림·덮임·끝남과
// 곁의 기억은 적힌 사실과 지금 값으로 원장 줄을 적을 때마다 다시 구한다(placeTx). 쓰기도 되돌리기도 표시를 스스로 여닫지 않는다. 새로
// 생각할 경우가 나오면 사건 쪽이 아니라 placeTx나 사실을 적는 규칙(factsTx)에 더한다.
//
// 되돌리기는 줄의 살고 죽음을 바꾼다. 그래서 되돌린 줄의 글과 그 줄이 지나간 일은 적힌 사실을 고치지 않아도 없던 것이 되고, 되돌리기를
// 되돌리면 도로 산다.

// splitEnd is a ledger line that went past the losing text of a mark knowing of it, and how: splitContinued, splitMerged, splitKept,
// or the state it left the memory in.
//
// A writer that saw only what had taken the place of the text went past it too. That matters once every line that saw the text is undone: then the last such
// line in effect is kept, with Via the line it came by way of (followTx).
// With How splitBack the line is a revert that made the text stand again, for its own writer at least, and what went past by way
// of Via counts no more. Beside is set instead when the text stood in a mark beside: no revert of the line makes it the current
// value.
type splitEnd struct {
	By     string `json:"by"`
	How    string `json:"how"`
	Via    string `json:"via,omitempty"`
	Beside bool   `json:"beside,omitempty"`
}

// splitBack is splitEnd.How of a revert that made the text stand again.
const splitBack = "back"

// sayerUnknown is splitNote.By of a text no ledger line tells of: it cannot be undone.
const sayerUnknown = "-"

// finished says whether m stays as it is whatever becomes of the lines: a person, or someone who saw both texts, closed it, or
// it was closed before marks told who said their text.
func (m *splitMark) finished() bool {
	return m.ResolvedAt > 0 && (m.By == "" || m.byHand || m.Resolution == splitEdited || m.Resolution == splitReviewed)
}

func (m *splitMark) endedBy(line string) bool {
	return slices.ContainsFunc(m.Ends, func(e splitEnd) bool { return e.By == line && e.How != splitBack })
}

// end adds that a line went past the text of m. The line that said the text does not, and a mark closed before marks told such things stays
// as it is.
func (m *splitMark) end(e splitEnd) {
	if m.By != "" && e.By != m.By && !m.endedBy(e.By) {
		m.Ends = append(m.Ends, e)
	}
}

// back adds that line made the text of m stand again in undoing another.
func (m *splitMark) back(line, undone string) {
	went := slices.ContainsFunc(m.Ends, func(e splitEnd) bool { return e.By == undone && e.How != splitBack && !e.Beside })
	if back := (splitEnd{By: line, How: splitBack, Via: undone}); went && !slices.Contains(m.Ends, back) {
		m.Ends = append(m.Ends, back)
	}
}

// changeLine is the ledger line whose change is settled: id is "" when its caller writes it later (Who.collect).
type changeLine struct {
	id, conn string
	kind     string
	revertOf string
	before   []Memory
	created  []string
}

// splitFacts is what a change tells of texts beside what its line does (changeLine).
type splitFacts struct {
	// judged says that the change was written beside what its writer did not see: what it went past is what the writer says
	// (Late.Seen, Late.Mine), and not what stood here.
	judged bool
	said   []saidText
	lost   []lostText
	ends   []splitEnd // 정리가 닫은 표시: By는 여기서 표시의 id다
}

// saidText is a text the line itself said in memory holder. asked says that it did not become the current value, so that the mark is
// one the write left.
type saidText struct {
	holder string
	text   Content
	note   splitNote
	away   bool // 쓴 쪽에서는 그 기억이 이미 물러나 있었다
	asked  bool
}

// lostText is a text of someone else, version note.Lost of holder, that does not stand once the line is written. orphan says that it
// stood until then: it gets a mark also when every line that said it is undone.
type lostText struct {
	holder string
	text   Content
	note   splitNote
	orphan bool
}

// splitWork is one settling of marks. It is made once the line is written, so what it reads of the ledger and the history holds
// while it lasts.
type splitWork struct {
	s     *Store
	tx    *sql.Tx
	l     *Late // 늦은 쓰기가 아니거나 처음 돌리는 것이면 nil: 여기 있는 것을 모두 보고 쓴 것이다
	line  changeLine
	now   int64
	rows  []*splitMark
	read  map[string]bool // 표시를 읽은 기억
	wrote map[string]string
	texts map[string]*Content
	lives map[string]bool
	pasts map[string]*textPast
	// next are the lines that went on from what each line wrote, and about and made its memories and when it was made, in the memories of gone (goOnTx).
	next, about map[string][]string
	made        map[string]int64
	gone        map[string]bool
	// broken are the memories with a mark that cannot be read.
	broken map[string]bool
}

func (s *Store) newSplitWork(tx *sql.Tx, line changeLine) *splitWork {
	w := &splitWork{s: s, tx: tx, line: line, now: s.recordedAt(s.nowMs()), read: map[string]bool{}, wrote: map[string]string{},
		texts: map[string]*Content{}, lives: map[string]bool{}, pasts: map[string]*textPast{}, broken: map[string]bool{},
		next: map[string][]string{}, about: map[string][]string{}, made: map[string]int64{}, gone: map[string]bool{}}
	if l := s.late(tx); l != nil && !l.First {
		w.l = l
	}
	return w
}

// settleSplitsTx keeps what the line written in tx tells of split texts, and puts the marks about its memories where they are now.
func (s *Store) settleSplitsTx(tx *sql.Tx, line changeLine, facts splitFacts) error {
	w := s.newSplitWork(tx, line)
	ids := slices.Clone(line.created)
	for _, b := range line.before {
		ids = append(ids, b.ID)
		for m, seen := b, map[string]bool{}; m.State == StateSuperseded && m.SupersededBy != "" && !seen[m.ID]; { // 표시는 그때의 후계 곁에 있다
			seen[m.ID] = true
			ids = append(ids, m.SupersededBy)
			next, err := getTx(tx, m.SupersededBy)
			if missing(err) {
				break
			} else if err != nil {
				return err
			}
			m = next
		}
	}
	if err := w.loadTx(ids); err != nil {
		return err
	}
	if line.id != "" {
		if err := w.factsTx(facts); err != nil {
			return err
		}
	}
	return w.writeTx()
}

// loadTx reads the marks about memories ids, and those of texts in their histories, and names who said the text of those from
// before marks told it.
func (w *splitWork) loadTx(ids []string) error {
	ids = slices.DeleteFunc(uniq(ids), func(id string) bool { return id == "" || w.read[id] })
	if len(ids) == 0 {
		return nil
	}
	for _, id := range ids {
		w.read[id] = true
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return w.addTx(`memory_id IN (SELECT value FROM json_each(?)) OR other_id IN (SELECT value FROM json_each(?))`, string(list), string(list))
}

// loadLinesTx reads the marks that name one of lines, and all about the same memories: what becomes of one changes where the others are.
func (w *splitWork) loadLinesTx(lines []string) error {
	cond, args := make([]string, 0, len(lines)), make([]any, 0, len(lines))
	for _, id := range lines {
		cond, args = append(cond, `note LIKE ?`), append(args, `%"by":"`+id+`"%`)
	}
	if len(cond) == 0 {
		return nil
	}
	had := len(w.rows)
	if err := w.addTx(strings.Join(cond, ` OR `), args...); err != nil {
		return err
	}
	var ids []string
	for _, m := range w.rows[had:] {
		ids = append(ids, m.holder(), m.MemoryID)
	}
	return w.loadTx(ids)
}

func (w *splitWork) addTx(cond string, args ...any) error {
	where := `kind='` + FlagSplit + `' AND (` + cond + `)`
	marks, broken, err := readableSplitsTx(w.tx, where, args...)
	if err != nil {
		return err
	}
	if broken != nil {
		if err := w.brokenTx(where, args, marks); err != nil {
			return err
		}
	}
	for _, m := range marks {
		if _, ok := w.wrote[m.ID]; ok {
			continue
		}
		w.wrote[m.ID] = m.Note
		if m.By == "" && m.ResolvedAt == 0 {
			if err := w.nameTx(&m); err != nil {
				return err
			}
		}
		w.rows = append(w.rows, &m)
	}
	return nil
}

// brokenTx keeps which memories have marks of where that are not among marks, those that could be read.
func (w *splitWork) brokenTx(where string, args []any, marks []splitMark) error {
	rows, err := w.tx.Query(`SELECT id, memory_id, other_id FROM audit_flags WHERE `+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m splitMark
		if err := rows.Scan(&m.ID, &m.MemoryID, &m.OtherID); err != nil {
			return err
		}
		if !slices.ContainsFunc(marks, func(o splitMark) bool { return o.ID == m.ID }) {
			w.broken[m.holder()] = true
		}
	}
	return rows.Err()
}

// nameTx finds who said the text of m, a mark from before marks told it.
func (w *splitWork) nameTx(m *splitMark) error {
	m.By = sayerUnknown
	text, err := w.textTx(m)
	if err != nil || text == nil {
		return err
	}
	by, err := w.sayersTx(m.holder(), *text)
	if err != nil {
		return err
	}
	for _, s := range by {
		alive, err := w.aliveTx(s.line)
		if err != nil {
			return err
		}
		if m.By == sayerUnknown || alive {
			m.By = s.line
		}
		if alive {
			break
		}
	}
	return nil
}

// textTx is the losing text of m, nil when it cannot be read: such a mark stays as it is.
func (w *splitWork) textTx(m *splitMark) (*Content, error) {
	if text, ok := w.texts[m.ID]; ok {
		return text, nil
	}
	lost, ok, err := versionSnapshotTx(w.tx, m.holder(), m.Lost)
	if err != nil && !unreadable(err) {
		return nil, err
	}
	var text *Content
	if err == nil && ok {
		c := ContentOf(lost)
		text = &c
	}
	w.texts[m.ID] = text
	return text, nil
}

// aliveTx says whether line is in effect: not undone, or its undo undone in turn. So is one the ledger does not have.
func (w *splitWork) aliveTx(line string) (bool, error) {
	if line == sayerUnknown {
		return true, nil
	}
	if is, ok := w.lives[line]; ok {
		return is, nil
	}
	n, err := revertsOfTx(w.tx, line, "")
	w.lives[line] = n%2 == 0
	return w.lives[line], err
}

// splitPlace is where a mark is: open beside memory when how is "", else closed for how. covered says that it is closed only as no
// current value stands there, twin that another open mark has its text, and gone that the memory was deleted for good.
type splitPlace struct {
	memory, how         string
	covered, twin, gone bool
}

// placeTx is where m is now, but for its twins (placesTx). ok is false for a mark that stays as it is. The first rule that fits holds:
//
//	P1 끝난 표시(finished)               그대로
//	P2 글을 말한 줄이 되돌려져 있음      reverted
//	P3 알고 지나간 줄이 하나라도 살아 있음  그 줄의 까닭. 그 뒤 되돌리기가 글을 다시 세웠으면 세지 않는다(endsTx)
//	P4 대신하는 기억을 완전히 지움       superseded
//	P5 대신하는 기억이 현재값이 아님     그 상태. 그 기억을 치운 줄을 되돌리면 다시 열린다
//	P6 대신하는 기억의 글이 같음         same
//	P7 같은 글의 표시가 그 곁에 열려 있음  same. 먼저 말한 것이 열려 있는다(placesTx)
//	P8 나머지                            대신하는 기억 곁에 열림
func (w *splitWork) placeTx(m *splitMark) (p splitPlace, ok bool, err error) {
	if m.finished() {
		return p, false, nil
	}
	text, err := w.textTx(m)
	if err != nil || text == nil {
		return p, false, err
	}
	// 닫힌 것도 후계의 끝을 따라간다: 그 뒤의 쓰기가 무엇을 이었는지를 거기서 읽는다(passedTx).
	heir, lost := Memory{}, false
	heir, err = w.heirTx(m.holder())
	if lost = missing(err); err != nil && !lost {
		return p, false, err
	}
	if p.memory = heir.ID; lost {
		p.memory = m.MemoryID
	}
	if alive, err := w.aliveTx(m.By); err != nil {
		return p, false, err
	} else if !alive {
		p.how = splitReverted
		return p, true, nil
	}
	if ends, err := w.endsTx(m); err != nil {
		return p, false, err
	} else if len(ends) > 0 {
		p.how = ends[0].How
		return p, true, nil
	}
	switch {
	case lost:
		p.how, p.gone = StateSuperseded, true
	case heir.State != StateCurrent:
		p.how, p.covered = heir.State, true
	case SameText(ContentOf(heir), *text):
		p.how = splitSame
	}
	return p, true, nil
}

// heirTx is the memory that stands in the place of memory id now.
func (w *splitWork) heirTx(id string) (Memory, error) {
	m, err := getTx(w.tx, id)
	if err != nil {
		return m, err
	}
	return heirTx(w.tx, m)
}

// endsTx are the lines in effect that went past the text of m, but for those a revert made it stand again after (splitBack).
func (w *splitWork) endsTx(m *splitMark) (out []splitEnd, err error) {
	back, err := w.backTx(m)
	if err != nil {
		return nil, err
	}
	for _, e := range m.Ends {
		if e.How == splitBack || e.Via != "" && back[e.Via] {
			continue
		}
		if alive, err := w.aliveTx(e.By); err != nil {
			return nil, err
		} else if alive {
			out = append(out, e)
		}
	}
	return out, nil
}

// backTx are the lines whose undoing made the text of m stand again, and is in effect.
func (w *splitWork) backTx(m *splitMark) (back map[string]bool, err error) {
	back = map[string]bool{}
	for _, e := range m.Ends {
		if e.How == splitBack && !back[e.Via] {
			if back[e.Via], err = w.aliveTx(e.By); err != nil {
				return nil, err
			}
		}
	}
	return back, nil
}

// placesTx is where each mark read is now, and reads those beside the same memories. Of several with one text beside one memory the
// first said is open.
func (w *splitWork) placesTx() (map[*splitMark]splitPlace, error) {
	out := map[*splitMark]splitPlace{}
	for i := 0; i < len(w.rows); i++ { // loadTx가 늘린다
		p, ok, err := w.placeTx(w.rows[i])
		if err != nil {
			return nil, err
		}
		if ok {
			out[w.rows[i]] = p
			if p.how == "" {
				if err := w.loadTx([]string{p.memory}); err != nil {
					return nil, err
				}
			}
		}
	}
	open := map[string][]*splitMark{}
	for _, m := range w.rows {
		if p, ok := out[m]; ok && p.how == "" {
			open[p.memory] = append(open[p.memory], m)
		}
	}
	for _, marks := range open {
		if len(marks) < 2 {
			continue
		}
		said := map[*splitMark]int64{}
		for _, m := range marks {
			var err error
			if said[m], err = w.saidAtTx(m); err != nil {
				return nil, err
			}
		}
		slices.SortFunc(marks, func(a, b *splitMark) int {
			return cmp.Or(cmp.Compare(said[a], said[b]), cmp.Compare(a.By, b.By), cmp.Compare(a.ID, b.ID))
		})
		for i, m := range marks {
			if slices.ContainsFunc(marks[:i], func(o *splitMark) bool {
				return out[o].how == "" && SameText(*w.texts[o.ID], *w.texts[m.ID])
			}) {
				p := out[m]
				p.how, p.twin = splitSame, true
				out[m] = p
			}
		}
	}
	return out, nil
}

// saidAtTx is when the text of m was said.
func (w *splitWork) saidAtTx(m *splitMark) (at int64, err error) {
	if m.Said > 0 {
		return m.Said, nil
	}
	err = w.tx.QueryRow(`SELECT at FROM memory_versions WHERE memory_id=? AND version=?`, m.holder(), m.Lost).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) || unreadable(err) {
		return 0, nil
	}
	return at, err
}

// writeTx writes the marks read where they are now. One that is as it was is not written: each that is goes to every computer again.
func (w *splitWork) writeTx() error {
	places, err := w.placesTx()
	if err != nil {
		return err
	}
	for _, m := range w.rows {
		if p, ok := places[m]; ok {
			holder := m.holder()
			was := m.Flag
			if p.covered && m.ResolvedAt == 0 && w.line.id != "" {
				w.ask(m) // 열려 있던 남의 글이 기억과 함께 물러났다
			}
			if m.MemoryID, m.OtherID = p.memory, holder; holder == p.memory {
				m.OtherID = ""
			}
			if m.Resolution = p.how; p.how == "" {
				m.ResolvedAt = 0
			} else if m.ResolvedAt == 0 {
				m.ResolvedAt = max(m.At, w.now)
			}
			if m.Flag == was && !w.noteChanged(m) {
				continue
			}
		} else if !w.noteChanged(m) {
			continue
		}
		if err := w.putTx(m); err != nil {
			return err
		}
	}
	return w.coverUnreadTx()
}

// coverUnreadTx closes the marks that cannot be read beside the memories the line put away: of them only the memory beside is known.
func (w *splitWork) coverUnreadTx() error {
	for _, b := range w.line.before {
		if b.State != StateCurrent {
			continue
		}
		if _, err := w.tx.Exec(`UPDATE audit_flags SET resolved_at=?, resolution=(SELECT state FROM memories WHERE id=memory_id)
			WHERE kind=? AND memory_id=? AND resolved_at=0 AND EXISTS (SELECT 1 FROM memories WHERE id=memory_id AND state<>?)`, w.now, FlagSplit, b.ID, StateCurrent); err != nil {
			return err
		}
	}
	return nil
}

func (w *splitWork) noteChanged(m *splitMark) bool {
	note, _ := json.Marshal(m.splitNote)
	was, ok := w.wrote[m.ID]
	if !ok || was == string(note) {
		return !ok
	}
	var old splitNote // 칸이 없던 때의 글자와는 다를 수 있다
	if json.Unmarshal([]byte(was), &old) != nil {
		return true
	}
	same, _ := json.Marshal(old)
	return string(same) != string(note)
}

func (w *splitWork) putTx(m *splitMark) error {
	note, err := json.Marshal(m.splitNote)
	if err != nil {
		return err
	}
	if _, ok := w.wrote[m.ID]; ok {
		_, err = w.tx.Exec(`UPDATE audit_flags SET memory_id=?, other_id=?, note=?, resolved_at=?, resolution=? WHERE id=?`,
			m.MemoryID, m.OtherID, string(note), m.ResolvedAt, m.Resolution, m.ID)
	} else {
		_, err = w.tx.Exec(`INSERT INTO audit_flags(id,kind,memory_id,other_id,note,actor,at,resolved_at,resolution) VALUES(?,?,?,?,?,?,?,?,?)`,
			m.ID, m.Kind, m.MemoryID, m.OtherID, string(note), m.Actor, m.At, m.ResolvedAt, m.Resolution)
	}
	m.Note, w.wrote[m.ID] = string(note), string(note)
	return err
}

// askedSplit is a mark a line of a late write left, or would have: what it came to is told once the write has ended (tellSplitsTx).
type askedSplit struct{ mark, line string }

// tellSplitsTx says what became of the marks the late write left: those open are the ones of the write (Late.Outcome), and each of its
// lines names its own (NoteSplits), the covered ones too. That a text is kept though its memory is put away is a note.
func (s *Store) tellSplitsTx(tx *sql.Tx) error {
	run := s.late(tx).run
	if len(run.asked) == 0 {
		return nil
	}
	w := s.newSplitWork(tx, changeLine{})
	ids := make([]string, 0, len(run.asked))
	for _, a := range run.asked {
		ids = append(ids, a.mark)
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if err := w.addTx(`id IN (SELECT value FROM json_each(?))`, string(list)); err != nil {
		return err
	}
	places, err := w.placesTx()
	if err != nil {
		return err
	}
	left := map[string][]string{}
	for _, a := range run.asked {
		i := slices.IndexFunc(w.rows, func(m *splitMark) bool { return m.ID == a.mark })
		if i < 0 {
			continue // 표시를 단 줄이 물려졌다(besideTx)
		}
		m := w.rows[i]
		p, ok := places[m]
		switch {
		case !ok:
			continue
		case p.twin:
			for o, at := range places {
				if at.how == "" && at.memory == p.memory && SameText(*w.texts[o.ID], *w.texts[m.ID]) {
					m = o
				}
			}
			fallthrough
		case p.how == "":
			if !slices.Contains(run.marked, m.ID) {
				run.marked = append(run.marked, m.ID)
			}
		case p.covered, p.gone:
			run.note(noteKeptRemoved, m.holder())
			if p.gone {
				continue
			}
		default:
			continue
		}
		if !slices.Contains(left[a.line], m.ID) {
			left[a.line] = append(left[a.line], m.ID)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(left)) {
		ids, err := json.Marshal(left[line])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE ledger SET notes=json_set(notes,'$.`+NoteSplits+`',json(?)) WHERE id=?`, string(ids), line); err != nil {
			return err
		}
	}
	return nil
}

// endSplitsTx closes, for how, the marks that picks says, and gives those closed. With each go all of the same text there, whichever line said it, and those
// of the texts it went on from: whoever settled it settled what came of them.
func (w *splitWork) endSplitsTx(places map[*splitMark]splitPlace, how string, picks func(*splitMark) bool) (out []*splitMark, err error) {
	ends := map[*splitMark][]splitEnd{}
	for m := range places {
		if picks(m) {
			out = append(out, m)
		}
		if ends[m], err = w.endsTx(m); err != nil {
			return nil, err
		}
	}
	picked := slices.Clone(out)
	for i := 0; i < len(out); i++ { // 아래에서 늘어난다
		for m := range places {
			if !slices.Contains(out, m) && slices.ContainsFunc(ends[m], func(e splitEnd) bool { return e.By == out[i].By }) {
				out = append(out, m)
			}
		}
	}
	for m := range places {
		if !slices.Contains(out, m) && slices.ContainsFunc(picked, func(o *splitMark) bool {
			return places[m].memory == places[o].memory && SameText(*w.texts[o.ID], *w.texts[m.ID])
		}) {
			out = append(out, m)
		}
	}
	for _, m := range out {
		if m.Resolution = how; m.ResolvedAt == 0 {
			m.ResolvedAt = max(m.At, w.now)
		}
		if err := w.putTx(m); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// closeSeenSplitsTx closes the marks of memory id that the writer of tx was shown, once it changed the text or said that it
// holds: an app reads the memory as it is now, so all of them, and a late write those it says (Late.Splits). Any other write
// closes none.
func (s *Store) closeSeenSplitsTx(tx *sql.Tx, id, how string) error {
	l := s.late(tx)
	if !s.Guarded && (l == nil || len(l.Splits) == 0) {
		return nil
	}
	w := s.newSplitWork(tx, changeLine{})
	if err := w.loadTx([]string{id}); err != nil || len(w.rows) == 0 {
		return err
	}
	places, err := w.placesTx()
	if err != nil {
		return err
	}
	_, err = w.endSplitsTx(places, how, func(m *splitMark) bool {
		p := places[m]
		// 이 쓰기가 방금 밀어낸 글의 표시는 곁에 보이던 것이 아니다: 되돌리면 열린다.
		return p.memory == id && p.how == "" && (s.Guarded && m.ResolvedAt == 0 || l != nil && w.shown(m, places))
	})
	return err
}

// shown says whether the writer was shown m or a mark of the same text beside the same memory.
func (w *splitWork) shown(m *splitMark, places map[*splitMark]splitPlace) bool {
	for o, p := range places {
		if slices.Contains(w.s.late(w.tx).Splits, o.ID) && p.memory == places[m].memory && SameText(*w.texts[o.ID], *w.texts[m.ID]) {
			return true
		}
	}
	return false
}

// settleSplitTx closes mark id for how, as the cleanup or a person settled it. The cleanup's holds until the line of the change of tx is undone.
func (s *Store) settleSplitTx(tx *sql.Tx, id, how string) ([]*splitMark, error) {
	w := s.newSplitWork(tx, changeLine{})
	if err := w.addTx(`id=?`, id); err != nil {
		return nil, err
	}
	places, err := w.placesTx()
	if err != nil {
		return nil, err
	}
	for m := range places { // 닫힌 표시와 같은 글의 것도 읽는다
		if err := w.loadTx([]string{m.holder(), m.MemoryID}); err != nil {
			return nil, err
		}
	}
	if places, err = w.placesTx(); err != nil {
		return nil, err
	}
	ended, err := w.endSplitsTx(places, how, func(m *splitMark) bool { return m.ID == id })
	if cs := changeOf(tx); cs != nil {
		for _, m := range ended {
			cs.facts.ends = append(cs.facts.ends, splitEnd{By: m.ID, How: how})
		}
	}
	return ended, err
}
