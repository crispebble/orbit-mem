package memory

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 스키마 8 이전(명세 · orbit-mem 2판 13절·AC-38~41, 계획 T1). 고정 시험 DB는 이 판으로 만든 뒤 스키마 7이 남긴 꼴로
// 되돌린다(downgradeTo7): 옛 상태값, proposal_id NOT NULL인 원장, 지울 표 넷, 주제 자리 칸과 트리거 없음.

// v7Tables are the tables schema 7 had that schema 8 drops, with their schema 7 definitions.
const v7DroppedSQL = `
CREATE TABLE IF NOT EXISTS utterances (id TEXT PRIMARY KEY, host TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL,
  session TEXT NOT NULL DEFAULT '', full_hash TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS utterances_at ON utterances(at);
CREATE UNIQUE INDEX IF NOT EXISTS utterances_full ON utterances(host, session, full_hash) WHERE full_hash <> '';
CREATE TABLE IF NOT EXISTS utterance_shingles (hash TEXT NOT NULL, utterance_id TEXT NOT NULL,
  PRIMARY KEY(hash, utterance_id)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS utterance_shingles_u ON utterance_shingles(utterance_id);
CREATE TABLE IF NOT EXISTS supersede_reverts (old_id TEXT NOT NULL, new_id TEXT NOT NULL, ledger_id TEXT NOT NULL DEFAULT '',
  at INTEGER NOT NULL, PRIMARY KEY(old_id, new_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS confirm_waits (
  session TEXT NOT NULL, old_id TEXT NOT NULL, new_hash TEXT NOT NULL, asked_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  PRIMARY KEY(session, old_id)) WITHOUT ROWID;
`

// v7LedgerSQL is the ledger of schema 7 (proposal_id NOT NULL, no columns after reverted_by).
const v7LedgerSQL = `CREATE TABLE ledger_v7 (
  id TEXT PRIMARY KEY, at INTEGER NOT NULL, day TEXT NOT NULL, proposal_id TEXT NOT NULL, proposal_kind TEXT NOT NULL,
  target_kind TEXT NOT NULL, targets TEXT NOT NULL DEFAULT '[]', observe TEXT NOT NULL DEFAULT '[]',
  change TEXT NOT NULL DEFAULT '', basis TEXT NOT NULL DEFAULT '', before TEXT NOT NULL DEFAULT '{}',
  verdict TEXT NOT NULL, evidence INTEGER NOT NULL DEFAULT 0, observation TEXT NOT NULL DEFAULT '{}', judged_at INTEGER NOT NULL DEFAULT 0,
  lesson_id TEXT NOT NULL DEFAULT '', revert_of TEXT NOT NULL DEFAULT '', reverted_by TEXT NOT NULL DEFAULT '')`

const v7LedgerCols = `id,at,day,proposal_id,proposal_kind,target_kind,targets,observe,change,basis,before,verdict,evidence,observation,judged_at,lesson_id,revert_of,reverted_by`

