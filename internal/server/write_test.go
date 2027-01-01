package server

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// computer는 끊긴 동안 쓰는 컴퓨터다. 본 것(seen)은 마지막으로 이어졌을 때의 서버의 사본이고, 쓰기는 거기서 먼저 돌려 바탕과 결과를
// 얻는다. skew는 이 컴퓨터의 시계가 서버보다 빠른 만큼이다.
type computer struct {
	w     *web
	user  User
	token string
	dev   Device
	skew  time.Duration
	seen  string
	n     int
}

func (w *web) computer(name string) *computer {
	w.t.Helper()
	token, u, d := w.deviceOf(name)
	return &computer{w: w, user: u, token: token, dev: d}
}

func (c *computer) clock() int64 { return c.w.clock.t.Add(c.skew).UnixMilli() }

// sync는 지금 서버에 있는 것을 다 받는다.
func (c *computer) sync() {
	c.w.t.Helper()
	c.w.server.Wait()
	c.seen = filepath.Join(c.w.t.TempDir(), "seen.db")
	if err := c.w.server.spaces.maintain(c.user.Space, func(st *memory.Store) error {
		_, err := st.DB().Exec(`VACUUM INTO ?`, c.seen)
		return err
	}); err != nil {
		c.w.t.Fatal(err)
	}
}

// make는 지금 쓴 쓰기다. 본 것 위에 적어 다음 쓰기가 그 뒤에 이어진다.
func (c *computer) make(name string, args map[string]any) cloudapi.WriteIn {
	testtier.Heavy(c.w.t, "SQLite")
	c.w.t.Helper()
	call := callBody(c.w.t, name, args)
	req, herr := host.Decode(call.Request)
	if herr != nil {
		c.w.t.Fatal(herr)
	}
	st, err := memory.Open(c.seen)
	if err != nil {
		c.w.t.Fatal(err)
	}
	defer st.Close()
	named, err := mcpserver.NewTools(st, mcpserver.Options{}).Named(name, req.Args)
	if err != nil {
		c.w.t.Fatal(err)
	}
	o := host.DeviceOptions(c.dev.ID, true)
	o.At = c.w.clock.t.UnixMilli()
	o.Late = &memory.Late{Op: memory.NewID("l-"), Memory: memory.NewID("m-"), First: true, Named: named}
	svc := host.New(host.Setup{DB: c.seen, Now: c.w.clock.now})
	defer svc.Wait()
	if _, herr := svc.Do(host.OpCall, req, o); herr != nil {
		c.w.t.Fatalf("%s: %+v", name, herr)
	}
	return cloudapi.WriteIn{Request: call.Request, Person: true, Op: o.Late.Op, Memory: o.Late.Memory, MadeAt: c.clock(),
		Seen: o.Late.Seen, Mine: o.Late.Mine, Undoes: o.Late.Undone}
}

// send는 지금 보내 took 뒤에 닿는 쓰기의 답이다.
func (c *computer) send(in cloudapi.WriteIn, took time.Duration) cloudapi.WriteOut {
	c.w.t.Helper()
	in.SentAt = c.clock()
	c.w.clock.t = c.w.clock.t.Add(took)
	var out cloudapi.WriteOut
	if st, code := c.w.do("POST", cloudapi.PathWrite, c.token, in, &out); st != 200 {
		c.w.t.Fatal(st, code)
	}
	return out
}

func (c *computer) sent(in cloudapi.WriteIn, outcome string) cloudapi.WriteOut {
	c.w.t.Helper()
	out := c.send(in, time.Second)
	if out.Outcome != outcome || out.Error != nil || out.Retry || out.Why != "" {
		c.w.t.Fatalf("답 %q %v %q %+v, 바랐던 것 %q", out.Outcome, out.Retry, out.Why, out.Error, outcome)
	}
	return out
}

func (w *web) later(d time.Duration) { w.clock.t = w.clock.t.Add(d) }

// madeID는 쓰기가 만든 기억이다.
func madeID(t *testing.T, out cloudapi.WriteOut) string {
	t.Helper()
	var res struct {
		Result struct{ Memory struct{ ID string } }
	}
	if err := json.Unmarshal(out.Result, &res); err != nil || res.Result.Memory.ID == "" {
		t.Fatalf("%v: %s", err, out.Result)
	}
	return res.Result.Memory.ID
}

func rule(title, body, topic string) map[string]any {
	return map[string]any{"kind": "rule", "title": title, "body": body, "topic": topic, "appliesTo": "user",
		"source": map[string]any{"kind": "quote", "excerpt": body}}
}

func edit(id, body string) map[string]any {
	return map[string]any{"id": id, "body": body, "source": map[string]any{"kind": "quote", "excerpt": body}}
}

func removal(id string) map[string]any { return map[string]any{"id": id, "action": "remove"} }

func (w *web) lines(u User) (out []memory.LedgerEntry) {
	w.t.Helper()
	w.store(u, func(st *memory.Store) (err error) { out, err = st.Ledger(memory.LedgerFilter{Limit: 1000}); return err })
	return out
}

// 기억은 쓴 때를, 원장은 닿은 때를 갖는다.
func TestWrite_늦게_온_저장이_쓴_때로_적히고_원장에는_온_때가_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	c.sync()
	made := w.clock.t
	in := c.make("memory_save", rule("규칙", "본문", "주제"))
	w.later(time.Hour)
	out := c.sent(in, memory.LateApplied)
	if id := madeID(t, out); id != in.Memory {
		t.Errorf("기억의 id %s, 바랐던 것 %s", id, in.Memory)
	}
	m := w.memory(c.user, in.Memory)
	if want := made.Add(time.Second).UnixMilli(); m.CreatedAt != want || m.UpdatedAt != want { // 전송에 걸린 1초가 든다
		t.Errorf("만든 때 %d, 고친 때 %d, 바랐던 것 %d", m.CreatedAt, m.UpdatedAt, want)
	}
	e := w.lines(c.user)[0]
	if e.ID != in.Op || e.At != w.clock.t.UnixMilli() || e.Connection != memory.DeviceConnection(c.dev.ID) || e.Actor != memory.ActorUser {
		t.Errorf("원장 %+v", e)
	}
	if out.Changes == nil || out.Through.Seq != out.Changes.Next || out.Through.Epoch != out.Changes.Epoch {
		t.Errorf("닿을 곳 %+v, 바뀐 것 %+v", out.Through, out.Changes)
	}
	in = c.make("memory_save", note("AI가 배운 것", "user"))
	in.Person = false
	c.sent(in, memory.LateApplied)
	if e := w.lines(c.user)[0]; e.Actor != memory.ActorAI {
		t.Errorf("AI가 쓴 것의 원장 %+v", e)
	}
}

