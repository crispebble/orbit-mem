package memory

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 세션 셋과 정리가 몇 안 되는 기억을 저장하고 고치고 대체하고 지우는 사이에 화면이 묶음을 되돌리고 다시 적용한다. 늘 참이어야 하는 것:
//   - 모두 되거나 하나도 안 된다: 오류면 DB의 모든 줄이 그대로다.
//   - 본 것만 바뀐다: 청에 없는 변경은 서 있던 대로고, 청의 변경과 상관없는 기억은 그대로다.
//   - 되돌리고 다시 적용하면 같은 내용이다.
//   - 화면의 줄이 살아 있다고 하면 그 변경의 글이 지금 글이다(textsStand).
//
// 걸음은 씨앗만으로 정해져 어긋나면 같은 씨앗으로 다시 밟는다.

// clicks는 걸음 하나하나를 밟는 세상이다. 걸음은 씨앗만으로 정해진다.
type clicks struct {
	t     *testing.T
	s     *Store
	c     *clock
	r     *rand.Rand
	n     int
	trail []string
	// wrote는 고침이나 저장 하나만 쓴 본문 → 그 변경이다. 다시 말해진 본문은 뺀다.
	wrote map[string]string
	count map[string]int
	// loose는 줄과 지금 글이 어긋날 수 있는 기억이다(textsStand).
	loose map[string]bool
}

func (w *clicks) log(format string, args ...any) {
	w.trail = append(w.trail, fmt.Sprintf(format, args...))
}

// some은 만든 차례로 세어 아무 기억 하나다.
func (w *clicks) some(states ...string) (Memory, bool) {
	ms, err := w.s.List()
	if err != nil {
		w.t.Fatal(err)
	}
	ms = slices.DeleteFunc(ms, func(m Memory) bool { return len(states) > 0 && !slices.Contains(states, m.State) })
	if len(ms) == 0 {
		return Memory{}, false
	}
	slices.SortFunc(ms, func(a, b Memory) int { return int(a.CreatedAt - b.CreatedAt) })
	return ms[w.r.IntN(len(ms))], true
}

