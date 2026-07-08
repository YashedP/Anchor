package model

import (
	"time"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type LoginAttemptStatus string

const (
	LoginAttemptStatusPending   LoginAttemptStatus = "pending"
	LoginAttemptStatusApproved  LoginAttemptStatus = "approved"
	LoginAttemptStatusCompleted LoginAttemptStatus = "completed"
	LoginAttemptStatusExpired   LoginAttemptStatus = "expired"
)

type LoginAttemptPurpose string

const (
	LoginAttemptPurposeSignIn     LoginAttemptPurpose = "sign_in"
	LoginAttemptPurposeRecentAuth LoginAttemptPurpose = "recent_auth"
)

type LoginAttempt struct {
	ID string `db:"id"`
	// UserID is nil for first-time magic-link attempts until the emailed link
	// proves mailbox ownership and provisions the account.
	UserID         *string             `db:"user_id"`
	SessionID      *string             `db:"session_id"`
	Email          string              `db:"email"`
	Purpose        LoginAttemptPurpose `db:"purpose"`
	SecretHash     string              `db:"secret_hash"`
	MagicTokenHash string              `db:"magic_token_hash"`
	Status         LoginAttemptStatus  `db:"status"`
	ExpiresAt      timestamp.Time      `db:"expires_at"`
	ApprovedAt     *timestamp.Time     `db:"approved_at"`
	CompletedAt    *timestamp.Time     `db:"completed_at"`
	CreatedAt      timestamp.Time      `db:"created_at"`
}

func (a *LoginAttempt) EffectiveStatus(now time.Time) LoginAttemptStatus {
	if a.Status != LoginAttemptStatusCompleted && !a.ExpiresAt.After(now) {
		return LoginAttemptStatusExpired
	}

	return a.Status
}
