package model

import "time"

const (
	OAuthProviderGoogle = "google"
	OAuthProviderGitHub = "github"
)

type AuthIdentity struct {
	ID                    string     `db:"id"                      json:"id"`
	UserID                string     `db:"user_id"                 json:"-"`
	Provider              string     `db:"provider"                json:"provider"`
	ProviderSubject       string     `db:"provider_subject"        json:"-"`
	ProviderEmail         string     `db:"provider_email"          json:"provider_email"`
	ProviderEmailVerified bool       `db:"provider_email_verified" json:"provider_email_verified"`
	CreatedAt             time.Time  `db:"created_at"              json:"connected_at"`
	UpdatedAt             time.Time  `db:"updated_at"              json:"-"`
	LastUsedAt            *time.Time `db:"last_used_at"            json:"last_used_at,omitempty"`
}

func IsOAuthProvider(provider string) bool {
	switch provider {
	case OAuthProviderGoogle, OAuthProviderGitHub:
		return true
	default:
		return false
	}
}
