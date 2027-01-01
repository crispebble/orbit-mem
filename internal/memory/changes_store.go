package memory

// 「바뀐 것」을 읽고 본 곳을 남기는 저장 함수. 무엇을 고를지는 PickChanges가 정하고,
// 여기는 원장·기억을 읽어 건네고 보는 곳별 표시를 meta에 남기기만 한다. 표 하나를 더하지 않는다: 본 표시는 판 8 안의 meta 줄이다.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// ChangeSeen is how far a place that shows the changes (one viewer: the host of a person's session) has told
// them: Row is the newest ledger row told, Session the session that told them (its own changes are not told to
// the next one: the person watched them), Report says the schema 8 migration's report was told.
type ChangeSeen struct {
	Row     int64  `json:"row"`
	Session string `json:"session,omitempty"`
	Report  bool   `json:"report,omitempty"`
}

const metaChangeSeen = "notice.changes_seen:"

// ChangeSeenOf reads the mark of viewer, false when it has none yet.
func (s *Store) ChangeSeenOf(viewer string) (ChangeSeen, bool) {
	var c ChangeSeen
	raw := s.StateMeta(metaChangeSeen + viewer)
	if raw == "" || json.Unmarshal([]byte(raw), &c) != nil {
		return ChangeSeen{}, false
	}
	return c, true
}

// SetChangeSeen keeps the mark of viewer, in one write transaction (the read, the comparison and the write do not
// let another connection in between). A mark never moves back: a slower session start that read the ledger
// earlier does not undo a newer one's row and session. Report is the OR of both: once told, always told.
func (s *Store) SetChangeSeen(viewer string, c ChangeSeen) error {
	return s.stateTx(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, metaChangeSeen+viewer).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var old ChangeSeen
		if raw != "" && json.Unmarshal([]byte(raw), &old) == nil {
			if old.Row > c.Row {
				old.Report = old.Report || c.Report
				c = old
			} else {
				c.Report = c.Report || old.Report
			}
		}
		b, _ := json.Marshal(c)
		_, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaChangeSeen+viewer, string(b))
		return err
	})
}

// ChangesView is what a viewer's session start tells: the lines to tell (all of them, newest first, the caller
// shows the first few), the ledger row to keep as told once they are shown, and the migration's report when it
// was not told to this viewer yet.
type ChangesView struct {
	Lines  []ChangeLine
	Head   int64
	Report *Schema8Report
}

// ChangesFor reads the changes viewer has not been told (PickChanges, without the session of its last session
// start). A viewer with no mark has been told nothing: it hears of the changes since the schema 8 migration when
// the database was migrated (its report is part of the first notice), else of none (it starts from now). A store
// OpenAhead opened reads all of it from the replica, Head too: only what the server has is told.
func (s *Store) ChangesFor(viewer string) (ChangesView, error) {
	s = s.replica()
	head, err := s.ledgerHead()
	if err != nil {
		return ChangesView{}, err
	}
	seen, marked := s.ChangeSeenOf(viewer)
	rep, migrated := s.Schema8ReportOf()
	migrated = migrated && rep.Moved() // 비어 있던 DB의 이전은 알릴 것이 없다
	from := seen.Row
	if !marked {
		from = head
		if migrated {
			from = 0
		}
	}
	entries, top, err := s.ledgerAfterRow(from)
	if err != nil {
		return ChangesView{}, err
	}
	view := ChangesView{Head: max(head, top)}
	if migrated && !seen.Report {
		view.Report = &rep
	}
	view.Lines, err = s.pick(entries, PickOptions{ExcludeSession: seen.Session})
	return view, err
}

// MarkLedgerRow is the session mark kind that keeps the ledger row a session's bundle was made at ("r" and the row
// as an id): the changes after it are what the request hook tells the session.
const MarkLedgerRow = "ledger_row"

// LedgerHead is the newest row of the ledger, 0 when it is empty. In a file that shows writes not sent yet (MarkAhead)
// it is the last row the file was copied with.
func (s *Store) LedgerHead() (int64, error) { return s.ledgerHead() }

// MarkSessionLedgerRow keeps that the session's bundle was made when the ledger stood at row.
func (s *Store) MarkSessionLedgerRow(host, session string, row int64) error {
	return s.MarkSession(host, session, MarkLedgerRow, "r"+strconv.FormatInt(row, 10))
}

