package service_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestObjectCleanupProcessContinuesAfterStorageFailure(t *testing.T) {
	t.Parallel()

	now := timestamp.From(time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC))
	jobs := []*model.ObjectCleanupJob{
		objectCleanupJob("job-one", "objects/one", now),
		objectCleanupJob("job-two", "objects/two", now),
		objectCleanupJob("job-three", "objects/three", now),
	}
	repo := newFakeObjectCleanupRepository(jobs...)
	objectStorage := &fakeObjectCleanupStorage{
		deleteErrors: map[string][]error{"objects/two": {errStorageDown}},
	}
	svc := service.NewObjectCleanupService(repo, objectStorage)

	result, err := svc.Process(context.Background(), jobs, now)
	if !errors.Is(err, errStorageDown) {
		t.Fatalf("Process() error = %v, want storage failure", err)
	}

	if result.Attempted != 3 || result.Deleted != 2 || result.Failed != 1 {
		t.Fatalf("Process() result = %#v, want 3 attempted, 2 deleted, 1 failed", result)
	}

	if len(repo.jobs) != 1 || repo.jobs["job-two"] == nil {
		t.Fatalf("remaining jobs = %#v, want only failed job", repo.jobs)
	}

	failed := repo.jobs["job-two"]
	if failed.AttemptCount != 1 ||
		failed.LastAttemptAt == nil ||
		!failed.LastAttemptAt.Equal(now.Time) ||
		!failed.NextAttemptAt.Equal(now.Add(time.Minute).Time) {
		t.Fatalf("failed job = %#v, want first retry in one minute", failed)
	}

	if len(objectStorage.deletedPaths) != 3 {
		t.Fatalf("storage attempts = %#v, want every independent job attempted", objectStorage.deletedPaths)
	}
}

func TestObjectCleanupEventuallyReconcilesAfterBackoff(t *testing.T) {
	t.Parallel()

	now := timestamp.From(time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC))
	job := objectCleanupJob("job-retry", "objects/retry", now)
	repo := newFakeObjectCleanupRepository(job)
	objectStorage := &fakeObjectCleanupStorage{
		deleteErrors: map[string][]error{"objects/retry": {errStorageDown, nil}},
	}
	svc := service.NewObjectCleanupService(repo, objectStorage)

	first, err := svc.RunReady(context.Background(), now, 10, 2)
	if !errors.Is(err, errStorageDown) || first.Failed != 1 {
		t.Fatalf("first RunReady() = %#v, %v, want durable failure", first, err)
	}

	early, err := svc.RunReady(context.Background(), now.Add(30*time.Second), 10, 2)
	if err != nil || early.Attempted != 0 {
		t.Fatalf("early RunReady() = %#v, %v, want backoff suppression", early, err)
	}

	reconciled, err := svc.RunReady(context.Background(), now.Add(time.Minute), 10, 2)
	if err != nil {
		t.Fatalf("reconciled RunReady() error = %v", err)
	}

	if reconciled.Attempted != 1 || reconciled.Deleted != 1 || len(repo.jobs) != 0 {
		t.Fatalf("reconciled RunReady() = %#v jobs=%#v, want eventual deletion", reconciled, repo.jobs)
	}
}

func TestObjectCleanupCancellationLeavesJobsDurable(t *testing.T) {
	t.Parallel()

	now := timestamp.Now()
	jobs := []*model.ObjectCleanupJob{
		objectCleanupJob("job-cancel-one", "objects/cancel-one", now),
		objectCleanupJob("job-cancel-two", "objects/cancel-two", now),
	}
	repo := newFakeObjectCleanupRepository(jobs...)
	ctx, cancel := context.WithCancel(context.Background())
	objectStorage := &fakeObjectCleanupStorage{
		cancel:       cancel,
		cancelOnPath: "objects/cancel-one",
	}
	svc := service.NewObjectCleanupService(repo, objectStorage)

	result, err := svc.Process(ctx, jobs, now)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Process() error = %v, want context cancellation", err)
	}

	if result.Attempted != 1 || result.Deleted != 0 || len(repo.jobs) != 2 {
		t.Fatalf("Process() result/jobs = %#v/%#v, want every job durable", result, repo.jobs)
	}

	if repo.jobs["job-cancel-one"].AttemptCount != 0 {
		t.Fatalf("cancelled job attempts = %d, want unchanged retry state", repo.jobs["job-cancel-one"].AttemptCount)
	}
}

func TestObjectCleanupPersistenceFailureKeepsJobRetryable(t *testing.T) {
	t.Parallel()

	now := timestamp.Now()
	job := objectCleanupJob("job-ack", "objects/ack", now)
	repo := newFakeObjectCleanupRepository(job)
	repo.deleteErr = errCleanupUnavailable
	svc := service.NewObjectCleanupService(repo, &fakeObjectCleanupStorage{})

	result, err := svc.Process(context.Background(), []*model.ObjectCleanupJob{job}, now)
	if !errors.Is(err, errCleanupUnavailable) {
		t.Fatalf("Process() error = %v, want acknowledgment failure", err)
	}

	if result.Attempted != 1 || result.Failed != 1 || repo.jobs[job.ID] == nil {
		t.Fatalf("Process() result/jobs = %#v/%#v, want retryable durable job", result, repo.jobs)
	}
}

