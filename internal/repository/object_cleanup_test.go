//nolint:paralleltest,wsl_v5 // Migration-backed repository contracts serialize database setup.
package repository_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestObjectCleanupRepositorySQLite(t *testing.T) {
	runObjectCleanupRepositoryContract(t, newRepositoryTestDB(t))
}

func TestObjectCleanupRepositoryPostgres(t *testing.T) {
	runObjectCleanupRepositoryContract(t, newPostgresRepositoryTestDB(t))
}

func runObjectCleanupRepositoryContract(t *testing.T, database *sqlx.DB) {
	t.Helper()

	repo := repository.NewObjectCleanupRepository(database)
	now := timestamp.From(repositoryTestNow())
	older := now.Add(-time.Minute)
	future := now.Add(time.Hour)

	seedObjectCleanupJob(t, database, "job-ready-later-created", "objects/later", 0, older, nil, now)
	seedObjectCleanupJob(t, database, "job-ready-first", "objects/first", 1, older, &older, older)
	seedObjectCleanupJob(t, database, "job-future", "objects/future", 0, future, nil, now)

	jobs, err := repo.Ready(context.Background(), now, 2)
	if err != nil {
		t.Fatalf("Ready() error = %v", err)
	}
	if len(jobs) != 2 || jobs[0].ID != "job-ready-first" || jobs[1].ID != "job-ready-later-created" {
		t.Fatalf("Ready() jobs = %#v, want deterministic ready order", jobs)
	}

	attemptedAt := now.Add(time.Minute)
	nextAttemptAt := attemptedAt.Add(2 * time.Minute)
	if err := repo.RecordFailure(context.Background(), jobs[0].ID, attemptedAt, nextAttemptAt); err != nil {
		t.Fatalf("RecordFailure() error = %v", err)
	}

	var failed model.ObjectCleanupJob
	if err := database.GetContext(context.Background(), &failed, `
		SELECT `+objectCleanupTestColumns+` FROM object_cleanup_jobs WHERE id = $1
	`, jobs[0].ID); err != nil {
		t.Fatalf("load failed cleanup job: %v", err)
	}
	if failed.AttemptCount != 2 ||
		failed.LastAttemptAt == nil ||
		!failed.LastAttemptAt.Equal(attemptedAt.Time) ||
		!failed.NextAttemptAt.Equal(nextAttemptAt.Time) {
		t.Fatalf("failed cleanup job = %#v, want incremented attempt and retry schedule", failed)
	}

	if err := repo.Delete(context.Background(), jobs[1].ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if err := repo.Delete(context.Background(), jobs[1].ID); err != nil {
		t.Fatalf("Delete() replay error = %v, want idempotent success", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs WHERE id = $1`, jobs[1].ID); got != 0 {
		t.Fatalf("deleted cleanup job count = %d, want 0", got)
	}
}

func TestAccountDeletionObjectCleanupOutboxSQLite(t *testing.T) {
	runAccountDeletionObjectCleanupOutbox(t, newRepositoryTestDB(t))
}

func TestAccountDeletionObjectCleanupOutboxPostgres(t *testing.T) {
	runAccountDeletionObjectCleanupOutbox(t, newPostgresRepositoryTestDB(t))
}

func runAccountDeletionObjectCleanupOutbox(t *testing.T, database *sqlx.DB) {
	t.Helper()

	repo := repository.NewUserRepository(database)
	now := repositoryTestNow()
	nowTimestamp := timestamp.From(now)
	userID := "object-cleanup-user"

	blockedUserID := "object-cleanup-blocked"
	seedUserWithEmail(t, database, blockedUserID, "blocked@example.com")
	seedSubscription(t, database, "object-cleanup-blocked-subscription", blockedUserID)
	mustExec(
		t,
		database,
		`UPDATE subscriptions SET plan_id = $1, status = $2 WHERE user_id = $3`,
		model.SubscriptionPlanPro,
		model.SubscriptionStatusActive,
		blockedUserID,
	)
	blockedFile := seedFile(t, database, "object-cleanup-blocked-file", blockedUserID, blockedUserID, model.FileTypeAvatar, now)
	if _, err := repo.DeleteAccountIfAllowed(context.Background(), blockedUserID, nowTimestamp); !errors.Is(err, repository.ErrAccountDeletionBlocked) {
		t.Fatalf("DeleteAccountIfAllowed(blocked) error = %v, want ErrAccountDeletionBlocked", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs WHERE storage_path = $1`, blockedFile.StoragePath); got != 0 {
		t.Fatalf("blocked cleanup job count = %d, want 0", got)
	}

	seedUserWithEmail(t, database, userID, "cleanup@example.com")
	seedSubscription(t, database, "object-cleanup-subscription", userID)
	first := seedFile(t, database, "object-cleanup-first", userID, "owner-first", model.FileType("document"), now)
	second := seedFile(t, database, "object-cleanup-second", userID, "owner-second", model.FileType("document"), now.Add(time.Second))
	mustExec(t, database, `UPDATE files SET storage_path = $1 WHERE id = $2`, first.StoragePath, second.ID)

	seedObjectCleanupJob(
		t,
		database,
		"other-object-cleanup-job",
		"objects/other-user",
		0,
		nowTimestamp,
		nil,
		nowTimestamp,
	)

	deleted, err := repo.DeleteAccountIfAllowed(context.Background(), userID, nowTimestamp)
	if err != nil {
		t.Fatalf("DeleteAccountIfAllowed() error = %v", err)
	}
	if len(deleted.CleanupJobs) != 1 || deleted.CleanupJobs[0].StoragePath != first.StoragePath {
		t.Fatalf("DeleteAccountIfAllowed() cleanup jobs = %#v, want one deduplicated path", deleted.CleanupJobs)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, userID); got != 0 {
		t.Fatalf("deleted user count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM files WHERE user_id = $1`, userID); got != 0 {
		t.Fatalf("deleted file count = %d, want 0", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs WHERE storage_path = $1`, first.StoragePath); got != 1 {
		t.Fatalf("durable account cleanup job count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs WHERE id = $1`, "other-object-cleanup-job"); got != 1 {
		t.Fatalf("other cleanup job count = %d, want preserved", got)
	}
}

func TestAccountDeletionBatchesObjectCleanupJobsSQLite(t *testing.T) {
	runAccountDeletionBatchesObjectCleanupJobs(t, newRepositoryTestDB(t))
}

func TestAccountDeletionBatchesObjectCleanupJobsPostgres(t *testing.T) {
	runAccountDeletionBatchesObjectCleanupJobs(t, newPostgresRepositoryTestDB(t))
}

func runAccountDeletionBatchesObjectCleanupJobs(t *testing.T, database *sqlx.DB) {
	t.Helper()

	const fileCount = 101

	repo := repository.NewUserRepository(database)
	now := repositoryTestNow()
	userID := "object-cleanup-batch-user"

	seedUserWithEmail(t, database, userID, "cleanup-batch@example.com")
	seedSubscription(t, database, "object-cleanup-batch-subscription", userID)

	wantPaths := make([]string, 0, fileCount)
	for index := range fileCount {
		id := fmt.Sprintf("object-cleanup-batch-file-%03d", index)
		file := seedFile(t, database, id, userID, id, model.FileType("document"), now.Add(time.Duration(index)*time.Second))
		wantPaths = append(wantPaths, file.StoragePath)
	}
	slices.Reverse(wantPaths)

	deleted, err := repo.DeleteAccountIfAllowed(context.Background(), userID, timestamp.From(now))
	if err != nil {
		t.Fatalf("DeleteAccountIfAllowed() error = %v", err)
	}

	if len(deleted.CleanupJobs) != fileCount {
		t.Fatalf("DeleteAccountIfAllowed() cleanup job count = %d, want %d", len(deleted.CleanupJobs), fileCount)
	}

	for index, job := range deleted.CleanupJobs {
		if job.StoragePath != wantPaths[index] {
			t.Fatalf("cleanup job %d storage path = %q, want %q", index, job.StoragePath, wantPaths[index])
		}
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs`); got != fileCount {
		t.Fatalf("durable cleanup job count = %d, want %d", got, fileCount)
	}
}

func TestAccountDeletionRollsBackObjectCleanupJobs(t *testing.T) {
	database := newRepositoryTestDB(t)
	repo := repository.NewUserRepository(database)
	now := repositoryTestNow()
	userID := "object-cleanup-rollback"

	seedUserWithEmail(t, database, userID, "rollback@example.com")
	seedSubscription(t, database, "object-cleanup-rollback-subscription", userID)
	file := seedFile(t, database, "object-cleanup-rollback-file", userID, userID, model.FileTypeAvatar, now)
	mustExec(t, database, `
		CREATE TRIGGER prevent_object_cleanup_user_delete
		BEFORE DELETE ON users
		WHEN OLD.id = 'object-cleanup-rollback'
		BEGIN
			SELECT RAISE(ABORT, 'forced account deletion failure');
		END
	`)

	if _, err := repo.DeleteAccountIfAllowed(context.Background(), userID, timestamp.From(now)); err == nil {
		t.Fatal("DeleteAccountIfAllowed() error = nil, want forced deletion failure")
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1`, userID); got != 1 {
		t.Fatalf("rolled-back user count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM files WHERE id = $1`, file.ID); got != 1 {
		t.Fatalf("rolled-back file count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM object_cleanup_jobs WHERE storage_path = $1`, file.StoragePath); got != 0 {
		t.Fatalf("rolled-back cleanup job count = %d, want 0", got)
	}
}

const objectCleanupTestColumns = "id, storage_path, attempt_count, next_attempt_at, last_attempt_at, created_at"

func seedObjectCleanupJob(
	t *testing.T,
	database *sqlx.DB,
	id, storagePath string,
	attemptCount int,
	nextAttemptAt timestamp.Time,
	lastAttemptAt *timestamp.Time,
	createdAt timestamp.Time,
) {
	t.Helper()

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO object_cleanup_jobs (
			id, storage_path, attempt_count, next_attempt_at, last_attempt_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6)
	`, id, storagePath, attemptCount, nextAttemptAt, lastAttemptAt, createdAt)
	if err != nil {
		t.Fatalf("seed object cleanup job: %v", err)
	}
}
