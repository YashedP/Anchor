package authredirect

import (
	"testing"

	"github.com/YashedP/go-boilerplate/internal/config"
)

func TestRedirectURLs(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{FrontendURL: "https://app.example.test"}

	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "regular auth success",
			got:  Success(cfg, ResultMagicLink),
			want: "https://app.example.test/auth/complete?auth=magic_link",
		},
		{
			name: "regular auth error",
			got:  Error(cfg, ErrorOAuthExchangeFailed),
			want: "https://app.example.test/auth/complete?auth_error=oauth_exchange_failed",
		},
		{
			name: "recent auth success",
			got:  RecentSuccess(cfg, ResultOAuth),
			want: "https://app.example.test/auth/recent/complete?recent_auth=oauth",
		},
		{
			name: "recent auth error",
			got:  RecentError(cfg, ErrorOAuthExchangeFailed),
			want: "https://app.example.test/auth/recent/complete?recent_auth_error=oauth_exchange_failed",
		},
		{
			name: "query value is encoded",
			got:  Error(cfg, ErrorCode("needs review")),
			want: "https://app.example.test/auth/complete?auth_error=needs+review",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if test.got != test.want {
				t.Fatalf("redirect URL = %q, want %q", test.got, test.want)
			}
		})
	}
}
