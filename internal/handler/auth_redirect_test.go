//nolint:testpackage // This file tests private oauth error mapping without exporting it.
package handler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/authredirect"
	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/identity"
)

var (
	errTestProviderRejectedEmail = errors.New("provider rejected email")
	errTestProviderRequestFailed = errors.New("provider request failed")
)

func TestOAuthErrorCodeEmailNotVerified(t *testing.T) {
	t.Parallel()

	if got := oauthErrorCode(identity.ErrEmailNotVerified); got != authredirect.ErrorEmailNotVerified {
		t.Fatalf("oauthErrorCode() = %q, want %q", got, authredirect.ErrorEmailNotVerified)
	}

	wrapped := errors.Join(errTestProviderRejectedEmail, identity.ErrEmailNotVerified)
	if got := oauthErrorCode(wrapped); got != authredirect.ErrorEmailNotVerified {
		t.Fatalf("oauthErrorCode() wrapped = %q, want %q", got, authredirect.ErrorEmailNotVerified)
	}
}

func TestOAuthIdentityErrorCode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want authredirect.ErrorCode
	}{
		{
			name: "verified email missing",
			err:  ErrProviderVerifiedEmailMissing,
			want: authredirect.ErrorEmailNotVerified,
		},
		{
			name: "wrapped verified email missing",
			err:  errors.Join(errTestProviderRejectedEmail, ErrProviderVerifiedEmailMissing),
			want: authredirect.ErrorEmailNotVerified,
		},
		{
			name: "provider identity unavailable",
			err:  ErrProviderIdentityUnavailable,
			want: authredirect.ErrorOAuthIdentityUnavailable,
		},
		{
			name: "network failure",
			err:  errTestProviderRequestFailed,
			want: authredirect.ErrorOAuthIdentityUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := oauthIdentityErrorCode(tt.err); got != tt.want {
				t.Fatalf("oauthIdentityErrorCode() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOAuthCallbackErrorRedirectURL(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{FrontendURL: "https://app.example.com"}

	if got, want := oauthCallbackErrorRedirectURL(cfg, oauthStateEnvelope{Mode: oauthModeSignIn}, authredirect.ErrorEmailNotVerified), "https://app.example.com/auth/complete?auth_error=email_not_verified"; got != want {
		t.Fatalf("oauthCallbackErrorRedirectURL() regular = %q, want %q", got, want)
	}

	if got, want := oauthCallbackErrorRedirectURL(cfg, oauthStateEnvelope{Mode: oauthModeRecentAuth}, authredirect.ErrorEmailNotVerified), "https://app.example.com/auth/recent/complete?recent_auth_error=email_not_verified"; got != want {
		t.Fatalf("oauthCallbackErrorRedirectURL() recent auth = %q, want %q", got, want)
	}
}

// Hypothesis: a failure of ours is logged as a refusal, or a refusal or a
// caller that went away as a failure of ours.
func TestOAuthFailureLevel(t *testing.T) {
	t.Parallel()

	gone, cancel := context.WithCancel(t.Context())
	cancel()

	for name, test := range map[string]struct {
		gone bool
		err  error
		want slog.Level
	}{
		"refusal":     {false, identity.ErrOAuthIdentityAlreadyLinked, slog.LevelWarn},
		"unexpected":  {false, errTestProviderRequestFailed, slog.LevelError},
		"caller gone": {true, errTestProviderRequestFailed, slog.LevelInfo},
	} {
		ctx := t.Context()
		if test.gone {
			ctx = gone
		}

		if got := oauthFailureLevel(ctx, test.err); got != test.want {
			t.Errorf("%s: level %v, want %v", name, got, test.want)
		}
	}
}

// Hypothesis: an unexpected error is logged by the handler and again by
// api.WriteError, or a refusal is logged by neither.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestRefusalIsLoggedAndUnexpectedErrorLeftToWriteError(t *testing.T) {
	for name, test := range map[string]struct {
		answer error
		lines  int
	}{
		"wrong password":  {mapPasswordLoginError(identity.ErrInvalidCredentials), 1},
		"unexpected":      {mapPasswordLoginError(errTestProviderRequestFailed), 0},
		"email taken":     {mapEmailChangeError(identity.ErrEmailAlreadyExists), 1},
		"email not sent":  {mapEmailChangeError(errTestProviderRequestFailed), 0},
		"revoked session": {mapPasswordChangeError(identity.ErrSessionNotActive), 1},
	} {
		var lines bytes.Buffer

		previous := slog.Default()

		slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
		logRefusal(t.Context(), test.answer, "refused")
		slog.SetDefault(previous)

		if got := strings.Count(lines.String(), "\n"); got != test.lines {
			t.Errorf("%s: %d lines, want %d", name, got, test.lines)
		}
	}
}
