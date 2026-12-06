package identity

import (
	"context"
	"errors"
	"fmt"

	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrInvalidCleanupLimit = errors.New("database cleanup limits must be positive")

type CleanupResourceResult struct {
	Deleted           int64
	BatchLimitReached bool
}

// CleanupResult reports what one cleanup run deleted for each kind of
// expired identity row.
type CleanupResult struct {
	AuthGrants          CleanupResourceResult
	EmailAuthChallenges CleanupResourceResult
	Sessions            CleanupResourceResult
}

// Cleanup deletes expired identity rows in bounded batches.
type Cleanup struct {
	repo store.DatabaseCleanupRepository
}

func NewCleanup(repo store.DatabaseCleanupRepository) *Cleanup {
	return &Cleanup{repo: repo}
}

// DeleteExpired deletes auth grants, email auth challenges, and sessions
// expired at expiredAt, in that order, at most maxBatches batches of
// batchSize rows each. On failure it returns what it deleted so far.
func (c *Cleanup) DeleteExpired(
	ctx context.Context,
	expiredAt timestamp.Time,
	batchSize, maxBatches int,
) (CleanupResult, error) {
	var result CleanupResult

	if batchSize <= 0 || maxBatches <= 0 {
		return result, ErrInvalidCleanupLimit
	}

	resources := []struct {
		name   string
		delete func(context.Context, timestamp.Time, int) (int64, error)
		result *CleanupResourceResult
	}{
		{name: "auth grants", delete: c.repo.DeleteExpiredAuthGrants, result: &result.AuthGrants},
		{name: "email auth challenges", delete: c.repo.DeleteExpiredEmailAuthChallenges, result: &result.EmailAuthChallenges},
		{name: "sessions", delete: c.repo.DeleteExpiredSessions, result: &result.Sessions},
	}

	for _, resource := range resources {
		resourceResult, err := cleanupResource(ctx, expiredAt, batchSize, maxBatches, resource.delete)

		*resource.result = resourceResult
		if err != nil {
			return result, fmt.Errorf("clean expired %s: %w", resource.name, err)
		}
	}

	return result, nil
}

func cleanupResource(
	ctx context.Context,
	expiredAt timestamp.Time,
	batchSize, maxBatches int,
	deleteBatch func(context.Context, timestamp.Time, int) (int64, error),
) (CleanupResourceResult, error) {
	var result CleanupResourceResult

	for range maxBatches {
		deleted, err := deleteBatch(ctx, expiredAt, batchSize)
		if err != nil {
			return result, err
		}

		result.Deleted += deleted
		if deleted < int64(batchSize) {
			return result, nil
		}
	}

	result.BatchLimitReached = true

	return result, nil
}
