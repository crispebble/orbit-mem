package memory

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 한 글을 여러 줄이 말했어도 갈라짐은 하나다: 한 번 닫으면 어느 줄의 표시도 다시 열리지 않고, 닫은 것을 되돌려야만 열린다.
func TestSplit_닫은_갈라짐은_그_글을_말한_줄이_여럿이어도_다시_열리지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	ours := "포트는 8080이다. 시간 제한은 30초다"
	learn := func(it LearnItem) func(*testing.T, *Store, string) string {
		return func(t *testing.T, s *Store, mark string) string {
			it.Kind, it.MemoryID, it.Split = LearnResolve, oldID, mark
			got, _ := applyLearn(t, s, learnRoomy(), it)
			wantResult(t, got[0], true, "")
			return got[0].LedgerIDs[0]
		}
	}
	closes := map[string]func(*testing.T, *Store, string) string{
		"합침":    learn(LearnItem{Body: "포트는 9090이다. 시간 제한은 30초다"}),
		"그대로 둠": learn(LearnItem{Keep: true}),
		"사람이 닫음": func(t *testing.T, s *Store, mark string) string {
			must(t, s.ResolveFlag(mark, resolutionDismissed, Who{Actor: ActorUser}))
			return ""
		},
	}
	for who, pcs := range map[string][]int{"한 컴퓨터": {0, 0, 1}, "두 컴퓨터": {0, 1, 2}} {
		for how, closing := range closes {
			for _, order := range orders(1, 1, 1) {
				if pcs[0] == pcs[1] && slices.Index(order, 0) > slices.Index(order, 1) {
					continue
				}
				t.Run(who+"/"+how+"/"+orderName(order), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, oldID, fact("기억", "포트는 8080이다", ""))
					w := goOffline(t, s, c, 3)
					var ops []*offlineWrite
					for i, body := range []string{ours, ours, "포트는 9090이다"} {
						ops = append(ops, w.pcs[pcs[i]].writes(h10+time.Duration(i)*time.Hour, "", []string{oldID}, bodyEdit(oldID, body)))
					}
					c.t = c.t.Add(24 * time.Hour)
					for _, i := range order {
						w.mustSend(ops[i])
					}
					open, err := s.OpenSplits(nil)
					must(t, err)
					if len(open[oldID]) != 1 {
						t.Fatalf("닫기 전 표시 %v", lostTexts(t, s))
					}
					line := closing(t, s, open[oldID][0].ID)
					if got := lostTexts(t, s); len(got) != 0 {
						t.Errorf("닫은 뒤 표시 %q %v", got, flagRows(t, s))
					}
					soundStore(t, s)
					if line == "" {
						doing(t, s, func(s *Store) error {
							_, _, err := s.UpdateWith(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Who: ai})
							return err
						})
						if got := lostTexts(t, s); len(got) != 0 {
							t.Errorf("태그를 고친 뒤 표시 %q", got)
						}
						return
					}
					_, err = s.Revert(line, ai)
					must(t, err)
					if got := lostTexts(t, s); len(got) != 1 {
						t.Errorf("닫은 것을 되돌린 뒤 표시 %q", got)
					}
				})
			}
		}
	}
}

// 지나간 줄은 그 앞의 줄이 살아 있는 동안 적지 않는다.
func TestSplit_표시의_크기는_그_뒤에_고친_횟수와_상관없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, c := newTestStore(t)
	mark := splitWithin(t, s)
	got, _ := applyLearn(t, s, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Body: "포트는 9090이다. 시간 제한은 30초다"})
	wantResult(t, got[0], true, "")
	for _, q := range []string{`CREATE TEMP TABLE written(id TEXT)`,
		`CREATE TEMP TRIGGER count_written AFTER UPDATE ON audit_flags BEGIN INSERT INTO written VALUES(NEW.id); END`} {
		_, err := s.db.Exec(q)
		must(t, err)
	}
	written := func() (n int) {
		must(t, s.db.QueryRow(`SELECT COUNT(*) FROM written`).Scan(&n))
		return n
	}
	var at10 map[string][4]string
	var before int
	for i := range 200 {
		c.t = c.t.Add(time.Minute)
		doing(t, s, bodyEdit(oldID, fmt.Sprintf("포트는 %d이다", i)))
		if i == 9 {
			at10, before = flagRows(t, s), written()
		}
	}
	if now := flagRows(t, s); fmt.Sprint(now) != fmt.Sprint(at10) {
		t.Errorf("10번 고친 뒤 %v\n200번 고친 뒤 %v", at10, now)
	}
	if now := written(); now != before {
		t.Errorf("표시를 %d번 다시 썼다", now-before)
	}
}
