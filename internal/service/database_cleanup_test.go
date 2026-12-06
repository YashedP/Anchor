package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var errCleanupUnavailable = errors.New("cleanup unavailable")

func TestDatabaseCleanupServiceUsesBoundedBatches(t *testing.T) {
	t.Parallel()

	repo := &fakeDatabaseCleanupRepository{
		authGrants:          cleanupSequence{batches: []cleanupBatch{{deleted: 2}, {deleted: 2}}},
		emailAuthChallenges: cleanupSequence{batches: []cleanupBatch{{deleted: 0}}},
		sessions:            cleanupSequence{batches: []cleanupBatch{{deleted: 2}, {deleted: 1}}},
	}
	objectCleanup := &fakeDatabaseObjectCleanup{
		result: service.ObjectCleanupResult{Attempted: 2, Deleted: 2},
	}
	svc := service.NewDatabaseCleanupService(identity.NewCleanup(repo), objectCleanup)
	cutoff := timestamp.From(time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC))

	result, err := svc.Run(context.Background(), cutoff, 2, 2)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if result.AuthGrants.Deleted != 4 || !result.AuthGrants.BatchLimitReached {
		t.Fatalf("auth grant result = %#v, want 4 deleted with limit reached", result.AuthGrants)
	}

	if result.EmailAuthChallenges.Deleted != 0 || result.EmailAuthChallenges.BatchLimitReached {
		t.Fatalf("email auth challenge result = %#v, want empty without limit", result.EmailAuthChallenges)
	}

	if result.Sessions.Deleted != 3 || result.Sessions.BatchLimitReached {
		t.Fatalf("session result = %#v, want 3 deleted without limit", result.Sessions)
	}

	if result.Objects.Attempted != 2 || result.Objects.Deleted != 2 {
		t.Fatalf("object cleanup result = %#v, want 2 attempted and deleted", result.Objects)
	}

	if repo.lastCutoff != cutoff || repo.lastLimit != 2 ||
		objectCleanup.lastNow != cutoff || objectCleanup.lastBatchSize != 2 || objectCleanup.lastMaxBatches != 2 {
		t.Fatalf("repository inputs = cutoff:%v limit:%d, want %v and 2", repo.lastCutoff, repo.lastLimit, cutoff)
	}
}

func TestDatabaseCleanupServiceRejectsInvalidLimits(t *testing.T) {
	t.Parallel()

	svc := service.NewDatabaseCleanupService(identity.NewCleanup(&fakeDatabaseCleanupRepository{}), &fakeDatabaseObjectCleanup{})
	for _, limits := range []struct {
		batchSize  int
		maxBatches int
	}{{batchSize: 0, maxBatches: 1}, {batchSize: 1, maxBatches: 0}, {batchSize: -1, maxBatches: 1}} {
		if _, err := svc.Run(context.Background(), timestamp.Now(), limits.batchSize, limits.maxBatches); !errors.Is(err, service.ErrInvalidDatabaseCleanupLimit) {
			t.Fatalf("Run(%d, %d) error = %v, want ErrInvalidDatabaseCleanupLimit", limits.batchSize, limits.maxBatches, err)
		}
	}
}

func TestDatabaseCleanupServiceStopsAfterRepositoryFailure(t *testing.T) {
	t.Parallel()

	repo := &fakeDatabaseCleanupRepository{
		authGrants:          cleanupSequence{batches: []cleanupBatch{{deleted: 1}}},
		emailAuthChallenges: cleanupSequence{batches: []cleanupBatch{{err: errCleanupUnavailable}}},
	}
	objectCleanup := &fakeDatabaseObjectCleanup{}
	svc := service.NewDatabaseCleanupService(identity.NewCleanup(repo), objectCleanup)

	result, err := svc.Run(context.Background(), timestamp.Now(), 2, 2)
	if !errors.Is(err, errCleanupUnavailable) {
		t.Fatalf("Run() error = %v, want wrapped repository failure", err)
	}

	if result.AuthGrants.Deleted != 1 || repo.sessions.calls != 0 || objectCleanup.calls != 0 {
		t.Fatalf("partial result/repository calls = %#v/%#v, want stop after email challenges", result, repo)
	}
}

func TestDatabaseCleanupServiceReturnsObjectCleanupFailure(t *testing.T) {
	t.Parallel()

	objectCleanup := &fakeDatabaseObjectCleanup{
		result: service.ObjectCleanupResult{Attempted: 2, Deleted: 1, Failed: 1},
		err:    errCleanupUnavailable,
	}
	svc := service.NewDatabaseCleanupService(identity.NewCleanup(&fakeDatabaseCleanupRepository{}), objectCleanup)

	result, err := svc.Run(context.Background(), timestamp.Now(), 2, 2)
	if !errors.Is(err, errCleanupUnavailable) {
		t.Fatalf("Run() error = %v, want object cleanup failure", err)
	}

	if result.Objects.Attempted != 2 || result.Objects.Deleted != 1 || result.Objects.Failed != 1 {
		t.Fatalf("Run() objects = %#v, want partial object cleanup result", result.Objects)
	}
}

type cleanupBatch struct {
	deleted int64
	err     error
}

type cleanupSequence struct {
	batches []cleanupBatch
	calls   int
}

type fakeDatabaseCleanupRepository struct {
	authGrants          cleanupSequence
	emailAuthChallenges cleanupSequence
	sessions            cleanupSequence
	lastCutoff          timestamp.Time
	lastLimit           int
}

type fakeDatabaseObjectCleanup struct {
	result         service.ObjectCleanupResult
	err            error
	calls          int
	lastNow        timestamp.Time
	lastBatchSize  int
	lastMaxBatches int
}

func (s *fakeDatabaseObjectCleanup) RunReady(
	_ context.Context,
	now timestamp.Time,
	batchSize, maxBatches int,
) (service.ObjectCleanupResult, error) {
	s.calls++
	s.lastNow = now
	s.lastBatchSize = batchSize
	s.lastMaxBatches = maxBatches

	return s.result, s.err
}

func (r *fakeDatabaseCleanupRepository) DeleteExpiredAuthGrants(_ context.Context, cutoff timestamp.Time, limit int) (int64, error) {
	r.recordInputs(cutoff, limit)

	return nextCleanupBatch(&r.authGrants)
}

func (r *fakeDatabaseCleanupRepository) DeleteExpiredEmailAuthChallenges(_ context.Context, cutoff timestamp.Time, limit int) (int64, error) {
	r.recordInputs(cutoff, limit)

	return nextCleanupBatch(&r.emailAuthChallenges)
}

func (r *fakeDatabaseCleanupRepository) DeleteExpiredSessions(_ context.Context, cutoff timestamp.Time, limit int) (int64, error) {
	r.recordInputs(cutoff, limit)

	return nextCleanupBatch(&r.sessions)
}

func (r *fakeDatabaseCleanupRepository) recordInputs(cutoff timestamp.Time, limit int) {
	r.lastCutoff = cutoff
	r.lastLimit = limit
}

func nextCleanupBatch(sequence *cleanupSequence) (int64, error) {
	call := sequence.calls

	sequence.calls++
	if call >= len(sequence.batches) {
		return 0, nil
	}

	batch := sequence.batches[call]

	return batch.deleted, batch.err
}
