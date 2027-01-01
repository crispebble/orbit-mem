package cloud

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 밀린 글이 앞당기는 정리를 훅에서 해소까지 본다.

var ticketForm = regexp.MustCompile(`[A-Za-z0-9_-]{43}`)

// instructed opens a session of the computer and gives the ticket of the cleanup its first request is told to run, ""
// when it is told none.
func (c *desk) instructed(session string) string {
	c.t.Helper()
	svc := host.New(host.Setup{DB: c.local, LoadConfig: func() (config.Config, error) { return c.cfg, nil }, Cloud: c.d.Space, LocalFiles: true})
	defer svc.Wait()
	var text string
	for _, op := range []string{host.OpContext, host.OpRecall} {
		req := host.Request{Host: "claude", Session: session, Cwd: c.t.TempDir()}
		if op == host.OpRecall {
			req.Prompt = "ㅇㅇ"
		}
		out, fail := svc.Do(op, req, host.Options{CleanupAgent: true})
		if fail != nil {
			c.t.Fatal(op, fail)
		}
		text = out.(host.Recall).Text
	}
	return ticketForm.FindString(text)
}

// cleaning is the tool server of c's cleanup, holding the ticket.
func (c *desk) cleaning(ticket string) *cleaner {
	c.t.Helper()
	testtier.Heavy(c.t, "SQLite")
	local, err := memory.Open(c.local)
	must(c.t, err)
	c.t.Cleanup(func() { local.Close() })
	out := cleanerOn(c.sending, local)
	out.ticket, out.spoke = ticket, time.Now().UnixMilli()
	return out
}

func (c *cleaner) material() (out memory.LearnMaterial) {
	c.t.Helper()
	c.call("memory_learn_material", map[string]any{"ticket": c.ticket}, &out)
	return out
}

// openMarks are the open marks of split texts of the computer's replica.
func (c *desk) openMarks() (out []string) {
	c.t.Helper()
	testtier.Heavy(c.t, "SQLite")
	st, _, err := memory.OpenRead(c.d.DB())
	must(c.t, err)
	defer st.Close()
	all, err := st.OpenSplits(nil)
	must(c.t, err)
	for _, list := range all {
		for _, one := range list {
			out = append(out, one.ID)
		}
	}
	return out
}

func TestEarly_내_쓰기가_갈라지면_다음_세션이_한_번_정리를_시작하고_해소한_글이_두_컴퓨터에_같다(t *testing.T) {
	a, b, id := split(t)
	marks := a.openMarks()
	if len(marks) != 1 || !slices.Equal(a.d.Early(), marks) {
		t.Fatalf("표시 %v, 앞당기기 %v", marks, a.d.Early())
	}
	if got := b.d.Early(); len(got) != 0 {
		t.Errorf("다른 컴퓨터가 앞당긴다 %v", got)
	}
	if got := b.instructed("other"); got != "" {
		t.Error("갈라짐을 만들지 않은 컴퓨터가 시작한다")
	}
	a.cfg.AutoLearn = false
	if got := a.instructed("off"); got != "" {
		t.Error("autoLearn이 꺼졌는데 시작한다")
	}
	a.cfg.AutoLearn = true
	// 끊긴 동안에는 밀린 글이 있어도 시작하지 않는다.
	w, err := a.d.OpenWaiting()
	must(t, err)
	must(t, w.setTime(MetaAway))
	if got := a.instructed("away"); got != "" {
		t.Error("끊겼는데 시작한다")
	}
	must(t, w.SetMeta(MetaAway, ""))
	must(t, w.Close())
	ticket := a.instructed("next")
	if ticket == "" {
		t.Fatal("시작하지 않는다")
	}
	if got := a.instructed("while"); got != "" {
		t.Error("살아 있는 표가 있는데 또 시작한다")
	}
	if !slices.Equal(a.d.Early(), marks) {
		t.Errorf("재료를 받기 전에 앞당기기가 없어졌다: %v", a.d.Early())
	}
	ca := a.cleaning(ticket)
	m := ca.material()
	if len(m.Splits) != 1 || m.Splits[0].Split != marks[0] || m.Splits[0].MemoryID != id {
		t.Fatalf("재료의 갈라짐 %+v", m.Splits)
	}
	if got := a.d.Early(); len(got) != 0 {
		t.Errorf("재료를 받은 뒤에도 남았다 %v", got)
	}
	// 같은 갈라짐을 다른 컴퓨터도 받지만 하나만 적용된다.
	o := cleanerOf(b.sending)
	o.read()
	if got := o.material().Splits; len(got) != 1 || got[0].Split != marks[0] {
		t.Fatalf("다른 컴퓨터의 재료 %+v", got)
	}
	resolve := memory.LearnItem{Kind: memory.LearnResolve, MemoryID: id, Split: marks[0], Body: "내 배포 시간, 남의 배포 시간"}
	wantOutcomes(t, ca.report(resolve), "applied")
	if res := o.report(resolve); res.Items[0].Applied {
		t.Errorf("둘 다 적용했다 %+v", res.Items[0])
	}
	must(t, a.sync())
	must(t, b.sync())
	for _, c := range []*desk{a, b} {
		if left := c.openMarks(); len(left) != 0 {
			t.Errorf("표시가 남았다 %v", left)
		}
		if got := c.here(id).Body; got != resolve.Body {
			t.Errorf("글 %q", got)
		}
	}
}

