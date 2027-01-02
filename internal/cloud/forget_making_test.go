package cloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const gonewords = "qzxwvkjhgq"

// forgetWay is one way in which a memory with gonewords is deleted for good while writes that hold them wait.
type forgetWay struct {
	name string
	// prepare has a write that holds the words wait and gives how the memory is deleted.
	prepare func(s *sending) (forget func() error)
	offline bool // the server is not needed
}

var forgetWays = []forgetWay{
	{"보낸 적 없는 기억", func(s *sending) func() error {
		id := s.unsentSave(gonewords + " 보내지 않은 글").Memory.ID
		s.unsentSave("남을 사실")
		return func() error {
			_, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", "")
			return err
		}
	}, true},
	{"서버에 있는 기억", func(s *sending) func() error {
		id := s.editedHere()
		return func() error {
			_, err := s.d.Forget(ForgetPlan{Server: []string{id}}, "", "")
			return err
		}
	}, false},
	{"다른 컴퓨터가 지운 기억", func(s *sending) func() error {
		id := s.editedHere()
		s.theirs(func(st *memory.Store) error {
			_, err := st.Forget(memory.ForgetInput{IDs: []string{id}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}})
			return err
		})
		return s.sync
	}, false},
}

// editedHere makes a memory that the server has and whose edit waits here, both with gonewords.
func (s *sending) editedHere() string {
	s.t.Helper()
	m := s.save(gonewords + " 서버의 글")
	must(s.t, s.sync())
	s.goAway()
	s.waits(rewriting(m.ID, gonewords+" 고친 글"))
	s.waits(saving("남을 사실", ""))
	return m.ID
}

// gonefrom fails when a file of the folder holds gonewords, or when they are read there.
func (s *sending) gonefrom(when string) {
	s.t.Helper()
	if found := filesWith(s.t, string(s.d), gonewords); len(found) > 0 {
		s.t.Errorf("%s: %v에 지운 글이 남았다", when, found)
	}
	bodies, _ := currentTexts(s.t, s.d.OpenView)
	for body := range bodies {
		if strings.Contains(body, gonewords) {
			s.t.Errorf("%s: 지운 글이 읽힌다: %q", when, body)
		}
	}
}

// making runs a refresh that makes the file seen ahead anew, and do once it gets to at.
func (s *sending) making(at stop, do func()) error {
	s.t.Helper()
	x, did := s.sender(), false
	x.pause = func(now stop) {
		if now == at && !did {
			did = true
			do()
		}
	}
	err := x.refresh(s.t.Context())
	if !did {
		s.t.Errorf("%s에 닿지 않았다: %v", at, err)
	}
	return err
}

// 수백 줄이면 만드는 데 몇 초가 걸린다. 그사이 지워도 지우기는 되고, 만들던 파일은 쓰이지 않는다.
func TestForget_미리_본_파일을_만드는_사이_지워도_어느_파일에도_글이_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for _, way := range forgetWays {
		for lines, unfilled := range map[string]bool{"채운 줄": false, "채우지 못한 줄": true} {
			for _, at := range []stop{stopFilling, stopMaking} {
				t.Run(way.name+"/"+lines+"/"+string(at), func(t *testing.T) {
					s := newSending(t)
					forget := way.prepare(s)
					must(t, s.d.dropAhead())
					if unfilled {
						s.unfill(1)
					}
					shortAhead(t) // 만드는 데 걸리는 시간이 다른 쓰기가 기다리는 시간보다 길다
					done := make(chan error, 1)
					_ = s.making(at, func() {
						go func() { done <- forget() }()
						time.Sleep(600 * time.Millisecond)
					})
					if err := <-done; err != nil {
						t.Errorf("지우지 못했다: %v", err)
					}
					s.gonefrom("지운 뒤")
					must(t, s.sender().refresh(t.Context()))
					s.gonefrom("다시 만든 뒤")
					if bodies, _ := currentTexts(t, s.d.OpenView); len(bodies) != 1 {
						t.Errorf("남을 사실만 읽혀야 한다: %v", bodies)
					}
				})
			}
		}
	}
}

// shortStrip has a delete give up soon on what another process holds.
func shortStrip(t *testing.T) {
	t.Helper()
	was := stripWait
	stripWait = 200 * time.Millisecond
	t.Cleanup(func() { stripWait = was })
}

