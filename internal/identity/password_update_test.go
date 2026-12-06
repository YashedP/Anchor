//nolint:wsl_v5 // Identity tests group setup, action, and assertions tightly for readability.
package identity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestAuthServiceUpdatePassword(t *testing.T) {
	t.Parallel()

	newFixture := func(t *testing.T) *authServiceFixture {
		t.Helper()

		fixture := newAuthServiceFixture(t)
		now := timestamp.Now()
		fixture.sessionRepo.sessionsByID[identityTestSessionID] = &model.Session{
			ID: identityTestSessionID, UserID: identityTestUserID, TokenHash: "current-hash",
			ExpiresAt: now.Add(time.Hour), CreatedAt: now, LastSeenAt: now, RecentAuthVerifiedAt: now,
		}

		return fixture
	}

	t.Run("rejects passwordless and wrong current password", func(t *testing.T) {
		t.Parallel()

		fixture := newFixture(t)
		userRepo, svc := fixture.userRepo, fixture.service
		userRepo.users[identityTestUserID] = testUser(t, identityTestUserID, "user@example.com", "", true)

		if _, err := svc.UpdatePassword(context.Background(), identityTestUserID, identityTestSessionID, "old", "new"); !errors.Is(err, identity.ErrPasswordlessPasswordUpdate) {
			t.Fatalf("UpdatePassword() passwordless error = %v, want ErrPasswordlessPasswordUpdate", err)
		}

		userRepo.users[identityTestUserID] = testUser(t, identityTestUserID, "user@example.com", "old-password", true)
		if _, err := svc.UpdatePassword(context.Background(), identityTestUserID, identityTestSessionID, "wrong", "new"); !errors.Is(err, identity.ErrInvalidCurrentPassword) {
			t.Fatalf("UpdatePassword() wrong password error = %v, want ErrInvalidCurrentPassword", err)
		}
	})

	// Hypothesis (audit): a revoked but unexpired access token plus the
	// password can still change the password, or learns whether a guessed
	// password is right.
	t.Run("requires the caller's session before checking the password", func(t *testing.T) {
		t.Parallel()

		fixture := newFixture(t)
		fixture.userRepo.users[identityTestUserID] = testUser(t, identityTestUserID, "user@example.com", "old-password", true)
		delete(fixture.sessionRepo.sessionsByID, identityTestSessionID)

		for _, guess := range []string{"old-password", "wrong"} {
			if _, err := fixture.service.UpdatePassword(context.Background(), identityTestUserID, identityTestSessionID, guess, "new-password"); !errors.Is(err, identity.ErrSessionNotActive) {
				t.Fatalf("UpdatePassword(revoked session) error = %v, want ErrSessionNotActive", err)
			}
		}
		if fixture.authRepo.updatePasswordUserID != "" {
			t.Fatal("a revoked session reached the password change")
		}

		fixture.authRepo.updatePasswordErr = store.ErrSessionNotFound
		fixture.sessionRepo.sessionsByID[identityTestSessionID] = &model.Session{
			ID: identityTestSessionID, UserID: identityTestUserID, ExpiresAt: timestamp.Now().Add(time.Hour),
		}
		if _, err := fixture.service.UpdatePassword(context.Background(), identityTestUserID, identityTestSessionID, "old-password", "new-password"); !errors.Is(err, identity.ErrSessionNotActive) {
			t.Fatalf("UpdatePassword(session revoked concurrently) error = %v, want ErrSessionNotActive", err)
		}
	})

	t.Run("maps concurrent password state change and replaces the session", func(t *testing.T) {
		t.Parallel()

		fixture := newFixture(t)
		authRepo, svc := fixture.authRepo, fixture.service
		authRepo.updatePasswordErr = store.ErrPasswordStateChanged
		fixture.userRepo.users[identityTestUserID] = testUser(t, identityTestUserID, "user@example.com", "old-password", true)

		if _, err := svc.UpdatePassword(context.Background(), identityTestUserID, identityTestSessionID, "old-password", "new-password"); !errors.Is(err, identity.ErrInvalidCurrentPassword) {
			t.Fatalf("UpdatePassword() concurrent change error = %v, want ErrInvalidCurrentPassword", err)
		}

		authRepo.updatePasswordErr = nil
		start, err := svc.UpdatePassword(context.Background(), identityTestUserID, identityTestSessionID, "old-password", "new-password")
		if err != nil {
			t.Fatalf("UpdatePassword() error = %v", err)
		}
		if start.Session.ID == identityTestSessionID || start.RefreshToken == "" || start.AccessToken.Value == "" {
			t.Fatalf("UpdatePassword() start = %#v, want a new session with both tokens", start)
		}
		claims, err := fixture.accessTokens.Verify(start.AccessToken.Value)
		if err != nil || claims.SessionID != start.Session.ID {
			t.Fatalf("new access token claims = %#v, %v; want the replacement session", claims, err)
		}

		if authRepo.updatePasswordUserID != identityTestUserID ||
			authRepo.updatePasswordSessionID != identityTestSessionID ||
			authRepo.updatePasswordExpectedHash == "" ||
			authRepo.updatePasswordNewHash == "" ||
			authRepo.updatePasswordExpectedHash == authRepo.updatePasswordNewHash {
			t.Fatalf("UpdatePasswordAndReplaceSession() = user:%q session:%q old:%q new:%q",
				authRepo.updatePasswordUserID,
				authRepo.updatePasswordSessionID,
				authRepo.updatePasswordExpectedHash,
				authRepo.updatePasswordNewHash,
			)
		}
	})
}
