package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// 서로 모르는 채 쓰는 컴퓨터들과 서버 하나다. 저마다 DB 하나를 쓴다: 컴퓨터는 끊기기 전에 받은 사본에서 쓰기를 처음 돌리고
// (Late.First), 거기서 얻은 바탕과 결과를 서버로 보낸다.
type apart struct {
	t      *testing.T
	server *Store
	c      *clock // 서버의 시계
	left   time.Time
	pcs    []*offlinePC
	ops    int
	line   map[*Store]string // 쓰기마다 시험이 붙인 이름 → 새 기억의 id
}

// offlinePC는 끊긴 컴퓨터 하나다. skew는 그 시계가 서버보다 앞선 만큼이다.
type offlinePC struct {
	w        *apart
	s        *Store
	conn     string // 이 컴퓨터의 연결
	skew     time.Duration
	received map[string]int64 // 받아 둔 기억의 고친 때. 아직 보내지 않은 새 기억은 없다
	splits   []string
	waiting  []*offlineWrite
}

// offlineWrite는 컴퓨터가 적어 둔 쓰기 하나다.
type offlineWrite struct {
	late Late
	made time.Time // 쓴 컴퓨터의 시계
	pc   *offlinePC
	run  func(*Store) error
	err  error // 서버가 준 것
}

// goOffline은 서버의 지금을 받은 컴퓨터 n대를 끊는다.
func goOffline(t *testing.T, server *Store, c *clock, n int) *apart {
	t.Helper()
	w := &apart{t: t, server: server, c: c, left: c.t}
	for i := range n {
		pc := &offlinePC{w: w, conn: DeviceConnection(fmt.Sprintf("d-%d-%d", c.t.Unix(), i))}
		w.pcs = append(w.pcs, pc)
		pc.receive()
	}
	return w
}

// receive는 서버의 지금을 새로 받는다.
func (p *offlinePC) receive() {
	t := p.w.t
	t.Helper()
	p.s = copyOf(t, p.w.server, p.w.c)
	p.received = map[string]int64{}
	for id, b := range seenNow(t, p.s) {
		p.received[id] = b.At
	}
	p.splits = nil
	open, err := p.s.OpenSplits(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, of := range open {
		for _, one := range of {
			p.splits = append(p.splits, one.ID)
		}
	}
}

// writes는 끊긴 지 after 뒤에 이 컴퓨터가 run을 부른 것이다. memory는 새로 만들 기억의 id, named는 이름을 댄 기억이다.
func (p *offlinePC) writes(after time.Duration, memory string, named []string, run func(*Store) error) *offlineWrite {
	t := p.w.t
	t.Helper()
	p.w.ops++
	op := &offlineWrite{late: Late{Op: fmt.Sprintf("l-%012x", p.w.ops), Memory: memory, First: true, Named: named, Splits: p.splits},
		made: p.w.left.Add(after + p.skew), pc: p, run: run}
	lateConns.Store(&op.late, p.conn)
	if err := asLate(p.s, &op.late, op.made, op.made, run); err != nil {
		t.Fatalf("끊긴 컴퓨터의 쓰기: %v", err)
	}
	for id, b := range op.late.Seen {
		b.At = p.received[id]
		op.late.Seen[id] = b
	}
	p.waiting = append(p.waiting, op)
	return op
}

// send는 쓰기 하나를 서버의 지금 서버로 보낸다.
func (w *apart) send(op *offlineWrite) *Late {
	w.t.Helper()
	w.c.t = w.c.t.Add(time.Second)
	l := &Late{Op: op.late.Op, Memory: op.late.Memory, Seen: op.late.Seen, Mine: op.late.Mine, Splits: op.late.Splits, Undone: op.late.Undone, Made: op.made.UnixMilli()}
	made := MadeAt(w.c.t.UnixMilli(), w.c.t.Add(op.pc.skew).UnixMilli(), op.made.UnixMilli(), l.Seen)
	lateConns.Store(l, op.pc.conn)
	op.err = asLate(w.server, l, time.UnixMilli(made), w.c.t, op.run)
	soundStore(w.t, w.server)
	if op.err == nil {
		sameNotesAgain(w.t, w.server, l)
	}
	return l
}

// sameNotesAgain은 적용된 쓰기가 다시 왔을 때 op를 어디에서 찾든 처음의 알림을 주는지 본다.
func sameNotesAgain(t *testing.T, s *Store, first *Late) {
	t.Helper()
	again := &Late{Op: first.Op}
	if err := asLate(s, again, s.Now(), s.Now(), func(s *Store) error { _, _, _, err := s.Applied(); return err }); err != nil {
		t.Fatal(err)
	}
	if again.Outcome != LateAlready || !slices.Equal(again.Notes, first.Notes) {
		t.Errorf("다시 온 %s: %q %v, 처음 %q %v", first.Op, again.Outcome, again.Notes, first.Outcome, first.Notes)
	}
	// 사본에는 save_requests가 없다: 원장 줄만으로도 같은 알림이다.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM save_requests`); err != nil {
		t.Fatal(err)
	}
	lines, err := opLinesTx(tx, first.Op)
	if err != nil {
		t.Fatal(err)
	}
	r, ok, err := opTx(tx, first.Op)
	if err != nil || ok != (len(lines) > 0) || ok && !slices.Equal(r.notes, first.Notes) {
		t.Errorf("원장의 %s: %v %v %v, 처음 %v", first.Op, ok, r.notes, err, first.Notes)
	}
}

func (w *apart) mustSend(op *offlineWrite) *Late {
	w.t.Helper()
	l := w.send(op)
	if op.err != nil {
		w.t.Fatalf("서버로 보낸 쓰기: %q %v", l.Outcome, op.err)
	}
	return l
}

// soundStore는 어떤 쓰기 뒤에도 참이어야 하는 것을 본다.
func soundStore(t *testing.T, s *Store) {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	seats, state := map[string]string{}, map[string]string{}
	core := map[string]int{}
	for _, m := range ms {
		state[m.ID] = m.State
		m, err := getTx(s.db, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if m.SupersededBy != "" {
			if _, err := getTx(s.db, m.SupersededBy); err != nil {
				t.Errorf("%s를 대체했다는 %s가 없다: %v", m.ID, m.SupersededBy, err)
			}
		}
		if seat := seatOf(m, m.Trust); seat != "" {
			if other := seats[seat]; other != "" {
				t.Errorf("한 자리 %s에 현재값이 둘이다: %s %s", seat, other, m.ID)
			}
			seats[seat] = m.ID
		}
		if m.State == StateCurrent && m.Pinned {
			core[m.Scope] += CoreRunes(m)
		}
		vs, err := s.History(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		last := vs[len(vs)-1]
		if last.Version != m.Version || last.Memory.Title != m.Title || last.Memory.Body != m.Body || last.Memory.State != m.State || last.Action == actionSplitLost {
			t.Errorf("%s의 마지막 버전이 지금과 다르다: %+v, 지금 %+v", m.ID, last, m)
		}
		var tags, aliases string
		if err := s.db.QueryRow(`SELECT tags, aliases FROM memories WHERE id=?`, m.ID).Scan(&tags, &aliases); err != nil {
			t.Fatal(err)
		}
		title, keys, body := indexFields(m.Title, m.Topic, tags, aliases, m.Body)
		var got [3]string
		if err := s.db.QueryRow(`SELECT f.title, f.keys, f.body FROM memory_fts f JOIN memory_index i ON i.rowid=f.rowid WHERE i.memory_id=?`, m.ID).Scan(&got[0], &got[1], &got[2]); err != nil || got != [3]string{title, keys, body} {
			t.Errorf("%s의 색인이 지금 글이 아니다: %q %v", m.ID, got, err)
		}
	}
	for scope, used := range core {
		if used > CoreLimit(scope) {
			t.Errorf("%s 핵심이 한도를 넘었다: %d", scope, used)
		}
	}
	flags, err := s.OpenFlags()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range flags {
		if f.Kind != FlagSplit {
			continue
		}
		if state[f.MemoryID] != StateCurrent {
			t.Errorf("현재값이 아닌 기억 %s(%s)에 열린 표시 %+v", f.MemoryID, state[f.MemoryID], f)
		}
	}
	splits, err := s.OpenSplits(nil)
	if err != nil {
		t.Fatal(err)
	}
	for id, of := range splits {
		for _, one := range of {
			if one.Lost.Title == "" || one.Lost.At == 0 {
				t.Errorf("%s의 표시에 밀린 글이 없다: %+v", id, one)
			}
		}
	}
}

// valueNow는 현재값 하나에서 시계와 차례에 매이지 않는 것이다.
type valueNow struct {
	kind, scope, topic, title, body, tags, aliases, tools string
	pinned                                                bool
	days                                                  int
}

func currentValues(t *testing.T, s *Store) map[string]valueNow {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]valueNow{}
	sorted := func(l []string) string { return strings.Join(slices.Sorted(slices.Values(l)), ",") }
	for _, m := range ms {
		if m.State == StateCurrent {
			out[m.ID] = valueNow{m.Kind, m.Scope, m.Topic, m.Title, m.Body, sorted(m.Tags), sorted(m.Aliases), sorted(m.Tools), m.Pinned, reviewPeriod(m.ReviewDays)}
		}
	}
	return out
}

// lostTexts는 열린 표시마다 「기억: 밀린 글 < 공통 글」이다.
func lostTexts(t *testing.T, s *Store) []string {
	t.Helper()
	splits, err := s.OpenSplits(nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for id, of := range splits {
		for _, one := range of {
			base := one.Base.Body
			if one.Base.At < 0 {
				base = "?"
			}
			out = append(out, id+": "+one.Lost.Body+" < "+base)
		}
	}
	slices.Sort(out)
	return out
}

// textKeptIn은 body가 어느 기억의 이력에 있는지 본다.
func textKeptIn(t *testing.T, s *Store, body string) bool {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		vs, err := s.History(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(vs, func(v Version) bool { return v.Memory.Body == body }) {
			return true
		}
	}
	return false
}

// orders는 컴퓨터마다의 차례를 지키며 쓰기 counts[i]개씩을 섞는 모든 차례다. 값은 컴퓨터의 번호다.
func orders(counts ...int) [][]int {
	var out [][]int
	var walk func(got, left []int)
	walk = func(got, left []int) {
		done := true
		for i := range left {
			if left[i] > 0 {
				done = false
				rest := slices.Clone(left)
				rest[i]--
				walk(append(slices.Clone(got), i), rest)
			}
		}
		if done {
			out = append(out, got)
		}
	}
	walk(nil, counts)
	return out
}

// splitCase는 표의 한 줄이다. 어느 차례로 보내도 끝의 현재값이 같아야 하고, want가 그것을 본다.
type splitCase struct {
	name   string
	setup  func(t *testing.T, s *Store)
	writes func(w *apart)
	// counts는 컴퓨터마다의 쓰기 수다. 비우면 한 번씩이다.
	counts []int
	// lost는 끝에 열려 있어야 하는 표시(lostTexts), notes는 두 쓰기에서 나온 알림의 종류다.
	lost  []string
	notes []string
	// texts는 끝에 이력이나 현재값에 있어야 하는 본문이다.
	texts []string
	want  func(t *testing.T, s *Store)
	// ends는 마지막에 온 쓰기의 컴퓨터마다의 lost다. 공통 글을 누가 알았는지가 차례에 달린 줄에만 쓴다.
	ends map[int][]string
	// lostBy는 lost가 차례마다 다를 때 그것을 구한다.
	lostBy func(order []int) []string
	// loose는 두 차례의 현재값 비교에서 빼는 까닭이다.
	loose string
}

func (k splitCase) run(t *testing.T) {
	t.Helper()
	counts := k.counts
	if counts == nil {
		counts = []int{1, 1}
	}
	var first map[string]valueNow
	for _, order := range orders(counts...) {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			s, c := newTestStore(t)
			k.setup(t, s)
			c.t = c.t.Add(time.Hour)
			w := goOffline(t, s, c, len(counts))
			k.writes(w)
			c.t = c.t.Add(24 * time.Hour)
			next := make([]int, len(counts))
			var notes []string
			for _, pc := range order {
				l := w.mustSend(w.pcs[pc].waiting[next[pc]])
				next[pc]++
				for _, n := range l.Notes {
					notes = append(notes, n.Kind)
				}
			}
			slices.Sort(notes)
			if !slices.Equal(notes, k.notes) {
				t.Errorf("알림 %v, 바라는 것 %v", notes, k.notes)
			}
			lost := k.lost
			if k.ends != nil {
				lost = k.ends[order[len(order)-1]]
			} else if k.lostBy != nil {
				lost = k.lostBy(order)
			}
			if got := lostTexts(t, s); !slices.Equal(got, lost) {
				t.Errorf("열린 표시 %q, 바라는 것 %q", got, lost)
			}
			for _, body := range k.texts {
				if !textKeptIn(t, s, body) {
					t.Errorf("글 %q이 사라졌다", body)
				}
			}
			if k.want != nil {
				k.want(t, s)
			}
			if now := currentValues(t, s); first == nil {
				first = now
			} else if k.loose == "" && !maps.Equal(first, now) {
				t.Errorf("보낸 차례에 따라 현재값이 다르다:\n먼저 %+v\n지금 %+v", first, now)
			}
		})
	}
}

const (
	oldID = "m-000000000001" // 끊기기 전부터 있던 기억
	aID   = "m-00000000000a" // 컴퓨터 A가 만든 기억
	bID   = "m-00000000000b"
	cID   = "m-00000000000c"
)

func seedMemory(t *testing.T, s *Store, id string, in SaveInput) {
	t.Helper()
	l := &Late{Op: "l-1111" + id[len(id)-8:], Memory: id}
	if err := asLate(s, l, s.Now(), s.Now(), saveBy(in)); err != nil {
		t.Fatal(err)
	}
}

func seeded(in SaveInput) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) { t.Helper(); seedMemory(t, s, oldID, in) }
}

func bodyEdit(id, body string) func(*Store) error { return updateBy(UpdateInput{ID: id, Body: &body}) }
func tagEdit(id string, tags ...string) func(*Store) error {
	return updateBy(UpdateInput{ID: id, Tags: &tags})
}
func topicEdit(id, topic string) func(*Store) error {
	return updateBy(UpdateInput{ID: id, Topic: &topic})
}
func removal(id string) func(*Store) error {
	state := StateRemoved
	return updateBy(UpdateInput{ID: id, State: &state, Action: "remove"})
}
func pinning(id string, on bool) func(*Store) error {
	return func(s *Store) error { _, _, err := s.SetPin(id, on, ai); return err }
}
func reviewing(id string, days int) func(*Store) error {
	return func(s *Store) error { _, _, err := s.ReviewedWith(id, days, ai); return err }
}
func replacing(in SaveInput, old string) func(*Store) error {
	in.Supersedes = []string{old}
	return saveBy(in)
}

func bodyIs(id, body string) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		if m, err := s.Get(id); err != nil || m.State != StateCurrent || m.Body != body {
			t.Errorf("%s: %s %q %v, 바라는 글 %q", id, m.State, m.Body, err, body)
		}
	}
}

func stateIs(id, state, by string) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		if m, err := s.Get(id); err != nil || m.State != state || m.SupersededBy != by {
			t.Errorf("%s: %s←%s %v, 바라는 것 %s←%s", id, m.State, m.SupersededBy, err, state, by)
		}
	}
}

func all(checks ...func(t *testing.T, s *Store)) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		for _, check := range checks {
			check(t, s)
		}
	}
}

const (
	h10 = 1 * time.Hour
	h11 = 2 * time.Hour
	h12 = 3 * time.Hour
	h13 = 4 * time.Hour
)

