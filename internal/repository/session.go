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

const sessionColumns = "id, user_id, token_hash, previous_token_hash, rotated_at, user_agent, ip_address, expires_at, created_at, last_seen_at, recent_auth_verified_at"

// SessionRepository defines persistence operations for sessions.
// consumeriface:ignore
//
//nolint:interfacebloat // Opaque-token lookups remain until the auth service stops using them.
type SessionRepository interface {
	Create(ctx context.Context, session *model.Session) error
	ByID(ctx context.Context, id string) (*model.Session, error)
	ByTokenHash(ctx context.Context, tokenHash string) (*model.Session, error)
	UpdateLastSeenIfStale(ctx context.Context, id string, lastSeenAt, staleBefore timestamp.Time) (bool, error)
	ActiveByIDAndUser(ctx context.Context, id, userID string, now timestamp.Time) (*model.Session, error)
	ActiveByPreviousTokenHash(ctx context.Context, tokenHash string, now timestamp.Time) (*model.Session, error)
	RotateRefreshToken(ctx context.Context, currentHash, newHash string, now timestamp.Time) (*model.Session, error)
	ListActiveByUser(ctx context.Context, userID string, now timestamp.Time) ([]*model.Session, error)
	UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) error
	DeleteByIDAndUser(ctx context.Context, id, userID string) error
	DeleteByIDAndPreviousTokenHash(ctx context.Context, id, tokenHash string) error
}

type sessionRepository struct {
	db *sqlx.DB
}

var _ SessionRepository = (*sessionRepository)(nil)

func NewSessionRepository(db *sqlx.DB) *sessionRepository {
	return &sessionRepository{db: db}
}

func (r *sessionRepository) Create(ctx context.Context, session *model.Session) error {
	return insertSession(ctx, r.db, session)
}

// insertSession accepts either the repository database or an existing transaction.
// Password recovery uses the latter so replacing the password, deleting prior
// sessions, and creating the new session remain one atomic state transition.
func insertSession(ctx context.Context, executor sqlExecutor, session *model.Session) error {
	query := `
		INSERT INTO sessions (
			id, user_id, token_hash, user_agent, ip_address,
			expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`

	if _, err := executor.ExecContext(ctx, query,
		session.ID,
		session.UserID,
		session.TokenHash,
		session.UserAgent,
		session.IPAddress,
		session.ExpiresAt,
		session.CreatedAt,
		session.LastSeenAt,
		session.RecentAuthVerifiedAt,
	); err != nil {
		return fmt.Errorf("insert session: %w", err)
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

// ActiveByIDAndUser loads an unexpired session owned by userID.
func (r *sessionRepository) ActiveByIDAndUser(ctx context.Context, id, userID string, now timestamp.Time) (*model.Session, error) {
	session := &model.Session{}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE id = $1 AND user_id = $2 AND expires_at > $3`

	err := r.db.GetContext(ctx, session, query, id, userID, now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("get active session by id and user: %w", err)
	}

	return session, nil
}

// ActiveByPreviousTokenHash loads an unexpired session whose last rotation
// replaced the refresh token with this hash.
func (r *sessionRepository) ActiveByPreviousTokenHash(ctx context.Context, tokenHash string, now timestamp.Time) (*model.Session, error) {
	session := &model.Session{}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE previous_token_hash = $1 AND expires_at > $2`

	err := r.db.GetContext(ctx, session, query, tokenHash, now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("get session by previous token hash: %w", err)
	}

	return session, nil
}

// RotateRefreshToken atomically replaces the current refresh-token hash. Only
// one of several concurrent rotations of the same token can match, because the
// conditional UPDATE re-checks token_hash against the committed row.
func (r *sessionRepository) RotateRefreshToken(ctx context.Context, currentHash, newHash string, now timestamp.Time) (*model.Session, error) {
	session := &model.Session{}
	query := `
		UPDATE sessions
		SET previous_token_hash = token_hash,
			token_hash = $1,
			rotated_at = $2,
			last_seen_at = $2
		WHERE token_hash = $3
		  AND expires_at > $2
		RETURNING ` + sessionColumns

	err := r.db.GetContext(ctx, session, query, newHash, now, currentHash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("rotate refresh token: %w", err)
	}

	return session, nil
}

func (r *sessionRepository) ListActiveByUser(ctx context.Context, userID string, now timestamp.Time) ([]*model.Session, error) {
	sessions := []*model.Session{}
	query := `
		SELECT ` + sessionColumns + `
		FROM sessions
		WHERE user_id = $1
		  AND expires_at > $2
		ORDER BY last_seen_at DESC, created_at DESC
	`

	if err := r.db.SelectContext(ctx, &sessions, query, userID, now); err != nil {
		return nil, fmt.Errorf("list active sessions by user: %w", err)
	}

	return sessions, nil
}

func (r *sessionRepository) UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) error {
	query := `UPDATE sessions SET recent_auth_verified_at = $1 WHERE id = $2 AND user_id = $3`

	result, err := r.db.ExecContext(ctx, query, verifiedAt, id, userID)
	if err != nil {
		return fmt.Errorf("update recent auth verified at: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

func (r *sessionRepository) DeleteByIDAndUser(ctx context.Context, id, userID string) error {
	query := `DELETE FROM sessions WHERE id = $1 AND user_id = $2`

	result, err := r.db.ExecContext(ctx, query, id, userID)
	if err != nil {
		return fmt.Errorf("delete session by id and user: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

// DeleteByIDAndPreviousTokenHash ends a session after refresh-token reuse. The
// hash condition keeps a stale reuse report from deleting a session that has
// rotated again since it was read.
func (r *sessionRepository) DeleteByIDAndPreviousTokenHash(ctx context.Context, id, tokenHash string) error {
	query := `DELETE FROM sessions WHERE id = $1 AND previous_token_hash = $2`

	result, err := r.db.ExecContext(ctx, query, id, tokenHash)
	if err != nil {
		return fmt.Errorf("delete reused refresh-token session: %w", err)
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
