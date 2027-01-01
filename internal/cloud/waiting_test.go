package cloud

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const (
	memA = "m-aaaaaaaaaaaa"
	memB = "m-bbbbbbbbbbbb"
	memN = "m-cccccccccccc"
)

var (
	startOfWaiting = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	replicaAt      = memory.Position{Epoch: "e-1", Seq: 100}
)

// testList is a list of a new folder whose clock the test moves.
type testList struct {
	*WaitingList
	dir Dir
	now time.Time
}

// fillWaiting gives the list n waiting lines at once. They are no tool's, so none of them is run ahead.
func fillWaiting(t *testing.T, w *WaitingList, device string, n int) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	_, err := w.db.Exec(`INSERT INTO writes (op, device, kind, request, state) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
		SELECT printf('l-%012x', i), ?, ?, '{}', ? FROM n`, n, device, KindLearn, StateWaiting)
	must(t, err)
}

func waitingList(t *testing.T) *testList {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	l := &testList{dir: Dir(t.TempDir() + "/cloud"), now: startOfWaiting}
	w, err := l.dir.OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	w.Now = func() time.Time { return l.now }
	l.WaitingList = w
	return l
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func content(body string) memory.Content { return memory.Content{Body: body} }

// basis is a memory as a line saw it.
func basis(body string) memory.Basis { return memory.Basis{Content: content(body), At: 7} }

func seen(id string, b memory.Basis) map[string]memory.Basis { return map[string]memory.Basis{id: b} }

func mine(id string, c memory.Content) map[string]memory.Content {
	return map[string]memory.Content{id: c}
}

// edit is a line that wrote after over before of the memory memA.
func edit(op string, before, after memory.Content) Queued {
	q := update(op, memA)
	q.Seen, q.Mine = seen(memA, memory.Basis{Content: before, At: 7}), mine(memA, after)
	return q
}

func update(op string, touches ...string) Queued {
	return Queued{Op: op, Device: "d-1", Kind: KindTool, Request: raw(`{"name":"memory_update","args":{}}`),
		MadeAt: startOfWaiting.UnixMilli(), At: replicaAt, Touches: touches}
}

// revertOf is the revert of a session, with what it was found to deal with.
func revertOf(op string, touches ...string) Queued {
	q := update(op, touches...)
	q.Request = raw(`{"name":"memory_revert","args":{"session":"s-1"}}`)
	return q
}

func (l *testList) add(t *testing.T, q Queued) Queued {
	t.Helper()
	got, err := l.Add(q, len(q.Request))
	if err != nil {
		t.Fatalf("넣기 %s: %v", q.Op, err)
	}
	return got.Line
}

func (l *testList) get(t *testing.T, seq int64) (Queued, bool) {
	t.Helper()
	q, ok, err := l.Get(seq)
	if err != nil {
		t.Fatal(err)
	}
	return q, ok
}

func (l *testList) line(t *testing.T, seq int64) Queued {
	t.Helper()
	q, ok := l.get(t, seq)
	if !ok {
		t.Fatalf("%d번 줄이 없다", seq)
	}
	return q
}

// next is the op of the line to send now, "" when there is none.
func (l *testList) next(t *testing.T, held ...int64) string {
	t.Helper()
	q, _, err := l.Next("d-1", held)
	if err != nil {
		t.Fatal(err)
	}
	return q.Op
}

// stripOne strips one memory and rewrites the file, as a delete does.
func stripOne(w *WaitingList, id string) (gone, refused []int64, err error) {
	gone, refused, _, err = w.Strip([]string{id}, nil, true, false)
	if err == nil {
		err = w.compactLeft()
	}
	return gone, refused, err
}

func (l *testList) strip(t *testing.T, id string) (gone, refused []int64) {
	t.Helper()
	gone, refused, err := stripOne(l.WaitingList, id)
	must(t, err)
	return gone, refused
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestWaiting_파일은_본인만_읽고_닫지_않고_다시_열어도_남는다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA))
	for _, p := range []string{l.dir.WaitingDB(), l.dir.WaitingDB() + "-wal"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", p, info.Mode().Perm())
		}
	}
	if info, err := os.Stat(string(l.dir)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("폴더: %v, %v", info.Mode().Perm(), err)
	}
	// 정전에도 남고 지운 글은 덮어쓴다.
	for pragma, want := range map[string]int{"synchronous": 2, "secure_delete": 1, "busy_timeout": 2000, "fullfsync": 1} {
		var got int
		must(t, l.db.QueryRow("PRAGMA "+pragma).Scan(&got))
		if got != want {
			t.Errorf("%s = %d, %d이어야 한다", pragma, got, want)
		}
	}
	// 넣은 직후 프로세스가 죽은 것처럼 앞의 연결을 닫지 않는다.
	again, err := l.dir.OpenWaiting()
	must(t, err)
	defer again.Close()
	got, ok, err := again.Get(q.Seq)
	must(t, err)
	if !ok || got.Op != q.Op || got.State != StateWaiting || got.Device != "d-1" || got.Kind != KindTool ||
		got.At != replicaAt || got.MadeAt != q.MadeAt || string(got.Request) != string(q.Request) || !slices.Equal(got.Touches, []string{memA}) {
		t.Errorf("다시 연 줄: %v %+v", ok, got)
	}
}

