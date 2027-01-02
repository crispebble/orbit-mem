package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

const lateOp = "l-0a1b2c3d4e5f"

// lateKind은 쓰기의 한 종류다. setup은 그 쓰기를 부르기 전의 기억을 만들고, 쓰기와 그 쓰기가 다루는 기억을 준다.
// 쓰기의 종류가 늘면 lateKinds에 줄만 더한다.
type lateKind struct {
	name  string
	setup func(t *testing.T, s *Store) lateCase
	// silent는 원장 줄을 남기지 않는 쓰기다.
	silent bool
	// saves는 고칠 기억을 대지 않는 쓰기(저장, 되돌리기)다.
	saves bool
}

type lateCase struct {
	edits  string // 고침이면 그 기억
	victim string // 남이 이것을 고치면 갈라진다
	run    func(s *Store) error
}

func lateSave(title, body, topic string) SaveInput {
	return SaveInput{Kind: KindFact, Title: title, Body: body, Scope: ScopeGlobal, Topic: topic,
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: ai}
}

func savedAs(t *testing.T, s *Store, in SaveInput) (Memory, SaveReport) {
	t.Helper()
	m, rep, err := s.SaveWith(in)
	if err != nil {
		t.Fatal(err)
	}
	return m, rep
}

// lateConns는 끊긴 컴퓨터의 쓰기(*Late)마다 그 컴퓨터의 연결이다: 서버는 늦게 온 쓰기를 어느 컴퓨터가 보냈는지 안다.
var lateConns sync.Map

// whoOn은 지금 s에서 도는 쓰기의 주체다. 연결을 적지 않은 늦은 쓰기는 그것을 쓴 컴퓨터의 것이다.
func whoOn(s *Store, who Who) Who {
	if conn, ok := lateConns.Load(s.Late); ok && who.Connection == "" {
		who.Connection = conn.(string)
	}
	return who
}

func saveBy(in SaveInput) func(s *Store) error {
	return func(s *Store) error {
		in := in
		in.Who = whoOn(s, in.Who)
		_, _, err := s.SaveWith(in)
		return err
	}
}

func updateBy(in UpdateInput) func(s *Store) error {
	in.Who = ai
	return updateAs(in)
}

// openPair는 같은 자리의 어긋남 쌍이다: 사용자의 핵심 규칙 old와, 그것과 어긋난다고 표시된 새 기억 neu. 종류 무리가 달라 둘 다 현재값이다.
func openPair(t *testing.T, s *Store) (neu, old Memory) {
	t.Helper()
	rule := lateSave("사용자의 옛 규칙", "본문", "말투")
	rule.Kind, rule.Pin, rule.Source = KindRule, true, Source{Kind: SourceQuote, Excerpt: "옛 규칙을 지켜"}
	old, _ = savedAs(t, s, rule)
	in := lateSave("어긋나는 새 사실", "본문", "말투")
	in.ConflictsWith = []string{old.ID}
	neu, _ = savedAs(t, s, in)
	if at, _, ok := flagOf(t, s, neu.ID, old.ID); !ok || at != 0 {
		t.Fatal("어긋남 표시가 열려 있지 않다")
	}
	return neu, old
}

// quoteAgain은 m을 사용자의 말과 함께 다시 저장하는 것이고, quoteEdit은 사용자의 말로 고치는 것이다.
func quoteAgain(m Memory) SaveInput {
	in := lateSave(m.Title, m.Body, m.Topic)
	in.Source = Source{Kind: SourceQuote, Excerpt: userWords}
	return in
}

func quoteEdit(m Memory) UpdateInput {
	body := "사용자가 고른 본문"
	return UpdateInput{ID: m.ID, Body: &body, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}
}

var lateKinds = []lateKind{
	{name: "새 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		return lateCase{run: saveBy(lateSave("새 기억", "본문", ""))}
	}},
	{name: "같은 제목", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("같은 제목", "옛 본문", ""))
		return lateCase{victim: m.ID, run: saveBy(lateSave("같은 제목", "새 본문", ""))}
	}},
	{name: "같은 글의 다시 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("같은 글", "본문", ""))
		return lateCase{victim: m.ID, run: saveBy(lateSave("같은 글", "본문", ""))}
	}},
	{name: "출처 없는 같은 글의 다시 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("출처 없는 글", "본문", ""))
		in := lateSave("출처 없는 글", "본문", "")
		in.Source = Source{Kind: SourceWork}
		return lateCase{victim: m.ID, run: saveBy(in)}
	}},
	{name: "주제로 대체", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("주제의 옛 값", "본문", "포트"))
		return lateCase{victim: m.ID, run: saveBy(lateSave("주제의 새 값", "본문", "포트"))}
	}},
	{name: "지목한 대체", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("지목할 값", "본문", "가"))
		in := lateSave("지목한 새 값", "본문", "나")
		in.Supersedes = []string{m.ID}
		return lateCase{victim: m.ID, run: saveBy(in)}
	}},
	{name: "휘발 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		in := lateSave("곧 끝날 기억", "본문", "")
		in.Retention, in.TTLDays = RetentionVolatile, 7
		return lateCase{run: saveBy(in)}
	}},
	{name: "키와 연결이 있는 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("이을 기억", "본문", ""))
		in := lateSave("이은 기억", "본문", "")
		in.Links, in.Idem = []LinkTo{{ID: m.ID}}, &Idem{Key: "k1", Hash: "h1"}
		return lateCase{victim: m.ID, run: saveBy(in)}
	}},
	{name: "사용자 말이 어긋남을 푸는 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		neu, old := openPair(t, s)
		return lateCase{victim: old.ID, run: saveBy(quoteAgain(neu))}
	}},
	{name: "어긋남을 다는 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		rule, _ := savedAs(t, s, lateSave("어긋날 규칙", "본문", ""))
		in := lateSave("새 기억", "본문", "")
		in.ConflictsWith = []string{rule.ID}
		return lateCase{run: saveBy(in)}
	}},
	{name: "표시가 달린 기억을 대체하는 저장", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		neu, _ := openPair(t, s)
		return lateCase{victim: neu.ID, run: saveBy(lateSave("더 새로운 값", "본문", neu.Topic))}
	}},
	{name: "사용자 말이 어긋남을 푸는 고침", setup: func(t *testing.T, s *Store) lateCase {
		neu, old := openPair(t, s)
		return lateCase{edits: neu.ID, victim: old.ID, run: updateBy(quoteEdit(neu))}
	}},
	{name: "표시가 달린 기억의 치움", setup: func(t *testing.T, s *Store) lateCase {
		neu, _ := openPair(t, s)
		state := StateRemoved
		return lateCase{edits: neu.ID, victim: neu.ID, run: updateBy(UpdateInput{ID: neu.ID, State: &state, Action: "remove"})}
	}},
	{name: "고침", setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("고칠 기억", "옛 본문", ""))
		body := "새 본문"
		return lateCase{edits: m.ID, victim: m.ID, run: updateBy(UpdateInput{ID: m.ID, Body: &body})}
	}},
	{name: "키가 있는 고침", setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("고칠 기억", "옛 본문", ""))
		body := "새 본문"
		return lateCase{edits: m.ID, victim: m.ID, run: updateBy(UpdateInput{ID: m.ID, Body: &body, Idem: &Idem{Key: "k1", Hash: "h1"}})}
	}},
	{name: "바뀐 것 없는 고침", silent: true, setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("그대로인 기억", "본문", ""))
		body := "본문"
		return lateCase{edits: m.ID, victim: m.ID, run: updateBy(UpdateInput{ID: m.ID, Body: &body})}
	}},
	{name: "치움", setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("치울 기억", "본문", ""))
		state := StateRemoved
		return lateCase{edits: m.ID, victim: m.ID, run: updateBy(UpdateInput{ID: m.ID, State: &state, Action: "remove"})}
	}},
	{name: "pin", setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("올릴 기억", "본문", ""))
		return lateCase{edits: m.ID, victim: m.ID, run: func(s *Store) error { _, _, err := s.SetPin(m.ID, true, ai); return err }}
	}},
	{name: "unpin", setup: func(t *testing.T, s *Store) lateCase {
		in := lateSave("내릴 기억", "본문", "")
		in.Pin = true
		m, _ := savedAs(t, s, in)
		return lateCase{edits: m.ID, victim: m.ID, run: func(s *Store) error { _, _, err := s.SetPin(m.ID, false, ai); return err }}
	}},
	{name: "이미 된 pin", silent: true, setup: func(t *testing.T, s *Store) lateCase {
		in := lateSave("올라 있는 기억", "본문", "")
		in.Pin = true
		m, _ := savedAs(t, s, in)
		return lateCase{edits: m.ID, victim: m.ID, run: func(s *Store) error { _, _, err := s.SetPin(m.ID, true, ai); return err }}
	}},
	{name: "reviewed", setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("확인할 기억", "본문", ""))
		return lateCase{edits: m.ID, victim: m.ID, run: func(s *Store) error { _, _, err := s.ReviewedWith(m.ID, 0, ai); return err }}
	}},
	{name: "잇기", setup: func(t *testing.T, s *Store) lateCase {
		a, _ := savedAs(t, s, lateSave("한쪽", "본문", ""))
		b, _ := savedAs(t, s, lateSave("다른 쪽", "본문", ""))
		return lateCase{edits: a.ID, victim: a.ID, run: func(s *Store) error { _, err := s.Relink(a.ID, []LinkTo{{ID: b.ID}}, nil, ai); return err }}
	}},
	{name: "떼기", setup: func(t *testing.T, s *Store) lateCase {
		a, _ := savedAs(t, s, lateSave("한쪽", "본문", ""))
		b, _ := savedAs(t, s, lateSave("다른 쪽", "본문", ""))
		if _, err := s.Relink(a.ID, []LinkTo{{ID: b.ID}}, nil, ai); err != nil {
			t.Fatal(err)
		}
		return lateCase{edits: a.ID, victim: a.ID, run: func(s *Store) error { _, err := s.Relink(a.ID, nil, []UnlinkOf{{ID: b.ID}}, ai); return err }}
	}},
	{name: "restore", setup: func(t *testing.T, s *Store) lateCase {
		m, _ := savedAs(t, s, lateSave("되살릴 기억", "첫 본문", ""))
		body := "둘째 본문"
		if err := updateBy(UpdateInput{ID: m.ID, Body: &body})(s); err != nil {
			t.Fatal(err)
		}
		return lateCase{edits: m.ID, victim: m.ID, run: func(s *Store) error { _, err := s.RestoreVersion(m.ID, 1, ai); return err }}
	}},
	{name: "변경 되돌리기", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		old, _ := savedAs(t, s, lateSave("되돌릴 주제의 옛 값", "본문", "포트"))
		_, rep := savedAs(t, s, lateSave("되돌릴 주제의 새 값", "본문", "포트"))
		return lateCase{victim: old.ID, run: func(s *Store) error { _, err := s.Revert(rep.ChangeID, ai); return err }}
	}},
	{name: "세션 되돌리기", saves: true, setup: func(t *testing.T, s *Store) lateCase {
		in := lateSave("세션의 첫 기억", "본문", "")
		in.Session = "s-1"
		m, _ := savedAs(t, s, in)
		in = lateSave("세션의 둘째 기억", "본문", "")
		in.Session = "s-1"
		savedAs(t, s, in)
		return lateCase{victim: m.ID, run: func(s *Store) error { _, err := s.RevertSession("s-1", ai); return err }}
	}},
}

