//nolint:wsl_v5,nlreturn // Cleanup fixtures and assertions are intentionally grouped by resource.
package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var errCleanupDatabaseUnavailable = errors.New("database unavailable")

type cleanupRepositoryStub struct {
	authGrants          []int64
	emailChallenges     []int64
	sessions            []int64
	authGrantCalls      int
	emailChallengeCalls int
	sessionCalls        int
	err                 error
}

func (s *cleanupRepositoryStub) DeleteExpiredAuthGrants(context.Context, timestamp.Time, int) (int64, error) {
	s.authGrantCalls++
	return cleanupStubResult(s.authGrants, s.authGrantCalls, s.err)
}

func (s *cleanupRepositoryStub) DeleteExpiredEmailAuthChallenges(context.Context, timestamp.Time, int) (int64, error) {
	s.emailChallengeCalls++
	return cleanupStubResult(s.emailChallenges, s.emailChallengeCalls, s.err)
}

func (s *cleanupRepositoryStub) DeleteExpiredSessions(context.Context, timestamp.Time, int) (int64, error) {
	s.sessionCalls++
	return cleanupStubResult(s.sessions, s.sessionCalls, s.err)
}

func cleanupStubResult(results []int64, call int, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	if call > len(results) {
		return 0, nil
	}
	return results[call-1], nil
}

func TestDatabaseCleanupRejectsInvalidLimits(t *testing.T) {
	t.Parallel()
	cleanup := service.NewDatabaseCleanupService(identity.NewCleanup(&cleanupRepositoryStub{}))
	for _, input := range []struct {
		batchSize  int
		maxBatches int
	}{{0, 1}, {1, 0}, {-1, 1}, {1, -1}} {
		if _, err := cleanup.Run(context.Background(), timestamp.Now(), input.batchSize, input.maxBatches); !errors.Is(err, service.ErrInvalidDatabaseCleanupLimit) {
			t.Fatalf("Run(%d, %d) error = %v", input.batchSize, input.maxBatches, err)
		}
	}
}

func TestDatabaseCleanupRunsBoundedBatchesPerResource(t *testing.T) {
	t.Parallel()
	repository := &cleanupRepositoryStub{
		authGrants:      []int64{2, 1},
		emailChallenges: []int64{2, 2},
		sessions:        []int64{0},
	}
	result, err := service.NewDatabaseCleanupService(identity.NewCleanup(repository)).Run(context.Background(), timestamp.Now(), 2, 2)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.AuthGrants.Deleted != 3 || result.AuthGrants.BatchLimitReached {
		t.Fatalf("auth grants result = %#v", result.AuthGrants)
	}
	if result.EmailAuthChallenges.Deleted != 4 || !result.EmailAuthChallenges.BatchLimitReached {
		t.Fatalf("email challenges result = %#v", result.EmailAuthChallenges)
	}
	if result.Sessions.Deleted != 0 || result.Sessions.BatchLimitReached {
		t.Fatalf("sessions result = %#v", result.Sessions)
	}
}

func TestDatabaseCleanupStopsOnRepositoryError(t *testing.T) {
	t.Parallel()
	_, err := service.NewDatabaseCleanupService(identity.NewCleanup(&cleanupRepositoryStub{err: errCleanupDatabaseUnavailable})).Run(context.Background(), timestamp.Now(), 2, 2)
	if !errors.Is(err, errCleanupDatabaseUnavailable) {
		t.Fatalf("Run() error = %v, want sentinel", err)
	}
}
