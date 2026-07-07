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

var ErrLoginAttemptNotFound = errors.New("login attempt not found")

const loginAttemptColumns = "id, user_id, session_id, email, purpose, secret_hash, magic_token_hash, status, expires_at, approved_at, completed_at, created_at"

// LoginAttemptRepository defines persistence operations for login attempts.
// consumeriface:ignore
type LoginAttemptRepository interface {
	Create(ctx context.Context, attempt *model.LoginAttempt) error
	ByIDAndSecretHash(ctx context.Context, id, secretHash string) (*model.LoginAttempt, error)
	ByIDAndSecretHashForSession(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string) (*model.LoginAttempt, error)
	ApproveByMagicTokenHash(ctx context.Context, magicTokenHash string, purpose model.LoginAttemptPurpose, approvedAt timestamp.Time) (*model.LoginAttempt, error)
	ApproveByMagicTokenHashForSession(ctx context.Context, magicTokenHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, approvedAt timestamp.Time) (*model.LoginAttempt, error)
	Complete(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, completedAt timestamp.Time) (*model.LoginAttempt, error)
	CompleteForSession(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, completedAt timestamp.Time) (*model.LoginAttempt, error)
	CompleteForSessionAndRefreshRecentAuth(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, completedAt timestamp.Time) (*model.LoginAttempt, error)
	ExpirePendingForUser(ctx context.Context, userID string, purpose model.LoginAttemptPurpose) error
}

type loginAttemptRepository struct {
	db *sqlx.DB
}

var _ LoginAttemptRepository = (*loginAttemptRepository)(nil)

func NewLoginAttemptRepository(db *sqlx.DB) *loginAttemptRepository {
	return &loginAttemptRepository{db: db}
}

func (r *loginAttemptRepository) Create(ctx context.Context, attempt *model.LoginAttempt) error {
	if attempt.ID == "" {
		attempt.ID = uuid.New().String()
	}

	if attempt.Status == "" {
		attempt.Status = model.LoginAttemptStatusPending
	}

	if attempt.Purpose == "" {
		attempt.Purpose = model.LoginAttemptPurposeSignIn
	}

	if attempt.CreatedAt.IsZero() {
		attempt.CreatedAt = timestamp.Now()
	}

	query := `
		INSERT INTO login_attempts (
			id, user_id, session_id, email, purpose, secret_hash, magic_token_hash, status,
			expires_at, approved_at, completed_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`

	_, err := r.db.ExecContext(ctx,
		query,
		attempt.ID,
		attempt.UserID,
		attempt.SessionID,
		attempt.Email,
		attempt.Purpose,
		attempt.SecretHash,
		attempt.MagicTokenHash,
		attempt.Status,
		attempt.ExpiresAt,
		attempt.ApprovedAt,
		attempt.CompletedAt,
		attempt.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("create login attempt: %w", err)
	}

	return nil
}

