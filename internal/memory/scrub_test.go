package memory

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func eventData(t *testing.T, db *sql.DB, id int64) map[string]any {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT data FROM events WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestScrub_새_교정_사건의_data에는_인용도_해시도_없다(t *testing.T) {
	s, _ := newTestStore(t)
	if err := s.RecordCorrection(CorrectionInput{Quote: "존댓말 쓰라고", Session: "s1", TargetKind: TargetKindSkill, Target: "orbit-code:tdd"}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM events WHERE kind=?`, EventCorrection).Scan(&id); err != nil {
		t.Fatal(err)
	}
	d := eventData(t, s.db, id)
	for _, k := range []string{"quote", "quoteHash", "hash", "quoteSha"} {
		if _, ok := d[k]; ok {
			t.Fatalf("data에 %q가 있습니다: %v", k, d)
		}
	}
	if d["target"] != "orbit-code:tdd" || d["targetKind"] != TargetKindSkill {
		t.Fatalf("대상이 빠졌습니다: %v", d)
	}
}

func TestScrub_쓰기로_열면_옛_교정_사건의_quote만_지우고_두_번째_열기는_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ins := func(kind, data string) int64 {
		t.Helper()
		r, err := w.db.Exec(`INSERT INTO events(at,day,kind,host,session,scope,data) VALUES(1,'2026-12-01',?,'h','s','',?)`, kind, data)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := r.LastInsertId()
		return id
	}
	old := ins(EventCorrection, `{"quote":"사용자 말","note":"메모","targetKind":"skill","target":"orbit-code:tdd","memoryId":""}`)
	other := ins("usage", `{"quote":"다른 종류는 그대로","memoryId":"m-1"}`)
	clean := ins(EventCorrection, `{"note":"이미 깨끗","target":"x","targetKind":"role"}`)
	w.Close()

	// 읽기 전용 열기는 DB를 바꾸지 않는다.
	r, _, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := eventData(t, r.db, old)["quote"]; !ok {
		t.Fatal("읽기 전용 열기가 quote를 지웠습니다")
	}
	r.Close()

	w, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if d := eventData(t, w.db, old); d["quote"] != nil || d["note"] != "메모" || d["target"] != "orbit-code:tdd" {
		t.Fatalf("옛 교정 사건: %v", d)
	}
	if d := eventData(t, w.db, other); d["quote"] != "다른 종류는 그대로" {
		t.Fatalf("다른 종류 사건이 바뀌었습니다: %v", d)
	}
	if d := eventData(t, w.db, clean); d["note"] != "이미 깨끗" {
		t.Fatalf("깨끗한 사건이 바뀌었습니다: %v", d)
	}
	var n int
	w.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n)
	if n != 3 {
		t.Fatalf("사건 수 = %d", n)
	}
	var v string
	w.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaSchemaVersion).Scan(&v)
	if v != "7" {
		t.Fatalf("스키마 판 = %s", v)
	}
	// 옛 판 서버가 다시 쓰면 다음 열기에 지워진다. 한 번 더 열어도 바뀐 줄이 없다.
	if _, err := w.db.Exec(`UPDATE events SET data=? WHERE id=?`, `{"quote":"다시 씀","target":"t"}`, old); err != nil {
		t.Fatal(err)
	}
	w.Close()
	w, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if eventData(t, w.db, old)["quote"] != nil {
		t.Fatal("다시 쓴 quote가 다음 열기에 지워지지 않았습니다")
	}
	tx, _ := w.db.Begin()
	defer tx.Rollback()
	var before, after int
	tx.QueryRow(`SELECT total_changes()`).Scan(&before)
	if err := scrubCorrectionQuotesTx(tx); err != nil {
		t.Fatal(err)
	}
	tx.QueryRow(`SELECT total_changes()`).Scan(&after)
	if after != before {
		t.Fatalf("멱등이 아닙니다: 바뀐 줄 %d", after-before)
	}
}

func TestScrub_반복_교정_집계는_인용이_있든_없든_같다(t *testing.T) {
	count := func(withQuote bool) []RepeatedCorrection {
		s, _ := newTestStore(t)
		s.Policy.CorrectionSessions = 2
		for _, sess := range []string{"s1", "s1", "s2"} {
			d := map[string]any{"targetKind": "skill", "target": "orbit-code:tdd", "memoryId": ""}
			if withQuote {
				d["quote"] = "사용자 말"
			}
			if err := s.RecordEvent(Event{Kind: EventCorrection, Session: sess}, d); err != nil {
				t.Fatal(err)
			}
		}
		out, err := s.RepeatedCorrections(true)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	a, b := count(true), count(false)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("a=%+v b=%+v", a, b)
	}
	x, y := a[0], b[0]
	x.First, x.Last, y.First, y.Last = 0, 0, 0, 0
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	if string(xb) != string(yb) || x.Sessions != 2 || x.Corrections != 3 || !x.Over || x.Threshold != 2 {
		t.Fatalf("집계가 다릅니다: %+v %+v", x, y)
	}
}

func TestScrub_data가_깨진_교정_사건이_있어도_쓰기_열기는_성공하고_그_줄은_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`INSERT INTO events(at,day,kind,host,session,scope,data) VALUES(1,'2026-12-01',?,'h','s','','{bad')`, EventCorrection); err != nil {
		t.Fatal(err)
	}
	r, err := w.db.Exec(`INSERT INTO events(at,day,kind,host,session,scope,data) VALUES(1,'2026-12-01',?,'h','s','',?)`, EventCorrection, `{"quote":"사용자 말","target":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	good, _ := r.LastInsertId()
	w.Close()

	w, err = Open(path)
	if err != nil {
		t.Fatalf("깨진 줄 때문에 쓰기 열기가 실패했습니다: %v", err)
	}
	defer w.Close()
	var bad string
	if err := w.db.QueryRow(`SELECT data FROM events WHERE kind=? AND data='{bad'`, EventCorrection).Scan(&bad); err != nil {
		t.Fatalf("깨진 줄이 바뀌거나 사라졌습니다: %v", err)
	}
	if d := eventData(t, w.db, good); d["quote"] != nil {
		t.Fatalf("멀쩡한 줄의 quote가 남았습니다: %v", d)
	}
}

func TestScrub_OpenRead는_quote를_지우지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.db.Exec(`INSERT INTO events(at,day,kind,host,session,scope,data) VALUES(1,'2026-12-01',?,'h','s','',?)`, EventCorrection, `{"quote":"사용자 말"}`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	w.Close()

	ro, _, err := OpenRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, ok := eventData(t, ro.db, id)["quote"]; !ok {
		t.Fatal("OpenRead가 quote를 지웠습니다")
	}
}
