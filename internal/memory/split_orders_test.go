package memory

import (
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 끊긴 컴퓨터 몇이 한 기억에 쓴 것을 가능한 모든 차례로 보내, 차례마다 끝이 약속대로인지 본다(docs/server.md 「두 컴퓨터가 같은 기억을
// 고쳤을 때」). 약속은 하나다: 쓴 쪽에 지금 서 있는 글은 서버의 현재값이거나 열린 표시가 꼭 하나 있고, 그 밖의 표시는 없다. 표시끼리
// 견주지 않고 쓴 쪽의 DB에서 바라는 것을 구하므로, 모든 차례가 함께 틀려도 잡는다.
//
//	go test ./internal/memory -run TestOrders_ -orders.only 'EUU E PU'
//	go test ./internal/memory -run TestOrders_ -orders.max 5 -timeout 1h

var (
	ordersOnly = flag.String("orders.only", "", "scene TestOrders_ runs, showing every order that is wrong")
	ordersMax  = flag.Int("orders.max", 4, "writes of a scene TestOrders_ makes up, at most")
	ordersList = flag.Bool("orders.list", false, "print what TestOrders_ finds wrong, as ordersKnown has it")
)

// orderScripts는 컴퓨터 하나가 하는 일이다. 글자마다 쓰기 하나다: E 글을 고침, S 모두가 쓰는 같은 글로 고침, R 치움, P 새 기억으로 지목해
// 대체, T 같은 주제로 새로 저장, U 제 마지막 줄을 되돌림, Q 제가 만든 새 기억을 또 새 기억으로 대체, B 앞 버전으로 되살림, C 사용자의 말로 고침, A 사용자의 말로 바탕을 다시
// 저장, W 웹의 글로 고침, N 웹의 글을 같은 주제로 새로 저장. 맨 앞의 G는 쓰기가 아니다: 그때까지 앞 컴퓨터들이 쓴 것을 서버에서 받고 시작한다.
var orderScripts = []string{"E", "EE", "EU", "EUU", "S", "R", "RU", "P", "PU", "T"}

// orderFixed는 만들어 내는 장면보다 긴 것 가운데 어긋난 적이 있는 것이다. only가 있으면 그 차례만 본다.
var orderFixed = []orderScene{
	{scripts: []string{"EUU", "E", "P"}},
	{scripts: []string{"EUU", "E", "PU"}},
	{scripts: []string{"EE", "RU"}},
	{scripts: []string{"EEU", "E", "RUUU"}, only: []int{0, 2, 2, 0, 2, 2, 1, 0}},
	{scripts: []string{"SE", "S"}},
	{scripts: []string{"SE", "S", "E"}},
	{scripts: []string{"SEU", "S"}},
	{scripts: []string{"SU", "S", "E"}},
	{scripts: []string{"TU", "E", "T"}},
	{scripts: []string{"TE", "E"}},
	{scripts: []string{"EP", "E"}},
	{scripts: []string{"EPU", "E"}},
	{scripts: []string{"ER", "E"}},
	{scripts: []string{"ERU", "E"}},
	{scripts: []string{"ETB", "T"}},
	{scripts: []string{"ETB", "E"}},
	{scripts: []string{"ETB", "E", "T"}},
	{scripts: []string{"ERB", "E"}},
	{scripts: []string{"EEB", "E"}},
	{scripts: []string{"EPB", "E"}},
	{scripts: []string{"EPB", "P"}},
	{scripts: []string{"S", "SE"}},
	{scripts: []string{"S", "SE", "E"}},
	{scripts: []string{"EEB", "P"}},
	{scripts: []string{"EEB", "PQ"}},
	{scripts: []string{"EEB", "QQ"}},
	{scripts: []string{"EEB", "RB"}},
	{scripts: []string{"EEB", "S", "E"}},
	{scripts: []string{"SEB", "S"}},
	{scripts: []string{"SEB", "P"}},
	{scripts: []string{"E", "GE", "E"}},
	{scripts: []string{"E", "GE", "EE"}},
	{scripts: []string{"E", "GE", "S"}},
	{scripts: []string{"E", "GS", "SE"}},
	{scripts: []string{"E", "GEU", "E"}},
	{scripts: []string{"E", "GSU", "SE"}},
	{scripts: []string{"E", "GSU", "SE"}, turns: true},
	{scripts: []string{"S", "GEU", "S"}},
	{scripts: []string{"EE", "GEU", "E"}, turns: true},
	{scripts: []string{"E", "GR", "E"}},
	{scripts: []string{"E", "GRU", "E"}},
	{scripts: []string{"E", "GP", "E"}},
	{scripts: []string{"E", "GPU", "E"}},
	{scripts: []string{"P", "GR", "E"}},
	{scripts: []string{"E", "GEB", "E"}},
	{scripts: []string{"EU", "GE", "E"}},
	{scripts: []string{"EPB", "EE"}},
	{scripts: []string{"EPB", "SE"}},
	{scripts: []string{"EPB", "RB"}},
	{scripts: []string{"EPB", "EEB"}},
	{scripts: []string{"EPB", "EEBU"}},
	{scripts: []string{"P", "GEBU", "E"}},
	{scripts: []string{"P", "GEBU", "P"}},
	{scripts: []string{"P", "GEBU", "S"}},
	{scripts: []string{"R", "GEBU", "E"}},
	{scripts: []string{"R", "GEBU", "P"}},
	{scripts: []string{"R", "GEBU", "S"}},
	{scripts: []string{"T", "GEBU", "E"}},
	{scripts: []string{"T", "GEBU", "P"}},
	{scripts: []string{"T", "GEBU", "S"}},
}

// trustScenes는 웹에서 온 기억을 여럿이 고친 장면이다: 둘이 하는 일의 모든 쌍과, 셋이 하나씩 하는 것 모두다. 믿는 쪽과 웹의 글이 함께 있는
// 것만 본다.
func trustScenes() (out []orderScene) {
	add := func(k ...string) {
		if all := strings.Join(k, ""); strings.ContainsAny(all, "CA") && strings.ContainsAny(all, "WNE") {
			out = append(out, orderScene{scripts: k, web: true})
		}
	}
	pairs := []string{"C", "A", "W", "N", "E", "R", "P", "T", "CC", "CU", "AU", "WW", "WU", "WR", "WP", "CR", "RU", "PU"}
	for _, a := range pairs {
		for _, b := range pairs {
			add(a, b)
		}
	}
	ones := []string{"C", "A", "W", "R", "P"}
	for _, a := range ones {
		for _, b := range ones {
			for _, c := range ones {
				add(a, b, c)
			}
		}
	}
	return out
}

type orderScene struct {
	scripts []string
	turns   bool // 컴퓨터들이 번갈아 쓴다. 아니면 하나가 다 쓴 뒤에 다음이 쓴다
	web     bool // 바탕이 웹에서 온 글이다
	only    []int
}

func (k orderScene) String() string {
	name := strings.Join(k.scripts, " ")
	if k.turns {
		name += " 번갈아"
	}
	if k.web {
		name += " 웹"
	}
	return name
}

// orderScenes는 컴퓨터 둘이나 셋이 모두 합해 max번까지 쓰는 장면 모두다. 쓴 때가 앞선 컴퓨터부터 늘어놓는다. 번갈아 쓴 것은 하나 걸러
// 하나다.
func orderScenes(max int) (out []orderScene) {
	var add func(k []string, left int)
	add = func(k []string, left int) {
		if len(k) > 1 {
			long := slices.ContainsFunc(k, func(s string) bool { return len(s) > 1 })
			out = append(out, orderScene{scripts: slices.Clone(k), turns: long && len(out)%2 == 1})
		}
		for _, s := range orderScripts {
			if len(k) < 3 && len(s) <= left {
				add(append(slices.Clone(k), s), left-len(s))
			}
		}
	}
	add(nil, max)
	return out
}

// 어긋나는 꼴이다.
const (
	orderHidden  = "글이 안 보임"
	orderExtra   = "표시가 더 있음"
	orderOther   = "다른 글이 표시됨"
	orderBases   = "공통 글이 갈림"
	orderValues  = "현재값이나 상태가 갈림"
	orderTrust   = "믿을 수 없는 글이 이김"
	orderRefused = "거절됨"
)

// orderStand는 한 차례가 끝난 서버에서 보는 것이다.
type orderStand struct {
	now    string // 현재값과 상태(pairStand에서 표시를 뺀 것)
	bodies string // 현재값의 본문
	marks  []string
	wrong  string // 어긋난 꼴
	what   string
}

// orderWorld는 한 장면의 서버와, 거기서 끊긴 컴퓨터들이 쓴 것이다.
type orderWorld struct {
	c       *clock
	server  *Store
	writes  [][]*orderWrite
	stands  []map[string]Memory // 컴퓨터마다 끝에 서 있는, 그 쪽이 바꾼 현재값
	again   []time.Time         // 컴퓨터마다 바탕을 사용자의 말로 다시 저장한 때. 그 글이 서 있을 때만 있다
	trusted bool                // 누군가의 쪽에 사용자나 AI의 글이 서 있다
	first   []int               // 누군가 받고 시작한 것(G): 이 차례로 먼저 왔다
}

type orderWrite struct {
	late Late
	made time.Time
	run  func(*Store) error
}

// byWords는 사용자의 말이다.
var byWords = Source{Kind: SourceQuote, Excerpt: "그 글로 하자"}

func orderStore(t *testing.T, c *clock, from *Store) *Store { return (&mixed{t: t, c: c}).open(from) }

// write는 컴퓨터 pc가 s에서 처음 돌린 쓰기다. 이름을 댄 기억은 named다.
func (w *orderWorld) write(s *Store, pc int, received map[string]int64, named string, made time.Time, run func(*Store) error) (*orderWrite, error) {
	n := 0
	for _, ops := range w.writes {
		n += len(ops)
	}
	op := &orderWrite{made: made, run: run, late: Late{Op: fmt.Sprintf("l-%012x", n+1), Memory: fmt.Sprintf("m-%012x", 0xa0+n), First: true, Named: []string{named}}}
	if err := asLate(s, &op.late, made, made, run); err != nil {
		return nil, err
	}
	for id, b := range op.late.Seen { // 아직 보내지 않은 쓰기의 때는 서버가 준 것이 아니다
		b.At = received[id]
		op.late.Seen[id] = b
	}
	w.writes[pc] = append(w.writes[pc], op)
	return op, nil
}

func newOrderWorld(t *testing.T, k orderScene) (*orderWorld, error) {
	c := &clock{t: time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)}
	w := &orderWorld{c: c, server: orderStore(t, c, nil), writes: make([][]*orderWrite, len(k.scripts))}
	base := fact("기억", "바탕", "주제")
	if k.web {
		base.Source = fromWeb
	}
	if err := asLate(w.server, &Late{Op: "l-1111000000aa", Memory: oldID}, c.t, c.t, saveBy(base)); err != nil {
		return nil, err
	}
	for pc, script := range k.scripts {
		s, received := orderStore(t, c, w.server), map[string]int64{oldID: c.t.UnixMilli()}
		defer func() { s.Close() }()
		var got []Memory                          // 받고 시작했을 때 서 있던 것
		name, heir := string(rune('A'+pc)), oldID // heir는 제가 마지막으로 만든 기억이다
		who := Who{Actor: ActorAI, Session: "s-" + name, Connection: DeviceConnection("d-" + name)}
		save := func(title, body, topic string) SaveInput {
			in := fact(title, body, topic)
			in.Session, in.Who = who.Session, who
			return in
		}
		for i, what := range script {
			after := time.Duration(pc*60+i) * time.Minute
			if k.turns {
				after = time.Duration(i*60+pc) * time.Minute
			}
			var run func(*Store) error
			named := oldID
			switch what {
			case 'G':
				s.Close()
				var err error
				if s, err = w.receives(t, pc, c.t.Add(time.Hour+after)); err != nil {
					return nil, err
				}
				for id, b := range seenNow(t, s) {
					received[id] = b.At
				}
				if got, err = s.List(StateCurrent); err != nil {
					return nil, err
				}
				continue
			case 'E':
				run = updateAs(UpdateInput{ID: oldID, Body: textOf(fmt.Sprintf("%s의 글 %d", name, i+1)), Who: who})
			case 'S':
				run = updateAs(UpdateInput{ID: oldID, Body: textOf("같은 글"), Who: who})
			case 'R':
				run = updateAs(UpdateInput{ID: oldID, State: textOf(StateRemoved), Action: "remove", Who: who})
			case 'P', 'Q':
				in := save(name+"의 새 기억", fmt.Sprintf("%s의 새 글 %d", name, i+1), "")
				if what == 'Q' {
					named = heir
				}
				in.Supersedes = []string{named}
				run = saveBy(in)
			case 'T', 'N':
				in := save(name+"의 새 기억", name+"의 새 글", "주제")
				if what == 'N' {
					in.Source = fromWeb
				}
				run = saveBy(in)
			case 'A':
				in := save("기억", "바탕", "주제")
				in.Source = byWords
				run = saveBy(in)
			case 'C', 'W':
				in := UpdateInput{ID: oldID, Body: textOf(fmt.Sprintf("%s의 글 %d", name, i+1)), Who: who, Sources: []Source{byWords}}
				if what == 'W' {
					in.Sources = []Source{fromWeb}
				}
				run = updateAs(in)
			case 'B':
				run = func(s *Store) error {
					m, err := s.Get(oldID)
					if err == nil {
						_, err = s.RestoreVersion(oldID, m.Version-1, who)
					}
					return err
				}
			case 'U':
				last := w.writes[pc][len(w.writes[pc])-1].late.Op
				run = func(s *Store) error { _, err := s.Revert(last, who); return err }
			}
			op, err := w.write(s, pc, received, named, c.t.Add(time.Hour+after), run)
			if err != nil {
				return nil, fmt.Errorf("컴퓨터 %s의 %c: %w", name, what, err)
			}
			if what == 'P' || what == 'Q' {
				heir = op.late.Memory
			}
		}
		if err := w.standsOn(s, got); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// standsOn은 끊긴 컴퓨터의 DB s에 서 있는 현재값을 더한다. 끊기기 전의 글 그대로인 것은 그 쪽이 바꾼 글이 아니고, 받은 글(got)은 그것을 쓴
// 쪽의 것이다. 받은 글이 끝에 서 있지 않으면 알고 지나간 것이니, 쓴 쪽에서도 뺀다.
func (w *orderWorld) standsOn(s *Store, got []Memory) error {
	ms, err := s.List(StateCurrent)
	if err != nil {
		return err
	}
	before, err := w.server.List()
	if err != nil {
		return err
	}
	in := func(list []Memory, m Memory) bool {
		return slices.ContainsFunc(list, func(b Memory) bool { return b.ID == m.ID && SameText(ContentOf(b), ContentOf(m)) })
	}
	out := map[string]Memory{}
	for _, m := range ms {
		w.trusted = w.trusted || !Untrusted(m.Trust)
		if !in(before, m) && !in(got, m) {
			out[m.ID] = m
		}
	}
	for _, stands := range w.stands {
		maps.DeleteFunc(stands, func(_ string, m Memory) bool { return in(got, m) && !in(ms, m) })
	}
	again := time.Time{}
	if m, err := s.Get(oldID); err == nil && m.State == StateCurrent && m.Body == "바탕" && m.Trust == TrustOwner {
		ops := w.writes[len(w.stands)]
		again = ops[len(ops)-1].made
	}
	w.stands, w.again = append(w.stands, out), append(w.again, again)
	return nil
}

// after는 쓰기를 order의 차례로 보낸 끝이다.
func (w *orderWorld) after(t *testing.T, order []int) orderStand {
	s, err := w.sent(t, order)
	defer s.Close()
	if err != nil {
		return orderStand{wrong: orderRefused, what: err.Error()}
	}
	return w.look(t, s)
}

// sent는 쓰기를 order의 차례로 보낸 서버다. 누군가 받고 시작한 것(first)은 쓴 뒤 바로 왔고, 나머지는 이틀 뒤에 왔다.
func (w *orderWorld) sent(t *testing.T, order []int) (*Store, error) {
	c := &clock{t: w.c.t}
	s := orderStore(t, c, w.server)
	next := make([]int, len(w.writes))
	for i, pc := range order {
		op := w.writes[pc][next[pc]]
		next[pc]++
		if c.t = op.made.Add(time.Second); i >= len(w.first) {
			c.t = w.c.t.Add(48*time.Hour + time.Duration(i+1)*time.Second)
		}
		l := &Late{Op: op.late.Op, Memory: op.late.Memory, Seen: op.late.Seen, Mine: op.late.Mine, Undone: op.late.Undone, Made: op.made.UnixMilli()}
		if err := asLate(s, l, op.made, c.t, op.run); err != nil {
			return s, err
		}
	}
	return s, nil
}

// receives는 컴퓨터 pc가 at에 서버에서 받은 것이다: 앞 컴퓨터들이 그때까지 쓴 것이 쓴 차례로 와 있다.
func (w *orderWorld) receives(t *testing.T, pc int, at time.Time) (*Store, error) {
	type one struct {
		pc   int
		made time.Time
	}
	var all []one
	for i, ops := range w.writes[:pc] {
		for _, op := range ops {
			if op.made.Before(at) {
				all = append(all, one{i, op.made})
			}
		}
	}
	slices.SortFunc(all, func(a, b one) int { return a.made.Compare(b.made) })
	w.first = nil
	for _, o := range all {
		w.first = append(w.first, o.pc)
	}
	s, err := w.sent(t, w.first)
	if err != nil {
		return s, err
	}
	return s, nil
}

// look은 서버 s를 약속과 견준다: 쓴 쪽에 선 글에서 서버의 현재값을 뺀 것이 열린 표시다.
func (w *orderWorld) look(t *testing.T, s *Store) orderStand {
	want := map[string]bool{}
	for _, stands := range w.stands {
		for id, m := range stands {
			now, err := s.Get(id)
			for err == nil && now.State == StateSuperseded && now.SupersededBy != "" {
				now, err = s.Get(now.SupersededBy)
			}
			if err != nil {
				return orderStand{wrong: orderHidden, what: err.Error()}
			}
			if now.State == StateCurrent && !SameText(ContentOf(now), ContentOf(m)) { // 치워진 기억에 온 글은 치움을 되돌릴 때 보인다
				want[now.ID+": "+m.Body] = true
			}
		}
	}
	heir := heirOf(t, s, oldID)
	for _, again := range w.again { // 이긴 글보다 나중에 다시 저장한 바탕은 밀린 글이다
		for pc, stands := range w.stands {
			if ops := w.writes[pc]; heir.State == StateCurrent && ops[len(ops)-1].made.Before(again) &&
				slices.ContainsFunc(slices.Collect(maps.Values(stands)), func(m Memory) bool { return m.Body == heir.Body }) {
				want[heir.ID+": 바탕"] = true
			}
		}
	}
	out := orderStand{marks: lostTexts(t, s)}
	var hidden, extra []string
	for _, l := range out.marks {
		one, _, _ := strings.Cut(l, " < ")
		if !want[one] {
			extra = append(extra, l)
		}
		delete(want, one)
	}
	hidden = slices.Sorted(maps.Keys(want))
	switch {
	case len(hidden) > 0 && len(extra) > 0:
		out.wrong = orderOther
	case len(hidden) > 0:
		out.wrong = orderHidden
	case len(extra) > 0:
		out.wrong = orderExtra
	}
	if w.trusted && heir.State == StateCurrent && Untrusted(heir.Trust) || w.gains(heir) {
		out.wrong = orderTrust
	}
	if out.wrong != "" {
		out.what = fmt.Sprintf("없는 표시 %q, 더 있는 표시 %q", hidden, extra)
	}
	var now, bodies []string
	for _, l := range strings.Split(pairStand(t, s), "\n") {
		if !strings.HasPrefix(l, "표시 ") {
			now = append(now, l)
		}
		if strings.HasPrefix(l, "현재값 ") {
			bodies = append(bodies, l)
		}
	}
	out.now, out.bodies = strings.Join(now, "\n"), strings.Join(bodies, "\n")
	return out
}

// gains는 쓴 쪽마다 믿을 수 없는 것으로 서 있는 글이 서버에서 사용자나 AI의 등급을 얻었는지다.
func (w *orderWorld) gains(heir Memory) bool {
	by := 0
	for _, stands := range w.stands {
		for _, m := range stands {
			if !SameText(ContentOf(m), ContentOf(heir)) {
				continue
			} else if by++; !Untrusted(m.Trust) {
				return false
			}
		}
	}
	return by > 0 && heir.State == StateCurrent && !Untrusted(heir.Trust)
}

// heirOf는 기억 id를 지금 대신하는 것이다.
func heirOf(t *testing.T, s *Store, id string) Memory {
	t.Helper()
	m := mustGet(t, s, id)
	for m.State == StateSuperseded && m.SupersededBy != "" {
		m = mustGet(t, s, m.SupersededBy)
	}
	return m
}

// orderName은 차례를 컴퓨터의 이름으로 적은 것이다.
func orderName(order []int) string {
	var b strings.Builder
	for _, pc := range order {
		b.WriteByte(byte('A' + pc))
	}
	return b.String()
}

// orderWrong은 장면 하나의 어긋난 꼴마다 그 보기 하나다.
func orderWrong(t *testing.T, k orderScene) (wrong map[string]string, ran int, err error) {
	w, err := newOrderWorld(t, k)
	if err != nil {
		return nil, 0, err
	}
	defer w.server.Close()
	var counts []int
	for _, ops := range w.writes {
		counts = append(counts, len(ops))
	}
	all := orders(counts...)
	if k.only != nil {
		all = [][]int{k.only}
	}
	all = slices.DeleteFunc(all, func(order []int) bool { return !slices.Equal(order[:len(w.first)], w.first) })
	wrong = map[string]string{}
	say := func(kind, what string) {
		if *ordersOnly != "" {
			wrong[kind] += "\n  " + what
		} else if wrong[kind] == "" {
			wrong[kind] = what
		}
	}
	first := map[string]struct{ order, marks string }{} // 현재값이 같은 차례끼리 표시의 공통 글을 견준다
	var stood, stoodBy string
	for _, order := range all {
		got := w.after(t, order)
		if got.wrong != "" {
			say(got.wrong, orderName(order)+": "+got.what)
			continue
		}
		marks := strings.Join(got.marks, ", ")
		if f, ok := first[got.bodies]; !ok {
			first[got.bodies] = struct{ order, marks string }{orderName(order), marks}
		} else if f.marks != marks {
			say(orderBases, fmt.Sprintf("%s: %s, %s: %s", f.order, f.marks, orderName(order), marks))
		}
		// 이긴 쓰기를 되돌렸을 때 밀려 있던 글은 현재값이 되지 않고 표시로 보인다. 어느 글이 그런지는 차례에 달렸다.
		if strings.Contains(strings.Join(k.scripts, ""), "U") {
			continue
		}
		if stood == "" {
			stood, stoodBy = got.now, orderName(order)
		} else if stood != got.now {
			say(orderValues, fmt.Sprintf("%s:\n%s\n%s:\n%s", stoodBy, stood, orderName(order), got.now))
		}
	}
	return wrong, len(all), nil
}

func TestOrders_무엇을_어느_차례로_보내도_쓴_쪽에_선_글은_현재값이거나_표시_하나다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	scenes := slices.Concat(orderScenes(*ordersMax), orderFixed, trustScenes())
	if *ordersOnly != "" {
		scenes = slices.DeleteFunc(scenes, func(k orderScene) bool { return k.String() != *ordersOnly })
	}
	known := map[string]map[string]bool{}
	for kind, names := range ordersKnown {
		known[kind] = map[string]bool{}
		for _, name := range names {
			known[kind][name] = true
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	found, ran := map[string][]string{}, 0
	next := make(chan orderScene)
	for range 4 {
		wg.Go(func() {
			for k := range next {
				wrong, n, err := orderWrong(t, k)
				mu.Lock()
				if ran += n; err != nil {
					t.Errorf("%s: %v", k, err)
				}
				for _, kind := range slices.Sorted(maps.Keys(wrong)) {
					if found[kind] = append(found[kind], k.String()); *ordersOnly != "" || !known[kind][k.String()] && !*ordersList {
						t.Errorf("%s, %s: %s", k, kind, wrong[kind])
					}
				}
				for kind, names := range known {
					if _, is := wrong[kind]; names[k.String()] && !is && err == nil && !*ordersList {
						t.Errorf("%s가 이제 맞다: ordersKnown의 「%s」에서 뺀다", k, kind)
					}
				}
				mu.Unlock()
			}
		})
	}
	for _, k := range scenes {
		next <- k
	}
	close(next)
	wg.Wait()
	t.Logf("장면 %d, 차례 %d", len(scenes), ran)
	for _, kind := range slices.Sorted(maps.Keys(found)) {
		t.Logf("%s: 장면 %d", kind, len(found[kind]))
		if *ordersList {
			slices.Sort(found[kind])
			for _, k := range found[kind] {
				t.Logf("\t%q,", k)
			}
		}
	}
}

// 세션이 글을 고쳤다가 옛 버전으로 되살린 뒤, 한쪽은 그 세션을 통째로 되돌리고 다른 쪽은 되살린 것만 되돌린다. 뒤의 것이 다시 세운 글을 쓴
// 줄은 앞의 것이 되돌렸다: 어느 것이 먼저 와도 그 글은 거둔 것이다.
func TestOrders_되돌린_줄의_글을_남의_되돌리기가_세웠어도_표시하지_않는다(t *testing.T) {
	for _, order := range orders(1, 1) {
		for _, later := range []bool{false, true} { // 세션 되돌리기가 나중에 쓴 것인지
			t.Run(fmt.Sprint(order, later), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, oldID, fact("포트", "8080", "포트"))
				c.t = c.t.Add(time.Minute)
				alreadyDone(t, s, "l-3333000000c2", "", editIn("s-a", UpdateInput{ID: oldID, Body: textOf("9090")}))
				c.t = c.t.Add(time.Minute)
				alreadyDone(t, s, "l-3333000000c3", "", func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, aiIn("s-a")); return err })
				w := goOffline(t, s, c, 2)
				at := []time.Duration{h10, h11}
				if later {
					at = []time.Duration{h11, h10}
				}
				ops := []*offlineWrite{
					w.pcs[0].writes(at[0], "", []string{oldID}, revertingSession("s-a")),
					w.pcs[1].writes(at[1], "", []string{oldID}, reverting("l-3333000000c3")),
				}
				c.t = c.t.Add(24 * time.Hour)
				for _, pc := range order {
					w.mustSend(ops[pc])
				}
				bodyIs(oldID, "8080")(t, s)
				if got := lostTexts(t, s); len(got) != 0 {
					t.Errorf("표시 %q", got)
				}
			})
		}
	}
}

