package middleware_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
)

func TestAuthMiddlewareDoesNotOverwriteAPIKeyContext(t *testing.T) {
	t.Parallel()

	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	tokens := newMiddlewareAccessTokens(t)
	verifier := &countingVerifier{next: tokens}
	handler := middleware.AuthMiddleware(
		verifier,
		authCookies,
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
		if principal.Kind != model.CredentialKindAPIKey || principal.SessionID != "" || principal.Subject != "api-user" {
			t.Fatalf("Principal = %#v, want the API-key principal unchanged", principal)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject: "api-user",
		Kind:    model.CredentialKindAPIKey,
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/automations", nil)
	request.AddCookie(&http.Cookie{Name: authCookies.AccessTokenCookieName(), Value: issueMiddlewareToken(t, tokens)})

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if verifier.calls != 0 {
		t.Fatalf("Verify calls = %d, want 0", verifier.calls)
	}
}

// Hypothesis: the access-token path needs storage. AuthMiddleware depends on a
// signature verifier alone, so this test also proves no database is reachable.
func TestAuthMiddlewarePopulatesSessionPrincipalFromAccessToken(t *testing.T) {
	t.Parallel()

	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	tokens := newMiddlewareAccessTokens(t)
	handler := middleware.AuthMiddleware(
		tokens,
		authCookies,
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := ctxkeys.Get(r.Context(), ctxkeys.Principal)
		if principal.Kind != model.CredentialKindSession || principal.SessionID != "session-1" || principal.Subject != "user-1" {
			t.Fatalf("Principal = %#v, want session principal for user-1/session-1", principal)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/goals", nil)
	request.AddCookie(&http.Cookie{Name: authCookies.AccessTokenCookieName(), Value: issueMiddlewareToken(t, tokens)})

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("Set-Cookie = %#v, want none for a valid access token", cookies)
	}
}

func TestAuthMiddlewarePassesThroughMissingAccessTokenUnauthenticated(t *testing.T) {
	t.Parallel()

	verifier := &countingVerifier{next: newMiddlewareAccessTokens(t)}
	handler := middleware.AuthMiddleware(
		verifier,
		httpcookie.NewAuthCookies(&config.Config{}),
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := ctxkeys.Get(r.Context(), ctxkeys.Principal); got.Authenticated() {
			t.Fatalf("Principal = %#v, want anonymous", got)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil))

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if verifier.calls != 0 {
		t.Fatalf("Verify calls = %d, want 0", verifier.calls)
	}
}

// Hypothesis: a rejected access token, or a JWT in the Authorization header or
// the refresh cookie, authenticates the request.
func TestAuthMiddlewareRejectsInvalidAndMisplacedTokens(t *testing.T) {
	t.Parallel()

	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	tokens := newMiddlewareAccessTokens(t)
	foreignTokens := newMiddlewareAccessTokens(t)
	valid := issueMiddlewareToken(t, tokens)

	tests := []struct {
		name    string
		prepare func(*http.Request)
	}{
		{name: "garbage access token", prepare: func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: authCookies.AccessTokenCookieName(), Value: "not-a-jwt"})
		}},
		{name: "token from another issuer key", prepare: func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: authCookies.AccessTokenCookieName(), Value: issueMiddlewareToken(t, foreignTokens)})
		}},
		{name: "valid token in the authorization header", prepare: func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+valid)
		}},
		{name: "valid token in the refresh cookie", prepare: func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: authCookies.RefreshTokenCookieName(), Value: valid})
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			handler := middleware.AuthMiddleware(tokens, authCookies)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := ctxkeys.Get(r.Context(), ctxkeys.Principal); got.Authenticated() {
					t.Fatalf("Principal = %#v, want anonymous", got)
				}

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
			test.prepare(request)

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}

			if cookies := response.Result().Cookies(); len(cookies) != 0 {
				t.Fatalf("Set-Cookie = %#v, want none", cookies)
			}
		})
	}
}

