package memory

import (
	"cmp"
	"database/sql"
	"encoding/json"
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
	mixedSeeds   = flag.Int("mixed.seeds", 20, "seeds TestMixed_ runs")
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
	"말이 든 저장", "말로 다시 저장", "말이 든 고침", "핵심으로 저장", "핵심으로 저장", "글", "글", "글", "글", "앞의 글", "앞의 글", "태그", "태그", "주제 옮기기", "바뀐 것 없음", "치움", "치움", "핵심 올림", "핵심 내림", "확인", "확인",
	"되돌리기", "되돌리기", "되돌리기", "세션 되돌리기", "되살리기", "되살리기", "잇기", "떼기",
}

// sharedKinds는 기억 하나의 몇 안 되는 글을 여럿이 세우고 되돌리는 쓰기다. 온갖 쓰기를 섞으면 셋이 같은 글에서 만나는 일이 드물다.
var sharedKinds = []string{"글", "앞의 글", "앞의 글", "마지막 것 되돌리기", "마지막 것 되돌리기", "마지막 것 되돌리기", "되살리기", "확인", "태그"}

func sharedSteps(seed int64) []step { return fewSteps(seed, "새 제목", sharedKinds) }

// fewSteps는 셋이 같은 것을 받고 끊긴 채 저마다 몇 번 쓴 뒤 섞어 보내기를 두 번 한다.
func fewSteps(seed int64, first string, kinds []string) []step {
	rng := rand.New(rand.NewSource(seed))
	steps := []step{{what: first}, {what: "글", wait: time.Minute}}
	for range 2 {
		for range 9 {
			steps = append(steps, step{what: "보내기", pc: rng.Intn(3), wait: time.Minute})
		}
		for pc := range 3 {
			steps = append(steps, step{what: "받기", pc: pc})
		}
		for range 7 {
			steps = append(steps, step{kinds[rng.Intn(len(kinds))], rng.Intn(3), rng.Intn(1000), rng.Intn(1000), rng.Intn(1000), time.Duration(rng.Intn(90)) * time.Minute})
		}
	}
	return steps
}

// slowKinds는 주제 자리 몇 개와 같은 제목에 몰리는 쓰기다. 자리는 고친 때로 겨루니 시계가 어긋난 컴퓨터에서 다르게 정해지기 쉽다.
var slowKinds = []string{"같은 주제", "같은 주제", "웹 글 저장", "웹 글 저장", "다시 저장", "다시 저장", "바꿔 다시 저장", "바꿔 다시 저장", "말로 다시 저장",
	"주제 옮기기", "주제 옮기기", "글", "태그", "치움", "지목한 대체", "되돌리기", "마지막 것 되돌리기", "세션 되돌리기", "되살리기", "확인"}

// slowSteps는 시계가 늦은 컴퓨터 둘이 낀 걸음이다.
func slowSteps(seed int64) []step {
	rng := rand.New(rand.NewSource(seed))
	behind := []int{10, 180, 1, 60 * 24}
	return append([]step{{what: "시계", pc: 0, a: -behind[rng.Intn(len(behind))]}, {what: "시계", pc: 1}, {what: "시계", pc: 2, a: -behind[rng.Intn(len(behind))]}},
		mixedSteps(seed, slowKinds, 30)...)
}

// undoKinds는 기억 몇 개에 몰리는 쓰기와, 그것을 통째로나 하나씩 되돌리는 것이다.
var undoKinds = []string{"같은 주제", "같은 주제", "지목한 대체", "글", "글", "앞의 글", "말이 든 고침", "말이 든 고침", "다시 저장", "말로 다시 저장", "웹 글 저장", "태그",
	"되살리기", "되살리기", "치움", "세션 되돌리기", "세션 되돌리기", "마지막 것 되돌리기", "마지막 것 되돌리기", "되돌리기"}

