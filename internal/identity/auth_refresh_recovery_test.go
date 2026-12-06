//nolint:wsl_v5 // Scenario tests group setup, action, and assertions tightly for readability.
package identity_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// recoveryWindow mirrors the service's lost-response window for the fixture's
// five-minute access tokens: the lifetime plus two grace windows.
const recoveryWindow = 5*time.Minute + 2*identity.RefreshGraceWindow

// ageSupersessionBy moves every supersession of the session back by elapsed,
// as if that long had passed since each token was superseded.
func (f *refreshFixture) ageSupersessionBy(t *testing.T, elapsed time.Duration) {
	t.Helper()

	if _, err := f.database.ExecContext(context.Background(),
		`UPDATE superseded_refresh_tokens SET superseded_at = $1 WHERE session_id = $2`,
		timestamp.Now().Add(-elapsed), f.start.Session.ID,
	); err != nil {
		t.Fatalf("age supersession: %v", err)
	}
}

// Hypothesis (audit, retake after recovery): after the owner recovers from a
// single theft, the thief's stolen token stays "previous", so presenting it
// again after the grace window rotates once more and takes the session back.
func TestRefreshThiefCannotRetakeAfterOwnerRecovery(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := fixture.start.RefreshToken

		fixture.rotate(t, stolen) // the thief's single use
		fixture.ageSupersession(t)
		owner := fixture.rotate(t, stolen) // the owner recovers; the thief's replacement is retired

		fixture.ageSupersession(t)
		fixture.assertRejected(t, stolen, "thief replaying the consumed token after the grace window")
		if fixture.sessionAlive(t) {
			t.Fatal("replaying a consumed token after the grace window did not end the session")
		}
		fixture.assertRejected(t, owner, "owner after the session ended")
	})
}

// Hypothesis (audit, logout that ends nothing): after another party recovers,
// the owner's cookie is a retired token that is neither current nor previous,
// so logging out with it deletes nothing and the other party's chain lives on.
func TestRefreshLogoutWithRetiredTokenEndsSession(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := fixture.start.RefreshToken
		owner := fixture.rotate(t, stolen) // the owner rotates, then goes idle
		fixture.ageSupersession(t)
		thief := fixture.rotate(t, stolen) // the thief recovers from the previous token; the owner's token is retired

		if _, err := fixture.service.Logout(context.Background(), "", "", owner); err != nil {
			t.Fatalf("Logout(retired token) error = %v", err)
		}
		if fixture.sessionAlive(t) {
			t.Fatal("logout with a retired refresh token left the session alive")
		}
		fixture.assertRejected(t, thief, "thief after the owner's logout")
		fixture.assertNoOrphans(t)
	})
}

// Hypothesis (audit): a stolen previous token stays redeemable for as long as
// the owner is idle, yielding the thief a refresh chain hours later.
func TestRefreshPreviousTokenAfterRecoveryWindowEndsSession(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := fixture.start.RefreshToken
		owner := fixture.rotate(t, stolen) // the owner's last refresh before going idle

		fixture.ageSupersessionBy(t, recoveryWindow+2*time.Second)
		fixture.assertRejected(t, stolen, "previous token after the recovery window")
		if fixture.sessionAlive(t) {
			t.Fatal("a previous token presented after the recovery window did not end the session")
		}
		fixture.assertRejected(t, owner, "owner after the session ended")
	})
}

// ageTokens sets each token's grace timestamp to that long ago.
func (f *refreshFixture) ageTokens(t *testing.T, ages map[string]time.Duration) {
	t.Helper()

	for token, elapsed := range ages {
		if _, err := f.database.ExecContext(context.Background(),
			`UPDATE superseded_refresh_tokens SET superseded_at = $1 WHERE token_hash = $2`,
			timestamp.Now().Add(-elapsed), refreshTokenHash(token),
		); err != nil {
			t.Fatalf("age token: %v", err)
		}
	}
}

