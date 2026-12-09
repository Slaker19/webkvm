package auth

import (
	"sync"
	"time"
)

const refreshInterval = time.Minute

type refreshLimiter struct {
	mu          sync.Mutex
	next        map[string]time.Time
	nextCleanup time.Time
}

// RefreshRetryAfter admits at most one refresh per minute per authenticated
// account. Call after checking the session and the live account; a positive
// return means the caller must leave the current session unchanged.
func (m *Manager) RefreshRetryAfter(username string) time.Duration {
	return m.refresh.take(username, time.Now())
}

func (l *refreshLimiter) take(username string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !now.Before(l.nextCleanup) {
		for name, next := range l.next {
			if !now.Before(next) {
				delete(l.next, name)
			}
		}
		l.nextCleanup = now.Add(refreshInterval)
	}
	if next := l.next[username]; now.Before(next) {
		return next.Sub(now)
	}
	if l.next == nil {
		l.next = make(map[string]time.Time)
	}
	l.next[username] = now.Add(refreshInterval)
	return 0
}
