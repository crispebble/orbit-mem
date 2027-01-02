package cloud

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"database/sql"
	"errors"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"os"
)

var (
	randomSeed  = flag.Uint64("random.seed", 1, "first seed of the random tests of the writes made while away")
	randomSeeds = flag.Int("random.seeds", 0, "how many seeds they run, 0 for a few")
)

// eachSeed runs do, few times unless -random.seeds says how often, as a subtest named by its seed, which -random.seed runs again.
func eachSeed(t *testing.T, few int, do func(t *testing.T, seed uint64, r *rand.Rand)) {
	t.Helper()
	for i := range cmp.Or(*randomSeeds, few) {
		seed := *randomSeed + uint64(i)
		t.Run(fmt.Sprintf("씨앗 %d", seed), func(t *testing.T) { do(t, seed, rand.New(rand.NewPCG(seed, 7))) })
	}
}

// computer is a sending with the tools an AI has on it, on a clock that is skew off.
type computer struct {
	*sending
	tools mcpserver.Tools
	local *memory.Store
	cut   *atomic.Bool   // 이 컴퓨터의 쓰기가 서버에 닿지 않는다
	skew  *time.Duration // 시계가 빠른 만큼
	here  *atomic.Bool   // 새 기억을 이 컴퓨터에 둔다
}

// computers are the computers of one person, one for each skew.
func computers(t *testing.T, skews ...time.Duration) []computer {
	t.Helper()
	first := newSending(t)
	var out []computer
	clocks, cuts := map[Dir]*time.Duration{}, map[string]*atomic.Bool{}
	was := newSender
	t.Cleanup(func() { newSender = was })
	for i, skew := range skews {
		s := first
		if i > 0 {
			s = first.beside(fmt.Sprint("컴퓨터 ", i))
		}
		local, err := memory.Open(t.TempDir() + "/memory.db")
		must(t, err)
		t.Cleanup(func() { local.Close() })
		c := computer{s, mcpserver.Tools{}, local, new(atomic.Bool), &skew, new(atomic.Bool)}
		local.Now = func() time.Time { return time.Now().Add(skew) }
		clocks[s.d], cuts["Bearer "+s.a.Token] = &skew, c.cut
		c.tools = mcpserver.NewTools(local, mcpserver.Options{Actor: memory.ActorUser, TrustLimit: memory.TrustOwner, Session: fmt.Sprint("s-", i),
			Cloud: func() (mcpserver.Cloud, bool) {
				sp, ok := s.d.Space()
				if !sp.ReadOnly {
					sp.Takes = func(string) bool { return !c.here.Load() }
				}
				return sp, ok
			}})
		out = append(out, c)
	}
	newSender = func(d Dir) sender {
		s := was(d)
		s.now = func() time.Time { return time.Now().Add(*clocks[d]) }
		return s
	}
	first.ask(func(w http.ResponseWriter, r *http.Request, _ cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		if !cuts[r.Header.Get("Authorization")].Load() {
			return false
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "bad gateway")
		return true
	})
	return out
}

func (c computer) unplug() { c.cut.Store(true) }

func (c computer) plug() {
	c.t.Helper()
	c.cut.Store(false)
	w, err := c.d.OpenWaiting()
	must(c.t, err)
	defer w.Close()
	must(c.t, w.SetMeta(MetaAway, ""))
}

// made is what a random write was, and what came of it.
type made struct {
	what   string
	id     string // 저장하거나 고친 기억
	change string
	text   string // 답이 저장했다고 한 본문
	err    error
}

