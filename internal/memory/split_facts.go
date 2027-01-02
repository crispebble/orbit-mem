package memory

import (
	"cmp"
	"database/sql"
	"errors"
	"maps"
	"slices"
)

// 표시에 적는 사실(split_settle.go)을 모으는 규칙(E)이다. 열리고 닫히는 것은 이 사실에서 P 규칙(placeTx)이 정한다.
//
//	E1 글을 이어 고침             제가 본 글의 표시에 ends로 이 줄을 더한다. 닫혀 있는 표시에도 더한다(wentTx)
//	E2 기억을 치우거나 대체함     그 글의 표시와, 곁에 보이던 표시에 더한다(putAwayTx)
//	E3 앞의 줄을 거쳐 지나감      지나간 줄이 모두 되돌려졌을 때만, 이어 쓴 줄 가운데 살아 있는 마지막 것 하나를 둔다(followTx)
//	E4 표시를 보고 고치거나 확인  같은 글의 표시와, 그 글이 이어 쓴 앞의 표시를 끝낸다(endSplitsTx)
//	E5 글을 말함                  밀렸거나 이미 선 글과 같으면 제 표시를 둔다. 표시는 그 글을 말한 줄마다 하나다(sayTx)
//	E6 본 적 없는 글을 밀어냄     그 글을 말한 줄마다 표시를 두고, 이 줄이 지나간 것으로는 적지 않는다(loseTx, untoldTx)
//	E7 되돌려서 글이 드러남       그 글의 표시를 이력에서 만들고, 지나갔던 줄은 세지 않게 한다(revealTx, splitBack)
//	E8 되돌려서 글이 물러남       되돌린 줄의 글은 P2가 닫는다. 되돌리기는 이미 있는 표시의 글을 지나가지 않는다: 남이 말한 글은 다시 보인다
//	E9 바뀐 것이 없는 늦은 쓰기   위의 사실을 말하면 원장에 줄을 남긴다(passesTx)
//
// 표시의 by는 되돌리기 줄이 아니다. 그 글을 말한 줄이 모두 되돌려져 있거나 남이 같은 줄을 먼저 되돌렸을 때만 그 글을 세운 되돌리기의
// 것이다(ownTx). 되돌리기의 되돌리기는 앞의 줄을 다시 세울 뿐 아무 글도 지나가지 않는다.
//
// 공통 글은 두 쪽이 다 알던 글이다: 이긴 쪽과 진 쪽이 쓰기 시작한 글 가운데 앞의 것이다(earlier, partedTx).

// sayer is a ledger line that said a text in the history of a memory: version is the last of its versions with the text, from
// then on, and at when it was said. again says that the text stood already and was only saved once more.
type sayer struct {
	line    string
	version int
	at      int64
	conn    string
	place   int // textPast.lines에서의 자리
	again   bool
}

// textPast is what the history and the ledger tell of the texts of a memory. lines are oldest first.
type textPast struct {
	id       string
	versions []Version
	lines    []memoryLine
}

func (w *splitWork) pastTx(id string) (*textPast, error) {
	if p, ok := w.pasts[id]; ok {
		return p, nil
	}
	p := &textPast{id: id}
	var err error
	if p.versions, err = historyTx(w.tx, id); err != nil && !missing(err) && !unreadable(err) {
		return nil, err
	}
	if p.lines, err = linesOfTx(w.tx, id); err != nil && !missing(err) && !unreadable(err) {
		return nil, err
	}
	slices.Reverse(p.lines)
	w.pasts[id] = p
	return p, nil
}

// undoes says whether e is the line of a revert. One whose line was undone before names none.
func (e LedgerEntry) undoes() bool {
	return e.RevertOf != "" || e.ProposalKind == ChangeRevert || e.ProposalKind == ProposalRevert
}

// saidTx says whether the text of version n of memory id is one line e said. A revert says none: it brings back that of another
// line.
func saidTx(tx *sql.Tx, e LedgerEntry, id string, n int) (bool, error) {
	if e.undoes() || !slices.Contains(lineMemories(e), id) {
		return false, nil
	}
	vs, err := historyTx(tx, id)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == n })
	if i < 0 {
		return false, nil
	}
	first := vs[textSince(vs, i)]
	return wroteText(e, id, first.Version) || first.Action == actionUndo && slices.ContainsFunc(vs[:i], func(v Version) bool {
		return wroteText(e, id, v.Version) && SameText(ContentOf(v.Memory), ContentOf(first.Memory))
	}), nil
}

// runEnd is the place of the last version from the i-th on that has its text, in versions of one memory.
func runEnd(vs []Version, i int) int {
	last := i
	if vs[i].Action == actionSplitLost {
		return i
	}
	for k := i + 1; k < len(vs); k++ {
		if vs[k].Action == actionSplitLost {
			continue
		}
		if !SameText(ContentOf(vs[k].Memory), ContentOf(vs[i].Memory)) {
			break
		}
		last = k
	}
	return last
}

