package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

const AuthGrantTypePasswordReset = "password_reset"

type AuthGrant struct {
	ID        string          `db:"id"`
	UserID    string          `db:"user_id"`
	Type      string          `db:"type"`
	TokenHash string          `db:"token_hash"`
	ExpiresAt timestamp.Time  `db:"expires_at"`
	UsedAt    *timestamp.Time `db:"used_at"`
	CreatedAt timestamp.Time  `db:"created_at"`
}
