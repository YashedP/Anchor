package middleware_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/ratelimit"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/service"
)

const (
	middlewareTestUserID         = "user-1"
	middlewareTestDeniedIP       = "203.0.113.10"
	middlewareTestDeniedIPBucket = "ip:" + middlewareTestDeniedIP
	middlewareTestAPIKeyPrefix   = "gbp"
)

func TestAPIKeyAuthMiddlewareRejectsBearerOnKnownNonAPIKeyRoute(t *testing.T) {
	t.Parallel()

	routes := []struct {
		name   string
		method string
		path   string
	}{
		{name: "session", method: http.MethodGet, path: "/v1/session"},
		{name: "email challenge", method: http.MethodPost, path: "/v1/auth/email-challenges"},
		{name: "password auth", method: http.MethodPost, path: "/v1/auth/password"},
		{name: "email challenge verify", method: http.MethodPost, path: "/v1/auth/email-challenges/00000000-0000-4000-8000-000000000001/verify"},
		{name: "logout", method: http.MethodPost, path: "/v1/auth/logout"},
		{name: "onboarding", method: http.MethodPost, path: "/v1/auth/onboarding"},
		{name: "password reset challenge", method: http.MethodPost, path: "/v1/auth/password-reset/email-challenges"},
		{name: "password reset challenge verify", method: http.MethodPost, path: "/v1/auth/password-reset/email-challenges/00000000-0000-4000-8000-000000000001/verify"},
		{name: "reset password", method: http.MethodPost, path: "/v1/auth/reset-password"},
		{name: "profile name", method: http.MethodPatch, path: "/v1/profile/name"},
		{name: "email change challenge", method: http.MethodPost, path: "/v1/account/email-challenges"},
		{name: "email change challenge verify", method: http.MethodPost, path: "/v1/account/email-challenges/00000000-0000-4000-8000-000000000001/verify"},
		{name: "change password", method: http.MethodPost, path: "/v1/account/password"},
		{name: "set password", method: http.MethodPost, path: "/v1/account/password/set"},
		{name: "delete password", method: http.MethodDelete, path: "/v1/account/password"},
		{name: "sign in methods", method: http.MethodGet, path: "/v1/account/sign-in-methods"},
		{name: "oauth connect", method: http.MethodPost, path: "/v1/account/oauth/google/connect"},
		{name: "oauth disconnect", method: http.MethodDelete, path: "/v1/account/oauth/google"},
		{name: "account delete", method: http.MethodDelete, path: "/v1/account"},
		{name: "api key list", method: http.MethodGet, path: "/v1/account/api-keys"},
		{name: "api key create", method: http.MethodPost, path: "/v1/account/api-keys"},
		{name: "api key update", method: http.MethodPatch, path: "/v1/account/api-keys/4b7358f0-2b63-4b2c-9cf4-c108f3db69f5"},
		{name: "api key revoke", method: http.MethodDelete, path: "/v1/account/api-keys/4b7358f0-2b63-4b2c-9cf4-c108f3db69f5"},
		{name: "google oauth start", method: http.MethodGet, path: "/auth/google"},
		{name: "google oauth callback", method: http.MethodGet, path: "/auth/google/callback"},
		{name: "github oauth start", method: http.MethodGet, path: "/auth/github"},
		{name: "github oauth callback", method: http.MethodGet, path: "/auth/github/callback"},
		{name: "mobile response", method: http.MethodGet, path: "/v1/notification-responses/public-1"},
	}

	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()

			failedIP := &recordingLimiter{}
			failedKey := &recordingLimiter{}
			authenticateCalls := 0
			handlerCalled := false
			limiters := testAPIKeyRateLimiters()
			limiters.FailedIP = failedIP
			limiters.FailedKey = failedKey
			mw := middleware.APIKeyAuthMiddleware(
				fakeAPIKeyAuthenticator{calls: &authenticateCalls},
				middlewareTestAPIKeyPrefix,
				fakeClientIPResolver{ip: middlewareTestDeniedIP},
				limiters,
				testBearerRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				handlerCalled = true

				w.WriteHeader(http.StatusOK)
			}))

			request := httptest.NewRequestWithContext(context.Background(), route.method, route.path, nil)
			request.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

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

			if handlerCalled {
				t.Fatal("downstream handler was called for session-only Bearer request")
			}

			if authenticateCalls != 0 {
				t.Fatalf("Authenticate calls = %d, want 0 for route-policy rejection", authenticateCalls)
			}

			if got := failedIP.calls; len(got) != 0 {
				t.Fatalf("FailedIP calls = %#v, want none for known non-api-key route", got)
			}

			if got := failedKey.calls; len(got) != 0 {
				t.Fatalf("FailedKey calls = %#v, want none for known non-api-key route", got)
			}
		})
	}
}

