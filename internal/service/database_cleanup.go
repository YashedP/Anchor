package service

import (
	"context"

	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var ErrInvalidDatabaseCleanupLimit = identity.ErrInvalidCleanupLimit

type DatabaseCleanupResourceResult = identity.CleanupResourceResult

type DatabaseCleanupResult struct {
	AuthGrants          DatabaseCleanupResourceResult
	EmailAuthChallenges DatabaseCleanupResourceResult
	Sessions            DatabaseCleanupResourceResult
}

type DatabaseCleanupService struct {
	identityCleanup databaseIdentityCleanup
}

type databaseIdentityCleanup interface {
	DeleteExpired(ctx context.Context, expiredAt timestamp.Time, batchSize, maxBatches int) (identity.CleanupResult, error)
}

var _ databaseIdentityCleanup = (*identity.Cleanup)(nil)

func NewDatabaseCleanupService(identityCleanup databaseIdentityCleanup) *DatabaseCleanupService {
	return &DatabaseCleanupService{identityCleanup: identityCleanup}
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

	var identityResult identity.CleanupResult

	err := telemetry.Phase(ctx, "delete expired sign-in data", func(ctx context.Context) error {
		var err error

		identityResult, err = s.identityCleanup.DeleteExpired(ctx, expiredAt, batchSize, maxBatches)

		return err //nolint:wrapcheck // Identity names the expired resource that failed.
	})
	result.AuthGrants = identityResult.AuthGrants
	result.EmailAuthChallenges = identityResult.EmailAuthChallenges
	result.Sessions = identityResult.Sessions

	if err != nil {
		return result, err //nolint:wrapcheck // Identity names the expired resource that failed.
	}

	return result, nil
}
