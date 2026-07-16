package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// DatabaseCleanupRepository defines bounded maintenance operations for expired auth state.
// consumeriface:ignore
type DatabaseCleanupRepository interface {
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
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin expired email challenge cleanup: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	type expiredChallenge struct {
		ID      string                          `db:"id"`
		UserID  *string                         `db:"user_id"`
		Purpose model.EmailAuthChallengePurpose `db:"purpose"`
	}

	var challenges []expiredChallenge
	if err := tx.SelectContext(ctx, &challenges, `
		SELECT id, user_id, purpose
		FROM email_auth_challenges
		WHERE expires_at <= $1
		ORDER BY expires_at ASC, id ASC
		LIMIT $2
	`, expiredAt, limit); err != nil {
		return 0, fmt.Errorf("select expired email challenge batch: %w", err)
	}

	if len(challenges) == 0 {
		if err := tx.Commit(); err != nil {
			return 0, fmt.Errorf("commit empty email challenge cleanup: %w", err)
		}

		return 0, nil
	}

	challengeIDs := make([]string, 0, len(challenges))
	emailChangeOwners := make(map[string]struct{})

	for _, challenge := range challenges {
		challengeIDs = append(challengeIDs, challenge.ID)
		if challenge.Purpose == model.EmailAuthChallengePurposeEmailChange && challenge.UserID != nil {
			emailChangeOwners[*challenge.UserID] = struct{}{}
		}
	}

	ownerIDs := make([]string, 0, len(emailChangeOwners))
	for ownerID := range emailChangeOwners {
		ownerIDs = append(ownerIDs, ownerID)
	}

	sort.Strings(ownerIDs)

	for _, ownerID := range ownerIDs {
		if err := lockUser(ctx, tx, ownerID, ErrUserNotFound); err != nil && !errors.Is(err, ErrUserNotFound) {
			return 0, fmt.Errorf("lock expired email challenge owner: %w", err)
		}
	}

	query, args, err := sqlx.In(`DELETE FROM email_auth_challenges WHERE id IN (?) AND expires_at <= ?`, challengeIDs, expiredAt)
	if err != nil {
		return 0, fmt.Errorf("build expired email challenge deletion: %w", err)
	}

	result, err := tx.ExecContext(ctx, tx.Rebind(query), args...)
	if err != nil {
		return 0, fmt.Errorf("delete expired email challenges: %w", err)
	}

	if len(ownerIDs) > 0 {
		query, args, err = sqlx.In(`
			UPDATE users SET pending_email = NULL
			WHERE id IN (?)
			AND NOT EXISTS (
				SELECT 1 FROM email_auth_challenges
				WHERE email_auth_challenges.user_id = users.id
				AND email_auth_challenges.purpose = ?
				AND email_auth_challenges.expires_at > ?
			)
		`, ownerIDs, model.EmailAuthChallengePurposeEmailChange, expiredAt)
		if err != nil {
			return 0, fmt.Errorf("build expired pending email cleanup: %w", err)
		}

		if _, err := tx.ExecContext(ctx, tx.Rebind(query), args...); err != nil {
			return 0, fmt.Errorf("clear expired pending emails: %w", err)
		}
	}

	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("check deleted email challenge rows: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit email challenge cleanup: %w", err)
	}

	return deleted, nil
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