func TestAPIKeyAuthMiddlewarePopulatesContext(t *testing.T) {
	t.Parallel()

	key := &model.APIKey{
		ID:      "key-1",
		UserID:  middlewareTestUserID,
		Actions: model.APIKeyActions{model.APIActionAccountRead},
	}
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{key: key},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: "127.0.0.1"},
		testAPIKeyRateLimiters(),
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind; got != model.CredentialKindAPIKey {
			t.Fatalf("Principal.Kind = %q, want %q", got, model.CredentialKindAPIKey)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject; got != middlewareTestUserID {
			t.Fatalf("UserID = %q, want user-1", got)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.Principal).Scopes; !model.APIActionAllows(got, model.APIActionAccountRead) {
			t.Fatalf("APIKeyActions = %#v, want account:read", got)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	request.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}
}

func TestAPIKeyAuthMiddlewareAllowsBearerOnAPIKeyCapableRoutes(t *testing.T) {
	t.Parallel()

	routes := []struct {
		name   string
		method string
		path   string
	}{
		{name: "me", method: http.MethodGet, path: "/v1/me"},
		{name: "settings read", method: http.MethodGet, path: "/v1/anchor-settings"},
		{name: "settings update", method: http.MethodPatch, path: "/v1/anchor-settings"},
		{name: "Pushover test", method: http.MethodPost, path: "/v1/anchor-settings/pushover-test"},
		{name: "automations list", method: http.MethodGet, path: "/v1/automations"},
		{name: "automation create", method: http.MethodPost, path: "/v1/automations"},
		{name: "automation detail", method: http.MethodGet, path: "/v1/automations/automation-1"},
		{name: "automation update", method: http.MethodPatch, path: "/v1/automations/automation-1"},
		{name: "automation delete", method: http.MethodDelete, path: "/v1/automations/automation-1"},
		{name: "automation duplicate", method: http.MethodPost, path: "/v1/automations/automation-1/duplicate"},
		{name: "automation trigger", method: http.MethodPost, path: "/v1/automations/automation-1/trigger"},
		{name: "notifications list", method: http.MethodGet, path: "/v1/notifications"},
		{name: "notification create", method: http.MethodPost, path: "/v1/notifications"},
		{name: "notification detail", method: http.MethodGet, path: "/v1/notifications/notification-1"},
		{name: "notification acknowledge", method: http.MethodPost, path: "/v1/notifications/notification-1/acknowledge"},
		{name: "notification complete", method: http.MethodPost, path: "/v1/notifications/notification-1/complete"},
		{name: "notification snooze", method: http.MethodPost, path: "/v1/notifications/notification-1/snooze"},
		{name: "notification skip", method: http.MethodPost, path: "/v1/notifications/notification-1/skip"},
		{name: "notification cancel", method: http.MethodPost, path: "/v1/notifications/notification-1/cancel"},
	}

	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()

			authenticateCalls := 0
			handlerCalled := false
			mw := middleware.APIKeyAuthMiddleware(
				fakeAPIKeyAuthenticator{
					key: &model.APIKey{
						ID:     "key-1",
						UserID: middlewareTestUserID,
						Actions: model.APIKeyActions{
							model.APIActionAccountRead,
							model.APIActionAnchorRead,
							model.APIActionAnchorManage,
							model.APIActionNotificationsCreate,
						},
					},
					calls: &authenticateCalls,
				},
				middlewareTestAPIKeyPrefix,
				fakeClientIPResolver{ip: "127.0.0.1"},
				testAPIKeyRateLimiters(),
				testBearerRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handlerCalled = true

				if got := ctxkeys.Get(r.Context(), ctxkeys.Principal).Kind; got != model.CredentialKindAPIKey {
					t.Fatalf("Principal.Kind = %q, want api_key", got)
				}

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), route.method, route.path, nil)
			request.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}

			if !handlerCalled {
				t.Fatal("downstream handler was not called")
			}

			if authenticateCalls != 1 {
				t.Fatalf("Authenticate calls = %d, want 1", authenticateCalls)
			}
		})
	}
}

