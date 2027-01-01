package memory

import (
	"cmp"
	"database/sql"
	"errors"
	"maps"
	"slices"
)

// 표시에 적는 사실(split_settle.go)을 모으는 규칙이다.
//
//   - 쓰기가 말한 글은 그 줄의 것이고, 같은 글을 여러 줄이 말했으면 표시도 줄마다 하나다. 현재값이 되지 못했거나, 쓴 쪽이 본 적 없는 같은
//     글이 이미 서 있으면 제 표시를 둔다. 뒤의 것은 잠들어 있다가, 먼저 있던 것을 거두면 열린다.
//   - 쓰기는 제가 본 글을 지나간다: 이어 고치거나, 그 기억을 치우거나, 다른 기억으로 대신한다. 그 글의 표시마다 그 줄을 더한다. 지나간 줄의 글을
//     다시 지나가면 앞의 글도 지나간 것이다.
//   - 본 적 없는 글은 지나가지 못한다. 여기 서 있던 것을 밀어냈으면 그 글을 말한 줄의 표시를 둔다.
//   - 되돌리기는 글을 말하지 않는다. 드러난 글의 표시가 없으면 이력에서 만들고, 그 글을 지나갔던 줄을 거쳐 간 것은 세지 않게 한다
//     (splitBack). 그 글을 말한 줄이 모두 되돌려져 있거나 남이 같은 줄을 먼저 되돌렸으면, 세운 글은 되돌리기의 것이다(ownTx).
//   - 되돌리기가 거둔 것은 되돌린 줄의 글뿐이다. 그 줄과 함께 물러나는 다른 글은 지나간 것이다. 되돌리기의 되돌리기는 앞의 줄을 다시 세울 뿐
//     아무 글도 지나가지 않는다.
//   - 바뀐 것이 없어 원장에 남지 않을 쓰기도 위의 사실을 말하면 줄을 남긴다(passesTx).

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
	if w.l == nil || m.By == sayerUnknown {
		return true, nil
	}
	if w.line.conn == "" { // 어느 연결인지 모르면 글로만 안다. 그 글이 말해지기 전에 쓴 것은 그것을 본 것이 아니다
		at, err := w.saidAtTx(m)
		return at <= w.s.nowMs(), err
	}
	e, err := ledgerLineTx(w.tx, m.By)
	if errors.Is(err, ErrInvalid) || err == nil && e.Connection == w.line.conn {
		return true, nil
	} else if err != nil {
		return false, err
	}
	at, err := w.saidAtTx(m)
	return at <= seenAt, err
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
	if err := w.wentPastTx(m, text, s, about); err != nil {
		return nil, err
	}
	w.rows = append(w.rows, m)
	return m, nil
}

// wentPastTx fills m.Ends of a new mark from the ledger and the marks: the lines since s that went on from text, or put its memory away. One that did not
// know it left a mark of it then (about).
func (w *splitWork) wentPastTx(m *splitMark, text Content, s sayer, about []*splitMark) error {
	past, err := w.pastTx(m.holder())
	if err != nil {
		return err
	}
	from := []struct {
		text Content
		by   splitEnd // 그 글을 쓴 줄. 첫 글은 빈 값이다
	}{{text: text}}
	for _, l := range past.lines[s.place+1:] {
		i := slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == m.holder() })
		k := slices.IndexFunc(past.versions, func(v Version) bool { return v.Version == l.version })
		if i < 0 || k < 0 || l.ID == w.line.id {
			continue
		}
		was, left := ContentOf(l.Before.Memories[i]), ContentOf(past.versions[k].Memory)
		if l.undoes() && left.State == StateCurrent && SameText(left, text) && (!SameText(was, text) || was.State != StateCurrent) {
			m.back(l.ID, l.RevertOf)
		}
		saw := was
		if unaware, err := w.unawareTx(m.holder(), was, l.LedgerEntry); err != nil {
			return err
		} else if unaware || was.State != StateCurrent && slices.ContainsFunc(w.rows, func(o *splitMark) bool { return o.By == l.ID && o.holder() == m.holder() }) {
			base, ok, err := w.baseOfTx(l, m.holder())
			if err != nil {
				return err
			} else if !ok {
				continue
			}
			saw = base
		}
		at := slices.IndexFunc(from, func(f struct {
			text Content
			by   splitEnd
		}) bool {
			return SameText(f.text, saw)
		})
		if at < 0 {
			continue
		} else if l.undoes() {
			if _, _, undoing, err := w.undoneTx(l.RevertOf); err != nil {
				return err
			} else if !undoing || past.stoodBy(l.Before.Memories[i].Version) == l.RevertOf && !(s.conn == l.Connection && s.place > past.place(l.RevertOf)) {
				continue
			}
		}
		end := splitEnd{By: l.ID, How: splitContinued}
		if SameText(was, left) {
			if was.State != StateCurrent || left.State == StateCurrent {
				continue
			}
			end.How = left.State
		}
		if at > 0 {
			end = from[at].by.after(l.ID)
		}
		if !SameText(was, left) && SameText(left, text) {
			continue // 다시 이 글로 왔다
		}
		m.end(end)
		from = append(from, struct {
			text Content
			by   splitEnd
		}{left, end})
	}
	for _, o := range w.rows { // 제 글이 밀린 쓰기가 이어 쓴 글이다
		if o.holder() != m.holder() || o.By == "" || o.By == sayerUnknown {
			continue
		}
		if base, ok, err := w.versionTx(m.holder(), o.splitNote); err != nil {
			return err
		} else if !ok || !SameText(base.Content, text) {
			continue
		} else if said, err := w.textTx(o); err != nil {
			return err
		} else if at, err := w.saidAtTx(o); err != nil {
			return err
		} else if said == nil || SameText(*said, text) || s.at > at {
			continue
		} else if by, err := ledgerLineTx(w.tx, o.By); errors.Is(err, ErrInvalid) || by.undoes() {
			continue
		} else if err != nil {
			return err
		} else if s.at <= base.At || by.Connection == s.conn && s.conn != "" {
			m.end(splitEnd{By: o.By, How: splitContinued})
		}
	}
	return nil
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

