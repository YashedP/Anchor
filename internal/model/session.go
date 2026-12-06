package model

import (
	"time"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// Session is the server-side row anchoring one browser session: the session
// list, revocation, absolute expiry, last_seen_at, and recent auth.
type Session struct {
	ID     string `db:"id"`
	UserID string `db:"user_id"`
	// TokenHash is the SHA-256 hash of the current refresh token.
	TokenHash string `db:"token_hash"`
	// PreviousTokenHash is the hash of the refresh token that was presented to
	// obtain the current one. Only it may recover once from a lost response,
	// within the recovery window; that recovery consumes it and clears this
	// field, so a session whose current token came from a recovery has no
	// previous token. Every superseded token, this one included, is also kept
	// in superseded_refresh_tokens.
	PreviousTokenHash    *string        `db:"previous_token_hash"`
	UserAgent            string         `db:"user_agent"`
	IPAddress            string         `db:"ip_address"`
	ExpiresAt            timestamp.Time `db:"expires_at"`
	CreatedAt            timestamp.Time `db:"created_at"`
	LastSeenAt           timestamp.Time `db:"last_seen_at"`
	RecentAuthVerifiedAt timestamp.Time `db:"recent_auth_verified_at"`
}

func (s *Session) IsActive(now time.Time) bool {
	return s.ExpiresAt.After(now)
}

type RecentAuthState struct {
	Verified  bool            `json:"verified"`
	ExpiresAt *timestamp.Time `json:"expires_at"`
}

type SignInMethods struct {
	Password        PasswordSignInMethod  `json:"password"`
	EmailCode       EmailCodeSignInMethod `json:"email_code"`
	OAuthIdentities []*AuthIdentity       `json:"oauth_identities"`
}

type PasswordSignInMethod struct {
	Enabled bool `json:"enabled"`
}

type EmailCodeSignInMethod struct {
	Email string `json:"email"`
}

type SessionResponse struct {
	Authenticated bool `json:"authenticated"`
	// True when no valid access token was presented but a refresh-token cookie
	// was: call POST /v1/auth/refresh, then request the session again.
	RefreshRequired    bool                `json:"refresh_required"`
	RequiresOnboarding bool                `json:"requires_onboarding"`
	CSRFToken          string              `json:"csrf_token"`
	User               *UserResponse       `json:"user,omitempty"`
	Profile            *Profile            `json:"profile,omitempty"`
	Subscription       *Subscription       `json:"subscription,omitempty"`
	Entitlements       SessionEntitlements `json:"entitlements"`
	PublicConfig       SessionPublicConfig `json:"public_config"`
	RecentAuth         RecentAuthState     `json:"recent_auth"`
}

type SessionEntitlements struct {
	GoalLimit       int  `json:"goal_limit"`
	CanExport       bool `json:"can_export"`
	PrioritySupport bool `json:"priority_support"`
}

type SessionPublicConfig struct {
	AppName            string `json:"app_name"`
	AppEnv             string `json:"app_env"`
	AppURL             string `json:"app_url"`
	SupportEmail       string `json:"support_email"`
	BillingEnabled     bool   `json:"billing_enabled"`
	GoogleOAuthEnabled bool   `json:"google_oauth_enabled"`
	GitHubOAuthEnabled bool   `json:"github_oauth_enabled"`
}