func TestAPIKeyAuthMiddlewarePassesThroughBearerOnUnknownRoute(t *testing.T) {
	t.Parallel()

	failedIP := &recordingLimiter{}
	failedKey := &recordingLimiter{}
	authenticateCalls := 0
	handlerCalled := false
	limiters := testAPIKeyRateLimiters()
	limiters.FailedIP = failedIP
	limiters.FailedKey = failedKey
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{
			key:   &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionAccountRead}},
			calls: &authenticateCalls,
		},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: "127.0.0.1"},
		limiters,
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/does-not-exist", nil)
	request.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want downstream %d", response.Code, http.StatusNoContent)
	}

	if !handlerCalled {
		t.Fatal("downstream handler was not called for unknown Bearer route")
	}

	if authenticateCalls != 0 {
		t.Fatalf("Authenticate calls = %d, want 0 for unknown route", authenticateCalls)
	}

	if len(failedIP.calls) != 0 {
		t.Fatalf("FailedIP calls = %#v, want none for unknown route", failedIP.calls)
	}

	if len(failedKey.calls) != 0 {
		t.Fatalf("FailedKey calls = %#v, want none for unknown route", failedKey.calls)
	}
}

func TestAPIKeyAuthMiddlewarePassesThroughNonBearerAuthorization(t *testing.T) {
	t.Parallel()

	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{},
		testAPIKeyRateLimiters(),
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	request.Header.Set("Authorization", "Basic abc123")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}
}

func TestAPIKeyAuthMiddlewareDoesNotRateLimitMissingOrNonBearerAuthorization(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		authorization string
	}{
		{name: "missing"},
		{name: "non bearer", authorization: "Basic abc123"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			failedIP := &recordingLimiter{}
			failedKey := &recordingLimiter{}
			limiters := testAPIKeyRateLimiters()
			limiters.FailedIP = failedIP
			limiters.FailedKey = failedKey
			mw := middleware.APIKeyAuthMiddleware(
				fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
				middlewareTestAPIKeyPrefix,
				fakeClientIPResolver{},
				limiters,
				testBearerRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
			if test.authorization != "" {
				request.Header.Set("Authorization", test.authorization)
			}

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}

			if len(failedIP.calls) != 0 || len(failedKey.calls) != 0 {
				t.Fatalf("failed limiter calls = IP %#v Key %#v, want none", failedIP.calls, failedKey.calls)
			}
		})
	}
}

func TestAPIKeyAuthMiddlewareLimitsMalformedBearerByIP(t *testing.T) {
	t.Parallel()

	failedIP := &recordingLimiter{}
	limiters := testAPIKeyRateLimiters()
	limiters.FailedIP = failedIP
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: middlewareTestDeniedIP},
		limiters,
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	request.Header.Set("Authorization", "Bearer")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	if got := failedIP.calls; len(got) != 1 || got[0] != middlewareTestDeniedIPBucket {
		t.Fatalf("FailedIP calls = %#v, want ip bucket", got)
	}
}

