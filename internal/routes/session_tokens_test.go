//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
package routes_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const routeCSRFToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func (f *authenticatedSecurityRouteFixture) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)

	return response
}

func (f *authenticatedSecurityRouteFixture) refreshRequest(refreshToken string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/refresh", nil)
	request.Header.Set("X-Csrf-Token", routeCSRFToken)
	request.AddCookie(&http.Cookie{Name: f.authCookies.CSRFCookieName(), Value: routeCSRFToken})

	if refreshToken != "" {
		request.AddCookie(&http.Cookie{Name: f.authCookies.RefreshTokenCookieName(), Value: refreshToken})
	}

	return request
}

func (f *authenticatedSecurityRouteFixture) mustExec(t *testing.T, query string, args ...any) {
	t.Helper()

	if _, err := f.database.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func responseCookie(response *httptest.ResponseRecorder, name string) (*http.Cookie, bool) {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			return cookie, true
		}
	}

	return nil, false
}

func assertRouteAuthCookiesCleared(t *testing.T, f *authenticatedSecurityRouteFixture, response *httptest.ResponseRecorder) {
	t.Helper()

	for _, name := range []string{f.authCookies.AccessTokenCookieName(), f.authCookies.RefreshTokenCookieName()} {
		cookie, ok := responseCookie(response, name)
		if !ok || cookie.Value != "" || cookie.MaxAge != -1 {
			t.Fatalf("%s cookie = %#v, want cleared", name, cookie)
		}
	}
}

func assertRouteProblem(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if response.Code != status || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("response = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

// Hypothesis: ordinary routes still read the session row on every request, so
// the JWT design does not deliver offline verification. With the sessions
// table gone, any session read would fail the request.
func TestSetupRoutesAccessTokenPathNeverReadsSessions(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	fixture.mustExec(t, `DROP TABLE sessions`)

	for _, path := range []string{"/v1/goals", "/v1/account/sign-in-methods", "/v1/me"} {
		response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodGet, path, ""))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200 without a sessions table; body = %s", path, response.Code, response.Body.String())
		}
	}

	// Control: the routes that must read the row do fail without the table.
	for _, request := range []*http.Request{
		fixture.authenticatedJSONRequest(http.MethodGet, "/v1/session", ""),
		fixture.authenticatedJSONRequest(http.MethodDelete, "/v1/account", `{"delete_confirmation":"DELETE"}`),
	} {
		if response := fixture.serve(request); response.Code != http.StatusInternalServerError {
			t.Fatalf("%s %s status = %d, want 500 proving it reads the sessions table", request.Method, request.URL.Path, response.Code)
		}
	}
}

// Hypothesis: a deleted session still passes a sensitive route or is reported
// as signed in, because its access token remains valid for minutes.
func TestSetupRoutesDeletedSessionIsRevokedWhereTheRowIsRead(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	fixture.mustExec(t, `DELETE FROM sessions WHERE id = $1`, fixture.sessionStart.Session.ID)

	sessionResponse := fixture.serve(fixture.authenticatedJSONRequest(http.MethodGet, "/v1/session", ""))
	if sessionResponse.Code != http.StatusOK ||
		!strings.Contains(sessionResponse.Body.String(), `"authenticated":false`) ||
		!strings.Contains(sessionResponse.Body.String(), `"refresh_required":false`) {
		t.Fatalf("GET /v1/session = %d %s, want unauthenticated", sessionResponse.Code, sessionResponse.Body.String())
	}

	assertRouteAuthCookiesCleared(t, fixture, sessionResponse)

	recentAuthResponse := fixture.serve(fixture.authenticatedJSONRequest(http.MethodDelete, "/v1/account", `{"delete_confirmation":"DELETE"}`))
	assertRouteProblem(t, recentAuthResponse, http.StatusUnauthorized, "unauthorized")
	assertRouteAuthCookiesCleared(t, fixture, recentAuthResponse)

	if _, err := fixture.userRepo.ByID(context.Background(), fixture.userID); err != nil {
		t.Fatalf("user lookup after blocked deletion error = %v, want the account intact", err)
	}

	// Documented lag: an ordinary route accepts the token until it expires.
	if response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodGet, "/v1/goals", "")); response.Code != http.StatusOK {
		t.Fatalf("GET /v1/goals status = %d, want 200 until the access token expires", response.Code)
	}

	// A route that writes a session-bound row fails cleanly, not with a 500.
	challengeResponse := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/recent/email-challenges", ""))
	assertRouteProblem(t, challengeResponse, http.StatusUnauthorized, "unauthorized")

	setRouteUserPassword(t, fixture, "correct horse battery")

	confirmResponse := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/recent/password", `{"password":"correct horse battery"}`))
	assertRouteProblem(t, confirmResponse, http.StatusUnauthorized, "unauthorized")
	assertRouteAuthCookiesCleared(t, fixture, confirmResponse)
}

