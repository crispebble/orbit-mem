package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 지난 시각의 기억 상태(bench 전용, 1-6 b6r 2차). 재생 사례는 사례보다 나중에 뜬 DB 사본 위에서 돈다: 그 요청 뒤에 만든
// 기억, 그 뒤에 낡거나 대체된 기억의 새 상태가 그대로 보이면 회상이 그 시각에 없던 것을 넣을 수 있다. History는 사본
// 하나(bench의 틀)를 한 번 읽어 기억마다의 판(memory_versions의 스냅숏)과 시각이 있는 줄을 들고, Rewinder는 실행용 사본을
// 사례 시각의 상태로 맞춘다. 사본이 다른 프로세스가 쓴 것처럼 바뀌므로(쓰기 연결 따로) 회상 경로는 고칠 것이 없다.
//
// 시각 at의 상태:
//   - 기억: created_at ≤ at인 기억만 있다. 내용·상태는 at 이전 마지막 판의 스냅숏이다(종류·범위·상태·제목·본문·태그·판·
//     고친 시각·대체한 판·낡은 까닭·상시 핵심). 판이 at 뒤에만 있으면(옛 판에서 옮긴 기억) 첫 판이다. 스냅숏에 없는 칸
//     (주제·도구·보존·검토·기한·적용 대상)은 지금 값을 쓴다. 판 이력(memory_versions)은 at 이전 판까지다.
//   - 출처(sources)는 at 이전 것(하나도 없으면 첫 출처), 다시 나옴(sightings·sighting_sessions)은 at의 날 이전 것.
//   - 연결(memory_links)은 at 이전에 만든 것만, at 뒤에 지운 것은 살아 있다. 두 끝이 모두 있을 때만.
//   - 사건(events)은 틀에 있던 것 중 at 이전 것만. 실행이 쓴 사건·세션 표시·활동 기록은 건드리지 않는다.
//
// 틀에 없는 줄(실행이 쓴 줄)은 기억 표(memories·memory_versions·sources·sightings·sighting_sessions·memory_links)에 생기지 않는다:
// 회상 경로는 이 표들을 읽기만 한다.

// History is what a memory DB copy held over time, read once.
type History struct {
	cols   map[string][]string
	mems   map[string]*memHistory
	ids    []string
	links  []linkHistory
	events []eventHistory
}

type memHistory struct {
	created   int64
	current   []any
	versions  []versionHistory // by version
	sources   []timedRow       // by at
	sightings []sightingRow    // by day
	sessions  []sightingRow    // sighting_sessions, by day
}

type versionHistory struct {
	at   int64
	row  []any
	snap versionSnapshot
}

type versionSnapshot struct {
	Kind         string   `json:"kind"`
	Scope        string   `json:"scope"`
	State        string   `json:"state"`
	Title        string   `json:"title"`
	Body         string   `json:"body"`
	Tags         []string `json:"tags"`
	Version      int      `json:"version"`
	UpdatedAt    int64    `json:"updatedAt"`
	SupersededBy string   `json:"supersededBy"`
	StaleReason  string   `json:"staleReason"`
	Pinned       bool     `json:"pinned"`
	Aliases      []string `json:"aliases"`
}

type timedRow struct {
	at  int64
	row []any
}

type sightingRow struct {
	day string
	row []any
}

type linkHistory struct {
	id, a, b         string
	created, removed int64
	row              []any
}

type eventHistory struct {
	id  int64
	at  int64
	row []any
}

// historyTables are the tables History reads, with the column that orders their rows.
var historyTables = map[string]string{
	"memories":          "id",
	"memory_versions":   "memory_id, version",
	"sources":           "memory_id, at, rowid",
	"sightings":         "memory_id, day",
	"sighting_sessions": "memory_id, day, session",
	"memory_links":      "created_at, id",
	"events":            "id",
}

