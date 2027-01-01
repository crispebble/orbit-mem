package memory

import (
	"database/sql"
	"flag"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

var seatSeeds = flag.Int("seat.seeds", 20, "seeds of the saves that take one topic seat")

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

// 자리는 나중에 말한 쪽의 것이다. 다시 저장으로 자리를 얻은 기억은 그 저장의 때에 말한 것이라, 그보다 먼저 쓴 저장이 늦게 와도 지킨다.
// 그 웹 글을 모르는 컴퓨터가 같은 글을 새로 저장한 것도 그 기억을 다시 저장한 것이다.
func TestLate_다시_저장으로_얻은_자리는_도착_차례와_상관없이_나중_것이_갖는다(t *testing.T) {
	for _, k := range []struct {
		name         string
		again, other time.Duration
		body, want   string
		blind        bool
	}{
		{"다시 저장이 나중", h11, h10, "7070", aID, false},
		{"다시 저장이 나중, 새 본문", h11, h10, "7070으로 정했다", aID, false},
		{"다시 저장이 나중, 모르고", h11, h10, "7070", aID, true},
		{"새 값이 나중", h10, h11, "7070", cID, false},
		{"새 값이 나중, 새 본문", h10, h11, "7070으로 정했다", cID, false},
		{"새 값이 나중, 모르고", h10, h11, "7070", cID, true},
	} {
		for _, first := range []string{"다시 저장", "새 값"} {
			t.Run(k.name+"/먼저 온 것="+first, func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
				w := goOffline(t, s, c, 2)
				seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
				named := []string{aID}
				if k.blind {
					named = nil
				} else {
					w.pcs[0].receive()
				}
				w.pcs[1].receive()
				again := w.pcs[0].writes(k.again, bID, named, saveBy(fact("웹의 포트", k.body, "포트")))
				other := w.pcs[1].writes(k.other, cID, nil, saveBy(fact("새 포트", "9090", "포트")))
				c.t = c.t.Add(24 * time.Hour)
				if first == "새 값" {
					again, other = other, again
				}
				w.mustSend(again)
				w.mustSend(other)
				if now := currentValues(t, s); len(now) != 1 || now[k.want].title == "" {
					t.Errorf("현재값 %v, 바라는 것 %s", now, k.want)
				}
			})
		}
	}
}

// 처음부터 자리를 가진 기억은 다시 저장해도 그 자리에 온 때가 바뀌지 않는다. 만든 줄이 원장에 없는 기억(들여온 것)도 그렇다.
func TestLate_자리를_가진_기억의_다시_저장은_자리에_온_때를_미루지_않는다(t *testing.T) {
	for _, imported := range []bool{false, true} {
		for _, first := range []string{"다시 저장", "새 값"} {
			t.Run(fmt.Sprintf("들여온 것=%v/먼저 온 것=%s", imported, first), func(t *testing.T) {
				s, c := newTestStore(t)
				w := goOffline(t, s, c, 2)
				seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
				if imported {
					if _, err := s.db.Exec(`DELETE FROM ledger`); err != nil {
						t.Fatal(err)
					}
				}
				w.pcs[0].receive() // 새 값을 쓸 컴퓨터는 이 기억을 모른다
				said := fact("옛 포트", "8080", "포트")
				said.Source.Ref = "다른 작업"
				again := w.pcs[0].writes(h11, bID, []string{oldID}, saveBy(said))
				other := w.pcs[1].writes(h10, cID, nil, saveBy(fact("새 포트", "9090", "포트")))
				c.t = c.t.Add(24 * time.Hour)
				if first == "새 값" {
					again, other = other, again
				}
				w.mustSend(again)
				w.mustSend(other)
				if now := currentValues(t, s); len(now) != 1 || now[cID].title == "" {
					t.Errorf("현재값 %v", now)
				}
			})
		}
	}
}

