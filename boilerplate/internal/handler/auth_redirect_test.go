//nolint:testpackage // This file tests private auth redirect helpers without exporting them.
package handler

import (
	"testing"

	"github.com/YashedP/go-boilerplate/internal/config"
)

func TestAuthRedirectURLs(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{FrontendURL: "https://app.example.test"}

	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "magic link success",
			got:  authSuccessRedirectURL(cfg, authCompleteMagicLink),
			want: "https://app.example.test/auth/complete?auth=magic_link",
		},
		{
			name: "oauth sign in success",
			got:  authSuccessRedirectURL(cfg, authCompleteOAuth),
			want: "https://app.example.test/auth/complete?auth=oauth",
		},
		{
			name: "oauth connect success",
			got:  authSuccessRedirectURL(cfg, authCompleteOAuthConnect),
			want: "https://app.example.test/auth/complete?auth=oauth_connect",
		},
		{
			name: "regular auth error",
			got:  authErrorRedirectURL(cfg, "oauth_exchange_failed"),
			want: "https://app.example.test/auth/complete?auth_error=oauth_exchange_failed",
		},
		{
			name: "recent auth success",
			got:  recentAuthSuccessRedirectURL(cfg, authCompleteOAuth),
			want: "https://app.example.test/auth/recent/complete?recent_auth=oauth",
		},
		{
			name: "recent auth error",
			got:  recentAuthErrorRedirectURL(cfg, "oauth_exchange_failed"),
			want: "https://app.example.test/auth/recent/complete?recent_auth_error=oauth_exchange_failed",
		},
		{
			name: "oauth callback regular mode error",
			got:  oauthCallbackErrorRedirectURL(cfg, oauthStateEnvelope{Mode: oauthModeSignIn}, "oauth_exchange_failed"),
			want: "https://app.example.test/auth/complete?auth_error=oauth_exchange_failed",
		},
		{
			name: "oauth callback recent auth mode error",
			got:  oauthCallbackErrorRedirectURL(cfg, oauthStateEnvelope{Mode: oauthModeRecentAuth}, "oauth_exchange_failed"),
			want: "https://app.example.test/auth/recent/complete?recent_auth_error=oauth_exchange_failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.got != tt.want {
				t.Fatalf("redirect URL = %q, want %q", tt.got, tt.want)
			}
		})
	}
}
