package cloud

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("기다리던 일이 일어나지 않는다")
		}
	}
}

// goAway has the writes after this not ask the server, as after one that did not answer.
func (s *sending) goAway() {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	w.Now = s.sender().now
	must(s.t, w.setTime(MetaAway))
	must(s.t, w.Close())
}

// unsentSave puts a save in the list without any send of it.
func (s *sending) unsentSave(title string) mcpserver.SaveOut {
	s.t.Helper()
	s.goAway()
	return s.waits(saving(title, ""))
}

// refuseAll turns every waiting line down.
func (s *sending) refuseAll(why string) {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	for _, q := range s.list(StateWaiting) {
		if _, err := w.Refuse(q.Seq, why); err != nil && !errors.Is(err, ErrNotWaiting) {
			s.t.Fatal(err)
		}
	}
}

// filesHolding are the files of the list and of what is seen ahead that hold text.
func filesHolding(t *testing.T, d Dir, text string) (holding []string) {
	t.Helper()
	paths := append([]string{d.WaitingDB(), d.WaitingDB() + "-wal"}, d.aheadFiles()...)
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		must(t, err)
		if bytes.Contains(b, []byte(text)) {
			holding = append(holding, p)
		}
	}
	return holding
}

func connectedNow(t *testing.T, d Dir) bool {
	t.Helper()
	_, ok, err := d.Account()
	must(t, err)
	return ok
}

func TestLeave_보내지_못한_것이_있으면_아무것도_바꾸지_않는다(t *testing.T) {
	s := newSending(t)
	s.unsentSave("거절될 사실")
	s.refuseAll("안 받는다")
	s.unsentSave("기다리는 사실")

	var left *UnsentError
	if err := s.d.Disconnect(); !errors.As(err, &left) || left.Counts.Waiting != 1 || left.Counts.Refused != 1 {
		t.Fatalf("%v", err)
	}
	if !connectedNow(t, s.d) || !exists(s.d.DB()) || len(s.list()) != 2 {
		t.Errorf("바뀌었다: %v %v %d", connectedNow(t, s.d), exists(s.d.DB()), len(s.list()))
	}
}

func TestLeave_버리겠다고_하면_연결과_목록을_지운다(t *testing.T) {
	s := newSending(t)
	s.unsentSave("버릴 사실")

	must(t, s.d.Leave(true, nil))

	if connectedNow(t, s.d) || exists(s.d.DB()) || len(s.list()) != 0 || len(s.d.aheadFiles()) != 0 {
		t.Errorf("남았다: %v %d %v", connectedNow(t, s.d), len(s.list()), s.d.aheadFiles())
	}
	if holding := filesHolding(t, s.d, "버릴 사실"); len(holding) != 0 {
		t.Errorf("버린 글이 남았다: %v", holding)
	}
}

func TestLeave_옮기는_동안과_끊은_뒤의_저장은_거절해_잃지_않는다(t *testing.T) {
	s := newSending(t)
	a := s.a
	var during error
	must(t, s.d.Leave(false, func() error {
		_, during = s.sender().write(a, saving("사이에 끼어든 사실", ""))
		return nil
	}))
	if !errors.Is(during, ErrLeaving) {
		t.Errorf("끊는 사이의 저장: %v", during)
	}
	// 끊기 전에 연결을 읽어 둔 프로세스의 저장도 적지 않는다.
	if _, err := s.sender().write(a, saving("끊은 뒤의 사실", "")); !errors.Is(err, ErrLeaving) {
		t.Errorf("끊은 뒤의 저장: %v", err)
	}
	if len(s.list()) != 0 {
		t.Errorf("%+v", s.list())
	}
}

func TestLeave_먼저_확인을_지난_저장도_넣는_트랜잭션에서_거절한다(t *testing.T) {
	s := newSending(t)
	w, err := s.sender().open()
	must(t, err)
	defer w.Close()
	line := Queued{Op: "l-000000000008", Device: s.a.Device, Kind: KindTool, Request: []byte(`{}`)}
	var during error
	must(t, s.d.Leave(false, func() error {
		_, during = w.Add(line, 10)
		return nil
	}))
	_, after := w.Add(line, 10)
	if !errors.Is(during, ErrLeaving) || !errors.Is(after, ErrLeaving) {
		t.Errorf("끊는 사이 %v, 끊은 뒤 %v", during, after)
	}
}

