package memory

import (
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 기억끼리의 명시 연결. 연결은 방향이 없고 양 끝을 id 순(a < b)으로 둔다.
// 떼어도 지우지 않고 뗀 때·뗀 쪽·사유를 남긴다. 연결을 바꿔도 기억의 판은 그대로다.
//
// 늦은 쓰기(late.go)에서는 나중에 잇거나 뗀 쪽을 따른다. 기억의 내용을 견주는 것으로는 연결이 그새 바뀐 것을 알 수 없어, 잇는
// 자리와 떼는 자리(linkTx, unlinkTx, relivenTx)가 저마다 linkedSinceTx에 묻는다. memory_links를 바꾸는 것은 이 셋뿐이다.

// LinkRelated is the one link kind so far: "this memory is related to that one".
const LinkRelated = "related"

// Who made or removed a link.
const (
	LinkOriginAI          = "ai"           // AI가 memory_save·memory_update로
	LinkOriginRetro       = "retro"        // 승인한 회고 제안
	LinkOriginUser        = "user"         // 사용자가 화면에서
	LinkOriginRetroRevert = "retro_revert" // 원장 되돌리기(뗀 쪽으로만)
)

// LinkOrigins are the origins a link can be made by.
var LinkOrigins = []string{LinkOriginAI, LinkOriginRetro, LinkOriginUser}

// Event kinds for links.
const (
	EventMemoryLinked   = "memory.linked"
	EventMemoryUnlinked = "memory.unlinked"
)

const linksSchema = `
CREATE TABLE IF NOT EXISTS memory_links (
  id TEXT PRIMARY KEY, a TEXT NOT NULL, b TEXT NOT NULL, kind TEXT NOT NULL, note TEXT NOT NULL DEFAULT '',
  origin TEXT NOT NULL, origin_ref TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
  removed_at INTEGER NOT NULL DEFAULT 0, removed_origin TEXT NOT NULL DEFAULT '', removed_reason TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS memory_links_live ON memory_links(a, b, kind) WHERE removed_at = 0;
CREATE INDEX IF NOT EXISTS memory_links_b ON memory_links(b) WHERE removed_at = 0;
`

// Link is one stored link between two memories.
type Link struct {
	ID        string `json:"id"`
	A         string `json:"a"`
	B         string `json:"b"`
	Kind      string `json:"kind"`
	Note      string `json:"note,omitempty"`
	Origin    string `json:"origin"`
	OriginRef string `json:"originRef,omitempty"`
	CreatedAt int64  `json:"createdAt"`
}

// MemoryLink is a live link seen from one of its memories.
type MemoryLink struct {
	ID       string `json:"id"`
	MemoryID string `json:"memoryId"` // 상대 기억
	Kind     string `json:"kind"`
	Note     string `json:"note,omitempty"`
	Origin   string `json:"origin"`
	At       int64  `json:"at"`
}

// LinkInput asks for a link between From and To.
type LinkInput struct {
	From, To  string
	Kind      string // 비우면 related
	Note      string
	Origin    string
	OriginRef string // AI면 세션, 회고면 제안 id
	// Who is the writer: the link is one change with its own ledger line (ChangeLink) that keeps who made it, in
	// which session and host. Empty is the person.
	Who Who
}

func pair(x, y string) (string, string) {
	if x < y {
		return x, y
	}
	return y, x
}

const linkCols = `id,a,b,kind,note,origin,origin_ref,created_at`

func scanLink(row interface{ Scan(...any) error }) (Link, error) {
	var l Link
	err := row.Scan(&l.ID, &l.A, &l.B, &l.Kind, &l.Note, &l.Origin, &l.OriginRef, &l.CreatedAt)
	return l, err
}

// Link links two memories, as one change with its ledger line: reverting
// the line removes the link. A live link of the same pair is returned as is (created=false) and writes nothing.
// A writer whose channel may not edit (the web page) gets ErrNotAllowed.
func (s *Store) Link(in LinkInput) (Link, bool, error) {
	if _, err := checkWrite(in.Who, OpEdit, ""); err != nil {
		return Link{}, false, err
	}
	if err := in.check(); err != nil {
		return Link{}, false, err
	}
	var l Link
	var created bool
	err := s.inTx(func(tx *sql.Tx) (err error) {
		l, created, err = s.linkChangeTx(tx, in)
		return err
	})
	if err != nil {
		return Link{}, false, err
	}
	if !created {
		return l, false, nil
	}
	s.recordLinked([]Link{l})
	return l, true, nil
}

// check refuses a link Link would not make, whatever memories there are, and fills in its kind.
func (in *LinkInput) check() error {
	if in.Kind == "" {
		in.Kind = LinkRelated
	}
	if in.Kind != LinkRelated || !contains(LinkOrigins, in.Origin) {
		return i18n.Errorf("memory.err.link_kind_origin", ErrInvalid, LinkRelated)
	}
	if in.From == "" || in.To == "" {
		return i18n.Errorf("memory.err.link_empty", ErrInvalid)
	}
	if in.From == in.To {
		return i18n.Errorf("memory.err.link_self", ErrInvalid)
	}
	// 쪽지는 기억과 함께 보이는 글이다: 기억과 같은 입구 검사를 거친다.
	return ScreenEntry([]string{in.Note}, nil)
}

// linkChangeTx makes the link of in in tx as one change with its own ledger line, unless the two are linked already.
func (s *Store) linkChangeTx(tx *sql.Tx, in LinkInput) (Link, bool, error) {
	cs := beginChange(tx)
	defer cs.close(tx)
	l, created, err := linkTx(tx, in, s.nowMs())
	if err != nil || !created {
		return l, false, err
	}
	_, err = s.finishChangeTx(tx, cs, Change{Kind: ChangeLink, Basis: "연결 " + l.A + " — " + l.B}, in.Who)
	return l, true, err
}

// LinkSaved links memory id with the memories of link by an AI's hand, for a save whose idempotency key was applied before:
// the links of this call, all or none. Each is a change of its own, as Link makes it; a pair linked already and a link to id
// itself make none. A writer whose channel may not edit gets ErrNotAllowed.
func (s *Store) LinkSaved(id string, link []LinkTo, who Who) error {
	if _, err := checkWrite(who, OpEdit, ""); err != nil {
		return err
	}
	if len(link) == 0 {
		return nil
	}
	var made []Link
	err := s.inTx(func(tx *sql.Tx) (err error) {
		made, err = s.linkEachTx(tx, linksFrom(id, link, who))
		return err
	})
	if err != nil {
		return err
	}
	s.recordLinked(made)
	return nil
}

// linksFrom are the links of memory id with the memories of link, leaving out id itself (a save that merged into the memory
// it links to).
func linksFrom(id string, link []LinkTo, who Who) []LinkInput {
	var out []LinkInput
	for _, l := range link {
		if l.ID != id {
			out = append(out, LinkInput{From: id, To: l.ID, Note: l.Note, Origin: LinkOriginAI, Who: who})
		}
	}
	return out
}

// linkEachTx is linkChangeTx of each of in, and gives the links it made.
func (s *Store) linkEachTx(tx *sql.Tx, in []LinkInput) ([]Link, error) {
	var made []Link
	for _, one := range in {
		if err := one.check(); err != nil {
			return nil, err
		}
		if l, created, err := s.linkChangeTx(tx, one); err != nil {
			return nil, err
		} else if created {
			made = append(made, l)
		}
	}
	return made, nil
}

// recordLinked records that the links were made, after the commit.
func (s *Store) recordLinked(links []Link) {
	for _, l := range links {
		_ = s.RecordEvent(Event{Kind: EventMemoryLinked}, map[string]any{"linkId": l.ID, "a": l.A, "b": l.B, "origin": l.Origin})
	}
}

// linkTx makes the link of in (checked by Link) in tx, at now, unless the two memories are linked already (then it
// gives that link and false) or a late write comes after the pair was unlinked later than now (linkedSinceTx; then it gives
// no link and false). In a transaction that collects a change (beginChange) the link is kept as made by it,
// so undoing the change removes it (revert.go).
func linkTx(tx *sql.Tx, in LinkInput, now int64) (Link, bool, error) {
	if in.Kind == "" {
		in.Kind = LinkRelated
	}
	for _, id := range []string{in.From, in.To} {
		if _, err := getTx(tx, id); err != nil {
			return Link{}, false, err
		}
	}
	a, b := pair(in.From, in.To)
	l, err := scanLink(tx.QueryRow(`SELECT `+linkCols+` FROM memory_links WHERE a=? AND b=? AND kind=? AND removed_at=0`, a, b, in.Kind))
	if err == nil {
		return l, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Link{}, false, err
	}
	if later, err := linkedSinceTx(tx, a, b, in.Kind, "", now); err != nil || later {
		return Link{}, false, err
	}
	l = Link{ID: NewID("l-"), A: a, B: b, Kind: in.Kind, Note: ClipRunes(MaskSecrets(in.Note), 300), Origin: in.Origin,
		OriginRef: in.OriginRef, CreatedAt: now}
	if _, err := tx.Exec(`INSERT INTO memory_links(`+linkCols+`) VALUES(?,?,?,?,?,?,?,?)`,
		l.ID, l.A, l.B, l.Kind, l.Note, l.Origin, l.OriginRef, l.CreatedAt); err != nil {
		return Link{}, false, err
	}
	if cs := changeOf(tx); cs != nil {
		cs.links = append(cs.links, l.ID)
		cs.linkEnds = append(cs.linkEnds, l.A, l.B)
	}
	lateOf(tx).relinked(l.ID)
	return l, true, nil
}

// unlinkTx removes the live link l in tx, at now, as a part of the change tx collects. removed is false when a late write
// comes after the pair was linked later than now (linkedSinceTx): the link stays.
func unlinkTx(tx *sql.Tx, l Link, origin, reason string, now int64) (removed bool, err error) {
	if later, err := linkedSinceTx(tx, l.A, l.B, l.Kind, l.ID, now); err != nil || later {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE memory_links SET removed_at=?, removed_origin=?, removed_reason=? WHERE id=?`,
		now, origin, ClipRunes(MaskSecrets(reason), 300), l.ID); err != nil {
		return false, err
	}
	if cs := changeOf(tx); cs != nil {
		cs.linksGone = append(cs.linksGone, l.ID)
		cs.linkEnds = append(cs.linkEnds, l.A, l.B)
	}
	lateOf(tx).relinked(l.ID)
	return true, nil
}

// relivenTx brings the removed link id back in tx, at now, as a part of the change tx collects, unless a late write comes
// after the pair was unlinked later than now (linkedSinceTx).
func relivenTx(tx *sql.Tx, id string, now int64) error {
	l, err := scanLink(tx.QueryRow(`SELECT `+linkCols+` FROM memory_links WHERE id=?`, id))
	if err != nil {
		return err
	}
	if later, err := linkedSinceTx(tx, l.A, l.B, l.Kind, "", now); err != nil || later {
		return err
	}
	if _, err := tx.Exec(`UPDATE memory_links SET removed_at=0, removed_origin='', removed_reason='' WHERE id=?`, id); err != nil {
		return err
	}
	if cs := changeOf(tx); cs != nil {
		cs.links = append(cs.links, id)
		cs.linkEnds = append(cs.linkEnds, l.A, l.B)
	}
	lateOf(tx).relinked(id)
	return nil
}

// linkedSinceTx says whether someone else settled the link of memories a and b at now or later than it, so that the late
// write of tx, made at now, does not change it: linked them, when live names the link they have, else unlinked them. What
// the write itself did to the link does not count. For any other write it is false: that is the latest there is.
func linkedSinceTx(tx *sql.Tx, a, b, kind, live string, now int64) (bool, error) {
	l := lateOf(tx)
	if l == nil || l.First {
		return false, nil
	}
	if live != "" {
		at, err := linkedAtTx(tx, live)
		return at >= now && !slices.Contains(l.run.links, live), err
	}
	rows, err := tx.Query(`SELECT id FROM memory_links WHERE a=? AND b=? AND kind=? AND removed_at>=?`, a, b, kind, now)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	since := false
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		since = since || !slices.Contains(l.run.links, id)
	}
	return since, rows.Err()
}

// linkedAtTx is when the live link id was made, or last brought back: the row keeps only when it was made, the undo that
// brought it back is in the ledger.
func linkedAtTx(tx *sql.Tx, id string) (int64, error) {
	var at int64
	if err := tx.QueryRow(`SELECT created_at FROM memory_links WHERE id=?`, id).Scan(&at); err != nil {
		return 0, err
	}
	lines, err := ledgerLinesTx(tx, `before LIKE ?`, `%"`+id+`"%`)
	if err != nil {
		return 0, err
	}
	if i := slices.IndexFunc(lines, func(e LedgerEntry) bool { return slices.Contains(e.Before.Links, id) }); i >= 0 {
		at = max(at, lines[i].madeAt())
	}
	return at, nil
}

// Unlink removes the live link between two memories (keeping the row), by writer who, as one change with its
// ledger line (ChangeUnlink): reverting the line brings the link back. No link is not an error and writes nothing.
// A writer whose channel may not edit gets ErrNotAllowed, link or not.
func (s *Store) Unlink(x, y, origin, reason string, who Who) (bool, error) {
	if _, err := checkWrite(who, OpEdit, ""); err != nil {
		return false, err
	}
	a, b := pair(x, y)
	var id string
	err := s.db.QueryRow(`SELECT id FROM memory_links WHERE a=? AND b=? AND removed_at=0`, a, b).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.unlinkID(id, origin, reason, who)
}

// UnlinkID removes a live link by id (keeping the row), by the person, as Unlink does. An already removed or
// unknown link is not an error.
func (s *Store) UnlinkID(id, origin, reason string) (bool, error) {
	return s.unlinkID(id, origin, reason, Who{})
}

func (s *Store) unlinkID(id, origin, reason string, who Who) (bool, error) {
	removed := false
	err := s.inTx(func(tx *sql.Tx) error {
		l, err := scanLink(tx.QueryRow(`SELECT `+linkCols+` FROM memory_links WHERE id=? AND removed_at=0`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		cs := beginChange(tx)
		defer cs.close(tx)
		if removed, err = unlinkTx(tx, l, origin, reason, s.nowMs()); err != nil || !removed {
			return err
		}
		_, err = s.finishChangeTx(tx, cs, Change{Kind: ChangeUnlink, Basis: strings.TrimSpace("연결 뗌 " + l.A + " — " + l.B + "\n" + ClipRunes(MaskSecrets(reason), 300))}, who)
		return err
	})
	if err != nil || !removed {
		return false, err
	}
	_ = s.RecordEvent(Event{Kind: EventMemoryUnlinked}, map[string]any{"linkId": id, "origin": origin})
	return true, nil
}

// linked says whether two memories have a live link.
func (s *Store) linked(x, y string) (bool, error) {
	a, b := pair(x, y)
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM memory_links WHERE a=? AND b=? AND removed_at=0`, a, b).Scan(&n)
	return n > 0, err
}

// LinkByID reads a link, live or removed; ErrNotFound when there is none.
func (s *Store) LinkByID(id string) (Link, error) { return s.linkByID(id) }

// linkByID reads a link, live or removed.
func (s *Store) linkByID(id string) (Link, error) {
	l, err := scanLink(s.db.QueryRow(`SELECT `+linkCols+` FROM memory_links WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	return l, err
}

// LinksOf returns the live links of one memory, oldest first.
func (s *Store) LinksOf(id string) ([]MemoryLink, error) {
	rows, err := s.db.Query(`SELECT `+linkCols+` FROM memory_links WHERE (a=? OR b=?) AND removed_at=0 ORDER BY created_at, id`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemoryLink{}
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, err
		}
		other := l.B
		if l.B == id {
			other = l.A
		}
		out = append(out, MemoryLink{ID: l.ID, MemoryID: other, Kind: l.Kind, Note: l.Note, Origin: l.Origin, At: l.CreatedAt})
	}
	return out, rows.Err()
}

// Links returns every live link, oldest first.
func (s *Store) Links() ([]Link, error) {
	rows, err := s.db.Query(`SELECT ` + linkCols + ` FROM memory_links WHERE removed_at=0 ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Link
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// DeadLinkCount counts the live (not removed) links with a current memory at one end and a memory that is not
// current (superseded or removed) at the other, once per link whichever end is which.
// A link between two live or two dead memories is not counted. A forgotten memory is gone with its links, so
// it is not counted; a volatile memory past its days counts only once its state has become removed.
// It measures how late the dead memories were cut from the graph.
func (s *Store) DeadLinkCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM memory_links l
JOIN memories x ON x.id=l.a JOIN memories y ON y.id=l.b
WHERE l.removed_at=0
AND ((x.state=? AND y.state IN (?,?)) OR (y.state=? AND x.state IN (?,?)))`,
		StateCurrent, StateSuperseded, StateRemoved,
		StateCurrent, StateSuperseded, StateRemoved).Scan(&n)
	return n, err
}

// LinkTo is a link to make beside a save or an update: the memory the written one links to, and a note.
type LinkTo struct {
	ID   string
	Note string
}

// UnlinkOf is a link to remove beside an update: the memory at its other end, and why.
type UnlinkOf struct {
	ID     string
	Reason string
}

// relinkTx links and unlinks memory id with the memories of link and unlink, by an AI's hand (LinkOriginAI), in tx.
// In a transaction that collects a change (beginChange) the links are part of that change, so a save or an update
// and its links are one ledger line and reverting it takes the links too. A link to itself is skipped (a save that
// merged into the memory it names), a pair already linked and a pair not linked change nothing, nor does a late write to a
// pair someone else linked or unlinked later (linkedSinceTx). A note is checked like a memory's text (ScreenEntry).
func relinkTx(tx *sql.Tx, id string, link []LinkTo, unlink []UnlinkOf, now int64) error {
	for _, l := range link {
		if l.ID == id {
			continue
		}
		if l.ID == "" {
			return i18n.Errorf("memory.err.link_empty", ErrInvalid)
		}
		if err := ScreenEntry([]string{l.Note}, nil); err != nil {
			return err
		}
		if _, _, err := linkTx(tx, LinkInput{From: id, To: l.ID, Note: l.Note, Origin: LinkOriginAI}, now); err != nil {
			return err
		}
	}
	for _, u := range unlink {
		a, b := pair(id, u.ID)
		l, err := scanLink(tx.QueryRow(`SELECT `+linkCols+` FROM memory_links WHERE a=? AND b=? AND removed_at=0`, a, b))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := unlinkTx(tx, l, LinkOriginAI, u.Reason, now); err != nil {
			return err
		}
	}
	return nil
}

// Relink links and unlinks memory id as one change with one ledger line (ChangeLink), by writer who: the line of a
// memory_update that only changes links. It returns the change id, empty when nothing changed. A writer whose
// channel may not edit gets ErrNotAllowed.
func (s *Store) Relink(id string, link []LinkTo, unlink []UnlinkOf, who Who) (string, error) {
	if _, err := checkWrite(who, OpEdit, ""); err != nil {
		return "", err
	}
	var change string
	err := s.changeThenTx(func(tx *sql.Tx) error {
		if err := s.late(tx).edits(id); err != nil {
			return err
		}
		if _, err := getTx(tx, id); err != nil {
			return err
		}
		cs := beginChange(tx)
		defer cs.close(tx)
		if err := relinkTx(tx, id, link, unlink, s.nowMs()); err != nil {
			return err
		}
		var err error
		change, err = s.finishChangeTx(tx, cs, Change{Kind: ChangeLink, Basis: "연결 " + id}, who)
		return err
	}, func(*sql.Tx) error { return nil }, func(tx *sql.Tx) error {
		done, err := s.writeJudgedTx(tx, lateWrite{main: id, links: link, unlinks: unlink, change: Change{Kind: ChangeLink, Basis: "연결 " + id}, who: who,
			only:     func(seen, _ Content) Content { return seen },
			confirms: func(_, _ Memory) bool { return false }}) // 연결만 바꾸는 것은 글을 본 것이 아니다
		change = done.change
		return err
	})
	if r := s.Late.again(); r != nil {
		change = r.ChangeID
	}
	return change, err
}
