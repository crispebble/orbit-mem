package cloud

import (
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// asksToForget counts how often the server is asked to delete.
func (s *sending) asksToForget() *atomic.Int32 {
	asked, serve := new(atomic.Int32), s.http.Config.Handler
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathForget {
			asked.Add(1)
		}
		serve.ServeHTTP(w, r)
	})
	return asked
}

// forget is what the command does: it plans anew each time.
func (s *sending) forget(ids ...string) ([]string, error) {
	s.t.Helper()
	plan, err := s.d.PlanForget(ids)
	must(s.t, err)
	out, err := s.d.Forget(plan, "", "")
	return out.Forgotten, err
}

// leftOf fails unless err says that text of id, which was deleted, is left.
func (s *sending) leftOf(when, id string, forgotten []string, err error) {
	s.t.Helper()
	if _, left := errors.AsType[*TextLeft](err); !left || !slices.Equal(forgotten, []string{id}) {
		s.t.Errorf("%s: 글이 남았다고 답하지 않았다: %v %v", when, forgotten, err)
	}
}

// 막힌 것이 그대로면 다시 해도 못 지운다. 그때도 서버에 없는 기억이라고 하지 않고 무엇이 남았는지 말한다.
func TestForget_서버가_지운_것은_다시_해도_서버에_묻지_않고_마저_지운다(t *testing.T) {
	s := newSending(t)
	id := s.editedHere()
	asked := s.asksToForget()
	shortStrip(t)
	undo := s.holdAhead()
	for _, when := range []string{"처음", "막힌 채 다시"} {
		got, err := s.forget(id)
		s.leftOf(when, id, got, err)
	}
	undo()
	other := s.unsentSave("함께 지우지 않은 글").Memory.ID
	if _, err := s.forget(other); err != nil {
		t.Errorf("상관없는 것을 지우지 못했다: %v", err)
	}
	if left, err := s.d.Erasing(); err != nil || !slices.Equal(left, []string{id}) {
		t.Errorf("다른 것을 지우다 잊었다: %v %v", left, err)
	}
	got, err := s.forget(id)
	if err != nil || !slices.Equal(got, []string{id}) {
		t.Errorf("%v %v", got, err)
	}
	s.gonefrom("다시 지운 뒤")
	if left, err := s.d.Erasing(); err != nil || len(left) != 0 {
		t.Errorf("%v %v", left, err)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("서버에 %d번 지워 달라고 했다", n)
	}
}

func TestForget_서버가_지운_것을_서버_없이_다시_지우면_무엇이_남았는지_말한다(t *testing.T) {
	s := newSending(t)
	id := s.editedHere()
	shortStrip(t)
	undo := s.holdAhead()
	_, _ = s.forget(id)
	undo()
	s.http.Close()
	got, err := s.forget(id)
	s.leftOf("서버 없이", id, got, err)
	if holding := filesHolding(t, s.d, gonewords); len(holding) > 0 {
		t.Errorf("목록과 미리 본 파일은 서버 없이도 지울 수 있다: %v", holding)
	}
}

// 함께 지우라고 한 다른 것에서 막혀도, 앞의 것이 이 컴퓨터에 남았다는 말은 빠지지 않는다.
func TestForget_서버가_지운_것이_남은_채_다른_것에서_막혀도_남았다고_말한다(t *testing.T) {
	s := newSending(t)
	other := s.save("다른 기억").ID
	id := s.editedHere()
	shortStrip(t)
	undo := s.holdAhead()
	_, _ = s.forget(id)
	undo()
	s.http.Close()
	got, err := s.forget(id, other)
	s.leftOf("서버 없이", id, got, err)
}

// 그사이 사본이 지움을 받았으면 할 일은 없고, 적어 둔 것도 남지 않는다.
func TestForget_막혔던_것을_받기가_마저_지우면_적어_둔_것도_걷힌다(t *testing.T) {
	s := newSending(t)
	id := s.editedHere()
	shortStrip(t)
	undo := s.holdAhead()
	_, _ = s.forget(id)
	undo()
	must(t, s.sync())
	s.gonefrom("받은 뒤")
	if left, err := s.d.Erasing(); err != nil || len(left) != 0 {
		t.Errorf("%v %v", left, err)
	}
}

// 서버를 예전 사본으로 되살리면 지웠던 기억도 돌아온다. 앞에서 지웠다는 말로 다시 묻지 않으면 서버에 남는다.
func TestForget_서버를_되살린_뒤에는_적어_둔_것을_믿지_않는다(t *testing.T) {
	s := newSending(t)
	m := s.save("되살아난 글")
	must(t, s.sync())
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	must(t, w.markGone("앞의 서버", []string{m.ID}))
	asked := s.asksToForget()
	if got, err := s.forget(m.ID); err != nil || !slices.Equal(got, []string{m.ID}) || asked.Load() != 1 {
		t.Errorf("%v %v, 서버에 %d번", got, err, asked.Load())
	}
}

// 목록에 적을 수 없으면 서버가 지웠다는 것도 적어 둘 수 없다. 그때는 서버에서도 지우지 않는다.
func TestForget_목록이_잠겨_있으면_서버에_지워_달라고_하지_않는다(t *testing.T) {
	s := newSending(t)
	m := s.save(gonewords)
	must(t, s.sync())
	asked := s.asksToForget()
	shortStrip(t)
	free := s.lockList()
	got, err := s.forget(m.ID)
	free()
	if _, left := errors.AsType[*TextLeft](err); !errors.Is(err, ErrEraseBusy) || left || len(got) != 0 || asked.Load() != 0 {
		t.Errorf("%v %v, 서버에 %d번", got, err, asked.Load())
	}
}

