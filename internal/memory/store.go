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
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// Store is this computer's memory database (one SQLite file).
type Store struct {
	db   *sql.DB
	path string
	Now  func() time.Time
	// Policy holds the counts of the confirmation rules (A2). Open sets the
	// defaults; the command line sets the configured ones.
	Policy Policy
	// findStep, when set, runs inside FindScored after its first read (tests put another connection's
	// write there).
	findStep func()
	// rankStep, when set, runs in FindScored after its read transaction ended, before it filters and orders.
	rankStep func()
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
CREATE TABLE IF NOT EXISTS ledger (
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, day TEXT NOT NULL, proposal_id TEXT NOT NULL, proposal_kind TEXT NOT NULL,
  target_kind TEXT NOT NULL, targets TEXT NOT NULL DEFAULT '[]', observe TEXT NOT NULL DEFAULT '[]',
  change TEXT NOT NULL DEFAULT '', basis TEXT NOT NULL DEFAULT '', before TEXT NOT NULL DEFAULT '{}',
  verdict TEXT NOT NULL, evidence INTEGER NOT NULL DEFAULT 0, observation TEXT NOT NULL DEFAULT '{}', judged_at INTEGER NOT NULL DEFAULT 0,
  lesson_id TEXT NOT NULL DEFAULT '', revert_of TEXT NOT NULL DEFAULT '', reverted_by TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS ledger_at ON ledger(at);
CREATE TABLE IF NOT EXISTS session_marks (
  host TEXT NOT NULL, session TEXT NOT NULL, memory_id TEXT NOT NULL, kind TEXT NOT NULL, at INTEGER NOT NULL,
  PRIMARY KEY(host, session, kind, memory_id));
PRAGMA user_version=3;
`

// addColumns adds the columns later versions put on tables an older version made.
func addColumns(db *sql.Tx) error {
	for _, c := range []struct{ table, column, def string }{
		{"retros", "session", "TEXT NOT NULL DEFAULT ''"},
		// 보존 등급·재검토일·주제(기획 · Orbit Code K15). 옛 판 실행 파일은 열 이름을 대어 읽고 쓰므로
		// 이 열을 모른 채 같은 DB를 써도 깨지지 않고, 옛 판이 넣은 줄은 기본값(보통·날짜 없음·주제 없음)이 된다.
		{"memories", "retention", "TEXT NOT NULL DEFAULT ''"},
		{"memories", "review_days", "INTEGER NOT NULL DEFAULT 0"},
		{"memories", "review_at", "INTEGER NOT NULL DEFAULT 0"},
		{"memories", "expires_at", "INTEGER NOT NULL DEFAULT 0"},
		{"memories", "topic", "TEXT NOT NULL DEFAULT ''"},
		// 도구 트리거(설계 · orbit-mem 2판 6절). 옛 판은 이 열을 모르고 쓰므로 그 줄은 트리거가 없다.
		{"memories", "tools", "TEXT NOT NULL DEFAULT '[]'"},
		// 상시 핵심 승격(설계 · orbit-mem 2판 4.4, S3). 옛 판은 이 열을 모르고 쓰므로 승격을 건드리지 않는다.
		{"memories", "pinned", "INTEGER NOT NULL DEFAULT 0"},
		// 활동 기록의 하루 요약(S4-8: 일지 기억을 옮겨 온 것). 옛 판 훅은 이 열을 모르고 넣으므로 그 줄은 빈 요약이다.
		{"activity", "summary", "TEXT NOT NULL DEFAULT ''"},
		// 출처 등급(판 5, 설계 9절). 옛 판은 이 열을 모르고 넣으므로 그 줄은 빈 등급이고, 읽을 때 kind로 정한다.
		{"sources", "trust", "TEXT NOT NULL DEFAULT ''"},
		// 별칭(스키마 6, Q-1)과 서버가 출처를 다시 확인했는지(스키마 6, C-1). 옛 버전이 넣은 줄은 별칭 없음·확인 안 함이다.
		{"memories", "aliases", "TEXT NOT NULL DEFAULT '[]'"},
		{"sources", "rechecked", "INTEGER NOT NULL DEFAULT 0"},
		// 발언의 세션과 전체 글 해시(스키마 7, 계획 D1). 옛 줄은 둘 다 빈 값이다: 원문이 없어 해시를 다시 만들 수 없다.
		{"utterances", "session", "TEXT NOT NULL DEFAULT ''"},
		{"utterances", "full_hash", "TEXT NOT NULL DEFAULT ''"},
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
	// 같은 (호스트, 세션, 글) 발언은 한 줄이다(RecordUtterance). 빈 해시(스키마 7 전의 줄)는 빼므로 옛 줄끼리 겹쳐도 된다.
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS utterances_full ON utterances(host, session, full_hash) WHERE full_hash <> ''`); err != nil {
		return err
	}
	if err := learnSchemaTx(db); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS memories_topic ON memories(scope, topic) WHERE topic <> ''`)
	return err
}

// labSchema is the harness lab's tables. The lab was removed (2026-11-08, ORBIT-13); the tables
// stay so the database format does not change (기획 · orbit-mem 원칙 5).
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
// upgrade (backfill6Tx) run only in the process that found the old version under the lock.
// Schema 7 only adds tables and columns and fills nothing, so 6 → 7 runs no fill. Every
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
	if _, err := tx.Exec(schema + eventsSchema + linksSchema + labSchema + activitySchema + auditSchema + indexSchema + forgottenSchema + schema6 + schema7); err != nil {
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
	// 스키마를 바꾸기 전에는 하루 한 번 규칙과 관계없이 사본을 남긴다(ONID-136). 사본을 못 만들면 바꾸지 않는다.
	if info.State == SchemaOlder {
		if _, err := snapshot(db, schemaBackupDir(path), "before-schema", time.Now()); err != nil {
			db.Close()
			return nil, i18n.Errorf("memory.err.schema_backup", err)
		}
	}
	if err := migrate(db); err != nil {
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
func (s *Store) Close() error { return s.db.Close() }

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
	Kind     string
	Title    string
	Body     string
	Tags     []string
	Scope    string
	Project  string
	Source   Source
	State    string // 비우면 출처로 정한다(인용이면 확정, 아니면 후보)
	LegacyID string
	Day      string   // 후보가 나온 날. 비우면 오늘
	At       int64    // 만든 시각. 비우면 지금
	Extra    []Source // 같은 트랜잭션에 함께 붙일 출처
	// ConflictsWith marks the candidate as going against these rules of the
	// user before its evidence is checked (A2): it is then not confirmed automatically.
	ConflictsWith []string
	Who           Who // 어긋남 표시를 남기는 쪽
	// Retention is the retention class: volatile, normal ("") or durable (lifecycle.go).
	Retention string
	// TTLDays is how long a volatile memory lasts (1-7, 7 when 0).
	TTLDays int
	// ReviewAfterDays is the review cadence (durable 90 when 0, normal none when 0).
	ReviewAfterDays int
	// Topic groups the values of one thing: recall serves only the newest of a topic, and
	// saving a new value supersedes the current one of the same scope and topic (SaveWith).
	Topic string
	// Supersedes are older memories (any scope) the new one replaces in the same transaction.
	Supersedes []string
	// Tools are the tool names or prefixes (ending in *) right before whose call the memory is recalled.
	Tools []string
	// Aliases are other words that find the memory (Memory.Aliases). More than MaxAliases, one over
	// MaxAliasRunes, or one that looks like a secret refuses the save (ErrInvalid). A save of an existing title
	// does not apply them (SaveReport.FieldsKept says so).
	Aliases []string
	// Pin puts the memory into the core of its layer (설계 · orbit-mem 2판 4.4). A save that cannot get it
	// (not confirmed, not a user or product memory, past the limit) is refused before anything is written.
	Pin bool
	// TrustLimit is the highest trust the sources of this save may get: the channel it came by, as the
	// assembly point says (a person's own command owner, an AI host agent). Empty is agent. A source
	// asks for a lower one with Source.Trust; a quote is always owner (ResolveTrust).
	TrustLimit string
	// Idem makes the save idempotent: a key already applied with the same argument hash returns the memory it
	// recorded without writing; the same key with another hash is ErrIdempotencyConflict (idem.go).
	Idem *Idem
	// Replaces is an older memory the save puts out of date by the rules of SupersedeAs, in the same
	// transaction: the save is refused whole when the writer may not change it (the user's words without a
	// quote) or when the new sources are all untrusted and the old ones are not.
	Replaces string
	// Session is the conversation the save came from (the host's session id, or the MCP server's run when the
	// host gives none). The sighting it records counts under SessionKey(Session): an AI's candidate is
	// confirmed only when it came up in sessions and on days that both differ (E-1). Empty is a session not
	// known, counted with the sightings of before schema 6 as one session, so saves that bring none never make
	// "another session" among themselves.
	Session string
	// QuoteMatched says the quote source was checked as the user's own words: its excerpt was found in the
	// user's recorded utterances (MatchQuote QuoteMatched), or the save came by a person's own channel. Only
	// such a quote brings back a rejected (hidden) memory of the same title, confirmed (S-2). A quote without
	// it is still the user's words for everything else (an unchecked host keeps the old behavior, S-4).
	QuoteMatched bool
	// QuoteAt is when the user said the checked quote: the record time (Unix ms) of the latest utterance it
	// matched (MatchQuote), or now for a person's own channel. A rejected memory comes back only by words said
	// after it was rejected, at least quoteMinWords words long.
	QuoteAt int64
	// AutoMode, when set, is the auto mode (C-9) this save is decided under instead of the store's Policy.AutoMode:
	// a long-lived server reads the setting again on every save, so a change applies from the next one. nil is
	// the store's.
	AutoMode *bool
	// HostSession is the host's own id of the conversation the save came from, under which an ask to confirm a
	// change of the user's rule or decision is kept and a confirmation is checked (U-1·U-2, D5). Empty when the
	// caller does not know it (no host session id, or the MCP server's own run id stands in for one): no ask is
	// kept and no confirmation passes. Unlike Session it is never a stand-in.
	HostSession string
	// Confirm is the user's answer to such an ask (confirmQuote, as the caller matched it in HostSession's
	// utterances). nil: the save carries none, so a change of the user's rule or decision only asks. It passes
	// only by the three conditions of confirm.go.
	Confirm *ConfirmWords

	noEvidence bool // 저장 뒤 증거 확정을 하지 않는다(승인 적용 중의 저장)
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

func (in *SaveInput) validate() error {
	in.Title = strings.TrimSpace(in.Title)
	if !validKind(in.Kind) || in.Title == "" || strings.ContainsAny(in.Title, "\r\n") || utf8.RuneCountInString(in.Title) > 200 {
		return i18n.Errorf("memory.err.check_kind_title", ErrInvalid, strings.Join(Kinds, "|"))
	}
	if len(in.Body) > 32<<10 {
		return i18n.Errorf("memory.err.body_size", ErrInvalid)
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

// Save stores a memory with its source. A direct quote of the user is
// confirmed at once; anything else starts as a candidate. Saving the same
// title (same kind and scope) again adds the source, the session and the day. A candidate
// with evidence (seen in different sessions on different days, followed in verified work, a project
// fact whose verification ground the server read again) is then confirmed automatically and
// the confirmation kept in the ledger (A2). A save of the title of a hidden (rejected) memory writes
// nothing and reports it (SaveReport.Rejected), unless its source is the user's quote checked against what
// the user said after the rejection (SaveInput.QuoteMatched, QuoteAt), of at least three words: that brings
// the memory back, confirmed (S-2). A save that would replace the user's rule or decision with other words of
// the user writes nothing and returns ErrConfirmNeeded (a ConfirmNeededError with the asks; SaveWith reports
// them in SaveReport.Asks instead), so that no caller takes the empty memory for a saved one.
func (s *Store) Save(in SaveInput) (Memory, error) {
	m, rep, err := s.SaveWith(in)
	if err == nil && len(rep.Asks) > 0 {
		return m, &ConfirmNeededError{Asks: rep.Asks}
	}
	return m, err
}

// SaveReport is what a save did besides storing the memory (설계 · orbit-mem 2판 5절).
type SaveReport struct {
	Superseded []string `json:"superseded,omitempty"` // 이 저장이 대체한 옛 버전(자동 대체 포함: 그것은 원장에도 남는다)
	// Conflicts are the old memories the save left as they were and marked as going against it: the user's words it
	// may not replace (a fact of another scope or topic included), an owner·agent memory an untrusted new one met,
	// or an old memory whose automatic replacement the person undid (replace.go).
	Conflicts []string `json:"conflicts,omitempty"`
	// Unpinned is a pinned memory this save superseded whose core place the new value could not take (past the limit).
	Unpinned string `json:"unpinned,omitempty"`
	// BodyKept is true when the save took the title of a memory that already exists and brought a body that
	// differs from the stored one: only the source and the day it came again were added, the body did not
	// change. A save without a body never sets it.
	BodyKept bool `json:"bodyKept,omitempty"`
	// FieldsKept names the other fields of that same-title save that were given, differ from the stored
	// value and were therefore not applied: tags, topic, tools, aliases, retention, ttlDays, reviewAfterDays. A field the save
	// did not give, or gave with the stored value, is not listed. Change them with Update.
	FieldsKept []string `json:"fieldsKept,omitempty"`
	// Rejected is the id of the rejected (hidden) memory whose title the save took when the save could not
	// bring it back, and NotRevived says why: nothing was written, and the memory returned is that hidden
	// one as it was (S-2).
	Rejected   string        `json:"rejected,omitempty"`
	NotRevived ReviveRefusal `json:"notRevived,omitempty"`
	// Revived is true when the save brought a rejected memory of its title back, confirmed. Its body stays
	// the one it had (BodyKept says the save brought another).
	Revived bool `json:"revived,omitempty"`
	// Asks are the user's rules and decisions the save would have replaced with other words of the user (U-1):
	// nothing was written (the memory returned is empty) and, for a known HostSession, a wait was kept for each.
	// The caller asks the user and saves again with Replaces and Confirm, or drops it (DropConfirmWaits).
	Asks []ConfirmAsk `json:"asks,omitempty"`

	// Replayed is the earlier application of the save's idempotency key: nothing was written now.
	Replayed *SaveRequest `json:"-"`

	untrusted []string // Conflicts 가운데 새 버전의 출처가 믿을 수 없는 것뿐이라 남긴 것
}

// SaveWith is Save that also supersedes, in the same transaction, the current value of
// the same scope and topic and the memories in in.Supersedes, by the replacement table
// (replace.go): the user's words replace anything (D1, no userQuote needed: the new words
// are the ground) except the user's rule or decision with another claim, which a save by
// other than the person only asks about (SaveReport.Asks, nothing written) until it carries
// the user's confirmation (in.Confirm, confirm.go, U-1·U-2); what an AI learned or an automation wrote does not replace the user's
// words and is marked as going against them instead — except, with the auto mode on, a fact
// of the same kind whose verification ground is written down (whether or not the server read
// it again), which replaces a user's fact outside the user scope as an automatic change kept
// in the ledger, to be undone from the audit list (C-1·C-3·C-8). With the auto mode off it
// stays a conflict; reading the ground again only decides the immediate confirmation when
// the save made no conflict. Rules and decisions are never replaced that way. A
// volatile memory (the user said it is for now) does not replace its topic's value.
func (s *Store) SaveWith(in SaveInput) (Memory, SaveReport, error) {
	m, rep, err := s.save(in)
	if err == nil && len(rep.Asks) > 0 { // 사용자 확인을 청한다(U-1): 기억은 쓰지 않았고 그 대화의 대기만 남긴다
		return Memory{}, rep, s.keepAsks(in.HostSession, rep.Asks)
	}
	if err != nil || rep.Replayed != nil || rep.Rejected != "" { // 다시 온 키·거절된 제목: 이번에는 아무것도 쓰지 않았다
		return m, rep, err
	}
	for _, id := range rep.Superseded {
		s.closeFlagsOf(id, StateStale)
	}
	// 상시 핵심: 요청한 승격은 저장과 같은 트랜잭션에서 했다. 아니면 대체한 핵심 기억의 자리를 새 판이 이어받는다(S3 명세 2.6).
	if !in.Pin {
		m, rep.Unpinned = s.inheritPin(m, rep.Superseded, in.Who)
	}
	// 사용자 말 출처가 어긋남 쌍의 어느 쪽에 붙었으면 사람이 고른 것이라 쌍을 푼다(settleConflictsAfterQuote).
	if in.Source.Kind == SourceQuote {
		if changed, gone := s.settleConflictsAfterQuote(m.ID, in.Source.Excerpt); changed {
			if m, err = s.Get(m.ID); err != nil {
				return m, rep, err
			}
			if rep.Unpinned == "" {
				rep.Unpinned = gone
			}
		}
	}
	if m.State != StateCandidate {
		return m, rep, nil
	}
	// 기억은 이미 저장됐다: 표시는 할 수 있는 만큼 단다(없는 규칙 id는 부르는 쪽이 먼저 거른다).
	for _, rule := range in.ConflictsWith {
		_, _ = s.FlagConflict(m.ID, rule, "사용자 규칙과 어긋남", in.Who)
	}
	for _, id := range rep.Conflicts {
		note := "같은 주제의 사용자 말과 어긋남(대체하지 않음)"
		if slices.Contains(rep.untrusted, id) {
			note = i18n.TIn(i18n.KO, "memory.conflict.untrusted_topic")
		}
		_, _ = s.FlagConflict(m.ID, id, note, in.Who)
	}
	// 이 저장에서 어긋남이 생겼으면 즉시 확정하지 않는다: 위 표시를 쓰지 못했어도 새 사실이 주제의 현재 값을 빼앗지 않게 한다.
	if in.noEvidence || len(rep.Conflicts) > 0 {
		return m, rep, nil
	}
	if _, ok, err := s.confirmByEvidenceUnder(m.ID, s.autoMode(in)); err != nil || !ok {
		return m, rep, nil // 확정하지 못해도 저장은 됐다
	}
	m, err = s.Get(m.ID)
	return m, rep, err
}

func (s *Store) save(in SaveInput) (Memory, SaveReport, error) {
	var rep SaveReport
	given := givenLifecycle{Retention: strings.TrimSpace(in.Retention), TTLDays: in.TTLDays, ReviewAfterDays: in.ReviewAfterDays} // validate가 기본값을 채우기 전의 값
	if err := in.validate(); err != nil {
		return Memory{}, rep, err
	}
	if err := in.resolveSources(); err != nil {
		return Memory{}, rep, err
	}
	now := s.nowMs()
	at := in.At
	if at == 0 {
		at = now
	}
	day := in.Day
	if day == "" {
		day = Day(s.Now())
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, rep, err
	}
	defer tx.Rollback()
	action := ApplySave
	if in.Replaces != "" {
		action = ApplySupersede
	}
	// 멱등 키: 같은 트랜잭션에서 먼저 본다. 적용된 키면 쓰지 않고 기록한 기억을 지금 상태로 돌려준다.
	if rep.Replayed, err = replayTx(tx, in.Idem, action); err != nil {
		return Memory{}, rep, err
	}
	if rep.Replayed != nil {
		if err := tx.Commit(); err != nil {
			return Memory{}, rep, err
		}
		m, err := s.Get(rep.Replayed.MemoryID)
		return m, rep, err
	}
	for _, id := range append(slices.Clone(in.Supersedes), in.Replaces) { // 없는 기억을 지목하면 아무것도 쓰지 않는다
		if id == "" {
			continue
		}
		if _, err := getTx(tx, id); err != nil {
			return Memory{}, rep, err
		}
	}
	// Replaces는 SupersedeAs의 보호를 거친다: 사람이 아니면 사용자 말 기억은 사용자 말(userQuote)이 있어야 낡게 한다.
	// 새 출처가 사용자 말이면 그 말이 근거다(D1, supersedeTx와 같다).
	if in.Replaces != "" && in.Source.Kind != SourceQuote {
		if err := guardTx(tx, in.Who, now, in.Replaces); err != nil {
			return Memory{}, rep, err
		}
	}

	key := TitleKey(in.Title)
	var existingID string
	if in.LegacyID == "" {
		_ = tx.QueryRow(`SELECT id FROM memories WHERE kind=? AND scope=? AND title_key=? AND state IN ('candidate','confirmed','hidden') ORDER BY created_at LIMIT 1`,
			in.Kind, in.Scope, key).Scan(&existingID)
	}
	if existingID != "" {
		prev, err := getTx(tx, existingID)
		if err != nil {
			return Memory{}, rep, err
		}
		revive := false
		if prev.State == StateHidden {
			why, err := reviveRefusal(tx, existingID, in)
			if err != nil {
				return Memory{}, rep, err
			}
			if why != "" {
				// 거절된 기억에 출처만 더하고 성공으로 답하던 길을 닫는다(S-2): 아무것도 쓰지 않고(멱등 키도) 알린다.
				rep.Rejected, rep.NotRevived = existingID, why
				return prev, rep, nil
			}
			revive = true
		}
		if err := sightTx(tx, existingID, in.Source, in.Session, day, now, revive); err != nil {
			return Memory{}, rep, err
		}
		cur, err := getTx(tx, existingID)
		if err != nil {
			return Memory{}, rep, err
		}
		if cur.State == StateCandidate || cur.State == StateConfirmed { // 거절된(hidden) 판은 아무것도 대체하지 않는다
			if rep, err = s.supersedeTx(tx, cur, in, false, now); err != nil {
				return Memory{}, rep, err
			}
			if in.Source.Kind == SourceQuote { // 사용자 말이 어긋남 쌍을 풀며 사용자 말 규칙·결정을 낡게 하면 먼저 묻는다(confirm.go)
				if _, err := s.guardSettleTx(tx, in.confirmer(), cur, now, &rep); err != nil {
					return Memory{}, rep, err
				}
			}
			if len(rep.Asks) > 0 { // 확인을 청한다: 출처·날을 더한 것까지 트랜잭션째 되돌린다(멱등 키도 남기지 않는다)
				return Memory{}, rep, nil
			}
		}
		// 같은 제목은 새 기억을 만들지 않고 출처만 더하므로 새 본문과 다른 칸(태그·주제 등)은 버려진다. 호출한 쪽이 성공으로 읽지 않게 알린다(S-1).
		// supersedeTx가 rep를 다시 채우므로 그 뒤에 정한다.
		if nb := strings.TrimSpace(in.Body); nb != "" && nb != strings.TrimSpace(cur.Body) {
			rep.BodyKept = true
		}
		rep.FieldsKept = keptFields(cur, in, given)
		rep.Revived = revive
		if err := savePinTx(tx, in, existingID, now); err != nil {
			return Memory{}, rep, err
		}
		if err := recordTx(tx, in.Idem, existingID, action, now); err != nil {
			return Memory{}, rep, err
		}
		if err := tx.Commit(); err != nil {
			return Memory{}, rep, err
		}
		m, err := s.Get(existingID)
		return m, rep, err
	}

	state := in.State
	if state == "" {
		state = StateCandidate
		if in.Source.Kind == SourceQuote {
			state = StateConfirmed
		}
	}
	m := Memory{ID: NewID("m-"), Kind: in.Kind, Scope: in.Scope, Project: in.Project, State: state, Title: in.Title,
		Body: in.Body, Tags: in.Tags, Version: 1, CreatedAt: at, UpdatedAt: now, LegacyID: in.LegacyID, Tools: in.Tools, Aliases: in.Aliases}
	in.lifecycle(&m, at)
	var legacy any
	if in.LegacyID != "" {
		legacy = in.LegacyID
	}
	tags, _ := json.Marshal(m.Tags)
	if _, err := tx.Exec(`INSERT INTO memories(id,kind,scope,project,state,title,title_key,body,tags,version,created_at,updated_at,legacy_id,
		retention,review_days,review_at,expires_at,topic,tools,aliases) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, m.ID, m.Kind, m.Scope, m.Project, m.State, m.Title, key, m.Body, string(tags), 1, m.CreatedAt, m.UpdatedAt, legacy,
		m.Retention, m.ReviewDays, m.ReviewAt, m.ExpiresAt, m.Topic, toolsJSON(m.Tools), aliasesJSON(m.Aliases)); err != nil {
		return Memory{}, rep, err
	}
	if err := addSourceTx(tx, m.ID, in.Source, now); err != nil {
		return Memory{}, rep, err
	}
	for _, src := range in.Extra {
		if !contains(SourceKinds, src.Kind) {
			return Memory{}, rep, ErrInvalid
		}
		if err := addSourceTx(tx, m.ID, src, now); err != nil {
			return Memory{}, rep, err
		}
	}
	if state == StateConfirmed {
		// 출처가 믿을 수 없는 것뿐이면 확정으로 저장하지 않는다(D7, 확정 길 ③). 사용자 말(quote)은 늘 owner다.
		if t, err := memoryTrustTx(tx, m.ID); err != nil {
			return Memory{}, rep, err
		} else if Untrusted(t) {
			return Memory{}, rep, fmt.Errorf("%w: %s", ErrUntrusted, in.Title)
		}
	}
	if state == StateCandidate {
		if err := recordSightingTx(tx, m.ID, in.Session, day, now); err != nil {
			return Memory{}, rep, err
		}
	} else if err := recordCreationSessionTx(tx, m.ID, in.Session, now); err != nil {
		return Memory{}, rep, err
	}
	if err := versionTx(tx, m, "create", "", now); err != nil {
		return Memory{}, rep, err
	}
	if err := syncIndexTx(tx, m.ID); err != nil { // 색인: 새 기억의 줄과 늦은 줄(쓰기 트랜잭션 끝)
		return Memory{}, rep, err
	}
	if rep, err = s.supersedeTx(tx, m, in, true, now); err != nil {
		return Memory{}, rep, err
	}
	// 새 기억에는 아직 어긋남 표시가 없어(표시는 커밋 뒤 SaveWith가 단다) 쌍 풀기 가드(guardSettleTx)를 부르지 않는다. 같은 제목
	// 갈래만 기존 기억의 쌍을 푼다.
	if len(rep.Asks) > 0 { // 확인을 청한다(U-1): 새 기억과 대체를 트랜잭션째 되돌린다(멱등 키도 남기지 않는다)
		return Memory{}, rep, nil
	}
	if err := savePinTx(tx, in, m.ID, now); err != nil {
		return Memory{}, rep, err
	}
	if err := recordTx(tx, in.Idem, m.ID, action, now); err != nil {
		return Memory{}, rep, err
	}
	if err := tx.Commit(); err != nil {
		return Memory{}, rep, err
	}
	m, err = s.Get(m.ID)
	return m, rep, err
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