// SessionLedgerRow is the ledger row the session's bundle was made at, false for a session that has none (one
// whose bundle was made before this was kept).
func (s *Store) SessionLedgerRow(host, session string) (int64, bool) {
	best, found := int64(0), false
	for mark := range s.SessionMarks(host, session, MarkLedgerRow) {
		n, err := strconv.ParseInt(strings.TrimPrefix(mark, "r"), 10, 64)
		if err != nil {
			continue
		}
		if !found || n < best {
			best, found = n, true
		}
	}
	return best, found
}

// sessionEntries are the ledger lines made since the session's bundle: after its ledger row, else after its time.
//
// from is when the session started by another store (CoreChangesAcross), for a store that has no bundle of it.
func (s *Store) sessionEntries(host, session string, from int64) ([]LedgerEntry, error) {
	if row, ok := s.SessionLedgerRow(host, session); ok {
		entries, _, err := s.ledgerAfterRow(row)
		return entries, err
	}
	if at := s.SessionBundleAt(host, session); at != 0 {
		from = at
	}
	return s.ledgerAfterAt(from)
}

// LedgerRowBefore is the ledger row just before the first line made after at (Unix ms): the head when none was. A
// bundle of a session that had started at at is kept with this row, so the changes since the start stay news.
func (s *Store) LedgerRowBefore(at int64) (int64, error) {
	var first sql.NullInt64
	if err := s.db.QueryRow(`SELECT MIN(rowid) FROM ledger WHERE at>? AND `+copiedLedger, at).Scan(&first); err != nil || !first.Valid {
		if err != nil {
			return 0, err
		}
		return s.ledgerHead()
	}
	return first.Int64 - 1, nil
}

// CoreChangesSince reads the changes of the always-on core that other sessions made since the bundle of the
// session, except the ones in told: what the request hook tells the session once (PickChanges with CoreOnly).
func (s *Store) CoreChangesSince(host, session string, told map[string]bool) ([]ChangeLine, error) {
	return s.CoreChangesAcross(host, session, 0, told)
}

// CoreChangesAcross is CoreChangesSince of a session that reads two stores. A memory a change touched that s no
// longer has is read from beside, where it was moved, and from is when the session started (Unix ms), for a store
// that has no bundle of it. A store OpenAhead opened, s or one of beside, is read from its replica: only what the server
// has is told.
func (s *Store) CoreChangesAcross(host, session string, from int64, told map[string]bool, beside ...*Store) ([]ChangeLine, error) {
	s = s.replica()
	others := make([]*Store, len(beside)) // 부른 쪽의 조각은 그대로 둔다
	for i, b := range beside {
		others[i] = b.replica()
	}
	entries, err := s.sessionEntries(host, session, from)
	if err != nil {
		return nil, err
	}
	return s.pick(entries, PickOptions{ExcludeSession: session, CoreOnly: true, Told: told, beside: others})
}

// TouchedBySession lists the memories the changes of the session touched since it started: the time of its bundle,
// which a rebuild keeps. Not its ledger row, which a rebuild moves to now: what the session saved before is still
// its own.
func (s *Store) TouchedBySession(host, session string) (map[string]bool, error) {
	return s.TouchedBySessionFrom(host, session, 0)
}

// TouchedBySessionFrom is TouchedBySession of a session that started at from (Unix ms) by another store.
func (s *Store) TouchedBySessionFrom(host, session string, from int64) (map[string]bool, error) {
	out := map[string]bool{}
	if session == "" {
		return out, nil
	}
	if from == 0 {
		from = s.SessionBundleAt(host, session)
	}
	entries, err := s.ledgerAfterAt(from - 1) // 묶음과 같은 밀리초의 저장도 센다
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Session == session {
			for _, id := range e.Targets {
				out[id] = true
			}
		}
	}
	return out, nil
}

func (s *Store) ledgerHead() (int64, error) {
	var head int64
	err := s.db.QueryRow(`SELECT COALESCE(MAX(rowid),0) FROM ledger WHERE ` + copiedLedger).Scan(&head)
	return head, err
}

