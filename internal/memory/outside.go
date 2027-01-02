package memory

// 이력의 어느 버전이 바깥에서 온 글인지 가린다. 웹의 되살리기(RestoreSeen)와 그 단추를 그리는 화면이 함께 쓴다.

import (
	"cmp"
	"database/sql"
	"fmt"
	"math"
	"slices"
)

// OutsideVersions are the versions of memory id whose text came from outside (Untrusted), or may have, while the memory itself is believed:
// RestoreSeen refuses them (ErrUntrusted). None for a memory that is itself from outside. ErrNotFound when the memory is not there.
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
// 잇닿은 같은 글은 한 덩이로 본다(textSince). 덩이의 등급은 앞의 것이 있으면 그것으로 정한다. 모르면 막는 쪽으로 기운다. 바깥 출처가 한 번도
// 없던 기억에서는 2만 막는다.
//
//  1. 그 글을 쓰거나 다시 저장한 줄이 붙인 출처(pastSources.trustOf). 기억을 물리거나 태그를 바꾸며 붙은 사용자의 말은 세지 않는다.
//     되돌리기로 떼어 낸 출처는 센다: 저장을 되돌려도 그 글을 쓴 쪽은 그대로다. 출처 없이 쓴 글을 바깥에서 다시 말한 것은 그 글을 낮추지
//     않는다.
//  2. 갈라진 글의 밀린 글이면 두 글 고르기가 읽는 등급(lostVersionsTx). 누가 썼는지 모르는 글만 다르다: 두 글 고르기는 늘 막고, 여기서는 바깥
//     출처가 있던 기억일 때만 막는다. 고르기는 지금 글을 그대로 두면 되지만, 되돌리기와 되살리기까지 막으면 원장이 생기기 전에 썼거나 출처 없이
//     들여온 보통의 글이 늦은 쓰기에 밀린 뒤 돌아올 길이 없다.
//  3. 앞서 같은 글이 있었으면 그때의 등급. 바깥 글을 되살리거나 되돌려 다시 선 글이 AI의 글로 읽히지 않게 한다.
//  4. 출처 없이 쓴 글은 그때 서 있던 글을 보고 쓴 것이다. 그 글이 바깥 글이거나 그때의 기억이 바깥 글뿐이면 바깥 글이다. 쓰이지 않은 글은
//     표시가 말하는 공통 글을 따르고, 그것도 모르면 바깥 출처가 있던 기억이면 그렇다. 앞의 글이 없으면 AI의 글이다.
func outsideOfTx(q querier, m Memory, vs []Version, lines []memoryLine) (map[int]bool, error) {
	texts := readOnce(q)
	texts.vs[m.ID], texts.lines[m.ID] = vs, lines
	return texts.outsideIn(m.ID, vs, true)
}

// outsideIn is outsideOfTx of memory id, whose versions are vs. far says to ask the other memories that the common texts of its marks are in, too:
// each answers without asking further, so that two memories never ask each other in turn.
func (r *readTexts) outsideIn(id string, vs []Version, far bool) (map[int]bool, error) {
	past, err := r.sourcesOf(id)
	if err != nil {
		return nil, err
	}
	lost, err := lostVersionsTx(r, id, far)
	if err != nil {
		return nil, err
	}
	type said struct{ title, body string }
	out, before := map[int]bool{}, map[said]bool{} // before는 글마다 가장 가까운 앞 덩이의 답이다
	standing, since := false, int64(math.MinInt64) // 앞 덩이의 답과, 그 마지막 버전의 때
	judge := func(run []Version, key said) {
		first, aside := run[0], run[0].Action == actionSplitLost
		var own string
		var wrote bool
		if aside { // 쓰이지 않은 글의 출처는 그 버전이 지닌다
			wrote = true
			for _, src := range first.Memory.Sources {
				own = higherTrust(own, SourceTrust(src))
			}
		} else {
			own, wrote = past.trustOf(run, since)
		}
		behind := slices.ContainsFunc(run, func(v Version) bool { return lost[v.Version].refused })
		outside, seen := before[key]
		switch {
		case own != "" && (wrote || !Untrusted(own)):
			outside = Untrusted(own)
		case behind:
			outside = true
		case !seen && aside && lost[first.Version].based: // 무엇을 보고 썼는지 안다. 딴 기억의 바깥 글이었으면 behind다
			outside = out[lost[first.Version].base]
		case !seen:
			outside = standing || aside && (past.outside || len(out) > 0) || past.outside && Untrusted(past.trustBy(first))
		}
		before[key] = outside
		if !aside {
			since = run[len(run)-1].At
		}
		if !aside && !behind { // 밀린 글 뒤에 선 글은 그것을 보지 못하고 쓴 것이다
			standing = outside
		}
		for _, v := range run {
			if outside {
				out[v.Version] = true
			}
		}
	}
	// 쓰이지 않은 글은 서 있던 글의 덩이를 끊지 않고(textSince), 그 덩이를 보고 쓴 것일 수 있어 그 뒤에 가린다.
	var run, asides []Version
	textOf := func(v Version) said { return said{BodyKey(v.Memory.Title), BodyKey(v.Memory.Body)} }
	settle := func() {
		if len(run) > 0 {
			judge(run, textOf(run[0]))
		}
		for _, v := range asides {
			judge([]Version{v}, textOf(v))
		}
		run, asides = nil, nil
	}
	for _, v := range vs {
		if v.Action == actionSplitLost {
			asides = append(asides, v)
			continue
		}
		if len(run) > 0 && textOf(v) != textOf(run[0]) {
			settle()
		}
		run = append(run, v)
	}
	settle()
	return out, nil
}