func TestWaiting_두_연결이_동시에_넣어도_모두_남고_번호가_겹치지_않는다(t *testing.T) {
	l := waitingList(t)
	other, err := l.dir.OpenWaiting()
	must(t, err)
	defer other.Close()
	var wg sync.WaitGroup
	for n, w := range []*WaitingList{l.WaitingList, other} {
		wg.Go(func() {
			for i := range 40 {
				q := update(fmt.Sprintf("l-%d%011d", n, i), memA)
				if _, err := w.Add(q, len(q.Request)); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	all, err := l.List("d-1", StateWaiting)
	must(t, err)
	seqs := map[int64]bool{}
	for _, q := range all {
		seqs[q.Seq] = true
	}
	if len(all) != 80 || len(seqs) != 80 {
		t.Errorf("줄 %d, 번호 %d", len(all), len(seqs))
	}
}

func TestWaiting_겹치는_줄은_쓴_차례로_겹치지_않는_줄은_앞선다(t *testing.T) {
	l := waitingList(t)
	first := l.add(t, update("l-000000000001", memA))
	l.add(t, update("l-000000000002", memA, memB))
	l.add(t, update("l-000000000003", memB))
	free := l.add(t, update("l-000000000004", memN))
	if got := l.next(t); got != "l-000000000001" {
		t.Errorf("처음: %s", got)
	}
	// 첫 줄이 막혀 있으면 겹치지 않는 줄만 나간다. 둘째에 겹치는 셋째도 나가지 않는다.
	if got := l.next(t, first.Seq); got != "l-000000000004" {
		t.Errorf("첫 줄이 막힘: %s", got)
	}
	if got := l.next(t, first.Seq, free.Seq); got != "" {
		t.Errorf("모두 막힘: %s", got)
	}
	must(t, l.MarkSent(first.Seq, replicaAt, nil))
	if got := l.next(t); got != "l-000000000002" {
		t.Errorf("첫 줄이 나간 뒤: %s", got)
	}
}

// 자꾸 실패하는 줄이 앞에 있어도 그 뒤의 줄에 차례가 온다.
func TestWaiting_가장_오래_안_해_본_줄이_먼저이고_겹치는_줄의_차례는_그대로다(t *testing.T) {
	l := waitingList(t)
	first := l.add(t, update("l-000000000001", memA))
	behind := l.add(t, update("l-000000000002", memA))
	other := l.add(t, update("l-000000000003", memB))
	must(t, l.Trying(first.Seq))
	if got := l.next(t); got != other.Op {
		t.Errorf("해 본 줄이 먼저다: %s", got)
	}
	l.now = l.now.Add(time.Second)
	must(t, l.Tried(other.Seq, "x", false))
	if got := l.next(t); got != first.Op {
		t.Errorf("더 오래된 것이 먼저가 아니다: %s", got)
	}
	if got := l.next(t, first.Seq, other.Seq); got != "" {
		t.Errorf("%d번이 앞줄을 앞질렀다: %s", behind.Seq, got)
	}
}

// 서버에 없는 것이 분명한 줄만 거둔다. 앞의 시도가 답을 잃었으면 뒤의 답이 무엇이든 모르는 줄이다.
func TestWaiting_서버에_있을_수_있는_줄은_거두지_않는다(t *testing.T) {
	l := waitingList(t)
	for name, c := range map[string]struct {
		do   func(seq int64)
		gone bool
	}{
		"보낸 적 없음": {func(int64) {}, true},
		"보내는 중":   {func(seq int64) { must(t, l.Trying(seq)) }, false},
		"적지 않았다는 답": {func(seq int64) {
			q := l.line(t, seq)
			must(t, l.Trying(seq))
			must(t, l.NotDone(q, "까닭", false))
		}, true},
		"답을 잃은 뒤 적지 않았다는 답": {func(seq int64) {
			must(t, l.Trying(seq))
			must(t, l.Tried(seq, "끊김", false))
			q := l.line(t, seq)
			must(t, l.Trying(seq))
			must(t, l.NotDone(q, "까닭", false))
		}, false},
	} {
		q := l.add(t, update(memory.NewID("l-"), memory.NewID("m-")))
		c.do(q.Seq)
		gone, err := l.Withdraw(q.Seq, "까닭")
		if _, there, _ := l.Get(q.Seq); err != nil || gone != c.gone || there == c.gone {
			t.Errorf("%s: 거뒀나 %v %v", name, gone, err)
		}
	}
}

func TestWaiting_줄_하나를_보낼_때는_그_앞에_서야_하는_줄만_고른다(t *testing.T) {
	l := waitingList(t)
	l.add(t, update("l-000000000001", memN))
	a := l.add(t, update("l-000000000002", memA))
	b := l.add(t, update("l-000000000003", memA, memB))
	mine := l.add(t, update("l-000000000004", memB))
	l.add(t, update("l-000000000005", memB))
	var got []string
	for {
		q, ok, err := l.NextFor("d-1", mine.Seq, nil)
		must(t, err)
		if !ok {
			break
		}
		got = append(got, q.Op)
		must(t, l.MarkSent(q.Seq, replicaAt, nil))
	}
	if want := []string{a.Op, b.Op, mine.Op}; !slices.Equal(got, want) {
		t.Errorf("%v, 바랐던 것 %v", got, want)
	}
	if q, ok, err := l.NextFor("d-1", 99, nil); ok || err != nil {
		t.Errorf("없는 줄: %+v %v", q, err)
	}
}

// 이번에 더 갈 도구의 줄이 없으면(이미 해 본 줄과 그 뒤에 선 줄뿐이면) 기다리는 도구의 줄과 겹치지 않는 정리의 줄이 간다.
func TestWaiting_정리의_줄은_갈_수_있는_도구의_줄이_없을_때_겹치지_않으면_나간다(t *testing.T) {
	type line = func(t *testing.T, l *testList)
	tool := func(op string, ids ...string) line {
		return func(t *testing.T, l *testList) {
			q := update(op, ids...)
			q.Mine = mine(ids[0], content("글"))
			l.add(t, q)
		}
	}
	blind := func(op string) line { return func(t *testing.T, l *testList) { l.add(t, update(op)) } } // 무엇을 다루는지 아직 모른다
	learn := func(op string, touches ...string) line {
		return func(t *testing.T, l *testList) {
			q := update(op, touches...)
			q.Kind = KindLearn
			l.add(t, q)
		}
	}
	const a, b, c, d = "l-000000000001", "l-000000000002", "l-00000000000c", "l-00000000000d"
	for name, x := range map[string]struct {
		lines []line
		held  []int64
		want  string
	}{
		"갈 수 있는 도구의 줄이 있다":           {lines: []line{learn(c, memB), tool(a, memA)}, want: a},
		"다른 도구의 줄이 아직 갈 수 있다":        {lines: []line{tool(a, memA), tool(b, memN), learn(c, memB)}, held: []int64{1}, want: b},
		"해 본 줄과 겹치지 않는다":             {lines: []line{tool(a, memA), learn(c, memB)}, held: []int64{1}, want: c},
		"해 본 줄과 겹친다":                 {lines: []line{tool(a, memA), learn(c, memA, memB)}, held: []int64{1}},
		"겹치는 것은 기다리고 그다음이 간다":        {lines: []line{tool(a, memA), learn(c, memA), learn(d, memB)}, held: []int64{1}, want: d},
		"기다리는 정리의 줄을 뒤의 것이 앞지르지 않는다": {lines: []line{tool(a, memA), learn(c, memA, memB), learn(d, memB)}, held: []int64{1}},
		"해 본 줄의 뒤에 선 줄과 겹친다":         {lines: []line{tool(a, memA), tool(b, memA, memN), learn(c, memN)}, held: []int64{1}},
		"해 본 줄의 뒤에 선 줄뿐이다":           {lines: []line{tool(a, memA), tool(b, memA, memN), learn(c, memB)}, held: []int64{1}, want: c},
		"무엇을 다루는지 모르는 줄이 기다린다":       {lines: []line{blind(a), learn(c, memB)}, held: []int64{1}},
		"정리의 줄도 이미 해 봤다":             {lines: []line{tool(a, memA), learn(c, memB)}, held: []int64{1, 2}},
	} {
		t.Run(name, func(t *testing.T) {
			l := waitingList(t)
			for _, add := range x.lines {
				add(t, l)
			}
			if got := l.next(t, x.held...); got != x.want {
				t.Errorf("%q, 바랐던 것 %q", got, x.want)
			}
		})
	}
}

func TestWaiting_거절과_다_하지_못한_것은_글_없이_알림이_된다(t *testing.T) {
	l := waitingList(t)
	made := update("l-000000000001", memN)
	made.Memory, made.Subject = memN, memN
	first := l.add(t, made)
	child := update("l-000000000002", memN)
	child.Subject = memN
	second := l.add(t, child)
	third := l.add(t, update("l-000000000003", memB))
	_, err := l.Refuse(first.Seq, "제목 「비밀 계획」이 어긋난다")
	must(t, err)
	must(t, l.MarkSent(third.Seq, replicaAt, nil, memory.LateNote{Kind: "x", Memory: memB}))
	got, err := l.TakeNotices()
	must(t, err)
	var all []string
	for _, n := range got {
		all = append(all, n.Kind+string(n.Args))
	}
	want := []string{
		fmt.Sprintf(`refused{"seq":%d,"memory":"%s"}`, first.Seq, memN),
		fmt.Sprintf(`refused{"seq":%d,"memory":"%s"}`, second.Seq, memN),
		`x{"memory":"` + memB + `"}`,
	}
	if !slices.Equal(all, want) {
		t.Errorf("%v\n바랐던 것 %v", all, want)
	}
	if at, err := l.TakenAt(); err != nil || at != l.now.UnixMilli() {
		t.Errorf("서버가 받은 때 %d %v", at, err)
	}
}

func TestWaiting_다른_프로세스가_거절한_줄도_지우고_그_알림은_남기지_않는다(t *testing.T) {
	l := waitingList(t)
	a, b := l.add(t, update("l-000000000001", memA)), l.add(t, update("l-000000000002", memB))
	for _, q := range []Queued{a, b} {
		_, err := l.Refuse(q.Seq, "x")
		must(t, err)
	}
	_, err := l.Drop(a.Seq, "x")
	must(t, err)
	if _, ok := l.get(t, a.Seq); ok {
		t.Error("줄이 남았다")
	}
	if got, err := l.TakeNotices(); err != nil || len(got) != 1 || string(got[0].Args) != fmt.Sprintf(`{"seq":%d}`, b.Seq) {
		t.Errorf("%v %+v", err, got)
	}
	if _, err := l.Refuse(b.Seq, "y"); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("거절된 줄을 또 거절했다: %v", err)
	}
}

func TestWaiting_세션_되돌리기는_그것이_다루는_줄하고만_겹친다(t *testing.T) {
	l := waitingList(t)
	a := l.add(t, update("l-000000000001", memA))
	session := l.add(t, revertOf("l-000000000002", memA, a.Op))
	after := l.add(t, update("l-000000000003", memA))
	b := l.add(t, update("l-000000000004", memB))
	if got := l.next(t, a.Seq); got != b.Op {
		t.Errorf("앞의 줄이 막힌 동안: %s", got)
	}
	must(t, l.MarkSent(a.Seq, replicaAt, nil))
	if got := l.next(t); got != session.Op {
		t.Errorf("앞이 나간 뒤: %s", got)
	}
	if got := l.next(t, session.Seq); got != b.Op {
		t.Errorf("되돌리기가 막힌 동안: %s", got)
	}
	must(t, l.MarkSent(session.Seq, replicaAt, nil))
	if got := l.next(t); got != after.Op {
		t.Errorf("되돌리기가 나간 뒤: %s", got)
	}
}

func TestWaiting_정리의_줄은_겹치는_도구의_줄이_모두_나간_뒤에_차례로_나간다(t *testing.T) {
	l := waitingList(t)
	learn := func(op string) Queued {
		q := update(op, memA)
		q.Kind = KindLearn
		return l.add(t, q)
	}
	one := learn("l-000000000001")
	tool := l.add(t, update("l-000000000002", memA))
	two := learn("l-000000000003")
	if got := l.next(t); got != tool.Op {
		t.Errorf("정리가 먼저 나갔거나 도구의 줄을 막았다: %s", got)
	}
	if got := l.next(t, tool.Seq); got != "" {
		t.Errorf("겹치는 도구의 줄이 남았는데 정리가 나갔다: %s", got)
	}
	must(t, l.MarkSent(tool.Seq, replicaAt, nil))
	if got := l.next(t); got != one.Op {
		t.Errorf("정리의 첫 줄: %s", got)
	}
	// 정리의 줄끼리는 겹침을 만들지 않는다.
	if got := l.next(t, one.Seq); got != two.Op {
		t.Errorf("정리의 둘째 줄: %s", got)
	}
}

func TestWaiting_지금_연결의_것이_아닌_줄은_보내지_않고_막지도_않는다(t *testing.T) {
	l := waitingList(t)
	old := update("l-000000000001", memA)
	old.Device = "d-0"
	l.add(t, old)
	mine := l.add(t, update("l-000000000002", memA))
	if got := l.next(t); got != mine.Op {
		t.Errorf("보낼 줄: %s", got)
	}
}

// 세 줄이 차례로 고친다: a는 글, b는 pin, c는 태그. b와 c는 앞 줄의 결과를 바탕으로 썼다.
var (
	s0 = memory.Content{Body: "0"}
	s1 = memory.Content{Body: "1"}
	s2 = memory.Content{Body: "1", Pinned: true}
	s3 = memory.Content{Body: "1", Pinned: true, Tags: []string{"t"}}
)

func threeEdits(t *testing.T, l *testList) (a, b, c Queued) {
	t.Helper()
	return l.add(t, edit("l-000000000001", s0, s1)), l.add(t, edit("l-000000000002", s1, s2)), l.add(t, edit("l-000000000003", s2, s3))
}

// written is what the file has of the lines' Seen and Mine, byte for byte.
func (l *testList) written(t *testing.T) map[int64]string {
	t.Helper()
	rows, err := l.db.Query(`SELECT seq, ifnull(seen,'') || '|' || ifnull(mine,'') FROM writes`)
	must(t, err)
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var seq int64
		var v string
		must(t, rows.Scan(&seq, &v))
		out[seq] = v
	}
	must(t, rows.Err())
	return out
}

func TestWaiting_거절은_다른_줄의_바탕과_결과를_바꾸지_않는다(t *testing.T) {
	for name, keep := range map[string]bool{"거절": true, "바로 지움": false} {
		t.Run(name, func(t *testing.T) {
			l := waitingList(t)
			a, b, c := threeEdits(t, l)
			before := l.written(t)
			turnDown := l.Drop
			if keep {
				turnDown = l.Refuse
			}
			also, err := turnDown(a.Seq, "x")
			must(t, err)
			if !keep {
				delete(before, a.Seq)
			}
			if got := l.written(t); len(also) != 0 || !reflect.DeepEqual(got, before) {
				t.Errorf("함께 %v, %v\n%v이어야 한다", also, got, before)
			}
			for _, q := range []Queued{b, c} {
				if got := l.line(t, q.Seq); got.State != StateWaiting || got.Turn != q.Turn {
					t.Errorf("뒤의 줄: %s turn=%d", got.State, got.Turn)
				}
			}
			_, err = l.Retry("d-1")
			must(t, err)
			if got := l.written(t); !reflect.DeepEqual(got, before) {
				t.Errorf("다시 보내기 뒤: %v", got)
			}
		})
	}
}

// makers are lines that make a memory or a change, and lines that deal with what they made.
func makers(t *testing.T, l *testList) (save, over, link, next, change, revert, session, apart Queued) {
	t.Helper()
	add := func(n int, memory string, touches ...string) Queued {
		q := update(fmt.Sprintf("l-%012d", n), touches...)
		q.Memory = memory
		return l.add(t, q)
	}
	save = add(1, memN, memN)
	over = add(2, "m-pppppppppppp", "m-pppppppppppp", memN) // 새 기억을 대신하는 또 새 기억
	link = add(3, "", "m-pppppppppppp", memB)
	next = add(4, "", memN)
	change = add(5, "", memA)
	revert = add(6, "", change.Op, memA)
	session = l.add(t, revertOf("l-000000000007", memN, change.Op, "l-000000000007"))
	apart = add(8, "", memB)
	return
}

func (l *testList) states(t *testing.T, lines ...Queued) (out []string) {
	t.Helper()
	for _, q := range lines {
		got, ok := l.get(t, q.Seq)
		if !ok {
			got.State = "없음"
		}
		out = append(out, got.State)
	}
	return out
}

// sendAll takes the lines in the order Next gives them.
func (l *testList) sendAll(t *testing.T) (ops []string) {
	t.Helper()
	for {
		q, ok, err := l.Next("d-1", nil)
		must(t, err)
		if !ok {
			return ops
		}
		ops = append(ops, q.Op)
		must(t, l.Finish(q.Seq, nil))
	}
}

func TestWaiting_거절된_줄이_만든_것을_다루는_줄은_함께_거절되고_다시_보내면_쓴_차례로_나간다(t *testing.T) {
	l := waitingList(t)
	save, over, link, next, change, revert, session, apart := makers(t, l)

	also, err := l.Refuse(save.Seq, "본문이 너무 깁니다")
	must(t, err)
	if !slices.Equal(also, []int64{over.Seq, link.Seq, next.Seq}) {
		t.Errorf("함께 거절된 줄: %v", also)
	}
	for _, seq := range also {
		if q := l.line(t, seq); q.State != StateRefused || q.Why != "본문이 너무 깁니다" || q.EndedAt != l.now.UnixMilli() {
			t.Errorf("%d: %s %q %d", seq, q.State, q.Why, q.EndedAt)
		}
	}
	also, err = l.Refuse(change.Seq, "x")
	must(t, err)
	if !slices.Equal(also, []int64{revert.Seq}) {
		t.Errorf("그 변경을 되돌리는 줄: %v", also)
	}
	for _, q := range []Queued{session, apart} {
		if got := l.line(t, q.Seq); got.State != StateWaiting || got.Turn != q.Turn {
			t.Errorf("%s: %s turn=%d", q.Op, got.State, got.Turn)
		}
	}
	n, err := l.Retry("d-1")
	must(t, err)
	if n != 6 {
		t.Errorf("돌린 줄: %d", n)
	}
	if got := l.line(t, over.Seq); got.Turn != over.Turn+2 {
		t.Errorf("거절되고 돌아온 줄: turn=%d", got.Turn)
	}
	var want []string
	for _, q := range []Queued{save, over, link, next, change, revert, session, apart} {
		want = append(want, q.Op)
	}
	if got := l.sendAll(t); !slices.Equal(got, want) {
		t.Errorf("보낸 차례: %v", got)
	}
}

func TestWaiting_바로_지운_줄이_만든_것을_다루는_줄은_거절되고_다시_보내지_않는다(t *testing.T) {
	l := waitingList(t)
	save, over, link, next, change, revert, _, _ := makers(t, l)
	// 먼저 혼자 거절된 줄도 만든 줄이 지워지면 돌아오지 않는다.
	_, err := l.Refuse(next.Seq, "x")
	must(t, err)
	also, err := l.Drop(save.Seq, "용량")
	must(t, err)
	if !slices.Equal(also, []int64{over.Seq, link.Seq}) {
		t.Errorf("함께 거절된 줄: %v", also)
	}
	_, err = l.Drop(change.Seq, "용량")
	must(t, err)
	n, err := l.Retry("d-1")
	must(t, err)
	want := []string{"없음", StateRefused, StateRefused, StateRefused, "없음", StateRefused}
	if got := l.states(t, save, over, link, next, change, revert); n != 0 || !slices.Equal(got, want) {
		t.Errorf("%d %v", n, got)
	}
}

func TestWaiting_같은_키_때문에_돌아오지_못하는_줄에_딸린_줄은_거절된_채다(t *testing.T) {
	l := waitingList(t)
	save := update("l-000000000001", memN)
	save.Memory, save.Key, save.ArgsHash = memN, "k", "h"
	save = l.add(t, save)
	over := update("l-000000000002", "m-pppppppppppp", memN)
	over.Memory = "m-pppppppppppp"
	over = l.add(t, over)
	link := l.add(t, update("l-000000000003", "m-pppppppppppp"))
	alone := l.add(t, update("l-000000000004", memB))
	for _, q := range []Queued{save, alone} {
		_, err := l.Refuse(q.Seq, "x")
		must(t, err)
	}
	again := update("l-000000000005", memA)
	again.Key, again.ArgsHash = "k", "h"
	l.add(t, again)
	n, err := l.Retry("d-1")
	must(t, err)
	want := []string{StateRefused, StateRefused, StateRefused, StateWaiting}
	if got := l.states(t, save, over, link, alone); n != 1 || !slices.Equal(got, want) {
		t.Errorf("%d %v", n, got)
	}
}

// 지운 새 기억을 잇기만 한 줄은 그 연결을 빼고 나간다.
func TestWaiting_완전히_지운_새_기억을_가리키던_줄은_남는다(t *testing.T) {
	l := waitingList(t)
	save := update("l-000000000001", memN)
	save.Memory, save.Subject = memN, memN
	save = l.add(t, save)
	link := update("l-000000000002", memB, memN)
	link.Subject = memB
	link = l.add(t, link)
	l.strip(t, memN)
	if got := l.states(t, save, link); !slices.Equal(got, []string{"없음", StateWaiting}) {
		t.Errorf("%v", got)
	}
}

func TestWaiting_지운_기억_때문에_없어진_만드는_줄에_딸린_줄은_거절된다(t *testing.T) {
	l := waitingList(t)
	// memA를 합치는 새 저장은 memA를 지우면 함께 없어진다. 그 새 기억은 생기지 않는다.
	save := update("l-000000000001", memN, memA)
	save.Memory, save.Subject = memN, memA
	save = l.add(t, save)
	next := l.add(t, update("l-000000000002", memN))
	l.strip(t, memA)
	if got := l.states(t, save, next); !slices.Equal(got, []string{"없음", StateRefused}) {
		t.Errorf("%v", got)
	}
	n, err := l.Retry("d-1")
	must(t, err)
	if n != 0 {
		t.Errorf("돌린 줄: %d", n)
	}
}

// 정리의 묶음은 항목마다 따로 적용된다: 한 항목이 다루는 기억이 생기지 않아도 나머지는 서버로 간다.
func TestWaiting_정리의_묶음은_다른_줄과_함께_거절되지_않는다(t *testing.T) {
	l := waitingList(t)
	save := update("l-000000000001", memN)
	save.Memory = memN
	save = l.add(t, save)
	report := update("l-000000000002", memN, memA)
	report.Kind = KindLearn
	report = l.add(t, report)
	also, err := l.Refuse(save.Seq, "x")
	must(t, err)
	if got := l.line(t, report.Seq); len(also) != 0 || got.State != StateWaiting || got.Turn != report.Turn {
		t.Errorf("함께 거절된 줄 %v, 묶음 %s", also, got.State)
	}
}

func TestWaiting_완전히_지우면_없앤_줄과_함께_거절한_줄을_까닭과_함께_알린다(t *testing.T) {
	l := waitingList(t)
	save := update("l-000000000001", memN, memA)
	save.Memory, save.Subject = memN, memA
	save = l.add(t, save)
	next := l.add(t, update("l-000000000002", memN))
	apart := l.add(t, update("l-000000000003", memB))
	turned := l.add(t, update("l-000000000004", memB))
	_, err := l.Refuse(turned.Seq, "x")
	must(t, err)
	gone, refused := l.strip(t, memA)
	if !slices.Equal(gone, []int64{save.Seq}) || !slices.Equal(refused, []int64{next.Seq}) {
		t.Fatalf("없앤 줄 %v, 함께 거절한 줄 %v", gone, refused)
	}
	got := l.line(t, next.Seq)
	if got.Why != ErrMakerGone.Error() || got.Why == "" || strings.Contains(got.Why, memA) || strings.Contains(got.Why, memN) {
		t.Errorf("까닭: %q", got.Why)
	}
	for q, want := range map[*Queued]bool{&next: true, &apart: false, &turned: false} {
		if got := l.line(t, q.Seq); got.Lost != want {
			t.Errorf("%s: 다시 보내지 않는 줄인가 %v", q.Op, got.Lost)
		}
	}
}

// 거절, 지움, 다시 보내기, 완전 삭제, 시간을 어떻게 섞어도 (가) 남은 줄의 바탕과 결과는 넣을 때의 것에서 지운 기억의 것만
// 빠진 것이고, (나) 만든 줄 없이 그것을 다루는 줄은 기다리지 않고, (다) 지운 기억의 글은 어디에도 없다.
func TestWaiting_무작위로_섞어도_줄의_글은_그대로이고_만든_줄_없이_나가지_않는다(t *testing.T) {
	l := waitingList(t)
	l.db.Exec(`PRAGMA fullfsync=0`) // 줄이 많아 시간이 든다. 남는지는 여기서 보지 않는다
	for seed := range uint64(150) {
		r := rand.New(rand.NewPCG(seed, 3))
		ids := []string{"m-000000000000", "m-111111111111"} // 서버에 있는 기억
		var texts []string
		var written []Queued
		for i := range 7 {
			q := update(fmt.Sprintf("l-%06d%06d", seed, i))
			q.Subject = ids[r.IntN(len(ids))]
			q.Touches = []string{q.Subject}
			switch r.IntN(5) {
			case 0: // 새 기억
				q.Memory = fmt.Sprintf("m-%06d%06d", seed, i)
				ids = append(ids, q.Memory)
				q.Touches = append(q.Touches, q.Memory)
				q.Subject = q.Memory
			case 1: // 앞의 변경을 되돌림
				if i > 0 {
					before := written[r.IntN(i)]
					q.Subject = before.Subject
					q.Touches = []string{q.Subject, before.Op}
				}
			case 2:
				if r.IntN(3) == 0 {
					q.Request, q.Touches = revertOf("").Request, slices.Clone(ids)
				}
			}
			q.Seen, q.Mine = map[string]memory.Basis{}, map[string]memory.Content{}
			for _, id := range []string{q.Subject, ids[r.IntN(len(ids))]} {
				q.Seen[id] = basis("<" + id + ">")
				q.Mine[id] = content("<" + id + "> 고침")
			}
			written = append(written, l.add(t, q))
			texts = append(texts, l.written(t)[written[i].Seq])
		}
		var did []string
		stripped := map[string]bool{}
		for range 10 {
			i := r.IntN(len(written))
			q, ok := l.get(t, written[i].Seq)
			switch r.IntN(8) {
			case 0, 1:
				if ok && q.State == StateWaiting {
					_, err := l.Refuse(q.Seq, "x")
					must(t, err)
					did = append(did, fmt.Sprint("거절 ", i))
				}
			case 2, 3:
				if ok && q.State == StateWaiting {
					_, err := l.Drop(q.Seq, "x")
					must(t, err)
					did = append(did, fmt.Sprint("지움 ", i))
				}
			case 4, 5:
				_, err := l.Retry("d-1")
				must(t, err)
				did = append(did, "다시 보내기")
			case 6:
				id := ids[r.IntN(len(ids))]
				l.strip(t, id)
				stripped[id] = true
				did = append(did, "완전 삭제 "+id)
			default:
				l.now = l.now.Add(16 * 24 * time.Hour)
				must(t, l.Prune())
				did = append(did, "16일")
			}
			now := l.written(t)
			for i, w := range written {
				q, ok := l.get(t, w.Seq)
				if !ok {
					continue
				}
				want := w
				want.Seen, want.Mine = maps.Clone(w.Seen), maps.Clone(w.Mine)
				changed := false
				for id := range stripped {
					if _, has := want.Seen[id]; has {
						delete(want.Seen, id)
						delete(want.Mine, id)
						changed = true
					}
				}
				if !changed && now[w.Seq] != texts[i] || changed && (!maps.EqualFunc(q.Seen, want.Seen, sameBasis) || len(q.Mine) != len(want.Mine)) {
					t.Fatalf("씨앗 %d, %v: %d번째 줄의 글이 바뀌었다: %s", seed, did, i, now[w.Seq])
				}
				if q.State != StateWaiting || q.revertedSession() != "" { // 세션 되돌리기는 있는 것만 되돌린다
					continue
				}
				for _, maker := range written[:i] {
					for _, made := range []string{maker.Memory, maker.Op} {
						// 지운 기억 자체를 가리키는 것은 서버가 거절한다. 그 연결은 요청에서 빠진다.
						if made == "" || stripped[made] || !slices.Contains(q.Touches, made) {
							continue
						}
						if m, ok := l.get(t, maker.Seq); !ok || m.State != StateWaiting {
							t.Fatalf("씨앗 %d, %v: %d번째 줄이 만든 줄 없이 기다린다(%s)", seed, did, i, made)
						}
					}
				}
			}
			for id := range stripped {
				for _, q := range written {
					if _, ok := l.get(t, q.Seq); ok && strings.Contains(now[q.Seq], "<"+id+">") {
						t.Fatalf("씨앗 %d, %v: 지운 %s의 글이 남았다", seed, did, id)
					}
				}
			}
		}
		_, err := l.db.Exec(`DELETE FROM writes`)
		must(t, err)
	}
}

func sameBasis(a, b memory.Basis) bool { return reflect.DeepEqual(a, b) }

func TestWaiting_돌리는_사이에_바뀐_줄의_결과는_적지_않는다(t *testing.T) {
	l := waitingList(t)
	_, b, _ := threeEdits(t, l)
	for _, change := range []struct {
		name string
		do   func() error
	}{
		{"거절하고 다시 보내기", func() error {
			if _, err := l.Refuse(b.Seq, "x"); err != nil {
				return err
			}
			_, err := l.Retry("d-1")
			return err
		}},
		{"글 지우기", func() error { _, _, err := stripOne(l.WaitingList, memA); return err }},
	} {
		read := l.line(t, b.Seq)
		must(t, change.do())
		now := l.line(t, b.Seq)
		err := l.Replayed(b.Seq, Replay{Turn: read.Turn, At: replicaAt, Mine: mine(memA, content("낡은 결과"))})
		if !errors.Is(err, ErrTurned) {
			t.Errorf("%s: %v", change.name, err)
		}
		if got := l.line(t, b.Seq); !reflect.DeepEqual(got.Mine, now.Mine) {
			t.Errorf("%s: 낡은 결과를 적었다: %+v", change.name, got.Mine)
		}
		must(t, l.Replayed(b.Seq, Replay{Turn: now.Turn, At: replicaAt, Mine: now.Mine}))
	}
}

func TestWaiting_거절된_것을_다시_보내기로_돌린다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA))
	must(t, l.Tried(q.Seq, "서버 안의 오류", true))
	_, err := l.Refuse(q.Seq, "비밀 값")
	must(t, err)
	other := update("l-000000000002", memB)
	other.Device = "d-0"
	other = l.add(t, other)
	_, err = l.Refuse(other.Seq, "비밀 값")
	must(t, err)
	if got := l.next(t); got != "" {
		t.Errorf("거절된 줄을 보낸다: %s", got)
	}
	n, err := l.Retry("d-1")
	must(t, err)
	got := l.line(t, q.Seq)
	if n != 1 || got.State != StateWaiting || got.Why != "" || got.EndedAt != 0 || got.FailingSince != 0 || got.Tries != 0 {
		t.Errorf("%d %+v", n, got)
	}
	if l.line(t, other.Seq).State != StateRefused {
		t.Error("다른 연결의 거절된 줄을 돌렸다")
	}
}