func TestAPIKeyAuthMiddlewareLimitsDuplicateBearerByIPOnce(t *testing.T) {
	t.Parallel()

	failedIP := &recordingLimiter{}
	failedKey := &recordingLimiter{}
	limiters := testAPIKeyRateLimiters()
	limiters.FailedIP = failedIP
	limiters.FailedKey = failedKey
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: middlewareTestDeniedIP},
		limiters,
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	request.Header.Add("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))
	request.Header.Add("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000002"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	if got := failedIP.calls; len(got) != 1 || got[0] != middlewareTestDeniedIPBucket {
		t.Fatalf("FailedIP calls = %#v, want one ip bucket", got)
	}

	if len(failedKey.calls) != 0 {
		t.Fatalf("FailedKey calls = %#v, want none for duplicate bearer", failedKey.calls)
	}
}

func TestAPIKeyAuthMiddlewareLimitsInvalidParseableBearerByIPAndKey(t *testing.T) {
	t.Parallel()

	failedIP := &recordingLimiter{}
	failedKey := &recordingLimiter{}
	limiters := testAPIKeyRateLimiters()
	limiters.FailedIP = failedIP
	limiters.FailedKey = failedKey
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: middlewareTestDeniedIP},
		limiters,
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	request.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}

	if got := failedIP.calls; len(got) != 1 || got[0] != middlewareTestDeniedIPBucket {
		t.Fatalf("FailedIP calls = %#v, want ip bucket", got)
	}

	if got := failedKey.calls; len(got) != 1 || got[0] != "key:ak000000000000000001" {
		t.Fatalf("FailedKey calls = %#v, want key bucket", got)
	}
}

func TestAPIKeyAuthMiddlewareRotatingInvalidKeyIDsHitsIPLimit(t *testing.T) {
	t.Parallel()

	failedIP := &recordingLimiter{allowCount: 1}
	failedKey := &recordingLimiter{}
	limiters := testAPIKeyRateLimiters()
	limiters.FailedIP = failedIP
	limiters.FailedKey = failedKey
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: middlewareTestDeniedIP},
		limiters,
		testBearerRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	first := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	first.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

	firstResponse := httptest.NewRecorder()
	handler.ServeHTTP(firstResponse, first)

	if firstResponse.Code != http.StatusUnauthorized {
		t.Fatalf("first status = %d, want %d", firstResponse.Code, http.StatusUnauthorized)
	}

	second := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
	second.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000002"))

	secondResponse := httptest.NewRecorder()
	handler.ServeHTTP(secondResponse, second)

	if secondResponse.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want %d", secondResponse.Code, http.StatusTooManyRequests)
	}

	if got := failedIP.calls; len(got) != 2 {
		t.Fatalf("FailedIP call count = %d, want 2", len(got))
	}

	if got := failedKey.calls; len(got) != 1 {
		t.Fatalf("FailedKey call count = %d, want only first request before IP block", len(got))
	}
}