// other는 웹이 아닌 쪽의 쓰기 하나다. 거절된 것은 없던 일이다.
func (w *clicks) other() {
	w.t.Helper()
	w.c.t = w.c.t.Add(time.Minute)
	w.n++
	s, text := w.s, fmt.Sprintf("글 %d", w.n)
	session := fmt.Sprintf("s-%d", 1+w.r.IntN(3))
	who := aiIn(session)
	topic := func() string { return []string{"", "주제 1", "주제 2", "주제 3"}[w.r.IntN(4)] }
	m, ok := w.some(StateCurrent)
	kind := w.r.IntN(27)
	if !ok {
		kind = 0
	}
	before := ledgerLines(w.t, s)
	var what string
	var err error
	unique := false
	switch {
	case kind < 5:
		what, unique = "저장 "+text, true
		_, _, err = s.SaveWith(SaveInput{Kind: KindFact, Title: "기억 " + text, Body: text, Scope: ScopeGlobal, Topic: topic(), Source: Source{Kind: SourceSession, Ref: session}, Who: who})
	case kind < 10:
		what, unique = fmt.Sprintf("고침 %q→%s", m.Body, text), true
		_, err = s.Update(UpdateInput{ID: m.ID, Body: &text, Who: who})
	case kind < 11:
		to := topic()
		what = fmt.Sprintf("주제 %q→%s", m.Body, to)
		_, err = s.Update(UpdateInput{ID: m.ID, Topic: &to, Who: who})
	case kind < 13:
		what = fmt.Sprintf("다시 말함 %q", m.Body)
		delete(w.wrote, m.Body)
		_, _, err = s.SaveWith(SaveInput{Kind: m.Kind, Title: m.Title, Body: m.Body, Scope: m.Scope, Topic: m.Topic, Source: Source{Kind: SourceWork, Ref: text}, Who: who})
	case kind < 14:
		to := StateRemoved
		what = fmt.Sprintf("치움 %q", m.Body)
		_, err = s.Update(UpdateInput{ID: m.ID, State: &to, Who: who})
	case kind < 15:
		what = fmt.Sprintf("핵심 %v %q", !m.Pinned, m.Body)
		_, _, err = s.SetPin(m.ID, !m.Pinned, who)
	case kind < 17:
		o, _ := w.some(StateCurrent)
		what = fmt.Sprintf("잇기 %q %q", m.Body, o.Body)
		if _, done, e := s.Link(LinkInput{From: m.ID, To: o.ID, Origin: LinkOriginAI, Who: who}); e != nil || !done {
			what += " 떼기"
			_, err = s.Unlink(m.ID, o.ID, LinkOriginAI, "뗌", who)
		}
	case kind < 19:
		o, _ := w.some(StateCurrent)
		what = fmt.Sprintf("정리가 %q를 %q로 합침", m.Body, o.Body)
		_, err = s.SupersedeAs(m.ID, o.ID, "정리", Who{Actor: ActorAutomation, Channel: ChannelLearnReport})
	case kind < 20:
		what = fmt.Sprintf("완전히 지움 %q", m.Body)
		_, err = s.Forget(ForgetInput{IDs: []string{m.ID}, Who: Who{Actor: ActorUser}})
	case kind < 22:
		what = "AI의 되돌리기"
		standings := Standings(headsOf(w.t, s))
		heads := firstChanges(headsOf(w.t, s))
		if len(heads) == 0 {
			return
		}
		_, err = s.Revert(standings[heads[w.r.IntN(len(heads))].ID].Last.ID, who)
	case kind < 23:
		what = "세션 " + session + " 되돌리기"
		_, err = s.RevertSession(session, aiIn("s-9"))
	case kind < 24:
		if o, ok := w.some(); ok {
			v := 1 + w.r.IntN(o.Version)
			what = fmt.Sprintf("되살리기 %q의 %d", o.Body, v)
			if _, e := s.RestoreVersion(o.ID, v, who); e == nil {
				w.loose[o.ID] = true
			} else {
				err = e
			}
		}
	default:
		w.late()
		return
	}
	w.log("%s %s: %v", session, what, err)
	if err == nil && unique && ledgerLines(w.t, s) == before+1 {
		w.wrote[text] = lastLine(w.t, s)
	}
}

// late는 끊긴 컴퓨터가 세션을 되돌린 것이 서버의 다른 쓰기 뒤에 온 것이다. 갈라지면 여러 변경이 한 덩어리가 된다. 오래된 세션은 거의
// 막혀 있으니 방금 기억 몇을 고친 세션으로 한다.
func (w *clicks) late() {
	w.t.Helper()
	session := fmt.Sprintf("s-늦음%d", w.n)
	for i := range 2 + w.r.IntN(2) {
		if m, ok := w.some(StateCurrent); ok {
			w.c.t = w.c.t.Add(time.Minute)
			text, topic := fmt.Sprintf("글 %d-%d", w.n, i), fmt.Sprintf("주제 %d", 1+w.r.IntN(3))
			in := UpdateInput{ID: m.ID, Body: &text, Who: aiIn(session)}
			if w.r.IntN(3) == 0 {
				in.Topic = &topic
			}
			_, err := w.s.Update(in)
			w.log("%s 고침 %q→%s: %v", session, m.Body, text, err)
			if err == nil {
				w.wrote[text] = lastLine(w.t, w.s)
			}
		}
	}
	a := goOffline(w.t, w.s, w.c, 1)
	pc := a.pcs[0]
	op := &offlineWrite{late: Late{Op: fmt.Sprintf("l-%012x", 1000+w.n), First: true, Splits: pc.splits}, made: w.c.t.Add(time.Second), pc: pc, run: revertingSession(session)}
	lateConns.Store(&op.late, pc.conn)
	if err := asLate(pc.s, &op.late, op.made, op.made, op.run); err != nil {
		w.log("끊긴 컴퓨터의 세션 %s 되돌리기: %v", session, err)
		return
	}
	for id, b := range op.late.Seen {
		b.At = pc.received[id]
		op.late.Seen[id] = b
	}
	if m, ok := w.some(StateCurrent); ok {
		w.c.t = w.c.t.Add(time.Minute)
		text := fmt.Sprintf("글 %d-그사이", w.n)
		w.loose[m.ID] = true
		_, err := w.s.Update(UpdateInput{ID: m.ID, Body: &text, Who: aiIn("s-2")})
		w.log("그사이 고침 %q→%s: %v", m.Body, text, err)
	}
	w.c.t = w.c.t.Add(time.Hour)
	a.send(op)
	w.log("늦은 세션 %s 되돌리기: %v", session, op.err)
	if op.err == nil {
		w.count["늦은 되돌리기"]++
	}
}