// two는 A가 atA에 a를, B가 atB에 b를 쓴 것이다. 이름을 댄 기억은 oldID다.
func two(atA time.Duration, a func(*Store) error, atB time.Duration, b func(*Store) error) func(w *apart) {
	return func(w *apart) {
		w.t.Helper()
		w.pcs[0].writes(atA, aID, []string{oldID}, a)
		w.pcs[1].writes(atB, bID, []string{oldID}, b)
	}
}

func fact(title, body, topic string) SaveInput { return lateSave(title, body, topic) }

func TestLate_같은_기억을_두_컴퓨터가_고치면_어느_차례로_와도_같다(t *testing.T) {
	base := seeded(fact("기억", "바탕", "주제"))
	pinned := fact("기억", "바탕", "주제")
	pinned.Pin = true
	tagged := fact("기억", "바탕", "주제")
	tagged.Tags = []string{"처음", "뺄것"}
	manyTags := fact("기억", "바탕", "주제")
	manyTags.Tags = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}
	tagsAre := func(want string) func(t *testing.T, s *Store) {
		return func(t *testing.T, s *Store) {
			t.Helper()
			if got := currentValues(t, s)[oldID].tags; got != want {
				t.Errorf("태그 %q, 바라는 것 %q", got, want)
			}
		}
	}
	pinnedIs := func(want bool) func(t *testing.T, s *Store) {
		return func(t *testing.T, s *Store) {
			t.Helper()
			if got := currentValues(t, s)[oldID].pinned; got != want {
				t.Errorf("핵심 %v, 바라는 것 %v", got, want)
			}
		}
	}
	aliases := func(list ...string) func(*Store) error { return updateBy(UpdateInput{ID: oldID, Aliases: &list}) }
	tools := func(list ...string) func(*Store) error { return updateBy(UpdateInput{ID: oldID, Tools: &list}) }
	kind := func(k string) func(*Store) error { return updateBy(UpdateInput{ID: oldID, Kind: &k}) }
	scope := func(sc string) func(*Store) error { return updateBy(UpdateInput{ID: oldID, Scope: &sc}) }
	days := func(n int) func(*Store) error { return updateBy(UpdateInput{ID: oldID, ReviewAfterDays: n}) }
	for _, k := range []splitCase{
		{name: "한쪽은 글 한쪽은 태그", setup: base, writes: two(h10, bodyEdit(oldID, "A의 글"), h11, tagEdit(oldID, "B의 태그")),
			want: all(bodyIs(oldID, "A의 글"), tagsAre("B의 태그"))},
		{name: "글을 둘 다, A가 나중", setup: base, writes: two(h11, bodyEdit(oldID, "A의 글"), h10, bodyEdit(oldID, "B의 글")),
			lost: []string{oldID + ": B의 글 < 바탕"}, want: bodyIs(oldID, "A의 글")},
		{name: "글을 둘 다, B가 나중", setup: base, writes: two(h10, bodyEdit(oldID, "A의 글"), h11, bodyEdit(oldID, "B의 글")),
			lost: []string{oldID + ": A의 글 < 바탕"}, want: bodyIs(oldID, "B의 글")},
		{name: "띄어쓰기만 다르면 같은 글", setup: base, writes: two(h11, bodyEdit(oldID, "같은  글"), h10, bodyEdit(oldID, "같은 글")),
			loose: "띄어쓰기는 먼저 온 쪽의 것이다"},
		{name: "태그를 둘 다", setup: seeded(tagged), writes: two(h10, tagEdit(oldID, "처음", "A"), h11, tagEdit(oldID, "처음", "뺄것", "B")),
			want: tagsAre("A,B,처음")},
		{name: "태그가 한도를 넘음", setup: seeded(manyTags), loose: "먼저 온 쪽의 태그를 둔다",
			writes: two(h10, tagEdit(oldID, "1", "2", "3", "4", "5", "6", "7", "8", "9", "A"), h11, tagEdit(oldID, "1", "2", "3", "4", "5", "6", "7", "8", "9", "B")),
			want: func(t *testing.T, s *Store) {
				if m, _ := s.Get(oldID); len(m.Tags) != 10 {
					t.Errorf("태그 %v", m.Tags)
				}
			}},
		{name: "별칭을 둘 다", setup: base, writes: two(h10, aliases("에이"), h11, aliases("비")),
			want: func(t *testing.T, s *Store) {
				if got := currentValues(t, s)[oldID].aliases; got != "비,에이" {
					t.Errorf("별칭 %q", got)
				}
			}},
		{name: "도구를 둘 다", setup: base, writes: two(h10, tools("Bash"), h11, tools("Edit")),
			want: func(t *testing.T, s *Store) {
				if got := currentValues(t, s)[oldID].tools; got != "Bash,Edit" {
					t.Errorf("도구 %q", got)
				}
			}},
		{name: "주제를 둘 다", setup: base, writes: two(h11, topicEdit(oldID, "a 주제"), h10, topicEdit(oldID, "b 주제")),
			want: func(t *testing.T, s *Store) {
				if got := currentValues(t, s)[oldID].topic; got != "a 주제" {
					t.Errorf("주제 %q", got)
				}
			}},
		{name: "종류를 둘 다", setup: base, writes: two(h10, kind(KindLesson), h11, kind(KindDecision)),
			want: func(t *testing.T, s *Store) {
				if got := currentValues(t, s)[oldID].kind; got != KindDecision {
					t.Errorf("종류 %q", got)
				}
			}},
		{name: "적용 대상을 둘 다", setup: base, writes: two(h11, scope("product:a"), h10, scope("product:b")),
			want: func(t *testing.T, s *Store) {
				if got := currentValues(t, s)[oldID].scope; got != "product:a" {
					t.Errorf("대상 %q", got)
				}
			}},
		{name: "재검토 주기를 둘 다", setup: base, writes: two(h11, days(30), h10, days(200)),
			want: func(t *testing.T, s *Store) {
				if got := currentValues(t, s)[oldID].days; got != 30 {
					t.Errorf("주기 %d", got)
				}
			}},
		{name: "한쪽은 글 한쪽은 핵심에 올림", setup: base, writes: two(h10, bodyEdit(oldID, "A의 글"), h11, pinning(oldID, true)),
			want: all(bodyIs(oldID, "A의 글"), pinnedIs(true))},
		{name: "한쪽은 글 한쪽은 핵심에서 내림", setup: seeded(pinned), writes: two(h11, bodyEdit(oldID, "A의 글"), h10, pinning(oldID, false)),
			want: all(bodyIs(oldID, "A의 글"), pinnedIs(false))},
	} {
		t.Run(k.name, k.run)
	}
}

func TestLate_치우거나_대체한_것과_고친_것이_부딪치면_어느_차례로_와도_같다(t *testing.T) {
	base := seeded(fact("기억", "바탕", "주제"))
	noTopic := seeded(fact("다른 기억", "본문", ""))
	newer, other := fact("새 기억", "새 글", "주제"), fact("또 새 기억", "또 새 글", "다른 주제")
	pinned := fact("기억", "바탕", "주제")
	pinned.Pin = true
	for _, k := range []splitCase{
		{name: "치움과 글, 고침이 나중", setup: base, writes: two(h11, bodyEdit(oldID, "고친 글"), h10, removal(oldID)), want: bodyIs(oldID, "고친 글")},
		{name: "치움과 글, 치움이 나중", setup: base, writes: two(h10, bodyEdit(oldID, "고친 글"), h11, removal(oldID)),
			notes: []string{noteKeptRemoved}, texts: []string{"고친 글"}, want: stateIs(oldID, StateRemoved, "")},
		{name: "치움과 태그", setup: base, writes: two(h11, tagEdit(oldID, "나중 태그"), h10, removal(oldID)), want: stateIs(oldID, StateRemoved, "")},
		{name: "주제로 대체와 옛 기억의 글, 고침이 나중", setup: base, writes: two(h11, bodyEdit(oldID, "고친 글"), h10, saveBy(newer)),
			lost: []string{bID + ": 고친 글 < 바탕"}, want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "새 글"))},
		{name: "지목한 대체와 옛 기억의 글, 고침이 먼저", setup: base, writes: two(h10, bodyEdit(oldID, "고친 글"), h11, replacing(other, oldID)),
			lost: []string{bID + ": 고친 글 < 바탕"}, want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "또 새 글"))},
		{name: "지목한 대체와 옛 기억의 글, 고침이 나중", setup: base, writes: two(h12, bodyEdit(oldID, "고친 글"), h11, replacing(other, oldID)),
			lost: []string{bID + ": 고친 글 < 바탕"}, want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "또 새 글"))},
		{name: "대체와 옛 기억의 태그", setup: base, writes: two(h12, tagEdit(oldID, "태그"), h11, saveBy(newer)), want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "새 글"))},
		{name: "대체와 옛 기억을 핵심에 올림", setup: base, writes: two(h12, pinning(oldID, true), h11, saveBy(newer)),
			want: func(t *testing.T, s *Store) {
				if !currentValues(t, s)[bID].pinned {
					t.Error("새 기억이 핵심을 잇지 않았다")
				}
			}},
		{name: "대체와 옛 기억을 핵심에서 내림", setup: seeded(pinned), writes: two(h12, pinning(oldID, false), h11, saveBy(newer)),
			want: func(t *testing.T, s *Store) {
				if currentValues(t, s)[bID].pinned {
					t.Error("내린 핵심을 새 기억이 이었다")
				}
			}},
		{name: "같은 주제를 둘 다 새로 저장", setup: noTopic, writes: two(h11, saveBy(fact("A의 값", "A의 글", "포트")), h10, saveBy(fact("B의 값", "B의 글", "포트"))),
			lost: []string{aID + ": B의 글 < "}, want: all(bodyIs(aID, "A의 글"), stateIs(bID, StateSuperseded, aID))},
		{name: "같은 옛 기억을 다른 주제의 새 기억으로 대체", setup: base, writes: two(h10, replacing(fact("A의 값", "A의 글", "가"), oldID), h11, replacing(fact("B의 값", "B의 글", "나"), oldID)),
			want: all(bodyIs(aID, "A의 글"), bodyIs(bID, "B의 글"))},
		{name: "주제 없이 제목만 같은 새 기억", setup: noTopic, writes: two(h10, saveBy(fact("같은 제목", "A의 글", "")), h11, saveBy(fact("같은 제목", "B의 글", ""))),
			want: all(bodyIs(aID, "A의 글"), bodyIs(bID, "B의 글"))},
		{name: "같은 글의 새 기억", setup: noTopic, writes: two(h10, saveBy(fact("같은 제목", "같은 글", "")), h11, saveBy(fact("같은 제목", "같은 글", ""))),
			loose: "먼저 온 기억이 남는다", want: func(t *testing.T, s *Store) {
				if now := currentValues(t, s); len(now) != 2 {
					t.Errorf("같은 글이 둘이다: %+v", now)
				}
			}},
		{name: "같은 글의 새 기억을 한쪽은 핵심에 올림", setup: noTopic, loose: "먼저 온 기억이 남는다",
			writes: two(h10, saveBy(fact("같은 제목", "같은 글", "")), h11, saveBy(func() SaveInput {
				in := fact("같은 제목", "같은 글", "")
				in.Pin = true
				return in
			}())), want: func(t *testing.T, s *Store) {
				now := currentValues(t, s)
				if len(now) != 2 || !now[aID].pinned && !now[bID].pinned {
					t.Errorf("하나만 남아 핵심에 있어야 한다: %+v", now)
				}
			}},
		{name: "옮긴 주제에 다른 쪽의 새 기억, 옮긴 것이 나중", setup: base, writes: two(h11, topicEdit(oldID, "포트"), h10, saveBy(fact("B의 값", "B의 글", "포트"))),
			lost: []string{oldID + ": B의 글 < "}, want: all(bodyIs(oldID, "바탕"), stateIs(bID, StateSuperseded, oldID))},
		{name: "옮긴 주제에 다른 쪽의 새 기억, 새 기억이 나중", setup: base, writes: two(h10, topicEdit(oldID, "포트"), h11, saveBy(fact("B의 값", "B의 글", "포트"))),
			lost: []string{bID + ": 바탕 < "}, want: all(bodyIs(bID, "B의 글"), stateIs(oldID, StateSuperseded, bID))},
		{name: "주제로 대체와 옛 기억의 주제 옮김", setup: base, writes: two(h10, topicEdit(oldID, "다른 주제"), h11, saveBy(newer)),
			want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "새 글"))},
		{name: "핵심인 옛 기억을 다른 주제의 새 기억으로 대체", setup: seeded(pinned),
			writes: two(h10, replacing(fact("A의 값", "A의 글", "가"), oldID), h11, replacing(fact("B의 값", "B의 글", "나"), oldID)),
			want: func(t *testing.T, s *Store) {
				if now := currentValues(t, s); !now[aID].pinned || !now[bID].pinned {
					t.Errorf("핵심을 한쪽만 이었다: %+v", now)
				}
			}},
		{name: "핵심인 옛 기억의 치움과 주제로 대체", setup: seeded(pinned), writes: two(h11, removal(oldID), h10, saveBy(newer)),
			want: func(t *testing.T, s *Store) {
				if !currentValues(t, s)[bID].pinned {
					t.Error("새 기억이 핵심을 잇지 않았다")
				}
			}},
		{name: "서로의 주제로 맞바꿔 옮김", setup: func(t *testing.T, s *Store) {
			base(t, s)
			seedMemory(t, s, cID, fact("맞은편 기억", "맞은편 글", "건너편"))
		}, writes: func(w *apart) {
			w.pcs[0].writes(h10, "", []string{oldID}, topicEdit(oldID, "건너편"))
			w.pcs[1].writes(h11, "", []string{cID}, topicEdit(cID, "주제"))
		}, want: all(bodyIs(cID, "맞은편 글"), stateIs(oldID, StateSuperseded, cID))},
	} {
		t.Run(k.name, k.run)
	}
	t.Run("치운 기억을 나중에 고쳤는데 그 주제에 새 기억이 있음", splitCase{setup: base, counts: []int{1, 2}, writes: func(w *apart) {
		w.pcs[0].writes(h12, "", []string{oldID}, bodyEdit(oldID, "고친 글"))
		w.pcs[1].writes(h10, "", []string{oldID}, removal(oldID))
		w.pcs[1].writes(h11, bID, nil, saveBy(newer))
		// 새 기억이 마지막에 오면 그것을 쓴 쪽은 고친 글을 만난 적이 없어 공통 글을 대지 못한다.
	}, ends: map[int][]string{0: {bID + ": 고친 글 < 바탕"}, 1: {bID + ": 고친 글 < "}}, texts: []string{"고친 글"}, want: bodyIs(bID, "새 글")}.run)
}

func TestLate_이어_고친_글은_앞의_표시를_대신하고_공통_글을_물려받는다(t *testing.T) {
	const s0, a1, a2, b = "첫 문장. 뺄 문장.", "첫 문장.", "첫 문장. 더한 문장.", "남의 글."
	for _, k := range []struct {
		name           string
		at1, at2, atB  time.Duration
		current, other string
	}{
		{"B가 가장 먼저", h11, h12, h10, a2, b},
		{"B가 사이", h10, h12, h11, a2, b},
		{"B가 가장 나중", h10, h11, h12, b, a2},
	} {
		t.Run(k.name, splitCase{setup: seeded(fact("기억", s0, "주제")), counts: []int{2, 1}, writes: func(w *apart) {
			w.pcs[0].writes(k.at1, "", []string{oldID}, bodyEdit(oldID, a1))
			w.pcs[0].writes(k.at2, "", []string{oldID}, bodyEdit(oldID, a2))
			w.pcs[1].writes(k.atB, "", []string{oldID}, bodyEdit(oldID, b))
		}, lost: []string{oldID + ": " + k.other + " < " + s0}, texts: []string{a2, b}, want: func(t *testing.T, s *Store) {
			bodyIs(oldID, k.current)(t, s)
			open, err := s.OpenSplits([]string{oldID})
			if err != nil || len(open[oldID]) != 1 {
				t.Fatalf("%+v %v", open, err)
			}
			// A1에서 뺀 문장은 공통 글에 있던 것이다: 밀린 글이 더한 것으로 보이면 안 된다.
			if one := open[oldID][0]; strings.Contains(one.Lost.Body, "뺄 문장") || !strings.Contains(one.Base.Body, "뺄 문장") {
				t.Errorf("밀린 글 %q, 공통 글 %q", one.Lost.Body, one.Base.Body)
			}
		}}.run)
	}
}