// recordCreationSessionTx records the session a memory that was not made a candidate (confirmed by the user's words
// at once) was made in, in sighting_sessions only: it is no sighting day, but a later save of the same memory in that
// session is the same session, not a confirmation (confirmCheckTx). A session not known records nothing.
func recordCreationSessionTx(tx *sql.Tx, id, session string, now int64) error {
	key := SessionKey(session)
	if key == "" {
		return nil
	}
	// 날 칸은 비운다: 확정 증거 ①(seenApartTx)이 빈 날을 건너뛰어, 만든 세션이 다시 나온 날로 세지 않는다.
	_, err := tx.Exec(`INSERT OR IGNORE INTO sighting_sessions(memory_id, session, day, at) VALUES(?,?,'',?)`, id, key, now)
	return err
}

// sightTx records that memory id came up again in session on day with src. A quote of
// the user confirms a candidate, and a rejected (hidden) memory too when revive says the quote was
// checked (S-2); the evidence of the other sessions and days is checked after the
// transaction (ConfirmByEvidence), so the confirmation is in the ledger.
func sightTx(tx *sql.Tx, id string, src Source, session, day string, now int64, revive bool) error {
	m, err := getTx(tx, id)
	if err != nil {
		return err
	}
	if err := addSourceTx(tx, m.ID, src, now); err != nil {
		return err
	}
	m.holdReview()
	// 확인인가(L-1): 사용자 말로 다시 저장했거나, 이 기억이 아직 나온 적 없는 다른 세션에서 다시 나왔을 때다. 같은 세션의 재등장은 아니다.
	confirmed := src.Kind == SourceQuote
	if !confirmed {
		if confirmed, err = confirmCheckTx(tx, m.ID, session); err != nil {
			return err
		}
	}
	if err := recordSightingTx(tx, m.ID, session, day, now); err != nil {
		return err
	}
	next, reason := m.State, "다시 나옴: "+day
	switch {
	case src.Kind == SourceQuote && m.State == StateCandidate:
		next = StateConfirmed
	case src.Kind == SourceQuote && m.State == StateHidden && revive:
		next, reason = StateConfirmed, "사용자 말로 다시 저장해 되살림: "+day
	}
	if confirmed && (next == StateCandidate || next == StateConfirmed) {
		m.confirm(now)
	}
	action := "seen"
	if next != m.State {
		m.State = next
		action = "confirm"
	}
	m.Version++
	m.UpdatedAt = now
	return writeTx(tx, m, action, reason, now)
}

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