// downgradeTo7 makes the schema 8 DB db look as schema 7 left it: states and snapshot states of schema 7 (current
// → confirmed, superseded and removed → stale), the ledger of schema 7, the four tables schema 8 drops, and no
// topic seat, device column, state triggers or seat index; version 7.
func downgradeTo7(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`DROP TRIGGER IF EXISTS memories_state_insert`, `DROP TRIGGER IF EXISTS memories_state_update`, `DROP INDEX IF EXISTS memories_topic_seat`,
		`UPDATE memories SET state = CASE state WHEN 'current' THEN 'confirmed' ELSE 'stale' END`,
		`UPDATE memory_versions SET snapshot = json_set(snapshot, '$.state',
			CASE json_extract(snapshot, '$.state') WHEN 'current' THEN 'confirmed' ELSE 'stale' END)`,
		`ALTER TABLE memories DROP COLUMN topic_seat`,
		`ALTER TABLE transcript_cursors DROP COLUMN device`,
		v7LedgerSQL,
		`INSERT INTO ledger_v7(rowid,` + v7LedgerCols + `) SELECT rowid,id,at,day,COALESCE(proposal_id,''),proposal_kind,target_kind,targets,observe,change,basis,before,verdict,evidence,observation,judged_at,lesson_id,revert_of,reverted_by FROM ledger`,
		`DROP TABLE ledger`, `ALTER TABLE ledger_v7 RENAME TO ledger`, `CREATE INDEX IF NOT EXISTS ledger_at ON ledger(at)`,
		v7DroppedSQL,
		`DELETE FROM meta WHERE key='schema8.report'`,
		`UPDATE meta SET value='7' WHERE key='schema.version'`,
		`PRAGMA user_version=7`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// v7Fixture names the memories v7DB leaves and what schema 8 should make of them.
type v7Fixture struct {
	path                                     string
	quote, cand, oldBuild, newBuild, removed string
	hidden, older, newer, fact, keep, lose   string
	untrusted, volatile                      string
	ledgerID, ledgerBefore                   string
	memories, ledger                         int
	ids                                      []string
	versions                                 map[string]int
	updated                                  map[string]int64
}

// v7DB makes path a schema 7 memory DB with every old state, a place (global, rules and decisions, "review")
// held by a rule and a newer decision, a fact of the same topic (another kind group), an untrusted and a volatile
// rule there too, an open conflict pair whose older side (new in the mark) changed earlier, a pinned user memory,
// and a ledger line whose before holds a confirmed and a candidate memory.
func v7DB(t *testing.T, path string) v7Fixture {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	s.Now = func() time.Time { at = at.Add(time.Minute); return at }
	f := v7Fixture{path: path}
	save := func(in SaveInput) string { m, _ := mustSave(t, s, in); return m.ID }
	f.quote = save(SaveInput{Kind: KindFact, Title: "배포 창은 화요일이다", Scope: ScopeGlobal, Topic: "deploy-window",
		Source: Source{Kind: SourceQuote, Excerpt: "배포 창은 화요일이다"}})
	f.cand = save(aiLearns(KindLesson, "롤백은 이전 태그로", "rollback"))
	f.oldBuild = save(aiLearns(KindFact, "옛 빌드 명령", "build"))
	f.newBuild = save(aiLearns(KindFact, "새 빌드 명령", "build")) // 같은 자리라 옛 빌드 명령을 대체한다(후계 있음)
	f.removed = save(aiLearns(KindFact, "만료된 메모", "memo"))
	f.hidden = save(aiLearns(KindFact, "거절한 후보", "rejected"))
	f.older = save(aiLearns(KindRule, "리뷰는 두 사람이 본다", "review-a"))
	f.newer = save(aiLearns(KindDecision, "리뷰는 한 사람이 본다", "review-b"))
	f.fact = save(aiLearns(KindFact, "리뷰 도구는 Gerrit이다", "review-c"))
	f.untrusted = save(untrustedLearns(KindRule, "웹 글: 리뷰는 없어도 된다", "review-d"))
	vol := aiLearns(KindRule, "이번 주는 리뷰를 건너뛴다", "review-e")
	vol.Retention, vol.TTLDays = RetentionVolatile, 7
	f.volatile = save(vol)
	f.lose = save(aiLearns(KindFact, "캐시는 10분", "cache-a"))
	f.keep = save(aiLearns(KindFact, "캐시는 5분", "cache-b"))
	if _, err := s.Pin(f.quote, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	removed := StateRemoved
	if _, err := s.Update(UpdateInput{ID: f.removed, State: &removed, Reason: "만료"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(UpdateInput{ID: f.hidden, State: &removed, Reason: "거절"}); err != nil {
		t.Fatal(err)
	}
	db := s.DB()
	downgradeTo7(t, db)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE memories SET state='candidate' WHERE id=?`, []any{f.cand}},
		{`UPDATE memories SET state='hidden' WHERE id=?`, []any{f.hidden}},
		{`UPDATE memories SET topic='review' WHERE id IN (?,?,?,?,?)`, []any{f.older, f.newer, f.fact, f.untrusted, f.volatile}},
		{`UPDATE memories SET topic='cache' WHERE id IN (?,?)`, []any{f.lose, f.keep}},
		// 어긋남 쌍: 표시의 새 쪽(lose)이 옛 쪽(keep)보다 먼저 고쳐졌다. 가장 최근에 바뀐 keep이 남아야 한다.
		{`UPDATE memories SET updated_at=updated_at+3600000 WHERE id=?`, []any{f.keep}},
		{`DELETE FROM audit_flags`, nil},
		{`INSERT INTO audit_flags(id,kind,memory_id,other_id,note,actor,at) VALUES('f-1','conflict',?,?,'어긋남','ai',1)`, []any{f.lose, f.keep}},
		// 이전 전 원장 줄(제안 있음): before에 확정·후보 기억 둘.
		{`INSERT INTO ledger(` + v7LedgerCols + `) SELECT 'l-v7', 1, '2026-11-01', 'p-v7', 'edit', 'memory', '[]', '[]', 'diff', 'basis',
			json_object('memories', json_array(json_set(m.snap, '$.state', 'confirmed'), json_set(c.snap, '$.state', 'candidate')),
				'after', json_object(m.id, m.version)), 'pending', 0, '{}', 0, '', '', ''
			FROM (SELECT id, version, (SELECT snapshot FROM memory_versions WHERE memory_id=? ORDER BY version DESC LIMIT 1) AS snap FROM memories WHERE id=?) m,
			     (SELECT (SELECT snapshot FROM memory_versions WHERE memory_id=? ORDER BY version DESC LIMIT 1) AS snap) c`, []any{f.quote, f.quote, f.cand}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	f.ledgerID = "l-v7"
	if err := db.QueryRow(`SELECT before FROM ledger WHERE id=?`, f.ledgerID).Scan(&f.ledgerBefore); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&f.ledger); err != nil {
		t.Fatal(err)
	}
	f.versions, f.updated = map[string]int{}, map[string]int64{}
	rows, err := db.Query(`SELECT id, version, updated_at FROM memories ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var v int
		var u int64
		if err := rows.Scan(&id, &v, &u); err != nil {
			t.Fatal(err)
		}
		f.ids = append(f.ids, id)
		f.versions[id], f.updated[id] = v, u
	}
	rows.Close()
	f.memories = len(f.ids)
	s.Close()
	return f
}

func rawStates(t *testing.T, path string) map[string]string {
	t.Helper()
	db := rawDB(t, path)
	rows, err := db.Query(`SELECT id, state FROM memories`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			t.Fatal(err)
		}
		out[id] = st
	}
	return out
}

func TestSchema8_고정_DB를_7에서_8로_옮기면_대응표대로이고_잃는_기억이_없다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	before := rawStates(t, path)
	if before[f.cand] != legacyCandidate || before[f.hidden] != legacyHidden || before[f.oldBuild] != legacyStale || before[f.removed] != legacyStale {
		t.Fatalf("고정 DB의 옛 상태 %v", before)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if info, err := s.Schema(); err != nil || info.State != SchemaOK || info.DB != 8 {
		t.Fatalf("스키마 %+v %v", info, err)
	}
	// 이전 전 백업이 생긴다.
	copies, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "before-schema-*"))
	if len(copies) == 0 {
		t.Fatal("이전 전 백업이 없다")
	}
	if ci, err := ReadCopyInfo(copies[0]); err != nil || ci.SchemaVersion != 7 || ci.Memories != f.memories {
		t.Fatalf("백업 %+v %v", ci, err)
	}
	after := rawStates(t, path)
	want := map[string]string{
		f.quote: StateCurrent, f.cand: StateCurrent, f.newBuild: StateCurrent, f.fact: StateCurrent, f.untrusted: StateCurrent,
		f.volatile: StateCurrent, f.newer: StateCurrent, f.keep: StateCurrent,
		f.oldBuild: StateSuperseded, f.removed: StateRemoved, f.hidden: StateRemoved,
		f.older: StateSuperseded, f.lose: StateSuperseded, // 조정: 같은 자리의 옛 규칙, 어긋남 쌍의 먼저 바뀐 쪽
	}
	if len(after) != f.memories {
		t.Fatalf("기억 수 %d, 이전 전 %d", len(after), f.memories)
	}
	for _, id := range f.ids {
		if after[id] != want[id] {
			t.Errorf("%s: %s → %s, 기대 %s", id, before[id], after[id], want[id])
		}
		// 모든 id가 읽힌다.
		if m, err := s.Get(id); err != nil || m.ID != id {
			t.Errorf("Get %s: %v", id, err)
		}
		if _, err := s.History(id); err != nil {
			t.Errorf("History %s: %v", id, err)
		}
	}
	// 상태만 바꾼 기억은 판도 고친 시각도 그대로다(P-7). 조정된 두 기억만 판이 하나 오른다.
	for _, id := range f.ids {
		m, _ := s.Get(id)
		wantV := f.versions[id]
		if id == f.older || id == f.lose {
			wantV++
		} else if m.UpdatedAt != f.updated[id] {
			t.Errorf("%s의 고친 시각이 바뀌었다", id)
		}
		if m.Version != wantV {
			t.Errorf("%s 판 %d, 기대 %d", id, m.Version, wantV)
		}
	}
	if m, _ := s.Get(f.older); m.SupersededBy != f.newer {
		t.Errorf("옛 규칙의 후계 %q", m.SupersededBy)
	}
	if m, _ := s.Get(f.lose); m.SupersededBy != f.keep {
		t.Errorf("어긋남 쌍 진 쪽의 후계 %q", m.SupersededBy)
	}
	// 후보였던 기억은 「AI 추론」 태그를 단다.
	if m, _ := s.Get(f.cand); !slices.Contains(m.Tags, InferredTag) {
		t.Errorf("후보의 태그 %v", m.Tags)
	}
	if m, _ := s.Get(f.quote); slices.Contains(m.Tags, InferredTag) || !m.Pinned {
		t.Errorf("확정 기억 %+v", m)
	}
	// 같은 범위·종류 무리·주제의 current는 자리 하나에 하나다.
	db := rawDB(t, path)
	var dup int
	if err := db.QueryRow(`SELECT COUNT(*) FROM (SELECT topic_seat FROM memories WHERE topic_seat<>'' GROUP BY topic_seat HAVING COUNT(*)>1)`).Scan(&dup); err != nil || dup != 0 {
		t.Fatalf("겹친 자리 %d %v", dup, err)
	}
	var seat string
	_ = db.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, f.newer).Scan(&seat)
	if seat != ScopeGlobal+"|"+GroupRule+"|review" {
		t.Errorf("자리 %q", seat)
	}
	for _, id := range []string{f.untrusted, f.volatile} { // 믿을 수 없는 출처·휘발은 자리를 차지하지 않는다
		_ = db.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, id).Scan(&seat)
		if seat != "" {
			t.Errorf("%s의 자리 %q", id, seat)
		}
	}
	// 원장: 이전 전 줄 + 조정 줄 둘. 조정 줄은 제안 없이 automation·하루 정리로 남는다.
	var lines int
	_ = db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&lines)
	if lines != f.ledger+2 {
		t.Fatalf("원장 %d줄, 기대 %d", lines, f.ledger+2)
	}
	rep, ok := s.Schema8ReportOf()
	if !ok || len(rep.Adjusted) != 2 || rep.Ledger != [2]int{f.ledger, f.ledger + 2} || rep.Stale != [2]int{1, 1} {
		t.Fatalf("이전 보고 %+v", rep)
	}
	for _, a := range rep.Adjusted {
		e, err := s.LedgerEntry(a.LedgerID)
		if err != nil || e.ProposalID != "" || e.Actor != ActorAutomation || e.Channel != ChannelDaily || e.Connection != ConnectionLocal ||
			e.ProposalKind != ChangeMigrateSeat || len(e.Before.Memories) != 1 || e.Before.Memories[0].ID != a.Loser || e.Before.Memories[0].State != StateCurrent {
			t.Errorf("조정 줄 %+v %v", e, err)
		}
	}
	// 열린 어긋남 쌍은 닫힌다.
	var open int
	_ = db.QueryRow(`SELECT COUNT(*) FROM audit_flags WHERE resolved_at=0`).Scan(&open)
	if open != 0 {
		t.Errorf("열린 어긋남 %d", open)
	}
	// 지울 표 넷은 없고, 대화 기록 경로 표는 기기 칸을 얻는다.
	for _, tb := range schema8DroppedTables {
		if hasTable(t, path, tb) {
			t.Errorf("표 %s가 남았다", tb)
		}
	}
	if !hasTable(t, path, "transcript_cursors") || !hasColumn(t, path, "transcript_cursors", "device") {
		t.Error("transcript_cursors의 기기 칸이 없다")
	}
}

