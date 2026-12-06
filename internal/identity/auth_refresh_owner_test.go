//nolint:wsl_v5 // Scenario tests group setup, action, and assertions tightly for readability.
package identity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity"
)

// Hypothesis: binding an OAuth callback to a session by its refresh cookie
// treats a retired or consumed token as proof the browser holds the session,
// attributes a token to the wrong session, or writes while looking it up.
func TestRefreshTokenOwnerNamesSessionAndLiveness(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		sessionID := fixture.start.Session.ID
		first := fixture.start.RefreshToken
		second := fixture.rotate(t, first)
		third := fixture.rotate(t, second)
		other := fixture.newSession(t)

		readOnly := fixture.readOnlyService(t)
		owner := func(token string) (identity.RefreshTokenOwner, error) {
			return readOnly.RefreshTokenOwner(context.Background(), token)
		}

		for name, test := range map[string]struct {
			token     string
			sessionID string
			live      bool
		}{
			"current":          {token: third, sessionID: sessionID, live: true},
			"previous":         {token: second, sessionID: sessionID, live: true},
			"older superseded": {token: first, sessionID: sessionID},
			"another session":  {token: other.RefreshToken, sessionID: other.Session.ID, live: true},
		} {
			got, err := owner(test.token)
			if err != nil {
				t.Fatalf("RefreshTokenOwner(%s) error = %v", name, err)
			}
			if got.SessionID != test.sessionID || got.UserID != refreshTestUserID || got.Live != test.live {
				t.Fatalf("RefreshTokenOwner(%s) = %+v, want session %s live %t", name, got, test.sessionID, test.live)
			}
		}

		for name, token := range map[string]string{
			"empty":     "",
			"malformed": "not a token",
			"unknown":   fixture.start.RefreshToken[:len(fixture.start.RefreshToken)-2] + "AA",
		} {
			if _, err := owner(token); !errors.Is(err, identity.ErrRefreshTokenInvalid) {
				t.Fatalf("RefreshTokenOwner(%s) error = %v, want ErrRefreshTokenInvalid", name, err)
			}
		}

		// A recovery consumes the previous token: it no longer proves the session.
		fixture.ageSupersession(t)
		recovered := fixture.rotate(t, second)
		if got, err := owner(second); err != nil || got.Live {
			t.Fatalf("RefreshTokenOwner(consumed) = %+v, %v, want not live", got, err)
		}
		if got, err := owner(third); err != nil || got.Live {
			t.Fatalf("RefreshTokenOwner(retired undelivered) = %+v, %v, want not live", got, err)
		}
		if got, err := owner(recovered); err != nil || !got.Live {
			t.Fatalf("RefreshTokenOwner(recovered current) = %+v, %v, want live", got, err)
		}

		if err := fixture.service.DeleteUserSession(context.Background(), refreshTestUserID, sessionID); err != nil {
			t.Fatalf("DeleteUserSession() error = %v", err)
		}
		if _, err := owner(recovered); !errors.Is(err, identity.ErrRefreshTokenInvalid) {
			t.Fatalf("RefreshTokenOwner(ended session) error = %v, want ErrRefreshTokenInvalid", err)
		}
	})
}
