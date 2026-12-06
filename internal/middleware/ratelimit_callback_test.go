package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/middleware"
)

const oauthCallbackLimit = 5

func oauthCallbackRequest(ip string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/auth/google/callback", nil)
	request.Header.Set("X-Test-Ip", ip)

	return request
}

func failedCallback(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "https://app.example.com/auth/complete?auth_error=oauth_exchange_failed", http.StatusSeeOther)
}

func successfulCallback(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "https://app.example.com/auth/complete?auth_result=oauth", http.StatusSeeOther)
}

// Hypothesis (audit): the callback limiter checks before the handler and
// records after it, so a concurrent burst of slow failing callbacks (each
// making an outbound provider exchange) all pass the check before any failure
// is recorded.
func TestOAuthCallbackLimiterHoldsUnderAConcurrentBurst(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})

	var calls atomic.Int32

	handler := limiter.OAuthCallbackMiddleware(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(100 * time.Millisecond) // a slow provider exchange
		failedCallback(w, r)
	})

	var (
		wg      sync.WaitGroup
		limited atomic.Int32
	)

	for range 100 {
		wg.Go(func() {
			response := httptest.NewRecorder()
			handler(response, oauthCallbackRequest("203.0.113.9"))

			if response.Code == http.StatusTooManyRequests {
				limited.Add(1)
			}
		})
	}

	wg.Wait()

	if got := calls.Load(); got > oauthCallbackLimit {
		t.Fatalf("handler ran %d times in one burst from one IP, want at most %d", got, oauthCallbackLimit)
	}

	if got := limited.Load(); got != 100-calls.Load() {
		t.Fatalf("429 responses = %d, want every request beyond the %d that ran", got, calls.Load())
	}
}

// Hypothesis: counting up front makes successful callbacks consume the
// failure budget, so a household signing in repeatedly is locked out.
func TestOAuthCallbackLimiterRefundsSuccess(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	succeed := limiter.OAuthCallbackMiddleware(successfulCallback)
	fail := limiter.OAuthCallbackMiddleware(failedCallback)

	for attempt := range 3 * oauthCallbackLimit {
		response := httptest.NewRecorder()
		succeed(response, oauthCallbackRequest("203.0.113.10"))

		if response.Code != http.StatusSeeOther {
			t.Fatalf("successful callback %d status = %d, want 303", attempt+1, response.Code)
		}
	}

	for attempt := range oauthCallbackLimit {
		response := httptest.NewRecorder()
		fail(response, oauthCallbackRequest("203.0.113.10"))

		if response.Code != http.StatusSeeOther {
			t.Fatalf("failed callback %d status = %d, want 303 within the limit", attempt+1, response.Code)
		}
	}

	response := httptest.NewRecorder()
	succeed(response, oauthCallbackRequest("203.0.113.10"))

	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("callback after %d failures = %d (Retry-After %q), want 429", oauthCallbackLimit, response.Code, response.Header().Get("Retry-After"))
	}

	other := httptest.NewRecorder()
	fail(other, oauthCallbackRequest("203.0.113.11"))

	if other.Code != http.StatusSeeOther {
		t.Fatalf("another IP status = %d, want its own budget", other.Code)
	}
}