// 어느 종류의 쓰기든 남이 고친 기억에 결과를 싣고 오면 거절하지 않고 한 번 적는다.
func TestLate_결과를_싣고_오면_종류마다_합쳐_적고_다시_와도_그대로다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := k.setup(t, s)
			w := goOffline(t, s, c, 1)
			var named []string
			if kase.edits != "" {
				named = []string{kase.edits}
			}
			op := w.pcs[0].writes(h11, aID, named, kase.run)
			c.t = c.t.Add(h10)
			kase.othersWrite(t, s)
			c.t = c.t.Add(24 * time.Hour)
			if l := w.mustSend(op); l.Outcome != LateApplied && l.Outcome != LateSplit && l.Outcome != LateDropped {
				t.Fatalf("%q", l.Outcome)
			}
			if kase.victim != "" {
				vs, err := s.History(kase.victim)
				if err != nil || !slices.ContainsFunc(vs, func(v Version) bool { return v.Memory.Title == "남이 고친 제목" }) {
					t.Fatalf("남의 글이 사라졌다: %+v %v", vs, err)
				}
			}
			before := dumpOf(t, s, lateTables...)
			if l := w.mustSend(op); l.Outcome != LateAlready {
				t.Fatalf("%q", l.Outcome)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}

// 주제로 옮기기: 남의 새 기억이 자리에 있는 것을 모르고 옮긴다. 앞뒤 어느 쪽이 이겨도 밀린 글에 표시가 있다.
func TestLate_모르고_옮긴_주제의_기억을_말없이_밀어내지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("옮길 기억", "옮긴 글", "다른 주제"))
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h11, "", []string{oldID}, topicEdit(oldID, "포트"))
	c.t = c.t.Add(h10)
	seedMemory(t, s, bID, fact("남의 기억", "남의 글", "포트"))
	c.t = c.t.Add(24 * time.Hour)
	if l := w.mustSend(op); l.Outcome != LateSplit || !slices.Contains(l.Touched, bID) {
		t.Fatalf("%+v", l)
	}
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 남의 글 < "}) {
		t.Fatalf("표시 %q", got)
	}
}

func TestLate_바뀐_것_없는_고침은_그새_바뀐_글을_덮지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "옛 글", ""))
	w := goOffline(t, s, c, 2)
	same := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "옛 글"))
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "남의 새 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(same)
	bodyIs(oldID, "남의 새 글")(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Fatalf("밀린 글이 없는데 표시가 있다: %q", got)
	}
}

func TestLate_글과_핵심은_저마다의_때로_견준다(t *testing.T) {
	splitCase{setup: seeded(fact("기억", "바탕", "")), counts: []int{1, 2}, writes: func(w *apart) {
		w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "11시의 글"))
		w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "10시의 글"))
		w.pcs[1].writes(h12, "", []string{oldID}, pinning(oldID, true))
	}, lost: []string{oldID + ": 10시의 글 < 바탕"}, want: func(t *testing.T, s *Store) {
		bodyIs(oldID, "11시의 글")(t, s)
		if !currentValues(t, s)[oldID].pinned {
			t.Error("핵심에 없다")
		}
	}}.run(t)
}

func TestLate_진_글이_이력에_있어도_더_나중_글이_이긴다(t *testing.T) {
	splitCase{setup: seeded(fact("기억", "바탕", "")), counts: []int{1, 1, 1}, writes: func(w *apart) {
		for i, at := range []time.Duration{h10, h12, h11} {
			w.pcs[i].writes(at, "", []string{oldID}, bodyEdit(oldID, fmt.Sprintf("%d의 글", i)))
		}
	}, lost: []string{oldID + ": 0의 글 < 바탕", oldID + ": 2의 글 < 바탕"}, want: bodyIs(oldID, "1의 글")}.run(t)
}

func TestLate_같은_때면_먼저_온_글을_둔다(t *testing.T) {
	splitCase{setup: seeded(fact("기억", "바탕", "")), loose: "같은 때에는 앞뒤가 없다", texts: []string{"A의 글", "B의 글"},
		writes: two(h10, bodyEdit(oldID, "A의 글"), h10, bodyEdit(oldID, "B의 글")), want: func(t *testing.T, s *Store) {
			if n, err := s.SplitCount(); err != nil || n != 1 {
				t.Errorf("표시 %d개 %v", n, err)
			}
		},
		lost: nil}.runLoosely(t)
}

// runLoosely는 어느 글이 밀리는지가 차례에 달린 줄이다: 표시의 수만 본다.
func (k splitCase) runLoosely(t *testing.T) {
	t.Helper()
	for _, order := range orders(1, 1) {
		s, c := newTestStore(t)
		k.setup(t, s)
		w := goOffline(t, s, c, 2)
		k.writes(w)
		c.t = c.t.Add(24 * time.Hour)
		for _, pc := range order {
			w.mustSend(w.pcs[pc].waiting[0])
		}
		want := []string{"A의 글", "B의 글"}[order[0]]
		bodyIs(oldID, want)(t, s)
		for _, body := range k.texts {
			if !textKeptIn(t, s, body) {
				t.Errorf("글 %q이 사라졌다", body)
			}
		}
		k.want(t, s)
	}
}

func TestLate_시계가_세_시간_틀려도_쓴_차례대로_견준다(t *testing.T) {
	for _, skew := range []time.Duration{-3 * time.Hour, 3 * time.Hour} {
		t.Run(skew.String(), splitCase{setup: seeded(fact("기억", "바탕", "")), writes: func(w *apart) {
			w.pcs[0].skew = skew
			w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
			w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
		}, lost: []string{oldID + ": B의 글 < 바탕"}, want: func(t *testing.T, s *Store) {
			bodyIs(oldID, "A의 글")(t, s)
			m, _ := s.Get(oldID)
			if m.ReviewAt != m.UpdatedAt+DefaultReviewDays*dayMs {
				t.Errorf("재검토일이 서버의 시계로 다시 나오지 않았다: 고친 때 %d, 재검토일 %d", m.UpdatedAt, m.ReviewAt)
			}
		}}.run)
	}
}

func TestLate_확인은_확인한_글이_지금_글일_때만_센다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	mine := w.pcs[0].writes(h12, "", []string{oldID}, reviewing(oldID, 0))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	before, _ := s.Get(oldID)
	if l := w.mustSend(mine); l.Outcome != LateDropped {
		t.Fatalf("%q", l.Outcome)
	}
	if after, _ := s.Get(oldID); after.ReviewAt != before.ReviewAt || after.Version != before.Version {
		t.Fatalf("앞 %+v 뒤 %+v", before, after)
	}
	t.Run("태그만 바뀌었으면 센다", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("기억", "바탕", ""))
		w := goOffline(t, s, c, 2)
		theirs := w.pcs[1].writes(h10, "", []string{oldID}, tagEdit(oldID, "태그"))
		mine := w.pcs[0].writes(h12, "", []string{oldID}, reviewing(oldID, 0))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(theirs)
		w.mustSend(mine)
		if m, _ := s.Get(oldID); m.ReviewAt != w.left.Add(h12).UnixMilli()+DefaultReviewDays*dayMs || len(m.Tags) != 1 {
			t.Fatalf("%+v", m)
		}
	})
}

// 재검토일은 남는 글을 마지막으로 확인하거나 쓴 때에 남는 주기를 더한 것이다. 밀린 글의 확인은 세지 않는다. A는 확인하고 B는 쓴다.
func TestLate_재검토일은_보낸_차례와_상관없이_남는_글을_마지막으로_본_때에_남는_주기를_더한_것이다(t *testing.T) {
	again := fact("기억", "바탕", "")
	again.Source.Excerpt = "다시 말함"
	shorter := "B의 글"
	writes := map[string]struct {
		run   func(*Store) error
		other bool // 글이 달라진다
		days  int
	}{
		"글을 고친다":        {run: bodyEdit(oldID, "B의 글"), other: true},
		"글과 주기를 고친다":    {run: updateBy(UpdateInput{ID: oldID, Body: &shorter, ReviewAfterDays: 30}), other: true, days: 30},
		"태그를 고친다":       {run: tagEdit(oldID, "태그")},
		"같은 글로 다시 저장한다": {run: saveBy(again)},
		"저도 확인한다":       {run: reviewing(oldID, 0)},
	}
	const atB = h11
	for name, b := range writes {
		for _, days := range []int{0, 200} {
			for _, atA := range []time.Duration{h10, h12} {
				looked, period := max(atA, atB), DefaultReviewDays
				if b.other {
					looked = atB
				}
				if b.days != 0 && (days == 0 || atA < atB) { // 주기는 나중에 바꾼 쪽의 것이다
					period = b.days
				} else if days != 0 {
					period = days
				}
				t.Run(fmt.Sprintf("%s/확인 %v %d일", name, atA, days), splitCase{
					setup:  seeded(fact("기억", "바탕", "")),
					writes: two(atA, reviewing(oldID, days), atB, b.run),
					want: func(t *testing.T, s *Store) {
						m, err := s.Get(oldID)
						if err != nil {
							t.Fatal(err)
						}
						left := time.Date(2026, 10, 27, 11, 0, 0, 0, time.Local) // newTestStore의 때에서 한 시간 뒤에 끊긴다
						got := time.Duration(m.ReviewAt-int64(period)*dayMs-left.UnixMilli()) * time.Millisecond
						if reviewPeriod(m.ReviewDays) != period || got != looked {
							t.Errorf("%q: 주기 %d, 마지막으로 본 때 %v, 바란 것 %d %v", m.Body, m.ReviewDays, got, period, looked)
						}
					},
				}.run)
			}
		}
	}
}

// 며칠만 맞는 기억은 확인의 때를 재검토일에 두지 않는다. 밀린 확인의 주기가 남아도 재검토일이 생기지 않는다.
func TestLate_며칠만_맞는_기억은_밀린_확인의_주기로_재검토일을_얻지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	in := fact("기억", "바탕", "")
	in.Retention, in.TTLDays = RetentionVolatile, 7
	seedMemory(t, s, oldID, in)
	w := goOffline(t, s, c, 2)
	theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	mine := w.pcs[0].writes(h10, "", []string{oldID}, reviewing(oldID, 200))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(mine)
	if m := mustGet(t, s, oldID); m.Body != "B의 글" || m.ReviewAt != 0 || m.ExpiresAt == 0 {
		t.Errorf("%+v", m)
	}
}

func TestLate_핵심이_가득_차면_올리지_않고_나머지를_적는다(t *testing.T) {
	fill := func(t *testing.T, s *Store) {
		t.Helper()
		in := fact("채운 기억", strings.Repeat("가", UserCoreRunes-60), "")
		in.Pin = true
		if _, _, err := s.SaveWith(in); err != nil {
			t.Fatal(err)
		}
	}
	saved := fact("올릴 새 기억", strings.Repeat("나", 100), "")
	saved.Pin = true
	for name, run := range map[string]func(*Store) error{"pin": pinning(oldID, true), "저장": saveBy(saved)} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", strings.Repeat("다", 100), ""))
			w := goOffline(t, s, c, 1)
			op := w.pcs[0].writes(h10, aID, []string{oldID}, run)
			fill(t, s)
			c.t = c.t.Add(24 * time.Hour)
			l := w.mustSend(op)
			id := map[string]string{"pin": oldID, "저장": aID}[name]
			if !slices.Equal(l.Notes, []LateNote{{Kind: "core_full", Memory: id}}) {
				t.Fatalf("알림 %+v", l.Notes)
			}
			if m, err := s.Get(id); err != nil || m.State != StateCurrent || m.Pinned {
				t.Fatalf("%+v %v", m, err)
			}
		})
	}
}

// 같은 글로 다시 저장한 것은 본문도 상태도 그대로 둔다: 뒤에 온 더 이른 치움은 바탕이 같아 보여도 그 글을 치우지 못한다.
func TestLate_다시_저장한_글은_그보다_이른_치움에_치워지지_않는다(t *testing.T) {
	base := seeded(fact("기억", "바탕", "주제"))
	restate := saveBy(fact("기억", "바탕", "주제"))
	splitCase{setup: base, writes: two(h12, restate, h11, removal(oldID)), want: bodyIs(oldID, "바탕")}.run(t)
	t.Run("같은 글로 고친 것", splitCase{setup: base, writes: two(h12, updateBy(UpdateInput{ID: oldID, Title: new("기억"), Body: new("바탕")}), h11, removal(oldID)),
		loose: "바뀐 것 없는 고침은 글을 다시 말한 것이 아니다"}.run)
	t.Run("태그까지 바뀐 뒤", splitCase{setup: base, counts: []int{1, 1, 1}, writes: func(w *apart) {
		w.pcs[0].writes(h12, aID, []string{oldID}, restate)
		w.pcs[1].writes(h11, "", []string{oldID}, removal(oldID))
		w.pcs[2].writes(h10, "", []string{oldID}, tagEdit(oldID, "태그"))
	}, want: bodyIs(oldID, "바탕")}.run)
	for _, order := range orders(1, 1) {
		t.Run(fmt.Sprintf("치움이 나중 %v", order), func(t *testing.T) {
			s, c := newTestStore(t)
			base(t, s)
			w := goOffline(t, s, c, 2)
			two(h11, restate, h12, removal(oldID))(w)
			c.t = c.t.Add(24 * time.Hour)
			for _, pc := range order {
				w.mustSend(w.pcs[pc].waiting[0])
			}
			stateIs(oldID, StateRemoved, "")(t, s)
		})
	}
	t.Run("확인은 막지 않는다", splitCase{setup: base, writes: two(h12, reviewing(oldID, 0), h11, removal(oldID)), want: stateIs(oldID, StateRemoved, "")}.run)
	t.Run("제가 다시 저장하고 치움", splitCase{setup: base, counts: []int{2}, writes: func(w *apart) {
		w.pcs[0].writes(h11, aID, []string{oldID}, restate)
		w.pcs[0].writes(h12, "", []string{oldID}, removal(oldID))
	}, want: stateIs(oldID, StateRemoved, "")}.run)
}

// 결과를 싣지 않은 치움은 다시 저장한 것을 묻지 않고 바탕만 견준다. 되돌리기가 치우는 것도 같다.
func TestLate_합치지_않는_치움은_바탕이_같으면_적용한다(t *testing.T) {
	for name, run := range map[string]func(*Store) error{
		"결과가 없는 치움":       removal(oldID),
		"결과가 없는 저장의 되돌리기": func(s *Store) error { _, err := s.Revert("l-1111"+oldID[len(oldID)-8:], ai); return err },
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 1)
			op := w.pcs[0].writes(h11, "", []string{oldID}, run)
			op.late.Mine = nil
			c.t = w.left.Add(h12)
			savedAs(t, s, fact("기억", "바탕", ""))
			c.t = c.t.Add(24 * time.Hour)
			if l := w.mustSend(op); l.Outcome != LateApplied {
				t.Fatalf("%q", l.Outcome)
			}
			stateIs(oldID, StateRemoved, "")(t, s)
		})
	}
}

