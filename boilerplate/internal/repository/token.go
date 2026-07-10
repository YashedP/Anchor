package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrTokenNotFound = errors.New("token not found")

// TokenRepository defines persistence operations for tokens.
// consumeriface:ignore
type TokenRepository interface {
	ReplaceByUserAndType(ctx context.Context, token *model.Token) error
}

type tokenRepository struct {
	db *sqlx.DB
}

var _ TokenRepository = (*tokenRepository)(nil)

func NewTokenRepository(db *sqlx.DB) *tokenRepository {
	return &tokenRepository{db: db}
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

func (r *tokenRepository) ReplaceByUserAndType(ctx context.Context, token *model.Token) error {
	if token.CreatedAt.IsZero() {
		token.CreatedAt = timestamp.Now()
	}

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

	if _, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE expires_at <= $1`, token.CreatedAt); err != nil {
		return fmt.Errorf("delete expired tokens: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE user_id = $1 AND type = $2`, token.UserID, token.Type); err != nil {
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
