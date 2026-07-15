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

	seedCleanupTokenState(t, database, now)

	deleted, err := repo.DeleteExpiredTokens(ctx, cutoff, 2)
	if err != nil {
		t.Fatalf("DeleteExpiredTokens() first batch error = %v", err)
	}

	if deleted != 2 {
		t.Fatalf("DeleteExpiredTokens() first batch = %d, want 2", deleted)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND pending_email IS NULL`, "cleanup-email-oldest"); got != 1 {
		t.Fatalf("oldest expired email pending state cleared count = %d, want 1", got)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND pending_email = $2`, "cleanup-email-next", "next@example.com"); got != 1 {
		t.Fatalf("next-batch pending email count = %d, want 1", got)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM tokens WHERE id = $1`, "cleanup-active-email-token"); got != 1 {
		t.Fatalf("active email token count = %d, want 1", got)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND pending_email = $2`, "cleanup-active-email", "active@example.com"); got != 1 {
		t.Fatalf("active pending email count = %d, want 1", got)
	}

	deleted, err = repo.DeleteExpiredTokens(ctx, cutoff, 2)
	if err != nil || deleted != 1 {
		t.Fatalf("DeleteExpiredTokens() second batch = %d, %v; want 1, nil", deleted, err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM users WHERE id = $1 AND pending_email IS NULL`, "cleanup-email-next"); got != 1 {
		t.Fatalf("second expired email pending state cleared count = %d, want 1", got)
	}

	deleted, err = repo.DeleteExpiredTokens(ctx, cutoff, 2)
	if err != nil || deleted != 0 {
		t.Fatalf("DeleteExpiredTokens() empty batch = %d, %v; want 0, nil", deleted, err)
	}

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

	seedCleanupSessions(t, database, now)
	assertCleanupBatches(t, "sessions", func(limit int) (int64, error) {
		return repo.DeleteExpiredSessions(ctx, cutoff, limit)
	})

	if got := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE expires_at > $1`, cutoff); got != 1 {
		t.Fatalf("active session count = %d, want 1", got)
	}
}

func seedCleanupTokenState(t *testing.T, database *sqlx.DB, now time.Time) {
	t.Helper()

	for _, user := range []struct {
		id           string
		pendingEmail string
	}{
		{id: "cleanup-email-oldest", pendingEmail: "oldest@example.com"},
		{id: "cleanup-forgot"},
		{id: "cleanup-email-next", pendingEmail: "next@example.com"},
		{id: "cleanup-active-email", pendingEmail: "active@example.com"},
	} {
		seedUser(t, database, user.id)

		if user.pendingEmail != "" {
			mustExec(t, database, `UPDATE users SET pending_email = $1 WHERE id = $2`, user.pendingEmail, user.id)
		}
	}

	seedToken(t, database, "cleanup-email-oldest-token", "cleanup-email-oldest", model.TokenTypeEmailChange, "cleanup-email-oldest-hash", now.Add(-3*time.Hour))
	seedToken(t, database, "cleanup-forgot-token", "cleanup-forgot", model.TokenTypeForgotPassword, "cleanup-forgot-hash", now.Add(-2*time.Hour))
	seedToken(t, database, "cleanup-email-next-token", "cleanup-email-next", model.TokenTypeEmailChange, "cleanup-email-next-hash", now.Add(-time.Hour))
	seedToken(t, database, "cleanup-active-email-token", "cleanup-active-email", model.TokenTypeEmailChange, "cleanup-active-email-hash", now.Add(time.Hour))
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

		expiresAt := now.Add(-time.Duration(5-index) * time.Hour)
		if index == 4 {
			expiresAt = now.Add(time.Hour)
		}

		mustExec(t, database, `
			INSERT INTO email_auth_challenges (
				id, email, purpose, browser_secret_hash, code_hash,
				failed_attempts, expires_at, created_at
			) VALUES ($1, $2, $3, $4, $5, 0, $6, $7)
		`, "cleanup-challenge-"+suffix, "cleanup-"+suffix+"@example.com",
			model.EmailAuthChallengePurposeSignIn, "cleanup-browser-hash-"+suffix,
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