// 답이 오지 않은 쓰기를 컴퓨터는 다시 보낸다.
func TestWrite_다시_보낸_쓰기는_한_번만_적용된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, x := range map[string]struct {
		tool string
		args func(id, ledger string) map[string]any
		then func(other *computer, id string) // 끊긴 동안 다른 컴퓨터가 한 일
		want string
		keep bool // 완전히 지울 것이 새 기억이다
	}{
		"저장":   {"memory_save", func(string, string) map[string]any { return rule("새 규칙", "새 글", "새 주제") }, nil, memory.LateApplied, true},
		"고침":   {"memory_update", func(id, _ string) map[string]any { return edit(id, "고친 글") }, nil, memory.LateApplied, false},
		"치움":   {"memory_update", func(id, _ string) map[string]any { return removal(id) }, nil, memory.LateApplied, false},
		"되돌리기": {"memory_revert", func(_, ledger string) map[string]any { return map[string]any{"change": ledger} }, nil, memory.LateApplied, false},
		"밀린 치움": {"memory_update", func(id, _ string) map[string]any { return removal(id) }, func(other *computer, id string) {
			other.sent(other.make("memory_update", edit(id, "나중에 남이 고친 글")), memory.LateApplied)
		}, memory.LateApplied, false},
		"버려진 고침": {"memory_update", func(id, _ string) map[string]any { return edit(id, "지운 기억을 고친 글") }, func(other *computer, id string) {
			if st, code := other.w.do("POST", cloudapi.PathForget, other.token, cloudapi.ForgetIn{IDs: []string{id}}, nil); st != 200 {
				other.w.t.Fatal(st, code)
			}
		}, memory.LateDropped, false},
		"갈라진 고침": {"memory_update", func(id, _ string) map[string]any { return edit(id, "먼저 고친 글") }, func(other *computer, id string) {
			other.sent(other.make("memory_update", edit(id, "나중에 남이 고친 글")), memory.LateApplied)
		}, memory.LateSplit, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c, other := w.computer("하영"), w.computer("하영")
			id, _ := w.save(c.token, "규칙", "주제")
			w.later(time.Minute)
			w.call(c.token, "memory_update", edit(id, "두 번째 글"), memory.Position{})
			ledger := w.lines(c.user)[0].ID
			w.later(time.Minute)
			c.sync()
			other.sync()
			in := c.make(x.tool, x.args(id, ledger))
			w.later(time.Minute)
			if x.then != nil {
				x.then(other, id)
			}
			w.later(time.Minute)
			first := c.sent(in, x.want)
			w.server.Wait()
			before := w.memoryRows(c.user)
			w.later(time.Minute)
			again := c.sent(in, memory.LateAlready)
			w.server.Wait()
			sameRows(t, "다시 보냄", before, w.memoryRows(c.user))
			if !slices.Equal(again.Notes, first.Notes) || again.Through.Seq < first.Through.Seq || again.Result == nil {
				t.Errorf("다시 온 답 %+v, 처음 %+v", again, first)
			}
			// 같은 op면 요청이 달라도 같은 쓰기다
			changed := in
			changed.Request = callBody(t, "memory_save", rule("다른 것", "다른 글", "다른 주제")).Request
			c.sent(changed, memory.LateAlready)
			w.server.Wait()
			sameRows(t, "같은 op의 다른 요청", before, w.memoryRows(c.user))
			// 완전히 지운 뒤에도 끝난 것이고, 지운 것은 돌아오지 않는다
			gone := id
			if x.keep {
				gone = in.Memory
			}
			if x.want == memory.LateDropped { // 이미 지웠다
				if len(first.Notes) != 1 || first.Notes[0] != (memory.LateNote{Kind: "forgotten", Memory: id}) {
					t.Errorf("알림 %+v", first.Notes)
				}
				return
			}
			if st, code := w.do("POST", cloudapi.PathForget, c.token, cloudapi.ForgetIn{IDs: []string{gone}}, nil); st != 200 {
				t.Fatal(st, code)
			}
			w.server.Wait()
			before = w.memoryRows(c.user)
			c.sent(in, memory.LateAlready)
			w.server.Wait()
			sameRows(t, "지운 뒤", before, w.memoryRows(c.user))
		})
	}
}

func TestWrite_결과_없이_갈라지면_unseen이고_결과를_실으면_같은_op로_합친다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c, other := w.computer("하영"), w.computer("하영")
	id, _ := w.save(c.token, "규칙", "주제")
	w.later(time.Minute)
	c.sync()
	other.sync()
	in := c.make("memory_update", edit(id, "내가 고친 글"))
	w.later(time.Minute)
	other.sent(other.make("memory_update", edit(id, "남이 고친 글")), memory.LateApplied)
	w.later(time.Minute)
	bare := in
	bare.Mine = nil
	w.server.Wait()
	before := w.memoryRows(c.user)
	for range 2 {
		out := c.sent(bare, memory.LateUnseen)
		if out.Result != nil || out.Through != (memory.Position{}) || len(out.Notes) != 0 || out.Changes == nil {
			t.Errorf("답 %+v", out)
		}
	}
	w.server.Wait()
	sameRows(t, "unseen", before, w.memoryRows(c.user))
	c.sent(in, memory.LateSplit)
	c.sent(bare, memory.LateAlready)
}

// 두 컴퓨터의 고침이 어느 차례로 닿아도 나중에 쓴 글이 현재값이고, 진 글은 이력과 표시에 남는다.
func TestWrite_두_컴퓨터가_다르게_고친_것은_닿은_차례와_상관없이_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, lateFirst := range map[string]bool{"쓴 차례": false, "거꾸로": true} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			a, b := w.computer("하영"), w.computer("하영")
			id, _ := w.save(a.token, "규칙", "주제")
			w.later(time.Minute)
			a.sync()
			b.sync()
			early := a.make("memory_update", edit(id, "먼저 쓴 글"))
			w.later(time.Minute)
			late := b.make("memory_update", edit(id, "나중에 쓴 글"))
			w.later(time.Hour)
			var second cloudapi.WriteOut
			if lateFirst {
				b.sent(late, memory.LateApplied)
				second = a.sent(early, memory.LateSplit)
			} else {
				a.sent(early, memory.LateApplied)
				second = b.sent(late, memory.LateSplit)
			}
			if got := w.memory(a.user, id).Body; got != "나중에 쓴 글" {
				t.Errorf("현재값 %q", got)
			}
			// 받는 컴퓨터에도 표시와 진 글이 온다
			replica, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer replica.Close()
			if err := replica.ApplyChanges(*second.Changes); err != nil {
				t.Fatal(err)
			}
			if marks, err := replica.OpenSplits([]string{id}); err != nil || len(marks[id]) != 1 || marks[id][0].Lost.Body != "먼저 쓴 글" {
				t.Errorf("표시 %+v %v", marks, err)
			}
		})
	}
}

// 표시를 보고 고친 것만 그 표시를 닫는다.
func TestWrite_본_표시는_고침이_닫고_보지_못한_표시는_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	a, b := w.computer("하영"), w.computer("하영")
	id, _ := w.save(a.token, "규칙", "주제")
	w.later(time.Minute)
	a.sync()
	b.sync()
	early := a.make("memory_update", edit(id, "먼저 쓴 글"))
	w.later(time.Minute)
	b.sent(b.make("memory_update", edit(id, "나중에 쓴 글")), memory.LateApplied)
	a.sent(early, memory.LateSplit)
	open := func() (out []string) {
		w.store(a.user, func(st *memory.Store) error {
			marks, err := st.OpenSplits([]string{id})
			for _, m := range marks[id] {
				out = append(out, m.ID)
			}
			return err
		})
		return out
	}
	marks := open()
	if len(marks) != 1 {
		t.Fatalf("표시 %v", marks)
	}
	w.later(time.Minute)
	a.sync()
	in := a.make("memory_update", edit(id, "표시를 싣지 않은 글"))
	a.sent(in, memory.LateApplied)
	if got := open(); !slices.Equal(got, marks) {
		t.Errorf("보지 못한 표시가 닫혔다: %v", got)
	}
	w.later(time.Minute)
	a.sync()
	in = a.make("memory_update", edit(id, "둘을 합친 글"))
	in.Splits = marks
	a.sent(in, memory.LateApplied)
	if got := open(); len(got) != 0 {
		t.Errorf("본 표시가 열려 있다: %v", got)
	}
}

