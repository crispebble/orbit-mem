package memory

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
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
//   - 같은 단추를 또 누르면 이미 된 것이다.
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
	// strained면 만료일이 지난 기억과 꽉 찬 핵심도 섞는다(strain).
	strained bool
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
	if w.strained { // 오래된 세션은 거의 거절된다. 세션이 차츰 바뀐다
		session = fmt.Sprintf("s-%d", 1+w.n/12+w.r.IntN(3))
	}
	who := aiIn(session)
	topic := func() string { return []string{"", "주제 1", "주제 2", "주제 3"}[w.r.IntN(4)] }
	if w.strained && w.r.IntN(3) == 0 {
		w.strain(session)
		return
	}
	m, ok := w.some(StateCurrent)
	kind := w.r.IntN(27)
	if w.strained && w.r.IntN(4) > 0 { // 막힌 세션과 남의 것을 되돌린 세션은 견줄 것이 없다
		switch {
		case kind == 19 || kind > 23:
			kind = 5
		case kind > 19 && kind < 22:
			who = aiIn("s-9")
		}
	}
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

// strain은 되돌리기가 앞의 것을 그대로 되살리지 못하게 만드는 쓰기다: 만료일이 지나면 새로 잡고, 핵심이 꽉 차면 올리지 못한다.
func (w *clicks) strain(session string) {
	w.t.Helper()
	text, who := fmt.Sprintf("글 %d", w.n), aiIn(session)
	in := SaveInput{Kind: KindFact, Title: "기억 " + text, Body: text, Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: session}, Who: who}
	m, ok := w.some(StateCurrent)
	kind := w.r.IntN(12)
	if !ok {
		kind = 0
	}
	var err error
	switch {
	case kind < 2:
		in.Retention, in.TTLDays = RetentionVolatile, 1+w.r.IntN(3)
		_, _, err = w.s.SaveWith(in)
		w.log("%s 임시 저장 %s: %v", session, text, err)
	case kind < 4:
		w.c.t = w.c.t.AddDate(0, 0, 4)
		w.log("나흘 뒤")
	case kind < 6:
		in.Body += strings.Repeat(" 긴 글", 250)
		var big Memory
		if big, _, err = w.s.SaveWith(in); err == nil {
			_, _, err = w.s.SetPin(big.ID, true, who)
		}
		w.log("%s 긴 핵심 %s: %v", session, text, err != nil)
	case kind < 10:
		// 한 세션이 거듭 고치고, 나중에 뒤의 것만 되돌린다
		for i := range 2 {
			body := fmt.Sprintf("%s-%d", text, i)
			if _, err = w.s.Update(UpdateInput{ID: m.ID, Body: &body, Who: who}); err != nil {
				break
			}
		}
		w.c.t = w.c.t.AddDate(0, 0, w.r.IntN(5))
		if err == nil {
			_, err = w.s.Revert(lastLine(w.t, w.s), aiIn("s-1"))
		}
		w.log("%s 거듭 고치고 뒤의 것을 되돌림 %.20q→%s: %v", session, m.Body, text, err)
	default:
		_, _, err = w.s.SetPin(m.ID, !m.Pinned, who)
		w.log("%s 핵심 %v %.20q: %v", session, !m.Pinned, m.Body, err != nil)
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
	copied := ""
	if len(w.loose) > 0 { // 표시는 늦은 되돌리기 뒤에만 생긴다
		copied = filepath.Join(w.t.TempDir(), "before.db")
		if _, err := w.s.DB().Exec(`VACUUM INTO ?`, copied); err != nil {
			w.t.Fatal(err)
		}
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
	// 같은 단추를 또 누르면 이미 된 것이다
	rows = allRows(w.t, w.s)
	if again, err := w.s.RevertChanges(in, webWho); err != nil || !again.Already || !slices.Equal(again.Passed, got.Passed) {
		w.t.Errorf("같은 단추를 또 누름 %+v %v", again, err)
	}
	sameTables(w.t, "또 누름", rows, allRows(w.t, w.s))
	if len(got.Passed) > 0 {
		w.count["지나침"]++
	}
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
		if l := lostTexts(w.t, w.s); !slices.Equal(l, marks) && (copied == "" || !slices.Equal(l, w.oneByOne(copied, got.Reverted))) {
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

// oneByOne은 사본 path에서 줄 lines를 하나씩 되돌렸다가 거꾸로 하나씩 다시 적용한 뒤의 두 글 표시다. 늦은 되돌리기 뒤에는 Revert로 오가도
// 표시가 앞과 달라질 때가 있어, 함께 오간 것을 이것과 견준다.
func (w *clicks) oneByOne(path string, lines []string) []string {
	w.t.Helper()
	testtier.Heavy(w.t, "SQLite")
	s, err := Open(path)
	if err != nil {
		w.t.Fatal(err)
	}
	defer s.Close()
	s.Now = w.c.now
	var undone []string
	for _, id := range lines {
		r, err := s.Revert(id, webWho)
		if err != nil {
			w.t.Errorf("하나씩 되돌림 %s: %v", id, err)
			return nil
		}
		undone = append(undone, r.ChangeID)
	}
	for _, id := range slices.Backward(undone) {
		if _, err := s.Revert(id, webWho); err != nil {
			w.t.Errorf("하나씩 다시 적용 %s: %v", id, err)
			return nil
		}
	}
	return lostTexts(w.t, s)
}

// textsStand는 화면의 줄과 지금 글이 맞는지 본다: 글을 바꾼 마지막 살아 있는 변경의 글이 지금 글이고, 되돌려진 변경의 글은 아니다.
//
// 보지 않는 기억이 둘이다. 번호로 되살린 기억은 글이 같으면 앞의 변경도 되돌려지고(RevertConflict는 내용으로 가른다), 늦은 되돌리기가
// 남의 고침을 사이에 두고 온 기억은 그 고침을 되돌리면 되돌려진 글이 도로 선다.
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
	const seeds, steps = 16, 45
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
	for what, least := range map[string]int{"됨": 40, "여럿이 됨": 10, "오감": 40, "거절": 100, "늦은 되돌리기": 25, "덩어리가 됨": 3} {
		if !t.Failed() && total[what] < least {
			t.Errorf("섞은 것이 한쪽으로 쏠렸다: %s %d번", what, total[what])
		}
	}
}

// 앞의 것으로 자주 돌아가는 쓰기만 섞어 지나치는 일을 많이 만든다: 두 세션이 기억 몇을 핵심에 올리고 내리고, 두 글 사이를 오간다. 그사이
// 쓴 것이 없으면 같은 단추의 둘째는 늘 Already다.
func TestRevertChanges_지나치는_것을_무작위로_섞어도_같은_단추의_둘째는_Already다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	pressed, passed, ran := 0, 0, 0
	const seeds = 100
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			ran++
			s, c := newTestStore(t)
			r := rand.New(rand.NewPCG(seed, 13))
			ids := []string{oldID, cID, "m-000000000077"}[:1+r.IntN(3)]
			for i, id := range ids {
				seedMemory(t, s, id, fact(fmt.Sprintf("기억 %d", i), fmt.Sprintf("바탕 %d", i), ""))
			}
			for range 4 + r.IntN(8) {
				c.t = c.t.Add(time.Minute)
				m, who := mustGet(t, s, ids[r.IntN(len(ids))]), aiIn([]string{"s-1", "s-1", "s-2"}[r.IntN(3)])
				var err error
				if r.IntN(3) > 0 {
					_, _, err = s.SetPin(m.ID, !m.Pinned, who)
				} else {
					text, changed := strings.CutSuffix(m.Body, " 고침")
					if !changed {
						text += " 고침"
					}
					_, err = s.Update(UpdateInput{ID: m.ID, Body: &text, Who: who})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, redo := range []bool{false, true, false} {
				heads := headsOf(t, s)
				standings := Standings(heads)
				var first []string
				for _, h := range firstChanges(heads) {
					if h.Session == "s-1" && standings[h.ID].Live != redo {
						first = append(first, h.ID)
					}
				}
				if len(first) == 0 {
					continue
				}
				in := ChangesRevert{Changes: seenNowOf(t, s, first...), Redo: redo}
				c.t = c.t.Add(time.Minute)
				got, err := s.RevertChanges(in, webWho)
				if err != nil {
					continue
				}
				pressed++
				if len(got.Passed) > 0 {
					passed++
				}
				before := allRows(t, s)
				again, err := s.RevertChanges(in, webWho)
				if err != nil || !again.Already || !slices.Equal(again.Passed, got.Passed) {
					t.Errorf("씨앗 %d redo=%v: 첫째 %+v, 둘째 %+v %v", seed, redo, got, again, err)
				}
				sameTables(t, "둘째", before, allRows(t, s))
			}
		})
	}
	t.Logf("됨 %d, 지나침 %d", pressed, passed)
	if ran == seeds && !t.Failed() && passed < 15 {
		t.Errorf("섞은 것이 한쪽으로 쏠렸다: 지나침 %d번", passed)
	}
}

