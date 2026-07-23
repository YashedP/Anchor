//nolint:wsl_v5 // Migration-backed cleanup tests favor compact fixture loops.
package repository_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestDatabaseCleanupRepositorySQLite(t *testing.T) {
	t.Parallel()

	runDatabaseCleanupRepositoryContract(t, newRepositoryTestDB(t))
}

func TestDatabaseCleanupRepositoryPostgres(t *testing.T) {
	t.Parallel()

	runDatabaseCleanupRepositoryContract(t, newPostgresRepositoryTestDB(t))
}

func runDatabaseCleanupRepositoryContract(t *testing.T, database *sqlx.DB) {
	t.Helper()

	ctx := context.Background()
	now := repositoryTestNow()
	cutoff := timestamp.From(now)
	repo := repository.NewDatabaseCleanupRepository(database)

	seedCleanupAuthGrants(t, database, now)
	assertCleanupBatches(t, "auth grants", func(limit int) (int64, error) {
		return repo.DeleteExpiredAuthGrants(ctx, cutoff, limit)
	})

	if got := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants WHERE expires_at > $1`, cutoff); got != 1 {
		t.Fatalf("active auth grant count = %d, want 1", got)
	}

	seedCleanupEmailAuthChallenges(t, database, now)
	assertCleanupBatches(t, "email auth challenges", func(limit int) (int64, error) {
		return repo.DeleteExpiredEmailAuthChallenges(ctx, cutoff, limit)
	})

	if got := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges WHERE expires_at > $1`, cutoff); got != 1 {
		t.Fatalf("active email auth challenge count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id IN ($1, $2) AND pending_email IS NULL`, "cleanup-challenge-user-1", "cleanup-challenge-user-3"); got != 2 {
		t.Fatalf("expired pending email state cleared count = %d, want 2", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND pending_email = $2`, "cleanup-challenge-user-4", "cleanup-4@example.com"); got != 1 {
		t.Fatalf("active pending email state count = %d, want 1", got)
	}

	seedCleanupSessions(t, database, now)
	assertCleanupBatches(t, "sessions", func(limit int) (int64, error) {
		return repo.DeleteExpiredSessions(ctx, cutoff, limit)
	})

	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE expires_at > $1`, cutoff); got != 1 {
		t.Fatalf("active session count = %d, want 1", got)
	}
}

func seedCleanupAuthGrants(t *testing.T, database *sqlx.DB, now time.Time) {
	t.Helper()

	for index := 1; index <= 4; index++ {
		suffix := strconv.Itoa(index)
		userID := "cleanup-grant-user-" + suffix
		seedUser(t, database, userID)
		grant := seedAuthGrant(t, database, "cleanup-grant-"+suffix, userID, "cleanup-grant-hash-"+suffix)

		expiresAt := now.Add(-time.Duration(5-index) * time.Hour)
		if index == 4 {
			expiresAt = now.Add(time.Hour)
		}

		mustExec(t, database, `UPDATE auth_grants SET expires_at = $1 WHERE id = $2`, timestamp.From(expiresAt), grant.ID)
	}
}

func seedCleanupEmailAuthChallenges(t *testing.T, database *sqlx.DB, now time.Time) {
	t.Helper()

	for index := 1; index <= 4; index++ {
		suffix := strconv.Itoa(index)
		userID := "cleanup-challenge-user-" + suffix
		seedUser(t, database, userID)

		expiresAt := now.Add(-time.Duration(5-index) * time.Hour)
		if index == 4 {
			expiresAt = now.Add(time.Hour)
		}

		purpose := model.EmailAuthChallengePurposeSignIn
		var challengeUserID *string
		if index != 2 {
			purpose = model.EmailAuthChallengePurposeEmailChange
			challengeUserID = &userID
			mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, "cleanup-"+suffix+"@example.com", userID)
		}

		mustExec(t, database, `
			INSERT INTO email_auth_challenges (
				id, user_id, email, purpose, browser_secret_hash, code_hash,
				failed_attempts, expires_at, created_at
			) VALUES ($1, $2, $3, $4, $5, $6, 0, $7, $8)
		`, "cleanup-challenge-"+suffix, challengeUserID, "cleanup-"+suffix+"@example.com",
			purpose, "cleanup-browser-hash-"+suffix,
			"cleanup-code-hash-"+suffix, timestamp.From(expiresAt), timestamp.From(now))
	}
}

func seedCleanupSessions(t *testing.T, database *sqlx.DB, now time.Time) {
	t.Helper()

	seedUser(t, database, "cleanup-session-user")

	for index := 1; index <= 4; index++ {
		suffix := strconv.Itoa(index)
		id := "cleanup-session-" + suffix
		seedSession(t, database, id, "cleanup-session-user", "cleanup-session-hash-"+suffix)

		expiresAt := now.Add(-time.Duration(5-index) * time.Hour)
		if index == 4 {
			expiresAt = now.Add(time.Hour)
		}

		mustExec(t, database, `UPDATE sessions SET expires_at = $1 WHERE id = $2`, timestamp.From(expiresAt), id)
	}
}

func assertCleanupBatches(t *testing.T, resource string, deleteBatch func(int) (int64, error)) {
	t.Helper()

	deleted, err := deleteBatch(2)
	if err != nil || deleted != 2 {
		t.Fatalf("delete expired %s first batch = %d, %v; want 2, nil", resource, deleted, err)
	}

	deleted, err = deleteBatch(2)
	if err != nil || deleted != 1 {
		t.Fatalf("delete expired %s second batch = %d, %v; want 1, nil", resource, deleted, err)
	}

	deleted, err = deleteBatch(2)
	if err != nil || deleted != 0 {
		t.Fatalf("delete expired %s empty batch = %d, %v; want 0, nil", resource, deleted, err)
	}
}
