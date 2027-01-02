package server

import (
	"context"
	"crypto/sha256"
	"sync"
)

// 찾기의 차례표. 찾기는 기억이 많으면 오래 걸려(비슷한 말까지 보면 5,000개에 0.8초), 치는 동안 쌓이면 서버가 버려질 답을 계속
// 만든다. 그래서 로그인마다 도는 찾기 하나와 기다리는 찾기 하나만 둔다:
//   - 새 찾기는 기다리던 것을 밀어낸다. 밀려난 것은 돌지 않는다.
//   - 도는 것은 멈추지 않고 끝까지 간다. 그사이에 새 찾기가 왔으면 그 답은 버린다.
//   - 표에는 돌거나 기다리는 요청이 있는 로그인만 남는다.

// searchQueue lets one search of each login run at a time and keeps only the newest one waiting. The zero value is ready.
type searchQueue struct {
	mu     sync.Mutex
	logins map[string]*loginSearch // 찾기가 도는 로그인
}

// loginSearch is the login of a running search.
type loginSearch struct {
	next chan bool // 기다리는 찾기. 참을 받으면 돌고 거짓을 받으면 밀려난 것이다. 없으면 nil
}

// run calls search when no other search of login runs, and reports whether its answer is still wanted: false when a newer
// search of login came while this one waited or ran, and when ctx ended while it waited. search is not called for one that
// was displaced or given up while waiting.
func (q *searchQueue) run(ctx context.Context, login string, search func()) (wanted bool) {
	l, ok := q.enter(ctx, login)
	if !ok {
		return false
	}
	// search가 panic해도 차례를 넘긴다: 남으면 그 로그인의 찾기가 모두 기다리기만 한다.
	defer func() { wanted = q.leave(login, l) }()
	search()
	return true
}

// enter waits for the turn of a search of login and reports whether it has it.
func (q *searchQueue) enter(ctx context.Context, login string) (*loginSearch, bool) {
	q.mu.Lock()
	l := q.logins[login]
	if l == nil {
		if q.logins == nil {
			q.logins = map[string]*loginSearch{}
		}
		l = &loginSearch{}
		q.logins[login] = l
		q.mu.Unlock()
		return l, true
	}
	if l.next != nil {
		l.next <- false // 크기 1이고 한 번만 보내므로 막히지 않는다
	}
	turn := make(chan bool, 1)
	l.next = turn
	q.mu.Unlock()
	select {
	case ok := <-turn:
		return l, ok
	case <-ctx.Done():
	}
	q.mu.Lock()
	if l.next == turn {
		l.next = nil
		q.mu.Unlock()
		return nil, false
	}
	q.mu.Unlock()
	// 끊기는 사이에 차례나 밀려남이 이미 왔다. 받은 차례는 넘겨야 뒤가 막히지 않는다.
	if <-turn {
		q.leave(login, l)
	}
	return nil, false
}

// leave ends the running search of login: the waiting one takes its turn. It reports whether none came meanwhile.
func (q *searchQueue) leave(login string, l *loginSearch) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if l.next == nil {
		delete(q.logins, login)
		return true
	}
	l.next <- true
	l.next = nil
	return false
}

// searchKey names the login of the session token in a searchQueue: 표에 토큰을 두지 않는다.
func searchKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return string(sum[:])
}