func TestAPIKeyAuthMiddlewareAuthenticatedRateLimitOrderAndHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		perKey           *recordingLimiter
		perUser          *recordingLimiter
		wantPerKeyCalls  int
		wantPerUserCalls int
	}{
		{
			name:             "per key denial stops before per user",
			perKey:           &recordingLimiter{denyAll: true},
			perUser:          &recordingLimiter{},
			wantPerKeyCalls:  1,
			wantPerUserCalls: 0,
		},
		{
			name:             "per user denial runs after per key",
			perKey:           &recordingLimiter{},
			perUser:          &recordingLimiter{denyAll: true},
			wantPerKeyCalls:  1,
			wantPerUserCalls: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			mw := middleware.APIKeyAuthMiddleware(
				fakeAPIKeyAuthenticator{key: &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionAccountRead}}},
				middlewareTestAPIKeyPrefix,
				fakeClientIPResolver{ip: "127.0.0.1"},
				middleware.APIKeyRateLimiters{
					PerKey:    test.perKey,
					PerUser:   test.perUser,
					FailedIP:  allowLimiter{},
					FailedKey: allowLimiter{},
				},
				testBearerRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/me", nil)
			request.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusTooManyRequests)
			}

			if got := len(test.perKey.calls); got != test.wantPerKeyCalls {
				t.Fatalf("PerKey calls = %d, want %d", got, test.wantPerKeyCalls)
			}

			if got := len(test.perUser.calls); got != test.wantPerUserCalls {
				t.Fatalf("PerUser calls = %d, want %d", got, test.wantPerUserCalls)
			}

			if response.Header().Get("Retry-After") == "" {
				t.Fatal("missing Retry-After header")
			}

			if response.Header().Get("Ratelimit-Limit") == "" || response.Header().Get("Ratelimit-Reset") == "" {
				t.Fatalf("missing rate limit headers: %#v", response.Header())
			}
		})
	}
}

func TestAPIKeyAuthMiddlewareCSRFBypassRequiresVerifiedAPIKey(t *testing.T) {
	t.Parallel()

	validKey := &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionNotificationsCreate}}
	tests := []struct {
		name          string
		verifier      fakeAPIKeyAuthenticator
		authHeader    string
		ctx           func() context.Context
		withCSRFToken bool
		wantStatus    int
		wantCalled    bool
	}{
		{
			name:       "valid api key bypasses csrf",
			verifier:   fakeAPIKeyAuthenticator{key: validKey},
			authHeader: "Bearer " + validRawAPIKeyForTest("ak000000000000000001"),
			ctx:        context.Background,
			wantStatus: http.StatusNoContent,
			wantCalled: true,
		},
		{
			name:       "missing auth does not bypass csrf",
			ctx:        context.Background,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "non bearer does not bypass csrf",
			authHeader: "Basic abc123",
			ctx:        context.Background,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "malformed bearer fails before csrf",
			authHeader: "Bearer",
			ctx:        context.Background,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid bearer fails before csrf",
			verifier:   fakeAPIKeyAuthenticator{err: service.ErrAPIKeyInvalid},
			authHeader: "Bearer " + validRawAPIKeyForTest("ak000000000000000001"),
			ctx:        context.Background,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "browser session without csrf rejected",
			ctx:        sessionAuthContext,
			wantStatus: http.StatusForbidden,
		},
		{
			name:          "browser session with csrf accepted",
			ctx:           sessionAuthContext,
			withCSRFToken: true,
			wantStatus:    http.StatusNoContent,
			wantCalled:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			called := false
			authCookies := httpcookie.NewAuthCookies(&config.Config{})
			handler := middleware.Chain(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					called = true

					w.WriteHeader(http.StatusNoContent)
				}),
				middleware.APIKeyAuthMiddleware(
					test.verifier,
					middlewareTestAPIKeyPrefix,
					fakeClientIPResolver{ip: "127.0.0.1"},
					testAPIKeyRateLimiters(),
					testBearerRoutePolicy(),
				),
				middleware.CSRFProtection(fakeClientIPResolver{ip: "127.0.0.1"}, authCookies),
			)

			request := httptest.NewRequestWithContext(test.ctx(), http.MethodPost, "/v1/automations/automation-1/trigger", nil)
			if test.authHeader != "" {
				request.Header.Set("Authorization", test.authHeader)
			}

			if test.withCSRFToken {
				token := strings.Repeat("a", 43)
				request.AddCookie(&http.Cookie{Name: authCookies.CSRFCookieName(), Value: token})
				request.Header.Set("X-Csrf-Token", token)
			}

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if called != test.wantCalled {
				t.Fatalf("handler called = %t, want %t", called, test.wantCalled)
			}
		})
	}
}

