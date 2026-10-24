//nolint:wsl_v5 // Bounded resource cleanup is intentionally expressed as compact table-driven steps.
package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/YashedP/Anchor/internal/timestamp"
)

var ErrInvalidDatabaseCleanupLimit = errors.New("database cleanup limits must be positive")

type DatabaseCleanupResourceResult struct {
	Deleted           int64
	BatchLimitReached bool
}

type DatabaseCleanupResult struct {
	AuthGrants          DatabaseCleanupResourceResult
	EmailAuthChallenges DatabaseCleanupResourceResult
	Sessions            DatabaseCleanupResourceResult
}

type DatabaseCleanupService struct {
	repository databaseCleanupRepository
}

type databaseCleanupRepository interface {
	DeleteExpiredAuthGrants(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
	DeleteExpiredEmailAuthChallenges(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
	DeleteExpiredSessions(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
}

func NewDatabaseCleanupService(repository databaseCleanupRepository) *DatabaseCleanupService {
	return &DatabaseCleanupService{repository: repository}
}

func (s *DatabaseCleanupService) Run(ctx context.Context, expiredAt timestamp.Time, batchSize, maxBatches int) (DatabaseCleanupResult, error) {
	var result DatabaseCleanupResult
	if batchSize <= 0 || maxBatches <= 0 {
		return result, ErrInvalidDatabaseCleanupLimit
	}
	resources := []struct {
		name   string
		delete func(context.Context, timestamp.Time, int) (int64, error)
		result *DatabaseCleanupResourceResult
	}{
		{name: "auth grants", delete: s.repository.DeleteExpiredAuthGrants, result: &result.AuthGrants},
		{name: "email auth challenges", delete: s.repository.DeleteExpiredEmailAuthChallenges, result: &result.EmailAuthChallenges},
		{name: "sessions", delete: s.repository.DeleteExpiredSessions, result: &result.Sessions},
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
) (DatabaseCleanupResourceResult, error) {
	var result DatabaseCleanupResourceResult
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