func (f *refreshFixture) newSession(t *testing.T) *identity.SessionStart {
	t.Helper()

	start, err := f.service.CreateSession(context.Background(), refreshTestUserID, identity.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	return start
}

func (f *refreshFixture) rowExists(t *testing.T, sessionID string) bool {
	t.Helper()

	return f.count(t, `SELECT COUNT(*) FROM sessions WHERE id = $1`, sessionID) == 1
}

// Hypothesis: a lost response retried inside the grace window, or after it
// but inside the recovery window, leaves the browser without a working
// refresh token.
func TestRefreshLostResponseRecoversUntilRecoveryWindowEnds(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		for name, elapsed := range map[string]time.Duration{
			"just after grace":           identity.RefreshGraceWindow + 3*time.Second,
			"end of the recovery window": recoveryWindow - 3*time.Second,
		} {
			fixture := newRefreshFixture(t, backend, 24*time.Hour)
			held := fixture.start.RefreshToken
			fixture.rotate(t, held) // the response never arrives

			if inside := fixture.refresh(t, held); inside.RefreshToken != "" {
				t.Fatalf("%s: retry inside the grace window set a refresh cookie", name)
			}

			fixture.ageSupersessionBy(t, elapsed)
			recovered := fixture.rotate(t, held)
			if !fixture.sessionAlive(t) || fixture.currentHash(t) != refreshTokenHash(recovered) {
				t.Fatalf("%s: recovery did not leave the browser's token current", name)
			}

			fixture.ageSupersession(t)
			fixture.rotate(t, recovered)
		}
	})
}

// Hypothesis: two sibling tabs retrying one lost response at the same moment
// after the grace window both rotate, or one is treated as reuse and signs
// the browser out.
func TestRefreshSiblingTabsRecoverOnce(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		for range 8 {
			recoverWithSiblingTabs(t, fixture)
		}
	})
}

func recoverWithSiblingTabs(t *testing.T, fixture *refreshFixture) {
	t.Helper()

	start := fixture.newSession(t)
	if _, err := fixture.service.Refresh(context.Background(), start.RefreshToken); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	fixture.ageTokens(t, map[string]time.Duration{start.RefreshToken: time.Minute})

	results := make([]*identity.RefreshResult, 2)
	errs := make([]error, 2)
	var wait sync.WaitGroup
	for index := range 2 {
		wait.Go(func() {
			results[index], errs[index] = fixture.service.Refresh(context.Background(), start.RefreshToken)
		})
	}
	wait.Wait()

	var winners []string
	for index := range 2 {
		if errs[index] != nil {
			t.Fatalf("tab %d error = %v", index, errs[index])
		}
		if _, err := fixture.tokens.Verify(results[index].AccessToken.Value); err != nil {
			t.Fatalf("tab %d access token invalid: %v", index, err)
		}
		if results[index].RefreshToken != "" {
			winners = append(winners, results[index].RefreshToken)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("sibling tabs recovered %d times, want exactly once", len(winners))
	}

	var current string
	if err := fixture.database.GetContext(context.Background(), &current, `SELECT token_hash FROM sessions WHERE id = $1`, start.Session.ID); err != nil {
		t.Fatalf("session after sibling recovery: %v", err)
	}
	if current != refreshTokenHash(winners[0]) {
		t.Fatal("the surviving session's current token is not the recovering tab's")
	}
}

// Hypothesis: the same token can recover twice when presented again outside
// the grace window.
func TestRefreshSecondRecoveryFromSameTokenIsReuse(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		held := fixture.start.RefreshToken
		fixture.rotate(t, held)
		fixture.ageSupersession(t)
		fixture.rotate(t, held) // first recovery consumes `held`

		// Inside the new grace window a retry is concurrency.
		if result := fixture.refresh(t, held); result.RefreshToken != "" {
			t.Fatal("consumed token rotated inside its grace window")
		}

		fixture.ageSupersession(t)
		fixture.assertRejected(t, held, "second recovery from the same token")
		if fixture.sessionAlive(t) {
			t.Fatal("a second recovery attempt did not end the session")
		}
		fixture.assertNoOrphans(t)
	})
}

// Hypothesis: the grace, unknown-token, expired-session, and unmatched-logout
// paths open a write, so anonymous floods contend for the write lock. Run
// against a handle that rejects every write, they must still succeed.
func TestRefreshReadOnlyPathsNeverWrite(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		held := fixture.start.RefreshToken
		current := fixture.rotate(t, held)
		readOnly := fixture.readOnlyService(t)
		ctx := context.Background()

		grace, err := readOnly.Refresh(ctx, held)
		if err != nil || grace.RefreshToken != "" {
			t.Fatalf("grace refresh on a read-only database = %#v, %v; want an access token only", grace, err)
		}

		for name, token := range map[string]string{
			"unknown":    refreshTokenHash("unknown")[:43],
			"malformed":  "not-a-refresh-token",
			"session ID": fixture.start.Session.ID,
		} {
			if _, err := readOnly.Refresh(ctx, token); !errors.Is(err, identity.ErrRefreshTokenInvalid) {
				t.Fatalf("Refresh(%s) on a read-only database error = %v, want ErrRefreshTokenInvalid", name, err)
			}
			result, err := readOnly.Logout(ctx, "", "", token)
			if err != nil || !result.RefreshTokenUnmatched {
				t.Fatalf("Logout(%s) on a read-only database = %#v, %v; want unmatched without a write", name, result, err)
			}
		}

		// Control: the handle really rejects writes, so rotation fails on it.
		if _, err := readOnly.Refresh(ctx, current); err == nil || errors.Is(err, identity.ErrRefreshTokenInvalid) {
			t.Fatalf("rotation on a read-only database error = %v, want a database error", err)
		}

		// An ended session is invalid without a write.
		if _, err := fixture.database.ExecContext(ctx, `UPDATE sessions SET expires_at = $1 WHERE id = $2`,
			timestamp.Now().Add(-time.Minute), fixture.start.Session.ID); err != nil {
			t.Fatalf("expire session: %v", err)
		}
		for _, token := range []string{held, current} {
			if _, err := readOnly.Refresh(ctx, token); !errors.Is(err, identity.ErrRefreshTokenInvalid) {
				t.Fatalf("Refresh(expired session) on a read-only database error = %v, want ErrRefreshTokenInvalid", err)
			}
		}
	})
}