// stood는 held에 태그, 출처, 만료일, 재검토일을 더한 것이다.
func stood(t *testing.T, s *Store) map[string]string {
	t.Helper()
	out := held(t, s)
	for id := range out {
		m := mustGet(t, s, id)
		var refs []string
		for _, src := range m.Sources {
			refs = append(refs, string(src.Kind)+":"+src.Ref)
		}
		slices.Sort(refs)
		out[id] += fmt.Sprintf("/태그 %v/출처 %v/만료 %d/재검토 %d", m.Tags, refs, m.ExpiresAt, m.ReviewAt)
	}
	return out
}

// bothWays는 세션 하나를 RevertSession과 RevertChanges로 사본에서 따로 되돌려 견준다. 견주지 않는 차이는 이름을 붙여 센다.
func (w *clicks) bothWays() {
	w.t.Helper()
	heads := headsOf(w.t, w.s)
	standings, firsts := Standings(heads), firstChanges(heads)
	if len(firsts) == 0 {
		return
	}
	for _, i := range w.r.Perm(4) {
		if w.oneSession(fmt.Sprintf("s-%d", w.n/12+i), heads, standings, firsts) {
			return
		}
	}
}

// oneSession은 session을 두 길로 되돌려 견주었는지다.
func (w *clicks) oneSession(session string, heads []LedgerHead, standings map[string]ChangeStanding, firsts []LedgerHead) bool {
	w.t.Helper()
	var ids, with []string
	for _, h := range firsts {
		if h.Session == session && standings[h.ID].Live {
			ids, with = append(ids, h.ID), append(with, standings[h.ID].With...)
		}
	}
	if len(ids) == 0 {
		return false
	}
	first := map[string]string{}
	for _, h := range heads {
		first[h.ID] = h.ID
		if h.RevertOf != "" {
			first[h.ID] = first[h.RevertOf]
		}
	}
	ours := func(id string) bool {
		return slices.ContainsFunc(firsts, func(h LedgerHead) bool { return h.ID == id && h.Session == session })
	}
	switch {
	case slices.ContainsFunc(with, func(id string) bool { return !slices.Contains(ids, id) }):
		w.count["차이: 다른 세션의 변경과 함께 움직인다"]++
		return false
	case slices.ContainsFunc(heads, func(h LedgerHead) bool {
		return h.Session == session && !ours(first[h.ID]) && standings[first[h.ID]].Last.ID == h.ID
	}):
		w.count["차이: 이 세션이 남의 것을 되돌려 두었다"]++
		return false
	case slices.ContainsFunc(changesOf(w.t, w.s, ids...), func(c LedgerChange) bool { return c.Stuck != nil }):
		w.count["차이: 막힌 것을 빼고 되돌린다"]++
		return false
	}
	a, b := copyOf(w.t, w.s, w.c), copyOf(w.t, w.s, w.c)
	defer a.Close()
	defer b.Close()
	one, errOne := a.RevertSession(session, webWho)
	all, errAll := b.RevertChanges(ChangesRevert{Changes: seenNowOf(w.t, w.s, ids...)}, webWho)
	if c, ok := errors.AsType[*RevertConflict](errOne); ok && c.Revived {
		w.count["차이: 다른 세션이 다시 적용했다"]++
		return false
	}
	if c, ok := errors.AsType[*RevertConflict](errAll); ok && c.Back && len(ids) == 1 {
		w.count["차이: 하나는 이미 앞의 글인 기억이 있으면 거절한다"]++
		return false
	}
	w.log("세션 %s %v: %v / %v", session, ids, errOne, errAll)
	if (errOne == nil) != (errAll == nil) {
		w.t.Errorf("세션 되돌리기 %v\n함께 되돌리기 %v", errOne, errAll)
		return true
	}
	if errOne != nil {
		w.count["둘 다 거절"]++
		known := func(ids []string) []string { // 되돌리다 적은 줄의 id는 사본마다 다르다
			return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return first[id] == "" })
		}
		c, ok := errors.AsType[*RevertConflict](errOne)
		d, same := errors.AsType[*RevertConflict](errAll)
		if ok != same || ok && (c.Change != d.Change || c.Memory != d.Memory || c.Confirmed != d.Confirmed || len(ids) > 1 && !slices.Equal(known(c.Later), known(d.Later))) {
			// 하나는 Revert처럼 뒤의 줄을 모두 댄다
			w.t.Errorf("까닭이 다르다\n세션 %v\n함께 %v", errOne, errAll)
		}
		return true
	}
	w.count["둘 다 됨"]++
	if len(one.ExpiryReset)+len(one.PinDropped) > 0 {
		w.count["그대로 되살리지 못함"]++
	}
	if !slices.Equal(one.Reverted, all.Reverted) {
		w.t.Errorf("되돌린 줄 %v, 함께는 %v", one.Reverted, all.Reverted)
	}
	sameHeldNow(w.t, "함께 되돌리기와 세션 되돌리기", stood(w.t, a), stood(w.t, b))
	return true
}

