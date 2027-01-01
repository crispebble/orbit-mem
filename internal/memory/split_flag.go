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
//   - note는 밀린 글과 공통 글의 버전 번호뿐이다(splitNote). 글은 버전 이력에만 있어, 기억을 완전히 지우면 함께 없어진다.
//   - 그 기억이 현재값이 아니게 되거나 밀린 글이 다시 지금 글이 되면 닫는다. 그 일은 writeSeatTx 한 곳에서 한다. 앞의 까닭으로 닫은
//     것은 그 기억을 치운 줄을 되돌리면 도로 연다(split_revert.go).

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

// maxSplitsShown is how many marks of one memory OpenSplits gives.
const maxSplitsShown = 3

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
}

type splitMark struct {
	Flag
	splitNote
	unread bool // 읽지 못한 표시다: 어느 기억의 것인지만 안다(lostSplitsTx)
}

// holder is the memory whose history has the losing text.
func (m splitMark) holder() string {
	if m.OtherID != "" {
		return m.OtherID
	}
	return m.MemoryID
}

// standsTx says whether the losing text is a current value now, of the memory that has it in its history or of the marked one.
func (m splitMark) standsTx(tx *sql.Tx) (bool, error) {
	lost, ok, err := versionSnapshotTx(tx, m.holder(), m.Lost)
	if err != nil || !ok {
		return false, err
	}
	for _, id := range uniq([]string{m.holder(), m.MemoryID}) {
		now, err := getTx(tx, id)
		if missing(err) {
			continue
		} else if err != nil {
			return false, err
		}
		if now.State == StateCurrent && SameText(ContentOf(now), ContentOf(lost)) {
			return true, nil
		}
	}
	return false, nil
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
// text that stood, or covered (coverSplitTx). One that someone went on from (splitContinued) did come back. Those that cannot be read
// come last, with the ids alone (unread): which text lost is not known, but that one of the memory did is.
func lostSplitsTx(q *sql.Tx, ids []string) ([]splitMark, error) {
	list, err := json.Marshal(nonNil(ids))
	if err != nil {
		return nil, err
	}
	const of = ` AND CASE other_id WHEN '' THEN memory_id ELSE other_id END IN (SELECT value FROM json_each(?))`
	const where = splitSQL + ` AND (resolved_at=0 OR resolution IN (?,?))` + of
	out, broken, err := readableSplitsTx(q, where, splitEdited, splitReviewed, string(list))
	if err != nil {
		return nil, err
	}
	away, _, err := readableSplitsTx(q, `kind=? AND resolution IN (?,?)`+of, FlagSplit, StateRemoved, StateSuperseded, string(list))
	if err != nil {
		return nil, err
	}
	for _, m := range away {
		if covered, err := m.coveredTx(q); err != nil {
			return nil, err
		} else if covered {
			out = append(out, m)
		}
	}
	if broken == nil {
		return out, nil
	}
	read := map[string]bool{}
	for _, m := range out {
		read[m.ID] = true
	}
	rows, err := q.Query(`SELECT id, memory_id, other_id FROM audit_flags WHERE `+where, splitEdited, splitReviewed, string(list))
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
	rows, err := q.Query(`SELECT `+flagCols+` FROM audit_flags WHERE `+where+` ORDER BY at DESC, rowid DESC`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m splitMark
		var bad error
		if m.Flag, bad = scanFlag(rows); bad == nil {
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
	out := map[string][]Split{}
	for _, m := range marks {
		have := out[m.MemoryID]
		if len(have) == maxSplitsShown {
			continue
		}
		one, err := splitTx(s.db, m, have)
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

// splitTx is the mark m with its texts. have are those of the same memory read before it.
func splitTx(q querier, m splitMark, have []Split) (one Split, err error) {
	one = Split{ID: m.ID, Memory: m.MemoryID, At: m.At}
	if len(have) > 0 {
		one.Now = have[0].Now
	} else if current, err := getTx(q, m.MemoryID); err != nil {
		return one, err
	} else if one.Now, err = otherTextTx(q, current.ID, current.Version); err != nil {
		return one, err
	}
	if one.Lost, err = lostTextTx(q, m); err != nil {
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
	out, sourced, err := writtenTextTx(q, m.holder(), m.Lost)
	if err != nil || sourced || out.Trust == "" || Untrusted(out.Trust) || m.Base <= 0 {
		return out, err
	}
	base, err := otherTextTx(q, m.BaseOf, m.Base)
	if err != nil || base == (OtherText{}) {
		return out, err
	}
	if by, err := trustByThenTx(q, m.BaseOf, base.At); err != nil {
		return OtherText{}, err
	} else if Untrusted(by) {
		out.Trust = by
	}
	return out, nil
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
	said := func(src Source) {
		out.UserWords = out.UserWords || src.Kind == SourceQuote
		out.Trust = higherTrust(out.Trust, SourceTrust(src))
	}
	if vs[i].Action == actionSplitLost {
		for _, src := range vs[i].Memory.Sources {
			said(src)
		}
		if sourced = out.Trust != ""; !sourced {
			out.Trust, err = trustByThenTx(q, id, out.At)
		}
		return out, sourced, err
	}
	var words []string
	for _, l := range lines {
		if l.version >= vs[first].Version && l.version <= version {
			words = append(words, l.Before.SourceIDs...)
		}
	}
	list, err := json.Marshal(nonNil(words))
	if err != nil {
		return OtherText{}, false, err
	}
	rows, err := q.Query(`SELECT kind, trust FROM sources WHERE memory_id=? AND id IN (SELECT value FROM json_each(?))`, id, string(list))
	if err != nil {
		return OtherText{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var src Source
		if err := rows.Scan(&src.Kind, &src.Trust); err != nil {
			return OtherText{}, false, err
		}
		said(src)
	}
	if err := rows.Err(); err != nil {
		return OtherText{}, false, err
	}
	if sourced = out.Trust != ""; !sourced && k >= 0 {
		out.Trust, err = trustByThenTx(q, id, out.At)
	}
	return out, sourced, err
}

// trustByThenTx is the trust of a text of memory id written at `at` without a source of its own (OtherText.Trust).
func trustByThenTx(q querier, id string, at int64) (string, error) {
	trusts, err := readTrusts(q, `memory_id=? AND at<=?`, id, at)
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

// memoryLine is a ledger line about one memory: version is the one the memory had once the line was written.
type memoryLine struct {
	LedgerEntry
	version int
}

// linesOfTx are the ledger lines about memory id, newest first.
func linesOfTx(q querier, id string) ([]memoryLine, error) {
	m, err := getTx(q, id)
	if err != nil {
		return nil, err
	}
	lines, err := linesAboutTx(q, id)
	if err != nil {
		return nil, err
	}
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
	return out, nil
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

// markSplitTx marks, for the late write of tx, that the text version note.Lost of memory holder lost to the one memory winner
// has now. of names the text among those of the write. A mark that is there for it already (openTwinTx) is the one of the write.
func (s *Store) markSplitTx(tx *sql.Tx, winner, holder, of string, note splitNote) error {
	run := s.late(tx).run
	f := s.newSplit(tx, winner, holder, of)
	twin, err := splitMark{Flag: f, splitNote: note}.openTwinTx(tx)
	if err != nil {
		return err
	} else if twin != "" {
		f.ID = twin
	}
	if slices.Contains(run.marked, f.ID) {
		return nil
	}
	run.marked = append(run.marked, f.ID)
	if twin != "" {
		return nil
	}
	return insertSplitTx(tx, f, note)
}

// coverNewSplitTx is markSplitTx beside memory now, which is put away: the mark opens once the line that did that is undone
// (coverSplitTx). There is none when no line did.
func (s *Store) coverNewSplitTx(tx *sql.Tx, now Memory, holder, of string, note splitNote) error {
	run := s.late(tx).run
	f := s.newSplit(tx, now.ID, holder, of)
	if slices.Contains(run.covered, f.ID) {
		return nil
	}
	if covered, err := coverSplitTx(tx, f.ID, now); err != nil || !covered {
		return err
	}
	run.covered = append(run.covered, f.ID)
	f.ResolvedAt, f.Resolution = f.At, now.State
	return insertSplitTx(tx, f, note)
}

// openTwinTx is an open mark that tells of the losing text of m already, "" when there is none: one beside the same memory of the text
// that the same line wrote (saidAtTx), a revert having brought it back in between. Two that were each written are two.
func (m splitMark) openTwinTx(tx *sql.Tx) (string, error) {
	marks, err := openSplitsTx(tx, ` AND memory_id=? AND other_id=? AND id<>?`, m.MemoryID, m.OtherID, m.ID)
	if err != nil || len(marks) == 0 {
		return "", err
	}
	at, err := saidAtTx(tx, m.holder(), m.Lost)
	if unreadable(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	for _, other := range marks {
		if too, err := saidAtTx(tx, m.holder(), other.Lost); unreadable(err) {
			continue
		} else if err != nil {
			return "", err
		} else if at > 0 && too == at {
			return other.ID, nil
		}
	}
	return "", nil
}

// saidAtTx is the version of memory id that first held the text of version n: where a revert brought it back, that of the version it
// went back to. It is 0 when the history does not have n.
func saidAtTx(tx *sql.Tx, id string, n int) (int, error) {
	vs, err := historyTx(tx, id)
	if err != nil {
		return 0, err
	}
	lines, err := linesOfTx(tx, id)
	if err != nil {
		return 0, err
	}
	for {
		i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == n })
		if i < 0 {
			return 0, nil
		}
		n = vs[textSince(vs, i)].Version
		k := slices.IndexFunc(lines, func(l memoryLine) bool { return l.RevertOf != "" && wroteText(l.LedgerEntry, id, n) })
		if k < 0 {
			return n, nil
		}
		k = slices.IndexFunc(lines, func(l memoryLine) bool { return l.ID == lines[k].RevertOf })
		if k < 0 {
			return n, nil
		}
		was := slices.IndexFunc(lines[k].Before.Memories, func(b Memory) bool { return b.ID == id })
		if was < 0 || lines[k].Before.Memories[was].Version >= n || !SameText(ContentOf(lines[k].Before.Memories[was]), ContentOf(vs[i].Memory)) {
			return n, nil
		}
		n = lines[k].Before.Memories[was].Version
	}
}

// newSplit is the mark of markSplitTx, without its note.
func (s *Store) newSplit(tx *sql.Tx, winner, holder, of string) Flag {
	f := Flag{ID: splitID(s.late(tx).Op, of+"|"+holder), Kind: FlagSplit, MemoryID: winner, Actor: ActorAutomation, At: s.recordedAt(s.nowMs())}
	if holder != winner {
		f.OtherID = holder
	}
	return f
}

func insertSplitTx(tx *sql.Tx, f Flag, note splitNote) error {
	body, err := json.Marshal(note)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO audit_flags(id,kind,memory_id,other_id,note,actor,at,resolved_at,resolution) VALUES(?,?,?,?,?,?,?,?,?)`,
		f.ID, f.Kind, f.MemoryID, f.OtherID, string(body), f.Actor, f.At, f.ResolvedAt, f.Resolution)
	return err
}

// closeSplitsOfTx closes every open mark of memory id at now with how it was settled. A mark is not closed before it was made:
// a late write has a time of its own.
func closeSplitsOfTx(tx *sql.Tx, id, how string, now int64) error {
	return closeMarksTx(tx, `memory_id=?`, id, how, now)
}

// closeSplitTx closes the open mark flag with how.
func closeSplitTx(tx *sql.Tx, flag, how string, now int64) error {
	return closeMarksTx(tx, `id=?`, flag, how, now)
}

// closeMarksTx closes the open marks where cond holds of arg, and has the change of tx keep those it is to open again when it is
// undone (NoteClosed).
func closeMarksTx(tx *sql.Tx, cond, arg, how string, now int64) error {
	rows, err := tx.Query(`UPDATE audit_flags SET resolved_at=MAX(at,?), resolution=? WHERE kind=? AND `+cond+` AND resolved_at=0 RETURNING id`, now, how, FlagSplit, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	cs := changeOf(tx)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if cs != nil && slices.Contains([]string{splitMerged, splitKept, splitSame, StateSuperseded, StateRemoved}, how) {
			cs.closed = append(cs.closed, closedMark{id, how})
		}
	}
	return rows.Err()
}

// saidTx says whether the text of version n of memory id is one line e said. A revert says none: it brings back that of another
// line.
func saidTx(tx *sql.Tx, e LedgerEntry, id string, n int) (bool, error) {
	if e.RevertOf != "" {
		return false, nil
	}
	return leftTextTx(tx, e, id, n)
}

// leftTextTx says whether line e wrote the text of version n of memory id there, one of its own or one it brought back.
func leftTextTx(tx *sql.Tx, e LedgerEntry, id string, n int) (bool, error) {
	if !slices.Contains(lineMemories(e), id) {
		return false, nil
	}
	vs, err := historyTx(tx, id)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == n })
	return i >= 0 && wroteText(e, id, vs[textSince(vs, i)].Version), nil
}

// closeUndoneSplitsTx closes, once the undo of lines is written, the marks it settles: those whose losing text one of them wrote,
// whichever line has them, and those the lines left (NoteSplits) whose losing text is a current value again. Left open, one of
// the first would have a later merge bring back what was undone. One of the second whose text did not come back stays open:
// nothing else tells of that text. What the lines did to marks themselves goes back first (turnSplitsTx).
func closeUndoneSplitsTx(tx *sql.Tx, lines []LedgerEntry, now int64) error {
	for _, e := range lines {
		if err := turnSplitsTx(tx, e, now); err != nil {
			return err
		}
	}
	marks, err := openSplitsTx(tx, "")
	if err != nil {
		return err
	}
	for _, m := range marks {
		for _, e := range lines {
			if settled, err := m.undoneTx(tx, e); unreadable(err) {
				continue
			} else if err != nil {
				return err
			} else if !settled {
				continue
			}
			if err := closeSplitTx(tx, m.ID, splitReverted, now); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// undoneTx says whether the undo of line e, written already, settles the mark (closeUndoneSplitsTx).
func (m splitMark) undoneTx(tx *sql.Tx, e LedgerEntry) (bool, error) {
	if said, err := saidTx(tx, e, m.holder(), m.Lost); err != nil || said {
		return said, err
	}
	if left, _ := e.Notes[NoteSplits].([]any); !slices.Contains(left, any(m.ID)) {
		return false, nil
	}
	return m.standsTx(tx)
}

// closeSaidSplitsTx closes the marks of m, a current memory, whose losing text is the one m has now: nothing is lost any more.
func closeSaidSplitsTx(tx *sql.Tx, m Memory, now int64) error {
	marks, err := openSplitsTx(tx, ` AND memory_id=?`, m.ID)
	if err != nil {
		return err
	}
	for _, mark := range marks {
		if lost, ok, err := versionSnapshotTx(tx, mark.holder(), mark.Lost); unreadable(err) {
			continue
		} else if err != nil {
			return err
		} else if ok && SameText(ContentOf(lost), ContentOf(m)) {
			if err := closeSplitTx(tx, mark.ID, splitSame, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// closeSeenSplitsTx closes the marks of memory id that the writer of tx was shown, once it changed the text or said that it
// holds: an app reads the memory as it is now, so all of them, and a late write those it says (Late.Splits). Any other write
// closes none.
func (s *Store) closeSeenSplitsTx(tx *sql.Tx, id, how string) error {
	now := s.recordedAt(s.nowMs())
	if s.Guarded {
		return closeSplitsOfTx(tx, id, how, now)
	}
	l := s.late(tx)
	if l == nil || len(l.Splits) == 0 {
		return nil
	}
	marks, err := openSplitsTx(tx, ` AND memory_id=?`, id)
	if err != nil {
		return err
	}
	for _, m := range marks {
		if slices.Contains(l.Splits, m.ID) {
			if err := closeSplitTx(tx, m.ID, how, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// continueSplitsTx closes the marks whose losing text, in the history of one of holders, is the text seen the writer went on
// from: what it wrote stands for that text now. It gives the common text of the first of them, for the mark that takes its
// place, nil when there is none, and the ids of those closed.
func (s *Store) continueSplitsTx(tx *sql.Tx, holders []string, seen Content) (from *splitNote, closed []string, err error) {
	marks, err := openSplitsTx(tx, "")
	if err != nil {
		return nil, nil, err
	}
	for _, m := range slices.Backward(marks) {
		if !slices.Contains(holders, m.holder()) {
			continue
		}
		lost, err := otherTextTx(tx, m.holder(), m.Lost)
		if err != nil {
			return nil, nil, err
		}
		// 다시 저장해 진 글은 모두가 본 공통 글일 수 있다. 그 글이 말해지기 전에 쓴 것은 그것을 이어 쓴 것이 아니다.
		if !SameText(Content{Title: lost.Title, Body: lost.Body}, seen) || lost.At > s.nowMs() {
			continue
		}
		if err := closeSplitTx(tx, m.ID, splitContinued, s.recordedAt(s.nowMs())); err != nil {
			return nil, nil, err
		}
		closed = append(closed, m.ID)
		if from == nil {
			from = &splitNote{Base: m.Base, BaseOf: m.BaseOf}
		}
	}
	return from, closed, nil
}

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
				if c := ContentOf(v.Memory); (v.Action == actionSplitLost) == lost && SameText(c, seen.Content) {
					return splitNote{Base: v.Version, BaseOf: id}, c, nil
				}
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
