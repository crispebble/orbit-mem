package memory

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"golang.org/x/text/unicode/norm"
)

// Store is this computer's memory database (one SQLite file).
type Store struct {
	db   *sql.DB
	path string
	// state, when set, is the connection the state of sessions is read and written with (OpenAhead); nil, the default,
	// is db. Read it with stateDB.
	state *sql.DB
	// unsent is what Unsent read at its first call.
	unsent unsentIDs
	Now    func() time.Time
	// Policy holds the counts of the confirmation rules (A2). Open sets the
	// defaults; the command line sets the configured ones.
	Policy Policy
	// Metrics, when set, says whether the usage metrics are collected (config metrics). The assembly points set it;
	// nil is off. It is asked at each use, so a long-lived server follows the settings file.
	Metrics func() bool
	// LocalFiles says the paths this store keeps (the files of proposals and ledger lines, sources, host memory files)
	// are files of the computer this process runs on, so it may read and write them. Only the assembly points of the
	// local product set it. Off, the default, is a server: the paths are those of another computer, and a path the
	// caller names must never reach the server's own disk.
	LocalFiles bool
	// Guarded says that the writer is an app, whose words may be those of someone else: no write changes the core memories or
	// the ones that come before a tool call (ErrKeepCore, ErrKeepTools), and what it writes never reads as the user's own
	// words (guard.go). Off, the default, is every other writer. Set it before the first write.
	Guarded bool
	// Late, when set, is the write this store is opened for: one made earlier, perhaps sent more than once (late.go).
	// Now is then the time it was made. nil, the default, is every other write.
	Late *Late
	// Room, when set, is asked at the end of every write of memories, in its transaction, with how many bytes the DB would
	// use after it (sqlitedb.Used). A call that writes nothing does not ask. An error undoes the write and is its error; an
	// event that gets one is dropped, and what it was of goes on (RecordEvent). With it the DB keeps only the records of
	// tool calls among its newest events, and those make room for a memory that would not fit (fitsOrYield). Deleting for good (Forget, MoveOut), the
	// server's own work and the bookkeeping that adds no rows do not ask. nil, the default, measures nothing: the local
	// product has no limit.
	Room func(used int64) error
	// RemovalRoom, when set beside Room, is asked in its place by an update that puts a memory among the removed ones, which
	// makes the DB bigger too. The caller sets it only when the update says nothing but the removal. Room is still what is
	// asked for a memory that is removed already: else one could be removed again and again without an end.
	RemovalRoom func(used int64) error
	// Beside is a store whose memories are looked for with this one's and shown in one list: the scores of a find then
	// weigh the words by the memories of both, so those of the two can be compared (beside.go). Set on both, before the
	// first find; one operation uses the two, one at a time.
	Beside  *Store
	counted *wordCounts
	// findStep, when set, runs inside FindScored after its first read (tests put another connection's
	// write there).
	findStep func()
	// rankStep, when set, runs in FindScored after its read transaction ended, before it filters and orders.
	rankStep func()
	// commitStep, when set, runs in inCheckedTx just before the commit, in its transaction; an error undoes the write
	// (tests stop a write there).
	commitStep func(tx *sql.Tx) error
	// words keeps the words of the memories for the finds with FindInput.Related (wordsim.go).
	words wordIndex
}

const schema = `
CREATE TABLE IF NOT EXISTS memories (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  scope TEXT NOT NULL,
  project TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  title TEXT NOT NULL,
  title_key TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  tags TEXT NOT NULL DEFAULT '[]',
  version INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  superseded_by TEXT NOT NULL DEFAULT '',
  stale_reason TEXT NOT NULL DEFAULT '',
  legacy_id TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS memories_legacy ON memories(legacy_id) WHERE legacy_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS memories_key ON memories(kind, scope, title_key);
CREATE TABLE IF NOT EXISTS memory_versions (
  memory_id TEXT NOT NULL, version INTEGER NOT NULL, action TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
  at INTEGER NOT NULL, snapshot TEXT NOT NULL, PRIMARY KEY(memory_id, version));
CREATE TABLE IF NOT EXISTS sources (
  id TEXT PRIMARY KEY, memory_id TEXT NOT NULL, kind TEXT NOT NULL, ref TEXT NOT NULL DEFAULT '',
  excerpt TEXT NOT NULL DEFAULT '', hash TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS sources_memory ON sources(memory_id);
CREATE TABLE IF NOT EXISTS sightings (memory_id TEXT NOT NULL, day TEXT NOT NULL, PRIMARY KEY(memory_id, day));
CREATE TABLE IF NOT EXISTS proposals (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL DEFAULT '',
  memory_ids TEXT NOT NULL DEFAULT '[]', payload TEXT NOT NULL DEFAULT '{}', fingerprint TEXT NOT NULL,
  status TEXT NOT NULL, created_at INTEGER NOT NULL, decided_at INTEGER NOT NULL DEFAULT 0,
  retro_id TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS proposals_fp ON proposals(fingerprint);
CREATE TABLE IF NOT EXISTS retros (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, period TEXT NOT NULL, status TEXT NOT NULL, host TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0, summary TEXT NOT NULL DEFAULT '',
  flags TEXT NOT NULL DEFAULT '[]', journal_id TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS retros_period ON retros(kind, period);
CREATE TABLE IF NOT EXISTS absorbed (path TEXT PRIMARY KEY, hash TEXT NOT NULL, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS session_ends (
  host TEXT NOT NULL, session TEXT NOT NULL, transcript TEXT NOT NULL DEFAULT '', cwd TEXT NOT NULL DEFAULT '',
  ended_at INTEGER NOT NULL, retro_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(host, session));
CREATE TABLE IF NOT EXISTS retro_coverage (
  session_key TEXT NOT NULL, from_at INTEGER NOT NULL, to_at INTEGER NOT NULL, retro_id TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS retro_coverage_key ON retro_coverage(session_key);
CREATE TABLE IF NOT EXISTS session_bundles (
  host TEXT NOT NULL, session TEXT NOT NULL, text TEXT NOT NULL, memory_ids TEXT NOT NULL DEFAULT '[]', at INTEGER NOT NULL,
  PRIMARY KEY(host, session));
CREATE TABLE IF NOT EXISTS judgments (
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, retro_id TEXT NOT NULL DEFAULT '', session TEXT NOT NULL DEFAULT '',
  memory_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '', excerpt TEXT NOT NULL DEFAULT '',
  verdict TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '', proposal_id TEXT NOT NULL DEFAULT '',
  user_decision TEXT NOT NULL DEFAULT '', user_note TEXT NOT NULL DEFAULT '', decided_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS judgments_memory ON judgments(memory_id) WHERE memory_id <> '';
CREATE TABLE IF NOT EXISTS session_marks (
  host TEXT NOT NULL, session TEXT NOT NULL, memory_id TEXT NOT NULL, kind TEXT NOT NULL, at INTEGER NOT NULL,
  PRIMARY KEY(host, session, kind, memory_id));
PRAGMA user_version=3;
`

// addColumns adds the columns later versions put on tables an older version made.
func addColumns(db *sql.Tx) error {
	for _, c := range []struct{ table, column, def string }{
		{"retros", "session", "TEXT NOT NULL DEFAULT ''"},
		// 보존 등급·재검토일·주제. 옛 판 실행 파일은 열 이름을 대어 읽고 쓰므로
		// 이 열을 모른 채 같은 DB를 써도 깨지지 않고, 옛 판이 넣은 줄은 기본값(보통·날짜 없음·주제 없음)이 된다.
		{"memories", "retention", "TEXT NOT NULL DEFAULT ''"},
		{"memories", "review_days", "INTEGER NOT NULL DEFAULT 0"},
		{"memories", "review_at", "INTEGER NOT NULL DEFAULT 0"},
		{"memories", "expires_at", "INTEGER NOT NULL DEFAULT 0"},
		{"memories", "topic", "TEXT NOT NULL DEFAULT ''"},
		// 도구 트리거. 옛 판은 이 열을 모르고 쓰므로 그 줄은 트리거가 없다.
		{"memories", "tools", "TEXT NOT NULL DEFAULT '[]'"},
		// 상시 핵심 승격. 옛 판은 이 열을 모르고 쓰므로 승격을 건드리지 않는다.
		{"memories", "pinned", "INTEGER NOT NULL DEFAULT 0"},
		// 활동 기록의 하루 요약(S4-8: 일지 기억을 옮겨 온 것). 옛 판 훅은 이 열을 모르고 넣으므로 그 줄은 빈 요약이다.
		{"activity", "summary", "TEXT NOT NULL DEFAULT ''"},
		// 출처 등급(판 5, 설계 9절). 옛 판은 이 열을 모르고 넣으므로 그 줄은 빈 등급이고, 읽을 때 kind로 정한다.
		{"sources", "trust", "TEXT NOT NULL DEFAULT ''"},
		// 별칭(스키마 6, Q-1)과 서버가 출처를 다시 확인했는지(스키마 6, C-1). 옛 버전이 넣은 줄은 별칭 없음·확인 안 함이다.
		{"memories", "aliases", "TEXT NOT NULL DEFAULT '[]'"},
		{"sources", "rechecked", "INTEGER NOT NULL DEFAULT 0"},
		// 주제 자리(스키마 8, 계획 P-5): 자리를 차지한 현재값만 「범위|종류 무리|주제」, 나머지는 빈 값(seat.go). 부분 유일
		// 색인은 이전이 자리를 맞춘 뒤 만든다(schema8Guards).
		{"memories", "topic_seat", "TEXT NOT NULL DEFAULT ''"},
		// 대화 기록 경로의 기기(스키마 8, 계획 P-6). 옛 줄은 이 기기의 것이라 빈 값이다.
		{"transcript_cursors", "device", "TEXT NOT NULL DEFAULT ''"},
		// 멱등 키를 처음 적용한 변경의 원장 줄(스키마 8 안에서 더함, 계획 P-11). 같은 키의 재시도가 그 변경 id를 그대로 싣는다.
		// 옛 줄은 빈 값이다.
		{"save_requests", "change_id", "TEXT NOT NULL DEFAULT ''"},
		// 배우는 정리의 잠금 표와 항목 상한(스키마 7에 이어 붙인 칸, learn.go). 잡은 호스트, 대상 세션의 시작 하한과 상한
		// (cutoff), 만료 시각, 받은 결과 항목 수, 항목을 센 시각. 이 칸이 생기기 전의 줄은 만료 시각이 0이라 살아 있지
		// 않다(learnSchemaTx).
		{"learn_runs", "host", "TEXT NOT NULL DEFAULT ''"},
		{"learn_runs", "since_at", "INTEGER NOT NULL DEFAULT 0"},
		{"learn_runs", "expires_at", "INTEGER NOT NULL DEFAULT 0"},
		{"learn_runs", "items", "INTEGER NOT NULL DEFAULT 0"},
		{"learn_runs", "cutoff_at", "INTEGER NOT NULL DEFAULT 0"},
		{"learn_applied", "applied_at", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.column).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			// 다른 프로세스(훅·MCP)가 같은 순간에 먼저 더했으면 이미 있는 열이다.
			if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.column + ` ` + c.def); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS retros_session ON retros(session) WHERE session <> ''`); err != nil {
		return err
	}
	if err := learnSchemaTx(db); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS memories_topic ON memories(scope, topic) WHERE topic <> ''`)
	return err
}

// labSchema is the harness lab's tables. The lab was removed; the tables
// stay so the database format does not change.
const labSchema = `
CREATE TABLE IF NOT EXISTS lab_experiments (
  id TEXT PRIMARY KEY, task_id TEXT NOT NULL, status TEXT NOT NULL, verdict TEXT NOT NULL DEFAULT '',
  runs INTEGER NOT NULL, files TEXT NOT NULL DEFAULT '[]', hashes TEXT NOT NULL DEFAULT '{}', picks TEXT NOT NULL DEFAULT '[]',
  cost_usd REAL NOT NULL DEFAULT 0, ledger_id TEXT NOT NULL DEFAULT '', proposal_ids TEXT NOT NULL DEFAULT '[]',
  note TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS lab_runs (
  experiment TEXT NOT NULL, candidate TEXT NOT NULL, round INTEGER NOT NULL, cost_usd REAL NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0, ms INTEGER NOT NULL DEFAULT 0,
  ok INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', PRIMARY KEY(experiment, candidate, round));
`

