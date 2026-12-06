//nolint:testpackage // This file tests private oauth error mapping without exporting it.
package handler

import (
	"errors"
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
