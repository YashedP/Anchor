package middleware_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/middleware"
)

type authRateLimitScenario struct {
	name     string
	status   int
	location string
	path     string
	limited  bool
}

func TestAuthRateLimiterPasswordLoginUsesIPAndIdentityBuckets(t *testing.T) {
	t.Parallel()

	t.Run("same IP with rotating emails is limited", func(t *testing.T) {
		t.Parallel()

		limiter := middleware.NewAuthRateLimiter(requestIPResolver{})

		for i := range 5 {
			request := authRateLimitRequest("203.0.113.10")
			email := "user" + strconv.Itoa(i) + "@example.com"

			if err := limiter.CheckPasswordLogin(request, email); err != nil {
				t.Fatalf("CheckPasswordLogin(%d) error = %v", i, err)
			}

			limiter.RecordPasswordLoginFailure(request, email)
		}

		request := authRateLimitRequest("203.0.113.10")
		err := limiter.CheckPasswordLogin(request, "fresh@example.com")
		assertAuthRateLimited(t, limiter, request, err)
	})

	t.Run("same email with rotating IPs is limited", func(t *testing.T) {
		t.Parallel()

		limiter := middleware.NewAuthRateLimiter(requestIPResolver{})

		for i := range 5 {
			request := authRateLimitRequest("203.0.113." + strconv.Itoa(20+i))

			if err := limiter.CheckPasswordLogin(request, "target@example.com"); err != nil {
				t.Fatalf("CheckPasswordLogin(%d) error = %v", i, err)
			}

			limiter.RecordPasswordLoginFailure(request, "target@example.com")
		}

		request := authRateLimitRequest("203.0.113.99")
		err := limiter.CheckPasswordLogin(request, "target@example.com")
		assertAuthRateLimited(t, limiter, request, err)
	})
}

func TestAuthRateLimiterPasswordLoginResetClearsOnlyIdentityBucket(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	request := authRateLimitRequest("203.0.113.10")

	for range 5 {
		if err := limiter.CheckPasswordLogin(request, "user@example.com"); err != nil {
			t.Fatalf("CheckPasswordLogin() setup error = %v", err)
		}

		limiter.RecordPasswordLoginFailure(request, "user@example.com")
	}

	assertAuthRateLimited(t, limiter, request, limiter.CheckPasswordLogin(request, "user@example.com"))

	if err := limiter.CheckEmailChallengeSend(request, "user@example.com"); err != nil {
		t.Fatalf("CheckEmailChallengeSend() was affected by password bucket: %v", err)
	}

	limiter.ResetPasswordLogin(request, "user@example.com")

	assertAuthRateLimited(t, limiter, request, limiter.CheckPasswordLogin(request, "user@example.com"))

	differentIP := authRateLimitRequest("203.0.113.11")
	if err := limiter.CheckPasswordLogin(differentIP, "user@example.com"); err != nil {
		t.Fatalf("CheckPasswordLogin() after identity reset from different IP error = %v", err)
	}
}

func TestAuthRateLimiterEmailChallengeSendIsRequestCountedByIPAndIdentity(t *testing.T) {
	t.Parallel()

	t.Run("same IP is limited after successful sends", func(t *testing.T) {
		t.Parallel()

		limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
		request := authRateLimitRequest("203.0.113.10")

		for i := range 5 {
			email := "user" + strconv.Itoa(i) + "@example.com"

			if err := limiter.CheckEmailChallengeSend(request, email); err != nil {
				t.Fatalf("CheckEmailChallengeSend(%d) error = %v", i, err)
			}
		}

		err := limiter.CheckEmailChallengeSend(request, "fresh@example.com")
		assertAuthRateLimited(t, limiter, request, err)
	})

	t.Run("same email is limited across IPs", func(t *testing.T) {
		t.Parallel()

		limiter := middleware.NewAuthRateLimiter(requestIPResolver{})

		for i := range 5 {
			request := authRateLimitRequest("203.0.113." + strconv.Itoa(30+i))

			if err := limiter.CheckEmailChallengeSend(request, "target@example.com"); err != nil {
				t.Fatalf("CheckEmailChallengeSend(%d) error = %v", i, err)
			}
		}

		request := authRateLimitRequest("203.0.113.99")
		err := limiter.CheckEmailChallengeSend(request, "target@example.com")
		assertAuthRateLimited(t, limiter, request, err)
	})
}

