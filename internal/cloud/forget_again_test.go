package cloud

import (
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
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