// act makes one random write. ids and changes are what there is to name.
func (c computer) act(r *rand.Rand, n int, ids, changes []string) (out made) {
	c.t.Helper()
	pick := func() string { return ids[r.IntN(len(ids))] }
	title := func() string { return []string{"가", "나", "다", "라", "마"}[r.IntN(5)] }
	text := fmt.Sprintf("글 %d-%s", n, c.a.Name)
	switch k := r.IntN(20); {
	case k < 6 || len(ids) < 3:
		in := mcpserver.SaveIn{Kind: memory.KindRule, Title: title(), Body: text, AppliesTo: "user", Topic: []string{"포트", "배포", "시험"}[r.IntN(3)],
			Source: mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: text}}
		switch r.IntN(6) {
		case 0, 1:
			in.Kind, in.Topic = memory.KindFact, ""
		case 2:
			in.Kind, in.Topic, in.Retention, in.TTLDays = memory.KindFact, "", memory.RetentionVolatile, 7
		}
		if r.IntN(4) == 0 && len(ids) > 0 {
			in.Supersedes = []string{pick()}
		}
		if r.IntN(4) == 0 && len(ids) > 0 {
			in.Links = []mcpserver.LinkIn{{ID: pick(), Note: "함께 본다"}}
		}
		did, err := c.tools.Save(in)
		return made{fmt.Sprintf("저장 %s %q 대체 %v", in.Title, in.Topic, in.Supersedes), did.Memory.ID, did.ChangeID, text, err}
	case k < 16 || len(changes) == 0:
		in := mcpserver.UpdateIn{ID: pick()}
		out.id = in.ID
		tags, name := []string{fmt.Sprint("꼬리표 ", r.IntN(3))}, title()
		switch what := []string{"글", "글", "글", "꼬리표", "제목", "연결", "연결 뗌", "remove", "pin", "unpin", "reviewed", "restore"}[r.IntN(12)]; what {
		case "글":
			in.Body, out.text, out.what = &text, text, what
		case "꼬리표":
			in.Tags, out.what = &tags, what
		case "제목":
			in.Title, out.what = &name, what
		case "연결":
			to := pick()
			for to == in.ID { // 자기 자신과는 못 잇는다. 못 돌린 채 받으면 서버가 거절한다
				to = pick()
			}
			in.Link, out.what = []mcpserver.LinkIn{{ID: to, Note: "함께 본다"}}, what
		case "연결 뗌":
			in.Unlink, out.what = []mcpserver.UnlinkIn{{ID: pick(), Reason: "상관없다"}}, what
		case "restore":
			in.Action, in.Version, out.what = what, 1+r.IntN(3), what
		default:
			in.Action, out.what = what, what
		}
		did, err := c.tools.Update(in)
		out.change, out.err = did.ChangeID, err
		return out
	case k < 19:
		back := changes[len(changes)-1-r.IntN(min(len(changes), 4))]
		did, err := c.tools.Revert(mcpserver.RevertIn{Change: back})
		return made{what: "되돌리기 " + back, change: did.ChangeID, err: err}
	}
	did, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"})
	return made{what: "세션 되돌리기", change: did.ChangeID, err: err}
}

// blocked has the file seen ahead not be made while do runs: another process holds its lock, or the disk is full.
func (c computer) blocked(r *rand.Rand, do func()) (how string) {
	c.t.Helper()
	how, undo := "디스크", c.noSpace
	if r.IntN(2) == 0 {
		how, undo = "잠금", c.holdAhead
	}
	free := undo()
	was := aheadWait
	aheadWait = 30 * time.Millisecond
	do()
	aheadWait = was
	free()
	return how
}

// backAndForth makes one random write of a few that undo one another: to the memory id, whose text was first.
func (c computer) backAndForth(r *rand.Rand, n int, id, first string) (out made) {
	c.t.Helper()
	in := mcpserver.UpdateIn{ID: id}
	out.id, out.what = id, "글"
	switch text := fmt.Sprintf("글 %d-%s", n, c.a.Name); r.IntN(6) {
	case 0, 1:
		in.Body, out.text = &text, text
	case 2, 3:
		in.Body, out.text = &first, first
	case 4:
		in.Action, out.what = "pin", "pin"
	default:
		in.Action, out.what = "unpin", "unpin"
	}
	did, err := c.tools.Update(in)
	out.change, out.err = did.ChangeID, err
	return out
}

// asSeen is what a store has of every memory, its history, links and marks, and of the changes. The times are apart: those
// of a computer whose clock is off are off by as much. 겹치지 않는 줄끼리는 나가는 차례가 달라질 수 있어 변경의 차례는 보지 않는다.
type asSeen struct {
	Rows  []string
	Times []int64
}

