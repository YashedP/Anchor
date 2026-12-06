package service

import (
	"context"
	"fmt"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrInvalidDatabaseCleanupLimit = identity.ErrInvalidCleanupLimit

type DatabaseCleanupResourceResult = identity.CleanupResourceResult

type DatabaseCleanupResult struct {
	AuthGrants          DatabaseCleanupResourceResult
	EmailAuthChallenges DatabaseCleanupResourceResult
	Sessions            DatabaseCleanupResourceResult
	Objects             ObjectCleanupResult
}

type DatabaseCleanupService struct {
	identityCleanup databaseIdentityCleanup
	objectCleanup   databaseObjectCleanupService
}

type databaseIdentityCleanup interface {
	DeleteExpired(ctx context.Context, expiredAt timestamp.Time, batchSize, maxBatches int) (identity.CleanupResult, error)
}

type databaseObjectCleanupService interface {
	RunReady(ctx context.Context, now timestamp.Time, batchSize, maxBatches int) (ObjectCleanupResult, error)
}

var (
	_ databaseIdentityCleanup      = (*identity.Cleanup)(nil)
	_ databaseObjectCleanupService = (*ObjectCleanupService)(nil)
)

func NewDatabaseCleanupService(
	identityCleanup databaseIdentityCleanup,
	objectCleanup databaseObjectCleanupService,
) *DatabaseCleanupService {
	return &DatabaseCleanupService{
		identityCleanup: identityCleanup,
		objectCleanup:   objectCleanup,
	}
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

	identityResult, err := s.identityCleanup.DeleteExpired(ctx, expiredAt, batchSize, maxBatches)
	result.AuthGrants = identityResult.AuthGrants
	result.EmailAuthChallenges = identityResult.EmailAuthChallenges
	result.Sessions = identityResult.Sessions

	if err != nil {
		return result, err //nolint:wrapcheck // Identity names the expired resource that failed.
	}

	objectResult, err := s.objectCleanup.RunReady(ctx, expiredAt, batchSize, maxBatches)
	result.Objects = objectResult

	if err != nil {
		return result, fmt.Errorf("clean queued objects: %w", err)
	}

	return result, nil
}