func mixedSteps(seed int64, kinds []string, count int) []step {
	rng := rand.New(rand.NewSource(seed))
	var steps []step
	for writes := 0; writes < count; {
		p := step{pc: rng.Intn(3), a: rng.Intn(1000), b: rng.Intn(1000), c: rng.Intn(1000), wait: time.Duration(rng.Intn(90)) * time.Minute}
		switch n := rng.Intn(100); {
		case n < 52:
			p.what = kinds[rng.Intn(len(kinds))]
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
	sent   int // 서버에 닿은 쓰기
	bad    []string

	kept    map[string]bool   // 어딘가에 있어야 하는 본문
	gone    map[string]bool   // 완전히 지운 기억
	texts   map[string]string // 서버의 지금 현재값. 기억 → 본문
	closed  map[string]bool   // 이미 닫힌 표시
	opened  map[string]bool   // 앞 걸음 뒤에 열려 있던 표시
	checked map[string]int    // 기억 → 마지막 확인이 오기 전의 원장 줄 수. 그 자리부터가 확인의 줄과 그 뒤의 줄이다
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
	what  string
	late  Late
	made  time.Time
	fresh string          // 이 쓰기가 처음 말한 본문
	knew  map[string]bool // 쓴 때 이 컴퓨터에 있던 본문
	run   func(*Store) error
	sent  int // 몇째로 서버에 닿았는지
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
		kept: map[string]bool{}, gone: map[string]bool{}, texts: map[string]string{}, closed: map[string]bool{}, checked: map[string]int{}}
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
	case "시계": // 서버보다 a분 앞선다
		pc.skew = time.Duration(p.a) * time.Minute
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
func (w *mixed) call(pc *mixedPC, p step) (run func(*Store) error, fresh string, named []string) {
	who := Who{Actor: ActorAI, Session: pc.name, Connection: DeviceConnection(pc.name)}
	topic := func(n int) string { return fmt.Sprintf("주제 %d", n%4) }
	save := func(title, topic, body string) SaveInput {
		return SaveInput{Kind: KindFact, Title: title, Body: body, Topic: topic, Scope: ScopeGlobal, Session: pc.name,
			Source: Source{Kind: SourceSession, Ref: pc.name}, Who: who}
	}
	said := func(body string) Source {
		return Source{Kind: SourceQuote, Excerpt: "사용자가 " + string([]rune(body)[:min(12, len([]rune(body)))]) + "라고 했다"}
	}
	saves := func(in SaveInput) func(*Store) error {
		return func(s *Store) error { _, _, err := s.SaveWith(in); return err }
	}
	m, ok := pick(w.t, pc.ahead, p.a, StateCurrent)
	any, some := pick(w.t, pc.ahead, p.b)
	edit := func(in UpdateInput) (func(*Store) error, string, []string) {
		if !ok {
			return nil, "", nil
		}
		in.ID, in.Who = m.ID, who
		return func(s *Store) error { _, _, err := s.UpdateWith(in); return err }, fresh, []string{m.ID}
	}
	switch p.what {
	case "새 제목", "같은 제목", "같은 주제", "지목한 대체", "연결이 있는 저장", "웹 글 저장", "말이 든 저장", "핵심으로 저장":
		fresh = w.text()
		in := save(fmt.Sprintf("제목 %d", w.n), "", fresh)
		switch p.what {
		case "같은 제목":
			in.Title = fmt.Sprintf("같은 제목 %d", p.a%3)
		case "같은 주제":
			in.Topic = topic(p.a)
		case "핵심으로 저장":
			in.Topic, in.Pin = topic(p.a), true
		case "웹 글 저장":
			in.Topic, in.Source = topic(p.a), Source{Kind: SourceFile, Ref: "https://example.com", Trust: TrustUntrusted}
		case "말이 든 저장":
			in.Title, in.Source = fmt.Sprintf("같은 제목 %d", p.a%3), said(fresh)
		case "지목한 대체":
			if !ok {
				return nil, "", nil
			}
			in.Supersedes, named = []string{m.ID}, []string{m.ID}
		case "연결이 있는 저장":
			if !some {
				return nil, "", nil
			}
			in.Links, named = []LinkTo{{ID: any.ID}}, []string{any.ID}
		}
		return saves(in), fresh, named
	case "다시 저장", "말로 다시 저장", "바꿔 다시 저장":
		if !ok {
			return nil, "", nil
		}
		in := save(m.Title, m.Topic, m.Body)
		if p.what == "바꿔 다시 저장" {
			fresh = w.text()
			in.Body = fresh
		}
		if p.what == "말로 다시 저장" {
			in.Source = said(m.Body)
		}
		return saves(in), fresh, []string{m.ID}
	case "말이 든 고침":
		fresh = w.text()
		return edit(UpdateInput{Body: &fresh, Sources: []Source{said(fresh)}})
	case "글":
		fresh = w.text()
		return edit(UpdateInput{Body: &fresh})
	case "앞의 글": // 이 컴퓨터가 아는 그 기억의 글 하나로 도로 고친다. 두 컴퓨터가 같은 글을 세우는 길이다
		if !ok {
			return nil, "", nil
		}
		past, err := pc.ahead.History(m.ID)
		if err != nil {
			w.t.Fatal(err)
		}
		return edit(UpdateInput{Body: &past[p.b%len(past)].Memory.Body})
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
			return nil, "", nil
		}
		return func(s *Store) error { _, _, err := s.SetPin(m.ID, p.what == "핵심 올림", who); return err }, "", []string{m.ID}
	case "확인":
		if !ok {
			return nil, "", nil
		}
		return func(s *Store) error { _, _, err := s.ReviewedWith(m.ID, []int{0, 7, 30}[p.b%3], who); return err }, "", []string{m.ID}
	case "되돌리기":
		lines, err := pc.ahead.Ledger(LedgerFilter{Limit: 8})
		if err != nil {
			w.t.Fatal(err)
		}
		if len(lines) == 0 {
			return nil, "", nil
		}
		id := lines[p.a%len(lines)].ID
		return func(s *Store) error { _, err := s.Revert(id, who); return err }, "", nil
	case "마지막 것 되돌리기":
		lines, err := pc.ahead.Ledger(LedgerFilter{Limit: 2})
		if err != nil {
			w.t.Fatal(err)
		}
		if len(lines) == 0 {
			return nil, "", nil
		}
		id := lines[p.a%5/4%len(lines)].ID // 다섯에 넷은 이 컴퓨터가 아는 마지막 변경이다: 되돌리기의 되돌리기가 이어진다
		return func(s *Store) error { _, err := s.Revert(id, who); return err }, "", nil
	case "세션 되돌리기":
		return func(s *Store) error { _, err := s.RevertSession(w.pcs[p.a%3].name, who); return err }, "", nil
	case "되살리기":
		if !some {
			return nil, "", nil
		}
		version := 1 + p.a%any.Version
		return func(s *Store) error { _, err := s.RestoreVersion(any.ID, version, who); return err }, "", []string{any.ID}
	case "잇기", "떼기":
		if !ok || !some || m.ID == any.ID {
			return nil, "", nil
		}
		link, unlink := []LinkTo{{ID: any.ID}}, []UnlinkOf(nil)
		if p.what == "떼기" {
			links, err := pc.ahead.Links()
			if err != nil {
				w.t.Fatal(err)
			}
			if len(links) == 0 {
				return nil, "", nil
			}
			l := links[p.a%len(links)]
			m.ID, link, unlink = l.A, nil, []UnlinkOf{{ID: l.B}}
			any.ID = l.B
		}
		return func(s *Store) error { _, err := s.Relink(m.ID, link, unlink, who); return err }, "", []string{m.ID, any.ID}
	}
	w.t.Fatalf("모르는 걸음 %q", p.what)
	return nil, "", nil
}

// write는 컴퓨터가 앞선 사본에 쓰고 보낼 목록에 넣는 것이다. 거기서 거절된 쓰기는 없던 것이다.
func (w *mixed) write(pc *mixedPC, p step) {
	run, fresh, named := w.call(pc, p)
	if run == nil {
		return
	}
	w.n++
	op := &mixedWrite{what: p.what, fresh: fresh, run: run, made: w.c.t.Add(pc.skew),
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
	return &Late{Op: op.late.Op, Memory: op.late.Memory, Seen: op.late.Seen, Mine: op.late.Mine, Splits: op.late.Splits, Undone: op.late.Undone,
		Named: op.late.Named, Made: op.made.UnixMilli()}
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
	undoes := strings.HasSuffix(op.what, "되돌리기")
	var before mixedStand
	if undoes {
		before = w.stand()
	}
	known := w.lineCount()
	l, err := op.runOn(w.server, w.c.t, w.c.t.Add(pc.skew))
	if err != nil {
		// 거절해도 되는 까닭은 둘이다: 되돌린 변경이 하나도 서버의 원장에 없거나, 핵심에만 올리는 기억이 그새 핵심에 오를 수 없게 됐다.
		// 나머지는 쓴 사람이 성공으로 들은 쓰기를 버리는 것이다.
		here := func(line string) bool { _, err := w.server.LedgerEntry(line); return err == nil }
		if (len(op.late.Undone) == 0 || slices.ContainsFunc(op.late.Undone, here)) && !(op.what == "핵심 올림" && w.unpinnable(op.late.Named[0])) {
			w.wrong("%s(%s)가 거절됐다: %q %v", op.what, op.late.Op, l.Outcome, err)
		}
		w.after(nil, nil)
		return
	}
	w.sent++
	op.sent = w.sent
	pc.sent = append(pc.sent, op)
	if op.fresh != "" && !w.about(op, l) {
		w.kept[op.fresh] = true
	}
	if undoes {
		w.undone(op, before, w.stand())
	}
	if op.what == "확인" && l.Outcome != LateDropped {
		w.checked[l.Named[0]] = known
	}
	w.after(op, l)
}

// unpinnable은 기억 id나 그것을 대신하는 기억이 현재값이 아니거나 웹 글뿐인지다.
func (w *mixed) unpinnable(id string) bool {
	m, err := getTx(w.server.db, id)
	for err == nil && m.State == StateSuperseded && m.SupersededBy != "" {
		m, err = getTx(w.server.db, m.SupersededBy)
	}
	return err == nil && (m.State != StateCurrent || m.Trust == TrustUntrusted)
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

// movedOn은 컴퓨터가 쓴 본문 body가 이제 어느 컴퓨터에도 서 있지 않은지다. 쓴 쪽이 그 글을 지나갔는데 다른 쓰기의 되돌리기가 서버에서만 도로 세운
// 것이면, 밀려도 알릴 글이 아니다(씨앗 12: 서 있지 않은 글은 약속에 들지 않는다).
func (w *mixed) movedOn(body string) bool {
	wrote := false
	for _, pc := range w.pcs {
		wrote = wrote || slices.ContainsFunc(pc.sent, func(op *mixedWrite) bool { return op.fresh == body })
		ms, err := pc.replica.List(StateCurrent)
		if err != nil {
			w.t.Fatal(err)
		}
		if slices.ContainsFunc(ms, func(m Memory) bool { return m.Body == body }) {
			return false
		}
	}
	return wrote
}

// followed는 기억 id의 본문 body를 보고 이어 고치거나 물린 쓰기가 살아 있고, 그 쓰기가 남긴 글이 보이는지다. 그러면 갈라진 글은 뒤의 것이다.
func (w *mixed) followed(id, body string, shown func(id, body string) bool, seen map[string]bool) bool {
	if seen[body] {
		return false
	}
	seen[body] = true
	sent := map[string]bool{}
	for _, pc := range w.pcs {
		for _, op := range pc.sent {
			sent[op.late.Op] = true
			was, mine := op.late.Seen[id], op.late.Mine[id]
			if was.Body != body || was.State != StateCurrent || mine.Body == body && mine.State == StateCurrent || strings.HasSuffix(op.what, "되돌리기") {
				continue
			}
			if n, err := revertsOfLine(w.server, op.late.Op); err != nil {
				w.t.Fatal(err)
			} else if n%2 == 1 {
				continue
			}
			next := id
			if mine.Body == body {
				if next = mine.SupersededBy; mine.State == StateRemoved {
					return w.movedOn(body)
				}
				mine = op.late.Mine[next]
			}
			if mine.Body != "" && (shown(next, mine.Body) || w.followed(next, mine.Body, shown, seen)) {
				return true
			}
		}
	}
	for _, l := range w.stand().lines { // 서버에서 앱이 고친 것은 서 있던 글을 보고 고친 것이다
		i := slices.IndexFunc(l.before.Memories, func(m Memory) bool { return m.ID == id && m.Body == body && m.State == StateCurrent })
		if i < 0 || sent[l.op] || l.revertOf != "" || l.revertedBy != "" {
			continue
		}
		if m, _ := w.version(id, l.before.After[id]); m.Body != body && m.Body != "" && (shown(id, m.Body) || w.followed(id, m.Body, shown, seen)) {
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
		seat, has := seatOf(m, m.Trust), ""
		if err := w.server.db.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, m.ID).Scan(&has); err != nil {
			w.t.Fatal(err)
		}
		if has != seat { // 웹 글뿐이던 기억에 믿을 수 있는 출처가 붙거나, 그것을 떼어 낸 뒤에도 같다
			w.wrong("%s의 자리 칸이 %q이다: %q이어야 한다", m.ID, has, seat)
		}
		if seat != "" {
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
	shown := func(id, body string) bool {
		return held[body] || slices.Contains(l.Notes, LateNote{Kind: noteKeptRemoved, Memory: id}) || slices.ContainsFunc(marks, func(m mixedMark) bool {
			settled := m.Resolution == splitEdited || m.Resolution == splitReviewed || m.Resolution == splitReverted && w.said(w.undoneBy(op.late.Undone), m.holder, body)
			return m.lost == body && (m.ResolvedAt == 0 || settled)
		})
	}
	if op != nil {
		for id, body := range w.texts {
			if now[id] != body && !op.knew[body] && !w.gone[id] && !shown(id, body) && !w.movedOn(body) && !w.followed(id, body, shown, map[string]bool{}) {
				w.wrong("%s(%s)가 받은 적 없는 글 %q(%s)를 말없이 덮었다", op.what, op.late.Op, body, id)
			}
		}
		for id, c := range op.late.Mine {
			if op.fresh != "" && c.Body == op.fresh && !shown(id, op.fresh) && !w.about(op, l) && !slices.ContainsFunc(l.Notes, func(n LateNote) bool { return n.Kind == noteKeptRemoved }) {
				w.wrong("%s(%s)의 글 %q(%s)가 말없이 밀렸다: %v", op.what, op.late.Op, op.fresh, id, l.Notes)
			}
		}
	}
	if op != nil && strings.HasSuffix(op.what, "되돌리기") {
		w.reopened(op, marks, held)
	}
	opened := w.opened
	w.opened = map[string]bool{}
	for _, m := range marks {
		if m.ResolvedAt == 0 {
			w.opened[m.ID] = true
			delete(w.closed, m.ID) // 되돌리기가 도로 연 것은 다음에 닫힐 때 다시 본다
		}
		if m.ResolvedAt == 0 || w.closed[m.ID] {
			continue
		}
		w.closed[m.ID] = true
		// 닫힌 채 생긴 표시는 이 쓰기가 닫은 것이 아니다: 그 글을 말한 줄이 그 앞에 이미 되돌려졌다.
		// 고침과 확인이 닫는 것은 그 표시를 본 쓰기뿐이다. 나머지 까닭은 밀린 글이 다시 섰거나, 이어 고쳤거나, 되돌렸거나, 기억이 치워진 것이다.
		if op != nil && opened[m.ID] && m.Resolution == splitReverted && !strings.HasSuffix(op.what, "되돌리기") {
			w.wrong("%s(%s)가 표시 %s를 되돌린 것으로 닫았다", op.what, op.late.Op, m.ID)
		}
		// 되돌리기가 닫는 것은 되돌린 줄이 쓴 글의 표시와, 다시 현재값이 된 글의 표시다. 되돌린 줄이 되돌리기면 쓴 쪽이 세운 글의 것이다.
		if op != nil && opened[m.ID] && m.Resolution == splitReverted && now[m.holder] != m.lost && now[m.MemoryID] != m.lost && !w.said(w.undoneBy(op.late.Undone), m.holder, m.lost) &&
			!w.stoodUp(op.late.Undone, m.holder, m.lost) && !w.followed(m.holder, m.lost, shown, map[string]bool{}) {
			w.wrong("%s(%s)가 다시 서지 못한 남의 글 %q(%s)의 표시 %s를 닫았다", op.what, op.late.Op, m.lost, m.holder, m.ID)
		}
		if op != nil && (m.Resolution == splitEdited || m.Resolution == splitReviewed) && !slices.ContainsFunc(marks, func(o mixedMark) bool { // 같은 글의 표시는 하나만 열려 있다
			return slices.Contains(op.late.Splits, o.ID) && o.lost == m.lost
		}) {
			w.wrong("%s(%s)가 보지 못한 표시 %s를 닫았다", op.what, op.late.Op, m.ID)
		}
	}
	w.texts = now
}

// reopened는 밀린 글을 이어 고친 줄을 되돌린 op 뒤에, 이어 쓴 그 글이 다시 보이는지 본다. 그 줄의 글이 그새 정리됐거나, 이어 쓴 글도
// 되돌려졌거나, 그 기억이 현재값이 아니면 묻지 않는다.
func (w *mixed) reopened(op *mixedWrite, marks []mixedMark, held map[string]bool) {
	var undone []string // 지금 되돌려진 채인 줄
	for _, line := range w.stand().lines {
		if n, err := revertsOfLine(w.server, line.id); err != nil {
			w.t.Fatal(err)
		} else if n%2 == 1 {
			undone = append(undone, line.id)
		}
	}
	for _, line := range op.late.Undone {
		if !slices.Contains(undone, line) {
			continue
		}
		settled := slices.ContainsFunc(marks, func(m mixedMark) bool {
			return m.ResolvedAt > 0 && m.Resolution != splitReverted && w.said([]string{line}, m.holder, m.lost)
		})
		for _, m := range marks {
			continued := slices.ContainsFunc(m.ends, func(e splitEnd) bool { return e.By == line && e.How == splitContinued && e.Via == "" })
			other := slices.ContainsFunc(m.ends, func(e splitEnd) bool { // 되돌려지지 않은 다른 줄도 그 글을 알고 지나갔다
				return e.By != line && e.How != splitBack && !slices.Contains(undone, e.By)
			})
			if settled || !continued || other || m.ResolvedAt == 0 || m.Resolution != splitContinued || held[m.lost] || w.said(undone, m.holder, m.lost) {
				continue
			}
			if slices.ContainsFunc(marks, func(o mixedMark) bool {
				return o.ResolvedAt == 0 && o.MemoryID == m.MemoryID && o.holder == m.holder && o.lost == m.lost
			}) {
				continue // 같은 글을 알리는 표시가 열려 있다: 글마다 표시는 하나다
			}
			if now, err := w.server.Get(m.MemoryID); err == nil && now.State == StateCurrent {
				w.wrong("%s(%s)가 되돌린 줄 %s가 이어 쓴 글 %q(%s)가 표시 없이 밀렸다", op.what, op.late.Op, line, m.lost, m.holder)
			}
		}
	}
}

func revertsOfLine(s *Store, id string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	return revertsOfTx(tx, id, "")
}

// stoodUp은 lines를 되돌려 없던 일이 된 되돌리기 가운데, 쓴 컴퓨터에서 기억 id에 본문 body를 세운 것이 있는지다. 되돌리기의 되돌리기를
// 되돌리면 맨 앞의 되돌리기도 없던 일이 된다.
func (w *mixed) stoodUp(lines []string, id, body string) bool {
	for _, line := range lines {
		for undone := true; line != ""; undone = !undone {
			e, err := w.server.LedgerEntry(line)
			if err != nil {
				break
			}
			by, _ := e.Notes["op"].(string)
			for _, pc := range w.pcs {
				for _, op := range pc.sent {
					if mine, ok := op.late.Mine[id]; undone && e.undoes() && ok && mine.Body == body && op.late.Op == cmp.Or(by, e.ID) {
						return !w.alsoSet(op, id, body)
					}
				}
			}
			line = e.RevertOf
		}
	}
	return false
}

// alsoSet은 되돌리기 undo가 기억 id에 세운 본문 body를, 그 뒤에 온 다른 컴퓨터의 쓰기도 세웠는지다. 그러면 그 글은 그쪽의 것이기도 하다.
func (w *mixed) alsoSet(undo *mixedWrite, id, body string) bool {
	for _, pc := range w.pcs {
		if slices.Contains(pc.sent, undo) {
			continue
		}
		for _, op := range pc.sent {
			mine, ok := op.late.Mine[id]
			if seen, had := op.late.Seen[id]; op.sent > undo.sent && ok && mine.Body == body && !(had && seen.Body == body) && !redoes(pc.sent, op) {
				return true
			}
		}
	}
	return false
}

// redoes는 쓰기 op가 같은 컴퓨터의 쓰기 sent 가운데 되돌리기를 되돌렸는지다. 둘을 합치면 그 컴퓨터가 바꾼 것은 없다(씨앗 365).
func redoes(sent []*mixedWrite, op *mixedWrite) bool {
	return strings.HasSuffix(op.what, "되돌리기") && slices.ContainsFunc(sent, func(o *mixedWrite) bool {
		return strings.HasSuffix(o.what, "되돌리기") && slices.Contains(op.late.Undone, o.late.Op)
	})
}

// undoneBy는 lines를 되돌려 없던 일이 된 줄이다. 되돌리기의 되돌리기를 되돌리면 맨 앞의 쓰기가 다시 없던 일이 된다.
func (w *mixed) undoneBy(lines []string) (out []string) {
	for _, line := range lines {
		for undone := true; line != ""; undone = !undone {
			if undone {
				out = append(out, line)
			}
			e, err := w.server.LedgerEntry(line)
			if err != nil {
				break
			}
			line = e.RevertOf
		}
	}
	return out
}

// said는 원장의 lines 가운데 기억 id에 본문 body를 쓴 줄이 있는지다. 되돌리기는 다른 줄의 글을 돌려놓을 뿐이다.
func (w *mixed) said(lines []string, id, body string) bool {
	for _, line := range lines {
		e, err := w.server.LedgerEntry(line)
		if err != nil || e.undoes() {
			continue
		}
		if w.restated(line, id, body) {
			return true
		}
		if m, action := w.version(id, 1); slices.Contains(e.Before.Created, id) && action != "" && m.Body == body {
			return true
		}
		for _, was := range e.Before.Memories {
			for v := was.Version + 1; was.ID == id && v <= e.Before.After[id]; v++ {
				if m, action := w.version(id, v); action != "" && m.Body == body {
					return true
				}
			}
		}
	}
	return false
}

// restated는 줄 line을 남긴 쓰기가 글 body를 말했거나, 서 있는 그 글을 다시 저장하고 되살리고 확인해 제 말로도 한 것인지다. 쓴 쪽이 적은
// 것으로 본다: 그런 줄은 새 버전을 남기지 않을 수 있고, 완전히 지운 기억이 든 줄은 앞의 값이 비워진다.
func (w *mixed) restated(line, id, body string) bool {
	for _, pc := range w.pcs {
		for _, op := range pc.sent {
			if op.late.Op == line {
				again := strings.Contains(op.what, "다시 저장") || op.what == "되살리기" || op.what == "앞의 글" || op.what == "확인"
				return (again || op.fresh == body) && op.late.Mine[id].Body == body
			}
		}
	}
	return false
}

// mixedLine은 원장의 한 줄이고, mixedStand는 되돌리기의 앞이나 뒤에 서버에 서 있는 것이다. 구현이 고르는 함수를 부르지 않고 표에서
// 바로 읽는다.
type mixedLine struct {
	id, revertOf, revertedBy string
	op, session              string // 이 줄을 남긴 쓰기와 그 세션
	made                     int64
	before                   LedgerBefore
}

type mixedStand struct {
	lines   []mixedLine       // 오래된 것부터
	sources map[string]string // 출처 → 기억
	links   map[string]bool   // 이어진 두 기억
	reviews map[string]int64  // 현재값 → 마지막으로 확인한 때
}

func (w *mixed) lineCount() (n int) {
	if err := w.server.db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *mixed) stand() mixedStand {
	w.t.Helper()
	out := mixedStand{sources: map[string]string{}, links: map[string]bool{}, reviews: map[string]int64{}}
	each := func(query string, dest []any, add func()) {
		rows, err := w.server.db.Query(query)
		if err != nil {
			w.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				w.t.Fatal(err)
			}
			add()
		}
		if err := rows.Err(); err != nil {
			w.t.Fatal(err)
		}
	}
	var line mixedLine
	var before, a, b string
	var at int64
	each(`SELECT id, revert_of, reverted_by, CASE WHEN json_valid(notes) THEN COALESCE(json_extract(notes,'$.op'),id) ELSE id END, session,
		CASE WHEN json_valid(notes) THEN COALESCE(json_extract(notes,'$.made'),at) ELSE at END, before FROM ledger ORDER BY rowid`,
		[]any{&line.id, &line.revertOf, &line.revertedBy, &line.op, &line.session, &line.made, &before}, func() {
			line.before = LedgerBefore{}
			if err := json.Unmarshal([]byte(before), &line.before); err != nil {
				w.t.Fatal(err)
			}
			out.lines = append(out.lines, line)
		})
	each(`SELECT id, memory_id FROM sources`, []any{&a, &b}, func() { out.sources[a] = b })
	each(`SELECT a, b FROM memory_links WHERE removed_at=0`, []any{&a, &b}, func() { out.links[a+" "+b] = true })
	each(`SELECT id, review_at - CASE WHEN review_days > 0 THEN review_days ELSE 90 END * 86400000 FROM memories WHERE state='current' AND review_at > 0`,
		[]any{&a, &at}, func() { out.reviews[a] = at })
	return out
}

// undone은 되돌리기 op가 서버에서 한 일을 원장과 견준다: 되돌렸다고 적은 줄이 한 것만, 그리고 그것은 모두 없어졌는가.
func (w *mixed) undone(op *mixedWrite, before, after mixedStand) {
	mine, made := map[string]bool{}, int64(0) // 되돌렸다고 적은 줄과 되돌린 때
	for _, l := range after.lines {
		if l.op == op.late.Op && l.revertOf != "" {
			mine[l.revertOf], made = true, l.made
		}
	}
	for line := range mine {
		if !slices.Contains(op.late.Undone, line) {
			w.wrong("%s(%s)가 쓴 쪽이 되돌리지 않은 줄 %s를 되돌렸다", op.what, op.late.Op, line)
		}
	}
	sources, links, last := map[string]bool{}, map[string]bool{}, map[string]int{}
	type change struct{ first, last Memory } // 되돌린 줄들의 맨 앞의 값과 맨 뒤의 값
	changes := map[string]*change{}
	wrote, others := map[string]bool{}, map[string]bool{}  // 되돌린 줄이, 그리고 나머지 줄이 기억에 쓴 본문
	fields := map[string]bool{}                            // 나머지 줄이 기억에 준 칸의 값
	text, undoes := map[string]string{}, map[string]bool{} // 원장을 따라간 기억의 본문과, 되돌린 줄이 바꾼 기억
	// claim은 되돌린 줄 뒤에 나머지 줄이 붙인 출처와 그때의 글이다. others는 다른 세션이 새로 말한 것인지다: 같은 세션의 다시 저장과, 뗀
	// 출처를 도로 붙인 되돌리기는 아니다.
	type claim struct {
		source, id, body string
		others           bool
		made             int64
	}
	// revived는 되돌린 줄이 글은 그대로 두고 다시 세우기만 한 기억의 글이 그 앞에 물러난 때다. 그 전에 한 말은 늦게 왔어도 물러난 것에 진 말이다.
	revived := map[string]int64{}
	by := map[string]string{} // 기억 → 그것을 바꾼 마지막 되돌린 줄의 세션
	var claims []claim
	replaced := map[string][]string{} // 되돌린 줄이 만든 기억 → 그 줄이 그것으로 대체한 현재값
	for i, l := range before.lines {
		if mine[l.id] {
			for _, id := range slices.Concat(l.before.Created, slices.Collect(maps.Keys(l.before.After))) {
				by[id] = l.session
			}
			for _, was := range l.before.Memories {
				if m, _ := w.version(was.ID, l.before.After[was.ID]); was.State == StateCurrent && m.State == StateSuperseded && slices.Contains(l.before.Created, m.SupersededBy) {
					replaced[m.SupersededBy] = append(replaced[m.SupersededBy], was.ID)
				}
			}
			for _, id := range l.before.SourceIDs {
				sources[id] = true
			}
			for _, id := range l.before.Links {
				var a, b string
				if err := w.server.db.QueryRow(`SELECT a, b FROM memory_links WHERE id=?`, id).Scan(&a, &b); err != nil && !errors.Is(err, sql.ErrNoRows) {
					w.t.Fatal(err)
				}
				links[a+" "+b] = true
			}
		}
		for _, was := range l.before.Memories {
			for v := was.Version + 1; v <= l.before.After[was.ID]; v++ {
				m, action := w.version(was.ID, v)
				if action == "" {
					continue
				}
				// 밀린 채로 남은 글과 되살린 글은 앞의 글과 같아도 그 줄이 말한 것이다. 진 되살리기의 마지막 버전은 그것을 이긴 남의 글이다
				_, before := w.version(was.ID, v-1)
				restored := action == actionRestore && !(v-1 > was.Version && before == actionSplitLost)
				if m.Body != was.Body || m.Title != was.Title || action == actionSplitLost || restored {
					if key := was.ID + " " + m.Body; mine[l.id] {
						if wrote[key] = true; restored && m.Body == was.Body && was.State != StateCurrent {
							revived[key] = was.UpdatedAt
						} else {
							delete(revived, key)
						}
					} else {
						others[key] = true
					}
				}
				if v < l.before.After[was.ID] {
					continue
				}
				last[was.ID], text[was.ID] = i, m.Body
				if mine[l.id] {
					undoes[was.ID] = true
				}
				if !mine[l.id] {
					given := mixedFields(was, m)
					if action == actionRestore { // 되살리기는 그 버전을 통째로 고른 것이다. 빈 칸도 고른 값이다
						given = mixedFields(Memory{Title: "\x00", Tags: []string{"\x00"}, Topic: "\x00"}, m)
					}
					if action == actionRestated && l.made > made { // 되돌리기보다 나중에 같은 글로 고친 것도 그 글을 고른 것이다
						given = append(given, " 글 "+m.Title+m.Body)
					}
					for _, f := range given {
						fields[was.ID+f] = true
					}
				} else if c := changes[was.ID]; c != nil {
					c.last = m
				} else {
					changes[was.ID] = &change{was, m}
				}
			}
		}
		for _, id := range l.before.Created {
			m, action := w.version(id, 1)
			if key := id + " " + m.Body; action != "" && mine[l.id] {
				wrote[key], last[id] = true, i
			} else if action != "" {
				others[key] = true
			}
			text[id], undoes[id] = m.Body, mine[l.id]
		}
		for _, src := range l.before.SourceIDs {
			id := before.sources[src]
			// 앱이 등급을 낮춘 사본은 앞의 글을 말한 것이다
			copied := slices.ContainsFunc(l.before.SourcesGone, func(g GoneSource) bool { return g.Lowered == src })
			if undoes[id] && !mine[l.id] && !copied {
				claims = append(claims, claim{src, id, text[id], l.session != by[id] && l.revertOf == "", l.made})
			}
		}
	}
	// 앱이 등급을 낮춘 사본은 그 출처의 다른 모습이다: 한쪽을 붙인 줄을 되돌리면 서 있는 쪽이 떨어진다.
	for more := true; more; {
		more = false
		for _, l := range after.lines {
			for _, g := range l.before.SourcesGone {
				if g.Lowered != "" && sources[g.ID] != sources[g.Lowered] {
					sources[g.ID], sources[g.Lowered], more = true, true, true
				}
			}
		}
	}
	lowered := func(id string) bool { // 다시 선 앱의 글 밑에서 등급을 낮춘 사본으로 바뀌었다
		return slices.ContainsFunc(after.lines, func(l mixedLine) bool {
			return slices.ContainsFunc(l.before.SourcesGone, func(g GoneSource) bool {
				return g.ID == id && g.Lowered != "" && after.sources[g.Lowered] == g.MemoryID
			})
		})
	}
	for id, m := range before.sources {
		if _, ok := after.sources[id]; !ok && !sources[id] && !lowered(id) {
			w.wrong("%s(%s)가 다른 줄이 붙인 출처 %s(%s)를 뗐다", op.what, op.late.Op, id, m)
		}
	}
	for pair := range before.links {
		if !after.links[pair] && !links[pair] {
			w.wrong("%s(%s)가 다른 줄이 이은 연결 %s을 끊었다", op.what, op.late.Op, pair)
		}
	}
	for id, n := range w.checked {
		at, was := before.reviews[id]
		now, is := after.reviews[id]
		if i, touched := last[id]; was && is && (!touched || i < n) && now < at {
			w.wrong("%s(%s)가 뒤에 한 확인(%s)을 지웠다: %d, 앞 %d", op.what, op.late.Op, id, now, at)
		}
	}
	// 만든 기억을 거두고 옛 기억을 세우거나, 만든 기억이 남고 옛 기억은 서지 않는다. 사슬이면 끝까지 그렇다.
	current := func(id string) bool {
		m, err := getTx(w.server.db, id)
		return err == nil && m.State == StateCurrent
	}
	for made := range replaced {
		reach := slices.Clone(replaced[made])
		for i := 0; i < len(reach); i++ {
			for _, id := range replaced[reach[i]] {
				if !slices.Contains(reach, id) {
					reach = append(reach, id)
				}
			}
			_, stood := w.texts[made]
			_, beside := w.texts[reach[i]]
			if reach[i] != made && current(made) && current(reach[i]) && !(stood && beside) { // 앞에서 이미 함께 섰으면 남이 그렇게 한 것이다
				w.wrong("%s(%s) 뒤에 되돌린 줄이 만든 %s와 그것이 대체했던 %s가 함께 현재값이다", op.what, op.late.Op, made, reach[i])
			}
		}
	}
	for _, m := range w.marks() {
		// 다른 세션이 같은 글을 다시 저장했으면 그 글은 그 세션의 것이기도 하다: 밀렸으면 표시로 보여야 한다.
		// 되살리기가 다시 고른 글도 그렇다: 처음 쓴 줄만 되돌렸으면 되살린 말이 남는다(씨앗 57)
		resaid := slices.ContainsFunc(claims, func(c claim) bool { return c.others && c.id == m.holder && c.body == m.lost }) ||
			slices.ContainsFunc(before.lines, func(l mixedLine) bool { return !mine[l.id] && w.restated(l.id, m.holder, m.lost) })
		if key := m.holder + " " + m.lost; m.ResolvedAt == 0 && wrote[key] && !others[key] && !resaid {
			w.wrong("%s(%s)가 되돌린 글 %q(%s)를 표시 %s가 가리킨다", op.what, op.late.Op, m.lost, m.holder, m.ID)
		}
	}
	for _, c := range claims {
		// 되돌린 줄이 쓴 글에 붙은 것만 본다. 남이 다른 글로 고쳤으면 나중 것이 남고, 컴퓨터의 고침처럼 있던 근거도 남는다.
		if !c.others || !wrote[c.id+" "+c.body] || w.texts[c.id] != c.body || before.sources[c.source] != c.id ||
			c.made <= revived[c.id+" "+c.body] {
			continue
		}
		if now, err := getTx(w.server.db, c.id); err == nil && (now.State != StateCurrent || now.Body != c.body) {
			w.wrong("%s(%s)가 남의 근거 %s가 말한 글 %q(%s)를 거두었다: %s %q", op.what, op.late.Op, c.source, c.body, c.id, now.State, now.Body)
		}
	}
	for id, c := range changes {
		now, err := getTx(w.server.db, id)
		if err != nil || now.State != StateCurrent {
			continue // 지웠거나 치워진 채로 둔 것은 되돌린 글이 이력에만 있다
		}
		still := mixedFields(c.first, c.last)
		for _, f := range mixedFields(c.first, now) {
			// 남이 근거를 붙인 글은 되돌리지 않고 남는다
			said := f == " 글 "+now.Title+now.Body && slices.ContainsFunc(claims, func(c claim) bool { return c.id == id && c.body == now.Body })
			if slices.Contains(still, f) && !fields[id+f] && !said {
				w.wrong("%s(%s)가 되돌렸다고 적은 것이 남았다: %s%s", op.what, op.late.Op, id, f)
			}
		}
	}
}

// mixedFields는 b가 a와 다른 칸과 그 값이다.
func mixedFields(a, b Memory) (out []string) {
	for _, f := range [][3]string{{"글", a.Title + a.Body, b.Title + b.Body}, {"태그", fmt.Sprint(a.Tags), fmt.Sprint(b.Tags)}, {"주제", a.Topic, b.Topic}} {
		if f[1] != f[2] {
			out = append(out, " "+f[0]+" "+f[2])
		}
	}
	return out
}

// version은 기억의 한 버전과 그것을 남긴 까닭이다. 없으면 까닭이 비었다.
func (w *mixed) version(id string, n int) (m Memory, action string) {
	var raw string
	err := w.server.db.QueryRow(`SELECT snapshot, action FROM memory_versions WHERE memory_id=? AND version=?`, id, n).Scan(&raw, &action)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &m)
	} else if errors.Is(err, sql.ErrNoRows) {
		return m, ""
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return m, action
}

type mixedMark struct {
	Flag
	lost, holder string // 밀린 글과 그 글이 이력에 있는 기억
	ends         []splitEnd
}

func (w *mixed) marks() []mixedMark {
	w.t.Helper()
	rows, err := w.server.db.Query(`SELECT f.id, f.memory_id, f.resolved_at, f.resolution, CASE f.other_id WHEN '' THEN f.memory_id ELSE f.other_id END, COALESCE((SELECT json_extract(v.snapshot,'$.body') FROM memory_versions v
		WHERE v.memory_id=CASE f.other_id WHEN '' THEN f.memory_id ELSE f.other_id END AND v.version=json_extract(f.note,'$.lost')),''), f.note
		FROM audit_flags f WHERE f.kind=?`, FlagSplit)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []mixedMark
	for rows.Next() {
		var m mixedMark
		if err := rows.Scan(&m.ID, &m.MemoryID, &m.ResolvedAt, &m.Resolution, &m.holder, &m.lost, &m.Note); err != nil {
			w.t.Fatal(err)
		}
		var note splitNote
		if err := json.Unmarshal([]byte(m.Note), &note); err != nil {
			w.t.Fatal(err)
		}
		m.ends = note.Ends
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
	mixedRuns(t, *mixedSeeds, func(seed int64) []step { return mixedSteps(seed, mixedKinds, mixedWrites) })
}

func TestMixed_컴퓨터_셋이_같은_글을_세우고_되돌려도_글이_사라지지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	mixedRuns(t, 5**mixedSeeds, sharedSteps)
}

func TestMixed_시계가_늦은_컴퓨터가_끼어도_글이_사라지지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	mixedRuns(t, 2**mixedSeeds, slowSteps)
	if bad := runMixed(t, []step{
		{"같은 주제", 0, 0, 0, 0, 0}, {"보내기", 0, 0, 0, 0, time.Minute}, {"웹 글 저장", 0, 168, 988, 559, 16 * time.Minute}, {"보내기", 0, 0, 0, 0, time.Minute},
		{"받기", 2, 0, 0, 0, 0}, {"다시 저장", 2, 221, 524, 963, 47 * time.Minute},
	}); bad != "" {
		t.Error(bad)
	}
}

func TestMixed_세션_되돌리기가_잦아도_남의_말을_거두지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	mixedRuns(t, 5**mixedSeeds, func(seed int64) []step { return fewSteps(seed, "같은 주제", undoKinds) })
	// 진 되살리기의 마지막 버전에 있는 글은 되살린 세션의 것이 아니다. 저장까지 되돌렸으면 기억은 치워지고, 남의 글은 치움을 되돌리면 보인다.
	if bad := runMixed(t, []step{
		{"같은 주제", 0, 0, 0, 0, 0}, {"글", 0, 0, 0, 0, time.Minute}, {"보내기", 0, 0, 0, 0, time.Minute}, {"받기", 2, 0, 0, 0, 0},
		{"되살리기", 0, 324, 17, 149, 29 * time.Minute}, {"말이 든 고침", 2, 4, 642, 246, 38 * time.Minute}, {"세션 되돌리기", 0, 273, 532, 733, 56 * time.Minute},
	}); bad != "" {
		t.Error(bad)
	}
}

func mixedRuns(t *testing.T, seeds int, of func(seed int64) []step) {
	slots := make(chan struct{}, 2) // SQLite 드라이버의 잠금 하나를 나눠 써서, 둘보다 많이 함께 돌면 오히려 느리다
	for seed := range int64(seeds) {
		t.Run(fmt.Sprintf("씨앗 %d", seed+1), func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			steps := of(seed + 1)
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

// 한 세션이 남의 글을 덮고 이어 고친 뒤 통째로 되돌리면, 되돌리는 길에 지나간 제 글은 밀린 남의 글이 아니다. 표시가 그것을 가리키면
// 뒤의 합치기가 되돌린 글을 되살린다.
func TestMixed_되돌리는_길에_지나간_글을_표시하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	if bad := runMixed(t, []step{
		{"핵심으로 저장", 2, 111, 342, 625, 59 * time.Minute}, {"말이 든 저장", 1, 125, 911, 331, 49 * time.Minute}, {"보내기", 1, 846, 948, 689, 23 * time.Minute},
		{"보내기", 2, 247, 364, 978, 25 * time.Minute}, {"받기", 1, 462, 215, 912, 30 * time.Minute}, {"치움", 1, 769, 318, 323, 72 * time.Minute},
		{"글", 1, 826, 653, 616, 26 * time.Minute}, {"보내기", 1, 527, 116, 135, 59 * time.Minute}, {"받기", 0, 698, 13, 564, 11 * time.Minute},
		{"글", 0, 533, 27, 502, 66 * time.Minute}, {"글", 0, 943, 500, 47, 48 * time.Minute}, {"보내기", 1, 509, 855, 555, 24 * time.Minute},
		{"세션 되돌리기", 0, 675, 742, 463, 0},
	}); bad != "" {
		t.Error(bad)
	}
}

// 글을 말한 줄이 모두 되돌려졌어도 글이 남을 수 있다. 그 글을 밀어냈으면 그렇게 남긴 되돌리기의 표시로 보인다.
func TestMixed_되돌리기가_남긴_글을_밀어내면_표시한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, steps := range map[string][]step{
		"남긴 글을 대체": {
			{"말이 든 저장", 2, 363, 40, 877, 88 * time.Minute}, {"보내기", 2, 121, 96, 50, 8 * time.Minute},
			{"웹 글 저장", 0, 805, 109, 931, 76 * time.Minute}, {"웹 글 저장", 2, 89, 257, 879, 22 * time.Minute},
			{"웹 글 저장", 2, 595, 497, 45, 16 * time.Minute}, {"웹 글 저장", 1, 440, 700, 345, 89 * time.Minute},
			{"웹 글 저장", 2, 468, 974, 51, 22 * time.Minute}, {"보내기", 0, 266, 941, 326, 89 * time.Minute},
			{"연결이 있는 저장", 0, 399, 384, 169, 74 * time.Minute}, {"보내기", 2, 721, 778, 10, 81 * time.Minute},
			{"받기", 1, 487, 512, 903, 48 * time.Minute}, {"웹 글 저장", 0, 193, 454, 802, 54 * time.Minute},
			{"보내기", 2, 105, 529, 507, 19 * time.Minute}, {"보내기", 2, 643, 488, 156, 22 * time.Minute},
			{"같은 주제", 1, 402, 262, 679, 10 * time.Minute}, {"다시 저장", 1, 315, 346, 858, 13 * time.Minute},
			{"보내기", 0, 854, 918, 435, 58 * time.Minute}, {"보내기", 0, 362, 433, 649, 8 * time.Minute},
			{"핵심으로 저장", 2, 245, 827, 571, 73 * time.Minute}, {"받기", 1, 198, 127, 772, 69 * time.Minute},
			{"보내기", 2, 605, 515, 651, 15 * time.Minute}, {"글", 2, 488, 752, 986, 79 * time.Minute},
			{"다시 저장", 2, 299, 946, 20, 73 * time.Minute}, {"세션 되돌리기", 2, 689, 567, 990, 30 * time.Minute},
			{"핵심으로 저장", 1, 539, 837, 981, 65 * time.Minute}, {"보내기", 1, 859, 709, 513, 17 * time.Minute},
			{"보내기", 2, 896, 702, 152, 15 * time.Minute}, {"말로 다시 저장", 1, 901, 422, 410, 29 * time.Minute},
			{"지목한 대체", 1, 421, 716, 261, 71 * time.Minute}, {"받기", 0, 704, 544, 512, 13 * time.Minute},
		},
		"때를 모르는 제 글": {
			{"웹 글 저장", 2, 861, 290, 932, 59 * time.Minute}, {"글", 2, 619, 775, 285, 17 * time.Minute},
			{"보내기", 2, 607, 647, 16, 72 * time.Minute}, {"보내기", 2, 729, 456, 296, 71 * time.Minute},
			{"앱의 고침", 2, 66, 439, 969, 65 * time.Minute}, {"다시 저장", 2, 337, 290, 108, 0}, {"되돌리기", 2, 166, 228, 912, 9 * time.Minute},
		},
	} {
		if bad := runMixed(t, steps); bad != "" {
			t.Errorf("%s: %s", name, bad)
		}
	}
}