// 연결의 id는 뺀다: 정할 수 있는 이름이 아니라 서버가 새로 짓고, 도구는 이은 기억으로 부른다.
func seenIn(t *testing.T, st *memory.Store) (out asSeen) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	all, err := st.List()
	must(t, err)
	slices.SortFunc(all, func(a, b memory.Memory) int { return cmp.Compare(a.ID, b.ID) })
	add := func(kind string, v any) {
		b, err := json.Marshal(v)
		must(t, err)
		out.Rows = append(out.Rows, kind+" "+string(b))
	}
	for _, m := range all {
		m, err := st.Get(m.ID)
		must(t, err)
		for _, at := range []int64{m.CreatedAt, m.UpdatedAt, m.ReviewAt, m.ExpiresAt} {
			out.Times = append(out.Times, at)
		}
		m.CreatedAt, m.UpdatedAt, m.ReviewAt, m.ExpiresAt = 0, 0, 0, 0
		var sources, links []string
		for _, s := range m.Sources {
			sources = append(sources, s.Kind+" "+s.Excerpt)
		}
		for _, l := range m.Links {
			links = append(links, fmt.Sprintf("%s %s %s", l.MemoryID, l.Kind, l.Note))
		}
		slices.Sort(links)
		m.Sources, m.Links, m.Days = nil, nil, nil // 나온 날은 사본에 오지 않는다
		add("기억", m)
		add("출처", sources)
		add("연결", links)
		vs, err := st.History(m.ID)
		must(t, err)
		for _, v := range vs {
			add("버전", []any{v.Version, v.Action, v.Memory.Title, v.Memory.Body, v.Memory.State, v.Memory.Tags, v.Memory.Pinned})
		}
	}
	rows, err := st.DB().Query(`SELECT id, proposal_kind, targets, change, ifnull(revert_of,'') FROM ledger ORDER BY id`)
	must(t, err)
	defer rows.Close()
	for rows.Next() {
		var v [5]string
		must(t, rows.Scan(&v[0], &v[1], &v[2], &v[3], &v[4]))
		v[3] = linkIDsIn.ReplaceAllString(v[3], "<연결>")
		add("변경", v)
	}
	must(t, rows.Err())
	splits, err := st.OpenSplits(nil)
	must(t, err)
	for _, m := range all {
		for _, s := range splits[m.ID] {
			add("표시", []string{s.ID, s.Memory, s.Lost.Body, s.Base.Body})
		}
	}
	return out
}

var linkIDsIn = regexp.MustCompile(`l-[0-9a-f]{12}(, l-[0-9a-f]{12})*`)

func (s asSeen) sameAs(t *testing.T, want asSeen, skew, within time.Duration) {
	t.Helper()
	for i := range max(len(s.Rows), len(want.Rows)) {
		if i >= len(s.Rows) || i >= len(want.Rows) || s.Rows[i] != want.Rows[i] {
			t.Fatalf("%d줄과 %d줄, %d째부터 다르다\n미리 본 것 %s\n서버 %s", len(s.Rows), len(want.Rows), i,
				strings.Join(s.Rows[min(i, len(s.Rows)):min(i+2, len(s.Rows))], "\n  "), strings.Join(want.Rows[min(i, len(want.Rows)):min(i+2, len(want.Rows))], "\n  "))
		}
	}
	for i := range s.Times {
		if d := time.Duration(s.Times[i]-want.Times[i]) * time.Millisecond; d < min(skew, 0)-within || d > skew.Abs()+within {
			t.Fatalf("%d째 때가 %v 다르다", i, d)
		}
	}
}

func openSeen(t *testing.T, open func() (*memory.Store, memory.SchemaInfo, error)) asSeen {
	t.Helper()
	st, _, err := open()
	must(t, err)
	defer st.Close()
	return seenIn(t, st)
}

func at(path string) func() (*memory.Store, memory.SchemaInfo, error) {
	return func() (*memory.Store, memory.SchemaInfo, error) { return memory.OpenRead(path) }
}