// migrate creates and upgrades the tables in one immediate transaction. Taking the
// write lock first lets the busy timeout apply when several processes open a fresh
// or old DB together; a statement that reads first and then writes would get
// SQLITE_BUSY at once instead of waiting. Under that lock it reads the schema version
// again: a DB a newer orbit-mem migrated meanwhile is left alone (ErrSchemaNewer), so
// the meta schema.version it writes never goes down, and the one-time fills of an
// upgrade (backfill6Tx, migrate8Tx, migrate9Tx) run only in the process that found the old version under the lock.
// Schema 7 only adds tables and columns and fills nothing, so 6 → 7 runs no fill; 7 → 8 maps the states, rebuilds
// the ledger and settles the topic seats (schema8.go); 8 → 9 numbers the changes and gives each folder of product:?
// its own seats (schema9.go). Every
// write open also scrubs quotes from correction events (scrubCorrectionQuotesTx).
// Any failure rolls the whole upgrade back: the DB keeps its old version and the next
// write open tries again.
func migrate(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return i18n.Errorf("memory.err.db_open", err)
	}
	defer tx.Rollback()
	v, err := dbVersion(tx)
	if err != nil {
		return i18n.Errorf("memory.err.db_open", err)
	}
	if v > SchemaVersion {
		return schemaNewerError(v)
	}
	var indexed, marks int // 색인 표가 이미 있으면 채우지 않는다: 열기는 늦은 줄을 채우지 않는다(채우기는 쓰기 트랜잭션 끝에서)
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='memory_index'`).Scan(&indexed); err != nil {
		return i18n.Errorf("memory.err.db_open", err)
	}
	if err := tx.QueryRow(lateObjectsSQL).Scan(&marks); err != nil {
		return i18n.Errorf("memory.err.db_open", err)
	}
	if _, err := tx.Exec(schema + schema8Ledger + eventsSchema + linksSchema + labSchema + activitySchema + auditSchema + indexSchema + forgottenSchema + learnReadsSchema + learnShownSchema + schema6 + schema7 + bridgeSchema); err != nil {
		return i18n.Errorf("memory.err.db_open", err)
	}
	if err := addColumns(tx); err != nil {
		return i18n.Errorf("memory.err.db_upgrade", err)
	}
	if err := scrubCorrectionQuotesTx(tx); err != nil { // 교정 사건은 인용 원문을 갖지 않는다. 옛 판 서버가 다시 써도 다음 쓰기 열기에 지운다
		return i18n.Errorf("memory.err.db_upgrade", err)
	}
	switch {
	case v < 6: // 스키마 6 채우기는 v를 잠금 안에서 읽었으므로 한 번만 돈다. 기억 전부를 다시 색인하므로 아래 두 갈래를 포함한다
		if err := backfill6Tx(tx); err != nil {
			return i18n.Errorf("memory.err.db_upgrade", err)
		}
	case indexed == 0: // 판 4 → 5: 같은 트랜잭션에서 기억 전부를 색인한다
		if _, err := fillStaleTx(tx, 0); err != nil {
			return i18n.Errorf("memory.err.db_upgrade", err)
		}
	case marks < 3: // 늦은 표시가 없던 판 5 DB: 그동안의 쓰기는 표시가 없으니 전체 검사로 표시한다(채우지는 않는다)
		if err := markStaleTx(tx); err != nil {
			return i18n.Errorf("memory.err.db_upgrade", err)
		}
	}
	// 스키마 8 변환도 v를 잠금 안에서 읽었으므로 한 번만 돈다. 스키마 6 채우기 뒤에 돈다: 그 채우기는 옛 상태를 읽는다.
	if v < 8 {
		if err := migrate8Tx(tx, time.Now().UnixMilli()); err != nil {
			return i18n.Errorf("memory.err.db_upgrade", err)
		}
	}
	if _, err := tx.Exec(schema8Guards); err != nil { // 판 8 DB에 빠진 트리거·색인이 있으면 다시 만든다
		return i18n.Errorf("memory.err.db_upgrade", err)
	}
	if err := migrate9Tx(tx, v); err != nil {
		return i18n.Errorf("memory.err.db_upgrade", err)
	}
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		metaSchemaVersion, strconv.Itoa(SchemaVersion)); err != nil {
		return i18n.Errorf("memory.err.db_upgrade", err)
	}
	return tx.Commit()
}

// Open opens (creating if needed) the memory database at path for writing and
// migrates it. The directory is private to the user. A DB a newer orbit-mem made is
// not migrated: Open returns ErrSchemaNewer. Read operations use OpenRead instead.
func Open(path string) (*Store, error) {
	db, err := sqlitedb.Open(path, writeBusy, storePragmas...)
	if err != nil {
		return nil, i18n.Errorf("memory.err.db_open", err)
	}
	info, err := schemaInfo(db)
	if err != nil {
		db.Close()
		return nil, i18n.Errorf("memory.err.db_open", err)
	}
	if info.State == SchemaNewer {
		db.Close()
		return nil, schemaNewerError(info.DB)
	}
	// 스키마를 바꾸기 전에는 하루 한 번 규칙과 관계없이 사본을 남긴다. 사본을 못 만들면 바꾸지 않는다.
	change := migrate
	if info.State == SchemaOlder {
		change = func(db *sql.DB) error { return migrateWithCopy(db, path) }
	}
	if err := change(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: path, Now: time.Now, Policy: DefaultPolicy()}, nil
}

// MigrateCopy brings a private throwaway copy of a memory DB (a bench copy no other process knows)
// to this binary's schema with the same migrate Open runs, and gives the schema it had before.
// Unlike Open it takes no "before-schema" backup: the rule to back up before a schema migration
// guards the user's DB, and here the user's DB is never opened (the copy was made from its files)
// and the copy is deleted after the run, so a backup of it would only be a second copy of a copy.
// The rule that read operations never migrate (they answer empty on an old DB) is about the
// host's DB as well; a copy is not that DB. A DB a newer orbit-mem made is left alone
// (ErrSchemaNewer), as Open does.
func MigrateCopy(path string) (SchemaInfo, error) {
	db, err := sqlitedb.OpenWith(path, sqlitedb.Options{Busy: writeBusy, Pragmas: storePragmas, Existing: true})
	if err != nil {
		return SchemaInfo{Binary: SchemaVersion}, i18n.Errorf("memory.err.db_open", err)
	}
	defer db.Close()
	info, err := schemaInfo(db)
	if err != nil {
		return info, i18n.Errorf("memory.err.db_open", err)
	}
	switch info.State {
	case SchemaNewer:
		return info, schemaNewerError(info.DB)
	case SchemaOlder:
		return info, migrate(db)
	}
	return info, nil
}

// Close closes the database.
func (s *Store) Close() error {
	err := s.db.Close()
	if s.state != nil {
		err = errors.Join(err, s.state.Close())
	}
	return err
}

// DB exposes the handle for packages that keep their own tables in the same file.
func (s *Store) DB() *sql.DB { return s.db }

// Path is the database file.
func (s *Store) Path() string { return s.path }

func (s *Store) nowMs() int64 { return s.Now().UnixMilli() }

// Day is the local calendar day of t.
func Day(t time.Time) string { return t.Local().Format("2006-01-02") }

// NewID returns a short random id with a prefix.
func NewID(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// TitleKey is the duplicate key of a title: normalized, spaces collapsed.
func TitleKey(title string) string { return strings.Join(strings.Fields(Normalize(title)), " ") }

// SaveInput is a new memory with its source.
type SaveInput struct {
	// Links are the memories the saved one links to, made in the save's own transaction: they are part of its
	// change (one ledger line), so reverting the save takes them too.
	Links   []LinkTo
	Kind    string
	Title   string
	Body    string
	Tags    []string
	Scope   string
	Project string
	Source  Source
	State   string // 비우면 확정(confirmed)
	// LegacyID is the memory's id in an older store. A save that has one is a memory of its own: it is not
	// taken into one with the same title, and a rule or a decision gets no topic made for it. orbit-mem's own
	// save paths leave it empty, and Day, At and Extra too.
	LegacyID string
	Day      string   // 후보가 나온 날. 비우면 오늘
	At       int64    // 만든 시각. 비우면 지금
	Extra    []Source // 같은 트랜잭션에 함께 붙일 출처
	// ConflictsWith marks the new memory as going against these rules of the user (A2).
	ConflictsWith []string
	Who           Who // 어긋남 표시를 남기는 쪽
	// Retention is the retention class: volatile, normal ("") or durable (lifecycle.go).
	Retention string
	// TTLDays is how long a volatile memory lasts (1-7, 7 when 0).
	TTLDays int
	// ReviewAfterDays is the review cadence (durable 90 when 0, normal none when 0).
	ReviewAfterDays int
	// Topic groups the values of one thing: recall serves only the newest of a topic, and a new value of the same
	// scope, kind group and topic takes the topic seat from the current one (seat.go). A rule or a decision saved
	// without one gets a new topic made from its title, which replaces nothing (SaveReport.TopicMade).
	Topic string
	// Supersedes are older memories (any scope) the new one replaces in the same transaction.
	Supersedes []string
	// Tools are the tool names or prefixes (ending in *) right before whose call the memory is recalled.
	Tools []string
	// Aliases are other words that find the memory (Memory.Aliases). More than MaxAliases, one over
	// MaxAliasRunes, or one that looks like a secret refuses the save (ErrInvalid). A save of an existing title
	// does not apply them (SaveReport.FieldsKept says so).
	Aliases []string
	// Pin puts the memory into the core of its layer. A save that cannot get it
	// (not a user or product memory, untrusted, past the limit) is refused before anything is written.
	Pin bool
	// TrustLimit is the highest trust the sources of this save may get: the channel it came by, as the
	// assembly point says (a person's own command owner, an AI host agent). Empty is agent. A source
	// asks for a lower one with Source.Trust; a quote is always owner (ResolveTrust).
	TrustLimit string
	// Idem makes the save idempotent: a key already applied with the same argument hash returns the memory it
	// recorded without writing; the same key with another hash is ErrIdempotencyConflict (idem.go).
	Idem *Idem
	// Replaces is an older memory the save puts out of date in the same transaction, chosen by the writer: the
	// user's words are replaced too. The save is refused whole when the write policy does not let it replace the
	// old one (new sources all untrusted and the old ones not, ErrUntrusted).
	Replaces string
	// Session is the conversation the save came from (the host's session id, or the MCP server's run when the
	// host gives none). The sighting it records counts under SessionKey(Session): a later save in another
	// session is a confirmation of the memory for its review date (L-1). Empty is a session not known.
	Session string
}

func validKind(k string) bool { return contains(Kinds, k) }

func validScope(s string) bool { return place.ValidScope(s) }

// maxTags is how many tags a memory keeps.
const maxTags = 10

func cleanTags(tags []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] || utf8.RuneCountInString(t) > 50 {
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) == maxTags {
			break
		}
	}
	return out
}

// titleFits says whether t, trimmed, can be a title: one line, not empty, 200 characters at most.
func titleFits(t string) bool {
	return t != "" && !strings.ContainsAny(t, "\r\n") && utf8.RuneCountInString(t) <= 200
}

// checkBodySize refuses a body past the most a memory keeps.
func checkBodySize(body string) error {
	if len(body) > 32<<10 {
		return i18n.Errorf("memory.err.body_size", ErrInvalid)
	}
	return nil
}

func (in *SaveInput) validate() error {
	in.Title = strings.TrimSpace(in.Title)
	if !validKind(in.Kind) || !titleFits(in.Title) {
		return i18n.Errorf("memory.err.check_kind_title", ErrInvalid, strings.Join(Kinds, "|"))
	}
	if err := checkBodySize(in.Body); err != nil {
		return err
	}
	if in.Scope == "" {
		in.Scope = ScopeGlobal
	}
	if !validScope(in.Scope) {
		return i18n.Errorf("memory.err.scope_form", ErrInvalid)
	}
	if !contains(SourceKinds, in.Source.Kind) {
		return i18n.Errorf("memory.err.source_kind", ErrInvalid, strings.Join(SourceKinds, "|"))
	}
	if in.State != "" && !contains(States, in.State) {
		return ErrInvalid
	}
	in.Tags = cleanTags(in.Tags)
	tools, err := cleanTools(in.Tools)
	if err != nil {
		return err
	}
	in.Tools = tools
	if in.Aliases, err = cleanAliases(in.Aliases); err != nil {
		return err
	}
	if err := in.Idem.validate(); err != nil {
		return err
	}
	return in.validateLifecycle()
}

// Save stores a memory with its source, current whatever the source (there is no
// candidate step). Saving the title of a current memory (same kind and scope) again adds the source, the session
// and the day, and is a confirmation of it; a body that differs from the stored one once normalized (BodyKey)
// becomes a new version, the same body makes none (명세 10절). A save of the title of a superseded or removed
// memory makes a new memory. Every save goes through the entry check (ScreenEntry) and the write policy
// (writePolicy) first and writes nothing when they refuse.
func (s *Store) Save(in SaveInput) (Memory, error) {
	m, _, err := s.SaveWith(in)
	return m, err
}

// TopicReplaced is a memory a save replaced because the memory it went into has the same topic, Topic.
type TopicReplaced struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Topic string `json:"topic"`
}

// SaveReport is what a save did besides storing the memory.
type SaveReport struct {
	Superseded []string `json:"superseded,omitempty"` // 이 저장이 대체한 옛 버전(자동 대체 포함: 그것은 원장에도 남는다)
	// Conflicts are the old memories the save left as they were and marked as going against it: the user's words it
	// may not replace (a fact of another scope or topic included), an owner·agent memory an untrusted new one met,
	// or an old memory whose automatic replacement the person undid (replaceTable).
	Conflicts []string `json:"conflicts,omitempty"`
	// Unpinned is a pinned memory this save superseded whose core place the new value could not take (past the
	// limit): the new value stays out of the core and the old one is no longer current.
	Unpinned string `json:"unpinned,omitempty"`
	// TopicMade is the topic the server made from the title for a rule or a decision saved without one: a new key
	// of its scope, so the save replaced nothing by it. Empty when the save gave one.
	TopicMade string `json:"topicMade,omitempty"`
	// BodyChanged is true when the save took the title of a memory that already exists and its body, normalized
	// (BodyKey), differed from the stored one: the memory took the new body as a new version.
	BodyChanged bool `json:"bodyChanged,omitempty"`
	// FieldsKept names the other fields of that same-title save that were given, differ from the stored
	// value and were therefore not applied: tags, topic, tools, aliases, retention, ttlDays, reviewAfterDays. A field the save
	// did not give, or gave with the stored value, is not listed. Change them with Update.
	FieldsKept []string `json:"fieldsKept,omitempty"`

	// TopicReplaced are the memories among Superseded that the save replaced by a topic it did not give: it went into a memory
	// of its title, which has that topic.
	TopicReplaced []TopicReplaced `json:"topicReplaced,omitempty"`

	// ChangeID is the ledger line of the save: revert it to undo the save with
	// everything it replaced. Empty when the save wrote nothing (a replayed idempotency key).
	ChangeID string `json:"changeId,omitempty"`

	// Replayed is the earlier application of the save's idempotency key: nothing was written now.
	Replayed *SaveRequest `json:"-"`

	untrusted []string // Conflicts 가운데 새 버전의 출처가 믿을 수 없는 것뿐이라 남긴 것
	lost      bool     // 갈라진 저장이 말한 글이 지금 글이 아니다: 그 말로 어긋남을 풀지 않는다
}

// saveTrust is the trust a save stands on: the highest of its sources' trusts, as resolveSources gave them.
func (in SaveInput) saveTrust() string {
	t := in.Source.Trust
	for _, src := range in.Extra {
		t = higherTrust(t, src.Trust)
	}
	return t
}

// SaveWith is Save that also replaces, in the same transaction, the current value of its topic seat (the same
// scope, kind group and topic, seat.go) and the memories in in.Supersedes and in.Replaces, whatever their sources
// (「최신이 이긴다」). It does not replace by a topic the server made (TopicMade), by a
// volatile save (the user said it is for now: it lies over the value while it lasts) or by a save standing on
// untrusted sources only (writePolicy: it is kept current beside the value and replaces no trusted memory). A
// pinned memory it replaces hands its core place to the new value when that fits (inheritPinsTx, else Unpinned).
// Once it returns without an error the conflict marks it touches are settled too (settleSaveTx).
func (s *Store) SaveWith(in SaveInput) (Memory, SaveReport, error) {
	var rep SaveReport
	given, err := in.prepare()
	if err != nil {
		return Memory{}, rep, err
	}
	var id string
	var linked []Link
	replayed := func(tx *sql.Tx) (err error) {
		if s.late(tx) == nil {
			return nil
		}
		// 늦은 쓰기로는 처음이다: 도구가 저장 뒤에 거는 연결도 op와 함께 적어야, 다시 왔을 때 남이 뗀 것을 또 걸지 않는다.
		rep.ChangeID = rep.Replayed.ChangeID
		s.late(tx).answers(id)
		linked, err = s.linkEachTx(tx, linksFrom(id, in.Links, in.Who))
		return err
	}
	err = s.changeThenTx(func(tx *sql.Tx) error {
		cs := beginChange(tx)
		defer cs.close(tx)
		var err error
		if id, rep, err = s.saveTx(tx, in, given); err != nil {
			return err
		}
		if rep.Replayed != nil { // 다시 온 키는 쓰지 않았으니 원장 줄도 없다
			return replayed(tx)
		}
		change, who := in.ledgerChange()
		if err := rep.finish(s, tx, cs, change, who); err != nil {
			return err
		}
		if err := rep.unaskedTx(tx, in, id); err != nil {
			return err
		}
		return keepChangeTx(tx, in.Idem, rep.ChangeID)
	}, func(tx *sql.Tx) error {
		if rep.Replayed != nil || id == "" {
			return nil
		}
		return s.settleSaveTx(tx, in, id, &rep)
	}, func(tx *sql.Tx) error {
		id, rep, linked = "", SaveReport{}, nil
		var err error
		if rep.Replayed, err = replayTx(tx, in.Idem, in.applied()); err != nil {
			return err
		} else if rep.Replayed != nil {
			id = rep.Replayed.MemoryID
			return replayed(tx)
		}
		w, err := in.lateSave()
		if err != nil {
			return err
		}
		done, err := s.writeJudgedTx(tx, w)
		if err != nil {
			return err
		}
		id, rep = done.memory, done.rep
		rep.ChangeID, rep.Superseded, rep.Unpinned, rep.BodyChanged, rep.lost = done.change, done.superseded, done.unpinned, done.changed, done.aside
		if id != "" {
			m, err := getTx(tx, id)
			if err != nil {
				return err
			}
			rep.FieldsKept = keptFields(m, in, given)
			if err := rep.unaskedTx(tx, in, id); err != nil {
				return err
			}
		}
		if err := recordTx(tx, in.Idem, id, in.applied(), s.recordedAt(s.nowMs())); err != nil {
			return err
		}
		return keepChangeTx(tx, in.Idem, rep.ChangeID)
	})
	if err != nil {
		return Memory{}, rep, err
	}
	s.recordLinked(linked)
	if r := s.Late.again(); r != nil {
		id, rep.Replayed, rep.ChangeID = r.MemoryID, r, r.ChangeID
	}
	m, err := s.getWritten(id)
	return m, rep, err
}

// settleSaveTx does what the save in of memory id does beside it, in its transaction (changeThenTx): it closes the marks of
// the memories the save replaced, settles the conflict pairs its user's words chose a side of, and marks the memories it goes
// against. A step a rule refuses is left out, but for one a late write has no room for (besideTx).
func (s *Store) settleSaveTx(tx *sql.Tx, in SaveInput, id string, rep *SaveReport) error {
	for _, old := range rep.Superseded {
		if err := s.closeFlagsTx(tx, old, StateSuperseded); err != nil {
			return err
		}
	}
	// 상시 핵심: 요청한 승격도, 대체한 핵심 기억의 자리를 새 값이 잇는 것도 저장의 원장 줄 안에서 했다(finishChangeTx).
	// 사용자 말 출처가 어긋남 쌍의 어느 쪽에 붙었으면 사람이 고른 것이라 쌍을 푼다(settleConflictsAfterQuote).
	if in.Source.Kind == SourceQuote && !rep.lost {
		gone, err := s.settleConflictsAfterQuote(tx, id, in.Source.Excerpt)
		if err != nil {
			return err
		}
		if rep.Unpinned == "" {
			rep.Unpinned = gone
		}
	}
	// 없는 규칙 id는 부르는 쪽이 먼저 거른다.
	mark := func(old, note string) error {
		_, err := s.besideTx(tx, func() error { _, err := s.flagConflictTx(tx, id, old, note, in.Who); return err }, s.markRoom)
		return err
	}
	for _, rule := range in.ConflictsWith {
		if err := mark(rule, "사용자 규칙과 어긋남"); err != nil {
			return err
		}
	}
	for _, old := range rep.Conflicts {
		note := "같은 주제의 사용자 말과 어긋남(대체하지 않음)"
		if slices.Contains(rep.untrusted, old) {
			note = i18n.TIn(i18n.KO, "memory.conflict.untrusted_topic")
		}
		if err := mark(old, note); err != nil {
			return err
		}
	}
	return nil
}

// prepare checks a save before any transaction: the fields, the sources' trust, the entry check and the write
// policy. It gives the lifecycle fields the writer gave, which validate then fills with defaults.
func (in *SaveInput) prepare() (givenLifecycle, error) {
	given := givenLifecycle{Retention: strings.TrimSpace(in.Retention), TTLDays: in.TTLDays, ReviewAfterDays: in.ReviewAfterDays} // validate가 기본값을 채우기 전의 값
	if err := in.validate(); err != nil {
		return given, err
	}
	if err := in.resolveSources(); err != nil {
		return given, err
	}
	if err := in.screenEntry(); err != nil {
		return given, err
	}
	if _, err := checkWrite(in.Who, OpAdd, in.saveTrust()); err != nil {
		return given, err
	}
	if len(in.Supersedes) > 0 || in.Replaces != "" {
		if _, err := checkWrite(in.Who, OpSupersede, in.saveTrust()); err != nil && errors.Is(err, ErrNotAllowed) {
			return given, err
		}
	}
	return given, nil
}

// ledgerChange is the change a save is on its ledger line and who made it: the session defaults to the save's.
func (in SaveInput) ledgerChange() (Change, Who) {
	change := Change{Kind: ChangeSave}
	if in.Replaces != "" || len(in.Supersedes) > 0 {
		change.Kind = ChangeSupersede
	}
	who := in.Who
	if strings.TrimSpace(who.Session) == "" {
		who.Session = in.Session
	}
	return change, who
}

// saveTx is the writes of a save in tx, which the caller opened with its change set and finishes with the ledger
// line and the commit (save; a cleanup report's add and supersede items, which are one change with the others).
// in went through prepare. It gives the id of the memory saved or taken by title; rep.Replayed is set when an
// idempotency key had applied the save before, and nothing was written.
func (s *Store) saveTx(tx *sql.Tx, in SaveInput, given givenLifecycle) (string, SaveReport, error) {
	var rep SaveReport
	var err error
	now := s.nowMs()
	day := in.day(s)
	action := in.applied()
	// 멱등 키: 같은 트랜잭션에서 먼저 본다. 적용된 키면 쓰지 않고 기록한 기억을 지금 상태로 돌려준다.
	if rep.Replayed, err = replayTx(tx, in.Idem, action); err != nil {
		return "", rep, err
	}
	if rep.Replayed != nil {
		return rep.Replayed.MemoryID, rep, nil
	}
	for _, id := range append(slices.Clone(in.Supersedes), in.Replaces) { // 없는 기억을 지목하면 아무것도 쓰지 않는다
		if id == "" {
			continue
		}
		if _, err := getTx(tx, id); err != nil {
			return "", rep, err
		}
	}
	key := TitleKey(in.Title)
	existingID, err := sameTitleTx(tx, in, key)
	if err != nil {
		return "", rep, err
	}
	if existingID != "" {
		before, err := getTx(tx, existingID)
		if err != nil {
			return "", rep, err
		}
		s.late(tx).answers(existingID)
		if err := s.late(tx).touch(existingID); err != nil {
			return "", rep, err
		}
		changed, displaced, err := s.sightTx(tx, existingID, in.Source, in.Session, day, in.Body, now, true)
		if err != nil {
			return "", rep, err
		}
		cur, err := getTx(tx, existingID)
		if err != nil {
			return "", rep, err
		}
		if cur.State == StateCurrent { // 다시 저장으로 자리를 잃었으면(더 새 판이 자리에 있었음) 아무것도 대체하지 않는다
			if rep, err = s.supersedeTx(tx, cur, in, now); err != nil {
				return "", rep, err
			}
		}
		// 본문 밖의 칸(태그·주제 등)은 같은 제목 저장이 바꾸지 않는다: 호출한 쪽이 적용된 것으로 읽지 않게 알린다(S-1).
		// supersedeTx가 rep를 다시 채우므로 그 뒤에 정한다.
		rep.BodyChanged = changed
		rep.outOfSeat(existingID, displaced)
		rep.FieldsKept = keptFields(before, in, given)
		if err := savePinTx(tx, in, existingID, now); err != nil {
			return "", rep, err
		}
		if err := relinkTx(tx, existingID, in.Links, nil, now); err != nil {
			return "", rep, err
		}
		if err := recordTx(tx, in.Idem, existingID, action, s.recordedAt(now)); err != nil {
			return "", rep, err
		}
		return existingID, rep, nil
	}

	m, made, err := s.createTx(tx, in, now)
	if err != nil {
		return "", rep, err
	}
	if rep, err = s.supersedeTx(tx, m, in, now); err != nil {
		return "", rep, err
	}
	rep.TopicMade = made
	// 같은 자리(범위·종류 무리·주제)의 옛 현재값은 여기서 새 기억에 자리를 내준다(최신이 이긴다, seat.go). 휘발·믿을 수
	// 없는 출처의 저장은 자리를 차지하지 않아 아무것도 대체하지 않는다(seatOf).
	displaced, err := settleSeatTx(tx, m.ID, now)
	if err != nil {
		return "", rep, err
	}
	rep.outOfSeat(m.ID, displaced)
	if err := savePinTx(tx, in, m.ID, now); err != nil {
		return "", rep, err
	}
	if err := relinkTx(tx, m.ID, in.Links, nil, now); err != nil {
		return "", rep, err
	}
	if err := recordTx(tx, in.Idem, m.ID, action, s.recordedAt(now)); err != nil {
		return "", rep, err
	}
	return m.ID, rep, nil
}

// outOfSeat adds the memories that memory id put out of its topic seat to those the save replaced.
func (rep *SaveReport) outOfSeat(id string, displaced []Displaced) {
	for _, d := range displaced {
		if d.Winner == id && !slices.Contains(rep.Superseded, d.Before.ID) {
			rep.Superseded = append(rep.Superseded, d.Before.ID)
		}
	}
}

// unaskedTx notes the memories the save in of memory id replaced by a topic it did not give (TopicReplaced).
func (rep *SaveReport) unaskedTx(tx *sql.Tx, in SaveInput, id string) error {
	m, err := getTx(tx, id)
	if err != nil || m.Topic == "" || m.Topic == TopicKey(in.Topic) {
		return err
	}
	for _, old := range rep.Superseded {
		if old == in.Replaces || slices.Contains(in.Supersedes, old) {
			continue
		}
		was, err := getTx(tx, old)
		if err != nil {
			return err
		}
		rep.TopicReplaced = append(rep.TopicReplaced, TopicReplaced{ID: old, Title: was.Title, Topic: m.Topic})
	}
	return nil
}

// createTx makes the memory of the save in, written at now, with its sources, its session and its first version. It takes no
// topic seat yet: the caller settles that. made is the topic it gave a rule or a decision that came without one.
func (s *Store) createTx(tx *sql.Tx, in SaveInput, now int64) (m Memory, made string, err error) {
	at := in.At
	if at == 0 {
		at = now
	}
	// LegacyID가 있는 저장에는 주제를 지어 붙이지 않는다.
	if KindGroup(in.Kind) == GroupRule && TopicKey(in.Topic) == "" && in.LegacyID == "" {
		if in.Topic, err = newTopicTx(tx, in.Scope, in.Project, in.Title); err != nil {
			return m, "", err
		}
		made = in.Topic
	}
	m = in.newMemory(at, now)
	if m.ID, err = s.late(tx).newID(); err != nil {
		return m, "", err
	}
	s.late(tx).answers(m.ID)
	for _, src := range in.Extra {
		if !contains(SourceKinds, src.Kind) {
			return m, "", ErrInvalid
		}
	}
	if err := insertMemoryTx(tx, m, append([]Source{in.Source}, in.Extra...), now); err != nil {
		return m, "", err
	}
	return m, made, recordCreationSessionTx(tx, m.ID, in.Session, now)
}

// insertMemoryTx writes the row of the new memory m, its sources, its first version and its index row at now.
func insertMemoryTx(tx *sql.Tx, m Memory, srcs []Source, now int64) error {
	var legacy any
	if m.LegacyID != "" {
		legacy = m.LegacyID
	}
	tags, _ := json.Marshal(m.Tags)
	if _, err := tx.Exec(`INSERT INTO memories(id,kind,scope,project,state,title,title_key,body,tags,version,created_at,updated_at,legacy_id,
		retention,review_days,review_at,expires_at,topic,tools,aliases) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, m.ID, m.Kind, m.Scope, m.Project, m.State, m.Title, TitleKey(m.Title), m.Body, string(tags), m.Version, m.CreatedAt, m.UpdatedAt, legacy,
		m.Retention, m.ReviewDays, m.ReviewAt, m.ExpiresAt, m.Topic, toolsJSON(m.Tools), aliasesJSON(m.Aliases)); err != nil {
		return err
	}
	noteCreatedTx(tx, m.ID)
	for _, src := range srcs {
		if err := addSourceTx(tx, m.ID, src, now); err != nil {
			return err
		}
	}
	if err := versionTx(tx, m, "create", "", now); err != nil {
		return err
	}
	return syncIndexTx(tx, m.ID) // 색인: 새 기억의 줄과 늦은 줄(쓰기 트랜잭션 끝)
}