// 웹 글을 두 컴퓨터가 저마다 다시 저장했으면 자리에 온 때는 뒤의 것이다. 늦게 온 것이 앞의 것이어도 그렇다.
func TestLate_자리에_온_때는_마지막에_한_다시_저장의_때다(t *testing.T) {
	for _, late := range []bool{false, true} {
		s, c := newTestStore(t)
		seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
		w := goOffline(t, s, c, 3)
		ops := []*offlineWrite{
			w.pcs[0].writes(h10, bID, []string{aID}, saveBy(fact("웹의 포트", "7070", "포트"))),
			w.pcs[1].writes(h12, bID, []string{aID}, saveBy(fact("웹의 포트", "7070", "포트"))),
		}
		other := w.pcs[2].writes(h11, cID, nil, saveBy(fact("새 포트", "9090", "포트")))
		c.t = c.t.Add(24 * time.Hour)
		if late {
			slices.Reverse(ops)
		}
		for _, op := range append(ops, other) {
			w.mustSend(op)
		}
		if now := currentValues(t, s); len(now) != 1 || now[aID].title == "" {
			t.Errorf("뒤집은 차례=%v: 현재값 %v", late, now)
		}
	}
}

// 저장이 말하지 않은 주제로 다른 기억을 대체했으면 그 주제와 대체한 기억을 말한다. 끊긴 컴퓨터의 답과 서버의 답이 같다.
func TestSave_말하지_않은_주제로_대체한_기억을_말한다(t *testing.T) {
	old := []TopicReplaced{{ID: oldID, Title: "옛 포트", Topic: "포트"}}
	for name, k := range map[string]struct {
		topic string
		named []string
		want  []TopicReplaced
	}{
		"주제가 빔":    {"", nil, old},
		"주제가 다름":   {"서버", nil, old},
		"주제가 같음":   {" 포트 ", nil, nil},
		"이름을 대고 함": {"", []string{oldID}, nil},
	} {
		for _, other := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s 남의 태그=%v", name, other), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
				seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
				w := goOffline(t, s, c, 1)
				in := fact("웹의 포트", "7070", k.topic)
				in.Supersedes = k.named
				var said [][]TopicReplaced
				op := w.pcs[0].writes(h10, bID, []string{aID}, func(s *Store) error {
					_, rep, err := s.SaveWith(in)
					said = append(said, rep.TopicReplaced)
					return err
				})
				c.t = c.t.Add(24 * time.Hour)
				if other {
					doing(t, s, tagEdit(aID, "남의 태그"))
				}
				w.mustSend(op)
				stateIs(oldID, StateSuperseded, aID)(t, s)
				for i, got := range said {
					if !slices.Equal(got, k.want) {
						t.Errorf("%d번째 답 %v, 바라는 것 %v", i, got, k.want)
					}
				}
				if len(said) != 2 {
					t.Errorf("답 %d개", len(said))
				}
			})
		}
	}
}

// claim은 끊긴 컴퓨터의 저장 하나다. 기억은 모두 주제 하나에 있고, 저마다 하나씩 다른 컴퓨터가 쓴다.
type claim struct {
	at    time.Duration
	web   bool // 웹 글의 다시 저장이다. 아니면 새 값이다
	blind bool // 웹 글을 모르는 컴퓨터다
}

func (k claim) String() string {
	what := "새 값"
	if k.web {
		what = "다시 저장"
	}
	if k.blind {
		what += "(모르고)"
	}
	return fmt.Sprintf("%s %v", what, k.at)
}

// seatAfter는 claims를 order의 차례로 보낸 서버의 현재값이다.
func seatAfter(t *testing.T, claims []claim, order []int) string {
	t.Helper()
	s, c := newTestStore(t)
	w := goOffline(t, s, c, len(claims))
	seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
	var ops []*offlineWrite
	for i, k := range claims {
		named := []string(nil)
		if !k.blind {
			w.pcs[i].receive()
		}
		in := fact(fmt.Sprintf("새 포트 %d", i), fmt.Sprintf("909%d", i), "포트")
		if k.web {
			in = fact("웹의 포트", "7070", "포트")
			if !k.blind {
				named = []string{aID}
			}
		}
		ops = append(ops, w.pcs[i].writes(k.at, fmt.Sprintf("m-0000000000c%d", i), named, saveBy(in)))
	}
	c.t = c.t.Add(24 * time.Hour)
	for _, i := range order {
		w.mustSend(ops[i])
	}
	soundStore(t, s)
	return standingOf(t, s)
}

