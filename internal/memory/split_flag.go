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

// 갈라짐 표시: 두 쪽이 서로 모르는 채 고쳐 밀린 글이 있다는 표시다(audit_flags의 kind='split').
//
//   - memory_id는 지금 현재값인 기억, other_id는 밀린 글이 다른 기억의 이력에 있을 때 그 기억이다.
//   - note는 밀린 글과 공통 글의 버전 번호, 그 글을 말하고 지나간 원장 줄이다(splitNote). 글은 버전 이력에만 있어, 기억을 완전히 지우면
//     함께 없어진다.
//   - 누구 곁에 서고 열렸는지는 원장 줄을 적을 때마다 한 곳에서 다시 구한다(split_settle.go). 이 파일은 표시를 읽고 보인다.

// Split is one open mark of a split text: Memory holds the current text, Now, Lost is the one that lost to it, and Base the last
// text both sides had. At is when the mark was made.
//
// Base is empty when the two texts never had one in common. Base.At is then 0, and -1 when they had one that cannot be told
// any more: what Lost adds to it is not known, so the two are only to be shown side by side.
type Split struct {
	ID     string    `json:"id"`
	Memory string    `json:"memory"`
	Now    OtherText `json:"now"`
	Lost   OtherText `json:"lost"`
	Base   OtherText `json:"base"`
	At     int64     `json:"at"`
}

// OtherText is a title and body out of the history of a memory: when it was written (Unix ms), over which connection ("" when
// that is not known), and whether the user's words stand behind it.
type OtherText struct {
	Title      string `json:"title"`
	Body       string `json:"body"`
	At         int64  `json:"at"`
	Connection string `json:"connection,omitempty"`
	UserWords  bool   `json:"userWords,omitempty"`
	// Trust is how far the text is believed: the highest trust of the sources it was written with. A text written without one
	// follows the sources the memory had by then, TrustUntrusted when none of those is believed and TrustAgent else
	// (memoryTrustTx); one that lost is TrustUntrusted also when none was believed that the text it went on from had
	// (lostTextTx). It is "" only when the history does not have who wrote the text.
	Trust string `json:"trust,omitempty"`
}

// MaxSplitsShown is how many marks of one memory OpenSplits gives: at that many there may be more.
const MaxSplitsShown = 3

// The bases of a mark that name no version (splitNote.Base).
const (
	baseNone    = 0  // 두 글에 공통 글이 없었다
	baseUnknown = -1 // 있었지만 이력에서 찾지 못했다
)

// Why a mark was closed (audit_flags.resolution). A memory that left the current ones closes its marks with its state.
const (
	splitEdited    = "edited"    // 표시를 본 쪽이나 앱이 글을 고쳤다
	splitReviewed  = "reviewed"  // 표시를 본 쪽이나 앱이 지금 글이 맞다고 했다
	splitContinued = "continued" // 밀린 글을 이어 고친 글이 왔다
	splitSame      = "same"      // 지금 글이 밀렸던 글과 같아졌다
	splitReverted  = "reverted"  // 밀린 글을 쓴 줄을 되돌렸거나, 표시를 단 줄을 되돌려 밀린 글이 다시 현재값이다
)

// splitNote is the note of a mark: the version of the losing text, in the memory other_id or else memory_id, and the version
// Base of BaseOf that holds the common text.
type splitNote struct {
	Lost   int    `json:"lost"`
	Base   int    `json:"base"`
	BaseOf string `json:"baseOf,omitempty"`
	// By is the ledger line that said the losing text: undoing it takes the mark away. It is that of a revert only when nothing else in
	// effect keeps a text the revert made stand (ownTx). It is sayerUnknown when no line tells, and empty on a mark from before the field.
	By string `json:"by,omitempty"`
	// Said is when By said it (Unix ms), when that is not the time of the version Lost: the text stood already then.
	Said int64 `json:"said,omitempty"`
	// Ends are the lines that went past the text knowing of it. They stay when they are undone: whether one counts is
	// asked each time (placeTx). Of the lines that went on from those, one is kept at most (followTx).
	Ends []splitEnd `json:"ends,omitempty"`
}