// newMemory is the memory the save makes when it goes into none by its title, made at at and written at now, without an id.
func (in SaveInput) newMemory(at, now int64) Memory {
	state := in.State
	if state == "" {
		state = StateCurrent
	}
	m := Memory{Kind: in.Kind, Scope: in.Scope, Project: in.Project, State: state, Title: in.Title,
		Body: in.Body, Tags: in.Tags, Version: 1, CreatedAt: at, UpdatedAt: now, LegacyID: in.LegacyID, Tools: in.Tools, Aliases: in.Aliases}
	in.lifecycle(&m, at)
	return m
}

// day is the day the save is sighted on.
func (in SaveInput) day(s *Store) string {
	if in.Day == "" {
		return Day(s.Now())
	}
	return in.Day
}

// applied is what the save is in save_requests.
func (in SaveInput) applied() string {
	if in.Replaces != "" {
		return ApplySupersede
	}
	return ApplySave
}

// finish writes the save's ledger line in tx (finishChangeTx) and says in rep what it holds: the change id, and
// a pinned memory the save replaced whose core place the new value could not take (Unpinned).
func (rep *SaveReport) finish(s *Store, tx *sql.Tx, cs *changeSet, c Change, who Who) error {
	id, err := s.finishChangeTx(tx, cs, c, who)
	if err != nil {
		return err
	}
	rep.ChangeID = id
	if len(cs.dropped) > 0 {
		rep.Unpinned = cs.dropped[0].Memory
	}
	return nil
}

