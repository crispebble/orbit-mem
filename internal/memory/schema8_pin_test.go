package memory

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 겹친 현재값을 정리하는 두 길(스키마 8 이전, 들여오기)도 대화 저장의 대체처럼 진 쪽의 상시 핵심 자리를 이긴 쪽에 잇는다
// (명세 · orbit-mem 2판 11절, AC-40).

// pinSeed builds a schema 7 DB for a pin test: memories saved a minute apart (the later one is the newer), pins, open
// conflict marks and topics written after the downgrade, as 0.22 could leave them.
type pinSeed struct {
	t     *testing.T
	s     *Store
	path  string
	marks [][2]string
	topic map[string]string
	// versions are the versions of the memories when close left the DB at schema 7.
	versions map[string]int
}

func newPinSeed(t *testing.T) *pinSeed {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	p := &pinSeed{t: t, path: filepath.Join(t.TempDir(), "memory.db"), topic: map[string]string{}}
	var err error
	if p.s, err = Open(p.path); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-240 * time.Hour)
	p.s.Now = func() time.Time { at = at.Add(time.Minute); return at }
	return p
}

// add saves in with a body of n characters, under a topic of its own.
func (p *pinSeed) add(in SaveInput, n int) string {
	p.t.Helper()
	in.Topic, in.Body = "seed "+in.Title, strings.Repeat("가", n)
	m, _ := mustSave(p.t, p.s, in)
	return m.ID
}

// pin puts id in the core without making it newer, so a test's order of the memories stays that of their saves.
func (p *pinSeed) pin(ids ...string) {
	p.t.Helper()
	for _, id := range ids {
		was := mustGet(p.t, p.s, id).UpdatedAt
		if _, err := p.s.Pin(id, Who{}); err != nil {
			p.t.Fatal(err)
		}
		if _, err := p.s.DB().Exec(`UPDATE memories SET updated_at=? WHERE id=?`, was, id); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *pinSeed) conflict(a, b string) { p.marks = append(p.marks, [2]string{a, b}) }

func (p *pinSeed) sameTopic(topic string, ids ...string) {
	for _, id := range ids {
		p.topic[id] = topic
	}
}

// close leaves the DB at schema 7 and gives the state and pin of every memory in it, by the schema 8 names.
func (p *pinSeed) close() map[string]string {
	p.t.Helper()
	db := p.s.DB()
	downgradeTo7(p.t, db)
	exec := func(q string, args ...any) {
		if _, err := db.Exec(q, args...); err != nil {
			p.t.Fatalf("%s: %v", q, err)
		}
	}
	for id, topic := range p.topic {
		exec(`UPDATE memories SET topic=? WHERE id=?`, topic, id)
	}
	exec(`DELETE FROM audit_flags`)
	for i, m := range p.marks {
		exec(`INSERT INTO audit_flags(id,kind,memory_id,other_id,note,actor,at) VALUES(?,'conflict',?,?,'어긋남','ai',?)`, fmt.Sprintf("f-%d", i), m[0], m[1], i+1)
	}
	was := pinStates(p.t, db)
	p.versions = map[string]int{}
	for id := range was {
		p.versions[id] = mustGet(p.t, p.s, id).Version
	}
	p.s.Close()
	return was
}

// migrated opens the seeded DB, which migrates it.
func (p *pinSeed) migrated() *Store {
	p.t.Helper()
	testtier.Heavy(p.t, "SQLite")
	s, err := Open(p.path)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { s.Close() })
	return s
}

