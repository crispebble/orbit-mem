package server

import (
	"sync"
	"time"
)

// limiter lets a key through at most max times in every window of time.
type limiter struct {
	max    int
	window time.Duration
	now    func() time.Time

	mu    sync.Mutex
	start time.Time
	seen  map[string]int
}

// allow counts one request of key. All keys share the window, so what is kept is only the keys of the last one.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.begin()
	l.seen[key]++
	return l.seen[key] <= l.max
}

// full says whether allow would refuse key now. It counts nothing.
func (l *limiter) full(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.begin()
	return l.seen[key] >= l.max
}

// begin starts a new window when the last one is over. l.mu is held.
func (l *limiter) begin() {
	if now := l.now(); l.seen == nil || now.Sub(l.start) >= l.window || now.Before(l.start) {
		l.start, l.seen = now, map[string]int{}
	}
}
