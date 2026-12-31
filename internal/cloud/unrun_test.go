package cloud

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// shortAhead has a write give up on the file seen ahead soon.
func shortAhead(t *testing.T) {
	t.Helper()
	was := aheadWait
	aheadWait = 100 * time.Millisecond
	t.Cleanup(func() { aheadWait = was })
}

// holdAhead has another process hold the lock of the file seen ahead until undo.
func (s *sending) holdAhead() (undo func()) {
	s.t.Helper()
	unlock, err := s.d.holdAhead(time.Second)
	must(s.t, err)
	return unlock
}

// 목록이 차면 다음 저장은 오류이고 앞의 것은 그대로다. 한도와 같은 키를 먼저 보면 거절한 저장은 파일에 돌지 않는다. 그사이 찼으면
// 돌린 파일을 읽히지 않게 한다.
func TestOffline_목록이_차서_거절한_저장은_찾기에_나오지_않는다(t *testing.T) {
	fill := func(s *sending) {
		testtier.Heavy(s.t, "SQLite")
		w, err := s.d.OpenWaiting()
		must(s.t, err)
		defer w.Close()
		fillWaiting(s.t, w, s.a.Device, MaxWaiting-len(s.list()))
	}
	for name, before := range map[string]bool{"미리 찼을 때": true, "돌리는 사이에 찼을 때": false} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.off()
			s.waits(saving("앞의 사실", ""))
			line, x, ran := s.list()[0], s.sender(), false
			if before {
				fill(s)
			}
			was := aheadWait
			defer func() { aheadWait = was }()
			x.pause = func(at stop) {
				if at != stopRan {
					return
				}
				if ran = true; !before {
					fill(s)
				}
				aheadWait = 0 // 새로 만들 시간이 없다
			}
			if _, err := x.write(s.a, saving("넘치는 사실", "")); !errors.Is(err, ErrWaitingFull) {
				t.Errorf("%v", err)
			}
			if ran == before {
				t.Errorf("돌렸다: %v", ran)
			}
			if got := s.list(StateWaiting); len(got) != MaxWaiting || got[0].Op != line.Op {
				t.Errorf("%d줄", len(got))
			}
			if texts, _ := currentTexts(t, s.d.OpenView); texts["넘치는 사실"] || texts["앞의 사실"] != before {
				t.Errorf("%v", texts)
			}
			aheadWait = was
			must(t, s.sync())
			if texts, _ := currentTexts(t, s.d.OpenView); texts["넘치는 사실"] || !texts["앞의 사실"] {
				t.Errorf("다시 만든 뒤: %v", texts)
			}
		})
	}
}

// 줄은 남았는데 답을 만들지 못했으면 남았다고 말한다.
func TestOffline_답을_만들지_못해도_줄이_남았다고_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	shortAhead(t)
	s := newSending(t)
	s.off()
	x := s.sender()
	replica := s.d.DB()
	x.pause = func(at stop) {
		if at == stopAdded {
			for _, tail := range []string{"", "-wal", "-shm"} {
				_ = os.Rename(replica+tail, filepath.Join(t.TempDir(), "memory.db"+tail))
			}
		}
	}
	if _, err := x.write(s.a, saving("사실", "")); !errors.Is(err, ErrQueued) {
		t.Errorf("%v", err)
	}
	if got := s.list(StateWaiting); len(got) != 1 {
		t.Errorf("%+v", got)
	}
}

// 채우지 못한 까닭이 이 컴퓨터에 있으면 서버가 거절한 것이 아니다. 며칠이 지나도 줄은 남고, 풀리면 간다.
func TestOffline_이_컴퓨터가_채우지_못한_줄은_하루가_지나도_거절하지_않는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	must(t, o.sync())
	s.queue(rewriting(was.Memory.ID, "내가 고친 글"))
	_, err = o.write(rewriting(was.Memory.ID, "남이 고친 글"))
	must(t, err)
	undo := s.noSpace()
	for range 3 {
		s.drain()
		if lines := s.list(); len(lines) != 1 || lines[0].State != StateWaiting || lines[0].FailingSince != 0 || lines[0].Unsure {
			t.Fatalf("%+v", lines)
		}
		s.now = s.now.Add(25 * time.Hour)
	}
	undo()
	aheadWait = time.Second
	s.done()
	if m, splits := s.there(was.Memory.ID); splits != 1 || m.Body != "내가 고친 글" && m.Body != "남이 고친 글" {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
}

// 잠금이 바쁜 것은 서버에서 바뀐 것과 다르다. 받은 쓰기는 목록에 남고, 풀리면 표시와 함께 적힌다.
func TestOffline_잠금이_바쁘면_서버에서_바뀌었다고_답하지_않는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	must(t, o.sync())
	_, err = o.write(rewriting(was.Memory.ID, "남이 고친 글"))
	must(t, err)
	undo := s.holdAhead()
	s.waits(rewriting(was.Memory.ID, "내가 고친 글"))
	undo()
	aheadWait = time.Second
	s.done()
	if _, splits := s.there(was.Memory.ID); splits != 1 || !s.inHistory(was.Memory.ID, "남이 고친 글") || !s.inHistory(was.Memory.ID, "내가 고친 글") {
		t.Errorf("갈라짐 %d", splits)
	}
}