func pinStates(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT id, state, superseded_by<>'', pinned FROM memories`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, st string
		var succ, pin bool
		if err := rows.Scan(&id, &st, &succ, &pin); err != nil {
			t.Fatal(err)
		}
		out[id] = fmt.Sprintf("%s pinned=%v", legacyState(st, succ), pin)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func coreIDs(t *testing.T, s *Store, scope string) []string {
	t.Helper()
	core, err := s.Core(scope)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range core {
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	return ids
}

func wantCore(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	slices.Sort(ids)
	if got := coreIDs(t, s, ScopeGlobal); !slices.Equal(got, ids) {
		t.Fatalf("상시 핵심 %v, 기대 %v", got, ids)
	}
}

// adjustOf is the migration's line that superseded loser.
func adjustOf(t *testing.T, s *Store, loser string) LedgerEntry {
	t.Helper()
	rep, _ := s.Schema8ReportOf()
	for _, a := range rep.Adjusted {
		if a.Loser == loser {
			return mustLine(t, s, a.LedgerID)
		}
	}
	t.Fatalf("%s를 대체한 조정이 없다: %+v", loser, rep.Adjusted)
	return LedgerEntry{}
}

func wantState(t *testing.T, s *Store, id, state string, pin bool) {
	t.Helper()
	if m := mustGet(t, s, id); m.State != state || m.Pinned != pin {
		t.Fatalf("%s 「%s」 %s pinned=%v, 기대 %s pinned=%v", id, m.Title, m.State, m.Pinned, state, pin)
	}
}

func TestSchema8_핀_어긋남_쌍의_진_쪽이_핵심이면_이긴_쪽이_잇고_되돌리면_둘_다_이전_전과_같다(t *testing.T) {
	p := newPinSeed(t)
	old := p.add(userSays(KindRule, "배포는 화요일에 한다", ""), 20)
	nw := p.add(aiLearns(KindFact, "배포는 목요일에 한다", ""), 20)
	other := p.add(userSays(KindRule, "답은 존댓말로 한다", ""), 20)
	p.pin(old, other)
	p.conflict(nw, old)
	was := p.close()
	s := p.migrated()

	wantState(t, s, old, StateSuperseded, true)
	wantCore(t, s, nw, other)
	e := adjustOf(t, s, old)
	if _, ok := e.Notes[NotePinDropped]; ok {
		t.Fatalf("이은 자리를 빠졌다고 적었다: %v", e.Notes)
	}
	if n, _ := s.StaleIndexCount(); n != 0 || countRows(t, s, "memory_index_late") != 0 {
		t.Fatalf("늦은 색인을 남겼다: %d", n)
	}
	r := mustRevert(t, s, e.ID, Who{})
	if got := pinStates(t, s.DB()); !mapsEqual(got, was) {
		t.Fatalf("되돌린 뒤 %v, 이전 전 %v", got, was)
	}
	wantCore(t, s, old, other)
	mustRevert(t, s, r.ChangeID, Who{}) // 되돌리기를 되돌리면 이전 직후와 같다
	wantState(t, s, old, StateSuperseded, true)
	wantCore(t, s, nw, other)
}

// 한 자리에 현재값 둘은 있을 수 없으므로(유일 색인) 되돌리면 진 쪽이 자리를 되찾고 이긴 쪽은 pin 없이 물러난다.
func TestSchema8_핀_같은_자리의_진_쪽이_핵심이면_이긴_쪽이_잇고_되돌리면_자리와_pin이_옛_기억에_돌아간다(t *testing.T) {
	p := newPinSeed(t)
	old := p.add(userSays(KindRule, "리뷰는 두 사람이 본다", ""), 1800)
	nw := p.add(aiLearns(KindDecision, "리뷰는 한 사람이 본다", ""), 1800)
	p.pin(old)
	p.sameTopic("review", old, nw)
	p.close()
	s := p.migrated()
	wantCore(t, s, nw)
	res := mustRevert(t, s, adjustOf(t, s, old).ID, Who{})
	if len(res.PinDropped) != 0 { // 둘을 합치면 한도를 넘는다: 이긴 쪽이 먼저 내려와야 옛 기억이 들어간다
		t.Fatalf("되돌리기가 pin을 돌려주지 못했다: %+v", res)
	}
	wantState(t, s, old, StateCurrent, true)
	wantState(t, s, nw, StateSuperseded, false)
	wantCore(t, s, old)
}

func TestSchema8_핀_이긴_쪽이_핵심에_못_들면_pin_없이_두고_바뀐_것이_까닭과_함께_말한다(t *testing.T) {
	repo := aiLearns(KindFact, "저장소 범위의 새 사실", "")
	repo.Scope = "project:demo"
	for name, c := range map[string]struct {
		win    SaveInput
		body   int
		reason string
	}{
		"한도를_넘음":        {aiLearns(KindFact, "아주 긴 새 사실", ""), 2500, PinReasonCoreFull},
		"믿을_수_없는_출처":    {untrustedLearns(KindFact, "웹에서 온 새 사실", ""), 20, PinReasonNotPinnable},
		"핵심이_없는_저장소_범위": {repo, 20, PinReasonNotPinnable},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPinSeed(t)
			fill := p.add(userSays(KindRule, "자리를 차지한 규칙", ""), 900)
			old := p.add(userSays(KindRule, "옛 규칙", ""), 20)
			nw := p.add(c.win, c.body)
			p.pin(fill, old)
			p.conflict(old, nw)
			was := p.close()
			s := p.migrated()
			wantState(t, s, nw, StateCurrent, false)
			wantCore(t, s, fill)
			e := adjustOf(t, s, old)
			if got, want := pinDropsOf(e.Notes), []PinDrop{{Memory: old, Heir: nw, Reason: c.reason}}; !slices.Equal(got, want) {
				t.Fatalf("pin_dropped %+v, 기대 %+v", got, want)
			}
			if len(e.Before.Memories) != 1 || e.Before.Memories[0].ID != old {
				t.Fatalf("바꾸지 않은 기억이 되돌릴 자료에 들었다: %+v", e.Before.Memories)
			}
			view, err := s.ChangesFor("claude")
			if err != nil {
				t.Fatal(err)
			}
			g := GroupChanges(view.Lines)
			if len(g) != 1 || g[0].ChangeID != e.ID || g[0].Lines[0].Label != ChangeLabelSupersede || g[0].Lines[0].Memory != old ||
				!slices.ContainsFunc(g[0].Lines, func(l ChangeLine) bool {
					return l.Label == ChangeLabelPinDropped && l.Memory == nw && l.Reason == c.reason
				}) {
				t.Fatalf("바뀐 것 %+v", g)
			}
			mustRevert(t, s, e.ID, Who{})
			if got := pinStates(t, s.DB()); !mapsEqual(got, was) {
				t.Fatalf("되돌린 뒤 %v, 이전 전 %v", got, was)
			}
		})
	}
}

// 한도는 모든 진 쪽이 핵심에서 나간 뒤에 센다: 아직 대체하지 않은 진 쪽까지 세면 들어갈 수 있는 이긴 쪽이 빠진다.
func TestSchema8_핀_한_자리의_셋_가운데_핵심이던_둘이_모두_나간_뒤에_한도를_세고_어느_줄을_되돌려도_그_기억이_핵심이다(t *testing.T) {
	for i, name := range []string{"첫째를_되돌림", "둘째를_되돌림"} {
		t.Run(name, func(t *testing.T) {
			p := newPinSeed(t)
			a := p.add(userSays(KindRule, "첫째 규칙", ""), 1400)
			b := p.add(userSays(KindRule, "둘째 규칙", ""), 1400)
			c := p.add(aiLearns(KindDecision, "셋째 결정", ""), 2700)
			p.pin(a, b)
			p.sameTopic("review", a, b, c)
			p.close()
			s := p.migrated()
			wantState(t, s, a, StateSuperseded, true)
			wantState(t, s, b, StateSuperseded, true)
			wantCore(t, s, c)
			var wrote int
			for _, id := range []string{a, b} {
				e := adjustOf(t, s, id)
				if len(pinDropsOf(e.Notes)) != 0 {
					t.Fatalf("이은 자리를 빠졌다고 적었다: %v", e.Notes)
				}
				if slices.Contains(writtenMemories(e), c) {
					wrote++
				}
			}
			if v := mustGet(t, s, c).Version; wrote != 1 || v != p.versions[c]+1 {
				t.Fatalf("이긴 쪽을 고친 줄 %d, 판 %d(이전 전 %d): 한 번만 고쳐야 한다", wrote, v, p.versions[c])
			}
			back := []string{a, b}[i]
			mustRevert(t, s, adjustOf(t, s, back).ID, Who{})
			wantState(t, s, back, StateCurrent, true)
			if m := mustGet(t, s, c); m.State != StateSuperseded || m.SupersededBy != back {
				t.Fatalf("이긴 쪽 %s → %s", m.State, m.SupersededBy)
			}
			wantCore(t, s, back)
		})
	}
}

// 사슬 a → b → c(어긋남 쌍 둘). pin은 거치는 b에 머물지 않고 끝에 남은 c가 받는다. 이어받은 pin이 b를 새것으로 만들어 다음
// 승부를 바꾸지도 않는다(P-16은 이전 전의 고친 때로 가른다).
func TestSchema8_핀_어긋남_사슬의_끝이_잇고_줄을_어느_차례로_되돌려도_이전_전과_같다(t *testing.T) {
	for name, order := range map[string][]int{"앞에서부터": {0, 1}, "뒤에서부터": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			p := newPinSeed(t)
			a := p.add(userSays(KindRule, "첫째", ""), 20)
			b := p.add(aiLearns(KindFact, "둘째", ""), 20)
			c := p.add(aiLearns(KindLesson, "셋째", ""), 20)
			p.pin(a)
			p.conflict(a, b)
			p.conflict(b, c)
			was := p.close()
			s := p.migrated()
			for id, by := range map[string]string{a: b, b: c} {
				if m := mustGet(t, s, id); m.State != StateSuperseded || m.SupersededBy != by {
					t.Fatalf("「%s」 %s → %s, 기대 %s", m.Title, m.State, m.SupersededBy, by)
				}
			}
			wantState(t, s, b, StateSuperseded, false)
			wantCore(t, s, c)
			lines := []string{adjustOf(t, s, a).ID, adjustOf(t, s, b).ID}
			for _, i := range order {
				mustRevert(t, s, lines[i], Who{})
				if i == 0 {
					wantState(t, s, a, StateCurrent, true)
					wantState(t, s, c, StateCurrent, false)
					wantCore(t, s, a)
				}
			}
			if got := pinStates(t, s.DB()); !mapsEqual(got, was) {
				t.Fatalf("모두 되돌린 뒤 %v, 이전 전 %v", got, was)
			}
		})
	}
}

// 어긋남 쌍에서 이긴 기억이 자리에서 다시 진 사슬: a → b(어긋남) → c(같은 자리). 두 정리가 나뉘어 있어도 끝의 c가 잇는다.
func TestSchema8_핀_어긋남에서_이기고_자리에서_진_기억을_거친_pin도_끝의_현재값이_잇는다(t *testing.T) {
	p := newPinSeed(t)
	a := p.add(userSays(KindRule, "첫째", ""), 20)
	b := p.add(aiLearns(KindLesson, "둘째", ""), 20)
	c := p.add(aiLearns(KindLesson, "셋째", ""), 20)
	p.pin(a)
	p.conflict(a, b)
	p.sameTopic("chain", b, c)
	was := p.close()
	s := p.migrated()
	wantState(t, s, b, StateSuperseded, false)
	wantCore(t, s, c)
	mustRevert(t, s, adjustOf(t, s, a).ID, Who{})
	want := map[string]string{a: was[a], b: StateSuperseded + " pinned=false", c: was[c]}
	if got := pinStates(t, s.DB()); !mapsEqual(got, want) {
		t.Fatalf("첫 줄을 되돌린 뒤 %v, 기대 %v", got, want)
	}
}

func TestSchema8_핀_잇다가_실패하면_이전_전체가_되돌아가고_다음_열기가_한_번_잇는다(t *testing.T) {
	p := newPinSeed(t)
	old := p.add(userSays(KindRule, "옛 규칙", ""), 20)
	nw := p.add(aiLearns(KindFact, "새 사실", ""), 20)
	p.pin(old)
	p.conflict(old, nw)
	was := p.close()
	db := rawDB(t, p.path)
	version := func() (v int) {
		if err := db.QueryRow(`SELECT version FROM memories WHERE id=?`, nw).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v0 := version()
	if _, err := db.Exec(`CREATE TRIGGER boom BEFORE INSERT ON memory_versions WHEN NEW.action='pin' BEGIN SELECT RAISE(ABORT,'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(p.path); err == nil {
		s.Close()
		t.Fatal("pin을 잇지 못했는데 이전이 끝났다")
	}
	if v, err := dbVersion(db); err != nil || v != 7 {
		t.Fatalf("판 %d %v", v, err)
	}
	if got := pinStates(t, db); !mapsEqual(got, was) || version() != v0 {
		t.Fatalf("실패한 이전이 남긴 것 %v, 이전 전 %v", got, was)
	}
	if _, err := db.Exec(`DROP TRIGGER boom`); err != nil {
		t.Fatal(err)
	}
	// 여러 프로세스가 함께 이전해도 한 번만 잇는다. 잠금으로 지키는 것은 migrate이므로 열기의 사본 뜨기 없이 연결마다 그것만
	// 겹쳐 부른다.
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 4)
	for i := range errs {
		conn, err := sqlitedb.Open(p.path, writeBusy, storePragmas...)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = migrate(conn)
		}()
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if v := version(); v != v0+1 {
		t.Fatalf("이긴 쪽의 판 %d, 한 번만 이으면 %d", v, v0+1)
	}
	wantCore(t, p.migrated(), nw)
}