// lockList has another process write to the list, without an end, until free.
func (s *sending) lockList() (free func()) {
	s.t.Helper()
	other, err := s.d.OpenWaiting()
	must(s.t, err)
	tx, err := other.db.Begin()
	must(s.t, err)
	_, err = tx.Exec(`INSERT INTO meta (key, value) VALUES ('held', '1')`)
	must(s.t, err)
	return func() { must(s.t, errors.Join(tx.Rollback(), other.Close())) }
}

// 지우기가 멈춘 프로세스를 기다리는 몇 초 동안에도 저장은 받는다.
func TestForget_막혀_기다리는_동안에도_상관없는_저장은_목록에_들어간다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	wasAhead, wasStrip := aheadWait, stripWait
	t.Cleanup(func() { aheadWait, stripWait = wasAhead, wasStrip })
	s := newSending(t)
	id := s.unsentSave(gonewords).Memory.ID
	aheadWait, stripWait = 700*time.Millisecond, 4*time.Second // 한 번 적어 보는 사이에 기다리는 쪽이 한 번은 재촉한다
	undo := s.holdAhead()
	defer undo()
	done := make(chan error, 1)
	go func() { _, err := s.d.Forget(ForgetPlan{Local: []string{id}}, "", ""); done <- err }()
	time.Sleep(100 * time.Millisecond)

	if _, err := s.write(saving("남을 사실", "")); err != nil {
		t.Errorf("저장을 거절했다: %v", err)
	}
	if n := len(s.list()); n != 2 {
		t.Errorf("%d줄", n)
	}
	if err := <-done; !errors.Is(err, ErrEraseBusy) {
		t.Errorf("지우기가 먼저 끝나 시험하지 못했다: %v", err)
	}
}

func TestDisconnect_지운_글의_바이트를_못_없앤_채_끊어도_다시_하면_없앤다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, free := range map[string]bool{"끊을 때는 풀렸다": true, "끊을 때도 막혔다": false} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			id := s.unsentSave(gonewords).Memory.ID
			s.unsentSave("남을 사실")
			s.unsentSave("남을 사실 둘")
			shortStrip(t)
			done := s.reading()
			got, err := s.forget(id)
			s.leftOf("처음", id, got, err)
			if free {
				done()
			}
			must(t, s.d.Leave(true, nil))
			left, err := s.d.Erasing()
			must(t, err)
			if free {
				if len(left) != 0 {
					t.Errorf("%v", left)
				}
			} else {
				done()
				if !slices.Equal(left, []string{id}) {
					t.Fatalf("다시 할 것을 잊었다: %v", left)
				}
				if got, err := s.forget(id); err != nil || !slices.Equal(got, []string{id}) {
					t.Errorf("%v %v", got, err)
				}
			}
			if found := filesWith(t, string(s.d), gonewords); len(found) > 0 {
				t.Errorf("%v에 남았다", found)
			}
			if left, err := s.d.Erasing(); err != nil || len(left) != 0 {
				t.Errorf("%v %v", left, err)
			}
		})
	}
}

// 미리 본 파일이 막혀 목록에서 아직 빼지도 못했으면 그 글은 목록의 줄에 있다. 끊기가 줄은 지워도 바이트는 못 없앨 수 있다.
func TestDisconnect_목록에서_아직_못_뺀_기억도_끊은_뒤에_마저_지운다(t *testing.T) {
	s := newSending(t)
	id := s.editedHere()
	shortStrip(t)
	undo := s.holdAhead()
	got, err := s.forget(id)
	s.leftOf("처음", id, got, err)
	undo()
	done := s.reading()
	must(t, s.d.Leave(true, nil))
	done()
	if left, err := s.d.Erasing(); err != nil || !slices.Equal(left, []string{id}) {
		t.Fatalf("다시 할 것을 잊었다: %v %v", left, err)
	}
	if got, err := s.forget("m-000000000000"); err != nil || len(got) != 0 {
		t.Errorf("끊은 뒤에 모르는 것을 지웠다고 했다: %v %v", got, err)
	}
	if got, err := s.forget(id); err != nil || !slices.Equal(got, []string{id}) {
		t.Errorf("%v %v", got, err)
	}
	if found := filesWith(t, string(s.d), gonewords); len(found) > 0 {
		t.Errorf("%v에 남았다", found)
	}
}

// 끊기가 번호 하나를 지우고 하나를 올리면 합이 그대로라, 만들던 쪽이 끊긴 폴더에 파일을 남긴다.
func TestDisconnect_기다리던_지우기가_있었어도_만들던_쪽이_그만둔다(t *testing.T) {
	s := newSending(t)
	s.unsentSave("남을 사실")
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	must(t, w.giveUp())
	asOf, err := w.stops()
	must(t, err)
	must(t, w.empty())
	if err := stoppedSince(w.db, asOf); !errors.Is(err, errErased) {
		t.Errorf("%v", err)
	}
}

// 서버는 지웠는데 사본에서 못 뺀 기억이 있다. 그대로 끊으면서 가져오면 완전히 지운 기억이 이 컴퓨터에 되살아난다.
func TestKeep_서버가_지웠는데_사본에_남은_기억은_가져오지_않는다(t *testing.T) {
	s := newSending(t)
	id := s.editedHere()
	shortStrip(t)
	undo := s.holdAhead()
	got, err := s.forget(id)
	s.leftOf("막힌 채", id, got, err)
	undo()
	s.http.Close() // 끊는 동안에도 받지 못한다
	st, _ := s.kept()
	if m, err := st.Get(id); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("되살아났다: %+v %v", m, err)
	}
	all, err := st.Export()
	must(t, err)
	if len(all) != 1 || all[0].Title != "남을 사실" {
		t.Errorf("%+v", all)
	}
}
