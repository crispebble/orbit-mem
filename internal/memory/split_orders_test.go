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
// 대체, T 같은 주제로 새로 저장, U 제 마지막 줄을 되돌림.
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
}

type orderScene struct {
	scripts []string
	turns   bool // 컴퓨터들이 번갈아 쓴다. 아니면 하나가 다 쓴 뒤에 다음이 쓴다
	only    []int
}

func (k orderScene) String() string {
	name := strings.Join(k.scripts, " ")
	if k.turns {
		name += " 번갈아"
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
	c      *clock
	server *Store
	writes [][]*orderWrite
	stands []map[string]Memory // 컴퓨터마다 끝에 서 있는, 그 쪽이 바꾼 현재값
}

type orderWrite struct {
	late Late
	made time.Time
	run  func(*Store) error
}

func orderStore(t *testing.T, c *clock, from *Store) *Store { return (&mixed{t: t, c: c}).open(from) }

// write는 컴퓨터 pc가 s에서 처음 돌린 쓰기다. 이름을 댄 기억은 oldID다.
func (w *orderWorld) write(s *Store, pc int, made time.Time, run func(*Store) error) (*orderWrite, error) {
	n := 0
	for _, ops := range w.writes {
		n += len(ops)
	}
	op := &orderWrite{made: made, run: run, late: Late{Op: fmt.Sprintf("l-%012x", n+1), Memory: fmt.Sprintf("m-%012x", 0xa0+n), First: true, Named: []string{oldID}}}
	if err := asLate(s, &op.late, made, made, run); err != nil {
		return nil, err
	}
	for id, b := range op.late.Seen { // 아직 보내지 않은 쓰기의 때는 서버가 준 것이 아니다
		if b.At = w.c.t.UnixMilli(); id != oldID {
			b.At = 0
		}
		op.late.Seen[id] = b
	}
	w.writes[pc] = append(w.writes[pc], op)
	return op, nil
}

func newOrderWorld(t *testing.T, k orderScene) (*orderWorld, error) {
	c := &clock{t: time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)}
	w := &orderWorld{c: c, server: orderStore(t, c, nil), writes: make([][]*orderWrite, len(k.scripts))}
	if err := asLate(w.server, &Late{Op: "l-1111000000aa", Memory: oldID}, c.t, c.t, saveBy(fact("기억", "바탕", "주제"))); err != nil {
		return nil, err
	}
	for pc, script := range k.scripts {
		s := orderStore(t, c, w.server)
		defer s.Close()
		name := string(rune('A' + pc))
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
			switch what {
			case 'E':
				run = updateAs(UpdateInput{ID: oldID, Body: textOf(fmt.Sprintf("%s의 글 %d", name, i+1)), Who: who})
			case 'S':
				run = updateAs(UpdateInput{ID: oldID, Body: textOf("같은 글"), Who: who})
			case 'R':
				run = updateAs(UpdateInput{ID: oldID, State: textOf(StateRemoved), Action: "remove", Who: who})
			case 'P':
				in := save(name+"의 새 기억", name+"의 새 글", "")
				in.Supersedes = []string{oldID}
				run = saveBy(in)
			case 'T':
				run = saveBy(save(name+"의 새 기억", name+"의 새 글", "주제"))
			case 'U':
				last := w.writes[pc][i-1].late.Op
				run = func(s *Store) error { _, err := s.Revert(last, who); return err }
			}
			if _, err := w.write(s, pc, c.t.Add(time.Hour+after), run); err != nil {
				return nil, fmt.Errorf("컴퓨터 %s의 %c: %w", name, what, err)
			}
		}
		if err := w.standsOn(s); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// standsOn은 끊긴 컴퓨터의 DB s에 서 있는 현재값을 더한다. 끊기기 전의 글 그대로인 것은 그 쪽이 바꾼 글이 아니다.
func (w *orderWorld) standsOn(s *Store) error {
	ms, err := s.List(StateCurrent)
	if err != nil {
		return err
	}
	before, err := w.server.List()
	if err != nil {
		return err
	}
	out := map[string]Memory{}
	for _, m := range ms {
		if !slices.ContainsFunc(before, func(b Memory) bool { return b.ID == m.ID && SameText(ContentOf(b), ContentOf(m)) }) {
			out[m.ID] = m
		}
	}
	w.stands = append(w.stands, out)
	return nil
}

// after는 쓰기를 order의 차례로 보낸 끝이다.
func (w *orderWorld) after(t *testing.T, order []int) orderStand {
	c := &clock{t: w.c.t.Add(48 * time.Hour)}
	s := orderStore(t, c, w.server)
	defer s.Close()
	next := make([]int, len(w.writes))
	for _, pc := range order {
		op := w.writes[pc][next[pc]]
		next[pc]++
		c.t = c.t.Add(time.Second)
		l := &Late{Op: op.late.Op, Memory: op.late.Memory, Seen: op.late.Seen, Mine: op.late.Mine, Undone: op.late.Undone, Made: op.made.UnixMilli()}
		if err := asLate(s, l, op.made, c.t, op.run); err != nil {
			return orderStand{wrong: orderRefused, what: err.Error()}
		}
	}
	return w.look(t, s)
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
	for _, s := range k.scripts {
		counts = append(counts, len(s))
	}
	all := orders(counts...)
	if k.only != nil {
		all = [][]int{k.only}
	}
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
	scenes := append(orderScenes(*ordersMax), orderFixed...)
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
				// 남의 것이 먼저 오면 아직 표시가 더 남는다
				if got := lostTexts(t, s); (len(got) != 0) != (order[0] == 1) {
					t.Errorf("표시 %q", got)
				}
			})
		}
	}
}

