package memory

// 저장과 고침은 커밋했으면 그 뒤에 딸린 일(어긋남 쌍 풀기, 표시 달기와 닫기)도 끝나 있고, 커밋하지 못했으면 아무것도 남지 않는다.
// 딸린 일은 규칙이 막으면 그것만 빠지고, DB가 실패하면 저장까지 되돌린다.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// besideKinds는 딸린 일이 있는 쓰기들이다. done은 그 일이 되었는지 본다.
var besideKinds = map[string]func(t *testing.T, s *Store) (run func(*Store) error, done func(t *testing.T, s *Store)){
	"사용자 말이 붙은 저장": func(t *testing.T, s *Store) (func(*Store) error, func(*testing.T, *Store)) {
		neu, old := openPair(t, s)
		return saveBy(quoteAgain(neu)), func(t *testing.T, s *Store) { settledFor(t, s, neu, old) }
	},
	"사용자 말이 붙은 고침": func(t *testing.T, s *Store) (func(*Store) error, func(*testing.T, *Store)) {
		neu, old := openPair(t, s)
		return updateBy(quoteEdit(neu)), func(t *testing.T, s *Store) { settledFor(t, s, neu, old) }
	},
	"어긋남을 다는 저장": func(t *testing.T, s *Store) (func(*Store) error, func(*testing.T, *Store)) {
		rule, _ := savedAs(t, s, lateSave("어긋날 규칙", "본문", ""))
		in := lateSave("어긋나는 사실", "본문", "")
		in.ConflictsWith = []string{rule.ID}
		return saveBy(in), func(t *testing.T, s *Store) {
			if flags, err := s.OpenFlags(); err != nil || len(flags) != 1 || flags[0].OtherID != rule.ID {
				t.Fatalf("표시 %+v %v", flags, err)
			}
		}
	},
	"대체하는 저장": func(t *testing.T, s *Store) (func(*Store) error, func(*testing.T, *Store)) {
		neu, old := openPair(t, s)
		return saveBy(lateSave("더 새로운 값", "본문", neu.Topic)), func(t *testing.T, s *Store) { closedAs(t, s, neu, old, StateSuperseded) }
	},
	"대체하는 고침": func(t *testing.T, s *Store) (func(*Store) error, func(*testing.T, *Store)) {
		neu, old := openPair(t, s)
		m, _ := savedAs(t, s, lateSave("옮겨 올 값", "본문", "다른 주제"))
		return updateBy(UpdateInput{ID: m.ID, Topic: &neu.Topic}), func(t *testing.T, s *Store) { closedAs(t, s, neu, old, StateSuperseded) }
	},
	"치우는 고침": func(t *testing.T, s *Store) (func(*Store) error, func(*testing.T, *Store)) {
		neu, old := openPair(t, s)
		state := StateRemoved
		return updateBy(UpdateInput{ID: neu.ID, State: &state, Action: "remove"}), func(t *testing.T, s *Store) { closedAs(t, s, neu, old, StateRemoved) }
	},
}

func closedAs(t *testing.T, s *Store, neu, old Memory, resolution string) {
	t.Helper()
	if at, res, ok := flagOf(t, s, neu.ID, old.ID); !ok || at == 0 || res != resolution {
		t.Fatalf("표시 %d %q %v, 바랐던 것 %q", at, res, ok, resolution)
	}
}

// settledFor는 사용자의 말이 neu를 고른 뒤의 모습이다: 옛 쪽은 대체되고 핵심 자리는 넘어가고 표시는 닫힌다.
func settledFor(t *testing.T, s *Store, neu, old Memory) {
	t.Helper()
	closedAs(t, s, neu, old, "user_words")
	if o, n := mustGet(t, s, old.ID), mustGet(t, s, neu.ID); o.State != StateSuperseded || o.SupersededBy != neu.ID || n.State != StateCurrent || !n.Pinned {
		t.Fatalf("옛 쪽 %s → %s, 새 쪽 %s 핵심 %v", o.State, o.SupersededBy, n.State, n.Pinned)
	}
}

