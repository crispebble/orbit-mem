package cloud

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const killAt = "ORBIT_MEM_TEST_KILL"

// 프로세스가 어디에서 죽어도, 줄이 된 쓰기는 한 번 적히고 줄이 되지 못한 쓰기는 다시 해도 하나다.
func TestOffline_진짜_프로세스를_어디에서_죽여도_한_번씩만_적힌다(t *testing.T) {
	const left = stop("left") // 목록에서 지운 뒤
	testtier.Heavy(t, "하위 프로세스, SQLite, localhost 서버")
	if at, dir, ok := strings.Cut(os.Getenv(killAt), "|"); ok { // 아래가 띄운 프로세스다
		x := newSender(Dir(dir))
		x.pause = func(here stop) {
			if string(here) == at {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		}
		a, _, err := x.Account()
		must(t, err)
		_, _ = x.write(a, saving("죽으며 쓴 사실", ""))
		x.pause(left)
		t.Fatal("죽지 않았다")
	}
	for name, x := range map[string]struct {
		at    stop
		off   bool
		ahead bool   // 앞서 기다리는 것이 있다
		state string // 죽은 뒤 그 줄의 상태. 비면 목록에 없다
		there bool   // 죽은 뒤 서버에 있다
	}{
		"목록에 적은 뒤":            {stopAdded, false, false, StateWaiting, false},
		"서버가 적은 뒤":            {stopAnswered, false, false, StateWaiting, true},
		"사본에 반영한 뒤":           {stopApplied, false, false, StateSent, true},
		"목록에서 지운 뒤":           {left, false, false, "", true},
		"미리 본 파일을 만드는 중":      {stopMaking, true, false, StateWaiting, false},
		"앞줄이 있어 먼저 파일을 만드는 중": {stopMaking, true, true, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			want := []string{"있던 사실", "죽으며 쓴 사실"}
			_, err := s.write(saving("있던 사실", ""))
			must(t, err)
			if x.off {
				s.off()
			}
			if x.ahead {
				s.waits(saving("앞서 기다리던 사실", ""))
				want = append(want, "앞서 기다리던 사실")
				w, err := s.d.OpenWaiting()
				must(t, err)
				must(t, errors.Join(w.SetMeta(MetaAway, ""), w.Close())) // 바로 보내 보고, 끊겨서 파일을 만든다
				for _, p := range s.d.aheadFiles() {
					must(t, os.Remove(p))
				}
			}
			cmd := exec.Command(os.Args[0], "-test.run=^"+strings.Split(t.Name(), "/")[0]+"$")
			cmd.Env = append(os.Environ(), killAt+"="+string(x.at)+"|"+string(s.d))
			out, err := cmd.CombinedOutput()
			var died *exec.ExitError
			if !errors.As(err, &died) || died.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("죽지 않았다: %v\n%s", err, out)
			}
			state := ""
			for _, q := range s.list() {
				if strings.Contains(string(q.Request), "죽으며 쓴 사실") {
					state = q.State
				}
			}
			if there := slices.Contains(titles(t, s.server()), "죽으며 쓴 사실"); state != x.state || there != x.there {
				t.Errorf("죽은 뒤 줄은 %q이고 서버에 있나 %v, 바랐던 것 %+v", state, there, x)
			}
			s.on()
			if state == "" && !x.there { // 답하지도, 목록에 적지도 못했으니 쓴 쪽이 다시 한다
				_, err := s.write(saving("죽으며 쓴 사실", ""))
				must(t, err)
			}
			s.done()
			s.once(want...)
		})
	}
}