func TestIsAPIRequestRecognizesOnlyVersionedAPIPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "versioned API path", path: "/v1/session", want: true},
		{name: "nested versioned API path", path: "/v1/automations/automation-1", want: true},
		{name: "version prefix lookalike", path: "/v10/session"},
		{name: "removed API prefix", path: "/api/v1/session"},
		{name: "browser route", path: "/auth/google"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, test.path, nil)
			if got := middleware.IsAPIRequest(request); got != test.want {
				t.Fatalf("IsAPIRequest(%q) = %t, want %t", test.path, got, test.want)
			}
		})
	}
}

func TestRequireAPISessionAuth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		ctx        func() context.Context
		wantStatus int
		wantCalled bool
	}{
		{name: "missing auth", ctx: context.Background, wantStatus: http.StatusUnauthorized},
		{name: "api key auth rejected", ctx: apiKeyAuthContext, wantStatus: http.StatusUnauthorized},
		{name: "session auth accepted", ctx: sessionAuthContext, wantStatus: http.StatusNoContent, wantCalled: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			called := false
			handler := api.Handle(middleware.RequireAPISessionAuth(func(w http.ResponseWriter, _ *http.Request) error {
				called = true

				w.WriteHeader(http.StatusNoContent)

				return nil
			}))
			request := httptest.NewRequestWithContext(test.ctx(), http.MethodPost, "/v1/account/password", nil)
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

func TestAPIAuthGuardsSetPrivateResponseCachePolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		ctx                func() context.Context
		guard              func(api.HandlerFunc) api.HandlerFunc
		existingVary       string
		wantStatus         int
		wantCredentialVary string
		wantPrivate        bool
	}{
		{
			name:               "session through general auth",
			ctx:                sessionAuthContext,
			guard:              middleware.RequireAPIAuth,
			existingVary:       "Cookie",
			wantStatus:         http.StatusNoContent,
			wantCredentialVary: "Cookie",
			wantPrivate:        true,
		},
		{
			name:               "api key through general auth",
			ctx:                apiKeyAuthContext,
			guard:              middleware.RequireAPIAuth,
			wantStatus:         http.StatusNoContent,
			wantCredentialVary: "Authorization",
			wantPrivate:        true,
		},
		{
			name:               "session through session auth",
			ctx:                sessionAuthContext,
			guard:              middleware.RequireAPISessionAuth,
			wantStatus:         http.StatusNoContent,
			wantCredentialVary: "Cookie",
			wantPrivate:        true,
		},
		{
			name:       "unauthenticated rejection",
			ctx:        context.Background,
			guard:      middleware.RequireAPIAuth,
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			handler := api.Handle(test.guard(func(w http.ResponseWriter, _ *http.Request) error {
				w.WriteHeader(http.StatusNoContent)

				return nil
			}))
			request := httptest.NewRequestWithContext(test.ctx(), http.MethodGet, "/v1/private", nil)
			response := httptest.NewRecorder()
			response.Header().Add("Vary", "Origin")

			if test.existingVary != "" {
				response.Header().Add("Vary", test.existingVary)
			}

			handler.ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if test.wantPrivate {
				if got := response.Header().Get("Cache-Control"); got != "private, no-store" {
					t.Fatalf("Cache-Control = %q, want private, no-store", got)
				}

				if got := response.Header().Get("Pragma"); got != "no-cache" {
					t.Fatalf("Pragma = %q, want no-cache", got)
				}
			} else if got := response.Header().Get("Cache-Control"); got != "" {
				t.Fatalf("Cache-Control = %q, want empty", got)
			}

			vary := strings.Join(response.Header().Values("Vary"), ",")
			if !strings.Contains(vary, "Origin") {
				t.Fatalf("Vary = %q, want preserved Origin", vary)
			}

			if test.wantCredentialVary != "" && strings.Count(vary, test.wantCredentialVary) != 1 {
				t.Fatalf("Vary = %q, want one %s", vary, test.wantCredentialVary)
			}
		})
	}
}