// 만들던 프로세스가 멈춰 있으면 지우기는 실패라고 답하고, 깨어난 쪽은 그 파일을 쓰지 않는다. 다시 지우면 된다.
func TestForget_만들던_쪽이_멈춰_있으면_실패라고_답하고_다시_하면_지워진다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for _, way := range forgetWays {
		for _, at := range []stop{stopFilling, stopMaking} {
			t.Run(way.name+"/"+string(at), func(t *testing.T) {
				s := newSending(t)
				forget := way.prepare(s)
				must(t, s.d.dropAhead())
				shortStrip(t)
				var err error
				if made := s.making(at, func() { err = forget() }); !errors.Is(made, errErased) {
					t.Errorf("만들던 것을 그만두지 않았다: %v", made)
				}
				if !errors.Is(err, ErrEraseBusy) {
					t.Errorf("%v", err)
				}
				if left := s.d.aheadFiles(); len(left) > 0 || exists(s.d.aheadPath()) {
					t.Errorf("만들던 파일이 남았다: %q", left)
				}
				if way.offline {
					s.http.Close()
				}
				must(t, forget())
				s.gonefrom("다시 지운 뒤")
			})
		}
	}
}

// 지우기가 실패로 답한 까닭마다 지운 것과 남은 것을 사실대로 가린다.
func TestForget_멈춘_쪽_때문에_못_지우면_서버에_있던_것만_지웠다고_한다(t *testing.T) {
	s := newSending(t)
	there, here := s.editedHere(), s.unsentSave("보내지 않은 글").Memory.ID
	shortStrip(t)
	undo := s.holdAhead()
	out, err := s.d.Forget(ForgetPlan{Local: []string{here}}, "", "")
	if _, left := errors.AsType[*TextLeft](err); !errors.Is(err, ErrEraseBusy) || left || len(out.Forgotten) != 0 || len(s.list()) != 3 {
		t.Errorf("아무것도 지우지 않았어야 한다: %+v %v, %d줄", out, err, len(s.list()))
	}
	out, err = s.d.Forget(ForgetPlan{Server: []string{there}}, "", "")
	if _, left := errors.AsType[*TextLeft](err); !errors.Is(err, ErrEraseBusy) || !left || !slices.Equal(out.Forgotten, []string{there}) {
		t.Errorf("서버에서는 지웠다: %+v %v", out, err)
	}
	undo()
}

// 줄을 이미 읽은 쪽에 아직 파일이 없어도 지우기는 그것이 그만두기를 기다린다.
func TestForget_파일이_아직_없어도_만드는_쪽을_기다린다(t *testing.T) {
	s := newSending(t)
	id := s.unsentSave(gonewords).Memory.ID
	must(t, s.d.dropAhead())
	shortStrip(t)
	undo := s.holdAhead()
	defer undo()
	if _, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", ""); !errors.Is(err, ErrEraseBusy) {
		t.Errorf("기다리지 않고 지웠다: %v", err)
	}
}

func TestForget_만들다_죽은_프로세스의_파일도_지운다(t *testing.T) {
	s := newSending(t)
	id := s.unsentSave(gonewords).Memory.ID
	must(t, os.WriteFile(filepath.Join(string(s.d), "ahead-1.db"), []byte(gonewords), 0o600))
	_, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", "")
	must(t, err)
	s.gonefrom("지운 뒤")
}

// 목록을 읽는 프로세스가 있어 파일의 바이트를 못 없앴으면 무엇인지 적어 두어, 같은 것을 다시 지우면 서버 없이도 마저 한다.
func TestForget_보낸_적_없는_기억의_바이트를_못_없애면_다시_해서_없앤다(t *testing.T) {
	s := newSending(t)
	id := s.unsentSave(gonewords).Memory.ID
	s.unsentSave("남을 사실")
	s.http.Close()
	shortStrip(t)
	done := s.reading()
	out, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", "")
	if left, ok := errors.AsType[*TextLeft](err); !ok || !errors.Is(left, ErrStripBusy) || !slices.Equal(out.Forgotten, []string{id}) {
		t.Fatalf("%+v %v", out, err)
	}
	if got, err := s.d.Erasing(); err != nil || !slices.Equal(got, []string{id}) {
		t.Errorf("%v %v", got, err)
	}
	done()

	plan, err := s.d.PlanForget([]string{id})
	if err != nil || !slices.Equal(plan.Local, []string{id}) {
		t.Fatalf("%+v %v", plan, err)
	}
	_, err = s.d.Forget(plan, "", "")
	must(t, err)
	s.gonefrom("다시 지운 뒤")
	if got, err := s.d.Erasing(); err != nil || len(got) != 0 {
		t.Errorf("%v %v", got, err)
	}
}

// reading has another process read the list, so that its file cannot be rewritten, until done.
func (s *sending) reading() (done func()) {
	s.t.Helper()
	other, err := s.d.OpenWaiting()
	must(s.t, err)
	rows, err := other.db.Query(`SELECT seq FROM writes`)
	must(s.t, err)
	rows.Next()
	return func() { must(s.t, errors.Join(rows.Close(), other.Close())) }
}