// tookBackTx has the marks of text, which line stood made stand in memory id and the line takes back, know of it when its own writer said the text
// again after stood. Who else said it did not take it back.
func (w *splitWork) tookBackTx(id string, text Content, stood string) error {
	past, err := w.pastTx(id)
	if err != nil {
		return err
	}
	marks, err := w.aboutTx([]string{id}, text)
	if err != nil {
		return err
	}
	for _, m := range marks {
		if k := past.place(m.By); k > past.place(stood) && past.lines[k].Connection == w.line.conn {
			m.end(splitEnd{By: w.line.id, How: splitContinued})
		}
	}
	return nil
}

// unawareTx says whether line l put out text, of memory holder, without knowing it: it left a mark of it then.
func (w *splitWork) unawareTx(holder string, text Content, l LedgerEntry) (bool, error) {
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
	heir, err := getTx(w.tx, holder)
	if err == nil {
		heir, err = heirTx(w.tx, heir)
	}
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
	i := slices.IndexFunc(past.lines, func(l memoryLine) bool { return l.ID == w.line.id })
	if i < 0 {
		return false, nil
	}
	left := slices.IndexFunc(past.versions, func(v Version) bool { return v.Version == past.lines[i].version })
	from, ok, err := w.baseOfTx(past.lines[i], id)
	return ok && SameText(from, text) && (slices.ContainsFunc(w.rows, func(m *splitMark) bool { return m.By == w.line.id && m.holder() == id }) ||
		left >= 0 && !SameText(ContentOf(past.versions[left].Memory), text)), err
}

