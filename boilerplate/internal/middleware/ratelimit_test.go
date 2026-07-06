package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/middleware"
)

func TestRecentAuthRateLimitersDenySixthRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    string
		limiter func(fakeClientIPResolver) func(http.HandlerFunc) http.HandlerFunc
	}{
		{
			name: "password",
			path: "/api/v1/auth/recent/password",
			limiter: func(resolver fakeClientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
				return middleware.RateLimitRecentAuthPassword(resolver)
			},
		},
		{
			name: "magic link",
			path: "/api/v1/auth/recent/magic-link",
			limiter: func(resolver fakeClientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
				return middleware.RateLimitRecentAuthMagicLink(resolver)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			handler := test.limiter(fakeClientIPResolver{ip: middlewareTestDeniedIP})(func(w http.ResponseWriter, _ *http.Request) {
				calls++

				w.WriteHeader(http.StatusNoContent)
			})

			for i := range 5 {
				response := httptest.NewRecorder()
				handler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, test.path, nil))

				if response.Code != http.StatusNoContent {
					t.Fatalf("request %d status = %d, want %d", i+1, response.Code, http.StatusNoContent)
				}
			}

			response := httptest.NewRecorder()
			handler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, test.path, nil))

			if response.Code != http.StatusTooManyRequests {
				t.Fatalf("sixth status = %d, want %d", response.Code, http.StatusTooManyRequests)
			}
			if got := response.Header().Get("Retry-After"); got == "" {
				t.Fatal("sixth response missing Retry-After")
			}
			if body := response.Body.String(); !strings.Contains(body, `"code":"rate_limited"`) {
				t.Fatalf("sixth body = %s, want rate_limited problem", body)
			}
			if calls != 5 {
				t.Fatalf("handler calls = %d, want 5", calls)
			}
		})
	}
}

func TestRecentAuthRateLimitersUseIndependentBuckets(t *testing.T) {
	t.Parallel()

	passwordCalls := 0
	passwordHandler := middleware.RateLimitRecentAuthPassword(fakeClientIPResolver{ip: middlewareTestDeniedIP})(func(w http.ResponseWriter, _ *http.Request) {
		passwordCalls++

		w.WriteHeader(http.StatusNoContent)
	})

	magicLinkCalls := 0
	magicLinkHandler := middleware.RateLimitRecentAuthMagicLink(fakeClientIPResolver{ip: middlewareTestDeniedIP})(func(w http.ResponseWriter, _ *http.Request) {
		magicLinkCalls++

		w.WriteHeader(http.StatusNoContent)
	})

	for range 5 {
		response := httptest.NewRecorder()
		passwordHandler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/recent/password", nil))
		if response.Code != http.StatusNoContent {
			t.Fatalf("password status = %d, want %d", response.Code, http.StatusNoContent)
		}
	}

	magicResponse := httptest.NewRecorder()
	magicLinkHandler(magicResponse, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/recent/magic-link", nil))
	if magicResponse.Code != http.StatusNoContent {
		t.Fatalf("magic link status = %d, want %d", magicResponse.Code, http.StatusNoContent)
	}

	passwordResponse := httptest.NewRecorder()
	passwordHandler(passwordResponse, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/recent/password", nil))
	if passwordResponse.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth password status = %d, want %d", passwordResponse.Code, http.StatusTooManyRequests)
	}

	if passwordCalls != 5 || magicLinkCalls != 1 {
		t.Fatalf("handler calls = password %d magic %d, want 5 and 1", passwordCalls, magicLinkCalls)
	}
}