func TestWaiting_30일이_지난_거절은_다시_보내지_않는다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA))
	_, err := l.Refuse(q.Seq, "x")
	must(t, err)
	l.now = l.now.Add(31 * 24 * time.Hour)
	n, err := l.Retry("d-1")
	must(t, err)
	if _, ok := l.get(t, q.Seq); ok || n != 0 {
		t.Errorf("남음=%v 돌림=%d", ok, n)
	}
}

func TestWaiting_같은_키의_다른_줄이_있는_거절은_돌리지_않는다(t *testing.T) {
	l := waitingList(t)
	keyed := func(op, key string) Queued {
		q := update(op, memA)
		q.Key, q.ArgsHash = key, "h"
		return l.add(t, q)
	}
	refuse := func(q Queued) {
		t.Helper()
		_, err := l.Refuse(q.Seq, "x")
		must(t, err)
	}
	resent := keyed("l-000000000001", "k-1")
	refuse(resent)
	keyed("l-000000000002", "k-1")
	older := keyed("l-000000000003", "k-2")
	refuse(older)
	newer := keyed("l-000000000004", "k-2")
	refuse(newer)
	n, err := l.Retry("d-1")
	must(t, err)
	if n != 1 {
		t.Errorf("돌린 줄: %d", n)
	}
	for seq, want := range map[int64]string{resent.Seq: StateRefused, older.Seq: StateRefused, newer.Seq: StateWaiting} {
		if got := l.line(t, seq).State; got != want {
			t.Errorf("%d: %s", seq, got)
		}
	}
}