// 세션은 그새 서버에서 더 썼을 수 있다. 쓴 쪽이 되돌린 줄만 되돌린다.
func TestWrite_세션_되돌리기는_쓴_쪽이_되돌린_줄만_되돌린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, x := range map[string]struct {
		undoes func(were []string) []string
		check  func(out cloudapi.WriteOut) bool
		undone bool
	}{
		"되돌린 줄을 실었다": {func(were []string) []string { return were }, func(out cloudapi.WriteOut) bool {
			return out.Outcome == memory.LateApplied && out.Error == nil && out.Through.Seq > 0
		}, true},
		"싣지 않았다": {func([]string) []string { return nil }, func(out cloudapi.WriteOut) bool {
			return out.Outcome == memory.LateUnseen && out.Error == nil && !out.Retry
		}, false},
		"되돌린 줄이 서버에 없다": {func([]string) []string { return []string{"l-00000000dead"} }, func(out cloudapi.WriteOut) bool {
			return out.Outcome == "" && !out.Retry && out.Why != "" && out.Error != nil
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c := w.computer("하영")
			call := func(session string, person bool, tool string, args map[string]any) string {
				t.Helper()
				var out cloudapi.CallOut
				in := callBody(t, tool, args)
				in.Person = person
				in.Request = []byte(strings.Replace(string(in.Request), `"session":"s-1"`, `"session":"`+session+`"`, 1))
				if st, code := w.tool(c.token, in, &out); st != 200 || out.Error != nil {
					t.Fatalf("%d %s %+v", st, code, out.Error)
				}
				w.later(time.Minute)
				return madeID(t, cloudapi.WriteOut{CallOut: out})
			}
			undone := call("s-0", true, "memory_save", rule("되돌릴 규칙", "처음 글", "되돌릴 것"))
			learned := note("AI가 배운 것", "user")
			other := call("s-0", false, "memory_save", learned)
			call("s-1", true, "memory_update", edit(undone, "세션이 고친 글"))
			change := w.lines(c.user)[0].ID
			c.sync()
			in := c.make("memory_revert", map[string]any{"session": "s-1"})
			if !slices.Equal(in.Undoes, []string{change}) {
				t.Fatalf("되돌린 줄 %v, 바랐던 것 %s", in.Undoes, change)
			}
			in.Undoes = x.undoes(in.Undoes)
			w.later(time.Minute)
			learned["source"] = map[string]any{"kind": "quote", "excerpt": "그새 사람이 한 말"} // 출처가 붙고 등급이 오른다
			call("s-1", true, "memory_save", learned)
			call("s-1", true, "memory_update", edit(other, "그새 고친 글"))
			// 되돌린 줄이 아닌 것: 다른 기억의 글, 등급, 그 출처
			others := func() (memory.Memory, map[string]string) {
				db := openDB(t, w.spaceFile(c.user))
				defer db.Close()
				return w.memory(c.user, other), rowsOf(t, db, func(table string, row map[string]any) bool {
					return !slices.Contains([]string{"sources", "memory_versions"}, table) || row["memory_id"] != other
				})
			}
			m, rows := others()
			all := w.memoryRows(c.user)
			w.later(time.Minute)
			out := c.send(in, time.Second)
			if !x.check(out) {
				t.Errorf("답 %q %v %q %+v", out.Outcome, out.Retry, out.Why, out.Error)
			}
			w.server.Wait()
			after, rowsAfter := others()
			if !reflect.DeepEqual(m, after) || len(rows) == 0 || len(m.Sources) != 2 || m.Trust != memory.TrustOwner || m.Body != "그새 고친 글" {
				t.Errorf("다른 기억이 바뀌었다\n앞 %+v\n뒤 %+v", m, after)
			}
			sameTexts(t, rows, rowsAfter)
			want := "세션이 고친 글"
			if x.undone {
				want = "처음 글"
			} else {
				sameRows(t, "적지 않은 되돌리기", all, w.memoryRows(c.user))
			}
			if got := w.memory(c.user, undone).Body; got != want {
				t.Errorf("되돌린 기억의 글 %q, 바랐던 것 %q", got, want)
			}
		})
	}
}

// sameTexts는 줄의 자리와 상관없이 같은 줄들인지 본다.
func sameTexts(t *testing.T, before, after map[string]string) {
	t.Helper()
	a, b := slices.Sorted(maps.Values(before)), slices.Sorted(maps.Values(after))
	if !slices.Equal(a, b) {
		t.Errorf("줄이 바뀌었다\n앞 %v\n뒤 %v", a, b)
	}
}

// 쓴 쪽에서 받아들인 저장이다. 그새 남이 옛 기억을 확인만 했어도 거절하면 저장이 사라진다.
func TestWrite_남이_옛_기억을_확인해도_핵심으로_올린_새_저장은_적용된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c, other := w.computer("하영"), w.computer("하영")
	old, _ := w.save(c.token, "규칙", "주제")
	w.later(time.Minute)
	c.sync()
	args := rule("새 값", "새 글", "주제")
	args["pin"] = true
	in := c.make("memory_save", args)
	w.later(time.Minute)
	if out := w.call(other.token, "memory_update", map[string]any{"id": old, "action": "reviewed"}, memory.Position{}); out.Error != nil {
		t.Fatal(out.Error)
	}
	w.later(time.Minute)
	c.sent(in, memory.LateApplied)
	if rows := fmt.Sprint(w.memoryRows(c.user)); !strings.Contains(rows, "새 글") || !strings.Contains(rows, "규칙.") {
		t.Error("글이 사라졌다")
	}
}

