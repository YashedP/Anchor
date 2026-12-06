//nolint:paralleltest,wsl_v5 // Uses real goose migrations (package-level state); scenario steps are grouped tightly.
package routes_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/identity"
)

const (
	floodWorkers  = 32
	floodDuration = 2 * time.Second
)

type floodResult struct {
	floodRequests int64
	floodErrors   int64
	writes        int
	writeFailures int
	maxWrite      time.Duration
}

// randomRefreshCookie is a well-formed refresh token that matches no session.
func randomRefreshCookie(tb testing.TB) string {
	tb.Helper()

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		tb.Fatalf("rand.Read() error = %v", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw)
}

// floodAnonymousSessionEndpoints runs anonymous workers that post random,
// well-formed refresh cookies to path while one legitimate client creates
// goals, and reports the legitimate client's worst write latency.
func floodAnonymousSessionEndpoints(tb testing.TB, f *authenticatedSecurityRouteFixture, path string) floodResult {
	tb.Helper()

	return floodAnonymousSessionEndpointsN(tb, f, path, floodWorkers)
}

func floodAnonymousSessionEndpointsN(tb testing.TB, f *authenticatedSecurityRouteFixture, path string, workers int) floodResult {
	tb.Helper()

	var (
		result  floodResult
		flood   atomic.Int64
		errs    atomic.Int64
		wait    sync.WaitGroup
		stopped atomic.Bool
	)

	for range workers {
		wait.Go(func() {
			for !stopped.Load() {
				request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, nil)
				request.Header.Set("X-Csrf-Token", routeCSRFToken)
				request.AddCookie(&http.Cookie{Name: f.authCookies.CSRFCookieName(), Value: routeCSRFToken})
				request.AddCookie(&http.Cookie{Name: f.authCookies.RefreshTokenCookieName(), Value: randomRefreshCookie(tb)})

				if response := f.serve(request); response.Code >= http.StatusInternalServerError {
					errs.Add(1)
				}

				flood.Add(1)
			}
		})
	}

	deadline := time.Now().Add(floodDuration)
	for time.Now().Before(deadline) {
		started := time.Now()
		response := f.serve(f.authenticatedJSONRequest(http.MethodPost, "/v1/goals", `{"title":"Flood goal"}`))
		elapsed := time.Since(started)

		result.writes++
		result.maxWrite = max(result.maxWrite, elapsed)

		switch response.Code {
		case http.StatusCreated:
		case http.StatusUnprocessableEntity:
			// The free plan's goal limit: keep writing by removing goals.
			f.mustExecTB(tb, `DELETE FROM goals`)
		default:
			result.writeFailures++
		}
	}

	stopped.Store(true)
	wait.Wait()

	result.floodRequests = flood.Load()
	result.floodErrors = errs.Load()

	return result
}

func (f *authenticatedSecurityRouteFixture) mustExecTB(tb testing.TB, query string, args ...any) {
	tb.Helper()

	if _, err := f.database.ExecContext(context.Background(), query, args...); err != nil {
		tb.Fatalf("exec %q: %v", query, err)
	}
}

// BenchmarkAnonymousSessionFlood reproduces the audit's measurement: 32
// anonymous workers post random, well-formed refresh cookies to refresh or
// logout while one client writes. It reports the worst legitimate write
// latency; run it with -bench and -benchtime=1x. Timing is too noisy to gate
// on, so TestSetupRoutesUnmatchedRefreshCookiesNeverWrite is the regression
// test for the cause.
func BenchmarkAnonymousSessionFlood(b *testing.B) {
	for _, mode := range []string{"", "?_pragma=journal_mode(WAL)"} {
		for _, path := range []string{"/v1/auth/refresh", "/v1/auth/logout"} {
			b.Run(path+mode, func(b *testing.B) {
				for range b.N {
					fixture := newAuthenticatedSecurityRouteFixtureWithSQLiteOptions(b, mode)
					result := floodAnonymousSessionEndpoints(b, fixture, path)
					b.ReportMetric(float64(result.maxWrite.Milliseconds()), "max-write-ms")
					b.ReportMetric(float64(result.writes), "writes")
					b.ReportMetric(float64(result.floodErrors), "flood-5xx")
				}
			})
		}
	}
}