// Hypothesis: a still-valid access token for a deleted user produces a 500.
func TestSetupRoutesDeletedUserTokenFailsCleanly(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	fixture.mustExec(t, `DELETE FROM users WHERE id = $1`, fixture.userID)

	tests := []struct {
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{method: http.MethodGet, path: "/v1/account/sign-in-methods", wantStatus: http.StatusUnauthorized},
		{method: http.MethodGet, path: "/v1/me", wantStatus: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/v1/goals", body: `{"title":"Ghost goal"}`, wantStatus: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/v1/auth/onboarding", body: `{"name":"Ghost"}`, wantStatus: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/v1/auth/logout", wantStatus: http.StatusNoContent},
		{method: http.MethodGet, path: "/v1/account/sessions", wantStatus: http.StatusOK},
	}

	for _, test := range tests {
		response := fixture.serve(fixture.authenticatedJSONRequest(test.method, test.path, test.body))
		if response.Code != test.wantStatus {
			t.Fatalf("%s %s status = %d, want %d; body = %s", test.method, test.path, response.Code, test.wantStatus, response.Body.String())
		}
	}

	sessionResponse := fixture.serve(fixture.authenticatedJSONRequest(http.MethodGet, "/v1/session", ""))
	if !strings.Contains(sessionResponse.Body.String(), `"authenticated":false`) {
		t.Fatalf("GET /v1/session body = %s, want unauthenticated", sessionResponse.Body.String())
	}
}

// ageSupersession moves the session's superseded refresh tokens past the grace window.
func (f *authenticatedSecurityRouteFixture) ageSupersession(t *testing.T) {
	t.Helper()

	f.mustExec(t, `UPDATE superseded_refresh_tokens SET superseded_at = $1 WHERE session_id = $2`,
		timestamp.Now().Add(-identity.RefreshGraceWindow-2*time.Second), f.sessionStart.Session.ID)
}

func (f *authenticatedSecurityRouteFixture) rotateOverHTTP(t *testing.T, refreshToken string) string {
	t.Helper()

	response := f.serve(f.refreshRequest(refreshToken))

	cookie, ok := responseCookie(response, f.authCookies.RefreshTokenCookieName())
	if response.Code != http.StatusNoContent || !ok || cookie.Value == "" {
		t.Fatalf("refresh = %d %s, want 204 with a rotated refresh cookie", response.Code, response.Body.String())
	}

	return cookie.Value
}

// Hypothesis: refresh does not rotate, a concurrent refresh locks the browser
// out, or a token two rotations old keeps the session alive (finding 2).
func TestSetupRoutesRefreshRotationGraceAndReuse(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	original := fixture.sessionStart.RefreshToken

	first := fixture.serve(fixture.refreshRequest(original))
	if first.Code != http.StatusNoContent {
		t.Fatalf("refresh status = %d, want 204; body = %s", first.Code, first.Body.String())
	}

	rotated, ok := responseCookie(first, fixture.authCookies.RefreshTokenCookieName())
	if !ok || rotated.Value == "" || rotated.Value == original || !rotated.HttpOnly {
		t.Fatalf("refresh cookie = %#v, want a new HttpOnly refresh token", rotated)
	}

	access, ok := responseCookie(first, fixture.authCookies.AccessTokenCookieName())
	if !ok || !access.HttpOnly {
		t.Fatalf("access cookie = %#v, want HttpOnly access token", access)
	}

	claims, err := fixture.accessTokens.Verify(access.Value)
	if err != nil || claims.SessionID != fixture.sessionStart.Session.ID || claims.Subject != fixture.userID {
		t.Fatalf("refreshed access token claims = %#v, %v", claims, err)
	}

	concurrent := fixture.serve(fixture.refreshRequest(original))
	if concurrent.Code != http.StatusNoContent {
		t.Fatalf("grace-window refresh status = %d, want 204", concurrent.Code)
	}

	if cookies := concurrent.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != fixture.authCookies.AccessTokenCookieName() {
		t.Fatalf("grace-window refresh cookies = %#v, want only the access token; the refresh cookie must be untouched", cookies)
	}

	latest := fixture.rotateOverHTTP(t, rotated.Value)
	fixture.ageSupersession(t)

	replay := fixture.serve(fixture.refreshRequest(original))
	assertRouteProblem(t, replay, http.StatusUnauthorized, "invalid_refresh_token")
	assertRouteAuthCookiesCleared(t, fixture, replay)

	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); !errors.Is(err, identity.ErrSessionNotActive) {
		t.Fatalf("session after reuse = %v, want ended", err)
	}

	assertRouteProblem(t, fixture.serve(fixture.refreshRequest(latest)), http.StatusUnauthorized, "invalid_refresh_token")
}

