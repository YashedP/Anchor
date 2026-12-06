package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrSessionNotFound = errors.New("session not found")
	// ErrRefreshTokenLimitReached reports that a session has superseded its
	// maximum number of refresh tokens. The session has been deleted.
	ErrRefreshTokenLimitReached = errors.New("session refresh-token limit reached")
)

const sessionColumns = "id, user_id, token_hash, previous_token_hash, user_agent, ip_address, expires_at, created_at, last_seen_at, recent_auth_verified_at"

//nolint:gochecknoglobals // Derived once from sessionColumns for joined reads.
var qualifiedSessionColumns = "s." + strings.ReplaceAll(sessionColumns, ", ", ", s.")

// SessionRepository defines persistence operations for sessions.
// consumeriface:ignore
//
//nolint:interfacebloat // The refresh-token state machine shares this cohesive persistence boundary.
type SessionRepository interface {
	Create(ctx context.Context, session *model.Session) error
	ByID(ctx context.Context, id string) (*model.Session, error)
	ActiveByIDAndUser(ctx context.Context, id, userID string, now timestamp.Time) (*model.Session, error)
	RotateRefreshToken(ctx context.Context, currentHash, newHash string, now timestamp.Time, maxSuperseded int) (*model.Session, error)
	SupersededRefreshToken(ctx context.Context, tokenHash string, now timestamp.Time) (*SupersededRefreshToken, error)
	ReplaceUndeliveredRefreshToken(ctx context.Context, replacement UndeliveredRefreshTokenReplacement) (*model.Session, error)
	ListActiveByUser(ctx context.Context, userID string, now timestamp.Time) ([]*model.Session, error)
	UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) (*model.Session, error)
	DeleteByIDAndUser(ctx context.Context, id, userID string) error
	DeleteBySupersededTokenHash(ctx context.Context, id, tokenHash string) error
	DeleteByRefreshTokenHash(ctx context.Context, tokenHash string) error
}

// SupersededRefreshToken is a refresh token that an active session has
// replaced, read together with that session's current state in one statement.
type SupersededRefreshToken struct {
	Session      *model.Session
	SupersededAt timestamp.Time
}

// UndeliveredRefreshTokenReplacement re-rotates a session from its previous
// token after the response carrying the current token was lost. The current
// token is retired as superseded without ever becoming "previous".
type UndeliveredRefreshTokenReplacement struct {
	SessionID       string
	PreviousHash    string
	UndeliveredHash string
	NewHash         string
	Now             timestamp.Time
	// GraceCutoff is the latest supersession time of PreviousHash that still
	// allows re-rotation; a later one means another request already re-rotated.
	GraceCutoff   timestamp.Time
	MaxSuperseded int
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

// RotateRefreshToken replaces the current refresh token of an unexpired
// session, makes it the previous token, and records it as superseded, all in
// one transaction. The conditional UPDATE re-checks token_hash against the
// committed row, so of several concurrent rotations of one token exactly one
// matches; the others get ErrSessionNotFound. A session that has already
// superseded maxSuperseded tokens is deleted instead, with
// ErrRefreshTokenLimitReached.
func (r *sessionRepository) RotateRefreshToken(
	ctx context.Context,
	currentHash, newHash string,
	now timestamp.Time,
	maxSuperseded int,
) (*model.Session, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin refresh-token rotation: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// The UPDATE is the transaction's first statement so it takes the row (or,
	// on SQLite, the database) write lock before anything is read.
	session := &model.Session{}

	err = tx.GetContext(ctx, session, `
		UPDATE sessions
		SET previous_token_hash = token_hash,
			token_hash = $1,
			last_seen_at = $2
		WHERE token_hash = $3
		  AND expires_at > $2
		RETURNING `+sessionColumns,
		newHash, now, currentHash,
	)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("rotate refresh token: %w", err)
	}

	if err := retireRefreshToken(ctx, tx, session.ID, currentHash, now, maxSuperseded); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit refresh-token rotation: %w", err)
	}

	return session, nil
}

// SupersededRefreshToken finds a superseded token of an unexpired session.
func (r *sessionRepository) SupersededRefreshToken(ctx context.Context, tokenHash string, now timestamp.Time) (*SupersededRefreshToken, error) {
	var row struct {
		model.Session

		SupersededAt timestamp.Time `db:"superseded_at"`
	}

	err := r.db.GetContext(ctx, &row, `
		SELECT `+qualifiedSessionColumns+`, t.superseded_at
		FROM superseded_refresh_tokens t
		JOIN sessions s ON s.id = t.session_id
		WHERE t.token_hash = $1
		  AND s.expires_at > $2
	`, tokenHash, now)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("get superseded refresh token: %w", err)
	}

	session := row.Session

	return &SupersededRefreshToken{Session: &session, SupersededAt: row.SupersededAt}, nil
}

