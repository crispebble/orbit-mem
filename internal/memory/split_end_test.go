package memory

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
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

// 합친 것을 되돌려도 표시에 적는 것은 그 뒤에 고친 횟수와 상관없고, 그 뒤의 늦은 쓰기가 이력을 훑는 것은 한 번이다. 읽은 줄은 세지 못하므로
// 메모리를 잡은 횟수로 본다: 줄 하나를 읽을 때마다 잡는다.
func TestSplit_합침을_되돌린_뒤에도_표시의_크기와_읽는_양이_고친_횟수의_제곱으로_늘지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	run := func(n int) (note int, allocs float64) {
		s, c := newTestStore(t)
		mark := splitWithin(t, s)
		got, _ := applyLearn(t, s, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Body: "포트는 9090이다. 시간 제한은 30초다"})
		wantResult(t, got[0], true, "")
		for i := range n {
			c.t = c.t.Add(time.Minute)
			doing(t, s, editIn("s-many", UpdateInput{ID: oldID, Body: textOf(fmt.Sprintf("포트는 %d이다", 1000+i))}))
		}
		c.t = c.t.Add(time.Minute)
		doing(t, s, revertingSession("s-many"))
		doing(t, s, reverting(got[0].LedgerIDs[0]))
		if open := lostTexts(t, s); len(open) != 1 {
			t.Errorf("%d번 고치고 되돌린 뒤 표시 %q", n, open)
		}
		now := ContentOf(mustGet(t, s, oldID))
		seen, tagged := map[string]Basis{oldID: {Content: now, At: c.t.UnixMilli()}}, now
		i := 0
		allocs = testing.AllocsPerRun(1, func() { // 먼저 한 번 더 돈다
			i++
			c.t = c.t.Add(time.Minute)
			tagged.Tags = []string{fmt.Sprint(i)}
			must(t, asLate(s, &Late{Op: fmt.Sprintf("l-4444%08d", i), Seen: seen, Mine: map[string]Content{oldID: tagged}}, c.t, c.t, tagEdit(oldID, tagged.Tags...)))
		})
		return len(flagRows(t, s)[mark][1]), allocs
	}
	few, _ := run(10)
	mid, at50 := run(50)
	many, at200 := run(200)
	if few != many || few != mid {
		t.Errorf("표시의 길이가 10번에 %d, 50번에 %d, 200번에 %d", few, mid, many)
	}
	if at200 > 6*at50 {
		t.Errorf("늦은 쓰기가 메모리를 잡은 횟수가 50번에 %.0f, 200번에 %.0f", at50, at200)
	}
}

// 닫은 뒤에는, 이미 도착한 것만으로는 무엇을 해도 다시 열리지 않는다: 태그, 다른 기억, 그 글을 말한 컴퓨터들의 늦은 태그·확인, 치움과 그
// 되돌리기.
func TestSplit_닫은_갈라짐은_글을_고치지_않는_어떤_일로도_다시_열리지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for seed := range int64(60) {
		t.Run(fmt.Sprintf("씨앗 %d", seed+1), func(t *testing.T) {
			r := rand.New(rand.NewSource(seed + 1))
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "포트는 8080이다", ""))
			pcs := 3 + r.Intn(3) // 마지막이 이긴 글을 쓴다
			w := goOffline(t, s, c, pcs)
			var texts, later []*offlineWrite
			for i, pc := range w.pcs {
				body := "포트는 8080이다. 시간 제한은 30초다"
				if i == pcs-1 {
					body = "포트는 9090이다"
				}
				at := h10 + time.Duration(i)*time.Minute
				texts = append(texts, pc.writes(at, "", []string{oldID}, bodyEdit(oldID, body)))
				run := tagEdit(oldID, fmt.Sprintf("태그 %d", i))
				if r.Intn(3) == 0 {
					run = reviewing(oldID, 90)
				}
				later = append(later, pc.writes(at+time.Hour, "", []string{oldID}, run))
			}
			c.t = c.t.Add(24 * time.Hour)
			for _, i := range r.Perm(pcs) {
				w.mustSend(texts[i])
			}
			mark := splitOf(t, s, oldID)
			how := r.Intn(3)
			if how == 2 {
				must(t, s.ResolveFlag(mark, resolutionDismissed, Who{Actor: ActorUser}))
			} else {
				it := LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Keep: how == 0}
				if !it.Keep {
					it.Body = "포트는 9090이다. 시간 제한은 30초다"
				}
				got, _ := applyLearn(t, s, learnRoomy(), it)
				wantResult(t, got[0], true, "")
			}
			for i := range 12 {
				c.t = c.t.Add(time.Minute)
				what := r.Intn(4)
				switch what {
				case 0:
					doing(t, s, tagEdit(oldID, fmt.Sprintf("앱의 태그 %d", i)))
				case 1:
					doing(t, s, saveBy(fact(fmt.Sprintf("다른 기억 %d", i), "다른 글", "")))
				case 2:
					if len(later) == 0 {
						continue
					}
					k := r.Intn(len(later))
					w.mustSend(later[k])
					later = slices.Delete(later, k, k+1)
				case 3:
					line := changeBy(t, s, removal(oldID))
					doing(t, s, reverting(line))
				}
				if got := lostTexts(t, s); len(got) != 0 {
					t.Fatalf("%d번째 일 %d 뒤 표시 %q %v", i+1, what, got, flagRows(t, s))
				}
			}
		})
	}
}

// A의 글은 B가 쓰기 전에 서버에 와 있었으나 B는 받지 못했다. A가 그 글을 되살린 것이 B의 더 나중 글에 지면, B가 이어 쓴 글이 아니라 밀린 글이다.
func TestSplit_받지_못한_글을_밀어낸_것은_이어_쓴_것이_아니다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	start := c.t
	w := goOffline(t, s, c, 2)
	edit := w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf("A의 글")}))
	in := fact("새 기억", "A의 새 글", "")
	in.Supersedes = []string{oldID}
	replace := w.pcs[0].writes(h10+time.Minute, aID, []string{oldID}, saveBy(in))
	restore := w.pcs[0].writes(h11, "", []string{oldID}, func(s *Store) error {
		_, err := s.RestoreVersion(oldID, mustGet(t, s, oldID).Version-1, Who{Actor: ActorAI})
		return err
	})
	theirs := w.pcs[1].writes(h13, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf("B의 글")}))
	c.t = start.Add(h10 + time.Second)
	w.mustSend(edit)
	c.t = start.Add(24 * time.Hour)
	w.mustSend(theirs)
	for _, op := range []*offlineWrite{replace, restore} {
		c.t = c.t.Add(time.Second)
		w.mustSend(op)
	}
	if got := lostTexts(t, s); !slices.ContainsFunc(got, func(m string) bool { return strings.HasPrefix(m, oldID+": A의 글 < ") }) {
		t.Errorf("A의 글의 표시가 없다: %q", got)
	}
}