// seenNow은 지금 있는 모든 기억을 본 것으로 친다: 끊기기 직전까지 받은 컴퓨터다.
func seenNow(t *testing.T, s *Store) map[string]Basis {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]Basis{}
	for _, m := range ms {
		seen[m.ID] = Basis{Content: ContentOf(m), At: m.UpdatedAt, Trust: m.Trust}
	}
	return seen
}

// asLate는 서버의 시계가 recorded일 때 made에 쓴 쓰기 l로 run을 부른다.
func asLate(s *Store, l *Late, made, recorded time.Time, run func(*Store) error) error {
	now := s.Now
	defer func() { s.Now, s.Late = now, nil }()
	s.Now, s.Late = func() time.Time { return made }, l
	l.Recorded = func() time.Time { return recorded }
	return run(s)
}

// lateTables는 쓰기가 남길 수 있는 모든 표다. 사건(events)은 도구를 부른 기록이라 뺀다.
var lateTables = []string{"memories", "memory_versions", "ledger", "sources", "memory_links", "audit_flags", "save_requests",
	"sightings", "sighting_sessions", "proposals", "forgotten"}

func dumpOf(t *testing.T, s *Store, tables ...string) map[string][]string {
	t.Helper()
	return dumpBy(t, s.DB(), tables...)
}

func dumpBy(t *testing.T, q querier, tables ...string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range tables {
		rows, err := q.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out[table] = append(out[table], fmt.Sprintf("%v", vals))
		}
		rows.Close()
		slices.Sort(out[table])
	}
	return out
}

func sameDump(t *testing.T, before, after map[string][]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(before)) {
		if !slices.Equal(before[table], after[table]) {
			t.Errorf("%s가 바뀌었다:\n앞 %s\n뒤 %s", table, strings.Join(before[table], "\n   "), strings.Join(after[table], "\n   "))
		}
	}
	if len(after) != len(before) {
		t.Errorf("줄이 생긴 표가 있다: 앞 %d, 뒤 %d", len(before), len(after))
	}
}

// firstRun은 종류 k의 쓰기를 늦은 쓰기로 한 번 적용한다.
func firstRun(t *testing.T, s *Store, c *clock, k lateKind) lateCase {
	t.Helper()
	kase := k.setup(t, s)
	c.t = c.t.Add(3 * time.Hour)
	l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: seenNow(t, s)}
	if err := asLate(s, l, c.t.Add(-2*time.Hour), c.t, kase.run); err != nil || l.Outcome != LateApplied {
		t.Fatalf("첫 시도: %q %v", l.Outcome, err)
	}
	return kase
}

func sendAgain(t *testing.T, s *Store, c *clock, kase lateCase) {
	t.Helper()
	before := dumpOf(t, s, lateTables...)
	l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f"}
	if err := asLate(s, l, c.t.Add(-time.Hour), c.t, kase.run); err != nil || l.Outcome != LateAlready {
		t.Fatalf("다시 보내기: %q %v", l.Outcome, err)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
}

func TestLate_두_번_불러도_한_번만_적용하고_둘째는_already다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := firstRun(t, s, c, k)
			if r, ok := saveRequestOf(t, s, "op:"+lateOp); !ok || r.Action != ApplyLate || r.At != c.t.UnixMilli() {
				t.Fatalf("op의 줄 %+v %v", r, ok)
			}
			lines, err := s.Ledger(LedgerFilter{})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, e := range lines {
				if e.ID == lateOp || e.Notes[NoteOp] == lateOp {
					n++
				}
			}
			if (n == 0) != k.silent {
				t.Fatalf("op로 적힌 원장 줄 %d개", n)
			}
			c.t = c.t.Add(time.Minute)
			sendAgain(t, s, c, kase)
		})
	}
}

func TestLate_40일_뒤_정리가_돈_다음에_다시_와도_적용하지_않는다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := firstRun(t, s, c, k)
			c.t = c.t.AddDate(0, 0, 40)
			if r := s.Tidy(TidyOptions{}); len(r.Errors) > 0 {
				t.Fatal(r.Errors)
			}
			if _, ok := saveRequestOf(t, s, "k1"); ok {
				t.Fatal("부른 쪽의 키는 30일 뒤 지운다")
			}
			sendAgain(t, s, c, kase)
		})
	}
}

func TestLate_기억을_완전히_지운_뒤_다시_와도_결과_없이_성공이다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := firstRun(t, s, c, k)
			ids := slices.Collect(maps.Keys(seenNow(t, s)))
			if _, err := s.Forget(ForgetInput{IDs: ids, Reason: "시험"}); err != nil {
				t.Fatal(err)
			}
			sendAgain(t, s, c, kase)
			if n := countRows(t, s, "memories"); n != 0 {
				t.Fatalf("지운 기억이 돌아왔다: %d", n)
			}
		})
	}
}

// 사본은 원장은 받고 save_requests는 받지 않는다.
func TestLate_op의_줄이_없어도_원장_줄이_있으면_적용된_것이다(t *testing.T) {
	for _, k := range lateKinds {
		if k.silent {
			continue
		}
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := firstRun(t, s, c, k)
			if _, err := s.DB().Exec(`DELETE FROM save_requests`); err != nil {
				t.Fatal(err)
			}
			sendAgain(t, s, c, kase)
		})
	}
}

func TestLate_다시_온_쓰기의_답은_지금_상태다(t *testing.T) {
	s, c := newTestStore(t)
	in := lateSave("답할 기억", "본문", "")
	l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f"}
	var m Memory
	var rep SaveReport
	save := func(s *Store) (err error) { m, rep, err = s.SaveWith(in); return err }
	if err := asLate(s, l, c.t, c.t, save); err != nil || m.ID != "m-0a1b2c3d4e5f" || rep.ChangeID != lateOp {
		t.Fatalf("첫 시도 %+v %+v %v", m, rep, err)
	}
	body := "나중 본문"
	if err := updateBy(UpdateInput{ID: m.ID, Body: &body})(s); err != nil {
		t.Fatal(err)
	}
	for _, drop := range []string{"", `DELETE FROM save_requests`} { // op의 줄로도, 원장 줄만으로도 같은 답이다
		if drop != "" {
			if _, err := s.DB().Exec(drop); err != nil {
				t.Fatal(err)
			}
		}
		if err := asLate(s, &Late{Op: lateOp}, c.t, c.t, save); err != nil || m.Body != body || rep.Replayed == nil || rep.Replayed.ChangeID != lateOp {
			t.Fatalf("다시 %+v %+v %v", m, rep, err)
		}
	}
	if _, err := s.Forget(ForgetInput{IDs: []string{m.ID}, Reason: "시험"}); err != nil {
		t.Fatal(err)
	}
	if err := asLate(s, &Late{Op: lateOp}, c.t, c.t, save); err != nil || m.ID != "" || rep.Replayed == nil {
		t.Fatalf("지운 뒤 %+v %+v %v", m, rep, err)
	}
}

func TestLate_다시_온_되돌리기는_처음의_변경을_답한다(t *testing.T) {
	s, c := newTestStore(t)
	var changes []string
	for _, title := range []string{"하나", "둘"} {
		in := lateSave(title, "본문", "")
		in.Session = "s-1"
		_, rep := savedAs(t, s, in)
		changes = append(changes, rep.ChangeID)
	}
	seen := seenNow(t, s)
	var res RevertResult
	revert := func(s *Store) (err error) { res, err = s.RevertSession("s-1", ai); return err }
	if err := asLate(s, &Late{Op: lateOp, Seen: seen}, c.t, c.t, revert); err != nil {
		t.Fatal(err)
	}
	want := []string{OpLine(lateOp, changes[1]), OpLine(lateOp, changes[0])}
	if !slices.Equal(res.Changes, want) {
		t.Fatalf("원장 줄의 id %v, 바랐던 것 %v", res.Changes, want)
	}
	first := res
	if err := asLate(s, &Late{Op: lateOp}, c.t, c.t, revert); err != nil {
		t.Fatal(err)
	}
	slices.Sort(first.Changed)
	slices.Sort(res.Changed)
	if !slices.Equal(res.Changes, first.Changes) || res.ChangeID != first.ChangeID || !slices.Equal(res.Reverted, first.Reverted) || !slices.Equal(res.Changed, first.Changed) {
		t.Fatalf("다시 %+v, 처음 %+v", res, first)
	}
}

func TestLate_첫_시도_뒤_남이_뗀_연결을_다시_걸지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	kase := firstRun(t, s, c, lateKinds[slices.IndexFunc(lateKinds, func(k lateKind) bool { return k.name == "키와 연결이 있는 저장" })])
	links, err := s.Links()
	if err != nil || len(links) != 1 {
		t.Fatalf("이은 연결 %v %v", links, err)
	}
	if _, err := s.Unlink(links[0].A, links[0].B, LinkOriginAI, "", ai); err != nil {
		t.Fatal(err)
	}
	sendAgain(t, s, c, kase)
	if links, _ := s.Links(); len(links) != 0 {
		t.Fatalf("뗀 연결이 돌아왔다: %v", links)
	}
}