// sayersTx are the lines that said text in the history of memory id, oldest version first.
func (w *splitWork) sayersTx(id string, text Content) (out []sayer, err error) {
	past, err := w.pastTx(id)
	if err != nil {
		return nil, err
	}
	vs := past.versions
	add := func(s sayer) {
		if !slices.ContainsFunc(out, func(o sayer) bool { return o.line == s.line }) {
			out = append(out, s)
		}
	}
	for i, v := range vs {
		if !SameText(ContentOf(v.Memory), text) {
			continue
		}
		// 진 글 바로 뒤의 버전은 그 쓰기가 세운 글이 아니라, 서 있던 글을 도로 적은 것이다.
		putBack := i > 0 && vs[i-1].Action == actionSplitLost && textSince(vs, i) != i
		chosen := v.Action == actionSplitLost || !putBack && (v.Action == actionRestated || v.Action == actionRestore)
		if !chosen && textSince(vs, i) != i {
			continue
		}
		s := sayer{line: sayerUnknown, version: vs[runEnd(vs, i)].Version, at: v.At, place: -1}
		if k := slices.IndexFunc(past.lines, func(l memoryLine) bool { return wroteText(l.LedgerEntry, id, v.Version) }); k >= 0 {
			if l := past.lines[k]; l.undoes() {
				continue
			} else {
				s.line, s.conn, s.place = l.ID, l.Connection, k
			}
		} else if v.Action == actionUndo {
			continue
		}
		add(s)
	}
	for k, l := range past.lines { // 같은 글로 다시 저장한 것은 버전을 남기지 않는다(bundleTimesTx)
		if l.undoes() {
			continue
		}
		i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == l.version })
		if i < 0 || !SameText(ContentOf(vs[i].Memory), text) {
			continue
		}
		again := l.ProposalKind == ChangeReviewed && vs[i].Action == "reviewed" || slices.Contains(l.noteIDs(NoteSaidAgain), id)
		if !again {
			owners, err := sourceOwners(w.tx, l.Before.SourceIDs)
			if err != nil {
				return nil, err
			}
			again = slices.Contains(owners, id)
		}
		if again {
			add(sayer{line: l.ID, version: vs[runEnd(vs, i)].Version, at: l.madeAt(), conn: l.Connection, place: k, again: true})
		}
	}
	return out, nil
}

// knowsTx says whether the writer knew that the text of m was said: it stood here as the writer wrote, or it is the writer's own, or
// it was said before the memory took the form the writer saw.
func (w *splitWork) knowsTx(m *splitMark, seenAt int64) (bool, error) {
	at, err := w.saidAtTx(m)
	if err != nil {
		return false, err
	}
	return w.knowsSaidTx(m.By, at, seenAt)
}

func (w *splitWork) knowsSaidTx(line string, at, seenAt int64) (bool, error) {
	if w.l == nil || line == sayerUnknown {
		return true, nil
	}
	if w.line.conn == "" { // 어느 연결인지 모르면 글로만 안다. 그 글이 말해지기 전에 쓴 것은 그것을 본 것이 아니다
		return at <= w.s.nowMs(), nil
	}
	e, err := ledgerLineTx(w.tx, line)
	if errors.Is(err, ErrInvalid) || err == nil && e.Connection == w.line.conn {
		return true, nil
	}
	return err == nil && at <= seenAt, err
}

// aboutTx are the marks of text in the history of one of holders.
func (w *splitWork) aboutTx(holders []string, text Content) (out []*splitMark, err error) {
	if err := w.loadTx(holders); err != nil {
		return nil, err
	}
	for _, m := range w.rows {
		if !slices.Contains(holders, m.holder()) {
			continue
		}
		if lost, err := w.textTx(m); err != nil {
			return nil, err
		} else if lost != nil && SameText(*lost, text) {
			out = append(out, m)
		}
	}
	return out, nil
}