// 다시 저장한 글이 지금의 글과 상태보다 먼저 한 것이면 진 것이 아니다: 쓴 차례대로 왔을 때와 끝이 같다. 남이 글을 고쳤으면 출처와
// 등급만 다르다. 늦게 온 출처는 지금 글의 근거가 아니다.
func TestLate_먼저_다시_저장한_것은_늦게_와도_밀린_글이_아니다(t *testing.T) {
	words := fact("기억", "바탕", "주제")
	words.Source = Source{Kind: SourceQuote, Excerpt: userWords}
	words.Session = "s-말한 곳"
	bare := fact("기억", "바탕", "주제")
	bare.Source = Source{Kind: SourceFile} // 가리킬 것이 없어 다시 나온 날만 남는다
	for _, k := range []struct {
		name   string
		theirs func(*Store) error
		at     time.Duration
		edited bool
		want   func(t *testing.T, s *Store)
	}{
		{"남이 글을 고침", bodyEdit(oldID, "B가 고친 글"), h13, true, bodyIs(oldID, "B가 고친 글")},
		{"남이 같은 때에 글을 고침", bodyEdit(oldID, "B가 고친 글"), h10, true, bodyIs(oldID, "B가 고친 글")},
		{"남이 대체함", replacing(fact("새 기억", "새 글", "주제"), oldID), h13, false, stateIs(oldID, StateSuperseded, bID)},
		{"남이 치움", removal(oldID), h13, false, stateIs(oldID, StateRemoved, "")},
	} {
		for name, in := range map[string]SaveInput{"사용자의 말": words, "말 없음": fact("기억", "바탕", "주제"), "가리킬 것 없는 출처": bare} {
			t.Run(k.name+"/"+name, func(t *testing.T) {
				var ends []string
				for _, order := range orders(1, 1) {
					s, c := newTestStore(t)
					seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
					w := goOffline(t, s, c, 2)
					two(h10, saveBy(in), k.at, k.theirs)(w)
					c.t = c.t.Add(24 * time.Hour)
					for _, pc := range order {
						if l := w.mustSend(w.pcs[pc].waiting[0]); l.Outcome != LateApplied || len(l.Notes) != 0 {
							t.Errorf("차례 %v: %q %v", order, l.Outcome, l.Notes)
						}
					}
					k.want(t, s)
					if n, err := s.SplitCount(); err != nil || n != 0 {
						t.Errorf("차례 %v: 표시 %d개 %v", order, n, err)
					}
					ends = append(ends, provenance(t, s, !k.edited))
					if m, _ := s.Get(oldID); k.edited && order[0] == 1 && (m.Trust != TrustAgent || len(m.Sources) != 1) {
						t.Errorf("보지 못한 글에 출처가 붙었다: 등급 %s, 출처 %+v", m.Trust, m.Sources)
					}
					if name == "사용자의 말" && len(holdsText(t, s, userWords)) == 0 {
						t.Errorf("차례 %v: 사용자의 말이 어디에도 없다", order)
					}
				}
				if ends[0] != ends[1] {
					t.Errorf("두 차례의 끝이 다르다:\n%s\n%s", ends[0], ends[1])
				}
			})
		}
	}
}