// 남이 끼어들지 않으면 끊긴 동안 이 컴퓨터가 보인 것이 그대로 서버의 것이 된다. 시계가 틀려도 같다. 미리 본 파일을 만들지 못하는 동안
// 받은 쓰기도 마지막에 답한 값이 서버의 값이고, 제 글끼리 갈라지지 않는다.
func TestAhead_미리_본_결과가_서버의_결과와_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	eachSeed(t, 3, func(t *testing.T, seed uint64, r *rand.Rand) {
		skew := []time.Duration{0, 3 * time.Hour, -3 * time.Hour}[seed%3]
		c := computers(t, skew)[0]
		var ids, changes []string
		var log []string
		var said [][2]string        // 답한 기억과 글, 답한 차례. 되돌리기는 다른 기억도 바꾸니 모두 잊는다
		pinned := map[string]bool{} // 마지막에 답한 핵심
		did := func(n int, did made) {
			log = append(log, fmt.Sprintf("%d %s %s %q: %v", n, did.what, did.id, did.text, did.err))
			if did.err != nil {
				return
			}
			switch {
			case did.text != "":
				said = append(said, [2]string{did.id, did.text})
			case strings.Contains(did.what, "되돌리기"), did.what == "restore":
				said = nil
			}
			switch {
			case did.what == "pin", did.what == "unpin":
				pinned[did.id] = did.what == "pin"
			case did.what != "글":
				clear(pinned)
			}
			if did.id != "" && !slices.Contains(ids, did.id) {
				ids = append(ids, did.id)
			}
			if did.change != "" {
				changes = append(changes, did.change)
			}
		}
		for n := range 8 {
			did(n, c.act(r, n, ids, changes))
		}
		c.unplug()
		for n := range 24 {
			if did(100+n, c.act(r, 100+n, ids, changes)); n%8 != 7 {
				continue
			}
			// 못 돌린 채 받는 쓰기에는 도구의 규칙을 물을 수 없다. 규칙이 받을 것만 한다: 지금 있는 기억의 고침.
			now, _ := texts(t, c.d.OpenView)
			if len(now) == 0 {
				continue
			}
			current := slices.Sorted(maps.Keys(now))
			id := current[r.IntN(len(current))]
			log = append(log, c.blocked(r, func() {
				for k := range 3 {
					did(200+10*n+k, c.backAndForth(r, 200+10*n+k, id, now[id]))
				}
				did(203+10*n, c.act(r, 203+10*n, current, changes))
				did(204+10*n, c.act(r, 204+10*n, current, changes))
			}))
		}
		must(t, newSender(c.d).refresh(t.Context()))
		ahead := openSeen(t, c.d.OpenView)
		lines := c.list(StateWaiting)
		c.plug()
		c.done()
		t.Cleanup(func() {
			if t.Failed() {
				for _, q := range lines {
					log = append(log, fmt.Sprintf("줄 %d %s %s 닿음 %v 순서 %d", q.Seq, q.Op, q.Request, q.Touches, slices.Index(c.got, q.Op)))
				}
				t.Log(strings.Join(log, "\n"))
			}
		})
		if len(lines) < 8 {
			t.Fatalf("줄이 %d개뿐이라 시험하지 못했다", len(lines))
		}
		there := openSeen(t, at(c.server()))
		ahead.sameAs(t, there, skew, 30*time.Second)
		openSeen(t, at(c.d.DB())).sameAs(t, there, 0, 0)
		st, _, err := memory.OpenRead(c.server())
		must(t, err)
		defer st.Close()
		last := map[string]string{}
		for _, x := range said {
			id := x[0]
			if _, err := st.Get(id); err != nil { // 못 돌린 앞의 저장과 제목이 같아, 나중에 그 기억에 들어갔다
				id = holding(t, st, x[1])
			}
			last[id] = x[1]
		}
		for id, want := range last {
			if m, err := st.Get(id); err != nil || m.Body != want {
				t.Errorf("%s: 마지막에 답한 글 %q, 서버 %q %v", id, want, m.Body, err)
			}
		}
		for id, want := range pinned {
			if m, err := st.Get(id); err != nil || m.State == memory.StateCurrent && m.Pinned != want {
				t.Errorf("%s: 마지막에 답한 핵심 %v, 서버 %v %v", id, want, m.Pinned, err)
			}
		}
		if lost := c.lost(); len(lost) != 0 {
			t.Errorf("제 글끼리 갈라졌다: %q", lost)
		}
	})
}

// holding is the memory that has or had the text, "" when none did.
func holding(t *testing.T, st *memory.Store, text string) (id string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	must(t, st.DB().QueryRow(`SELECT ifnull(max(memory_id),'') FROM memory_versions WHERE json_extract(snapshot,'$.body')=?`, text).Scan(&id))
	return id
}

