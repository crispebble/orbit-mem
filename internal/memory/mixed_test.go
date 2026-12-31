package memory

import (
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 컴퓨터 셋과 서버 하나가 아무 쓰기나 아무 차례로 주고받아도 늘 참이어야 하는 것을 본다. 도착 차례마다 현재값이 같은지는 묻지 않는다:
// 웹 글의 등급과 셋 이상이 맞물린 쓰기에서는 먼저 온 쪽에 달린 것이 있다.
//
// 걸음은 씨앗만으로 정해지고 저마다 따로 뜻을 지닌다(고르는 것은 그때 있는 기억의 수로 나눈 나머지다). 그래서 몇을 빼도 나머지가 돌고,
// 어긋나면 shorten이 가장 짧은 차례로 줄인다.
//
//	go test ./internal/memory -run 'TestMixed_/씨앗_17$' -mixed.shorten
//	go test ./internal/memory -run TestMixed_ -mixed.seeds 500

var (
	mixedSeeds   = flag.Int("mixed.seeds", 50, "seeds TestMixed_ runs")
	mixedShorten = flag.Bool("mixed.shorten", false, "shorten the steps of a seed that fails")
)

const mixedWrites = 200

// step은 한 걸음이다. a, b, c는 무엇을 고를지다.
type step struct {
	what    string
	pc      int
	a, b, c int
	wait    time.Duration // 이 걸음 전에 지나는 때
}

func (p step) String() string {
	return fmt.Sprintf(`{"%s", %d, %d, %d, %d, %d * time.Minute}`, p.what, p.pc, p.a, p.b, p.c, p.wait/time.Minute)
}

// mixedKinds는 컴퓨터가 하는 쓰기다. 여러 번 적은 것은 그만큼 자주 나온다.
var mixedKinds = []string{
	"새 제목", "새 제목", "같은 제목", "같은 주제", "같은 주제", "지목한 대체", "연결이 있는 저장", "다시 저장", "웹 글 저장",
	"글", "글", "글", "글", "태그", "태그", "주제 옮기기", "바뀐 것 없음", "치움", "치움", "핵심 올림", "핵심 내림", "확인",
	"되돌리기", "되돌리기", "되돌리기", "세션 되돌리기", "되살리기", "되살리기", "잇기", "떼기",
}

func mixedSteps(seed int64) []step {
	rng := rand.New(rand.NewSource(seed))
	var steps []step
	for writes := 0; writes < mixedWrites; {
		p := step{pc: rng.Intn(3), a: rng.Intn(1000), b: rng.Intn(1000), c: rng.Intn(1000), wait: time.Duration(rng.Intn(90)) * time.Minute}
		switch n := rng.Intn(100); {
		case n < 52:
			p.what = mixedKinds[rng.Intn(len(mixedKinds))]
			writes++
		case n < 57:
			p.what = "앱의 고침"
			writes++
		case n < 59:
			p.what = "완전히 지우기"
			writes++
		case n < 95:
			p.what = "보내기"
		default:
			p.what = "받기"
		}
		steps = append(steps, p)
	}
	return steps
}

// mixed는 걸음을 밟는 세상이다. 어긋난 것은 돌려주지 않고 bad에 모은다.
type mixed struct {
	t      *testing.T
	c      *clock
	server *Store
	pcs    [3]*mixedPC
	n      int // 지금까지 만든 id와 글
	bad    []string

	kept    map[string]bool   // 어딘가에 있어야 하는 본문
	gone    map[string]bool   // 완전히 지운 기억
	sighted map[string]bool   // 보통의 다시 저장이 등급만 올린 웹 글 기억(seatless)
	texts   map[string]string // 서버의 지금 현재값. 기억 → 본문
	closed  map[string]bool   // 이미 닫힌 표시
}

type mixedPC struct {
	name    string
	skew    time.Duration
	replica *Store // 서버에서 받은 것만 있다
	ahead   *Store // 그 위에 보내지 않은 쓰기를 얹은 것
	waiting []*mixedWrite
	sent    []*mixedWrite
}

type mixedWrite struct {
	what   string
	late   Late
	made   time.Time
	fresh  string          // 이 쓰기가 처음 말한 본문
	undoes string          // 되돌리는 원장 줄
	knew   map[string]bool // 쓴 때 이 컴퓨터에 있던 본문
	run    func(*Store) error
}

// open은 비었거나 from을 베낀 저장소다. 꺼지는 것도 여러 프로세스도 보지 않는 시험이라 파일 없이 메모리에만 둔다.
func (w *mixed) open(from *Store) *Store {
	w.t.Helper()
	testtier.Heavy(w.t, "SQLite")
	uri := fmt.Sprintf("file:/mixed-%d?vfs=memdb", mixedStores.Add(1))
	db, err := sql.Open("sqlite", uri+"&_txlock=immediate&_pragma="+strings.Join(storePragmas, "&_pragma="))
	if err != nil {
		w.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if from != nil {
		if err = db.Ping(); err == nil {
			_, err = from.DB().Exec(`VACUUM INTO ?`, uri)
		}
	} else {
		err = migrate(db)
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return &Store{db: db, Now: w.c.now, Policy: DefaultPolicy(), LocalFiles: true}
}

var mixedStores atomic.Int64

func (w *mixed) wrong(format string, args ...any) {
	w.bad = append(w.bad, fmt.Sprintf(format, args...))
}

// runMixed는 걸음을 밟고 처음 어긋난 것을 준다. 다 맞으면 빈 값이다.
func runMixed(t *testing.T, steps []step) string {
	t.Helper()
	w := &mixed{t: t, c: &clock{t: time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)},
		kept: map[string]bool{}, gone: map[string]bool{}, sighted: map[string]bool{}, texts: map[string]string{}, closed: map[string]bool{}}
	w.server = w.open(nil)
	for i, skew := range []time.Duration{0, 3 * time.Hour, -3 * time.Hour} {
		pc := &mixedPC{name: fmt.Sprintf("s-%d", i), skew: skew, replica: w.open(nil)}
		w.pcs[i] = pc
		w.receive(pc)
	}
	defer func() {
		w.server.Close()
		for _, pc := range w.pcs {
			pc.replica.Close()
			pc.ahead.Close()
		}
	}()
	for i, p := range steps {
		w.c.t = w.c.t.Add(p.wait)
		if w.step(p); len(w.bad) > 0 {
			return fmt.Sprintf("걸음 %d %v: %s", i, p, strings.Join(w.bad, "\n  "))
		}
	}
	for left := true; left; {
		left = false
		for _, pc := range w.pcs {
			if len(pc.waiting) > 0 {
				left = true
				w.c.t = w.c.t.Add(time.Minute)
				w.send(pc)
			}
		}
	}
	w.whole()
	// 다시 온 쓰기는 그 뒤에 무엇이 바뀌었든 아무것도 바꾸지 않는다
	before := dumpOf(t, w.server, lateTables...)
	for _, pc := range w.pcs {
		for _, op := range pc.sent {
			l := op.arriving()
			if err := asLate(w.server, l, w.c.t, w.c.t, op.run); err != nil || l.Outcome != LateAlready {
				w.wrong("다시 온 %s(%s): %q %v", op.what, op.late.Op, l.Outcome, err)
			}
		}
	}
	for table, rows := range dumpOf(t, w.server, lateTables...) {
		if !slices.Equal(rows, before[table]) {
			w.wrong("다시 온 쓰기가 %s를 바꿨다", table)
		}
	}
	whole := replicatedOf(t, w.server)
	for _, pc := range w.pcs {
		pull(t, w.server, pc.replica, 50)
		if replicatedOf(t, pc.replica) != whole {
			w.wrong("%s의 사본이 서버와 다르다", pc.name)
		}
	}
	return strings.Join(w.bad, "\n  ")
}

func (w *mixed) step(p step) {
	pc := w.pcs[p.pc]
	switch p.what {
	case "보내기":
		if len(pc.waiting) > 0 {
			w.send(pc)
		}
	case "받기":
		w.receive(pc)
	case "앱의 고침":
		// 앱은 서버의 지금을 보고 고친다: 덮는 것은 지금과 같고 표시가 없다.
		if m, ok := pick(w.t, w.server, p.a, StateCurrent); ok {
			body := w.text()
			w.server.Guarded = true
			_, _, err := w.server.UpdateWith(UpdateInput{ID: m.ID, Body: &body, Who: Who{Actor: ActorAI, Session: "s-app"}})
			w.server.Guarded = false
			if err == nil {
				w.kept[body] = true
			} else if !errors.Is(err, ErrKeepCore) && !errors.Is(err, ErrUntrusted) {
				w.wrong("앱의 고침: %v", err)
			}
			w.after(nil, nil)
		}
	case "완전히 지우기":
		if m, ok := pick(w.t, w.server, p.a); ok {
			had := w.bodies(w.server, "memory_id=?", m.ID)
			if _, err := w.server.Forget(ForgetInput{IDs: []string{m.ID}}); err != nil {
				w.wrong("완전히 지우기: %v", err)
			}
			w.gone[m.ID] = true
			for body := range had {
				delete(w.kept, body)
			}
			w.after(nil, nil)
		}
	default:
		w.write(pc, p)
	}
}

// pick은 s의 기억 가운데 n번째다. 만든 차례로 센다.
func pick(t *testing.T, s *Store, n int, states ...string) (Memory, bool) {
	t.Helper()
	ms, err := s.List(states...)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 {
		return Memory{}, false
	}
	slices.SortFunc(ms, func(a, b Memory) int { return strings.Compare(a.ID, b.ID) })
	// 셋이 같은 기억에서 자주 만나게 가장 새것 몇에서 고른다
	if len(ms) > 6 && n%4 != 0 {
		ms = ms[len(ms)-6:]
	}
	return ms[n%len(ms)], true
}

// text는 처음 말하는 본문이다. 셋에 하나는 길어, 핵심이 셋이면 거의 찬다.
func (w *mixed) text() string {
	w.n++
	body := fmt.Sprintf("%d번째 글", w.n)
	if w.n%3 == 0 {
		body += strings.Repeat(" 긴 글", 220)
	}
	return body
}

// bodies는 cond에 드는 버전의 본문이다.
func (w *mixed) bodies(s *Store, cond string, args ...any) map[string]bool {
	w.t.Helper()
	rows, err := s.DB().Query(`SELECT DISTINCT json_extract(snapshot,'$.body') FROM memory_versions WHERE `+cond, args...)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			w.t.Fatal(err)
		}
		out[body] = true
	}
	return out
}