// readTexts is a querier that reads the history and the ledger lines of a memory once (historyTx, linesOfTx): to read the text of a mark
// takes the whole of both, and a memory keeps the marks closed long ago. What it gives is shared: a reader does not change it.
type readTexts struct {
	querier
	vs      map[string][]Version
	lines   map[string][]memoryLine
	past    map[string]*pastSources
	outside map[outsideKey]map[int]bool
}

// outsideKey is what outsideIn was asked.
type outsideKey struct {
	id  string
	far bool
}

// readOnce is q as a readTexts that has read nothing yet.
func readOnce(q querier) *readTexts {
	return &readTexts{q, map[string][]Version{}, map[string][]memoryLine{}, map[string]*pastSources{}, map[outsideKey]map[int]bool{}}
}

// sourcesOf is pastSourcesTx of memory id.
func (r *readTexts) sourcesOf(id string) (*pastSources, error) {
	if p, ok := r.past[id]; ok {
		return p, nil
	}
	vs, err := r.history(id)
	if err != nil {
		return nil, err
	}
	lines, err := r.linesOf(id)
	if err != nil {
		return nil, err
	}
	p, err := pastSourcesTx(r.querier, id, vs, lines)
	if err == nil {
		r.past[id] = p
	}
	return p, err
}

// outsideOf is outsideIn of memory id, whatever its trust.
func (r *readTexts) outsideOf(id string, far bool) (map[int]bool, error) {
	key := outsideKey{id, far}
	if out, ok := r.outside[key]; ok {
		return out, nil
	}
	vs, err := r.history(id)
	if err != nil {
		return nil, err
	}
	out, err := r.outsideIn(id, vs, far)
	if err == nil {
		r.outside[key] = out
	}
	return out, err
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

// lostVersion is a version that is the losing text of a mark, open or closed.
type lostVersion struct {
	refused bool // 바깥 글이다
	// based says that the text it went on from without a source of its own is known, and base is its version, 0 for one of another memory.
	based bool
	base  int
}

// lostVersionsTx are the versions of memory id that are the losing text of a mark. far is that of outsideIn.
func lostVersionsTx(q *readTexts, id string, far bool) (map[int]lostVersion, error) {
	// 읽지 못하는 표시는 고를 수도 없다: 그 버전은 나머지 기록으로 가린다.
	marks, _, err := readableSplitsTx(q, `kind=? AND (memory_id=? OR other_id=?)`, FlagSplit, id, id)
	if err != nil {
		return nil, err
	}
	out := map[int]lostVersion{}
	for _, m := range marks {
		if _, asked := out[m.Lost]; asked || m.holder() != id {
			continue
		}
		text, based, err := sinceTakenOffTx(q, m)
		if err != nil {
			return nil, err
		}
		one := lostVersion{refused: Untrusted(text.Trust), based: based && (far || m.BaseOf == id)}
		switch {
		case text.Trust == "": // 누가 썼는지 모른다
			for _, of := range uniq([]string{id, cmp.Or(m.BaseOf, id)}) {
				past, err := q.sourcesOf(of)
				if err != nil {
					return nil, err
				}
				one.refused = one.refused || past.outside
			}
		case one.based && m.BaseOf == id:
			one.base = m.Base
		case one.based:
			outside, err := q.outsideOf(m.BaseOf, false)
			if err != nil {
				return nil, err
			}
			one.refused = one.refused || outside[m.Base]
		}
		out[m.Lost] = one
	}
	return out, nil
}

// pastSources are the sources a memory has or had.
type pastSources struct {
	id  string
	vs  []Version
	all map[string]pastSource
	// attached is, for each version, the lines that left it and attached sources.
	attached map[int][]memoryLine
	// lowered are the copies of a lowered grade: 글을 쓰며 붙인 출처가 아니다. 옛 글이 되살아날 때 선 것일 수 있다(lowerWordsTx).
	lowered map[string]bool
	// written are the versions some line wrote.
	written map[int]bool
	// unlined are the sources no line says it attached: those of an import, of a split, and of before the ledger kept them.
	unlined []string
	// copied says that the memory was brought in with its sources (ImportWith, splitTx).
	copied bool
	// outside says that the memory had a source from outside at some time.
	outside bool
}

type pastSource struct {
	trust string // 다른 기억에 붙은 출처는 비어 있다
	at    int64
	moves []sourceMove // 오래된 차례
}

// sourceMove says that a source was taken off, or put back, by the time version stood.
type sourceMove struct {
	version int
	on      bool
}

func pastSourcesTx(q querier, id string, vs []Version, lines []memoryLine) (*pastSources, error) {
	p := &pastSources{id: id, vs: vs, all: map[string]pastSource{}, attached: map[int][]memoryLine{}, lowered: map[string]bool{}, written: map[int]bool{},
		copied: len(vs) > 0 && (vs[0].Action == VersionImport || vs[0].Action == ProposalSplit)}
	lined := map[string]bool{}                 // 줄이 붙였다고 적은 것과 낮춘 사본
	for _, l := range slices.Backward(lines) { // linesOfTx는 새것부터다
		for v := l.version; v > 0 && wroteText(l.LedgerEntry, id, v); v-- {
			p.written[v] = true
		}
		for _, g := range l.Before.SourcesGone {
			if g.MemoryID != id {
				continue
			}
			src := p.all[g.ID]
			src.trust, src.at = SourceTrust(Source{Kind: g.Kind, Trust: g.Trust}), g.At
			src.moves = append(src.moves, sourceMove{l.version, false})
			p.all[g.ID] = src
			if g.Lowered != "" {
				p.lowered[g.Lowered], lined[g.Lowered] = true, true
			}
		}
		for _, sid := range l.Before.SourceIDs {
			src := p.all[sid]
			src.moves = append(src.moves, sourceMove{l.version, true})
			p.all[sid] = src
		}
		// 되돌리기가 도로 붙인 출처는 처음 붙인 줄의 글이 말한 것이지, 그때 서 있는 글이 말한 것이 아니다.
		if l.ProposalKind != ChangeRevert && len(l.Before.SourceIDs) > 0 {
			p.attached[l.version] = append(p.attached[l.version], l)
			for _, sid := range l.Before.SourceIDs {
				lined[sid] = true
			}
		}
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
	for sid, src := range p.all {
		if src.trust == "" {
			continue
		}
		p.outside = p.outside || Untrusted(src.trust)
		if !lined[sid] {
			p.unlined = append(p.unlined, sid)
			if p.copied { // 첫 버전과 함께 들어왔다. 때는 보낸 컴퓨터의 시계라 그 버전보다 늦을 수 있다
				src.at = vs[0].At
				p.all[sid] = src
			}
		}
	}
	return p, rows.Err()
}

// trustOf is the highest trust of the sources that say the text of run, versions next to each other with one text, "" when none
// does. wrote says that the text was written with one. since is when the version before run was made.
//
// 줄이 붙인 출처는 그 줄이 글을 말했을 때만 센다(lineSaysText). 줄이 없는 출처는, 쓴 줄도 없는 글이면 앞 버전과 그 글 사이의
// 때로 가린다.
func (p *pastSources) trustOf(run []Version, since int64) (trust string, wrote bool) {
	first := run[0]
	for v := first.Version; v <= run[len(run)-1].Version; v++ {
		for _, l := range p.attached[v] {
			if !lineSaysText(l, p.id, first.Version, p.vs) {
				continue
			}
			writes := wroteText(l.LedgerEntry, p.id, first.Version)
			for _, sid := range l.Before.SourceIDs {
				if src := p.all[sid]; src.trust != "" && !p.lowered[sid] {
					trust, wrote = higherTrust(trust, src.trust), wrote || writes
				}
			}
		}
	}
	made := first.Version == p.vs[0].Version
	if !made && p.written[first.Version] {
		return trust, wrote
	}
	with, mixed := "", false
	for _, sid := range p.unlined {
		if src := p.all[sid]; src.at > since && src.at <= first.At {
			with, mixed = higherTrust(with, src.trust), mixed || Untrusted(src.trust)
		}
	}
	// 함께 온 사용자의 말이, 지금 쓰지 않는 기억으로 들어왔으면 그 글을 물린 것일 수 있고, 나눈 조각이면 다른 일을 시킨 것일 수 있다.
	if made && p.copied && mixed && (first.Memory.State != StateCurrent || first.Action == ProposalSplit) {
		with = TrustUntrusted
	}
	return higherTrust(trust, with), wrote || with != ""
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
// 버전을 올리지 않고 출처만 바꾼 줄은 그 버전의 글을 쓴 뒤의 것이다.
func (src pastSource) onAt(v int) bool {
	on := true
	for _, m := range src.moves {
		if m.version < v {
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
