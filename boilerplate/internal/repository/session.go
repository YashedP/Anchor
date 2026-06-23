package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
)

var ErrSessionNotFound = errors.New("session not found")

const sessionColumns = "id, user_id, token_hash, user_agent, ip_address, expires_at, revoked_at, created_at, last_seen_at"

// SessionRepository defines persistence operations for sessions.
// consumeriface:ignore
type SessionRepository interface {
	Create(ctx context.Context, session *model.Session) error
	ByTokenHash(ctx context.Context, tokenHash string) (*model.Session, error)
	UpdateLastSeen(ctx context.Context, id string, lastSeenAt time.Time) error
	Revoke(ctx context.Context, id string, revokedAt time.Time) error
	RevokeByTokenHash(ctx context.Context, tokenHash string, revokedAt time.Time) error
	RevokeAllForUser(ctx context.Context, userID string, revokedAt time.Time) error
	RevokeAllExcept(ctx context.Context, userID, sessionID string, revokedAt time.Time) error
	DeleteExpired(ctx context.Context, now time.Time) error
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
			expires_at, revoked_at, created_at, last_seen_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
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
	)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}

	return nil
}

func (r *sessionRepository) ByTokenHash(ctx context.Context, tokenHash string) (*model.Session, error) {
	session := &model.Session{}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE token_hash = $1`

	err := r.db.GetContext(ctx, session, query, tokenHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSessionNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("get session by token hash: %w", err)
	}

	return session, nil
}

func (r *sessionRepository) UpdateLastSeen(ctx context.Context, id string, lastSeenAt time.Time) error {
	query := `UPDATE sessions SET last_seen_at = $1 WHERE id = $2`

	result, err := r.db.ExecContext(ctx, query, lastSeenAt, id)
	if err != nil {
		return fmt.Errorf("update session last seen: %w", err)
	}

	return requireAffected(result, ErrSessionNotFound)
}

func (r *sessionRepository) Revoke(ctx context.Context, id string, revokedAt time.Time) error {
	query := `UPDATE sessions SET revoked_at = $1 WHERE id = $2`

	result, err := r.db.ExecContext(ctx, query, revokedAt, id)
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}

	return requireAffected(result, ErrSessionNotFound)
}

func (r *sessionRepository) RevokeByTokenHash(ctx context.Context, tokenHash string, revokedAt time.Time) error {
	query := `UPDATE sessions SET revoked_at = $1 WHERE token_hash = $2`

	result, err := r.db.ExecContext(ctx, query, revokedAt, tokenHash)
	if err != nil {
		return fmt.Errorf("revoke session by token hash: %w", err)
	}

	return requireAffected(result, ErrSessionNotFound)
}

func (r *sessionRepository) RevokeAllForUser(ctx context.Context, userID string, revokedAt time.Time) error {
	query := `UPDATE sessions SET revoked_at = $1 WHERE user_id = $2 AND revoked_at IS NULL`

	if _, err := r.db.ExecContext(ctx, query, revokedAt, userID); err != nil {
		return fmt.Errorf("revoke all user sessions: %w", err)
	}

	return nil
}

func (r *sessionRepository) RevokeAllExcept(ctx context.Context, userID, sessionID string, revokedAt time.Time) error {
	query := `UPDATE sessions SET revoked_at = $1 WHERE user_id = $2 AND id <> $3 AND revoked_at IS NULL`

	if _, err := r.db.ExecContext(ctx, query, revokedAt, userID, sessionID); err != nil {
		return fmt.Errorf("revoke other user sessions: %w", err)
	}

	return nil
}

func (r *sessionRepository) DeleteExpired(ctx context.Context, now time.Time) error {
	query := `DELETE FROM sessions WHERE expires_at <= $1`

	_, err := r.db.ExecContext(ctx, query, now)
	if err != nil {
		return fmt.Errorf("delete expired sessions: %w", err)
	}

	return nil
}

func requireAffected(result sql.Result, notFound error) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check affected rows: %w", err)
	}

	if rows == 0 {
		return notFound
	}

	return nil
}
