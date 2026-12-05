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

	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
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

	// Hypothesis: rotation leaves the old token usable or loses the anchor state.
	rotated, err := sessions.RotateRefreshToken(ctx, "hash-a", "hash-b", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RotateRefreshToken() error = %v", err)
	}
	if rotated.ID != "rotation-session" || rotated.TokenHash != "hash-b" ||
		rotated.PreviousTokenHash == nil || *rotated.PreviousTokenHash != "hash-a" ||
		rotated.RotatedAt == nil || !rotated.RotatedAt.Equal(now.Add(time.Minute).Time) ||
		!rotated.LastSeenAt.Equal(now.Add(time.Minute).Time) {
		t.Fatalf("rotated session = %#v", rotated)
	}
	if _, err := sessions.RotateRefreshToken(ctx, "hash-a", "hash-c", now.Add(2*time.Minute)); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("second rotation of replaced token error = %v, want ErrSessionNotFound", err)
	}

	previous, err := sessions.ActiveByPreviousTokenHash(ctx, "hash-a", now)
	if err != nil || previous.ID != "rotation-session" {
		t.Fatalf("ActiveByPreviousTokenHash() = %#v, %v", previous, err)
	}

	// Hypothesis: a stale reuse report deletes a session that rotated again.
	if _, err := sessions.RotateRefreshToken(ctx, "hash-b", "hash-c", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("RotateRefreshToken(b->c) error = %v", err)
	}
	if err := sessions.DeleteByIDAndPreviousTokenHash(ctx, "rotation-session", "hash-a"); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("DeleteByIDAndPreviousTokenHash(stale) error = %v, want ErrSessionNotFound", err)
	}
	if err := sessions.DeleteByIDAndPreviousTokenHash(ctx, "rotation-session", "hash-b"); err != nil {
		t.Fatalf("DeleteByIDAndPreviousTokenHash() error = %v", err)
	}
	if count := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE id = 'rotation-session'`); count != 0 {
		t.Fatalf("session rows after reuse deletion = %d, want 0", count)
	}

	// Hypothesis: an expired session can still rotate or satisfy the grace path.
	seedSession(t, database, "expired-session", "rotation-user", "hash-expired")
	afterExpiry := now.Add(25 * time.Hour)
	if _, err := sessions.RotateRefreshToken(ctx, "hash-expired", "hash-new", afterExpiry); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("RotateRefreshToken(expired) error = %v, want ErrSessionNotFound", err)
	}
	if _, err := sessions.RotateRefreshToken(ctx, "hash-expired", "hash-expired-next", now); err != nil {
		t.Fatalf("RotateRefreshToken(active) error = %v", err)
	}
	if _, err := sessions.ActiveByPreviousTokenHash(ctx, "hash-expired", afterExpiry); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ActiveByPreviousTokenHash(expired) error = %v, want ErrSessionNotFound", err)
	}

	// Hypothesis: a session lookup by ID leaks another user's session.
	if _, err := sessions.ActiveByIDAndUser(ctx, "expired-session", "other-user", now); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ActiveByIDAndUser(other user) error = %v, want ErrSessionNotFound", err)
	}
	if _, err := sessions.ActiveByIDAndUser(ctx, "expired-session", "rotation-user", afterExpiry); !errors.Is(err, repository.ErrSessionNotFound) {
		t.Fatalf("ActiveByIDAndUser(expired) error = %v, want ErrSessionNotFound", err)
	}
	if session, err := sessions.ActiveByIDAndUser(ctx, "expired-session", "rotation-user", now); err != nil || session.UserID != "rotation-user" {
		t.Fatalf("ActiveByIDAndUser() = %#v, %v", session, err)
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

	const contenders = 8
	var (
		wait    sync.WaitGroup
		mu      sync.Mutex
		winners []string
	)
	for index := range contenders {
		wait.Go(func() {
			newHash := "race-next-" + strconv.Itoa(index)
			_, err := sessions.RotateRefreshToken(context.Background(), "race-hash", newHash, now)
			switch {
			case err == nil:
				mu.Lock()
				winners = append(winners, newHash)
				mu.Unlock()
			case !errors.Is(err, repository.ErrSessionNotFound):
				t.Errorf("RotateRefreshToken() error = %v", err)
			}
		})
	}
	wait.Wait()

	if len(winners) != 1 {
		t.Fatalf("rotation winners = %v, want exactly one", winners)
	}
	stored := mustCount(t, database, `SELECT COUNT(*) FROM sessions WHERE token_hash = $1 AND previous_token_hash = 'race-hash'`, winners[0])
	if stored != 1 {
		t.Fatalf("stored winner rows = %d, want 1", stored)
	}
}