// provenance는 기억마다의 값과 다시 나온 날이고, sources면 등급과 출처도 든다. 재검토일은 현재값의 것만 본다.
func provenance(t *testing.T, s *Store, sources bool) string {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		m, err := s.Get(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		line := []string{m.ID, m.State, m.SupersededBy, m.Title, m.Body, strings.Join(m.Days, ",")}
		if m.State == StateCurrent {
			line = append(line, fmt.Sprint(m.ReviewAt))
		}
		var srcs []string
		if sources {
			for _, src := range m.Sources {
				srcs = append(srcs, fmt.Sprintf("%s:%s:%s", src.Kind, src.Ref, src.Excerpt))
			}
			slices.Sort(srcs)
			line = append(line, m.Trust)
		}
		var sessions int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM sighting_sessions WHERE memory_id=? AND day<>''`, m.ID).Scan(&sessions); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join(append(append(line, srcs...), fmt.Sprint(sessions)), "|"))
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// 출처는 그것이 말한 글의 근거다: 어느 차례로 와도 웹 글이 사용자나 AI의 등급을 얻지 않는다.
func TestLate_출처는_말한_글이_지금_글일_때만_기억에_붙는다(t *testing.T) {
	from := func(ref string) Source { return Source{Kind: SourceFile, Ref: ref, Trust: TrustUntrusted} }
	words := []Source{{Kind: SourceQuote, Excerpt: userWords}}
	again := fact("기억", "바탕", "")
	again.Source = words[0]
	byAI := fact("기억", "바탕", "")
	byAI.Source = Source{Kind: SourceSession, Ref: userWords}
	pin := func(s *Store) error {
		_, _, err := s.SetPin(oldID, true, Who{Actor: ActorAI, UserQuote: userWords})
		return err
	}
	for _, k := range []struct {
		name   string
		mine   []func(*Store) error
		resaid bool
	}{
		{"사용자의 말로 다시 저장", []func(*Store) error{saveBy(again)}, true},
		{"AI가 다시 저장", []func(*Store) error{saveBy(byAI)}, true},
		{"말을 달고 태그만 고침", []func(*Store) error{updateBy(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Sources: words})}, false},
		{"말만 더함", []func(*Store) error{updateBy(UpdateInput{ID: oldID, Sources: words})}, false},
		{"다시 저장하고 핵심에 올림", []func(*Store) error{saveBy(again), pin}, true},
	} {
		for _, order := range orders(len(k.mine), 1) {
			t.Run(fmt.Sprint(k.name, order), func(t *testing.T) {
				s, c := newTestStore(t)
				web := fact("기억", "바탕", "")
				web.Source = from("https://example.com")
				seedMemory(t, s, oldID, web)
				w := goOffline(t, s, c, 2)
				for i, run := range k.mine {
					w.pcs[0].writes(h10+time.Duration(i)*time.Minute, aID, []string{oldID}, run)
				}
				body := "다른 웹 글"
				w.pcs[1].writes(h13, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{from("https://example.com/2")}}))
				c.t = c.t.Add(24 * time.Hour)
				next := []int{0, 0}
				for _, pc := range order {
					op := w.pcs[pc].waiting[next[pc]]
					next[pc]++
					l := w.send(op)
					// 믿을 수 있게 된 기억을 웹 글로 고치는 것과 웹 글을 핵심에 올리는 것은 지금처럼 거절된다.
					if refusable := pc == 1 || len(k.mine) == 2 && next[pc] == 2; op.err != nil && !(refusable && errors.Is(op.err, ErrUntrusted)) {
						t.Fatal(op.err)
					}
					outcome := LateApplied
					if k.resaid && pc == 0 && next[pc] == 1 {
						outcome = LateSplit // 먼저 온 웹 글이 밀렸다
					}
					if order[0] == 1 && op.err == nil && (l.Outcome != outcome || len(l.Notes) != 0) {
						t.Errorf("%q %v, 바라는 것 %q", l.Outcome, l.Notes, outcome)
					}
				}
				m, err := s.Get(oldID)
				stands := order[0] == 0 || k.resaid // 그 글을 다시 말한 쪽은 믿는 글이라, 나중에 쓴 웹 글이 먼저 와 있어도 선다
				if err != nil || m.Body == body && (m.Trust != TrustUntrusted || m.Pinned) || (m.Body == "바탕") != stands || stands && Untrusted(m.Trust) {
					t.Errorf("글 %q의 등급 %s, 핵심 %v, 출처 %+v %v", m.Body, m.Trust, m.Pinned, m.Sources, err)
				}
				if len(holdsText(t, s, userWords)) == 0 {
					t.Error("함께 온 말이 어디에도 없다")
				}
				want := []string{}
				if k.resaid && order[0] == 1 {
					want = []string{oldID + ": " + body + " < 바탕"}
				}
				if got := lostTexts(t, s); order[0] == 1 && !slices.Equal(got, want) {
					t.Errorf("표시 %q, 바라는 것 %q", got, want)
				}
			})
		}
	}
}

// 웹 글이 되살린 기억만 그 앞의 치움과 견준다. 사람이 되살린 것은 웹의 글이어도 치움을 거둔 것이다.
func TestLate_되살리기가_거둔_치움은_늦게_온_믿는_글에도_돌아오지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	web := fact("기억", "바탕", "")
	web.Source = fromWeb
	seedMemory(t, s, oldID, web)
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf("사용자의 글"), Sources: []Source{byWords}}))
	c.t = c.t.Add(24 * time.Hour)
	for _, run := range []func(*Store) error{
		updateBy(UpdateInput{ID: oldID, Body: textOf("다른 웹 글"), Sources: []Source{fromWeb}}),
		updateBy(UpdateInput{ID: oldID, State: textOf(StateRemoved), Action: "remove"}),
		func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, Who{Actor: ActorUser}); return err },
	} {
		c.t = c.t.Add(time.Minute)
		must(t, run(s))
	}
	w.mustSend(op)
	bodyIs(oldID, "사용자의 글")(t, s)
	stateIs(oldID, StateCurrent, "")(t, s)
}

// 믿을 수 있는 기억도 같다. 요청한 값은 적고, 말은 말한 글과 함께 이력에 둔다.
func TestLate_남이_고친_글을_핵심에_올려도_말은_그_글에_붙지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h12, "", []string{oldID}, func(s *Store) error {
		_, _, err := s.SetPin(oldID, true, Who{Actor: ActorAI, UserQuote: userWords})
		return err
	})
	c.t = c.t.Add(h10)
	if err := bodyEdit(oldID, "남의 글")(s); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	if l := w.mustSend(op); l.Outcome != LateApplied || len(l.Notes) != 0 {
		t.Fatalf("%q %v", l.Outcome, l.Notes)
	}
	if m, _ := s.Get(oldID); !m.Pinned || m.Body != "남의 글" || m.Trust != TrustAgent || len(m.Sources) != 1 {
		t.Fatalf("%+v", m)
	}
	vs, err := s.History(oldID)
	i := slices.IndexFunc(vs, func(v Version) bool { return v.Action == actionSplitLost })
	if err != nil || i < 0 || vs[i].Memory.Body != "바탕" || len(vs[i].Memory.Sources) != 1 || vs[i].Memory.Sources[0].Excerpt != userWords {
		t.Fatalf("%+v %v", vs, err)
	}
}

// 앞의 고침이 거절됐으면 쓴 쪽이 말한 글은 여기에 온 적이 없다. 남은 바탕의 근거로 삼지 않는다.
func TestLate_거절된_글에_단_말은_남은_글에_붙지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "거절된 글"))
	op := w.pcs[0].writes(h11, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	if m, _ := s.Get(oldID); m.Body != "바탕" || m.Trust != TrustAgent || len(m.Tags) != 1 || !textKeptIn(t, s, "거절된 글") {
		t.Fatalf("%+v", m)
	}
}

// 등급이 오르지 않으니 자리도 얻지 못한다: 얻으면 웹 글이 같은 주제의 사용자의 기억을 대체한다.
func TestLate_보지_못한_웹_글에_단_말은_자리를_빼앗지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	web := fact("웹 기억", "웹 바탕", "주제")
	web.Source = Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
	seedMemory(t, s, oldID, web)
	seedMemory(t, s, cID, fact("기억", "바탕", "주제"))
	w := goOffline(t, s, c, 2)
	a := w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}))
	body := "다른 웹 글"
	b := w.pcs[1].writes(h13, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{web.Source}}))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(b)
	w.mustSend(a)
	stateIs(cID, StateCurrent, "")(t, s)
	if m, _ := s.Get(oldID); m.State != StateCurrent || m.Body != body || m.Trust != TrustUntrusted || len(m.Tags) != 1 {
		t.Fatalf("%+v", m)
	}
}

// 지금 글의 근거가 아닌 말로는 어긋난 쌍도 풀지 않는다: 웹 글이 사용자의 규칙을 대체하게 된다.
func TestLate_보지_못한_글에_단_말은_어긋남을_풀지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	neu, old := openPair(t, s)
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h10, "", []string{neu.ID}, updateBy(UpdateInput{ID: neu.ID, Tags: &[]string{"태그"}, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}))
	if _, err := s.db.Exec(`UPDATE sources SET kind=?, trust=? WHERE memory_id=?`, SourceFile, TrustUntrusted, neu.ID); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(h11)
	body := "웹 글"
	if err := updateBy(UpdateInput{ID: neu.ID, Body: &body, Sources: []Source{{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}}})(s); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	stateIs(old.ID, StateCurrent, "")(t, s)
	if m, _ := s.Get(neu.ID); m.Trust != TrustUntrusted || len(m.Tags) != 1 {
		t.Fatalf("%+v", m)
	}
	if open, err := s.OpenConflicts(); err != nil || len(open) != 1 {
		t.Fatalf("어긋남 %v %v", open, err)
	}
}

// 나중에 다시 저장한 글이 남지 않으면 고친 글이 진 것과 같다: 출처까지 밀린 글로 남는다.
func TestLate_다시_저장한_글이_지면_출처와_함께_밀린_글로_남는다(t *testing.T) {
	words := fact("기억", "바탕", "주제")
	words.Source = Source{Kind: SourceQuote, Excerpt: userWords}
	restate := saveBy(words)
	quoted := func(t *testing.T, s *Store) bool { t.Helper(); return len(holdsText(t, s, userWords)) > 0 }
	for _, k := range []struct {
		name   string
		theirs []func(*Store) error
		lost   []string
		want   func(t *testing.T, s *Store)
	}{
		{name: "남이 글을 고침", theirs: []func(*Store) error{bodyEdit(oldID, "B가 고친 글")}, lost: []string{oldID + ": 바탕 < 바탕"}, want: bodyIs(oldID, "B가 고친 글")},
		{name: "남이 대체함", theirs: []func(*Store) error{replacing(fact("새 기억", "새 글", "주제"), oldID)}, lost: []string{bID + ": 바탕 < 바탕"},
			want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "새 글"))},
		{name: "남이 치우고 그 주제에 새로 저장함", theirs: []func(*Store) error{removal(oldID), saveBy(fact("새 기억", "새 글", "주제"))}, lost: []string{bID + ": 바탕 < 바탕"},
			want: all(stateIs(oldID, StateSuperseded, bID), bodyIs(bID, "새 글"))},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
			w := goOffline(t, s, c, 2)
			mine := w.pcs[0].writes(h12, aID, []string{oldID}, restate)
			for i, run := range k.theirs {
				w.pcs[1].writes(h10+time.Duration(i)*time.Minute, bID, []string{oldID}, run)
			}
			c.t = c.t.Add(24 * time.Hour)
			for _, theirs := range w.pcs[1].waiting {
				w.mustSend(theirs)
			}
			if l := w.mustSend(mine); l.Outcome != LateSplit || len(l.Notes) != 0 {
				t.Fatalf("%q %v", l.Outcome, l.Notes)
			}
			k.want(t, s)
			if got := lostTexts(t, s); !slices.Equal(got, k.lost) {
				t.Fatalf("표시 %q, 바라는 것 %q", got, k.lost)
			}
			if !quoted(t, s) {
				t.Fatal("사용자의 말이 어디에도 없다")
			}
			open, err := s.OpenSplits(nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, of := range open {
				if one := of[0].Lost; !one.UserWords || one.At != w.left.Add(h12).UnixMilli() {
					t.Fatalf("밀린 글에 사용자의 말이나 말한 때가 없다: %+v", one)
				}
			}
			if m, _ := s.Get(oldID); slices.ContainsFunc(m.Sources, func(src Source) bool { return src.Kind == SourceQuote }) {
				t.Fatalf("진 글의 말이 기억에 붙었다: %+v", m.Sources)
			}
			forgetNow(t, s, oldID)
			if quoted(t, s) {
				t.Fatal("지운 뒤에도 사용자의 말이 남았다")
			}
		})
	}
}

// 대체한 기억이 이미 그 글이면 진 글이 없다. 출처와 다시 나온 날은 그 글을 지닌 기억의 것이다.
func TestLate_대체한_기억이_다시_저장한_글이면_표시하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
	w := goOffline(t, s, c, 1)
	in := fact("기억", "바탕", "주제")
	in.Source = Source{Kind: SourceQuote, Excerpt: userWords}
	op := w.pcs[0].writes(h12, aID, []string{oldID}, saveBy(in))
	c.t = c.t.Add(h10)
	title := "잠시 바꾼 제목" // 제목이 같으면 새 기억이 생기지 않고 이 기억에 들어간다
	if err := updateBy(UpdateInput{ID: oldID, Title: &title})(s); err != nil {
		t.Fatal(err)
	}
	neu, _ := savedAs(t, s, fact("기억", "바탕", "주제"))
	c.t = c.t.Add(24 * time.Hour)
	l := w.mustSend(op)
	if got := lostTexts(t, s); len(got) != 0 || l.Outcome != LateApplied || len(l.Notes) != 0 {
		t.Fatalf("%q %v %q", l.Outcome, l.Notes, got)
	}
	stateIs(oldID, StateSuperseded, neu.ID)(t, s)
	for id, want := range map[string]bool{oldID: false, neu.ID: true} {
		m, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		said := slices.ContainsFunc(m.Sources, func(src Source) bool { return src.Excerpt == userWords })
		if said != want || (m.Trust == TrustOwner) != want || (len(m.Days) > 0) != want {
			t.Errorf("%s: 등급 %s, 출처 %+v, 날 %v, 말이 있어야 함 %v", id, m.Trust, m.Sources, m.Days, want)
		}
	}
	if !slices.Contains(l.Touched, neu.ID) {
		t.Errorf("건드린 기억 %v", l.Touched)
	}
}

// 앞의 고침이 거절돼 여기 온 적 없는 글을 다시 저장했다.
func TestLate_온_적_없는_글의_다시_저장도_그_글을_적는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "거절된 글"))
	op := w.pcs[0].writes(h11, aID, []string{oldID}, saveBy(fact("기억", "거절된 글", "")))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	bodyIs(oldID, "거절된 글")(t, s)
}

// 다시 저장해 진 글이 공통 글과 같으면, 그 공통 글에서 고친 남의 더 이른 글도 진 글을 이어 쓴 것처럼 보인다.
func TestSplit_더_먼저_쓴_글은_표시를_이어_닫지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 3)
	theirs := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "10시의 글"))
	again := w.pcs[1].writes(h12, aID, []string{oldID}, saveBy(fact("기억", "바탕", "")))
	next := w.pcs[1].writes(h13, "", []string{oldID}, bodyEdit(oldID, "13시의 글"))
	late := w.pcs[2].writes(h11, "", []string{oldID}, bodyEdit(oldID, "11시의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(again)
	w.mustSend(late)
	if got, want := lostTexts(t, s), []string{oldID + ": 10시의 글 < 바탕", oldID + ": 바탕 < 바탕"}; !slices.Equal(got, want) {
		t.Fatalf("표시 %q, 바라는 것 %q", got, want)
	}
	w.mustSend(next) // 다시 저장한 쪽이 이어 고쳤다
	if got, want := lostTexts(t, s), []string{oldID + ": 10시의 글 < 바탕", oldID + ": 11시의 글 < 바탕"}; !slices.Equal(got, want) {
		t.Fatalf("이어 고친 뒤 표시 %q, 바라는 것 %q", got, want)
	}
}

// 밀린 글이 그 기억에 있는 글과 같아도 말한 때는 다시 저장한 때다. 그래야 그 전에 고친 것이 표시를 이어 닫지 않는다.
func TestSplit_대체된_기억의_다시_저장은_뒤에_온_이른_고침에_닫히지_않는다(t *testing.T) {
	words := fact("기억", "바탕", "주제")
	words.Source = Source{Kind: SourceQuote, Excerpt: userWords}
	for _, order := range [][]int{{1, 0, 2}, {1, 2, 0}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
			w := goOffline(t, s, c, 3)
			w.pcs[0].writes(h12, aID, []string{oldID}, saveBy(words))
			w.pcs[1].writes(h10, bID, []string{oldID}, replacing(fact("새 기억", "새 글", "주제"), oldID))
			w.pcs[2].writes(h11, "", []string{oldID}, bodyEdit(oldID, "11시의 글"))
			c.t = c.t.Add(24 * time.Hour)
			for _, pc := range order {
				w.mustSend(w.pcs[pc].waiting[0])
			}
			if got, want := lostTexts(t, s), []string{bID + ": 11시의 글 < 바탕", bID + ": 바탕 < 바탕"}; !slices.Equal(got, want) {
				t.Fatalf("표시 %q, 바라는 것 %q", got, want)
			}
		})
	}
}

// 저장이 합쳐 들어간 기억을 남이 나중에 치웠어도, 저장이 지목해 대체한 옛 기억은 대체된 채다. 두 차례의 끝이 같다.
func TestLate_치워진_기억에_합쳐진_저장이_대체한_기억은_대체된_채다(t *testing.T) {
	splitCase{setup: func(t *testing.T, s *Store) {
		seedMemory(t, s, oldID, fact("기억", "바탕", ""))
		seedMemory(t, s, cID, fact("옛 값", "포트는 8080", ""))
	}, writes: func(w *apart) {
		w.pcs[0].writes(h10, aID, []string{cID}, replacing(fact("기억", "포트는 9090", ""), cID))
		w.pcs[1].writes(h12, "", []string{oldID}, removal(oldID))
	}, notes: []string{noteKeptRemoved}, texts: []string{"포트는 9090"}, want: all(stateIs(oldID, StateRemoved, ""), stateIs(cID, StateSuperseded, oldID))}.run(t)
}

func TestLate_날이_지나_치워진_기억은_고쳐도_되살아나지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	in := fact("곧 끝날 기억", "바탕", "")
	in.Retention, in.TTLDays = RetentionVolatile, 1
	seedMemory(t, s, oldID, in)
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(30*time.Hour, "", []string{oldID}, bodyEdit(oldID, "고친 글"))
	c.t = c.t.Add(25 * time.Hour)
	if n, err := s.ReviewDue(); err != nil || n.Expired != 1 {
		t.Fatalf("%d %v", n, err)
	}
	stateIs(oldID, StateRemoved, "")(t, s)
	c.t = c.t.Add(24 * time.Hour)
	if l := w.mustSend(op); !slices.Equal(l.Notes, []LateNote{{Kind: "kept_removed", Memory: oldID}}) {
		t.Fatalf("%+v", l.Notes)
	}
	stateIs(oldID, StateRemoved, "")(t, s)
	if !textKeptIn(t, s, "고친 글") {
		t.Fatal("고친 글이 사라졌다")
	}
}

// holdsText는 DB의 어느 칸에든 글이 있는 표를 준다.
func holdsText(t *testing.T, s *Store, text string) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables, out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	for table, list := range dumpBy(t, s.db, tables...) {
		if strings.Contains(strings.Join(list, "\n"), text) {
			out = append(out, table)
		}
	}
	return out
}

func forgetNow(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	if _, err := s.Forget(ForgetInput{IDs: ids}); err != nil {
		t.Fatal(err)
	}
}

func TestLate_완전히_지운_기억은_고쳐도_생기지_않고_글도_남지_않는다(t *testing.T) {
	link := fact("잇는 새 기억", "본문", "")
	link.Links = []LinkTo{{ID: oldID}}
	against := fact("어긋나는 새 기억", "본문", "")
	against.ConflictsWith = []string{oldID}
	for _, k := range []struct {
		name    string
		memory  string
		run     func(*Store) error
		outcome string
	}{
		{"고침", "", bodyEdit(oldID, "지울글조각"), LateDropped},
		{"다시 저장", aID, saveBy(fact("기억", "지울글조각", "")), LateDropped},
		{"치움", "", removal(oldID), LateDropped},
		{"pin", "", pinning(oldID, true), LateDropped},
		{"잇는 저장", aID, saveBy(link), LateApplied},
		{"어긋난다는 저장", aID, saveBy(against), LateApplied},
		{"대체하는 저장", aID, replacing(fact("새 기억", "본문", ""), oldID), LateApplied},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 1)
			op := w.pcs[0].writes(h10, k.memory, []string{oldID}, k.run)
			forgetNow(t, s, oldID)
			c.t = c.t.Add(24 * time.Hour)
			l := w.mustSend(op)
			if l.Outcome != k.outcome || !slices.Equal(l.Notes, []LateNote{{Kind: "forgotten", Memory: oldID}}) {
				t.Fatalf("%q %+v", l.Outcome, l.Notes)
			}
			if _, err := s.Get(oldID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("되살아났다: %v", err)
			}
			if in := holdsText(t, s, "지울글조각"); len(in) != 0 {
				t.Fatalf("글이 남은 표 %v", in)
			}
			if k.outcome == LateApplied {
				bodyIs(aID, "본문")(t, s)
			}
		})
	}
}

// 보낸 쪽이 처음의 답을 받지 못하고 다시 보내도 같은 알림을 받는다. 사본(원장만 있다)에서 찾아도 같다.
func TestLate_다시_온_쓰기도_처음의_알림을_준다(t *testing.T) {
	remove := func(t *testing.T, s *Store) {
		t.Helper()
		if err := removal(oldID)(s); err != nil {
			t.Fatal(err)
		}
	}
	fill := func(t *testing.T, s *Store) {
		t.Helper()
		in := fact("채운 기억", strings.Repeat("가", UserCoreRunes-180), "")
		in.Pin = true
		savedAs(t, s, in)
	}
	pinned := fact("기억", strings.Repeat("다", 100), "주제")
	pinned.Pin = true
	link := fact("잇는 새 기억", "본문", "")
	link.Links = []LinkTo{{ID: oldID}}
	for _, k := range []struct {
		name    string
		seed    SaveInput
		run     func(*Store) error
		others  func(t *testing.T, s *Store)
		outcome string
		notes   []LateNote
		lines   int
	}{
		{"그새 치워짐", fact("기억", "바탕", ""), bodyEdit(oldID, "고친 글"), remove, LateApplied, []LateNote{{noteKeptRemoved, oldID}}, 1},
		{"완전히 지워짐, 줄이 없음", fact("기억", "바탕", ""), bodyEdit(oldID, "고친 글"), func(t *testing.T, s *Store) { forgetNow(t, s, oldID) },
			LateDropped, []LateNote{{noteForgotten, oldID}}, 0},
		{"이을 기억이 완전히 지워짐", fact("기억", "바탕", ""), saveBy(link), func(t *testing.T, s *Store) { forgetNow(t, s, oldID) },
			LateApplied, []LateNote{{noteForgotten, oldID}}, 1},
		// 핵심을 잇지 못한 것은 원장 줄을 적을 때에야 안다.
		{"핵심이 가득 참", pinned, replacing(fact("새 기억", strings.Repeat("나", 200), "다른 주제"), oldID), func(t *testing.T, s *Store) {
			if err := tagEdit(oldID, "남의 태그")(s); err != nil {
				t.Fatal(err)
			}
			fill(t, s)
		}, LateApplied, []LateNote{{noteCoreFull, aID}}, 1},
	} {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, k.seed)
			w := goOffline(t, s, c, 1)
			op := w.pcs[0].writes(h10, aID, []string{oldID}, k.run)
			c.t = c.t.Add(h12)
			k.others(t, s)
			c.t = c.t.Add(24 * time.Hour)
			first := w.mustSend(op) // 다시 보낸 답은 send가 견준다
			if first.Outcome != k.outcome || !slices.Equal(first.Notes, k.notes) {
				t.Fatalf("처음 %q %v", first.Outcome, first.Notes)
			}
			if again := w.mustSend(op); again.Outcome != LateAlready || !slices.Equal(again.Notes, k.notes) {
				t.Fatalf("다시 %q %v", again.Outcome, again.Notes)
			}
			if lines, err := opLinesTx(s.db, op.late.Op); err != nil || len(lines) != k.lines {
				t.Fatalf("원장 줄 %d개 %v", len(lines), err)
			}
		})
	}
}

func TestSplit_완전히_지우면_밀린_글과_표시도_남지_않는다(t *testing.T) {
	send := func(t *testing.T, writes func(w *apart)) *Store {
		t.Helper()
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, fact("기억", "바탕", "주제"))
		w := goOffline(t, s, c, 2)
		writes(w)
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(w.pcs[1].waiting[0])
		w.mustSend(w.pcs[0].waiting[0])
		return s
	}
	t.Run("같은 기억", func(t *testing.T) {
		s := send(t, two(h10, bodyEdit(oldID, "밀린글조각"), h11, bodyEdit(oldID, "남의글조각")))
		if len(holdsText(t, s, "밀린글조각")) == 0 || len(lostTexts(t, s)) != 1 {
			t.Fatal("밀린 글이 없다")
		}
		forgetNow(t, s, oldID)
		for _, text := range []string{"밀린글조각", "남의글조각"} {
			if in := holdsText(t, s, text); len(in) != 0 {
				t.Errorf("%s이 남은 표 %v", text, in)
			}
		}
		if flags, _ := s.OpenFlags(); len(flags) != 0 {
			t.Errorf("표시 %+v", flags)
		}
	})
	t.Run("밀린 글을 지닌 다른 기억", func(t *testing.T) {
		s := send(t, two(h10, bodyEdit(oldID, "밀린글조각"), h11, saveBy(fact("새 기억", "새 글", "주제"))))
		forgetNow(t, s, oldID)
		if in := holdsText(t, s, "밀린글조각"); len(in) != 0 {
			t.Errorf("글이 남은 표 %v", in)
		}
		if n, _ := s.SplitCount(); n != 0 {
			t.Errorf("표시 %d", n)
		}
		soundStore(t, s)
	})
	t.Run("같은 글이라 합친 기억", func(t *testing.T) {
		same := saveBy(fact("같은 제목", "합친글조각", ""))
		s := send(t, two(h10, same, h11, same))
		forgetNow(t, s, bID) // 먼저 와서 남은 쪽
		if in := holdsText(t, s, "합친글조각"); len(in) != 0 {
			t.Errorf("글이 남은 표 %v", in)
		}
	})
}

func TestLate_같은_글로_합친_뒤_그_id의_고침은_남은_기억에_적용한다(t *testing.T) {
	splitCase{setup: seeded(fact("기억", "바탕", "")), counts: []int{2, 1}, loose: "먼저 온 기억이 남는다", lostBy: func(order []int) []string {
		switch { // 한 기억으로 합친 뒤에 고치면 다른 컴퓨터에는 앞의 글이 서 있다
		case order[2] == 1:
			return nil
		case order[0] == 0:
			return []string{aID + ": 같은 글 < "}
		}
		return []string{bID + ": 같은 글 < "}
	}, writes: func(w *apart) {
		w.pcs[0].writes(h10, aID, nil, saveBy(fact("같은 제목", "같은 글", "")))
		w.pcs[0].writes(h12, "", []string{aID}, bodyEdit(aID, "이어 고친 글"))
		w.pcs[1].writes(h11, bID, nil, saveBy(fact("같은 제목", "같은 글", "")))
	}, want: func(t *testing.T, s *Store) {
		now := currentValues(t, s)
		delete(now, oldID)
		bodies := []string{}
		for _, v := range now {
			bodies = append(bodies, v.body)
		}
		slices.Sort(bodies)
		// 둘 다 도착하기 전에 고쳐졌으면 글이 달라 둘 다 현재값이다.
		if !slices.Equal(bodies, []string{"이어 고친 글"}) && !slices.Equal(bodies, []string{"같은 글", "이어 고친 글"}) {
			t.Errorf("%v", bodies)
		}
	}}.run(t)
}

func TestLate_서버에_없는_기억을_고치면_고친_결과로_다시_만든다(t *testing.T) {
	for _, k := range []struct {
		name string
		run  func(*Store) error
		made bool
	}{
		{"글 고침", bodyEdit(oldID, "고친 글"), true},
		{"다시 저장", saveBy(fact("기억", "고친 글", "주제")), true},
		{"태그", tagEdit(oldID, "태그"), false},
		{"치움", removal(oldID), false},
		{"pin", pinning(oldID, true), false},
	} {
		t.Run(k.name, func(t *testing.T) {
			full, c := newTestStore(t)
			in := fact("기억", "바탕", "주제")
			in.Tags = []string{"태그"}
			seedMemory(t, full, oldID, in)
			w := goOffline(t, full, c, 1)
			op := w.pcs[0].writes(h10, aID, []string{oldID}, k.run)
			empty, c2 := newTestStore(t)
			c2.t = c.t.Add(24 * time.Hour)
			w.server, w.c = empty, c2
			l := w.mustSend(op)
			if !k.made {
				if _, err := empty.Get(oldID); !errors.Is(err, ErrNotFound) || l.Outcome != LateDropped {
					t.Fatalf("%q %v", l.Outcome, err)
				}
				return
			}
			bodyIs(oldID, "고친 글")(t, empty)
			if v := currentValues(t, empty)[oldID]; v.tags != "태그" || v.topic != "주제" {
				t.Fatalf("%+v", v)
			}
		})
	}
}

func TestLate_결과에_남을_글만_검사한다(t *testing.T) {
	long := strings.Repeat("긴", MaxClaimRunes+1)
	rule := fact("규칙", "바탕", "주제")
	rule.Kind = KindRule
	diverged := func(t *testing.T, run func(*Store) error, change func(*Content)) (*Store, *Late, error) {
		t.Helper()
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, rule)
		w := goOffline(t, s, c, 2)
		op := w.pcs[0].writes(h10, aID, []string{oldID}, run)
		theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "남의 글"))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(theirs)
		for id, mine := range op.late.Mine {
			change(&mine)
			op.late.Mine[id] = mine
		}
		before := dumpOf(t, s, lateTables...)
		l := w.send(op)
		if op.err != nil {
			sameDump(t, before, dumpOf(t, s, lateTables...))
		}
		return s, l, op.err
	}
	// 이 글은 나중 글이 아니라 이력에만 남지만, 남는 것이므로 검사한다.
	for name, body := range map[string]string{"비밀 값": "토큰 ghp_" + strings.Repeat("a1B2", 9), "너무 긴 규칙": long, "너무 큰 글": strings.Repeat("가", 11<<10)} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := diverged(t, bodyEdit(oldID, "내 글"), func(c *Content) { c.Body = body }); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrRejected) {
				t.Fatalf("받아들였다: %v", err)
			}
		})
	}
	t.Run("태그만 고친 쓰기에 실린 앞 줄의 긴 글", func(t *testing.T) {
		s, l, err := diverged(t, tagEdit(oldID, "내 태그"), func(c *Content) { c.Body = long })
		if err != nil || l.Outcome != LateApplied {
			t.Fatalf("%q %v", l.Outcome, err)
		}
		if m, _ := s.Get(oldID); m.Body != "남의 글" || !slices.Equal(m.Tags, []string{"내 태그"}) {
			t.Fatalf("%+v", m)
		}
	})
	t.Run("다루지 않은 기억", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, rule)
		seedMemory(t, s, cID, fact("남의 기억", "남의 본문", ""))
		w := goOffline(t, s, c, 2)
		op := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "내 글"))
		theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "남의 글"))
		c.t = c.t.Add(24 * time.Hour)
		w.mustSend(theirs)
		other, _ := s.Get(cID)
		mine := ContentOf(other)
		mine.Body = "몰래 고친 글"
		op.late.Mine[cID], op.late.Seen[cID] = mine, Basis{Content: ContentOf(other), At: other.UpdatedAt}
		before := dumpOf(t, s, lateTables...)
		if w.send(op); !errors.Is(op.err, ErrInvalid) {
			t.Fatalf("%v", op.err)
		}
		sameDump(t, before, dumpOf(t, s, lateTables...))
	})
}

// a가 문장을 뺀 고침은 서버가 거절했고, 그 위에 고친 b만 온다. 서버의 글은 두 쓰기의 바탕 그대로라 갈라진 것이 없다.
func TestLate_거절된_앞_줄_위의_고침에는_표시가_생기지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "첫 문장. 뺄 문장.", ""))
	w := goOffline(t, s, c, 1)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "첫 문장."))
	b := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "첫 문장. 더한 문장."))
	c.t = c.t.Add(24 * time.Hour)
	if l := w.mustSend(b); l.Outcome != LateApplied {
		t.Fatalf("%q", l.Outcome)
	}
	bodyIs(oldID, "첫 문장. 더한 문장.")(t, s)
	if got := lostTexts(t, s); len(got) != 0 {
		t.Fatalf("표시 %q", got)
	}
}

func TestLate_공통_글을_못_찾으면_합칠_수_없는_표시로_남긴다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "내 글"))
	b := op.late.Seen[oldID]
	b.Body, b.At = "서버가 모르는 글", b.At-1
	op.late.Seen[oldID] = b
	c.t = c.t.Add(h10)
	if err := bodyEdit(oldID, "남의 글")(s); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 남의 글 < ?"}) {
		t.Fatalf("표시 %q", got)
	}
}

func TestLate_같은_글로_고치거나_저장한_때도_글의_때다(t *testing.T) {
	again := fact("기억", "같은 글", "")
	for name, a := range map[string]func(*Store) error{"고침": bodyEdit(oldID, "같은 글"), "저장": saveBy(again)} {
		t.Run(name, splitCase{setup: seeded(fact("기억", "바탕", "")), counts: []int{1, 1, 1}, writes: func(w *apart) {
			w.pcs[0].writes(h12, aID, []string{oldID}, a)
			w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "같은 글"))
			w.pcs[2].writes(h11, "", []string{oldID}, bodyEdit(oldID, "11시의 글"))
		}, lost: []string{oldID + ": 11시의 글 < 바탕"}, want: bodyIs(oldID, "같은 글")}.run)
	}
}

// 서버에 바로 다시 저장한 것은 버전을 남기지 않는다. 그래도 그때 다시 말해진 글이라, 그보다 이른 고침이 이기지 못한다.
func TestLate_서버에서_다시_저장한_글은_그보다_이른_고침에_지지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "11시의 글"))
	c.t = c.t.Add(h10)
	if err := bodyEdit(oldID, "10시의 글")(s); err != nil {
		t.Fatal(err)
	}
	c.t = w.left.Add(h12)
	savedAs(t, s, fact("기억", "10시의 글", ""))
	before, _ := s.Get(oldID)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	bodyIs(oldID, "10시의 글")(t, s)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": 11시의 글 < 바탕"}) {
		t.Fatalf("표시 %q", got)
	}
	// 밀린 글이 이력에 들어가도 지금 글의 고친 때와 버전의 차례는 그대로다.
	if after, _ := s.Get(oldID); after.UpdatedAt != before.UpdatedAt || after.Version != before.Version+2 {
		t.Fatalf("앞 %d(%d) 뒤 %d(%d)", before.UpdatedAt, before.Version, after.UpdatedAt, after.Version)
	}
}

func TestLate_끝나는_날은_쓴_컴퓨터의_시계에서_서버의_시계로_옮긴다(t *testing.T) {
	l := &Late{Made: 1000}
	if got := l.serverTime(1500, 9000); got != 9500 {
		t.Fatalf("%d", got)
	}
	if got := l.serverTime(0, 9000); got != 0 {
		t.Fatalf("끝이 없는 것 %d", got)
	}
	if got := (&Late{}).serverTime(1500, 9000); got != 1500 {
		t.Fatalf("같은 시계 %d", got)
	}
}

func TestLate_합친_저장도_적용하지_않은_칸을_알린다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 1)
	in := fact("기억", "새 글", "")
	in.Tags = []string{"새 태그"}
	var rep SaveReport
	op := w.pcs[0].writes(h11, aID, nil, func(s *Store) (err error) { _, rep, err = s.SaveWith(in); return err })
	c.t = c.t.Add(h10)
	if err := tagEdit(oldID, "남의 태그")(s); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	rep = SaveReport{}
	w.mustSend(op)
	if !rep.BodyChanged || !slices.Equal(rep.FieldsKept, []string{"tags"}) || rep.ChangeID != op.late.Op {
		t.Fatalf("%+v", rep)
	}
}

func TestLate_진_글의_출처는_기억에_붙지_않고_그_버전에_남는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	body := "사용자가 불러 준 글"
	mine := w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}))
	theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "남의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(mine)
	m, _ := s.Get(oldID)
	if slices.ContainsFunc(m.Sources, func(src Source) bool { return src.Kind == SourceQuote }) {
		t.Fatalf("진 글의 말이 지금 글에 붙었다: %+v", m.Sources)
	}
	open, err := s.OpenSplits([]string{oldID})
	if err != nil || len(open[oldID]) != 1 {
		t.Fatalf("%+v %v", open, err)
	}
	if one := open[oldID][0]; !one.Lost.UserWords || one.Lost.Body != body || one.Lost.At != w.left.Add(h10).UnixMilli() {
		t.Fatalf("%+v", one)
	}
}

func TestLate_믿을_수_없는_글은_나중이어도_덮지_못한다(t *testing.T) {
	s, c := newTestStore(t)
	web := fact("웹 글", "바탕", "")
	web.Source = Source{Kind: SourceFile, Ref: "https://example.com", Excerpt: "바탕", Trust: TrustUntrusted}
	seedMemory(t, s, oldID, web)
	w := goOffline(t, s, c, 1)
	body := "나중의 웹 글"
	op := w.pcs[0].writes(h12, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{{Kind: SourceFile, Ref: "https://example.com/2", Trust: TrustUntrusted}}}))
	c.t = c.t.Add(h10)
	theirs := "사람이 고친 글"
	if err := updateBy(UpdateInput{ID: oldID, Body: &theirs, Sources: []Source{{Kind: SourceQuote, Excerpt: theirs}}})(s); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	bodyIs(oldID, theirs)(t, s)
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": " + body + " < 바탕"}) {
		t.Fatalf("표시 %q", got)
	}
}

func TestLate_믿을_수_없는_저장은_그새_사용자의_말이_된_기억을_대체하지_못한다(t *testing.T) {
	web := func(title, body, topic string) SaveInput {
		in := fact(title, body, topic)
		in.Source = Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
		return in
	}
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, web("웹 글", "바탕", "가"))
	seedMemory(t, s, bID, web("둘째 웹 글", "바탕", "다"))
	w := goOffline(t, s, c, 1)
	op := w.pcs[0].writes(h12, aID, []string{oldID}, replacing(web("새 웹 글", "새 글", "나"), oldID))
	again := w.pcs[0].writes(h13, cID, nil, replacing(web("새 웹 글", "새 글", "나"), bID))
	c.t = c.t.Add(h10)
	theirs := "사용자가 고친 글"
	quoted := func(id string) {
		t.Helper()
		if err := updateBy(UpdateInput{ID: id, Body: &theirs, Sources: []Source{{Kind: SourceQuote, Excerpt: theirs}}})(s); err != nil {
			t.Fatal(err)
		}
	}
	quoted(oldID)
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	bodyIs(oldID, theirs)(t, s)
	bodyIs(aID, "새 글")(t, s)
	// 다시 저장이 들어갈 기억까지 사용자의 말이 되었어도, 그 저장의 출처는 여전히 믿을 수 없다.
	quoted(aID)
	quoted(bID)
	w.mustSend(again)
	bodyIs(bID, theirs)(t, s)
	if open, err := s.OpenConflicts(); err != nil || len(open) == 0 {
		t.Fatalf("남긴 기억과의 어긋남 %v %v", open, err)
	}
}

func TestLate_갈라진_쓰기는_원장_한_줄이고_다시_와도_한_번이며_되돌릴_수_있다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	mine := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "내글조각"))
	theirs := w.pcs[1].writes(h10, "", []string{oldID}, bodyEdit(oldID, "남의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	w.mustSend(mine)
	e, err := s.LedgerEntry(mine.late.Op)
	if err != nil || e.ProposalKind != ChangeUpdate || fmt.Sprint(e.Notes[NoteSplits]) != fmt.Sprint([]string{splitID(theirs.late.Op, "text|"+oldID)}) {
		t.Fatalf("%+v %v", e, err)
	}
	before := dumpOf(t, s, lateTables...)
	if l := w.mustSend(mine); l.Outcome != LateAlready {
		t.Fatalf("%q", l.Outcome)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
	if _, err := s.Revert(mine.late.Op, ai); err != nil {
		t.Fatal(err)
	}
	bodyIs(oldID, "남의 글")(t, s)
}

func TestSplit_본_쪽이_글을_고치거나_확인하면_닫힌다(t *testing.T) {
	body := "합친 글"
	again := fact("기억", "나중 글", "")
	for _, k := range []struct {
		name    string
		run     func(*Store) error
		resolve string
	}{
		{"글 고침", updateBy(UpdateInput{ID: oldID, Body: &body}), splitEdited},
		{"확인", reviewing(oldID, 0), splitReviewed},
		{"같은 글의 저장", saveBy(again), splitReviewed},
		{"태그", tagEdit(oldID, "태그"), ""},
		{"pin", pinning(oldID, true), ""},
		{"치움", removal(oldID), StateRemoved},
	} {
		for _, how := range []string{"본 쪽", "못 본 쪽", "앱"} {
			for _, diverged := range []bool{false, true} {
				if how == "앱" && (diverged || k.name == "pin") {
					continue // 앱은 늦게 쓰지 않고 핵심을 고치지 못한다
				}
				t.Run(fmt.Sprintf("%s/%s/갈라짐 %v", k.name, how, diverged), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, oldID, fact("기억", "바탕", ""))
					w := goOffline(t, s, c, 2)
					w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "밀린 글"))
					w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "나중 글"))
					c.t = c.t.Add(24 * time.Hour)
					w.mustSend(w.pcs[0].waiting[0])
					w.mustSend(w.pcs[1].waiting[0])
					flag := splitOf(t, s, oldID)
					w.left = c.t
					pc := w.pcs[0]
					pc.receive()
					if how == "못 본 쪽" {
						pc.splits = []string{"f-000000000000"} // 다른 표시만 본 컴퓨터
					}
					if how == "앱" {
						s.Guarded = true
						if err := k.run(s); err != nil {
							t.Fatal(err)
						}
						s.Guarded = false
					} else {
						op := pc.writes(h11, aID, []string{oldID}, k.run)
						if diverged {
							c.t = c.t.Add(h10)
							if err := updateBy(UpdateInput{ID: oldID, Aliases: &[]string{"남의 별칭"}})(s); err != nil {
								t.Fatal(err)
							}
						}
						c.t = c.t.Add(24 * time.Hour)
						w.mustSend(op)
					}
					want := k.resolve
					if how == "못 본 쪽" && want != StateRemoved {
						want = ""
					}
					var at int64
					var got string
					if err := s.db.QueryRow(`SELECT resolved_at, resolution FROM audit_flags WHERE id=?`, flag).Scan(&at, &got); err != nil || got != want || (at > 0) != (want != "") {
						t.Fatalf("닫은 때 %d 까닭 %q %v, 바라는 것 %q", at, got, err, want)
					}
					soundStore(t, s)
				})
			}
		}
	}
}

// 믿을 수 없는 출처라 덮지 못한 쓰기는 아무것도 풀지 못했다: 본 표시도 열린 채다.
func TestSplit_덮지_못한_쓰기는_본_표시를_닫지_않는다(t *testing.T) {
	const web = "https://example.com"
	edit := func(body string) func(*Store) error {
		return updateBy(UpdateInput{ID: oldID, Body: &body, Sources: []Source{{Kind: SourceFile, Ref: web, Trust: TrustUntrusted}}})
	}
	s, c := newTestStore(t)
	in := fact("기억", "바탕", "")
	in.Source = Source{Kind: SourceFile, Ref: web, Trust: TrustUntrusted}
	seedMemory(t, s, oldID, in)
	w := goOffline(t, s, c, 2)
	w.pcs[0].writes(h10, "", []string{oldID}, edit("웹 글 A"))
	w.pcs[1].writes(h11, "", []string{oldID}, edit("웹 글 B"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(w.pcs[0].waiting[0])
	w.mustSend(w.pcs[1].waiting[0])
	first := splitOf(t, s, oldID)
	w.left = c.t
	w.pcs[0].receive()
	op := w.pcs[0].writes(h10, "", []string{oldID}, edit("웹 글 C"))
	// 사용자의 말로 확인해 이제 웹 글이 덮지 못한다.
	if _, _, err := s.UpdateWith(UpdateInput{ID: oldID, Tags: &[]string{"태그"}, Who: ai, Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(op)
	bodyIs(oldID, "웹 글 B")(t, s)
	if got, want := lostTexts(t, s), []string{oldID + ": 웹 글 A < 바탕", oldID + ": 웹 글 C < 웹 글 B"}; !slices.Equal(got, want) {
		t.Fatalf("표시 %q, 바라는 것 %q", got, want)
	}
	open, _ := s.OpenSplits([]string{oldID})
	if !slices.ContainsFunc(open[oldID], func(one Split) bool { return one.ID == first }) {
		t.Fatalf("본 표시가 닫혔다: %+v", open)
	}
}

// 공통 글이 다른 기억의 이력에 있었는데 그 기억만 완전히 지웠다: 공통 글이 원래 없던 것과 다르다.
func TestSplit_공통_글의_기억을_지우면_찾지_못한_것으로_읽힌다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	seedMemory(t, s, bID, fact("공통 글의 기억", "공통 글", ""))
	w := goOffline(t, s, c, 2)
	w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 글"))
	w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
	c.t = c.t.Add(24 * time.Hour)
	for _, pc := range w.pcs {
		w.mustSend(pc.waiting[0])
	}
	if _, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.baseOf',?) WHERE id=?`, bID, splitOf(t, s, oldID)); err != nil {
		t.Fatal(err)
	}
	if got := lostTexts(t, s); !slices.Equal(got, []string{oldID + ": A의 글 < 공통 글"}) {
		t.Fatalf("표시 %q", got)
	}
	forgetNow(t, s, bID)
	open, err := s.OpenSplits([]string{oldID})
	if err != nil || len(open[oldID]) != 1 || open[oldID][0].Base != (OtherText{At: -1}) {
		t.Fatalf("%+v %v", open, err)
	}
}