// Hypothesis (audit): refresh and logout open a write transaction for any
// well-formed cookie, so an anonymous flood stalls legitimate writers. While
// another transaction holds SQLite's write lock, cookies that match nothing
// must still be answered at once, not after the busy timeout with a 500.
func TestSetupRoutesUnmatchedRefreshCookiesNeverWrite(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	ctx := context.Background()

	writer, err := fixture.database.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTxx() error = %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback() })

	if _, err := writer.ExecContext(ctx, `UPDATE users SET email = email WHERE id = $1`, fixture.userID); err != nil {
		t.Fatalf("take the write lock: %v", err)
	}

	for _, path := range []string{"/v1/auth/refresh", "/v1/auth/logout"} {
		for range 5 {
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
			request.Header.Set("X-Csrf-Token", routeCSRFToken)
			request.AddCookie(&http.Cookie{Name: fixture.authCookies.CSRFCookieName(), Value: routeCSRFToken})
			request.AddCookie(&http.Cookie{Name: fixture.authCookies.RefreshTokenCookieName(), Value: randomRefreshCookie(t)})

			started := time.Now()
			response := fixture.serve(request)
			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Fatalf("POST %s waited %s behind a held write lock", path, elapsed)
			}
			if response.Code >= http.StatusInternalServerError {
				t.Fatalf("POST %s = %d %s behind a held write lock", path, response.Code, response.Body.String())
			}
		}
	}
}

// Hypothesis (audit): after another party's recovery the browser's cookie is
// a retired token, so logout returns 204 but ends nothing and the other
// party's refresh chain lives on.
func TestSetupRoutesLogoutWithRetiredRefreshCookieEndsSession(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	stolen := fixture.sessionStart.RefreshToken
	owner := fixture.rotateOverHTTP(t, stolen)
	fixture.ageSupersession(t)
	thief := fixture.rotateOverHTTP(t, stolen) // retires the owner's token

	response := fixture.serve(fixture.logoutRequest("expired-or-invalid-access-token", owner))
	if response.Code != http.StatusNoContent {
		t.Fatalf("logout = %d %s, want 204", response.Code, response.Body.String())
	}
	assertRouteAuthCookiesCleared(t, fixture, response)

	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); err == nil {
		t.Fatal("logout with a retired refresh token left the session alive")
	}
	assertRouteProblem(t, fixture.serve(fixture.refreshRequest(thief)), http.StatusUnauthorized, "invalid_refresh_token")
}

// Hypothesis: the unmatched-logout limiter is missing, counts genuine logouts,
// or blocks a logout that would end a session.
func TestSetupRoutesUnmatchedLogoutLimitNeverBlocksGenuineLogout(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	// Ordinary logouts, with both cookies, are never counted.
	for range 25 {
		start, err := fixture.authService.CreateSession(context.Background(), fixture.userID, identity.SessionRequestInfo{})
		if err != nil {
			t.Fatalf("CreateSession() error = %v", err)
		}
		if response := fixture.serve(fixture.logoutRequest(start.AccessToken.Value, start.RefreshToken)); response.Code != http.StatusNoContent {
			t.Fatalf("genuine logout = %d %s, want 204", response.Code, response.Body.String())
		}
	}

	// Requests without a refresh cookie are never counted either.
	for range 25 {
		if response := fixture.serve(fixture.logoutRequest("", "")); response.Code != http.StatusNoContent {
			t.Fatalf("cookie-less logout = %d, want 204", response.Code)
		}
	}

	for attempt := range 20 {
		if response := fixture.serve(fixture.logoutRequest("", randomRefreshCookie(t))); response.Code != http.StatusNoContent {
			t.Fatalf("unmatched logout %d = %d, want 204 under the limit", attempt+1, response.Code)
		}
	}

	limited := fixture.serve(fixture.logoutRequest("", randomRefreshCookie(t)))
	assertRouteProblem(t, limited, http.StatusTooManyRequests, "rate_limited")
	assertRouteAuthCookiesCleared(t, fixture, limited)
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("limited logout has no Retry-After")
	}

	// A genuine refresh cookie from the same IP still ends its session.
	genuine := fixture.serve(fixture.logoutRequest("", fixture.sessionStart.RefreshToken))
	if genuine.Code != http.StatusNoContent {
		t.Fatalf("genuine logout over the limit = %d %s, want 204", genuine.Code, genuine.Body.String())
	}
	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); err == nil {
		t.Fatal("genuine logout over the limit left the session alive")
	}
}

// Hypothesis: a genuine but expired access token still ends or changes its
// session through logout. It waits out the token's verification leeway.
func TestSetupRoutesExpiredAccessTokenCannotLogOut(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	expiring, err := fixture.accessTokens.Issue(fixture.userID, fixture.sessionStart.Session.ID, time.Now(), time.Now().Add(2*time.Second))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if _, err := fixture.accessTokens.Verify(expiring.Value); err != nil {
		t.Fatalf("fresh token invalid: %v", err)
	}

	time.Sleep(time.Until(expiring.ExpiresAt.Add(authtoken.Leeway + time.Second)))
	if _, err := fixture.accessTokens.Verify(expiring.Value); err == nil {
		t.Fatal("token still verifies after its expiry and leeway")
	}

	if response := fixture.serve(fixture.logoutRequest(expiring.Value, "")); response.Code != http.StatusNoContent {
		t.Fatalf("logout with an expired token = %d, want 204", response.Code)
	}
	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); err != nil {
		t.Fatalf("session after logout with an expired access token = %v, want intact", err)
	}
	fixture.rotateOverHTTP(t, fixture.sessionStart.RefreshToken)
}
