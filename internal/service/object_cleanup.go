package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	objectCleanupInitialBackoff = time.Minute
	objectCleanupMaximumBackoff = 24 * time.Hour
)

type ObjectCleanupResult struct {
	Attempted         int64
	Deleted           int64
	Failed            int64
	BatchLimitReached bool
}

type ObjectCleanupService struct {
	repo    repository.ObjectCleanupRepository
	storage objectDeleter
}

type objectDeleter interface {
	DeleteObject(ctx context.Context, key string) error
}

func NewObjectCleanupService(
	repo repository.ObjectCleanupRepository,
	objectStorage objectDeleter,
) *ObjectCleanupService {
	return &ObjectCleanupService{
		repo:    repo,
		storage: objectStorage,
	}
}

func (s *ObjectCleanupService) Process(
	ctx context.Context,
	jobs []*model.ObjectCleanupJob,
	attemptedAt timestamp.Time,
) (ObjectCleanupResult, error) {
	result, err, _ := s.process(ctx, jobs, attemptedAt)

	return result, err
}

func (s *ObjectCleanupService) RunReady(
	ctx context.Context,
	now timestamp.Time,
	batchSize, maxBatches int,
) (ObjectCleanupResult, error) {
	var (
		result ObjectCleanupResult
		errs   []error
	)

	for range maxBatches {
		jobs, err := s.repo.Ready(ctx, now, batchSize)
		if err != nil {
			return result, errors.Join(append(errs, err)...)
		}

		if len(jobs) == 0 {
			return result, errors.Join(errs...)
		}

		batchResult, batchErr, fatal := s.process(ctx, jobs, now)
		result.Attempted += batchResult.Attempted
		result.Deleted += batchResult.Deleted
		result.Failed += batchResult.Failed

		if batchErr != nil {
			errs = append(errs, batchErr)
		}

		if fatal {
			return result, errors.Join(errs...)
		}

		if len(jobs) < batchSize {
			return result, errors.Join(errs...)
		}
	}

	result.BatchLimitReached = true

	return result, errors.Join(errs...)
}

func (s *ObjectCleanupService) process(
	ctx context.Context,
	jobs []*model.ObjectCleanupJob,
	attemptedAt timestamp.Time,
) (ObjectCleanupResult, error, bool) {
	var (
		result ObjectCleanupResult
		errs   []error
	)

	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(append(errs, err)...), true
		}

		result.Attempted++

		if err := s.storage.DeleteObject(ctx, job.StoragePath); err != nil {
			result.Failed++

			if ctxErr := ctx.Err(); ctxErr != nil {
				return result, errors.Join(append(errs, ctxErr)...), true
			}

			nextAttemptAt := attemptedAt.Add(objectCleanupBackoff(job.AttemptCount + 1))
			if recordErr := s.repo.RecordFailure(ctx, job.ID, attemptedAt, nextAttemptAt); recordErr != nil {
				return result, errors.Join(append(errs, err, recordErr)...), true
			}

			slog.WarnContext(ctx, "object cleanup deferred",
				"object_cleanup_job_id", job.ID,
				"storage_path", job.StoragePath,
				"attempt_count", job.AttemptCount+1,
				"error", err,
			)
			errs = append(errs, fmt.Errorf("delete queued object %s: %w", job.ID, err))

			continue
		}

		if err := s.repo.Delete(ctx, job.ID); err != nil {
			result.Failed++

			return result, errors.Join(append(errs, err)...), true
		}

		result.Deleted++
	}

	return result, errors.Join(errs...), false
}

func objectCleanupBackoff(attemptCount int) time.Duration {
	backoff := objectCleanupInitialBackoff

	for attempt := 1; attempt < attemptCount && backoff < objectCleanupMaximumBackoff; attempt++ {
		backoff *= 2
		if backoff > objectCleanupMaximumBackoff {
			return objectCleanupMaximumBackoff
		}
	}

	return backoff
}