// splitOf는 기억 id에 하나 열린 갈라짐 표시의 id다.
func splitOf(t *testing.T, s *Store, id string) string {
	t.Helper()
	open, err := s.OpenSplits([]string{id})
	if err != nil || len(open[id]) != 1 {
		t.Fatalf("열린 표시 %+v %v", open, err)
	}
	return open[id][0].ID
}

func TestSplit_밀린_글과_공통_글에_쓴_연결을_붙인다(t *testing.T) {
	from := func(connection, body string) func(*Store) error {
		return func(s *Store) error {
			_, _, err := s.UpdateWith(UpdateInput{ID: oldID, Body: &body, Who: Who{Actor: ActorAI, Connection: connection}})
			return err
		}
	}
	for _, order := range orders(1, 1) {
		s, c := newTestStore(t)
		first := fact("기억", "바탕", "")
		first.Who.Connection = "처음 쓴 곳"
		seedMemory(t, s, oldID, first)
		w := goOffline(t, s, c, 2)
		w.pcs[0].writes(h10, "", []string{oldID}, from("노트북", "밀린 글"))
		w.pcs[1].writes(h11, "", []string{oldID}, from("데스크톱", "나중 글"))
		c.t = c.t.Add(24 * time.Hour)
		for _, pc := range order {
			w.mustSend(w.pcs[pc].waiting[0])
		}
		open, err := s.OpenSplits([]string{oldID})
		if err != nil || len(open[oldID]) != 1 {
			t.Fatalf("%+v %v", open, err)
		}
		one := open[oldID][0]
		if one.Lost.Connection != "노트북" || one.Base.Connection != "처음 쓴 곳" || one.Lost.UserWords {
			t.Errorf("차례 %v: 밀린 글 %+v 공통 글 %+v", order, one.Lost, one.Base)
		}
	}
}