// Hypothesis: a lost rotating response signs the browser out (finding 1).
func TestSetupRoutesRefreshRecoversLostResponse(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	held := fixture.sessionStart.RefreshToken

	fixture.rotateOverHTTP(t, held) // the response never reaches the browser
	fixture.ageSupersession(t)

	recovered := fixture.rotateOverHTTP(t, held)
	fixture.ageSupersession(t)
	fixture.rotateOverHTTP(t, recovered)
}

func TestSetupRoutesRefreshRequiresCSRFAndRefreshCookie(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	withoutCSRF := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/refresh", nil)
	withoutCSRF.AddCookie(&http.Cookie{Name: fixture.authCookies.RefreshTokenCookieName(), Value: fixture.sessionStart.RefreshToken})
	assertRouteProblem(t, fixture.serve(withoutCSRF), http.StatusForbidden, "invalid_csrf_token")

	// No refresh cookie: 401 with nothing to clear.
	missing := fixture.serve(fixture.refreshRequest(""))
	assertRouteProblem(t, missing, http.StatusUnauthorized, "invalid_refresh_token")

	for _, name := range []string{fixture.authCookies.AccessTokenCookieName(), fixture.authCookies.RefreshTokenCookieName()} {
		if cookie, ok := responseCookie(missing, name); ok {
			t.Fatalf("missing-cookie refresh set %#v", cookie)
		}
	}

	session, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID)
	if err != nil || session.TokenHash != fixture.sessionStart.Session.TokenHash {
		t.Fatalf("session after rejected refreshes = %#v, %v; want unrotated", session, err)
	}
}

// Hypothesis: some rejection of a presented refresh token leaves the refresh
// cookie in place, so GET /v1/session keeps reporting refresh_required and the
// frontend, which lifts its "refresh rejected" block on that signal, loops.
func TestSetupRoutesRefreshRejectionsAlwaysClearRefreshCookie(t *testing.T) {
	cases := map[string]struct {
		prepare    func(t *testing.T, f *authenticatedSecurityRouteFixture) string
		wantStatus int
		wantCode   string
	}{
		"unknown token": {
			prepare:    func(*testing.T, *authenticatedSecurityRouteFixture) string { return "unknown-refresh-token" },
			wantStatus: http.StatusUnauthorized, wantCode: "invalid_refresh_token",
		},
		"expired session": {
			prepare: func(t *testing.T, f *authenticatedSecurityRouteFixture) string {
				t.Helper()

				f.mustExec(t, `UPDATE sessions SET expires_at = $1 WHERE id = $2`, timestamp.Now().Add(-time.Minute), f.sessionStart.Session.ID)

				return f.sessionStart.RefreshToken
			},
			wantStatus: http.StatusUnauthorized, wantCode: "invalid_refresh_token",
		},
		"reuse": {
			prepare: func(t *testing.T, f *authenticatedSecurityRouteFixture) string {
				t.Helper()

				f.rotateOverHTTP(t, f.rotateOverHTTP(t, f.sessionStart.RefreshToken))
				f.ageSupersession(t)

				return f.sessionStart.RefreshToken
			},
			wantStatus: http.StatusUnauthorized, wantCode: "invalid_refresh_token",
		},
		"per-session limit": {
			prepare: func(t *testing.T, f *authenticatedSecurityRouteFixture) string {
				t.Helper()

				// SESSION_EXPIRY 1h over a 5m access-token lifetime: 4*12+64.
				for index := range 4*12 + 64 {
					f.mustExec(t, `INSERT INTO superseded_refresh_tokens (token_hash, session_id, superseded_at) VALUES ($1, $2, $3)`,
						"filler-"+strconv.Itoa(index), f.sessionStart.Session.ID, timestamp.Now().Add(-time.Hour))
				}

				return f.sessionStart.RefreshToken
			},
			wantStatus: http.StatusUnauthorized, wantCode: "invalid_refresh_token",
		},
		"rate limited": {
			prepare: func(t *testing.T, f *authenticatedSecurityRouteFixture) string {
				t.Helper()

				for range 20 {
					assertRouteProblem(t, f.serve(f.refreshRequest("unknown-refresh-token")), http.StatusUnauthorized, "invalid_refresh_token")
				}

				return "another-unknown-refresh-token"
			},
			wantStatus: http.StatusTooManyRequests, wantCode: "rate_limited",
		},
	}

	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newAuthenticatedSecurityRouteFixture(t)
			token := test.prepare(t, fixture)

			response := fixture.serve(fixture.refreshRequest(token))
			assertRouteProblem(t, response, test.wantStatus, test.wantCode)
			assertRouteAuthCookiesCleared(t, fixture, response)

			// The browser now sends no refresh cookie, so the session read
			// no longer asks for a refresh.
			session := fixture.serve(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil))
			if !strings.Contains(session.Body.String(), `"refresh_required":false`) {
				t.Fatalf("GET /v1/session after rejection = %s, want refresh_required false", session.Body.String())
			}
		})
	}
}