func TestWaiting_시도한_횟수와_까닭과_실패한_처음_때를_적는다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA))
	must(t, l.Tried(q.Seq, "a", true))
	first := l.now.UnixMilli()
	l.now = l.now.Add(time.Hour)
	must(t, l.Tried(q.Seq, "b", true))
	if got := l.line(t, q.Seq); got.Tries != 2 || got.Why != "b" || got.FailingSince != first || got.TriedAt != l.now.UnixMilli() {
		t.Errorf("%+v", got)
	}
	// 그 줄만의 실패가 아닌 것을 만나면 다시 센다.
	must(t, l.Tried(q.Seq, "full", false))
	if got := l.line(t, q.Seq); got.FailingSince != 0 || got.Tries != 3 {
		t.Errorf("%+v", got)
	}
}

func TestWaiting_처음_바탕은_바꾸지_못하고_같은_자리에서만_더한다(t *testing.T) {
	l := waitingList(t)
	q := update("l-000000000001", memA)
	q.Seen, q.Subject = seen(memA, basis("처음")), memA
	q = l.add(t, q)
	before := l.line(t, q.Seq)

	must(t, l.Replayed(q.Seq, Replay{At: replicaAt, Seen: map[string]memory.Basis{memA: basis("다시"), memB: basis("B")},
		Mine: mine(memA, content("결과")), Touches: []string{memB, memA}, Answer: raw(`{"ok":true}`), Subject: memB}))
	got := l.line(t, q.Seq)
	if got.Seen[memA].Body != "처음" || got.Seen[memB].Body != "B" || got.Mine[memA].Body != "결과" || got.Subject != memB ||
		!slices.Equal(got.Touches, []string{memA, memB}) || string(got.Answer) != `{"ok":true}` {
		t.Errorf("같은 자리: %+v %+v %v %s %s", got.Seen, got.Mine, got.Touches, got.Answer, got.Subject)
	}
	// 사본이 나아갔거나 다시 시작한 뒤에는 바탕을 더하지 않는다. 그때 갖고 있던 것이 아니다.
	for _, at := range []memory.Position{{Epoch: replicaAt.Epoch, Seq: replicaAt.Seq + 1}, {Epoch: "e-2", Seq: replicaAt.Seq}} {
		must(t, l.Replayed(q.Seq, Replay{At: at, Seen: seen(memN, basis("N")), Touches: []string{memN}}))
		got = l.line(t, q.Seq)
		if _, ok := got.Seen[memN]; ok || got.At != before.At || got.MadeAt != before.MadeAt || got.Subject != memB || !slices.Contains(got.Touches, memN) {
			t.Errorf("%+v: %v %+v %s", at, got.Seen, got.At, got.Subject)
		}
	}
	must(t, l.MarkSent(q.Seq, replicaAt, nil))
	if err := l.Replayed(q.Seq, Replay{At: replicaAt}); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("서버가 적은 줄: %v", err)
	}
}

