package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrTokenNotFound = errors.New("token not found")
	ErrTokenExpired  = errors.New("token has expired")
	ErrTokenUsed     = errors.New("token has already been used")
)

const tokenColumns = "id, user_id, session_id, type, token_hash, expires_at, used_at, created_at" //nolint:gosec // SQL column list, not credential material.

// TokenRepository defines persistence operations for tokens.
// consumeriface:ignore
type TokenRepository interface {
	Create(ctx context.Context, token *model.Token) error
	ConsumeToken(ctx context.Context, tokenHash string, expectedType model.TokenType) (*model.Token, error)
	DeleteByUserAndType(ctx context.Context, userID string, tokenType model.TokenType) error
	ReplaceByUserAndType(ctx context.Context, token *model.Token) error
}

type tokenRepository struct {
	db *sqlx.DB
}

var _ TokenRepository = (*tokenRepository)(nil)

func NewTokenRepository(db *sqlx.DB) *tokenRepository {
	return &tokenRepository{db: db}
}

func (r *tokenRepository) Create(ctx context.Context, token *model.Token) error {
	return insertToken(ctx, r.db, token)
}

func insertToken(ctx context.Context, executor sqlExecutor, token *model.Token) error {
	if token.ID == "" {
		token.ID = uuid.New().String()
	}

	if token.CreatedAt.IsZero() {
		token.CreatedAt = timestamp.Now()
	}

	query := `
		INSERT INTO tokens (id, user_id, session_id, type, token_hash, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`

	_, err := executor.ExecContext(ctx, query,
		token.ID,
		token.UserID,
		token.SessionID,
		token.Type,
		token.TokenHash,
		token.ExpiresAt,
		token.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("create token: %w", err)
	}

	return nil
}

// ConsumeToken atomically marks token as used and returns it
// This prevents race conditions where two requests could use the same token
// Only the first request will succeed, the second will get ErrTokenNotFound
func (r *tokenRepository) ConsumeToken(ctx context.Context, tokenHash string, expectedType model.TokenType) (*model.Token, error) {
	var t model.Token

	now := timestamp.Now()

	// Atomic UPDATE with RETURNING - only one request can succeed
	// This is a single database operation, preventing race conditions
	query := `
		UPDATE tokens
		SET used_at = $1
		WHERE token_hash = $2
		AND type = $3
		AND used_at IS NULL
		AND expires_at > $4
		RETURNING ` + tokenColumns + `
	`

	err := r.db.GetContext(ctx, &t, query, now, tokenHash, expectedType, now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrTokenNotFound
	case err != nil:
		return nil, fmt.Errorf("consume token: %w", err)
	}

	return &t, nil
}

func (r *tokenRepository) DeleteByUserAndType(ctx context.Context, userID string, tokenType model.TokenType) error {
	query := `DELETE FROM tokens WHERE user_id = $1 AND type = $2 AND used_at IS NULL`

	_, err := r.db.ExecContext(ctx, query, userID, tokenType)
	if err != nil {
		return fmt.Errorf("delete tokens by user and type: %w", err)
	}

	return nil
}

func (r *tokenRepository) ReplaceByUserAndType(ctx context.Context, token *model.Token) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin token replacement transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// SQLite lacks SELECT ... FOR UPDATE, so use a no-op update to acquire a
	// portable per-user write lock before replacing active tokens. A
	// PostgreSQL-only repository can replace this with SELECT ... FOR UPDATE.
	lockResult, err := tx.ExecContext(ctx, `UPDATE users SET id = id WHERE id = $1`, token.UserID)
	if err != nil {
		return fmt.Errorf("lock token owner: %w", err)
	}

	if err := requireAffectedRows(lockResult, ErrUserNotFound); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE user_id = $1 AND type = $2 AND used_at IS NULL`, token.UserID, token.Type); err != nil {
		return fmt.Errorf("delete previous tokens: %w", err)
	}

	if err := insertToken(ctx, tx, token); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit token replacement transaction: %w", err)
	}

	return nil
}

// CleanupExpired removes used and expired tokens older than the given duration.
// This is an optional maintenance operation for production environments.
//
// By design, tokens are NOT automatically deleted to maintain an audit trail.
// Call this method periodically if you need to clean up old tokens (e.g., via cron job).
//
// Example:
//
//	// Remove tokens older than 90 days
//	err := tokenRepo.CleanupExpired(90 * 24 * time.Hour)
//
// For most applications, this cleanup is not necessary. Only use it if:
//   - You have very high token generation volume
//   - You need to comply with data retention policies
//   - Your database storage is constrained
func (r *tokenRepository) CleanupExpired(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := timestamp.Now().Add(-olderThan)
	query := `
		DELETE FROM tokens
		WHERE (used_at IS NOT NULL AND used_at < $1)
		   OR (expires_at < $1)
	`

	result, err := r.db.ExecContext(ctx, query, cutoff)
	if err != nil {
		return 0, fmt.Errorf("cleanup expired tokens: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("check deleted token rows: %w", err)
	}

	return rowsAffected, nil
}
