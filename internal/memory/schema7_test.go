package memory

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 스키마 7 이행(계획 · 묻지 않고 알아서 하는 기억 관리 D1, T1): 6 → 7은 열·표 추가뿐이고 채우기가 없다. 옛 발언 기록은
// 세션과 전체 글 해시가 빈 채 남는다(V-1).

// v6Fixture is what v6DB leaves: its memories and the utterances it recorded, as the text said.
type v6Fixture struct {
	memories   int
	utterances int
	shingles   int
	said       []string
}

var schema7Tables = []string{"transcript_cursors", "confirm_waits", "learn_runs", "learn_applied"}

// v6DB makes path look like a memory DB schema 6 left: no schema 7 tables, no utterances.session or
// utterances.full_hash (nor the index on them), meta and user_version 6, with memories and recorded utterances.
func v6DB(t *testing.T, path string) v6Fixture {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return time.Now().Add(-time.Hour) }
	mustSave(t, s, SaveInput{Kind: KindFact, Title: "배포 창은 화요일이다", Body: "화요일 오전에만 배포한다", Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "배포 창은 화요일이다"}})
	mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로", ""))
	mustSave(t, s, aiLearns(KindFact, "드라이런 먼저 돌린다", ""))
	f := v6Fixture{said: []string{"로그 파일은 7일 지나면 지워도 돼", "배포는 금요일 오후에 하지 마", "응"}}
	for _, w := range f.said {
		if err := s.RecordUtterance("claude", "", w, s.Now()); err != nil {
			t.Fatal(err)
		}
	}
	f.memories, _ = s.Count()
	f.utterances, f.shingles = countRows(t, s, "utterances"), countRows(t, s, "utterance_shingles")
	db := s.DB()
	for _, q := range []string{
		`DROP INDEX IF EXISTS utterances_full`,
		`ALTER TABLE utterances DROP COLUMN session`,
		`ALTER TABLE utterances DROP COLUMN full_hash`,
		`DROP TABLE IF EXISTS transcript_cursors`, `DROP TABLE IF EXISTS confirm_waits`,
		`DROP TABLE IF EXISTS learn_runs`, `DROP TABLE IF EXISTS learn_applied`,
		`UPDATE meta SET value='6' WHERE key='schema.version'`,
		`PRAGMA user_version=6`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	return f
}