func TestWaiting_1000건을_넘으면_넣지_않고_앞의_것은_그대로다(t *testing.T) {
	l := waitingList(t)
	fillWaiting(t, l.WaitingList, "d-1", MaxWaiting-1)
	l.add(t, update("l-eeeeeeeeeeee", memA))
	if _, err := l.Add(update("l-ffffffffffff", memB), 10); !errors.Is(err, ErrWaitingFull) {
		t.Errorf("1001번째: %v", err)
	}
	c, err := l.Count("d-1")
	must(t, err)
	if c.Waiting != MaxWaiting {
		t.Errorf("남은 줄: %d", c.Waiting)
	}
	// 서버가 적은 줄은 기다리는 줄이 아니다.
	must(t, l.MarkSent(1, replicaAt, nil))
	l.add(t, update("l-ffffffffffff", memB))
}

// 다른 연결로 적은 줄은 지금 연결로 보내지도 치우지도 못한다. 그것이 지금 연결의 쓰기를 막으면 풀 길이 없다.
func TestWaiting_한도는_지금_연결의_줄만_센다(t *testing.T) {
	l := waitingList(t)
	fillWaiting(t, l.WaitingList, "d-0", MaxWaiting)
	l.add(t, update("l-eeeeeeeeeeee", memA))
	_, err := l.db.Exec(`UPDATE writes SET request=zeroblob(?) WHERE seq=1`, MaxWaitingBytes)
	must(t, err)
	l.add(t, update("l-ffffffffffff", memB))
}

func TestWaiting_글이_50MB를_넘으면_넣지_않는다(t *testing.T) {
	l := waitingList(t)
	big := func(i, size int) Queued {
		q := update(fmt.Sprintf("l-%012d", i), memA)
		q.Request = raw(`"` + strings.Repeat("a", size-2) + `"`)
		return q
	}
	for i := range 49 {
		l.add(t, big(i, 1<<20))
	}
	// 바탕과 결과의 글도 센다: 새로 넣는 줄의 것도, 이미 있는 줄의 것도.
	large := func(size int) string { return strings.Repeat("b", size) }
	for name, with := range map[string]func(*Queued){
		"바탕": func(q *Queued) { q.Seen = seen(memA, basis(large(1<<20))) },
		"결과": func(q *Queued) { q.Mine = mine(memA, content(large(1<<20))) },
	} {
		q := big(49, 200)
		with(&q)
		if _, err := l.Add(q, 200); !errors.Is(err, ErrWaitingFull) {
			t.Errorf("새 줄의 %s까지 50MB 넘음: %v", name, err)
		}
	}
	half := big(49, 1<<19)
	half.Seen = seen(memA, basis(large(1<<19-100)))
	l.add(t, half)
	if _, err := l.Add(big(50, 200), 200); !errors.Is(err, ErrWaitingFull) {
		t.Errorf("50MB 넘음: %v", err)
	}
}

func TestWaiting_보낼_본문이_서버의_한도를_넘으면_넣지_않는다(t *testing.T) {
	l := waitingList(t)
	if _, err := l.Add(update("l-000000000001", memA), 1<<20+1); !errors.Is(err, ErrWaitingTooBig) {
		t.Errorf("한도 넘음: %v", err)
	}
	if _, err := l.Add(update("l-000000000001", memA), 1<<20); err != nil {
		t.Errorf("한도: %v", err)
	}
}

