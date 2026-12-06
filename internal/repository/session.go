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
	// ErrRefreshTokenStateChanged reports that a concurrent request changed a
	// refresh token's state after it was classified; classify it again.
	ErrRefreshTokenStateChanged = errors.New("refresh-token state changed concurrently")

	errSupersededTokenWithoutTime = errors.New("superseded refresh token has no supersession time")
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
	RefreshTokenState(ctx context.Context, tokenHash string, now timestamp.Time) (*RefreshTokenState, error)
	RotateRefreshToken(ctx context.Context, currentHash, newHash string, now timestamp.Time, maxSuperseded int) (*model.Session, error)
	RecoverRefreshToken(ctx context.Context, recovery RefreshTokenRecovery) (*model.Session, error)
	EndSessionAfterRefreshTokenReuse(ctx context.Context, sessionID, tokenHash string, observedGraceAt timestamp.Time) error
	ListActiveByUser(ctx context.Context, userID string, now timestamp.Time) ([]*model.Session, error)
	UpdateRecentAuthVerifiedAt(ctx context.Context, id, userID string, verifiedAt timestamp.Time) (*model.Session, error)
	DeleteByIDAndUser(ctx context.Context, id, userID string) error
	DeleteByAnyRefreshTokenHash(ctx context.Context, tokenHash string) error
}

// RefreshTokenState is where a presented refresh token stands, read in one
// statement so the session row and the token's supersession are consistent.
// Exactly one of Current and GraceAt describes the token: Current for the
// session's current token, otherwise GraceAt is the superseded token's grace
// timestamp (its supersession time, or the time a recovery consumed it).
type RefreshTokenState struct {
	Session *model.Session
	Current bool
	GraceAt timestamp.Time
}