// 자리는 저마다 마지막으로 믿을 수 있게 말한 때로 정해진다. 웹 글을 믿을 수 있는 출처로 다시 저장한 것이 여럿이고 그 사이에 같은 주제의
// 새 값이 있어도, 어느 차례로 오든 마지막에 말한 것이 현재값이다.
func TestLate_자리는_쓰기가_어느_차례로_와도_마지막에_말한_것이_갖는다(t *testing.T) {
	for name, k := range map[string]struct {
		claims []claim
		body   string
	}{
		"새 값이 가운데":        {[]claim{{h10, true, false}, {h12, true, false}, {h11, false, false}}, "7070"},
		"새 값이 가운데, 모르고":   {[]claim{{h10, true, true}, {h12, true, true}, {h11, false, true}}, "7070"},
		"새 값이 마지막":        {[]claim{{h10, true, false}, {h11, true, false}, {h12, false, false}}, "9092"},
		"새 값이 처음":         {[]claim{{h11, true, false}, {h12, true, false}, {h10, false, false}}, "7070"},
		"새 값 둘 사이의 다시 저장": {[]claim{{h11, true, false}, {h10, false, false}, {h12, false, false}}, "9092"},
		"새 값이 새 값을 대체함":   {[]claim{{h10, true, false}, {h11, false, false}, {h12, false, true}, {h13, true, false}}, "7070"},
		"새 값 둘 뒤의 다시 저장":  {[]claim{{h12, true, false}, {h10, false, false}, {h11, false, false}}, "7070"},
	} {
		counts := make([]int, len(k.claims))
		for i := range counts {
			counts[i] = 1
		}
		for _, order := range orders(counts...) {
			t.Run(fmt.Sprintf("%s/%v", name, order), func(t *testing.T) {
				if got := seatAfter(t, k.claims, order); !strings.Contains(got, `"`+k.body+`"`) {
					t.Errorf("현재값 %s, 바라는 것 %s", got, k.body)
				}
			})
		}
	}
}

// 저장 셋이나 넷을 아무렇게나 골라도 현재값은 마지막에 말한 것이고, 어느 차례로 와도 같다.
func TestLate_자리는_저장을_아무렇게나_골라도_마지막에_말한_것이_갖는다(t *testing.T) {
	split := 0
	for seed := range int64(*seatSeeds) {
		rng := rand.New(rand.NewSource(seed + 1))
		at := rng.Perm(6)
		var claims []claim
		for i := range 3 + rng.Intn(2) {
			claims = append(claims, claim{h10 + time.Duration(at[i])*time.Minute, rng.Intn(5) < 3, rng.Intn(3) == 0})
		}
		last := 0
		for i, k := range claims {
			if k.at > claims[last].at {
				last = i
			}
		}
		want := fmt.Sprintf(`"909%d"`, last)
		if claims[last].web {
			want = `"7070"`
		}
		for range 3 {
			order := rng.Perm(len(claims))
			if got := seatAfter(t, claims, order); !strings.Contains(got, want) {
				split++
				t.Errorf("씨앗 %d %v, 차례 %v: 현재값 %s, 바라는 것 %s", seed+1, claims, order, got, want)
				break
			}
		}
	}
	if split > 0 {
		t.Errorf("%d건 가운데 %d건이 어긋났다", *seatSeeds, split)
	}
}