// Hypothesis: requests without a refresh cookie exhaust the failure budget,
// or the limiter blocks a valid refresh token (finding 4).
func TestSetupRoutesRefreshRateLimitNeverBlocksValidTokens(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	refreshToken := fixture.sessionStart.RefreshToken

	for range 25 {
		refreshToken = fixture.rotateOverHTTP(t, refreshToken)
	}

	for range 30 {
		assertRouteProblem(t, fixture.serve(fixture.refreshRequest("")), http.StatusUnauthorized, "invalid_refresh_token")
	}

	for attempt := range 20 {
		response := fixture.serve(fixture.refreshRequest("unknown-refresh-token"))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failed refresh %d status = %d, want 401 (cookie-less requests must not count)", attempt+1, response.Code)
		}
	}

	limited := fixture.serve(fixture.refreshRequest("unknown-refresh-token"))
	assertRouteProblem(t, limited, http.StatusTooManyRequests, "rate_limited")

	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("rate-limited refresh has no Retry-After")
	}

	// A valid token from the same IP is never limited.
	fixture.rotateOverHTTP(t, refreshToken)

	// A request with no cookie is still a plain 401.
	assertRouteProblem(t, fixture.serve(fixture.refreshRequest("")), http.StatusUnauthorized, "invalid_refresh_token")
}

func TestSetupRoutesSessionReportsRefreshRequired(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
	request.AddCookie(&http.Cookie{Name: fixture.authCookies.AccessTokenCookieName(), Value: "expired-or-invalid"})
	request.AddCookie(&http.Cookie{Name: fixture.authCookies.RefreshTokenCookieName(), Value: fixture.sessionStart.RefreshToken})

	response := fixture.serve(request)
	if body := response.Body.String(); response.Code != http.StatusOK ||
		!strings.Contains(body, `"authenticated":false`) || !strings.Contains(body, `"refresh_required":true`) {
		t.Fatalf("GET /v1/session = %d %s, want refresh_required", response.Code, body)
	}

	if _, ok := responseCookie(response, fixture.authCookies.RefreshTokenCookieName()); ok {
		t.Fatal("refresh-required session response touched the refresh cookie")
	}

	protected := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/goals", nil)
	protected.AddCookie(&http.Cookie{Name: fixture.authCookies.RefreshTokenCookieName(), Value: fixture.sessionStart.RefreshToken})
	assertRouteProblem(t, fixture.serve(protected), http.StatusUnauthorized, "unauthorized")
}

