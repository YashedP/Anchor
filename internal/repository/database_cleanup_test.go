//nolint:paralleltest,wsl_v5 // Repository migrations share state; fixture setup stays grouped.
package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestDatabaseCleanupRepositoryDeletesOnlyExpiredAuthenticationState(t *testing.T) {
	database := newRepositoryTestDB(t)
	now := timestamp.From(time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC))
	expired := now.Add(-time.Hour)
	active := now.Add(time.Hour)

	mustExec(t, database, `INSERT INTO users (id,email,pending_email,created_at) VALUES ($1,$2,$3,$4)`, "cleanup-user", "owner@example.test", "next@example.test", now)
	mustExec(t, database, `INSERT INTO sessions (id,user_id,token_hash,expires_at,created_at,last_seen_at,recent_auth_verified_at) VALUES ($1,$2,$3,$4,$5,$5,$5),($6,$2,$7,$8,$5,$5,$5)`,
		"expired-session", "cleanup-user", "expired-session-hash", expired, now, "active-session", "active-session-hash", active)
	mustExec(t, database, `INSERT INTO auth_grants (id,user_id,type,token_hash,expires_at,created_at) VALUES ($1,$2,$3,$4,$5,$6),($7,$2,$8,$9,$10,$6)`,
		"expired-grant", "cleanup-user", "password_reset", "expired-grant-hash", expired, now, "active-grant", "cleanup-user-secondary", "active-grant-hash", active)
	mustExec(t, database, `INSERT INTO email_auth_challenges (id,user_id,email,purpose,browser_secret_hash,code_hash,expires_at,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8),($9,$2,$3,$4,$10,$11,$12,$8)`,
		"expired-challenge", "cleanup-user", "next@example.test", "email_change", "expired-browser", "expired-code", expired, now,
		"active-challenge", "active-browser", "active-code", active)

	cleanup := repository.NewDatabaseCleanupRepository(database)
	if deleted, err := cleanup.DeleteExpiredAuthGrants(context.Background(), now, 10); err != nil || deleted != 1 {
		t.Fatalf("DeleteExpiredAuthGrants() = %d, %v", deleted, err)
	}
	if deleted, err := cleanup.DeleteExpiredEmailAuthChallenges(context.Background(), now, 10); err != nil || deleted != 1 {
		t.Fatalf("DeleteExpiredEmailAuthChallenges() = %d, %v", deleted, err)
	}
	if deleted, err := cleanup.DeleteExpiredSessions(context.Background(), now, 10); err != nil || deleted != 1 {
		t.Fatalf("DeleteExpiredSessions() = %d, %v", deleted, err)
	}

	if count := mustCount(t, database, `SELECT COUNT(*) FROM auth_grants`); count != 1 {
		t.Fatalf("remaining auth grants = %d", count)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM email_auth_challenges`); count != 1 {
		t.Fatalf("remaining challenges = %d", count)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM sessions`); count != 1 {
		t.Fatalf("remaining sessions = %d", count)
	}
	var pendingEmail *string
	if err := database.Get(&pendingEmail, `SELECT pending_email FROM users WHERE id=$1`, "cleanup-user"); err != nil {
		t.Fatalf("load pending email: %v", err)
	}
	if pendingEmail == nil || *pendingEmail != "next@example.test" {
		t.Fatalf("pending email = %v, want retained while active challenge exists", pendingEmail)
	}
}