// 한 세션의 살아 있는 변경을 모두 골라 되돌린 것은 그 세션을 되돌린 것과 같다.
func TestRevertChanges_세션의_살아_있는_변경을_모두_고르면_RevertSession과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	total, ran := map[string]int{}, 0
	const seeds, steps = 20, 60
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			ran++
			s, c := newTestStore(t)
			w := &clicks{t: t, s: s, c: c, r: rand.New(rand.NewPCG(seed, 12)), wrote: map[string]string{}, loose: map[string]bool{}, count: total, strained: true}
			defer func() {
				if t.Failed() {
					t.Logf("씨앗 %d\n%s", seed, strings.Join(w.trail, "\n"))
				}
			}()
			for range steps {
				w.other()
				if w.r.IntN(5) == 0 {
					w.bothWays()
				}
				if t.Failed() {
					return
				}
			}
		})
	}
	t.Log(total)
	if ran < seeds {
		return
	}
	for what, least := range map[string]int{"둘 다 됨": 30, "둘 다 거절": 30, "그대로 되살리지 못함": 3} {
		if !t.Failed() && total[what] < least {
			t.Errorf("섞은 것이 한쪽으로 쏠렸다: %s %d번", what, total[what])
		}
	}
}

// outsiders는 바깥 글과 AI의 글, 사용자의 말이 몇 안 되는 기억에서 섞이는 세상이다.
type outsiders struct {
	*clicks
	// trust는 글마다 그것을 쓴 쪽의 등급이다: 댄 출처의 것, 없으면 쓸 때 본 기억과 글(seen) 가운데 낮은 쪽의 것. 다시 말한 글은 높은 쪽이다.
	trust map[string]string
}