// 두 곳에 걸친 세션의 되돌리기는 끊긴 동안에도 두 곳을 함께 되돌린다. 서버 쪽을 못 하면 어느 쪽도 하지 않고 줄도 남기지 않는다.
func TestOffline_두_곳에_걸친_세션은_함께_되돌리거나_그대로_둔다(t *testing.T) {
	setUp := func(t *testing.T) (c computer, there, here mcpserver.SaveOut) {
		c = computers(t, 0)[0]
		save := func(title string) mcpserver.SaveOut {
			out, err := c.tools.Save(mcpserver.SaveIn{Kind: memory.KindFact, Title: title, Body: title, AppliesTo: "user", Source: mcpserver.SourceIn{Kind: memory.SourceWork}})
			must(t, err)
			return out
		}
		there = save("서버의 것")
		c.here.Store(true)
		here = save("이 컴퓨터의 것")
		return c, there, here
	}
	state := func(t *testing.T, c computer, id string) string {
		m, err := c.local.Get(id)
		must(t, err)
		return m.State
	}
	t.Run("함께", func(t *testing.T) {
		c, there, here := setUp(t)
		c.unplug()
		did, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"})
		if err != nil || did.Unsent == "" || len(did.Reverted) != 2 {
			t.Fatalf("%+v %v", did, err)
		}
		if m := c.sending.here(there.Memory.ID); m.State != memory.StateRemoved || state(t, c, here.Memory.ID) != memory.StateRemoved {
			t.Errorf("서버 쪽 %s, 이 컴퓨터 쪽 %s", m.State, state(t, c, here.Memory.ID))
		}
		c.plug()
		c.done()
		if m := c.serverMemory(there.Memory.ID); m.State != memory.StateRemoved {
			t.Errorf("%+v", m)
		}
	})
	// 한쪽의 것을 먼저 되돌렸으면 남은 쪽만 되돌린다. 이 컴퓨터 쪽에 남은 것이 없는 것은 거절이 아니다.
	t.Run("이 컴퓨터의 것을 먼저 되돌린 뒤", func(t *testing.T) {
		c, there, here := setUp(t)
		_, err := c.tools.Revert(mcpserver.RevertIn{Change: here.ChangeID})
		must(t, err)
		if did, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"}); err != nil || !slices.Equal(did.Reverted, []string{there.ChangeID}) {
			t.Errorf("%+v %v", did, err)
		}
		if m := c.serverMemory(there.Memory.ID); m.State != memory.StateRemoved {
			t.Errorf("%+v", m)
		}
		nothing := i18n.Errorf("memory.err.session_nothing", memory.ErrInvalid, "s-0").Error()
		if did, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"}); err == nil || err.Error() != nothing { // 둘 다 없다
			t.Errorf("%+v %v", did, err)
		}
	})
	t.Run("서버의 것을 먼저 되돌린 뒤", func(t *testing.T) {
		c, there, here := setUp(t)
		_, err := c.tools.Revert(mcpserver.RevertIn{Change: there.ChangeID})
		must(t, err)
		if did, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"}); err == nil || state(t, c, here.Memory.ID) != memory.StateCurrent {
			t.Errorf("%+v %v", did, err)
		}
	})
	for name, known := range map[string]bool{"끊긴 것을 알 때 그대로": true, "보내다 끊길 때 그대로": false} {
		t.Run(name, func(t *testing.T) {
			c, there, here := setUp(t)
			c.unplug()
			lines := 0
			if known {
				c.waits(saving("끊긴 것을 알게 한 사실", ""))
				must(t, os.Remove(c.aheadFile()))
				lines = 1
			}
			undo := c.noSpace()
			_, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"})
			undo()
			if err == nil || len(c.list()) != lines {
				t.Errorf("%v, 줄 %+v", err, c.list())
			}
			c.plug()
			c.done()
			if m := c.serverMemory(there.Memory.ID); m.State != memory.StateCurrent || state(t, c, here.Memory.ID) != memory.StateCurrent {
				t.Errorf("서버 쪽 %s, 이 컴퓨터 쪽 %s", m.State, state(t, c, here.Memory.ID))
			}
		})
	}
}