func TestSaveUpdate_커밋하는_순간에_딸린_일도_끝나_있다(t *testing.T) {
	for name, setup := range besideKinds {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			run, done := setup(t, s)
			var at []map[string][]string
			s.commitStep = func(tx *sql.Tx) error { at = append(at, dumpBy(t, tx, lateTables...)); return nil }
			if err := run(s); err != nil {
				t.Fatal(err)
			}
			if len(at) != 1 {
				t.Errorf("커밋 %d번", len(at))
			}
			sameDump(t, at[0], dumpOf(t, s, lateTables...))
			done(t, s)
		})
	}
}

func TestSaveUpdate_커밋하지_못하면_딸린_일까지_남지_않는다(t *testing.T) {
	stopped := errors.New("커밋 직전에 멈춤")
	for name, setup := range besideKinds {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			run, done := setup(t, s)
			before := dumpOf(t, s, lateTables...)
			s.commitStep = func(*sql.Tx) error { return stopped }
			if err := run(s); !errors.Is(err, stopped) {
				t.Fatal(err)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
			s.commitStep = nil
			if err := run(s); err != nil {
				t.Fatal(err)
			}
			done(t, s)
		})
	}
}

// DB가 딸린 일을 적지 못했는데 저장됐다고 답하면, 다시 온 쓰기는 이미 적용된 것이라 그 일이 영영 빠진다.
func TestSaveUpdate_딸린_일에서_DB가_실패하면_모두_되돌린다(t *testing.T) {
	for name, setup := range besideKinds {
		for _, broken := range []string{"BEFORE INSERT ON audit_flags", "BEFORE UPDATE ON audit_flags"} {
			t.Run(name+"/"+broken, func(t *testing.T) {
				s, c := newTestStore(t)
				run, _ := setup(t, s)
				if strings.Contains(broken, "INSERT") != (name == "어긋남을 다는 저장") {
					t.Skip("이 쓰기가 표시에 하지 않는 일")
				}
				if _, err := s.DB().Exec(`CREATE TRIGGER broken ` + broken + ` BEGIN SELECT RAISE(ABORT,'디스크 오류'); END`); err != nil {
					t.Fatal(err)
				}
				before := dumpOf(t, s, lateTables...)
				l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: seenNow(t, s)}
				if err := asLate(s, l, c.t, c.t, run); err == nil || l.Outcome != "" {
					t.Errorf("늦은 쓰기: 실패를 삼켰다: %q", l.Outcome)
				}
				sameDump(t, before, dumpOf(t, s, lateTables...))
				if err := run(s); err == nil || !strings.Contains(err.Error(), "디스크 오류") {
					t.Errorf("실패를 삼켰다: %v", err)
				}
				sameDump(t, before, dumpOf(t, s, lateTables...))
			})
		}
	}
}