// believes는 바깥 글이 지금 글인데 그보다 믿는 기억들이다.
func (w *outsiders) believes() map[string]Memory {
	w.t.Helper()
	out := map[string]Memory{}
	ms, err := w.s.List()
	must(w.t, err)
	for _, m := range ms {
		if m = mustGet(w.t, w.s, m.ID); m.State == StateCurrent && !Untrusted(m.Trust) && Untrusted(w.trust[m.Body]) {
			out[m.ID] = m
		}
	}
	return out
}

// seen은 m을 보고 출처 없이 쓰는 글의 등급이다.
func (w *outsiders) seen(m Memory) string {
	if Untrusted(w.trust[m.Body]) {
		return TrustUntrusted
	}
	return m.Trust
}

func (w *outsiders) said(body string, srcs []Source, seen string) {
	trust := ""
	for _, src := range srcs {
		trust = higherTrust(trust, SourceTrust(src))
	}
	if trust == "" {
		trust = seen
	}
	w.trust[body] = higherTrust(w.trust[body], trust)
}

func (w *outsiders) sources() []Source {
	return [][]Source{nil, nil, {fromWeb}, {fromWeb}, {byWords}, {{Kind: SourceWork, Ref: "작업"}}}[w.r.IntN(6)]
}

// writes는 웹이 아닌 쪽의 쓰기 하나다.
func (w *outsiders) writes() {
	w.t.Helper()
	w.c.t = w.c.t.Add(time.Minute)
	w.n++
	text, srcs, who := fmt.Sprintf("글 %d", w.n), w.sources(), aiIn(fmt.Sprintf("s-%d", 1+w.r.IntN(2)))
	m, ok := w.some()
	kind := w.r.IntN(25)
	if !ok {
		kind = 0
	}
	save := func(title, body, topic string, srcs []Source) error {
		in := SaveInput{Kind: KindFact, Title: title, Body: body, Scope: ScopeGlobal, Topic: topic, Who: who}
		if len(srcs) > 0 {
			in.Source = srcs[0]
		}
		_, _, err := w.s.SaveWith(in)
		if err == nil {
			w.said(body, srcs, TrustAgent)
		}
		return err
	}
	var what string
	var err error
	switch {
	case kind < 4:
		what, err = "저장 "+text, save("기억 "+text, text, []string{"", "주제 1", "주제 2"}[w.r.IntN(3)], srcs)
	case kind < 11:
		what = fmt.Sprintf("고침 %q→%s", m.Body, text)
		if _, err = w.s.Update(UpdateInput{ID: m.ID, Body: &text, Sources: srcs, TrustLimit: TrustOwner, Who: who}); err == nil {
			w.said(text, srcs, w.seen(m))
		}
	case kind < 14:
		if len(srcs) == 0 {
			srcs = []Source{byWords}
		}
		if w.n%2 == 0 { // 홀수면 그 글을 고친 세션일 수 있다: 고침만 되돌려도 막히지 않고 말이 남는다
			who = aiIn(fmt.Sprintf("s-다시%d", w.n))
		}
		what, err = fmt.Sprintf("다시 말함 %q", m.Body), save(m.Title, m.Body, m.Topic, srcs)
	case kind < 15:
		what, err = fmt.Sprintf("치움 %q", m.Body), removal(m.ID)(w.s)
	case kind < 17:
		v := 1 + w.r.IntN(m.Version)
		what = fmt.Sprintf("터미널에서 %q의 %d로", m.Body, v)
		_, err = w.s.RestoreVersion(m.ID, v, Who{})
	case kind < 20:
		w.parts(m, text, srcs)
		return
	case kind < 23:
		w.overruled(m, text)
		return
	default:
		w.brought(text)
		return
	}
	w.log("%s %s %v: %v", who.Session, what, srcs, err)
}

