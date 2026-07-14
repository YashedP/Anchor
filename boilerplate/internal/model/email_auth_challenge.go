package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type EmailAuthChallengePurpose string

const (
	EmailAuthChallengePurposeSignIn     EmailAuthChallengePurpose = "sign_in"
	EmailAuthChallengePurposeRecentAuth EmailAuthChallengePurpose = "recent_auth"
)

type EmailAuthChallenge struct {
	ID                string                    `db:"id"`
	UserID            *string                   `db:"user_id"`
	SessionID         *string                   `db:"session_id"`
	Email             string                    `db:"email"`
	Purpose           EmailAuthChallengePurpose `db:"purpose"`
	BrowserSecretHash string                    `db:"browser_secret_hash"`
	CodeHash          string                    `db:"code_hash"`
	FailedAttempts    int                       `db:"failed_attempts"`
	ExpiresAt         timestamp.Time            `db:"expires_at"`
	CreatedAt         timestamp.Time            `db:"created_at"`
}