// 쌍을 푸는 대체 자체가 실패해도 같다. 원장의 둘째 줄이 그 대체다.
func TestSaveUpdate_쌍을_푸는_대체에서_DB가_실패하면_모두_되돌린다(t *testing.T) {
	s, _ := newTestStore(t)
	neu, _ := openPair(t, s)
	if _, err := s.DB().Exec(`CREATE TRIGGER broken BEFORE INSERT ON ledger WHEN NEW.proposal_kind='supersede' BEGIN SELECT RAISE(ABORT,'디스크 오류'); END`); err != nil {
		t.Fatal(err)
	}
	before := dumpOf(t, s, lateTables...)
	if err := saveBy(quoteAgain(neu))(s); err == nil {
		t.Error("실패를 삼켰다")
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
}

// refuseNth는 n번째로 물을 때만 자리가 없다고 하는 Room이다. 물은 크기를 asked에 적는다.
func refuseNth(n int, asked *[]int64) func(int64) error {
	return func(used int64) error {
		if *asked = append(*asked, used); len(*asked) == n {
			return errNoRoom
		}
		return nil
	}
}

func TestSettle_대체할_자리가_없으면_저장은_되고_쌍은_열린_채_남는다(t *testing.T) {
	for name, run := range map[string]func(neu Memory) func(*Store) error{
		"저장": func(neu Memory) func(*Store) error { return saveBy(quoteAgain(neu)) },
		"고침": func(neu Memory) func(*Store) error { return updateBy(quoteEdit(neu)) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			neu, old := openPair(t, s)
			lines := countRows(t, s, "ledger")
			var asked []int64
			s.Room = refuseNth(2, &asked) // 처음은 저장, 다음이 옛 쪽의 대체다
			if err := run(neu)(s); err != nil || len(asked) != 2 {
				t.Fatalf("물음 %d번, %v", len(asked), err)
			}
			if at, res, _ := flagOf(t, s, neu.ID, old.ID); at != 0 || res != "" {
				t.Fatalf("막힌 쌍을 닫았다: %d %q", at, res)
			}
			if o := mustGet(t, s, old.ID); o.State != StateCurrent || !o.Pinned || len(o.Sources) != len(old.Sources) {
				t.Fatalf("막힌 대체의 일부가 남았다: %+v", o)
			}
			if m := mustGet(t, s, neu.ID); len(m.Sources) != 2 || countRows(t, s, "ledger") != lines+1 {
				t.Fatalf("저장이 남지 않았다: 출처 %d, 원장 %d → %d", len(m.Sources), lines, countRows(t, s, "ledger"))
			}
		})
	}
}

func TestSettle_이긴_쪽이_핵심에_들지_못하면_내려온_기억을_알린다(t *testing.T) {
	s, _ := newTestStore(t)
	neu, old := openPair(t, s)
	long := strings.Repeat("가", CoreLimit(ScopeGlobal))
	if _, _, err := s.UpdateWith(UpdateInput{ID: neu.ID, Body: &long}); err != nil {
		t.Fatal(err)
	}
	in := quoteAgain(neu)
	in.Body = long
	m, rep := mustSave(t, s, in)
	if o := mustGet(t, s, old.ID); m.ID != neu.ID || o.SupersededBy != neu.ID || m.Pinned || rep.Unpinned != old.ID {
		t.Fatalf("이긴 쪽 핵심 %v, 내려온 기억 %q, 옛 쪽 → %s", m.Pinned, rep.Unpinned, o.SupersededBy)
	}
}

func TestRoom_표시가_여유를_넘으면_표시만_빠지고_저장은_된다(t *testing.T) {
	s, _ := newTestStore(t)
	rule, _ := savedAs(t, s, lateSave("어긋날 규칙", "본문", ""))
	other, _ := savedAs(t, s, lateSave("어긋날 다른 규칙", "본문", ""))
	in := lateSave("어긋나는 사실", "본문", "")
	in.ConflictsWith = []string{rule.ID, other.ID}
	var asked []int64
	s.Room = refuseNth(2, &asked)
	m, _ := savedAs(t, s, in)
	flags, err := s.OpenFlags()
	if err != nil || len(flags) != 1 || flags[0].MemoryID != m.ID || flags[0].OtherID != other.ID {
		t.Fatalf("표시 %+v %v", flags, err)
	}
	if len(asked) != 3 || asked[1] > asked[0]-markSlack+16<<10 || asked[2] > asked[0]-markSlack+16<<10 {
		t.Fatalf("표시는 여유를 빼고 물어야 한다: %v", asked)
	}
}