// overruled는 바깥 글이 m을 대체하려다 거절된 뒤, 사용자가 m을 다시 저장해 그 바깥 글을 물린 것이다.
func (w *outsiders) overruled(m Memory, text string) {
	w.t.Helper()
	if m.State != StateCurrent || m.Topic == "" || Untrusted(m.Trust) {
		return
	}
	in := SaveInput{Kind: m.Kind, Title: "기억 " + text, Body: text, Scope: m.Scope, Topic: m.Topic, Source: fromWeb, Supersedes: []string{m.ID}, Who: aiIn(fmt.Sprintf("s-물림%d", w.n))}
	web, err := w.s.Save(in)
	must(w.t, err)
	w.said(text, []Source{fromWeb}, "")
	w.c.t = w.c.t.Add(time.Minute)
	in.Title, in.Body, in.Source, in.Supersedes = m.Title, m.Body, byWords, nil
	must(w.t, w.s.changeBySave(in))
	w.said(m.Body, []Source{byWords}, "")
	if web = mustGet(w.t, w.s, web.ID); web.State == StateSuperseded && web.Trust == TrustOwner {
		w.count["사용자의 말로 물린 바깥 글"]++
	}
	w.log("바깥 글 %s를 물리고 %q를 다시 말함", text, m.Body)
}