// ledgerAfterRow reads the ledger lines after row, oldest first, and the newest row read.
func (s *Store) ledgerAfterRow(row int64) ([]LedgerEntry, int64, error) {
	rows, err := s.db.Query(`SELECT `+ledgerCols+`, rowid FROM ledger WHERE rowid>? ORDER BY rowid`, row)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []LedgerEntry
	top := row
	for rows.Next() {
		var rowid int64
		e, err := scanLedgerWith(rows, &rowid)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, e)
		top = max(top, rowid)
	}
	return out, top, rows.Err()
}

// ledgerAfterAt reads the ledger lines made after at (ms), oldest first.
func (s *Store) ledgerAfterAt(at int64) ([]LedgerEntry, error) {
	rows, err := s.db.Query(`SELECT `+ledgerCols+` FROM ledger WHERE at>? ORDER BY rowid`, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerEntry
	for rows.Next() {
		e, err := scanLedger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// metaAheadLedger is the meta key of a file made to show writes not sent yet (OpenAhead): the last ledger row it was
// copied with. The lines after it are those writes; the replica will have other lines under the same rows.
const metaAheadLedger = "ahead.ledger"

// copiedLedger는 원장에서 복사해 온 줄만 남기는 조건이다. 값이 없는 보통의 파일에서는 모든 줄이다. 원장의 끝(LedgerHead,
// LedgerRowBefore)에 건다: 세션의 묶음은 미리 본 파일의 기억으로 만들므로, 사본이 그보다 새로우면 그 뒤의 줄은 세션이 아직
// 보지 못한 것이다.
const copiedLedger = `rowid <= COALESCE((SELECT CAST(value AS INTEGER) FROM meta WHERE key='` + metaAheadLedger + `'), 9223372036854775807)`

// MarkAhead marks a file just copied from a replica: the ledger ends here as far as the server knows. Call it before
// running the writes not sent yet on the file. A file marked already keeps its mark.
func (s *Store) MarkAhead() error {
	return s.inTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta(key,value) SELECT ?, COALESCE(MAX(rowid),0) FROM ledger WHERE true ON CONFLICT(key) DO NOTHING`, metaAheadLedger)
		return err
	})
}

type unsentIDs struct {
	sync.Mutex
	ids   map[string]bool // nil이면 아직 읽지 않았다
	lines []LedgerEntry
}

// Unsent says whether a write not sent yet (MarkAhead) made, changed, linked or undid the memory or change id, or is
// the change itself. It is false in every other file. The lines are read at the first call and kept: writes run on the
// file later are not seen by this Store. A read that fails answers false and is tried again at the next call.
func (s *Store) Unsent(id string) bool {
	s.unsent.Lock()
	defer s.unsent.Unlock()
	return s.readUnsentLocked() && s.unsent.ids[id]
}

// UnsentChanges are the ids of the changes not sent yet that are about id (Unsent): the server gives its lines of them the
// same ids.
func (s *Store) UnsentChanges(id string) (changes []string) {
	s.unsent.Lock()
	defer s.unsent.Unlock()
	if !s.readUnsentLocked() {
		return nil
	}
	for _, e := range s.unsent.lines {
		if touchedBy([]LedgerEntry{e})[id] {
			changes = append(changes, e.ID)
		}
	}
	return changes
}

// readUnsentLocked reads the lines of the writes not sent yet once; false when they cannot be read.
func (s *Store) readUnsentLocked() bool {
	if s.unsent.ids == nil {
		lines, err := ledgerLinesTx(s.db, `rowid > (SELECT CAST(value AS INTEGER) FROM meta WHERE key=?)`, metaAheadLedger) // 값이 없으면 없다
		if err != nil {
			return false
		}
		s.unsent.ids, s.unsent.lines = touchedBy(lines), lines
	}
	return true
}

// touchedBy are the ids the lines are about: the lines themselves, the ones they undo and the memories they touched
// (Targets holds the ones made, changed and linked).
func touchedBy(lines []LedgerEntry) map[string]bool {
	out := map[string]bool{}
	add := func(ids ...string) {
		for _, id := range ids {
			if id != "" {
				out[id] = true
			}
		}
	}
	for _, e := range lines {
		add(e.ID, e.RevertOf)
		add(e.Targets...)
	}
	return out
}

// pick is PickChanges of entries, with what it needs read from the store.
func (s *Store) pick(entries []LedgerEntry, o PickOptions) ([]ChangeLine, error) {
	now := s.memoriesOf(entries, o)
	if !o.CoreOnly { // 핵심은 앱이 바꾸지 못한다(keepGuarded)
		var err error
		if o.earlier, err = s.appTook(entries, now); err != nil {
			return nil, err
		}
	}
	lines := PickChanges(entries, now, o)
	return lines, s.setRows(lines)
}

// setRows fills ChangeLine.Row.
func (s *Store) setRows(lines []ChangeLine) error {
	if len(lines) == 0 {
		return nil
	}
	ids := make([]string, len(lines))
	for i, l := range lines {
		ids[i] = l.ChangeID
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT id, rowid FROM ledger WHERE id IN (SELECT value FROM json_each(?))`, string(b))
	if err != nil {
		return err
	}
	defer rows.Close()
	at := map[string]int64{}
	for rows.Next() {
		var id string
		var row int64
		if err := rows.Scan(&id, &row); err != nil {
			return err
		}
		at[id] = row
	}
	for i := range lines {
		lines[i].Row = at[lines[i].ChangeID]
	}
	return rows.Err()
}

// SplitNews is one open mark of a split text as a session start tells it.
type SplitNews struct {
	// ID is the mark, Memory and Title the memory that holds the current text.
	ID, Memory, Title string
	// Change is the change that left the mark, the id memory_revert takes; "" when its line cannot be found.
	Change string
	// At is when the current text was written (Unix ms).
	At int64
	// Later says that the current text is not older than the lost one: a text of a source that is not believed loses even
	// when it is the later one, and the other way round.
	Later bool
	// Held says that the memory is held for review: its title is not to be put into a session.
	Held bool
	// Trust is Memory.Trust: a title of a memory not to be believed is told as such.
	Trust string
	// Merges says that a cleanup may put the two texts together: the material of one has only such marks.
	Merges bool
}

// SplitNews are all the open marks of split texts the server has, newest first: a store OpenAhead opened reads its replica.
func (s *Store) SplitNews() ([]SplitNews, error) {
	s = s.replica()
	marks, err := openSplitsTx(s.db, "")
	if err != nil {
		return nil, err
	}
	merges := map[string]bool{}
	_ = s.eachMergeable(nil, func(_ *sql.Tx, c splitCandidate) (bool, error) { // 읽지 못한 표시는 합치지 못하는 것으로 둔다
		merges[c.Split] = true
		return true, nil
	})
	var out []SplitNews
	for _, mark := range marks {
		m, err := getTx(s.db, mark.MemoryID)
		if err != nil {
			return nil, err
		}
		trust, err := memoryTrustTx(s.db, m.ID)
		if err != nil {
			return nil, err
		}
		now, err := otherTextTx(s.db, m.ID, m.Version)
		if err != nil {
			return nil, err
		}
		lost, err := lostTextTx(s.db, mark)
		if err != nil {
			return nil, err
		}
		one := SplitNews{ID: mark.ID, Memory: m.ID, Title: m.Title, At: now.At, Later: now.At >= lost.At, Held: m.HeldForReview(s.Now()), Trust: trust, Merges: merges[mark.ID]}
		lines, err := ledgerLinesTx(s.db, `notes LIKE ?`, `%"`+mark.ID+`"%`)
		if err != nil {
			return nil, err
		}
		for _, e := range lines { // 새것부터다
			if left, _ := e.Notes[NoteSplits].([]any); slices.Contains(left, any(mark.ID)) {
				one.Change = e.ID
				break
			}
		}
		out = append(out, one)
	}
	return out, nil
}

// appTook reads the ledger lines from before entries, oldest first, of the memories of now that an app had taken the
// user's words from by then (wordsUntil).
func (s *Store) appTook(entries []LedgerEntry, now map[string]Memory) ([]LedgerEntry, error) {
	var ids []string
	for id, m := range now {
		if !hasUserWords(m) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	const before = `rowid < (SELECT rowid FROM ledger WHERE id=?) AND EXISTS (SELECT 1 FROM json_each(targets) WHERE value IN (SELECT value FROM json_each(?)))`
	read := func(ids []string, cond string) ([]LedgerEntry, error) {
		b, _ := json.Marshal(ids)
		return ledgerLinesTx(s.db, before+cond, entries[0].ID, string(b))
	}
	lines, err := read(ids, ` AND before LIKE '%"sourcesGone":%' AND (before LIKE '%"app":true%' OR before LIKE '%"lowered":%')`)
	if err != nil {
		return nil, err
	}
	var took []string
	for _, e := range lines {
		for _, g := range e.Before.SourcesGone {
			if slices.Contains(ids, g.MemoryID) {
				took = append(took, g.MemoryID)
			}
		}
	}
	if len(took) == 0 {
		return nil, nil
	}
	lines, err = read(uniq(took), "")
	slices.Reverse(lines)
	return lines, err
}

// cannotPin says a change of this kind never puts a memory into the core, whatever it was before: only these are left
// unread under CoreOnly. Anything else may (a save of a title again with pin, a replacement, a merge, a restore, a
// revert of an unpin), and when it is not known the memory is read.
func cannotPin(kind string) bool {
	switch kind {
	case ChangeLink, ChangeUnlink, ChangeReviewed, ChangeExpire, ChangeMapMove, ChangeProductRename, ChangeUpdate, ChangeRemove, ChangeUnpin:
		return true
	}
	return false
}

// memoriesOf reads, as they are now, the memories the lines of entries that o would tell touch. A change that is
// not tellable, is of the session o leaves out, or was already told is not read at all, and with CoreOnly a memory
// is left unread only when its change kind cannot put it there (cannotPin) and the change held no core memory at
// all (a memory that moves to the topic of a core memory takes its place).
// One that cannot be read (forgotten) is left out, and PickChanges leaves its line out.
func (s *Store) memoriesOf(entries []LedgerEntry, o PickOptions) map[string]Memory {
	out := map[string]Memory{}
	read := func(id string) {
		if _, ok := out[id]; ok {
			return
		}
		m, err := s.Get(id)
		for _, b := range o.beside {
			if errors.Is(err, ErrNotFound) {
				m, err = b.Get(id)
			}
		}
		if err == nil {
			out[id] = m
		}
	}
	for _, e := range entries {
		if !tellableChange(e) || o.Told[e.ID] || (o.ExcludeSession != "" && e.Session == o.ExcludeSession) {
			continue
		}
		if !o.CoreOnly {
			for _, id := range e.Targets {
				read(id)
			}
			continue
		}
		// 핵심 자리를 가진 기억이 이 변경에 하나라도 있으면 다른 기억이 그 자리를 이을 수 있다(주제를 옮기면 pin을 잇는다).
		inCore := slices.ContainsFunc(e.Before.Memories, func(b Memory) bool { return b.Pinned })
		for _, b := range e.Before.Memories {
			if b.Pinned || inCore || !cannotPin(e.ProposalKind) {
				read(b.ID)
			}
		}
		for _, id := range e.Before.Created {
			read(id)
		}
		for _, d := range pinDropsOf(e.Notes) {
			read(d.Memory)
			if d.Heir != "" {
				read(d.Heir)
			}
		}
	}
	return out
}

// DefaultNudgeInterval is how many requests of a person pass between two lines that ask the session to keep what
// is worth keeping (명세 12절).
const DefaultNudgeInterval = 10

const metaNudgeInterval = "nudge.interval"

// NudgeInterval is the setting nudgeInterval, kept in the store (계획 P-12): DefaultNudgeInterval when never set, 0
// when the line is off.
func (s *Store) NudgeInterval() int {
	raw := s.Meta(metaNudgeInterval)
	if raw == "" {
		return DefaultNudgeInterval
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return DefaultNudgeInterval
	}
	return n
}

// SetNudgeInterval keeps nudgeInterval: 0 turns the line off, a negative value is refused.
func (s *Store) SetNudgeInterval(n int) error {
	if n < 0 {
		return ErrInvalid
	}
	return s.SetMeta(metaNudgeInterval, strconv.Itoa(n))
}

// HaveUserWords says, of ids, which memories have the user's own words (a source of kind quote) as a source.
func (s *Store) HaveUserWords(ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	b, _ := json.Marshal(ids)
	rows, err := s.db.Query(`SELECT DISTINCT memory_id FROM sources WHERE kind=? AND memory_id IN (SELECT value FROM json_each(?))`, SourceQuote, string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