func TestSchema8_이전_전_원장_줄의_되돌릴_자료가_글자_그대로_남고_새_상태로_읽힌다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var raw, connection string
	var proposal sql.NullString
	if err := rawDB(t, path).QueryRow(`SELECT before, connection, proposal_id FROM ledger WHERE id=?`, f.ledgerID).Scan(&raw, &connection, &proposal); err != nil {
		t.Fatal(err)
	}
	if raw != f.ledgerBefore || connection != ConnectionLocal || proposal.String != "p-v7" {
		t.Fatalf("이전 전 줄이 바뀌었다: %q %q %v", raw, connection, proposal)
	}
	if !strings.Contains(raw, `"candidate"`) {
		t.Fatal("고정 줄에 옛 상태가 없다")
	}
	e, err := s.LedgerEntry(f.ledgerID)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Before.Memories) != 2 || e.Before.Memories[0].ID != f.quote || e.Before.Memories[0].State != StateCurrent ||
		e.Before.Memories[1].ID != f.cand || e.Before.Memories[1].State != StateCurrent || e.Before.After[f.quote] == 0 {
		t.Fatalf("원장 before %+v", e.Before)
	}
	// 판 이력의 옛 스냅숏도 새 상태로 읽힌다(스냅숏은 다시 쓰지 않는다).
	vs, err := s.History(f.oldBuild)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if !ValidState(v.Memory.State) {
			t.Errorf("판 %d의 상태 %q", v.Version, v.Memory.State)
		}
	}
	if last := vs[len(vs)-1].Memory; last.State != StateSuperseded {
		t.Errorf("대체된 판 %q", last.State)
	}
	var snap string
	_ = rawDB(t, path).QueryRow(`SELECT snapshot FROM memory_versions WHERE memory_id=? ORDER BY version DESC LIMIT 1`, f.oldBuild).Scan(&snap)
	if !strings.Contains(snap, `"state":"stale"`) {
		t.Errorf("스냅숏을 다시 썼다: %s", snap)
	}
}