// ReplaceUndeliveredRefreshToken rotates a session again from its previous
// token. It succeeds only if the session still holds exactly the state the
// caller classified: UndeliveredHash is current, PreviousHash is previous, and
// PreviousHash was superseded no later than GraceCutoff. Otherwise another
// request changed the session first and it returns ErrSessionNotFound.
//
// PreviousHash stays the previous token and its supersession time moves to
// Now, so a concurrent retry of the same lost response lands in the grace
// window instead of rotating again. UndeliveredHash becomes an ordinary
// superseded token that is never "previous", so presenting it after its grace
// window is reuse.
func (r *sessionRepository) ReplaceUndeliveredRefreshToken(ctx context.Context, replacement UndeliveredRefreshTokenReplacement) (*model.Session, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin undelivered refresh-token replacement: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Lock the session row first, as every other session mutation does, so
	// this transaction cannot deadlock against a cascading session delete.
	session := &model.Session{}

	err = tx.GetContext(ctx, session, `
		UPDATE sessions
		SET token_hash = $1,
			last_seen_at = $2
		WHERE id = $3
		  AND token_hash = $4
		  AND previous_token_hash = $5
		  AND expires_at > $2
		RETURNING `+sessionColumns,
		replacement.NewHash, replacement.Now, replacement.SessionID,
		replacement.UndeliveredHash, replacement.PreviousHash,
	)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("replace undelivered refresh token: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE superseded_refresh_tokens
		SET superseded_at = $1
		WHERE token_hash = $2
		  AND session_id = $3
		  AND superseded_at <= $4
	`, replacement.Now, replacement.PreviousHash, replacement.SessionID, replacement.GraceCutoff)
	if err != nil {
		return nil, fmt.Errorf("restart previous refresh-token grace window: %w", err)
	}

	if err := requireAffectedRows(result, ErrSessionNotFound); err != nil {
		return nil, err
	}

	if err := retireRefreshToken(ctx, tx, session.ID, replacement.UndeliveredHash, replacement.Now, replacement.MaxSuperseded); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit undelivered refresh-token replacement: %w", err)
	}

	return session, nil
}

// retireRefreshToken records a replaced token as superseded inside a rotation
// transaction that already holds the session's write lock. At the limit it
// deletes the session, commits, and returns ErrRefreshTokenLimitReached.
func retireRefreshToken(ctx context.Context, tx *sqlx.Tx, sessionID, tokenHash string, now timestamp.Time, maxSuperseded int) error {
	var superseded int
	if err := tx.GetContext(ctx, &superseded, `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE session_id = $1`, sessionID); err != nil {
		return fmt.Errorf("count superseded refresh tokens: %w", err)
	}

	if superseded >= maxSuperseded {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = $1`, sessionID); err != nil {
			return fmt.Errorf("end session at refresh-token limit: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit session end at refresh-token limit: %w", err)
		}

		return ErrRefreshTokenLimitReached
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO superseded_refresh_tokens (token_hash, session_id, superseded_at)
		VALUES ($1, $2, $3)
	`, tokenHash, sessionID, now); err != nil {
		return fmt.Errorf("record superseded refresh token: %w", err)
	}

	return nil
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

// UpdateRecentAuthVerifiedAt records a recent-auth confirmation and returns the
// updated session, whose expiry bounds the reissued access token.
func (r *sessionRepository) UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) (*model.Session, error) {
	session := &model.Session{}
	query := `
		UPDATE sessions SET recent_auth_verified_at = $1
		WHERE id = $2 AND user_id = $3 AND expires_at > $1
		RETURNING ` + sessionColumns

	err := r.db.GetContext(ctx, session, query, verifiedAt, id, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("update recent auth verified at: %w", err)
	}

	return session, nil
}

func (r *sessionRepository) DeleteByIDAndUser(ctx context.Context, id, userID string) error {
	query := `DELETE FROM sessions WHERE id = $1 AND user_id = $2`

	result, err := r.db.ExecContext(ctx, query, id, userID)
	if err != nil {
		return fmt.Errorf("delete session by id and user: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

// DeleteBySupersededTokenHash ends a session after refresh-token reuse. It
// deletes only when tokenHash is a superseded token of that session, so a
// session ID alone can never end a session.
func (r *sessionRepository) DeleteBySupersededTokenHash(ctx context.Context, id, tokenHash string) error {
	query := `
		DELETE FROM sessions
		WHERE id = $1
		  AND EXISTS (
			SELECT 1 FROM superseded_refresh_tokens
			WHERE superseded_refresh_tokens.session_id = sessions.id
			  AND superseded_refresh_tokens.token_hash = $2
		  )
	`

	result, err := r.db.ExecContext(ctx, query, id, tokenHash)
	if err != nil {
		return fmt.Errorf("delete reused refresh-token session: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
}

// DeleteByRefreshTokenHash ends the session whose current or previous refresh
// token has this hash. Logout uses it when no valid access token is present;
// the previous token counts because a browser whose rotation response was lost
// still holds it.
func (r *sessionRepository) DeleteByRefreshTokenHash(ctx context.Context, tokenHash string) error {
	query := `DELETE FROM sessions WHERE token_hash = $1 OR previous_token_hash = $1`

	result, err := r.db.ExecContext(ctx, query, tokenHash)
	if err != nil {
		return fmt.Errorf("delete session by refresh token: %w", err)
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