// 웹 글을 세 컴퓨터가 저마다 다른 근거로 저장한 서버에서, 그 사이에 일어난 일에 따라 새 값과 웹 글 가운데 무엇이 남는지다.
func TestLate_자리를_준_저장이_거둬졌거나_사람이_고른_뒤면_그것을_따른다(t *testing.T) {
	again := func(ref string) func(*Store) error {
		in := fact("웹의 포트", "7070", "포트")
		in.Source.Ref = ref
		return saveBy(in)
	}
	for name, k := range map[string]struct {
		run  func(w *apart, first, last, other *offlineWrite)
		want string
	}{
		"앱이 먼저 자리를 주었다": {func(w *apart, first, _, other *offlineWrite) { // 앱의 저장은 모두보다 나중이다
			doing(w.t, w.server, again("앱"))
			w.mustSend(first)
			w.mustSend(other)
		}, aID},
		"마지막 저장을 되돌렸다": {func(w *apart, first, last, other *offlineWrite) {
			w.mustSend(first)
			w.mustSend(last)
			doing(w.t, w.server, reverting(last.late.Op))
			w.mustSend(other)
		}, cID},
		"사람이 새 값을 맞다고 했다": {func(w *apart, first, last, other *offlineWrite) {
			w.mustSend(first)
			w.mustSend(other)
			w.server.Guarded = true
			_, _, err := w.server.ReviewedWith(cID, 0, ai)
			w.server.Guarded = false
			must(w.t, err)
			w.mustSend(last)
		}, cID},
		"새 값이 웹 글을 알고 대체했다": {func(w *apart, first, last, _ *offlineWrite) {
			w.mustSend(first)
			w.pcs[2].receive()
			w.mustSend(w.pcs[2].writes(h11, "m-00000000000d", nil, saveBy(fact("새 포트", "9090", "포트"))))
			w.mustSend(w.pcs[3].writes(h10+time.Minute, "m-00000000000e", nil, saveBy(fact("또 다른 포트", "6060", "포트")))) // 다른 글의 표시
			w.mustSend(last)
		}, "m-00000000000d"},
		"새 값이 그새 다른 주제로 갔다": {func(w *apart, first, last, other *offlineWrite) {
			w.mustSend(first)
			w.mustSend(other)
			doing(w.t, w.server, topicEdit(cID, "다른 포트"))
			w.mustSend(last)
		}, aID},
		"자리를 본 컴퓨터의 다시 저장이다": {func(w *apart, first, _, other *offlineWrite) {
			w.mustSend(first)
			w.pcs[1].receive()
			late := w.pcs[1].writes(h13, bID, []string{aID}, again("자리를 봄"))
			w.mustSend(late)
			w.mustSend(other)
		}, cID},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
			w := goOffline(t, s, c, 4)
			first := w.pcs[0].writes(h10, bID, []string{aID}, again("첫째"))
			last := w.pcs[1].writes(h12, bID, []string{aID}, again("둘째"))
			other := w.pcs[2].writes(h11, cID, nil, saveBy(fact("새 포트", "9090", "포트")))
			c.t = c.t.Add(24 * time.Hour)
			k.run(w, first, last, other)
			soundStore(t, s)
			if got := getNow(t, s, k.want); got.State != StateCurrent || got.Topic != "포트" {
				t.Errorf("현재값 %v, 바라는 것 %s", currentValues(t, s), k.want)
			}
		})
	}
}

// 이미 새 값에 밀린 웹 글을 그보다 앞서 또 저장한 것이 와도, 같은 글의 표시가 둘이 되지 않는다.
func TestLate_밀린_웹_글의_앞선_다시_저장은_표시를_더하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, aID, webFact("웹의 포트", "7070", "포트"))
	w := goOffline(t, s, c, 3)
	var ops []*offlineWrite
	ops = append(ops, w.pcs[2].writes(h12, cID, nil, saveBy(fact("새 포트", "9090", "포트"))))
	for i, after := range []time.Duration{h10, h11} {
		in := fact("웹의 포트", "7070", "포트")
		in.Source.Ref = fmt.Sprintf("작업 %d", i)
		ops = append(ops, w.pcs[i].writes(after, bID, []string{aID}, saveBy(in)))
	}
	c.t = c.t.Add(24 * time.Hour)
	for _, op := range ops {
		w.mustSend(op)
	}
	bodyIs(cID, "9090")(t, s)
	if got := lostTexts(t, s); !slices.Equal(got, []string{cID + ": 7070 < "}) {
		t.Errorf("표시 %q", got)
	}
}