func TestRequireAPIRecentAuth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		ctx                func() context.Context
		recentAuthErr      error
		wantStatus         int
		wantCalled         bool
		wantRecentCalls    int
		wantRecentSession  string
		wantClearedCookies bool
	}{
		{name: "missing session rejected", ctx: context.Background, wantStatus: http.StatusUnauthorized},
		{name: "api key auth rejected", ctx: apiKeyAuthContext, wantStatus: http.StatusUnauthorized},
		{name: "recent auth required", ctx: sessionAuthContext, recentAuthErr: identity.ErrRecentAuthRequired, wantStatus: http.StatusForbidden, wantRecentCalls: 1, wantRecentSession: "session-1"},
		{name: "deleted session is unauthenticated", ctx: sessionAuthContext, recentAuthErr: identity.ErrSessionNotActive, wantStatus: http.StatusUnauthorized, wantRecentCalls: 1, wantRecentSession: "session-1", wantClearedCookies: true},
		{name: "session with recent auth accepted", ctx: sessionAuthContext, wantStatus: http.StatusNoContent, wantCalled: true, wantRecentCalls: 1, wantRecentSession: "session-1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recentAuth := &recentAuthServiceStub{err: test.recentAuthErr}
			called := false
			authCookies := httpcookie.NewAuthCookies(&config.Config{})
			handler := api.Handle(middleware.RequireAPIRecentAuth(recentAuth, authCookies, func(w http.ResponseWriter, r *http.Request) error {
				called = true

				if got := ctxkeys.Get(r.Context(), ctxkeys.RecentAuthVerified); !got {
					t.Fatalf("RecentAuthVerified = %t, want true", got)
				}

				w.WriteHeader(http.StatusNoContent)

				return nil
			}))
			request := httptest.NewRequestWithContext(test.ctx(), http.MethodPost, "/v1/account/password/set", nil)
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if called != test.wantCalled {
				t.Fatalf("handler called = %t, want %t", called, test.wantCalled)
			}

			if len(recentAuth.sessions) != test.wantRecentCalls {
				t.Fatalf("recent auth calls = %d, want %d", len(recentAuth.sessions), test.wantRecentCalls)
			}

			if test.wantRecentSession != "" && recentAuth.sessions[0] != test.wantRecentSession {
				t.Fatalf("recent auth session = %q, want %q", recentAuth.sessions[0], test.wantRecentSession)
			}

			if got := len(response.Result().Cookies()); test.wantClearedCookies != (got == 2) {
				t.Fatalf("Set-Cookie count = %d, want auth cookies cleared = %t", got, test.wantClearedCookies)
			}
		})
	}
}

// Hypothesis: a valid access token for a deleted user or session turns an
// ordinary route's failure into a 500 instead of a clean 401.
var errHandlerFailed = errors.New("foreign key constraint failed")

func TestEndedSessionGuard(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		ctx           func() context.Context
		handlerErr    error
		sessionErr    error
		wantStatus    int
		wantCode      string
		wantReads     int
		wantClearings int
	}{
		{name: "success never reads the session", ctx: sessionAuthContext, wantStatus: http.StatusNoContent},
		{name: "problem errors pass through without a read", ctx: sessionAuthContext, handlerErr: api.Forbidden("forbidden", "no"), wantStatus: http.StatusForbidden, wantCode: "forbidden"},
		{name: "failure for an ended session becomes 401", ctx: sessionAuthContext, handlerErr: errHandlerFailed, sessionErr: identity.ErrSessionNotActive, wantStatus: http.StatusUnauthorized, wantCode: "unauthorized", wantReads: 1, wantClearings: 2},
		{name: "failure for a live session stays 500", ctx: sessionAuthContext, handlerErr: errHandlerFailed, wantStatus: http.StatusInternalServerError, wantCode: "internal_error", wantReads: 1},
		{name: "anonymous failure stays 500", ctx: context.Background, handlerErr: errHandlerFailed, wantStatus: http.StatusInternalServerError, wantCode: "internal_error"},
		{name: "api key failure stays 500", ctx: apiKeyAuthContext, handlerErr: errHandlerFailed, wantStatus: http.StatusInternalServerError, wantCode: "internal_error"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sessions := &currentSessionStub{err: test.sessionErr}
			guard := middleware.EndedSessionGuard(sessions, httpcookie.NewAuthCookies(&config.Config{}))
			handler := api.Handle(guard(func(w http.ResponseWriter, _ *http.Request) error {
				if test.handlerErr != nil {
					return test.handlerErr
				}

				w.WriteHeader(http.StatusNoContent)

				return nil
			}))

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(test.ctx(), http.MethodPost, "/v1/goals", nil))

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if test.wantCode != "" && !strings.Contains(response.Body.String(), `"code":"`+test.wantCode+`"`) {
				t.Fatalf("body = %s, want code %s", response.Body.String(), test.wantCode)
			}

			if sessions.calls != test.wantReads {
				t.Fatalf("session reads = %d, want %d", sessions.calls, test.wantReads)
			}

			if got := len(response.Result().Cookies()); got != test.wantClearings {
				t.Fatalf("Set-Cookie count = %d, want %d", got, test.wantClearings)
			}
		})
	}
}