func TestLate_딸린_일의_원장_줄과_표시에도_정해진_id와_때가_적힌다(t *testing.T) {
	for _, name := range []string{"사용자 말이 붙은 저장", "사용자 말이 붙은 고침"} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			run, done := besideKinds[name](t, s)
			made, recorded := c.t.Add(time.Hour), c.t.AddDate(0, 0, 3)
			l := &Late{Op: lateOp, Seen: seenNow(t, s)}
			if err := asLate(s, l, made, recorded, run); err != nil {
				t.Fatal(err)
			}
			done(t, s)
			for id, kind := range map[string]string{lateOp: "", OpLine(lateOp, "2"): ChangeSupersede} {
				e, err := s.LedgerEntry(id)
				if err != nil || e.At != recorded.UnixMilli() || e.Notes[NoteMade] != float64(made.UnixMilli()) {
					t.Fatalf("%s: %+v %v", id, e, err)
				}
				if kind != "" && (e.ProposalKind != kind || e.Notes[NoteOp] != lateOp) {
					t.Fatalf("%s: %s %v", id, e.ProposalKind, e.Notes)
				}
				if !slices.Contains(l.Touched, id) {
					t.Fatalf("Touched에 %s가 없다: %v", id, l.Touched)
				}
			}
			var at int64
			if err := s.DB().QueryRow(`SELECT resolved_at FROM audit_flags`).Scan(&at); err != nil || at != recorded.UnixMilli() {
				t.Fatalf("닫은 때 %d, 서버의 지금 %d, %v", at, recorded.UnixMilli(), err)
			}
		})
	}
}

// 규칙이 막아 되돌린 걸음은 원장의 차례에서도 빠져야 한다: 아니면 다음 줄의 id가 다른 DB와 달라진다.
func TestLate_막힌_걸음은_다음_줄의_id를_밀지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	neu, old := openPair(t, s)
	second, _ := savedAs(t, s, lateSave("다른 옛 값", "본문", "다른 주제"))
	l := &Late{Op: lateOp, Seen: seenNow(t, s)}
	err := asLate(s, l, c.t, c.t, func(s *Store) error {
		return s.changeThenTx(func(*sql.Tx) error { return nil }, func(tx *sql.Tx) error {
			replace := func(id string, end error) error {
				done, err := s.besideTx(tx, func() error {
					if _, err := s.supersedeChangeTx(tx, id, neu.ID, "까닭", ai); err != nil {
						return err
					}
					return end
				})
				if done != (end == nil) {
					t.Errorf("%s: %v %v", id, done, err)
				}
				return err
			}
			return cmp.Or(replace(old.ID, ErrUntrusted), replace(second.ID, nil))
		}, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if e, err := s.LedgerEntry(lateOp); err != nil || !slices.Contains(e.Targets, second.ID) {
		t.Fatalf("%+v %v", e, err)
	}
	if o := mustGet(t, s, old.ID); o.State != StateCurrent || slices.Contains(l.Touched, old.ID) {
		t.Fatalf("막힌 걸음의 기억 %s, 건드린 것 %v", o.State, l.Touched)
	}
}

// 쌍이 둘 이상이면 표시한 차례가 원장 줄의 id를 정한다. DB가 정하지 않은 차례는 버전과 통계에 따라 달라질 수 있어 일부러 뒤집는다.
func TestLate_쌍은_표시한_차례로_풀린다(t *testing.T) {
	s, c := newTestStore(t)
	neu, old := openPair(t, s)
	lesson := lateSave("같은 주제의 옛 교훈", "본문", neu.Topic)
	lesson.Kind = KindLesson
	second, _ := savedAs(t, s, lesson)
	if _, err := s.FlagConflict(neu.ID, second.ID, "", ai); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`PRAGMA reverse_unordered_selects=ON`); err != nil {
		t.Fatal(err)
	}
	if err := asLate(s, &Late{Op: lateOp, Seen: seenNow(t, s)}, c.t, c.t, saveBy(quoteAgain(neu))); err != nil {
		t.Fatal(err)
	}
	for n, id := range map[string]string{"2": old.ID, "3": second.ID} {
		if e, err := s.LedgerEntry(OpLine(lateOp, n)); err != nil || !slices.Contains(e.Targets, id) {
			t.Errorf("%s째 줄 %v %v, 바랐던 것 %s", n, e.Targets, err, id)
		}
	}
}

// 딸린 일만 빼고 적으면 보낸 쪽의 결과와 어긋나 까닭을 모르는 unseen이 되거나, 자리가 나도 그 일이 다시 오지 않는다. 자리 오류로
// 답하면 같은 op로 다시 보내 본 대로 모두 적힌다.
func TestLate_딸린_일의_자리가_모자라면_아무것도_남기지_않고_자리_오류로_답한다(t *testing.T) {
	marks := func(neu Memory) SaveInput {
		in := lateSave("또 어긋나는 사실", "본문", "")
		in.ConflictsWith = []string{neu.ID}
		return in
	}
	for name, c := range map[string]struct {
		run  func(neu Memory) func(*Store) error
		done func(t *testing.T, s *Store, neu, old Memory)
	}{
		"저장의 대체": {func(neu Memory) func(*Store) error { return saveBy(quoteAgain(neu)) }, settledFor},
		"고침의 대체": {func(neu Memory) func(*Store) error { return updateBy(quoteEdit(neu)) }, settledFor},
		"표시": {func(neu Memory) func(*Store) error { return saveBy(marks(neu)) }, func(t *testing.T, s *Store, neu, _ Memory) {
			if _, _, ok := flagOf(t, s, "m-0a1b2c3d4e5f", neu.ID); !ok {
				t.Fatal("표시가 없다")
			}
		}},
	} {
		for _, mine := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/결과 %v", name, mine), func(t *testing.T) {
				s, clk := newTestStore(t)
				neu, old := openPair(t, s)
				run := c.run(neu)
				l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Seen: seenNow(t, s)}
				if mine {
					first := &Late{Op: lateOp, Memory: l.Memory, First: true}
					if err := asLate(copyOf(t, s, clk), first, clk.t, clk.t, run); err != nil {
						t.Fatal(err)
					}
					l.Mine = first.Mine
				}
				before := dumpOf(t, s, lateTables...)
				for range 2 {
					var asked []int64
					s.Room = refuseNth(2, &asked)
					if err := asLate(s, l, clk.t, clk.t, run); err != errNoRoom || l.Outcome != "" {
						t.Fatalf("%q %v", l.Outcome, err)
					}
					sameDump(t, before, dumpOf(t, s, lateTables...))
				}
				s.Room = nil
				if err := asLate(s, l, clk.t, clk.t, run); err != nil || l.Outcome != LateApplied {
					t.Fatalf("자리가 난 뒤: %q %v", l.Outcome, err)
				}
				c.done(t, s, neu, old)
			})
		}
	}
}