func TestSplit_표시는_새것부터_셋까지_보이고_수는_모두_센다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 5)
	for i, pc := range w.pcs {
		pc.writes(time.Duration(5-i)*time.Hour, "", []string{oldID}, bodyEdit(oldID, fmt.Sprintf("%d의 글", i)))
	}
	c.t = c.t.Add(24 * time.Hour)
	for _, pc := range w.pcs {
		w.mustSend(pc.waiting[0])
	}
	open, err := s.OpenSplits(nil)
	var got []string
	for _, one := range open[oldID] {
		got = append(got, one.Lost.Body)
	}
	if err != nil || !slices.Equal(got, []string{"4의 글", "3의 글", "2의 글"}) {
		t.Fatalf("%v %v", got, err)
	}
	if n, err := s.SplitCount(); err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	if open, err := s.OpenSplits([]string{}); err != nil || len(open) != 0 {
		t.Fatalf("%+v %v", open, err)
	}
	if rep, err := s.Audit(AuditFilter{}); err != nil || len(rep.Conflicts) != 0 {
		t.Fatalf("갈라짐이 어긋남 목록에 섞였다: %+v %v", rep.Conflicts, err)
	}
}

// 딸린 일은 갈라진 길에서도 같은 트랜잭션에서 돈다. 사용자의 말로 푼 쌍은 그 글이 져도 풀린 채다: 먼저 왔으면 그랬을 것이다.
func TestLate_갈라진_쓰기도_딸린_일을_함께_한다(t *testing.T) {
	for _, wins := range []bool{true, false} {
		t.Run(fmt.Sprintf("내 글이 이김 %v", wins), func(t *testing.T) {
			s, c := newTestStore(t)
			neu, old := openPair(t, s)
			w := goOffline(t, s, c, 2)
			at := h10
			if wins {
				at = h12
			}
			mine := w.pcs[0].writes(at, "", []string{neu.ID}, updateBy(quoteEdit(neu)))
			theirs := w.pcs[1].writes(h11, "", []string{neu.ID}, bodyEdit(neu.ID, "남의 글"))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(theirs)
			w.mustSend(mine)
			stateIs(old.ID, StateSuperseded, neu.ID)(t, s)
			if m, _ := s.Get(neu.ID); !m.Pinned {
				t.Error("핵심 자리를 잇지 않았다")
			}
			if open, err := s.OpenConflicts(); err != nil || len(open) != 0 {
				t.Errorf("어긋남이 열려 있다: %v %v", open, err)
			}
		})
	}
}

func TestLate_갈라진_쓰기의_자리가_모자라면_아무것도_남기지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	w := goOffline(t, s, c, 2)
	mine := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "내 글"))
	theirs := w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "남의 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(theirs)
	before := dumpOf(t, s, lateTables...)
	full := errors.New("찼다")
	s.Room = func(int64) error { return full }
	if l := w.send(mine); !errors.Is(mine.err, full) || l.Outcome != "" {
		t.Fatalf("%q %v", l.Outcome, mine.err)
	}
	s.Room = nil
	sameDump(t, before, dumpOf(t, s, lateTables...))
	if l := w.mustSend(mine); l.Outcome != LateSplit {
		t.Fatalf("%q", l.Outcome)
	}
}

// 제목이 같은 현재값이 둘이면 저장은 그 하나에 들어간다. 그 결과 둘의 글이 같아져도, 저장이 바꾼 쪽이 그 쓰기의 기억이다.
func TestLate_같은_제목이_둘일_때의_저장은_글이_바뀐_쪽에_적는다(t *testing.T) {
	s, c := newTestStore(t)
	w := goOffline(t, s, c, 2)
	two(h10, saveBy(fact("같은 제목", "하나", "")), h11, saveBy(fact("같은 제목", "둘", "")))(w)
	c.t = c.t.Add(h13)
	w.mustSend(w.pcs[0].waiting[0])
	w.mustSend(w.pcs[1].waiting[0])
	ids := slices.Sorted(maps.Keys(currentValues(t, s)))
	if len(ids) != 2 {
		t.Fatalf("현재값 %v", ids)
	}
	for _, body := range []string{"하나", "둘"} {
		t.Run(body, func(t *testing.T) {
			s, c := copyOf(t, s, c), &clock{t: c.t}
			s.Now = c.now
			before := w.ops
			w := goOffline(t, s, c, 2)
			w.ops = before
			op := w.pcs[0].writes(h10, cID, ids, saveBy(fact("같은 제목", body, "")))
			w.pcs[1].writes(h11, "", ids[:1], tagEdit(ids[0], "태그"))
			w.pcs[1].writes(h11, "", ids[1:], tagEdit(ids[1], "태그"))
			c.t = c.t.Add(h13)
			w.mustSend(w.pcs[1].waiting[0])
			w.mustSend(w.pcs[1].waiting[1])
			w.mustSend(op)
			for id, now := range currentValues(t, s) {
				if want := op.late.Mine[id].Body; now.body != want {
					t.Errorf("%s의 글 %q, 바라는 것 %q", id, now.body, want)
				}
			}
		})
	}
}

// 결과를 실은 쓰기는 쓴 쪽에서 받아들인 것이다. 남이 기억을 확인하거나 고쳤다 되돌리면 글은 본 그대로인데 때만 나중이 된다. 그래서 난
// 거절로 쓰기를 버리지 않는다.
func TestLate_쓴_쪽에서_받아들인_쓰기는_글이_그대로인_기억_때문에_거절되지_않는다(t *testing.T) {
	pin := func(in SaveInput) SaveInput { in.Pin = true; return in }
	topic := "주제"
	isPinned := func(id string) func(*testing.T, *Store) {
		return func(t *testing.T, s *Store) {
			t.Helper()
			if m, err := s.Get(id); err != nil || !m.Pinned || m.State != StateCurrent {
				t.Errorf("%s: 핵심 %v, %s, %v", id, m.Pinned, m.State, err)
			}
		}
	}
	seedPinned := func(id string, in SaveInput) func(*testing.T, *Store) {
		return func(t *testing.T, s *Store) { seedMemory(t, s, id, pin(in)) }
	}
	for name, k := range map[string]struct {
		setup  func(t *testing.T, s *Store)
		touch  string // 남이 손댄 기억
		memory string
		named  []string
		run    func(*Store) error
		check  func(t *testing.T, s *Store)
	}{
		"핵심으로 저장": {seeded(fact("규칙", "옛 값", topic)), oldID, aID, nil, saveBy(pin(fact("새 값", "새 글", topic))),
			func(t *testing.T, s *Store) {
				if !textKeptIn(t, s, "새 글") || !textKeptIn(t, s, "옛 값") {
					t.Error("글이 사라졌다")
				}
			}},
		"핵심으로 올림":    {seeded(fact("규칙", "옛 값", topic)), oldID, "", []string{oldID}, pinning(oldID, true), isPinned(oldID)},
		"핵심으로 다시 저장": {seeded(fact("규칙", "옛 값", topic)), oldID, aID, []string{oldID}, saveBy(pin(fact("규칙", "옛 값", topic))), isPinned(oldID)},
		"핵심의 고침": {func(t *testing.T, s *Store) {
			seedMemory(t, s, oldID, fact("규칙", "옛 값", topic))
			seedPinned(cID, fact("다른 규칙", "다른 글", ""))(t, s)
		}, oldID, "", []string{cID}, updateBy(UpdateInput{ID: cID, Topic: &topic}), bodyIs(cID, "다른 글")},
		"핵심의 되돌리기": {func(t *testing.T, s *Store) {
			seedPinned(oldID, fact("규칙", "옛 값", topic))(t, s)
			alreadyDone(t, s, setUpOp, bID, saveBy(fact("새 값", "새 글", topic)))
		}, bID, "", []string{oldID, bID}, reverting(setUpOp), isPinned(oldID)},
	} {
		for how, theirs := range map[string]func(*testing.T, *Store){
			"확인": func(t *testing.T, s *Store) {
				if err := reviewing(k.touch, 0)(s); err != nil {
					t.Fatal(err)
				}
			},
			"고쳤다가 되돌림": func(t *testing.T, s *Store) {
				if _, err := s.Revert(changeBy(t, s, bodyEdit(k.touch, "잠깐 고친 글")), ai); err != nil {
					t.Fatal(err)
				}
			},
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				s, c := newTestStore(t)
				k.setup(t, s)
				w := goOffline(t, s, c, 1)
				op := w.pcs[0].writes(h11, k.memory, k.named, k.run)
				c.t = c.t.Add(h13)
				theirs(t, s)
				c.t = c.t.Add(24 * time.Hour)
				w.mustSend(op)
				k.check(t, s)
			})
		}
	}
}

// 갈라진 쓰기로도 적을 수 없는 것은 그 까닭으로 거절되고 아무것도 남지 않는다.
func TestLate_다시_적어_봐도_안_되는_쓰기는_그_까닭으로_거절된다(t *testing.T) {
	secret := "토큰 ghp_" + strings.Repeat("a1B2", 9)
	for name, k := range map[string]struct {
		run  func(*Store) error
		mine func(c *Content)
		want error
	}{
		"비밀 값":          {bodyEdit(oldID, secret), func(c *Content) { c.Body = secret }, ErrRejected},
		"보이지 않는 글자":     {bodyEdit(oldID, badBody), func(c *Content) { c.Body = badBody }, ErrRejected},
		"빈 제목":          {updateBy(UpdateInput{ID: oldID, Title: new(string)}), func(c *Content) { c.Title = "" }, ErrInvalid},
		"없는 변경의 되돌리기":   {reverting("l-00000000dead"), func(*Content) {}, ErrInvalid},
		"없는 세션의 되돌리기":   {revertingSession("없는 세션"), func(*Content) {}, ErrInvalid},
		"없는 버전 되살리기의 글": {restoring(oldID, 99), func(c *Content) { c.Body = badBody }, ErrRejected},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			c.t = c.t.Add(time.Hour)
			seen, before := seenNow(t, s), dumpOf(t, s, lateTables...)
			mine := seen[oldID].Content
			k.mine(&mine)
			l := &Late{Op: "l-2222000000d1", Named: []string{oldID}, Seen: seen, Mine: map[string]Content{oldID: mine}, Undone: []string{"l-00000000dead"}}
			err := asLate(s, l, c.t, c.t, k.run)
			if !errors.Is(err, k.want) {
				t.Errorf("%v, 바라는 것 %v", err, k.want)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}

// 거절은 갈라진 쓰기로 다시 적어 보고, 다시 보내면 될 수 있는 DB의 탓은 그대로 올린다. 결과가 없거나 처음 하는 쓰기의 거절은 그대로다.
func TestLate_거절만_갈라진_쓰기로_다시_적는다(t *testing.T) {
	refusal, fault := ErrInvalid, &fs.PathError{Op: "write", Path: "db", Err: errors.New("입출력")}
	for name, k := range map[string]struct {
		inThen, first, bare bool
		err                 error
		merged              bool
	}{
		"쓰기의 거절":      {err: refusal, merged: true},
		"딸린 일의 거절":    {inThen: true, err: refusal, merged: true},
		"쓰기의 DB 오류":   {err: fault},
		"딸린 일의 DB 오류": {inThen: true, err: fault},
		"처음 하는 쓰기":    {first: true, err: refusal},
		"결과가 없는 쓰기":   {bare: true, err: refusal},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			seen := seenNow(t, s)
			l := &Late{Op: "l-2222000000d1", First: k.first, Named: []string{oldID}, Seen: seen, Mine: map[string]Content{oldID: seen[oldID].Content}}
			if k.bare {
				l.Mine = nil
			}
			merged := false
			err := asLate(s, l, c.t, c.t, func(s *Store) error {
				return s.changeThenTx(func(tx *sql.Tx) error {
					if merged || k.inThen {
						return nil
					}
					return k.err
				}, func(*sql.Tx) error {
					if merged || !k.inThen {
						return nil
					}
					return k.err
				}, func(*sql.Tx) error { merged = true; return nil })
			})
			if merged != k.merged || k.merged != (err == nil) || !k.merged && !errors.Is(err, k.err) {
				t.Errorf("다시 적음 %v, 오류 %v", merged, err)
			}
		})
	}
}