func firstChanges(heads []LedgerHead) []LedgerHead {
	return slices.DeleteFunc(slices.Clone(heads), func(h LedgerHead) bool { return h.RevertOf != "" })
}

// ask는 화면의 단추 하나다: 세션 하나의 묶음이나 줄 하나에서, 단추가 있는 것을 함께 움직이는 것까지 부른다.
func (w *clicks) ask() (in ChangesRevert, ok bool) {
	heads := headsOf(w.t, w.s)
	standings, firsts := Standings(heads), firstChanges(heads)
	if len(firsts) == 0 {
		return in, false
	}
	one := firsts[w.r.IntN(len(firsts))]
	in.Redo = !standings[one.ID].Live
	group := []LedgerHead{one}
	if w.r.IntN(3) > 0 {
		group = slices.DeleteFunc(firsts, func(h LedgerHead) bool { return h.Session != one.Session || standings[h.ID].Live == in.Redo })
	}
	var ids []string
	for _, h := range group {
		ids = append(append(ids, h.ID), standings[h.ID].With...)
	}
	ids = uniq(ids)
	withButton := w.r.IntN(8) > 0 // 가끔은 단추가 없는 것까지 부른다
	for _, c := range changesOf(w.t, w.s, ids...) {
		if c.Stuck == nil || !withButton {
			in.Changes = append(in.Changes, SeenChange{c.ID, standings[c.ID].Last.ID})
		}
	}
	return in, len(in.Changes) > 0
}

// click은 화면을 열고, 가끔 그사이에 남이 쓰고, 단추를 누르는 것이다.
func (w *clicks) click() {
	w.t.Helper()
	in, ok := w.ask()
	if !ok {
		return
	}
	unseen := w.r.IntN(3) == 0
	if unseen {
		w.other()
	}
	if _, ok := w.some(); !ok {
		return // 모두 완전히 지워졌다
	}
	w.c.t = w.c.t.Add(time.Minute)
	name := fmt.Sprintf("단추 redo=%v %v", in.Redo, in.Changes)
	got, err := w.press(name, in)
	if err != nil {
		if !unseen {
			w.count["그사이 쓴 것 없이 거절"]++
		}
		w.count["거절"]++
		return
	}
	if got.Already {
		w.count["이미"]++
		return
	}
	w.count["됨"]++
	if len(got.Reverted) > 1 {
		w.count["여럿이 됨"]++
	}
	if standings := Standings(headsOf(w.t, w.s)); slices.ContainsFunc(in.Changes, func(c SeenChange) bool { return len(standings[c.First].With) > 0 }) {
		w.count["덩어리가 됨"]++
	}
}

