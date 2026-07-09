package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/YashedP/go-boilerplate/internal/repository"
)

type PersistentLimiter struct {
	repository repository.RateLimitRepository
	limit      int
	window     time.Duration
	now        func() time.Time
}

var _ Limiter = (*PersistentLimiter)(nil)

func NewPersistentLimiter(repository repository.RateLimitRepository, limit int, window time.Duration) *PersistentLimiter {
	return &PersistentLimiter{repository: repository, limit: limit, window: window, now: time.Now}
}

func (l *PersistentLimiter) Allow(ctx context.Context, key string) Result {
	return l.Reserve(ctx, key)
}

func (l *PersistentLimiter) Reserve(ctx context.Context, keys ...string) Result {
	result, err := l.repository.Reserve(ctx, hashRateLimitKeys(keys), l.limit, l.window, l.now())
	if err != nil {
		slog.ErrorContext(ctx, "shared rate limit reservation failed", "error", err)

		return l.failedClosedResult()
	}

	return l.result(result)
}

func (l *PersistentLimiter) Peek(ctx context.Context, keys ...string) Result {
	result, err := l.repository.Peek(ctx, hashRateLimitKeys(keys), l.limit, l.window, l.now())
	if err != nil {
		slog.ErrorContext(ctx, "shared rate limit check failed", "error", err)

		return l.failedClosedResult()
	}

	return l.result(result)
}

func (l *PersistentLimiter) Record(ctx context.Context, keys ...string) {
	if err := l.repository.Record(ctx, hashRateLimitKeys(keys), l.window, l.now()); err != nil {
		slog.ErrorContext(ctx, "shared rate limit record failed", "error", err)
	}
}

func (l *PersistentLimiter) Reset(ctx context.Context, key string) {
	if err := l.repository.Reset(ctx, hashRateLimitKey(key)); err != nil {
		slog.ErrorContext(ctx, "shared rate limit reset failed", "error", err)
	}
}

func (l *PersistentLimiter) result(result repository.RateLimitResult) Result {
	return Result{
		Allowed:    result.Allowed,
		Limit:      l.limit,
		Remaining:  result.Remaining,
		ResetAfter: result.ResetAfter,
	}
}

func (l *PersistentLimiter) failedClosedResult() Result {
	return Result{Allowed: false, Limit: l.limit, Remaining: 0, ResetAfter: max(time.Second, l.window)}
}

func hashRateLimitKeys(keys []string) []string {
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		if key != "" {
			result = append(result, hashRateLimitKey(key))
		}
	}

	return result
}

func hashRateLimitKey(key string) string {
	hash := sha256.Sum256([]byte(key))

	return hex.EncodeToString(hash[:])
}