// mixed is what the test of the mixed writes knows of them.
type mixed struct {
	t       *testing.T
	path    string // 서버의 DB
	log     []string
	said    map[string]string          // 저장했다고 답한 글 → 그 기억
	deleted map[string]bool            // 완전히 지운 기억과 그 이력의 글
	reads   map[string]map[string]bool // 컴퓨터의 토큰 → 지금까지 받은 글
	gone    map[string]bool            // 이미 현재값이 아닌 기억을 핵심에 올리려 한 쓰기의 op. 서버는 거절하고 그 사람에게 알린다
	knew    map[string]map[string]bool // 쓰기의 op → 쓴 쪽이 그때까지 받은 글
	wrote   map[string]map[string]bool // 컴퓨터의 토큰 → 저장했다고 답한 글
	// 앱의 고침과 완전 삭제가 된 수. 모두 거절되면 이 시험은 앱의 쓰기를 섞지 않고도 통과한다.
	edits, forgets int
}

// texts are the bodies that a store has: of its current memories by id, and all of them, with the history.
func texts(t *testing.T, open func() (*memory.Store, memory.SchemaInfo, error)) (now map[string]string, ever map[string]bool) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	st, _, err := open()
	must(t, err)
	defer st.Close()
	rows, err := st.DB().Query(`SELECT id, state, body FROM memories UNION ALL SELECT memory_id, '', ifnull(json_extract(snapshot,'$.body'),'') FROM memory_versions`)
	must(t, err)
	defer rows.Close()
	now, ever = map[string]string{}, map[string]bool{}
	for rows.Next() {
		var id, state, body string
		must(t, rows.Scan(&id, &state, &body))
		if ever[body] = true; state == memory.StateCurrent {
			now[id] = body
		}
	}
	must(t, rows.Err())
	return now, ever
}

// currentTexts are the bodies of the current memories that open gives, with the ids of all that it knows.
func currentTexts(t *testing.T, open func() (*memory.Store, memory.SchemaInfo, error)) (bodies map[string]bool, ids []string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	st, _, err := open()
	must(t, err)
	defer st.Close()
	all, err := st.List()
	must(t, err)
	bodies = map[string]bool{}
	slices.SortFunc(all, func(a, b memory.Memory) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) })
	for _, m := range all {
		ids = append(ids, m.ID)
		if m.State == memory.StateCurrent {
			bodies[m.Body] = true
		}
	}
	return bodies, ids
}

// marked are the texts that a mark, open or closed, says were written over.
func marked(t *testing.T, path string) map[string]bool {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	st, _, err := memory.OpenRead(path)
	must(t, err)
	defer st.Close()
	rows, err := st.DB().Query(`SELECT ifnull(json_extract(v.snapshot,'$.body'),'') FROM audit_flags f JOIN memory_versions v
		ON v.memory_id=CASE f.other_id WHEN '' THEN f.memory_id ELSE f.other_id END AND v.version=json_extract(f.note,'$.lost') WHERE f.kind=?`, memory.FlagSplit)
	must(t, err)
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var body string
		must(t, rows.Scan(&body))
		out[body] = true
	}
	must(t, rows.Err())
	return out
}

