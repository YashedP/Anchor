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
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/httpcookie"
	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/middleware"
)

// Hypothesis (audit): the ended-session safety net swallows the handler's
// error when it answers 401, so a real fault on a request whose session had
// just ended leaves no trace in the logs; or the log line it adds carries the
// access token or a cookie.
//
//nolint:paralleltest // Replaces the process-global slog default.
func TestEndedSessionGuardLogsTheErrorItReplaces(t *testing.T) {
	var logs strings.Builder

	original := slog.Default()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(original) })

	const accessToken = "eyJhbGciOiJNTC1EU0EtNDQifQ.secret-payload.secret-signature" //nolint:gosec // Fake token proving it never reaches logs.

	guard := middleware.EndedSessionGuard(&currentSessionStub{err: identity.ErrSessionNotActive}, httpcookie.NewAuthCookies(&config.Config{}))
	handler := api.Handle(guard(func(http.ResponseWriter, *http.Request) error {
		return errHandlerFailed
	}))

	ctx := ctxkeys.Set(sessionAuthContext(), ctxkeys.RequestID, "request-123")
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/goals", nil)
	request.AddCookie(&http.Cookie{Name: "access_token", Value: accessToken})
	request.AddCookie(&http.Cookie{Name: "refresh_token", Value: "refresh-secret"})
	request.Header.Set("Authorization", "Bearer gbp_secret")

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}

	var found bool

	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}

		message, _ := entry["error"].(string)
		if entry["level"] == "WARN" && entry["request_id"] == "request-123" &&
			strings.Contains(message, errHandlerFailed.Error()) && entry["session_id"] == "session-1" {
			found = true
		}
	}

	if !found {
		t.Fatalf("logs = %s, want a warning with the swallowed error and request ID", logs.String())
	}

	for _, secret := range []string{accessToken, "secret-payload", "refresh-secret", "gbp_secret"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("logs contain a credential: %s", logs.String())
		}
	}
}