// ordersKnown은 아직 어긋나는 장면이다. 줄기만 한다: 여기 없는 장면이 어긋나거나, 있는 장면이 맞으면 실패한다.
var ordersKnown = map[string][]string{
	orderBases: {
		"E EE R 번갈아", "EE E P 번갈아", "EE E T", "EE P E 번갈아", "EE P S", "EE R E", "EE R P 번갈아", "EE R S 번갈아", "EE R T", "EE S P 번갈아",
		"EE S T", "EE T E", "EE T S 번갈아", "EE T T", "EP E", "P EE E 번갈아", "P EE S", "S EE R 번갈아", "SE S", "SE S E", "SU S E", "T EE E",
		"T EE S 번갈아", "T EE T", "T T EE",
	},
	orderHidden: {
		"E E P", "E E T", "E EE P", "E EE R 번갈아", "E EE T 번갈아", "E EU P", "E EU T 번갈아", "E P E", "E P EE 번갈아", "E P EU", "E P PU 번갈아",
		"E P RU 번갈아", "E P S", "E PU P 번갈아", "E PU T", "E R E", "E R EE 번갈아", "E R P", "E R S", "E R T", "E RU P 번갈아", "E RU T",
		"E S P", "E S T", "E T E", "E T EE 번갈아", "E T EU", "E T PU 번갈아", "E T RU 번갈아", "E T S", "E T T", "EE E P 번갈아", "EE E T",
		"EE P E 번갈아", "EE P S", "EE R E", "EE R T", "EE S P 번갈아", "EE S T", "EE T E", "EE T S 번갈아", "EE T T", "EUU E P", "EUU E PU",
		"P E E", "P E EE", "P E EU 번갈아", "P E PU", "P E RU", "P E S", "P EE E 번갈아", "P EE S", "P PU E", "P PU S 번갈아", "P S E",
		"P S EE 번갈아", "P S EU", "P S PU 번갈아", "P S RU 번갈아", "PU E P 번갈아", "PU E T", "PU P E 번갈아", "PU P S", "PU S P 번갈아", "PU S T",
		"PU T E", "PU T S 번갈아", "S E P", "S E T", "S EE P", "S EE R 번갈아", "S EE T 번갈아", "S EU P", "S EU T 번갈아", "S P E", "S P EE 번갈아",
		"S P EU", "S P PU 번갈아", "S P RU 번갈아", "S PU P 번갈아", "S PU T", "S R E", "S R EE 번갈아", "S R P", "S R T", "S RU P 번갈아", "S RU T",
		"S T E", "S T EE 번갈아", "S T EU", "S T PU 번갈아", "S T RU 번갈아", "S T T", "SE S E", "SU S E", "T E E", "T E EE 번갈아", "T E EU",
		"T E PU 번갈아", "T E RU 번갈아", "T E S", "T E T", "T EE E", "T EE S 번갈아", "T EE T", "T PU E 번갈아", "T PU S", "T S E", "T S EE",
		"T S EU 번갈아", "T S PU", "T S RU", "T S T", "T T E", "T T EE", "T T S", "T T T", "TU E T",
	},
	orderOther: {
		"E EE R 번갈아", "E P P", "E P T", "E RU P 번갈아", "E T P", "E T RU 번갈아", "EE P P", "EE P T 번갈아", "EE R E", "EE R T", "EE T P 번갈아",
		"EE T T", "P E P", "P E T", "P EE P", "P EE T 번갈아", "P P E", "P P EE 번갈아", "P P S", "P S P", "P S T", "P T E", "P T EE 번갈아",
		"P T S", "S EE R 번갈아", "S P P", "S P T", "S RU P 번갈아", "S T P", "S T RU 번갈아", "T E P", "T E RU 번갈아", "T EE P 번갈아", "T EE T",
		"T P E", "T P EE", "T P S", "T S P", "T S RU", "T T EE",
	},
	orderExtra: {
		"E EU E 번갈아", "E EU S", "E P P", "E P R", "E P T", "E PU P 번갈아", "E RU P 번갈아", "E T P", "E T PU 번갈아", "E T R", "E T RU 번갈아",
		"EE P P", "EE P R 번갈아", "EE P T 번갈아", "EE PU", "EE R 번갈아", "EE RU", "EE RU 번갈아", "EE S S 번갈아", "EE T P 번갈아", "EE T R",
		"EEU E RUUU", "ER E", "EU P P", "EU P T 번갈아", "EU R E", "EU R P 번갈아", "EU R S 번갈아", "EU R T", "EU RU 번갈아", "EU T P 번갈아",
		"EU T T", "P E P", "P E R", "P E T", "P EE P", "P EE R 번갈아", "P EE T 번갈아", "P EU P", "P EU T 번갈아", "P P E", "P P EE 번갈아",
		"P P EU", "P P S", "P PU P 번갈아", "P R E", "P R EE 번갈아", "P R S", "P RU E", "P RU P 번갈아", "P RU S 번갈아", "P S P", "P S R",
		"P S S", "P S T", "P T E", "P T EE 번갈아", "P T EU", "P T PU 번갈아", "P T RU 번갈아", "P T S", "PU E P 번갈아", "PU EE 번갈아",
		"PU P E 번갈아", "PU P R 번갈아", "PU P T 번갈아", "PU R P 번갈아", "PU S P 번갈아", "PU S S 번갈아", "PU T P 번갈아", "PU T S 번갈아", "PU T 번갈아",
		"R PU T 번갈아", "R RU T 번갈아", "R T PU", "R T RU", "RU E T 번갈아", "RU P P 번갈아", "RU P S 번갈아", "RU P 번갈아", "RU R T 번갈아",
		"RU S T 번갈아", "RU T E 번갈아", "RU T R 번갈아", "RU T T 번갈아", "S EU E 번갈아", "S P P", "S P R", "S P S", "S P T", "S PU P 번갈아",
		"S PU S 번갈아", "S RU P 번갈아", "S S E", "S S EE 번갈아", "S S EU", "S S P", "S S PU 번갈아", "S S RU 번갈아", "S S T", "S T P",
		"S T PU 번갈아", "S T R", "S T RU 번갈아", "S T S", "T E P", "T E PU 번갈아", "T E R", "T E RU 번갈아", "T EE P 번갈아", "T EE R",
		"T EU P 번갈아", "T EU T", "T P E", "T P EE", "T P EU 번갈아", "T P PU", "T P RU", "T P S", "T PU", "T PU E 번갈아", "T PU P",
		"T PU R 번갈아", "T PU S", "T PU T 번갈아", "T R E", "T R EE", "T R EU 번갈아", "T R PU", "T R RU", "T R S", "T RU", "T RU E 번갈아",
		"T RU P", "T RU R 번갈아", "T RU S", "T RU T 번갈아", "T S P", "T S PU", "T S R", "T S RU", "T S S", "T T EU 번갈아", "T T PU",
		"T T RU", "TE E",
	},
	orderValues: {
		"EE P R 번갈아", "P EE R 번갈아", "P R E", "P R EE 번갈아", "P R S", "R E R", "R EE R", "R P R", "R S R", "R T R",
	},
}