func TestWaiting_번호는_다시_쓰지_않는다(t *testing.T) {
	l := waitingList(t)
	first := l.add(t, update("l-000000000001", memA))
	must(t, l.Finish(first.Seq, nil))
	again, err := l.dir.OpenWaiting()
	must(t, err)
	defer again.Close()
	second, err := again.Add(update("l-000000000002", memA), 10)
	must(t, err)
	if second.Line.Seq <= first.Seq {
		t.Errorf("%d 뒤에 %d", first.Seq, second.Line.Seq)
	}
}

func TestWaiting_서버가_적은_줄은_사본의_자리가_닿으면_치운다(t *testing.T) {
	l := waitingList(t)
	through := memory.Position{Epoch: "e-1", Seq: 105}
	q := l.add(t, update("l-000000000001", memA))
	must(t, l.MarkSent(q.Seq, through, nil))
	if got := l.line(t, q.Seq); got.State != StateSent || got.Through != through {
		t.Errorf("%s %+v", got.State, got.Through)
	}
	for _, c := range []struct {
		at       memory.Position
		caughtUp bool
		left     bool
	}{
		{memory.Position{Epoch: "e-1", Seq: 104}, true, true},
		{memory.Position{Epoch: "e-2", Seq: 500}, false, true}, // 처음부터 다시 받는 중
		{memory.Position{Epoch: "e-0", Seq: 500}, false, true},
		{memory.Position{Epoch: "e-1", Seq: 105}, false, false},
	} {
		_, err := l.Settle(c.at, c.caughtUp)
		must(t, err)
		if _, ok := l.get(t, q.Seq); ok != c.left {
			t.Errorf("%+v %v: 남음=%v", c.at, c.caughtUp, ok)
		}
	}
	reset := l.add(t, update("l-000000000002", memA))
	must(t, l.MarkSent(reset.Seq, through, nil))
	n, err := l.Settle(memory.Position{Epoch: "e-2", Seq: 1}, true)
	must(t, err)
	if _, ok := l.get(t, reset.Seq); ok || n != 1 {
		t.Errorf("다시 받은 뒤: %v %d", ok, n)
	}
}

// 서버가 처음부터 다시 시작한 뒤에 보낸 줄이다. 사본이 아직 그 전의 것이면 이 쓰기는 들어오지 않았다.
func TestWaiting_사본이_서버보다_뒤처져_있으면_보낸_줄을_치우지_않는다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA)) // At은 e-1이다
	must(t, l.MarkSent(q.Seq, memory.Position{Epoch: "e-2", Seq: 5}, nil))
	for _, c := range []struct {
		at   memory.Position
		left bool
	}{
		{memory.Position{Epoch: "e-1", Seq: 900}, true},
		{memory.Position{Epoch: "e-2", Seq: 4}, true},
		{memory.Position{Epoch: "e-3", Seq: 1}, false},
	} {
		_, err := l.Settle(c.at, true)
		must(t, err)
		if _, ok := l.get(t, q.Seq); ok != c.left {
			t.Errorf("%+v: 남음=%v", c.at, ok)
		}
	}
}

func TestWaiting_끝난_줄의_글은_답을_읽어_갈_10분만_키의_해시는_30일_지닌다(t *testing.T) {
	l := waitingList(t)
	keyed := func(op, key string) Queued {
		q := update(op, memA)
		q.Key, q.ArgsHash = key, "h"
		q.Seen = seen(memA, basis("바탕 글"))
		return l.add(t, q)
	}
	// 다른 프로세스가 보낸 줄: 주인이 답을 읽어 갈 동안 남는다.
	forOwner := keyed("l-000000000001", "k-1")
	must(t, l.MarkSent(forOwner.Seq, replicaAt, raw(`{"saved":1}`)))
	_, err := l.Settle(replicaAt, false)
	must(t, err)
	plain := l.add(t, update("l-000000000002", memA))
	must(t, l.Finish(plain.Seq, raw(`{"saved":2}`)))
	l.now = l.now.Add(9 * time.Minute)
	must(t, l.Prune())
	if got := l.line(t, forOwner.Seq); got.State != StateDone || string(got.Answer) != `{"saved":1}` || len(got.Request) == 0 {
		t.Errorf("9분: %+v", got)
	}
	l.line(t, plain.Seq)
	l.now = l.now.Add(2 * time.Minute)
	must(t, l.Prune())
	if _, ok := l.get(t, plain.Seq); ok {
		t.Error("키 없는 줄이 11분 뒤에 남았다")
	}
	blank := func(seq int64) {
		t.Helper()
		got := l.line(t, seq)
		if got.State != StateDone || got.Request != nil || got.Seen != nil || got.Answer != nil || got.Touches != nil || got.KeyHash == "" || got.ArgsHash != "h" {
			t.Errorf("글이 빈 줄이어야 한다: %+v", got)
		}
	}
	blank(forOwner.Seq)
	// 주인이 스스로 보낸 줄은 바로 비운다.
	own := keyed("l-000000000003", "k-3")
	must(t, l.Finish(own.Seq, nil))
	blank(own.Seq)
	// 주인이 답을 읽어 가면 바로 비운다.
	read := keyed("l-000000000004", "k-4")
	must(t, l.Finish(read.Seq, raw(`{}`)))
	must(t, l.Taken(read.Seq))
	blank(read.Seq)
	l.now = startOfWaiting.Add(30*24*time.Hour - time.Minute)
	must(t, l.Prune())
	l.line(t, forOwner.Seq)
	l.now = startOfWaiting.Add(31 * 24 * time.Hour)
	must(t, l.Prune())
	if _, ok := l.get(t, forOwner.Seq); ok {
		t.Error("키가 31일 뒤에 남았다")
	}
}

func TestWaiting_거절된_줄은_30일_뒤_없어지고_다음_넣기가_치운다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA))
	_, err := l.Refuse(q.Seq, "x")
	must(t, err)
	l.now = l.now.Add(30*24*time.Hour - time.Minute)
	l.add(t, update("l-000000000002", memB))
	l.line(t, q.Seq)
	l.now = l.now.Add(2 * time.Minute)
	l.add(t, update("l-000000000003", memB))
	if _, ok := l.get(t, q.Seq); ok {
		t.Error("30일 지난 거절된 줄이 남았다")
	}
}

func TestWaiting_같은_키는_줄_하나이고_인자가_다르면_충돌이다(t *testing.T) {
	l := waitingList(t)
	q := update("l-000000000001", memN)
	q.Key, q.ArgsHash, q.Answer = "secret-key", "h-1", raw(`{"id":"m-cccccccccccc"}`)
	first := l.add(t, q)
	if first.Key != "" || first.KeyHash != keyHash("secret-key") {
		t.Errorf("키: %q %q", first.Key, first.KeyHash)
	}
	got, ok, err := l.ByKey("d-1", "secret-key", "h-1")
	must(t, err)
	if !ok || got.Seq != first.Seq || string(got.Answer) != string(q.Answer) {
		t.Errorf("찾기: %v %+v", ok, got)
	}
	if _, _, err := l.ByKey("d-1", "secret-key", "h-2"); !errors.Is(err, memory.ErrIdempotencyConflict) {
		t.Errorf("다른 인자: %v", err)
	}
	for _, miss := range [][2]string{{"d-0", "secret-key"}, {"d-1", "other"}, {"d-1", ""}} {
		if _, ok, err := l.ByKey(miss[0], miss[1], "h-1"); ok || err != nil {
			t.Errorf("%v: %v %v", miss, ok, err)
		}
	}
	// 두 프로세스가 찾기와 넣기 사이에 겹쳐도 줄은 하나다.
	q.Op = "l-000000000002"
	again, err := l.Add(q, 10)
	must(t, err)
	if !again.Existing || again.Line.Seq != first.Seq {
		t.Errorf("다시 넣기: %+v", again)
	}
	q.ArgsHash = "h-2"
	if _, err := l.Add(q, 10); !errors.Is(err, memory.ErrIdempotencyConflict) {
		t.Errorf("다른 인자로 넣기: %v", err)
	}
	// 서버가 적지 않은 것은 키를 잡지 않는다.
	_, err = l.Refuse(first.Seq, "x")
	must(t, err)
	if _, ok, err := l.ByKey("d-1", "secret-key", "h-2"); ok || err != nil {
		t.Errorf("거절된 뒤: %v %v", ok, err)
	}
}

func inFiles(t *testing.T, d Dir, text string) []string {
	t.Helper()
	var found []string
	for _, p := range []string{d.WaitingDB(), d.WaitingDB() + "-wal", d.WaitingDB() + "-journal"} {
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		must(t, err)
		if bytes.Contains(b, []byte(text)) {
			found = append(found, p)
		}
	}
	return found
}

// secrets numbers the texts written into the list, so that each one can be looked for in the file.
type secrets []string