// ReadHistory reads the history of the memory DB at path (read only). The DB must have this binary's schema.
func ReadHistory(path string) (*History, error) {
	s, info, err := OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	if info.State != SchemaOK {
		return nil, fmt.Errorf("history: the DB schema is %q, not ok", info.State)
	}
	h := &History{cols: map[string][]string{}, mems: map[string]*memHistory{}}
	rows := map[string][][]any{}
	for table, order := range historyTables {
		cols, data, err := readTable(s.db, table, order)
		if err != nil {
			return nil, fmt.Errorf("history: %s: %w", table, err)
		}
		h.cols[table], rows[table] = cols, data
	}
	col := func(table, name string) int { return slices.Index(h.cols[table], name) }
	for _, r := range rows["memories"] {
		id := r[col("memories", "id")].(string)
		h.mems[id] = &memHistory{created: asInt(r[col("memories", "created_at")]), current: r}
		h.ids = append(h.ids, id)
	}
	for _, r := range rows["memory_versions"] {
		m := h.mems[asString(r[col("memory_versions", "memory_id")])]
		if m == nil {
			continue
		}
		v := versionHistory{at: asInt(r[col("memory_versions", "at")]), row: r}
		// 스냅숏은 decodeSnapshot으로 읽는다: 스키마 8 전의 판은 옛 상태를 담고 있고(다시 쓰지 않는다), rowAt이 그 상태를
		// memories에 넣으면 상태 트리거가 막는다(계획 P-3).
		snap, err := decodeSnapshot([]byte(asString(r[col("memory_versions", "snapshot")])))
		if err != nil {
			return nil, fmt.Errorf("history: snapshot of %v: %w", r[0], err)
		}
		v.snap = versionSnapshot{Kind: snap.Kind, Scope: snap.Scope, State: snap.State, Title: snap.Title, Body: snap.Body, Tags: snap.Tags,
			Version: snap.Version, UpdatedAt: snap.UpdatedAt, SupersededBy: snap.SupersededBy, StaleReason: snap.StaleReason,
			Pinned: snap.Pinned, Aliases: snap.Aliases}
		m.versions = append(m.versions, v)
	}
	for _, r := range rows["sources"] {
		if m := h.mems[asString(r[col("sources", "memory_id")])]; m != nil {
			m.sources = append(m.sources, timedRow{at: asInt(r[col("sources", "at")]), row: r})
		}
	}
	for _, r := range rows["sightings"] {
		if m := h.mems[asString(r[col("sightings", "memory_id")])]; m != nil {
			m.sightings = append(m.sightings, sightingRow{day: asString(r[col("sightings", "day")]), row: r})
		}
	}
	for _, r := range rows["sighting_sessions"] {
		if m := h.mems[asString(r[col("sighting_sessions", "memory_id")])]; m != nil {
			m.sessions = append(m.sessions, sightingRow{day: asString(r[col("sighting_sessions", "day")]), row: r})
		}
	}
	for _, m := range h.mems {
		if len(m.versions) == 0 {
			return nil, errors.New("history: a memory has no version")
		}
		sort.SliceStable(m.sources, func(i, j int) bool { return m.sources[i].at < m.sources[j].at })
	}
	for _, r := range rows["memory_links"] {
		h.links = append(h.links, linkHistory{id: asString(r[col("memory_links", "id")]), a: asString(r[col("memory_links", "a")]),
			b: asString(r[col("memory_links", "b")]), created: asInt(r[col("memory_links", "created_at")]),
			removed: asInt(r[col("memory_links", "removed_at")]), row: r})
	}
	for _, r := range rows["events"] {
		h.events = append(h.events, eventHistory{id: asInt(r[col("events", "id")]), at: asInt(r[col("events", "at")]), row: r})
	}
	return h, nil
}

func readTable(db *sql.DB, table, order string) ([]string, [][]any, error) {
	rows, err := db.Query(`SELECT * FROM ` + table + ` ORDER BY ` + order)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	var out [][]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		out = append(out, vals)
	}
	return cols, out, rows.Err()
}

func asInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// Existed reports whether memory id was made by at (ms).
func (h *History) Existed(id string, at int64) bool {
	m := h.mems[id]
	return m != nil && m.created <= at
}

