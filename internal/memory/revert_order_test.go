package memory

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// 되돌리는 차례가 결과를 바꾸지 않는지 보는 시험이다: 변경을 만든 차례와 다르게 되돌려도 연결과 주제 자리는 되돌리지 않은 변경만 남은
// 상태가 된다.

// lastLine is the newest ledger line.
func lastLine(t *testing.T, s *Store) string {
	t.Helper()
	var id string
	if err := s.DB().QueryRow(`SELECT id FROM ledger ORDER BY rowid DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// joinPair links x and z, or unlinks them, in session, and gives the change.
func joinPair(t *testing.T, s *Store, session, x, z string, link bool) string {
	t.Helper()
	var done bool
	var err error
	if link {
		_, done, err = s.Link(LinkInput{From: x, To: z, Origin: LinkOriginAI, Note: "쪽지", Who: aiIn(session)})
	} else {
		done, err = s.Unlink(x, z, LinkOriginAI, "뗌", aiIn(session))
	}
	if err != nil || !done {
		t.Fatalf("잇기=%v: 바뀜=%v, %v", link, done, err)
	}
	return lastLine(t, s)
}

// liveLink is the live link of x and z, "" for none.
func liveLink(t *testing.T, s *Store, x, z string) string {
	t.Helper()
	ls, err := s.LinksOf(x)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if l.MemoryID == z {
			return l.ID
		}
	}
	return ""
}

func TestRevert_연결은_되돌리지_않은_변경만_적용한_상태가_된다(t *testing.T) {
	type world struct {
		t    *testing.T
		s    *Store
		x, z string
	}
	link := func(w world, session string) string { return joinPair(w.t, w.s, session, w.x, w.z, true) }
	cut := func(w world, session string) string { return joinPair(w.t, w.s, session, w.x, w.z, false) }
	undo := func(w world, change string) string { return mustRevert(w.t, w.s, change, Who{}).ChangeID }
	session := func(w world) {
		w.t.Helper()
		if _, err := w.s.RevertSession("s-9", Who{}); err != nil {
			w.t.Fatal(err)
		}
	}
	// 되돌린 뒤 살아 있어야 할 연결을 준다("" = 없음).
	for name, run := range map[string]func(w world) string{
		"잇고_떼고_다시_이은_뒤_첫_줄을_되돌리고_세션을_되돌리면_연결이_없다": func(w world) string {
			first := link(w, "s-9")
			cut(w, "s-9")
			link(w, "s-9")
			undo(w, first)
			session(w)
			return ""
		},
		"세션_전의_연결을_떼고_다시_이은_뒤_떼기를_되돌리고_세션을_되돌리면_그_연결이_남는다": func(w world) string {
			link(w, "s-0")
			old := liveLink(w.t, w.s, w.x, w.z)
			gone := cut(w, "s-9")
			link(w, "s-9")
			undo(w, gone)
			session(w)
			return old
		},
		"잇기와_떼기를_차례로_되돌리면_연결이_없다": func(w world) string {
			made := link(w, "s-9")
			gone := cut(w, "s-9")
			undo(w, made)
			undo(w, gone)
			return ""
		},
		"뗀_뒤에_되돌린_잇기도_그_되돌리기를_되돌리면_다시_이어진다": func(w world) string {
			made := link(w, "s-9")
			was := liveLink(w.t, w.s, w.x, w.z)
			gone := cut(w, "s-9")
			back := undo(w, made)
			undo(w, gone)
			undo(w, back)
			return was
		},
		"떼기를_되돌려도_뒤에_다른_세션이_뗀_것은_남는다": func(w world) string {
			link(w, "s-0")
			cut(w, "s-9")
			link(w, "s-other")
			cut(w, "s-other")
			session(w)
			return ""
		},
		"잇기를_되돌려도_뒤에_다른_세션이_이은_것은_남는다": func(w world) string {
			link(w, "s-9")
			cut(w, "s-other")
			link(w, "s-other")
			was := liveLink(w.t, w.s, w.x, w.z)
			session(w)
			return was
		},
		"한_고침이_잇고_뗀_연결은_되돌려도_생기지_않는다": func(w world) string {
			if _, err := w.s.Relink(w.x, []LinkTo{{ID: w.z}}, []UnlinkOf{{ID: w.z}}, aiIn("s-9")); err != nil {
				w.t.Fatal(err)
			}
			session(w)
			return ""
		},
		"원장_밖에서_뗀_연결은_되살리지_않는다": func(w world) string {
			link(w, "s-0")
			if _, err := w.s.DB().Exec(`UPDATE memory_links SET removed_at=1`); err != nil {
				w.t.Fatal(err)
			}
			undo(w, link(w, "s-9"))
			return ""
		},
		"떼었다가_되살린_뒤에_원장_밖에서_뗀_연결도_되살리지_않는다": func(w world) string {
			link(w, "s-0")
			undo(w, cut(w, "s-0"))
			if _, err := w.s.DB().Exec(`UPDATE memory_links SET removed_at=1`); err != nil {
				w.t.Fatal(err)
			}
			undo(w, link(w, "s-9"))
			return ""
		},
		"원장_밖에서_이은_연결을_뗀_것은_되돌리면_돌아온다": func(w world) string {
			cutFirst := link(w, "s-0")
			if _, err := w.s.DB().Exec(`UPDATE memory_links SET removed_at=1`); err != nil {
				w.t.Fatal(err)
			}
			a, b := pair(w.x, w.z)
			if _, err := w.s.DB().Exec(`INSERT INTO memory_links(`+linkCols+`) VALUES('l-out',?,?,?,'',?,'',1)`, a, b, LinkRelated, LinkOriginAI); err != nil {
				w.t.Fatal(err)
			}
			undo(w, cutFirst) // 원장 밖에서 이은 연결은 다른 줄을 되돌려도 떼지 않는다
			if got := liveLink(w.t, w.s, w.x, w.z); got != "l-out" {
				w.t.Fatalf("원장 밖에서 이은 연결 = %q", got)
			}
			undo(w, cut(w, "s-9"))
			return "l-out"
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := supStore(t)
			x, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 b1", "빌드 서버"))
			z, _ := mustSave(t, s, aiLearns(KindFact, "시험 서버는 t1", "시험 서버"))
			want := run(world{t, s, x.ID, z.ID})
			if got := liveLink(t, s, x.ID, z.ID); got != want {
				t.Fatalf("연결 %q, 기대 %q", got, want)
			}
		})
	}
}

// pairOp is one link or unlink of a pair with the reverts that followed from it: by are the sessions of the change, of
// the revert of it, of the revert of that and so on, last is the newest of those lines.
type pairOp struct {
	link bool
	by   []string
	last string
}

func (o pairOp) inEffect() bool { return len(o.by)%2 == 1 }

// linkedBy says whether the pair is linked after ops, leaving out the ones not in effect.
func linkedBy(ops []pairOp) bool {
	linked := false
	for _, o := range ops {
		if o.inEffect() {
			linked = o.link
		}
	}
	return linked
}

// 두 세션이 두 기억을 잇고, 떼고, 아무 변경이나 되돌리는 차례를 무작위로 섞는다. 되돌릴 때마다, 그리고 세션을 되돌린 뒤에도, 연결은
// 되돌리지 않은 변경만 차례대로 적용한 상태다.
func TestRevert_연결_변경을_무작위로_섞어도_되돌리지_않은_변경만_남는다(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227))
	reverted, refused := 0, 0
	s := supStore(t)
	for round := range 60 {
		a, b := fmt.Sprintf("s-a%d", round), fmt.Sprintf("s-b%d", round)
		x, _ := mustSave(t, s, aiLearns(KindFact, fmt.Sprintf("왼쪽 %d", round), fmt.Sprintf("왼쪽 %d", round)))
		z, _ := mustSave(t, s, aiLearns(KindFact, fmt.Sprintf("오른쪽 %d", round), fmt.Sprintf("오른쪽 %d", round)))
		var ops []pairOp
		var trail []string
		for range 4 + rng.Intn(7) {
			who := []string{a, a, b}[rng.Intn(3)]
			if len(ops) > 0 && rng.Intn(2) == 0 {
				o := &ops[rng.Intn(len(ops))]
				o.last, o.by = mustRevert(t, s, o.last, aiIn(who)).ChangeID, append(o.by, who)
				trail = append(trail, fmt.Sprintf("%s 되돌리기 → %v", who, o.by))
			} else {
				link := liveLink(t, s, x.ID, z.ID) == ""
				ops = append(ops, pairOp{link: link, by: []string{who}, last: joinPair(t, s, who, x.ID, z.ID, link)})
				trail = append(trail, fmt.Sprintf("%s 잇기=%v", who, link))
			}
			if got := liveLink(t, s, x.ID, z.ID) != ""; got != linkedBy(ops) {
				t.Fatalf("이어짐=%v, 기대 %v\n%s", got, linkedBy(ops), strings.Join(trail, "\n"))
			}
		}
		was, refuse, nothing := linkedBy(ops), false, true
		for i, o := range ops {
			k := slices.Index(o.by, a) // a가 처음 들어온 자리: 거기부터 한 일이 살아 있으면 뺀다
			if k < 0 || (len(o.by)-k)%2 == 0 {
				continue
			}
			nothing, refuse = false, refuse || o.by[len(o.by)-1] == b
			ops[i].by = o.by[:k]
		}
		_, err := s.RevertSession(a, Who{})
		want := linkedBy(ops)
		switch {
		case refuse != errors.Is(err, ErrMemoryChanged), !refuse && nothing != errors.Is(err, ErrInvalid):
			t.Fatalf("거절해야 함=%v, 할 일 없음=%v인데 %v\n%s", refuse, nothing, err, strings.Join(trail, "\n"))
		case refuse:
			want = was
			refused++
		case err == nil:
			reverted++
		}
		if got := liveLink(t, s, x.ID, z.ID) != ""; got != want {
			t.Fatalf("세션 되돌리기 %v 뒤 이어짐=%v, 기대 %v\n%s", err, got, want, strings.Join(trail, "\n"))
		}
	}
	if min(reverted, refused) < 5 {
		t.Fatalf("섞은 것이 한쪽으로 쏠렸다: 되돌림 %d, 거절 %d", reverted, refused)
	}
}

// seats is some memories that take topics from one another, and what they were before.
type seats struct {
	t      *testing.T
	s      *Store
	ids    []string
	before []Memory
}

// newSeats saves n memories, memory i in topic "자리 i".
func newSeats(t *testing.T, n int) *seats {
	t.Helper()
	w := &seats{t: t, s: supStore(t)}
	for i := range n {
		m, _ := mustSave(t, w.s, aiLearns(KindFact, fmt.Sprintf("서버 %d의 이름", i), fmt.Sprintf("자리 %d", i)))
		w.ids, w.before = append(w.ids, m.ID), append(w.before, mustGet(t, w.s, m.ID))
	}
	return w
}

func (w *seats) move(session string, i, topic int) (string, error) {
	to := fmt.Sprintf("자리 %d", topic)
	_, rep, err := w.s.UpdateWith(UpdateInput{ID: w.ids[i], Topic: &to, Who: aiIn(session)})
	return rep.ChangeID, err
}

func (w *seats) mustMove(session string, i, topic int) string {
	w.t.Helper()
	change, err := w.move(session, i, topic)
	if err != nil || change == "" {
		w.t.Fatalf("기억 %d를 자리 %d로: %q, %v", i, topic, change, err)
	}
	return change
}

// wrong says how memory i differs from what it was before, "" when it does not.
func (w *seats) wrong(i int) string {
	now, was := mustGet(w.t, w.s, w.ids[i]), w.before[i]
	if !sameContent(now, was) || now.Pinned != was.Pinned {
		return fmt.Sprintf("기억 %d: %s %q by=%s 핵심=%v, 기대 %s %q by=%s 핵심=%v\n", i, now.State, now.Topic, now.SupersededBy, now.Pinned,
			was.State, was.Topic, was.SupersededBy, was.Pinned)
	}
	var seat string
	if err := w.s.DB().QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, now.ID).Scan(&seat); err != nil {
		w.t.Fatal(err)
	}
	if want := seatOf(now, now.Trust); seat != want {
		return fmt.Sprintf("기억 %d: 자리 칸 %q, 기대 %q\n", i, seat, want)
	}
	return ""
}

// 세션 안에서 이미 되돌린 변경이 있으면, 나머지를 되돌리는 도중에만 두 기억이 같은 자리에 온다. 끝난 상태에는 겹침이 없으니 거절하지
// 않고 모두 세션 전으로 돌아간다.
func TestRevertSession_되돌리는_도중에만_자리가_겹치면_거절하지_않는다(t *testing.T) {
	for name, run := range map[string]func(w *seats){
		"거쳐_간_자리에_되돌린_기억이_있다": func(w *seats) {
			left := w.mustMove("s-9", 0, 3)
			w.mustMove("s-9", 1, 0)
			w.mustMove("s-9", 1, 4)
			mustRevert(w.t, w.s, left, aiIn("s-9"))
		},
		"돌아갈_자리에_아직_되돌릴_기억이_있다": func(w *seats) {
			left := w.mustMove("s-9", 0, 3)
			w.mustMove("s-9", 1, 0)
			through := w.mustMove("s-9", 1, 4)
			mustRevert(w.t, w.s, left, aiIn("s-9"))
			w.mustMove("s-9", 0, 5)
			mustRevert(w.t, w.s, through, aiIn("s-9"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSeats(t, 3)
			run(w)
			r, err := w.s.RevertSession("s-9", Who{})
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Displaced) != 0 {
				t.Errorf("밀려난 기억 %v", r.Displaced)
			}
			for i := range w.ids {
				if bad := w.wrong(i); bad != "" {
					t.Error(bad)
				}
			}
		})
	}
}

// 다른 세션의 기억이 그 자리에 있을 때는, 되돌린 기억이 끝내 그 자리로 돌아가야 할 때만 거절한다. 거쳐 간 자리면 그대로 두고 되돌린다.
func TestRevertSession_다른_세션이_차지한_자리는_돌아갈_자리일_때만_거절한다(t *testing.T) {
	w := newSeats(t, 3)
	w.mustMove("s-9", 0, 3)
	w.mustMove("s-9", 0, 4)
	w.mustMove("s-other", 1, 3)
	if _, err := w.s.RevertSession("s-9", Who{}); err != nil {
		t.Fatalf("거쳐 간 자리: %v", err)
	}
	if other := mustGet(t, w.s, w.ids[1]); w.wrong(0) != "" || other.State != StateCurrent || other.Topic != "자리 3" {
		t.Fatalf("%s다른 세션의 기억 %s %q", w.wrong(0), other.State, other.Topic)
	}

	w = newSeats(t, 3)
	w.mustMove("s-9", 0, 3)
	later := w.mustMove("s-other", 1, 0)
	_, err := w.s.RevertSession("s-9", Who{})
	var conflict *RevertConflict
	if !errors.As(err, &conflict) || conflict.Memory != w.ids[1] || !slices.Contains(conflict.Later, later) {
		t.Fatalf("돌아갈 자리: %v", err)
	}
}

// 한 세션이 기억들의 자리를 바꾸고, 치우고, 새로 만들고, 되돌리는 차례를 무작위로 섞는다. 다른 세션이 손대지 않았으니 세션 되돌리기는 늘
// 되고, 기억마다 세션 전 그대로다.
func TestRevertSession_한_세션이_자리를_무작위로_주고받아도_세션_전으로_돌아간다(t *testing.T) {
	rng := rand.New(rand.NewSource(20261228))
	for round := range 100 {
		w := newSeats(t, 3)
		var changes, trail []string
		for n := range 8 + rng.Intn(6) {
			i, topic := rng.Intn(len(w.ids)), rng.Intn(5)
			var change, what string
			var err error
			switch op := rng.Intn(12); {
			case op < 5 && len(changes) > 0:
				what = changes[rng.Intn(len(changes))]
				var r RevertResult
				r, err = w.s.Revert(what, aiIn("s-9"))
				change, what = r.ChangeID, what+" 되돌리기"
			case op == 5:
				what = fmt.Sprintf("기억 %d 치움", i)
				gone := StateRemoved
				var rep UpdateReport
				_, rep, err = w.s.UpdateWith(UpdateInput{ID: w.ids[i], State: &gone, Who: aiIn("s-9")})
				change = rep.ChangeID
			case op == 6:
				what = fmt.Sprintf("새 기억을 자리 %d에", topic)
				in := aiLearns(KindFact, fmt.Sprintf("새 서버 %d", n), fmt.Sprintf("자리 %d", topic))
				in.Who = aiIn("s-9")
				m, rep := mustSave(t, w.s, in)
				w.ids, change = append(w.ids, m.ID), rep.ChangeID
			default:
				what = fmt.Sprintf("기억 %d를 자리 %d로", i, topic)
				change, err = w.move("s-9", i, topic)
			}
			if err != nil && !errors.Is(err, ErrMemoryChanged) && !errors.Is(err, ErrInvalid) {
				t.Fatal(err)
			}
			if change != "" && err == nil {
				changes = append(changes, change)
			}
			trail = append(trail, fmt.Sprintf("%s → %s", what, change))
		}
		if _, err := w.s.RevertSession("s-9", Who{}); err != nil && !errors.Is(err, ErrInvalid) {
			t.Fatalf("%d번째: %v\n%s", round, err, strings.Join(trail, "\n"))
		}
		var bad strings.Builder
		for i := range w.before {
			bad.WriteString(w.wrong(i))
		}
		for _, id := range w.ids[len(w.before):] {
			if stateNow(t, w.s, id) == StateCurrent {
				bad.WriteString("새 기억 " + id + "가 남았다\n")
			}
		}
		if bad.Len() > 0 {
			t.Fatalf("%d번째\n%s%s", round, bad.String(), strings.Join(trail, "\n"))
		}
	}
}

// 되돌린 기억의 핵심 자리는 되돌린 판이 정한다: 대체된 상태로 돌아가면서 그 자리를 대신하는 기억에 물려주지 않는다. 그 기억은 되돌린
// 변경 전에 핵심에 없었다.
func TestRevert_대체된_상태로_되돌려도_대신하는_기억을_핵심에_올리지_않는다(t *testing.T) {
	w := newSeats(t, 2)
	old, heir := w.ids[0], w.ids[1]
	pinned, err := w.s.Pin(old, Who{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.SupersedeAs(old, heir, "대체", Who{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Unpin(heir, Who{}); err != nil {
		t.Fatal(err)
	}
	r, err := w.s.RestoreVersion(old, pinned.Version, Who{})
	if err != nil || !r.Pinned {
		t.Fatalf("복원: 핵심=%v, %v", r.Pinned, err)
	}
	mustRevert(t, w.s, r.ChangeID, Who{})
	if m := mustGet(t, w.s, heir); m.Pinned || stateNow(t, w.s, old) != StateSuperseded {
		t.Fatalf("대신하는 기억 핵심=%v, 옛 기억 %s", m.Pinned, stateNow(t, w.s, old))
	}
}
