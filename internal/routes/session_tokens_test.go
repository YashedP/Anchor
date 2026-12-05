//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
package routes_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/service"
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

// Hypothesis: refresh does not rotate, a concurrent refresh locks the browser
// out, or a replayed token keeps the session alive.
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

	if _, ok := responseCookie(concurrent, fixture.authCookies.RefreshTokenCookieName()); ok {
		t.Fatal("grace-window refresh set a refresh cookie that could overwrite the rotated token")
	}

	fixture.mustExec(t, `UPDATE sessions SET rotated_at = $1 WHERE id = $2`,
		timestamp.Now().Add(-service.RefreshGraceWindow-time.Second), fixture.sessionStart.Session.ID)

	replay := fixture.serve(fixture.refreshRequest(original))
	assertRouteProblem(t, replay, http.StatusUnauthorized, "invalid_refresh_token")
	assertRouteAuthCookiesCleared(t, fixture, replay)

	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); !errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("session after reuse = %v, want ended", err)
	}

	stolen := fixture.serve(fixture.refreshRequest(rotated.Value))
	assertRouteProblem(t, stolen, http.StatusUnauthorized, "invalid_refresh_token")
}

func TestSetupRoutesRefreshRequiresCSRFAndRefreshCookie(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	withoutCSRF := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/refresh", nil)
	withoutCSRF.AddCookie(&http.Cookie{Name: fixture.authCookies.RefreshTokenCookieName(), Value: fixture.sessionStart.RefreshToken})
	assertRouteProblem(t, fixture.serve(withoutCSRF), http.StatusForbidden, "invalid_csrf_token")

	missing := fixture.serve(fixture.refreshRequest(""))
	assertRouteProblem(t, missing, http.StatusUnauthorized, "invalid_refresh_token")
	assertRouteAuthCookiesCleared(t, fixture, missing)

	session, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID)
	if err != nil || session.TokenHash != fixture.sessionStart.Session.TokenHash {
		t.Fatalf("session after rejected refreshes = %#v, %v; want unrotated", session, err)
	}
}

// Hypothesis: failed refreshes are unthrottled, or legitimate refreshes from a
// busy client exhaust the failure budget.
func TestSetupRoutesRefreshRateLimitCountsOnlyFailures(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	refreshToken := fixture.sessionStart.RefreshToken

	for range 25 {
		response := fixture.serve(fixture.refreshRequest(refreshToken))
		if response.Code != http.StatusNoContent {
			t.Fatalf("successful refresh status = %d, want 204", response.Code)
		}

		cookie, _ := responseCookie(response, fixture.authCookies.RefreshTokenCookieName())
		refreshToken = cookie.Value
	}

	for attempt := range 20 {
		response := fixture.serve(fixture.refreshRequest("unknown-refresh-token"))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failed refresh %d status = %d, want 401", attempt+1, response.Code)
		}
	}

	limited := fixture.serve(fixture.refreshRequest(refreshToken))
	assertRouteProblem(t, limited, http.StatusTooManyRequests, "rate_limited")

	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("rate-limited refresh has no Retry-After")
	}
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

func TestSetupRoutesServesCacheableDiscoveryWithoutCookies(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	for _, path := range []string{"/.well-known/jwks.json", "/.well-known/oauth-authorization-server"} {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		response := fixture.serve(request)

		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != api.JSONContentType {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Header().Get("Content-Type"))
		}

		if got := response.Header().Get("Cache-Control"); got != "public, max-age=300" {
			t.Fatalf("GET %s Cache-Control = %q, want public, max-age=300", path, got)
		}

		if cookies := response.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("GET %s set cookies %#v on a publicly cacheable response", path, cookies)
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

	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, fixture.sessionStart.Session.ID); !errors.Is(err, service.ErrSessionNotActive) {
		t.Fatalf("session after logout = %v, want ended", err)
	}

	var count int
	if err := fixture.database.GetContext(context.Background(), &count, `SELECT COUNT(*) FROM sessions WHERE id = $1`, fixture.sessionStart.Session.ID); err != nil || count != 0 {
		t.Fatalf("session rows after logout = %d, %v", count, err)
	}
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

	fixture.mustExec(t, `UPDATE sessions SET rotated_at = $1 WHERE id = $2`,
		timestamp.Now().Add(-service.RefreshGraceWindow-time.Second), fixture.sessionStart.Session.ID)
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