func TestImport_핀_같은_자리의_옛_핵심을_대체하면_들인_기억이_잇고_되돌리면_옛_기억에_돌아간다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userSays(KindRule, "로그는 7일 보관", "log-retention"))
	if _, err := s.Pin(old.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	at := mustGet(t, s, old.ID).UpdatedAt + 1
	in := Memory{ID: "m-new", Kind: KindDecision, Scope: ScopeGlobal, State: "confirmed", Title: "로그는 30일 보관", Topic: "log-retention", CreatedAt: at, UpdatedAt: at}
	if got, err := s.Import(in, "export", false); err != nil || got != ImportDone {
		t.Fatalf("%s %v", got, err)
	}
	wantState(t, s, old.ID, StateSuperseded, true)
	wantCore(t, s, in.ID)
	e := mustLine(t, s, lastLedger(t, s))
	if e.ProposalKind != ChangeImportSeat || len(pinDropsOf(e.Notes)) != 0 {
		t.Fatalf("들여오기 줄 %+v", e)
	}
	mustRevert(t, s, e.ID, Who{})
	wantState(t, s, old.ID, StateCurrent, true)
	wantState(t, s, in.ID, StateSuperseded, false)
	wantCore(t, s, old.ID)
}

// 믿을 수 없는 출처뿐인 기억은 자리를 차지하지 않아 들여오기에서 이길 수 없다(seatOf). 여기서 핵심에 못 드는 까닭은 한도다.
func TestImport_핀_들인_기억이_한도를_넘으면_pin_없이_두고_원장_줄에_남긴다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userSays(KindRule, "로그는 7일 보관", "log-retention"))
	fill := userSays(KindRule, "자리를 차지한 규칙", "fill")
	fill.Body = strings.Repeat("가", 900)
	f, _ := mustSave(t, s, fill)
	for _, id := range []string{old.ID, f.ID} {
		if _, err := s.Pin(id, Who{}); err != nil {
			t.Fatal(err)
		}
	}
	at := mustGet(t, s, old.ID).UpdatedAt + 1
	in := Memory{ID: "m-new", Kind: KindDecision, Scope: ScopeGlobal, State: "confirmed", Title: "로그는 30일 보관", Topic: "log-retention",
		Body: strings.Repeat("나", 2500), CreatedAt: at, UpdatedAt: at}
	if got, err := s.Import(in, "export", false); err != nil || got != ImportDone {
		t.Fatalf("%s %v", got, err)
	}
	wantState(t, s, in.ID, StateCurrent, false)
	wantCore(t, s, f.ID)
	e := mustLine(t, s, lastLedger(t, s))
	if got, want := pinDropsOf(e.Notes), []PinDrop{{Memory: old.ID, Heir: in.ID, Reason: PinReasonCoreFull}}; !slices.Equal(got, want) {
		t.Fatalf("pin_dropped %+v, 기대 %+v", got, want)
	}
	mustRevert(t, s, e.ID, Who{})
	wantState(t, s, old.ID, StateCurrent, true)
	wantCore(t, s, old.ID, f.ID)
}
