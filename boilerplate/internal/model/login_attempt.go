package model

import (
	"time"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	LoginAttemptStatusPending   = "pending"
	LoginAttemptStatusApproved  = "approved"
	LoginAttemptStatusCompleted = "completed"
	LoginAttemptStatusExpired   = "expired"

	LoginAttemptPurposeSignIn     = "sign_in"
	LoginAttemptPurposeRecentAuth = "recent_auth"
)

type LoginAttempt struct {
	ID             string          `db:"id"`
	UserID         string          `db:"user_id"`
	SessionID      *string         `db:"session_id"`
	Email          string          `db:"email"`
	Purpose        string          `db:"purpose"`
	SecretHash     string          `db:"secret_hash"`
	MagicTokenHash string          `db:"magic_token_hash"`
	Status         string          `db:"status"`
	ExpiresAt      timestamp.Time  `db:"expires_at"`
	ApprovedAt     *timestamp.Time `db:"approved_at"`
	CompletedAt    *timestamp.Time `db:"completed_at"`
	CreatedAt      timestamp.Time  `db:"created_at"`
}

func (a *LoginAttempt) EffectiveStatus(now time.Time) string {
	if a.Status != LoginAttemptStatusCompleted && !a.ExpiresAt.After(now) {
		return LoginAttemptStatusExpired
	}

	return a.Status
}