// addSourceTx attaches src to memory id. A source with nothing to point at is left out, unless it carries
// a trust other than its kind's: dropping a lowered one would make the memory read as trusted.
func addSourceTx(tx *sql.Tx, id string, src Source, now int64) error {
	if src.Ref == "" && src.Excerpt == "" && src.Kind != SourceSession && storedTrust(src) == "" {
		return nil
	}
	at := src.At
	if at == 0 {
		at = now
	}
	src.Excerpt, _ = storedExcerpt(src.Excerpt) // MatchQuote가 대조하는 것과 같은 발췌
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
	// 상시 핵심은 확정된 user·제품 기억이 한도 안에 있을 때만이다: 옮기거나 늘리거나 후보로 내리면 핵심에서 빠진다(S3).
	// 낡음(대체·낡음 표시)은 핵심 층이 확정만 읽어 빠지고, 표시는 남겨 대체한 새 판이 그 자리를 잇게 한다.
	if m.Pinned && action != "pin" && m.State != StateStale && m.State != StateHidden && !stillPinned(tx, m) {
		m.Pinned = false
	}
	tags, _ := json.Marshal(m.Tags)
	if _, err := tx.Exec(`UPDATE memories SET kind=?,scope=?,project=?,state=?,title=?,title_key=?,body=?,tags=?,version=?,updated_at=?,superseded_by=?,stale_reason=?,
		retention=?,review_days=?,review_at=?,expires_at=?,topic=?,tools=?,aliases=?,pinned=? WHERE id=?`,
		m.Kind, m.Scope, m.Project, m.State, m.Title, TitleKey(m.Title), m.Body, string(tags), m.Version, m.UpdatedAt, m.SupersededBy, m.StaleReason,
		m.Retention, m.ReviewDays, m.ReviewAt, m.ExpiresAt, m.Topic, toolsJSON(m.Tools), aliasesJSON(m.Aliases), m.Pinned, m.ID); err != nil {
		return err
	}
	if err := syncIndexTx(tx, m.ID); err != nil { // 색인: 고친 기억의 줄과 늦은 줄(쓰기 트랜잭션 끝)
		return err
	}
	return versionTx(tx, m, action, reason, now)
}