// 되돌릴 수 있는지 미리 해 보는 동안에도 같은 프로세스의 다른 저장은 저장된다.
func TestOffline_두_곳의_되돌리기와_함께_온_저장이_실패하지_않는다(t *testing.T) {
	c := computers(t, 0)[0]
	save := func(tl mcpserver.Tools, title string) error {
		_, err := tl.Save(mcpserver.SaveIn{Kind: memory.KindFact, Title: title, Body: title, AppliesTo: "user", Source: mcpserver.SourceIn{Kind: memory.SourceWork}})
		return err
	}
	other := mcpserver.NewTools(c.local, mcpserver.Options{Actor: memory.ActorUser, TrustLimit: memory.TrustOwner, Session: "s-other"})
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := save(other, fmt.Sprint("함께 온 사실 ", n)); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for n := range 8 {
		c.here.Store(false)
		must(t, save(c.tools, fmt.Sprint("서버의 것 ", n)))
		c.here.Store(true)
		must(t, save(c.tools, fmt.Sprint("이 컴퓨터의 것 ", n)))
		if _, err := c.tools.Revert(mcpserver.RevertIn{Session: "s-0"}); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	<-done
}

// 겹치는 줄만 있는 목록에서도 늘 실패하는 줄 하나가 뒤를 영영 막지 않는다: 그사이 서버가 다른 저장을 받았으면 하루 뒤에 거절하고, 뒤의
// 고침은 쓴 사람이 본 대로 적용된다. 받은 저장이 없으면 쓰기가 통째로 고장 난 것일 수 있어 기다린다.
func TestOffline_겹치는_줄만_있으면_서버가_다른_저장을_받은_하루_뒤에만_거절한다(t *testing.T) {
	for name, others := range map[string]bool{"다른 저장이 나간다": true, "나가는 저장이 없다": false} {
		t.Run(name, func(t *testing.T) { failsBehind(t, others) })
	}
}

func failsBehind(t *testing.T, others bool) {
	s := computers(t, 0)[0]
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.off()
	s.waits(rewriting(was.Memory.ID, "늘 실패하는 글"))
	s.waits(rewriting(was.Memory.ID, "뒤의 글"))
	s.on()
	s.only("늘 실패하는 글", 500, broken)
	for hour := range 14 {
		if others {
			s.queue(saving(fmt.Sprint("다른 저장 ", hour), ""))
		}
		_, err := s.d.Drain(t.Context(), time.Second)
		must(t, err)
		must(t, s.sync())
		if len(s.list(StateRefused)) > 0 {
			break
		}
		if m := s.sending.here(was.Memory.ID); m.Body != "뒤의 글" {
			t.Fatalf("기다리는 동안 읽은 것 %+v", m)
		}
		w, err := s.d.OpenWaiting()
		must(t, err)
		w.Now = func() time.Time { return time.Now().Add(*s.skew) } // 받은 때는 시험의 시계를 모른다
		must(t, errors.Join(w.setTime(metaReached), w.Close()))
		*s.skew += 2 * time.Hour
	}
	if !others {
		if got := s.list(StateWaiting); len(got) != 2 {
			t.Fatalf("받은 저장이 없는데 거절했다: %+v", s.list())
		}
		s.ask(nil)
	}
	_, err = s.d.Drain(t.Context(), time.Second)
	must(t, err)
	must(t, s.sync())
	if got := s.list(); !others && len(got) != 0 || others && (len(got) != 1 || got[0].State != StateRefused || got[0].Why != ErrLineFails.Error()) {
		t.Errorf("%+v", got)
	}
	if m := s.serverMemory(was.Memory.ID); m.Body != "뒤의 글" {
		t.Errorf("%+v", m)
	}
}

// 비행기에서 저장하고 이튿날, 또는 40일 뒤에 잇는다. 서버와 다른 컴퓨터에는 쓴 때로 보이고, 7일짜리의 만료일도 쓴 때부터다.
func TestOffline_오래_지나_보내도_쓴_때의_것으로_적힌다(t *testing.T) {
	for name, ago := range map[string]time.Duration{"이튿날": 24 * time.Hour, "40일 뒤": 40 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			o := s.beside("데스크톱")
			was, err := o.write(saving("있던 사실", ""))
			must(t, err)
			must(t, s.sync())
			s.off()
			// 서버의 시계는 못 옮기니 쓰는 때를 앞으로 당긴다: 사본의 기억은 그보다 앞선 것이어야 한다
			old := time.Now().Add(-ago)
			for _, path := range []string{s.server(), s.d.DB(), o.d.DB()} {
				st, err := memory.Open(path)
				must(t, err)
				for _, stmt := range []string{`UPDATE memories SET created_at=created_at-?, updated_at=updated_at-?`, `UPDATE ledger SET at=at-? WHERE at>?`} {
					_, err = st.DB().Exec(stmt, 2*ago.Milliseconds(), 2*ago.Milliseconds())
					must(t, err)
				}
				must(t, st.Close())
			}
			s.now = old
			made := s.waits(mcpserver.Sending{Name: "memory_save", ArgsHash: "한 주",
				Args: mcpserver.SaveIn{Kind: memory.KindFact, Title: "한 주만 맞는 사실", AppliesTo: "user", Retention: memory.RetentionVolatile, TTLDays: 7, Source: mcpserver.SourceIn{Kind: memory.SourceWork}},
				Save: &memory.SaveInput{Kind: memory.KindFact, Title: "한 주만 맞는 사실", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceWork}}})
			s.waits(rewriting(was.Memory.ID, "비행기에서 고친 글"))
			near := func(what string, got, want int64) {
				t.Helper()
				if d := time.Duration(got-want) * time.Millisecond; d < 0 || d > time.Minute {
					t.Errorf("%s: 바랐던 때와 %s 다르다", what, d)
				}
			}
			week := old.Add(7 * 24 * time.Hour).UnixMilli()
			near("답의 만료일", made.Memory.ExpiresAt, week)
			s.now = time.Now()
			s.on()
			s.done()
			s.done()
			must(t, o.sync())
			for who, d := range map[string]Dir{"이 컴퓨터": s.d, "다른 컴퓨터": o.d} {
				st, _, err := memory.OpenRead(d.DB())
				must(t, err)
				m, err := st.Get(made.Memory.ID)
				must(t, err)
				near(who+"의 쓴 때", m.CreatedAt, old.UnixMilli())
				near(who+"의 만료일", m.ExpiresAt, week)
				edited, err := st.Get(was.Memory.ID)
				must(t, err)
				near(who+"의 고친 때", edited.UpdatedAt, old.UnixMilli())
				if edited.Body != "비행기에서 고친 글" || edited.Version != 2 || m.Version != 1 {
					t.Errorf("%s: %+v %+v", who, edited, m)
				}
				must(t, st.Close())
			}
		})
	}
}