// brought는 시계가 어긋난 컴퓨터의 기억을 들여온 것이다.
func (w *outsiders) brought(text string) {
	w.t.Helper()
	m := Memory{ID: NewID("m-"), Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: "기억 " + text, Body: text, Version: 1, CreatedAt: w.c.t.UnixMilli(),
		Topic: []string{"", "주제 1", "주제 2"}[w.r.IntN(3)]}
	if w.r.IntN(3) == 0 {
		m.State = StateSuperseded
	}
	for _, src := range [][]Source{nil, {fromWeb}, {fromWeb}, {byWords}, {fromWeb, byWords}}[w.r.IntN(5)] {
		src.At = w.c.t.Add(time.Duration(w.r.IntN(7)-3) * 40 * time.Second).UnixMilli()
		m.Sources = append(m.Sources, src)
	}
	status, err := w.s.Import(m, "시험", false)
	if err != nil || status != ImportDone {
		w.t.Fatal(status, err)
	}
	if w.said(text, m.Sources, TrustAgent); m.State != StateCurrent && len(m.Sources) == 2 { // 사용자의 말이 그 글을 물린 것일 수 있다
		w.trust[text] = TrustUntrusted
	}
	w.count["들여옴"]++
	w.log("들여옴 %s %s %v", text, m.State, m.Sources)
}

// parts는 끊긴 컴퓨터와 서버가 m을 저마다 고친 것이다.
func (w *outsiders) parts(m Memory, text string, srcs []Source) {
	w.t.Helper()
	if m.State != StateCurrent {
		return
	}
	if len(srcs) > 0 && Untrusted(SourceTrust(srcs[0])) && !Untrusted(m.Trust) {
		srcs = nil // 끊긴 컴퓨터에서도 거절되는 고침이다
	}
	a := goOffline(w.t, w.s, w.c, 1)
	a.ops = 1000 + 10*w.n
	body := text + "-끊긴 쪽"
	a.pcs[0].writes(time.Minute, "", []string{m.ID}, updateBy(UpdateInput{ID: m.ID, Body: &body, Sources: srcs, TrustLimit: TrustOwner}))
	w.said(body, srcs, w.seen(m))
	here, now := w.sources(), text+"-서버"
	w.c.t = w.c.t.Add(time.Duration(w.r.IntN(3)) * time.Minute)
	if _, err := w.s.Update(UpdateInput{ID: m.ID, Body: &now, Sources: here, TrustLimit: TrustOwner, Who: aiIn("s-2")}); err == nil {
		w.said(now, here, w.seen(m))
	}
	w.c.t = w.c.t.Add(time.Hour)
	op := a.pcs[0].waiting[0]
	a.send(op)
	w.log("두 쪽이 고침 %q→%s %v, %s %v: %v", m.Body, body, srcs, now, here, op.err)
}