func versionTx(tx *sql.Tx, m Memory, action, reason string, now int64) error {
	m.Sources, m.Days, m.Links = nil, nil, nil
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
	Who             Who    // 비우면 사람. 사람이 아니면 사용자 인용 기억은 사용자 말이 있어야 고친다
	ExpectState     string // 비우지 않으면 지금 상태가 이것일 때만 고친다(자동 확정이 겹치지 않게)
	Idem            *Idem  // 멱등 키: 같은 키·같은 해시로 다시 오면 쓰지 않고 지금 기억을 돌려준다(idem.go)
	// Sources are new grounds of the change, attached in its transaction. Their trust is set under
	// TrustLimit (the channel's highest, empty is agent) as a save's is.
	Sources    []Source
	TrustLimit string
	// HostSession and Confirm are as a save's (SaveInput): when the user's words of the change would settle a
	// conflict pair by putting the user's rule or decision out of date, the update asks first (ErrConfirmNeeded,
	// the wait kept for HostSession) and goes through only with a confirmation that passes (confirm.go).
	HostSession string
	Confirm     *ConfirmWords
	// Recorded, when set, receives the id of the ledger line Update left for a change of the user's rule or decision
	// that passed the confirmation or an explicit instruction ("" when it left none): the caller then leaves no
	// second line for the same change (an applies-to move).
	Recorded *string
}