// utteranceRows is every utterance row as "host|session|full_hash|at" (missing columns as "-"), sorted.
func utteranceRows(t *testing.T, path string) []string {
	t.Helper()
	db := rawDB(t, path)
	cols := "host, '-', '-', at"
	if hasColumn(t, path, "utterances", "session") {
		cols = "host, session, full_hash, at"
	}
	rows, err := db.Query(`SELECT id, ` + cols + ` FROM utterances`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, host, session, full string
		var at int64
		if err := rows.Scan(&id, &host, &session, &full, &at); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{id, host, session, full, time.UnixMilli(at).String()}, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestOpen_스키마6_DB를_7로_올리면_기억과_발언이_같고_새_표와_세션_칸이_있다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v6DB(t, path)
	if f.memories != 3 || f.utterances != 3 || f.shingles == 0 {
		t.Fatalf("fixture %+v", f)
	}
	if hasColumn(t, path, "utterances", "session") || hasTable(t, path, "learn_runs") || userVersion(t, path) != 6 {
		t.Fatal("fixture is not a schema 6 DB")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, _ := s.Count(); n != f.memories {
		t.Fatalf("memories %d after the upgrade, %d before", n, f.memories)
	}
	if info, err := s.Schema(); err != nil || info != (SchemaInfo{Binary: 7, DB: 7, State: SchemaOK}) {
		t.Fatalf("schema %+v %v", info, err)
	}
	if v := s.Meta(metaSchemaVersion); v != "7" {
		t.Fatalf("meta schema.version %q", v)
	}
	if v := userVersion(t, path); v != 7 {
		t.Fatalf("user_version %d", v)
	}
	for _, name := range schema7Tables {
		if !hasTable(t, path, name) {
			t.Errorf("no table %s", name)
		}
	}
	if !hasColumn(t, path, "utterances", "session") || !hasColumn(t, path, "utterances", "full_hash") {
		t.Fatal("schema 7 columns of utterances missing")
	}
	// 옛 발언 기록은 세션도 전체 글 해시도 빈 채 남는다(채우지 않는다): 조각도 그대로다.
	if n := countRows(t, s, "utterances"); n != f.utterances {
		t.Fatalf("utterances %d, want %d", n, f.utterances)
	}
	if n := countRows(t, s, "utterance_shingles"); n != f.shingles {
		t.Fatalf("shingles %d, want %d", n, f.shingles)
	}
	var filled int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM utterances WHERE session<>'' OR full_hash<>''`).Scan(&filled); err != nil || filled != 0 {
		t.Fatalf("old utterances given a session or a hash: %d %v", filled, err)
	}
	// 옛 기록은 세션을 가리지 않는 대조에 그대로 쓰이고, 세션을 준 대조에는 그 세션의 기록이 아니다.
	if m, _, err := s.MatchQuote("", "", f.said[0]); err != nil || m != QuoteMatched {
		t.Fatalf("old utterance, any session: %s %v", m, err)
	}
	if m, _, err := s.MatchQuote("claude", "", f.said[1]); err != nil || m != QuoteMatched {
		t.Fatalf("old utterance, its host: %s %v", m, err)
	}
	if m, _, err := s.MatchQuote("", "s-1", f.said[0]); err != nil || m != QuoteUnchecked {
		t.Fatalf("old utterance, a session: %s %v", m, err)
	}
	// 같은 글을 이제 세션과 함께 기록하면 옛 줄(해시 빈 값)과 겹치지 않고 새 줄 하나가 생긴다.
	if err := s.RecordUtterance("claude", "s-1", f.said[2], s.Now()); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, "utterances"); n != f.utterances+1 {
		t.Fatalf("utterances %d after a new record", n)
	}
}

func TestOpen_스키마7로_올리기_전에_스키마6_사본을_남긴다(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "memory.db")
	f := v6DB(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	copies, _ := filepath.Glob(filepath.Join(home, "backups", "before-schema-*"))
	if len(copies) != 1 {
		t.Fatalf("before-schema copies %v", copies)
	}
	ci, err := ReadCopyInfo(copies[0])
	if err != nil || ci.SchemaVersion != 6 || ci.Memories != f.memories {
		t.Fatalf("copy %+v %v", ci, err)
	}
	// 사본은 이행 전 모습이다: 발언 기록은 세션 칸 없이 그대로 있다.
	if hasColumn(t, copies[0], "utterances", "session") || hasTable(t, copies[0], "learn_runs") {
		t.Fatal("the copy has schema 7 objects")
	}
	if got := utteranceRows(t, copies[0]); len(got) != f.utterances {
		t.Fatalf("utterances in the copy %v", got)
	}
	if v := s.Meta(metaSchemaVersion); v != "7" {
		t.Fatalf("meta schema.version %q", v)
	}
}

// 이행 트랜잭션이 끝에서 실패하면(모든 DDL과 열 추가 뒤, 버전을 쓰는 meta UPDATE) DB는 스키마 6 그대로이고, 다시 열면
// 이행을 다시 시도한다. 실패는 시험 DB의 meta 트리거로 넣는다.
func TestOpen_7로_올리다_실패하면_스키마6_그대로_남는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v6DB(t, path)
	rawExec(t, path, `CREATE TRIGGER fail7 BEFORE UPDATE ON meta WHEN NEW.key='schema.version' AND NEW.value='7'
		BEGIN SELECT RAISE(ABORT, 'schema 7 test failure'); END`)
	beforeMem := memStates(t, path)
	beforeUtt := utteranceRows(t, path)
	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("Open succeeded although the migration failed")
	}
	if v := userVersion(t, path); v != 6 {
		t.Fatalf("user_version %d after a failed migration", v)
	}
	var meta string
	if err := rawDB(t, path).QueryRow(`SELECT value FROM meta WHERE key='schema.version'`).Scan(&meta); err != nil || meta != "6" {
		t.Fatalf("meta schema.version %q %v", meta, err)
	}
	for _, name := range schema7Tables {
		if hasTable(t, path, name) {
			t.Errorf("table %s left by a failed migration", name)
		}
	}
	if hasColumn(t, path, "utterances", "session") || hasColumn(t, path, "utterances", "full_hash") {
		t.Fatal("columns left by a failed migration")
	}
	var idx int
	if err := rawDB(t, path).QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='utterances_full'`).Scan(&idx); err != nil || idx != 0 {
		t.Fatalf("index left by a failed migration: %d %v", idx, err)
	}
	if after := memStates(t, path); len(after) != len(beforeMem) {
		t.Fatalf("memories %d → %d", len(beforeMem), len(after))
	} else {
		for id, b := range beforeMem {
			if after[id] != b {
				t.Errorf("%s changed by a failed migration: %+v → %+v", id, b, after[id])
			}
		}
	}
	if after := utteranceRows(t, path); !slices.Equal(after, beforeUtt) {
		t.Fatalf("utterances changed by a failed migration:\n%v\n%v", beforeUtt, after)
	}
	if r, info, err := OpenRead(path); err != nil || info != (SchemaInfo{Binary: 7, DB: 6, State: SchemaOlder}) {
		t.Fatalf("read open %+v %v", info, err)
	} else {
		r.Close()
	}

	rawExec(t, path, `DROP TRIGGER fail7`)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	defer s.Close()
	if info, err := s.Schema(); err != nil || info != (SchemaInfo{Binary: 7, DB: 7, State: SchemaOK}) {
		t.Fatalf("schema after retry %+v %v", info, err)
	}
	if n, _ := s.Count(); n != f.memories {
		t.Fatalf("memories %d after retry", n)
	}
}

// 두 프로세스가 같은 스키마 6 DB를 함께 열어도 이행은 한 번이고, 6 → 7에는 채우기가 없다: 스키마 6 채우기(다시 색인과
// 재검토일)는 다시 돌지 않고, 옛 발언 줄은 바뀌지 않는다. 둘이 이행이 필요하다고 본 뒤 쓰기 잠금을 기다리게 하고(다른
// 연결이 쥔 잠금), 다시 색인한 횟수는 시험 DB의 트리거가 memory_index UPDATE마다 남기는 줄로 센다.
func TestOpen_스키마6_DB를_두_번_열어도_채우기는_다시_돌지_않는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v6DB(t, path)
	rawExec(t, path, `CREATE TABLE probe7 (memory_id TEXT NOT NULL);
		CREATE TRIGGER probe7_index AFTER UPDATE ON memory_index BEGIN INSERT INTO probe7 VALUES(NEW.memory_id); END;
		UPDATE memories SET review_at=0`)
	beforeUtt := utteranceRows(t, path)

	lock := rawDB(t, path)
	conn, err := lock.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(path)
			if err == nil {
				s.Close()
			}
			errs[i] = err
		}()
	}
	time.Sleep(500 * time.Millisecond) // 둘 다 버전을 읽고 사본을 만든 뒤 쓰기 잠금을 기다리게 한다
	if _, err := conn.ExecContext(context.Background(), `COMMIT`); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string) {
		t.Helper()
		db := rawDB(t, path)
		var probes, reviewed int
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM probe7), (SELECT COUNT(*) FROM memories WHERE review_at<>0)`).Scan(&probes, &reviewed); err != nil {
			t.Fatal(err)
		}
		if probes != 0 || reviewed != 0 {
			t.Fatalf("%s: the schema 6 fill ran again: reindexed %d, review dates %d", when, probes, reviewed)
		}
		after := utteranceRows(t, path)
		if len(after) != len(beforeUtt) {
			t.Fatalf("%s: utterances %v", when, after)
		}
		for i := range after { // 줄마다 id·호스트·시각이 같고, 세션과 해시는 빈 값이다
			parts := strings.Split(after[i], "|")
			old := strings.Split(beforeUtt[i], "|")
			if parts[0] != old[0] || parts[1] != old[1] || parts[4] != old[4] || parts[2] != "" || parts[3] != "" {
				t.Errorf("%s: utterance %q, was %q", when, after[i], beforeUtt[i])
			}
		}
		if v := userVersion(t, path); v != 7 {
			t.Fatalf("%s: user_version %d", when, v)
		}
	}
	check("after two opens")
	copies, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "before-schema-*"))

	// 스키마 7 DB를 다시 열면 이행이 없다: 사본도 새로 생기지 않는다.
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Count(); n != f.memories {
		t.Fatalf("memories %d", n)
	}
	s.Close()
	check("after reopening")
	if again, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "before-schema-*")); len(again) != len(copies) {
		t.Fatalf("a schema 7 DB copied again: %d → %d", len(copies), len(again))
	}
}

// tableColumns is the columns of table in order as "name type notnull default", and its primary key columns.
func tableColumns(t *testing.T, db *sql.DB, table string) (cols []string, pk []string) {
	t.Helper()
	rows, err := db.Query(`SELECT name, type, "notnull", ifnull(dflt_value, ''), pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type key struct {
		n    int
		name string
	}
	var keys []key
	for rows.Next() {
		var name, typ, dflt string
		var notnull, p int
		if err := rows.Scan(&name, &typ, &notnull, &dflt, &p); err != nil {
			t.Fatal(err)
		}
		c := name + " " + typ
		if notnull == 1 {
			c += " NOT NULL"
		}
		if dflt != "" {
			c += " DEFAULT " + dflt
		}
		cols = append(cols, c)
		if p > 0 {
			keys = append(keys, key{p, name})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(keys, func(a, b key) int { return a.n - b.n })
	for _, k := range keys {
		pk = append(pk, k.name)
	}
	return cols, pk
}

// D1이 정한 스키마 7의 모양(과 사용자가 더한 대화 기록 이어짐 두 칸)을 굳힌다: 새 DB와 6에서 올린 DB가 같아야 한다.
// 칸을 바꾸려면 이 시험과 계획 D1을 함께 고친다.
func TestSchema7_표와_칸의_모양이_D1과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	want := map[string]struct{ cols, pk []string }{
		"utterances": {[]string{"id TEXT", "host TEXT NOT NULL DEFAULT ''", "at INTEGER NOT NULL",
			"session TEXT NOT NULL DEFAULT ''", "full_hash TEXT NOT NULL DEFAULT ''"}, []string{"id"}},
		"transcript_cursors": {[]string{"host TEXT NOT NULL", "session TEXT NOT NULL", "path TEXT NOT NULL DEFAULT ''",
			"anchor TEXT NOT NULL DEFAULT ''", "offset INTEGER NOT NULL DEFAULT 0", "updated_at INTEGER NOT NULL",
			"parent_session TEXT NOT NULL DEFAULT ''", "parent_via TEXT NOT NULL DEFAULT ''"}, []string{"host", "session"}},
		"confirm_waits": {[]string{"session TEXT NOT NULL", "old_id TEXT NOT NULL", "new_hash TEXT NOT NULL",
			"asked_at INTEGER NOT NULL", "expires_at INTEGER NOT NULL"}, []string{"session", "old_id"}},
		"learn_runs": {[]string{"id TEXT", "ticket_hash TEXT NOT NULL", "state TEXT NOT NULL", "created_at INTEGER NOT NULL",
			"material_at INTEGER NOT NULL DEFAULT 0", "done_at INTEGER NOT NULL DEFAULT 0", "counts TEXT NOT NULL DEFAULT '{}'",
			"shown_at INTEGER NOT NULL DEFAULT 0",
			// 배우는 정리의 잠금 표와 항목 상한 칸: addColumns가 뒤에 붙인다.
			"host TEXT NOT NULL DEFAULT ''", "since_at INTEGER NOT NULL DEFAULT 0", "expires_at INTEGER NOT NULL DEFAULT 0",
			"items INTEGER NOT NULL DEFAULT 0", "cutoff_at INTEGER NOT NULL DEFAULT 0"}, []string{"id"}},
		"learn_applied": {[]string{"item_key TEXT NOT NULL", "run_id TEXT NOT NULL", "applied_at INTEGER NOT NULL DEFAULT 0"}, []string{"item_key"}},
	}
	fresh := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(fresh)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	upgraded := filepath.Join(t.TempDir(), "memory.db")
	v6DB(t, upgraded)
	if s, err := Open(upgraded); err != nil {
		t.Fatal(err)
	} else {
		s.Close()
	}
	for name, path := range map[string]string{"새 DB": fresh, "6에서 올린 DB": upgraded} {
		db := rawDB(t, path)
		for table, w := range want {
			cols, pk := tableColumns(t, db, table)
			if !slices.Equal(cols, w.cols) || !slices.Equal(pk, w.pk) {
				t.Errorf("%s %s:\n got %v pk %v\nwant %v pk %v", name, table, cols, pk, w.cols, w.pk)
			}
		}
		// (host, session, full_hash) 부분 유일 색인: 옛 줄(빈 해시)은 몇이든 겹쳐도 된다.
		var sqlText string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name='utterances_full'`).Scan(&sqlText); err != nil {
			t.Fatalf("%s: no utterances_full index: %v", name, err)
		}
		norm := strings.Join(strings.Fields(sqlText), " ")
		if !strings.Contains(norm, "UNIQUE INDEX") || !strings.Contains(norm, "utterances(host, session, full_hash)") || !strings.Contains(norm, "WHERE full_hash <> ''") {
			t.Errorf("%s: utterances_full %q", name, norm)
		}
		if _, err := db.Exec(`INSERT INTO utterances(id, host, at) VALUES('u-old-1','claude',1),('u-old-2','claude',1)`); err != nil {
			t.Errorf("%s: old rows with an empty hash: %v", name, err)
		}
		if _, err := db.Exec(`INSERT INTO utterances(id, host, session, full_hash, at) VALUES('u-a','claude','s','h',1),('u-b','claude','s','h',2)`); err == nil {
			t.Errorf("%s: two rows of one (host, session, full_hash)", name)
		}
		assertLearnIndexes(t, name, db)
	}
}

// assertLearnIndexes checks the learning cleanup lock indexes: one live run at most, one row per ticket hash,
// any number of finished ones.
func assertLearnIndexes(t *testing.T, name string, db *sql.DB) {
	t.Helper()
	for _, idx := range []string{"learn_runs_live", "learn_runs_ticket"} {
		var sqlText string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&sqlText); err != nil || !strings.Contains(sqlText, "UNIQUE") {
			t.Errorf("%s: index %s %q %v", name, idx, sqlText, err)
		}
	}
	ins := `INSERT INTO learn_runs(id, ticket_hash, state, created_at, expires_at) VALUES(?,?,?,1,9)`
	for _, row := range [][]string{{"lr-d1", "h-d1", "done"}, {"lr-d2", "h-d2", "done"}, {"lr-l1", "h-l1", "open"}} {
		if _, err := db.Exec(ins, row[0], row[1], row[2]); err != nil {
			t.Errorf("%s: %v: %v", name, row, err)
		}
	}
	if _, err := db.Exec(ins, "lr-l2", "h-l2", "material"); err == nil {
		t.Errorf("%s: two live runs", name)
	}
	if _, err := db.Exec(ins, "lr-d3", "h-d1", "done"); err == nil {
		t.Errorf("%s: two runs of one ticket hash", name)
	}
}

// 배우는 정리 칸을 붙이기 전 모양의 7 DB(T1이 만든 표, 새 칸·색인 없음)도 열리고, 있던 줄은 남는다. 기한 칸이 없던 때의 살아 있는
// 줄은 아무도 쥐지 않은 표라 만료로 옮겨진다: 그런 줄이 둘이어도 살아 있는 하나 색인이 만들어진다.
func TestOpen_보강_전_스키마7_DB도_열리고_있던_줄이_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	db := s.DB()
	for _, q := range []string{
		`DROP INDEX learn_runs_live`, `DROP INDEX learn_runs_ticket`,
		`ALTER TABLE learn_runs DROP COLUMN host`, `ALTER TABLE learn_runs DROP COLUMN since_at`,
		`ALTER TABLE learn_runs DROP COLUMN expires_at`, `ALTER TABLE learn_runs DROP COLUMN items`, `ALTER TABLE learn_runs DROP COLUMN cutoff_at`,
		`ALTER TABLE learn_applied DROP COLUMN applied_at`,
		`INSERT INTO learn_runs(id, ticket_hash, state, created_at, done_at, counts) VALUES('lr-a','h-a','done',1,5,'{"stale":2}')`,
		`INSERT INTO learn_runs(id, ticket_hash, state, created_at) VALUES('lr-b','h-b','open',2),('lr-c','h-c','material',3)`,
		`INSERT INTO learn_applied(item_key, run_id) VALUES('judgment:k','lr-a')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	if hasColumn(t, path, "learn_runs", "expires_at") {
		t.Fatal("fixture still has the new columns")
	}
	s, err = Open(path)
	if err != nil {
		t.Fatalf("open a schema 7 DB without the learning cleanup columns: %v", err)
	}
	defer s.Close()
	if n, _ := s.Count(); n != 1 {
		t.Fatalf("memories %d", n)
	}
	rows, err := s.DB().Query(`SELECT id, state, done_at, counts, expires_at FROM learn_runs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id, state, counts string
		var done, exp int64
		rows.Scan(&id, &state, &done, &counts, &exp)
		got = append(got, fmt.Sprintf("%s|%s|%d|%s|%d", id, state, done, counts, exp))
	}
	rows.Close()
	want := []string{`lr-a|done|5|{"stale":2}|0`, `lr-b|expired|0|{}|0`, `lr-c|expired|0|{}|0`}
	if !slices.Equal(got, want) {
		t.Fatalf("runs\n got %v\nwant %v", got, want)
	}
	var applied int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM learn_applied WHERE item_key='judgment:k' AND applied_at=0`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("learn_applied %d %v", applied, err)
	}
	assertLearnIndexes(t, "보강 전 7 DB", s.DB())
	// assertLearnIndexes가 넣은 살아 있는 줄(lr-l1)은 기한이 오래전이라 상태를 읽을 때 만료되고, 재료를 받지 않았으니 미실행 하나다.
	if st, err := s.LearnStatus(); err != nil || st.LastDoneAt != 5 || st.Live != nil || st.Misses != 1 {
		t.Fatalf("status %+v %v", st, err)
	}
}
