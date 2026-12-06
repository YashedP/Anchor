//nolint:wsl_v5 // Repository contract tests group setup and assertions tightly for readability.
package repository_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	testMaxSuperseded = 100
	testHashB         = "hash-b"
)

func TestSessionRefreshRotationSQLite(t *testing.T) {
	t.Parallel()
	runSessionRefreshRotationContract(t, newRepositoryTestDB(t))
}

func TestSessionRefreshRotationPostgres(t *testing.T) {
	t.Parallel()
	runSessionRefreshRotationContract(t, newPostgresRepositoryTestDB(t))
}

func runSessionRefreshRotationContract(t *testing.T, database *sqlx.DB) {
	t.Helper()

	ctx := context.Background()
	sessions := repository.NewSessionRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUser(t, database, "rotation-user")
	seedUser(t, database, "other-user")
	seedSession(t, database, "rotation-session", "rotation-user", "hash-a")

	// Hypothesis: rotation leaves the old token usable, forgets it, or loses
	// the anchor state.
	rotated, err := sessions.RotateRefreshToken(ctx, "hash-a", testHashB, now.Add(time.Minute), testMaxSuperseded)
	if err != nil {
		t.Fatalf("RotateRefreshToken() error = %v", err)
	}
	if rotated.ID != "rotation-session" || rotated.TokenHash != testHashB ||
		rotated.PreviousTokenHash == nil || *rotated.PreviousTokenHash != "hash-a" ||
		!rotated.LastSeenAt.Equal(now.Add(time.Minute).Time) {
		t.Fatalf("rotated session = %#v", rotated)
	}
	if _, err := sessions.RotateRefreshToken(ctx, "hash-a", "hash-c", now.Add(2*time.Minute), testMaxSuperseded); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("second rotation of replaced token error = %v, want ErrSessionNotFound", err)
	}

	// Hypothesis: a token two rotations old becomes unknown instead of
	// remaining recognisable as superseded.
	if _, err := sessions.RotateRefreshToken(ctx, testHashB, "hash-c", now.Add(3*time.Minute), testMaxSuperseded); err != nil {
		t.Fatalf("RotateRefreshToken(b->c) error = %v", err)
	}
	for hash, supersededAt := range map[string]timestamp.Time{"hash-a": now.Add(time.Minute), testHashB: now.Add(3 * time.Minute)} {
		superseded, err := sessions.SupersededRefreshToken(ctx, hash, now.Add(4*time.Minute))
		if err != nil {
			t.Fatalf("SupersededRefreshToken(%s) error = %v", hash, err)
		}
		if superseded.Session.ID != "rotation-session" || superseded.Session.TokenHash != "hash-c" ||
			*superseded.Session.PreviousTokenHash != testHashB || !superseded.SupersededAt.Equal(supersededAt.Time) {
			t.Fatalf("SupersededRefreshToken(%s) = %#v at %v", hash, superseded.Session, superseded.SupersededAt)
		}
	}
	for _, hash := range []string{"hash-c", "hash-unknown"} {
		if _, err := sessions.SupersededRefreshToken(ctx, hash, now); !errors.Is(err, repository.ErrSessionNotFound) {
			t.Fatalf("SupersededRefreshToken(%s) error = %v, want ErrSessionNotFound", hash, err)
		}
	}

	// Hypothesis: an expired session can still rotate or satisfy a superseded lookup.
	afterExpiry := now.Add(25 * time.Hour)
	if _, err := sessions.RotateRefreshToken(ctx, "hash-c", "hash-late", afterExpiry, testMaxSuperseded); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("RotateRefreshToken(expired) error = %v, want ErrSessionNotFound", err)
	}
	if _, err := sessions.SupersededRefreshToken(ctx, "hash-a", afterExpiry); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("SupersededRefreshToken(expired) error = %v, want ErrSessionNotFound", err)
	}

	// Hypothesis: a session lookup by ID leaks another user's session.
	if _, err := sessions.ActiveByIDAndUser(ctx, "rotation-session", "other-user", now); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ActiveByIDAndUser(other user) error = %v, want ErrSessionNotFound", err)
	}
	if _, err := sessions.ActiveByIDAndUser(ctx, "rotation-session", "rotation-user", afterExpiry); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ActiveByIDAndUser(expired) error = %v, want ErrSessionNotFound", err)
	}

	// Hypothesis: the recent-auth update cannot bound the reissued token
	// because it does not return the session's expiry.
	updated, err := sessions.UpdateRecentAuthVerifiedAt(ctx, "rotation-session", "rotation-user", now.Add(5*time.Minute))
	if err != nil || !updated.RecentAuthVerifiedAt.Equal(now.Add(5*time.Minute).Time) || !updated.ExpiresAt.Equal(now.Add(24*time.Hour).Time) {
		t.Fatalf("UpdateRecentAuthVerifiedAt() = %#v, %v", updated, err)
	}
	if _, err := sessions.UpdateRecentAuthVerifiedAt(ctx, "rotation-session", "other-user", now); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("UpdateRecentAuthVerifiedAt(other user) error = %v, want ErrSessionNotFound", err)
	}
}

