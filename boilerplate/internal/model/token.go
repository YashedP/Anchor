package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type Token struct {
	ID        string          `db:"id"`
	UserID    string          `db:"user_id"`
	SessionID *string         `db:"session_id"`
	Type      TokenType       `db:"type"`
	TokenHash string          `db:"token_hash"`
	ExpiresAt timestamp.Time  `db:"expires_at"`
	UsedAt    *timestamp.Time `db:"used_at"`
	CreatedAt timestamp.Time  `db:"created_at"`
}

type TokenType string

const (
	TokenTypeEmailChange         TokenType = "email_change"
	TokenTypeForgotPassword      TokenType = "forgot_password"
	TokenTypeMagicLink           TokenType = "magic_link"
	TokenTypeRecentAuthMagicLink TokenType = "recent_auth_magic_link" //nolint:gosec // Token type identifier, not credential material.
)

func (t *Token) IsExpired() bool {
	return timestamp.Now().After(t.ExpiresAt.Time)
}

func (t *Token) IsUsed() bool {
	return t.UsedAt != nil
}

func (t *Token) IsValid() bool {
	return !t.IsExpired() && !t.IsUsed()
}
