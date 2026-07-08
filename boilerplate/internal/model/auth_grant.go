package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type AuthGrantType string

const AuthGrantTypePasswordReset AuthGrantType = "password_reset"

type AuthGrant struct {
	ID        string          `db:"id"`
	UserID    string          `db:"user_id"`
	Type      AuthGrantType   `db:"type"`
	TokenHash string          `db:"token_hash"`
	ExpiresAt timestamp.Time  `db:"expires_at"`
	UsedAt    *timestamp.Time `db:"used_at"`
	CreatedAt timestamp.Time  `db:"created_at"`
}
