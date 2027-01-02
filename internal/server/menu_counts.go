package server

import (
	"errors"
	"math"
	"sync"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// menuNumbers are the numbers of the menu: the rows the changes of the last seven days have, the memories in use and the
// memories with split texts.
type menuNumbers struct{ Recent, Current, Splits int }

// 메뉴는 로그인한 모든 화면에 있고 7일 치 줄을 세는 일은 크다. 센 수를 DB의 순번(memory.Clock)으로 기억해 둔다: 기억, 버전,
// 출처, 연결, 두 글의 표시, 원장이 바뀌면 순번이 오른다(완전 삭제도 든다). 순번이 그대로여도 센 줄이 7일을 지나면 다시 센다.
// 열쇠는 DB마다 지어낸 값(epoch)이라 남의 계정의 수가 나오지 않는다.
type countedMenu struct {
	seq         int64
	from, until int64 // 이 수가 맞는 때(ms)
	numbers     menuNumbers
}

type menuCache struct {
	sync.Mutex
	byEpoch map[string]countedMenu
}

// menuCounts are the numbers of the menu of who is logged in with token. All are 0 when the memories cannot be read and
// for an account that has no memory DB, which is not made.
func (s *Server) menuCounts(token string) (n menuNumbers) {
	err := s.spaces.madeOwn(token, func(st *memory.Store) (err error) {
		// 순번을 먼저 읽는다: 세는 사이에 쓴 것이 들어가도 다음 화면이 순번이 다른 것을 보고 다시 센다.
		clock, err := st.Clock()
		if err != nil {
			return err
		}
		now := s.accounts.Now()
		at := now.UnixMilli()
		s.counted.Lock()
		kept, ok := s.counted.byEpoch[clock.Epoch]
		s.counted.Unlock()
		if ok && kept.seq == clock.Seq && at >= kept.from && at <= kept.until {
			n = kept.numbers
			return nil
		}
		l, err := ledgerOf(st)
		if err != nil {
			return err
		}
		marks, splitsErr := st.OpenSplits(nil)
		if splitsErr != nil {
			s.logMemories(splitsErr) // 읽은 표시로 센다
		}
		n.Splits = len(marks)
		if n.Current, err = st.CurrentCount(); err != nil {
			return err
		}
		// 글을 내지 않으니 어느 언어든 수는 같다.
		if n.Recent, err = l.recentRows(st, now, func(key string, _ ...any) string { return key }); err != nil {
			return err
		}
		// DB의 오류로 덜 센 수는 기억해 두지 않는다: 순번이 그대로라 다시 세지 않게 된다. 깨진 표시는 다시 읽어도 같다.
		if memory.Fault(splitsErr) != nil {
			return nil
		}
		until := int64(math.MaxInt64)
		for _, h := range l.heads {
			if h.At >= now.Add(-menuPeriod).UnixMilli() {
				until = min(until, h.At+menuPeriod.Milliseconds())
			}
		}
		s.counted.Lock()
		defer s.counted.Unlock()
		if s.counted.byEpoch == nil {
			s.counted.byEpoch = map[string]countedMenu{}
		}
		s.counted.byEpoch[clock.Epoch] = countedMenu{clock.Seq, at, until, n}
		return nil
	})
	if err != nil {
		if !errors.Is(err, ErrNoSession) {
			s.logMemories(err)
		}
		return menuNumbers{}
	}
	return n
}