func (w *clicks) press(name string, in ChangesRevert) (ChangesReverted, error) {
	w.t.Helper()
	heads := headsOf(w.t, w.s)
	standings := Standings(heads)
	rows, was, marks := allRows(w.t, w.s), held(w.t, w.s), lostTexts(w.t, w.s)
	plain := w.s
	if len(w.loose) > 0 { // 표시는 늦은 되돌리기 뒤에만 생긴다
		plain = copyOf(w.t, w.s, w.c)
		defer plain.Close()
	}
	got, err := w.s.RevertChanges(in, webWho)
	w.log("%s: 되돌린 줄 %v 지나침 %v 막힘 %d 이미 %v %v", name, got.Reverted, got.Passed, len(got.Stuck), got.Already, err)
	if err != nil || got.Already {
		sameTables(w.t, name, rows, allRows(w.t, w.s))
		if c, ok := errors.AsType[*RevertConflict](err); err != nil && !ok && !slices.ContainsFunc([]error{ErrChangedSince, ErrNothingToRevert, ErrLedgerForgotten, ErrNotRevertable},
			func(known error) bool { return errors.Is(err, known) }) {
			w.t.Errorf("모르는 거절 %v", err)
		} else if ok && (c.Memory == "" || c.Now == 0) {
			w.t.Errorf("기억을 대지 않은 거절 %+v", c)
		}
		return got, err
	}
	soundStore(w.t, w.s)
	// 본 것만 바뀌었다
	now := Standings(headsOf(w.t, w.s))
	flipped := ChangesRevert{Redo: !in.Redo}
	touched := slices.Clone(got.Displaced)
	for _, c := range in.Changes {
		if standings[c.First].Last.ID != c.Last {
			w.t.Errorf("본 것과 다른 %s를 바꿨다", c.First)
		}
		if slices.Contains(got.Reverted, c.Last) {
			flipped.Changes = append(flipped.Changes, SeenChange{c.First, now[c.First].Last.ID})
			touched = slices.Concat(touched, lineMemories(mustLine(w.t, w.s, c.First)), lineMemories(mustLine(w.t, w.s, c.Last)))
		}
	}
	for id, st := range standings {
		did := slices.ContainsFunc(flipped.Changes, func(c SeenChange) bool { return c.First == id })
		if did != (now[id].Live != st.Live) || !did && now[id].Last != st.Last {
			w.t.Errorf("%s: 되돌렸다는 답 %v, %+v에서 %+v", id, did, st, now[id])
		}
	}
	after := held(w.t, w.s)
	for id := range was {
		if after[id] != was[id] && !slices.Contains(touched, id) {
			w.t.Errorf("상관없는 기억 %s가 바뀌었다\n지금 %s\n앞   %s", id, after[id], was[id])
		}
	}
	w.textsStand(now)
	if w.t.Failed() {
		return got, nil
	}
	// 바로 다시 누르면 앞의 것이, 또 누르면 지금 것이 된다
	back, err := w.s.RevertChanges(flipped, webWho)
	w.log("  도로: %v", err)
	if err != nil || len(back.Reverted) != len(flipped.Changes) {
		w.t.Errorf("도로 누름 %+v %v", back, err)
		return got, nil
	}
	if len(back.PinDropped)+len(got.PinDropped)+len(got.Displaced)+len(back.Displaced) == 0 {
		sameHeldNow(w.t, "도로", was, held(w.t, w.s))
		if l := lostTexts(w.t, w.s); !slices.Equal(l, marks) && (plain == w.s || !slices.Equal(l, oneByOne(w.t, plain, got.Reverted))) {
			w.t.Errorf("도로: 표시 %q, 앞 %q", l, marks)
		}
		w.count["오감"]++
	}
	var ids []string
	for _, c := range flipped.Changes {
		ids = append(ids, c.First)
	}
	mustFlip(w.t, w.s, in.Redo, ids...)
	sameHeldNow(w.t, "또 누름", after, held(w.t, w.s))
	return got, nil
}

