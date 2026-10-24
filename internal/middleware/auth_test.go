package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/httpcookie"
	"github.com/YashedP/Anchor/internal/middleware"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestAuthMiddlewareDoesNotOverwriteAPIKeyContext(t *testing.T) {
	t.Parallel()

	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	authService := &authSessionServiceStub{}
	handler := middleware.AuthMiddleware(
		authService,
		authCookies,
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := ctxkeys.Get(r.Context(), ctxkeys.AuthKind); got != model.AuthKindAPIKey {
			t.Fatalf("AuthKind = %q, want api_key", got)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.SessionID); got != "" {
			t.Fatalf("SessionID = %q, want empty", got)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.UserID); got != "api-user" {
			t.Fatalf("UserID = %q, want api-user", got)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindAPIKey)
	ctx = ctxkeys.Set(ctx, ctxkeys.UserID, "api-user")
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/automations", nil)
	request.AddCookie(&http.Cookie{Name: authCookies.SessionCookieName(), Value: "session-token"})

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if authService.calls != 0 {
		t.Fatalf("VerifySession calls = %d, want 0", authService.calls)
	}
}

func TestAuthMiddlewarePopulatesValidSessionContext(t *testing.T) {
	t.Parallel()

	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	authService := &authSessionServiceStub{
		session: &model.Session{ID: "session-1", UserID: "user-1"},
	}
	handler := middleware.AuthMiddleware(
		authService,
		authCookies,
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := ctxkeys.Get(r.Context(), ctxkeys.AuthKind); got != model.AuthKindSession {
			t.Fatalf("AuthKind = %q, want session", got)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.SessionID); got != "session-1" {
			t.Fatalf("SessionID = %q, want session-1", got)
		}

		if got := ctxkeys.Get(r.Context(), ctxkeys.UserID); got != "user-1" {
			t.Fatalf("UserID = %q, want user-1", got)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
	request.AddCookie(&http.Cookie{Name: authCookies.SessionCookieName(), Value: "session-token"})

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if authService.calls != 1 {
		t.Fatalf("VerifySession calls = %d, want 1", authService.calls)
	}

	if authService.tokens[0] != "session-token" {
		t.Fatalf("VerifySession token = %q, want session-token", authService.tokens[0])
	}
}

func TestAuthMiddlewarePassesThroughMissingSessionUnauthenticated(t *testing.T) {
	t.Parallel()

	authService := &authSessionServiceStub{}
	handler := middleware.AuthMiddleware(
		authService,
		httpcookie.NewAuthCookies(&config.Config{}),
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := ctxkeys.Get(r.Context(), ctxkeys.UserID); got != "" {
			t.Fatalf("UserID = %q, want empty", got)
		}

		w.WriteHeader(http.StatusNoContent)
	}))

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil))

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if authService.calls != 0 {
		t.Fatalf("VerifySession calls = %d, want 0", authService.calls)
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

func TestAuthMiddlewareClearsInvalidSessionAndPassesThroughUnauthenticated(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		authService *authSessionServiceStub
	}{
		{
			name:        "session not found",
			authService: &authSessionServiceStub{err: repository.ErrSessionNotFound},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			authCookies := httpcookie.NewAuthCookies(&config.Config{})
			handler := middleware.AuthMiddleware(
				test.authService,
				authCookies,
			)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := ctxkeys.Get(r.Context(), ctxkeys.UserID); got != "" {
					t.Fatalf("UserID = %q, want empty", got)
				}

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
			request.AddCookie(&http.Cookie{Name: authCookies.SessionCookieName(), Value: "session-token"})

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}

			cookie := findCookie(t, response.Result().Cookies(), authCookies.SessionCookieName())
			if cookie.Value != "" || cookie.MaxAge != -1 {
				t.Fatalf("clear session cookie = %#v, want empty value and MaxAge=-1", cookie)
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
		name              string
		ctx               func() context.Context
		recentAuthErr     error
		wantStatus        int
		wantCalled        bool
		wantRecentCalls   int
		wantRecentSession string
	}{
		{name: "missing session rejected", ctx: context.Background, wantStatus: http.StatusUnauthorized},
		{name: "api key auth rejected", ctx: apiKeyAuthContext, wantStatus: http.StatusUnauthorized},
		{name: "recent auth required", ctx: sessionAuthContext, recentAuthErr: service.ErrRecentAuthRequired, wantStatus: http.StatusForbidden, wantRecentCalls: 1, wantRecentSession: "session-1"},
		{name: "session with recent auth accepted", ctx: sessionAuthContext, wantStatus: http.StatusNoContent, wantCalled: true, wantRecentCalls: 1, wantRecentSession: "session-1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recentAuth := &recentAuthServiceStub{err: test.recentAuthErr}
			called := false
			handler := api.Handle(middleware.RequireAPIRecentAuth(recentAuth, func(w http.ResponseWriter, r *http.Request) error {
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
		})
	}
}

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
		{name: "session still requires recent auth", ctx: sessionAuthContext, recentAuthErr: service.ErrRecentAuthRequired, wantStatus: http.StatusForbidden, wantRecentCalls: 1},
		{name: "recent session accepted", ctx: sessionAuthContext, wantStatus: http.StatusNoContent, wantCalled: true, wantRecentCalls: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recentAuth := &recentAuthServiceStub{err: test.recentAuthErr}
			called := false
			handler := api.Handle(middleware.RequireAPIRecentSessionOrAPIKey(recentAuth, func(w http.ResponseWriter, _ *http.Request) error {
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

type authSessionServiceStub struct {
	session *model.Session
	err     error
	calls   int
	tokens  []string
}

func (s *authSessionServiceStub) VerifySession(_ context.Context, token string) (*model.Session, error) {
	s.calls++
	s.tokens = append(s.tokens, token)

	if s.err != nil {
		return nil, s.err
	}

	if s.session != nil {
		return s.session, nil
	}

	return &model.Session{ID: "session-1", UserID: "user-1", ExpiresAt: timestamp.From(time.Now().Add(time.Hour))}, nil
}

type recentAuthServiceStub struct {
	err      error
	sessions []string
}

func (s *recentAuthServiceStub) RequireRecentAuth(_ context.Context, sessionID string) error {
	s.sessions = append(s.sessions, sessionID)

	return s.err
}

func apiKeyAuthContext() context.Context {
	ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindAPIKey)
	ctx = ctxkeys.Set(ctx, ctxkeys.UserID, "api-user")
	ctx = ctxkeys.Set(ctx, ctxkeys.APIKeyID, "key-1")

	return ctx
}

func findCookie(t *testing.T, cookies []*http.Cookie, name string) *http.Cookie {
	t.Helper()

	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}

	t.Fatalf("missing cookie %q in %#v", name, cookies)

	return nil
}
