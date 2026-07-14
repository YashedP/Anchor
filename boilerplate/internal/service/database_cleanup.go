package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrInvalidDatabaseCleanupLimit = errors.New("database cleanup limits must be positive")

type DatabaseCleanupResourceResult struct {
	Deleted           int64
	BatchLimitReached bool
}

type DatabaseCleanupResult struct {
	Tokens              DatabaseCleanupResourceResult
	AuthGrants          DatabaseCleanupResourceResult
	EmailAuthChallenges DatabaseCleanupResourceResult
	Sessions            DatabaseCleanupResourceResult
}

type DatabaseCleanupService struct {
	repo repository.DatabaseCleanupRepository
}

func NewDatabaseCleanupService(repo repository.DatabaseCleanupRepository) *DatabaseCleanupService {
	return &DatabaseCleanupService{repo: repo}
}

func (s *DatabaseCleanupService) Run(
	ctx context.Context,
	expiredAt timestamp.Time,
	batchSize, maxBatches int,
) (DatabaseCleanupResult, error) {
	var result DatabaseCleanupResult

	if batchSize <= 0 || maxBatches <= 0 {
		return result, ErrInvalidDatabaseCleanupLimit
	}

	resources := []struct {
		name   string
		delete func(context.Context, timestamp.Time, int) (int64, error)
		result *DatabaseCleanupResourceResult
	}{
		{name: "tokens", delete: s.repo.DeleteExpiredTokens, result: &result.Tokens},
		{name: "auth grants", delete: s.repo.DeleteExpiredAuthGrants, result: &result.AuthGrants},
		{name: "email auth challenges", delete: s.repo.DeleteExpiredEmailAuthChallenges, result: &result.EmailAuthChallenges},
		{name: "sessions", delete: s.repo.DeleteExpiredSessions, result: &result.Sessions},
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