// Hypothesis: the legacy opaque cookie or a JWT in the Authorization header
// still authenticates.
func TestSetupRoutesRejectsLegacyCookieAndBearerAccessTokens(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	accessToken := fixture.sessionStart.AccessToken.Value

	legacy := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/goals", nil)
	legacy.AddCookie(&http.Cookie{Name: fixture.authCookies.LegacySessionCookieName(), Value: accessToken})

	legacyResponse := fixture.serve(legacy)
	assertRouteProblem(t, legacyResponse, http.StatusUnauthorized, "unauthorized")

	if cookie, ok := responseCookie(legacyResponse, fixture.authCookies.LegacySessionCookieName()); !ok || cookie.MaxAge != -1 {
		t.Fatalf("legacy cookie = %#v, want cleared", cookie)
	}

	bearer := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/goals", nil)
	bearer.Header.Set("Authorization", "Bearer "+accessToken)

	if response := fixture.serve(bearer); response.Code != http.StatusUnauthorized {
		t.Fatalf("bearer JWT status = %d, want 401; body = %s", response.Code, response.Body.String())
	}
}

// Hypothesis: publicly cacheable discovery responses carry Set-Cookie (the
// legacy-cookie clear, findings 6) or reject a request that happens to carry
// an Authorization header (finding 8).
func TestSetupRoutesServesCacheableDiscoveryWithoutCookies(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	for _, path := range []string{"/.well-known/jwks.json", "/.well-known/oauth-authorization-server"} {
		for name, decorate := range map[string]func(*http.Request){
			"plain": func(*http.Request) {},
			"with credentials": func(request *http.Request) {
				request.Header.Set("Authorization", "Bearer gbp_not_an_api_key")
				request.AddCookie(&http.Cookie{Name: fixture.authCookies.LegacySessionCookieName(), Value: "legacy"})
				request.AddCookie(&http.Cookie{Name: fixture.authCookies.AccessTokenCookieName(), Value: fixture.sessionStart.AccessToken.Value})
			},
		} {
			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
			decorate(request)
			response := fixture.serve(request)

			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != api.JSONContentType {
				t.Fatalf("GET %s (%s) = %d %q %s", path, name, response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}

			if got := response.Header().Get("Cache-Control"); got != "public, max-age=300" {
				t.Fatalf("GET %s (%s) Cache-Control = %q, want public, max-age=300", path, name, got)
			}

			if values := response.Header().Values("Set-Cookie"); len(values) != 0 {
				t.Fatalf("GET %s (%s) set cookies %q on a publicly cacheable response", path, name, values)
			}
		}
	}

	metadata := fixture.serve(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	if !strings.Contains(metadata.Body.String(), `"jwks_uri":"https://api.example.com/.well-known/jwks.json"`) {
		t.Fatalf("metadata = %s, want jwks_uri under APP_URL", metadata.Body.String())
	}
}

// Hypothesis: the logout response leaves the refresh cookie, so the browser
// can silently mint a new access token after signing out.
func TestSetupRoutesLogoutEndsSessionAndClearsBothCookies(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/logout", ""))
	if response.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", response.Code)
	}

	assertRouteAuthCookiesCleared(t, fixture, response)

	refresh := fixture.serve(fixture.refreshRequest(fixture.sessionStart.RefreshToken))
	assertRouteProblem(t, refresh, http.StatusUnauthorized, "invalid_refresh_token")

	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); !errors.Is(err, identity.ErrSessionNotActive) {
		t.Fatalf("session after logout = %v, want ended", err)
	}

	var count int
	if err := fixture.database.GetContext(context.Background(), &count, `SELECT COUNT(*) FROM sessions WHERE id = $1`, fixture.sessionStart.Session.ID); err != nil || count != 0 {
		t.Fatalf("session rows after logout = %d, %v", count, err)
	}
}

func (f *authenticatedSecurityRouteFixture) logoutRequest(accessToken, refreshToken string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/logout", nil)
	request.Header.Set("X-Csrf-Token", routeCSRFToken)
	request.AddCookie(&http.Cookie{Name: f.authCookies.CSRFCookieName(), Value: routeCSRFToken})

	if accessToken != "" {
		request.AddCookie(&http.Cookie{Name: f.authCookies.AccessTokenCookieName(), Value: accessToken})
	}

	if refreshToken != "" {
		request.AddCookie(&http.Cookie{Name: f.authCookies.RefreshTokenCookieName(), Value: refreshToken})
	}

	return request
}

