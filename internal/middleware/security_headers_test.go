package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/session", nil)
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
		"connect-src 'self'",
		"form-action 'self' https://checkout.stripe.com",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("Content-Security-Policy missing %q in %q", want, csp)
		}
	}

	for _, unwanted := range []string{
		"umami",
		"plausible",
		"googletagmanager",
		"google-analytics",
	} {
		if strings.Contains(csp, unwanted) {
			t.Fatalf("Content-Security-Policy contains obsolete analytics source %q in %q", unwanted, csp)
		}
	}
}

func TestSecurityHeadersUsesDocumentationCSP(t *testing.T) {
	t.Parallel()

	handler := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ctx := ctxkeys.Set(context.Background(), ctxkeys.Nonce, "nonce-for-test")
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/docs/api/index.html", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	csp := response.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"script-src 'self' https://cdn.jsdelivr.net",
		"style-src 'self' 'unsafe-inline'",
		"font-src 'self' data:",
		"connect-src 'self'",
		"form-action 'self'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("documentation CSP missing %q in %q", want, csp)
		}
	}

	if strings.Contains(csp, "nonce-for-test") {
		t.Fatalf("documentation CSP = %q, want no normal app nonce policy", csp)
	}

	if strings.Contains(csp, "fonts.scalar.com") {
		t.Fatalf("documentation CSP = %q, want no remote Scalar fonts", csp)
	}
}

func assertHeader(t *testing.T, response *httptest.ResponseRecorder, name, want string) {
	t.Helper()

	if got := response.Header().Get(name); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}
