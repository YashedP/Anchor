package repository

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// EmailAuthChallengeRepository owns creation of browser-bound email challenges.
// Cross-table verification and consumption are owned by AuthRepository.
// consumeriface:ignore
type EmailAuthChallengeRepository interface {
	Create(ctx context.Context, challenge *model.EmailAuthChallenge) error
}

type emailAuthChallengeRepository struct {
	db *sqlx.DB
}

var _ EmailAuthChallengeRepository = (*emailAuthChallengeRepository)(nil)

func NewEmailAuthChallengeRepository(db *sqlx.DB) *emailAuthChallengeRepository {
	return &emailAuthChallengeRepository{db: db}
}

func (r *emailAuthChallengeRepository) Create(ctx context.Context, challenge *model.EmailAuthChallenge) error {
	return insertEmailAuthChallenge(ctx, r.db, challenge)
}

func insertEmailAuthChallenge(ctx context.Context, executor sqlExecutor, challenge *model.EmailAuthChallenge) error {
	if challenge.ID == "" {
		challenge.ID = uuid.New().String()
	}

	if challenge.CreatedAt.IsZero() {
		challenge.CreatedAt = timestamp.Now()
	}

	_, err := executor.ExecContext(ctx, `
		INSERT INTO email_auth_challenges (
			id, user_id, session_id, email, purpose, browser_secret_hash,
			code_hash, failed_attempts, expires_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, challenge.ID, challenge.UserID, challenge.SessionID, challenge.Email, challenge.Purpose,
		challenge.BrowserSecretHash, challenge.CodeHash, challenge.FailedAttempts,
		challenge.ExpiresAt, challenge.CreatedAt)
	if err != nil {
		return fmt.Errorf("create email auth challenge: %w", err)
	}

	return nil
}