type countingVerifier struct {
	next  *authtoken.Service
	calls int
}

func (v *countingVerifier) Verify(token string) (authtoken.Claims, error) {
	v.calls++

	return v.next.Verify(token) //nolint:wrapcheck // Test double forwards the verifier's sentinel unchanged.
}

type currentSessionStub struct {
	err   error
	calls int
}

func (s *currentSessionStub) CurrentSession(_ context.Context, userID, sessionID string) (*model.Session, error) {
	s.calls++

	if s.err != nil {
		return nil, s.err
	}

	return &model.Session{ID: sessionID, UserID: userID}, nil
}

func newMiddlewareAccessTokens(t *testing.T) *authtoken.Service {
	t.Helper()

	key, err := authtoken.GenerateKey(authtoken.AlgorithmES256)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	keys, err := authtoken.NewKeySet(key)
	if err != nil {
		t.Fatalf("NewKeySet() error = %v", err)
	}

	tokens, err := authtoken.NewService(keys, "https://api.example.com", 5*time.Minute)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	return tokens
}

func issueMiddlewareToken(t *testing.T, tokens *authtoken.Service) string {
	t.Helper()

	token, err := tokens.Issue("user-1", "session-1", time.Now(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	return token.Value
}

type recentAuthServiceStub struct {
	err      error
	sessions []string
}

func (s *recentAuthServiceStub) RequireRecentAuth(_ context.Context, _, sessionID string) error {
	s.sessions = append(s.sessions, sessionID)

	return s.err
}

func apiKeyAuthContext() context.Context {
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Principal, model.Principal{
		Subject:      "api-user",
		Kind:         model.CredentialKindAPIKey,
		CredentialID: "key-1",
	})

	return ctx
}

// Hypothesis: a verified API key is forced through browser recent auth, or a
// browser session skips it on Anchor's sensitive settings route.
func TestRequireAPIRecentSessionOrAPIKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		ctx             func() context.Context
		recentAuthErr   error
		wantStatus      int
		wantCalled      bool
		wantRecentCalls int
	}{
		{name: "missing auth rejected", ctx: context.Background, wantStatus: http.StatusUnauthorized},
		{name: "verified api key accepted without recent auth", ctx: apiKeyAuthContext, wantStatus: http.StatusNoContent, wantCalled: true},
		{name: "session still requires recent auth", ctx: sessionAuthContext, recentAuthErr: identity.ErrRecentAuthRequired, wantStatus: http.StatusForbidden, wantRecentCalls: 1},
		{name: "recent session accepted", ctx: sessionAuthContext, wantStatus: http.StatusNoContent, wantCalled: true, wantRecentCalls: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recentAuth := &recentAuthServiceStub{err: test.recentAuthErr}
			called := false
			handler := api.Handle(middleware.RequireAPIRecentSessionOrAPIKey(recentAuth, httpcookie.NewAuthCookies(&config.Config{}), func(w http.ResponseWriter, _ *http.Request) error {
				called = true

				w.WriteHeader(http.StatusNoContent)

				return nil
			}))
			request := httptest.NewRequestWithContext(test.ctx(), http.MethodPatch, "/v1/anchor-settings", nil)
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if called != test.wantCalled {
				t.Fatalf("handler called = %t, want %t", called, test.wantCalled)
			}

			if len(recentAuth.sessions) != test.wantRecentCalls {
				t.Fatalf("recent auth calls = %d, want %d", len(recentAuth.sessions), test.wantRecentCalls)
			}
		})
	}
}