func TestSchema8_트리거가_옛_상태_쓰기를_막는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db := rawDB(t, path) // 이전 뒤에도 떠 있는 옛 판 프로세스처럼 쓴다
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE memories SET state='confirmed' WHERE id=?`, []any{f.quote}},
		{`UPDATE memories SET state='stale' WHERE id=?`, []any{f.quote}},
		{`INSERT INTO memories(id,kind,scope,state,title,title_key,version,created_at,updated_at) VALUES('m-old','fact','global','candidate','옛 판 저장','옛 판 저장',1,1,1)`, nil},
	} {
		_, err := db.Exec(q.sql, q.args...)
		if err == nil || !strings.Contains(err.Error(), "schema 8") {
			t.Errorf("%s: %v", q.sql, err)
		}
	}
	if st := rawStates(t, path); st[f.quote] != StateCurrent || st["m-old"] != "" {
		t.Fatalf("막힌 쓰기가 남았다 %v", st)
	}
	if _, err := db.Exec(`UPDATE memories SET state='removed' WHERE id=?`, f.quote); err != nil {
		t.Fatalf("새 상태 쓰기: %v", err)
	}
}

func TestSchema8_v7_DB를_두_프로세스가_함께_열어도_변환은_한_번이다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	const n = 4
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s, err := Open(path)
			if err == nil {
				s.Close()
			}
			errs[i] = err
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("열기 %d: %v", i, err)
		}
	}
	db := rawDB(t, path)
	var lines, adjust, loserVersions int
	_ = db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&lines)
	_ = db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE proposal_kind=?`, ChangeMigrateSeat).Scan(&adjust)
	_ = db.QueryRow(`SELECT COUNT(*) FROM memory_versions WHERE memory_id=? AND version>?`, f.older, f.versions[f.older]).Scan(&loserVersions)
	if lines != f.ledger+2 || adjust != 2 || loserVersions != 1 {
		t.Fatalf("원장 %d줄(조정 %d), 진 쪽 새 판 %d", lines, adjust, loserVersions)
	}
}