type splitMark struct {
	Flag
	splitNote
	unread bool // 읽지 못한 표시다: 어느 기억의 것인지만 안다(lostSplitsTx)
	byHand bool // 사람이 표시를 골라 닫았다(ResolveFlag)
}

// holder is the memory whose history has the losing text.
func (m splitMark) holder() string {
	if m.OtherID != "" {
		return m.OtherID
	}
	return m.MemoryID
}

const (
	splitSQL     = `kind='` + FlagSplit + `' AND EXISTS (SELECT 1 FROM memories m WHERE m.id=memory_id AND m.state='` + StateCurrent + `')`
	openSplitSQL = splitSQL + ` AND resolved_at=0`
)

// openSplitsTx are the open marks that cond picks (SQL that begins with AND), newest first, without those that cannot be read: a
// write goes on without them, and they stay open.
func openSplitsTx(q querier, cond string, args ...any) ([]splitMark, error) {
	out, _, err := readableSplitsTx(q, openSplitSQL+cond, args...)
	return out, err
}

// unreadable says whether err, of reading what a mark is about, comes of the mark or the history it names being broken, and not
// of the DB, whose errors end the write.
func unreadable(err error) bool { return err != nil && Fault(err) == nil }

// lostSplitsTx are the marks of texts in the history of one of ids whose losing text did not come back, newest first: the open ones, and those closed in favour of the
// text that stood, or as the memory in their place was put away. One that someone went on from (splitContinued) did come back. Those that cannot be read
// come last, with the ids alone (unread): which text lost is not known, but that one of the memory did is.
func lostSplitsTx(q *sql.Tx, ids []string) ([]splitMark, error) {
	list, err := json.Marshal(nonNil(ids))
	if err != nil {
		return nil, err
	}
	const where = `kind=? AND (resolved_at=0 OR resolution IN (?,?,?,?)) AND CASE other_id WHEN '' THEN memory_id ELSE other_id END IN (SELECT value FROM json_each(?))`
	args := []any{FlagSplit, splitEdited, splitReviewed, StateRemoved, StateSuperseded, string(list)}
	marks, broken, err := readableSplitsTx(q, where, args...)
	if err != nil {
		return nil, err
	}
	out, read := []splitMark{}, map[string]bool{}
	for _, m := range marks {
		read[m.ID] = true
		away := m.Resolution == StateRemoved || m.Resolution == StateSuperseded
		if away && (m.By == "" || slices.ContainsFunc(m.Ends, func(e splitEnd) bool { return e.How == splitContinued })) {
			continue // 칸이 없던 때에 닫힌 것은 끝난 갈라짐이다
		}
		out = append(out, m)
	}
	if broken == nil {
		return out, nil
	}
	rows, err := q.Query(`SELECT id, memory_id, other_id FROM audit_flags WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		m := splitMark{unread: true}
		if err := rows.Scan(&m.ID, &m.MemoryID, &m.OtherID); err != nil {
			return nil, err
		}
		if !read[m.ID] {
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

// readableSplitsTx are the marks where picks, newest first, without those that cannot be read: broken is why the first of them
// cannot.
func readableSplitsTx(q querier, where string, args ...any) (out []splitMark, broken, err error) {
	rows, err := q.Query(`SELECT `+flagCols+`,resolved_by<>'' FROM audit_flags WHERE `+where+` ORDER BY at DESC, rowid DESC`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m splitMark
		var bad error
		if m.Flag, bad = scanFlag(flagRow{rows, &m.byHand}); bad == nil {
			bad = json.Unmarshal([]byte(m.Note), &m.splitNote)
		}
		if bad != nil {
			broken = cmp.Or(broken, bad)
			continue
		}
		out = append(out, m)
	}
	return out, broken, rows.Err()
}

// flagRow reads a row of flagCols and, after them, whether a person closed the mark.
type flagRow struct {
	*sql.Rows
	byHand *bool
}

func (r flagRow) Scan(to ...any) error { return r.Rows.Scan(append(to, r.byHand)...) }

// OpenSplits gives the open marks of split texts of each memory of ids, newest first and three at most; nil ids is every
// memory. A memory without one is absent from the map. With an error the map has those that could be read.
func (s *Store) OpenSplits(ids []string) (map[string][]Split, error) {
	cond, args := "", []any(nil)
	if ids != nil {
		list, err := json.Marshal(ids)
		if err != nil {
			return nil, err
		}
		cond, args = ` AND memory_id IN (SELECT value FROM json_each(?))`, []any{string(list)}
	}
	marks, failed, err := readableSplitsTx(s.db, openSplitSQL+cond, args...)
	if err != nil {
		return nil, err
	}
	out, texts := map[string][]Split{}, readOnce(s.db)
	for _, m := range marks {
		have := out[m.MemoryID]
		if len(have) == MaxSplitsShown {
			continue
		}
		one, err := splitTx(texts, m, have)
		if err != nil {
			if failed == nil || !unreadable(err) { // DB의 오류는 깨진 표시에 가려지지 않는다
				failed = err
			}
			continue
		}
		out[m.MemoryID] = append(have, one)
	}
	return out, failed
}

// splitTx is the mark m with its texts, the losing one as ChooseSplit reads it (choosableTx). have are those of the same memory read before it.
func splitTx(q *readTexts, m splitMark, have []Split) (one Split, err error) {
	one = Split{ID: m.ID, Memory: m.MemoryID, At: m.At}
	if len(have) > 0 {
		one.Now = have[0].Now
	} else if current, err := getTx(q, m.MemoryID); err != nil {
		return one, err
	} else if one.Now, err = otherTextTx(q, current.ID, current.Version); err != nil {
		return one, err
	}
	if one.Lost, err = choosableTx(q, m); err != nil {
		return one, err
	}
	if m.Base > 0 {
		if one.Base, err = otherTextTx(q, m.BaseOf, m.Base); err != nil {
			return one, err
		}
	}
	if m.Base != baseNone && one.Base == (OtherText{}) { // 처음부터 못 찾았거나, 공통 글을 지닌 기억을 그 뒤에 지웠다
		one.Base.At = -1
	}
	return one, nil
}

// SplitMemories are the ids of the memories with an open mark of split texts. It reads no text and no history: a recall only
// says that there is another.
func (s *Store) SplitMemories() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT DISTINCT memory_id FROM audit_flags WHERE ` + openSplitSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SplitCount is how many marks of split texts are open.
func (s *Store) SplitCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_flags WHERE ` + openSplitSQL).Scan(&n)
	return n, err
}

// otherTextTx is the text of version of memory id. When and by whom it was written is told by the version that first held it:
// a later change of the tags alone makes a version of the same text. Empty when the version is not there.
func otherTextTx(q querier, id string, version int) (OtherText, error) {
	out, _, err := writtenTextTx(q, id, version)
	return out, err
}

// lostTextTx is the losing text of m. Its writer knew the common text and the sources it had when it was written, and not what
// was added to them since: a text without a source of its own is then no more believed than those.
//
// 다시 저장해 출처만 붙은 기억은 버전이 오르지 않는다. 그것을 받지 못한 쪽이 웹의 글을 보고 쓴 것이, 이쪽에 붙은 사용자의 말 덕에 믿는
// 글이 되면 안 된다.
func lostTextTx(q querier, m splitMark) (OtherText, error) {
	out, _, err := lostWrittenTx(q, m)
	return out, err
}

// lostWrittenTx is lostTextTx, and whether the text was written with a source of its own.
func lostWrittenTx(q querier, m splitMark) (out OtherText, sourced bool, err error) {
	out, sourced, err = writtenTextTx(q, m.holder(), m.Lost)
	if err != nil || sourced || out.Trust == "" || Untrusted(out.Trust) || m.Base <= 0 {
		return out, sourced, err
	}
	base, err := otherTextTx(q, m.BaseOf, m.Base)
	if err != nil || base == (OtherText{}) {
		return out, false, err
	}
	if by, err := trustByThenTx(q, m.BaseOf, base.At); err != nil {
		return OtherText{}, false, err
	} else if Untrusted(by) {
		out.Trust = by
	}
	return out, false, nil
}

// writtenTextTx is otherTextTx, and whether the text was written with a source of its own.
func writtenTextTx(q querier, id string, version int) (out OtherText, sourced bool, err error) {
	vs, err := historyTx(q, id)
	if err != nil {
		return OtherText{}, false, err
	}
	i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == version })
	if i < 0 {
		return OtherText{}, false, nil
	}
	first := textSince(vs, i)
	out = OtherText{Title: vs[i].Memory.Title, Body: vs[i].Memory.Body, At: vs[first].At}
	lines, err := linesOfTx(q, id)
	if err != nil {
		return OtherText{}, false, err
	}
	k := slices.IndexFunc(lines, func(l memoryLine) bool {
		return wroteText(l.LedgerEntry, id, vs[first].Version)
	})
	if k >= 0 {
		out.Connection = lines[k].Connection
	}
	srcs, err := sourcesOfTextTx(q, id, vs, i, lines)
	if err != nil {
		return OtherText{}, false, err
	}
	for _, src := range srcs {
		out.UserWords = out.UserWords || src.Kind == SourceQuote
		out.Trust = higherTrust(out.Trust, SourceTrust(src))
	}
	if sourced = out.Trust != ""; !sourced && (k >= 0 || vs[i].Action == actionSplitLost) {
		out.Trust, err = trustByThenTx(q, id, out.At)
	}
	return out, sourced, err
}

// sourcesOfTextTx are the sources the text of vs[i] was written with, of vs, the versions of memory id, and lines, its ledger lines
// (linesOfTx): those the version itself keeps when the text lost at once, else those of the memory that the lines of the text
// attached and that are still there. It is what the trust of a text is told by, and what goes with a text that is chosen.
func sourcesOfTextTx(q querier, id string, vs []Version, i int, lines []memoryLine) ([]Source, error) {
	if vs[i].Action == actionSplitLost {
		return vs[i].Memory.Sources, nil
	}
	first := vs[textSince(vs, i)].Version
	var ids []string
	for _, l := range lines {
		if l.version >= first && l.version <= vs[i].Version && len(l.Before.SourceIDs) > 0 && lineSaysText(l, id, first, vs) {
			ids = append(ids, l.Before.SourceIDs...)
		}
	}
	list, err := json.Marshal(nonNil(ids))
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT kind, ref, excerpt, hash, at, trust FROM sources WHERE memory_id=? AND id IN (SELECT value FROM json_each(?)) ORDER BY at, rowid`, id, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		var src Source
		if err := rows.Scan(&src.Kind, &src.Ref, &src.Excerpt, &src.Hash, &src.At, &src.Trust); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// trustByThenTx is the trust of a text of memory id written at `at` without a source of its own (OtherText.Trust).
//
// 들여온 기억(ImportWith)의 바깥 출처는 때와 상관없이 센다: 그 때는 보낸 컴퓨터의 시계라 여기서 쓴 글보다 늦을 수 있다.
func trustByThenTx(q querier, id string, at int64) (string, error) {
	trusts, err := readTrusts(q, `memory_id=? AND (at<=? OR trust IN (?,?)
		AND (SELECT action FROM memory_versions WHERE memory_id=? ORDER BY version LIMIT 1)=?)`, id, at, TrustUntrusted, TrustSystem, id, VersionImport)
	if err != nil {
		return "", err
	}
	if Untrusted(trusts[id]) {
		return TrustUntrusted, nil
	}
	return TrustAgent, nil
}

// textSince is the place in vs, the versions of a memory, of the one that first held the text of the one at i: a later change of
// the tags alone makes a version of the same text.
func textSince(vs []Version, i int) int {
	if vs[i].Action == actionSplitLost {
		return i
	}
	first := i
	for k := i - 1; k >= 0; k-- {
		if vs[k].Action == actionSplitLost {
			continue
		}
		if !SameText(ContentOf(vs[k].Memory), ContentOf(vs[i].Memory)) {
			break
		}
		first = k
	}
	return first
}

// wroteText says whether line l wrote version v of memory id, in making the memory or in changing it. Pure.
func wroteText(l LedgerEntry, id string, v int) bool {
	return slices.Contains(l.Before.Created, id) && v <= max(1, l.Before.After[id]) || wroteVersion(l, id, v)
}

// lineSaysText says whether line l, which left memory id at the text that its version first was the first to hold, said that text: it wrote it, or
// saved it once more and left the memory, whose versions are vs, a current one. Only the sources of such a line are those of the text. Pure.
//
// 기억을 물리거나 치우거나 잇거나 태그를 바꾸며 붙은 사용자의 말은 그 글을 말한 것이 아니다. 저장이 대체를 겸한 줄도, 기억 하나를 대체만 한
// 줄도 ChangeSupersede다. 뒤의 것은 그 기억을 지금 쓰지 않는 것으로 둔다.
func lineSaysText(l memoryLine, id string, first int, vs []Version) bool {
	if wroteText(l.LedgerEntry, id, first) {
		return true
	}
	i, ok := slices.BinarySearchFunc(vs, l.version, func(v Version, version int) int { return cmp.Compare(v.Version, version) })
	return ok && vs[i].Memory.State == StateCurrent && (l.ProposalKind == ChangeSave || l.ProposalKind == ChangeSupersede)
}

// memoryLine is a ledger line about one memory: version is the one the memory had once the line was written.
type memoryLine struct {
	LedgerEntry
	version int
}

// linesOfTx are the ledger lines about memory id, newest first.
func linesOfTx(q querier, id string) ([]memoryLine, error) {
	if r, ok := q.(*readTexts); ok {
		return r.linesOf(id)
	}
	m, err := getTx(q, id)
	if err != nil {
		return nil, err
	}
	lines, err := linesAboutTx(q, id)
	if err != nil {
		return nil, err
	}
	return memoryLines(m, lines), nil
}

// memoryLines are lines, those about m from the newest on, each with the version m had once it was written. Pure.
func memoryLines(m Memory, lines []LedgerEntry) []memoryLine {
	id := m.ID
	out, version := make([]memoryLine, 0, len(lines)), m.Version
	for _, e := range lines {
		l := memoryLine{LedgerEntry: e, version: version}
		for _, b := range e.Before.Memories {
			if b.ID == id {
				version = b.Version
			}
		}
		if after, ok := e.Before.After[id]; ok { // 원장 줄 없이 바뀐 버전(들여오기)이 사이에 있을 수 있다
			l.version = after
		}
		out = append(out, l)
	}
	return out
}

// splitLedger is a querier that has read the ledger once for many marks: to tell one takes several looks at the whole of it
// (linesAboutTx, lineThatLeftTx, learnUndoneTx), which then look here.
type splitLedger struct {
	querier
	about  map[string][]LedgerEntry // of each memory the marks name, its lines, newest first
	left   map[string]string        // of each mark, the newest line that left it
	undone map[string]bool          // the item keys of the cleanup reports that were reverted
}

// withLedgerOf is q with the ledger read for marks.
//
// 함께 읽지 못하면 q를 그대로 준다: 그러면 표시마다 제 줄만 읽어, 깨진 줄 하나가 다른 표시까지 가리지 않는다.
func withLedgerOf(q querier, marks []splitMark) querier {
	if len(marks) == 0 {
		return q
	}
	l := &splitLedger{querier: q, about: map[string][]LedgerEntry{}, left: map[string]string{}, undone: map[string]bool{}}
	for _, m := range marks {
		for _, id := range []string{m.MemoryID, m.holder(), m.BaseOf} {
			l.about[id] = nil
		}
	}
	ids, err := json.Marshal(slices.Collect(maps.Keys(l.about)))
	if err != nil {
		return q
	}
	lines, err := ledgerLinesTx(q, `EXISTS (SELECT 1 FROM json_each(targets) WHERE value IN (SELECT value FROM json_each(?)))
		OR notes LIKE '%"`+NoteSplits+`":%' OR proposal_kind=? AND reverted_by<>''`, string(ids), ChangeLearnReport)
	if err != nil {
		return q
	}
	for _, e := range lines {
		for _, id := range uniq(e.Targets) {
			if have, asked := l.about[id]; asked {
				l.about[id] = append(have, e)
			}
		}
		for _, id := range e.noteIDs(NoteSplits) {
			if l.left[id] == "" {
				l.left[id] = e.ID
			}
		}
		if e.ProposalKind == ChangeLearnReport && e.RevertedBy != "" {
			for _, key := range e.noteIDs(learnNoteItems) {
				l.undone[key] = true
			}
		}
	}
	return l
}

// noteIDs is the list of strings the line has in its notes under key.
func (e LedgerEntry) noteIDs(key string) (out []string) {
	list, _ := e.Notes[key].([]any)
	for _, v := range list {
		if id, ok := v.(string); ok {
			out = append(out, id)
		}
	}
	return out
}

// linesAboutTx are the ledger lines whose targets have memory id, newest first.
func linesAboutTx(q querier, id string) ([]LedgerEntry, error) {
	if l, ok := q.(*splitLedger); ok {
		if lines, asked := l.about[id]; asked {
			return lines, nil
		}
	}
	return ledgerLinesTx(q, `targets LIKE ?`, `%"`+id+`"%`)
}

// lineThatLeftTx is the newest ledger line that left mark, "" when there is none.
func lineThatLeftTx(q querier, mark string) (string, error) {
	if l, ok := q.(*splitLedger); ok {
		return l.left[mark], nil
	}
	lines, err := ledgerLinesTx(q, `notes LIKE ?`, `%"`+mark+`"%`)
	for _, e := range lines {
		if slices.Contains(e.noteIDs(NoteSplits), mark) {
			return e.ID, nil
		}
	}
	return "", err
}

// splitID is the id of a mark of the late write op, the same in every database that applies it: of names the losing text.
func splitID(op, of string) string { return "f-" + strings.TrimPrefix(OpLine(op, "split|"+of), "l-") }

// commonTextTx finds, in the history of the first of ids that has it, the text both sides started from: the version whose text
// is that of seen, else the one that was last changed at seen.At. The second is for a writer who saw a change of its own that
// was never taken here. base is baseUnknown, and text nothing, when there is neither, or several texts of that time.
func commonTextTx(q querier, ids []string, seen Basis) (note splitNote, text Content, err error) {
	note.Base = baseUnknown
	for _, id := range ids {
		vs, err := historyTx(q, id)
		if err != nil {
			return note, text, err
		}
		for _, lost := range []bool{false, true} { // 밀린 글보다 현재값이었던 글을 먼저 본다
			for _, v := range slices.Backward(vs) {
				c := ContentOf(v.Memory)
				if (v.Action == actionSplitLost) != lost || !SameText(c, seen.Content) {
					continue
				}
				if note.Base == baseUnknown || v.At <= seen.At {
					note, text = splitNote{Base: v.Version, BaseOf: id}, c
				}
				if v.At <= seen.At { // 쓴 쪽이 본 뒤에 남이 다시 말한 버전은 그쪽이 시작한 글이 아니다
					break
				}
			}
			if note.Base != baseUnknown {
				return note, text, nil
			}
		}
	}
	if seen.At == 0 {
		return note, text, nil
	}
	for _, id := range ids {
		vs, err := historyTx(q, id)
		if err != nil {
			return note, text, err
		}
		for _, v := range vs {
			if v.Action == actionSplitLost || v.Memory.UpdatedAt != seen.At {
				continue
			}
			c := ContentOf(v.Memory)
			if note.Base != baseUnknown && !SameText(c, text) {
				return splitNote{Base: baseUnknown}, Content{}, nil
			}
			note, text = splitNote{Base: v.Version, BaseOf: id}, c
		}
	}
	return note, text, nil
}

// missing says whether err is that of a memory that is not there.
func missing(err error) bool { return errors.Is(err, ErrNotFound) }
