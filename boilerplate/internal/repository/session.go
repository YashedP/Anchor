package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrSessionNotFound = errors.New("session not found")

const sessionColumns = "id, user_id, token_hash, user_agent, ip_address, expires_at, revoked_at, created_at, last_seen_at, recent_auth_verified_at"

// SessionRepository defines persistence operations for sessions.
// consumeriface:ignore
type SessionRepository interface {
	Create(ctx context.Context, session *model.Session) error
	ByID(ctx context.Context, id string) (*model.Session, error)
	ByTokenHash(ctx context.Context, tokenHash string) (*model.Session, error)
	ListByUser(ctx context.Context, userID string) ([]*model.Session, error)
	UpdateLastSeenIfStale(ctx context.Context, id string, lastSeenAt, staleBefore timestamp.Time) (bool, error)
	UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) error
	Revoke(ctx context.Context, id string, revokedAt timestamp.Time) error
	RevokeByIDAndUser(ctx context.Context, id, userID string, revokedAt timestamp.Time) error
	RevokeByTokenHash(ctx context.Context, tokenHash string, revokedAt timestamp.Time) error
}

type sessionRepository struct {
	db *sqlx.DB
}

var _ SessionRepository = (*sessionRepository)(nil)

func NewSessionRepository(db *sqlx.DB) *sessionRepository {
	return &sessionRepository{db: db}
}

func (r *sessionRepository) Create(ctx context.Context, session *model.Session) error {
	query := `
		INSERT INTO sessions (
			id, user_id, token_hash, user_agent, ip_address,
			expires_at, revoked_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`

	_, err := r.db.ExecContext(ctx,
		query,
		session.ID,
		session.UserID,
		session.TokenHash,
		session.UserAgent,
		session.IPAddress,
		session.ExpiresAt,
		session.RevokedAt,
		session.CreatedAt,
		session.LastSeenAt,
		session.RecentAuthVerifiedAt,
	)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}

	return nil
}

func (r *sessionRepository) ByID(ctx context.Context, id string) (*model.Session, error) {
	session := &model.Session{}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE id = $1`

	err := r.db.GetContext(ctx, session, query, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("get session by id: %w", err)
	}

	return session, nil
}

func (r *sessionRepository) ByTokenHash(ctx context.Context, tokenHash string) (*model.Session, error) {
	session := &model.Session{}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE token_hash = $1`

	err := r.db.GetContext(ctx, session, query, tokenHash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("get session by token hash: %w", err)
	}

	return session, nil
}

func (r *sessionRepository) ListByUser(ctx context.Context, userID string) ([]*model.Session, error) {
	sessions := []*model.Session{}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE user_id = $1 ORDER BY last_seen_at DESC, created_at DESC`

	if err := r.db.SelectContext(ctx, &sessions, query, userID); err != nil {
		return nil, fmt.Errorf("list sessions by user: %w", err)
	}

	return sessions, nil
}

func (r *sessionRepository) UpdateLastSeenIfStale(ctx context.Context, id string, lastSeenAt, staleBefore timestamp.Time) (bool, error) {
	query := `UPDATE sessions SET last_seen_at = $1 WHERE id = $2 AND last_seen_at < $3`

	result, err := r.db.ExecContext(ctx, query, lastSeenAt, id, staleBefore)
	if err != nil {
		return false, fmt.Errorf("update session last seen: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check updated session last seen rows: %w", err)
	}

	return rows > 0, nil
}

func (r *sessionRepository) UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) error {
	query := `UPDATE sessions SET recent_auth_verified_at = $1 WHERE id = $2 AND user_id = $3`

	result, err := r.db.ExecContext(ctx, query, verifiedAt, id, userID)
	if err != nil {
		return fmt.Errorf("update recent auth verified at: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

func (r *sessionRepository) Revoke(ctx context.Context, id string, revokedAt timestamp.Time) error {
	query := `UPDATE sessions SET revoked_at = $1 WHERE id = $2`

	result, err := r.db.ExecContext(ctx, query, revokedAt, id)
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

func (r *sessionRepository) RevokeByIDAndUser(ctx context.Context, id, userID string, revokedAt timestamp.Time) error {
	query := `UPDATE sessions SET revoked_at = COALESCE(revoked_at, $1) WHERE id = $2 AND user_id = $3`

	result, err := r.db.ExecContext(ctx, query, revokedAt, id, userID)
	if err != nil {
		return fmt.Errorf("revoke session by id and user: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

func (r *sessionRepository) RevokeByTokenHash(ctx context.Context, tokenHash string, revokedAt timestamp.Time) error {
	query := `UPDATE sessions SET revoked_at = $1 WHERE token_hash = $2`

	result, err := r.db.ExecContext(ctx, query, revokedAt, tokenHash)
	if err != nil {
		return fmt.Errorf("revoke session by token hash: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

func requireAffectedRows(result sql.Result, zeroRowsErr error) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check affected rows: %w", err)
	}

	if rows == 0 {
		return zeroRowsErr
	}

	return nil
}