// watch checks each write that the server does: a text that its writer did not have when they wrote, and that is not current
// afterwards, has a mark, or the writer is told that the memory stayed removed.
func (x *mixed) watch(r *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter), w http.ResponseWriter) {
	testtier.Heavy(x.t, "SQLite")
	if x.knew[in.Op] == nil {
		x.knew[in.Op] = x.reads[r.Header.Get("Authorization")]
	}
	before, _ := texts(x.t, at(x.path))
	var call struct{ Args mcpserver.UpdateIn }
	if err := json.Unmarshal(in.Request, &call); err != nil {
		x.t.Error(err)
	}
	if _, current := before[call.Args.ID]; call.Args.Action == "pin" && !current {
		x.gone[in.Op] = true
	}
	rec := httptest.NewRecorder()
	serve(rec)
	var out cloudapi.WriteOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		x.t.Error(err)
	}
	after, _ := texts(x.t, at(x.path))
	held, marks := map[string]bool{}, marked(x.t, x.path)
	for _, body := range after {
		held[body] = true
	}
	x.log = append(x.log, fmt.Sprintf("    서버 %s %s: %s %v", in.Op, in.Request, out.Outcome, out.Notes))
	if text := call.Args.Body; text != nil && slices.ContainsFunc(out.Notes, func(n memory.LateNote) bool { return n.Kind == "forgotten" }) {
		x.deleted[*text] = true // 완전히 지운 기억에 들어갈 글이라 버리고 그렇게 답한다
	}
	for id, body := range before {
		told := slices.ContainsFunc(out.Notes, func(n memory.LateNote) bool { return n.Memory == id })
		if after[id] != body && !held[body] && !x.knew[in.Op][body] && !x.wrote[r.Header.Get("Authorization")][body] && !marks[body] && !told && !x.deleted[id] {
			x.t.Errorf("%s가 받은 적 없는 글 %q(%s)를 말없이 덮었다", in.Op, body, id)
		}
	}
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// app does a random write of another connection, at the server.
func (x *mixed) app(r *rand.Rand, n int, user string) {
	x.t.Helper()
	testtier.Heavy(x.t, "SQLite")
	st, err := memory.Open(x.path)
	must(x.t, err)
	defer st.Close()
	all, err := st.List()
	must(x.t, err)
	if len(all) == 0 {
		return
	}
	slices.SortFunc(all, func(a, b memory.Memory) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) })
	id, who := all[r.IntN(len(all))].ID, memory.Who{Actor: memory.ActorUser, Connection: memory.DeviceConnection(user)}
	if r.IntN(4) == 0 {
		vs, err := st.History(id)
		must(x.t, err)
		did, err := st.Forget(memory.ForgetInput{IDs: []string{id}, Who: who})
		x.log = append(x.log, fmt.Sprintf("앱 완전히 지움 %v: %v", did.Forgotten, err))
		if err == nil {
			x.forgets++
			for _, id := range did.Forgotten {
				x.deleted[id] = true
			}
			for _, v := range vs {
				x.deleted[v.Memory.Body] = true
			}
		}
		return
	}
	text := fmt.Sprintf("글 %d-앱", n)
	_, err = st.Update(memory.UpdateInput{ID: id, Body: &text, Who: who})
	x.log = append(x.log, fmt.Sprintf("앱 고침 %s %q: %v", id, text, err))
	if err == nil {
		x.edits++
		x.said[text] = id
	}
}