type raceOutcome struct {
	issued   []string
	failures int
}

// Hypothesis: some race between two of rotation, grace, recovery, reuse, and
// logout leaves an inconsistent row, issues two refresh tokens, or fails with
// an error other than an invalid token.
func TestRefreshPairwiseRacesStayConsistent(t *testing.T) {
	t.Parallel()

	operations := []string{"rotation", "grace", "recovery", "reuse", "logout"}

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		fixture := newRefreshFixture(t, backend, 24*time.Hour)
		for first := range operations {
			for second := first; second < len(operations); second++ {
				pair := []string{operations[first], operations[second]}
				for range 6 {
					runRefreshRace(t, fixture, pair)
				}
			}
		}
	})
}

func runRefreshRace(t *testing.T, f *refreshFixture, pair []string) {
	t.Helper()

	ctx := context.Background()
	has := func(name string) bool { return pair[0] == name || pair[1] == name }

	// Chain old -> previous -> current. The previous token is recoverable
	// (superseded a minute ago) when recovery races; otherwise it is the
	// grace token (just superseded, as after an ordinary rotation). When both
	// grace and recovery race, the oldest token is given a fresh grace
	// timestamp instead.
	start := f.newSession(t)
	old := start.RefreshToken
	previous := f.rotate(t, old)
	current := f.rotate(t, previous)
	ages := map[string]time.Duration{old: time.Minute, previous: time.Minute}
	graceToken := previous
	if has("grace") {
		if has("recovery") {
			graceToken = old
			ages[old] = 0
		} else {
			ages[previous] = 0
		}
	}
	f.ageTokens(t, ages)

	tokenFor := map[string]string{"rotation": current, "grace": graceToken, "recovery": previous, "reuse": old, "logout": old}

	var (
		wait    sync.WaitGroup
		mu      sync.Mutex
		outcome raceOutcome
	)
	for _, operation := range []string{pair[0], pair[1], pair[0], pair[1]} {
		wait.Go(func() {
			if operation == "logout" {
				if _, err := f.service.Logout(ctx, "", "", tokenFor[operation]); err != nil {
					t.Errorf("%v: Logout() error = %v", pair, err)
				}

				return
			}
			result, err := f.service.Refresh(ctx, tokenFor[operation])
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, identity.ErrRefreshTokenInvalid):
				outcome.failures++
			case err != nil:
				t.Errorf("%v: Refresh(%s) error = %v", pair, operation, err)
			case result.RefreshToken != "":
				outcome.issued = append(outcome.issued, result.RefreshToken)
			}
		})
	}
	wait.Wait()

	if len(outcome.issued) > 1 {
		t.Fatalf("%v: issued %d refresh tokens, want at most one", pair, len(outcome.issued))
	}

	alive := f.rowExists(t, start.Session.ID)
	switch {
	case has("logout") || has("reuse"):
		if alive {
			t.Fatalf("%v: session survived logout or reuse", pair)
		}
	case !has("rotation") || pair[0] == pair[1]:
		// Grace and recovery alone, and every same-operation race, keep the
		// session: one rotation or recovery wins, the rest are concurrency.
		if !alive {
			t.Fatalf("%v: session ended", pair)
		}
	}

	f.assertNoOrphans(t)
	if alive {
		assertRaceRowConsistent(t, f, pair, start.Session.ID, outcome.issued, []string{old, previous, current})
	}
}

