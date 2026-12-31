package cloud

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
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

// basis is the content of a memory as a row keeps it.
func basis(text string) json.RawMessage { return raw(fmt.Sprintf(`{"body":%q}`, text)) }

func update(op string, touches ...string) Queued {
	return Queued{Op: op, Device: "d-1", Kind: KindTool, Request: raw(`{"name":"memory_update","args":{}}`),
		MadeAt: startOfWaiting.UnixMilli(), At: replicaAt, Touches: touches}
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
	for pragma, want := range map[string]int{"synchronous": 2, "secure_delete": 1, "busy_timeout": 2000} {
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

func TestWaiting_세션_되돌리기는_모든_줄과_겹친다(t *testing.T) {
	l := waitingList(t)
	a := l.add(t, update("l-000000000001", memA))
	all := l.add(t, update("l-000000000002", TouchesAll))
	b := l.add(t, update("l-000000000003", memB))
	if got := l.next(t, a.Seq); got != "" {
		t.Errorf("되돌리기가 앞을 앞지르거나 뒤가 되돌리기를 앞질렀다: %s", got)
	}
	must(t, l.MarkSent(a.Seq, replicaAt, nil))
	if got := l.next(t); got != all.Op {
		t.Errorf("앞이 나간 뒤: %s", got)
	}
	if got := l.next(t, all.Seq); got != "" {
		t.Errorf("되돌리기 뒤의 줄이 앞질렀다: %s", got)
	}
	must(t, l.MarkSent(all.Seq, replicaAt, nil))
	if got := l.next(t); got != b.Op {
		t.Errorf("되돌리기가 나간 뒤: %s", got)
	}
}

func TestWaiting_정리의_줄은_도구의_줄이_모두_나간_뒤에_차례로_나간다(t *testing.T) {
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
		t.Errorf("도구의 줄이 남았는데 정리가 나갔다: %s", got)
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

func TestWaiting_거절된_새_기억을_다루는_뒤의_줄은_함께_거절된다(t *testing.T) {
	l := waitingList(t)
	save := update("l-000000000001", memN)
	save.Memory = memN
	save = l.add(t, save)
	link := update("l-000000000002", memN, memA)
	link.Seen, link.Mine = map[string]json.RawMessage{memA: basis("A0")}, map[string]json.RawMessage{memA: basis("A1")}
	link = l.add(t, link)
	// 함께 거절된 줄이 고친 기억 위의 줄은 그 줄의 바탕을 물려받는다.
	onA := update("l-000000000003", memA)
	onA.Seen, onA.Mine = map[string]json.RawMessage{memA: basis("A1")}, map[string]json.RawMessage{memA: basis("A2")}
	onA = l.add(t, onA)
	apart := l.add(t, update("l-000000000004", memB))

	also, err := l.Refuse(save.Seq, "본문이 너무 깁니다")
	must(t, err)
	if !slices.Equal(also, []int64{link.Seq}) {
		t.Errorf("함께 거절된 줄: %v", also)
	}
	for _, seq := range []int64{save.Seq, link.Seq} {
		if q := l.line(t, seq); q.State != StateRefused || q.Why != "본문이 너무 깁니다" || q.EndedAt != l.now.UnixMilli() {
			t.Errorf("%d: %s %q %d", seq, q.State, q.Why, q.EndedAt)
		}
	}
	if q := l.line(t, onA.Seq); q.State != StateWaiting || string(q.Seen[memA]) != string(basis("A0")) || q.Mine != nil {
		t.Errorf("이어 고친 줄: %s %s %s", q.State, q.Seen[memA], q.Mine[memA])
	}
	if q := l.line(t, apart.Seq); q.State != StateWaiting {
		t.Errorf("다른 기억의 줄: %s", q.State)
	}
}

func TestWaiting_거절된_고침_위의_줄은_바탕을_물려받고_결과를_비운다(t *testing.T) {
	l := waitingList(t)
	edit := func(op, seen, mine string, touches ...string) Queued {
		q := update(op, touches...)
		q.Seen, q.Mine = map[string]json.RawMessage{}, map[string]json.RawMessage{}
		for _, id := range touches {
			q.Seen[id], q.Mine[id] = basis(seen+id), basis(mine+id)
		}
		return q
	}
	before := l.add(t, edit("l-000000000001", "B", "C", memA))
	refused := l.add(t, edit("l-000000000002", "0", "1", memA))
	second := l.add(t, edit("l-000000000003", "1", "2", memA, memB))
	third := l.add(t, edit("l-000000000004", "2", "3", memA))
	apart := l.add(t, edit("l-000000000005", "0", "1", memN))
	made := second.MadeAt

	also, err := l.Refuse(refused.Seq, "비밀 값")
	must(t, err)
	if len(also) != 0 {
		t.Errorf("함께 거절됨: %v", also)
	}
	for _, seq := range []int64{second.Seq, third.Seq} {
		q := l.line(t, seq)
		if string(q.Seen[memA]) != string(basis("0"+memA)) || q.Mine != nil || q.State != StateWaiting || q.MadeAt != made || q.At != replicaAt {
			t.Errorf("%d: %s mine=%v", seq, q.Seen[memA], q.Mine)
		}
	}
	if q := l.line(t, second.Seq); string(q.Seen[memB]) != string(basis("1"+memB)) {
		t.Errorf("거절된 줄이 다루지 않은 기억의 바탕이 바뀌었다: %s", q.Seen[memB])
	}
	for _, seq := range []int64{before.Seq, apart.Seq} {
		if q := l.line(t, seq); len(q.Mine) != 1 {
			t.Errorf("%d: 앞의 줄이나 다른 기억의 줄이 바뀌었다: %v", seq, q.Mine)
		}
	}
}

func TestWaiting_바로_보낸_쓰기의_거절은_줄을_지우고_똑같이_번진다(t *testing.T) {
	l := waitingList(t)
	sent := update("l-000000000001", memA)
	sent.Seen = map[string]json.RawMessage{memA: basis("0")}
	sent = l.add(t, sent)
	later := update("l-000000000002", memA)
	later.Seen, later.Mine = map[string]json.RawMessage{memA: basis("1")}, map[string]json.RawMessage{memA: basis("2")}
	later = l.add(t, later)
	_, err := l.Drop(sent.Seq, "용량")
	must(t, err)
	if _, ok := l.get(t, sent.Seq); ok {
		t.Error("줄이 남았다")
	}
	if q := l.line(t, later.Seq); string(q.Seen[memA]) != string(basis("0")) || q.Mine != nil {
		t.Errorf("뒤의 줄: %s %v", q.Seen[memA], q.Mine)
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
	q.Seen = map[string]json.RawMessage{memA: basis("처음")}
	q = l.add(t, q)
	before := l.line(t, q.Seq)

	must(t, l.Replayed(q.Seq, Replay{At: replicaAt, Seen: map[string]json.RawMessage{memA: basis("다시"), memB: basis("B")},
		Mine: map[string]json.RawMessage{memA: basis("결과")}, Touches: []string{memB, memA}, Answer: raw(`{"ok":true}`)}))
	got := l.line(t, q.Seq)
	if string(got.Seen[memA]) != string(basis("처음")) || string(got.Seen[memB]) != string(basis("B")) ||
		string(got.Mine[memA]) != string(basis("결과")) || !slices.Equal(got.Touches, []string{memA, memB}) || string(got.Answer) != `{"ok":true}` {
		t.Errorf("같은 자리: %s %s %v %s", got.Seen[memA], got.Seen[memB], got.Touches, got.Answer)
	}
	// 사본이 나아간 뒤에는 바탕을 더하지 않는다. 그때 갖고 있던 것이 아니다.
	later := memory.Position{Epoch: replicaAt.Epoch, Seq: replicaAt.Seq + 1}
	must(t, l.Replayed(q.Seq, Replay{At: later, Seen: map[string]json.RawMessage{memN: basis("N")}, Touches: []string{memN}}))
	got = l.line(t, q.Seq)
	if _, ok := got.Seen[memN]; ok || got.At != before.At || got.MadeAt != before.MadeAt || !slices.Contains(got.Touches, memN) {
		t.Errorf("다른 자리: %v %+v %d", got.Seen, got.At, got.MadeAt)
	}
	must(t, l.MarkSent(q.Seq, replicaAt, nil))
	if err := l.Replayed(q.Seq, Replay{At: replicaAt}); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("서버가 적은 줄: %v", err)
	}
}

func TestWaiting_1000건을_넘으면_넣지_않고_앞의_것은_그대로다(t *testing.T) {
	l := waitingList(t)
	for i := range MaxWaiting {
		l.add(t, update(fmt.Sprintf("l-%012d", i), memA))
	}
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
	large := func(size int) map[string]json.RawMessage {
		return map[string]json.RawMessage{memA: raw(`"` + strings.Repeat("b", size) + `"`)}
	}
	for name, with := range map[string]func(*Queued){
		"바탕": func(q *Queued) { q.Seen = large(1 << 20) },
		"결과": func(q *Queued) { q.Mine = large(1 << 20) },
	} {
		q := big(49, 200)
		with(&q)
		if _, err := l.Add(q, 200); !errors.Is(err, ErrWaitingFull) {
			t.Errorf("새 줄의 %s까지 50MB 넘음: %v", name, err)
		}
	}
	half := big(49, 1<<19)
	half.Seen = large(1<<19 - 100)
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

func TestWaiting_끝난_줄의_글은_답을_읽어_갈_10분만_키의_해시는_30일_지닌다(t *testing.T) {
	l := waitingList(t)
	keyed := func(op, key string) Queued {
		q := update(op, memA)
		q.Key, q.ArgsHash = key, "h"
		q.Seen = map[string]json.RawMessage{memA: basis("바탕 글")}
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
	b, err := os.ReadFile(l.dir.WaitingDB() + "-wal")
	must(t, err)
	if bytes.Contains(b, []byte("secret-key")) {
		t.Error("키가 파일에 있다")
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

func TestWaiting_완전히_지운_기억만_다루는_줄은_없어지고_글은_바이트에도_없다(t *testing.T) {
	l := waitingList(t)
	other, err := l.dir.OpenWaiting() // 다른 프로세스가 열어 둔 채다
	must(t, err)
	defer other.Close()
	secret := "지워야 할 글"
	long := strings.Repeat(secret+" ", 2000) // 넘침 쪽까지 쓴다
	edit := func(op string) Queued {
		q := update(op, memA)
		q.Request = raw(fmt.Sprintf(`{"name":"memory_update","args":{"id":%q,"title":%q,"body":%q}}`, memA, secret, long))
		q.Seen, q.Mine = map[string]json.RawMessage{memA: basis(long)}, map[string]json.RawMessage{memA: basis(long)}
		q.Answer = raw(fmt.Sprintf(`{"title":%q}`, secret))
		return l.add(t, q)
	}
	waiting := edit("l-000000000001")
	refused := edit("l-000000000002")
	_, err = l.Refuse(refused.Seq, secret)
	must(t, err)
	save := update("l-000000000003")
	save.Memory, save.Request = memA, raw(fmt.Sprintf(`{"name":"memory_save","args":{"title":%q,"body":"b"}}`, secret))
	save = l.add(t, save)
	gone := edit("l-000000000004")
	must(t, l.Finish(gone.Seq, nil))
	must(t, l.AddNotice("refused", raw(fmt.Sprintf(`{"memory":%q,"title":%q}`, memA, secret))))
	apart := l.add(t, update("l-000000000005", memB))
	rev, err := l.Rev()
	must(t, err)

	must(t, l.Strip(memA))
	for _, seq := range []int64{waiting.Seq, refused.Seq, save.Seq} {
		if q, ok := l.get(t, seq); ok {
			t.Errorf("줄이 남았다: %+v", q)
		}
	}
	l.line(t, apart.Seq)
	if found := inFiles(t, l.dir, secret); found != nil {
		t.Errorf("글이 남았다: %v", found)
	}
	if now, err := l.Rev(); err != nil || now <= rev {
		t.Errorf("rev %d -> %d %v", rev, now, err)
	}
	if n, err := l.TakeNotices(); err != nil || len(n) != 0 {
		t.Errorf("알림: %v %v", n, err)
	}
}

func TestWaiting_다른_기억도_다루는_줄은_지운_기억의_글만_뺀다(t *testing.T) {
	l := waitingList(t)
	secret, keep := "지워야 할 글", "남아야 할 글"
	edit := update("l-000000000001", memA, memB)
	edit.Request = raw(fmt.Sprintf(`{"name":"memory_update","args":{"id":%q,"title":%q,"body":%q,"links":[{"id":%q,"note":%q}]}}`, memA, secret, secret, memB, keep))
	edit.Seen = map[string]json.RawMessage{memA: basis(secret), memB: basis(keep)}
	edit.Mine = map[string]json.RawMessage{memA: basis(secret), memB: basis(keep)}
	edit.Answer = raw(fmt.Sprintf(`{"title":%q}`, secret))
	edit = l.add(t, edit)
	// 지운 기억을 지목한 새 저장의 글은 새 기억의 것이다. 바로 보낸 줄이라 새 기억은 아직 다루는 목록에 없다.
	save := update("l-000000000002", memA)
	save.Memory, save.Request = memN, raw(fmt.Sprintf(`{"name":"memory_save","args":{"title":%q,"body":%q,"supersedes":[%q]}}`, keep, keep, memA))
	save = l.add(t, save)
	learn := update("l-000000000003")
	learn.Kind = KindLearn
	learn.Request = raw(fmt.Sprintf(`{"items":[{"item":{"kind":"merge","memoryId":%q,"absorb":[%q],"body":%q}},{"item":{"kind":"add","title":%q}}]}`, memB, memA, secret, keep))
	learn = l.add(t, learn)

	must(t, l.Strip(memA))
	got := l.line(t, edit.Seq)
	if _, ok := got.Seen[memA]; ok || got.Mine[memA] != nil || got.Answer != nil ||
		string(got.Seen[memB]) != string(basis(keep)) || string(got.Mine[memB]) != string(basis(keep)) {
		t.Errorf("바탕과 결과: %v %v %s", got.Seen, got.Mine, got.Answer)
	}
	if s := string(got.Request); strings.Contains(s, secret) || !strings.Contains(s, keep) || !strings.Contains(s, memA) {
		t.Errorf("요청: %s", s)
	}
	if s := string(l.line(t, save.Seq).Request); !strings.Contains(s, keep) {
		t.Errorf("새 저장의 글이 빠졌다: %s", s)
	}
	if s := string(l.line(t, learn.Seq).Request); strings.Contains(s, secret) || !strings.Contains(s, keep) {
		t.Errorf("정리: %s", s)
	}
	if found := inFiles(t, l.dir, secret); found != nil {
		t.Errorf("글이 남았다: %v", found)
	}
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
	bad = update("l-000000000001", memA)
	bad.Seen = map[string]json.RawMessage{memA: raw(`{`)}
	if _, err := l.Add(bad, 10); err == nil {
		t.Error("깨진 바탕을 넣었다")
	}
	if all, err := l.List("d-1", StateWaiting); err != nil || len(all) != 0 {
		t.Errorf("%v %v", all, err)
	}
}