func TestLeave_저장끼리는_서로를_끊는_중으로_보지_않는다(t *testing.T) {
	s := newSending(t)
	var wg sync.WaitGroup
	var turned atomic.Int32
	for range 8 {
		wg.Go(func() {
			for range 50 {
				if s.d.takesWrites(s.a.Device) != nil {
					turned.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := turned.Load(); n != 0 {
		t.Errorf("끊는 이가 없는데 %d번 거절했다", n)
	}
}

func TestLeave_확인한_다음에_들어온_줄은_지우지_않는다(t *testing.T) {
	s := newSending(t)
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	// 확인보다 먼저 시작한 저장의 트랜잭션은 확인이 기다린다.
	tx, err := w.db.Begin()
	must(t, err)
	_, err = tx.Exec(`INSERT INTO writes (op, device, kind, request, state) VALUES ('l-000000000009', ?, ?, '{}', ?)`, s.a.Device, KindTool, StateWaiting)
	must(t, err)
	done := make(chan error, 1)
	go func() { done <- s.d.Disconnect() }()
	waitFor(t, func() bool { return !s.d.mayAdd() })
	must(t, tx.Commit())
	var left *UnsentError
	if err := <-done; !errors.As(err, &left) {
		t.Errorf("들어온 줄을 못 보고 끊었다: %v", err)
	}
	if !connectedNow(t, s.d) || len(s.list()) != 1 {
		t.Error("줄이 없어졌다")
	}
}

func TestConnect_보내지_못한_것이_있으면_다른_연결로_덮지_않는다(t *testing.T) {
	s := newSending(t)
	s.unsentSave("앞 계정의 사실")

	err := s.d.Connect(Account{URL: s.http.URL, Token: "other", Device: "d-other", Name: "노트북"})

	var left *UnsentError
	if now, _, _ := s.d.Account(); !errors.As(err, &left) || now.Device != s.a.Device || len(s.list()) != 1 {
		t.Errorf("%v %+v", err, now)
	}
}

func TestSend_닿지_않은_전송은_답을_못_받은_것으로_남기지_않는다(t *testing.T) {
	s := newSending(t)
	s.http.Close()

	s.waits(saving("끊긴 때의 사실", ""))

	if got := s.list(StateWaiting); len(got) != 1 || got[0].Unsure {
		t.Errorf("%+v", got)
	}
}

func TestTouches_자리의_해시에_목록의_소금을_섞고_비워도_바꾸지_않는다(t *testing.T) {
	s := newSending(t)
	s.unsentSave("소금을 볼 사실")
	salt := s.salt()
	if salt == "" {
		t.Fatal("소금이 없다")
	}
	bare := placeKey("", "title", memory.KindFact, memory.ScopeGlobal, "", memory.TitleKey("소금을 볼 사실"))
	salted := placeKey(salt, "title", memory.KindFact, memory.ScopeGlobal, "", memory.TitleKey("소금을 볼 사실"))
	if touches := s.list()[0].Touches; slices.Contains(touches, bare) || !slices.Contains(touches, salted) {
		t.Errorf("%v (소금 없음 %s, 있음 %s)", touches, bare, salted)
	}
	must(t, s.d.Leave(true, nil))
	if now := s.salt(); now != salt {
		t.Errorf("목록을 비우며 소금이 바뀌었다: %q -> %q", salt, now)
	}
}

func (s *sending) salt() string {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	salt, err := w.salt()
	must(s.t, err)
	return salt
}

func TestForget_지운_글은_목록과_미리_본_파일의_바이트에_남지_않는다(t *testing.T) {
	s := newSending(t)
	m := s.save("지울 비밀 글귀")
	must(t, s.sync())
	s.off()
	s.waits(rewriting(m.ID, "지울 비밀 글귀를 고친 글"))
	s.refuseAll("지울 비밀 글귀를 받지 않는다")
	s.later()
	s.waits(rewriting(m.ID, "지울 비밀 글귀를 또 고친 글"))
	s.on()
	if len(filesHolding(t, s.d, "지울 비밀 글귀")) == 0 {
		t.Fatal("지우기 전에도 글이 없다")
	}

	_, err := s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")
	must(t, err)

	if holding := filesHolding(t, s.d, "지울 비밀 글귀"); len(holding) != 0 {
		t.Errorf("지운 글이 남았다: %v", holding)
	}
}

func TestForget_서버에_닿지_않으면_아무것도_지우지_않는다(t *testing.T) {
	s := newSending(t)
	m := s.save("남을 글")
	must(t, s.sync())
	s.unsentSave("먼저 보낼 글")
	s.http.Close()

	_, err := s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")

	if !errors.Is(err, ErrNotSent) {
		t.Errorf("%v", err)
	}
	if got, _ := s.there(m.ID); got.ID != m.ID {
		t.Error("서버에서 지웠다")
	}
}

func TestForget_보낸_적_없는_새_기억은_서버_없이_목록에서_지운다(t *testing.T) {
	s := newSending(t)
	s.http.Close()
	out := s.unsentSave("보낸 적 없는 글")

	plan, err := s.d.PlanForget([]string{out.Memory.ID})
	must(t, err)
	if !slices.Equal(plan.Local, []string{out.Memory.ID}) || len(plan.Server)+len(plan.Unsure) != 0 {
		t.Fatalf("%+v", plan)
	}
	_, err = s.d.Forget(ForgetPlan{Local: plan.Local}, "", "")
	must(t, err)

	if len(s.list()) != 0 {
		t.Errorf("%+v", s.list())
	}
	if holding := filesHolding(t, s.d, "보낸 적 없는 글"); len(holding) != 0 {
		t.Errorf("지운 글이 남았다: %v", holding)
	}
}

func TestForget_보냈는데_답이_없는_새_기억은_보냈는지_모른다(t *testing.T) {
	s := newSending(t)
	s.off()
	out := s.waits(saving("답이 없던 글", ""))

	plan, err := s.d.PlanForget([]string{out.Memory.ID})
	must(t, err)

	if !slices.Equal(plan.Unsure, []string{out.Memory.ID}) || len(plan.Local)+len(plan.Server) != 0 {
		t.Errorf("%+v", plan)
	}
	if _, err := s.d.Forget(ForgetPlan{Local: plan.Unsure}, "", ""); !errors.Is(err, ErrUnsure) || len(s.list()) != 1 {
		t.Errorf("답이 없던 줄을 지웠다: %v %d", err, len(s.list()))
	}
}

func TestSync_다른_기기에서_지운_기억의_글을_지우고_버린_수를_알린다(t *testing.T) {
	s := newSending(t)
	m := s.save("먼 곳에서 지울 글귀")
	must(t, s.sync())
	s.unsentSave("남길 글")
	s.goAway()
	s.waits(rewriting(m.ID, "먼 곳에서 지울 글귀를 고친 글"))
	st, err := memory.Open(s.server())
	must(t, err)
	_, err = st.Forget(memory.ForgetInput{IDs: []string{m.ID}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}})
	must(t, err)
	must(t, st.Close())

	must(t, s.sync())

	if holding := filesHolding(t, s.d, "먼 곳에서 지울 글귀"); len(holding) != 0 {
		t.Errorf("지운 글이 남았다: %v", holding)
	}
	kinds := []string{}
	for _, n := range s.notices() {
		kinds = append(kinds, n.Kind+" "+string(n.Args))
	}
	if !strings.Contains(strings.Join(kinds, "\n"), NoticeDropped+` {"count":1}`) {
		t.Errorf("%v", kinds)
	}
}

func TestKeep_거절된_새_기억은_마지막_글로_들이고_마지막이_치움이면_들이지_않는다(t *testing.T) {
	s := newSending(t)
	s.goAway()
	said := saving("남길 새 글", "")
	args := said.Args.(mcpserver.SaveIn)
	args.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "남기라는 말"}
	said.Args, said.Save.Source = args, memory.Source{Kind: memory.SourceQuote, Excerpt: "남기라는 말"}
	kept := s.waits(said)
	s.waits(rewriting(kept.Memory.ID, "고친 뒤의 글"))
	gone := s.unsentSave("치운 새 글")
	s.waits(mcpserver.Sending{Name: "memory_update", Args: mcpserver.UpdateIn{ID: gone.Memory.ID, Action: "remove"}})
	s.refuseAll("안 받는다")
	mine, err := memory.Open(s.t.TempDir() + "/memory.db")
	must(t, err)
	defer mine.Close()

	got, err := s.d.Keep(mine)
	must(t, err)

	if !slices.Equal(got.Kept, []string{kept.Memory.ID}) {
		t.Fatalf("%+v", got)
	}
	all, err := mine.Export()
	must(t, err)
	in := all[slices.IndexFunc(all, func(m memory.Memory) bool { return m.ID == kept.Memory.ID })]
	if in.Body != "고친 뒤의 글" || len(in.Sources) != 1 || in.Sources[0].Excerpt != "남기라는 말" {
		t.Errorf("%+v", in)
	}
}

func TestStrip_지운_기억만_쓰던_자리의_해시는_남는_줄에서도_지운다(t *testing.T) {
	s := newSending(t)
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	salt, err := w.salt()
	must(t, err)
	seat := placeKey(salt, "title", memory.KindFact, memory.ScopeGlobal, "", memory.TitleKey("지울 자리"))
	_, err = w.Add(Queued{Op: "l-000000000007", Device: s.a.Device, Kind: KindTool, Request: []byte(`{}`), Touches: []string{seat, "other"},
		Seen: map[string]memory.Basis{"m-gone": {Content: memory.Content{Kind: memory.KindFact, Scope: memory.ScopeGlobal, Title: "지울 자리"}}}}, 10)
	must(t, err)

	_, _, err = stripOne(w, "m-gone")
	must(t, err)

	if got := s.list(); len(got) != 1 || !slices.Equal(got[0].Touches, []string{"other"}) {
		t.Errorf("%+v", got)
	}
}

// elsewhere makes a memory that waits to be edited here and is then deleted for good at the server.
func (s *sending) deletedThere(body string) memory.Memory {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	m := s.save(body)
	must(s.t, s.sync())
	s.goAway()
	s.waits(rewriting(m.ID, body+"를 고친 글"))
	st, err := memory.Open(s.server())
	must(s.t, err)
	defer st.Close()
	_, err = st.Forget(memory.ForgetInput{IDs: []string{m.ID}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}})
	must(s.t, err)
	return m
}

func (s *sending) droppedOnce() {
	s.t.Helper()
	var dropped []string
	for _, n := range s.notices() {
		if n.Kind == NoticeDropped {
			dropped = append(dropped, string(n.Args))
		}
	}
	if !slices.Equal(dropped, []string{`{"count":1}`}) {
		s.t.Errorf("버린 수: %v", dropped)
	}
}

func TestSync_빼기가_바쁘면_받은_것을_넣지_않고_다음에_다시_한다(t *testing.T) {
	s := newSending(t)
	m := s.deletedThere("바쁠 때 지울 글귀")
	was := s.d.position()
	other, err := s.d.OpenWaiting()
	must(t, err)
	defer other.Close()
	rows, err := other.db.Query(`SELECT seq FROM writes`)
	must(t, err)
	rows.Next()

	if err := s.sync(); err == nil {
		t.Error("빼지 못했는데 받았다고 한다")
	}
	if now := s.d.position(); now != was {
		t.Errorf("받은 자리가 넘어갔다: %+v", now)
	}
	must(t, rows.Close())
	must(t, s.sync())

	if holding := filesHolding(t, s.d, "바쁠 때 지울 글귀"); len(holding) != 0 || s.d.position() == was {
		t.Errorf("%v %s", holding, m.ID)
	}
	s.droppedOnce()
}

func TestSync_뺀_뒤_넣기_전에_그쳐도_글이_남지_않고_한_번만_센다(t *testing.T) {
	s := newSending(t)
	s.deletedThere("그칠 때 지울 글귀")
	page, err := s.d.Client(s.a).Changes(t.Context(), s.d.position())
	must(t, err)
	st, err := memory.Open(s.d.DB())
	must(t, err)
	page.Schema = 0 // 넣기가 실패한다
	if err := s.d.applyPage(st, page); err == nil {
		t.Fatal("넣었다")
	}
	must(t, st.Close())
	if holding := filesHolding(t, s.d, "그칠 때 지울 글귀"); len(holding) != 0 {
		t.Errorf("지운 글이 남았다: %v", holding)
	}

	must(t, s.sync())
	s.droppedOnce()
}

func TestLeave_기다리던_저장에는_목록에_남았다고_하지_않는다(t *testing.T) {
	s := newSending(t)
	q := s.queue(saving("옮겨지는 글", ""))
	x := s.sender()
	w, err := x.open()
	must(t, err)
	defer w.Close()
	if err := x.overheard(w, s.a, q, false, ErrBusy); !errors.Is(err, ErrQueued) {
		t.Errorf("끊지 않았는데: %v", err)
	}
	must(t, s.d.Leave(true, nil))
	if err := x.overheard(w, s.a, q, false, ErrBusy); !errors.Is(err, ErrListGone) {
		t.Errorf("%v", err)
	}
	if over, _, err := x.read(w, s.a.Device, q.Seq); !over || !errors.Is(err, ErrListGone) {
		t.Errorf("%v %v", over, err)
	}
}

func TestLeave_옮기기_전에_필요한_잠금을_모두_쥔다(t *testing.T) {
	s := newSending(t)
	s.unsentSave("옮길 글")
	mine, err := memory.Open(t.TempDir() + "/memory.db")
	must(t, err)
	defer mine.Close()

	must(t, s.d.Leave(false, func() error {
		for _, name := range []string{"send.lock", "sync.lock", "ahead.lock"} {
			unlock, ok, err := filelock.Lock(filepath.Join(string(s.d), name), 0)
			must(t, err)
			if ok {
				unlock()
				t.Errorf("%s을 쥐지 않고 옮긴다", name)
			}
		}
		_, err := s.d.Keep(mine) // 쥔 채로 옮길 수 있다
		return err
	}))
}

func TestForget_서버에서_지우고_글을_못_빼면_다시_해서_뺀다(t *testing.T) {
	s := newSending(t)
	m := s.save("못 빼는 글귀")
	must(t, s.sync())
	s.goAway()
	s.waits(rewriting(m.ID, "못 빼는 글귀를 고친 글"))
	other, err := s.d.OpenWaiting()
	must(t, err)
	defer other.Close()
	rows, err := other.db.Query(`SELECT seq FROM writes`)
	must(t, err)
	rows.Next()

	out, err := s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")
	if err == nil || !slices.Equal(out.Forgotten, []string{m.ID}) {
		t.Fatalf("%+v %v", out, err)
	}
	must(t, rows.Close())

	_, err = s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")
	must(t, err)
	if holding := filesHolding(t, s.d, "못 빼는 글귀"); len(holding) != 0 {
		t.Errorf("지운 글이 남았다: %v", holding)
	}
}

func TestForget_서버에_지울_것이_없으면_서버에_묻지_않는다(t *testing.T) {
	s := newSending(t)
	var asked atomic.Int32
	serve := s.http.Config.Handler
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		serve.ServeHTTP(w, r)
	})

	_, _, err := s.d.stripGone(nil)

	must(t, err)
	if n := asked.Load(); n != 0 {
		t.Errorf("%d번 물었다", n)
	}
}