// Update edits a memory and records a new version. A writer other than the
// person changes a memory with the user's words only with the user's words,
// and confirms a candidate only with them (automatic confirmation goes through
// ConfirmByEvidence).
func (s *Store) Update(in UpdateInput) (Memory, error) {
	m, _, err := s.UpdateWith(in)
	return m, err
}

// UpdateWith is Update that also says, for an idempotency key that came before (in.Idem), the earlier
// application: then nothing was written and the memory comes back as it is now. The key is checked
// before anything else (a stale ExpectedVersion of the retried call does not matter) and recorded in
// the update's transaction.
func (s *Store) UpdateWith(in UpdateInput) (Memory, *SaveRequest, error) {
	if err := in.Idem.validate(); err != nil {
		return Memory{}, nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, nil, err
	}
	defer tx.Rollback()
	replay, err := replayTx(tx, in.Idem, ApplyUpdate)
	if err != nil {
		return Memory{}, nil, err
	}
	if replay != nil {
		if err := tx.Commit(); err != nil {
			return Memory{}, nil, err
		}
		m, err := s.Get(replay.MemoryID)
		return m, replay, err
	}
	m, err := s.update(tx, in)
	var need *ConfirmNeededError
	if errors.As(err, &need) { // 아무것도 쓰지 않았다: 쓰기 잠금을 풀고 그 대화의 대기만 남긴다
		_ = tx.Rollback()
		if kerr := s.keepAsks(in.HostSession, need.Asks); kerr != nil {
			return Memory{}, nil, kerr
		}
		return Memory{}, nil, err
	}
	return m, nil, err
}

// update is the body of Update in its transaction tx, which it commits.

