package memory

// 이력의 어느 버전이 바깥에서 온 글인지 가린다. 웹의 되살리기(RestoreSeen)와 그 단추를 그리는 화면이 함께 쓴다.

import (
	"database/sql"
	"fmt"
	"slices"
)

// OutsideVersions are the versions of memory id whose text came from outside (Untrusted) while the memory itself is believed: RestoreSeen
// refuses them (ErrUntrusted). None for a memory that is itself from outside. ErrNotFound when the memory is not there.
func (s *Store) OutsideVersions(id string) (map[int]bool, error) { return outsideVersionsTx(s.db, id) }

// OutsideVersionsIn is OutsideVersions for one who has read m, its history (History) and its ledger lines (LedgerAbout) already.
func (s *Store) OutsideVersionsIn(m Memory, history []Version, lines []LedgerChange) (map[int]bool, error) {
	if Untrusted(m.Trust) {
		return nil, nil
	}
	entries := make([]LedgerEntry, len(lines))
	for i, l := range lines {
		entries[i] = l.LedgerEntry
	}
	return outsideOfTx(s.db, m, history, memoryLines(m, entries))
}

// outsideVersionsTx is OutsideVersions. It reads the history and the ledger lines of the memory once, whatever the number of versions.
func outsideVersionsTx(q querier, id string) (map[int]bool, error) {
	m, err := getTx(q, id)
	if err != nil || Untrusted(m.Trust) {
		return nil, err
	}
	vs, err := historyTx(q, id)
	if err != nil {
		return nil, err
	}
	lines, err := linesAboutTx(q, id)
	if err != nil {
		return nil, err
	}
	return outsideOfTx(q, m, vs, memoryLines(m, lines))
}

// outsideOfTx is OutsideVersions of m, which is believed, from its versions vs, oldest first, and its ledger lines (linesOfTx).
//
// 잇닿은 같은 글은 한 덩이로 본다(textSince). 덩이의 등급은 앞의 것이 있으면 그것으로 정한다.
//
//  1. 그 글을 쓰거나 다시 말한 줄이 붙인 출처(sourcesOfTextTx와 같다). 되돌리기로 떼어 낸 출처도 센다: 저장을 되돌려도 그 글을 쓴 쪽은
//     그대로다. 출처 없이 쓴 글을 바깥에서 다시 말한 것은 그 글을 낮추지 않는다.
//  2. 갈라진 글의 밀린 글이면 두 글 고르기가 읽는 등급(lostTextTx). 그쪽처럼 누가 썼는지 모르는 글도 바깥 글로 본다.
//  3. 앞서 같은 글이 있었으면 그때의 등급. 바깥 글을 되살리거나 되돌려 다시 선 글이 AI의 글로 읽히지 않게 한다.
//  4. 글을 쓸 때 붙어 있던 출처(trustByThenTx와 같다). 하나도 없으면 AI의 글이다: 출처 없이 쓴 보통의 글을 막지 않는다.
func outsideOfTx(q querier, m Memory, vs []Version, lines []memoryLine) (map[int]bool, error) {
	past, err := pastSourcesTx(q, m.ID, lines)
	if err != nil {
		return nil, err
	}
	lost, err := unbelievedLostTx(&readTexts{q, map[string][]Version{m.ID: vs}, map[string][]memoryLine{m.ID: lines}}, m.ID)
	if err != nil {
		return nil, err
	}
	type said struct{ title, body string }
	out, before := map[int]bool{}, map[said]bool{} // before는 글마다 가장 가까운 앞 덩이의 답이다
	judge := func(run []Version, key said) {
		first, last := run[0], run[len(run)-1]
		own, wrote := past.trustOf(first.Version, last.Version)
		if last.Action == actionSplitLost { // 쓰이지 않은 글의 출처는 그 버전이 지닌다
			own, wrote = "", true
			for _, src := range last.Memory.Sources {
				own = higherTrust(own, SourceTrust(src))
			}
		}
		outside, seen := before[key]
		switch {
		case own != "" && (wrote || !Untrusted(own)):
			outside = Untrusted(own)
		case slices.ContainsFunc(run, func(v Version) bool { return lost[v.Version] }):
			outside = true
		case !seen:
			outside = Untrusted(past.trustBy(first))
		}
		before[key] = outside
		for _, v := range run {
			if outside {
				out[v.Version] = true
			}
		}
	}
	var run []Version
	var text said
	for _, v := range vs {
		key := said{BodyKey(v.Memory.Title), BodyKey(v.Memory.Body)}
		if v.Action == actionSplitLost { // 서 있던 글의 덩이를 끊지 않는다(textSince)
			judge([]Version{v}, key)
			continue
		}
		if len(run) > 0 && key != text {
			judge(run, text)
			run = nil
		}
		run, text = append(run, v), key
	}
	if len(run) > 0 {
		judge(run, text)
	}
	return out, nil
}

// readTexts is a querier that reads the history and the ledger lines of a memory once (historyTx, linesOfTx): to read the text of a mark
// takes the whole of both, and a memory keeps the marks closed long ago. What it gives is shared: a reader does not change it.
type readTexts struct {
	querier
	vs    map[string][]Version
	lines map[string][]memoryLine
}

