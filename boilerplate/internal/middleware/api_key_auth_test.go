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

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/ratelimit"
	"github.com/YashedP/go-boilerplate/internal/routes"
	"github.com/YashedP/go-boilerplate/internal/service"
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
		{name: "session", method: http.MethodGet, path: "/api/v1/session"},
		{name: "magic link", method: http.MethodPost, path: "/api/v1/auth/magic-link"},
		{name: "password auth", method: http.MethodPost, path: "/api/v1/auth/password"},
		{name: "login attempt", method: http.MethodGet, path: "/api/v1/auth/login-attempts/login-1"},
		{name: "login attempt complete", method: http.MethodPost, path: "/api/v1/auth/login-attempts/login-1/complete"},
		{name: "recent auth login attempt", method: http.MethodGet, path: "/api/v1/auth/recent/login-attempts/login-1"},
		{name: "recent auth login attempt complete", method: http.MethodPost, path: "/api/v1/auth/recent/login-attempts/login-1/complete"},
		{name: "logout", method: http.MethodPost, path: "/api/v1/auth/logout"},
		{name: "onboarding", method: http.MethodPost, path: "/api/v1/auth/onboarding"},
		{name: "forgot password", method: http.MethodPost, path: "/api/v1/auth/forgot-password"},
		{name: "reset password", method: http.MethodPost, path: "/api/v1/auth/reset-password"},
		{name: "profile name", method: http.MethodPatch, path: "/api/v1/profile/name"},
		{name: "change email", method: http.MethodPatch, path: "/api/v1/account/email"},
		{name: "change password", method: http.MethodPost, path: "/api/v1/account/password"},
		{name: "set password", method: http.MethodPost, path: "/api/v1/account/password/set"},
		{name: "delete password", method: http.MethodDelete, path: "/api/v1/account/password"},
		{name: "sign in methods", method: http.MethodGet, path: "/api/v1/account/sign-in-methods"},
		{name: "oauth connect", method: http.MethodPost, path: "/api/v1/account/oauth/google/connect"},
		{name: "oauth disconnect", method: http.MethodDelete, path: "/api/v1/account/oauth/google"},
		{name: "avatar read", method: http.MethodGet, path: "/api/v1/account/avatar"},
		{name: "avatar upload", method: http.MethodPost, path: "/api/v1/account/avatar"},
		{name: "avatar delete", method: http.MethodDelete, path: "/api/v1/account/avatar"},
		{name: "account delete", method: http.MethodDelete, path: "/api/v1/account"},
		{name: "api key list", method: http.MethodGet, path: "/api/v1/account/api-keys"},
		{name: "api key create", method: http.MethodPost, path: "/api/v1/account/api-keys"},
		{name: "api key update", method: http.MethodPatch, path: "/api/v1/account/api-keys/4b7358f0-2b63-4b2c-9cf4-c108f3db69f5"},
		{name: "api key revoke", method: http.MethodDelete, path: "/api/v1/account/api-keys/4b7358f0-2b63-4b2c-9cf4-c108f3db69f5"},
		{name: "checkout", method: http.MethodPost, path: "/api/v1/billing/checkout"},
		{name: "billing portal", method: http.MethodGet, path: "/api/v1/billing/portal"},
		{name: "google oauth start", method: http.MethodGet, path: "/auth/google"},
		{name: "google oauth callback", method: http.MethodGet, path: "/auth/google/callback"},
		{name: "github oauth start", method: http.MethodGet, path: "/auth/github"},
		{name: "github oauth callback", method: http.MethodGet, path: "/auth/github/callback"},
		{name: "magic link token verification", method: http.MethodGet, path: "/auth/magic-link/token-1"},
		{name: "forgot password token verification", method: http.MethodGet, path: "/auth/forgot-password/token-1"},
		{name: "email change token verification", method: http.MethodGet, path: "/auth/verify-email-change/token-1"},
		{name: "public content", method: http.MethodGet, path: "/api/v1/content/blog/posts"},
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
				testAPIKeyRoutePolicy(),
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
		Actions: model.APIKeyActions{model.APIActionGoalsRead},
	}
	mw := middleware.APIKeyAuthMiddleware(
		fakeAPIKeyAuthenticator{key: key},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: "127.0.0.1"},
		testAPIKeyRateLimiters(),
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := ctxkeys.Get(r.Context(), ctxkeys.AuthKind); got != model.AuthKindAPIKey {
			t.Fatalf("AuthKind = %q, want %q", got, model.AuthKindAPIKey)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.UserID); got != middlewareTestUserID {
			t.Fatalf("UserID = %q, want user-1", got)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.APIKeyActions); !model.APIActionAllows(got, model.APIActionGoalsRead) {
			t.Fatalf("APIKeyActions = %#v, want goals:read", got)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
		{name: "me", method: http.MethodGet, path: "/api/v1/me"},
		{name: "billing subscription", method: http.MethodGet, path: "/api/v1/billing/subscription"},
		{name: "goals list", method: http.MethodGet, path: "/api/v1/goals"},
		{name: "goals create", method: http.MethodPost, path: "/api/v1/goals"},
		{name: "goal read", method: http.MethodGet, path: "/api/v1/goals/goal-1"},
		{name: "goal update", method: http.MethodPatch, path: "/api/v1/goals/goal-1"},
		{name: "goal delete", method: http.MethodDelete, path: "/api/v1/goals/goal-1"},
		{name: "goal entry complete", method: http.MethodPost, path: "/api/v1/goals/goal-1/entries/1/complete"},
		{name: "goal entry update", method: http.MethodPatch, path: "/api/v1/goals/goal-1/entries/1"},
		{name: "goal entry delete", method: http.MethodDelete, path: "/api/v1/goals/goal-1/entries/1"},
	}

	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()

			authenticateCalls := 0
			handlerCalled := false
			mw := middleware.APIKeyAuthMiddleware(
				fakeAPIKeyAuthenticator{
					key:   &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionGoalsWrite}},
					calls: &authenticateCalls,
				},
				middlewareTestAPIKeyPrefix,
				fakeClientIPResolver{ip: "127.0.0.1"},
				testAPIKeyRateLimiters(),
				testAPIKeyRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handlerCalled = true

				if got := ctxkeys.Get(r.Context(), ctxkeys.AuthKind); got != model.AuthKindAPIKey {
					t.Fatalf("AuthKind = %q, want api_key", got)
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
			key:   &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionGoalsRead}},
			calls: &authenticateCalls,
		},
		middlewareTestAPIKeyPrefix,
		fakeClientIPResolver{ip: "127.0.0.1"},
		limiters,
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/does-not-exist", nil)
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
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
				testAPIKeyRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
		testAPIKeyRoutePolicy(),
	)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	first := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
	first.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))

	firstResponse := httptest.NewRecorder()
	handler.ServeHTTP(firstResponse, first)

	if firstResponse.Code != http.StatusUnauthorized {
		t.Fatalf("first status = %d, want %d", firstResponse.Code, http.StatusUnauthorized)
	}

	second := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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
				fakeAPIKeyAuthenticator{key: &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionGoalsRead}}},
				middlewareTestAPIKeyPrefix,
				fakeClientIPResolver{ip: "127.0.0.1"},
				middleware.APIKeyRateLimiters{
					PerKey:    test.perKey,
					PerUser:   test.perUser,
					FailedIP:  allowLimiter{},
					FailedKey: allowLimiter{},
				},
				testAPIKeyRoutePolicy(),
			)
			handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/goals", nil)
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

	validKey := &model.APIKey{ID: "key-1", UserID: middlewareTestUserID, Actions: model.APIKeyActions{model.APIActionGoalsWrite}}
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
					testAPIKeyRoutePolicy(),
				),
				middleware.CSRFProtection(fakeClientIPResolver{ip: "127.0.0.1"}, authCookies),
			)

			request := httptest.NewRequestWithContext(test.ctx(), http.MethodPost, "/api/v1/goals", nil)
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

