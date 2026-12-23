package routes_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/app"
	"github.com/YashedP/go-boilerplate/internal/authtoken"
	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/db"
	"github.com/YashedP/go-boilerplate/internal/handler"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/identity/store"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/routes"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/service/email"
	"github.com/YashedP/go-boilerplate/internal/storage"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const routePrivateCacheControl = "private, no-store"

func TestSetupRoutesRejectsBearerBeforeCSRFOnSessionOnlyMutation(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/account/password", nil)
	request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest())

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if got := response.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("WWW-Authenticate = %q, want none for api_key_not_allowed", got)
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
		t.Fatalf("body = %s, want api_key_not_allowed problem", body)
	}
}

func TestSetupRoutesRejectsBearerOnRecentAuthRoutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "password", method: http.MethodPost, path: "/v1/auth/recent/password"},
		{name: "email challenge", method: http.MethodPost, path: "/v1/auth/recent/email-challenges"},
		{name: "oauth", method: http.MethodPost, path: "/v1/auth/recent/oauth/google"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
			request := httptest.NewRequestWithContext(context.Background(), test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest())

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
			}

			if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
				t.Fatalf("body = %s, want api_key_not_allowed problem", body)
			}
		})
	}
}

func TestSetupRoutesRejectsBearerOnBrowserOnlyRoutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "list sessions", method: http.MethodGet, path: "/v1/account/sessions"},
		{name: "delete session", method: http.MethodDelete, path: "/v1/account/sessions/550e8400-e29b-41d4-a716-446655440000"},
		{name: "create billing portal", method: http.MethodPost, path: "/v1/billing/portal"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
			request := httptest.NewRequestWithContext(context.Background(), test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest())

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
			}

			if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
				t.Fatalf("body = %s, want api_key_not_allowed problem", body)
			}
		})
	}
}