func TestAuthRateLimiterEmailChallengeReservationIsAtomicForConcurrentRequests(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	start := make(chan struct{})
	results := make(chan error, 20)

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			<-start

			request := authRateLimitRequest("203.0.113.10")
			results <- limiter.CheckEmailChallengeSend(request, "user"+strconv.Itoa(i)+"@example.com")
		}(i)
	}

	close(start)
	wg.Wait()
	close(results)

	allowed := 0
	limited := 0

	for err := range results {
		if err == nil {
			allowed++

			continue
		}

		limited++
	}

	if allowed != 5 || limited != 15 {
		t.Fatalf("reservation results = allowed %d limited %d, want 5 and 15", allowed, limited)
	}
}

func TestAuthRateLimiterEmailChallengeReservationDenialDoesNotConsumeAllowedBucket(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})

	for i := range 5 {
		request := authRateLimitRequest("203.0.113." + strconv.Itoa(20+i))
		if err := limiter.CheckEmailChallengeSend(request, "target@example.com"); err != nil {
			t.Fatalf("CheckEmailChallengeSend(%d) setup error = %v", i, err)
		}
	}

	freshIP := authRateLimitRequest("203.0.113.200")
	assertAuthRateLimited(t, limiter, freshIP, limiter.CheckEmailChallengeSend(freshIP, "target@example.com"))

	for i := range 5 {
		if err := limiter.CheckEmailChallengeSend(freshIP, "fresh"+strconv.Itoa(i)+"@example.com"); err != nil {
			t.Fatalf("CheckEmailChallengeSend(%d) after denied reservation error = %v", i, err)
		}
	}

	assertAuthRateLimited(t, limiter, freshIP, limiter.CheckEmailChallengeSend(freshIP, "another@example.com"))
}

func TestAuthRateLimiterEmailCodeVerificationDoesNotLimitStatusPolling(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	request := authRateLimitRequest("203.0.113.10")

	for range 5 {
		if err := limiter.CheckEmailCodeVerification(request, "00000000-0000-4000-8000-000000000001"); err != nil {
			t.Fatalf("CheckEmailCodeVerification() setup error = %v", err)
		}

		limiter.RecordEmailCodeVerificationFailure(request, "00000000-0000-4000-8000-000000000001")
	}

	assertAuthRateLimited(t, limiter, request, limiter.CheckEmailCodeVerification(request, "00000000-0000-4000-8000-000000000001"))
	// There is intentionally no status-polling limiter method; this test locks
	// the completion-only surface while status remains unmetered by this controller.
}

func TestAuthRateLimiterPasswordLoginWrapperRecordsFailuresAndResetsIdentity(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	request := authRateLimitJSONRequest("203.0.113.10", "/v1/auth/password", `{"email":" user@example.com ","password":"correct-password"}`)

	for range 4 {
		response := httptest.NewRecorder()
		handler := api.Handle(limiter.LimitPasswordLogin(func(http.ResponseWriter, *http.Request) error {
			return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Email or password is incorrect.")
		}))

		handler(response, request)

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("failure status = %d, want %d", response.Code, http.StatusUnauthorized)
		}
	}

	success := httptest.NewRecorder()
	api.Handle(limiter.LimitPasswordLogin(func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusOK)

		return nil
	}))(success, request)

	if success.Code != http.StatusOK {
		t.Fatalf("success status = %d, want %d", success.Code, http.StatusOK)
	}

	fifthFailure := httptest.NewRecorder()
	api.Handle(limiter.LimitPasswordLogin(func(http.ResponseWriter, *http.Request) error {
		return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Email or password is incorrect.")
	}))(fifthFailure, request)

	if fifthFailure.Code != http.StatusUnauthorized {
		t.Fatalf("fifth failure status = %d, want %d", fifthFailure.Code, http.StatusUnauthorized)
	}

	blocked := httptest.NewRecorder()
	api.Handle(limiter.LimitPasswordLogin(func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusOK)

		return nil
	}))(blocked, request)

	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
}

