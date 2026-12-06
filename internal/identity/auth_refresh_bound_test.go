package identity_test

import (
	"context"
	"testing"
	"time"
)

// Theft bound for a stolen previous token: the thief's recovery retires the
// owner's token, and an owner refresh within GRACE of that recovery is treated
// like a sibling tab (access token only, session kept). The owner's first
// refresh after GRACE is reuse and ends the session for both.
func TestRefreshOwnerRefreshAfterThiefRecoveryEndsSessionOnceGracePasses(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := fixture.start.RefreshToken
		owner := fixture.rotate(t, stolen)

		fixture.ageSupersessionBy(t, 4*time.Minute)
		fixture.rotate(t, stolen) // the thief recovers from the previous token

		result, err := fixture.service.Refresh(context.Background(), owner)
		if err != nil {
			t.Fatalf("owner refresh inside grace: %v", err)
		}

		if result.AccessToken.Value == "" || result.RefreshToken != "" {
			t.Fatal("owner refresh inside grace must yield an access token only")
		}

		if !fixture.sessionAlive(t) {
			t.Fatal("session ended inside the grace window")
		}

		fixture.ageSupersessionBy(t, time.Minute)

		if _, err := fixture.service.Refresh(context.Background(), owner); err == nil {
			t.Fatal("owner refresh after grace must be rejected as reuse")
		}

		if fixture.sessionAlive(t) {
			t.Fatal("session survived reuse of the retired token after grace")
		}
	})
}