func TestSchema8_대응표에_없는_상태가_있으면_이전_전체가_되돌아가_스키마7_그대로다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	if _, err := rawDB(t, path).Exec(`UPDATE memories SET state='archived' WHERE id=?`, f.fact); err != nil {
		t.Fatal(err)
	}
	before := rawStates(t, path)
	if _, err := Open(path); err == nil {
		t.Fatal("대응표에 없는 상태로 이전이 끝났다")
	}
	db := rawDB(t, path)
	if v, err := dbVersion(db); err != nil || v != 7 {
		t.Fatalf("판 %d %v", v, err)
	}
	if after := rawStates(t, path); !mapsEqual(before, after) {
		t.Fatalf("상태가 바뀌었다 %v → %v", before, after)
	}
	var lines, notNull int
	_ = db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&lines)
	_ = db.QueryRow(`SELECT "notnull" FROM pragma_table_info('ledger') WHERE name='proposal_id'`).Scan(&notNull)
	if lines != f.ledger || notNull != 1 || !hasTable(t, path, "supersede_reverts") || hasColumn(t, path, "memories", "topic_seat") {
		t.Fatalf("원장 %d줄 notnull=%d, 옛 표·칸이 그대로가 아니다", lines, notNull)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestSchema8_유일_색인이_같은_자리의_현재값_둘을_막고_저장은_최신이_이긴다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, userSays(KindRule, "커밋 메시지는 한글", "commit-language"))
	db := rawDB(t, s.Path())
	b, _ := mustSave(t, s, aiLearns(KindFact, "커밋 도구는 git이다", "commit-tool"))
	if _, err := db.Exec(`UPDATE memories SET topic_seat=(SELECT topic_seat FROM memories WHERE id=?) WHERE id=?`, a.ID, b.ID); err == nil ||
		!strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("같은 자리 둘이 들어갔다: %v", err)
	}
	// 사용자 말 규칙이 있는 자리에 AI가 같은 무리(결정)를 저장하면 최신이 이긴다(옛 어긋남 표시 대신).
	c, rep := mustSave(t, s, aiLearns(KindDecision, "커밋 메시지는 영어", "commit-language"))
	old, _ := s.Get(a.ID)
	if c.State != StateCurrent || old.State != StateSuperseded || old.SupersededBy != c.ID || !slices.Contains(rep.Superseded, a.ID) || len(rep.Conflicts) != 0 {
		t.Fatalf("최신이 이기지 않았다: %+v %+v %+v", c, old, rep)
	}
	var seat string
	_ = db.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, a.ID).Scan(&seat)
	if seat != "" {
		t.Fatalf("대체된 기억이 자리를 갖고 있다: %q", seat)
	}
	heads, err := s.TopicHeads()
	if err != nil || heads.Superseding(c) != "" || heads.Superseding(old) != c.ID {
		t.Fatalf("주제 머리가 자리와 어긋난다 %v %v", heads, err)
	}
}

