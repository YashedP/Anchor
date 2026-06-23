//nolint:testpackage // Package-local tests exercise private middleware wrappers and constants.
package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/repository"
	"github.com/YashedP/go-boilerplate/internal/service"
)

var errSessionInfrastructure = errors.New("session infrastructure failure")

func TestAuthMiddlewareClassifiesSessionFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		sessionErr  error
		profileErr  error
		wantStatus  int
		wantCleared bool
		wantNext    bool
	}{
		{
			name:        "invalid session clears cookie",
			sessionErr:  repository.ErrSessionNotFound,
			wantStatus:  http.StatusNoContent,
			wantCleared: true,
			wantNext:    true,
		},
		{
			name:       "session infrastructure failure preserves cookie",
			sessionErr: errSessionInfrastructure,
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:        "missing profile clears cookie",
			profileErr:  repository.ErrProfileNotFound,
			wantStatus:  http.StatusNoContent,
			wantCleared: true,
			wantNext:    true,
		},
		{
			name:       "profile infrastructure failure preserves cookie",
			profileErr: errSessionInfrastructure,
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			auth := &stubSessionService{verifyErr: test.sessionErr}
			profile := &stubProfileService{err: test.profileErr}
			nextCalled := false
			handler := AuthMiddleware(auth, profile)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalled = true

				w.WriteHeader(http.StatusNoContent)
			}))

			request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/session", nil)
			request.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "valid-shape"})

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}

			if auth.cleared != test.wantCleared {
				t.Fatalf("cleared = %t, want %t", auth.cleared, test.wantCleared)
			}

			if nextCalled != test.wantNext {
				t.Fatalf("next called = %t, want %t", nextCalled, test.wantNext)
			}
		})
	}
}

func TestSharedAuthRateLimiterReturnsProblemAndRetryAfter(t *testing.T) {
	t.Parallel()

	resolver := fixedResolver{ip: "203.0.113.10"}
	limit := RateLimitAuth(resolver)
	handler := limit(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	for index := range authRateLimitRequests {
		path := "/api/v1/auth/password"
		if index%2 == 1 {
			path = "/api/v1/auth/magic-link"
		}

		response := httptest.NewRecorder()
		handler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, nil))

		if response.Code != http.StatusNoContent {
			t.Fatalf("request %d status = %d", index, response.Code)
		}
	}

	response := httptest.NewRecorder()
	handler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/auth/forgot-password", nil))

	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", response.Code)
	}

	if response.Header().Get("Retry-After") == "" {
		t.Fatal("Retry-After header is missing")
	}

	if contentType := response.Header().Get("Content-Type"); contentType != "application/problem+json" {
		t.Fatalf("content type = %q", contentType)
	}

	if !strings.Contains(response.Body.String(), `"code":"rate_limited"`) {
		t.Fatalf("problem body missing rate_limited code: %s", response.Body.String())
	}
}

func TestCSRFProtectionUsesExactExemption(t *testing.T) {
	t.Parallel()

	exempt := func(request *http.Request) bool {
		return request.Method == http.MethodPost && request.URL.Path == "/webhooks/payment/stripe"
	}
	handler := CSRFProtection(fixedResolver{ip: "127.0.0.1"}, exempt)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	exemptResponse := httptest.NewRecorder()
	handler.ServeHTTP(exemptResponse, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/stripe", nil))

	if exemptResponse.Code != http.StatusNoContent {
		t.Fatalf("registered webhook status = %d", exemptResponse.Code)
	}

	protectedResponse := httptest.NewRecorder()
	handler.ServeHTTP(protectedResponse, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/payment/unknown", nil))

	if protectedResponse.Code != http.StatusForbidden {
		t.Fatalf("unknown webhook status = %d, want 403", protectedResponse.Code)
	}
}

func TestResponseWriterUnwrapSupportsResponseController(t *testing.T) {
	t.Parallel()

	underlying := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	wrapped := &responseWriter{ResponseWriter: underlying}

	if err := http.NewResponseController(wrapped).Flush(); err != nil {
		t.Fatalf("flush through wrapped writer: %v", err)
	}

	if !underlying.flushed {
		t.Fatal("underlying writer was not flushed")
	}
}

type stubSessionService struct {
	verifyErr error
	cleared   bool
}

func (s *stubSessionService) VerifySession(context.Context, string) (*model.Session, error) {
	if s.verifyErr != nil {
		return nil, s.verifyErr
	}

	return &model.Session{
		ID:        "session",
		UserID:    "user",
		ExpiresAt: time.Now().Add(time.Hour),
	}, nil
}

func (s *stubSessionService) ClearSessionCookie(http.ResponseWriter) {
	s.cleared = true
}

type stubProfileService struct {
	err error
}

func (s *stubProfileService) ByUserID(context.Context, string) (*model.Profile, error) {
	if s.err != nil {
		return nil, s.err
	}

	return &model.Profile{UserID: "user", Name: "User"}, nil
}

type fixedResolver struct {
	ip string
}

func (r fixedResolver) Resolve(*http.Request) string {
	return r.ip
}

type flushRecorder struct {
	*httptest.ResponseRecorder

	flushed bool
}

func (r *flushRecorder) Flush() {
	r.flushed = true
}