// StateAt is memory id as it was at at (ms): the content and state of its last version by then, the columns the
// version snapshot does not keep (topic, tools, retention, review and expiry) as they are now. It is false when
// the memory was not made by then or the DB the history was read from does not have it (it never had it, or it
// was forgotten). Sources, sighting days and links are not filled in.
func (h *History) StateAt(id string, at int64) (Memory, bool) {
	m := h.mems[id]
	if m == nil || m.created > at {
		return Memory{}, false
	}
	p := m.phase(at, Day(time.UnixMilli(at)))
	row := h.rowAt(m, p.version)
	cols := h.cols["memories"]
	pos := make(map[string]int, len(cols))
	for i, c := range cols {
		pos[c] = i
	}
	// scanMemory reads memoryCols in order; the history keeps the row by the table's columns. A column the copy's
	// table lacks reads as its zero value.
	names := strings.Split(strings.Replace(memoryCols, "COALESCE(legacy_id,'')", "legacy_id", 1), ",")
	vals := make([]any, len(names))
	for i, n := range names {
		if j, ok := pos[strings.TrimSpace(n)]; ok {
			vals[i] = row[j]
		}
	}
	out, err := scanMemory(rowValues(vals))
	if err != nil {
		return Memory{}, false
	}
	return out, true
}

// rowValues scans a row the history holds as scanMemory scans a query row: a NULL (a legacy id) reads as "" or 0.
type rowValues []any

func (r rowValues) Scan(dest ...any) error {
	if len(dest) != len(r) {
		return fmt.Errorf("history row: %d values for %d columns", len(r), len(dest))
	}
	for i, d := range dest {
		v := r[i]
		switch p := d.(type) {
		case *string:
			*p = asString(v)
		case *int:
			*p = int(asInt(v))
		case *int64:
			*p = asInt(v)
		case *bool:
			*p = asInt(v) != 0
		default:
			return fmt.Errorf("history row: column %d: cannot read into %T", i, d)
		}
	}
	return nil
}

// memPhase is which rows of a memory a time shows: the version index (-1: no memory), how many sources and
// sightings.
type memPhase struct{ version, sources, sightings, sessions int }

func (m *memHistory) phase(at int64, day string) memPhase {
	if m.created > at {
		return memPhase{version: -1}
	}
	v := sort.Search(len(m.versions), func(i int) bool { return m.versions[i].at > at }) - 1
	src := sort.Search(len(m.sources), func(i int) bool { return m.sources[i].at > at })
	if src == 0 && len(m.sources) > 0 {
		src = 1
	}
	sight := sort.Search(len(m.sightings), func(i int) bool { return m.sightings[i].day > day })
	sess := sort.Search(len(m.sessions), func(i int) bool { return m.sessions[i].day > day })
	return memPhase{version: max(v, 0), sources: src, sightings: sight, sessions: sess}
}

func (m *memHistory) latest() memPhase {
	return memPhase{version: len(m.versions) - 1, sources: len(m.sources), sightings: len(m.sightings), sessions: len(m.sessions)}
}

// rowAt is the memories row of version v: the current row with the snapshot's columns.
func (h *History) rowAt(m *memHistory, v int) []any {
	if v == len(m.versions)-1 {
		return m.current
	}
	row := slices.Clone(m.current)
	snap := m.versions[v].snap
	tags := snap.Tags
	if tags == nil {
		tags = []string{}
	}
	tagsJSON, _ := json.Marshal(tags)
	aliases := aliasesJSON(snap.Aliases)
	pinned := 0
	if snap.Pinned {
		pinned = 1
	}
	set := map[string]any{"kind": snap.Kind, "scope": snap.Scope, "state": snap.State, "title": snap.Title, "title_key": TitleKey(snap.Title),
		"body": snap.Body, "tags": string(tagsJSON), "version": int64(snap.Version), "updated_at": snap.UpdatedAt,
		"superseded_by": snap.SupersededBy, "stale_reason": snap.StaleReason, "pinned": int64(pinned), "aliases": aliases}
	for i, c := range h.cols["memories"] {
		if v, ok := set[c]; ok {
			row[i] = v
		}
	}
	return row
}

// 임시 사본 표지(1-6 b6d 2차): Rewind는 기억·출처·연결·사건 줄을 지우고 다시 넣는다. 사용자의 기억 DB에서 돌면 기억을
// 잃으므로, 사본을 만든 쪽(bench의 틀)이 meta에 표지를 남긴 DB만 연다. 표지는 사본을 만든 뒤 그 사본에만 쓴다: 사본의
// 원본(사용자 DB)은 열지 않으므로 표지가 생기지 않는다.

