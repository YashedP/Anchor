package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/middleware"
)

func BenchmarkAuthRateLimitEmailExtraction(b *testing.B) {
	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	handler := api.Handle(limiter.LimitPasswordLogin(func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusOK)

		return nil
	}))

	request := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		"/api/v1/auth/password",
		strings.NewReader(`{"password":"correct-password","metadata":{"nested":[{"ignored":true}]},"email":" User@Example.COM "}`),
	)
	request.Header.Set("Content-Type", api.JSONContentType)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		response := httptest.NewRecorder()
		handler(response, request)

		if response.Code != http.StatusOK {
			b.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
		}
	}
}