func (s *secrets) next() string {
	*s = append(*s, fmt.Sprintf("지워야 할 글 %03d.", len(*s)))
	return (*s)[len(*s)-1]
}

func (s secrets) gone(t *testing.T, d Dir) {
	t.Helper()
	for _, text := range s {
		if found := inFiles(t, d, text); found != nil {
			t.Errorf("%q가 남았다: %v", text, found)
		}
	}
}

func jsonText(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	return b
}

type obj = map[string]any

func TestWaiting_완전히_지운_기억이_주인인_줄은_없어지고_글은_바이트에도_없다(t *testing.T) {
	l := waitingList(t)
	other, err := l.dir.OpenWaiting() // 다른 프로세스가 열어 둔 채다
	must(t, err)
	defer other.Close()
	var s secrets
	long := func() string { return strings.Repeat(s.next()+" ", 500) } // 넘침 쪽까지 쓴다
	line := func(op, name string, args obj) Queued {
		q := update(op, memA, memB)
		q.Subject, q.Request = memA, jsonText(t, obj{"name": name, "args": args})
		q.Seen = map[string]memory.Basis{memA: {Content: memory.Content{Title: s.next(), Body: long(), Tags: []string{s.next()}}}}
		q.Mine = mine(memA, memory.Content{Body: long(), Aliases: []string{s.next()}})
		q.Answer = jsonText(t, obj{"title": s.next()})
		return l.add(t, q)
	}
	save := func(op string) Queued {
		return line(op, "memory_save", obj{"title": s.next(), "body": long(),
			"source": obj{"kind": "quote", "excerpt": s.next(), "excerpts": []any{s.next()}},
			"links":  []any{obj{"id": memB, "note": s.next()}}, "quote": s.next()})
	}
	gone := []Queued{
		save("l-000000000001"),
		line("l-000000000002", "memory_update", obj{"id": memA, "title": s.next(),
			"link": []any{obj{"id": memB, "note": s.next()}}, "unlink": []any{obj{"id": memB, "reason": s.next()}}}),
	}
	merged := update("l-000000000003", memA) // 새 저장이 있던 기억에 합쳐졌다
	merged.Memory, merged.Subject = memN, memA
	merged.Request = jsonText(t, obj{"name": "memory_save", "args": obj{"title": s.next(), "body": long()}})
	made := update("l-000000000004") // 그 기억을 만드는 저장이다
	made.Memory, made.Request = memA, jsonText(t, obj{"name": "memory_save", "args": obj{"title": s.next()}})
	refused := save("l-000000000005")
	_, err = l.Refuse(refused.Seq, s.next())
	must(t, err)
	gone = append(gone, l.add(t, merged), l.add(t, made), refused)

	keyed := save("l-000000000006")
	must(t, l.MarkSent(keyed.Seq, replicaAt, jsonText(t, obj{"title": s.next()})))
	done := update("l-000000000007", memA)
	done.Key, done.ArgsHash, done.Subject = "k-1", "h", memA
	done.Request = jsonText(t, obj{"name": "memory_save", "args": obj{"title": s.next()}})
	done = l.add(t, done)
	must(t, l.Finish(done.Seq, jsonText(t, obj{"title": s.next()})))
	must(t, l.AddNotice("refused", jsonText(t, obj{"memory": memA, "title": s.next()})))
	apart := l.add(t, update("l-000000000008", memB))
	rev, err := l.Rev()
	must(t, err)

	l.strip(t, memA)
	for _, q := range append(gone, keyed) {
		if got, ok := l.get(t, q.Seq); ok {
			t.Errorf("줄이 남았다: %d %s", got.Seq, got.State)
		}
	}
	// 키를 가진 끝난 줄은 글 없이 키만 남긴다. 30일 동안 글이 남지 않는다.
	if got := l.line(t, done.Seq); got.State != StateDone || got.Request != nil || got.Answer != nil || got.KeyHash == "" {
		t.Errorf("끝난 줄: %+v", got)
	}
	l.line(t, apart.Seq)
	s.gone(t, l.dir)
	if now, err := l.Rev(); err != nil || now <= rev {
		t.Errorf("rev %d -> %d %v", rev, now, err)
	}
	if n, err := l.TakeNotices(); err != nil || len(n) != 0 {
		t.Errorf("알림: %v %v", n, err)
	}
}

func TestWaiting_주인이_아닌_줄은_지운_기억의_바탕과_연결만_빠진다(t *testing.T) {
	l := waitingList(t)
	var s secrets
	keep := "남아야 할 글"
	withBoth := func(q Queued) Queued {
		q.Seen = map[string]memory.Basis{memA: basis(s.next()), memB: basis(keep)}
		q.Mine = map[string]memory.Content{memA: content(s.next()), memB: content(keep)}
		q.Answer = jsonText(t, obj{"title": s.next()})
		return l.add(t, q)
	}
	save := update("l-000000000001", memA, memB)
	save.Memory, save.Subject = memN, memN
	save.Request = jsonText(t, obj{"name": "memory_save", "args": obj{"title": keep, "body": keep,
		"links": []any{obj{"id": memA, "note": s.next()}, obj{"id": memB, "note": keep + " 연결"}}, "supersedes": []any{memA, memB}}})
	save = withBoth(save)
	change := update("l-000000000002", memA, memB)
	change.Subject = memB
	change.Request = jsonText(t, obj{"name": "memory_update", "args": obj{"id": memB, "title": keep,
		"link": []any{obj{"id": memA, "note": s.next()}}, "unlink": []any{obj{"id": memA, "reason": s.next()}, obj{"id": memN, "reason": keep}}}})
	change = withBoth(change)

	l.strip(t, memA)
	for _, q := range []Queued{save, change} {
		got := l.line(t, q.Seq)
		if _, ok := got.Seen[memA]; ok || got.Answer != nil || got.Turn != q.Turn+1 ||
			got.Seen[memB].Body != keep || got.Mine[memB].Body != keep || len(got.Mine) != 1 {
			t.Errorf("%d: %+v %+v %s", got.Seq, got.Seen, got.Mine, got.Answer)
		}
		if text := string(got.Request); strings.Contains(text, memA) || !strings.Contains(text, keep) {
			t.Errorf("요청: %s", text)
		}
	}
	if text := string(l.line(t, save.Seq).Request); !strings.Contains(text, keep+" 연결") || !strings.Contains(text, `"supersedes":["`+memB+`"]`) {
		t.Errorf("남길 연결과 대체: %s", text)
	}
	if text := string(l.line(t, change.Seq).Request); !strings.Contains(text, memN) {
		t.Errorf("남길 연결: %s", text)
	}
	s.gone(t, l.dir)
}

func TestWaiting_정리_줄은_만든_기억을_지우면_그_항목을_뺀다(t *testing.T) {
	l := waitingList(t)
	var s secrets
	made := func(kind, text, memoryID string) obj {
		return obj{"item": obj{"kind": kind, "title": text, "body": text, "memoryId": memB}, "memory": memoryID}
	}
	q := update("l-000000000001")
	q.Kind = KindLearn
	q.Request = jsonText(t, obj{"items": []any{
		made(memory.LearnAdd, s.next(), memA), made(memory.LearnSupersede, s.next(), memA),
		made(memory.LearnAdd, "다른 새 글", memN),
	}})
	q = l.add(t, q)
	l.strip(t, memA)
	s.gone(t, l.dir)
	if got := string(l.line(t, q.Seq).Request); !strings.Contains(got, "다른 새 글") {
		t.Errorf("다른 항목이 빠졌다: %s", got)
	}
}

// 결과를 새로 얻으며 합친 기억이 없어졌으면 그 줄의 기억은 새로 만드는 것이다.
func TestWaiting_다시_돌려_합치지_않게_된_저장은_옛_기억을_지워도_남는다(t *testing.T) {
	l := waitingList(t)
	q := edit("l-000000000001", s0, s1)
	q.Kind, q.Memory, q.Subject = KindTool, memN, memA
	q.Request = jsonText(t, obj{"title": "새 저장"})
	q = l.add(t, q)
	must(t, l.Replayed(q.Seq, Replay{Turn: q.Turn, At: q.At, Mine: mine(memN, content("새 저장"))}))
	if got := l.line(t, q.Seq).Subject; got != memN {
		t.Errorf("Subject=%q", got)
	}
	l.strip(t, memA)
	l.line(t, q.Seq)
}

func TestWaiting_지우기_전에_읽은_줄의_결과는_적지_않는다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memB))
	rev, err := l.Rev()
	must(t, err)
	l.strip(t, memA)
	if got, err := l.Rev(); err != nil || got <= rev {
		t.Errorf("rev %d -> %d (%v)", rev, got, err)
	}
	err = l.Replayed(q.Seq, Replay{Turn: q.Turn, At: q.At, Mine: mine(memA, content("지운 글"))})
	if !errors.Is(err, ErrTurned) {
		t.Errorf("err=%v", err)
	}
}