// call은 컴퓨터 pc의 걸음 p가 부르는 것이다. 고를 것이 없으면 nil이다.
func (w *mixed) call(pc *mixedPC, p step) (run func(*Store) error, fresh, undoes string, named []string) {
	who := Who{Actor: ActorAI, Session: pc.name}
	topic := func(n int) string { return fmt.Sprintf("주제 %d", n%4) }
	save := func(title, topic, body string) SaveInput {
		return SaveInput{Kind: KindFact, Title: title, Body: body, Topic: topic, Scope: ScopeGlobal, Session: pc.name,
			Source: Source{Kind: SourceSession, Ref: pc.name}, Who: who}
	}
	saves := func(in SaveInput) func(*Store) error {
		return func(s *Store) error { _, _, err := s.SaveWith(in); return err }
	}
	m, ok := pick(w.t, pc.ahead, p.a, StateCurrent)
	any, some := pick(w.t, pc.ahead, p.b)
	edit := func(in UpdateInput) (func(*Store) error, string, string, []string) {
		if !ok {
			return nil, "", "", nil
		}
		in.ID, in.Who = m.ID, who
		return func(s *Store) error { _, _, err := s.UpdateWith(in); return err }, fresh, "", []string{m.ID}
	}
	switch p.what {
	case "새 제목", "같은 제목", "같은 주제", "지목한 대체", "연결이 있는 저장", "웹 글 저장":
		fresh = w.text()
		in := save(fmt.Sprintf("제목 %d", w.n), "", fresh)
		switch p.what {
		case "같은 제목":
			in.Title = fmt.Sprintf("같은 제목 %d", p.a%3)
		case "같은 주제":
			in.Topic = topic(p.a)
		case "웹 글 저장":
			in.Topic, in.Source = topic(p.a), Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
		case "지목한 대체":
			if !ok {
				return nil, "", "", nil
			}
			in.Supersedes, named = []string{m.ID}, []string{m.ID}
		case "연결이 있는 저장":
			if !some {
				return nil, "", "", nil
			}
			in.Links, named = []LinkTo{{ID: any.ID}}, []string{any.ID}
		}
		return saves(in), fresh, "", named
	case "다시 저장":
		if !ok {
			return nil, "", "", nil
		}
		return saves(save(m.Title, m.Topic, m.Body)), "", "", []string{m.ID}
	case "글":
		fresh = w.text()
		return edit(UpdateInput{Body: &fresh})
	case "태그":
		return edit(UpdateInput{Tags: &[]string{fmt.Sprintf("태그 %d", p.b%3)}})
	case "주제 옮기기":
		to := topic(p.b)
		return edit(UpdateInput{Topic: &to})
	case "바뀐 것 없음":
		return edit(UpdateInput{Body: &m.Body})
	case "치움":
		state := StateRemoved
		return edit(UpdateInput{State: &state, Action: "remove"})
	case "핵심 올림", "핵심 내림":
		if !ok {
			return nil, "", "", nil
		}
		return func(s *Store) error { _, _, err := s.SetPin(m.ID, p.what == "핵심 올림", who); return err }, "", "", []string{m.ID}
	case "확인":
		if !ok {
			return nil, "", "", nil
		}
		return func(s *Store) error { _, _, err := s.ReviewedWith(m.ID, []int{0, 7, 30}[p.b%3], who); return err }, "", "", []string{m.ID}
	case "되돌리기":
		lines, err := pc.ahead.Ledger(LedgerFilter{Limit: 8})
		if err != nil {
			w.t.Fatal(err)
		}
		if len(lines) == 0 {
			return nil, "", "", nil
		}
		id := lines[p.a%len(lines)].ID
		return func(s *Store) error { _, err := s.Revert(id, who); return err }, "", id, nil
	case "세션 되돌리기":
		return func(s *Store) error { _, err := s.RevertSession(w.pcs[p.a%3].name, who); return err }, "", "", nil
	case "되살리기":
		if !some {
			return nil, "", "", nil
		}
		version := 1 + p.a%any.Version
		return func(s *Store) error { _, err := s.RestoreVersion(any.ID, version, who); return err }, "", "", []string{any.ID}
	case "잇기", "떼기":
		if !ok || !some || m.ID == any.ID {
			return nil, "", "", nil
		}
		link, unlink := []LinkTo{{ID: any.ID}}, []UnlinkOf(nil)
		if p.what == "떼기" {
			links, err := pc.ahead.Links()
			if err != nil {
				w.t.Fatal(err)
			}
			if len(links) == 0 {
				return nil, "", "", nil
			}
			l := links[p.a%len(links)]
			m.ID, link, unlink = l.A, nil, []UnlinkOf{{ID: l.B}}
			any.ID = l.B
		}
		return func(s *Store) error { _, err := s.Relink(m.ID, link, unlink, who); return err }, "", "", []string{m.ID, any.ID}
	}
	w.t.Fatalf("모르는 걸음 %q", p.what)
	return nil, "", "", nil
}

