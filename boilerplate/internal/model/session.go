package model

import (
	"time"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type Session struct {
	ID                   string          `db:"id"`
	UserID               string          `db:"user_id"`
	TokenHash            string          `db:"token_hash"`
	UserAgent            string          `db:"user_agent"`
	IPAddress            string          `db:"ip_address"`
	ExpiresAt            timestamp.Time  `db:"expires_at"`
	RevokedAt            *timestamp.Time `db:"revoked_at"`
	CreatedAt            timestamp.Time  `db:"created_at"`
	LastSeenAt           timestamp.Time  `db:"last_seen_at"`
	RecentAuthVerifiedAt timestamp.Time  `db:"recent_auth_verified_at"`
}

func (s *Session) IsActive(now time.Time) bool {
	return s.RevokedAt == nil && s.ExpiresAt.After(now)
}

type RecentAuthState struct {
	Verified  bool            `json:"verified"`
	ExpiresAt *timestamp.Time `json:"expires_at"`
}

type SignInMethods struct {
	Password        PasswordSignInMethod  `json:"password"`
	MagicLink       MagicLinkSignInMethod `json:"magic_link"`
	OAuthIdentities []*AuthIdentity       `json:"oauth_identities"`
}

type PasswordSignInMethod struct {
	Enabled bool `json:"enabled"`
}

type MagicLinkSignInMethod struct {
	Available bool   `json:"available"`
	Email     string `json:"email"`
}

type SessionResponse struct {
	Authenticated      bool                `json:"authenticated"`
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
	GoogleOAuthEnabled bool   `json:"google_oauth_enabled"`
	GitHubOAuthEnabled bool   `json:"github_oauth_enabled"`
}
