package repository

import (
	"context"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// DatabaseCleanupRepository defines bounded maintenance operations for expired auth state.
// consumeriface:ignore
type DatabaseCleanupRepository interface {
	DeleteExpiredTokens(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
	DeleteExpiredAuthGrants(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
	DeleteExpiredEmailAuthChallenges(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
	DeleteExpiredSessions(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error)
}

type databaseCleanupRepository struct {
	db *sqlx.DB
}

var _ DatabaseCleanupRepository = (*databaseCleanupRepository)(nil)

func NewDatabaseCleanupRepository(db *sqlx.DB) *databaseCleanupRepository {
	return &databaseCleanupRepository{db: db}
}

type expiredToken struct {
	ID   string          `db:"id"`
	Type model.TokenType `db:"type"`
}

func (r *databaseCleanupRepository) DeleteExpiredTokens(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin expired token cleanup transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockExpiredEmailChangeOwners(ctx, tx, expiredAt, limit); err != nil {
		return 0, err
	}

	var tokens []expiredToken
	if err := tx.SelectContext(ctx, &tokens, `
		SELECT id, type
		FROM tokens
		WHERE expires_at <= $1
		ORDER BY expires_at ASC, id ASC
		LIMIT $2
	`, expiredAt, limit); err != nil {
		return 0, fmt.Errorf("select expired token batch: %w", err)
	}

	if len(tokens) == 0 {
		if err := tx.Commit(); err != nil {
			return 0, fmt.Errorf("commit empty expired token cleanup transaction: %w", err)
		}

		return 0, nil
	}

	tokenIDs := make([]string, 0, len(tokens))

	emailChangeTokenIDs := make([]string, 0, len(tokens))
	for _, token := range tokens {
		tokenIDs = append(tokenIDs, token.ID)
		if token.Type == model.TokenTypeEmailChange {
			emailChangeTokenIDs = append(emailChangeTokenIDs, token.ID)
		}
	}

	if len(emailChangeTokenIDs) > 0 {
		if err := clearExpiredPendingEmails(ctx, tx, emailChangeTokenIDs, expiredAt); err != nil {
			return 0, err
		}
	}

	query, args, err := sqlx.In(`DELETE FROM tokens WHERE id IN (?) AND expires_at <= ?`, tokenIDs, expiredAt)
	if err != nil {
		return 0, fmt.Errorf("build expired token deletion: %w", err)
	}

	result, err := tx.ExecContext(ctx, tx.Rebind(query), args...)
	if err != nil {
		return 0, fmt.Errorf("delete expired token batch: %w", err)
	}

	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("check deleted expired token rows: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit expired token cleanup transaction: %w", err)
	}

	return deleted, nil
}

func lockExpiredEmailChangeOwners(ctx context.Context, tx *sqlx.Tx, expiredAt timestamp.Time, limit int) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE users
		SET id = id
		WHERE id IN (
			SELECT user_id
			FROM tokens
			WHERE type = $1 AND expires_at <= $2
			ORDER BY expires_at ASC, id ASC
			LIMIT $3
		)
	`, model.TokenTypeEmailChange, expiredAt, limit); err != nil {
		return fmt.Errorf("lock expired email change owners: %w", err)
	}

	return nil
}

func clearExpiredPendingEmails(ctx context.Context, tx *sqlx.Tx, tokenIDs []string, expiredAt timestamp.Time) error {
	query, args, err := sqlx.In(`
		UPDATE users
		SET pending_email = NULL
		WHERE id IN (
			SELECT user_id
			FROM tokens
			WHERE id IN (?)
			  AND type = ?
			  AND expires_at <= ?
		)
		AND NOT EXISTS (
			SELECT 1
			FROM tokens current_token
			WHERE current_token.user_id = users.id
			  AND current_token.type = ?
			  AND current_token.expires_at > ?
		)
	`, tokenIDs, model.TokenTypeEmailChange, expiredAt, model.TokenTypeEmailChange, expiredAt)
	if err != nil {
		return fmt.Errorf("build expired pending email cleanup: %w", err)
	}

	if _, err := tx.ExecContext(ctx, tx.Rebind(query), args...); err != nil {
		return fmt.Errorf("clear expired pending emails: %w", err)
	}

	return nil
}

func (r *databaseCleanupRepository) DeleteExpiredAuthGrants(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error) {
	return deleteExpiredBatch(ctx, r.db, `
		DELETE FROM auth_grants
		WHERE id IN (
			SELECT id FROM auth_grants
			WHERE expires_at <= $1
			ORDER BY expires_at ASC, id ASC
			LIMIT $2
		)
	`, expiredAt, limit, "auth grants")
}

func (r *databaseCleanupRepository) DeleteExpiredEmailAuthChallenges(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error) {
	return deleteExpiredBatch(ctx, r.db, `
		DELETE FROM email_auth_challenges
		WHERE id IN (
			SELECT id FROM email_auth_challenges
			WHERE expires_at <= $1
			ORDER BY expires_at ASC, id ASC
			LIMIT $2
		)
	`, expiredAt, limit, "email auth challenges")
}

func (r *databaseCleanupRepository) DeleteExpiredSessions(ctx context.Context, expiredAt timestamp.Time, limit int) (int64, error) {
	return deleteExpiredBatch(ctx, r.db, `
		DELETE FROM sessions
		WHERE id IN (
			SELECT id FROM sessions
			WHERE expires_at <= $1
			ORDER BY expires_at ASC, id ASC
			LIMIT $2
		)
	`, expiredAt, limit, "sessions")
}

func deleteExpiredBatch(
	ctx context.Context,
	database *sqlx.DB,
	query string,
	expiredAt timestamp.Time,
	limit int,
	resource string,
) (int64, error) {
	result, err := database.ExecContext(ctx, query, expiredAt, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired %s batch: %w", resource, err)
	}

	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("check deleted expired %s rows: %w", resource, err)
	}

	return deleted, nil
}