// write는 컴퓨터가 앞선 사본에 쓰고 보낼 목록에 넣는 것이다. 거기서 거절된 쓰기는 없던 것이다.
func (w *mixed) write(pc *mixedPC, p step) {
	run, fresh, undoes, named := w.call(pc, p)
	if run == nil {
		return
	}
	w.n++
	op := &mixedWrite{what: p.what, fresh: fresh, undoes: undoes, run: run, made: w.c.t.Add(pc.skew),
		late: Late{Op: fmt.Sprintf("l-%012x", w.n), Memory: fmt.Sprintf("m-%012x", w.n), First: true, Named: named}}
	open, err := pc.ahead.OpenSplits(nil)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, of := range open {
		for _, one := range of {
			op.late.Splits = append(op.late.Splits, one.ID)
		}
	}
	if err := asLate(pc.ahead, &op.late, op.made, op.made, run); err != nil {
		return
	}
	received := seenNow(w.t, pc.replica)
	for id, b := range op.late.Seen {
		b.At = received[id].At
		op.late.Seen[id] = b
	}
	op.knew = w.bodies(pc.ahead, "1=1")
	pc.waiting = append(pc.waiting, op)
}

func (op *mixedWrite) arriving() *Late {
	return &Late{Op: op.late.Op, Memory: op.late.Memory, Seen: op.late.Seen, Mine: op.late.Mine, Splits: op.late.Splits, Made: op.made.UnixMilli()}
}

