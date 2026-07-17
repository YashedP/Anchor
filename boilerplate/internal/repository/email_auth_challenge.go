package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrEmailAuthChallengeOwnerChanged = errors.New("email auth challenge owner changed")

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
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin email auth challenge creation: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if challenge.UserID != nil {
		if err := lockUser(ctx, tx, *challenge.UserID, ErrUserNotFound); err != nil {
			return fmt.Errorf("lock email auth challenge owner: %w", err)
		}

		var currentEmail string

		err := tx.GetContext(ctx, &currentEmail, `SELECT email FROM users WHERE id = $1`, *challenge.UserID)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrUserNotFound
		case err != nil:
			return fmt.Errorf("load email auth challenge owner: %w", err)
		}

		if challenge.Purpose == model.EmailAuthChallengePurposeRecentAuth {
			challenge.Email = currentEmail
		} else if challenge.Email != currentEmail {
			return ErrEmailAuthChallengeOwnerChanged
		}
	}

	if err := insertEmailAuthChallenge(ctx, tx, challenge); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit email auth challenge creation: %w", err)
	}

	return nil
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