// sameTitleTx is the current memory a save of in's kind, scope and title (key) goes to, or "" for a new memory. Of
// the current memories of that kind, scope, title and volatility (a volatile save lies over a lasting value and a
// lasting save does not go into one that expires, 명세 10절), oldest first, it is the first the save may write to:
// one whose body is the save's (or the save brings none), so only the source is added, or one the write policy
// lets this save write over (writePolicy OpEdit with the save's trust). A trusted memory an untrusted save may not
// write over is passed by, and an untrusted memory already beside it takes the save instead, so saving the same
// untrusted text again does not make one more memory each time (명세 7절·10절). A save with a LegacyID stays apart.
func sameTitleTx(q querier, in SaveInput, key string) (string, error) {
	if in.LegacyID != "" {
		return "", nil
	}
	permit, err := checkWrite(in.Who, OpEdit, in.saveTrust())
	if err != nil {
		return "", err
	}
	titled, err := titledTx(q, in, key)
	if err != nil {
		return "", err
	}
	for _, m := range titled {
		if in.mayGoInto(m, permit) {
			return m.ID, nil
		}
	}
	return "", nil
}

// mayGoInto says whether the save may go into m, a memory of its title: the texts agree, or the save's sources may write
// over m.
func (in SaveInput) mayGoInto(m Memory, permit Permit) bool {
	return strings.TrimSpace(in.Body) == "" || BodyKey(in.Body) == BodyKey(m.Body) || permit.mayWriteOver(m.Trust)
}