func (op *mixedWrite) runOn(s *Store, now, sent time.Time) (*Late, error) {
	l := op.arriving()
	made := MadeAt(now.UnixMilli(), sent.UnixMilli(), op.made.UnixMilli(), l.Seen)
	return l, asLate(s, l, time.UnixMilli(made), now, op.run)
}

// receive는 서버의 지금을 받고, 보내지 않은 쓰기를 그 위에 다시 얹는다.
func (w *mixed) receive(pc *mixedPC) {
	pull(w.t, w.server, pc.replica, 50)
	if pc.ahead != nil {
		pc.ahead.Close()
	}
	pc.ahead = w.open(pc.replica)
	for _, op := range pc.waiting {
		op.runOn(pc.ahead, w.c.t, w.c.t.Add(pc.skew)) // 서버가 거절할 것은 여기서도 거절된다
	}
}

// send는 맨 앞의 쓰기를 서버로 보낸다.
func (w *mixed) send(pc *mixedPC) {
	op := pc.waiting[0]
	pc.waiting = pc.waiting[1:]
	was, err := w.server.List()
	if err != nil {
		w.t.Fatal(err)
	}
	l, err := op.runOn(w.server, w.c.t, w.c.t.Add(pc.skew))
	if err != nil {
		// 거절해도 되는 것은 되돌릴 변경이 서버의 원장에 없을 때뿐이다. 나머지는 쓴 사람이 성공으로 들은 쓰기를 버리는 것이다.
		if _, missing := w.server.LedgerEntry(op.undoes); op.undoes == "" || missing == nil {
			w.wrong("%s(%s)가 거절됐다: %q %v", op.what, op.late.Op, l.Outcome, err)
		}
		w.after(nil, nil)
		return
	}
	pc.sent = append(pc.sent, op)
	if op.fresh != "" && !w.about(op, l) {
		w.kept[op.fresh] = true
	}
	for _, m := range was {
		if m.Trust != TrustUntrusted {
			continue
		}
		now, err := getTx(w.server.db, m.ID)
		if err != nil {
			w.t.Fatal(err)
		}
		if now.Trust != TrustUntrusted && now.Version == m.Version {
			w.sighted[m.ID] = true
		}
	}
	w.after(op, l)
}