// 보고도 표를 끝내기 전에 만료되면: 재료를 받은 갈라짐은 이미 앞당기기에서 빠졌다. 받지 못한 표는 앞당기기를 남긴다.
func TestEarly_재료를_받지_못하고_표가_만료되면_다시_앞당긴다(t *testing.T) {
	a, _, _ := split(t)
	if a.instructed("first") == "" {
		t.Fatal("시작하지 않는다")
	}
	st, err := memory.Open(a.local)
	must(t, err)
	_, err = st.DB().Exec(`UPDATE learn_runs SET expires_at=1`)
	must(t, err)
	must(t, st.Close())
	if a.instructed("second") == "" {
		t.Error("앞당기기를 잃었다")
	}
}

func TestEarly_서버의_답을_잃은_쓰기의_갈라짐도_앞당긴다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("배포 시간", ""))
	must(t, err)
	o := s.beside("데스크톱")
	_, err = o.write(rewriting(was.Memory.ID, "남의 배포 시간"))
	must(t, err)
	s.now = s.now.Add(2 * time.Second)
	s.lose()
	s.waits(inSession("writer", rewriting(was.Memory.ID, "내 배포 시간")))
	s.ask(nil)
	if got := s.d.Early(); len(got) != 0 {
		t.Fatalf("답을 받기 전이다 %v", got)
	}
	s.later()
	s.done()
	must(t, s.sync())
	if got := s.d.Early(); len(got) != 1 {
		t.Errorf("앞당기기 %v", got)
	}
}

func TestFresh_서버에_둔_것이_있으면_최근에_받았고_그_뒤_끊기지_않았어야_시작한다(t *testing.T) {
	s := newSending(t)
	fresh := func() bool {
		t.Helper()
		sp := space(t, s.d)
		return sp.Fresh == nil || sp.Fresh()
	}
	pulled := func(ago time.Duration, problem string) {
		t.Helper()
		st := s.d.State()
		st.OK, st.At, st.Error = time.Now().Add(-ago).UnixMilli(), time.Now().UnixMilli(), problem
		must(t, s.d.writeJSON(s.d.state(), st))
	}
	must(t, s.sync())
	pulled(time.Hour, "")
	if !fresh() {
		t.Error("서버에 둔 것이 없는데 막는다")
	}
	s.save("서버의 사실")
	must(t, s.sync())
	if !fresh() {
		t.Error("방금 받았는데 막는다")
	}
	pulled(11*time.Minute, "")
	if fresh() {
		t.Error("받은 지 10분이 넘었다")
	}
	pulled(time.Minute, ProblemUnauthorized)
	if fresh() {
		t.Error("마지막 받기가 거절됐다")
	}
	pulled(time.Minute, "")
	w, err := s.d.OpenWaiting()
	must(t, err)
	must(t, w.setTime(MetaAway))
	must(t, w.Close())
	if fresh() {
		t.Error("받은 뒤에 끊겼다")
	}
	must(t, s.sync())
	if !fresh() {
		t.Error("다시 받았는데 막는다")
	}
	// 읽기 전용이면 서버의 기억을 바꾸지 않으므로 기다리지 않는다.
	must(t, s.d.KeepAccess(s.a.Device, cloudapi.AccessRead))
	pulled(time.Hour, "")
	if !fresh() {
		t.Error("읽기 전용인데 막는다")
	}
}

// 훅은 서버를 기다리지 않는다.
func TestEarly_훅은_서버에_묻지_않는다(t *testing.T) {
	a, _, _ := split(t)
	a.sending.cloudServer.http.Config.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("물었다: %s", r.URL.Path) })
	if a.instructed("next") == "" {
		t.Error("시작하지 않는다")
	}
}

func TestEarly_읽기_전용이면_재료에_서버의_기억과_갈라짐이_없다(t *testing.T) {
	a, _, _ := split(t)
	must(t, a.d.KeepAccess(a.a.Device, cloudapi.AccessRead))
	c := cleanerOf(a.sending)
	c.read()
	if m := c.material(); len(m.Splits)+len(m.Duplicates)+len(m.Topicless) != 0 {
		t.Errorf("서버의 것이 있다: %+v %+v", m.Splits, m.Topicless)
	}
}

func TestFresh_서버에_둔_기억만_있어도_때가_되면_훅이_정리를_시작하고_옛_사본으로는_시작하지_않는다(t *testing.T) {
	s := newSending(t)
	s.save("서버의 사실")
	must(t, s.sync())
	d := deskOf(s)
	local, err := memory.Open(d.local)
	must(t, err)
	for i := range memory.LearnMinSessions {
		must(t, local.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: fmt.Sprint("talk-", i),
			Prompt: talkText, Cwd: talkFolder, At: time.Now().Add(-time.Hour).UnixMilli()}))
	}
	must(t, local.Close())
	st := s.d.State()
	was := st.OK
	st.OK = time.Now().Add(-time.Hour).UnixMilli()
	must(t, s.d.writeJSON(s.d.state(), st))
	if d.instructed("stale") != "" {
		t.Error("받은 지 오래됐는데 시작한다")
	}
	st.OK = was
	must(t, s.d.writeJSON(s.d.state(), st))
	if d.instructed("next") == "" {
		t.Error("시작하지 않는다")
	}
}