func TestAuthRateLimiterRequestWrappersDoNotCallHandlerWhenLimited(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	request := authRateLimitJSONRequest("203.0.113.10", "/v1/auth/email-challenges", `{"email":" user@example.com "}`)
	calls := 0
	handler := api.Handle(limiter.LimitEmailChallengeSend(func(w http.ResponseWriter, _ *http.Request) error {
		calls++

		w.WriteHeader(http.StatusAccepted)

		return nil
	}))

	for range 5 {
		response := httptest.NewRecorder()
		handler(response, request)

		if response.Code != http.StatusAccepted {
			t.Fatalf("accepted status = %d, want %d", response.Code, http.StatusAccepted)
		}
	}

	blocked := httptest.NewRecorder()
	handler(blocked, request)

	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}

	if calls != 5 {
		t.Fatalf("handler calls = %d, want 5", calls)
	}
}

func TestAuthRateLimiterEmailChangeSendHasIndependentPurposeBudget(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	request := authRateLimitJSONRequest("203.0.113.10", "/v1/account/email-challenges", `{"email":"new@example.com"}`)
	handler := api.Handle(limiter.LimitEmailChangeSend(func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusAccepted)

		return nil
	}))

	for range 5 {
		response := httptest.NewRecorder()
		handler(response, request)

		if response.Code != http.StatusAccepted {
			t.Fatalf("email change send status = %d, want %d", response.Code, http.StatusAccepted)
		}
	}

	blocked := httptest.NewRecorder()
	handler(blocked, request)

	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}

	passwordResetRequest := authRateLimitJSONRequest("203.0.113.10", "/v1/auth/password-reset/email-challenges", `{"email":"new@example.com"}`)
	passwordResetResponse := httptest.NewRecorder()
	api.Handle(limiter.LimitForgotPasswordSend(func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusAccepted)

		return nil
	}))(passwordResetResponse, passwordResetRequest)

	if passwordResetResponse.Code != http.StatusAccepted {
		t.Fatalf("password reset send status = %d, want independent accepted budget", passwordResetResponse.Code)
	}
}

