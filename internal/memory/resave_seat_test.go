package memory

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

// 웹 글뿐인 기억은 주제의 자리를 갖지 못한다. 믿을 수 있는 출처로 다시 저장해 자리를 가질 수 있게 되면 새로 저장한 것처럼 자리를 갖는다.

func webFact(title, body, topic string) SaveInput {
	in := fact(title, body, topic)
	in.Source = Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
	return in
}

// standingOf는 되돌리면 돌아와야 하는 것이다: 현재값과 그 등급, 자리.
func standingOf(t *testing.T, s *Store) string {
	t.Helper()
	now := currentValues(t, s)
	var out []string
	for id, v := range now {
		var seat string
		if err := s.db.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, id).Scan(&seat); err != nil {
			t.Fatal(err)
		}
		m := getNow(t, s, id)
		if seat != seatOf(m, m.Trust) {
			t.Errorf("%s의 자리 칸 %q, 바라는 것 %q", id, seat, seatOf(m, m.Trust))
		}
		out = append(out, fmt.Sprintf("%s %s %q 핵심=%v %s", id, v.title, v.body, v.pinned, m.Trust))
	}
	slices.Sort(out)
	return fmt.Sprint(out)
}

func TestSave_믿을_수_있는_출처로_다시_저장한_웹_글은_주제의_자리를_갖는다(t *testing.T) {
	for name, said := range map[string]Source{
		"사용자 말": {Kind: SourceQuote, Excerpt: "포트는 7070이야"},
		"일한 것":  {Kind: SourceWork, Ref: "작업"},
	} {
		for _, body := range []string{"7070", "7070으로 정했다"} {
			for _, held := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s 본문=%s 자리=%v", name, body, held), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
					if held {
						c.t = c.t.Add(time.Hour)
						old := fact("옛 포트", "8080", "포트")
						old.Pin = true
						seedMemory(t, s, oldID, old)
					}
					before := standingOf(t, s)
					c.t = c.t.Add(time.Hour)
					again := fact("웹의 포트", body, "")
					again.Source = said
					_, rep := savedAs(t, s, again)
					soundStore(t, s)
					after := standingOf(t, s)
					if now := currentValues(t, s); len(now) != 1 || now[aID].body != body || now[aID].pinned != held {
						t.Fatalf("현재값 %v", now)
					}
					if held {
						stateIs(oldID, StateSuperseded, aID)(t, s)
						if !slices.Equal(rep.Superseded, []string{oldID}) {
							t.Errorf("대체했다고 말한 것 %q", rep.Superseded)
						}
					}
					line, err := s.LedgerEntry(rep.ChangeID)
					if err != nil {
						t.Fatal(err)
					}
					if n := len(line.Before.Memories); held && n != 2 || !held && n != 1 {
						t.Errorf("원장의 기억 %d개", n)
					}

					// 되돌리면 앞의 상태이고, 되돌린 것을 되돌리면 다시 선다
					c.t = c.t.Add(time.Hour)
					back := changeBy(t, s, reverting(rep.ChangeID))
					soundStore(t, s)
					if got := standingOf(t, s); got != before {
						t.Errorf("되돌린 뒤 %s\n바라는 것 %s", got, before)
					}
					c.t = c.t.Add(time.Hour)
					doing(t, s, reverting(back))
					soundStore(t, s)
					if got := standingOf(t, s); got != after {
						t.Errorf("되돌리기를 되돌린 뒤 %s\n바라는 것 %s", got, after)
					}

					// 그 뒤의 같은 주제의 저장은 이것을 대체한다
					c.t = c.t.Add(time.Hour)
					doing(t, s, saveBy(fact("새 포트", "9090", "포트")))
					if now := currentValues(t, s); len(now) != 1 || now[aID].body != "" {
						t.Errorf("현재값 %v", now)
					}
				})
			}
		}
	}
}

// 되돌린 뒤의 저장도 자리를 가진 옛 기억만 대체한다. 되돌려져 웹 글로 돌아간 기억은 자리가 없다.
func TestSave_다시_저장을_되돌린_웹_글은_자리를_놓는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
	c.t = c.t.Add(time.Hour)
	line := changeBy(t, s, saveBy(fact("웹의 포트", "7070", "포트")))
	c.t = c.t.Add(time.Hour)
	doing(t, s, reverting(line))
	doing(t, s, saveBy(fact("새 포트", "9090", "포트")))
	bodyIs(aID, "7070")(t, s)
	if now := currentValues(t, s); len(now) != 2 { // 웹 글은 믿을 수 있는 현재값 옆에 선다
		t.Errorf("현재값 %v", now)
	}
	standingOf(t, s)
}