// 읽기 전용이 된 뒤에도 아직 보내지 않은 새 기억은 목록에서 고치고 치운다. 새 저장은 이 컴퓨터에 하고, 서버의 기억은 고치지 못한다. 권한이
// 돌아오면 기다리던 것이 차례대로 간다.
func TestOffline_읽기_전용이_된_뒤에도_보내지_않은_기억은_고친다(t *testing.T) {
	c := computers(t, 0)[0]
	fact := func(title string) (mcpserver.SaveOut, error) {
		return c.tools.Save(mcpserver.SaveIn{Kind: memory.KindFact, Title: title, Body: title, AppliesTo: "user", Source: mcpserver.SourceIn{Kind: memory.SourceWork}})
	}
	there, err := fact("서버의 사실")
	must(t, err)
	c.unplug()
	made, err := fact("보내지 않은 사실")
	must(t, err)
	gone, err := fact("치울 사실")
	must(t, err)
	access := func(a server.Access) { must(t, c.accounts.SetAccess(c.user.ID, c.a.Device, a)) }
	access(server.AccessRead)
	c.plug()
	c.drain()
	if !c.d.ReadOnly() {
		t.Fatal("읽기 전용인 것을 모른다")
	}
	if out, err := fact("새 사실"); err != nil || out.Space != mcpserver.SpaceDevice || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	body := "고친 글"
	if out, err := c.tools.Update(mcpserver.UpdateIn{ID: made.Memory.ID, Body: &body}); err != nil || out.Unsent == "" || out.Memory.Body != body {
		t.Errorf("%+v %v", out, err)
	}
	if out, err := c.tools.Update(mcpserver.UpdateIn{ID: gone.Memory.ID, Action: "remove"}); err != nil || out.Unsent == "" {
		t.Errorf("%+v %v", out, err)
	}
	n := len(c.list())
	if out, err := c.tools.Update(mcpserver.UpdateIn{ID: there.Memory.ID, Body: &body}); err == nil || len(c.list()) != n {
		t.Errorf("서버의 기억을 고쳤다: %+v %v", out, err)
	}
	if got := c.list(StateWaiting); len(got) != 4 {
		t.Errorf("줄 %d개", len(got))
	}
	access(server.AccessWrite)
	must(t, c.sync())
	c.done()
	if m, splits := c.there(made.Memory.ID); m.Body != body || splits != 0 {
		t.Errorf("%+v, 갈라짐 %d", m, splits)
	}
	if m := c.serverMemory(gone.Memory.ID); m.State != memory.StateRemoved {
		t.Errorf("%+v", m)
	}
	c.once("서버의 사실", "보내지 않은 사실", "치울 사실")
}