// 서버가 지운 것을 이 컴퓨터가 받지 못했으면 지웠다고만 답하지 않는다.
func TestForget_지운_것을_받지_못하면_사본에_남았다고_답한다(t *testing.T) {
	s := newSending(t)
	m := s.save(gonewords)
	must(t, s.sync())
	serve, cut := s.http.Config.Handler, true
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case cut && r.URL.Path == cloudapi.PathForget:
			serve.ServeHTTP(httptest.NewRecorder(), r)
			fmt.Fprintf(w, `{"forgotten":[%q]}`, m.ID)
		case cut && r.URL.Path == cloudapi.PathChanges:
			http.Error(w, "bad gateway", http.StatusBadGateway)
		default:
			serve.ServeHTTP(w, r)
		}
	})
	out, err := s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")
	if _, left := errors.AsType[*TextLeft](err); !left || !slices.Equal(out.Forgotten, []string{m.ID}) {
		t.Errorf("%+v %v", out, err)
	}
	cut = false
	_, err = s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")
	must(t, err)
	s.gonefrom("다시 지운 뒤")
}

// 지우는 사이에 쓰던 것은 지운 글을 바탕으로 목록에 적히지 않는다. 지운 기억과 상관없는 쓰기는 그대로 남는다.
func TestForget_지우는_사이에_쓰던_줄에_지운_글이_남지_않는다(t *testing.T) {
	for name, kept := range map[string]bool{"지우는 기억을 고치던 것": false, "상관없는 저장": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			id := s.unsentSave(gonewords).Memory.ID
			in := rewriting(id, "고친 글")
			if kept {
				in = saving("남을 사실", "")
			}
			x, done := s.sender(), make(chan error, 1)
			started := false
			x.pause = func(at stop) {
				if at != stopRan || started {
					return
				}
				started = true
				go func() {
					_, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", "")
					done <- err
				}()
				time.Sleep(300 * time.Millisecond)
			}
			_, err := x.write(s.a, in)
			must(t, <-done)
			if kept && err != nil { // 지우는 기억을 고친 것은 지우기보다 먼저 적혔다가 함께 지워질 수도 있다
				t.Errorf("적지 못했다: %v", err)
			}
			s.gonefrom("지운 뒤")
			if n := len(s.list()); (n == 1) != kept {
				t.Errorf("남은 줄 %d개", n)
			}
		})
	}
}

// 잠금 없이 읽고 적는 쓰기(addUnrun과 서버에 이어져 있을 때)는 번호로 거른다.
func TestAdd_글을_읽은_뒤에_아주_지운_것이_있으면_줄을_적지_않는다(t *testing.T) {
	s := newSending(t)
	m := s.save(gonewords)
	must(t, s.sync())
	x := s.sender()
	w, err := x.open()
	must(t, err)
	defer w.Close()
	asOf, err := w.erasures()
	must(t, err)
	x.asOf = &asOf
	replica, at, err := x.replica(t.Context())
	must(t, err)
	q, _, err := x.lineOf(s.a, rewriting(m.ID, "고친 글"), replica, at)
	must(t, errors.Join(err, replica.Close()))

	_, err = s.d.Forget(ForgetPlan{Server: []string{m.ID}}, "", "")
	must(t, err)
	if _, err := x.add(w, q); !errors.Is(err, errErased) {
		t.Errorf("%v", err)
	}
	s.gonefrom("지운 뒤")
}

// 목록에서 뺀 뒤 사본에서 지워지기 전에 사본의 글을 읽은 줄이 들어온다.
func TestErase_사본에서_지워지기_전에_들어온_줄에서도_글을_뺀다(t *testing.T) {
	s := newSending(t)
	m := s.save(gonewords)
	must(t, s.sync())
	s.goAway()
	s.waits(saving("남을 사실", ""))
	must(t, s.d.erase([]string{m.ID}, nil, true, func() error { s.queue(rewriting(m.ID, "고친 글")); return nil }))
	if holding := filesHolding(t, s.d, gonewords); len(holding) > 0 || len(s.list()) != 1 {
		t.Errorf("%v에 남았다, %d줄", holding, len(s.list()))
	}
	s.droppedOnce()
}

// 연결을 끊은 폴더에, 만들던 쪽이 뒤늦게 파일을 남기지 않는다.
func TestClear_만드는_사이_비워도_미리_본_파일이_남지_않는다(t *testing.T) {
	s := newSending(t)
	s.unsentSave(gonewords)
	must(t, s.d.dropAhead())
	shortAhead(t)
	_ = s.making(stopMaking, func() { must(t, s.d.clear(true)) })
	if left := s.d.aheadFiles(); len(left) > 0 || exists(s.d.aheadPath()) {
		t.Errorf("%q", left)
	}
}

