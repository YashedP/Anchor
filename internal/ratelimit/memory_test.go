//nolint:testpackage,wsl_v5 // Same-package tests control unexported clock and cleanup state.
package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestMemoryLimiterAllowsUntilLimitThenDenies(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	limiter := newTestMemoryLimiter(2, time.Minute, func() time.Time { return now })

	first := limiter.Allow(context.Background(), "user-1")
	if !first.Allowed || first.Limit != 2 || first.Remaining != 1 || first.ResetAfter != time.Minute {
		t.Fatalf("first Allow() = %#v, want allowed with one remaining", first)
	}

	second := limiter.Allow(context.Background(), "user-1")
	if !second.Allowed || second.Remaining != 0 {
		t.Fatalf("second Allow() = %#v, want allowed with zero remaining", second)
	}

	denied := limiter.Allow(context.Background(), "user-1")
	if denied.Allowed || denied.Limit != 2 || denied.Remaining != 0 || denied.ResetAfter != time.Minute {
		t.Fatalf("third Allow() = %#v, want denied until first request leaves window", denied)
	}

	if got := len(limiter.requests["user-1"]); got != 2 {
		t.Fatalf("denied Allow() stored %d timestamps, want 2", got)
	}
}

func TestMemoryLimiterKeysAreIsolated(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	limiter := newTestMemoryLimiter(1, time.Minute, func() time.Time { return now })

	if !limiter.Allow(context.Background(), "key-a").Allowed {
		t.Fatal("Allow(key-a) denied first request")
	}

	if !limiter.Allow(context.Background(), "key-b").Allowed {
		t.Fatal("Allow(key-b) denied first request for isolated key")
	}

	if limiter.Allow(context.Background(), "key-a").Allowed {
		t.Fatal("Allow(key-a) allowed second request, want denied")
	}
}

func TestMemoryLimiterWindowResetAndCutoff(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	limiter := newTestMemoryLimiter(2, time.Minute, func() time.Time { return now })
	limiter.requests["key"] = []time.Time{
		now.Add(-time.Minute),
		now.Add(-time.Minute + time.Nanosecond),
	}

	result := limiter.Allow(context.Background(), "key")
	if !result.Allowed {
		t.Fatalf("Allow() = %#v, want allowed because exact cutoff timestamp is discarded", result)
	}

	if result.Remaining != 0 {
		t.Fatalf("Allow() remaining = %d, want 0", result.Remaining)
	}

	requests := limiter.requests["key"]
	if len(requests) != 2 {
		t.Fatalf("stored request count = %d, want 2", len(requests))
	}

	if !requests[0].Equal(now.Add(-time.Minute+time.Nanosecond)) || !requests[1].Equal(now) {
		t.Fatalf("stored requests = %v, want cutoff-excluded then current request", requests)
	}
}

func TestMemoryLimiterDeniedRequestsDoNotExtendReset(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 30, 0, time.UTC)
	firstRequest := now.Add(-30 * time.Second)
	limiter := newTestMemoryLimiter(1, time.Minute, func() time.Time { return now })
	limiter.requests["key"] = []time.Time{firstRequest}

	firstDenied := limiter.Allow(context.Background(), "key")
	if firstDenied.Allowed || firstDenied.ResetAfter != 30*time.Second {
		t.Fatalf("first denied Allow() = %#v, want reset after 30s", firstDenied)
	}

	now = now.Add(10 * time.Second)
	secondDenied := limiter.Allow(context.Background(), "key")
	if secondDenied.Allowed || secondDenied.ResetAfter != 20*time.Second {
		t.Fatalf("second denied Allow() = %#v, want reset after original timestamp", secondDenied)
	}

	if got := len(limiter.requests["key"]); got != 1 {
		t.Fatalf("stored request count = %d, want denied requests not appended", got)
	}
}

func TestMemoryLimiterNonPositiveLimitsDenyWithoutPanic(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		limit int
	}{
		{name: "zero", limit: 0},
		{name: "negative", limit: -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
			limiter := newTestMemoryLimiter(tt.limit, time.Minute, func() time.Time { return now })

			result := limiter.Allow(context.Background(), "key")
			if result.Allowed {
				t.Fatalf("Allow() allowed with limit %d, want denied", tt.limit)
			}

			if result.Limit != tt.limit || result.Remaining != 0 || result.ResetAfter != time.Minute {
				t.Fatalf("Allow() = %#v, want stable denied result for non-positive limit", result)
			}

			if got := len(limiter.requests["key"]); got != 0 {
				t.Fatalf("stored request count = %d, want 0", got)
			}
		})
	}
}

func TestMemoryLimiterCleanupRemovesOnlyOldEntries(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	limiter := newTestMemoryLimiter(5, time.Minute, func() time.Time { return now })
	limiter.requests["old"] = []time.Time{now.Add(-3 * time.Minute)}
	limiter.requests["mixed"] = []time.Time{now.Add(-3 * time.Minute), now.Add(-30 * time.Second)}
	limiter.requests["recent"] = []time.Time{now.Add(-10 * time.Second)}

	limiter.cleanup()

	if _, ok := limiter.requests["old"]; ok {
		t.Fatal("cleanup() kept old-only key")
	}

	if got := limiter.requests["mixed"]; len(got) != 1 || !got[0].Equal(now.Add(-30*time.Second)) {
		t.Fatalf("cleanup() mixed key = %v, want only recent timestamp", got)
	}

	if got := limiter.requests["recent"]; len(got) != 1 || !got[0].Equal(now.Add(-10*time.Second)) {
		t.Fatalf("cleanup() recent key = %v, want unchanged recent timestamp", got)
	}
}

func TestMemoryLimiterConcurrentAllowDoesNotExceedLimit(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	limiter := newTestMemoryLimiter(25, time.Minute, func() time.Time { return now })

	const goroutines = 100
	var wg sync.WaitGroup
	results := make(chan bool, goroutines)

	for range goroutines {
		wg.Go(func() {
			results <- limiter.Allow(context.Background(), "shared").Allowed
		})
	}

	wg.Wait()
	close(results)

	var allowed int
	for result := range results {
		if result {
			allowed++
		}
	}

	if allowed != 25 {
		t.Fatalf("allowed concurrent requests = %d, want 25", allowed)
	}

	if got := len(limiter.requests["shared"]); got != 25 {
		t.Fatalf("stored request count = %d, want 25", got)
	}
}

//nolint:unparam // Keeping window explicit documents each limiter boundary under test.
func newTestMemoryLimiter(limit int, window time.Duration, now func() time.Time) *MemoryLimiter {
	return &MemoryLimiter{
		limit:    limit,
		window:   window,
		now:      now,
		requests: map[string][]time.Time{},
	}
}