// RefreshTokenRecovery rotates a session again from its previous token after
// the response carrying the current token was lost. It applies only while the
// session still holds the state the caller classified: UndeliveredHash is
// current, PreviousHash is previous, and PreviousHash was superseded strictly
// before GraceCutoff and no earlier than RecoveryCutoff.
type RefreshTokenRecovery struct {
	SessionID       string
	PreviousHash    string
	UndeliveredHash string
	NewHash         string
	Now             timestamp.Time
	GraceCutoff     timestamp.Time
	RecoveryCutoff  timestamp.Time
	MaxSuperseded   int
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

// RefreshTokenState finds the unexpired session that issued tokenHash, as its
// current token or as a superseded one. It only reads; ErrSessionNotFound
// means the token matches nothing or its session has expired.
func (r *sessionRepository) RefreshTokenState(ctx context.Context, tokenHash string, now timestamp.Time) (*RefreshTokenState, error) {
	var row struct {
		model.Session

		Current int             `db:"is_current"`
		GraceAt *timestamp.Time `db:"grace_at"`
	}

	// One statement, so both branches read the same committed state: a token
	// a concurrent rotation or recovery just retired is found in exactly one.
	err := r.db.GetContext(ctx, &row, `
		SELECT `+qualifiedSessionColumns+`, 1 AS is_current, NULL AS grace_at
		FROM sessions s
		WHERE s.token_hash = $1
		  AND s.expires_at > $2
		UNION ALL
		SELECT `+qualifiedSessionColumns+`, 0 AS is_current, t.superseded_at AS grace_at
		FROM superseded_refresh_tokens t
		JOIN sessions s ON s.id = t.session_id
		WHERE t.token_hash = $1
		  AND s.expires_at > $2
	`, tokenHash, now)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("get refresh token state: %w", err)
	}

	session := row.Session
	state := &RefreshTokenState{Session: &session, Current: row.Current == 1}

	if !state.Current {
		if row.GraceAt == nil {
			return nil, fmt.Errorf("get refresh token state: %w", errSupersededTokenWithoutTime)
		}

		state.GraceAt = *row.GraceAt
	}

	return state, nil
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

// RecoverRefreshToken rotates a session again from its previous token. It
// succeeds only if the session still holds exactly the state the caller
// classified; otherwise another request changed the session first and it
// returns ErrSessionNotFound.
//
// The recovery consumes PreviousHash: the session no longer has a previous
// token, so PreviousHash can never recover again, and its grace timestamp
// moves to Now, so sibling retries of the same lost response in the next grace
// window get an access token instead of being treated as reuse.
// UndeliveredHash becomes an ordinary superseded token that is never previous,
// so presenting it after its grace window is reuse.
func (r *sessionRepository) RecoverRefreshToken(ctx context.Context, recovery RefreshTokenRecovery) (*model.Session, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin refresh-token recovery: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Lock the session row first, as every other session mutation does, so
	// this transaction cannot deadlock against a cascading session delete.
	session := &model.Session{}

	err = tx.GetContext(ctx, session, `
		UPDATE sessions
		SET token_hash = $1,
			previous_token_hash = NULL,
			last_seen_at = $2
		WHERE id = $3
		  AND token_hash = $4
		  AND previous_token_hash = $5
		  AND expires_at > $2
		RETURNING `+sessionColumns,
		recovery.NewHash, recovery.Now, recovery.SessionID,
		recovery.UndeliveredHash, recovery.PreviousHash,
	)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("recover refresh token: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE superseded_refresh_tokens
		SET superseded_at = $1
		WHERE token_hash = $2
		  AND session_id = $3
		  AND superseded_at < $4
		  AND superseded_at >= $5
	`, recovery.Now, recovery.PreviousHash, recovery.SessionID, recovery.GraceCutoff, recovery.RecoveryCutoff)
	if err != nil {
		return nil, fmt.Errorf("consume recovered refresh token: %w", err)
	}

	if err := requireAffectedRows(result, ErrSessionNotFound); err != nil {
		return nil, err
	}

	if err := retireRefreshToken(ctx, tx, session.ID, recovery.UndeliveredHash, recovery.Now, recovery.MaxSuperseded); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit refresh-token recovery: %w", err)
	}

	return session, nil
}

// EndSessionAfterRefreshTokenReuse deletes the session after reuse of the
// superseded token tokenHash. It locks the session row first and deletes only
// if that token's grace timestamp is still observedGraceAt: a concurrent
// recovery that consumed the token moves the timestamp, and the caller must
// then classify again (ErrRefreshTokenStateChanged). A session that is already
// gone returns ErrSessionNotFound. A session ID alone never ends a session.
func (r *sessionRepository) EndSessionAfterRefreshTokenReuse(ctx context.Context, sessionID, tokenHash string, observedGraceAt timestamp.Time) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin refresh-token reuse session end: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Taking the row lock before reading makes the check below see every
	// transition committed before this one, on PostgreSQL as on SQLite.
	if err := lockSession(ctx, tx, sessionID); err != nil {
		return err
	}

	result, err := tx.ExecContext(ctx, `
		DELETE FROM sessions
		WHERE id = $1
		  AND EXISTS (
			SELECT 1 FROM superseded_refresh_tokens
			WHERE superseded_refresh_tokens.session_id = sessions.id
			  AND superseded_refresh_tokens.token_hash = $2
			  AND superseded_refresh_tokens.superseded_at = $3
		  )
	`, sessionID, tokenHash, observedGraceAt)
	if err != nil {
		return fmt.Errorf("delete reused refresh-token session: %w", err)
	}

	if err := requireAffectedRows(result, ErrRefreshTokenStateChanged); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit refresh-token reuse session end: %w", err)
	}

	return nil
}

// lockSession takes the session row's write lock inside tx.
func lockSession(ctx context.Context, tx *sqlx.Tx, sessionID string) error {
	result, err := tx.ExecContext(ctx, `UPDATE sessions SET id = id WHERE id = $1`, sessionID)
	if err != nil {
		return fmt.Errorf("lock session: %w", err)
	}

	return requireAffectedRows(result, ErrSessionNotFound)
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

// DeleteByAnyRefreshTokenHash ends the session that issued tokenHash, whether
// it is that session's current token or any token it superseded. Logout uses
// it when no valid access token is present. It resolves the session with a
// read and writes only when the token matches, so a token that matches nothing
// costs no write transaction; it then deletes by the resolved ID, which a
// concurrent rotation or recovery cannot change.
func (r *sessionRepository) DeleteByAnyRefreshTokenHash(ctx context.Context, tokenHash string) error {
	var sessionID string

	err := r.db.GetContext(ctx, &sessionID, `
		SELECT id FROM sessions WHERE token_hash = $1
		UNION ALL
		SELECT session_id FROM superseded_refresh_tokens WHERE token_hash = $1
	`, tokenHash)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrSessionNotFound
	case err != nil:
		return fmt.Errorf("find session by refresh token: %w", err)
	}

	result, err := r.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = $1`, sessionID)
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