func TestSessionUndeliveredRefreshReplacementSQLite(t *testing.T) {
	t.Parallel()
	runSessionUndeliveredRefreshReplacementContract(t, newRepositoryTestDB(t))
}

func TestSessionUndeliveredRefreshReplacementPostgres(t *testing.T) {
	t.Parallel()
	runSessionUndeliveredRefreshReplacementContract(t, newPostgresRepositoryTestDB(t))
}

func runSessionUndeliveredRefreshReplacementContract(t *testing.T, database *sqlx.DB) {
	t.Helper()

	ctx := context.Background()
	sessions := repository.NewSessionRepository(database)
	start := timestamp.From(repositoryTestNow())
	seedUser(t, database, "lost-user")
	seedSession(t, database, "lost-session", "lost-user", "hash-a")
	if _, err := sessions.RotateRefreshToken(ctx, "hash-a", testHashB, start, testMaxSuperseded); err != nil {
		t.Fatalf("RotateRefreshToken() error = %v", err)
	}

	later := start.Add(time.Minute)
	replacement := repository.UndeliveredRefreshTokenReplacement{
		SessionID:       "lost-session",
		PreviousHash:    "hash-a",
		UndeliveredHash: testHashB,
		NewHash:         "hash-c",
		Now:             later,
		GraceCutoff:     later.Add(-30 * time.Second),
		MaxSuperseded:   testMaxSuperseded,
	}

	// Hypothesis: a stale classification (the previous token was superseded
	// after the cutoff) still re-rotates. The failed attempt must change nothing.
	stale := replacement
	stale.GraceCutoff = start.Add(-time.Second)
	if _, err := sessions.ReplaceUndeliveredRefreshToken(ctx, stale); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ReplaceUndeliveredRefreshToken(inside grace) error = %v, want ErrSessionNotFound", err)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = 'lost-session' AND token_hash = 'hash-b'`); count != 1 {
		t.Fatal("rejected replacement changed the current token")
	}

	replaced, err := sessions.ReplaceUndeliveredRefreshToken(ctx, replacement)
	if err != nil {
		t.Fatalf("ReplaceUndeliveredRefreshToken() error = %v", err)
	}
	if replaced.TokenHash != "hash-c" || *replaced.PreviousTokenHash != "hash-a" || !replaced.LastSeenAt.Equal(later.Time) {
		t.Fatalf("replaced session = %#v, want current c with previous still a", replaced)
	}

	// Hypothesis: the previous token's grace clock is not restarted, so a
	// concurrent retry of the same lost response rotates a second time.
	previous, err := sessions.SupersededRefreshToken(ctx, "hash-a", later)
	if err != nil || !previous.SupersededAt.Equal(later.Time) {
		t.Fatalf("previous token after replacement = %#v, %v; want superseded_at restarted", previous, err)
	}

	// Hypothesis: the retired, never-delivered token is forgotten (so its later
	// use is unknown, not reuse) or becomes "previous" (so it could re-rotate).
	retired, err := sessions.SupersededRefreshToken(ctx, testHashB, later)
	if err != nil || !retired.SupersededAt.Equal(later.Time) || *retired.Session.PreviousTokenHash == testHashB {
		t.Fatalf("retired token = %#v, %v", retired, err)
	}

	// Hypothesis: a second replacement from the same stale view succeeds.
	if _, err := sessions.ReplaceUndeliveredRefreshToken(ctx, replacement); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("repeated replacement error = %v, want ErrSessionNotFound", err)
	}
}