func TestSchema8_022_export_줄을_대응표로_들이고_같은_자리는_최신이_이기며_원장에_남는다(t *testing.T) {
	s := supStore(t)
	cur, _ := mustSave(t, s, aiLearns(KindRule, "로그는 7일 보관", "log-retention"))
	at := cur.UpdatedAt
	lines := []Memory{
		{ID: "m-a1", Kind: KindFact, Scope: ScopeGlobal, State: "confirmed", Title: "옛 확정", CreatedAt: at - 9, UpdatedAt: at - 9},
		{ID: "m-a2", Kind: KindLesson, Scope: ScopeGlobal, State: "candidate", Title: "옛 후보", CreatedAt: at - 8, UpdatedAt: at - 8},
		{ID: "m-a3", Kind: KindFact, Scope: ScopeGlobal, State: "stale", Title: "옛 대체됨", SupersededBy: "m-a1", CreatedAt: at - 7, UpdatedAt: at - 7},
		{ID: "m-a4", Kind: KindFact, Scope: ScopeGlobal, State: "stale", Title: "옛 만료", CreatedAt: at - 6, UpdatedAt: at - 6},
		{ID: "m-a5", Kind: KindFact, Scope: ScopeGlobal, State: "hidden", Title: "옛 거절", CreatedAt: at - 5, UpdatedAt: at - 5},
		// 같은 자리: 이미 있는 것보다 먼저 바뀐 것은 들인 쪽이 진다, 나중에 바뀐 것은 이미 있는 쪽을 대체한다.
		{ID: "m-a6", Kind: KindRule, Scope: ScopeGlobal, State: "confirmed", Title: "로그는 3일 보관", Topic: "log-retention", CreatedAt: at - 4, UpdatedAt: at - 4},
		{ID: "m-a7", Kind: KindDecision, Scope: ScopeGlobal, State: "confirmed", Title: "로그는 30일 보관", Topic: "log-retention", CreatedAt: at + 1, UpdatedAt: at + 1},
	}
	want := map[string]string{"m-a1": StateCurrent, "m-a2": StateCurrent, "m-a3": StateSuperseded, "m-a4": StateRemoved, "m-a5": StateRemoved,
		"m-a6": StateSuperseded, "m-a7": StateCurrent}
	var ledger0 int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&ledger0)
	for _, m := range lines {
		if got, err := s.Import(m, "0.22 export", false); err != nil || got != ImportDone {
			t.Fatalf("%s: %s %v", m.ID, got, err)
		}
	}
	for id, st := range want {
		if m := mustGet(t, s, id); m.State != st {
			t.Errorf("%s: %s, 기대 %s", id, m.State, st)
		}
	}
	if m := mustGet(t, s, "m-a6"); m.SupersededBy != cur.ID {
		t.Errorf("먼저 바뀐 들인 쪽의 후계 %q", m.SupersededBy)
	}
	if m := mustGet(t, s, cur.ID); m.State != StateSuperseded || m.SupersededBy != "m-a7" {
		t.Errorf("이미 있던 쪽 %+v", m)
	}
	rows, err := s.DB().Query(`SELECT proposal_id, proposal_kind, channel, before FROM ledger ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seats int
	for rows.Next() {
		var p sql.NullString
		var kind, channel, before string
		if err := rows.Scan(&p, &kind, &channel, &before); err != nil {
			t.Fatal(err)
		}
		if kind == ChangeImportSeat {
			seats++
			if p.Valid || channel != ChannelCLI {
				t.Errorf("들여오기 줄 %v %s", p, channel)
			}
		}
	}
	if seats != 2 {
		t.Fatalf("들여오기 조정 줄 %d", seats)
	}
	// 옛 이름으로 찾아도 새 상태로 거른다(stale → superseded·removed).
	got, err := s.Find(FindInput{States: []string{"stale"}})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, m := range got {
		ids[m.ID] = true
	}
	if !ids["m-a3"] || !ids["m-a4"] || ids["m-a1"] {
		t.Errorf("옛 이름 거르기 %v", ids)
	}
}

func TestSchema8_스키마7_사본을_backup_restore하면_다음_열기에_다시_이전한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	v7 := filepath.Join(dir, "v7", "memory.db")
	if err := os.MkdirAll(filepath.Dir(v7), 0o700); err != nil {
		t.Fatal(err)
	}
	f := v7DB(t, v7)
	path := filepath.Join(dir, "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(v7, filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if info, _ := s.Schema(); info.State != SchemaOK || info.DB != 8 {
		t.Fatalf("복구 뒤 스키마 %+v", info)
	}
	st := rawStates(t, path)
	if len(st) != f.memories || st[f.cand] != StateCurrent || st[f.hidden] != StateRemoved || st[f.older] != StateSuperseded {
		t.Fatalf("복구 뒤 상태 %v", st)
	}
	copies, _ := filepath.Glob(filepath.Join(dir, "backups", "before-schema-*"))
	if len(copies) == 0 {
		t.Fatal("복구한 스키마 7의 이전 전 백업이 없다")
	}
	if rep, ok := s.Schema8ReportOf(); !ok || len(rep.Adjusted) != 2 {
		t.Fatalf("이전 보고 %+v", rep)
	}
}

func TestSchema8_legacyState는_대응표_그대로다(t *testing.T) {
	for _, c := range []struct {
		old  string
		succ bool
		want string
	}{
		{"confirmed", false, StateCurrent}, {"candidate", false, StateCurrent}, {"stale", true, StateSuperseded},
		{"stale", false, StateRemoved}, {"hidden", false, StateRemoved}, {"hidden", true, StateRemoved},
		{StateCurrent, false, StateCurrent}, {StateSuperseded, true, StateSuperseded}, {StateRemoved, false, StateRemoved}, {"archived", false, "archived"},
	} {
		if got := legacyState(c.old, c.succ); got != c.want {
			t.Errorf("legacyState(%q, %v) = %q, 기대 %q", c.old, c.succ, got, c.want)
		}
	}
	if got := legacyStateFilter([]string{"candidate", "confirmed", "stale", "hidden"}); !slices.Equal(got, []string{StateCurrent, StateSuperseded, StateRemoved}) {
		t.Errorf("legacyStateFilter %v", got)
	}
	if KindGroup(KindRule) != KindGroup(KindDecision) || KindGroup(KindFact) == KindGroup(KindLesson) || KindGroup(KindJournal) != "" {
		t.Error("종류 무리")
	}
	if !errors.Is(ErrSeatTaken, ErrSeatTaken) {
		t.Error("ErrSeatTaken")
	}
}

func TestSchema8_markInferred는_태그_한도를_지키고_밀려난_태그를_별칭으로_옮긴다(t *testing.T) {
	ten := []string{"t0", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"}
	if tags, al, ok := markInferred([]string{"a"}, nil); !ok || !slices.Equal(tags, []string{"a", InferredTag}) || len(al) != 0 {
		t.Fatalf("자리 있음 %v %v %v", tags, al, ok)
	}
	tags, al, ok := markInferred(ten, []string{"x"})
	if !ok || len(tags) != maxTags || tags[len(tags)-1] != InferredTag || slices.Contains(tags, "t0") || !slices.Equal(al, []string{"x", "t0"}) {
		t.Fatalf("태그 가득 %v %v %v", tags, al, ok)
	}
	fullAliases := []string{"a0", "a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"}
	if tags, al, ok := markInferred(ten, fullAliases); ok || !slices.Equal(tags, ten) || !slices.Equal(al, fullAliases) {
		t.Fatalf("별칭도 가득이면 그대로 %v %v %v", tags, al, ok)
	}
	if _, _, ok := markInferred([]string{InferredTag}, nil); ok {
		t.Fatal("이미 단 표시를 다시 달았다")
	}
}

func TestSchema8_태그가_가득한_후보도_이전과_들여오기에서_태그_한도_안에_표시를_단다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	ten := `["t0","t1","t2","t3","t4","t5","t6","t7","t8","t9"]`
	if _, err := rawDB(t, path).Exec(`UPDATE memories SET tags=? WHERE id=?`, ten, f.cand); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := mustGet(t, s, f.cand)
	if len(m.Tags) != maxTags || !slices.Contains(m.Tags, InferredTag) || slices.Contains(m.Tags, "t0") || !slices.Contains(m.Aliases, "t0") {
		t.Fatalf("이전한 후보 %v %v", m.Tags, m.Aliases)
	}
	// 0.22 export의 후보 줄도 같은 대응표로 받는다.
	in := Memory{ID: "m-imp1", Kind: KindLesson, Scope: ScopeGlobal, State: "candidate", Title: "들인 후보", Tags: []string{"t0", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9"}, CreatedAt: 1, UpdatedAt: 1}
	if got, err := s.Import(in, "0.22 export", false); err != nil || got != ImportDone {
		t.Fatalf("들여오기 %s %v", got, err)
	}
	im := mustGet(t, s, "m-imp1")
	if im.State != StateCurrent || len(im.Tags) != maxTags || !slices.Contains(im.Tags, InferredTag) || !slices.Contains(im.Aliases, "t0") {
		t.Fatalf("들인 후보 %+v", im)
	}
	short := Memory{ID: "m-imp2", Kind: KindLesson, Scope: ScopeGlobal, State: "candidate", Title: "짧은 후보", CreatedAt: 1, UpdatedAt: 1}
	if _, err := s.Import(short, "0.22 export", false); err != nil {
		t.Fatal(err)
	}
	if im := mustGet(t, s, "m-imp2"); !slices.Equal(im.Tags, []string{InferredTag}) {
		t.Fatalf("짧은 후보 태그 %v", im.Tags)
	}
}

func TestSchema8_이전은_색인_늦은_표시를_남기지_않는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	v7DB(t, path)
	if _, err := rawDB(t, path).Exec(`DELETE FROM memory_index_late`); err != nil { // 고정 DB를 만든 쓰기가 남긴 표시
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := countRows(t, s, "memory_index_late"); n != 0 {
		t.Fatalf("늦은 표시 %d", n)
	}
	if n, err := s.StaleIndexCount(); err != nil || n != 0 {
		t.Fatalf("늦은 색인 %d %v", n, err)
	}
}

func TestSchema8_함께_열어도_이전_전_사본은_모두_스키마7이고_이름에_판이_있다(t *testing.T) {
	for round := range 3 {
		path := filepath.Join(t.TempDir(), "memory.db")
		v7DB(t, path)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if s, err := Open(path); err == nil {
					s.Close()
				}
			}()
		}
		close(start)
		wg.Wait()
		list, err := backup.List(filepath.Join(filepath.Dir(path), "backups"))
		if err != nil || len(list) == 0 {
			t.Fatalf("round %d: 사본 %v %v", round, list, err)
		}
		for _, c := range list {
			ci, err := ReadCopyInfo(c.Path)
			if err != nil || ci.SchemaVersion != 7 || !strings.HasPrefix(c.Name, "before-schema-v7-") || c.Kind != backup.KindSnapshot {
				t.Errorf("round %d: %s 판 %d %v", round, c.Name, ci.SchemaVersion, err)
			}
		}
	}
}

// 「AI 추론」 표시는 사람이 보는 출처 표시라 낱말 신호가 아니다: 비슷함 점수와 찾기 색인 글에 들어가지 않는다.
func TestSchema8_InferredTag는_비슷함_점수와_찾기_색인에_들어가지_않는다(t *testing.T) {
	plain := memoryTokens("배포 창은 화요일", "배포", []string{"운영"}, "화요일 오전에만 배포한다")
	marked := memoryTokens("배포 창은 화요일", "배포", []string{"운영", InferredTag}, "화요일 오전에만 배포한다")
	if !slices.Equal(plain.list, marked.list) {
		t.Fatalf("비슷함 낱말 %v vs %v", plain.list, marked.list)
	}
	other := memoryTokens("캐시는 5분", "캐시", []string{InferredTag}, "")
	alone := memoryTokens("캐시는 5분", "캐시", nil, "")
	if similarity(marked, other) != similarity(plain, alone) {
		t.Fatalf("표시 태그만 같은 두 기억의 비슷함 %v, 표시 없이 %v", similarity(marked, other), similarity(plain, alone))
	}
	a1, b1, c1 := indexFields("배포 창", "배포", `["운영"]`, `[]`, "본문")
	a2, b2, c2 := indexFields("배포 창", "배포", `["운영","`+InferredTag+`"]`, `[]`, "본문")
	if a1 != a2 || b1 != b2 || c1 != c2 {
		t.Fatalf("색인 글 %q vs %q", b1, b2)
	}
	s := supStore(t)
	in := aiLearns(KindLesson, "롤백은 이전 태그로", "rollback")
	in.Tags = []string{InferredTag}
	m, _ := mustSave(t, s, in)
	if got, err := s.Find(FindInput{Query: "추론"}); err != nil || slices.ContainsFunc(got, func(x Memory) bool { return x.ID == m.ID }) {
		t.Fatalf("표시 태그 낱말로 찾혔다 %v %v", got, err)
	}
	if got, err := s.Find(FindInput{Tags: []string{InferredTag}}); err != nil || !slices.ContainsFunc(got, func(x Memory) bool { return x.ID == m.ID }) {
		t.Fatalf("표시 태그로 거르지 못한다 %v %v", got, err)
	}
}