func (s *Store) update(tx *sql.Tx, in UpdateInput) (Memory, error) {
	m, err := getTx(tx, in.ID)
	if err != nil {
		return m, err
	}
	// 고치기 전에 사용자 말 규칙·결정이었는지 본다: 이 고침이 붙이는 사용자 말 출처로 AI 추정이 그렇게 읽히면 안 된다(U-5).
	orig := m
	wasRuling, err := isUserRulingTx(tx, in.ID)
	if err != nil {
		return m, err
	}
	// 사용자 말 규칙·결정의 종류는 사람만 바꾼다: 사실로 낮추면 그 뒤의 고침·대체가 확인을 거치지 않는다(U-1).
	if wasRuling && in.Kind != nil && *in.Kind != orig.Kind && !in.confirmer().human() {
		return m, fmt.Errorf("%w: %s", ErrRulingKind, in.ID)
	}
	if in.ExpectedVersion != 0 && in.ExpectedVersion != m.Version {
		return m, ErrVersionConflict
	}
	if !in.Who.human() && in.State != nil && *in.State == StateConfirmed && m.State != StateConfirmed && in.Who.quote() == "" {
		return m, fmt.Errorf("%w: %s", ErrConfirmNeedsWords, in.ID)
	}
	// 출처가 믿을 수 없는 것뿐인 기억은 누가 하든 사용자 말 없이 확정하지 않는다(D7, 확정 길 ②·④: 제안 승인도
	// 이 길이다). 사용자 말이 오면 quote(owner) 출처가 붙어 풀린다.
	if in.State != nil && *in.State == StateConfirmed && m.State != StateConfirmed && in.Who.quote() == "" && Untrusted(m.Trust) {
		return m, fmt.Errorf("%w: %s", ErrUntrusted, in.ID)
	}
	if in.ExpectState != "" && m.State != in.ExpectState {
		return m, fmt.Errorf("%w: %s %s", ErrAutoSkip, in.ID, m.State)
	}
	prevState := m.State
	m.holdReview() // 고치기 전의 상태와 고친 시각으로 굳힌다: 확인이 아닌 수정이 90일 시계를 되감지 못하게
	// 고침의 새 출처: 출처가 믿을 수 없는 것뿐인 고침은 사용자 말 없이 owner·agent 기억을 고쳐 쓰지 못한다(D7,
	// 대체와 같은 규칙). 출처는 고침과 같은 트랜잭션에 붙어, 붙이지 못하면 고침도 남지 않는다.
	srcs, srcTrust, err := resolveTrusts(in.TrustLimit, in.Sources)
	if err != nil {
		return m, err
	}
	if len(srcs) > 0 && !mayOverride(srcTrust, m.Trust, in.Who.quote()) {
		return m, fmt.Errorf("%w: %s", ErrUntrusted, in.ID)
	}
	if err := guardTx(tx, in.Who, s.nowMs(), in.ID); err != nil {
		return m, err
	}
	for _, src := range srcs {
		if err := addSourceTx(tx, m.ID, src, s.nowMs()); err != nil {
			return m, err
		}
	}
	if in.Kind != nil {
		if !validKind(*in.Kind) {
			return m, ErrInvalid
		}
		m.Kind = *in.Kind
	}
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" || strings.ContainsAny(t, "\r\n") || utf8.RuneCountInString(t) > 200 {
			return m, ErrInvalid
		}
		m.Title = t
	}
	if in.Body != nil {
		m.Body = *in.Body
	}
	if in.Tags != nil {
		m.Tags = cleanTags(*in.Tags)
	}
	if in.Tools != nil {
		tools, err := cleanTools(*in.Tools)
		if err != nil {
			return m, err
		}
		m.Tools = tools
	}
	if in.Aliases != nil {
		aliases, err := cleanAliases(*in.Aliases)
		if err != nil {
			return m, err
		}
		m.Aliases = aliases
	}
	if in.Scope != nil {
		if !validScope(*in.Scope) {
			return m, ErrInvalid
		}
		m.Scope = *in.Scope
	}
	if in.Project != nil {
		m.Project = *in.Project
	}
	if in.Topic != nil {
		m.Topic = TopicKey(*in.Topic)
	}
	if in.State != nil {
		if !contains(States, *in.State) {
			return m, ErrInvalid
		}
		m.State = *in.State
		if m.State != StateStale {
			m.SupersededBy, m.StaleReason = "", ""
		} else if in.Reason != "" {
			m.StaleReason = in.Reason
		}
	}
	m.Version++
	m.UpdatedAt = s.nowMs()
	if confirmsReview(in, srcs) && (m.State == StateCandidate || m.State == StateConfirmed) {
		m.confirm(m.UpdatedAt)
	}
	action := in.Action
	if action == "" {
		action = "update"
	}
	// 사용자 말 규칙·결정의 주장(본문·제목)이나 적용 대상을 바꾸는 고침, 그것을 낡게 하는 고침(U-9), 사용자 말이 어긋남 쌍을 풀며
	// 사용자 말 규칙·결정을 낡게 할 고침은 먼저 묻는다(U-1, confirm.go): 아무것도 쓰지 않고 ErrConfirmNeeded. 대기는 이 고침이
	// 바꾸는 것 전체의 해시를 지녀(changeOf), 본문 고침을 물은 대기로 낡게 하기가 지나가지 않는다. 확인이 지나가면 고치고, 쌍의
	// 대체는 여기서 하며 새 쪽이 후보였으면 확정한다(쌍 풀기가 하던 것). 사람의 고침과 같은 주장의 고침은 묻지 않는다(U-7).
	// 낡음은 상태를 먼저 바꾸므로 m이 아니라 orig의 상태로 본다: m만 보면 낡게 하는 고침이 이 문을 건너뛴다.
	quote := userWordsOf(in.Who, srcs)
	var guarded SaveReport
	leaving := live(orig.State) && !live(m.State)
	confirmedLeave, confirmedEdit := false, false
	var confirmedChanges []ConfirmChange
	if c := in.confirmer(); wasRuling && !c.human() && ((live(m.State) && !editExempt(c, orig, m)) || leaving) {
		changes, hash := changeOf(orig, m)
		a := ConfirmAsk{ID: orig.ID, Title: orig.Title, Body: orig.Body, Changes: changes, hash: hash}
		if slices.Contains(changes, ChangeScope) {
			a.To = m.Scope
		}
		_, ok, err := askOrConfirmChangeTx(tx, c, a, m.UpdatedAt, &guarded)
		if err != nil {
			return m, err
		}
		confirmedLeave = ok && leaving
		confirmedEdit, confirmedChanges = ok && !leaving, changes
	}
	replaced := false
	if quote != "" { // 사용자 말이 없으면 쌍 풀기가 돌지 않는다
		if replaced, err = s.guardSettleTx(tx, in.confirmer(), m, m.UpdatedAt, &guarded); err != nil {
			return m, err
		}
	}
	if len(guarded.Asks) > 0 {
		return m, &ConfirmNeededError{Asks: guarded.Asks}
	}
	if replaced && m.State == StateCandidate {
		m.State = StateConfirmed
		m.confirm(m.UpdatedAt)
	}
	if err := writeTx(tx, m, action, in.Reason, m.UpdatedAt); err != nil {
		return m, err
	}
	// 사용자가 확인했거나 명시 지시로 지나간 변경은 원장에 한 줄을 남겨 감사 목록에서 되돌린다(U-9). 낡음이 옮김과 함께여도 한 줄이다.
	// 확인 없이 지나간 옮김(사람의 고침, 같은 주장)은 부르는 쪽이 남긴다(RecordEdit).
	if confirmedLeave || confirmedEdit {
		var lid string
		var err error
		if confirmedLeave {
			lid, err = s.recordConfirmedStaleTx(tx, orig, in.confirmer())
		} else {
			lid, err = s.recordConfirmedEditTx(tx, orig, confirmedChanges, in.confirmer())
		}
		if err != nil {
			return m, err
		}
		if in.Recorded != nil {
			*in.Recorded = lid
		}
	}
	if err := recordTx(tx, in.Idem, m.ID, ApplyUpdate, m.UpdatedAt); err != nil {
		return m, err
	}
	if err := tx.Commit(); err != nil {
		return m, err
	}
	if len(guarded.Superseded) > 0 { // 확인으로 대체한 쪽의 핵심 자리를 넘긴다(쌍 풀기가 하던 것). 그 쌍은 아래 쌍 풀기가 사용자 말로 닫는다
		_, _ = s.inheritPin(m, guarded.Superseded, in.Who)
	}
	// 사용자 말(사용자 말 출처나 함께 준 말)이 어긋남 쌍의 어느 쪽에 닿았으면 쌍을 푼다(settleConflictsAfterQuote).
	// 사용자 말로 확정했으면 표시를 상태로 닫기 전에 푼다: 먼저 닫으면 쌍을 찾지 못해 옛 쪽이 대체되지 않은 채 둘 다 확정으로
	// 남고 핵심 자리도 넘어가지 않는다. 낡음·숨김은 표시를 그 상태로 먼저 닫아, 버린 새 쪽이 옛 쪽을 대체하지 않게 한다.
	settled := false
	if quote != "" && m.State == StateConfirmed {
		// 다른 자리 쌍은 예전처럼 상태(확정)로 닫는다: 쌍 풀기에 맡기면 사용자 말로 닫혀, 다른 자리의 옛 쪽이 「사용자가 고른 값」이 된다.
		s.closeOtherPlaceFlagsOf(m, m.State)
		_, _ = s.settleConflictsAfterQuote(m.ID, quote)
		settled = true
	}
	if m.State != StateCandidate {
		s.closeFlagsOf(m.ID, m.State)
	} else if prevState == StateConfirmed && in.Who.human() {
		// 사람이 확정을 후보로 내렸다: 자동화가 같은 증거로 다시 확정하지 않게 보류로 남긴다(사람이 확정하면 풀린다).
		s.holdConfirm(m.ID, in.Who)
	}
	if quote != "" && !settled {
		_, _ = s.settleConflictsAfterQuote(m.ID, quote)
	}
	for _, id := range guarded.Superseded { // 대체한 쪽에 남은 다른 표시는 낡음으로 닫는다(저장의 대체와 같다)
		s.closeFlagsOf(id, StateStale)
	}
	return s.Get(m.ID)
}