func TestRequireBearerScopeRejectsInsufficientAPIKeyScope(t *testing.T) {
	t.Parallel()

	handler := middleware.RequireBearerScope(model.APIActionNotificationsCreate, func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusNoContent)

		return nil
	})

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Kind:   model.CredentialKindAPIKey,
		Scopes: model.APIKeyActions{model.APIActionAccountRead},
	})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/automations/automation-1/trigger", nil).WithContext(ctx)
	response := httptest.NewRecorder()

	err := handler(response, request)
	if err == nil {
		t.Fatal("middleware.RequireBearerScope() error = nil, want insufficient scope")
	}

	if response.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("missing WWW-Authenticate header")
	}
}

func TestRequireBearerScopeActionBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		actions        model.APIKeyActions
		requiredAction model.APIAction
		wantAllowed    bool
	}{
		{
			name:           "notification creation cannot read account",
			actions:        model.APIKeyActions{model.APIActionNotificationsCreate},
			requiredAction: model.APIActionAccountRead,
		},
		{
			name:           "account read cannot create notifications",
			actions:        model.APIKeyActions{model.APIActionAccountRead},
			requiredAction: model.APIActionNotificationsCreate,
		},
		{
			name:           "account read can read account",
			actions:        model.APIKeyActions{model.APIActionAccountRead},
			requiredAction: model.APIActionAccountRead,
			wantAllowed:    true,
		},
		{
			name:           "notification creation can create notifications",
			actions:        model.APIKeyActions{model.APIActionNotificationsCreate},
			requiredAction: model.APIActionNotificationsCreate,
			wantAllowed:    true,
		},
		{
			name:           "anchor read cannot manage product",
			actions:        model.APIKeyActions{model.APIActionAnchorRead},
			requiredAction: model.APIActionAnchorManage,
		},
		{
			name:           "anchor manage cannot read product",
			actions:        model.APIKeyActions{model.APIActionAnchorManage},
			requiredAction: model.APIActionAnchorRead,
		},
		{
			name:           "anchor read can read product",
			actions:        model.APIKeyActions{model.APIActionAnchorRead},
			requiredAction: model.APIActionAnchorRead,
			wantAllowed:    true,
		},
		{
			name:           "anchor manage can manage product",
			actions:        model.APIKeyActions{model.APIActionAnchorManage},
			requiredAction: model.APIActionAnchorManage,
			wantAllowed:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			called := false
			handler := middleware.RequireBearerScope(test.requiredAction, func(w http.ResponseWriter, _ *http.Request) error {
				called = true

				w.WriteHeader(http.StatusNoContent)

				return nil
			})

			ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
				Kind:   model.CredentialKindAPIKey,
				Scopes: test.actions,
			})
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/me", nil)
			response := httptest.NewRecorder()

			err := handler(response, request)
			if test.wantAllowed {
				if err != nil {
					t.Fatalf("RequireBearerScope() error = %v, want nil", err)
				}

				if !called || response.Code != http.StatusNoContent {
					t.Fatalf("allowed request called/status = %t/%d, want true/%d", called, response.Code, http.StatusNoContent)
				}

				return
			}

			if err == nil {
				t.Fatal("RequireBearerScope() error = nil, want insufficient scope")
			}

			if called {
				t.Fatal("handler called for insufficient action")
			}
		})
	}
}

type fakeAPIKeyAuthenticator struct {
	key   *model.APIKey
	err   error
	calls *int
}

func (v fakeAPIKeyAuthenticator) Authenticate(_ context.Context, _ service.APIKeyAuthenticationInput) (*model.APIKey, error) {
	if v.calls != nil {
		*v.calls++
	}

	if v.err != nil {
		return nil, v.err
	}

	if v.key == nil {
		return nil, service.ErrAPIKeyInvalid
	}

	return v.key, nil
}