// 끊긴 컴퓨터가 한 같은 저장은 서버에서도 같은 결과다: 본 그대로일 때도, 남이 그 기억을 고친 뒤에도.
func TestLate_다시_저장으로_얻는_주제의_자리는_서버에서도_같다(t *testing.T) {
	for _, body := range []string{"7070", "7070으로 정했다"} {
		for _, n := range []int{0, 1, 2, 3} {
			tag, pinned := n&1 != 0, n&2 != 0
			t.Run(fmt.Sprintf("본문=%s 남의 태그=%v 핵심=%v", body, tag, pinned), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
				c.t = c.t.Add(time.Hour)
				old := fact("옛 포트", "8080", "포트")
				old.Pin = pinned
				seedMemory(t, s, oldID, old)
				if tag {
					doing(t, s, tagEdit(aID, "처음"))
				}
				before := standingOf(t, s)
				c.t = c.t.Add(time.Hour)
				w := goOffline(t, s, c, 1)
				save := w.pcs[0].writes(h10, bID, []string{aID}, saveBy(fact("웹의 포트", body, "포트")))
				there := standingOf(t, w.pcs[0].s)
				undo := w.pcs[0].writes(h11, "", []string{aID, oldID}, reverting(save.late.Op))
				if got := standingOf(t, w.pcs[0].s); got != before {
					t.Errorf("컴퓨터에서 되돌린 뒤 %s\n바라는 것 %s", got, before)
				}
				c.t = c.t.Add(24 * time.Hour)
				if tag {
					doing(t, s, tagEdit(aID, "남의 태그"))
				}
				w.mustSend(save)
				if got := standingOf(t, s); got != there {
					t.Errorf("서버 %s\n컴퓨터 %s", got, there)
				}
				if tag {
					doing(t, s, tagEdit(aID, "남의 태그", "또"))
				}
				w.mustSend(undo)
				if got := standingOf(t, s); got != before {
					t.Errorf("서버에서 되돌린 뒤 %s\n바라는 것 %s", got, before)
				}
			})
		}
	}
}

// 늦게 온 되돌리기보다 나중의 남의 글이 서 있으면 그 글이 남는다. 다시 저장이 붙인 근거도 함께 남아, 등급과 자리, 핵심을 잃지 않는다.
func TestLate_남의_글에_진_되돌리기는_다시_저장이_준_자리를_빼앗지_않는다(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("자리=%v", held), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
			named := []string{aID}
			if held {
				c.t = c.t.Add(time.Hour)
				old := fact("옛 포트", "8080", "포트")
				old.Pin = true
				seedMemory(t, s, oldID, old)
				named = append(named, oldID)
			}
			c.t = c.t.Add(time.Hour)
			w := goOffline(t, s, c, 1)
			save := w.pcs[0].writes(h10, bID, []string{aID}, saveBy(fact("웹의 포트", "7070으로 정했다", "포트")))
			undo := w.pcs[0].writes(h11, "", named, reverting(save.late.Op))
			w.mustSend(save)
			c.t = c.t.Add(24 * time.Hour)
			if !held { // 자리를 대체했으면 그 기억의 핵심을 이었다
				doing(t, s, pinning(aID, true))
			}
			doing(t, s, bodyEdit(aID, "9090"))
			w.mustSend(undo)
			soundStore(t, s)
			if got, want := standingOf(t, s), `[m-00000000000a 웹의 포트 "9090" 핵심=true agent]`; got != want {
				t.Errorf("현재값 %s\n바라는 것 %s", got, want)
			}
		})
	}
}

// 앞 버전의 다시 저장은 버전 없이 출처만 더했다. 그 뒤의 고침이 자리를 준 기억도, 그 줄을 되돌리면 자리를 놓고 다시 되돌리면 얻는다.
func TestRevert_출처만_더한_옛_줄을_되돌려도_자리가_등급을_따른다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
	c.t = c.t.Add(time.Hour)
	var line string
	if err := s.inTx(func(tx *sql.Tx) error {
		cs := beginChange(tx)
		defer cs.close(tx)
		if _, _, err := s.sightTx(tx, aID, fact("", "", "").Source, "", "2026-10-27", "7070", s.nowMs(), false); err != nil {
			return err
		}
		var err error
		line, err = s.finishChangeTx(tx, cs, Change{Kind: ChangeSave}, ai)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	doing(t, s, tagEdit(aID, "포트"))
	raised := standingOf(t, s)
	c.t = c.t.Add(time.Hour)
	back := changeBy(t, s, reverting(line))
	if got, want := standingOf(t, s), `[m-00000000000a 웹의 포트 "7070" 핵심=false untrusted]`; got != want {
		t.Errorf("되돌린 뒤 %s\n바라는 것 %s", got, want)
	}
	c.t = c.t.Add(time.Hour)
	doing(t, s, reverting(back))
	if got := standingOf(t, s); got != raised {
		t.Errorf("되돌리기를 되돌린 뒤 %s\n바라는 것 %s", got, raised)
	}
}

// 자리로 대체할 기억을 저장이 함께 지목해도 한 번만 대체하고 한 번만 말한다.
func TestSave_다시_저장이_자리의_기억을_지목해도_한_번만_대체한다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
	c.t = c.t.Add(time.Hour)
	seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
	c.t = c.t.Add(time.Hour)
	again := fact("웹의 포트", "7070", "포트")
	again.Supersedes = []string{oldID}
	_, rep := savedAs(t, s, again)
	soundStore(t, s)
	stateIs(oldID, StateSuperseded, aID)(t, s)
	if !slices.Equal(rep.Superseded, []string{oldID}) {
		t.Errorf("대체했다고 말한 것 %q", rep.Superseded)
	}
	if got := getNow(t, s, oldID).Version; got != 2 {
		t.Errorf("옛 기억의 버전 %d", got)
	}
}