// 바탕이 다른 쓰기는 결과(Mine)를 싣지 않았으면 종류마다 아무것도 남기지 않는다. 실은 것은 합쳐 적는다(late_write_test.go).
func TestLate_남이_고친_기억을_다루면_아무것도_적지_않고_unseen이다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := k.setup(t, s)
			seen := seenNow(t, s)
			c.t = c.t.Add(time.Hour)
			kase.othersWrite(t, s)
			unseenWritesNothing(t, s, c, seen, false, kase.run)
		})
	}
}

// othersWrite는 남이 그사이 이 쓰기가 다룰 기억을 고친 것이다.
func (k lateCase) othersWrite(t *testing.T, s *Store) {
	t.Helper()
	if k.victim != "" {
		title := "남이 고친 제목"
		if err := updateBy(UpdateInput{ID: k.victim, Title: &title})(s); err != nil {
			t.Fatal(err)
		}
		return
	}
	// 같은 제목의 새 기억을 남이 먼저 만들었다
	savedAs(t, s, lateSave("새 기억", "남의 본문", ""))
	in := lateSave("곧 끝날 기억", "남의 본문", "")
	in.Retention, in.TTLDays = RetentionVolatile, 7
	savedAs(t, s, in)
}

func unseenWritesNothing(t *testing.T, s *Store, c *clock, seen map[string]Basis, mine bool, run func(*Store) error) {
	t.Helper()
	before := dumpOf(t, s, lateTables...)
	l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: seen}
	if mine {
		l.Mine = map[string]Content{"m-0a1b2c3d4e5f": {Title: "x"}}
	}
	if err := asLate(s, l, c.t.Add(-time.Minute), c.t, run); !errors.Is(err, ErrUnseen) || l.Outcome != LateUnseen {
		t.Fatalf("%q %v", l.Outcome, err)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
}

func TestLate_본_적_없는_기억을_자리에서_밀어내면_unseen이다(t *testing.T) {
	topic := "포트"
	moves := func(id string) func(*Store) error { return updateBy(UpdateInput{ID: id, Topic: &topic}) }
	t.Run("주제로 옮기는 고침", func(t *testing.T) {
		s, c := newTestStore(t)
		m, _ := savedAs(t, s, lateSave("옮길 기억", "본문", "다른 주제"))
		seen := seenNow(t, s)
		savedAs(t, s, lateSave("남의 새 기억", "본문", topic))
		c.t = c.t.Add(time.Hour)
		unseenWritesNothing(t, s, c, seen, false, moves(m.ID))
	})
	t.Run("주제로 대체하는 저장", func(t *testing.T) {
		s, c := newTestStore(t)
		seen := seenNow(t, s)
		savedAs(t, s, lateSave("남의 새 기억", "본문", topic))
		c.t = c.t.Add(time.Hour)
		unseenWritesNothing(t, s, c, seen, false, saveBy(lateSave("내 새 기억", "본문", topic)))
	})
	// 본 적 없는 기억이 더 나중에 쓰였으면 밀리는 쪽은 내 글이다. 말없이 밀리면 저장이 사라진 것이 된다.
	for name, run := range map[string]func(id string) func(*Store) error{
		"밀린 고침": moves,
		"밀린 저장": func(string) func(*Store) error { return saveBy(lateSave("내 새 기억", "본문", topic)) },
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			m, _ := savedAs(t, s, lateSave("옮길 기억", "본문", "다른 주제"))
			seen := seenNow(t, s)
			c.t = c.t.Add(time.Hour)
			savedAs(t, s, lateSave("남의 새 기억", "본문", topic))
			unseenWritesNothing(t, s, c, seen, false, run(m.ID))
		})
	}
}

// 출처만 붙인 변경을 되돌리면 기억의 버전은 그대로다. 그 기억을 본 적이 없으면 이것도 본 적 없는 기억을 건드린 것이다.
func TestLate_본_적_없는_기억의_출처를_떼는_되돌리기는_unseen이다(t *testing.T) {
	s, c := newTestStore(t)
	savedAs(t, s, lateSave("기억", "본문", ""))
	in := lateSave("기억", "본문", "")
	in.Source.Ref = "다른 자리"
	_, rep := savedAs(t, s, in)
	unseenWritesNothing(t, s, c, map[string]Basis{}, false, func(s *Store) error { _, err := s.Revert(rep.ChangeID, ai); return err })
}

// 끊긴 컴퓨터가 지금과 같은 글로 고친 것은 원장 줄이 없다. 그사이 남이 고친 글을 옛 글로 덮으면 안 된다.
func TestLate_바뀐_것_없는_고침이_남의_새_글을_덮지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("기억", "옛 글", ""))
	seen := seenNow(t, s)
	c.t = c.t.Add(time.Hour)
	theirs, mine := "남의 새 글", "옛 글"
	if err := updateBy(UpdateInput{ID: m.ID, Body: &theirs})(s); err != nil {
		t.Fatal(err)
	}
	unseenWritesNothing(t, s, c, seen, false, updateBy(UpdateInput{ID: m.ID, Body: &mine}))
	if got := mustGet(t, s, m.ID); got.Body != theirs {
		t.Fatalf("본문 %q", got.Body)
	}
}

func TestLate_바탕의_기억이_사라졌으면_unseen이다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("지워질 기억", "본문", ""))
	seen := seenNow(t, s)
	if _, err := s.Forget(ForgetInput{IDs: []string{m.ID}, Reason: "시험"}); err != nil {
		t.Fatal(err)
	}
	body := "새 본문"
	unseenWritesNothing(t, s, c, seen, false, updateBy(UpdateInput{ID: m.ID, Body: &body}))
}

func TestLate_고칠_기억의_바탕을_싣지_않으면_틀린_요청이다(t *testing.T) {
	for _, k := range lateKinds {
		if k.saves {
			continue // 저장과 되돌리기는 고칠 기억을 대지 않는다: 바탕에 없는 기억을 건드리면 unseen이다
		}
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := k.setup(t, s)
			before := dumpOf(t, s, lateTables...)
			l := &Late{Op: lateOp, Seen: map[string]Basis{}}
			if err := asLate(s, l, c.t, c.t, kase.run); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrUnseen) || l.Outcome != "" {
				t.Fatalf("%q %v", l.Outcome, err)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}

func TestLate_남이_확인하거나_같은_글로_다시_저장한_것은_갈라진_것이_아니다(t *testing.T) {
	for name, other := range map[string]func(*Store, string, SaveInput) error{
		"확인":         func(s *Store, id string, _ SaveInput) error { _, err := s.Reviewed(id, ai); return err },
		"같은 글 다시 저장": func(s *Store, _ string, in SaveInput) error { return saveBy(in)(s) },
	} {
		t.Run(name, func(t *testing.T) {
			for _, retention := range []string{"", RetentionDurable, RetentionVolatile} {
				s, c := newTestStore(t)
				in := lateSave("기억", "본문", "")
				in.Retention = retention
				m, _ := savedAs(t, s, in)
				seen := seenNow(t, s)
				c.t = c.t.Add(time.Hour)
				if err := other(s, m.ID, in); err != nil {
					t.Fatal(err)
				}
				body := "새 본문"
				l := &Late{Op: lateOp, Seen: seen}
				if err := asLate(s, l, c.t, c.t, updateBy(UpdateInput{ID: m.ID, Body: &body})); err != nil || l.Outcome != LateApplied {
					t.Fatalf("%q: %q %v", retention, l.Outcome, err)
				}
			}
		})
	}
}

// 글이 그대로 남으면 재검토일은 뒤로 가지 않는다. 글이 바뀌면 남이 확인한 것은 밀린 글이라 쓴 때부터 센다. 바탕 뒤에 남이 확인하지
// 않았으면 주기를 줄인 것은 그대로 따른다.
func TestLate_남이_더_늦게_확인한_재검토일을_앞당기지_않는다(t *testing.T) {
	for k, rewrites := range map[string]bool{"같은 제목": true, "같은 글의 다시 저장": false, "고침": true, "reviewed": false, "restore": true} {
		t.Run(k, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := lateKinds[slices.IndexFunc(lateKinds, func(x lateKind) bool { return x.name == k })].setup(t, s)
			seen, made := seenNow(t, s), c.t.Add(time.Hour)
			c.t = c.t.AddDate(0, 0, 10)
			if _, err := s.Reviewed(kase.victim, ai); err != nil {
				t.Fatal(err)
			}
			due := mustGet(t, s, kase.victim).ReviewAt
			if err := asLate(s, &Late{Op: lateOp, Seen: seen}, made, c.t, kase.run); err != nil {
				t.Fatal(err)
			}
			if rewrites {
				due = made.UnixMilli() + DefaultReviewDays*dayMs
			}
			got := mustGet(t, s, kase.victim)
			if got.ReviewAt != due {
				t.Fatalf("재검토일 %v, 바란 날 %v", got.ReviewAt, due)
			}
		})
	}
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
	body := "곧 바뀔 본문"
	if err := asLate(s, &Late{Op: lateOp, Seen: seenNow(t, s)}, c.t, c.t, updateBy(UpdateInput{ID: m.ID, Body: &body, ReviewAfterDays: 7})); err != nil {
		t.Fatal(err)
	}
	if got, want := mustGet(t, s, m.ID).ReviewAt, c.t.UnixMilli()+7*dayMs; got != want {
		t.Fatalf("줄인 주기의 재검토일 %d, 바랐던 것 %d", got, want)
	}
}