func TestSessionRefreshTokenDeletionRequiresGenuineTokenSQLite(t *testing.T) {
	t.Parallel()
	runSessionRefreshTokenDeletionContract(t, newRepositoryTestDB(t))
}

func TestSessionRefreshTokenDeletionRequiresGenuineTokenPostgres(t *testing.T) {
	t.Parallel()
	runSessionRefreshTokenDeletionContract(t, newPostgresRepositoryTestDB(t))
}

func runSessionRefreshTokenDeletionContract(t *testing.T, database *sqlx.DB) {
	t.Helper()

	ctx := context.Background()
	sessions := repository.NewSessionRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUser(t, database, "delete-user")
	seedSession(t, database, "delete-session", "delete-user", "delete-a")
	seedSession(t, database, "bystander-session", "delete-user", "bystander-a")
	rotateChain(t, sessions, now, "delete-a", "delete-b", "delete-c", "delete-d")
	rotateChain(t, sessions, now, "bystander-a", "bystander-b")

	// Hypothesis: a session ID alone, the current token, or another session's
	// token ends the session through the reuse path.
	for _, hash := range []string{"", "garbage", "delete-d", "bystander-a"} {
		if err := sessions.DeleteBySupersededTokenHash(ctx, "delete-session", hash); !errors.Is(err, repository.ErrSessionNotFound) {
			t.Fatalf("DeleteBySupersededTokenHash(%q) error = %v, want ErrSessionNotFound", hash, err)
		}
	}

	// Hypothesis: logout by refresh cookie accepts a token older than the
	// immediately preceding one, or garbage.
	for _, hash := range []string{"", "garbage", "delete-a", "delete-b"} {
		if err := sessions.DeleteByRefreshTokenHash(ctx, hash); !errors.Is(err, repository.ErrSessionNotFound) {
			t.Fatalf("DeleteByRefreshTokenHash(%q) error = %v, want ErrSessionNotFound", hash, err)
		}
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM sessions`); count != 2 {
		t.Fatalf("sessions after rejected deletions = %d, want 2", count)
	}

	if err := sessions.DeleteByRefreshTokenHash(ctx, "delete-c"); err != nil {
		t.Fatalf("DeleteByRefreshTokenHash(previous) error = %v", err)
	}
	if err := sessions.DeleteByRefreshTokenHash(ctx, "bystander-b"); err != nil {
		t.Fatalf("DeleteByRefreshTokenHash(current) error = %v", err)
	}

	seedSession(t, database, "reuse-session", "delete-user", "reuse-a")
	rotateChain(t, sessions, now, "reuse-a", "reuse-b", "reuse-c")
	if err := sessions.DeleteBySupersededTokenHash(ctx, "reuse-session", "reuse-a"); err != nil {
		t.Fatalf("DeleteBySupersededTokenHash() error = %v", err)
	}
	assertNoSupersededRows(t, database)
}

// Hypothesis: superseded-token rows outlive their session on some deletion
// path, or a client looping on refresh grows them without bound.
func TestSupersededRefreshTokensEndWithTheirSessionSQLite(t *testing.T) {
	t.Parallel()
	runSupersededRefreshTokensLifetimeContract(t, newRepositoryTestDB(t))
}

func TestSupersededRefreshTokensEndWithTheirSessionPostgres(t *testing.T) {
	t.Parallel()
	runSupersededRefreshTokensLifetimeContract(t, newPostgresRepositoryTestDB(t))
}

func runSupersededRefreshTokensLifetimeContract(t *testing.T, database *sqlx.DB) {
	t.Helper()

	ctx := context.Background()
	now := repositoryTestNow()
	sessions := repository.NewSessionRepository(database)
	auth := repository.NewAuthRepository(database)
	users := repository.NewUserRepository(database)
	cleanup := repository.NewDatabaseCleanupRepository(database)
	seedUser(t, database, "lifetime-user")
	seedSubscription(t, database, "lifetime-subscription", "lifetime-user")

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}

	endings := []struct {
		name string
		end  func(sessionID string)
	}{
		{name: "logout or session deletion", end: func(sessionID string) {
			if err := sessions.DeleteByIDAndUser(ctx, sessionID, "lifetime-user"); err != nil {
				t.Fatalf("DeleteByIDAndUser() error = %v", err)
			}
		}},
		{name: "password change", end: func(string) {
			exec(`UPDATE users SET password_hash = 'old-hash' WHERE id = 'lifetime-user'`)
			if err := auth.UpdatePasswordAndDeleteOtherSessions(ctx, "lifetime-user", "no-current-session", "old-hash", "new-hash"); err != nil {
				t.Fatalf("UpdatePasswordAndDeleteOtherSessions() error = %v", err)
			}
		}},
		{name: "password reset", end: func(sessionID string) {
			grantHash := "grant-hash-" + sessionID
			exec(`INSERT INTO auth_grants (id, user_id, type, token_hash, expires_at, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
				"grant-"+sessionID, "lifetime-user", model.AuthGrantTypePasswordReset, grantHash,
				timestamp.From(now.Add(time.Hour)), timestamp.From(now))
			replacement := &model.Session{
				ID: "after-reset-" + sessionID, TokenHash: "after-reset-hash-" + sessionID,
				ExpiresAt: timestamp.From(now.Add(time.Hour)), CreatedAt: timestamp.From(now),
				LastSeenAt: timestamp.From(now), RecentAuthVerifiedAt: timestamp.From(now),
			}
			if _, err := auth.CompletePasswordReset(ctx, grantHash, "reset-hash", replacement, timestamp.From(now)); err != nil {
				t.Fatalf("CompletePasswordReset() error = %v", err)
			}
			exec(`DELETE FROM sessions WHERE id = $1`, replacement.ID)
		}},
		{name: "expiry cleanup", end: func(sessionID string) {
			exec(`UPDATE sessions SET expires_at = $1 WHERE id = $2`, timestamp.From(now.Add(-time.Hour)), sessionID)
			if _, err := cleanup.DeleteExpiredSessions(ctx, timestamp.From(now), 10); err != nil {
				t.Fatalf("DeleteExpiredSessions() error = %v", err)
			}
		}},
		{name: "refresh-token limit", end: func(sessionID string) {
			if _, err := sessions.RotateRefreshToken(ctx, sessionID+"-c", sessionID+"-d", timestamp.From(now), 2); !errors.Is(err, repository.ErrRefreshTokenLimitReached) {
				t.Fatalf("RotateRefreshToken(at limit) error = %v, want ErrRefreshTokenLimitReached", err)
			}
		}},
		{name: "account deletion", end: func(string) {
			if _, err := users.DeleteAccountIfAllowed(ctx, "lifetime-user", timestamp.From(now)); err != nil {
				t.Fatalf("DeleteAccountIfAllowed() error = %v", err)
			}
		}},
	}

	for index, ending := range endings {
		sessionID := "lifetime-session-" + strconv.Itoa(index)
		seedSession(t, database, sessionID, "lifetime-user", sessionID+"-a")
		rotateChain(t, sessions, timestamp.From(now), sessionID+"-a", sessionID+"-b", sessionID+"-c")
		if count := mustCount(t, database, `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE session_id = $1`, sessionID); count != 2 {
			t.Fatalf("%s: superseded rows before ending = %d, want 2", ending.name, count)
		}

		ending.end(sessionID)

		if count := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = $1`, sessionID); count != 0 {
			t.Fatalf("%s left the session row", ending.name)
		}
		assertNoSupersededRows(t, database)
	}
}

func rotateChain(t *testing.T, sessions repository.SessionRepository, now timestamp.Time, hashes ...string) {
	t.Helper()

	for index := 1; index < len(hashes); index++ {
		if _, err := sessions.RotateRefreshToken(context.Background(), hashes[index-1], hashes[index], now, testMaxSuperseded); err != nil {
			t.Fatalf("RotateRefreshToken(%s->%s) error = %v", hashes[index-1], hashes[index], err)
		}
	}
}

func assertNoSupersededRows(t *testing.T, database *sqlx.DB) {
	t.Helper()

	if count := mustCount(t, database, `
		SELECT COUNT(*) FROM superseded_refresh_tokens t
		WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.id = t.session_id)
	`); count != 0 {
		t.Fatalf("orphaned superseded rows = %d, want 0", count)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM superseded_refresh_tokens`); count != 0 {
		t.Fatalf("superseded rows = %d, want 0 once every session has ended", count)
	}
}