func TestRequireAPIAccessRejectsInsufficientAPIKeyScope(t *testing.T) {
	t.Parallel()

	handler := middleware.RequireAPIAccess(model.APIActionGoalsWrite, func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusNoContent)

		return nil
	})

	ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindAPIKey)
	ctx = ctxkeys.Set(ctx, ctxkeys.APIKeyActions, model.APIKeyActions{model.APIActionGoalsRead})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/goals", nil).WithContext(ctx)
	response := httptest.NewRecorder()

	err := handler(response, request)
	if err == nil {
		t.Fatal("middleware.RequireAPIAccess() error = nil, want insufficient scope")
	}

	if response.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("missing WWW-Authenticate header")
	}
}

func TestRequireAPIAccessActionBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		actions        model.APIKeyActions
		requiredAction model.APIAction
		wantAllowed    bool
	}{
		{
			name:           "goals write can read goals",
			actions:        model.APIKeyActions{model.APIActionGoalsWrite},
			requiredAction: model.APIActionGoalsRead,
			wantAllowed:    true,
		},
		{
			name:           "goals read cannot write goals",
			actions:        model.APIKeyActions{model.APIActionGoalsRead},
			requiredAction: model.APIActionGoalsWrite,
		},
		{
			name:           "account read cannot read billing subscription",
			actions:        model.APIKeyActions{model.APIActionAccountRead},
			requiredAction: model.APIActionBillingSubscriptionRead,
		},
		{
			name:           "billing subscription read cannot read account",
			actions:        model.APIKeyActions{model.APIActionBillingSubscriptionRead},
			requiredAction: model.APIActionAccountRead,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			called := false
			handler := middleware.RequireAPIAccess(test.requiredAction, func(w http.ResponseWriter, _ *http.Request) error {
				called = true

				w.WriteHeader(http.StatusNoContent)

				return nil
			})

			ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindAPIKey)
			ctx = ctxkeys.Set(ctx, ctxkeys.APIKeyActions, test.actions)
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/goals", nil)
			response := httptest.NewRecorder()

			err := handler(response, request)
			if test.wantAllowed {
				if err != nil {
					t.Fatalf("RequireAPIAccess() error = %v, want nil", err)
				}

				if !called || response.Code != http.StatusNoContent {
					t.Fatalf("allowed request called/status = %t/%d, want true/%d", called, response.Code, http.StatusNoContent)
				}

				return
			}

			if err == nil {
				t.Fatal("RequireAPIAccess() error = nil, want insufficient scope")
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
	ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindSession)
	ctx = ctxkeys.Set(ctx, ctxkeys.SessionID, "session-1")
	ctx = ctxkeys.Set(ctx, ctxkeys.UserID, middlewareTestUserID)

	return ctx
}

