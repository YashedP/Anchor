package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
)

func TestCSRFProtectionSafeMethodsGenerateOrReuseToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		method            string
		existingToken     string
		wantSetCookie     bool
		wantContextToken  string
		wantNonEmptyToken bool
	}{
		{name: "get generates token", method: http.MethodGet, wantSetCookie: true, wantNonEmptyToken: true},
		{name: "head reuses token", method: http.MethodHead, existingToken: csrfTokenForTest(), wantContextToken: csrfTokenForTest()},
		{name: "options generates token", method: http.MethodOptions, wantSetCookie: true, wantNonEmptyToken: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			authCookies := httpcookie.NewAuthCookies(&config.Config{})
			called := false
			handler := middleware.CSRFProtection(
				fakeClientIPResolver{ip: "127.0.0.1"},
				authCookies,
			)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true

				token := ctxkeys.Get(r.Context(), ctxkeys.CSRFToken)
				if test.wantContextToken != "" && token != test.wantContextToken {
					t.Fatalf("context CSRF token = %q, want %q", token, test.wantContextToken)
				}

				if test.wantNonEmptyToken && token == "" {
					t.Fatal("context CSRF token is empty")
				}

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), test.method, "/api/v1/session", nil)
			if test.existingToken != "" {
				request.AddCookie(&http.Cookie{Name: authCookies.CSRFCookieName(), Value: test.existingToken})
			}

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}

			if !called {
				t.Fatal("downstream handler was not called")
			}

			if gotSetCookie := len(response.Result().Cookies()) > 0; gotSetCookie != test.wantSetCookie {
				t.Fatalf("Set-Cookie present = %t, want %t", gotSetCookie, test.wantSetCookie)
			}
		})
	}
}

func TestCSRFProtectionBrowserMutationsRequireMatchingHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		cookieToken   string
		headerToken   string
		wantStatus    int
		wantCalled    bool
		wantProblemCT bool
	}{
		{name: "missing token rejected", wantStatus: http.StatusForbidden, wantProblemCT: true},
		{name: "mismatched token rejected", cookieToken: csrfTokenForTest(), headerToken: "wrong-token", wantStatus: http.StatusForbidden, wantProblemCT: true},
		{name: "matching token accepted", cookieToken: csrfTokenForTest(), headerToken: csrfTokenForTest(), wantStatus: http.StatusNoContent, wantCalled: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			authCookies := httpcookie.NewAuthCookies(&config.Config{})
			called := false
			handler := middleware.CSRFProtection(
				fakeClientIPResolver{ip: "127.0.0.1"},
				authCookies,
			)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/api/v1/profile/name", strings.NewReader(`{}`))
			if test.cookieToken != "" {
				request.AddCookie(&http.Cookie{Name: authCookies.CSRFCookieName(), Value: test.cookieToken})
			}

			if test.headerToken != "" {
				request.Header.Set("X-Csrf-Token", test.headerToken)
			}

			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if called != test.wantCalled {
				t.Fatalf("handler called = %t, want %t", called, test.wantCalled)
			}

			if test.wantProblemCT && response.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("Content-Type = %q, want problem json", response.Header().Get("Content-Type"))
			}
		})
	}
}

func TestCSRFProtectionBypassesWebhooksAndVerifiedAPIKeyAuth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		ctx  func() context.Context
	}{
		{name: "webhook path", path: "/webhooks/payment/stripe", ctx: context.Background},
		{name: "verified api key auth", path: "/api/v1/goals", ctx: verifiedAPIKeyContext},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			called := false
			handler := middleware.CSRFProtection(
				fakeClientIPResolver{ip: "127.0.0.1"},
				httpcookie.NewAuthCookies(&config.Config{}),
			)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(test.ctx(), http.MethodPost, test.path, nil)
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}

			if !called {
				t.Fatal("downstream handler was not called")
			}
		})
	}
}

func csrfTokenForTest() string {
	return strings.Repeat("a", 43)
}

func verifiedAPIKeyContext() context.Context {
	ctx := ctxkeys.Set(context.Background(), ctxkeys.AuthKind, model.AuthKindAPIKey)
	ctx = ctxkeys.Set(ctx, ctxkeys.UserID, "user-1")
	ctx = ctxkeys.Set(ctx, ctxkeys.APIKeyID, "key-1")

	return ctx
}