// metaThrowawayCopy is the meta key that marks a DB as a private throwaway copy.
const metaThrowawayCopy = "copy.throwaway"

// ErrNotThrowawayCopy is Rewind's refusal of a DB without the throwaway copy mark.
var ErrNotThrowawayCopy = errors.New("rewind: the DB is not marked as a throwaway copy")

// MarkThrowawayCopy marks the existing DB at path as a private throwaway copy that Rewind may rewrite. Call it
// only on a copy this process made and deletes after the run.
func MarkThrowawayCopy(path string) error {
	db, err := sqlitedb.OpenWith(path, sqlitedb.Options{Busy: writeBusy, Pragmas: storePragmas, Existing: true})
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO meta(key,value) VALUES(?,'1') ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaThrowawayCopy)
	return err
}

// ClearSessionState empties the session state of the DB copy at path: the session bundles with the delegations
// kept in their table (delegation.go) and the session marks. A replay copy holds what the real sessions left;
// a replayed session with the same id would get their frozen bundle and marks, and the run would measure what
// the real session was handed, not what the recall gives. Like Rewind it writes only a DB that carries the
// throwaway copy mark (ErrNotThrowawayCopy before anything is written); the memory tables are not touched.
func ClearSessionState(path string) error {
	db, err := sqlitedb.OpenWith(path, sqlitedb.Options{Busy: writeBusy, Pragmas: storePragmas, Existing: true})
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var mark string
	if err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, metaThrowawayCopy).Scan(&mark); err != nil || mark != "1" {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %v", ErrNotThrowawayCopy, err)
		}
		return ErrNotThrowawayCopy
	}
	for _, q := range []string{`DELETE FROM session_bundles`, `DELETE FROM session_marks`} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Rewinder puts one DB copy at the state of a time.
type Rewinder struct {
	db     *sql.DB
	h      *History
	mems   map[string]memPhase
	links  []int8 // 0 none, 1 live, 2 removed
	events []bool
}

// Rewind opens a writer on the DB copy at path, which must hold what the history was read from (its rows
// may have been changed since by the recall paths only in the tables the history does not keep) and carry
// the throwaway copy mark (MarkThrowawayCopy). A DB without the mark is refused with ErrNotThrowawayCopy
// before anything is written.
func (h *History) Rewind(path string) (*Rewinder, error) {
	db, err := sqlitedb.OpenWith(path, sqlitedb.Options{Busy: writeBusy, Pragmas: storePragmas, Existing: true})
	if err != nil {
		return nil, err
	}
	var mark string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaThrowawayCopy).Scan(&mark); err != nil || mark != "1" {
		db.Close()
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %v", ErrNotThrowawayCopy, err)
		}
		return nil, ErrNotThrowawayCopy
	}
	r := &Rewinder{db: db, h: h, mems: map[string]memPhase{}, links: make([]int8, len(h.links)), events: make([]bool, len(h.events))}
	for id, m := range h.mems {
		r.mems[id] = m.latest()
	}
	for i, l := range h.links {
		r.links[i] = 1
		if l.removed != 0 {
			r.links[i] = 2
		}
	}
	for i := range r.events {
		r.events[i] = true
	}
	return r, nil
}

// Close closes the writer.
func (r *Rewinder) Close() error { return r.db.Close() }

