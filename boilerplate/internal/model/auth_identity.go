package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type OAuthProvider string

const (
	OAuthProviderGoogle OAuthProvider = "google"
	OAuthProviderGitHub OAuthProvider = "github"
)

func IsOAuthProvider(provider OAuthProvider) bool {
	switch provider {
	case OAuthProviderGoogle, OAuthProviderGitHub:
		return true
	default:
		return false
	}
}

type AuthIdentity struct {
	ID              string          `db:"id"               json:"id"`
	UserID          string          `db:"user_id"          json:"-"`
	Provider        OAuthProvider   `db:"provider"         json:"provider"`
	ProviderSubject string          `db:"provider_subject" json:"-"`
	ProviderEmail   string          `db:"provider_email"   json:"provider_email"`
	CreatedAt       timestamp.Time  `db:"created_at"       json:"connected_at"`
	UpdatedAt       timestamp.Time  `db:"updated_at"       json:"-"`
	LastUsedAt      *timestamp.Time `db:"last_used_at"     json:"last_used_at,omitempty"`
}