// wentTx has the marks of text, in the history of one of holders, know that the line went past it. created says that the text has
// marks made for it when it has none: nothing else here tells of it, as it did not stand when the line came.
func (w *splitWork) wentTx(holders []string, text, left Content, how string, seenAt int64, create bool, undone []string) ([]*splitMark, error) {
	if create {
		for _, id := range holders {
			by, err := w.sayersTx(id, text)
			if err != nil {
				return nil, err
			}
			for _, s := range by {
				if s.again || s.line == w.line.id || slices.Contains(undone, s.line) {
					continue
				}
				if tells, err := w.tellsTx(id, text); err != nil {
					return nil, err
				} else if tells {
					continue
				}
				if note, err := w.baseTx(id, text, s, ""); err != nil {
					return nil, err
				} else if _, err := w.markTx(id, text, s, note); err != nil {
					return nil, err
				}
			}
		}
	}
	marks, err := w.aboutTx(holders, text)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, m := range marks {
		if slices.Contains(undone, m.By) {
			continue // 되돌린 줄의 글은 그 줄과 함께 산다
		}
		if knows, err := w.knowsTx(m, seenAt); err != nil {
			return nil, err
		} else if knows {
			known[m.By] = true
			m.end(splitEnd{By: w.line.id, How: how})
		}
	}
	if !slices.ContainsFunc(w.rows, func(m *splitMark) bool { return len(m.Ends) > 0 }) {
		return marks, nil
	}
	for _, id := range holders {
		by, err := w.sayersTx(id, text)
		if err != nil {
			return nil, err
		}
		for _, s := range by {
			known[s.line] = known[s.line] || !slices.Contains(undone, s.line) && !slices.ContainsFunc(marks, func(m *splitMark) bool { return m.By == s.line })
		}
	}
	for _, m := range w.rows {
		if said, err := w.textTx(m); err != nil {
			return nil, err
		} else if said == nil || SameText(*said, left) && !SameText(left, text) {
			continue // 앞의 글로 돌아왔다
		}
		if i := slices.IndexFunc(m.Ends, func(e splitEnd) bool { return e.How != splitBack && known[e.By] && e.By != w.line.id }); i >= 0 {
			m.end(m.Ends[i].after(w.line.id))
		}
	}
	return marks, nil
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
	if !t.asked && !t.away {
		by, err := w.sayersTx(t.holder, t.text)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(by, func(s sayer) bool { return s.line == w.line.id && !s.again }) {
			k := slices.IndexFunc(past.lines, func(l memoryLine) bool { return l.ID == w.line.id })
			from, err := w.baseNoteTx(past.lines[k], t.holder)
			if err != nil {
				return nil, err
			}
			was, had, err := w.versionTx(t.holder, t.note)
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

// passedTx keeps the texts the line went past: for one written beside what its writer did not see those the writer says, else those
// that stood here. A memory it put away takes the marks beside it that the writer was shown along.
func (w *splitWork) passedTx(judged bool, undone ...string) error {
	before := map[string]Memory{}
	for _, b := range w.line.before {
		before[b.ID] = b
	}
	var away []string
	if judged {
		for _, id := range slices.Sorted(maps.Keys(w.l.Mine)) {
			seen, ok := w.l.Seen[id]
			mine := w.l.Mine[id]
			if !ok {
				continue
			}
			how := splitContinued
			if SameText(seen.Content, mine) {
				if seen.State != StateCurrent || mine.State == StateCurrent {
					continue
				}
				how = mine.State
			}
			if seen.State == StateCurrent && mine.State != StateCurrent {
				away = append(away, id)
			}
			now, err := getTx(w.tx, id)
			if missing(err) {
				continue
			} else if err != nil {
				return err
			}
			if now, err = standsTx(w.tx, now); err != nil && !missing(err) {
				return err
			}
			if undone != nil {
				past, err := w.pastTx(id)
				if err != nil {
					return err
				}
				stood := "" // 아직 보내지 않은 제 글의 때는 모른다
				for _, v := range slices.Backward(past.versions) {
					if v.At <= seen.At && v.Action != actionSplitLost && SameText(ContentOf(v.Memory), seen.Content) {
						stood = past.stoodBy(v.Version)
						break
					}
				}
				if stood == "" {
					continue
				} else if slices.Contains(undone, stood) {
					if err := w.tookBackTx(id, seen.Content, stood); err != nil {
						return err
					}
					continue
				}
			}
			holders := uniq([]string{now.ID, id})
			b, stood := before[now.ID]
			stood = stood && SameText(ContentOf(b), seen.Content) && (!SameText(ContentOf(now), seen.Content) || b.State == StateCurrent && now.State != StateCurrent)
			if _, err := w.wentTx(holders, seen.Content, mine, how, seen.At, !stood, undone); err != nil {
				return err
			}
		}
	} else {
		for _, b := range w.line.before {
			now, err := getTx(w.tx, b.ID)
			if missing(err) {
				continue
			} else if err != nil {
				return err
			}
			var at int64
			if w.l != nil {
				seen, ok := w.l.Seen[b.ID]
				if !ok || !SameText(seen.Content, ContentOf(b)) {
					continue // 딸린 일이 밀어낸 기억이다: 쓴 쪽은 그 글을 모른다
				}
				at = seen.At
			}
			left := b.State == StateCurrent && now.State != StateCurrent
			if left {
				away = append(away, b.ID)
			}
			how := splitContinued
			if SameText(ContentOf(b), ContentOf(now)) {
				if !left {
					continue
				}
				how = now.State
			}
			if !slices.ContainsFunc(w.rows, func(m *splitMark) bool { return m.By != "" }) {
				continue // 적을 표시가 없으면 원장을 훑지 않는다
			}
			if undone != nil {
				if past, err := w.pastTx(b.ID); err != nil {
					return err
				} else if stood := past.stoodBy(b.Version); slices.Contains(undone, stood) {
					if err := w.tookBackTx(b.ID, ContentOf(b), stood); err != nil {
						return err
					}
					continue
				}
			}
			if _, err := w.wentTx([]string{b.ID}, ContentOf(b), ContentOf(now), how, at, false, undone); err != nil {
				return err
			}
		}
	}
	if len(away) == 0 || len(w.rows) == 0 || undone != nil {
		return nil
	}
	return w.putAwayTx(away)
}

// putAwayTx has the marks that stood beside memories ids, which the line put away, and that its writer was shown, know of it.
func (w *splitWork) putAwayTx(ids []string) error {
	beside := map[*splitMark]bool{}
	for _, m := range w.rows {
		if text, err := w.textTx(m); err != nil {
			return err
		} else if text != nil && !m.finished() && slices.Contains(ids, m.MemoryID) && (m.ResolvedAt == 0 || m.Resolution == splitSame) {
			beside[m] = true
		}
	}
	for m := range beside {
		knows := w.l == nil
		for o := range beside {
			knows = knows || slices.Contains(w.l.Splits, o.ID) && o.MemoryID == m.MemoryID && SameText(*w.texts[o.ID], *w.texts[m.ID])
		}
		if !knows {
			continue
		}
		now, err := getTx(w.tx, m.MemoryID)
		if err != nil {
			return err
		}
		if now.State != StateCurrent {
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
		i := slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == m.holder() })
		k := slices.IndexFunc(past.versions, func(v Version) bool { return v.Version == l.version })
		if i < 0 || k < 0 || l.ID == w.line.id || l.undoes() || l.Before.Memories[i].State != StateCurrent || past.versions[k].Memory.State == StateCurrent {
			continue
		}
		if w.l == nil || w.line.conn == "" || l.Connection == w.line.conn || past.versions[k].At <= w.l.Seen[m.holder()].At {
			m.end(splitEnd{By: l.ID, How: past.versions[k].Memory.State})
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
	if undoing { // 되돌리기를 되돌린 것은 앞의 줄을 다시 세울 뿐이고, 그 줄이 모르던 글을 본 것이 아니다
		if err := w.passedTx(w.l != nil, chain...); err != nil {
			return err
		}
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
			if turns%2 == 0 {
				text = ContentOf(left)
			}
			if err := w.revealTx(b.ID, text, said.ID); err != nil {
				return err
			}
		}
		for _, id := range said.Before.Created {
			if left, ok, err := versionSnapshotTx(w.tx, id, max(1, said.Before.After[id])); err != nil && !unreadable(err) {
				return err
			} else if err == nil && ok && turns%2 == 0 {
				if err := w.revealTx(id, ContentOf(left), said.ID); err != nil {
					return err
				}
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
	heir, err := getTx(w.tx, id)
	if err == nil {
		heir, err = heirTx(w.tx, heir)
	}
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

// partedTx is note, a common text for a mark of text in the history of memory id. When that is text itself, as it was only put away, or chosen once
// more, and a line since went on from an earlier one, the two sides parted there. They did not part later than where
// someone else first went to the text.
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
	since := false
	for _, l := range past.lines {
		if since && l.ID != w.line.id && !l.undoes() {
			from, err := w.baseNoteTx(l, id)
			if err != nil {
				return note, err
			}
			note = earlier(id, note, from)
		}
		since = since || l.version >= note.Base
	}
	return note, nil
}

// putAway says whether line left the text of the memory as it was, and only took it from the current values.
func putAway(past *textPast, line string) bool {
	for _, l := range past.lines {
		i := slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == past.id })
		k := slices.IndexFunc(past.versions, func(v Version) bool { return v.Version == l.version })
		if l.ID == line && i >= 0 && k >= 0 {
			return SameText(ContentOf(l.Before.Memories[i]), ContentOf(past.versions[k].Memory))
		}
	}
	return false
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
		} else if i := slices.IndexFunc(past.lines, func(l memoryLine) bool { return l.ID == line }); i >= 0 {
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

// wroteFromTx says whether whoever wrote the text of m, as it is now, went on from text.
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
	if err := w.loadTx([]string{m.ID}); err != nil {
		return false, err
	}
	from, ok, err := w.baseOfTx(past.lines[i], m.ID)
	return ok && SameText(from, text), err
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