// oneByOne은 s에서 줄 lines를 하나씩 되돌렸다가 거꾸로 하나씩 다시 적용한 뒤의 두 글 표시다. 늦은 되돌리기 뒤에는 Revert로 오가도
// 표시가 앞과 달라질 때가 있어, 함께 오간 것을 이것과 견준다.
func oneByOne(t *testing.T, s *Store, lines []string) []string {
	t.Helper()
	var undone []string
	for _, id := range lines {
		r, err := s.Revert(id, webWho)
		if err != nil {
			t.Errorf("하나씩 되돌림 %s: %v", id, err)
			return nil
		}
		undone = append(undone, r.ChangeID)
	}
	for _, id := range slices.Backward(undone) {
		if _, err := s.Revert(id, webWho); err != nil {
			t.Errorf("하나씩 다시 적용 %s: %v", id, err)
			return nil
		}
	}
	return lostTexts(t, s)
}

// textsStand는 화면의 줄과 지금 글이 맞는지 본다: 글을 바꾼 마지막 살아 있는 변경의 글이 지금 글이고, 되돌려진 변경의 글은 아니다.
//
// 보지 않는 기억이 셋이다. 번호로 되살린 기억은 글이 같으면 앞의 변경도 되돌려지고(RevertConflict는 내용으로 가른다), 늦은 되돌리기가
// 남의 고침을 사이에 두고 온 기억은 그 고침을 되돌리면 되돌려진 글이 도로 선다. 함께 움직이는 변경의 일부만 AI가 되돌린 기억은 줄이
// 막혀 있다(LedgerChange.Stuck).
func (w *clicks) textsStand(standings map[string]ChangeStanding) {
	w.t.Helper()
	ms, err := w.s.List()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, m := range ms {
		if w.loose[m.ID] {
			continue
		}
		about, err := w.s.LedgerAbout(m.ID)
		if err != nil {
			w.t.Fatal(err)
		}
		if slices.ContainsFunc(about, func(c LedgerChange) bool { return c.Stuck != nil }) {
			continue
		}
		for _, c := range about { // 새것부터다
			k := slices.IndexFunc(c.Before.Memories, func(b Memory) bool { return b.ID == m.ID })
			made := slices.Contains(c.Before.Created, m.ID)
			if c.RevertOf != "" || !standings[c.ID].Live || !made && (k < 0 || c.Before.Memories[k].Body == c.After[m.ID].Body) {
				continue
			}
			if text := c.After[m.ID].Body; m.Body != text {
				w.t.Errorf("살아 있는 %s의 글은 %q인데 %s의 지금 글은 %q다", c.ID, text, m.ID, m.Body)
			}
			break
		}
		if change, ok := w.wrote[m.Body]; ok && m.State == StateCurrent && !standings[change].Live {
			w.t.Errorf("되돌려진 %s의 글 %q가 %s의 지금 글이다", change, m.Body, m.ID)
		}
	}
}

func TestRevertChanges_무작위로_섞어도_모두_되거나_하나도_안_되고_오가면_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	total, ran := map[string]int{}, 0
	const seeds, steps = 30, 45
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			ran++
			s, c := newTestStore(t)
			w := &clicks{t: t, s: s, c: c, r: rand.New(rand.NewPCG(seed, 11)), wrote: map[string]string{}, loose: map[string]bool{}, count: total}
			defer func() {
				if t.Failed() {
					t.Logf("씨앗 %d\n%s", seed, strings.Join(w.trail, "\n"))
				}
			}()
			for range 6 {
				w.other()
			}
			for range steps {
				if w.r.IntN(2) == 0 {
					w.other()
				} else {
					w.click()
				}
				if t.Failed() {
					return
				}
			}
		})
	}
	t.Log(total)
	if ran < seeds { // 씨앗 하나를 골라 다시 밟을 때는 섞인 수를 보지 않는다
		return
	}
	for what, least := range map[string]int{"됨": 60, "여럿이 됨": 20, "오감": 60, "거절": 100, "늦은 되돌리기": 40, "덩어리가 됨": 5} {
		if !t.Failed() && total[what] < least {
			t.Errorf("섞은 것이 한쪽으로 쏠렸다: %s %d번", what, total[what])
		}
	}
}