// confirmsReview says whether an update is a confirmation of the memory (L-1): the user's words are behind it
// (given with it or a quote source) or the person made it (Actor user, named: a Who left empty is no one in
// particular, as the automatic changes and proposals pass it), and it changes what the memory says, adds a
// source or confirms it. A change of state alone and an AI's edit without the user's words are not.
func confirmsReview(in UpdateInput, srcs []Source) bool {
	if in.Who.Actor != ActorUser && userWordsOf(in.Who, srcs) == "" {
		return false
	}
	edits := in.Kind != nil || in.Title != nil || in.Body != nil || in.Tags != nil || in.Tools != nil || in.Aliases != nil ||
		in.Scope != nil || in.Project != nil || in.Topic != nil || len(srcs) > 0
	return edits || (in.State != nil && *in.State == StateConfirmed)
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

// SupersedeInput is a replacement of OldID by NewID that a writer asks for (memory_update action supersede):
// Who and TrustLimit are the writer and its channel, HostSession and Confirm as a save's (SaveInput).
type SupersedeInput struct {
	OldID, NewID, Reason string
	Who                  Who
	TrustLimit           string
	HostSession          string
	Confirm              *ConfirmWords
}

// SupersedeWith is SupersedeAs for a writer's own request, which goes through the conversation's confirmation
// (U-1, confirm.go): a writer other than the person that replaces the user's rule or decision with another claim
// gets ErrConfirmNeeded (a ConfirmNeededError, the wait kept for HostSession) and nothing changes, unless it
// carries a confirmation that passes; that replacement is kept in the ledger like a confirmed save's.
func (s *Store) SupersedeWith(in SupersedeInput) (Memory, error) {
	c := confirmer{Who: in.Who, TrustLimit: in.TrustLimit, HostSession: in.HostSession, Confirm: in.Confirm}
	m, err := s.supersedeAs(in.OldID, in.NewID, in.Reason, in.Who, &c)
	if need := (*ConfirmNeededError)(nil); errors.As(err, &need) { // 트랜잭션은 이미 되돌렸다: 그 대화의 대기만 남긴다
		if kerr := s.keepAsks(in.HostSession, need.Asks); kerr != nil {
			return Memory{}, kerr
		}
		return Memory{}, err
	}
	return m, err
}

// SupersedeAs marks old as stale, replaced by newID, by writer w: a writer
// other than the person needs the user's words to replace what the user said.
// It does not ask (the settling of a conflict pair calls it once the change is decided); a writer's own request
// goes through SupersedeWith.
func (s *Store) SupersedeAs(oldID, newID, reason string, w Who) (Memory, error) {
	return s.supersedeAs(oldID, newID, reason, w, nil)
}

// supersedeAs is SupersedeAs; a non-nil gate first asks as SupersedeWith says.
func (s *Store) supersedeAs(oldID, newID, reason string, w Who, gate *confirmer) (Memory, error) {
	if _, err := getTx(s.db, newID); err != nil {
		return Memory{}, err
	}
	if oldID == newID {
		return Memory{}, ErrInvalid
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	m, err := getTx(tx, oldID)
	if err != nil {
		return m, err
	}
	if err := guardTx(tx, w, s.nowMs(), oldID); err != nil {
		return m, err
	}
	// 출처가 믿을 수 없는 것뿐인 기억은 사용자 말 없이 owner·agent 기억을 낡게 하지 못한다(D7).
	if newTrust, err := memoryTrustTx(tx, newID); err != nil {
		return m, err
	} else if !mayOverride(newTrust, m.Trust, w.quote()) {
		return m, fmt.Errorf("%w: %s", ErrUntrusted, newID)
	}
	// 사용자 말 규칙·결정을 다른 주장으로 바꾸는 쓰는 쪽의 요청은 먼저 묻는다(U-1). 사람·같은 주장은 묻지 않는다(U-7).
	before, confirmed := m, false
	var nw Memory
	if gate != nil && (m.State == StateCandidate || m.State == StateConfirmed) {
		ruling, err := isUserRulingTx(tx, oldID)
		if err != nil {
			return m, err
		}
		if ruling {
			if nw, err = getTx(tx, newID); err != nil {
				return m, err
			}
			var rep SaveReport
			out, ok, err := settleAskTx(tx, *gate, m, nw, s.nowMs(), &rep)
			if err != nil {
				return m, err
			}
			if out == OutcomeConfirmAsk {
				return m, &ConfirmNeededError{Asks: rep.Asks}
			}
			confirmed = ok
		}
	}
	m.State, m.SupersededBy, m.StaleReason = StateStale, newID, reason
	m.Version++
	m.UpdatedAt = s.nowMs()
	if err := writeTx(tx, m, "supersede", reason, m.UpdatedAt); err != nil {
		return m, err
	}
	if confirmed {
		// 사용자가 확인한 새 값은 확정이다(U-2): 후보였으면 같은 트랜잭션에서 확정한다(되돌리면 후보로 돌아간다, 원장).
		if nw.State == StateCandidate {
			nw.State = StateConfirmed
			nw.Version++
			nw.UpdatedAt = m.UpdatedAt
			nw.confirm(nw.UpdatedAt)
			if err := writeTx(tx, nw, "confirm", "사용자가 대화에서 확인한 대체", nw.UpdatedAt); err != nil {
				return m, err
			}
		}
		if err := s.recordConfirmedReplaceTx(tx, before, nw, *gate); err != nil {
			return m, err
		}
	}
	if err := tx.Commit(); err != nil {
		return m, err
	}
	if confirmed { // 옛 기억의 핵심 자리를 새 값이 잇는다(저장·쌍 풀기의 대체와 같은 함수)
		if heir, err := s.Get(newID); err == nil {
			_, _ = s.inheritPin(heir, []string{oldID}, w)
		}
	}
	return s.Get(oldID)
}

// History lists every version of a memory, oldest first.
func (s *Store) History(id string) ([]Version, error) {
	rows, err := s.db.Query(`SELECT version,action,reason,at,snapshot FROM memory_versions WHERE memory_id=? ORDER BY version`, id)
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
		_ = json.Unmarshal([]byte(snap), &v.Memory)
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return out, rows.Err()
}

// FindInput selects memories.
type FindInput struct {
	Query   string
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
}

// Hit is a found memory with its score for the query: 0~1 for each query on its own (rank.go), 1 for an
// empty query.
type Hit struct {
	Memory Memory
	Score  float64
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
func (s *Store) FindScored(in FindInput) ([]Hit, error) {
	// ReadOnly는 쓰기 잠금 없이 연다: modernc sqlite는 _txlock=immediate 연결에서도 이때 BEGIN(DEFERRED)을 쓴다. WAL이라
	// 다른 연결의 쓰기를 막지 않고 첫 읽기의 시점을 끝까지 본다. 읽기 전용 열기(mode=ro)에서도 된다.
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	read, err := s.readFind(tx, in)
	// 읽기를 마치면 바로 닫는다: 저장소의 연결은 하나라 트랜잭션을 쥔 동안 이 프로세스의 다른 op가 기다린다.
	if rerr := tx.Rollback(); err == nil {
		err = rerr
	}
	if err != nil {
		return nil, err
	}
	if s.rankStep != nil {
		s.rankStep()
	}
	if in.Current || in.WithNotCurrent {
		v, err := s.Viewer()
		if err != nil {
			return nil, err
		}
		asked := in.States
		if len(asked) == 0 {
			asked = []string{StateCandidate, StateConfirmed}
		}
		read.all = slices.DeleteFunc(read.all, func(m Memory) bool {
			if in.Current {
				return v.Why(m) != WhyCurrent
			}
			return !contains(asked, m.State) && v.Why(m) == WhyCurrent
		})
	}
	return rankFind(in, read), nil
}

// findRead is what a find reads in its transaction: the memories in its states that it may return, and
// their scores (nil for an empty query, where every memory scores 1).
type findRead struct {
	all    []Memory
	scores map[string]float64
	empty  bool
}

func (s *Store) readFind(q querier, in FindInput) (findRead, error) {
	states := in.States
	if len(states) == 0 {
		states = []string{StateCandidate, StateConfirmed}
	}
	if in.WithNotCurrent {
		// 후보·확정 중 현재 값이 아닌 것도 읽어야 하므로 두 상태를 더한다. 요청하지 않은 상태의 현재 값은 FindScored가 거른다.
		for _, st := range []string{StateCandidate, StateConfirmed} {
			if !contains(states, st) {
				states = append(slices.Clone(states), st)
			}
		}
	}
	// 빈 질의(공백뿐)는 색인을 거치지 않고 모두 1점이다. 토큰이 없는 질의(기호뿐)는 아무것도 맞지 않는다.
	r := findRead{empty: strings.TrimSpace(in.Query) == ""}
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
	qs := scoreTokens(in.Query)
	if len(qs) == 0 {
		return r, nil
	}
	if r.scores, err = queryScores(q, qs, in.SkipUnknownTokens, s.findStep); err != nil {
		return r, err
	}
	ids := make([]string, 0, len(r.scores))
	for id, sc := range r.scores {
		if sc > 0 {
			ids = append(ids, id)
		}
	}
	r.all, err = memoriesTx(q, ids, states)
	return r, err
}

// rankFind filters and orders what a find read. It reads nothing.
func rankFind(in FindInput, read findRead) []Hit {
	all, scores, empty := read.all, read.scores, read.empty
	type ranked struct {
		Hit
		key  float64 // 비교용으로 반올림한 점수: 같은 값의 부동소수점 오차가 순위를 가르지 않게
		here bool
	}
	var tags []string
	for _, t := range in.Tags {
		if k := TagKey(t); k != "" {
			tags = append(tags, k)
		}
	}
	var hits []ranked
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
		score := 1.0
		if !empty {
			if score = scores[m.ID]; score <= 0 {
				continue
			}
		}
		hits = append(hits, ranked{Hit{m, score}, math.Round(score * 1e9), !empty && in.here(m)})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.key != b.key {
			return a.key > b.key
		}
		// 후보는 회상에 쓰되 확정보다 뒤에 둔다(A2).
		if ca, cb := a.Memory.State == StateConfirmed, b.Memory.State == StateConfirmed; ca != cb {
			return ca
		}
		if a.here != b.here {
			return a.here
		}
		if a.Memory.UpdatedAt != b.Memory.UpdatedAt {
			return a.Memory.UpdatedAt > b.Memory.UpdatedAt
		}
		return a.Memory.ID < b.Memory.ID
	})
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	var out []Hit
	for i := 0; i < len(hits) && i < limit; i++ {
		out = append(out, hits[i].Hit)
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
	return out, fillTrust(q, out, `memory_id IN (SELECT id FROM memories WHERE state IN (`+ph+`))`, args...)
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
