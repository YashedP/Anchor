package ratelimit

import (
	"context"
	"sync"
	"time"
)

const cleanupInterval = 5 * time.Minute

var _ Limiter = (*MemoryLimiter)(nil)

type MemoryLimiter struct {
	mu       sync.Mutex
	limit    int
	window   time.Duration
	now      func() time.Time
	requests map[string][]time.Time
}

func NewMemoryLimiter(limit int, window time.Duration) *MemoryLimiter {
	limiter := &MemoryLimiter{
		limit:    limit,
		window:   window,
		now:      time.Now,
		requests: map[string][]time.Time{},
	}
	go limiter.cleanupLoop()

	return limiter
}

func (l *MemoryLimiter) Allow(_ context.Context, key string) Result {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.limit <= 0 {
		return Result{
			Allowed:    false,
			Limit:      l.limit,
			Remaining:  0,
			ResetAfter: max(0, l.window),
		}
	}

	now := l.now()
	cutoff := now.Add(-l.window)
	requests := l.requests[key]

	valid := requests[:0]
	for _, at := range requests {
		if at.After(cutoff) {
			valid = append(valid, at)
		}
	}

	if len(valid) >= l.limit {
		l.requests[key] = valid
		resetAfter := valid[0].Add(l.window).Sub(now)

		return Result{
			Allowed:    false,
			Limit:      l.limit,
			Remaining:  0,
			ResetAfter: max(0, resetAfter),
		}
	}

	valid = append(valid, now)
	l.requests[key] = valid

	return Result{
		Allowed:    true,
		Limit:      l.limit,
		Remaining:  l.limit - len(valid),
		ResetAfter: l.window,
	}
}

func (l *MemoryLimiter) cleanupLoop() {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	for range ticker.C {
		l.cleanup()
	}
}

func (l *MemoryLimiter) cleanup() {
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := l.now().Add(-2 * l.window)
	for key, requests := range l.requests {
		keep := requests[:0]
		for _, at := range requests {
			if at.After(cutoff) {
				keep = append(keep, at)
			}
		}

		if len(keep) == 0 {
			delete(l.requests, key)
		} else {
			l.requests[key] = keep
		}
	}
}