// about은 이 쓰기의 글이 완전히 지운 기억의 것이라 버려졌는지다.
func (w *mixed) about(op *mixedWrite, l *Late) bool {
	for id, c := range op.late.Mine {
		if c.Body == op.fresh && slices.Contains(l.Notes, LateNote{Kind: noteForgotten, Memory: id}) {
			return true
		}
	}
	return false
}

// after는 서버를 바꾼 걸음마다 참이어야 하는 것이다. op가 nil이면 서버의 지금을 보고 한 일이라 덮은 글을 묻지 않는다.
func (w *mixed) after(op *mixedWrite, l *Late) {
	now := map[string]string{}
	ms, err := w.server.List(StateCurrent)
	if err != nil {
		w.t.Fatal(err)
	}
	held := map[string]bool{}
	seats, core := map[string]Memory{}, map[string]int{}
	for _, m := range ms {
		if m, err = getTx(w.server.db, m.ID); err != nil {
			w.t.Fatal(err)
		}
		now[m.ID], held[m.Body] = m.Body, true
		if m.Pinned {
			core[m.Scope] += CoreRunes(m)
		}
		if seat := seatOf(m, m.Trust); seat != "" && !w.seatless(m) {
			if other, ok := seats[seat]; ok {
				w.wrong("%s에 현재값이 둘이다: %s %s", m.Topic, other.ID, m.ID)
			}
			seats[seat] = m
		}
	}
	for scope, used := range core {
		if used > CoreLimit(scope) {
			w.wrong("%s 핵심이 한도를 넘었다: %d", scope, used)
		}
	}
	marks := w.marks()
	if op != nil {
		noted := func(kind, id string) bool { return slices.Contains(l.Notes, LateNote{Kind: kind, Memory: id}) }
		shown := func(id, body string) bool {
			return held[body] || noted(noteKeptRemoved, id) || slices.ContainsFunc(marks, func(m mixedMark) bool { return m.lost == body })
		}
		for id, body := range w.texts {
			if now[id] != body && !op.knew[body] && !w.gone[id] && !shown(id, body) {
				w.wrong("%s(%s)가 받은 적 없는 글 %q(%s)를 말없이 덮었다", op.what, op.late.Op, body, id)
			}
		}
		for id, c := range op.late.Mine {
			if op.fresh != "" && c.Body == op.fresh && !shown(id, op.fresh) && !w.about(op, l) && !slices.ContainsFunc(l.Notes, func(n LateNote) bool { return n.Kind == noteKeptRemoved }) {
				w.wrong("%s(%s)의 글 %q(%s)가 말없이 밀렸다: %v", op.what, op.late.Op, op.fresh, id, l.Notes)
			}
		}
	}
	for _, m := range marks {
		if m.ResolvedAt == 0 || w.closed[m.ID] {
			continue
		}
		w.closed[m.ID] = true
		// 고침과 확인이 닫는 것은 그 표시를 본 쓰기뿐이다. 나머지 까닭은 밀린 글이 다시 섰거나, 이어 고쳤거나, 되돌렸거나, 기억이 치워진 것이다.
		if op != nil && (m.Resolution == splitEdited || m.Resolution == splitReviewed) && !slices.Contains(op.late.Splits, m.ID) {
			w.wrong("%s(%s)가 보지 못한 표시 %s를 닫았다", op.what, op.late.Op, m.ID)
		}
	}
	w.texts = now
}