// web은 웹의 쓰기 하나다.
func (w *outsiders) web() {
	w.t.Helper()
	w.c.t = w.c.t.Add(time.Minute)
	var err error
	before := w.believes()
	m, ok := w.some()
	if !ok {
		return
	}
	what := ""
	switch kind := w.r.IntN(8); {
	case kind < 4:
		in, ok := w.ask()
		if !ok {
			return
		}
		what = map[bool]string{false: "되돌리기", true: "다시 적용"}[in.Redo]
		_, err = w.s.RevertChanges(in, webWho)
		w.log("웹 %s %v: %v", what, in.Changes, err)
		if errors.Is(err, ErrUntrusted) {
			w.count[what+" 거절"]++
		}
	case kind < 7:
		what = "되살리기"
		v := 1 + w.r.IntN(m.Version)
		_, err = w.s.RestoreSeen(m.ID, v, m.Version, webWho)
		w.log("웹 %q의 %d로 되살리기: %v", m.Body, v, err)
		if errors.Is(err, ErrUntrusted) {
			w.count["되살리기 거절"]++
		}
	default:
		open, e := w.s.OpenSplits(nil)
		must(w.t, e)
		for _, id := range slices.Sorted(maps.Keys(open)) {
			what = "두 글 고르기"
			_, err = w.s.ChooseSplit(SplitChoice{Mark: open[id][0].ID, Memory: id, Lost: true, Seen: mustGet(w.t, w.s, id).Version}, webWho)
			w.log("웹 %s의 두 글 고르기: %v", id, err)
			if refuses := Untrusted(open[id][0].Lost.Trust); errors.Is(err, ErrUntrusted) != refuses {
				w.t.Errorf("화면은 밀린 글 %+v를 보이는데 고르기는 %v", open[id][0].Lost, err)
			} else if refuses {
				w.count["두 글 고르기 거절"]++
			}
			break
		}
	}
	if err != nil || what == "" {
		return
	}
	w.count[what]++
	for id, now := range w.believes() {
		if was, ok := before[id]; what == "되살리기" && id == m.ID || !ok || was.Body != now.Body && what == "두 글 고르기" {
			w.t.Errorf("웹의 %s 뒤에 바깥 글 %q가 %s(%s)의 지금 글이다", what, now.Body, now.ID, now.Trust)
		}
	}
}

// 늘 참이어야 한다: 웹의 어떤 쓰기(되돌리기, 모두 되돌리기, 다시 적용, 되살리기, 두 글 고르기)도 믿을 수 없는 글을 그보다 높은 등급의
// 기억의 지금 글로 만들지 않는다.
//
// 되살리기와 두 글 고르기는 빠짐없이 보고, 되돌리기와 다시 적용은 누르기 전에 그렇지 않던 기억이 그렇게 되는 것을 본다. 터미널이나 MCP가
// 이미 바깥 글을 믿는 기억의 지금 글로 만든 것은 되돌리기와 다시 적용이 그대로 둘 수 있다. 다음도 섞인다.
//   - 바깥 글을 고친 세션이 그 글을 다시 말한 뒤 고침만 되돌리는 것. 다시 말하며 붙인 출처는 남는다
//   - 출처만 붙인 줄을 되돌리고, 글이 바깥 글로 바뀐 뒤에 그 줄을 다시 적용하는 것
//   - 바깥 글의 저장을 되돌려 출처를 뗀 뒤에 그 글에서 갈라진 글을 고르는 것
func TestWebWrites_무작위로_섞어도_바깥_글을_믿는_기억의_지금_글로_만들지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	total, ran := map[string]int{}, 0
	const seeds, steps = 16, 50
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) {
			ran++
			s, c := newTestStore(t)
			w := &outsiders{trust: map[string]string{}, clicks: &clicks{t: t, s: s, c: c, r: rand.New(rand.NewPCG(seed, 17)), count: total}}
			defer func() {
				if t.Failed() {
					t.Logf("씨앗 %d\n%s", seed, strings.Join(w.trail, "\n"))
				}
			}()
			for range 4 {
				w.writes()
			}
			for range steps {
				if w.r.IntN(2) == 0 {
					w.writes()
				} else {
					w.web()
				}
				if t.Failed() {
					return
				}
			}
		})
	}
	t.Log(total)
	if ran < seeds {
		return
	}
	for what, least := range map[string]int{"되돌리기": 20, "다시 적용": 2, "되살리기": 60, "되살리기 거절": 8, "두 글 고르기": 3, "사용자의 말로 물린 바깥 글": 10, "들여옴": 20} {
		if !t.Failed() && total[what] < least {
			t.Errorf("섞은 것이 한쪽으로 쏠렸다: %s %d번", what, total[what])
		}
	}
}