func TestSetupRoutesRejectsBearerOnKnownPublicRoute(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/docs/api/", nil)
	request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest())

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"api_key_not_allowed"`) {
		t.Fatalf("body = %s, want api_key_not_allowed problem", body)
	}
}

func TestSetupRoutesServesPublicHealthCheck(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}

	if body := response.Body.String(); body != "ok\n" {
		t.Fatalf("body = %q, want %q", body, "ok\n")
	}

	if got := response.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("Cache-Control = %q, want public health response unchanged", got)
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRemovedEmailAuthHandoffRoutesReturnNotFound(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	tests := []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/auth/magic-link/token"},
		{method: http.MethodGet, path: "/auth/recent/magic-link/token"},
		{method: http.MethodGet, path: "/v1/auth/login-attempts/00000000-0000-4000-8000-000000000001"},
		{method: http.MethodPost, path: "/v1/auth/login-attempts/00000000-0000-4000-8000-000000000001/complete"},
	}

	for _, test := range tests {
		response := httptest.NewRecorder()
		request := fixture.authenticatedJSONRequest(test.method, test.path, `{}`)
		fixture.handler.ServeHTTP(response, request)

		if response.Code != http.StatusNotFound {
			t.Fatalf("removed route %s %s status = %d, want 404; body = %s", test.method, test.path, response.Code, response.Body.String())
		}
	}
}

func TestSetupRoutesRemovedEmailChangeCallbackReturnsNotFound(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/auth/verify-email-change/not-a-token", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestSetupRoutesUnknownBearerRouteReturnsNotFound(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/does-not-exist", nil)
	request.Header.Set("Authorization", "Bearer "+validRouteRawAPIKeyForTest())

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestSetupRoutesRemovedAPIPrefixReturnsNotFound(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/session", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestSetupRoutesBrowserMutationWithoutCSRFReturnsForbidden(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/account/password", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if got := response.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want problem json", got)
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesListsAccountSessionsForBrowserSession(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	response := httptest.NewRecorder()

	fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(http.MethodGet, "/v1/account/sessions", ""))

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusOK, response.Body.String())
	}

	if body := response.Body.String(); !strings.Contains(body, `"id":"`+fixture.sessionStart.Session.ID+`"`) ||
		!strings.Contains(body, `"current":true`) ||
		strings.Contains(body, "token_hash") ||
		strings.Contains(body, "recent_auth_verified_at") {
		t.Fatalf("body = %s, want current session without secret/internal fields", body)
	}

	if got := response.Header().Get("Cache-Control"); got != routePrivateCacheControl {
		t.Fatalf("Cache-Control = %q, want private, no-store", got)
	}

	if got := response.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("Pragma = %q, want no-cache", got)
	}

	if got := response.Header().Get("Vary"); !strings.Contains(got, "Cookie") {
		t.Fatalf("Vary = %q, want Cookie", got)
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesCustomerPortalUsesSessionPOST(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	oldMethodResponse := httptest.NewRecorder()
	fixture.handler.ServeHTTP(
		oldMethodResponse,
		fixture.authenticatedJSONRequest(http.MethodGet, "/v1/billing/portal", ""),
	)

	if oldMethodResponse.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET portal status = %d, want %d; body = %s", oldMethodResponse.Code, http.StatusMethodNotAllowed, oldMethodResponse.Body.String())
	}

	if got := oldMethodResponse.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("GET portal Allow = %q, want POST", got)
	}

	missingCSRFRequest := fixture.authenticatedJSONRequest(http.MethodPost, "/v1/billing/portal", "")
	missingCSRFRequest.Header.Del("X-Csrf-Token")

	missingCSRFResponse := httptest.NewRecorder()
	fixture.handler.ServeHTTP(missingCSRFResponse, missingCSRFRequest)

	if missingCSRFResponse.Code != http.StatusForbidden ||
		!strings.Contains(missingCSRFResponse.Body.String(), `"code":"invalid_csrf_token"`) {
		t.Fatalf("portal without CSRF = %d/%s, want 403 invalid_csrf_token", missingCSRFResponse.Code, missingCSRFResponse.Body.String())
	}

	csrfToken := strings.Repeat("A", 43)
	missingSessionRequest := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		"/v1/billing/portal",
		nil,
	)
	missingSessionRequest.Header.Set("X-Csrf-Token", csrfToken)
	missingSessionRequest.AddCookie(&http.Cookie{Name: fixture.authCookies.CSRFCookieName(), Value: csrfToken})

	missingSessionResponse := httptest.NewRecorder()
	fixture.handler.ServeHTTP(missingSessionResponse, missingSessionRequest)

	if missingSessionResponse.Code != http.StatusUnauthorized {
		t.Fatalf("portal without session status = %d, want %d; body = %s", missingSessionResponse.Code, http.StatusUnauthorized, missingSessionResponse.Body.String())
	}

	response := httptest.NewRecorder()
	fixture.handler.ServeHTTP(
		response,
		fixture.authenticatedJSONRequest(http.MethodPost, "/v1/billing/portal", ""),
	)

	if response.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(response.Body.String(), `"code":"billing_portal_unavailable"`) {
		t.Fatalf("free-account portal = %d/%s, want 422 billing_portal_unavailable", response.Code, response.Body.String())
	}

	if got := response.Header().Get("Cache-Control"); got != routePrivateCacheControl {
		t.Fatalf("Cache-Control = %q, want private, no-store", got)
	}
}

func TestCustomerPortalPOSTReturnsPrivateURLResponse(t *testing.T) {
	t.Parallel()

	portalService := &routePortalService{}
	billingHandler := handler.NewBillingHandler(portalService, nil, portalService, true)
	router := routes.NewRouter()
	router.HandleAPI(
		"POST /v1/billing/portal",
		billingHandler.APICustomerPortal,
		middleware.RequireAPISessionAuth,
	)

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject:   "portal-user-1",
		Kind:      model.CredentialKindSession,
		SessionID: "portal-session-1",
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/billing/portal", nil)
	response := httptest.NewRecorder()
	router.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), `"url":"https://billing.example/portal"`) {
		t.Fatalf("portal response = %d/%s, want 200 portal URL", response.Code, response.Body.String())
	}

	if portalService.userID != "portal-user-1" || portalService.provider != string(model.ProviderStripe) {
		t.Fatalf("portal service input = user %q provider %q, want portal-user-1/stripe", portalService.userID, portalService.provider)
	}

	if got := response.Header().Get("Cache-Control"); got != routePrivateCacheControl {
		t.Fatalf("Cache-Control = %q, want private, no-store", got)
	}

	if got := response.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("Pragma = %q, want no-cache", got)
	}

	if got := response.Header().Get("Vary"); !strings.Contains(got, "Cookie") {
		t.Fatalf("Vary = %q, want Cookie", got)
	}
}

func TestSetupRoutesDisabledPaymentWebhookReturnsNotFound(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		"/webhooks/payment/stripe",
		strings.NewReader(`{"id":"evt_disabled"}`),
	)

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("disabled webhook = %d/%s, want 404", response.Code, response.Body.String())
	}
}

func TestSetupRoutesAccountSessionsRequireBrowserAuth(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/account/sessions", nil))

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusUnauthorized, response.Body.String())
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRevokeAccountSessionRequiresCSRF(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	targetSessionID := fixture.sessionStart.Session.ID
	request := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodDelete,
		"/v1/account/sessions/"+targetSessionID,
		nil,
	)
	csrfToken := strings.Repeat("A", 43)

	request.Header.Set("Content-Type", api.JSONContentType)
	request.AddCookie(&http.Cookie{Name: fixture.authCookies.CSRFCookieName(), Value: csrfToken})
	request.AddCookie(&http.Cookie{Name: fixture.authCookies.AccessTokenCookieName(), Value: fixture.sessionStart.AccessToken.Value})

	response := httptest.NewRecorder()
	fixture.handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusForbidden, response.Body.String())
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"invalid_csrf_token"`) {
		t.Fatalf("body = %s, want invalid_csrf_token problem", body)
	}

	if _, err := fixture.sessionRepo.ByID(context.Background(), targetSessionID); err != nil {
		t.Fatalf("ByID() after blocked deletion error = %v", err)
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRequiresRecentAuthForSensitiveAccountMutations(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{
			name:   "email change",
			method: http.MethodPost,
			path:   "/v1/account/email-challenges",
			body:   `{"email":"new-route@example.com"}`,
		},
		{
			name:   "account deletion",
			method: http.MethodDelete,
			path:   "/v1/account",
			body:   `{"delete_confirmation":"DELETE"}`,
		},
		{
			name:   "session revocation",
			method: http.MethodDelete,
			path:   "",
			body:   "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAuthenticatedSecurityRouteFixture(t)

			path := test.path
			if path == "" {
				path = "/v1/account/sessions/" + fixture.sessionStart.Session.ID
			}

			staleVerifiedAt := timestamp.Now().Add(-time.Hour)
			if _, err := fixture.sessionRepo.UpdateRecentAuthVerifiedAt(
				context.Background(),
				fixture.sessionStart.Session.ID,
				fixture.userID,
				staleVerifiedAt,
			); err != nil {
				t.Fatalf("UpdateRecentAuthVerifiedAt() error = %v", err)
			}

			response := httptest.NewRecorder()
			fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(test.method, path, test.body))

			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
			}

			if body := response.Body.String(); !strings.Contains(body, `"code":"recent_auth_required"`) {
				t.Fatalf("body = %s, want recent_auth_required problem", body)
			}

			user, err := fixture.userRepo.ByID(context.Background(), fixture.userID)
			if err != nil {
				t.Fatalf("user lookup after blocked request error = %v", err)
			}

			if user.PendingEmail != nil {
				t.Fatalf("pending email = %q, want nil because handler should be blocked", *user.PendingEmail)
			}
		})
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesFreshRecentAuthReachesSensitiveAccountHandlers(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
		assert     func(t *testing.T, fixture *authenticatedSecurityRouteFixture)
	}{
		{
			name:       "email change",
			method:     http.MethodPost,
			path:       "/v1/account/email-challenges",
			body:       `{"email":"new-route@example.com"}`,
			wantStatus: http.StatusAccepted,
			assert: func(t *testing.T, fixture *authenticatedSecurityRouteFixture) {
				t.Helper()

				user, err := fixture.userRepo.ByID(context.Background(), fixture.userID)
				if err != nil {
					t.Fatalf("user lookup error = %v", err)
				}

				if user.PendingEmail == nil || *user.PendingEmail != "new-route@example.com" {
					t.Fatalf("pending email = %v, want new-route@example.com", user.PendingEmail)
				}
			},
		},
		{
			name:       "account deletion",
			method:     http.MethodDelete,
			path:       "/v1/account",
			body:       `{"delete_confirmation":"DELETE"}`,
			wantStatus: http.StatusNoContent,
			assert: func(t *testing.T, fixture *authenticatedSecurityRouteFixture) {
				t.Helper()

				_, err := fixture.userRepo.ByID(context.Background(), fixture.userID)
				if !errors.Is(err, store.ErrUserNotFound) {
					t.Fatalf("user lookup error = %v, want ErrUserNotFound", err)
				}
			},
		},
		{
			name:       "session deletion",
			method:     http.MethodDelete,
			path:       "",
			body:       "",
			wantStatus: http.StatusNoContent,
			assert: func(t *testing.T, fixture *authenticatedSecurityRouteFixture) {
				t.Helper()

				if _, err := fixture.sessionRepo.ByID(context.Background(), fixture.sessionStart.Session.ID); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ByID() after delete error = %v, want ErrSessionNotFound", err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAuthenticatedSecurityRouteFixture(t)

			path := test.path
			if path == "" {
				path = "/v1/account/sessions/" + fixture.sessionStart.Session.ID
			}

			response := httptest.NewRecorder()

			fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(test.method, path, test.body))

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.wantStatus, response.Body.String())
			}

			test.assert(t, fixture)
		})
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRateLimitsRecentAuthPassword(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, "correct-password")

	for range 5 {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
			http.MethodPost,
			"/v1/auth/recent/password",
			`{"password":"wrong-password"}`,
		))

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("pre-limit status = %d, want %d; body = %s", response.Code, http.StatusUnauthorized, response.Body.String())
		}
	}

	response := httptest.NewRecorder()
	fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/recent/password",
		`{"password":"wrong-password"}`,
	))

	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth status = %d, want %d; body = %s", response.Code, http.StatusTooManyRequests, response.Body.String())
	}

	if got := response.Header().Get("Retry-After"); got == "" {
		t.Fatal("sixth response missing Retry-After")
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"rate_limited"`) {
		t.Fatalf("body = %s, want rate_limited problem", body)
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRateLimitsRecentAuthEmailChallenge(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	for range 5 {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
			http.MethodPost,
			"/v1/auth/recent/email-challenges",
			`{}`,
		))

		if response.Code != http.StatusAccepted {
			t.Fatalf("pre-limit status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
		}
	}

	response := httptest.NewRecorder()
	fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/recent/email-challenges",
		`{}`,
	))

	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth status = %d, want %d; body = %s", response.Code, http.StatusTooManyRequests, response.Body.String())
	}

	if got := response.Header().Get("Retry-After"); got == "" {
		t.Fatal("sixth response missing Retry-After")
	}

	if body := response.Body.String(); !strings.Contains(body, `"code":"rate_limited"`) {
		t.Fatalf("body = %s, want rate_limited problem", body)
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesEmailChallengeSendLimitDoesNotBlockPasswordLogin(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	for range 5 {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
			http.MethodPost,
			"/v1/auth/email-challenges",
			`{"email":"route@example.com"}`,
		))

		if response.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
		}
	}

	magicResponse := httptest.NewRecorder()
	fixture.handler.ServeHTTP(magicResponse, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/email-challenges",
		`{"email":"route@example.com"}`,
	))

	if magicResponse.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth email challenge status = %d, want %d; body = %s", magicResponse.Code, http.StatusTooManyRequests, magicResponse.Body.String())
	}

	passwordResponse := httptest.NewRecorder()
	fixture.handler.ServeHTTP(passwordResponse, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/password",
		`{"email":"route@example.com","password":"wrong-password"}`,
	))

	if passwordResponse.Code == http.StatusTooManyRequests {
		t.Fatalf("password login was blocked by email-challenges bucket: body = %s", passwordResponse.Body.String())
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesFailedPasswordAuthConsumesGeneralRateLimit(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, "correct-password")

	for range 5 {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
			http.MethodPost,
			"/v1/auth/password",
			`{"email":"route@example.com","password":"wrong-password"}`,
		))

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("pre-limit status = %d, want %d; body = %s", response.Code, http.StatusUnauthorized, response.Body.String())
		}
	}

	response := httptest.NewRecorder()
	fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/password",
		`{"email":"route@example.com","password":"wrong-password"}`,
	))

	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth status = %d, want %d; body = %s", response.Code, http.StatusTooManyRequests, response.Body.String())
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesPasswordSuccessResetKeepsIPFailureBucket(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, "correct-password")

	for range 4 {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
			http.MethodPost,
			"/v1/auth/password",
			`{"email":"route@example.com","password":"wrong-password"}`,
		))

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("pre-success failure status = %d, want %d; body = %s", response.Code, http.StatusUnauthorized, response.Body.String())
		}
	}

	success := httptest.NewRecorder()
	fixture.handler.ServeHTTP(success, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/password",
		`{"email":"route@example.com","password":"correct-password"}`,
	))

	if success.Code != http.StatusOK {
		t.Fatalf("success status = %d, want %d; body = %s", success.Code, http.StatusOK, success.Body.String())
	}

	fifthFailure := httptest.NewRecorder()
	fixture.handler.ServeHTTP(fifthFailure, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/password",
		`{"email":"route@example.com","password":"wrong-password"}`,
	))

	if fifthFailure.Code != http.StatusUnauthorized {
		t.Fatalf("fifth failure status = %d, want %d; body = %s", fifthFailure.Code, http.StatusUnauthorized, fifthFailure.Body.String())
	}

	blocked := httptest.NewRecorder()
	fixture.handler.ServeHTTP(blocked, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/password",
		`{"email":"fresh@example.com","password":"wrong-password"}`,
	))

	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d, want %d; body = %s", blocked.Code, http.StatusTooManyRequests, blocked.Body.String())
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRateLimitsEmailCodeVerificationMissingCookie(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	challengeID := "00000000-0000-4000-8000-000000000001"
	verifyPath := "/v1/auth/email-challenges/" + challengeID + "/verify"

	for range 5 {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(http.MethodPost, verifyPath, `{"code":"ABCD-EFGH"}`))

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("missing-cookie verification status = %d, want %d; body = %s", response.Code, http.StatusUnauthorized, response.Body.String())
		}
	}

	blocked := httptest.NewRecorder()
	fixture.handler.ServeHTTP(blocked, fixture.authenticatedJSONRequest(http.MethodPost, verifyPath, `{"code":"ABCD-EFGH"}`))

	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth verification status = %d, want %d; body = %s", blocked.Code, http.StatusTooManyRequests, blocked.Body.String())
	}
}

//nolint:paralleltest // Uses real goose migrations; goose keeps package-level migration state.
func TestSetupRoutesRecentAuthCSRFRejectionDoesNotConsumeRateLimit(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)

	for range 6 {
		response := httptest.NewRecorder()
		request := fixture.authenticatedJSONRequest(http.MethodPost, "/v1/auth/recent/password", `{"password":"wrong-password"}`)
		request.Header.Del("X-Csrf-Token")

		fixture.handler.ServeHTTP(response, request)

		if response.Code != http.StatusForbidden {
			t.Fatalf("csrf status = %d, want %d; body = %s", response.Code, http.StatusForbidden, response.Body.String())
		}

		if body := response.Body.String(); !strings.Contains(body, `"code":"invalid_csrf_token"`) {
			t.Fatalf("body = %s, want invalid_csrf_token problem", body)
		}
	}

	response := httptest.NewRecorder()
	fixture.handler.ServeHTTP(response, fixture.authenticatedJSONRequest(
		http.MethodPost,
		"/v1/auth/recent/password",
		`{"password":"wrong-password"}`,
	))

	if response.Code == http.StatusTooManyRequests {
		t.Fatalf("valid request after csrf failures was rate limited: body = %s", response.Body.String())
	}

	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("valid request status = %d, want passwordless validation; body = %s", response.Code, response.Body.String())
	}
}

func TestSetupRoutesCORSPreflightRunsBeforeAuthAndCSRF(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodOptions, "/v1/account/password", nil)
	request.Header.Set("Origin", "https://app.example.com")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want allowed origin", got)
	}

	if got := response.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "X-CSRF-Token") {
		t.Fatalf("Access-Control-Allow-Headers = %q, want X-CSRF-Token", got)
	}
}

func TestSetupRoutesAddsRequestAndSecurityHeaders(t *testing.T) {
	t.Parallel()

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}

	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing X-Request-ID header")
	}

	if got := response.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}

	if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	if csp := response.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self' 'nonce-") {
		t.Fatalf("Content-Security-Policy = %q, want nonce script policy", csp)
	}

	if len(response.Result().Cookies()) == 0 {
		t.Fatal("missing CSRF cookie from safe session request")
	}
}

func newSecurityRouteTestApp(tb testing.TB) *app.App {
	tb.Helper()

	cfg := &config.Config{
		AppName:            "Test App",
		AppEnv:             "development",
		AppURL:             "https://api.example.com",
		FrontendURL:        "https://app.example.com",
		SupportEmail:       "support@example.com",
		APIKeyPrefix:       "gbp",
		CORSAllowedOrigins: []string{"https://app.example.com"},
	}

	resolver, err := clientip.NewResolver(clientip.Options{})
	if err != nil {
		tb.Fatalf("NewResolver() error = %v", err)
	}

	return &app.App{
		Cfg:              cfg,
		ClientIPResolver: resolver,
		AuthCookies:      httpcookie.NewAuthCookies(cfg),
		BlogService:      service.NewBlogService(tb.TempDir()),
		DocsService:      service.NewDocsService(tb.TempDir()),
		LegalService:     service.NewLegalService(tb.TempDir()),
		SitemapService:   service.NewSitemapService(cfg.AppURL),
		APIKeyRateLimiters: middleware.APIKeyRateLimiters{
			PerKey:    routeAllowLimiter{},
			PerUser:   routeAllowLimiter{},
			FailedIP:  routeAllowLimiter{},
			FailedKey: routeAllowLimiter{},
		},
	}
}

type authenticatedSecurityRouteFixture struct {
	handler     http.Handler
	authCookies *httpcookie.AuthCookies
	sessionRepo interface {
		UpdateRecentAuthVerifiedAt(ctx context.Context, sessionID, userID string, verifiedAt timestamp.Time) (*model.Session, error)
		ByID(ctx context.Context, id string) (*model.Session, error)
	}
	sessionStart *identity.SessionStart
	userRepo     store.UserRepository
	authService  *identity.Service
	accessTokens *authtoken.Service
	apiKeys      *service.APIKeyService
	database     *sqlx.DB
	userID       string
}

func newAuthenticatedSecurityRouteFixture(t *testing.T) *authenticatedSecurityRouteFixture {
	t.Helper()

	return newAuthenticatedSecurityRouteFixtureWithSQLiteOptions(t, "")
}

// newAuthenticatedSecurityRouteFixtureWithSQLiteOptions appends SQLite DSN
// options, such as a journal mode, to the fixture's database file.
func newAuthenticatedSecurityRouteFixtureWithSQLiteOptions(tb testing.TB, sqliteOptions string) *authenticatedSecurityRouteFixture {
	tb.Helper()

	ctx := context.Background()
	cfg := &config.Config{
		AppName:          "Test App",
		AppEnv:           "development",
		AppURL:           "https://api.example.com",
		FrontendURL:      "https://app.example.com",
		SupportEmail:     "support@example.com",
		BillingEnabled:   true,
		APIKeyPrefix:     "gbp",
		EmailFrom:        "noreply@example.com",
		SessionExpiry:    time.Hour,
		EmailTokenExpiry: time.Hour,
	}

	database, err := db.Init(ctx, "sqlite", filepath.Join(tb.TempDir(), "app.db")+sqliteOptions)
	if err != nil {
		tb.Fatalf("db.Init() error = %v", err)
	}

	tb.Cleanup(func() {
		_ = database.Close()
	})

	if err := db.RunMigrations(database.DB, "sqlite"); err != nil {
		tb.Fatalf("RunMigrations() error = %v", err)
	}

	authRepo := store.NewAuthRepository(database)
	userRepo := store.NewUserRepository(database)
	authIdentityRepo := store.NewAuthIdentityRepository(database)
	profileRepo := repository.NewProfileRepository(database)
	sessionRepo := store.NewSessionRepository(database)
	emailChallengeRepo := store.NewEmailAuthChallengeRepository(database)
	fileRepo := repository.NewFileRepository(database, userRepo)
	objectCleanupRepo := repository.NewObjectCleanupRepository(database)
	subscriptionRepo := repository.NewSubscriptionRepository(database, userRepo)
	emailService := email.NewDevEmailService(cfg.EmailFrom, "", cfg.AppName)
	fileService := service.NewFileService(fileRepo, routeNoopStorage{})
	objectCleanupService := service.NewObjectCleanupService(objectCleanupRepo, routeNoopStorage{})
	subscriptionService := service.NewSubscriptionService(
		subscriptionRepo,
		repository.NewCheckoutReservationRepository(database, userRepo),
	)
	accessTokens := newRouteAccessTokens(tb, cfg.AppURL)
	authService := identity.NewService(
		authRepo,
		userRepo,
		authIdentityRepo,
		sessionRepo,
		emailChallengeRepo,
		service.NewAccountHooks(profileRepo),
		routeEmailService{emailService},
		accessTokens,
		cfg.SessionExpiry,
		cfg.EmailTokenExpiry,
	)
	userService := service.NewUserService(authService, profileRepo, objectCleanupService, emailService)
	profileService := service.NewProfileService(profileRepo)
	authCookies := httpcookie.NewAuthCookies(cfg)

	resolver, err := clientip.NewResolver(clientip.Options{})
	if err != nil {
		tb.Fatalf("NewResolver() error = %v", err)
	}

	now := timestamp.Now()
	user := &model.User{
		ID:        "route-user",
		Email:     "route@example.com",
		CreatedAt: now,
	}
	profile := &model.Profile{
		ID:          "route-profile",
		UserID:      user.ID,
		Name:        "Route User",
		OnboardedAt: &now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	subscription := &model.Subscription{
		ID:        "route-subscription",
		UserID:    user.ID,
		PlanID:    model.SubscriptionPlanFree,
		Status:    model.SubscriptionStatusActive,
		Provider:  model.ProviderNone,
		CreatedAt: now,
		UpdatedAt: now,
	}

	authIdentity := &model.AuthIdentity{
		ID:              "route-identity",
		UserID:          user.ID,
		Provider:        model.OAuthProviderGoogle,
		ProviderSubject: "route-subject",
		ProviderEmail:   user.Email,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := authRepo.ProvisionOAuthAccount(ctx, user, authIdentity, &repository.AccountProvisioning{Profile: profile, Subscription: subscription}); err != nil {
		tb.Fatalf("provision route user: %v", err)
	}

	sessionStart, err := authService.CreateSession(ctx, user.ID, identity.SessionRequestInfo{
		UserAgent: "route-test",
		IPAddress: "127.0.0.1",
	})
	if err != nil {
		tb.Fatalf("CreateSession() error = %v", err)
	}

	apiKeys := service.NewAPIKeyService(repository.NewAPIKeyRepository(database), []byte(strings.Repeat("p", 32)), cfg.APIKeyPrefix, time.Hour)

	application := &app.App{
		Cfg:                 cfg,
		DB:                  database,
		ClientIPResolver:    resolver,
		AuthCookies:         authCookies,
		AccessTokens:        accessTokens,
		IdentityService:     authService,
		UserService:         userService,
		ProfileService:      profileService,
		EmailService:        emailService,
		FileService:         fileService,
		SubscriptionService: subscriptionService,
		GoalService: service.NewGoalService(
			repository.NewGoalRepository(database, userRepo),
			repository.NewGoalEntryRepository(database),
			subscriptionService,
		),
		APIKeyService: apiKeys,
		APIKeyRateLimiters: middleware.APIKeyRateLimiters{
			PerKey:    routeAllowLimiter{},
			PerUser:   routeAllowLimiter{},
			FailedIP:  routeAllowLimiter{},
			FailedKey: routeAllowLimiter{},
		},
		BlogService:    service.NewBlogService(tb.TempDir()),
		DocsService:    service.NewDocsService(tb.TempDir()),
		LegalService:   service.NewLegalService(tb.TempDir()),
		SitemapService: service.NewSitemapService(cfg.AppURL),
	}

	return &authenticatedSecurityRouteFixture{
		handler:      routes.SetupRoutes(application),
		authCookies:  authCookies,
		sessionRepo:  sessionRepo,
		sessionStart: sessionStart,
		userRepo:     userRepo,
		authService:  authService,
		accessTokens: accessTokens,
		apiKeys:      apiKeys,
		database:     database,
		userID:       user.ID,
	}
}

func newRouteAccessTokens(tb testing.TB, issuer string) *authtoken.Service {
	tb.Helper()

	key, err := authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
	if err != nil {
		tb.Fatalf("GenerateKey() error = %v", err)
	}

	keys, err := authtoken.NewKeySet(key)
	if err != nil {
		tb.Fatalf("NewKeySet() error = %v", err)
	}

	accessTokens, err := authtoken.NewService(keys, issuer, 5*time.Minute)
	if err != nil {
		tb.Fatalf("NewService() error = %v", err)
	}

	return accessTokens
}

func (f *authenticatedSecurityRouteFixture) authenticatedJSONRequest(method, path, body string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	csrfToken := strings.Repeat("A", 43)

	request.Header.Set("Content-Type", api.JSONContentType)
	request.Header.Set("X-Csrf-Token", csrfToken)
	request.AddCookie(&http.Cookie{Name: f.authCookies.CSRFCookieName(), Value: csrfToken})
	request.AddCookie(&http.Cookie{Name: f.authCookies.AccessTokenCookieName(), Value: f.sessionStart.AccessToken.Value})

	return request
}

func setRouteUserPassword(t *testing.T, fixture *authenticatedSecurityRouteFixture, password string) {
	t.Helper()

	hash, err := fixture.authService.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword() error = %v", err)
	}

	user, err := fixture.userRepo.ByID(context.Background(), fixture.userID)
	if err != nil {
		t.Fatalf("ByID() error = %v", err)
	}

	user.PasswordHash = &hash
	if err := fixture.userRepo.Update(context.Background(), user); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
}

// undeliverableAddress has an account in no test but the one that gives it one, and
// no reset code reaches it.
const undeliverableAddress = "undeliverable@example.com"

var errUndeliverable = errors.New("mailbox unavailable")

type routeEmailService struct{ *email.DevEmailService }

func (s routeEmailService) SendPasswordResetCodeEmail(ctx context.Context, address, code string, expiry time.Duration) error {
	if address == undeliverableAddress {
		return errUndeliverable
	}

	return s.DevEmailService.SendPasswordResetCodeEmail(ctx, address, code, expiry) //nolint:wrapcheck // The template's own error.
}

type routeNoopStorage struct{}

var errRouteNoopStorageGetObject = errors.New("route noop storage get object not implemented")

func (routeNoopStorage) PutObject(context.Context, string, io.Reader, storage.PutObjectOptions) error {
	return nil
}

func (routeNoopStorage) GetObject(context.Context, string) (*storage.Object, error) {
	return nil, errRouteNoopStorageGetObject
}

func (routeNoopStorage) DeleteObject(context.Context, string) error {
	return nil
}

type routeAllowLimiter struct{}

func (routeAllowLimiter) Allow(context.Context, string) ratelimit.Result {
	return ratelimit.Result{
		Allowed:    true,
		Limit:      10,
		Remaining:  9,
		ResetAfter: time.Minute,
	}
}

type routePortalService struct {
	provider string
	userID   string
}

var (
	errUnexpectedRouteCheckout = errors.New("unexpected checkout call")
	errUnexpectedRouteWebhook  = errors.New("unexpected webhook call")
)

func (s *routePortalService) Subscription(context.Context, string) (*model.Subscription, error) {
	return &model.Subscription{Provider: model.ProviderStripe}, nil
}

func (s *routePortalService) DefaultName() string {
	return string(model.ProviderStripe)
}

func (s *routePortalService) CreateCheckoutURL(
	context.Context,
	string,
	string,
	model.SubscriptionPlanID,
	model.SubscriptionInterval,
	string,
) (string, error) {
	return "", errUnexpectedRouteCheckout
}

func (s *routePortalService) CustomerPortalURL(_ context.Context, providerName, userID string) (string, error) {
	s.provider = providerName
	s.userID = userID

	return "https://billing.example/portal", nil
}

func (s *routePortalService) HandleWebhook(context.Context, string, []byte, http.Header) error {
	return errUnexpectedRouteWebhook
}

func validRouteRawAPIKeyForTest() string {
	return routeRawAPIKey("ak000000000000000001")
}

// routeRawAPIKey is a well-formed key with a secret nobody was given.
func routeRawAPIKey(keyID string) string {
	secret := strings.Repeat("A", 52)
	checksumInput := strings.Join([]string{"gbp", keyID, secret}, "_")
	hash := sha256.Sum256([]byte(checksumInput))
	checksum := hex.EncodeToString(hash[:4])

	return strings.Join([]string{"gbp", keyID, secret, checksum}, "_")
}