func TestAuthRateLimiterEmailExtractionUsesTopLevelEmail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		body      string
		wantEmail string
	}{
		{name: "email first", body: `{"email":" First@Example.COM ","password":"secret"}`, wantEmail: "first@example.com"},
		{name: "email middle", body: `{"password":"secret","email":" Middle@Example.COM ","remember":true}`, wantEmail: "middle@example.com"},
		{name: "email last", body: `{"password":"secret","profile":{"email":"nested@example.com"},"email":" Last@Example.COM "}`, wantEmail: "last@example.com"},
		{name: "skips nested values", body: `{"metadata":{"nested":[{"email":"nested@example.com"}]},"email":" Nested@Example.COM "}`, wantEmail: "nested@example.com"},
		{name: "case insensitive email", body: `{"Email":" Alias@Example.COM ","password":"secret"}`, wantEmail: "alias@example.com"},
		{name: "duplicate email uses last", body: `{"email":"first@example.com","email":" Last@Example.COM "}`, wantEmail: "last@example.com"},
		{name: "mixed case duplicate uses alias last", body: `{"email":"first@example.com","Email":" Last@Example.COM "}`, wantEmail: "last@example.com"},
		{name: "mixed case duplicate uses exact last", body: `{"Email":"first@example.com","email":" Last@Example.COM "}`, wantEmail: "last@example.com"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
			calls := 0
			handler := api.Handle(limiter.LimitPasswordLogin(func(w http.ResponseWriter, r *http.Request) error {
				calls++

				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("read replayed body: %v", err)
				}

				if string(body) != test.body {
					t.Fatalf("replayed body = %q, want %q", string(body), test.body)
				}

				return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Email or password is incorrect.")
			}))

			for i := range 5 {
				request := authRateLimitJSONRequest("203.0.113."+strconv.Itoa(10+i), "/v1/auth/password", test.body)
				response := httptest.NewRecorder()
				handler(response, request)

				if response.Code != http.StatusUnauthorized {
					t.Fatalf("failure status = %d, want %d; body = %s", response.Code, http.StatusUnauthorized, response.Body.String())
				}
			}

			blockedRequest := authRateLimitJSONRequest("203.0.113.99", "/v1/auth/password", test.body)
			blocked := httptest.NewRecorder()
			handler(blocked, blockedRequest)

			if blocked.Code != http.StatusTooManyRequests {
				t.Fatalf("blocked status = %d, want %d; body = %s", blocked.Code, http.StatusTooManyRequests, blocked.Body.String())
			}

			if calls != 5 {
				t.Fatalf("handler calls = %d, want 5", calls)
			}

			if err := limiter.CheckPasswordLogin(authRateLimitRequest("203.0.113.200"), test.wantEmail); err == nil {
				t.Fatalf("CheckPasswordLogin(%q) error = nil, want identity bucket limited", test.wantEmail)
			}
		})
	}
}

func TestAuthRateLimiterMixedCaseDuplicateCannotBypassIdentityBucket(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	calls := 0
	handler := api.Handle(limiter.LimitPasswordLogin(func(http.ResponseWriter, *http.Request) error {
		calls++

		return api.Error(http.StatusUnauthorized, "invalid_credentials", "Invalid credentials", "Email or password is incorrect.")
	}))

	for i := range 6 {
		body := `{"email":"decoy` + strconv.Itoa(i) + `@example.com","Email":"victim@example.com","password":"wrong-password"}`
		request := authRateLimitJSONRequest("203.0.113."+strconv.Itoa(10+i), "/v1/auth/password", body)
		response := httptest.NewRecorder()
		handler(response, request)

		if i < 5 && response.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want %d; body = %s", i+1, response.Code, http.StatusUnauthorized, response.Body.String())
		}

		if i == 5 && response.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d status = %d, want %d; body = %s", i+1, response.Code, http.StatusTooManyRequests, response.Body.String())
		}
	}

	if calls != 5 {
		t.Fatalf("handler calls = %d, want 5", calls)
	}
}

