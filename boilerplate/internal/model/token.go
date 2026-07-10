package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type Token struct {
	ID        string         `db:"id"`
	UserID    string         `db:"user_id"`
	SessionID *string        `db:"session_id"`
	Type      TokenType      `db:"type"`
	TokenHash string         `db:"token_hash"`
	ExpiresAt timestamp.Time `db:"expires_at"`
	CreatedAt timestamp.Time `db:"created_at"`
}

type TokenType string

const (
	TokenTypeEmailChange    TokenType = "email_change"
	TokenTypeForgotPassword TokenType = "forgot_password"
)