type fakeClientIPResolver struct {
	ip string
}

func (r fakeClientIPResolver) Resolve(_ *http.Request) string {
	if r.ip != "" {
		return r.ip
	}

	return "127.0.0.1"
}

type allowLimiter struct{}

func (allowLimiter) Allow(_ context.Context, _ string) ratelimit.Result {
	return ratelimit.Result{
		Allowed:    true,
		Limit:      10,
		Remaining:  9,
		ResetAfter: time.Minute,
	}
}

func testAPIKeyRateLimiters() middleware.APIKeyRateLimiters {
	return middleware.APIKeyRateLimiters{
		PerKey:    allowLimiter{},
		PerUser:   allowLimiter{},
		FailedIP:  allowLimiter{},
		FailedKey: allowLimiter{},
	}
}

type recordingLimiter struct {
	calls      []string
	allowCount int
	denyAll    bool
}

func (l *recordingLimiter) Allow(_ context.Context, key string) ratelimit.Result {
	l.calls = append(l.calls, key)
	allowed := !l.denyAll && (l.allowCount == 0 || len(l.calls) <= l.allowCount)

	return ratelimit.Result{
		Allowed:    allowed,
		Limit:      max(1, l.allowCount),
		Remaining:  0,
		ResetAfter: time.Minute,
	}
}

func validRawAPIKeyForTest(keyID string) string {
	secret := strings.Repeat("A", 52)
	checksumInput := strings.Join([]string{middlewareTestAPIKeyPrefix, keyID, secret}, "_")
	hash := sha256.Sum256([]byte(checksumInput))
	checksum := hex.EncodeToString(hash[:4])

	return strings.Join([]string{middlewareTestAPIKeyPrefix, keyID, secret, checksum}, "_")
}

func sessionAuthContext() context.Context {
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject:   middlewareTestUserID,
		Kind:      model.CredentialKindSession,
		SessionID: "session-1",
	})

	return ctx
}

func testBearerRoutePolicy() *routes.Router {
	router := routes.NewRouter()
	handler := func(http.ResponseWriter, *http.Request) error {
		return nil
	}

	router.HandleFunc("GET /v1/session", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/email-challenges", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/email-challenges/{id}/verify", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/logout", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/onboarding", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/password-reset/email-challenges", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/password-reset/email-challenges/{id}/verify", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/auth/reset-password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("PATCH /v1/profile/name", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/account/email-challenges", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/account/email-challenges/{id}/verify", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/account/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/account/password/set", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /v1/account/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /v1/account/sign-in-methods", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/account/oauth/{provider}/connect", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /v1/account/oauth/{provider}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /v1/account", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /v1/account/api-keys", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /v1/account/api-keys", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("PATCH /v1/account/api-keys/{id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /v1/account/api-keys/{id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/google", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/google/callback", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/github", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/github/callback", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /v1/notification-responses/{notification_public_id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleBearer("GET /v1/me", model.APIActionAccountRead, handler, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/anchor-settings", model.APIActionAnchorRead, handler, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/anchor-settings", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/anchor-settings/pushover-test", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/automations", model.APIActionAnchorRead, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/automations/{automation_id}", model.APIActionAnchorRead, handler, middleware.RequireAPIAuth)
	router.HandleBearer("PATCH /v1/automations/{automation_id}", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("DELETE /v1/automations/{automation_id}", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/{automation_id}/duplicate", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/automations/{automation_id}/trigger", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/notifications", model.APIActionAnchorRead, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications", model.APIActionNotificationsCreate, handler, middleware.RequireAPIAuth)
	router.HandleBearer("GET /v1/notifications/{notification_id}", model.APIActionAnchorRead, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/acknowledge", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/complete", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/snooze", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/skip", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)
	router.HandleBearer("POST /v1/notifications/{notification_id}/cancel", model.APIActionAnchorManage, handler, middleware.RequireAPIAuth)

	return router
}