func TestAuthRateLimiterEmailExtractionRejectsUnusableIdentity(t *testing.T) {
	t.Parallel()

	oversizedBody := `{"email":"user@example.com","padding":"` + strings.Repeat("x", 1<<20) + `"}`
	tests := []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
		wantCode    string
	}{
		{name: "malformed json", body: `{"email":`, contentType: api.JSONContentType, wantStatus: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "non object json", body: `["user@example.com"]`, contentType: api.JSONContentType, wantStatus: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "multiple objects", body: `{"email":"user@example.com"} {"email":"other@example.com"}`, contentType: api.JSONContentType, wantStatus: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "wrong content type", body: `{"email":"user@example.com"}`, contentType: "text/plain", wantStatus: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "missing email", body: `{"password":"secret"}`, contentType: api.JSONContentType, wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_error"},
		{name: "non string email", body: `{"email":123}`, contentType: api.JSONContentType, wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_error"},
		{name: "nested email object", body: `{"email":{"value":"user@example.com"}}`, contentType: api.JSONContentType, wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_error"},
		{name: "empty email", body: `{"email":" "}`, contentType: api.JSONContentType, wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_error"},
		{name: "too long email", body: `{"email":"` + strings.Repeat("a", 245) + `@example.com"}`, contentType: api.JSONContentType, wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_error"},
		{name: "whitespace email", body: `{"email":"user name@example.com"}`, contentType: api.JSONContentType, wantStatus: http.StatusUnprocessableEntity, wantCode: "validation_error"},
		{name: "oversized body", body: oversizedBody, contentType: api.JSONContentType, wantStatus: http.StatusBadRequest, wantCode: "bad_request"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
			request := authRateLimitJSONRequest("203.0.113.10", "/v1/auth/email-challenges", test.body)
			request.Header.Set("Content-Type", test.contentType)

			calls := 0
			handler := api.Handle(limiter.LimitEmailChallengeSend(func(w http.ResponseWriter, _ *http.Request) error {
				calls++

				w.WriteHeader(http.StatusAccepted)

				return nil
			}))

			response := httptest.NewRecorder()
			handler(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.wantStatus, response.Body.String())
			}

			if calls != 0 {
				t.Fatalf("handler calls = %d, want 0", calls)
			}

			assertBodyContains(t, response, test.wantCode)
		})
	}
}

func TestAuthRateLimiterEmailCodeWrapperRecordsUnauthorizedFailures(t *testing.T) {
	t.Parallel()

	limiter := middleware.NewAuthRateLimiter(requestIPResolver{})
	request := authRateLimitRequest("203.0.113.10")
	request.SetPathValue("id", "00000000-0000-4000-8000-000000000001")

	handler := api.Handle(limiter.LimitEmailCodeVerification(func(http.ResponseWriter, *http.Request) error {
		return api.Error(http.StatusUnauthorized, "invalid_email_code", "Invalid email code", "The email code is invalid.")
	}))

	for range 5 {
		response := httptest.NewRecorder()
		handler(response, request)

		if response.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized status = %d, want %d", response.Code, http.StatusUnauthorized)
		}
	}

	blocked := httptest.NewRecorder()
	handler(blocked, request)

	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
}

type requestIPResolver struct{}

func (requestIPResolver) Resolve(r *http.Request) string {
	return r.Header.Get("X-Test-Ip")
}

func authRateLimitRequest(ip string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/password", nil)
	request.Header.Set("X-Test-Ip", ip)

	return request
}

func authRateLimitJSONRequest(ip, path, body string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", api.JSONContentType)
	request.Header.Set("X-Test-Ip", ip)

	return request
}

func assertBodyContains(t *testing.T, response *httptest.ResponseRecorder, value string) {
	t.Helper()

	if !strings.Contains(response.Body.String(), value) {
		t.Fatalf("body = %q, want to contain %q", response.Body.String(), value)
	}
}

func assertAuthRateLimited(t *testing.T, limiter *middleware.AuthRateLimiter, request *http.Request, err error) {
	t.Helper()

	if err == nil {
		t.Fatal("rate limit error = nil, want limit exceeded")
	}

	response := httptest.NewRecorder()
	if !limiter.WriteExceeded(response, request, err) {
		t.Fatalf("WriteExceeded() = false for error %v", err)
	}

	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusTooManyRequests, response.Body.String())
	}

	if got := response.Header().Get("Retry-After"); got == "" {
		t.Fatal("missing Retry-After header")
	}
}

func TestAuthRateLimiterCountsOnlyAuthFailures(t *testing.T) {
	t.Parallel()

	tests := []authRateLimitScenario{
		{name: "success", status: http.StatusAccepted, path: "/v1/auth/email-challenges"},
		{name: "validation", status: http.StatusUnprocessableEntity, path: "/v1/auth/password"},
		{name: "oauth success redirect", status: http.StatusSeeOther, location: "https://app.example.test/auth/complete?auth=oauth", path: "/auth/google/callback"},
		{name: "unauthorized failure", status: http.StatusUnauthorized, path: "/v1/auth/password", limited: true},
		{name: "forbidden failure", status: http.StatusForbidden, path: "/v1/auth/password", limited: true},
		{name: "oauth error redirect", status: http.StatusSeeOther, location: "https://app.example.test/auth/complete?auth_error=email_not_verified", path: "/auth/google/callback", limited: true},
		{name: "recent auth oauth error redirect", status: http.StatusSeeOther, location: "https://app.example.test/auth/recent/complete?recent_auth_error=oauth_failed", path: "/auth/google/callback", limited: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assertAuthRateLimitScenario(t, test)
		})
	}
}