// 컴퓨터 둘이 아무 때나 끊기고 이어지고 보내고 받으며, 그사이 앱이 고치고 완전히 지운다. 저장했다고 답한 글은 사라지지 않고, 쓴 쪽이
// 본 적 없는 글을 덮으면 표시가 남는다.
func TestOffline_무작위로_섞어도_답한_글이_사라지거나_말없이_덮이지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const few = 2
	var seeds, edits, forgets int // 씨앗 하나에는 한 번도 없을 수 있어 기본 씨앗을 모두 돌린 때에만 더해 본다
	eachSeed(t, few, func(t *testing.T, _ uint64, r *rand.Rand) {
		cs := computers(t, 0, 0)
		x := &mixed{t: t, path: cs[0].server(), said: map[string]string{}, deleted: map[string]bool{}, gone: map[string]bool{}, reads: map[string]map[string]bool{}, knew: map[string]map[string]bool{}, wrote: map[string]map[string]bool{}}
		cut := *cs[0].front.Load()
		cs[0].ask(func(w http.ResponseWriter, r *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
			if !cut(w, r, in, serve) {
				x.watch(r, in, serve, w)
			}
			return true
		})
		changes := make([][]string, len(cs))
		t.Cleanup(func() {
			if t.Failed() {
				t.Log(strings.Join(x.log, "\n"))
			}
		})
		note := func(i int, what string) { x.log = append(x.log, fmt.Sprintf("컴퓨터 %d %s", i, what)) }
		write := func(i int, do func(ids []string) made) {
			c := cs[i]
			_, ids := currentTexts(t, c.d.OpenView)
			_, reads := texts(t, c.d.OpenView)
			_, received := texts(t, at(c.d.DB())) // 미리 본 파일을 아직 다시 만들지 못했으면 읽는 것이 사본보다 옛것이다
			maps.Copy(reads, received)
			x.reads["Bearer "+c.a.Token] = reads
			did := do(ids)
			note(i, fmt.Sprintf("%s %s %s %q: %v", did.what, did.id, did.change, did.text, did.err))
			if did.err != nil {
				return
			}
			if did.text != "" {
				x.said[did.text] = did.id
				if x.wrote["Bearer "+c.a.Token] == nil {
					x.wrote["Bearer "+c.a.Token] = map[string]bool{}
				}
				x.wrote["Bearer "+c.a.Token][did.text] = true
			}
			if did.change != "" {
				changes[i] = append(changes[i], did.change)
				if x.knew[did.change] == nil {
					x.knew[did.change] = reads
				}
			}
		}
		for n := range 70 {
			i := r.IntN(len(cs))
			c := cs[i]
			switch k := r.IntN(22); {
			case k < 12:
				write(i, func(ids []string) made { return c.act(r, n, ids, changes[i]) })
			case k >= 20:
				now, _ := texts(t, c.d.OpenView)
				if len(now) == 0 {
					break
				}
				current := slices.Sorted(maps.Keys(now))
				id := current[r.IntN(len(current))]
				note(i, "미리 본 파일을 만들지 못한다")
				note(i, "풀림: "+c.blocked(r, func() {
					for k := range 3 {
						write(i, func([]string) made { return c.backAndForth(r, 100+10*n+k, id, now[id]) })
					}
					write(i, func([]string) made { return c.act(r, 103+10*n, current, changes[i]) })
				}))
			case k < 14:
				note(i, "끊김")
				c.unplug()
			case k < 16:
				note(i, "이어짐")
				c.plug()
			case k == 16:
				note(i, "보내기")
				_, err := c.d.Drain(t.Context(), time.Second)
				must(t, err)
			case k < 19:
				note(i, "받기")
				must(t, c.sync())
			default:
				x.app(r, n, c.user.ID)
			}
		}
		for range 2 {
			for i, c := range cs {
				note(i, "끝의 보내기와 받기")
				c.plug()
				_, err := c.d.Drain(t.Context(), time.Second)
				must(t, err)
				must(t, c.sync())
			}
		}
		there := openSeen(t, at(x.path))
		_, kept := texts(t, at(x.path))
		for i, c := range cs {
			for _, q := range c.list() {
				// 완전히 지워 버려진 쓰기는 되돌릴 것이 없다. 그 밖에는 모두 갔어야 한다.
				if q.State != StateRefused || !x.gone[q.Op] && !slices.ContainsFunc(q.Touches, func(id string) bool { return x.deleted[id] }) {
					t.Errorf("컴퓨터 %d의 목록에 남았다: %+v", i, q)
				}
			}
			openSeen(t, at(c.d.DB())).sameAs(t, there, 0, 0)
			openSeen(t, c.d.OpenView).sameAs(t, there, 0, 0)
		}
		for text, id := range x.said {
			if !kept[text] && !x.deleted[id] && !x.deleted[text] {
				t.Errorf("답한 글이 사라졌다: %q (%s)", text, id)
			}
		}
		seeds, edits, forgets = seeds+1, edits+x.edits, forgets+x.forgets
	})
	// 씨앗을 골라 돌리면(-random.seed, -random.seeds, -run) 그 씨앗의 확인만 남긴다.
	whole := *randomSeed == 1 && *randomSeeds == 0 && seeds == few
	if whole && !t.Failed() && (edits == 0 || forgets == 0) {
		t.Errorf("앱의 고침 %d번, 완전 삭제 %d번: 앱의 쓰기를 섞지 않았다", edits, forgets)
	}
}

