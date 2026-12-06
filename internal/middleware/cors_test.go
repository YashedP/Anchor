package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YashedP/Anchor/internal/config"
	"github.com/YashedP/Anchor/internal/middleware"
)

func TestCORSAllowedOriginSetsHeadersAndCallsDownstream(t *testing.T) {
	t.Parallel()

	called := false
	handler := middleware.CORS(&config.Config{
		CORSAllowedOrigins: []string{"https://app.example.com"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true

		w.Header().Add("Vary", "Accept-Encoding")
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
	request.Header.Set("Origin", "https://app.example.com")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if !called {
		t.Fatal("downstream handler was not called")
	}

	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want allowed origin", got)
	}

	if got := response.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("Access-Control-Allow-Credentials = %q, want true", got)
	}

	// Hypothesis: the cross-origin frontend cannot read Retry-After on a 429,
	// so it cannot back off from rate-limited auth endpoints.
	if got := response.Header().Get("Access-Control-Expose-Headers"); got != "Retry-After" {
		t.Fatalf("Access-Control-Expose-Headers = %q, want Retry-After", got)
	}

	if got := response.Header().Values("Vary"); len(got) != 2 || got[0] != "Origin" || got[1] != "Accept-Encoding" {
		t.Fatalf("Vary values = %#v, want Origin and existing downstream Vary", got)
	}
}

func TestCORSDisallowedOriginRejectsBeforeDownstream(t *testing.T) {
	t.Parallel()

	called := false
	handler := middleware.CORS(&config.Config{
		CORSAllowedOrigins: []string{"https://app.example.com"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)
	request.Header.Set("Origin", "https://evil.example.com")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}

	if called {
		t.Fatal("downstream handler was called")
	}
}

func TestCORSAllowedPreflightReturnsHeaders(t *testing.T) {
	t.Parallel()

	called := false
	handler := middleware.CORS(&config.Config{
		CORSAllowedOrigins: []string{"https://app.example.com"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true

		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodOptions,
		"/v1/notification-responses/public-1",
		nil,
	)
	request.Header.Set("Origin", "https://app.example.com")
	request.Header.Set("Access-Control-Request-Method", http.MethodGet)
	request.Header.Set("Access-Control-Request-Headers", "x-anchor-response-token")

	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if called {
		t.Fatal("downstream handler was called for preflight")
	}

	if got := response.Header().Get("Access-Control-Allow-Methods"); got != "GET, POST, PUT, PATCH, DELETE, OPTIONS" {
		t.Fatalf("Access-Control-Allow-Methods = %q", got)
	}

	if got := response.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-CSRF-Token, X-Anchor-Response-Token, Authorization, Accept" {
		t.Fatalf("Access-Control-Allow-Headers = %q", got)
	}
}

func TestCORSNoOriginPassesThroughWithoutCORSHeaders(t *testing.T) {
	t.Parallel()

	called := false
	handler := middleware.CORS(&config.Config{
		CORSAllowedOrigins: []string{"https://app.example.com"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true

		w.WriteHeader(http.StatusNoContent)
	}))

	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/session", nil)

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}

	if !called {
		t.Fatal("downstream handler was not called")
	}

	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want empty", got)
	}
}