// 끊긴 컴퓨터가 제 쓰기에 이어 쓴 것은 바탕의 날이 그 컴퓨터의 시계에서 나온다. 서버의 시계와 얼마가 다르든 차례대로 모두 적용되고,
// 서버의 날은 컴퓨터가 본 것에 시계의 차이를 더한 것이다.
func TestLate_제_쓰기에_이어_쓴_것은_시계가_달라도_본_대로_적용된다(t *testing.T) {
	body, id := "고친 본문", "m-0a1b2c3d4e5f"
	op := func(i int) string { return fmt.Sprintf("l-%012x", i+1) }
	save, volatile, short := lateSave("기억", "본문", ""), lateSave("기억", "본문", ""), lateSave("기억", "본문", "")
	volatile.Retention, volatile.TTLDays, short.ReviewAfterDays = RetentionVolatile, 7, 7
	edit := func(id string) func(*Store) error { return updateBy(UpdateInput{ID: id, Body: &body}) }
	review := func(id string, days int) func(*Store) error {
		return func(s *Store) error { _, _, err := s.ReviewedWith(id, days, ai); return err }
	}
	period := func(id string, days int) func(*Store) error {
		return updateBy(UpdateInput{ID: id, ReviewAfterDays: days})
	}
	revert := func(change string) func(*Store) error {
		return func(s *Store) error { _, err := s.Revert(change, ai); return err }
	}
	restore := func(id string, v int) func(*Store) error {
		return func(s *Store) error { _, err := s.RestoreVersion(id, v, ai); return err }
	}
	const got = "m-00000000000a" // 서버에서 받은 기억
	for name, steps := range map[string][]func(*Store) error{
		"저장, 고침":              {saveBy(save), edit(id)},
		"저장, 주기 줄이기":          {saveBy(save), period(id, 7)},
		"저장, 주기를 줄인 확인":       {saveBy(save), review(id, 7)},
		"저장, 확인":              {saveBy(save), review(id, 0)},
		"짧은 주기의 저장, 같은 글의 저장": {saveBy(short), saveBy(short)},
		"짧은 주기의 저장, 주기 늘리기":   {saveBy(short), period(id, 100), edit(id)},
		"휘발 저장, 고침":           {saveBy(volatile), edit(id)},
		"휘발 저장, 확인, 고침":       {saveBy(volatile), review(id, 0), edit(id)},
		"저장, 고침, 되돌리기":        {saveBy(save), edit(id), revert(op(1))},
		"저장, 확인, 되돌리기":        {saveBy(save), review(id, 7), revert(op(1))},
		"저장, 확인, 되돌리기, 도로":    {saveBy(save), review(id, 7), revert(op(1)), revert(op(2))},
		"짧은 저장, 다시 저장, 되돌리기":  {saveBy(short), saveBy(short), revert(op(1))},
		"저장, 고침, 복원":          {saveBy(save), edit(id), restore(id, 1)},
		"휘발 저장, 고침, 되돌리기":     {saveBy(volatile), edit(id), revert(op(1))},
		"받은 기억의 확인, 되돌리기":     {review(got, 7), revert(op(0))},
		"받은 기억의 고침, 되돌리기":     {edit(got), revert(op(0))},
		"받은 기억의 고침, 주기 줄이기":   {edit(got), period(got, 7)},
	} {
		for _, skew := range []time.Duration{0, 40 * time.Millisecond, -40 * time.Millisecond, 3 * time.Hour, -3 * time.Hour} {
			t.Run(fmt.Sprintf("%s/%v", name, skew), func(t *testing.T) {
				s, c := newTestStore(t)
				seedOf(t, s, got)
				ahead := copyOf(t, s, c)
				base := seenNow(t, s)
				start := c.t.AddDate(0, 0, 3)
				for i, step := range steps {
					made := start.Add(time.Duration(i) * time.Minute)
					first := &Late{Op: op(i), Memory: id, First: true}
					if strings.Contains(name, "받은") && i == 0 {
						first.Named = []string{got}
					}
					if err := asLate(ahead, first, made, made, step); err != nil {
						t.Fatalf("%d번째 첫 실행: %v", i, err)
					}
					sent := &Late{Op: op(i), Memory: id, Seen: first.Seen, Mine: first.Mine}
					if err := asLate(s, sent, made.Add(skew), start.AddDate(0, 0, 1), step); err != nil || sent.Outcome != LateApplied {
						t.Fatalf("%d번째 서버: %q %v", i, sent.Outcome, err)
					}
				}
				theirs, mine := seenNow(t, s), seenNow(t, ahead)
				if len(theirs) != len(mine) {
					t.Fatalf("서버의 기억 %d, 사본 %d", len(theirs), len(mine))
				}
				for id, m := range mine {
					shifted := func(at, was int64) int64 {
						if at == 0 || at == was { // 없거나 서버에서 받은 날
							return at
						}
						return at + skew.Milliseconds()
					}
					want := m.Content
					want.ReviewDue, want.ExpiresAt = shifted(want.ReviewDue, base[id].ReviewDue), shifted(want.ExpiresAt, base[id].ExpiresAt)
					if !reflect.DeepEqual(theirs[id].Content, want) {
						t.Errorf("서버 %+v\n바랐던 것 %+v", theirs[id].Content, want)
					}
				}
			})
		}
	}
}

// seedOf는 id가 정해진 기억을 하나 넣는다.
func seedOf(t *testing.T, s *Store, id string) {
	t.Helper()
	if err := asLate(s, &Late{Op: "l-0000000000ff", Memory: id}, s.Now(), s.Now(), saveBy(lateSave("받은 기억", "본문", ""))); err != nil {
		t.Fatal(err)
	}
}

// copyOf는 s의 지금을 담은 다른 파일의 저장소다: 끊기기 직전까지 받은 컴퓨터의 사본이다.
func copyOf(t *testing.T, s *Store, c *clock) *Store {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "copy.db")
	if _, err := s.DB().Exec(`VACUUM INTO ?`, path); err != nil {
		t.Fatal(err)
	}
	out, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.Close() })
	out.Now, out.LocalFiles = c.now, true
	return out
}

// 같은 글을 확인한 때는 늦은 쪽이 서고, 주기는 이 쓰기의 것이 선다. 글을 고치면 남이 옛 글을 확인한 때는 세지 않는다. 되돌리기는 그 줄
// 뒤에 남이 확인했을 때만 늦은 쪽을 둔다.
func TestLate_남의_확인이_이르든_늦든_늦은_확인에_내_주기를_더한다(t *testing.T) {
	body := "새 본문"
	day := func(c *clock, n int) time.Time { return c.t.AddDate(0, 0, n) }
	for name, write := range map[string]func(id string) func(*Store) error{
		"주기를 줄인 확인": func(id string) func(*Store) error {
			return func(s *Store) error { _, _, err := s.ReviewedWith(id, 7, ai); return err }
		},
		"주기를 줄인 고침": func(id string) func(*Store) error {
			return updateBy(UpdateInput{ID: id, Body: &body, ReviewAfterDays: 7})
		},
	} {
		for _, c2 := range []struct{ mine, theirs, want int }{{1, 10, map[string]int{"주기를 줄인 확인": 10, "주기를 줄인 고침": 1}[name]}, {10, 1, 10}} {
			t.Run(fmt.Sprintf("%s/내 것 %d일 남의 것 %d일", name, c2.mine, c2.theirs), func(t *testing.T) {
				s, c := newTestStore(t)
				start := *c
				m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
				seen := seenNow(t, s)
				c.t = day(&start, c2.theirs)
				if _, err := s.Reviewed(m.ID, ai); err != nil {
					t.Fatal(err)
				}
				if err := asLate(s, &Late{Op: lateOp, Seen: seen}, day(&start, c2.mine), day(&start, 20), write(m.ID)); err != nil {
					t.Fatal(err)
				}
				if got, want := mustGet(t, s, m.ID).ReviewAt, day(&start, c2.want).UnixMilli()+7*dayMs; got != want {
					t.Fatalf("재검토일 %d, 바랐던 것 %d", got, want)
				}
			})
		}
	}
	for name, again := range map[string]bool{"남이 뒤에 확인함": true, "아무도 확인하지 않음": false} {
		t.Run("되돌리기/"+name, func(t *testing.T) {
			s, c := newTestStore(t)
			start := *c
			in := lateSave("기억", "본문", "")
			m, _ := savedAs(t, s, in)
			was := m.ReviewAt
			c.t = day(&start, 1)
			_, change, err := s.ReviewedWith(m.ID, 100, ai)
			if err != nil {
				t.Fatal(err)
			}
			seen := seenNow(t, s)
			if again { // 같은 글의 다시 저장은 버전을 올리지 않아 되돌리기를 막지 않는다
				c.t = day(&start, 10)
				savedAs(t, s, in)
				was = c.t.UnixMilli() + DefaultReviewDays*dayMs
			}
			if err := asLate(s, &Late{Op: lateOp, Seen: seen}, day(&start, 2), day(&start, 20), func(s *Store) error { _, err := s.Revert(change, ai); return err }); err != nil {
				t.Fatal(err)
			}
			if got := mustGet(t, s, m.ID).ReviewAt; got != was {
				t.Fatalf("재검토일 %d, 바랐던 것 %d", got, was)
			}
		})
	}
}

// 재검토일이 주기와 짝이 맞지 않는 기억은 되짚은 확인의 때가 아직 오지 않은 날이다. 그것을 확인으로 치면 재검토가 주기보다 늦어진다.
func TestLate_되짚은_확인의_때는_서버의_지금을_넘지_않는다(t *testing.T) {
	current, removed := StateCurrent, StateRemoved
	for name, c2 := range map[string]struct {
		before []func(id string) func(*Store) error
		days   int
	}{
		"치우며 주기를 줄이고 되살린다": {[]func(id string) func(*Store) error{func(id string) func(*Store) error {
			return updateBy(UpdateInput{ID: id, State: &removed, ReviewAfterDays: 7})
		}, func(id string) func(*Store) error {
			return updateBy(UpdateInput{ID: id, State: &current})
		}}, 7},
		"늘린 주기로 다시 저장한 뒤 늘린 것을 되돌린다": {[]func(id string) func(*Store) error{func(id string) func(*Store) error {
			return updateBy(UpdateInput{ID: id, ReviewAfterDays: 7})
		}, func(id string) func(*Store) error {
			return func(s *Store) error {
				return asLate(s, &Late{Op: setUpOp, Seen: seenNow(t, s)}, s.Now(), s.Now(), updateBy(UpdateInput{ID: id, ReviewAfterDays: 60}))
			}
		}, func(string) func(*Store) error {
			return saveBy(lateSave("기억", "본문", ""))
		}, func(string) func(*Store) error {
			return reverting(setUpOp)
		}}, 7},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
			for _, step := range c2.before {
				c.t = c.t.Add(time.Hour)
				if err := step(m.ID)(s); err != nil {
					t.Fatal(err)
				}
			}
			made := c.t.AddDate(0, 0, 1)
			recorded := made.AddDate(0, 0, 1)
			if err := asLate(s, &Late{Op: lateOp, Seen: seenNow(t, s)}, made, recorded, func(s *Store) error { _, err := s.Reviewed(m.ID, ai); return err }); err != nil {
				t.Fatal(err)
			}
			got := mustGet(t, s, m.ID)
			if latest := recorded.AddDate(0, 0, c2.days).UnixMilli(); got.ReviewDays != c2.days || got.ReviewAt > latest {
				t.Fatalf("재검토일 %v (%d일마다), 늦어도 %v", time.UnixMilli(got.ReviewAt), got.ReviewDays, time.UnixMilli(latest))
			}
		})
	}
}