func testAPIKeyRoutePolicy() *routes.Router {
	router := routes.NewRouter()
	handler := func(http.ResponseWriter, *http.Request) error {
		return nil
	}

	router.HandleFunc("GET /api/v1/session", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/magic-link", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/auth/login-attempts/{id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/login-attempts/{id}/complete", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/auth/recent/login-attempts/{id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/recent/login-attempts/{id}/complete", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/logout", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/onboarding", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/forgot-password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/auth/reset-password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("PATCH /api/v1/profile/name", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("PATCH /api/v1/account/email", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/account/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/account/password/set", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /api/v1/account/password", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/account/sign-in-methods", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/account/oauth/{provider}/connect", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /api/v1/account/oauth/{provider}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/account/avatar", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/account/avatar", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /api/v1/account/avatar", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /api/v1/account", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/account/api-keys", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/account/api-keys", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("PATCH /api/v1/account/api-keys/{id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("DELETE /api/v1/account/api-keys/{id}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("POST /api/v1/billing/checkout", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/billing/portal", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/google", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/google/callback", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/github", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/github/callback", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/magic-link/{token}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/forgot-password/{token}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /auth/verify-email-change/{token}", func(http.ResponseWriter, *http.Request) {})
	router.HandleFunc("GET /api/v1/content/blog/posts", func(http.ResponseWriter, *http.Request) {})
	router.HandleAPIKey("GET /api/v1/me", model.APIActionAccountRead, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /api/v1/billing/subscription", model.APIActionBillingSubscriptionRead, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /api/v1/goals", model.APIActionGoalsRead, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /api/v1/goals", model.APIActionGoalsWrite, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("GET /api/v1/goals/{id}", model.APIActionGoalsRead, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("PATCH /api/v1/goals/{id}", model.APIActionGoalsWrite, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("DELETE /api/v1/goals/{id}", model.APIActionGoalsWrite, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("POST /api/v1/goals/{id}/entries/{step}/complete", model.APIActionGoalsWrite, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("PATCH /api/v1/goals/{id}/entries/{step}", model.APIActionGoalsWrite, handler, middleware.RequireAPIAuth)
	router.HandleAPIKey("DELETE /api/v1/goals/{id}/entries/{step}", model.APIActionGoalsWrite, handler, middleware.RequireAPIAuth)

	return router
}