// To puts the copy at the state of at (ms), in one transaction, writing only what differs from the state it
// was last put at. What the Rewinder remembers of the copy changes only after the transaction commits, so a To
// that fails and rolls back leaves it as the copy is.
//
// The target state of every link is worked out first and the writes go in two rounds: the links that stop being
// alive first, the ones that come alive after. Two links of one (a, b, kind) can exist (one made, removed, and
// made again), and the table keeps only one live row of each; writing in creation order could bring the older
// one alive while the newer one still is.
func (r *Rewinder) To(at int64) error {
	day := Day(time.UnixMilli(at))
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exists := map[string]bool{}
	nextMems := map[string]memPhase{}
	for _, id := range r.h.ids {
		m := r.h.mems[id]
		want := m.phase(at, day)
		exists[id] = want.version >= 0
		if want == r.mems[id] {
			continue
		}
		if err := r.putMemory(tx, id, m, want); err != nil {
			return fmt.Errorf("rewind %s: %w", id, err)
		}
		nextMems[id] = want
	}
	nextLinks := make([]int8, len(r.h.links))
	for i, l := range r.h.links {
		switch {
		case l.created > at || !exists[l.a] || !exists[l.b]:
			nextLinks[i] = 0
		case l.removed != 0 && l.removed <= at:
			nextLinks[i] = 2
		default:
			nextLinks[i] = 1
		}
	}
	for _, alive := range []bool{false, true} {
		for i, l := range r.h.links {
			want := nextLinks[i]
			if want == r.links[i] || (want == 1) != alive {
				continue
			}
			if err := r.putLink(tx, l, want); err != nil {
				return err
			}
		}
	}
	nextEvents := make([]bool, len(r.h.events))
	for i, e := range r.h.events {
		want := e.at <= at
		nextEvents[i] = want
		if want == r.events[i] {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM events WHERE id=?`, e.id); err != nil {
			return err
		}
		if want {
			if err := insertRow(tx, "events", r.h.cols["events"], e.row); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for id, p := range nextMems {
		r.mems[id] = p
	}
	r.links, r.events = nextLinks, nextEvents
	return nil
}

func (r *Rewinder) putMemory(tx *sql.Tx, id string, m *memHistory, p memPhase) error {
	for _, q := range []string{`DELETE FROM memories WHERE id=?`, `DELETE FROM memory_versions WHERE memory_id=?`,
		`DELETE FROM sources WHERE memory_id=?`, `DELETE FROM sightings WHERE memory_id=?`, `DELETE FROM sighting_sessions WHERE memory_id=?`} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	if p.version < 0 {
		return unindexTx(tx, id)
	}
	if err := insertRow(tx, "memories", r.h.cols["memories"], r.h.rowAt(m, p.version)); err != nil {
		return err
	}
	for _, v := range m.versions[:p.version+1] {
		if err := insertRow(tx, "memory_versions", r.h.cols["memory_versions"], v.row); err != nil {
			return err
		}
	}
	for _, s := range m.sources[:p.sources] {
		if err := insertRow(tx, "sources", r.h.cols["sources"], s.row); err != nil {
			return err
		}
	}
	for _, s := range m.sightings[:p.sightings] {
		if err := insertRow(tx, "sightings", r.h.cols["sightings"], s.row); err != nil {
			return err
		}
	}
	for _, s := range m.sessions[:p.sessions] {
		if err := insertRow(tx, "sighting_sessions", r.h.cols["sighting_sessions"], s.row); err != nil {
			return err
		}
	}
	return indexTx(tx, id)
}

func (r *Rewinder) putLink(tx *sql.Tx, l linkHistory, want int8) error {
	if _, err := tx.Exec(`DELETE FROM memory_links WHERE id=?`, l.id); err != nil {
		return err
	}
	if want == 0 {
		return nil
	}
	row := slices.Clone(l.row)
	if want == 1 {
		for i, c := range r.h.cols["memory_links"] {
			switch c {
			case "removed_at":
				row[i] = int64(0)
			case "removed_origin", "removed_reason":
				row[i] = ""
			}
		}
	}
	return insertRow(tx, "memory_links", r.h.cols["memory_links"], row)
}

func insertRow(tx *sql.Tx, table string, cols []string, row []any) error {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",")
	_, err := tx.Exec(`INSERT INTO `+table+`(`+strings.Join(cols, ",")+`) VALUES(`+marks+`)`, row...)
	return err
}

// unindexTx drops the search index rows of a memory that is no longer in the DB.
func unindexTx(tx *sql.Tx, id string) error {
	var rowid int64
	err := tx.QueryRow(`SELECT rowid FROM memory_index WHERE memory_id=?`, id).Scan(&rowid)
	switch {
	case noIndexTable(err):
		return nil
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		if _, err := tx.Exec(`DELETE FROM memory_fts WHERE rowid=?`, rowid); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM memory_index WHERE rowid=?`, rowid); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM memory_index_late WHERE memory_id=?`, id)
	if noIndexTable(err) {
		return nil
	}
	return err
}