// 세션이 고치고 같은 글로 다시 저장한 것은 그 세션의 확인이라 세션과 함께 물린다. 남도 확인했으면 그 글은 남의 것이기도 해서 되돌리지
// 않고, 재검토일도 그대로다.
func TestLate_세션_되돌리기는_그_세션의_다시_저장을_남의_확인으로_보지_않는다(t *testing.T) {
	body := "세션의 본문"
	in := lateSave("기억", "본문", "")
	again := lateSave("기억", body, "")
	for name, judged := range map[string]bool{"본 대로": false, "그새 남이 핵심에 올렸다": true} {
		for who, others := range map[string]int{"세션만": 0, "세션 앞에 남이": 1, "세션 뒤에 남이": 2} {
			t.Run(name+"/"+who, func(t *testing.T) {
				s, c := newTestStore(t)
				m, _ := savedAs(t, s, in)
				was := m.ReviewAt
				confirm := func(session string) {
					c.t = c.t.AddDate(0, 0, 1)
					one := again
					one.Session, one.Source.Excerpt = session, "다시 말함 "+session
					savedAs(t, s, one)
				}
				c.t = c.t.AddDate(0, 0, 1)
				if err := editIn("s-1", UpdateInput{ID: m.ID, Body: &body})(s); err != nil {
					t.Fatal(err)
				}
				if others == 1 {
					confirm("s-2")
				}
				confirm("s-1")
				if others == 2 {
					confirm("s-2")
				}
				if others > 0 {
					was = c.t.UnixMilli() + DefaultReviewDays*dayMs
				}
				ahead, made := copyOf(t, s, c), c.t.AddDate(0, 0, 1)
				first := &Late{Op: lateOp, First: true}
				undo := func(s *Store) error { _, err := s.RevertSession("s-1", ai); return err }
				if others > 0 {
					var conflict *RevertConflict
					if err := asLate(ahead, first, made, made, undo); !errors.As(err, &conflict) || !conflict.Confirmed {
						t.Errorf("되돌리기가 %v, 거절이어야 한다", err)
					}
					if got := mustGet(t, ahead, m.ID); got.ReviewAt != was || got.Body != body {
						t.Errorf("거절한 뒤 %q의 재검토일 %v, 바랐던 것 %v", got.Body, time.UnixMilli(got.ReviewAt), time.UnixMilli(was))
					}
					return
				}
				if err := asLate(ahead, first, made, made, undo); err != nil {
					t.Fatal(err)
				}
				if judged {
					c.t = c.t.Add(time.Hour)
					if err := pinning(m.ID, true)(s); err != nil {
						t.Fatal(err)
					}
				}
				if got := mustGet(t, ahead, m.ID).ReviewAt; got != was {
					t.Errorf("쓴 쪽의 재검토일 %v, 바랐던 것 %v", time.UnixMilli(got), time.UnixMilli(was))
				}
				sent := &Late{Op: lateOp, Seen: first.Seen, Mine: first.Mine, Undone: first.Undone}
				if err := asLate(s, sent, made, made.AddDate(0, 0, 1), undo); err != nil {
					t.Fatal(err)
				}
				if got := mustGet(t, s, m.ID); got.ReviewAt != was || got.Body != "본문" {
					t.Errorf("%s %q의 재검토일 %v, 바랐던 것 %v", sent.Outcome, got.Body, time.UnixMilli(got.ReviewAt), time.UnixMilli(was))
				}
			})
		}
	}
}

// Content의 칸마다 그 칸만 바꾼 남의 고침이다. 칸이 늘면 여기에 줄을 더해, 그 칸을 견주는지 정한다.
func TestLate_남이_칸_하나만_바꿔도_갈라진_것이고_시계의_칸은_아니다(t *testing.T) {
	columns := map[string]struct {
		set     string
		applied bool // 시계에서 나온 값이라 견주지 않는다
	}{
		"Kind": {set: `kind='lesson'`}, "Scope": {set: `scope='product:app'`}, "Project": {set: `project='다른 폴더'`}, "Topic": {set: `topic='다른 주제'`},
		"State": {set: `state='removed'`}, "SupersededBy": {set: `superseded_by='m-00000000000b'`}, "StaleReason": {set: `stale_reason='남의 까닭'`},
		"Title": {set: `title='남의 제목'`}, "Body": {set: `body='남의 본문'`}, "Retention": {set: `retention='durable'`},
		"Tags": {set: `tags='["남의 태그"]'`}, "Aliases": {set: `aliases='["남의 별칭"]'`}, "Tools": {set: `tools='["Bash"]'`},
		"Pinned": {set: `pinned=1`}, "ReviewDays": {set: `review_days=30`},
		"ReviewDue": {set: `review_at=review_at+1`, applied: true}, "ExpiresAt": {set: `expires_at=expires_at+1`, applied: true},
	}
	fields := reflect.TypeFor[Content]()
	for i := range fields.NumField() {
		if _, ok := columns[fields.Field(i).Name]; !ok {
			t.Errorf("%s를 바꾼 남의 고침이 표에 없다", fields.Field(i).Name)
		}
	}
	for name, column := range columns {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
			seen := seenNow(t, s)
			if _, err := s.DB().Exec(`UPDATE memories SET `+column.set+` WHERE id=?`, m.ID); err != nil {
				t.Fatal(err)
			}
			now, was := reflect.ValueOf(seenNow(t, s)[m.ID].Content), reflect.ValueOf(seen[m.ID].Content)
			for i := range fields.NumField() {
				if same := reflect.DeepEqual(now.Field(i).Interface(), was.Field(i).Interface()); same == (fields.Field(i).Name == name) {
					t.Fatalf("%s만 바뀌어야 한다: %s %v → %v", name, fields.Field(i).Name, was.Field(i), now.Field(i))
				}
			}
			tags, want := []string{"내 태그"}, LateUnseen
			if column.applied {
				want = LateApplied
			}
			l := &Late{Op: lateOp, Seen: seen}
			if err := asLate(s, l, c.t.Add(time.Hour), c.t.Add(time.Hour), updateBy(UpdateInput{ID: m.ID, Tags: &tags})); l.Outcome != want || (err == nil) != column.applied {
				t.Fatalf("%q %v", l.Outcome, err)
			}
		})
	}
}

// 시계를 읽을 때마다 때가 흐른다: 늦은 쓰기가 아니면 키의 때는 그 쓰기가 기억에 적은 때와 같은 값이다.
func TestLate_없으면_키의_때는_기억의_고친_때다(t *testing.T) {
	s, c := newTestStore(t)
	s.Now = func() time.Time { c.t = c.t.Add(time.Millisecond); return c.t }
	in, body := lateSave("기억", "본문", ""), "새 본문"
	in.Idem = &Idem{Key: "새 저장", Hash: "h"}
	m, _ := savedAs(t, s, in)
	at := map[string]int64{"새 저장": m.UpdatedAt}
	in.Body, in.Idem = "다시 저장한 본문", &Idem{Key: "같은 제목", Hash: "h"}
	m, _ = savedAs(t, s, in)
	at["같은 제목"] = m.UpdatedAt
	m, _, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &body, Who: ai, Idem: &Idem{Key: "고침", Hash: "h"}})
	if err != nil {
		t.Fatal(err)
	}
	at["고침"] = m.UpdatedAt
	for key, want := range at {
		if r, ok := saveRequestOf(t, s, key); !ok || r.At != want {
			t.Errorf("%s의 때 %d, 기억의 고친 때 %d", key, r.At, want)
		}
	}
}

func TestLate_쓴_때는_기억에_적고_서버의_지금은_원장에_적는다(t *testing.T) {
	s, c := newTestStore(t)
	rule, _ := savedAs(t, s, lateSave("어긋날 규칙", "본문", ""))
	made, recorded := c.t.Add(time.Hour), c.t.AddDate(0, 0, 3)
	in := lateSave("3일 뒤 끝나는 일", "3일 뒤에 끝난다", "")
	in.Retention, in.TTLDays, in.Session, in.ConflictsWith, in.Idem = RetentionVolatile, 7, "s-1", []string{rule.ID}, &Idem{Key: "k1", Hash: "h1"}
	if _, err := Screen(&in, made); err != nil {
		t.Fatal(err)
	}
	if want := Day(made.AddDate(0, 0, 3)); !strings.Contains(in.Body, want) {
		t.Fatalf("상대 날짜 %q, 바랐던 날 %s", in.Body, want)
	}
	l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f"}
	if err := asLate(s, l, made, recorded, saveBy(in)); err != nil {
		t.Fatal(err)
	}
	m := mustGet(t, s, "m-0a1b2c3d4e5f")
	if m.CreatedAt != made.UnixMilli() || m.UpdatedAt != made.UnixMilli() || m.ExpiresAt != made.AddDate(0, 0, 7).UnixMilli() {
		t.Fatalf("만든 때 %d 고친 때 %d 만료 %d, 쓴 때 %d", m.CreatedAt, m.UpdatedAt, m.ExpiresAt, made.UnixMilli())
	}
	vs, err := s.History(m.ID)
	if err != nil || vs[0].At != made.UnixMilli() {
		t.Fatalf("버전의 때 %+v %v", vs, err)
	}
	e, err := s.LedgerEntry(lateOp)
	if err != nil || e.At != recorded.UnixMilli() || e.Day != Day(recorded) || e.Notes[NoteMade] != float64(made.UnixMilli()) {
		t.Fatalf("원장 %d %s %v %v", e.At, e.Day, e.Notes, err)
	}
	for _, key := range []string{"k1", "op:" + lateOp} {
		if r, ok := saveRequestOf(t, s, key); !ok || r.At != recorded.UnixMilli() {
			t.Fatalf("%s의 때 %+v %v", key, r, ok)
		}
	}
	flags, err := s.OpenFlags()
	if err != nil || len(flags) != 1 || flags[0].At != recorded.UnixMilli() {
		t.Fatalf("표시 %+v %v", flags, err)
	}

	// 다시 저장의 본 날과 재검토일도 쓴 때를 따른다.
	seen, made := seenNow(t, s), made.Add(time.Hour)
	if err := asLate(s, &Late{Op: "l-000000000002", Seen: seen}, made, recorded, saveBy(lateSave("어긋날 규칙", "본문", ""))); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, s, rule.ID)
	if !slices.Equal(got.Days, []string{Day(made)}) || got.ReviewAt != made.UnixMilli()+DefaultReviewDays*dayMs {
		t.Fatalf("본 날 %v 재검토일 %d", got.Days, got.ReviewAt)
	}
}