// Hypothesis: with an expired access token, logout returns 401 and neither
// ends the session nor clears cookies, so the next page load refreshes the
// user back in (finding 3).
func TestSetupRoutesLogoutWorksFromRefreshCookie(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, f *authenticatedSecurityRouteFixture){
		"current refresh token": func(*testing.T, *authenticatedSecurityRouteFixture) {},
		"previous refresh token after a lost rotation": func(t *testing.T, f *authenticatedSecurityRouteFixture) {
			t.Helper()

			f.rotateOverHTTP(t, f.sessionStart.RefreshToken)
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newAuthenticatedSecurityRouteFixture(t)
			prepare(t, fixture)

			response := fixture.serve(fixture.logoutRequest("expired-or-invalid-access-token", fixture.sessionStart.RefreshToken))
			if response.Code != http.StatusNoContent {
				t.Fatalf("logout status = %d, want 204; body = %s", response.Code, response.Body.String())
			}

			assertRouteAuthCookiesCleared(t, fixture, response)

			if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); !errors.Is(err, identity.ErrSessionNotActive) {
				t.Fatalf("session after refresh-cookie logout = %v, want ended", err)
			}
		})
	}

	t.Run("requires CSRF", func(t *testing.T) {
		fixture := newAuthenticatedSecurityRouteFixture(t)
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/logout", nil)
		request.AddCookie(&http.Cookie{Name: fixture.authCookies.RefreshTokenCookieName(), Value: fixture.sessionStart.RefreshToken})
		assertRouteProblem(t, fixture.serve(request), http.StatusForbidden, "invalid_csrf_token")
	})

	t.Run("no credentials still 204 and clears cookies", func(t *testing.T) {
		fixture := newAuthenticatedSecurityRouteFixture(t)

		response := fixture.serve(fixture.logoutRequest("", ""))
		if response.Code != http.StatusNoContent {
			t.Fatalf("logout status = %d, want 204", response.Code)
		}

		assertRouteAuthCookiesCleared(t, fixture, response)
	})
}

// Hypothesis: knowing a session ID (the sid claim, or the session list) is
// enough to end a session through logout.
func TestSetupRoutesLogoutNeedsAGenuineCredential(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	// An access token for the same sid and subject, signed by a key the API
	// does not trust.
	forged := newRouteAccessTokens(t, "https://api.example.com")

	token, err := forged.Issue(fixture.userID, fixture.sessionStart.Session.ID, time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	for _, refreshToken := range []string{"", fixture.sessionStart.Session.ID, "unknown-refresh-token"} {
		response := fixture.serve(fixture.logoutRequest(token.Value, refreshToken))
		if response.Code != http.StatusNoContent {
			t.Fatalf("forged logout status = %d, want 204", response.Code)
		}
	}

	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); err != nil {
		t.Fatalf("session after forged logouts = %v, want intact", err)
	}

	fixture.rotateOverHTTP(t, fixture.sessionStart.RefreshToken)
}

// Hypothesis: a token or key reaches the logs through request logging, the
// reuse warning, or a failed verification. It replaces the process-global
// slog default, which the file-level paralleltest exemption permits.
func TestSetupRoutesSessionTokenFlowsNeverLogTokens(t *testing.T) {
	var logs strings.Builder

	original := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(original) })

	fixture := newAuthenticatedSecurityRouteFixture(t)
	originalRefresh := fixture.sessionStart.RefreshToken

	first := fixture.serve(fixture.refreshRequest(originalRefresh))
	rotated, _ := responseCookie(first, fixture.authCookies.RefreshTokenCookieName())
	access, _ := responseCookie(first, fixture.authCookies.AccessTokenCookieName())

	fixture.rotateOverHTTP(t, rotated.Value)
	fixture.ageSupersession(t)
	fixture.serve(fixture.refreshRequest(originalRefresh))
	fixture.serve(fixture.refreshRequest("garbage-refresh-token"))

	invalidAccess := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/goals", nil)
	invalidAccess.AddCookie(&http.Cookie{Name: fixture.authCookies.AccessTokenCookieName(), Value: access.Value + "tampered"})
	invalidAccess.Header.Set("Authorization", "Bearer "+access.Value)
	fixture.serve(invalidAccess)

	output := logs.String()
	if !strings.Contains(output, "refresh token reuse detected") {
		t.Fatalf("logs = %s, want the reuse warning to prove logs were captured", output)
	}

	for name, secret := range map[string]string{
		"original refresh token": originalRefresh,
		"rotated refresh token":  rotated.Value,
		"access token":           access.Value,
		"access token signature": access.Value[strings.LastIndex(access.Value, ".")+1:],
		"garbage refresh token":  "garbage-refresh-token",
		"refresh token hash":     fixture.sessionStart.Session.TokenHash,
	} {
		if strings.Contains(output, secret) {
			t.Fatalf("logs contain the %s", name)
		}
	}
}