// 사본을 처음부터 다시 받는 사이에 저장한다.
func TestOffline_처음부터_다시_받는_사이의_저장도_남고_받은_뒤_보인다(t *testing.T) {
	s := newSending(t)
	_, err := s.write(saving("있던 사실", ""))
	must(t, err)
	s.off()
	s.waits(saving("앞의 사실", ""))
	begun, finish := make(chan struct{}, 1), make(chan struct{})
	serve := s.http.Config.Handler
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathChanges {
			select {
			case begun <- struct{}{}:
			default:
			}
			<-finish
		}
		serve.ServeHTTP(w, r)
	})
	st, err := memory.Open(s.server())
	must(t, err)
	_, err = st.DB().Exec(`UPDATE space_clock SET epoch='other'`) // 서버를 백업으로 되살린 것처럼 자리가 이어지지 않는다
	must(t, errors.Join(err, st.Close()))
	synced := make(chan error, 1)
	go func() { _, err := s.d.Sync(t.Context(), 20*time.Second); synced <- err }()
	select {
	case <-begun:
	case err := <-synced:
		t.Fatalf("처음부터 받지 않았다: %v", err)
	}
	s.waits(saving("받는 사이의 사실", ""))
	if texts, _ := currentTexts(t, s.d.OpenView); !texts["받는 사이의 사실"] || !texts["앞의 사실"] || !texts["있던 사실"] {
		t.Errorf("받는 사이 %v", texts)
	}
	close(finish)
	must(t, <-synced)
	if texts, _ := currentTexts(t, s.d.OpenView); !texts["받는 사이의 사실"] || !texts["앞의 사실"] || !texts["있던 사실"] {
		t.Errorf("받은 뒤 %v", texts)
	}
	s.on()
	s.done()
	s.once("있던 사실", "앞의 사실", "받는 사이의 사실")
}

// 답을 잃은 키의 저장을 끊긴 채 여러 번 다시 해도 id가 같고 서버에는 하나다. 같은 키에 다른 글이면 거절한다.
func TestOffline_같은_키로_다시_저장하면_같은_id이고_하나만_적힌다(t *testing.T) {
	s := newSending(t)
	s.ask(func(_ http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		serve(discard{})
		panic(http.ErrAbortHandler)
	})
	lost := s.waits(saving("답을 잃은 사실", "k-1"))
	s.off()
	first := s.waits(saving("끊긴 채 쓴 사실", "k-2"))
	for range 2 {
		if again := s.waits(saving("끊긴 채 쓴 사실", "k-2")); again.Memory.ID != first.Memory.ID || again.ChangeID != first.ChangeID {
			t.Errorf("%+v, 처음 %+v", again, first)
		}
		if again := s.waits(saving("답을 잃은 사실", "k-1")); again.Memory.ID != lost.Memory.ID {
			t.Errorf("%+v, 처음 %+v", again, lost)
		}
	}
	if out, err := s.write(saving("같은 키의 다른 글", "k-2")); err == nil {
		t.Errorf("%+v", out)
	}
	s.on()
	s.done()
	s.once("답을 잃은 사실", "끊긴 채 쓴 사실")
	if m := s.serverMemory(first.Memory.ID); m.Title != "끊긴 채 쓴 사실" {
		t.Errorf("%+v", m)
	}
}