func TestLate_없으면_원장의_줄에_아무것도_더하지_않는다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, _ := newTestStore(t)
			if err := k.setup(t, s).run(s); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"ledger", "save_requests"} {
				for _, line := range dumpOf(t, s, table)[table] {
					if strings.Contains(line, `"made"`) || strings.Contains(line, `"op"`) || strings.Contains(line, "op:") {
						t.Fatalf("%s: %s", table, line)
					}
				}
			}
		})
	}
}

// 미리 본 파일에서 처음 돌려 얻은 바탕과 결과를 실어 서버로 보내면 그대로 적용된다.
func TestLate_첫_실행이_채운_바탕과_결과로_서버에서_적용된다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := k.setup(t, s)
			copied := filepath.Join(t.TempDir(), "ahead.db")
			if _, err := s.DB().Exec(`VACUUM INTO ?`, copied); err != nil {
				t.Fatal(err)
			}
			ahead, err := Open(copied)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ahead.Close() })
			ahead.Now, ahead.LocalFiles = c.now, true
			made := c.t.Add(time.Hour)
			first := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", First: true}
			if kase.edits != "" {
				first.Named = []string{kase.edits}
			}
			was := seenNow(t, ahead)
			if err := asLate(ahead, first, made, made, kase.run); err != nil || first.Outcome != LateApplied {
				t.Fatalf("첫 실행 %q %v", first.Outcome, err)
			}
			if kase.victim != "" {
				if b, ok := first.Seen[kase.victim]; !ok && k.name != "키와 연결이 있는 저장" || ok && (b.At != was[kase.victim].At || !sameWritten(b.Content, was[kase.victim].Content) || b.ReviewDue != was[kase.victim].ReviewDue) {
					t.Fatalf("바탕 %+v, 쓰기 앞 %+v", b, was[kase.victim])
				}
			}
			now := seenNow(t, ahead)
			for id, mine := range first.Mine {
				if !sameWritten(mine, now[id].Content) {
					t.Fatalf("결과 %s %+v, 지금 %+v", id, mine, now[id])
				}
			}
			for id := range first.Seen {
				if _, ok := first.Mine[id]; !ok || !slices.Contains(first.Touched, id) {
					t.Fatalf("%s의 결과나 건드린 목록이 없다: %v", id, first.Touched)
				}
			}
			if k.name == "새 저장" && (len(first.Seen) != 0 || len(first.Mine) != 1 || !slices.Contains(first.Touched, "m-0a1b2c3d4e5f")) {
				t.Fatalf("새 기억 %+v", first)
			}
			if !k.silent && k.name != "세션 되돌리기" && !slices.Contains(first.Touched, lateOp) {
				t.Fatalf("변경의 id가 없다: %v", first.Touched)
			}
			sent := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: first.Seen, Mine: first.Mine}
			if err := asLate(s, sent, made.Add(time.Second), made.Add(time.Hour), kase.run); err != nil || sent.Outcome != LateApplied {
				t.Fatalf("서버 %q %v", sent.Outcome, err)
			}
		})
	}
}

// 잇기는 다른 쪽 기억을 고치지 않는다. 이름을 댄 것이라 바탕에는 들어가야, 그사이 사라지거나 바뀐 것을 서버가 안다.
func TestLate_첫_실행은_이름을_댄_기억이_바뀌지_않아도_바탕에_넣는다(t *testing.T) {
	s, c := newTestStore(t)
	a, _ := savedAs(t, s, lateSave("한쪽", "본문", ""))
	b, _ := savedAs(t, s, lateSave("다른 쪽", "본문", ""))
	l := &Late{Op: lateOp, First: true, Named: []string{a.ID, b.ID, "m-none"}}
	err := asLate(s, l, c.t, c.t, func(s *Store) error { _, err := s.Relink(a.ID, []LinkTo{{ID: b.ID}}, nil, ai); return err })
	if err != nil || len(l.Seen) != 2 || l.Seen[b.ID].Title != b.Title || l.Mine[b.ID].Title != b.Title {
		t.Fatalf("%v 바탕 %+v 결과 %+v", err, l.Seen, l.Mine)
	}
}

// 쓴 사람의 pin이 아니라 대체가 넘긴 핵심 자리도 그 쓰기의 것이다: 바탕을 싣지 않은 고침으로 보고 거절하거나 다른 트랜잭션에 두면 안 된다.
func TestLate_대체한_기억의_핵심_자리는_같은_쓰기에서_넘어간다(t *testing.T) {
	s, c := newTestStore(t)
	neu, old := openPair(t, s)
	l := &Late{Op: lateOp, Seen: seenNow(t, s)}
	var rep SaveReport
	err := asLate(s, l, c.t, c.t, func(s *Store) (err error) { _, rep, err = s.SaveWith(quoteAgain(neu)); return err })
	if err != nil || l.Outcome != LateApplied || rep.Unpinned != "" {
		t.Fatalf("%q %+v %v", l.Outcome, rep, err)
	}
	if m := mustGet(t, s, neu.ID); !m.Pinned {
		t.Fatal("자리가 넘어가지 않았다")
	}
	if e, err := s.LedgerEntry(OpLine(lateOp, "2")); err != nil || len(writtenMemories(e)) != 2 || !slices.Contains(e.Targets, old.ID) {
		t.Fatalf("대체의 원장 줄 %+v %v", e, err)
	}
}

func TestLate_결과가_실은_것과_다르면_실은_것을_적는다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
	body := "서버에서 나온 글"
	mine := ContentOf(m)
	mine.Body = "컴퓨터에서 나온 글"
	c.t = c.t.Add(time.Hour)
	l := &Late{Op: lateOp, Seen: seenNow(t, s), Mine: map[string]Content{m.ID: mine}}
	if err := asLate(s, l, c.t, c.t, updateBy(UpdateInput{ID: m.ID, Body: &body})); err != nil || l.Outcome != LateApplied {
		t.Fatalf("%q %v", l.Outcome, err)
	}
	bodyIs(m.ID, mine.Body)(t, s)
	soundStore(t, s)
}

func TestLate_실패한_쓰기는_op를_남기지_않아_다시_할_수_있다(t *testing.T) {
	s, c := newTestStore(t)
	in := lateSave("핵심에 못 오르는 글", "본문", "")
	in.Source.Trust, in.Pin = TrustUntrusted, true
	before := dumpOf(t, s, lateTables...)
	l := &Late{Op: lateOp, First: true}
	if err := asLate(s, l, c.t, c.t, saveBy(in)); err == nil || l.Outcome != "" || l.Seen != nil || l.Mine != nil || l.Touched != nil {
		t.Fatalf("%+v %v", l, err)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
	in.Pin = false
	if err := asLate(s, l, c.t, c.t, saveBy(in)); err != nil || l.Outcome != LateApplied {
		t.Fatalf("다시 %q %v", l.Outcome, err)
	}
}

// 표가 없으면 다시 온 것을 알아볼 수 없다: 키가 있는 저장과 달리 적지 않고 저장하지 않는다.
func TestLate_op를_적을_표가_없으면_쓰지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	if _, err := s.DB().Exec(`DROP TABLE save_requests`); err != nil {
		t.Fatal(err)
	}
	if err := asLate(s, &Late{Op: lateOp}, c.t, c.t, saveBy(lateSave("기억", "본문", ""))); err == nil {
		t.Fatal("op 없이 저장했다")
	}
	if n := countRows(t, s, "memories"); n != 0 {
		t.Fatalf("기억 %d", n)
	}
}

func TestLate_지운_기억의_id로는_새_기억을_만들지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
	if _, err := s.Forget(ForgetInput{IDs: []string{m.ID}, Reason: "시험"}); err != nil {
		t.Fatal(err)
	}
	if err := asLate(s, &Late{Op: lateOp, Memory: m.ID}, c.t, c.t, saveBy(lateSave("다른 기억", "본문", ""))); !errors.Is(err, ErrForgotten) {
		t.Fatal(err)
	}
}

// 다른 op로 온 저장이 이미 적용된 키를 들고 있으면, 키의 규칙대로 적지 않고 처음의 기억을 답한다.
func TestLate_이미_적용된_키를_든_다른_쓰기는_op만_적는다(t *testing.T) {
	s, c := newTestStore(t)
	other, _ := savedAs(t, s, lateSave("이을 기억", "본문", ""))
	in := idemSave("기억", "k1", "h1")
	m, _ := savedAs(t, s, in)
	in.Links = []LinkTo{{ID: other.ID}}
	n := countRows(t, s, "memories")
	l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: seenNow(t, s)}
	var rep SaveReport
	var got Memory
	run := func(s *Store) (err error) { got, rep, err = s.SaveWith(in); return err }
	if err := asLate(s, l, c.t, c.t, run); err != nil || l.Outcome != LateApplied || got.ID != m.ID || rep.Replayed == nil {
		t.Fatalf("%q %+v %v", l.Outcome, rep, err)
	}
	if links, _ := s.LinksOf(m.ID); len(links) != 1 || countRows(t, s, "memories") != n {
		t.Fatalf("연결 %v, 기억 %d", links, countRows(t, s, "memories"))
	}
	if r, ok := saveRequestOf(t, s, "op:"+lateOp); !ok || r.MemoryID != m.ID {
		t.Fatalf("op의 줄 %+v %v", r, ok)
	}
	sendAgain(t, s, c, lateCase{run: run})
}

