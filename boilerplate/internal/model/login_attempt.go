package model

import "time"

const (
	LoginAttemptStatusPending   = "pending"
	LoginAttemptStatusApproved  = "approved"
	LoginAttemptStatusCompleted = "completed"
	LoginAttemptStatusExpired   = "expired"
)

type LoginAttempt struct {
	ID             string     `db:"id"`
	UserID         string     `db:"user_id"`
	Email          string     `db:"email"`
	SecretHash     string     `db:"secret_hash"`
	MagicTokenHash string     `db:"magic_token_hash"`
	Status         string     `db:"status"`
	ExpiresAt      time.Time  `db:"expires_at"`
	ApprovedAt     *time.Time `db:"approved_at"`
	CompletedAt    *time.Time `db:"completed_at"`
	CreatedAt      time.Time  `db:"created_at"`
}

func (a *LoginAttempt) EffectiveStatus(now time.Time) string {
	if a.Status != LoginAttemptStatusCompleted && !a.ExpiresAt.After(now) {
		return LoginAttemptStatusExpired
	}

	return a.Status
}