func TestObjectCleanupRunReadyIsBoundedAndCapsBackoff(t *testing.T) {
	t.Parallel()

	now := timestamp.Now()
	repo := newFakeObjectCleanupRepository()

	for index := range 5 {
		job := objectCleanupJob("job-bounded-"+string(rune('a'+index)), "objects/bounded-"+string(rune('a'+index)), now)
		repo.jobs[job.ID] = job
	}

	svc := service.NewObjectCleanupService(repo, &fakeObjectCleanupStorage{})

	result, err := svc.RunReady(context.Background(), now, 2, 2)
	if err != nil {
		t.Fatalf("RunReady() error = %v", err)
	}

	if result.Attempted != 4 || result.Deleted != 4 || !result.BatchLimitReached || len(repo.jobs) != 1 {
		t.Fatalf("RunReady() result/jobs = %#v/%d, want bounded four-job cleanup", result, len(repo.jobs))
	}

	capped := objectCleanupJob("job-capped", "objects/capped", now)
	capped.AttemptCount = 20
	repo = newFakeObjectCleanupRepository(capped)

	svc = service.NewObjectCleanupService(repo, &fakeObjectCleanupStorage{
		deleteErrors: map[string][]error{"objects/capped": {errStorageDown}},
	})
	if _, err := svc.Process(context.Background(), []*model.ObjectCleanupJob{capped}, now); !errors.Is(err, errStorageDown) {
		t.Fatalf("Process(capped) error = %v, want storage failure", err)
	}

	if !repo.jobs[capped.ID].NextAttemptAt.Equal(now.Add(24 * time.Hour).Time) {
		t.Fatalf("capped next attempt = %v, want 24-hour maximum", repo.jobs[capped.ID].NextAttemptAt)
	}
}

type fakeObjectCleanupRepository struct {
	jobs      map[string]*model.ObjectCleanupJob
	deleteErr error
	recordErr error
}

func newFakeObjectCleanupRepository(jobs ...*model.ObjectCleanupJob) *fakeObjectCleanupRepository {
	repo := &fakeObjectCleanupRepository{jobs: make(map[string]*model.ObjectCleanupJob, len(jobs))}
	for _, job := range jobs {
		repo.jobs[job.ID] = cloneObjectCleanupJob(job)
	}

	return repo
}

func (r *fakeObjectCleanupRepository) Ready(
	_ context.Context,
	now timestamp.Time,
	limit int,
) ([]*model.ObjectCleanupJob, error) {
	jobs := make([]*model.ObjectCleanupJob, 0, len(r.jobs))
	for _, job := range r.jobs {
		if !job.NextAttemptAt.After(now.Time) {
			jobs = append(jobs, cloneObjectCleanupJob(job))
		}
	}

	sort.Slice(jobs, func(first, second int) bool {
		if !jobs[first].NextAttemptAt.Equal(jobs[second].NextAttemptAt.Time) {
			return jobs[first].NextAttemptAt.Before(jobs[second].NextAttemptAt.Time)
		}

		if !jobs[first].CreatedAt.Equal(jobs[second].CreatedAt.Time) {
			return jobs[first].CreatedAt.Before(jobs[second].CreatedAt.Time)
		}

		return jobs[first].ID < jobs[second].ID
	})

	if len(jobs) > limit {
		jobs = jobs[:limit]
	}

	return jobs, nil
}

func (r *fakeObjectCleanupRepository) Delete(_ context.Context, id string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}

	delete(r.jobs, id)

	return nil
}

func (r *fakeObjectCleanupRepository) RecordFailure(
	_ context.Context,
	id string,
	attemptedAt, nextAttemptAt timestamp.Time,
) error {
	if r.recordErr != nil {
		return r.recordErr
	}

	job := r.jobs[id]
	job.AttemptCount++
	job.LastAttemptAt = &attemptedAt
	job.NextAttemptAt = nextAttemptAt

	return nil
}

type fakeObjectCleanupStorage struct {
	deleteErrors map[string][]error
	deletedPaths []string
	cancel       context.CancelFunc
	cancelOnPath string
}

func (s *fakeObjectCleanupStorage) DeleteObject(ctx context.Context, path string) error {
	s.deletedPaths = append(s.deletedPaths, path)
	if path == s.cancelOnPath {
		s.cancel()

		return fmt.Errorf("cancel object cleanup: %w", ctx.Err())
	}

	errorsForPath := s.deleteErrors[path]
	if len(errorsForPath) == 0 {
		return nil
	}

	err := errorsForPath[0]
	s.deleteErrors[path] = errorsForPath[1:]

	return err
}

func objectCleanupJob(id, path string, now timestamp.Time) *model.ObjectCleanupJob {
	return &model.ObjectCleanupJob{
		ID:            id,
		StoragePath:   path,
		NextAttemptAt: now,
		CreatedAt:     now,
	}
}

func cloneObjectCleanupJob(job *model.ObjectCleanupJob) *model.ObjectCleanupJob {
	cloned := *job
	if job.LastAttemptAt != nil {
		lastAttemptAt := *job.LastAttemptAt
		cloned.LastAttemptAt = &lastAttemptAt
	}

	return &cloned
}