func TestLate_같은_쓰기가_여러_연결에서_한꺼번에_와도_한_번만_적용한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := k.setup(t, s)
			seen := seenNow(t, s)
			const n = 6
			var wg sync.WaitGroup
			start := make(chan struct{})
			outcomes, errs := make([]string, n), make([]error, n)
			for i := range n {
				st, err := Open(s.Path())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { st.Close() })
				now := c.t
				st.Now, st.LocalFiles = func() time.Time { return now }, true
				wg.Go(func() {
					<-start
					l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: seen}
					errs[i] = asLate(st, l, now, now, kase.run)
					outcomes[i] = l.Outcome
				})
			}
			close(start)
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatal(err)
			}
			slices.Sort(outcomes)
			want := append(slices.Repeat([]string{LateAlready}, n-1), LateApplied)
			if !slices.Equal(outcomes, want) {
				t.Fatalf("%v", outcomes)
			}
		})
	}
}

// 늦게 온 기억은 되돌릴 변경보다 먼저 쓰였어도 그 변경 뒤에 적힌 것이다. 되돌리기가 말없이 밀어내면 안 된다.
func TestLate_변경_뒤에_도착한_기억은_되돌리기가_밀어내지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	old, _ := savedAs(t, s, lateSave("옛 값", "본문", "포트"))
	made := c.t.Add(time.Hour)
	c.t = c.t.Add(2 * time.Hour)
	state := StateRemoved
	_, rep, err := s.UpdateWith(UpdateInput{ID: old.ID, State: &state, Who: ai})
	if err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	if err := asLate(s, &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f"}, made, c.t, saveBy(lateSave("늦게 온 값", "본문", "포트"))); err != nil {
		t.Fatal(err)
	}
	var conflict *RevertConflict
	if _, err := s.Revert(rep.ChangeID, ai); !errors.As(err, &conflict) || conflict.Memory != "m-0a1b2c3d4e5f" || !slices.Equal(conflict.Later, []string{lateOp}) {
		t.Fatalf("%v", err)
	}
}

func TestLate_SavesOver는_저장이_실제로_건드릴_기억을_준다(t *testing.T) {
	s, c := newTestStore(t)
	quote, _ := savedAs(t, s, SaveInput{Kind: KindFact, Title: "같은 제목", Body: "사용자의 글", Scope: ScopeGlobal, Topic: "자리",
		Source: Source{Kind: SourceQuote, Excerpt: "사용자의 말"}, Who: ai})
	seat, _ := savedAs(t, s, lateSave("포트의 값", "본문", "포트"))
	named, _ := savedAs(t, s, lateSave("지목할 값", "본문", "지목"))
	page := lateSave("믿을 수 없는 글", "본문", "포트") // 같은 주제여도 자리를 차지하지 않아 나란히 있다
	page.Source.Trust = TrustUntrusted
	beside, _ := savedAs(t, s, page)
	with := func(in SaveInput, f func(*SaveInput)) SaveInput { f(&in); return in }
	for name, c2 := range map[string]struct {
		in   SaveInput
		want []string
	}{
		"아무것도 아닌 새 기억":      {lateSave("새 제목", "본문", ""), nil},
		"같은 제목":             {lateSave("같은  제목", "다른 글", ""), []string{quote.ID}},
		"같은 주제":             {lateSave("새 제목", "본문", " 포트 "), []string{seat.ID}},
		"같은 주제의 휘발":         {with(lateSave("새 제목", "본문", "포트"), func(in *SaveInput) { in.Retention = RetentionVolatile }), nil},
		"다른 종류 무리":          {with(lateSave("새 제목", "본문", "포트"), func(in *SaveInput) { in.Kind = KindLesson }), nil},
		"믿을 수 없는 출처":        {with(lateSave("새 제목", "본문", "포트"), func(in *SaveInput) { in.Source.Trust = TrustUntrusted }), nil},
		"믿을 수 없는 같은 제목":     {with(lateSave("같은 제목", "다른 글", ""), func(in *SaveInput) { in.Source.Trust = TrustUntrusted }), nil},
		"지목과 주제":            {with(lateSave("새 제목", "본문", "포트"), func(in *SaveInput) { in.Supersedes = []string{named.ID} }), []string{named.ID, seat.ID}},
		"믿는 글이 되는 같은 제목":    {lateSave("믿을 수 없는 글", "새 본문", ""), []string{beside.ID, seat.ID}},
		"여전히 믿을 수 없는 같은 제목": {with(lateSave("믿을 수 없는 글", "새 본문", ""), func(in *SaveInput) { in.Source.Trust = TrustUntrusted }), []string{beside.ID}},
		"붙일 것 없는 출처의 같은 제목": {with(lateSave("믿을 수 없는 글", "새 본문", ""), func(in *SaveInput) { in.Source = Source{Kind: SourceWork} }), []string{beside.ID}},
		"주제를 지은 결정":         {with(lateSave("포트", "본문", ""), func(in *SaveInput) { in.Kind = KindDecision }), nil},
	} {
		t.Run(name, func(t *testing.T) {
			before := dumpOf(t, s, lateTables...)
			got, err := s.SavesOver(c2.in)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got)
			slices.Sort(c2.want)
			if !slices.Equal(got, c2.want) {
				t.Fatalf("%v, 바랐던 것 %v", got, c2.want)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
			// 실제 저장이 건드린 것과 같은지: SavesOver가 준 것만 본 것으로 실어도 갈라지지 않는다.
			all, seen := seenNow(t, s), map[string]Basis{}
			for _, id := range got {
				seen[id] = all[id]
			}
			copied := filepath.Join(t.TempDir(), "copy.db")
			if _, err := s.DB().Exec(`VACUUM INTO ?`, copied); err != nil {
				t.Fatal(err)
			}
			st, err := Open(copied)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", First: true}
			if err := asLate(st, l, c.t, c.t, saveBy(c2.in)); err != nil {
				t.Fatal(err)
			}
			if touched := slices.Sorted(maps.Keys(l.Seen)); !slices.Equal(touched, got) && !(len(touched) == 0 && len(got) == 0) {
				t.Fatalf("저장이 건드린 것 %v, SavesOver %v", touched, got)
			}
		})
	}
}