func (r *loginAttemptRepository) ByIDAndSecretHash(ctx context.Context, id, secretHash string) (*model.LoginAttempt, error) {
	var attempt model.LoginAttempt

	query := `SELECT ` + loginAttemptColumns + ` FROM login_attempts WHERE id = $1 AND secret_hash = $2`

	err := r.db.GetContext(ctx, &attempt, query, id, secretHash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("get login attempt by id and secret: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) ByIDAndSecretHashForSession(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string) (*model.LoginAttempt, error) {
	var attempt model.LoginAttempt

	query := `SELECT ` + loginAttemptColumns + ` FROM login_attempts WHERE id = $1 AND secret_hash = $2 AND purpose = $3 AND user_id = $4 AND session_id = $5`

	err := r.db.GetContext(ctx, &attempt, query, id, secretHash, purpose, userID, sessionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("get login attempt by id secret and session: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) ApproveByMagicTokenHash(ctx context.Context, magicTokenHash string, purpose model.LoginAttemptPurpose, approvedAt timestamp.Time) (*model.LoginAttempt, error) {
	var attempt model.LoginAttempt

	query := `
		UPDATE login_attempts
		SET status = $1, approved_at = $2
		WHERE magic_token_hash = $3
		AND purpose = $4
		AND status = $5
		AND expires_at > $2
		RETURNING ` + loginAttemptColumns + `
	`

	err := r.db.GetContext(ctx, &attempt, query, model.LoginAttemptStatusApproved, approvedAt, magicTokenHash, purpose, model.LoginAttemptStatusPending)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("approve login attempt by magic token: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) ApproveByMagicTokenHashForSession(ctx context.Context, magicTokenHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, approvedAt timestamp.Time) (*model.LoginAttempt, error) {
	var attempt model.LoginAttempt

	query := `
		UPDATE login_attempts
		SET status = $1, approved_at = $2
		WHERE magic_token_hash = $3
		AND purpose = $4
		AND user_id = $5
		AND session_id = $6
		AND status = $7
		AND expires_at > $2
		RETURNING ` + loginAttemptColumns + `
	`

	err := r.db.GetContext(ctx, &attempt, query, model.LoginAttemptStatusApproved, approvedAt, magicTokenHash, purpose, userID, sessionID, model.LoginAttemptStatusPending)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("approve login attempt by magic token and session: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) Complete(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, completedAt timestamp.Time) (*model.LoginAttempt, error) {
	var attempt model.LoginAttempt

	query := `
		UPDATE login_attempts
		SET status = $1, completed_at = $2
		WHERE id = $3
		AND secret_hash = $4
		AND purpose = $5
		AND status = $6
		AND expires_at > $2
		RETURNING ` + loginAttemptColumns + `
	`

	err := r.db.GetContext(ctx, &attempt, query, model.LoginAttemptStatusCompleted, completedAt, id, secretHash, purpose, model.LoginAttemptStatusApproved)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("complete login attempt: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) CompleteForSession(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, completedAt timestamp.Time) (*model.LoginAttempt, error) {
	var attempt model.LoginAttempt

	query := `
		UPDATE login_attempts
		SET status = $1, completed_at = $2
		WHERE id = $3
		AND secret_hash = $4
		AND purpose = $5
		AND user_id = $6
		AND session_id = $7
		AND status = $8
		AND expires_at > $2
		RETURNING ` + loginAttemptColumns + `
	`

	err := r.db.GetContext(ctx, &attempt, query, model.LoginAttemptStatusCompleted, completedAt, id, secretHash, purpose, userID, sessionID, model.LoginAttemptStatusApproved)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("complete login attempt by session: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) CompleteForSessionAndRefreshRecentAuth(ctx context.Context, id, secretHash string, purpose model.LoginAttemptPurpose, userID, sessionID string, completedAt timestamp.Time) (*model.LoginAttempt, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin recent auth login attempt transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var attempt model.LoginAttempt

	err = tx.GetContext(ctx, &attempt, `
		UPDATE login_attempts
		SET status = $1, completed_at = $2
		WHERE id = $3
		AND secret_hash = $4
		AND purpose = $5
		AND user_id = $6
		AND session_id = $7
		AND status = $8
		AND expires_at > $2
		RETURNING `+loginAttemptColumns+`
	`, model.LoginAttemptStatusCompleted, completedAt, id, secretHash, purpose, userID, sessionID, model.LoginAttemptStatusApproved)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrLoginAttemptNotFound
	case err != nil:
		return nil, fmt.Errorf("complete recent auth login attempt: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET recent_auth_verified_at = $1
		WHERE id = $2
		AND user_id = $3
	`, completedAt, sessionID, userID)
	if err != nil {
		return nil, fmt.Errorf("refresh recent auth session: %w", err)
	}

	if err := requireAffectedRows(result, ErrLoginAttemptNotFound); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit recent auth login attempt transaction: %w", err)
	}

	return &attempt, nil
}

func (r *loginAttemptRepository) ExpirePendingForUser(ctx context.Context, userID string, purpose model.LoginAttemptPurpose) error {
	query := `
		UPDATE login_attempts
		SET status = $1
		WHERE user_id = $2
		AND purpose = $3
		AND status = $4
	`

	_, err := r.db.ExecContext(ctx, query, model.LoginAttemptStatusExpired, userID, purpose, model.LoginAttemptStatusPending)
	if err != nil {
		return fmt.Errorf("expire pending login attempts: %w", err)
	}

	return nil
}