// 믿을 수 없는 출처의 쓰기가 그새 등급이 오른 기억에 닿으면 거기서 하나도 적용되지 않는다. 남길 글도 없으면 거절이고, 출처도 남기지
// 않는다: 적용했다고 답하면 쓴 쪽은 버려진 것을 모르고, 그 기억은 제 글을 말하지 않은 웹의 근거를 얻는다.
func TestLate_등급에_막힌_쓰기는_남길_글이_없으면_거절된다(t *testing.T) {
	web := []Source{{Kind: SourceFile, Ref: "https://example.com/2", Excerpt: "웹 글", Trust: TrustUntrusted}}
	removed := StateRemoved
	theirs := UpdateInput{ID: oldID, Body: textOf("사용자의 글"), Sources: []Source{{Kind: SourceQuote, Excerpt: userWords}}}
	confirmed := theirs
	confirmed.Body = nil
	for name, k := range map[string]struct {
		in      UpdateInput
		by      UpdateInput // 그새 남이 한 것
		refused bool
	}{
		"태그":            {UpdateInput{ID: oldID, Tags: &[]string{"웹 태그"}}, confirmed, true},
		"치움":            {UpdateInput{ID: oldID, State: &removed}, confirmed, true},
		"출처만":           {UpdateInput{ID: oldID}, confirmed, true},
		"연결":            {UpdateInput{ID: oldID, Link: []LinkTo{{ID: cID}}}, confirmed, true},
		"글까지 바뀐 기억의 태그": {UpdateInput{ID: oldID, Tags: &[]string{"웹 태그"}}, theirs, true},
		"그새 같은 글이 된 고침": {UpdateInput{ID: oldID, Body: textOf("사용자의 글"), Tags: &[]string{"웹 태그"}}, theirs, true},
		"글":             {UpdateInput{ID: oldID, Body: textOf("웹의 고친 글")}, confirmed, false},
		"사용자의 말을 함께 단 웹의 태그": {UpdateInput{ID: oldID, Tags: &[]string{"웹 태그"}, Who: Who{Actor: ActorAI, UserQuote: userWords}}, confirmed, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seed := fact("기억", "바탕", "")
			seed.Source = Source{Kind: SourceFile, Ref: "https://example.com", Excerpt: "바탕", Trust: TrustUntrusted}
			seedMemory(t, s, oldID, seed)
			seedMemory(t, s, cID, fact("다른 기억", "다른 글", ""))
			w := goOffline(t, s, c, 1)
			k.in.Sources = web
			if k.in.Who.Actor == "" {
				k.in.Who = ai
			}
			op := w.pcs[0].writes(h10, "", []string{oldID, cID}, updateAs(k.in))
			c.t = c.t.Add(time.Hour)
			k.by.Who = ai
			if err := updateAs(k.by)(s); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(24 * time.Hour)
			before := dumpOf(t, s, lateTables...)
			l := w.send(op)
			if !k.refused {
				if op.err != nil {
					t.Fatal(op.err)
				}
				return
			}
			if !errors.Is(op.err, ErrUntrusted) {
				t.Errorf("%q %v", l.Outcome, op.err)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}

// 그새 핵심에 오를 수 없게 된 기억을 핵심에 올리는 것도 같다. 글이 함께 있으면 글은 적고 핵심만 빼며, 뺀 것을 알린다.
func TestLate_핵심에_오를_수_없게_된_기억은_핵심만_청하면_거절되고_글은_적는다(t *testing.T) {
	repo, removed := "project:demo", StateRemoved
	seed := fact("기억", "바탕", "")
	replaced := fact("새 기억", "새 값", "")
	for name, k := range map[string]struct {
		theirs func(*Store) error
		want   error
	}{
		"핵심이 없는 범위로 옮김": {updateBy(UpdateInput{ID: oldID, Scope: &repo}), ErrInvalid},
		"치움":            {updateBy(UpdateInput{ID: oldID, State: &removed}), ErrInvalid},
		"핵심에 못 오르는 기억에 대체됨": {func(s *Store) error {
			if err := replacing(replaced, oldID)(s); err != nil {
				return err
			}
			m, err := s.List(StateCurrent)
			if err != nil {
				return err
			}
			return updateBy(UpdateInput{ID: m[0].ID, Scope: &repo})(s)
		}, ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, seed)
			w := goOffline(t, s, c, 1)
			pin := w.pcs[0].writes(h10, "", []string{oldID}, pinning(oldID, true))
			c.t = c.t.Add(time.Hour)
			if err := k.theirs(s); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(24 * time.Hour)
			before := dumpOf(t, s, lateTables...)
			if l := w.send(pin); !errors.Is(pin.err, k.want) {
				t.Errorf("%q %v %v", l.Outcome, l.Notes, pin.err)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
	t.Run("되살리기", func(t *testing.T) {
		s, c := newTestStore(t)
		pinned := seed
		pinned.Pin = true
		seedMemory(t, s, oldID, pinned)
		for _, run := range []func(*Store) error{pinning(oldID, false), bodyEdit(oldID, "둘째 글")} {
			if err := run(s); err != nil {
				t.Fatal(err)
			}
		}
		w := goOffline(t, s, c, 1)
		var got VersionRestore
		restore := w.pcs[0].writes(h10, "", []string{oldID}, func(s *Store) (err error) {
			got, err = s.RestoreVersion(oldID, 2, ai) // 저장하고 핵심에 올린 버전
			return err
		})
		if !got.Pinned {
			t.Fatalf("%+v", got)
		}
		c.t = c.t.Add(time.Hour)
		if err := updateBy(UpdateInput{ID: oldID, Scope: &repo})(s); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(24 * time.Hour)
		if l := w.mustSend(restore); !slices.Equal(l.Notes, []LateNote{{Kind: noteCoreFull, Memory: oldID}}) || got.PinReason != PinReasonNotPinnable {
			t.Errorf("알림 %v, 까닭 %q", l.Notes, got.PinReason)
		}
		if m := getNow(t, s, oldID); m.Body != seed.Body || m.Pinned {
			t.Errorf("%+v", m)
		}
	})
	t.Run("글이 함께 있는 저장", func(t *testing.T) {
		s, c := newTestStore(t)
		seedMemory(t, s, oldID, seed)
		w := goOffline(t, s, c, 1)
		in := fact("기억", "고친 글", "")
		in.Pin = true
		save := w.pcs[0].writes(h10, aID, []string{oldID}, saveBy(in))
		c.t = c.t.Add(time.Hour)
		if err := updateBy(UpdateInput{ID: oldID, Scope: &repo})(s); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(24 * time.Hour)
		l := w.mustSend(save)
		if !slices.Equal(l.Notes, []LateNote{{Kind: noteCoreFull, Memory: oldID}}) {
			t.Errorf("알림 %v", l.Notes)
		}
		if m := getNow(t, s, oldID); m.Body != "고친 글" || m.Pinned || m.Scope != repo {
			t.Errorf("%+v", m)
		}
	})
}

// 쓴 쪽에서는 되살린 기억의 자리를 더 나중 기억이 가져가 있었고, 그 기억을 여기서 먼저 완전히 지웠다. 쓰기가 먼저 온 것과 같이 대체된 채
// 가리키는 것만 비운다.
func TestLate_완전히_지운_기억에_대체된_결과는_지운_기억을_가리키지_않는다(t *testing.T) {
	for _, forgetFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("먼저 지움=", forgetFirst), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("첫 포트", "7070", "포트"))
			c.t = c.t.Add(time.Hour)
			second, _ := savedAs(t, s, fact("둘째 포트", "8080", "포트"))
			stateIs(oldID, StateSuperseded, second.ID)(t, s)
			seen := Basis{Content: ContentOf(mustGet(t, s, oldID)), At: c.t.UnixMilli()}
			restored := c.t.Add(time.Hour)
			c.t = c.t.Add(2 * time.Hour)
			third, _ := savedAs(t, s, fact("셋째 포트", "9090", "포트"))

			mine := seen.Content
			mine.SupersededBy, mine.StaleReason = third.ID, seatReason+third.Title
			l := &Late{Op: "l-222200000001", Seen: map[string]Basis{oldID: seen}, Mine: map[string]Content{oldID: mine}}
			restore := func() {
				must(t, asLate(s, l, restored, c.t, func(s *Store) error { _, err := s.RestoreVersion(oldID, 1, ai); return err }))
			}
			forget := func() {
				_, err := s.Forget(ForgetInput{IDs: []string{third.ID}})
				must(t, err)
			}
			if forgetFirst {
				forget()
				restore()
			} else {
				restore()
				stateIs(oldID, StateSuperseded, third.ID)(t, s)
				forget()
			}
			soundStore(t, s)
			stateIs(oldID, StateSuperseded, "")(t, s)
			if m := mustGet(t, s, oldID); m.StaleReason != forgetSuccessorGone {
				t.Errorf("대체된 까닭 %q", m.StaleReason)
			}
			if told := slices.Contains(l.Notes, LateNote{Kind: noteForgotten, Memory: third.ID}); told != forgetFirst {
				t.Errorf("알린 것 %+v", l.Notes)
			}
		})
	}
}

// 시계가 늦은 컴퓨터의 쓰기는 그 컴퓨터에서 같은 주제의 기억에 밀려 대체될 수 있다. 서버는 제 시각으로 다시 견주니 시계가 맞는
// 컴퓨터의 것과 같은 결과다.
func TestLate_시계가_늦은_컴퓨터가_주제_자리에_쓴_것도_시계가_맞는_것과_같다(t *testing.T) {
	web := fact("웹의 글", "웹에서 읽은 글", "주제")
	web.Source = Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
	for name, k := range map[string]struct {
		named []string
		run   func(*Store) error
	}{
		"웹 글을 그대로 다시 저장": {nil, saveBy(fact("웹의 글", "웹에서 읽은 글", "주제"))},
		"웹 글을 고쳐 다시 저장":  {nil, saveBy(fact("웹의 글", "고쳐 저장한 글", "주제"))},
		"자리의 기억을 다시 저장":  {nil, saveBy(fact("AI의 기억", "고쳐 저장한 글", "주제"))},
		"새 기억":           {nil, saveBy(fact("새 기억", "새 글", "주제"))},
		"주제 옮기기":         {[]string{cID}, topicEdit(cID, "주제")},
	} {
		for since, other := range map[string]func(*Store) error{
			"그대로": nil, "남의 태그": tagEdit(oldID, "남의 태그"), "남의 글": bodyEdit(oldID, "남의 글"), "남이 옮김": topicEdit(oldID, "다른 주제"),
		} {
			want := ""
			for _, skew := range []time.Duration{0, -10 * time.Minute, -3 * time.Hour, 3 * time.Hour} {
				t.Run(fmt.Sprintf("%s %s 시계 %v", name, since, skew), func(t *testing.T) {
					s, c := newTestStore(t)
					seedMemory(t, s, cID, fact("다른 기억", "다른 글", "옛 주제"))
					seedMemory(t, s, oldID, fact("AI의 기억", "AI의 글", "주제"))
					c.t = c.t.Add(time.Minute)
					seedMemory(t, s, aID, web)
					w := goOffline(t, s, c, 2)
					w.pcs[0].skew = skew
					op := w.pcs[0].writes(5*time.Minute, bID, k.named, k.run)
					if other != nil {
						theirs := w.pcs[1].writes(2*time.Minute, "", []string{oldID}, other)
						c.t = c.t.Add(24 * time.Hour)
						w.mustSend(theirs)
					}
					c.t = c.t.Add(24 * time.Hour)
					w.mustSend(op)
					ms, err := s.List()
					if err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, m := range ms {
						got = append(got, fmt.Sprintf("%s %s %s %s %q %q", m.ID, m.State, m.SupersededBy, m.Topic, m.Body, m.Tags))
					}
					slices.Sort(got)
					all := fmt.Sprintf("%s\n표시 %q", strings.Join(got, "\n"), lostTexts(t, s))
					if want == "" {
						want = all
					}
					if all != want {
						t.Errorf("%s\n시계가 맞을 때\n%s", all, want)
					}
				})
			}
		}
	}
}

// 웹 글을 제 말로 고쳐 저장하고 이어 고친 사이에 남이 그 주제에 새 값과 다른 글을 저장했다. 어느 차례로 오든 마지막에 말한 것이 현재값이고,
// 이어 고친 글은 자리를 얻지 못해도 밀린 글로 보인다.
func TestLate_웹_글을_이어_고쳐_저장한_것도_마지막에_말한_때로_자리를_겨룬다(t *testing.T) {
	web := func(title, body string) SaveInput {
		in := fact(title, body, "주제")
		in.Source = Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
		return in
	}
	for _, counts := range [][]int{{2, 1}, {2, 1, 1}} {
		for _, order := range orders(counts...) {
			t.Run(fmt.Sprint(order), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, aID, web("웹의 글", "웹에서 읽은 글"))
				c.t = c.t.Add(time.Minute)
				seedMemory(t, s, cID, web("웹의 다른 글", "웹에서 읽은 다른 글"))
				w := goOffline(t, s, c, 3)
				ops := [][]*offlineWrite{
					{w.pcs[0].writes(1*time.Hour, oldID, nil, saveBy(fact("웹의 글", "첫 고침", "주제"))),
						w.pcs[0].writes(3*time.Hour, oldID, nil, saveBy(fact("웹의 글", "둘째 고침", "주제")))},
					{w.pcs[1].writes(2*time.Hour, bID, nil, saveBy(fact("새 기억", "새 글", "주제")))},
					{w.pcs[2].writes(4*time.Hour, oldID, nil, saveBy(fact("웹의 다른 글", "웹에서 읽은 다른 글", "주제")))},
				}
				c.t = c.t.Add(24 * time.Hour)
				for _, pc := range order {
					w.mustSend(ops[pc][0])
					ops[pc] = ops[pc][1:]
				}
				soundStore(t, s)
				stands, lost := aID, "새 글"
				if len(counts) == 3 {
					stands, lost = cID, "둘째 고침"
				}
				stateIs(stands, StateCurrent, "")(t, s)
				if got := lostTexts(t, s); !slices.ContainsFunc(got, func(m string) bool { return strings.HasPrefix(m, stands+": "+lost+" < ") }) {
					t.Errorf("%s의 표시가 없다: %q", lost, got)
				}
			})
		}
	}
}