func TestWaiting_정리_줄은_지운_기억의_항목을_통째로_빼고_비면_없어진다(t *testing.T) {
	l := waitingList(t)
	var s secrets
	text := func() obj {
		return obj{"title": s.next(), "body": s.next(), "tags": []any{s.next()}, "aliases": []any{s.next()}, "note": s.next(), "topic": s.next()}
	}
	item := func(kind string, fields obj, more obj) any {
		fields["kind"] = kind
		for k, v := range more {
			fields[k] = v
		}
		return obj{"item": fields, "folder": "/tmp/x"}
	}
	gone := []any{
		item(memory.LearnEdit, text(), obj{"memoryId": memA}),
		item(memory.LearnRemove, text(), obj{"memoryId": memA}),
		item(memory.LearnPin, text(), obj{"memoryId": memA}),
		item(memory.LearnUnpin, text(), obj{"memoryId": memA}),
		item(memory.LearnTopic, text(), obj{"memoryId": memA}),
		item(memory.LearnMerge, text(), obj{"memoryId": memA, "absorb": []any{memB}}),
		item(memory.LearnMerge, text(), obj{"memoryId": memB, "absorb": []any{memN, memA}}),
		item(memory.LearnLink, text(), obj{"memoryId": memA, "otherId": memB}),
		item(memory.LearnLink, text(), obj{"memoryId": memB, "otherId": memA}),
		item(memory.LearnCorrection, obj{"host": "h", "session": "s", "quote": s.next(), "note": s.next()}, obj{"targetKind": memory.TargetKindMemory, "target": memA}),
	}
	kept := []any{
		item(memory.LearnSupersede, obj{"title": "새 기억의 글"}, obj{"memoryId": memA}),
		item(memory.LearnAdd, obj{"title": "더한 글"}, nil),
		item(memory.LearnEdit, obj{"title": "다른 기억의 글"}, obj{"memoryId": memB}),
		item(memory.LearnCorrection, obj{"title": "스킬의 교정"}, obj{"targetKind": memory.TargetKindSkill, "target": memA}),
	}
	batch := func(op string, items []any) Queued {
		q := update(op)
		q.Kind, q.Request = KindLearn, jsonText(t, obj{"run": "r-1", "items": items})
		return l.add(t, q)
	}
	mixed := batch("l-000000000001", append(slices.Clone(gone), kept...))
	all := batch("l-000000000002", []any{item(memory.LearnEdit, text(), obj{"memoryId": memA})})

	l.strip(t, memA)
	if _, ok := l.get(t, all.Seq); ok {
		t.Error("항목이 모두 빠진 줄이 남았다")
	}
	var got struct {
		Run   string
		Items []struct{ Item memory.LearnItem }
	}
	must(t, json.Unmarshal(l.line(t, mixed.Seq).Request, &got))
	var titles []string
	for _, it := range got.Items {
		titles = append(titles, it.Item.Title)
	}
	if got.Run != "r-1" || !slices.Equal(titles, []string{"새 기억의 글", "더한 글", "다른 기억의 글", "스킬의 교정"}) {
		t.Errorf("남은 항목: %q %q", got.Run, titles)
	}
	s.gone(t, l.dir)
}

func TestWaiting_다른_프로세스가_읽는_중이면_글이_남았을_수_있다고_알린다(t *testing.T) {
	l := waitingList(t)
	q := update("l-000000000001", memA)
	q.Subject = memA
	l.add(t, q)
	l.add(t, update("l-000000000002", memB))
	other, err := l.dir.OpenWaiting()
	must(t, err)
	defer other.Close()
	rows, err := other.db.Query(`SELECT seq FROM writes`)
	must(t, err)
	rows.Next()
	if _, _, err := stripOne(l.WaitingList, memA); !errors.Is(err, ErrStripBusy) {
		t.Errorf("읽는 중: %v", err)
	}
	must(t, rows.Close())
	l.strip(t, memA)
}

func TestWaiting_알림은_한_번만_읽는다(t *testing.T) {
	l := waitingList(t)
	must(t, l.AddNotice("refused", raw(`{"seq":4}`)))
	must(t, l.AddNotice("core_full", nil))
	got, err := l.TakeNotices()
	must(t, err)
	if len(got) != 2 || got[0].Kind != "refused" || string(got[0].Args) != `{"seq":4}` || got[0].At != l.now.UnixMilli() || got[1].Kind != "core_full" {
		t.Errorf("%+v", got)
	}
	if again, err := l.TakeNotices(); err != nil || len(again) != 0 {
		t.Errorf("다시: %v %v", again, err)
	}
	// 알린 것은 30일 뒤 지운다. 알리지 않은 것은 남는다.
	count := func() (n int) {
		must(t, l.db.QueryRow(`SELECT count(*) FROM notices`).Scan(&n))
		return n
	}
	must(t, l.AddNotice("untold", nil))
	l.now = l.now.Add(30*24*time.Hour - time.Minute)
	must(t, l.Prune())
	if n := count(); n != 3 {
		t.Errorf("30일 전: %d", n)
	}
	l.now = l.now.Add(2 * time.Minute)
	must(t, l.Prune())
	if n := count(); n != 1 {
		t.Errorf("30일 뒤: %d", n)
	}
}

func TestWaiting_meta와_rev와_세기(t *testing.T) {
	l := waitingList(t)
	if v, err := l.Meta(MetaAway); err != nil || v != "" {
		t.Errorf("없는 값: %q %v", v, err)
	}
	must(t, l.SetMeta(MetaAway, "1"))
	must(t, l.SetMeta(MetaEarly, `["f-1"]`))
	must(t, l.SetMeta(MetaAway, "2"))
	if v, _ := l.Meta(MetaAway); v != "2" {
		t.Errorf("away_at %q", v)
	}
	must(t, l.SetMeta(MetaEarly, ""))
	if v, _ := l.Meta(MetaEarly); v != "" {
		t.Errorf("early %q", v)
	}

	rev := func() int64 {
		t.Helper()
		v, err := l.Rev()
		must(t, err)
		return v
	}
	start := rev()
	old := update("l-000000000001", memA)
	old.MadeAt = 1000
	added, err := l.Add(old, 10)
	must(t, err)
	if added.Rev != start+1 || rev() != added.Rev {
		t.Errorf("넣은 뒤 rev %d %d", added.Rev, rev())
	}
	newer := l.add(t, update("l-000000000002", memB))
	gone := l.add(t, update("l-000000000003", memN))
	_, err = l.Refuse(gone.Seq, "x")
	must(t, err)
	c, err := l.Count("d-1")
	must(t, err)
	if c != (Counts{Waiting: 2, Refused: 1, Oldest: 1000}) {
		t.Errorf("세기 %+v", c)
	}
	if c, err := l.Count("d-0"); err != nil || c != (Counts{}) {
		t.Errorf("다른 연결 %+v %v", c, err)
	}
	// 돌릴 줄이 바뀌면 rev가 오르고, 보낸 기록만으로는 오르지 않는다.
	before := rev()
	must(t, l.Tried(newer.Seq, "x", false))
	must(t, l.MarkSent(newer.Seq, replicaAt, nil))
	if rev() != before {
		t.Errorf("보낸 기록에 rev가 올랐다")
	}
	must(t, l.Finish(newer.Seq, nil))
	if rev() <= before {
		t.Errorf("줄을 지웠는데 rev가 그대로다")
	}
}

func TestWaiting_없거나_상태가_다른_줄은_바꾸지_않는다(t *testing.T) {
	l := waitingList(t)
	q := l.add(t, update("l-000000000001", memA))
	_, err := l.Refuse(q.Seq, "x")
	must(t, err)
	for name, err := range map[string]error{
		"sent":     l.MarkSent(q.Seq, replicaAt, nil),
		"finish":   l.Finish(q.Seq, nil),
		"tried":    l.Tried(q.Seq, "y", false),
		"replayed": l.Replayed(99, Replay{}),
		"taken":    l.Taken(99),
	} {
		if !errors.Is(err, ErrNotWaiting) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := l.Refuse(q.Seq, "y"); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("두 번 거절: %v", err)
	}
}

func TestWaiting_여러_프로세스가_처음_파일을_함께_만들어도_모두_넣는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for range 10 {
		d := Dir(t.TempDir())
		var wg sync.WaitGroup
		for n := range 4 {
			wg.Go(func() {
				w, err := d.OpenWaiting()
				if err != nil {
					t.Error(err)
					return
				}
				defer w.Close()
				if _, err := w.Add(update(fmt.Sprintf("l-%012d", n), memA), 10); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
}

// 하나라도 적히면 모든 줄에서 글을 빼는 일이 그 줄에서 막힌다.
func TestWaiting_JSON이_아닌_글은_넣지_않는다(t *testing.T) {
	l := waitingList(t)
	bad := update("l-000000000001", memA)
	bad.Request = raw(`{"name":`)
	if _, err := l.Add(bad, 10); err == nil {
		t.Error("깨진 요청을 넣었다")
	}
	if all, err := l.List("d-1", StateWaiting); err != nil || len(all) != 0 {
		t.Errorf("%v %v", all, err)
	}
}