func assertAuthRateLimitScenario(t *testing.T, test authRateLimitScenario) {
	t.Helper()

	calls := 0
	handler := middleware.NewAuthRateLimiter(fakeClientIPResolver{ip: middlewareTestDeniedIP}).
		FailureMiddleware("failure-test", middleware.NewRateLimiter(5, 15*time.Minute))(func(w http.ResponseWriter, _ *http.Request) {
		calls++

		if test.location != "" {
			w.Header().Set("Location", test.location)
		}

		w.WriteHeader(test.status)
	})

	for range 5 {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, test.path, nil))

		if response.Code != test.status {
			t.Fatalf("pre-limit status = %d, want %d; body = %s", response.Code, test.status, response.Body.String())
		}
	}

	response := httptest.NewRecorder()
	handler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, test.path, nil))

	if test.limited {
		if response.Code != http.StatusTooManyRequests {
			t.Fatalf("sixth status = %d, want %d; body = %s", response.Code, http.StatusTooManyRequests, response.Body.String())
		}

		if got := response.Header().Get("Retry-After"); got == "" {
			t.Fatal("sixth response missing Retry-After")
		}

		if calls != 5 {
			t.Fatalf("handler calls = %d, want 5", calls)
		}

		return
	}

	if response.Code != test.status {
		t.Fatalf("sixth status = %d, want %d; body = %s", response.Code, test.status, response.Body.String())
	}

	if calls != 6 {
		t.Fatalf("handler calls = %d, want 6", calls)
	}
}

func TestRecentAuthRateLimitersDenySixthRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    string
		limiter func(fakeClientIPResolver) func(http.HandlerFunc) http.HandlerFunc
	}{
		{
			name: "password",
			path: "/v1/auth/recent/password",
			limiter: func(resolver fakeClientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
				return middleware.RateLimitRecentAuthPassword(resolver)
			},
		},
		{
			name: "email challenge",
			path: "/v1/auth/recent/email-challenges",
			limiter: func(resolver fakeClientIPResolver) func(http.HandlerFunc) http.HandlerFunc {
				return middleware.RateLimitRecentEmailAuth(resolver)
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

	emailChallengeCalls := 0
	emailChallengeHandler := middleware.RateLimitRecentEmailAuth(fakeClientIPResolver{ip: middlewareTestDeniedIP})(func(w http.ResponseWriter, _ *http.Request) {
		emailChallengeCalls++

		w.WriteHeader(http.StatusNoContent)
	})

	for range 5 {
		response := httptest.NewRecorder()
		passwordHandler(response, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/recent/password", nil))

		if response.Code != http.StatusNoContent {
			t.Fatalf("password status = %d, want %d", response.Code, http.StatusNoContent)
		}
	}

	magicResponse := httptest.NewRecorder()
	emailChallengeHandler(magicResponse, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/recent/email-challenges", nil))

	if magicResponse.Code != http.StatusNoContent {
		t.Fatalf("email challenge status = %d, want %d", magicResponse.Code, http.StatusNoContent)
	}

	passwordResponse := httptest.NewRecorder()
	passwordHandler(passwordResponse, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/recent/password", nil))

	if passwordResponse.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth password status = %d, want %d", passwordResponse.Code, http.StatusTooManyRequests)
	}

	if passwordCalls != 5 || emailChallengeCalls != 1 {
		t.Fatalf("handler calls = password %d magic %d, want 5 and 1", passwordCalls, emailChallengeCalls)
	}
}