type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return io.Discard.Write(b) }
func (discard) WriteHeader(int)             {}

// 떠 있는 프로세스는 아무도 부르지 않아도 서버가 돌아온 것을 알아 보낸다. 다른 컴퓨터에는 알려 준 id로 나온다.
func TestOffline_떠_있는_프로세스가_스스로_보내고_다른_컴퓨터가_같은_id로_받는다(t *testing.T) {
	if time.Minute+awayFor > 2*time.Minute || resendEvery > time.Minute {
		t.Errorf("돌아온 뒤 2분 안에 보내지 못한다: 쉬는 때 %s, 되풀이 %s", awayFor, resendEvery)
	}
	shortAway(t, 50*time.Millisecond)
	was := resendEvery
	resendEvery = 20 * time.Millisecond
	t.Cleanup(func() { resendEvery = was })
	s := newSending(t)
	o := s.beside("데스크톱")
	s.off()
	r := s.d.NewResender()
	defer r.Close()
	made := s.waits(saving("끊긴 채 쓴 사실", ""))
	r.Wake()
	time.Sleep(200 * time.Millisecond)
	if got := s.list(); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	s.ask(nil)
	for deadline := time.Now().Add(20 * time.Second); len(s.list()) != 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	s.once("끊긴 채 쓴 사실")
	must(t, o.sync())
	if m := o.here(made.Memory.ID); m.Title != "끊긴 채 쓴 사실" {
		t.Errorf("%+v", m)
	}
}

// 서버에 닿지 않을 때의 답도 가까운 기억을 알려 준다: 앞서 쓰고 아직 보내지 못한 것과 겹치는 저장을 부른 쪽이 본다.
func TestOffline_닿지_않을_때의_답도_가까운_기억을_알려_준다(t *testing.T) {
	s := newSending(t)
	s.off()
	s.waits(saving("배포 공지는 하루 전에 올린다", ""))
	if out := s.waits(saving("배포 공지는 팀 채널에 미리 알린다", "")); !strings.Contains(out.Near, "배포 공지는 하루 전에 올린다") {
		t.Errorf("답이 %+v", out)
	}
}

// 쌓인 줄이 많아 도구가 기다리는 안에 미리 본 파일을 만들지 못했어도, 떠 있는 프로세스가 뒤에서 이어 만든다: 서버에 닿지 않아도,
// 다시 보낼 때가 아니어도 찾기에 나온다.
func TestOffline_기다리는_안에_못_만든_파일을_떠_있는_프로세스가_뒤에서_만든다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	s.off()
	s.waits(saving("끊긴 것을 알게 한 사실", ""))
	r := s.d.NewResender()
	defer r.Close()
	sees := func(title string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if got, _ := currentTexts(t, s.d.OpenView); got[title] {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("나오지 않는다: %v", got)
			}
		}
	}
	for _, title := range []string{"자던 프로세스가 볼 사실", "깨어 있는 프로세스가 볼 사실"} {
		undo := s.holdAhead()
		s.waits(saving(title, ""))
		undo()
		if got, _ := currentTexts(t, s.d.OpenView); got[title] {
			t.Fatal("파일을 만들지 못한 채 답한 것이 아니다")
		}
		asked := len(s.got)
		r.Wake()
		sees(title)
		if n := len(s.got) - asked; n != 0 {
			t.Errorf("방금 시도한 것을 %d번 더 보냈다", n)
		}
	}
}