// 만들기, 쓰기, 지우기가 한꺼번에 돌아도 지웠다고 답한 글은 어디에도 없고, 적었다고 답한 나머지는 남는다.
func TestForget_만들기와_쓰기와_지우기가_겹쳐도_지운_글만_없어진다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	s := newSending(t)
	var ids []string
	for i := range 6 {
		ids = append(ids, s.unsentSave(fmt.Sprint(gonewords, " ", i)).Memory.ID)
	}
	kept := map[string]bool{}
	ctx, cancel := context.WithCancel(t.Context())
	var busy sync.WaitGroup
	busy.Go(func() {
		for ctx.Err() == nil {
			s.unfill(2)
			_ = s.sender().refresh(ctx)
		}
	})
	busy.Go(func() {
		for i := 0; ctx.Err() == nil && i < 60; i++ {
			title := fmt.Sprint("남을 사실 ", i)
			if _, err := s.sender().write(s.a, saving(title, "")); err == nil || errors.Is(err, ErrQueued) {
				kept[title] = true
			}
		}
	})
	for _, id := range ids {
		if _, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", ""); err != nil {
			t.Errorf("%v", err)
		}
	}
	cancel()
	busy.Wait()
	s.gonefrom("모두 지운 뒤")
	must(t, s.sender().refresh(t.Context()))
	s.gonefrom("다시 만든 뒤")
	if got := len(s.list()); got != len(kept) || got == 0 {
		t.Errorf("적었다고 답한 것 %d개, 남은 줄 %d개", len(kept), got)
	}
}

// 수백 줄을 끝까지 돌린 뒤에야 내주면 지우는 쪽이 기다리다 그만둔다.
func TestAhead_지우는_쪽이_기다리면_남은_줄을_돌리지_않고_그만둔다(t *testing.T) {
	s := newSending(t)
	s.goAway()
	for i := range 4 {
		s.queue(saving(fmt.Sprint("사실 ", i), ""))
	}
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	ctx := &atLine{Context: t.Context(), line: 2, do: func() { must(t, w.giveUp()) }}
	if _, _, err := s.sender().make(ctx, w, s.a.Device); !errors.Is(err, errErased) {
		t.Errorf("%v", err)
	}
	for i, q := range s.list() {
		if q.whole() != (i < 1) {
			t.Errorf("%d째 줄이 채워졌는가: %v", i, q.whole())
		}
	}
}

// atLine does do before the line of the number line is run: whether it is over is asked before each.
type atLine struct {
	context.Context
	line int
	do   func()
}

func (c *atLine) Err() error {
	if c.line--; c.line == 0 {
		c.do()
	}
	return nil
}

// 목록에 적지 못했으면 아무것도 지우지 않은 것이다. 지운 글이 남았다고 말하지 않는다.
func TestForget_목록을_잠근_프로세스가_있으면_아무것도_지우지_않고_그렇게_말한다(t *testing.T) {
	s := newSending(t)
	id := s.unsentSave(gonewords).Memory.ID
	shortStrip(t)
	other, err := s.d.OpenWaiting()
	must(t, err)
	defer other.Close()
	tx, err := other.db.Begin()
	must(t, err)
	_, err = tx.Exec(`UPDATE meta SET value=value WHERE key=?`, revKey)
	must(t, err)
	out, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", "")
	must(t, tx.Rollback())
	if _, left := errors.AsType[*TextLeft](err); !errors.Is(err, ErrEraseBusy) || left || len(out.Forgotten) != 0 || len(s.list()) != 1 {
		t.Errorf("%+v %v, %d줄", out, err, len(s.list()))
	}
}

// 사본은 이미 받았으니 다음 받기가 다시 하지 않는다. 지운 쪽이 알아야 한다.
func TestErase_사본에서_지운_뒤에_줄의_글을_못_없애면_남았다고_답한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, listed := range map[string]bool{"목록이 있었다": true, "목록이 그사이 생겼다": false} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			m := s.save(gonewords)
			must(t, s.sync())
			if listed {
				s.goAway()
			}
			shortStrip(t)
			var done func()
			err := s.d.erase([]string{m.ID}, nil, true, func() error {
				s.queue(rewriting(m.ID, "고친 글"))
				s.queue(saving("남을 사실", ""))
				done = s.reading()
				return nil
			})
			done()
			if _, left := errors.AsType[*TextLeft](err); !left {
				t.Errorf("%v", err)
			}
			if got, err := s.d.Erasing(); err != nil || !slices.Equal(got, []string{m.ID}) {
				t.Errorf("%v %v", got, err)
			}
		})
	}
}