// 저장의 종류가 늘어도, 실제로 건드린 기억은 모두 SavesOver가 준 것이어야 한다.
func TestLate_SavesOver는_어떤_저장이든_건드린_기억을_모두_품는다(t *testing.T) {
	titles, topics := []string{"사용자의 값", "AI의 값", "믿을 수 없는 값", "휘발 값", "새 값"}, []string{"", "포트", "다른 주제"}
	trusts := []string{"", TrustUntrusted, TrustSystem}
	for _, title := range titles {
		s, c := newTestStore(t)
		owner := lateSave("사용자의 값", "본문", "포트")
		owner.Source, owner.Pin = Source{Kind: SourceQuote, Excerpt: "사용자의 말"}, true
		savedAs(t, s, owner)
		savedAs(t, s, lateSave("AI의 값", "본문", "다른 주제"))
		for _, topic := range topics[1:] {
			in := lateSave("믿을 수 없는 값", "본문 "+topic, topic)
			in.Source.Trust = TrustUntrusted
			savedAs(t, s, in)
		}
		in := lateSave("휘발 값", "본문", "포트")
		in.Retention = RetentionVolatile
		savedAs(t, s, in)
		named, _ := savedAs(t, s, lateSave("지목할 값", "본문", "지목"))
		for _, topic := range topics {
			for _, body := range []string{"", "본문", "새 본문"} {
				for _, trust := range trusts {
					for _, kind := range []string{SourceSession, SourceWork, SourceQuote} {
						for _, retention := range []string{"", RetentionVolatile} {
							for _, names := range [][]string{nil, {named.ID}} {
								in := lateSave(title, body, topic)
								in.Source, in.Retention, in.Supersedes = Source{Kind: kind, Trust: trust}, retention, names
								if kind != SourceWork {
									in.Source.Ref, in.Source.Excerpt = "s", "말"
								}
								got, err := s.SavesOver(in)
								if err != nil {
									t.Fatal(err)
								}
								l := &Late{Op: lateOp, First: true}
								errUndo := errors.New("견주고 되돌린다")
								s.Room = func(int64) error { return errUndo } // 커밋 바로 앞에서 되돌려 DB 하나로 모두 본다
								var touched []string
								err = asLate(s, l, c.t.Add(time.Hour), c.t.Add(time.Hour), func(s *Store) error {
									return s.changeTx(func(tx *sql.Tx) error {
										given, err := in.prepare()
										if err != nil {
											return err
										}
										cs := beginChange(tx)
										defer cs.close(tx)
										_, rep, err := s.saveTx(tx, in, given)
										if err != nil {
											return err
										}
										change, who := in.ledgerChange()
										if err := rep.finish(s, tx, cs, change, who); err != nil {
											return err
										}
										if err := l.run.collect(); err != nil {
											return err
										}
										touched = slices.Clone(l.run.order)
										return nil
									})
								})
								s.Room = nil
								if !errors.Is(err, errUndo) {
									t.Fatalf("%+v: %v", in, err)
								}
								for _, id := range touched {
									if !slices.Contains(got, id) {
										t.Errorf("저장 %q 본문 %q 주제 %q 출처 %s/%s 등급 %q: 건드린 %s가 SavesOver %v에 없다", title, body, topic, kind, retention, trust, mustGet(t, s, id).Title, got)
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

func TestLate_RevertNames는_되돌릴_변경의_기억을_준다(t *testing.T) {
	s, _ := newTestStore(t)
	old, _ := savedAs(t, s, lateSave("옛 값", "본문", "포트"))
	in := lateSave("새 값", "본문", "포트")
	in.Session = "s-1"
	m, rep := savedAs(t, s, in)
	in = lateSave("같은 세션의 다른 값", "본문", "")
	in.Session = "s-1"
	other, _ := savedAs(t, s, in)
	savedAs(t, s, lateSave("다른 세션의 값", "본문", ""))
	// 대체된 기억을 되살린 것을 되돌리면 다시 새 값에 대체된 기억이 된다: 그 새 값도 다룬다
	was, _ := savedAs(t, s, lateSave("옛 사실", "본문", ""))
	in = lateSave("새 사실", "본문", "")
	in.Supersedes = []string{was.ID}
	now, _ := savedAs(t, s, in)
	back, err := s.RestoreVersion(was.ID, 1, Who{Actor: ActorUser})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		change, session string
		want            []string
	}{{rep.ChangeID, "", []string{old.ID, m.ID}}, {"", "s-1", []string{old.ID, m.ID, other.ID}}, {"", "s-2", nil},
		{back.ChangeID, "", []string{was.ID, now.ID}}} {
		got, err := s.RevertNames(c.change, c.session)
		slices.Sort(got)
		slices.Sort(c.want)
		if err != nil || !slices.Equal(got, c.want) {
			t.Fatalf("%q %q: %v %v, 바랐던 것 %v", c.change, c.session, got, err, c.want)
		}
	}
	if _, err := s.RevertNames("l-0a1b2c3d4e5f", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestLate_onceTx는_op_확인과_적기만_한다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("기억", "본문", ""))
	rename := func(tx *sql.Tx, id string) error {
		m, err := getTx(tx, id)
		if err != nil {
			return err
		}
		m.Title, m.Version = "정리가 고친 제목", m.Version+1
		return writeTx(tx, m, "update", "", m.UpdatedAt)
	}
	runs := 0
	once := func(s *Store) error {
		return s.onceTx(func(tx *sql.Tx) error {
			runs++
			cs := beginChange(tx)
			defer cs.close(tx)
			if err := rename(tx, m.ID); err != nil {
				return err
			}
			_, err := s.finishChangeTx(tx, cs, Change{Kind: ChangeUpdate}, ai)
			return err
		})
	}
	// 바탕을 하나도 싣지 않아도 견주지 않는다.
	for _, want := range []string{LateApplied, LateAlready} {
		l := &Late{Op: lateOp}
		if err := asLate(s, l, c.t, c.t, once); err != nil || l.Outcome != want {
			t.Fatalf("%q %v", l.Outcome, err)
		}
	}
	if _, err := s.LedgerEntry(lateOp); err != nil || runs != 1 {
		t.Fatalf("돈 횟수 %d, 원장 %v", runs, err)
	}
	// 아무것도 하지 않은 것도 op는 남는다.
	nothing := func(s *Store) error { return s.onceTx(func(*sql.Tx) error { return nil }) }
	for _, want := range []string{LateApplied, LateAlready} {
		l := &Late{Op: "l-000000000002"}
		if err := asLate(s, l, c.t, c.t, nothing); err != nil || l.Outcome != want {
			t.Fatalf("%q %v", l.Outcome, err)
		}
	}
}

func TestIdem_정리는_op의_줄만_남기고_부른_쪽의_키를_지운다(t *testing.T) {
	s, c := newTestStore(t)
	savedAs(t, s, idemSave("기억", "op:부른 쪽의 키", "h1"))
	if err := asLate(s, &Late{Op: lateOp}, c.t, c.t, saveBy(lateSave("늦은 기억", "본문", ""))); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.AddDate(0, 0, 40)
	if n, err := s.PruneSaveRequests(SaveRequestDays); err != nil || n != 1 {
		t.Fatalf("지운 줄 %d %v", n, err)
	}
	if _, ok := saveRequestOf(t, s, "op:"+lateOp); !ok {
		t.Fatal("op의 줄을 지웠다")
	}
}

func TestOpLine_같은_op와_줄이면_늘_같은_id다(t *testing.T) {
	a := OpLine(lateOp, "l-000000000001")
	if a != OpLine(lateOp, "l-000000000001") || a == OpLine(lateOp, "l-000000000002") || a == OpLine("l-000000000003", "l-000000000001") {
		t.Fatal(a)
	}
	if len(a) != 14 || !strings.HasPrefix(a, "l-") || strings.Trim(a[2:], "0123456789abcdef") != "" {
		t.Fatalf("꼴 %q", a)
	}
}

func TestMadeAt_쓴_때는_보낸_때와의_차이로_구한다(t *testing.T) {
	const hour = int64(time.Hour / time.Millisecond)
	const now = 1_000 * hour
	at := func(ats ...int64) map[string]Basis {
		m := map[string]Basis{}
		for i, v := range ats {
			m[fmt.Sprint(i)] = Basis{At: v}
		}
		return m
	}
	for name, c := range map[string]struct {
		sent, made int64
		seen       map[string]Basis
		want       int64
	}{
		"시계가 맞는 컴퓨터":        {now, now - 2*hour, nil, now - 2*hour},
		"세 시간 빠른 시계":        {now + 3*hour, now + hour, nil, now - 2*hour},
		"세 시간 느린 시계":        {now - 3*hour, now - 5*hour, nil, now - 2*hour},
		"바로 보낸 것":           {now, now, nil, now},
		"보낸 때가 쓴 때보다 이르다":   {now, now + 5*hour, nil, now},
		"바탕의 고친 때보다 이르지 않다": {now, now - 5*hour, at(now-9*hour, now-hour, now-7*hour), now - hour},
		"바탕이 더 이르면 그대로다":    {now, now - 5*hour, at(now - 9*hour), now - 5*hour},
		"보내지 않은 새 기억의 바탕":   {now, now - 5*hour, at(0), now - 5*hour},
		"느린 시계가 받은 기억":      {now, now, at(now + hour), now + hour},
		"말이 안 되는 차이":        {now, -now, nil, 0},
	} {
		if got := MadeAt(now, c.sent, c.made, c.seen); got != c.want {
			t.Errorf("%s: %d, 바랐던 것 %d", name, got, c.want)
		}
	}
}

// 요청마다 전송에 걸린 시간이 다르다: 먼저 쓴 것이 늦게 닿으면 그 때는 다음 쓰기보다 뒤로 계산된다. 한 연결은 쓴 차례대로 보내므로
// 같은 기억에 남긴 앞 쓰기보다 늘 뒤다.
func TestLate_한_연결의_쓰기는_전송이_늦어도_앞_쓰기보다_뒤에_쓴_것이다(t *testing.T) {
	s, c := newTestStore(t)
	start := c.t
	mine, other := Who{Actor: ActorAI, Connection: "dev:c-1"}, Who{Actor: ActorAI, Connection: "dev:c-2"}
	if err := asLate(s, &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f"}, start.Add(2*time.Second), start.Add(2*time.Second), func(s *Store) error {
		in := lateSave("기억", "본문", "")
		in.Who = mine
		_, _, err := s.SaveWith(in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ms := func(d time.Duration) int64 { return start.Add(d).UnixMilli() }
	about := func(ids ...string) *Late {
		l := &Late{Op: "l-000000000002", Seen: map[string]Basis{}, Made: ms(time.Second)}
		for _, id := range ids {
			l.Seen[id] = Basis{}
		}
		return l
	}
	seenAt := func(at int64) *Late {
		l := about("m-0a1b2c3d4e5f")
		l.Seen["m-0a1b2c3d4e5f"] = Basis{At: at}
		return l
	}
	inMine := &Late{Op: "l-000000000002", Mine: map[string]Content{"m-0a1b2c3d4e5f": {}}, Made: ms(time.Second)}
	for name, x := range map[string]struct {
		who       Who
		now, sent time.Duration
		l         *Late
		want      int64
	}{
		"앞 쓰기보다 이르게 나온 때":       {mine, 3 * time.Second, 3 * time.Second, about("m-0a1b2c3d4e5f"), ms(2*time.Second) + 1},
		"결과에만 있는 기억":            {mine, 3 * time.Second, 3 * time.Second, inMine, ms(2*time.Second) + 1},
		"이미 뒤인 때는 그대로다":         {mine, 9 * time.Second, 2 * time.Second, about("m-0a1b2c3d4e5f"), ms(8 * time.Second)},
		"다른 기억의 앞 쓰기는 상관없다":     {mine, 3 * time.Second, 3 * time.Second, about("m-000000000009"), ms(time.Second)},
		"다른 연결의 앞 쓰기는 상관없다":     {other, 3 * time.Second, 3 * time.Second, about("m-0a1b2c3d4e5f"), ms(time.Second)},
		"서버의 시계가 뒤로 갔다":         {mine, time.Second, time.Second, about("m-0a1b2c3d4e5f"), ms(2*time.Second) + 1},
		"앞 쓰기와 같은 밀리초에 왔다":      {mine, 2 * time.Second, 2 * time.Second, about("m-0a1b2c3d4e5f"), ms(2*time.Second) + 1},
		"바탕의 고친 때가 서버의 지금보다 뒤다": {mine, 3 * time.Second, 3 * time.Second, seenAt(ms(time.Hour)), ms(3 * time.Second)},
		"바탕의 고친 때를 모른다":         {other, 3 * time.Second, 3 * time.Second, seenAt(0), ms(time.Second)},
	} {
		c.t = start.Add(x.now)
		got, err := s.LateAt(x.who.Connection, ms(x.sent), x.l)
		if err != nil || got != x.want {
			t.Errorf("%s: %d %v, 바랐던 것 %d", name, got-ms(0), err, x.want-ms(0))
		}
	}
}

func TestFault_DB의_오류만_서버의_탓이다(t *testing.T) {
	s, _ := newTestStore(t)
	other, err := sql.Open("sqlite", s.Path()+"?_pragma=busy_timeout(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, busy := other.Exec(`UPDATE meta SET value=value`)
	_, table := other.Exec(`SELECT * FROM 없는_표`)
	_, file := os.Open(filepath.Join(t.TempDir(), "없음"))
	for name, err := range map[string]error{"잠금": busy, "표": table, "파일": file, "끝난 트랜잭션": sql.ErrTxDone, "줄": sql.ErrNoRows} {
		if err == nil || Fault(fmt.Errorf("기억의 글: %w", err)) == nil || strings.Contains(Fault(fmt.Errorf("기억의 글: %w", err)).Error(), "기억의 글") {
			t.Errorf("%s: %v → %v", name, err, Fault(err))
		}
	}
	for _, err := range []error{nil, ErrInvalid, ErrNotFound, ErrNotAllowed, ErrCoreFull, ErrForgotten, ErrLedgerForgotten, ErrIdempotencyConflict,
		ErrVersionConflict, ErrUnseen, &RejectError{}, errors.New("도구가 준 글")} {
		if got := Fault(err); got != nil {
			t.Errorf("%v는 거절이다: %v", err, got)
		}
	}
}