// ordersKnown은 아직 어긋나는 장면이다. 줄기만 한다: 여기 없는 장면이 어긋나거나, 있는 장면이 맞으면 실패한다.
var ordersKnown = map[string][]string{
	orderTrust: { // 웹 글을 보고 출처 없이 고친 것은 AI가 쓴 글이라, 그새 믿게 된 기억도 고친다(webSplit)
		"A E 웹", "C E 웹", "CC E 웹", "CR E 웹", "E A 웹",
	},
	orderHidden: {
		"EPB EEBU", // 하나의 차례(BBBAABA)에서만이다. 그 글은 B의 되돌리기가 도로 세웠다
	},
	orderBases: {
		"E GSU SE", "EE GEU E 번갈아", "EPB EEB", "EPB EEBU", "P GR E", "SE S E",
		"CC WP 웹", "WP A 웹", "WP CC 웹",
	},
	orderValues: {
		"EPB E", "EPB EE", "EPB EEB", "EPB SE", "ETB E", // 되살리기는 서버에 있던 앞 글로 돌아간다
		"P GR E",             // 이미 대체된 기억을 치운 것과 더 나중의 고침
		"A R W 웹", "C R W 웹", // 치움보다 나중에 쓴 웹 글이 먼저 와 있으면 치움은 밀린 채다
	},
	orderExtra: {
		"EU EU", "EU PU", "EU RU 번갈아", "PU EU", "CU WU 웹", "WU CU 웹",
		"P GEBU E", "P GEBU P", "P GEBU S", "R GEBU E", "R GEBU P", "R GEBU S", "T GEBU E", "T GEBU P", "T GEBU S",
		"A WP 웹", // 남이 대체하기 전에 다시 저장한 글이다
	},
}