// titledTx are the current memories of in's kind, scope, title (key) and volatility, oldest first.
func titledTx(q querier, in SaveInput, key string) ([]Memory, error) {
	// 현재값만 제목으로 찾는다. 대체된·치운 기억의 제목으로 저장하면 새 기억이 된다: 스키마 8은 거절한 후보(옛 hidden)와
	// 만료·치움(옛 stale)을 같은 removed로 두므로 옛 숨김 되살리기를 따로 가를 수 없다.
	rows, err := q.Query(`SELECT id FROM memories WHERE kind=? AND `+sameScopeSQL+` AND title_key=? AND state=? AND (retention=?)=? ORDER BY created_at, id`,
		in.Kind, in.Scope, in.Project, key, StateCurrent, RetentionVolatile, in.Retention == RetentionVolatile)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close() // 다 읽고 닫은 뒤에 기억을 읽는다: 연결 하나를 쥔 채 다시 읽으면 막힌다
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Memory
	for _, id := range ids {
		m, err := getTx(q, id)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// givenLifecycle is the retention, ttlDays and reviewAfterDays the caller gave, before validate fills the
// defaults in (volatile 7 days, durable review 90 days), so a default is not taken for a value the caller gave.
type givenLifecycle struct {
	Retention                string
	TTLDays, ReviewAfterDays int
}

// keptFields lists the fields of in that a save of an existing title gave with a value other than the stored
// one: that path only adds the source, so they were not applied. A field the caller did not give is not
// compared; the lifecycle fields are compared by the value given.
func keptFields(cur Memory, in SaveInput, given givenLifecycle) []string {
	sorted := func(a []string) []string { return slices.Sorted(slices.Values(a)) }
	var out []string
	if len(in.Tags) > 0 && !slices.Equal(sorted(in.Tags), sorted(cur.Tags)) {
		out = append(out, "tags")
	}
	if in.Topic != "" && TopicKey(in.Topic) != TopicKey(cur.Topic) {
		out = append(out, "topic")
	}
	if len(in.Tools) > 0 && !slices.Equal(sorted(in.Tools), sorted(cur.Tools)) {
		out = append(out, "tools")
	}
	if len(in.Aliases) > 0 && !slices.Equal(sorted(in.Aliases), sorted(cur.Aliases)) {
		out = append(out, "aliases")
	}
	if given.Retention != "" && in.Retention != cur.Retention { // in.Retention is the checked class of the given name
		out = append(out, "retention")
	}
	if given.TTLDays > 0 && (cur.Retention != RetentionVolatile || int64(given.TTLDays)*dayMs != cur.ExpiresAt-cur.CreatedAt) {
		out = append(out, "ttlDays")
	}
	if given.ReviewAfterDays > 0 && given.ReviewAfterDays != cur.ReviewDays {
		out = append(out, "reviewAfterDays")
	}
	return out
}

// savePinTx pins the saved memory in the save's transaction when the save asks for it: a save that cannot
// get the core (not confirmed, not a user or product memory, past the limit) is refused whole (S3 명세 2.6).
// The save is the user's words or an explicit ask, so the memory's own protection is not checked again.
func savePinTx(tx *sql.Tx, in SaveInput, id string, now int64) error {
	if !in.Pin {
		return nil
	}
	m, err := getTx(tx, id)
	if err != nil || m.Pinned {
		return err
	}
	return pinTx(tx, &m, true, in.Who, now)
}

// SessionKey is the session a sighting counts under: session trimmed, and the key of a subagent
// ("<session>/<agent>", the host request key) folded into the session before the slash, so what a subagent
// saves counts as its parent's conversation. "" stays "" (a session not known).
func SessionKey(session string) string {
	session, _, _ = strings.Cut(session, "/")
	return strings.TrimSpace(session)
}

// recordSightingTx records that memory id came up on day in session: in sightings by (memory, day), as
// before schema 6, and in sighting_sessions by (memory, session, day), which the confirmation counts (E-1).
// A session not known goes under legacySession with the old sightings.
func recordSightingTx(tx *sql.Tx, id, session, day string, now int64) error {
	if _, err := tx.Exec(`INSERT OR IGNORE INTO sightings(memory_id, day) VALUES(?,?)`, id, day); err != nil {
		return err
	}
	key := SessionKey(session)
	if key == "" {
		key = legacySession
	}
	_, err := tx.Exec(`INSERT OR IGNORE INTO sighting_sessions(memory_id, session, day, at) VALUES(?,?,?,?)`, id, key, day, now)
	return err
}

// recordCreationSessionTx records the session a memory was made in, in sighting_sessions only: it is no sighting
// day, but it keeps which sessions a memory came from (the cleanup agent's material reads them). A session not
// known records nothing.
func recordCreationSessionTx(tx *sql.Tx, id, session string, now int64) error {
	key := SessionKey(session)
	if key == "" {
		return nil
	}
	// 날 칸은 비운다: 만든 세션은 다시 나온 날이 아니다(sightings·날별 집계가 빈 날을 건너뛴다).
	_, err := tx.Exec(`INSERT OR IGNORE INTO sighting_sessions(memory_id, session, day, at) VALUES(?,?,'',?)`, id, key, now)
	return err
}

// sightTx records that memory id came up again in session on day with src, the save of its title once more. It
// is a confirmation of the memory for its review date whatever the session (every edit and every repeated save counts as
// one). body is the save's body: one that differs from the stored body once normalized (BodyKey)
// replaces it as a new version and changed is true; the same body or none changes nothing of the memory and makes
// no version, only the source and the sighting are added (명세 10절 「정규화한 본문이 같으면 판을 올리지 않는다」).
// The save path looks up current memories only, so a superseded or removed one never comes back by its title.
//
// seats says that the memory takes the topic seat that the trust of src lets it have, as a new memory would (settleSeatTx):
// that is a new version, and displaced are the memories it put out of the seat. Without seats the caller settles it
// (reseatTx).
func (s *Store) sightTx(tx *sql.Tx, id string, src Source, session, day, body string, now int64, seats bool) (changed bool, displaced []Displaced, err error) {
	m, err := getTx(tx, id)
	if err != nil {
		return false, nil, err
	}
	if _, err := s.late(tx).noteSeatedTx(tx, m, []Source{src}, m.ID); err != nil {
		return false, nil, err
	}
	if err := addSourceTx(tx, m.ID, src, now); err != nil {
		return false, nil, err
	}
	if err := recordSightingTx(tx, m.ID, session, day, now); err != nil {
		return false, nil, err
	}
	if m.State == StateCurrent {
		// 짧은 주기의 기억은 이 저장이 옮긴 날을 적어 둔다: 뒤의 쓰기가 남기는 「고치기 전」과 되돌리기가 옮기기 전의
		// 날을 안다. 적지 않으면 되돌려도 확인한 것으로 남아 빠졌던 기억이 돌아온다.
		from := m.ReviewAt
		said := m
		if strings.TrimSpace(body) != "" {
			said.Body = body
		}
		m.confirm(s.late(tx).confirmed(m, said, now))
		noteSaidTx(tx, m.ID, src)
		if m.hasShortPeriod() && m.ReviewAt != from {
			noteReviewMoveTx(tx, m.ID, from, m.ReviewAt)
		}
		if err := s.closeSeenSplitsTx(tx, m.ID, splitReviewed); err != nil {
			return false, nil, err
		}
	}
	reason := ""
	if changed = strings.TrimSpace(body) != "" && BodyKey(body) != BodyKey(m.Body); changed {
		m.Body, reason = body, "다시 저장: 새 본문 "+day
	} else if seats {
		// 버전을 올려야 자리에서 나중에 바뀐 쪽이 되고, 되돌릴 때 앞의 모습이 원장에 있다.
		if gains, err := outOfStepTx(tx, m.ID); err != nil {
			return false, nil, err
		} else if gains {
			reason = "다시 저장: 주제의 자리 " + day
		}
	}
	if reason != "" {
		m.Version++
		m.UpdatedAt = now
		displaced, err = writeSeatTx(tx, m, "update", reason, now)
		return changed, displaced, err
	}
	// 같은 본문: 판을 올리지 않는다. 확인은 재검토일에만 남는다(판 스냅숏에 들지 않는 칸이다).
	if _, err := tx.Exec(`UPDATE memories SET review_at=? WHERE id=?`, m.ReviewAt, m.ID); err != nil {
		return false, nil, err
	}
	return false, nil, syncIndexTx(tx, m.ID)
}

// BodyKey is the normalized form two bodies are compared by: Unicode NFC, line ends and runs of spaces made one
// space, trimmed. Two bodies with the same key say the same thing, so a save or an edit of one over the other
// makes no new version. Case and punctuation count.
func BodyKey(body string) string { return strings.Join(strings.Fields(norm.NFC.String(body)), " ") }

// newTopicTx is a topic for a rule or a decision of scope saved without one: the title's key (TopicKey, at most
// newTopicRunes characters), with "-2", "-3", ... when a current memory of scope already has it. A made topic is
// new in its scope, so the save takes a seat of its own and replaces nothing by a topic it did not choose.
func newTopicTx(q querier, scope, project, title string) (string, error) {
	base := TopicKey(title)
	if r := []rune(base); len(r) > newTopicRunes {
		base = strings.TrimSpace(string(r[:newTopicRunes]))
	}
	if base == "" {
		base = "topic"
	}
	for n := 1; ; n++ {
		topic := base
		if n > 1 {
			topic = fmt.Sprintf("%s-%d", base, n)
		}
		var hit int
		err := q.QueryRow(`SELECT COUNT(*) FROM memories WHERE `+sameScopeSQL+` AND topic=? AND state=?`, scope, project, topic, StateCurrent).Scan(&hit)
		if err != nil {
			return "", err
		}
		if hit == 0 {
			return topic, nil
		}
	}
}

// newTopicRunes is the most characters of a topic made from a title.
const newTopicRunes = 60

// AddSource attaches another source to an existing memory without a new version.
func (s *Store) AddSource(id string, src Source) error {
	if !contains(SourceKinds, src.Kind) {
		return ErrInvalid
	}
	t, err := ResolveTrust("", src.Kind, src.Trust) // 통로를 모르는 붙이기는 agent까지
	if err != nil {
		return err
	}
	src.Trust, src.Excerpt = t, truncateBytes(MaskSecrets(src.Excerpt), 8<<10)
	return insertSourceTx(s.db, NewID("s-"), id, src, s.atOr(src.At))
}

func (s *Store) atOr(at int64) int64 {
	if at != 0 {
		return at
	}
	return s.nowMs()
}

// points says whether src has something to keep: a source with nothing to point at is not attached (addSourceTx).
func (src Source) points() bool {
	return src.Ref != "" || src.Excerpt != "" || src.Kind == SourceSession || storedTrust(src) != ""
}

// addSourceTx attaches src to memory id. A source with nothing to point at is left out, unless it carries
// a trust other than its kind's: dropping a lowered one would make the memory read as trusted.
func addSourceTx(tx *sql.Tx, id string, src Source, now int64) error {
	if !src.points() {
		return nil
	}
	at := src.At
	if at == 0 {
		at = now
	}
	src.Excerpt, _ = storedExcerpt(src.Excerpt)
	return insertSourceTx(tx, NewID("s-"), id, src, at)
}

func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func writeTx(tx *sql.Tx, m Memory, action, reason string, now int64) error {
	_, err := writeSeatTx(tx, m, action, reason, now)
	return err
}

// writeSeatTx is writeTx that also gives the memories the write put out of their topic seat (settleSeatTx): an edit
// that moves a memory into a seat held by another one, or the other way round. The caller that tells the result
// (Update) hands a pinned loser's core place to the winner.
func writeSeatTx(tx *sql.Tx, m Memory, action, reason string, now int64) ([]Displaced, error) {
	// 변경 기록부가 붙은 트랜잭션이면 고치기 직전의 판을 원장 줄 몫으로 남긴다(revert.go). 자리를 빼앗겨 대체되는 기억도
	// 여기를 지나므로 밀려난 기억이 빠지지 않는다(계획 T3, T1 검토 F4).
	if err := noteBeforeTx(tx, m.ID); err != nil {
		return nil, err
	}
	// 상시 핵심은 현재값인 user·제품 기억이 한도 안에 있을 때만이다: 옮기거나 늘리면 핵심에서 빠진다(S3).
	// 대체·치움은 핵심 층이 현재값만 읽어 빠지고, 표시는 남겨 대체한 새 판이 그 자리를 잇게 한다.
	if m.Pinned && action != "pin" && m.State == StateCurrent && !stillPinned(tx, m) {
		m.Pinned = false
	}
	tags, _ := json.Marshal(m.Tags)
	if _, err := tx.Exec(`UPDATE memories SET kind=?,scope=?,project=?,state=?,title=?,title_key=?,body=?,tags=?,version=?,updated_at=?,superseded_by=?,stale_reason=?,
		retention=?,review_days=?,review_at=?,expires_at=?,topic=?,tools=?,aliases=?,pinned=? WHERE id=?`,
		m.Kind, m.Scope, m.Project, m.State, m.Title, TitleKey(m.Title), m.Body, string(tags), m.Version, m.UpdatedAt, m.SupersededBy, m.StaleReason,
		m.Retention, m.ReviewDays, m.ReviewAt, m.ExpiresAt, m.Topic, toolsJSON(m.Tools), aliasesJSON(m.Aliases), m.Pinned, m.ID); err != nil {
		return nil, err
	}
	// 주제 자리는 고친 기억이 들어간 뒤에 맞춘다: 같은 자리의 옛 현재값은 여기서 대체된다(seat.go).
	displaced, err := settleSeatTx(tx, m.ID, now)
	if err != nil {
		return nil, err
	}
	if err := syncIndexTx(tx, m.ID); err != nil { // 색인: 고친 기억의 줄과 늦은 줄(쓰기 트랜잭션 끝)
		return nil, err
	}
	return displaced, versionTx(tx, m, action, reason, now)
}

func versionTx(tx *sql.Tx, m Memory, action, reason string, now int64) error {
	m.Sources, m.Days, m.Links = nil, nil, nil
	return insertVersionTx(tx, m, action, reason, now)
}

// insertVersionTx is versionTx that keeps m whole.
func insertVersionTx(tx *sql.Tx, m Memory, action, reason string, now int64) error {
	snap, _ := json.Marshal(m)
	_, err := tx.Exec(`INSERT INTO memory_versions(memory_id,version,action,reason,at,snapshot) VALUES(?,?,?,?,?,?)`, m.ID, m.Version, action, reason, now, string(snap))
	return err
}

type querier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
}

const memoryCols = `id,kind,scope,project,state,title,body,tags,version,created_at,updated_at,superseded_by,stale_reason,COALESCE(legacy_id,''),
	retention,review_days,review_at,expires_at,topic,tools,pinned,aliases`

func scanMemory(row interface{ Scan(...any) error }) (Memory, error) {
	var m Memory
	var tags, tools, aliases string
	if err := row.Scan(&m.ID, &m.Kind, &m.Scope, &m.Project, &m.State, &m.Title, &m.Body, &tags, &m.Version, &m.CreatedAt, &m.UpdatedAt, &m.SupersededBy, &m.StaleReason, &m.LegacyID,
		&m.Retention, &m.ReviewDays, &m.ReviewAt, &m.ExpiresAt, &m.Topic, &tools, &m.Pinned, &aliases); err != nil {
		return m, err
	}
	m.Aliases = parseAliases(aliases)
	m.AppliesTo = place.AppliesTo(m.Scope)
	_ = json.Unmarshal([]byte(tools), &m.Tools)
	if len(m.Tools) == 0 {
		m.Tools = nil
	}
	_ = json.Unmarshal([]byte(tags), &m.Tags)
	if m.Tags == nil {
		m.Tags = []string{}
	}
	return m, nil
}

func getTx(q querier, id string) (Memory, error) {
	m, err := scanMemory(q.QueryRow(`SELECT `+memoryCols+` FROM memories WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return m, err
	}
	m.Trust, err = memoryTrustTx(q, id)
	return m, err
}

// Get reads one memory with its sources and sighting days.
func (s *Store) Get(id string) (Memory, error) {
	m, err := getTx(s.db, id)
	if err != nil {
		return m, err
	}
	rows, err := s.db.Query(`SELECT id,kind,ref,excerpt,hash,at,trust FROM sources WHERE memory_id=? ORDER BY at, id`, id)
	if noTrustColumn(err) { // 판 4 사본으로 복구된 DB: 등급은 kind로 읽는다
		rows, err = s.db.Query(`SELECT id,kind,ref,excerpt,hash,at,'' FROM sources WHERE memory_id=? ORDER BY at, id`, id)
	}
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var src Source
		if err := rows.Scan(&src.ID, &src.Kind, &src.Ref, &src.Excerpt, &src.Hash, &src.At, &src.Trust); err != nil {
			return m, err
		}
		m.Sources = append(m.Sources, src)
	}
	drows, err := s.db.Query(`SELECT day FROM sightings WHERE memory_id=? ORDER BY day`, id)
	if err != nil {
		return m, err
	}
	defer drows.Close()
	for drows.Next() {
		var d string
		_ = drows.Scan(&d)
		m.Days = append(m.Days, d)
	}
	if err := rows.Err(); err != nil {
		return m, err
	}
	links, err := s.LinksOf(id)
	if err != nil {
		return m, err
	}
	if len(links) > 0 {
		m.Links = links
	}
	return m, nil
}

// UpdateInput changes a memory. Nil fields stay.
type UpdateInput struct {
	ID              string
	ExpectedVersion int // 0이면 판본을 확인하지 않는다
	Kind            *string
	Title           *string
	Body            *string
	Tags            *[]string
	Tools           *[]string // 도구 트리거를 바꾼다(빈 목록이면 없앤다)
	Aliases         *[]string // 별칭을 통째로 바꾼다(빈 목록이면 비운다). 한도를 넘으면 ErrInvalid(aliases.go)
	Scope           *string
	Project         *string
	Topic           *string // 주제를 바꾼다(이전 계획, S4)
	State           *string
	Reason          string
	Action          string
	Who             Who    // 비우면 사람. Who.UserQuote가 있으면 그 말이 고친 기억의 사용자 말 출처로 남는다
	ExpectState     string // 비우지 않으면 지금 상태가 이것일 때만 고친다(자동 확정이 겹치지 않게)
	Idem            *Idem  // 멱등 키: 같은 키·같은 해시로 다시 오면 쓰지 않고 지금 기억을 돌려준다(idem.go)
	// Link and Unlink are links to make and remove in the update's own transaction: part of its change (one ledger
	// line), so reverting the update brings them back.
	Link   []LinkTo
	Unlink []UnlinkOf
	// Sources are new grounds of the change, attached in its transaction. Their trust is set under
	// TrustLimit (the channel's highest, empty is agent) as a save's is.
	Sources    []Source
	TrustLimit string
	// changeKind is the kind of change the ledger line keeps (Change.Kind) when the caller is a path of its own
	// (the daily tidy's expiry and map move); empty is update or remove.
	changeKind string
	// op, when set, is the operation the write policy is asked for instead of edit or remove: OpChoose for the text
	// chosen of a split, which a channel that may not edit does.
	op string
	// labels says that the writer only put a label on the memory and did not look at what it says (a topic item of a cleanup
	// report, or an edit item of its topic or tags alone): the update is no confirmation (confirmsReview).
	labels bool
	// merges says that the update merges a split text (LearnResolve): the mark closes with that, until it is undone, and not for
	// being seen (closeSeenSplitsTx).
	merges bool
	// ReviewAfterDays is the review period in days from now on, 1 to 3,650; 0 leaves it. A held memory
	// (HeldForReview) takes a period of DefaultReviewDays or longer only with an edit of its title or body, or with a
	// reviewed mark (ReviewedWith): the period alone would put it in again with nobody having looked at it.
	ReviewAfterDays int
}

// Update edits a memory and records a new version. Any writer changes any memory, the user's words included,
// without the user's words or a confirmation: every version stays in the history. What
// holds is the entry check (ScreenEntry: the new title, body, topic, tags, aliases and sources) and the write
// policy (writePolicy: edit, or remove for a move to removed): sources that are all untrusted do not rewrite an
// owner or agent memory (ErrUntrusted). An edit that changes nothing once normalized (the same body by BodyKey,
// every other field as it is, no new source) makes no version and returns the memory as it is.
func (s *Store) Update(in UpdateInput) (Memory, error) {
	m, _, err := s.UpdateWith(in)
	return m, err
}

// UpdateReport is what an update did besides changing the memory.
type UpdateReport struct {
	// Replayed is the earlier application of the update's idempotency key: nothing was written now.
	Replayed *SaveRequest
	// Superseded are the memories the update put out of their topic seat (the newest value of a place wins,
	// seat.go): an edit that moves a memory into a place another one holds.
	Superseded []string
	// Unpinned is a pinned memory among them whose core place the memory now in the seat could not take (past
	// the limit): it stays out of the core.
	Unpinned string
	// ChangeID is the ledger line of the update: revert it to undo the update with the
	// memories it put out of their seat. Empty when nothing was written (an edit that changes nothing, a replay).
	ChangeID string
}

// UpdateWith is Update that also says what else it did (UpdateReport). For an idempotency key that came before
// (in.Idem) it gives the earlier application: then nothing was written and the memory comes back as it is now.
// The key is checked before anything else (a stale ExpectedVersion of the retried call does not matter) and
// recorded in the update's transaction. A pinned memory the update put out of its topic seat hands its core place
// to the memory now in the seat when that fits (inheritPinsTx, as a save's replacement does), else Unpinned says so. Once it
// returns without an error the conflict marks it touches are settled too (settleUpdateTx).
func (s *Store) UpdateWith(in UpdateInput) (Memory, UpdateReport, error) {
	var rep UpdateReport
	if err := in.Idem.validate(); err != nil {
		return Memory{}, rep, err
	}
	var m Memory
	var post *updatePost
	removes := false // 이 고침이 기억을 치웠는가
	kind := in.changeKind
	if kind == "" {
		kind = ChangeUpdate
		if in.State != nil && *in.State == StateRemoved {
			kind = ChangeRemove
		}
	}
	err := s.changeThenTx(func(tx *sql.Tx) error {
		var err error
		if err = s.late(tx).edits(in.ID); err != nil {
			return err
		}
		if rep.Replayed, err = replayTx(tx, in.Idem, ApplyUpdate); err != nil || rep.Replayed != nil {
			return err
		}
		cs := beginChange(tx)
		defer cs.close(tx)
		if m, post, err = s.update(tx, in); err != nil {
			return err
		}
		if err := relinkTx(tx, in.ID, in.Link, in.Unlink, s.nowMs()); err != nil {
			return err
		}
		// 핵심 자리 잇기와 원장 줄은 고침과 같은 트랜잭션이다: 자리를 빼앗긴 기억도 그 줄에 들어 함께 되돌려진다(T1 검토 F4).
		if rep.ChangeID, err = s.finishChangeTx(tx, cs, Change{Kind: kind, Basis: in.Reason}, in.Who); err != nil {
			return err
		}
		if err := keepChangeTx(tx, in.Idem, rep.ChangeID); err != nil {
			return err
		}
		for _, id := range cs.order {
			if b := cs.before[id]; id != in.ID && b.State == StateCurrent {
				if cur, err := getTx(tx, id); err == nil && cur.State == StateSuperseded {
					rep.Superseded = append(rep.Superseded, id)
				}
			}
		}
		if len(cs.dropped) > 0 {
			rep.Unpinned = cs.dropped[0].Memory
		}
		// 원장에 남은 고치기 전의 상태로 본다: 이미 치운 기억을 또 치우면 버전만 늘어나므로 저장처럼 본다
		b, ok := cs.before[in.ID]
		removes = ok && b.State != StateRemoved && m.State == StateRemoved
		return nil
	}, func(tx *sql.Tx) error {
		if post != nil {
			if err := s.settleUpdateTx(tx, *post); err != nil {
				return err
			}
		}
		for _, id := range rep.Superseded {
			if err := s.closeFlagsTx(tx, id, StateSuperseded); err != nil {
				return err
			}
		}
		return nil
	}, func(tx *sql.Tx) error {
		m, post, rep, removes = Memory{}, nil, UpdateReport{}, false
		var err error
		if rep.Replayed, err = replayTx(tx, in.Idem, ApplyUpdate); err != nil || rep.Replayed != nil {
			return err
		}
		w, err := s.lateUpdate(in, kind)
		if err != nil {
			return err
		}
		done, err := s.writeJudgedTx(tx, w)
		if err != nil {
			return err
		}
		rep.ChangeID, rep.Superseded, rep.Unpinned, removes = done.change, done.superseded, done.unpinned, done.removed
		if done.memory != "" {
			if m, err = getTx(tx, done.memory); err != nil {
				return err
			}
			post = &updatePost{m: m}
			if !done.aside {
				post.quote = userWordsOf(in.Who, w.srcs)
			}
		}
		if err := recordTx(tx, in.Idem, in.ID, ApplyUpdate, s.recordedAt(s.nowMs())); err != nil {
			return err
		}
		return keepChangeTx(tx, in.Idem, rep.ChangeID)
	}, func(used int64) error {
		if removes && s.RemovalRoom != nil {
			return s.RemovalRoom(used)
		}
		return s.Room(used)
	})
	if err != nil {
		return m, rep, err
	}
	if r := s.Late.again(); r != nil {
		r.MemoryID = in.ID
		rep.Replayed, rep.ChangeID = r, r.ChangeID
	}
	if rep.Replayed != nil {
		m, err := s.getWritten(rep.Replayed.MemoryID)
		return m, rep, err
	}
	m, err = s.getWritten(m.ID)
	return m, rep, err
}

// updatePost is what an update does beside it once it is written: the conflict marks it settles (settleUpdateTx).
type updatePost struct {
	m     Memory
	quote string
}

// update is the body of Update in its transaction tx; the caller ends the change and then runs settleUpdateTx with the
// post it gives (nil for an update that changed nothing).
func (s *Store) update(tx *sql.Tx, in UpdateInput) (Memory, *updatePost, error) {
	m, err := getTx(tx, in.ID)
	if err != nil {
		return m, nil, err
	}
	if in.ExpectedVersion != 0 && in.ExpectedVersion != m.Version {
		return m, nil, ErrVersionConflict
	}
	if in.ExpectState != "" && m.State != in.ExpectState {
		return m, nil, fmt.Errorf("%w: %s %s", ErrAutoSkip, in.ID, m.State)
	}
	was := m
	m.holdReview() // 고치기 전의 상태와 고친 시각으로 굳힌다: 확인이 아닌 수정이 90일 시계를 되감지 못하게
	// 고침의 새 출처: 출처가 믿을 수 없는 것뿐인 고침은 사용자 말 없이 owner·agent 기억을 고쳐 쓰지 못한다(D7,
	// 대체와 같은 규칙). 출처는 고침과 같은 트랜잭션에 붙어, 붙이지 못하면 고침도 남지 않는다.
	srcs, permit, err := in.permitted()
	if err != nil {
		return m, nil, err
	}
	if len(srcs) > 0 && !permit.mayWriteOver(m.Trust) {
		return m, nil, fmt.Errorf("%w: %s", ErrUntrusted, in.ID)
	}
	before := m
	held := before.HeldForReview(s.Now())
	if err := attachQuoteTx(tx, in.Who, s.nowMs(), in.ID); err != nil {
		return m, nil, err
	}
	for _, src := range srcs {
		if err := addSourceTx(tx, m.ID, src, s.nowMs()); err != nil {
			return m, nil, err
		}
	}
	if in.Kind != nil {
		if !validKind(*in.Kind) {
			return m, nil, ErrInvalid
		}
		m.Kind = *in.Kind
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if !titleFits(t) {
			return m, nil, ErrInvalid
		}
		m.Title = t
	}
	if in.Body != nil && *in.Body != m.Body {
		// 쓴 컴퓨터가 이미 받아들여 결과를 싣고 온 글은 길어도 적는다: 거절하면 쓴 사람이 성공으로 들은 글을 잃는다.
		if l := s.late(tx); l == nil || l.Mine == nil {
			if err := checkBodySize(*in.Body); err != nil {
				return m, nil, err
			}
		}
		m.Body = *in.Body
	}
	if in.Tags != nil {
		m.Tags = cleanTags(*in.Tags)
	}
	if in.Tools != nil {
		tools, err := cleanTools(*in.Tools)
		if err != nil {
			return m, nil, err
		}
		m.Tools = tools
	}
	if in.Aliases != nil {
		aliases, err := cleanAliases(*in.Aliases)
		if err != nil {
			return m, nil, err
		}
		m.Aliases = aliases
	}
	if in.Scope != nil {
		if !validScope(*in.Scope) {
			return m, nil, ErrInvalid
		}
		m.Scope = *in.Scope
	}
	if in.Project != nil {
		m.Project = *in.Project
	}
	if in.Topic != nil {
		m.Topic = TopicKey(*in.Topic)
	}
	if in.ReviewAfterDays != 0 {
		if err := checkReviewDays(in.ReviewAfterDays); err != nil {
			return m, nil, err
		}
		m.ReviewDays = in.ReviewAfterDays
		if held && in.ReviewAfterDays >= DefaultReviewDays && !saysOtherwise(before, m) {
			return m, nil, i18n.Errorf("memory.err.review_held_period", ErrInvalid, DefaultReviewDays)
		}
	}
	if in.State != nil {
		if !contains(States, *in.State) {
			return m, nil, i18n.Errorf("memory.err.state_value", ErrInvalid)
		}
		m.State = *in.State
		if m.State != StateSuperseded {
			m.SupersededBy, m.StaleReason = "", ""
		} else if in.Reason != "" {
			m.StaleReason = in.Reason
		}
	}
	if (in.Action == "" || in.Action == "edit" || in.Action == "update") && len(srcs) == 0 && in.Who.quote() == "" && sameContent(before, m) {
		// 바뀐 것이 없는 고침(정규화한 본문이 같고 다른 칸도 그대로): 판을 올리지 않는다.
		if err := recordTx(tx, in.Idem, m.ID, ApplyUpdate, s.recordedAt(s.nowMs())); err != nil {
			return m, nil, err
		}
		got, err := getTx(tx, m.ID)
		return got, nil, err
	}
	if len(srcs) == 0 && in.Who.quote() == "" && s.late(tx).sawUnbelieved(m.ID, was, ContentOf(m)) {
		return m, nil, ErrUnseen // 글은 본 그대로여도 등급이 그새 올랐다: 판정이 이 글을 밀린 글로 둔다
	}
	m.Version++
	m.UpdatedAt = s.nowMs()
	if confirmsReview(in, srcs, held, before, m) && m.State == StateCurrent {
		m.confirm(s.late(tx).confirmed(was, m, m.UpdatedAt))
	}
	action := in.Action
	if action == "" {
		action = "update"
	}
	quote := userWordsOf(in.Who, srcs)
	if _, err := writeSeatTx(tx, m, action, in.Reason, m.UpdatedAt); err != nil {
		return m, nil, err
	}
	if saysOtherwise(before, m) && !in.merges {
		if err := s.closeSeenSplitsTx(tx, m.ID, splitEdited); err != nil {
			return m, nil, err
		}
	}
	if err := recordTx(tx, in.Idem, m.ID, ApplyUpdate, s.recordedAt(m.UpdatedAt)); err != nil {
		return m, nil, err
	}
	return m, &updatePost{m: m, quote: quote}, nil
}

// permitted checks what an update brings before it writes: it gives the new sources with their trust, and what the write policy
// allows a write standing on them.
func (in UpdateInput) permitted() ([]Source, Permit, error) {
	srcs, srcTrust, err := resolveTrusts(in.TrustLimit, in.Sources)
	if err != nil {
		return nil, Permit{}, err
	}
	if err := in.screenEntry(srcs); err != nil {
		return nil, Permit{}, err
	}
	op := OpEdit
	if in.State != nil && *in.State == StateRemoved {
		op = OpRemove
	}
	if in.op != "" {
		op = in.op
	}
	if in.Who.quote() != "" { // 함께 준 사용자 말은 사용자 말 출처처럼 믿는다(owner)
		srcTrust = TrustOwner
	}
	permit, err := checkWrite(in.Who, op, srcTrust)
	return srcs, permit, err
}

// settleUpdateTx settles, once an update is written, the conflict marks its user's words or its new state touch.
func (s *Store) settleUpdateTx(tx *sql.Tx, p updatePost) error {
	m, quote := p.m, p.quote
	// 사용자 말(사용자 말 출처나 함께 준 말)이 어긋남 쌍의 어느 쪽에 닿았으면 쌍을 푼다(settleConflictsAfterQuote).
	// 사용자 말로 확정했으면 표시를 상태로 닫기 전에 푼다: 먼저 닫으면 쌍을 찾지 못해 옛 쪽이 대체되지 않은 채 둘 다 확정으로
	// 남고 핵심 자리도 넘어가지 않는다. 낡음·숨김은 표시를 그 상태로 먼저 닫아, 버린 새 쪽이 옛 쪽을 대체하지 않게 한다.
	settled := false
	if quote != "" && m.State == StateCurrent {
		// 다른 자리 쌍은 예전처럼 상태(확정)로 닫는다: 쌍 풀기에 맡기면 사용자 말로 닫혀, 다른 자리의 옛 쪽이 「사용자가 고른 값」이 된다.
		if err := s.closeOtherPlaceFlagsOf(tx, m, m.State); err != nil {
			return err
		}
		if _, err := s.settleConflictsAfterQuote(tx, m.ID, quote); err != nil {
			return err
		}
		settled = true
	}
	// 표시는 새 쪽이 살아 있지 않게 됐거나(낡음·숨김) 옛 후보가 확정될 때 닫는다. 확정 기억의 보통 고침은 닫지 않는다: 새 저장이
	// 늘 확정이라, 상태만 보고 닫으면 태그 하나 고친 것으로 어긋남이 사라진다.
	if !live(m.State) {
		if err := s.closeFlagsTx(tx, m.ID, m.State); err != nil {
			return err
		}
	}
	if quote != "" && !settled {
		if _, err := s.settleConflictsAfterQuote(tx, m.ID, quote); err != nil {
			return err
		}
	}
	return nil
}

// confirmsReview says whether an update that made after of before is a confirmation of the memory for its review
// date: every edit of what the memory says or a new source is, whoever makes it. A change of state alone (a removal,
// a revival) is not: it says nothing new about the memory. The caller makes no version for an edit that changes
// nothing (sameContent), so such an edit confirms nothing either. A held memory (HeldForReview) is confirmed only by
// a change of its title or its body: a change of what surrounds them is no sign that anyone looked at them. Neither is a
// label put on it (UpdateInput.labels).
func confirmsReview(in UpdateInput, srcs []Source, held bool, before, after Memory) bool {
	if in.labels {
		return false
	}
	if held {
		return saysOtherwise(before, after)
	}
	return in.ReviewAfterDays != 0 || in.Kind != nil || in.Title != nil || in.Body != nil || in.Tags != nil || in.Tools != nil || in.Aliases != nil ||
		in.Scope != nil || in.Project != nil || in.Topic != nil || len(srcs) > 0
}

// saysOtherwise says whether the title or the body of b is not that of a.
func saysOtherwise(a, b Memory) bool { return a.Title != b.Title || BodyKey(a.Body) != BodyKey(b.Body) }

// sameContent says whether b says what a says: the same body by BodyKey and every other field an edit can change
// as it is.
func sameContent(a, b Memory) bool {
	return a.Kind == b.Kind && a.Title == b.Title && BodyKey(a.Body) == BodyKey(b.Body) && slices.Equal(a.Tags, b.Tags) &&
		slices.Equal(a.Tools, b.Tools) && slices.Equal(a.Aliases, b.Aliases) && a.Scope == b.Scope && a.Project == b.Project &&
		a.Topic == b.Topic && a.State == b.State && a.SupersededBy == b.SupersededBy && a.StaleReason == b.StaleReason && a.ReviewDays == b.ReviewDays
}

// screenEntry is ScreenEntry for the fields an update gives and its new sources srcs, and ScreenScope for where it moves the
// memory.
func (in UpdateInput) screenEntry(srcs []Source) error {
	for _, at := range []*string{in.Scope, in.Project} {
		if at != nil {
			if err := ScreenScope(*at, ""); err != nil {
				return err
			}
		}
	}
	var texts []string
	for _, p := range []*string{in.Title, in.Body, in.Topic} {
		if p != nil {
			texts = append(texts, *p)
		}
	}
	for _, p := range []*[]string{in.Tags, in.Aliases} {
		if p != nil {
			texts = append(texts, *p...)
		}
	}
	if q := in.Who.UserQuote; q != "" {
		srcs = append(slices.Clone(srcs), Source{Kind: SourceQuote, Excerpt: q})
	}
	return ScreenEntry(texts, srcs)
}

// userWordsOf is the user's words a change carries: the words given with it, else a quote source's excerpt; ""
// when it carries none.
func userWordsOf(w Who, srcs []Source) string {
	if q := w.quote(); q != "" {
		return q
	}
	for _, src := range srcs {
		if src.Kind == SourceQuote {
			if q := strings.TrimSpace(src.Excerpt); q != "" {
				return q
			}
			return "사용자 말"
		}
	}
	return ""
}

// SetState moves a memory to state with a reason.
func (s *Store) SetState(id, state, reason string) (Memory, error) {
	return s.Update(UpdateInput{ID: id, State: &state, Reason: reason, Action: state})
}

// Supersede marks old as stale, replaced by newID (by the person).
func (s *Store) Supersede(oldID, newID, reason string) (Memory, error) {
	return s.SupersedeAs(oldID, newID, reason, Who{})
}

// SupersedeAs marks old as stale, replaced by newID, by writer w. Sources of the new memory that are all
// untrusted do not put an owner or agent memory out of date (ErrUntrusted); the user's words w carries, if any,
// stay on the old memory as a quote source. It is one change with its ledger line.
func (s *Store) SupersedeAs(oldID, newID, reason string, w Who) (Memory, error) {
	err := s.inTx(func(tx *sql.Tx) error {
		_, err := s.supersedeChangeTx(tx, oldID, newID, reason, w)
		return err
	})
	if err != nil {
		return Memory{}, err
	}
	return s.Get(oldID)
}

// supersedeChangeTx is SupersedeAs in tx, as a change with its own ledger line. unpinned is oldID when its core place could
// not pass to newID.
func (s *Store) supersedeChangeTx(tx *sql.Tx, oldID, newID, reason string, w Who) (unpinned string, err error) {
	cs := beginChange(tx)
	defer cs.close(tx)
	if err := s.supersedeInTx(tx, oldID, newID, reason, w); err != nil {
		return "", err
	}
	if _, err := s.finishChangeTx(tx, cs, Change{Kind: ChangeSupersede, Basis: reason}, w); err != nil {
		return "", err
	}
	if len(cs.dropped) > 0 {
		unpinned = cs.dropped[0].Memory
	}
	return unpinned, nil
}

// supersedeInTx is the replacement of supersedeChangeTx, for a caller that writes the ledger line of a larger change.
func (s *Store) supersedeInTx(tx *sql.Tx, oldID, newID, reason string, w Who) error {
	if oldID == newID {
		return ErrInvalid
	}
	if _, err := getTx(tx, newID); err != nil {
		return err
	}
	m, err := getTx(tx, oldID)
	if err != nil {
		return err
	}
	if err := attachQuoteTx(tx, w, s.nowMs(), oldID); err != nil {
		return err
	}
	// 출처가 믿을 수 없는 것뿐인 기억은 사용자 말 없이 owner·agent 기억을 대체하지 못한다(쓰기 규칙 표, D7).
	newTrust, err := memoryTrustTx(tx, newID)
	if err != nil {
		return err
	}
	if w.quote() != "" {
		newTrust = TrustOwner
	}
	permit, err := checkWrite(w, OpSupersede, newTrust)
	if err != nil {
		return err
	}
	if !permit.mayWriteOver(m.Trust) {
		return fmt.Errorf("%w: %s", ErrUntrusted, newID)
	}
	m.State, m.SupersededBy, m.StaleReason = StateSuperseded, newID, reason
	m.Version++
	m.UpdatedAt = s.nowMs()
	return writeTx(tx, m, "supersede", reason, m.UpdatedAt)
}

// History lists every version of a memory, oldest first.
func (s *Store) History(id string) ([]Version, error) {
	out, err := historyTx(s.db, id)
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return out, err
}

// historyTx is History that gives none for a memory that is not there.
func historyTx(q querier, id string) ([]Version, error) {
	if r, ok := q.(*readTexts); ok {
		return r.history(id)
	}
	rows, err := q.Query(`SELECT version,action,reason,at,snapshot FROM memory_versions WHERE memory_id=? ORDER BY version`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		var v Version
		var snap string
		if err := rows.Scan(&v.Version, &v.Action, &v.Reason, &v.At, &snap); err != nil {
			return nil, err
		}
		v.Memory, _ = decodeSnapshot([]byte(snap))
		out = append(out, v)
	}
	return out, rows.Err()
}

// FindInput selects memories.
type FindInput struct {
	Query string
	// Queries are other phrases for what Query asks. A memory that matches any phrase is found, and its score is
	// the mean over the phrases (0 for one it does not match). Blank phrases and ones that say the same as an
	// earlier one (Normalize) are left out; without any phrase left it is an empty query.
	Queries []string
	// Related adds to the score of each phrase the word similarity (wordsim.go) and the matches of the phrase
	// widened by the dictionary (synonyms.go), so a memory written in other words of the same meaning is found.
	// Only a find a caller asked for sets it; the recall of a request and a task and the save check do not: their
	// thresholds are set on the keyword score alone.
	Related bool
	Kinds   []string
	States  []string // 비우면 후보와 확정
	Project string   // "project:<키>": 전역과 이 프로젝트. 비우면 전역만(AllProjects가 아니면)
	// Place, when given, decides what "here" sees by the product map (S3 명세 2.3) instead of Project alone.
	Place       *place.Place
	AllProjects bool
	GlobalOnly  bool
	Tags        []string // 이 태그 중 하나라도 가진 기억만(표기 차이 무시)
	Scope       string   // 비우지 않으면 범위(scope 값)가 이것과 같은 기억만(Project·Place·AllProjects와 무관)
	Limit       int
	// Current leaves out what the Viewer does not judge a current value (stale, expired, an older value of
	// its topic) before the limit cuts the list. Only a find shown to a person sets it; recall does not.
	Current bool
	// WithNotCurrent adds, to the memories of States, the candidate and confirmed ones the Viewer does not
	// judge a current value (expired, an older value of its topic). A current one is returned only when its
	// state is in States. Current and WithNotCurrent are not set together.
	WithNotCurrent bool
	// SkipUnknownTokens leaves the query tokens no memory has out of the score (rank.go). The recall of a
	// request and a task sets it; memory_find does not.
	SkipUnknownTokens bool
	// Meaning, when set, adds the meaning score (meaning.go): memories close in meaning are found though no
	// word matches, and the score of a memory with a usable vector is the combined one. It is not called for an
	// empty query.
	Meaning MeaningFunc
	// recallBy, when set, judges what Meaning gives by its Recall (RecallHitsMeaning).
	recallBy *RecallBy
	// beside, when set, is the store whose memories count in the scores too (FindBeside).
	beside *Store
	// asked is how this find judges by what Meaning gave; findScored sets it before readFind.
	asked *meaningJudge
}

// Hit is a found memory with its score for the query: 0~1 for each query on its own (rank.go), the mean over
// the phrases when there are several, 1 for an empty query. With FindInput.Related it can be over 1, up to
// 1 + wordSimWeight + synonymWeight: it orders the hits of one find and is not a share.
//
// When Combined, the memory has a usable vector and Score is instead the combined score on the scale of
// meaning.go, which can be over 1 too.
type Hit struct {
	Memory   Memory
	Score    float64
	Combined bool
	// Keyword is the score without the meaning: the same as Score unless Combined. A memory only its vector found
	// matched no keyword, so it has 0 here, or with FindInput.Related the share its word similarity adds.
	Keyword float64
	// made is RecallHit.Meaning, set by a recall only.
	made *RecallMeaning
}

// Find returns matching memories ranked by score, then confirmed before candidate, then the memories of
// here (not global) before the rest, then newest. An empty query lists them confirmed first, then newest.
func (s *Store) Find(in FindInput) ([]Memory, error) {
	hits, err := s.FindScored(in)
	if err != nil {
		return nil, err
	}
	out := make([]Memory, len(hits))
	for i, h := range hits {
		out[i] = h.Memory
	}
	return out, nil
}

// FindScored is Find with each memory's score. The search index finds the candidates; late memories (marked
// when written without the index, see index.go) are read by scanning, and every candidate gets the same score
// function. When the index's row counts disagree (an index broken without a mark) that find scans the late
// rows of the full check instead. A query reads only the memories it scores; an empty one lists them all.
// All of it is read in one read transaction, so the scores and the memories are of one moment even while
// another connection writes; the transaction ends before filtering and ordering. It only reads, so it works
// on a read-only store.
//
// The score of a phrase is its keyword score and, with in.Related, wordSimWeight × its word similarity +
// synonymWeight × the keyword score of its widened words, so it can be over 1 (see Hit). The word similarity
// only orders: a memory is found by the keywords or the widened words of some phrase.
//
// With in.Meaning a memory is also found by its vector score alone (meaning.go), and the score of one with a
// usable vector combines both. in.Meaning is called before the read transaction.
func (s *Store) FindScored(in FindInput) ([]Hit, error) {
	hits, _, err := s.findScored(in)
	return hits, err
}

// findScored is FindScored with the aliases memories took over, as the scores counted them.
func (s *Store) findScored(in FindInput) ([]Hit, inherited, error) {
	found, got, err := s.findRanked(in)
	return cutHits(found, in.Limit), got, err
}

// findRanked is all a find gives, in order.
func (s *Store) findRanked(in FindInput) ([]rankedHit, inherited, error) {
	// 뜻 점수는 트랜잭션을 열기 전에 받는다: 저장소의 연결은 하나라, 쥔 채 부르면 그동안 다른 op가 기다리고 함수가
	// 저장소를 읽으면 멈춘다.
	in.asked = nil
	if in.Meaning != nil {
		if p := in.phrases(); len(p) > 0 {
			if got := in.Meaning(p); in.recallBy != nil {
				in.asked = got.forRecall(in.recallBy)
			} else {
				in.asked = got.find()
			}
		}
	}
	// ReadOnly는 쓰기 잠금 없이 연다: modernc sqlite는 _txlock=immediate 연결에서도 이때 BEGIN(DEFERRED)을 쓴다. WAL이라
	// 다른 연결의 쓰기를 막지 않고 첫 읽기의 시점을 끝까지 본다. 읽기 전용 열기(mode=ro)에서도 된다.
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	read, err := s.readFind(tx, in)
	// 읽기를 마치면 바로 닫는다: 저장소의 연결은 하나라 트랜잭션을 쥔 동안 이 프로세스의 다른 op가 기다린다.
	if rerr := tx.Rollback(); err == nil {
		err = rerr
	}
	if err != nil {
		return nil, nil, err
	}
	if s.rankStep != nil {
		s.rankStep()
	}
	if in.Current || in.WithNotCurrent {
		v, err := s.Viewer()
		if err != nil {
			return nil, nil, err
		}
		asked := legacyStateFilter(in.States)
		if len(asked) == 0 {
			asked = []string{StateCurrent}
		}
		read.all = slices.DeleteFunc(read.all, func(m Memory) bool {
			if in.Current {
				return v.Why(m) != WhyCurrent
			}
			return !contains(asked, m.State) && v.Why(m) == WhyCurrent
		})
	}
	if read.words != nil {
		// 단어 나누기와 계산은 트랜잭션 밖에서 한다: 처음에는 모든 기억을 나눠 오래 걸린다.
		ids := make([]string, len(read.all))
		for i, m := range read.all {
			ids[i] = m.ID
		}
		for id, v := range s.words.similarities(*read.words, in.phrases(), ids) {
			read.scores[id] += wordSimWeight * v
		}
	}
	return rankFind(in, read), read.inherited, nil
}

// phrases are Query and Queries in order, less the blank ones and the ones equal to an earlier one after
// Normalize.
func (in FindInput) phrases() []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range append([]string{in.Query}, in.Queries...) {
		if key := Normalize(p); strings.TrimSpace(p) != "" && !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return out
}

// findRead is what a find reads in its transaction: the memories in its states that it may return, and
// their scores (nil for an empty query, where every memory scores 1). words is what the word similarity is still
// to be computed from, nil when it was not asked for or nothing was found.
type findRead struct {
	all    []Memory
	scores map[string]float64
	empty  bool
	words  *wordRead
	// vectors are the vector scores of the memories of all that have a usable vector
	vectors map[string]float64
	// inherited are the aliases memories took over in the scores; nil for an empty query
	inherited inherited
}

func (s *Store) readFind(q querier, in FindInput) (findRead, error) {
	states := legacyStateFilter(in.States)
	if len(states) == 0 {
		states = []string{StateCurrent}
	}
	if in.WithNotCurrent && !contains(states, StateCurrent) {
		// 현재값 상태인데 회상의 현재 값이 아닌 것(같은 주제의 더 새 휘발 판에 가린 것 등)도 읽어야 하므로 current를 더한다.
		// 요청하지 않은 상태의 현재 값은 FindScored가 거른다.
		states = append(slices.Clone(states), StateCurrent)
	}
	// 빈 질의(공백뿐)는 색인을 거치지 않고 모두 1점이다. 토큰이 없는 질의(기호뿐)는 아무것도 맞지 않는다.
	phrases := in.phrases()
	r := findRead{empty: len(phrases) == 0}
	var err error
	if r.empty {
		if r.all, err = listTx(q, states); err != nil {
			return r, err
		}
		if s.findStep != nil {
			s.findStep()
		}
		return r, nil
	}
	r.scores = map[string]float64{}
	h := newInheritance()
	r.inherited = h.got
	step := s.findStep // 첫 읽기 뒤에 한 번만 부른다
	add := func(text string, weight float64) error {
		qs := scoreTokens(text)
		if len(qs) == 0 {
			return nil
		}
		rk, err := queryRanker(q, qs, h, in.SkipUnknownTokens, step)
		if err != nil {
			return err
		}
		found := s.scoresBeside(rk, in.beside)
		step = nil
		for id, sc := range found {
			r.scores[id] += weight * sc
		}
		return nil
	}
	for _, p := range phrases {
		if err := add(p, 1); err != nil {
			return r, err
		}
		if in.Related {
			if err := add(synonymQuery(p), synonymWeight); err != nil {
				return r, err
			}
		}
	}
	for id := range r.scores {
		r.scores[id] /= float64(len(phrases))
	}
	ids := make([]string, 0, len(r.scores))
	for id, sc := range r.scores {
		if sc > 0 {
			ids = append(ids, id)
		}
	}
	if in.asked != nil {
		ids = append(ids, in.asked.reaching(r.scores)...)
	}
	var known map[string]Memory
	if in.recallBy != nil && slices.Equal(states, []string{StateCurrent}) {
		known = in.recallBy.Known
	}
	if r.all, err = memoriesKnownTx(q, ids, states, known); err != nil {
		return r, err
	}
	if in.asked != nil {
		r.vectors = map[string]float64{}
		// 벡터로만 들어온 기억은 벡터를 못 쓰면 뺀다. 단어 유사도를 더하기 전의 키워드 점수로 판정해야, 유사도만으로
		// 남지 않는다.
		r.all = slices.DeleteFunc(r.all, func(m Memory) bool {
			v, ok := in.asked.vectorOf(m)
			if ok {
				r.vectors[m.ID] = v
			}
			return !ok && !(r.scores[m.ID] > 0)
		})
	}
	if !in.Related || len(r.all) == 0 {
		return r, nil
	}
	words, err := s.words.read(q)
	r.words = &words
	return r, err
}

// rankFind filters and orders what a find read. It reads nothing.
func rankFind(in FindInput, read findRead) []rankedHit {
	all, scores, empty := read.all, read.scores, read.empty
	var tags []string
	for _, t := range in.Tags {
		if k := TagKey(t); k != "" {
			tags = append(tags, k)
		}
	}
	var hits []rankedHit
	for _, m := range all {
		if len(in.Kinds) > 0 && !contains(in.Kinds, m.Kind) {
			continue
		}
		if in.Scope != "" && m.Scope != in.Scope {
			continue
		}
		if len(tags) > 0 && !slices.ContainsFunc(tags, func(k string) bool { return hasTagKey(m.Tags, k) }) {
			continue
		}
		if !in.sees(m) {
			continue
		}
		h := Hit{Memory: m, Score: 1, Keyword: 1}
		if !empty {
			h.Keyword = scores[m.ID]
			h.Score = h.Keyword
			if v, ok := read.vectors[m.ID]; ok {
				if score, made, ok := in.asked.combined(m.ID, v, h.Keyword); ok {
					h.Score, h.Combined, h.made = score, true, made
				}
			}
			if !h.Combined && h.Score <= 0 {
				continue
			}
		}
		hits = append(hits, rankedHit{h, ScoreBin(h.Score), math.Round(h.Score * 1e9), !empty && in.here(m)})
	}
	slices.SortStableFunc(hits, rankedHit.compare)
	return hits
}

// rankedHit is a Hit with what the order of a find goes by.
type rankedHit struct {
	Hit
	bin  int     // 점수 칸(ScoreBin): 작은 점수 차는 상태·장소보다 앞서지 않는다
	key  float64 // 비교용으로 반올림한 점수: 같은 값의 부동소수점 오차가 순위를 가르지 않게
	here bool
}

func (a rankedHit) compare(b rankedHit) int {
	first := func(yes bool) int { // yes면 a가 앞이다
		if yes {
			return -1
		}
		return 1
	}
	if a.bin != b.bin {
		return first(a.bin > b.bin)
	}
	// 현재값을 대체된·치운 기억보다 앞에 둔다(states로 함께 찾을 때).
	if ca, cb := a.Memory.State == StateCurrent, b.Memory.State == StateCurrent; ca != cb {
		return first(ca)
	}
	if a.here != b.here {
		return first(a.here)
	}
	if a.key != b.key {
		return first(a.key > b.key)
	}
	if a.Memory.UpdatedAt != b.Memory.UpdatedAt {
		return first(a.Memory.UpdatedAt > b.Memory.UpdatedAt)
	}
	return strings.Compare(a.Memory.ID, b.Memory.ID)
}

func cutHits(found []rankedHit, limit int) []Hit {
	if limit <= 0 {
		limit = 20
	}
	var out []Hit
	for i := 0; i < len(found) && i < limit; i++ {
		out = append(out, found[i].Hit)
	}
	return out
}

// sees says whether the find's place sees m. A given Scope alone decides (FindScored checks it).
func (in FindInput) sees(m Memory) bool {
	switch {
	case in.AllProjects, in.Scope != "":
		return true
	case in.GlobalOnly || (in.Project == "" && in.Place == nil):
		return m.Scope == ScopeGlobal
	case in.Place != nil:
		return in.Place.Sees(m.Scope, m.Project)
	}
	return (place.Place{Scope: in.Project}).Sees(m.Scope, m.Project)
}

// here says whether m belongs to the find's place itself (its product, repository or folder), not global.
func (in FindInput) here(m Memory) bool {
	switch {
	case m.Scope == ScopeGlobal:
		return false
	case in.Place != nil:
		return in.Place.Sees(m.Scope, m.Project)
	case in.Project != "":
		return (place.Place{Scope: in.Project}).Sees(m.Scope, m.Project)
	}
	return false
}

// List returns memories in the given states (all states when empty), newest first.
func (s *Store) List(states ...string) ([]Memory, error) {
	if len(states) == 0 {
		states = States
	}
	return s.list(states)
}

func (s *Store) list(states []string) ([]Memory, error) { return listTx(s.db, states) }

// CurrentCount is how many memories are in use. It reads no text.
func (s *Store) CurrentCount() (n int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*) FROM memories WHERE state=?`, StateCurrent).Scan(&n)
	return n, err
}

func listTx(q querier, states []string) ([]Memory, error) {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(states)), ",")
	args := make([]any, len(states))
	for i, v := range states {
		args[i] = v
	}
	rows, err := q.Query(`SELECT `+memoryCols+` FROM memories WHERE state IN (`+ph+`) ORDER BY updated_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(out) == 0 {
		return out, nil
	}
	trusts, err := readAllTrusts(q)
	setTrusts(out, trusts)
	return out, err
}

// memoriesTx reads the memories ids that are in states, in no order. It looks each one up by its key (the
// ids go in as one JSON array, so there is no limit on how many), so it reads those memories only.
func memoriesTx(q querier, ids, states []string) ([]Memory, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(states)), ",")
	args := []any{string(list)}
	for _, v := range states {
		args = append(args, v)
	}
	rows, err := q.Query(`SELECT `+memoryCols+` FROM memories WHERE id IN (SELECT value FROM json_each(?)) AND state IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, fillTrust(q, out, `memory_id IN (SELECT value FROM json_each(?))`, string(list))
}

// memoriesKnownTx is memoriesTx that takes the values of the memories of known from there: of those it only asks,
// by their key, which are still in states, so one that left them since the caller read known is left out. One not in
// known is read. nil known is memoriesTx.
func memoriesKnownTx(q querier, ids, states []string, known map[string]Memory) ([]Memory, error) {
	if len(known) == 0 || len(ids) == 0 {
		return memoriesTx(q, ids, states)
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(states)), ",")
	args := []any{string(list)}
	for _, v := range states {
		args = append(args, v)
	}
	rows, err := q.Query(`SELECT id FROM memories WHERE id IN (SELECT value FROM json_each(?)) AND state IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	var unknown []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if m, ok := known[id]; ok {
			out = append(out, m)
		} else {
			unknown = append(unknown, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	read, err := memoriesTx(q, unknown, states)
	return append(out, read...), err
}

// Count is the number of memories.
func (s *Store) Count() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&n)
	return n, err
}

// StateCounts is how many memories there are in each state.
func (s *Store) StateCounts() (map[string]int, error) {
	out := map[string]int{}
	rows, err := s.db.Query(`SELECT state, COUNT(*) FROM memories GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// Meta reads a stored setting of the database.
func (s *Store) Meta(key string) string {
	var v string
	_ = s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	return v
}

// SetMeta writes a stored setting of the database.
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// Used is how many bytes the DB uses, what Room is asked with (sqlitedb.Used).
func (s *Store) Used() (int64, error) { return sqlitedb.Used(s.db) }