// 한 번 연 파일에 모아 돌리며 기억해 두는 것(자리, 마지막으로 쓴 때, 이미 있는 줄)이 있어도, 파일을 줄마다 새로 열어 하나씩 돌린 것과
// 모든 표와 목록에 채운 것이 같다.
func TestAhead_모아_만든_파일이_한_줄씩_따로_돌린_것과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	eachSeed(t, 4, func(t *testing.T, seed uint64, r *rand.Rand) {
		c, other := madeAway(t, r)
		if seed%2 == 0 { // 사본이 쓴 때의 자리를 떠났으면 채우는 길이 다르다
			other.act(r, 900, nil, nil)
			must(t, other.sync())
			_, err := c.d.receive(t.Context(), time.Second)
			must(t, err)
		}
		c.unfill(2)
		now := time.Now()
		made := func(do func(s sender, w *WaitingList) (path string)) (file, list []string) {
			d := Dir(t.TempDir() + "/cloud")
			must(t, os.CopyFS(string(d), os.DirFS(string(c.d))))
			must(t, d.dropAhead())
			s := sender{Dir: d, now: func() time.Time { return now }, pause: func(stop) {}}
			w, err := s.open()
			must(t, err)
			defer w.Close()
			path := do(s, w)
			st, _, err := memory.OpenRead(path)
			must(t, err)
			defer st.Close()
			return allRows(t, st.DB()), allRows(t, w.db)
		}
		file, list := made(func(s sender, w *WaitingList) string {
			out, _, err := s.make(t.Context(), w, c.a.Device)
			must(t, err)
			return string(s.Dir) + "/" + out.File
		})
		wantFile, wantList := made(func(s sender, w *WaitingList) string {
			path := t.TempDir() + "/one.db"
			at, err := copyReplica(s.DB(), path)
			must(t, err)
			replica, _, err := memory.OpenRead(s.DB())
			must(t, err)
			defer replica.Close()
			left := map[string]memory.Content{}
			lines, err := w.List(c.a.Device, StateWaiting, StateSent)
			must(t, err)
			if len(lines) < 8 {
				t.Fatalf("줄이 %d개뿐이라 시험하지 못했다", len(lines))
			}
			for _, q := range lines {
				one, err := s.runOn(w, path, false)
				must(t, err)
				one.replica, one.left = replica, left
				must(t, errors.Join(one.lines(t.Context(), w, []Queued{q}, at, map[int64]error{}), one.file.Close()))
			}
			return path
		})
		sameRows(t, file, wantFile)
		sameRows(t, list, wantList)
	})
}

// madeAway is a computer with writes made while it was away, some of them not run, and another one of the same person.
func madeAway(t *testing.T, r *rand.Rand) (c, other computer) {
	t.Helper()
	both := computers(t, 0, 0)
	c, other = both[0], both[1]
	var ids, changes []string
	act := func(n int) {
		did := c.act(r, n, ids, changes)
		if did.err != nil {
			return
		}
		if did.id != "" && !slices.Contains(ids, did.id) {
			ids = append(ids, did.id)
		}
		if did.change != "" {
			changes = append(changes, did.change)
		}
	}
	for n := range 10 {
		act(n)
	}
	c.unplug()
	for n := range 24 {
		act(100 + n)
	}
	return c, other
}

var drawnIDs = regexp.MustCompile(`[ls]-[0-9a-f]{12}`)

// allRows are the rows of every table of db with their numbers. The ids of links and sources are drawn when they are made, so
// each is named by where it comes first.
func allRows(t *testing.T, db *sql.DB) (out []string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	names, err := db.Query(`SELECT name FROM sqlite_schema WHERE type='table' AND sql NOT LIKE '%WITHOUT ROWID%' AND name NOT LIKE '%_fts%' ORDER BY name`)
	must(t, err)
	var tables []string
	for names.Next() {
		var name string
		must(t, names.Scan(&name))
		tables = append(tables, name)
	}
	must(t, errors.Join(names.Err(), names.Close()))
	met := map[string]string{}
	for _, table := range tables {
		rows, err := db.Query(`SELECT rowid, * FROM "` + table + `" ORDER BY rowid`)
		must(t, err)
		columns, err := rows.Columns()
		must(t, err)
		for rows.Next() {
			values, into := make([]sql.NullString, len(columns)), make([]any, len(columns))
			for i := range values {
				into[i] = &values[i]
			}
			must(t, rows.Scan(into...))
			line := table
			for i, v := range values {
				line += fmt.Sprintf(" %s=%q", columns[i], v.String)
			}
			out = append(out, drawnIDs.ReplaceAllStringFunc(line, func(id string) string {
				if met[id] == "" {
					met[id] = fmt.Sprintf("%.2s%d번째", id, len(met))
				}
				return met[id]
			}))
		}
		must(t, errors.Join(rows.Err(), rows.Close()))
	}
	return out
}

func sameRows(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) < 5 {
		t.Fatalf("%q", got)
	}
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			t.Fatalf("%d줄과 %d줄, %d째부터 다르다\n  %s\n원하는 것\n  %s", len(got), len(want), i,
				strings.Join(got[min(i, len(got)):min(i+1, len(got))], ""), strings.Join(want[min(i, len(want)):min(i+1, len(want))], ""))
		}
	}
}