// Hypothesis: concurrent refreshes with one token both rotate, so the browser
// keeps a token the database no longer recognises.
func TestSessionRefreshRotationRaceHasOneWinnerSQLite(t *testing.T) {
	t.Parallel()
	runSessionRefreshRotationRace(t, newRepositoryTestDB(t))
}

func TestSessionRefreshRotationRaceHasOneWinnerPostgres(t *testing.T) {
	t.Parallel()
	database := newPostgresRepositoryTestDB(t)
	primePostgresConnectionPool(t, database, 8)
	runSessionRefreshRotationRace(t, database)
}

func runSessionRefreshRotationRace(t *testing.T, database *sqlx.DB) {
	t.Helper()

	sessions := repository.NewSessionRepository(database)
	now := timestamp.From(repositoryTestNow())
	seedUser(t, database, "race-user")
	seedSession(t, database, "race-session", "race-user", "race-hash")
	rotateChain(t, sessions, now, "race-hash", "race-current")

	// Half the contenders rotate the current token; the other half replace
	// it as undelivered from the previous token. Exactly one may win.
	const contenders = 8
	var (
		wait    sync.WaitGroup
		mu      sync.Mutex
		winners []string
	)
	later := now.Add(time.Minute)
	for index := range contenders {
		wait.Go(func() {
			newHash := "race-next-" + strconv.Itoa(index)
			var err error
			if index%2 == 0 {
				_, err = sessions.RotateRefreshToken(context.Background(), "race-current", newHash, later, testMaxSuperseded)
			} else {
				_, err = sessions.ReplaceUndeliveredRefreshToken(context.Background(), repository.UndeliveredRefreshTokenReplacement{
					SessionID: "race-session", PreviousHash: "race-hash", UndeliveredHash: "race-current",
					NewHash: newHash, Now: later, GraceCutoff: later.Add(-30 * time.Second), MaxSuperseded: testMaxSuperseded,
				})
			}
			switch {
			case err == nil:
				mu.Lock()
				winners = append(winners, newHash)
				mu.Unlock()
			case !errors.Is(err, repository.ErrSessionNotFound):
				t.Errorf("contender %d error = %v", index, err)
			}
		})
	}
	wait.Wait()

	if len(winners) != 1 {
		t.Fatalf("rotation winners = %v, want exactly one", winners)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE token_hash = $1`, winners[0]); count != 1 {
		t.Fatalf("stored winner rows = %d, want 1", count)
	}
	// Both earlier tokens stay recognisable exactly once; nothing else was recorded.
	if count := mustCount(t, database, `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE session_id = 'race-session'`); count != 2 {
		t.Fatalf("superseded rows = %d, want 2", count)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE token_hash IN ('race-hash', 'race-current')`); count != 2 {
		t.Fatalf("superseded rows for the two earlier tokens = %d, want 2", count)
	}
}
