//nolint:paralleltest // Replaces the process-wide logger.
package middleware_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/middleware"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// linesOf runs work and returns the lines it logged, by message.
func linesOf(t *testing.T, work func()) map[string]map[string]any {
	t.Helper()

	var logs strings.Builder

	previous := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	work()

	lines := map[string]map[string]any{}

	for raw := range strings.Lines(logs.String()) {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}

		message, _ := line["msg"].(string)
		lines[message] = line
	}

	return lines
}

// Hypothesis: the request line does not say who made the request, or which
// limiter turned them away.
func TestRequestLineNamesCallerAndLimiter(t *testing.T) {
	authCookies := httpcookie.NewAuthCookies(&config.Config{})
	tokens := newMiddlewareAccessTokens(t)
	denied := testAPIKeyRateLimiters()
	denied.PerUser = &recordingLimiter{denyAll: true}

	session := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: authCookies.AccessTokenCookieName(), Value: issueMiddlewareToken(t, tokens)})
	}
	key := func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+validRawAPIKeyForTest("ak000000000000000001"))
	}

	for name, test := range map[string]struct {
		limiters middleware.APIKeyRateLimiters
		prepare  func(*http.Request)
		want     map[string]any
	}{
		"anonymous": {testAPIKeyRateLimiters(), func(*http.Request) {}, map[string]any{"user_id": nil, "session_id": nil, "api_key_id": nil, "limiter": nil}},
		"session":   {testAPIKeyRateLimiters(), session, map[string]any{"user_id": "user-1", "session_id": "session-1", "api_key_id": nil}},
		"API key":   {testAPIKeyRateLimiters(), key, map[string]any{"user_id": "key-user", "api_key_id": "key-1", "session_id": nil}},
		"limited": {denied, key, map[string]any{
			"user_id": "key-user", "api_key_id": "key-1", "limiter": "api_key_per_user", "problem_code": "rate_limited", "status": 429.0,
		}},
	} {
		handler := middleware.Chain(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
			telemetry.HTTPMiddleware(),
			middleware.RequestLogging(fakeClientIPResolver{ip: "127.0.0.1"}),
			middleware.APIKeyAuthMiddleware(fakeAPIKeyAuthenticator{key: &model.APIKey{ID: "key-1", UserID: "key-user"}},
				middlewareTestAPIKeyPrefix, fakeClientIPResolver{ip: "127.0.0.1"}, test.limiters, testBearerRoutePolicy()),
			middleware.AuthMiddleware(tokens, authCookies),
		)

		line := linesOf(t, func() {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/goals", nil)
			test.prepare(request)
			handler.ServeHTTP(httptest.NewRecorder(), request)
		})["http request"]

		for field, want := range test.want {
			if line[field] != want {
				t.Errorf("%s: %s = %v, want %v", name, field, line[field], want)
			}
		}
	}
}

// Hypothesis: a sign-in limit that is reached does not say which of the
// thirteen it was.
func TestSignInLimiterIsNamed(t *testing.T) {
	limiter := middleware.NewAuthRateLimiter(fakeClientIPResolver{ip: "127.0.0.1"})
	handler := telemetry.HTTPMiddleware()(middleware.RequestLogging(fakeClientIPResolver{ip: "127.0.0.1"})(
		api.Handle(limiter.LimitPasswordLogin(func(http.ResponseWriter, *http.Request) error {
			return api.Error(http.StatusUnauthorized, "invalid_credentials", "", "")
		}))))

	const tries = 6

	lines := linesOf(t, func() {
		for range tries {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/auth/password", strings.NewReader(`{"email":"a@example.com"}`))
			handler.ServeHTTP(httptest.NewRecorder(), request)
		}
	})

	if warning := lines["rate limit exceeded"]; warning["limiter"] != limiterName || warning["retry_after_s"] != 900.0 {
		t.Errorf("warning = %v", warning)
	}

	if line := lines["http request"]; line["limiter"] != limiterName || line["problem_code"] != "rate_limited" {
		t.Errorf("request line = %v", line)
	}
}
