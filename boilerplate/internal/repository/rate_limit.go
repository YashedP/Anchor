//nolint:wsl_v5 // Transactional SQL stages are intentionally kept adjacent for auditability.
package repository

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
)

type RateLimitResult struct {
	Allowed    bool
	Remaining  int
	ResetAfter time.Duration
}

// RateLimitRepository owns shared rolling-window rate-limit persistence.
// consumeriface:ignore
type RateLimitRepository interface {
	Reserve(ctx context.Context, keyHashes []string, limit int, window time.Duration, now time.Time) (RateLimitResult, error)
	Peek(ctx context.Context, keyHashes []string, limit int, window time.Duration, now time.Time) (RateLimitResult, error)
	Record(ctx context.Context, keyHashes []string, window time.Duration, now time.Time) error
	Reset(ctx context.Context, keyHash string) error
	Cleanup(ctx context.Context, before time.Time) error
}

type rateLimitRepository struct {
	db *sqlx.DB
}

var _ RateLimitRepository = (*rateLimitRepository)(nil)

func NewRateLimitRepository(db *sqlx.DB) *rateLimitRepository {
	return &rateLimitRepository{db: db}
}

func (r *rateLimitRepository) Reserve(
	ctx context.Context,
	keyHashes []string,
	limit int,
	window time.Duration,
	now time.Time,
) (RateLimitResult, error) {
	return r.evaluate(ctx, keyHashes, limit, window, now, true)
}

func (r *rateLimitRepository) Peek(
	ctx context.Context,
	keyHashes []string,
	limit int,
	window time.Duration,
	now time.Time,
) (RateLimitResult, error) {
	return r.evaluate(ctx, keyHashes, limit, window, now, false)
}

//nolint:funcorder // Reserve and Peek delegate to this shared implementation immediately above it.
func (r *rateLimitRepository) evaluate(
	ctx context.Context,
	keyHashes []string,
	limit int,
	window time.Duration,
	now time.Time,
	record bool,
) (RateLimitResult, error) {
	keys := uniqueSortedStrings(keyHashes)
	if len(keys) == 0 {
		return RateLimitResult{Allowed: true, Remaining: limit, ResetAfter: window}, nil
	}
	if limit <= 0 {
		return RateLimitResult{Allowed: false, Remaining: 0, ResetAfter: max(time.Second, window)}, nil
	}

	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return RateLimitResult{}, fmt.Errorf("begin rate limit transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowUnix := now.Unix()
	windowSeconds := max(int64(1), int64((window+time.Second-1)/time.Second))
	cutoff := nowUnix - windowSeconds

	for _, key := range keys {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO rate_limit_keys (key_hash, updated_at_unix)
			VALUES ($1, $2)
			ON CONFLICT (key_hash) DO NOTHING
		`, key, nowUnix); err != nil {
			return RateLimitResult{}, fmt.Errorf("create rate limit key: %w", err)
		}

		// A no-op row update provides a portable per-key write lock in PostgreSQL
		// while SQLite serializes the surrounding write transaction.
		if _, err := tx.ExecContext(ctx, `
			UPDATE rate_limit_keys SET updated_at_unix = $1 WHERE key_hash = $2
		`, nowUnix, key); err != nil {
			return RateLimitResult{}, fmt.Errorf("lock rate limit key: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `
			DELETE FROM rate_limit_events
			WHERE key_hash = $1 AND occurred_at_unix <= $2
		`, key, cutoff); err != nil {
			return RateLimitResult{}, fmt.Errorf("prune rate limit events: %w", err)
		}
	}

	result := RateLimitResult{Allowed: true, Remaining: limit}
	for _, key := range keys {
		var state struct {
			Count  int           `db:"event_count"`
			Oldest sql.NullInt64 `db:"oldest_event"`
		}
		if err := tx.GetContext(ctx, &state, `
			SELECT COUNT(*) AS event_count, MIN(occurred_at_unix) AS oldest_event
			FROM rate_limit_events
			WHERE key_hash = $1
		`, key); err != nil {
			return RateLimitResult{}, fmt.Errorf("read rate limit state: %w", err)
		}

		remaining := max(0, limit-state.Count)
		result.Remaining = min(result.Remaining, remaining)
		if state.Count >= limit {
			result.Allowed = false
			if state.Oldest.Valid {
				resetAfter := time.Duration(max(int64(1), state.Oldest.Int64+windowSeconds-nowUnix)) * time.Second
				result.ResetAfter = max(result.ResetAfter, resetAfter)
			}
		}
	}
	if result.Allowed {
		result.ResetAfter = window
	}

	if result.Allowed && record {
		for _, key := range keys {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO rate_limit_events (id, key_hash, occurred_at_unix)
				VALUES ($1, $2, $3)
			`, uuid.New().String(), key, nowUnix); err != nil {
				return RateLimitResult{}, fmt.Errorf("record rate limit event: %w", err)
			}
		}
		result.Remaining = max(0, result.Remaining-1)
	}

	if err := tx.Commit(); err != nil {
		return RateLimitResult{}, fmt.Errorf("commit rate limit transaction: %w", err)
	}

	return result, nil
}

func (r *rateLimitRepository) Record(ctx context.Context, keyHashes []string, window time.Duration, now time.Time) error {
	keys := uniqueSortedStrings(keyHashes)
	if len(keys) == 0 {
		return nil
	}

	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin rate limit record transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowUnix := now.Unix()
	windowSeconds := max(int64(1), int64((window+time.Second-1)/time.Second))
	cutoff := nowUnix - windowSeconds
	for _, key := range keys {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO rate_limit_keys (key_hash, updated_at_unix)
			VALUES ($1, $2)
			ON CONFLICT (key_hash) DO UPDATE SET updated_at_unix = excluded.updated_at_unix
		`, key, nowUnix); err != nil {
			return fmt.Errorf("upsert rate limit key: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_events WHERE key_hash = $1 AND occurred_at_unix <= $2`, key, cutoff); err != nil {
			return fmt.Errorf("prune rate limit events before record: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_events (id, key_hash, occurred_at_unix) VALUES ($1, $2, $3)`, uuid.New().String(), key, nowUnix); err != nil {
			return fmt.Errorf("record failed rate limit event: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit rate limit record transaction: %w", err)
	}

	return nil
}

func (r *rateLimitRepository) Reset(ctx context.Context, keyHash string) error {
	if keyHash == "" {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM rate_limit_events WHERE key_hash = $1`, keyHash); err != nil {
		return fmt.Errorf("reset rate limit key: %w", err)
	}

	return nil
}

func (r *rateLimitRepository) Cleanup(ctx context.Context, before time.Time) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM rate_limit_events WHERE occurred_at_unix < $1`, before.Unix()); err != nil {
		return fmt.Errorf("cleanup rate limit events: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `
		DELETE FROM rate_limit_keys
		WHERE updated_at_unix < $1
		  AND NOT EXISTS (
		      SELECT 1 FROM rate_limit_events
		      WHERE rate_limit_events.key_hash = rate_limit_keys.key_hash
		  )
	`, before.Unix()); err != nil {
		return fmt.Errorf("cleanup rate limit keys: %w", err)
	}

	return nil
}

func uniqueSortedStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)

	return result
}
