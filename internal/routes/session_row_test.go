//nolint:paralleltest,wsl_v5 // Uses real goose migrations (package-level state); scenario steps are grouped tightly.
package routes_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/identity"
)

const (
	routeOldPassword = "correct horse battery"
	routeNewPassword = "new horse battery staple"
)

func passwordChangeBody() string {
	return `{"current_password":"` + routeOldPassword + `","new_password":"` + routeNewPassword + `","confirm_password":"` + routeNewPassword + `"}`
}

// Hypothesis (audit): a revoked but unexpired access token plus the password
// can change the password and delete every session.
func TestSetupRoutesPasswordChangeRequiresTheSessionRow(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, routeOldPassword)

	other, err := fixture.authService.CreateSession(context.Background(), fixture.userID, identity.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	fixture.mustExec(t, `DELETE FROM sessions WHERE id = $1`, fixture.sessionStart.Session.ID)

	response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, "/v1/account/password", passwordChangeBody()))
	assertRouteProblem(t, response, http.StatusUnauthorized, "unauthorized")
	assertRouteAuthCookiesCleared(t, fixture, response)

	if _, err := fixture.authService.Login(context.Background(), "route@example.com", routeOldPassword); err != nil {
		t.Fatalf("old password after a rejected change = %v, want unchanged", err)
	}
	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, other.Session.ID); err != nil {
		t.Fatalf("other session after a rejected change = %v, want intact", err)
	}
}

// Hypothesis (audit): password change keeps the current session, so someone
// sharing its refresh chain survives the change; or replacing it changes the
// response's status or body.
func TestSetupRoutesPasswordChangeReplacesTheCurrentSession(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, routeOldPassword)

	original := fixture.sessionStart.RefreshToken
	shared := fixture.rotateOverHTTP(t, original) // the old chain: one superseded token, one current
	other, err := fixture.authService.CreateSession(context.Background(), fixture.userID, identity.SessionRequestInfo{})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, "/v1/account/password", passwordChangeBody()))
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("password change = %d %q, want 204 with an empty body", response.Code, response.Body.String())
	}

	access, ok := responseCookie(response, fixture.authCookies.AccessTokenCookieName())
	if !ok || access.Value == "" || !access.HttpOnly {
		t.Fatalf("access cookie = %#v, want the replacement session's token", access)
	}
	refresh, ok := responseCookie(response, fixture.authCookies.RefreshTokenCookieName())
	if !ok || refresh.Value == "" || !refresh.HttpOnly {
		t.Fatalf("refresh cookie = %#v, want the replacement session's token", refresh)
	}
	claims, err := fixture.accessTokens.Verify(access.Value)
	if err != nil || claims.SessionID == fixture.sessionStart.Session.ID || claims.Subject != fixture.userID {
		t.Fatalf("replacement access token = %#v, %v; want a new session for the user", claims, err)
	}

	// Every token of the old session is dead, its whole refresh chain included,
	// and so is every other session.
	for name, sessionID := range map[string]string{"old": fixture.sessionStart.Session.ID, "other": other.Session.ID} {
		if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, sessionID); !errors.Is(err, identity.ErrSessionNotActive) {
			t.Fatalf("%s session after password change = %v, want ended", name, err)
		}
	}
	for _, token := range []string{original, shared, other.RefreshToken} {
		assertRouteProblem(t, fixture.serve(fixture.refreshRequest(token)), http.StatusUnauthorized, "invalid_refresh_token")
	}
	oldSession := fixture.serve(fixture.authenticatedJSONRequest(http.MethodDelete, "/v1/account", `{"delete_confirmation":"DELETE"}`))
	assertRouteProblem(t, oldSession, http.StatusUnauthorized, "unauthorized")

	// The browser continues in the replacement session.
	if _, err := fixture.authService.CurrentSession(context.Background(), fixture.userID, claims.SessionID); err != nil {
		t.Fatalf("replacement session = %v, want active", err)
	}
	fixture.rotateOverHTTP(t, refresh.Value)

	if _, err := fixture.authService.Login(context.Background(), "route@example.com", routeNewPassword); err != nil {
		t.Fatalf("Login(new password) error = %v", err)
	}
}

// Hypothesis (audit): billing portal and checkout accept a revoked session's
// access token, minting Stripe sessions that outlive it.
func TestSetupRoutesBillingSessionsRequireTheSessionRow(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	fixture.mustExec(t, `DELETE FROM sessions WHERE id = $1`, fixture.sessionStart.Session.ID)

	for path, body := range map[string]string{
		"/v1/billing/checkout": `{"plan_id":"pro","interval":"monthly"}`,
		"/v1/billing/portal":   "",
	} {
		response := fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, path, body))
		assertRouteProblem(t, response, http.StatusUnauthorized, "unauthorized")
		assertRouteAuthCookiesCleared(t, fixture, response)
	}
}