// 먼저 쓴 것이 오래 걸려 닿으면 그 때는 나중 것보다 뒤로 계산된다. 한 연결의 것은 보낸 차례가 쓴 차례다.
func TestWrite_한_연결의_쓰기는_전송이_늦어도_보낸_차례대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, x := range map[string]struct {
		first, second func(c *computer, id string) cloudapi.WriteIn
		body, state   string
	}{
		"고침 뒤 치움": {
			func(c *computer, id string) cloudapi.WriteIn { return c.make("memory_update", edit(id, "고친 글")) },
			func(c *computer, id string) cloudapi.WriteIn { return c.make("memory_update", removal(id)) }, "고친 글", memory.StateRemoved},
		"고침 뒤 고침": {
			func(c *computer, id string) cloudapi.WriteIn { return c.make("memory_update", edit(id, "고친 글")) },
			func(c *computer, id string) cloudapi.WriteIn {
				return c.make("memory_update", edit(id, "또 고친 글"))
			}, "또 고친 글", memory.StateCurrent},
		"저장 뒤 치움": {
			func(c *computer, _ string) cloudapi.WriteIn {
				return c.make("memory_save", rule("새 규칙", "새 글", "새 주제"))
			},
			func(c *computer, id string) cloudapi.WriteIn { return c.make("memory_update", removal(id)) }, "새 글", memory.StateRemoved},
	} {
		for when, y := range map[string]struct{ wait, step time.Duration }{ // 보내기까지, 앞의 것이 닿고 뒤의 것이 닿기까지
			"한 시간 뒤 같은 밀리초에": {time.Hour, 0},
			"한 시간 뒤 잇달아":     {time.Hour, time.Millisecond},
			"바로 같은 밀리초에":     {0, 0},
			"서버의 시계가 뒤로 간 뒤": {0, -5 * time.Second},
		} {
			t.Run(name+" "+when, func(t *testing.T) {
				w := newWeb(t)
				c := w.computer("하영")
				id, _ := w.save(c.token, "규칙", "주제")
				w.later(time.Minute)
				c.sync()
				first := x.first(c, id)
				if name == "저장 뒤 치움" {
					id = first.Memory
				}
				w.later(100 * time.Millisecond)
				second := x.second(c, id)
				w.later(y.wait)
				c.send(first, 2*time.Second)
				before := w.memory(c.user, id).UpdatedAt
				out := c.send(second, y.step)
				if out.Outcome != memory.LateApplied {
					t.Errorf("답 %q %+v", out.Outcome, out.Error)
				}
				m := w.memory(c.user, id)
				if m.Body != x.body || m.State != x.state {
					t.Errorf("현재값 %q %s, 바랐던 것 %q %s", m.Body, m.State, x.body, x.state)
				}
				if m.UpdatedAt <= before || m.UpdatedAt > max(w.clock.t.UnixMilli(), before+1) {
					t.Errorf("고친 때 %d, 앞 쓰기 %d, 지금 %d", m.UpdatedAt, before, w.clock.t.UnixMilli())
				}
				if e := w.lines(c.user); !slices.ContainsFunc(e, func(e memory.LedgerEntry) bool { return e.ID == second.Op && e.At == w.clock.t.UnixMilli() }) {
					t.Error("원장의 때가 서버의 지금이 아니다")
				}
			})
		}
	}
}

func TestWrite_컴퓨터의_시계가_틀려도_고친_때는_서버의_시계다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, skew := range map[string]time.Duration{"세 시간 빠르다": 3 * time.Hour, "세 시간 느리다": -3 * time.Hour, "맞다": 0} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c := w.computer("하영")
			id, _ := w.save(c.token, "규칙", "주제")
			c.skew = skew
			w.later(time.Minute)
			c.sync()
			in := c.make("memory_update", edit(id, "고친 글"))
			made := w.clock.t
			w.later(time.Hour)
			c.sent(in, memory.LateApplied)
			if got, want := w.memory(c.user, id).UpdatedAt, made.Add(time.Second).UnixMilli(); got != want {
				t.Errorf("고친 때 %d, 바랐던 것 %d", got, want)
			}
		})
	}
	w := newWeb(t)
	c := w.computer("하영")
	id, _ := w.save(c.token, "규칙", "주제")
	for name, x := range map[string]struct {
		seenAt int64
		want   func(now, made time.Time) int64
	}{
		"미래의 바탕": {w.clock.t.Add(1000 * time.Hour).UnixMilli(), func(now, _ time.Time) int64 { return now.UnixMilli() }},
		"모르는 바탕": {0, func(_, made time.Time) int64 { return made.Add(time.Second).UnixMilli() }},
	} {
		w.later(time.Minute)
		c.sync()
		in := c.make("memory_update", edit(id, name))
		made := w.clock.t
		b := in.Seen[id]
		b.At = x.seenAt
		in.Seen[id] = b
		w.later(time.Hour)
		c.send(in, time.Second)
		if m := w.memory(c.user, id); m.Body != name || m.UpdatedAt != x.want(w.clock.t, made) {
			t.Errorf("%s: %q 고친 때 %d, 바랐던 것 %d", name, m.Body, m.UpdatedAt, x.want(w.clock.t, made))
		}
	}
	// 만든 때가 보낸 때보다 뒤라고 해도 지금을 넘지 않는다
	in := c.make("memory_save", rule("새것", "글", "다른 주제"))
	in.MadeAt += (100 * time.Hour).Milliseconds()
	c.sent(in, memory.LateApplied)
	if m := w.memory(c.user, in.Memory); m.UpdatedAt != w.clock.t.UnixMilli() {
		t.Errorf("고친 때 %d, 지금 %d", m.UpdatedAt, w.clock.t.UnixMilli())
	}
}

// 앞 줄이 거절되면 서버의 이력에 없는 바탕이 온다.
func TestWrite_서버의_이력에_없는_바탕도_받는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id, _ := w.save(c.token, "규칙", "주제")
	w.later(time.Minute)
	c.sync()
	c.make("memory_update", edit(id, "거절된 글"))
	w.later(time.Minute)
	in := c.make("memory_update", edit(id, "그 위에 고친 글"))
	w.later(time.Minute)
	if out := c.send(in, time.Second); out.Outcome != memory.LateApplied && out.Outcome != memory.LateSplit {
		t.Errorf("답 %+v %+v", out, out.Error)
	}
	if got := w.memory(c.user, id).Body; got != "그 위에 고친 글" {
		t.Errorf("현재값 %q", got)
	}
}