func TestLate_본_적_없는_기억을_어긋남_쌍으로_밀어내면_unseen이다(t *testing.T) {
	for name, run := range map[string]func(neu Memory) func(*Store) error{
		"저장": func(neu Memory) func(*Store) error { return saveBy(quoteAgain(neu)) },
		"고침": func(neu Memory) func(*Store) error { return updateBy(quoteEdit(neu)) },
	} {
		t.Run(name+"/결과 false", func(t *testing.T) {
			s, c := newTestStore(t)
			neu, old := openPair(t, s)
			seen := seenNow(t, s)
			delete(seen, old.ID)
			unseenWritesNothing(t, s, c, seen, false, run(neu))
			l := &Late{Op: lateOp, First: true, Named: []string{neu.ID}}
			if err := asLate(s, l, c.t, c.t, run(neu)); err != nil {
				t.Fatal(err)
			}
			if b, ok := l.Seen[old.ID]; !ok || b.State != StateCurrent || !b.Pinned || l.Mine[old.ID].State != StateSuperseded || l.Mine[neu.ID].Pinned != true || !slices.Contains(l.Touched, old.ID) {
				t.Fatalf("바탕 %+v 결과 %+v 건드린 것 %v", l.Seen, l.Mine, l.Touched)
			}
		})
		t.Run(name+"/결과 true", func(t *testing.T) {
			s, c := newTestStore(t)
			neu, old := openPair(t, s)
			first := &Late{Op: lateOp, First: true, Named: []string{neu.ID}}
			if err := asLate(copyOf(t, s, c), first, c.t, c.t, run(neu)); err != nil {
				t.Fatal(err)
			}
			// 쌍이 끊긴 뒤에 생겨 그 컴퓨터는 상대를 모른다. 결과를 실었으면 적되, 딸린 일이 밀어낸 기억의 글에 표시를 단다.
			delete(first.Seen, old.ID)
			delete(first.Mine, old.ID)
			mine := first.Mine[neu.ID]
			mine.Pinned = false
			first.Mine[neu.ID] = mine
			l := &Late{Op: lateOp, Seen: first.Seen, Mine: first.Mine}
			if err := asLate(s, l, c.t, c.t, run(neu)); err != nil || l.Outcome != LateSplit {
				t.Fatalf("%q %v", l.Outcome, err)
			}
			if open, err := s.OpenSplits(nil); err != nil || len(open[neu.ID]) != 1 || open[neu.ID][0].Lost.Title != old.Title {
				t.Fatalf("%+v %v", open, err)
			}
			stateIs(old.ID, StateSuperseded, neu.ID)(t, s)
			soundStore(t, s)
		})
	}
}

