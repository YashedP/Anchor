//nolint:testpackage // Same-package coverage verifies the private health fast-path boundary.
package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthCheckFastPathBypassesApplicationHandler(t *testing.T) {
	t.Parallel()

	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health?source=dokploy", nil)
	request.Header.Set("Authorization", "Bearer malformed")
	request.AddCookie(&http.Cookie{Name: "session_id", Value: "session-token"})
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "csrf-token"})

	response := httptest.NewRecorder()

	withHealthCheckFastPath(next).ServeHTTP(response, request)

	if called {
		t.Fatal("application handler called for health check")
	}

	if response.Code != http.StatusOK || response.Body.String() != "ok\n" {
		t.Fatalf("health response = %d %q, want 200 %q", response.Code, response.Body.String(), "ok\n")
	}

	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("health response cookies = %#v, want none", cookies)
	}

	if requestID := response.Header().Get("X-Request-ID"); requestID != "" {
		t.Fatalf("X-Request-ID = %q, want none", requestID)
	}
}

func TestHealthCheckFastPathForwardsOtherRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "wrong method", method: http.MethodPost, path: "/health"},
		{name: "trailing slash", method: http.MethodGet, path: "/health/"},
		{name: "ordinary route", method: http.MethodGet, path: "/api/v1/session"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true

				w.WriteHeader(http.StatusTeapot)
			})
			request := httptest.NewRequestWithContext(context.Background(), test.method, test.path, nil)
			response := httptest.NewRecorder()

			withHealthCheckFastPath(next).ServeHTTP(response, request)

			if !called || response.Code != http.StatusTeapot {
				t.Fatalf("forwarded = %t, status = %d; want true, %d", called, response.Code, http.StatusTeapot)
			}
		})
	}
}

func BenchmarkHealthCheckFastPath(b *testing.B) {
	handler := withHealthCheckFastPath(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		b.Fatal("application handler called for health check")
	}))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health", nil)

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
}