func TestWrite_40일_뒤에_와도_한_번만_적용된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	c.sync()
	made := w.clock.t
	in := c.make("memory_save", rule("규칙", "본문", "주제"))
	w.later(40 * 24 * time.Hour)
	c.sent(in, memory.LateApplied)
	if got := w.memory(c.user, in.Memory).UpdatedAt; got != made.Add(time.Second).UnixMilli() {
		t.Errorf("고친 때 %d", got)
	}
	w.later(40 * 24 * time.Hour)
	if err := w.server.spaces.maintain(c.user.Space, func(st *memory.Store) error {
		if r := st.Tidy(memory.TidyOptions{}); len(r.Errors) > 0 {
			return errors.New(strings.Join(r.Errors, ", "))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.sent(in, memory.LateAlready)
}

// 한쪽은 옛 기억을 새 기억으로 대체하고 다른 쪽은 그 옛 기억을 고쳤다. 어느 차례로 와도 자리의 현재값은 하나고 고친 글이 남는다.
func TestWrite_한쪽이_대체한_기억을_다른_쪽이_고쳐도_글이_모두_남는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, editFirst := range map[string]bool{"대체 먼저": false, "고침 먼저": true} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			a, b := w.computer("하영"), w.computer("하영")
			id, _ := w.save(a.token, "규칙", "주제")
			w.later(time.Minute)
			a.sync()
			b.sync()
			neu := a.make("memory_save", rule("새 규칙", "대체한 글", "주제"))
			w.later(time.Minute)
			old := b.make("memory_update", edit(id, "옛 기억을 고친 글"))
			w.later(time.Hour)
			if editFirst {
				b.send(old, time.Second)
				a.send(neu, time.Second)
			} else {
				a.send(neu, time.Second)
				b.send(old, time.Second)
			}
			w.server.Wait()
			db := openDB(t, w.spaceFile(a.user))
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM memories WHERE state='current' AND topic='주제'`).Scan(&n); err != nil || n != 1 {
				t.Errorf("자리의 현재값 %d개 %v", n, err)
			}
			rows := fmt.Sprint(w.memoryRows(a.user))
			for _, text := range []string{"대체한 글", "옛 기억을 고친 글"} {
				if !strings.Contains(rows, text) {
					t.Errorf("%q가 없다", text)
				}
			}
		})
	}
}

// Changes의 첫 쪽은 이 쓰기에 닿지 않을 수 있다. Through까지 받은 사본에는 있다.
func TestWrite_바뀐_것이_여러_쪽이면_Through까지_받아야_들어온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	c.sync()
	var many []memory.Memory
	for i := range pageItems + 50 {
		many = append(many, fact(fmt.Sprintf("사실 %d", i)))
	}
	for part := range slices.Chunk(many, cloudapi.MaxImport) {
		if st, code := w.do("POST", cloudapi.PathImport, c.token, cloudapi.ImportIn{Memories: part}, nil); st != 200 {
			t.Fatal(st, code)
		}
	}
	w.later(time.Minute)
	out := c.sent(c.make("memory_save", rule("규칙", "본문", "주제")), memory.LateApplied)
	if out.Changes == nil || !out.Changes.More || out.Through.Seq <= out.Changes.Next {
		t.Fatalf("첫 쪽이 다 갖고 있다: Through %+v", out.Through)
	}
	replica, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	at, page := memory.Position{}, *out.Changes
	id := madeID(t, out)
	for at.Seq < out.Through.Seq {
		if err := replica.ApplyChanges(page); err != nil {
			t.Fatal(err)
		}
		if at, err = replica.ReplicaPosition(); err != nil || at.Epoch != out.Through.Epoch {
			t.Fatal(at, err)
		}
		page = memory.Changes{}
		if st, code := w.do("GET", fmt.Sprintf("%s?epoch=%s&after=%d", cloudapi.PathChanges, at.Epoch, at.Seq), c.token, nil, &page); st != 200 {
			t.Fatal(st, code)
		}
	}
	if _, err := replica.Get(id); err != nil {
		t.Errorf("Through까지 받았는데 없다: %v", err)
	}
}

func TestWrite_자리가_없으면_다시_보내게_하고_자리가_나면_같은_op가_적용된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, x := range map[string]struct {
		set  func(w *web)
		want error
	}{
		"용량":  {func(w *web) { w.limited(1) }, ErrFull},
		"디스크": {func(w *web) { w.disk(leastFree - 1) }, ErrDiskLow},
		"재지 못함": {func(w *web) {
			w.server.spaces.free = func(string) (int64, error) { return 0, errors.New("statfs /비밀") }
		}, ErrNoMeasure},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c := w.computer("하영")
			id, _ := w.save(c.token, "규칙", "주제")
			w.later(time.Minute)
			c.sync()
			writes := []cloudapi.WriteIn{c.make("memory_save", rule("새 규칙", "새 글", "새 주제")), c.make("memory_update", edit(id, "고친 글"))}
			limit, free := w.server.spaces.limit, w.server.spaces.free
			x.set(w)
			w.server.Wait()
			before := w.memoryRows(c.user)
			for _, in := range writes {
				out := c.send(in, time.Second)
				if out.Outcome != "" || !out.Retry || out.Why != x.want.Error() || out.Error == nil || out.Error.Code != host.CodeTool || out.Through != (memory.Position{}) {
					t.Errorf("답 %+v %+v", out, out.Error)
				}
			}
			w.server.Wait()
			sameRows(t, "자리 없음", before, w.memoryRows(c.user))
			w.server.spaces.limit, w.server.spaces.free = limit, free
			for _, in := range writes {
				c.sent(in, memory.LateApplied)
			}
		})
	}
}

// 자리를 내려고 치우는 것은 찬 계정에서도 된다. 고침은 그때도 막힌다.
func TestWrite_찬_계정에서도_치움은_적용된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, pin := range map[string]bool{"보통 기억": false, "핵심 기억": true} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c := w.computer("하영")
			id := w.kept(c.token, "규칙", "user", pin)
			if got := w.memory(c.user, id).Pinned; got != pin {
				t.Fatalf("핵심 %v", got)
			}
			w.later(time.Minute)
			c.sync()
			change := c.make("memory_update", edit(id, "고친 글"))
			c.sync()
			in := c.make("memory_update", removal(id))
			w.limited(1)
			w.disk(leastFreeToRemove) // 저장은 1GB부터 막는다
			if out := c.send(change, time.Second); !out.Retry || out.Why != ErrFull.Error() {
				t.Errorf("고침 %+v", out)
			}
			c.sent(in, memory.LateApplied)
			if m := w.memory(c.user, id); m.State != memory.StateRemoved {
				t.Errorf("상태 %s", m.State)
			}
		})
	}
}

// 한 줄이라도 거꾸로면 저장이 사라지거나 영영 막힌다.
func TestWrite_거절은_다시_보내지_않게_하고_까닭을_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id, _ := w.save(c.token, "규칙", "주제")
	gone, _ := w.save(c.token, "지울 규칙", "지울 주제")
	if st, code := w.do("POST", cloudapi.PathForget, c.token, cloudapi.ForgetIn{IDs: []string{gone}}, nil); st != 200 {
		t.Fatal(st, code)
	}
	w.later(time.Minute)
	// 컴퓨터가 본 것과 쓴 결과를 다 실은 고침
	about := func(id string) cloudapi.WriteIn {
		was := memory.Content{Kind: "rule", Scope: "global", State: "current", Title: "규칙", Body: "규칙."}
		now := was
		now.Body = "글"
		return cloudapi.WriteIn{Seen: map[string]memory.Basis{id: {Content: was}}, Mine: map[string]memory.Content{id: now}}
	}
	leaking := about("m-00000000dead")
	leaked := leaking.Mine["m-00000000dead"]
	leaked.Body = "배포 키는 ghp_" + strings.Repeat("a", 36) + " 이다"
	leaking.Mine["m-00000000dead"] = leaked
	secret := rule("비밀", "글", "비밀 주제")
	secret["body"] = "배포 키는 ghp_" + strings.Repeat("a", 36) + " 이다"
	bad := rule("모르는 종류", "글", "종류")
	bad["kind"] = "없는 종류"
	longTitle := rule(strings.Repeat("가", 201), "글", "긴 제목")
	taken := cloudapi.WriteIn{Memory: id}
	erased := cloudapi.WriteIn{Memory: gone}
	for name, x := range map[string]struct {
		tool string
		args map[string]any
		in   cloudapi.WriteIn
	}{
		"모르는 종류":        {"memory_save", bad, cloudapi.WriteIn{}},
		"너무 긴 제목":       {"memory_save", longTitle, cloudapi.WriteIn{}},
		"비밀 값":          {"memory_save", secret, cloudapi.WriteIn{}},
		"이미 있는 기억의 id":  {"memory_save", rule("새것", "글", "새것"), taken},
		"완전히 지운 기억의 id": {"memory_save", rule("새것", "글", "새것"), erased},
		"결과에 든 비밀 값":    {"memory_update", edit("m-00000000dead", "글"), leaking},
		"바탕 없는 고침":      {"memory_update", edit(id, "글"), cloudapi.WriteIn{}},
		"없는 변경 되돌리기":    {"memory_revert", map[string]any{"change": "l-00000000dead"}, cloudapi.WriteIn{}},
		"모르는 action":    {"memory_update", map[string]any{"id": id, "action": "없는 것"}, about(id)},
		"꼴이 틀린 도구의 인자":  {"memory_update", map[string]any{"id": 7}, cloudapi.WriteIn{}},
	} {
		t.Run(name, func(t *testing.T) {
			in := x.in
			in.Request, in.Person, in.Op = callBody(t, x.tool, x.args).Request, true, memory.NewID("l-")
			in.MadeAt = c.clock()
			w.server.Wait()
			before := w.memoryRows(c.user)
			out := c.send(in, time.Second)
			if out.Outcome != "" || out.Retry || out.Why == "" || out.Error == nil || out.Why != out.Error.Message || out.Through != (memory.Position{}) {
				t.Errorf("답 %q %v %q %+v", out.Outcome, out.Retry, out.Why, out.Error)
			}
			if strings.Contains(out.Why, w.server.spaces.dir) || strings.Contains(out.Why, "SQL") || strings.Contains(out.Why, "ghp_") {
				t.Errorf("까닭 %q", out.Why)
			}
			w.server.Wait()
			sameRows(t, name, before, w.memoryRows(c.user))
		})
	}
}

// 다른 계정의 기억은 없는 기억과 같다. 결과까지 실으면 제 계정에 제가 보낸 글로 생길 뿐이다(서버를 옛 백업으로 되살린 때의 길).
func TestWrite_남의_기억은_보이지도_바뀌지도_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c, other := w.computer("하영"), w.computer("민")
	const secret = "남만 아는 규칙"
	theirs, _ := w.save(other.token, secret, "주제")
	change := w.lines(other.user)[0].ID
	w.later(time.Minute)
	other.sync()
	mine := *c
	mine.seen = other.seen
	in := mine.make("memory_update", edit(theirs, "내가 고친 글"))
	bare := in
	bare.Mine = nil
	revert := bare
	revert.Op, revert.Seen = memory.NewID("l-"), nil
	revert.Request = callBody(t, "memory_revert", map[string]any{"change": change}).Request
	w.server.Wait()
	before := w.memoryRows(other.user)
	var answers []cloudapi.WriteOut
	answers = append(answers, c.sent(bare, memory.LateUnseen))
	out := c.send(revert, time.Second)
	if out.Outcome != "" || out.Retry || out.Why == "" {
		t.Errorf("남의 변경 되돌리기 %+v", out)
	}
	answers = append(answers, out, c.sent(in, memory.LateApplied))
	b, err := json.Marshal(answers[:2])
	if err != nil || strings.Contains(string(b), secret) {
		t.Errorf("남의 글이 보인다: %s %v", b, err)
	}
	w.server.Wait()
	sameRows(t, "남의 계정", before, w.memoryRows(other.user))
}

// serve는 그 계정의 도구를 svc로 돌린다.
func (w *web) serve(u User, set func(*host.Setup)) (undo func()) {
	w.t.Helper()
	file, err := w.server.spaces.file(u.Space)
	if err != nil {
		w.t.Fatal(err)
	}
	setup := host.Setup{DB: file, Now: w.server.spaces.now}
	set(&setup)
	s := w.server.spaces
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.services[u.Space]
	s.services[u.Space] = host.New(setup)
	return func() {
		s.wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.services[u.Space] = was
	}
}

// 시간이 지나도 계산은 계속 돌고, 그 뒤에 적힐 수 있다.
func TestWrite_시간_초과는_다시_보내게_하고_뒤늦게_적힌_것은_already다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	c.sync()
	in := c.make("memory_save", rule("규칙", "본문", "주제"))
	undo := w.serve(c.user, func(s *host.Setup) {
		s.LoadConfig = func() (config.Config, error) {
			cfg := config.Default()
			cfg.HostTimeouts = map[string]string{"call": "300ms"}
			return cfg, nil
		}
	})
	held := make(chan struct{})
	w.server.spaces.free = func(string) (int64, error) { <-held; return plenty, nil }
	out := c.send(in, time.Second)
	if out.Outcome != "" || !out.Retry || out.Why != "" || out.Error == nil || out.Error.Code != host.CodeTimeout || out.Through != (memory.Position{}) {
		t.Errorf("답 %+v %+v", out, out.Error)
	}
	close(held)
	undo()
	w.later(time.Second)
	c.sent(in, memory.LateAlready)
	if n := len(w.lines(c.user)); n != 1 {
		t.Errorf("원장 %d줄", n)
	}
}

// DB의 오류, 도구 안에서 터진 것, 열리지 않는 공간은 서버의 탓이다. 까닭을 말하지 않고 다시 보내게 한다.
func TestWrite_서버_안의_오류는_까닭_없이_다시_보내게_한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const marker = "기록에 없어야 할 글"
	exec := func(w *web, u User, q string) {
		db, err := sqlitedb.OpenWith(w.spaceFile(u), sqlitedb.Options{Busy: time.Second, Existing: true})
		if err != nil {
			w.t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(q); err != nil {
			w.t.Fatal(err)
		}
	}
	for name, breaks := range map[string]func(w *web, u User) (undo func()){
		"DB가 쓰기를 못 한다": func(w *web, u User) func() {
			exec(w, u, `CREATE TRIGGER broken BEFORE INSERT ON memories BEGIN SELECT RAISE(ABORT, 'broken'); END`)
			return func() { exec(w, u, `DROP TRIGGER broken`) }
		},
		"도구가 터진다": func(w *web, u User) func() {
			return w.serve(u, func(s *host.Setup) { s.Cloud = func() (host.Cloud, bool) { panic(marker) } })
		},
		"용량을 읽지 못한다": func(w *web, _ User) func() {
			was := w.server.spaces.limit
			w.server.spaces.limit = func(string) (int64, error) { return 0, sql.ErrConnDone }
			return func() { w.server.spaces.limit = was }
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c := w.computer("하영")
			c.sync()
			in := c.make("memory_save", rule(marker, marker, "주제"))
			undo := breaks(w, c.user)
			out := c.send(in, time.Second)
			if out.Outcome != "" || !out.Retry || out.Why != "" || out.Error == nil || out.Error.Code != host.CodeInternal || out.Error.Message != "" {
				t.Errorf("답 %+v %+v", out, out.Error)
			}
			w.server.Wait()
			if s := w.log.String(); strings.Contains(s, marker) || s == "" {
				t.Errorf("기록 %q", s)
			}
			undo()
			c.sent(in, memory.LateApplied)
		})
	}
}

// 오류마다 한 줄: 모르는 오류는 다시 보내게 한다.
func TestWrite_오류마다_끝남과_다시와_거절을_가른다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	_, noTable := w.accounts.db.Exec(`SELECT * FROM 없는_표`)
	if noTable == nil {
		t.Fatal("오류가 없다")
	}
	const text = "기억의 글"
	tool := &host.Error{Code: host.CodeTool, Message: "도구의 말"}
	code := func(code string) *host.Error { return &host.Error{Code: code, Message: "도구의 말"} }
	type answer struct {
		outcome   string
		retry     bool
		why, code string
	}
	refused, server := answer{why: "도구의 말", code: host.CodeTool}, answer{retry: true, code: host.CodeInternal}
	req := host.Request{Name: "memory_save"}
	for name, x := range map[string]struct {
		late memory.Late
		herr *host.Error
		err  error
		want answer
	}{
		"적용":             {memory.Late{Outcome: memory.LateApplied}, nil, nil, answer{outcome: "applied"}},
		"이미 적용":          {memory.Late{Outcome: memory.LateAlready}, nil, nil, answer{outcome: "already"}},
		"갈라짐":            {memory.Late{Outcome: memory.LateSplit}, nil, nil, answer{outcome: "split"}},
		"버려짐":            {memory.Late{Outcome: memory.LateDropped}, nil, nil, answer{outcome: "dropped"}},
		"적은 뒤 답을 만들다 실패": {memory.Late{Outcome: memory.LateApplied, Err: noTable}, tool, nil, answer{outcome: "applied"}},
		"적은 뒤 터짐":        {memory.Late{Outcome: memory.LateSplit}, &host.Error{Code: host.CodeInternal}, nil, answer{outcome: "split"}},
		"본 것과 다름":        {memory.Late{Outcome: memory.LateUnseen, Err: memory.ErrUnseen}, tool, nil, answer{outcome: "unseen"}},
		"시간 초과":          {memory.Late{Outcome: memory.LateApplied}, &host.Error{Code: host.CodeTimeout, MayHaveApplied: true}, nil, answer{retry: true, code: host.CodeTimeout}},
		"용량":             {memory.Late{Err: fmt.Errorf("%s: %w", text, ErrFull)}, tool, nil, answer{retry: true, why: "도구의 말", code: host.CodeTool}},
		"디스크":            {memory.Late{Err: ErrDiskLow}, tool, nil, answer{retry: true, why: "도구의 말", code: host.CodeTool}},
		"재지 못함":          {memory.Late{Err: ErrNoMeasure}, tool, nil, answer{retry: true, why: "도구의 말", code: host.CodeTool}},
		"SQLite 오류":      {memory.Late{Err: fmt.Errorf("%s: %w", text, noTable)}, tool, nil, server},
		"파일 오류":          {memory.Late{Err: &fs.PathError{Op: "open", Path: "/서버의 길", Err: fs.ErrPermission}}, tool, nil, server},
		"까닭을 모르는 도구 오류":  {memory.Late{}, tool, nil, server},
		"도구 안에서 터짐":      {memory.Late{}, &host.Error{Code: host.CodeInternal}, nil, server},
		"DB가 없음":         {memory.Late{}, code(host.CodeNoDB), nil, answer{retry: true, code: host.CodeNoDB}},
		"DB가 새 버전":       {memory.Late{}, code(host.CodeSchemaNewer), nil, answer{retry: true, code: host.CodeSchemaNewer}},
		"DB가 옛 버전":       {memory.Late{}, code(host.CodeSchemaOlder), nil, answer{retry: true, code: host.CodeSchemaOlder}},
		"모르는 코드":         {memory.Late{}, code("new-code"), nil, answer{retry: true, code: "new-code"}},
		"결과를 모르는 성공":     {memory.Late{}, nil, nil, server},
		"틀린 값":           {memory.Late{Err: memory.ErrInvalid}, tool, nil, refused},
		"비밀 값":           {memory.Late{Err: &memory.RejectError{Reason: memory.RejectSecret}}, tool, nil, refused},
		"쓰기 규칙":          {memory.Late{Err: memory.ErrNotAllowed}, tool, nil, refused},
		"없는 기억":          {memory.Late{Err: memory.ErrNotFound}, tool, nil, refused},
		"지운 기억":          {memory.Late{Err: memory.ErrForgotten}, tool, nil, refused},
		"핵심이 참":          {memory.Late{Err: memory.ErrCoreFull}, tool, nil, refused},
		"다른 버전":          {memory.Late{Err: memory.ErrVersionConflict}, tool, nil, refused},
		"꼴이 틀린 요청":       {memory.Late{}, code(host.CodeUsage), nil, answer{why: "도구의 말", code: host.CodeUsage}},
		"돌기 전의 용량":       {memory.Late{}, nil, ErrFull, answer{retry: true, why: ErrFull.Error(), code: host.CodeTool}},
		"돌기 전의 DB 오류":    {memory.Late{}, nil, noTable, server},
		"돌기 전의 모르는 오류":   {memory.Late{}, nil, errors.New("서버의 일"), server},
	} {
		w.log.Reset()
		out := w.server.written(Identity{Device: c.dev.ID}, req.Name, &x.late, map[string]any{"ok": true}, x.herr, x.err)
		got := answer{outcome: out.Outcome, retry: out.Retry, why: out.Why}
		if out.Error != nil {
			got.code = out.Error.Code
		}
		if got != x.want {
			t.Errorf("%s: %+v, 바랐던 것 %+v", name, got, x.want)
		}
		if out.Error != nil && out.Error.Code == host.CodeInternal && out.Error.Message != "" {
			t.Errorf("%s: 안쪽 글이 나갔다: %s", name, out.Error.Message)
		}
		if strings.Contains(w.log.String(), text) || strings.Contains(w.log.String(), "도구의 말") {
			t.Errorf("%s: 기록 %q", name, w.log)
		}
	}
}

// 처리에 들지 못한 것은 도구 부르기와 같은 상태와 코드다: 컴퓨터는 이것으로 연결 해제와 읽기 전용을 안다.
func TestWrite_연결과_요청이_틀리면_도구_부르기와_같은_상태다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newPublicWeb(t)
	app := w.appOf("하영", AccessWrite)
	c := w.computer("하영")
	id, _ := w.save(c.token, "규칙", "주제")
	reader, _, rd := w.deviceOf("하영")
	w.lower(c.user, rd)
	revoked, _, gd := w.deviceOf("하영")
	if err := w.accounts.Revoke(c.user.ID, gd.ID); err != nil {
		t.Fatal(err)
	}
	w.later(time.Minute)
	c.sync()
	good := c.make("memory_save", rule("새 규칙", "새 글", "새 주제"))
	good.SentAt = c.clock()
	with := func(f func(in *cloudapi.WriteIn)) cloudapi.WriteIn { in := good; f(&in); return in }
	request := func(name string, args map[string]any, change func(m map[string]any)) json.RawMessage {
		var m map[string]any
		if err := json.Unmarshal(callBody(t, name, args).Request, &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	same := func(map[string]any) {}
	w.server.Wait()
	before := w.memoryRows(c.user)
	for name, x := range map[string]struct {
		token  string
		body   any
		status int
		code   string
		alone  bool // 도구 부르기에는 없는 확인이다
	}{
		"토큰이 없다":   {"", good, 401, cloudapi.CodeUnauthorized, false},
		"끊긴 연결":    {revoked, good, 401, cloudapi.CodeUnauthorized, false},
		"앱의 토큰":    {app.token, good, 401, cloudapi.CodeUnauthorized, false},
		"읽기 전용":    {reader, good, 403, cloudapi.CodeReadOnly, false},
		"JSON이 아님": {c.token, "{", 400, cloudapi.CodeBadRequest, false},
		"1MB 넘는 본문": {c.token, with(func(in *cloudapi.WriteIn) {
			in.Request = request("memory_save", rule("큰 것", strings.Repeat("가", cloudapi.MaxBody/3+1), "큰 것"), same)
		}), 413, "", false},
		"요청이 없다": {c.token, with(func(in *cloudapi.WriteIn) { in.Request = nil }), 400, cloudapi.CodeBadRequest, false},
		"모르는 도구": {c.token, with(func(in *cloudapi.WriteIn) { in.Request = request("activity_find", nil, same) }), 400, "", false},
		"옛 계약": {c.token, with(func(in *cloudapi.WriteIn) {
			in.Request = request("memory_save", rule("새것", "글", "새것"), func(m map[string]any) { m["contract"] = 2 })
		}), 400, "", false},
		"긴 이름": {c.token, with(func(in *cloudapi.WriteIn) {
			in.Request = request("memory_save", rule("새것", "글", "새것"), func(m map[string]any) { m["session"] = strings.Repeat("s", longestName+1) })
		}), 400, "", false},
		"찾는 도구":       {c.token, with(func(in *cloudapi.WriteIn) { in.Request = request("memory_find", toolArgs(id, "")["memory_find"], same) }), 400, "", true},
		"읽는 도구":       {c.token, with(func(in *cloudapi.WriteIn) { in.Request = request("memory_get", toolArgs(id, "")["memory_get"], same) }), 400, "", true},
		"op가 없다":      {c.token, with(func(in *cloudapi.WriteIn) { in.Op = "" }), 400, cloudapi.CodeBadRequest, true},
		"op가 짧다":      {c.token, with(func(in *cloudapi.WriteIn) { in.Op = "l-12" }), 400, cloudapi.CodeBadRequest, true},
		"op가 기억의 꼴이다": {c.token, with(func(in *cloudapi.WriteIn) { in.Op = in.Memory }), 400, cloudapi.CodeBadRequest, true},
		"기억 id의 꼴":    {c.token, with(func(in *cloudapi.WriteIn) { in.Memory = "m-../../x" }), 400, cloudapi.CodeBadRequest, true},
		"기억 id가 대문자다": {c.token, with(func(in *cloudapi.WriteIn) { in.Memory = "m-0A1B2C3D4E5F" }), 400, cloudapi.CodeBadRequest, true},
		"쓴 때가 없다":     {c.token, with(func(in *cloudapi.WriteIn) { in.MadeAt = 0 }), 400, cloudapi.CodeBadRequest, true},
		"보낸 때가 없다":    {c.token, with(func(in *cloudapi.WriteIn) { in.SentAt = 0 }), 400, cloudapi.CodeBadRequest, true},
		"바탕의 열쇠":      {c.token, with(func(in *cloudapi.WriteIn) { in.Seen = map[string]memory.Basis{"%": {}} }), 400, cloudapi.CodeBadRequest, true},
		"되돌린 줄의 꼴":    {c.token, with(func(in *cloudapi.WriteIn) { in.Undoes = []string{"l-%"} }), 400, cloudapi.CodeBadRequest, true},
		"결과의 열쇠":      {c.token, with(func(in *cloudapi.WriteIn) { in.Mine = map[string]memory.Content{"": {}} }), 400, cloudapi.CodeBadRequest, true},
	} {
		st, code := w.do("POST", cloudapi.PathWrite, x.token, x.body, nil)
		if st != x.status || x.code != "" && code != x.code || code == "" {
			t.Errorf("%s: %d %q, 바랐던 것 %d %q", name, st, code, x.status, x.code)
		}
		if x.alone {
			continue
		}
		body := x.body
		if in, ok := body.(cloudapi.WriteIn); ok {
			body = toolCall{Request: in.Request, Person: in.Person}
		}
		if cs, cc := w.tool(x.token, body, nil); cs != st || cc != code {
			t.Errorf("%s: 쓰기 %d %q, 도구 부르기 %d %q", name, st, code, cs, cc)
		}
	}
	w.server.Wait()
	sameRows(t, "틀린 요청", before, w.memoryRows(c.user))
	if st, code := w.do("POST", cloudapi.PathWrite, c.token, good, nil); st != 200 { // 요청 자체는 되는 것이다
		t.Error(st, code)
	}
}

func TestWrite_쓴_뒤에_시계를_읽지_못해도_끝난_것이다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	c.sync()
	if at := w.server.reached(Identity{Space: "없는 공간", Access: AccessRead}); at != (memory.Position{}) {
		t.Errorf("닿을 곳 %+v", at)
	}
	b, err := json.Marshal(cloudapi.WriteOut{Outcome: memory.LateApplied})
	if err != nil || string(b) != `{"outcome":"applied"}` {
		t.Errorf("%s %v", b, err)
	}
}

func TestWrite_기록에_글이_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	c.sync()
	const marker = "기록에 없어야 할"
	in := c.make("memory_save", rule(marker+" 제목", marker+" 본문", "주제"))
	c.sent(in, memory.LateApplied)
	in.Op, in.Request = memory.NewID("l-"), callBody(t, "memory_update", edit(in.Memory, marker+" 고침")).Request
	if out := c.send(in, time.Second); out.Retry || out.Why == "" {
		t.Errorf("%+v", out)
	}
	w.do("POST", cloudapi.PathWrite, c.token, "{"+marker, nil)
	if s := w.log.String(); strings.Contains(s, "없어야") || strings.Contains(s, c.token) {
		t.Errorf("기록:\n%s", s)
	}
}

// 느린 회선의 큰 저장은 서버가 본문을 기다리는 시간을 넘길 수 있다. 틀린 요청이라고 답하면 컴퓨터가 그 저장을 버린다.
func TestWrite_본문을_끝까지_받지_못한_요청은_틀린_요청이_아니라_다시_보낼_것이다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	slow := httptest.NewUnstartedServer(w.server)
	slow.Config.ReadTimeout = 300 * time.Millisecond
	slow.Start()
	t.Cleanup(slow.Close)
	post := func(send func(conn *net.TCPConn, head, body string)) (int, string) {
		t.Helper()
		conn, err := net.Dial("tcp", slow.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		body := lateBody(t, "memory_save", rule("큰 저장", "글", "주제"))
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		send(conn.(*net.TCPConn), fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n",
			cloudapi.PathWrite, slow.Listener.Addr(), c.token, len(b)), string(b))
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var e cloudapi.Error
		if err := json.NewDecoder(res.Body).Decode(&e); err != nil || e.Message == "" && e.Code != cloudapi.CodeBadRequest {
			t.Errorf("%+v %v", e, err)
		}
		return res.StatusCode, e.Code
	}
	for name, x := range map[string]struct {
		send   func(conn *net.TCPConn, head, body string)
		status int
		code   string
	}{
		"시간이 넘었다": {func(conn *net.TCPConn, head, body string) { fmt.Fprint(conn, head, body[:len(body)/2]) }, 408, cloudapi.CodeNotReady},
		"중간에 끊겼다": {func(conn *net.TCPConn, head, body string) {
			fmt.Fprint(conn, head, body[:len(body)/2])
			_ = conn.CloseWrite()
		}, 408, cloudapi.CodeNotReady},
		"다 왔지만 꼴이 틀렸다": {func(conn *net.TCPConn, head, body string) {
			fmt.Fprint(conn, head, body[:len(body)/2], strings.Repeat(" ", len(body)-len(body)/2))
		}, 400, cloudapi.CodeBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			if st, code := post(x.send); st != x.status || code != x.code {
				t.Errorf("%d %s, 바랐던 것 %d %s", st, code, x.status, x.code)
			}
		})
	}
}
