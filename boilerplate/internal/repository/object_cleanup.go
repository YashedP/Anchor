package repository

import (
	"context"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const objectCleanupJobColumns = "id, storage_path, attempt_count, next_attempt_at, last_attempt_at, created_at"

// ObjectCleanupRepository owns durable storage-deletion jobs.
// consumeriface:ignore
type ObjectCleanupRepository interface {
	Ready(ctx context.Context, now timestamp.Time, limit int) ([]*model.ObjectCleanupJob, error)
	Delete(ctx context.Context, id string) error
	RecordFailure(ctx context.Context, id string, attemptedAt, nextAttemptAt timestamp.Time) error
}

type objectCleanupRepository struct {
	db *sqlx.DB
}

var _ ObjectCleanupRepository = (*objectCleanupRepository)(nil)

func NewObjectCleanupRepository(db *sqlx.DB) *objectCleanupRepository {
	return &objectCleanupRepository{db: db}
}

func (r *objectCleanupRepository) Ready(
	ctx context.Context,
	now timestamp.Time,
	limit int,
) ([]*model.ObjectCleanupJob, error) {
	jobs := []*model.ObjectCleanupJob{}
	if err := r.db.SelectContext(ctx, &jobs, `
		SELECT `+objectCleanupJobColumns+`
		FROM object_cleanup_jobs
		WHERE next_attempt_at <= $1
		ORDER BY next_attempt_at ASC, created_at ASC, id ASC
		LIMIT $2
	`, now, limit); err != nil {
		return nil, fmt.Errorf("list ready object cleanup jobs: %w", err)
	}

	return jobs, nil
}

func (r *objectCleanupRepository) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM object_cleanup_jobs WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete object cleanup job: %w", err)
	}

	return nil
}

func (r *objectCleanupRepository) RecordFailure(
	ctx context.Context,
	id string,
	attemptedAt, nextAttemptAt timestamp.Time,
) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE object_cleanup_jobs
		SET attempt_count = attempt_count + 1,
		    last_attempt_at = $1,
		    next_attempt_at = $2
		WHERE id = $3
	`, attemptedAt, nextAttemptAt, id); err != nil {
		return fmt.Errorf("record object cleanup failure: %w", err)
	}

	return nil
}
