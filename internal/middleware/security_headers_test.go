package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/middleware"
)

func TestSecurityHeadersSetsCoreHeadersAndNormalCSP(t *testing.T) {
	t.Parallel()

	called := false
	handler := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true

		w.WriteHeader(http.StatusNoContent)
	}))
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Nonce, "nonce-for-test")
	ctx = ctxkeys.Set(ctx, ctxkeys.Config, (&config.Config{
		UmamiHost:     "analytics.example.com",
		PlausibleHost: "plausible.example.com",
	}).Sanitized())
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/session", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if !called {
		t.Fatal("downstream handler was not called")
	}

	assertHeader(t, response, "X-Frame-Options", "DENY")
	assertHeader(t, response, "X-Content-Type-Options", "nosniff")
	assertHeader(t, response, "Referrer-Policy", "strict-origin-when-cross-origin")
	assertHeader(t, response, "Permissions-Policy", "geolocation=(), microphone=(), camera=(), payment=(), usb=(), magnetometer=()")

	csp := response.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'self'",
		"script-src 'self' 'nonce-nonce-for-test'",
		"https://analytics.example.com",
		"https://plausible.example.com",
		"form-action 'self' https://checkout.stripe.com",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("Content-Security-Policy missing %q in %q", want, csp)
		}
	}
}

func TestSecurityHeadersUsesSwaggerDocsCSP(t *testing.T) {
	t.Parallel()

	handler := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Nonce, "nonce-for-test")
	ctx = ctxkeys.Set(ctx, ctxkeys.Config, (&config.Config{}).Sanitized())
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/docs/api/index.html", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	csp := response.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"script-src 'self' https://cdn.jsdelivr.net",
		"style-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net",
		"form-action 'self'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("swagger CSP missing %q in %q", want, csp)
		}
	}

	if strings.Contains(csp, "nonce-for-test") {
		t.Fatalf("swagger CSP = %q, want no normal app nonce policy", csp)
	}
}

func assertHeader(t *testing.T, response *httptest.ResponseRecorder, name, want string) {
	t.Helper()

	if got := response.Header().Get(name); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}