// assertRaceRowConsistent checks a surviving session after a race: its
// current token is the one issued (or, with none issued, the original
// current token), no token is both current and superseded, its previous token
// is one of its superseded tokens, and every token it issued is recognisable.
func assertRaceRowConsistent(t *testing.T, f *refreshFixture, pair []string, sessionID string, issued, chain []string) {
	t.Helper()

	want := refreshTokenHash(chain[len(chain)-1])
	if len(issued) == 1 {
		want = refreshTokenHash(issued[0])
	}
	var row struct {
		TokenHash string  `db:"token_hash"`
		Previous  *string `db:"previous_token_hash"`
	}
	if err := f.database.GetContext(context.Background(), &row, `SELECT token_hash, previous_token_hash FROM sessions WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("%v: load session: %v", pair, err)
	}
	if row.TokenHash != want {
		t.Fatalf("%v: current token is not the one issued (or, with none issued, the original)", pair)
	}
	superseded := func(hash string) int {
		return f.count(t, `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE token_hash = $1 AND session_id = $2`, hash, sessionID)
	}
	if superseded(row.TokenHash) != 0 {
		t.Fatalf("%v: current token is also recorded as superseded", pair)
	}
	if row.Previous != nil && superseded(*row.Previous) != 1 {
		t.Fatalf("%v: previous token is not a superseded token of the session", pair)
	}
	for _, token := range chain {
		if hash := refreshTokenHash(token); hash != row.TokenHash && superseded(hash) != 1 {
			t.Fatalf("%v: an issued token is no longer recognisable", pair)
		}
	}
}

// Hypothesis: a holder of one stolen token keeps access longer than the
// documented bound. Each access token lives at most one access-token lifetime
// (and never past the session); these cases prove when the thief can last
// obtain one. The documented bound is that moment plus the lifetime.
func TestRefreshStolenTokenAccessBounds(t *testing.T) {
	t.Parallel()

	forEachRefreshBackend(t, func(t *testing.T, backend refreshBackend) {
		t.Helper()

		assertBoundedAccess := func(t *testing.T, f *refreshFixture, result *identity.RefreshResult) {
			t.Helper()

			claims, err := f.tokens.Verify(result.AccessToken.Value)
			if err != nil {
				t.Fatalf("access token invalid: %v", err)
			}
			if claims.ExpiresAt.Sub(claims.IssuedAt) > f.tokens.Lifetime() {
				t.Fatalf("access token lives %s, longer than the lifetime", claims.ExpiresAt.Sub(claims.IssuedAt))
			}
		}

		// Single use, owner recovers: the thief can mint access tokens from its
		// retired replacement or the consumed token only until GRACE after the
		// recovery; then it ends the session. Bound: recovery + GRACE + lifetime.
		single := newRefreshFixture(t, backend, 24*time.Hour)
		stolen := single.start.RefreshToken
		theft := single.refresh(t, stolen)
		assertBoundedAccess(t, single, theft)
		single.ageSupersession(t)
		owner := single.rotate(t, stolen)
		for _, token := range []string{theft.RefreshToken, stolen} {
			single.ageSupersessionBy(t, identity.RefreshGraceWindow-3*time.Second)
			result := single.refresh(t, token)
			if result.RefreshToken != "" {
				t.Fatal("evicted thief obtained a refresh token")
			}
			assertBoundedAccess(t, single, result)
		}
		single.ageSupersessionBy(t, identity.RefreshGraceWindow+3*time.Second)
		single.assertRejected(t, theft.RefreshToken, "thief after GRACE past the recovery")
		if single.sessionAlive(t) {
			t.Fatal("thief's late presentation did not end the session")
		}
		single.assertRejected(t, owner, "owner after the thief ended the session")

		// Stolen previous token: usable for an access token only within GRACE,
		// for a chain only within RECOVERY, and after RECOVERY never.
		previous := newRefreshFixture(t, backend, 24*time.Hour)
		stolenPrevious := previous.start.RefreshToken
		previous.rotate(t, stolenPrevious)
		if result := previous.refresh(t, stolenPrevious); result.RefreshToken != "" {
			t.Fatal("previous token inside GRACE rotated")
		}
		previous.ageSupersessionBy(t, recoveryWindow+3*time.Second)
		previous.assertRejected(t, stolenPrevious, "previous token after RECOVERY")
		if previous.sessionAlive(t) {
			t.Fatal("previous token after RECOVERY did not end the session")
		}

		// Stolen current token used while the owner is away: the chain lasts
		// until the owner's next refresh, which ends the session for both.
		away := newRefreshFixture(t, backend, 24*time.Hour)
		ownerToken := away.start.RefreshToken
		thief := ownerToken
		for range 3 {
			thief = away.rotate(t, thief)
			away.ageSupersession(t)
		}
		away.assertRejected(t, ownerToken, "owner returning")
		away.assertRejected(t, thief, "thief after the owner's return")
	})
}