// seatless는 기억 m이 제 주제의 자리 없이 현재값인 것이 알려진 결함 때문인지다. 믿을 수 없는 웹 글뿐이던 기억을 믿을 수 있는 출처로
// 다시 저장하면 보통의 저장(sightTx)은 버전을 쓰지 않고 등급만 올려, 자리 칸이 빈 채로 남는다. 그 길을 지난 기억만, 자리가 빈 동안만 뺀다.
func (w *mixed) seatless(m Memory) bool {
	if !w.sighted[m.ID] {
		return false
	}
	var seat string
	if err := w.server.db.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, m.ID).Scan(&seat); err != nil {
		w.t.Fatal(err)
	}
	return seat == ""
}

type mixedMark struct {
	Flag
	lost string
}

func (w *mixed) marks() []mixedMark {
	w.t.Helper()
	rows, err := w.server.db.Query(`SELECT f.id, f.resolved_at, f.resolution, COALESCE((SELECT json_extract(v.snapshot,'$.body') FROM memory_versions v
		WHERE v.memory_id=CASE f.other_id WHEN '' THEN f.memory_id ELSE f.other_id END AND v.version=json_extract(f.note,'$.lost')),'')
		FROM audit_flags f WHERE f.kind=?`, FlagSplit)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []mixedMark
	for rows.Next() {
		var m mixedMark
		if err := rows.Scan(&m.ID, &m.ResolvedAt, &m.Resolution, &m.lost); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// whole은 끝에 한 번 보는 것이다: 글이 모두 어딘가에 있고, 기억마다 마지막 버전이 지금이다.
func (w *mixed) whole() {
	have := w.bodies(w.server, "1=1")
	for _, body := range slices.Sorted(maps.Keys(w.kept)) {
		if !have[body] {
			w.wrong("글 %q이 사라졌다", body)
		}
	}
	ms, err := w.server.List()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, m := range ms {
		vs, err := w.server.History(m.ID)
		if err != nil {
			w.t.Fatal(err)
		}
		if m, err = w.server.Get(m.ID); err != nil {
			w.t.Fatal(err)
		}
		last := vs[len(vs)-1]
		if w.gone[last.Memory.SupersededBy] { // 대체한 기억을 완전히 지우면 버전 없이 그 id를 뺀다
			last.Memory.SupersededBy, last.Memory.StaleReason = "", m.StaleReason
		}
		if got, want := ContentOf(last.Memory), ContentOf(m); last.Version != m.Version || last.Action == actionSplitLost || !sameWritten(got, want) {
			w.wrong("%s의 마지막 버전이 지금과 다르다:\n버전 %d %+v\n지금 %d %+v", m.ID, last.Version, got, m.Version, want)
		}
	}
}

// shorten은 어긋나는 걸음에서 빼도 어긋나는 것을 모두 뺀다.
func shorten(steps []step, fails func([]step) bool) []step {
	for size := len(steps) / 2; size > 0; {
		cut := false
		for at := 0; at+size <= len(steps); {
			if less := slices.Concat(steps[:at], steps[at+size:]); fails(less) {
				steps, cut = less, true
			} else {
				at += size
			}
		}
		if !cut || size > 1 {
			size /= 2
		}
	}
	return steps
}

func TestMixed_컴퓨터_셋이_무엇을_어떤_차례로_보내도_글이_사라지지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	slots := make(chan struct{}, 2) // SQLite 드라이버의 잠금 하나를 나눠 써서, 둘보다 많이 함께 돌면 오히려 느리다
	for seed := range int64(*mixedSeeds) {
		t.Run(fmt.Sprintf("씨앗 %d", seed+1), func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			steps := mixedSteps(seed + 1)
			bad := runMixed(t, steps)
			if bad == "" {
				return
			}
			t.Errorf("씨앗 %d(-run 'TestMixed_/씨앗_%d$'로 다시 돌고, -mixed.shorten이면 줄인다): %s", seed+1, seed+1, bad)
			if *mixedShorten {
				short := shorten(steps, func(less []step) bool { return runMixed(t, less) != "" })
				for _, p := range short {
					t.Logf("%v,", p)
				}
				t.Log(runMixed(t, short))
			}
		})
	}
}