func (r *readTexts) history(id string) ([]Version, error) {
	if vs, ok := r.vs[id]; ok {
		return vs, nil
	}
	vs, err := historyTx(r.querier, id)
	if err == nil {
		r.vs[id] = vs
	}
	return vs, err
}

func (r *readTexts) linesOf(id string) ([]memoryLine, error) {
	if lines, ok := r.lines[id]; ok {
		return lines, nil
	}
	lines, err := linesOfTx(r.querier, id)
	if err == nil {
		r.lines[id] = lines
	}
	return lines, err
}

// unbelievedLostTx are the versions of memory id that are the losing text of a mark, open or closed, which ChooseSplit would not take.
func unbelievedLostTx(q querier, id string) (map[int]bool, error) {
	// 읽지 못하는 표시는 고를 수도 없다: 그 버전은 나머지 기록으로 가린다.
	marks, _, err := readableSplitsTx(q, `kind=? AND (memory_id=? OR other_id=?)`, FlagSplit, id, id)
	if err != nil {
		return nil, err
	}
	out, asked := map[int]bool{}, map[int]bool{}
	for _, m := range marks {
		if m.holder() != id || asked[m.Lost] {
			continue
		}
		asked[m.Lost] = true
		text, err := lostTextTx(q, m)
		if err != nil {
			return nil, err
		}
		out[m.Lost] = !believedText(text)
	}
	return out, nil
}

// pastSources are the sources a memory has or had.
type pastSources struct {
	all      map[string]pastSource
	attached map[int][]attachedSource // 버전마다, 그 버전을 남긴 줄이 붙인 출처
}

// attachedSource is a source a line attached. wrote says that the line wrote the version, and did not only say its text again.
type attachedSource struct {
	id    string
	wrote bool
}

type pastSource struct {
	trust string
	at    int64
	moves []sourceMove // 오래된 차례
}

// sourceMove says that a source was taken off, or put back, by the time version stood. wrote says that the line that did it wrote the version
// itself, so that its text was written with the move done.
type sourceMove struct {
	version   int
	on, wrote bool
}

func pastSourcesTx(q querier, id string, lines []memoryLine) (*pastSources, error) {
	p := &pastSources{all: map[string]pastSource{}, attached: map[int][]attachedSource{}}
	copies := map[string]bool{}
	for _, l := range slices.Backward(lines) { // linesOfTx는 새것부터다
		move := sourceMove{version: l.version, wrote: wroteText(l.LedgerEntry, id, l.version)}
		for _, g := range l.Before.SourcesGone {
			if g.MemoryID != id {
				continue
			}
			src := p.all[g.ID]
			src.trust, src.at = SourceTrust(Source{Kind: g.Kind, Trust: g.Trust}), g.At
			src.moves = append(src.moves, move)
			p.all[g.ID] = src
			if g.Lowered != "" {
				copies[g.Lowered] = true
			}
		}
		move.on = true
		for _, sid := range l.Before.SourceIDs {
			src := p.all[sid]
			src.moves = append(src.moves, move)
			p.all[sid] = src
			p.attached[l.version] = append(p.attached[l.version], attachedSource{sid, move.wrote})
		}
	}
	// 등급을 낮춘 사본은 글을 쓰며 붙인 출처가 아니다: 옛 글이 되살아날 때 선 것일 수 있다(lowerWordsTx).
	for v, srcs := range p.attached {
		p.attached[v] = slices.DeleteFunc(srcs, func(src attachedSource) bool { return copies[src.id] })
	}
	rows, err := q.Query(`SELECT id, kind, trust, at FROM sources WHERE memory_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid string
		var src Source
		if err := rows.Scan(&sid, &src.Kind, &src.Trust, &src.At); err != nil {
			return nil, err
		}
		one := p.all[sid]
		one.trust, one.at = SourceTrust(src), src.At
		p.all[sid] = one
	}
	return p, rows.Err()
}

// trustOf is the highest trust of the sources attached by the lines that left the versions from first to last, "" when none was. wrote
// says that the line that wrote first attached one.
func (p *pastSources) trustOf(first, last int) (trust string, wrote bool) {
	for v := first; v <= last; v++ {
		for _, a := range p.attached[v] {
			src := p.all[a.id]
			trust = higherTrust(trust, src.trust) // 다른 기억에 붙은 출처의 등급은 비어 있다
			wrote = wrote || v == first && a.wrote && src.trust != ""
		}
	}
	return trust, wrote
}

// trustBy is the highest trust of the sources the memory had when v, the first version of its text, was written. "" when it had none.
func (p *pastSources) trustBy(v Version) (trust string) {
	for _, src := range p.all {
		if src.trust != "" && src.at <= v.At && src.onAt(v.Version) {
			trust = higherTrust(trust, src.trust)
		}
	}
	return trust
}

// onAt says whether the source was not taken off when version v was written. One with no move before v is told by its time alone.
func (src pastSource) onAt(v int) bool {
	on := true
	for _, m := range src.moves {
		if m.version < v || m.version == v && m.wrote {
			on = m.on
		}
	}
	return on
}

// refuseOutside is ErrUntrusted for a version that OutsideVersions names.
func refuseOutside(tx *sql.Tx, id string, version int) error {
	outside, err := outsideVersionsTx(tx, id)
	if err != nil {
		return err
	}
	if outside[version] {
		return fmt.Errorf("%w: %s", ErrUntrusted, id)
	}
	return nil
}