// 자리가 없다는 거절은 나중에 다시 보낼 것이고 unseen은 지금 견줄 것이다. 본 적 없는 기억을 건드렸으면 자리가 나도 그대로 적을 수 없다.
func TestLate_자리가_없어도_본_적_없는_기억을_먼저_말한다(t *testing.T) {
	s, c := newTestStore(t)
	seen := seenNow(t, s)
	savedAs(t, s, lateSave("남의 새 기억", "본문", "포트"))
	s.Room = upTo(1)
	unseenWritesNothing(t, s, c, seen, false, saveBy(lateSave("내 새 기억", "본문", "포트")))
}

// op만 남기는 쓰기도 줄이 는다: 묻지 않으면 찬 계정이 끝없이 는다.
func TestLate_op만_적는_쓰기도_자리를_묻는다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := savedAs(t, s, lateSave("그대로인 기억", "본문", ""))
	s.Room = upTo(1)
	before := dumpOf(t, s, lateTables...)
	l := &Late{Op: lateOp, Seen: seenNow(t, s)}
	if err := asLate(s, l, c.t, c.t, updateBy(UpdateInput{ID: m.ID, Body: &m.Body})); !errors.Is(err, errNoRoom) {
		t.Fatalf("%q %v", l.Outcome, err)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
}

func TestLate_SavesOver는_사용자_말이_풀_쌍의_다른_쪽도_준다(t *testing.T) {
	s, _ := newTestStore(t)
	neu, old := openPair(t, s)
	both := []string{neu.ID, old.ID}
	slices.Sort(both)
	for name, c := range map[string]struct {
		in      SaveInput
		guarded bool
		want    []string
	}{
		"사용자 말":       {quoteAgain(neu), false, both},
		"사용자 말이 아닌 것": {lateSave(neu.Title, neu.Body, neu.Topic), false, []string{neu.ID}},
		"앱의 저장":       {quoteAgain(neu), true, []string{neu.ID}},
	} {
		s.Guarded = c.guarded
		got, err := s.SavesOver(c.in)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v %v, 바랐던 것 %v", name, got, err, c.want)
		}
	}
}

func TestRefused_규칙이_막은_것만_곁의_일을_건너뛰게_한다(t *testing.T) {
	for _, err := range []error{ErrInvalid, ErrNotFound, ErrNotAllowed, ErrUntrusted, ErrKeepCore, ErrKeepTools, ErrSeatTaken,
		&CoreFullError{Layer: ScopeGlobal}, noRoom{errNoRoom}, fmt.Errorf("감싼 것: %w", ErrUntrusted)} {
		if !refused(err) {
			t.Errorf("%v는 규칙이 막은 것이다", err)
		}
	}
	for _, err := range []error{nil, sql.ErrTxDone, sql.ErrConnDone, sql.ErrNoRows, context.Canceled, context.DeadlineExceeded, errors.New("database is locked"), errNoRoom, ErrUnseen} {
		if refused(err) {
			t.Errorf("%v를 삼킨다", err)
		}
	}
}