// markTx is the mark of text, version of memory holder, that s said: the one there is, or a new one with the common text of note and the
// lines that went past the text since.
func (w *splitWork) markTx(holder string, text Content, s sayer, note splitNote) (*splitMark, error) {
	about, err := w.aboutTx([]string{holder}, text)
	if err != nil {
		return nil, err
	}
	for _, m := range about {
		if m.By == s.line {
			return m, nil
		}
	}
	if note, err = w.partedTx(holder, text, note); err != nil {
		return nil, err
	}
	of := "text|" + holder
	if s.line == sayerUnknown {
		of += "|" + text.Title + "\n" + text.Body
	}
	m := &splitMark{splitNote: splitNote{Lost: s.version, Base: note.Base, BaseOf: note.BaseOf, By: s.line},
		Flag: Flag{ID: splitID(s.line, of), Kind: FlagSplit, MemoryID: holder, Actor: ActorAutomation, At: w.now}}
	for { // 되돌리기 하나가 두 글을 세웠거나, 읽지 못하는 표시가 그 자리에 있으면 비켜 둔다
		taken := slices.ContainsFunc(w.rows, func(o *splitMark) bool { return o.ID == m.ID })
		if !taken {
			if err := w.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_flags WHERE id=?)`, m.ID).Scan(&taken); err != nil {
				return nil, err
			}
		}
		if !taken {
			break
		}
		of += "|"
		m.ID = splitID(s.line, of)
	}
	w.texts[m.ID] = &text
	if at, err := w.saidAtTx(m); err != nil {
		return nil, err
	} else if at != s.at {
		m.Said = s.at
	}
	ends, err := w.passersTx(holder, text, s)
	if err != nil {
		return nil, err
	}
	for _, e := range ends {
		if e.How != splitBack && e.By != w.line.id {
			m.end(e)
		}
	}
	for _, e := range ends {
		if e.How == splitBack && e.By != w.line.id {
			m.back(e.By, e.Via)
		}
	}
	w.rows = append(w.rows, m)
	return m, nil
}

// passersTx are the lines since s that went on from text, which s said in the history of memory id, or put its memory away, oldest first. One that
// did not know it is none. With splitBack are the reverts that made text stand again.
func (w *splitWork) passersTx(id string, text Content, s sayer) (out []splitEnd, err error) {
	past, err := w.pastTx(id)
	if err != nil {
		return nil, err
	}
	for k, l := range past.lines {
		was, from, left, ok := past.wrote(l)
		if k <= s.place || !ok {
			continue
		}
		if l.undoes() && left.State == StateCurrent && SameText(left, text) && (!SameText(was, text) || was.State != StateCurrent) {
			out = append(out, splitEnd{By: l.ID, How: splitBack, Via: l.RevertOf})
		}
		saw := was
		if unaware, err := w.unawareTx(id, was, l, s); err != nil {
			return nil, err
		} else if unaware || was.State != StateCurrent && slices.ContainsFunc(w.rows, func(o *splitMark) bool { return o.By == l.ID && o.holder() == id }) {
			base, ok, err := w.baseOfTx(l, id)
			if err != nil {
				return nil, err
			} else if !ok {
				continue
			}
			saw = base
		}
		if !SameText(saw, text) {
			continue
		} else if l.undoes() {
			if _, chain, undoing, err := w.undoneTx(l.RevertOf); err != nil {
				return nil, err
			} else if !undoing || slices.Contains(chain, past.stoodBy(from)) {
				continue
			}
		}
		if !SameText(was, left) {
			out = append(out, splitEnd{By: l.ID, How: splitContinued})
		} else if was.State == StateCurrent && left.State != StateCurrent {
			out = append(out, splitEnd{By: l.ID, How: left.State})
		}
	}
	for _, o := range w.rows { // 제 글이 밀린 쓰기가 이어 쓴 글이다
		if o.holder() != id || o.By == "" || o.By == sayerUnknown {
			continue
		}
		if base, ok, err := w.versionTx(id, o.splitNote); err != nil {
			return nil, err
		} else if !ok || !SameText(base.Content, text) {
			continue
		} else if said, err := w.textTx(o); err != nil {
			return nil, err
		} else if at, err := w.saidAtTx(o); err != nil {
			return nil, err
		} else if said == nil || SameText(*said, text) || s.at > at {
			continue
		} else if by, err := ledgerLineTx(w.tx, o.By); errors.Is(err, ErrInvalid) || by.undoes() {
			continue
		} else if err != nil {
			return nil, err
		} else if s.at <= base.At || by.Connection == s.conn && s.conn != "" {
			out = append(out, splitEnd{By: o.By, How: splitContinued})
		}
	}
	return out, nil
}

// wrote is the memory before line l, its version from then, and the memory after. ok is false when the ledger or the history does not tell.
func (p *textPast) wrote(l memoryLine) (was Content, from int, left Content, ok bool) {
	i := slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == p.id })
	k := slices.IndexFunc(p.versions, func(v Version) bool { return v.Version == l.version })
	if i < 0 || k < 0 {
		return was, 0, left, false
	}
	return ContentOf(l.Before.Memories[i]), l.Before.Memories[i].Version, ContentOf(p.versions[k].Memory), true
}

// followTx answers one question of m: once no line that went past its text is in effect any more, is one that went on from what such a line wrote,
// knowing of it? The last of those is kept in m.Ends, with the line it came by way of, and asked again whenever a line is undone or comes late. A revert goes on from nothing: it
// makes a text stand again (E3). Neither does a line of a memory that stands in the place of this one no longer.
func (w *splitWork) followTx(m *splitMark) error {
	m.Ends = slices.DeleteFunc(slices.Clone(m.Ends), func(e splitEnd) bool { return e.Via != "" && e.How != splitBack })
	if ends, err := w.endsTx(m); err != nil || len(ends) > 0 {
		return err
	}
	back, err := w.backTx(m)
	if err != nil {
		return err
	}
	via, lines := map[string]string{}, []string{} // 이어 쓴 줄마다 그것이 거쳐 온 끝낸 줄이다
	add := func(line, by string) {
		if via[line] == "" {
			via[line], lines = by, append(lines, line)
		}
	}
	for _, e := range m.Ends {
		if e.How != splitBack && !back[e.By] {
			add(e.By, e.By)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if err := w.goOnTx(m.holder()); err != nil {
		return err
	}
	heir, err := w.heirTx(m.holder())
	if err != nil {
		if missing(err) {
			err = nil // 더 물을 것이 없다(P4)
		}
		return err
	}
	last := ""
	for i := 0; i < len(lines); i++ { // 아래에서 늘어난다
		line := lines[i]
		for _, id := range w.about[line] {
			if err := w.goOnTx(id); err != nil {
				return err
			}
		}
		if alive, err := w.aliveTx(line); err != nil {
			return err
		} else if alive && slices.Contains(w.about[line], heir.ID) && (last == "" || w.made[line] > w.made[last]) {
			last = line
		}
		for _, next := range w.next[line] {
			add(next, via[line])
		}
		for _, o := range w.rows { // 밀린 글을 이어 쓴 줄은 그 글의 표시가 안다
			for _, e := range o.Ends {
				if o.By == line && e.How != splitBack && e.Via == "" && !e.Beside {
					add(e.By, via[line])
				}
			}
		}
	}
	if last != "" {
		m.end(splitEnd{By: last, How: splitContinued, Via: via[last]})
	}
	return nil
}

// goOnTx reads which lines went on from what each line wrote in memory id, in one pass of its history.
func (w *splitWork) goOnTx(id string) error {
	if w.gone[id] {
		return nil
	}
	w.gone[id] = true
	if err := w.loadTx([]string{id}); err != nil {
		return err
	}
	past, err := w.pastTx(id)
	if err != nil {
		return err
	}
	for _, l := range past.lines {
		w.about[l.ID], w.made[l.ID] = lineMemories(l.LedgerEntry), l.madeAt()
		was, n, left, ok := past.wrote(l)
		if _, went := wentFrom(was, left); !ok || !went || l.undoes() {
			continue
		}
		from, by := past.origin(n), sayer{}
		if k := past.place(from); k >= 0 {
			by.conn = past.lines[k].Connection
		}
		if unaware, err := w.unawareTx(id, was, l, by); err != nil {
			return err
		} else if !unaware && from != "" {
			w.next[from] = append(w.next[from], l.ID)
		}
	}
	return nil
}

// origin is the line that wrote the text of version n. One that a revert made stand again is still of the line that wrote it.
func (p *textPast) origin(n int) string {
	for range p.lines {
		line := p.stoodBy(n)
		k := p.place(line)
		if k < 0 || !p.lines[k].undoes() {
			return line
		}
		if k = p.place(p.lines[k].RevertOf); k < 0 {
			break
		}
		_, from, _, ok := p.wrote(p.lines[k])
		if !ok {
			break
		}
		n = from
	}
	return ""
}

// stoodBy is the line that made the text of version n stand, "" when none is known to. Whoever undoes that line takes its text back, and
// says nothing of others who wrote the same.
func (p *textPast) stoodBy(n int) string {
	i := slices.IndexFunc(p.versions, func(v Version) bool { return v.Version == n })
	if i < 0 {
		return ""
	}
	first := p.versions[textSince(p.versions, i)]
	if k := slices.IndexFunc(p.lines, func(l memoryLine) bool { return wroteText(l.LedgerEntry, p.id, first.Version) }); k >= 0 {
		return p.lines[k].ID
	}
	return ""
}

// place is where line is among the lines of the memory, -1 when it is not.
func (p *textPast) place(line string) int {
	return slices.IndexFunc(p.lines, func(l memoryLine) bool { return l.ID == line })
}

// unawareTx says whether line l put out text, of memory holder, without knowing that s said it: it left a mark of it then. What its own computer said before
// it knew.
func (w *splitWork) unawareTx(holder string, text Content, l memoryLine, s sayer) (bool, error) {
	if s.conn != "" && l.Connection == s.conn {
		return false, nil
	}
	marks, err := w.aboutTx([]string{holder}, text)
	if err != nil || len(marks) == 0 {
		return false, err
	}
	return slices.ContainsFunc(marks, func(o *splitMark) bool { return unaware(o, l.ID) && (l.RevertOf == "" || o.By != l.RevertOf) }), nil
}

// unaware says whether line put the text of m out without having seen it stand.
func unaware(m *splitMark, line string) bool {
	return m.By != line && !slices.ContainsFunc(m.Ends, func(e splitEnd) bool { return e.By == line && e.How != splitBack && e.Via == "" && !e.Beside })
}

// versionTx is the common text of note, of a mark of holder. ok is false when it is unknown or there is none.
func (w *splitWork) versionTx(holder string, note splitNote) (Basis, bool, error) {
	if note.Base <= 0 {
		return Basis{}, false, nil
	}
	past, err := w.pastTx(cmp.Or(note.BaseOf, holder))
	if err != nil {
		return Basis{}, false, err
	}
	i := slices.IndexFunc(past.versions, func(v Version) bool { return v.Version == note.Base })
	if i < 0 {
		return Basis{}, false, nil
	}
	return Basis{Content: ContentOf(past.versions[i].Memory), At: past.versions[i].At}, true, nil
}

// baseNoteTx is the text line l wrote from in memory holder, as the common text of a mark: that of the mark of what it wrote, else the one that stood
// then, else, when it did not know that one, the common text of the two.
func (w *splitWork) baseNoteTx(l memoryLine, holder string) (splitNote, error) {
	for _, m := range w.rows {
		if m.By == l.ID && m.holder() == holder {
			return splitNote{Base: m.Base, BaseOf: m.BaseOf}, nil
		}
	}
	i := slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == holder })
	if i < 0 {
		return splitNote{}, nil
	}
	b := l.Before.Memories[i]
	about, err := w.aboutTx([]string{holder}, ContentOf(b))
	if err != nil {
		return splitNote{}, err
	}
	if slices.ContainsFunc(about, func(m *splitMark) bool { return !unaware(m, l.ID) }) {
		about = nil
	}
	for _, m := range about {
		return splitNote{Base: m.Base, BaseOf: m.BaseOf}, nil
	}
	return splitNote{Base: b.Version, BaseOf: holder}, nil
}

func (w *splitWork) baseOfTx(l memoryLine, holder string) (Content, bool, error) {
	note, err := w.baseNoteTx(l, holder)
	if err != nil {
		return Content{}, false, err
	}
	base, ok, err := w.versionTx(holder, note)
	return base.Content, ok, err
}

// marksTx are the marks of t, one for each line that said it.
func (w *splitWork) marksTx(t lostText) (out []*splitMark, err error) {
	holder, text, note := t.holder, t.text, t.note
	by, err := w.sayersTx(holder, text)
	if err != nil {
		return nil, err
	}
	heir, err := w.heirTx(holder)
	if err != nil && !missing(err) {
		return nil, err
	}
	any := false
	for _, s := range by {
		alive, err := w.aliveTx(s.line)
		if err != nil {
			return nil, err
		}
		any = any || alive
	}
	for _, s := range by {
		base := note
		if s.place >= 0 && s.line != w.line.id { // 이긴 쪽이 본 글이 진 쪽은 모르는 것일 수 있다
			from, err := w.baseNoteTx(w.pasts[holder].lines[s.place], holder)
			if err != nil {
				return nil, err
			}
			if seen, ok, err := w.versionTx(holder, from); err != nil {
				return nil, err
			} else if ok && heir.State == StateCurrent && SameText(seen.Content, ContentOf(heir)) { // 이긴 글이 진 글의 앞 글이다
				base = from
			} else {
				base = earlier(holder, note, from)
			}
		}
		m, err := w.markTx(holder, text, s, base)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if any || !t.orphan {
		return out, nil
	}
	s := sayer{line: sayerUnknown, version: note.Lost, at: w.now, place: -1}
	past, err := w.pastTx(holder)
	if err != nil {
		return nil, err
	}
	for k, l := range slices.Backward(past.lines) { // 말한 줄은 되돌려졌는데 글은 남의 근거로 남아 있었다: 그렇게 남긴 되돌리기의 것이다
		if l.undoes() && l.ID != w.line.id && l.RevertedBy == "" {
			s.line, s.place = l.ID, k
			break
		}
	}
	m, err := w.markTx(holder, text, s, note)
	return append(out, m), err
}

// tellsTx says whether what the line said in memory id shows that it went on from text.
func (w *splitWork) tellsTx(id string, text Content) (bool, error) {
	past, err := w.pastTx(id)
	if err != nil {
		return false, err
	}
	i := past.place(w.line.id)
	if i < 0 {
		return false, nil
	}
	left := slices.IndexFunc(past.versions, func(v Version) bool { return v.Version == past.lines[i].version })
	from, ok, err := w.baseOfTx(past.lines[i], id)
	return ok && SameText(from, text) && (slices.ContainsFunc(w.rows, func(m *splitMark) bool { return m.By == w.line.id && m.holder() == id }) ||
		left >= 0 && !SameText(ContentOf(past.versions[left].Memory), text)), err
}

// untoldTx makes the marks of text, which the line went past in the history of memory id, that nothing else makes: of each line that said it and that the writer
// does not know (E6), and with all of each other too, unless what the line said shows that it went on from text.
func (w *splitWork) untoldTx(id string, text Content, seenAt int64, all bool) error {
	if !all && w.l == nil {
		return nil
	}
	by, err := w.sayersTx(id, text)
	if err != nil {
		return err
	}
	past, err := w.pastTx(id)
	if err != nil {
		return err
	}
	if err := w.loadTx([]string{id}); err != nil {
		return err
	}
	for _, s := range by {
		// 밀리고도 표시가 없는 글은, 다시 저장한 뒤에 남이 고쳐 갈라진 것이 아니라고 본 것이다(editTx).
		if s.again || s.line == w.line.id || !slices.ContainsFunc(w.rows, func(m *splitMark) bool { return m.By == s.line && m.holder() == id }) &&
			slices.ContainsFunc(past.versions, func(v Version) bool { return v.Version == s.version && v.Action == actionSplitLost }) {
			continue
		}
		knows, err := w.knowsSaidTx(s.line, s.at, seenAt)
		if err != nil {
			return err
		}
		if knows {
			if tells, err := w.tellsTx(id, text); err != nil {
				return err
			} else if tells || !all {
				continue
			}
		}
		note, err := w.baseTx(id, text, s, "")
		if err != nil {
			return err
		}
		if !knows { // 쓴 쪽도 그 글을 말했다: 둘이 다 알던 글은 앞의 것이다
			about, err := w.aboutTx([]string{id}, text)
			if err != nil {
				return err
			}
			for _, m := range about {
				note = earlier(id, note, m.splitNote)
			}
		}
		if base, ok, err := w.versionTx(id, note); err != nil {
			return err
		} else if !all && ok && SameText(base.Content, text) {
			continue // 둘 다 받은 글을 도로 고른 것이다
		}
		if _, err := w.markTx(id, text, s, note); err != nil {
			return err
		}
	}
	return nil
}

// wentTx has the marks of text, in the history of one of holders, know that the line went past it. all is that of untoldTx: nothing else here tells of
// the text, as it did not stand when the line came.
func (w *splitWork) wentTx(holders []string, text Content, how string, seenAt int64, all bool) error {
	for _, id := range holders {
		if err := w.untoldTx(id, text, seenAt, all); err != nil {
			return err
		}
	}
	marks, err := w.aboutTx(holders, text)
	if err != nil {
		return err
	}
	for _, m := range marks {
		if knows, err := w.knowsTx(m, seenAt); err != nil {
			return err
		} else if knows {
			m.end(splitEnd{By: w.line.id, How: how})
		}
	}
	return nil
}

// factsTx keeps in the marks what the line tells of texts.
func (w *splitWork) factsTx(f splitFacts) error {
	for _, e := range f.ends {
		for _, m := range w.rows {
			if m.ID == e.By {
				m.end(splitEnd{By: w.line.id, How: e.How})
			}
		}
	}
	undo := (LedgerEntry{ProposalKind: w.line.kind, RevertOf: w.line.revertOf}).undoes()
	if undo {
		if err := w.revealedTx(); err != nil {
			return err
		}
	}
	// 밀어낸 글의 표시가 있어야 이 줄이 무엇에서 썼는지 안다(baseNoteTx).
	for _, t := range f.lost {
		if err := w.loseTx(t); err != nil {
			return err
		}
	}
	var away []*splitMark
	for _, t := range f.said {
		if m, err := w.sayTx(t); err != nil {
			return err
		} else if m != nil && t.away {
			away = append(away, m)
		}
	}
	if !undo {
		if err := w.passedTx(f.judged); err != nil {
			return err
		}
	}
	for _, m := range away {
		if err := w.awayTx(m); err != nil {
			return err
		}
	}
	if !undo && w.l == nil {
		return nil // 되돌려진 글을 지나가는 것은 늦은 쓰기뿐이다
	}
	for _, m := range slices.Clone(w.rows) {
		if err := w.followTx(m); err != nil {
			return err
		}
	}
	return nil
}

// sayTx has the mark of a text the line said, nil when the ledger and the history tell all of it: it stands, and what it was written from
// too is known.
func (w *splitWork) sayTx(t saidText) (*splitMark, error) {
	past, err := w.pastTx(t.holder)
	if err != nil {
		return nil, err
	}
	i := len(past.versions) - 1
	for ; i >= 0 && !SameText(ContentOf(past.versions[i].Memory), t.text); i-- {
	}
	if i < 0 {
		return nil, nil
	}
	says := sayer{line: w.line.id, version: past.versions[i].Version, at: w.s.nowMs(), conn: w.line.conn, place: len(past.lines) - 1}
	now, err := getTx(w.tx, t.holder)
	if err != nil && !missing(err) {
		return nil, err
	}
	was, had, err := w.versionTx(t.holder, t.note)
	if err != nil {
		return nil, err
	}
	if !t.asked && !t.away && (now.State == StateCurrent || had && SameText(was.Content, t.text)) { // 대체된 기억에 선 글은 아무에게도 안 보인다
		by, err := w.sayersTx(t.holder, t.text)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(by, func(s sayer) bool { return s.line == w.line.id && !s.again }) {
			k := past.place(w.line.id)
			from, err := w.baseNoteTx(past.lines[k], t.holder)
			if err != nil {
				return nil, err
			}
			told, tells, err := w.versionTx(t.holder, from)
			if err != nil {
				return nil, err
			}
			if had == tells && SameText(was.Content, told.Content) && (had || t.note.Base == from.Base) {
				return nil, nil
			}
		}
	}
	m, err := w.markTx(t.holder, t.text, says, t.note)
	if err == nil && t.asked {
		w.ask(m)
	}
	return m, err
}

// earlier is the earlier of two common texts for marks of holder: both sides knew it.
func earlier(holder string, a, b splitNote) splitNote {
	if b.Base > 0 && a.Base > b.Base && cmp.Or(a.BaseOf, holder) == cmp.Or(b.BaseOf, holder) {
		a.Base, a.BaseOf = b.Base, b.BaseOf
	}
	return a
}

// loseTx has the marks of a text that does not stand.
func (w *splitWork) loseTx(t lostText) error {
	marks, err := w.marksTx(t)
	w.ask(marks...)
	return err
}

func (w *splitWork) ask(marks ...*splitMark) {
	if w.l == nil {
		return
	}
	for _, m := range marks {
		w.l.run.asked = append(w.l.run.asked, askedSplit{m.ID, w.line.id})
	}
}

// passedText is a text of memory id the line went past, and how says what became of it.
type passedText struct {
	id   string
	text Content
	how  string
	away bool  // 기억을 현재값에서 물렸다
	at   int64 // 쓴 쪽이 본 글의 때
}

// wentFrom is how a writer that saw a memory as was left it as left. ok is false when it went past no text.
func wentFrom(was, left Content) (how string, ok bool) {
	if !SameText(was, left) {
		return splitContinued, true
	}
	return left.State, was.State == StateCurrent && left.State != StateCurrent
}

// passingTx are the texts the line went past, and by whose account: for one written beside what its writer did not see (judged) those the
// writer says, else those that stood here.
func (w *splitWork) passingTx(judged bool) (out []passedText, err error) {
	add := func(id string, was, left Content, at int64) {
		if how, ok := wentFrom(was, left); ok {
			out = append(out, passedText{id, was, how, was.State == StateCurrent && left.State != StateCurrent, at})
		}
	}
	if judged {
		for _, id := range slices.Sorted(maps.Keys(w.l.Mine)) {
			if seen, ok := w.l.Seen[id]; ok {
				add(id, seen.Content, w.l.Mine[id], seen.At)
			}
		}
		return out, nil
	}
	for _, b := range w.line.before {
		now, err := getTx(w.tx, b.ID)
		if missing(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		var at int64
		if w.l != nil {
			seen, ok := w.l.Seen[b.ID]
			if !ok || !SameText(seen.Content, ContentOf(b)) {
				continue // 딸린 일이 밀어낸 기억이다: 쓴 쪽은 그 글을 모른다
			}
			at = seen.At
		}
		add(b.ID, ContentOf(b), ContentOf(now), at)
	}
	return out, nil
}

// passedTx keeps the texts the line went past (passingTx). A memory it put away takes the marks beside it that the writer was shown along.
func (w *splitWork) passedTx(judged bool) error {
	texts, err := w.passingTx(judged)
	if err != nil {
		return err
	}
	var away []string
	for _, t := range texts {
		if t.away {
			away = append(away, t.id)
		}
		if !judged && !slices.ContainsFunc(w.rows, func(m *splitMark) bool { return m.By != "" }) {
			continue // 적을 표시가 없으면 원장을 훑지 않는다
		}
		holders, create := []string{t.id}, false
		if judged {
			now, err := getTx(w.tx, t.id)
			if missing(err) {
				continue
			} else if err != nil {
				return err
			}
			if now, err = standsTx(w.tx, now); err != nil && !missing(err) {
				return err
			}
			holders = uniq([]string{now.ID, t.id})
			i := slices.IndexFunc(w.line.before, func(b Memory) bool { return b.ID == now.ID })
			create = i < 0 || !SameText(ContentOf(w.line.before[i]), t.text) ||
				SameText(ContentOf(now), t.text) && (w.line.before[i].State != StateCurrent || now.State == StateCurrent)
		}
		if err := w.wentTx(holders, t.text, t.how, t.at, create); err != nil {
			return err
		}
	}
	if len(away) == 0 || len(w.rows) == 0 {
		return nil
	}
	return w.putAwayTx(away)
}

// putAwayTx has the marks that stood beside memories ids, which the line put away, and that its writer was shown, know of it.
func (w *splitWork) putAwayTx(ids []string) error {
	var at []*splitMark // 그 기억들 곁의, 글을 읽을 수 있는 표시
	for _, m := range w.rows {
		if text, err := w.textTx(m); err != nil {
			return err
		} else if text != nil && !m.finished() && slices.Contains(ids, m.MemoryID) {
			at = append(at, m)
		}
	}
	for _, m := range at {
		if now, err := getTx(w.tx, m.MemoryID); err != nil {
			return err
		} else if now.State != StateCurrent && slices.ContainsFunc(at, func(o *splitMark) bool { // 글이 같으면 갈라짐은 하나다: 누가 말한 것이든 함께 끝난다
			return o.MemoryID == m.MemoryID && SameText(*w.texts[o.ID], *w.texts[m.ID]) && (o.ResolvedAt == 0 || o.Resolution == splitSame) &&
				(w.l == nil || slices.Contains(w.l.Splits, o.ID))
		}) {
			m.end(splitEnd{By: w.line.id, How: now.State, Beside: true})
		}
	}
	return nil
}

// awayTx gives m, a text its writer said of a memory that was put away there already, the lines that did that: they stand for the writer
// whatever it said of the text.
func (w *splitWork) awayTx(m *splitMark) error {
	past, err := w.pastTx(m.holder())
	if err != nil {
		return err
	}
	for _, l := range past.lines {
		was, _, left, ok := past.wrote(l)
		if !ok || l.ID == w.line.id || l.undoes() || was.State != StateCurrent || left.State == StateCurrent {
			continue
		}
		if w.l == nil || w.line.conn == "" || l.Connection == w.line.conn || l.madeAt() <= w.l.Seen[m.holder()].At {
			m.end(splitEnd{By: l.ID, How: left.State})
		}
	}
	return nil
}

// undoneTx follows a revert of line id back to the line it is in the end about: chain are the lines on the way, that one last, and undoing says that the
// revert takes it back, rather than putting it back in effect. A revert of a line someone else had undone names none: it undoes too.
func (w *splitWork) undoneTx(id string) (said LedgerEntry, chain []string, undoing bool, err error) {
	said.RevertOf, chain = id, []string{}
	for said.RevertOf != "" && !slices.Contains(chain, said.RevertOf) {
		e, err := ledgerLineTx(w.tx, said.RevertOf)
		if errors.Is(err, ErrInvalid) {
			break
		} else if err != nil {
			return said, nil, false, err
		}
		said, chain = e, append(chain, e.ID)
	}
	return said, chain, len(chain) == 0 || (len(chain)%2 == 1) != said.undoes(), nil
}

// revealedTx gives the texts that stand for a writer again with the line, which undoes another, the marks they have none of yet.
func (w *splitWork) revealedTx() error {
	said, chain, undoing, err := w.undoneTx(w.line.revertOf)
	if err != nil {
		return err
	}
	turns := len(chain)
	if err := w.loadLinesTx(append(chain, w.line.id)); err != nil {
		return err
	}
	if turns > 0 && !said.undoes() {
		for _, b := range said.Before.Memories {
			left, ok, err := versionSnapshotTx(w.tx, b.ID, said.Before.After[b.ID])
			if unreadable(err) || err == nil && !ok {
				continue
			} else if err != nil {
				return err
			}
			text := ContentOf(b)
			if _, went := wentFrom(text, ContentOf(left)); !went && left.State == b.State {
				continue // 그대로 둔 것이나 제 글이 밀린 것이다: 되돌려도 다시 서는 글이 없다
			}
			if turns%2 == 0 {
				text = ContentOf(left)
			}
			if text.State != StateCurrent {
				continue // 치워진 채로 돌아간다: 다시 서는 글이 아니다
			}
			if err := w.revealTx(b.ID, text, said.ID); err != nil {
				return err
			}
		}
	}
	if w.l == nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(w.l.Mine)) {
		mine, seen := w.l.Mine[id], w.l.Seen[id]
		if said.ID != "" && !said.undoes() && !slices.Contains(lineMemories(said), id) {
			continue
		}
		if mine.State != StateCurrent || seen.State == StateCurrent && SameText(seen.Content, mine) {
			continue
		}
		if err := w.revealTx(id, mine, said.ID); err != nil {
			return err
		}
		if err := w.ownTx(id, mine, seen); err != nil {
			return err
		}
		if !undoing {
			continue
		}
		marks, err := w.aboutTx([]string{id}, mine)
		if err != nil {
			return err
		}
		for _, m := range marks {
			m.back(w.line.id, w.line.revertOf)
		}
	}
	return nil
}

// ownTx gives the line, a revert, a mark of its own for the text it made stand for its writer, when nothing else here keeps that: someone else had undone the
// same line already, or every line that said the text is undone.
func (w *splitWork) ownTx(id string, text Content, seen Basis) error {
	if w.line.revertOf != "" {
		by, err := w.sayersTx(id, text)
		if err != nil {
			return err
		}
		for _, s := range by {
			if alive, err := w.aliveTx(s.line); err != nil || alive {
				return err
			}
		}
	}
	past, err := w.pastTx(id)
	if err != nil {
		return err
	}
	says, note := sayer{line: w.line.id, at: w.s.nowMs(), conn: w.line.conn, place: len(past.lines) - 1}, splitNote{Base: baseUnknown}
	for _, v := range past.versions {
		if c := ContentOf(v.Memory); SameText(c, text) {
			says.version = v.Version
		} else if SameText(c, seen.Content) && v.At <= w.s.nowMs() {
			note = splitNote{Base: v.Version, BaseOf: id}
		}
	}
	if says.version == 0 {
		return nil
	}
	for k, l := range past.lines { // 먼저 되돌린 쪽과 같은 말이다: 그것을 보고 이어 쓴 것은 이 글도 지나갔다
		if l.undoes() && slices.Contains(w.l.Undone, l.RevertOf) {
			says.place = k
		}
	}
	m, err := w.markTx(id, text, says, note)
	if err == nil {
		w.ask(m)
	}
	return err
}

// revealTx makes the marks of text, of memory id, unless it stands. line is the one undone: the text has the common text of the mark of
// what that line said, when there is one, as the two are of one side.
func (w *splitWork) revealTx(id string, text Content, line string) error {
	heir, err := w.heirTx(id)
	if missing(err) {
		return nil
	} else if err != nil {
		return err
	}
	if heir.State == StateCurrent && SameText(ContentOf(heir), text) {
		marks, err := w.aboutTx([]string{id}, text) // 쓴 쪽만이 아니라 여기서도 다시 섰다
		for _, m := range marks {
			m.back(w.line.id, w.line.revertOf)
		}
		return err
	}
	by, err := w.sayersTx(id, text)
	if err != nil {
		return err
	}
	if err := w.loadTx([]string{id}); err != nil {
		return err
	}
	for _, s := range by {
		note, err := w.baseTx(id, text, s, line)
		if err != nil {
			return err
		}
		m, err := w.markTx(id, text, s, note)
		if err != nil {
			return err
		}
		w.ask(m)
	}
	return nil
}

// partedTx is note, a common text for a mark of text in the history of memory id. When that is text itself, as its writer put the memory
// away, or chose the text once more, the two sides parted where the first line to say it started from.
func (w *splitWork) partedTx(id string, text Content, note splitNote) (splitNote, error) {
	if base, ok, err := w.versionTx(id, note); err != nil || !ok || !SameText(base.Content, text) || cmp.Or(note.BaseOf, id) != id {
		return note, err
	}
	past, err := w.pastTx(id)
	if err != nil {
		return note, err
	}
	by, err := w.sayersTx(id, text)
	if err != nil {
		return note, err
	}
	for _, s := range by {
		if s.place < 0 || s.line == w.line.id {
			continue
		}
		from, err := w.baseNoteTx(past.lines[s.place], id)
		if err != nil {
			return note, err
		}
		note = earlier(id, note, from)
	}
	return note, nil
}

// putAway says whether line left the text of the memory as it was, and only took it from the current values.
func putAway(past *textPast, line string) bool {
	k := past.place(line)
	if k < 0 {
		return false
	}
	was, _, left, ok := past.wrote(past.lines[k])
	return ok && SameText(was, left)
}

// baseTx is the common text of a mark of text, which s said, in the history of memory id: when line, now undone, wrote over text, the two sides part at
// the text of line, or, when nobody else knew that, where it did.
func (w *splitWork) baseTx(id string, text Content, s sayer, line string) (splitNote, error) {
	past, err := w.pastTx(id)
	if err != nil {
		return splitNote{}, err
	}
	if w.broken[id] { // 읽지 못한 표시가 그 공통 글을 알고 있었을 수 있다
		return splitNote{Base: baseUnknown}, nil
	}
	if line != "" {
		note := splitNote{}
		if i := slices.IndexFunc(w.rows, func(m *splitMark) bool { return m.By == line && m.holder() == id }); i >= 0 {
			note = splitNote{Base: w.rows[i].Base, BaseOf: w.rows[i].BaseOf}
		} else if i := past.place(line); i >= 0 {
			note = splitNote{Base: past.lines[i].version, BaseOf: id}
		}
		if base, ok, err := w.versionTx(id, note); err != nil {
			return splitNote{}, err
		} else if ok && (!SameText(base.Content, text) || putAway(past, line)) {
			return note, nil
		}
	}
	if s.place < 0 {
		return splitNote{Base: baseUnknown}, nil
	}
	return w.baseNoteTx(past.lines[s.place], id)
}

// passesTx keeps the ledger line of a late write that changes nothing here when it tells something of a text: that its writer went past one that has
// marks, which must not stay for it, or, of a revert, that it made one stand (ownTx).
func (s *Store) passesTx(tx *sql.Tx, conn string, undoes bool) error {
	l := s.late(tx)
	w := s.newSplitWork(tx, changeLine{conn: conn})
	for id, mine := range l.Mine {
		seen, ok := l.Seen[id]
		same := SameText(seen.Content, mine)
		if !ok || same && (undoes && seen.State == mine.State || !undoes && (seen.State != StateCurrent || mine.State == StateCurrent)) {
			continue
		}
		now, err := getTx(tx, id)
		if missing(err) {
			continue
		} else if err != nil {
			return err
		}
		if now, err = standsTx(tx, now); err != nil && !missing(err) {
			return err
		}
		if undoes {
			if mine.State == StateCurrent {
				return noteBeforeTx(tx, now.ID)
			}
			continue
		}
		if same && mine.State == StateRemoved && now.State == StateRemoved { // 나중에 또 치운 것은 그때가 남아야 한다(bundleTimesTx)
			if times, err := bundleTimesTx(tx, now); err != nil {
				return err
			} else if s.nowMs() > times.StateAt {
				return noteBeforeTx(tx, now.ID)
			}
		}
		marks, err := w.aboutTx(uniq([]string{now.ID, id}), seen.Content)
		if err != nil {
			return err
		}
		for _, m := range marks {
			if knows, err := w.knowsTx(m, seen.At); err != nil {
				return err
			} else if knows && !m.finished() {
				return noteBeforeTx(tx, now.ID)
			}
		}
	}
	return nil
}

// wroteFromTx says whether whoever wrote the text of m, as it is now, is known to have gone on from text: the ledger has it written over text, and no mark tells
// that its writer had not seen that (unaware). A mark too many is better than a text nobody is told of, so what is not known is no.
func (s *Store) wroteFromTx(tx *sql.Tx, m Memory, text Content) (bool, error) {
	w := s.newSplitWork(tx, changeLine{})
	past, err := w.pastTx(m.ID)
	if err != nil {
		return false, err
	}
	i := past.place(past.stoodBy(m.Version))
	if i < 0 {
		return false, nil
	}
	l := past.lines[i]
	was, n, _, ok := past.wrote(l)
	if !ok || !SameText(was, text) {
		return false, nil
	}
	if k := past.place(past.stoodBy(n)); k >= 0 && past.lines[k].Connection != l.Connection && past.lines[k].At > l.madeAt() {
		return false, nil // 쓴 뒤에 서버에 온 글이다. 서 있지 않던 글은 모르고 밀어냈어도 표시가 없어 때로 본다
	}
	marks, err := w.aboutTx([]string{m.ID}, text)
	return err == nil && !slices.ContainsFunc(marks, func(o *splitMark) bool { return unaware(o, l.ID) }), err
}

// goesOnTx gives the common text of the mark of text, in the history of one of holders, for what the writer of tx wrote from it: the
// text lost, so the two sides have no later one. nil when there is no such mark: then text itself is the common one.
func (s *Store) goesOnTx(tx *sql.Tx, holders []string, seen Basis, conn string) (*splitNote, error) {
	w := s.newSplitWork(tx, changeLine{conn: conn})
	marks, err := w.aboutTx(holders, seen.Content)
	if err != nil || len(marks) == 0 {
		return nil, err
	}
	places, err := w.placesTx()
	if err != nil {
		return nil, err
	}
	for _, m := range marks {
		p, ok := places[m]
		if !ok || p.how != "" && !p.covered && !p.twin {
			continue
		}
		if knows, err := w.knowsTx(m, seen.At); err != nil {
			return nil, err
		} else if knows {
			return &splitNote{Base: m.Base, BaseOf: m.BaseOf}, nil
		}
	}
	return nil, nil
}
