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
//  2. 갈라진 글의 밀린 글이면 두 글 고르기가 읽는 등급(lostTextTx). 그쪽처럼 누가 썼는지 모르는 글도 바깥 글로 본다.
//  3. 앞서 같은 글이 있었으면 그때의 등급. 바깥 글을 되살리거나 되돌려 다시 선 글이 AI의 글로 읽히지 않게 한다.
//  4. 출처 없이 쓴 글은 그때 서 있던 글을 보고 쓴 것이다. 그 글이 바깥 글이거나 그때의 기억이 바깥 글뿐이면 바깥 글이다. 쓰이지 않은 글은
//     무엇을 보고 썼는지 모르므로 바깥 출처가 있던 기억이면 그렇다. 앞의 글이 없으면 AI의 글이다.
func outsideOfTx(q querier, m Memory, vs []Version, lines []memoryLine) (map[int]bool, error) {
	past, err := pastSourcesTx(q, m.ID, vs, lines)
	if err != nil {
		return nil, err
	}
	lost, err := unbelievedLostTx(&readTexts{q, map[string][]Version{m.ID: vs}, map[string][]memoryLine{m.ID: lines}}, m.ID)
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
		behind := slices.ContainsFunc(run, func(v Version) bool { return lost[v.Version] })
		outside, seen := before[key]
		switch {
		case own != "" && (wrote || !Untrusted(own)):
			outside = Untrusted(own)
		case behind:
			outside = true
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
// 줄이 붙인 출처는 그 줄이 글을 썼거나 다시 저장했을 때만 그 글을 말한 것이다. 줄이 없는 출처는, 쓴 줄도 없는 글이면 앞 버전과 그 글 사이의
// 때로 가린다.
func (p *pastSources) trustOf(run []Version, since int64) (trust string, wrote bool) {
	first := run[0]
	for v := first.Version; v <= run[len(run)-1].Version; v++ {
		for _, l := range p.attached[v] {
			writes := wroteText(l.LedgerEntry, p.id, first.Version)
			if !writes && !p.savedAgain(l) {
				continue
			}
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
	// 지금 쓰지 않는 기억으로 들어왔으면 함께 온 사용자의 말이 그 글을 물린 것일 수 있다.
	if made && p.copied && mixed && first.Memory.State != StateCurrent {
		with = TrustUntrusted
	}
	return higherTrust(trust, with), wrote || with != ""
}

// savedAgain says whether line l, which did not write the text the memory has, saved it once more and left it the current one.
// 저장이 대체를 겸한 줄도, 기억 하나를 대체만 한 줄도 ChangeSupersede다. 뒤의 것은 그 기억을 지금 쓰지 않는 것으로 둔다.
func (p *pastSources) savedAgain(l memoryLine) bool {
	return (l.ProposalKind == ChangeSave || l.ProposalKind == ChangeSupersede) && stoodAfter(l, p.vs)
}

// stoodAfter says whether line l left its memory, whose versions are vs, a current one. Pure.
func stoodAfter(l memoryLine, vs []Version) bool {
	i, ok := slices.BinarySearchFunc(vs, l.version, func(v Version, version int) int { return cmp.Compare(v.Version, version) })
	return ok && vs[i].Memory.State == StateCurrent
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
