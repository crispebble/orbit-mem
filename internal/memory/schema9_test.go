package memory

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// downgradeTo8 makes the schema 9 DB db look as schema 8 left it: no change numbers, and one seat for every folder of
// product:?.
func downgradeTo8(t *testing.T, db *sql.DB) {
	t.Helper()
	var qs []string
	for _, src := range changeSources {
		for _, op := range []string{"insert", "update", "delete"} {
			qs = append(qs, fmt.Sprintf(`DROP TRIGGER IF EXISTS changed_%s_%s`, src.table, op))
		}
	}
	qs = append(qs, `DROP TABLE IF EXISTS changed`, `DROP TABLE IF EXISTS space_clock`,
		`UPDATE memories SET topic_seat=substr(topic_seat, 1, length(topic_seat)-length(project)-1) WHERE scope='product:?' AND topic_seat<>'' AND project<>''`,
		`UPDATE meta SET value='8' WHERE key='schema.version'`, `PRAGMA user_version=8`)
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func clockOf(t *testing.T, s *Store) Clock {
	t.Helper()
	c, err := s.Clock()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// changedAfter runs f and gives the memories and the ledger lines that changed in it.
func changedAfter(t *testing.T, s *Store, f func()) (memories, ledger []string) {
	t.Helper()
	before := clockOf(t, s)
	f()
	list, err := s.ChangedSince(before.Seq, 1000)
	if err != nil {
		t.Fatal(err)
	}
	last := before.Seq
	for _, c := range list {
		if c.Seq <= last {
			t.Fatalf("순번이 순서대로가 아니다: %+v", list)
		}
		last = c.Seq
		if c.Kind == ChangedMemory {
			memories = append(memories, c.ID)
		} else {
			ledger = append(ledger, c.ID)
		}
	}
	if now := clockOf(t, s); now.Seq < last || now.Epoch != before.Epoch {
		t.Fatalf("시계 %+v → %+v, 마지막 순번 %d", before, now, last)
	}
	return memories, ledger
}

func folderNote(title, topic, folder string) SaveInput {
	return SaveInput{Kind: KindFact, Title: title, Body: title + "이다", Topic: topic, Scope: place.ScopeUnknown, Project: folder,
		Source: Source{Kind: SourceQuote, Excerpt: title}}
}

// 바꾸는 일마다 바뀐 기억과 원장 줄이 빠짐없이 나온다.
func TestChanged_바꾸는_일마다_바뀐_것이_모두_나온다(t *testing.T) {
	s, _ := newTestStore(t)
	a := quoteSave(t, s, "포트는 8080", "포트")
	b := quoteSave(t, s, "서버는 하나", "서버")
	var third Memory
	who := Who{Actor: ActorUser}
	line := func() string { return lastLedger(t, s) }
	for _, c := range []struct {
		name string
		do   func()
		want func() []string // 꼭 나와야 하는 기억
	}{
		{"저장과 대체", func() { third = quoteSave(t, s, "포트는 9090", "포트") }, func() []string { return []string{a.ID, third.ID} }},
		{"고침", func() { editBody(t, s, b.ID, "서버는 둘", who) }, func() []string { return []string{b.ID} }},
		{"되돌리기", func() { mustRevert(t, s, line(), who) }, func() []string { return []string{b.ID} }},
		{"고정", func() {
			if _, err := s.Pin(b.ID, who); err != nil {
				t.Fatal(err)
			}
		}, func() []string { return []string{b.ID} }},
		{"출처", func() {
			if err := s.AddSource(b.ID, Source{Kind: SourceQuote, Excerpt: "서버는 하나라니까"}); err != nil {
				t.Fatal(err)
			}
		}, func() []string { return []string{b.ID} }},
	} {
		mems, ledger := changedAfter(t, s, c.do)
		for _, id := range c.want() {
			if !slices.Contains(mems, id) {
				t.Errorf("%s: %s가 없다 %v", c.name, id, mems)
			}
		}
		if c.name != "출처" && !slices.Contains(ledger, line()) {
			t.Errorf("%s: 원장 줄이 없다 %v", c.name, ledger)
		}
	}
	// 영구 삭제: 기억은 없고 changed의 줄만 남는다.
	mems, _ := changedAfter(t, s, func() { forgetHuman(t, s, a.ID) })
	if _, err := s.Get(a.ID); err == nil || !slices.Contains(mems, a.ID) {
		t.Errorf("영구 삭제: %v %v", mems, err)
	}
	if mems, ledger := changedAfter(t, s, func() { _, _ = s.Get(b.ID); _, _ = s.TopicHeads() }); len(mems)+len(ledger) != 0 {
		t.Errorf("읽기만 했는데 %v %v", mems, ledger)
	}
}

// 연결과 어긋남 표시는 양쪽 기억의 변경이고, 지워도 변경이다.
func TestChanged_트리거를_건_표는_넣고_고치고_지울_때_모두_순번을_준다(t *testing.T) {
	s, _ := newTestStore(t)
	exec := func(q string) func() {
		return func() {
			t.Helper()
			if _, err := s.DB().Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	for _, c := range []struct{ insert, update, remove string }{
		{`INSERT INTO memory_links(id,a,b,kind,origin,created_at) VALUES('k-1','m-a','m-b','related','user',1)`, `UPDATE memory_links SET removed_at=2 WHERE id='k-1'`, `DELETE FROM memory_links WHERE id='k-1'`},
		{`INSERT INTO audit_flags(id,kind,memory_id,other_id,at) VALUES('f-1','conflict','m-a','m-b',1)`, `UPDATE audit_flags SET resolved_at=2 WHERE id='f-1'`, `DELETE FROM audit_flags WHERE id='f-1'`},
	} {
		for _, q := range []string{c.insert, c.update, c.remove} {
			mems, _ := changedAfter(t, s, exec(q))
			if slices.Sort(mems); !slices.Equal(mems, []string{"m-a", "m-b"}) {
				t.Errorf("%s: %v", q, mems)
			}
		}
	}
}

// 기억 id를 담는 표가 새로 생기면 순번을 줄지 정해야 한다. 정하지 않으면 다른 컴퓨터가 그 변경을 말없이 놓친다.
func TestChangedGuard_기억_id를_담는_표는_트리거가_있거나_까닭이_있다(t *testing.T) {
	s, _ := newTestStore(t)
	// 기억의 내용이 아닌 표: 이 컴퓨터의 색인, 세션·훅의 상태, 저장 요청의 멱등 기록, 제안함과 정리의 진행 상태.
	untracked := []string{"memory_index", "memory_index_late", "session_marks", "session_bundles", "save_requests", "judgments", "proposals",
		"sightings", "sighting_sessions"}
	rows, err := s.DB().Query(`SELECT DISTINCT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type='table' AND p.name IN ('memory_id','other_id','memory_ids','old_id','new_id') ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		seen++
		if !slices.Contains(untracked, table) && !slices.ContainsFunc(changeSources, func(c changeSource) bool { return c.table == table }) {
			t.Errorf("%s: changeSources에 넣거나 여기에 까닭을 적는다", table)
		}
	}
	if seen < 8 {
		t.Fatalf("표를 %d개만 찾았다", seen)
	}
}

func TestChanged_되돌아간_트랜잭션은_순번을_올리지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	m := quoteSave(t, s, "포트는 8080", "포트")
	mems, ledger := changedAfter(t, s, func() {
		tx, err := s.DB().Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`UPDATE memories SET title='x' WHERE id=?`, m.ID); err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback()
	})
	if len(mems)+len(ledger) != 0 {
		t.Fatalf("%v %v", mems, ledger)
	}
}

// 사본으로 되살리면 순번이 뒤로 가므로 epoch가 바뀐다. 사본 파일은 그대로다.
func TestRestore_되살리면_epoch가_새것이다(t *testing.T) {
	s, _ := newTestStore(t)
	quoteSave(t, s, "포트는 8080", "포트")
	dir := t.TempDir()
	copied, err := s.Snapshot(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	quoteSave(t, s, "포트는 9090", "포트")
	before := clockOf(t, s)
	if _, err := s.Restore(copied, dir); err != nil {
		t.Fatal(err)
	}
	after := clockOf(t, s)
	if after.Epoch == before.Epoch || after.Epoch == "" || after.Seq >= before.Seq {
		t.Fatalf("%+v → %+v", before, after)
	}
	c, err := OpenCopy(context.Background(), copied, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	kept, _, err := OpenReadOnly(copied)
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	if got := clockOf(t, kept); got.Epoch != before.Epoch {
		t.Fatalf("사본을 고쳤다: %+v", got)
	}
}

// 스키마 8 DB를 올리면 있던 기억과 원장 줄이 만든 순서로 순번을 얻고, 기억은 판도 시각도 그대로다.
func TestMigrate9_있던_것에_순번을_주고_기억은_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	s.Now = func() time.Time { at = at.Add(time.Minute); return at }
	first := quoteSave(t, s, "포트는 8080", "포트")
	quoteSave(t, s, "포트는 9090", "포트")
	noted, _ := mustSave(t, s, folderNote("빌드는 make", "빌드", "/w/a"))
	dump := func(s *Store) string {
		var out string
		if err := s.DB().QueryRow(`SELECT group_concat(id||version||updated_at||state||title, char(10)) FROM (SELECT * FROM memories ORDER BY id)`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := dump(s)
	downgradeTo8(t, s.DB())
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := dump(s); got != want {
		t.Fatalf("기억이 바뀌었다:\n%s\n%s", want, got)
	}
	list, err := s.ChangedSince(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	mems, _ := s.Count()
	if lines := countRows(t, s, "ledger"); len(list) != mems+lines || list[0].ID != first.ID || clockOf(t, s).Seq != int64(len(list)) {
		t.Fatalf("기억 %d, 원장 %d, 순번 %d %+v", mems, lines, len(list), list)
	}
	var seat string
	if err := s.DB().QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, noted.ID).Scan(&seat); err != nil || !strings.HasSuffix(seat, "|/w/a") {
		t.Fatalf("자리 %q %v", seat, err)
	}
	// 올린 뒤에도 같은 폴더의 같은 주제는 대체하고, 다시 열어도 순번은 그대로다.
	next, _ := mustSave(t, s, folderNote("빌드는 just", "빌드", "/w/a"))
	if got := mustGet(t, s, noted.ID); got.SupersededBy != next.ID {
		t.Fatalf("대체되지 않았다: %+v", got)
	}
	clock := clockOf(t, s)
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	if got := clockOf(t, s); got != clock {
		t.Fatalf("다시 열었더니 %+v → %+v", clock, got)
	}
}

// 이전이 중간에 실패하면 DB는 판 8 그대로고, 까닭이 사라지면 다음 열기가 올린다.
func TestMigrate9_실패하면_판_8_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	quoteSave(t, s, "포트는 8080", "포트")
	downgradeTo8(t, s.DB())
	s.Close()
	rawExec(t, path, `CREATE TRIGGER fail9 BEFORE UPDATE ON meta WHEN NEW.key='schema.version' AND NEW.value='9' BEGIN SELECT RAISE(ABORT,'fail9'); END`)
	if _, err := Open(path); err == nil {
		t.Fatal("실패하지 않았다")
	}
	db := rawDB(t, path)
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'changed%' OR name='space_clock'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("반쯤 올랐다: %d %v", n, err)
	}
	if v, err := dbVersion(db); err != nil || v != 8 {
		t.Fatalf("판 %d %v", v, err)
	}
	rawExec(t, path, `DROP TRIGGER fail9`)
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if clockOf(t, s).Seq == 0 {
		t.Fatal("순번이 없다")
	}
}

// product:?는 「이 폴더에서만」이다: 다른 폴더의 같은 주제나 같은 제목은 서로 대체하지도 합치지도 않는다.
func TestSeat_이_폴더에서만인_기억은_폴더마다_자리가_따로다(t *testing.T) {
	s, _ := newTestStore(t)
	a, _ := mustSave(t, s, folderNote("빌드는 make", "빌드", "/w/a"))
	b, _ := mustSave(t, s, folderNote("빌드는 cargo", "빌드", "/w/b"))
	same, _ := mustSave(t, s, folderNote("빌드는 make", "빌드", "/w/b"))
	if got := mustGet(t, s, a.ID); got.State != StateCurrent || same.ID == a.ID {
		t.Fatalf("다른 폴더의 저장이 /w/a의 기억을 바꿨다: %+v", got)
	}
	if got := mustGet(t, s, b.ID); got.SupersededBy != same.ID {
		t.Fatalf("같은 폴더의 같은 주제는 대체한다: %+v", got)
	}
	heads, err := s.TopicHeads()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, same.ID} {
		if by := heads.Superseding(mustGet(t, s, id)); by != "" {
			t.Errorf("%s가 %s에 가려진다", id, by)
		}
	}
	check, err := s.SaveCheck(folderNote("빌드는 make", "빌드", "/w/c"), CheckMins{})
	if err != nil || check.Verdict == CheckSameTitle || len(check.Existing) > 0 {
		t.Fatalf("다른 폴더의 기억을 겹침으로 봤다: %+v %v", check, err)
	}
}
