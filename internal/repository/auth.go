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

var (
	ErrAuthGrantNotFound          = errors.New("auth grant not found")
	ErrEmailAuthChallengeNotFound = errors.New("email auth challenge not found")
	ErrEmailAuthCodeInvalid       = errors.New("email auth code invalid")
	ErrPasswordStateChanged       = errors.New("password changed concurrently")
	ErrPendingEmailMissing        = errors.New("pending email missing")
	ErrPendingEmailMismatch       = errors.New("pending email does not match challenge")
)

// AuthRepository owns transactions spanning authentication-related tables.
// consumeriface:ignore
//
//nolint:interfacebloat // Cross-table auth transactions intentionally share this cohesive persistence boundary.
type AuthRepository interface {
	CompleteEmailSignIn(ctx context.Context, challengeID, browserSecretHash, codeHash string, maxAttempts int, user *model.User, profile *model.Profile, subscription *model.Subscription, session *model.Session, now timestamp.Time) (*model.User, error)
	CompleteRecentEmailAuth(ctx context.Context, challengeID, browserSecretHash, codeHash, userID, sessionID string, maxAttempts int, now timestamp.Time) (*model.Session, error)
	CreatePasswordResetChallenge(ctx context.Context, email string, challenge *model.EmailAuthChallenge) error
	CompletePasswordResetChallenge(ctx context.Context, challengeID, browserSecretHash, codeHash string, maxAttempts int, grant *model.AuthGrant, now timestamp.Time) error
	ProvisionOAuthAccount(ctx context.Context, user *model.User, profile *model.Profile, subscription *model.Subscription, identity *model.AuthIdentity) error
	ConnectOAuthIdentity(ctx context.Context, identity *model.AuthIdentity) error
	RequestEmailChange(ctx context.Context, userID, sessionID string, challenge *model.EmailAuthChallenge) (*EmailChangeRequest, error)
	CompleteEmailChange(ctx context.Context, challengeID, browserSecretHash, codeHash, userID, sessionID string, maxAttempts int, now timestamp.Time) (*model.User, error)
	MarkOAuthIdentityUsed(ctx context.Context, identityID, userID, verifiedProviderEmail string, now timestamp.Time) error
	SetPasswordIfUnsetAndInvalidateRecovery(ctx context.Context, userID, passwordHash string) (*model.User, error)
	RemovePasswordIfSetAndInvalidateRecovery(ctx context.Context, userID string) (*model.User, error)
	UpdatePasswordAndReplaceSession(ctx context.Context, change PasswordChange) (*model.Session, error)
	CompletePasswordReset(ctx context.Context, grantHash, passwordHash string, session *model.Session, now timestamp.Time) (string, error)
}

type EmailChangeRequest struct {
	OldEmail    string
	DisplayName string
}

type emailAuthChallengeVerification uint8

const (
	emailAuthChallengeVerified emailAuthChallengeVerification = iota
	emailAuthChallengeRetryableFailure
	emailAuthChallengeTerminalFailure
)

const emailAuthChallengeColumns = "id, user_id, session_id, email, purpose, browser_secret_hash, code_hash, failed_attempts, expires_at, created_at"

type authRepository struct {
	db *sqlx.DB
}

var _ AuthRepository = (*authRepository)(nil)

func NewAuthRepository(db *sqlx.DB) *authRepository {
	return &authRepository{db: db}
}

func (r *authRepository) RequestEmailChange(
	ctx context.Context,
	userID, sessionID string,
	challenge *model.EmailAuthChallenge,
) (*EmailChangeRequest, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin email change request transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	user, err := lockUserReturning(ctx, tx, userID, ErrUserNotFound)
	if err != nil {
		return nil, fmt.Errorf("lock email change user: %w", err)
	}

	if user.Email == challenge.Email {
		return nil, ErrEmailAlreadySet
	}

	var existingOwnerID string

	err = tx.GetContext(ctx, &existingOwnerID, `SELECT id FROM users WHERE email = $1`, challenge.Email)
	switch {
	case err == nil && existingOwnerID != user.ID:
		return nil, ErrDuplicateEmail
	case err == nil:
		return nil, ErrEmailAlreadySet
	case errors.Is(err, sql.ErrNoRows):
		// Unclaimed email; verification will promote it if it remains unowned.
	default:
		return nil, fmt.Errorf("lookup email change request owner: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM email_auth_challenges WHERE user_id = $1 AND purpose = $2`, user.ID, model.EmailAuthChallengePurposeEmailChange); err != nil {
		return nil, fmt.Errorf("delete previous email change challenges: %w", err)
	}

	result, err := tx.ExecContext(ctx, `UPDATE users SET pending_email = $1 WHERE id = $2`, challenge.Email, user.ID)
	if err != nil {
		return nil, fmt.Errorf("save pending email: %w", err)
	}

	if err := requireAffectedRows(result, ErrUserNotFound); err != nil {
		return nil, err
	}

	challenge.UserID = &user.ID
	challenge.SessionID = &sessionID

	if err := insertEmailAuthChallenge(ctx, tx, challenge); err != nil {
		return nil, fmt.Errorf("create email change challenge: %w", err)
	}

	displayName := "User"

	var profileName string

	err = tx.GetContext(ctx, &profileName, `SELECT name FROM profiles WHERE user_id = $1`, user.ID)
	switch {
	case err == nil && profileName != "":
		displayName = profileName
	case err == nil:
		// Keep the generic fallback for blank profile names.
	case errors.Is(err, sql.ErrNoRows):
		// Keep the generic fallback for missing profile state.
	default:
		return nil, fmt.Errorf("load email change display name: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit email change request transaction: %w", err)
	}

	return &EmailChangeRequest{OldEmail: user.Email, DisplayName: displayName}, nil
}

func (r *authRepository) CompleteEmailChange(
	ctx context.Context,
	challengeID, browserSecretHash, codeHash, userID, sessionID string,
	maxAttempts int,
	now timestamp.Time,
) (*model.User, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin email change transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Keep the same users -> challenges lock order as challenge creation,
	// password recovery, and scheduled cleanup.
	user, err := lockUserReturning(ctx, tx, userID, ErrUserNotFound)
	if err != nil {
		return nil, fmt.Errorf("lock email change user: %w", err)
	}

	challenge, verification, err := consumeEmailAuthChallenge(
		ctx, tx, challengeID, browserSecretHash, codeHash,
		model.EmailAuthChallengePurposeEmailChange, userID, sessionID, maxAttempts, now,
	)
	if err != nil {
		return nil, err
	}

	if verification != emailAuthChallengeVerified {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit failed email change code attempt: %w", err)
		}

		if verification == emailAuthChallengeRetryableFailure {
			return nil, ErrEmailAuthCodeInvalid
		}

		return nil, ErrEmailAuthChallengeNotFound
	}

	if user.PendingEmail == nil || *user.PendingEmail == "" {
		return nil, ErrPendingEmailMissing
	}

	// Normal request flows replace the prior challenge and pending email under
	// the same user lock. Treat a mismatch as corrupted or stale state so a
	// valid code for one address can never promote a different pending address.
	if *user.PendingEmail != challenge.Email {
		return nil, ErrPendingEmailMismatch
	}

	pendingEmail := *user.PendingEmail

	var existingOwnerID string

	err = tx.GetContext(ctx, &existingOwnerID, `SELECT id FROM users WHERE email = $1`, pendingEmail)
	switch {
	case err == nil && existingOwnerID != user.ID:
		return nil, ErrDuplicateEmail
	case err == nil:
		return nil, ErrEmailAlreadySet
	case errors.Is(err, sql.ErrNoRows):
		// Continue; the unique email constraint remains authoritative.
	default:
		return nil, fmt.Errorf("lookup email change owner: %w", err)
	}

	err = tx.GetContext(ctx, user, `
		UPDATE users
		SET email = $1, pending_email = NULL
		WHERE id = $2
		RETURNING `+userSelectColumns+`
	`, pendingEmail, user.ID)
	if err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return nil, classified
		}

		return nil, fmt.Errorf("complete email change user update: %w", err)
	}

	if err := invalidateEmailDeliveredCredentials(ctx, tx, user.ID); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit email change transaction: %w", err)
	}

	return user, nil
}

func (r *authRepository) MarkOAuthIdentityUsed(
	ctx context.Context,
	identityID, userID, verifiedProviderEmail string,
	now timestamp.Time,
) error {
	result, err := r.db.ExecContext(ctx, `
		UPDATE auth_identities
		SET provider_email = CASE WHEN $1 <> '' THEN $1 ELSE provider_email END,
		    updated_at = $2,
		    last_used_at = $2
		WHERE id = $3
		  AND user_id = $4
	`, verifiedProviderEmail, now, identityID, userID)
	if err != nil {
		return fmt.Errorf("mark oauth identity used: %w", err)
	}

	if err := requireAffectedRows(result, ErrAuthIdentityNotFound); err != nil {
		return err
	}

	return nil
}

func (r *authRepository) CreatePasswordResetChallenge(
	ctx context.Context,
	email string,
	challenge *model.EmailAuthChallenge,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin password reset challenge transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	// Resolve, lock, and return the current email owner in one statement. If a
	// concurrent email change wins first, the predicate no longer matches and
	// recovery cannot be re-enabled for the former address.
	user, err := lockUserByEmailReturning(ctx, tx, email, ErrUserNotFound)
	if err != nil {
		return fmt.Errorf("lock password reset user by email: %w", err)
	}

	if !user.HasPasswordConfigured() {
		return ErrPasswordNotSet
	}

	if err := invalidatePasswordRecovery(ctx, tx, user.ID); err != nil {
		return err
	}

	challenge.UserID = &user.ID
	if err := insertEmailAuthChallenge(ctx, tx, challenge); err != nil {
		return fmt.Errorf("create password reset challenge: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit password reset challenge: %w", err)
	}

	return nil
}

func (r *authRepository) CompletePasswordResetChallenge(
	ctx context.Context,
	challengeID, browserSecretHash, codeHash string,
	maxAttempts int,
	grant *model.AuthGrant,
	now timestamp.Time,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin password reset verification transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	userID, err := lockEmailAuthChallengeOwner(ctx, tx, challengeID, model.EmailAuthChallengePurposePasswordReset)
	if err != nil {
		return fmt.Errorf("lock password reset challenge user: %w", err)
	}

	challenge, verification, err := consumeEmailAuthChallenge(
		ctx, tx, challengeID, browserSecretHash, codeHash,
		model.EmailAuthChallengePurposePasswordReset, userID, "", maxAttempts, now,
	)
	if err != nil {
		return err
	}

	if verification != emailAuthChallengeVerified {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit failed password reset code attempt: %w", err)
		}

		if verification == emailAuthChallengeRetryableFailure {
			return ErrEmailAuthCodeInvalid
		}

		return ErrEmailAuthChallengeNotFound
	}

	grant.UserID = *challenge.UserID

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM auth_grants
		WHERE user_id = $1 AND type = $2
	`, grant.UserID, grant.Type); err != nil {
		return fmt.Errorf("invalidate previous auth grants: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO auth_grants (
			id, user_id, type, token_hash, expires_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6)
	`, grant.ID, grant.UserID, grant.Type, grant.TokenHash, grant.ExpiresAt, grant.CreatedAt); err != nil {
		return fmt.Errorf("create auth grant: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit password reset verification transaction: %w", err)
	}

	return nil
}

func lockEmailAuthChallengeOwner(
	ctx context.Context,
	tx *sqlx.Tx,
	challengeID string,
	purpose model.EmailAuthChallengePurpose,
) (string, error) {
	var userID string

	err := tx.GetContext(ctx, &userID, `
		UPDATE users
		SET id = id
		WHERE id = (
			SELECT user_id FROM email_auth_challenges
			WHERE id = $1 AND purpose = $2 AND user_id IS NOT NULL
		)
		RETURNING id
	`, challengeID, purpose)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrEmailAuthChallengeNotFound
	case err != nil:
		return "", fmt.Errorf("lock email challenge owner: %w", err)
	default:
		return userID, nil
	}
}

func (r *authRepository) CompleteEmailSignIn(
	ctx context.Context,
	challengeID, browserSecretHash, codeHash string,
	maxAttempts int,
	user *model.User,
	profile *model.Profile,
	subscription *model.Subscription,
	session *model.Session,
	now timestamp.Time,
) (*model.User, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin email sign-in transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockOptionalEmailAuthChallengeOwner(
		ctx, tx, challengeID, browserSecretHash,
		model.EmailAuthChallengePurposeSignIn, now,
	); err != nil {
		return nil, err
	}

	challenge, verification, err := consumeEmailAuthChallenge(
		ctx, tx, challengeID, browserSecretHash, codeHash,
		model.EmailAuthChallengePurposeSignIn, "", "", maxAttempts, now,
	)
	if err != nil {
		return nil, err
	}

	if verification != emailAuthChallengeVerified {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit failed email-code attempt: %w", err)
		}

		if verification == emailAuthChallengeRetryableFailure {
			return nil, ErrEmailAuthCodeInvalid
		}

		return nil, ErrEmailAuthChallengeNotFound
	}

	var authenticated model.User

	err = tx.GetContext(ctx, &authenticated, `SELECT `+userSelectColumns+` FROM users WHERE email = $1`, challenge.Email)
	switch {
	case err == nil:
		// Resolve the current email owner at consumption time. This prevents a
		// challenge from authenticating a stale user after an email change and
		// safely reuses an owner created by a concurrent verified flow.
	case errors.Is(err, sql.ErrNoRows):
		user.Email = challenge.Email
		if _, err := tx.ExecContext(ctx, `
				INSERT INTO users (id, email, password_hash, onboarded_at, created_at)
				VALUES ($1, $2, $3, $4, $5)
			`, user.ID, user.Email, user.PasswordHash, user.OnboardedAt, user.CreatedAt); err != nil {
			if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
				return nil, classified
			}

			return nil, fmt.Errorf("create email-code user: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `
				INSERT INTO profiles (id, user_id, name, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5)
			`, profile.ID, profile.UserID, profile.Name, profile.CreatedAt, profile.UpdatedAt); err != nil {
			return nil, fmt.Errorf("create email-code profile: %w", err)
		}

		if err := insertSubscription(ctx, tx, subscription); err != nil {
			return nil, fmt.Errorf("create email-code subscription: %w", err)
		}

		authenticated = *user
	default:
		return nil, fmt.Errorf("lookup email-code owner: %w", err)
	}

	session.UserID = authenticated.ID
	if err := insertSession(ctx, tx, session); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit email sign-in transaction: %w", err)
	}

	return &authenticated, nil
}

// CompleteRecentEmailAuth consumes a recent-auth email code and records the
// confirmation on the session, returning the updated session.
func (r *authRepository) CompleteRecentEmailAuth(
	ctx context.Context,
	challengeID, browserSecretHash, codeHash, userID, sessionID string,
	maxAttempts int,
	now timestamp.Time,
) (*model.Session, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin recent email auth transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockUser(ctx, tx, userID, ErrEmailAuthChallengeNotFound); err != nil {
		return nil, fmt.Errorf("lock recent email auth owner: %w", err)
	}

	_, verification, err := consumeEmailAuthChallenge(
		ctx, tx, challengeID, browserSecretHash, codeHash,
		model.EmailAuthChallengePurposeRecentAuth, userID, sessionID, maxAttempts, now,
	)
	if err != nil {
		return nil, err
	}

	if verification != emailAuthChallengeVerified {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit failed recent email-code attempt: %w", err)
		}

		if verification == emailAuthChallengeRetryableFailure {
			return nil, ErrEmailAuthCodeInvalid
		}

		return nil, ErrEmailAuthChallengeNotFound
	}

	session := &model.Session{}

	err = tx.GetContext(ctx, session, `
		UPDATE sessions SET recent_auth_verified_at = $1
		WHERE id = $2 AND user_id = $3 AND expires_at > $1
		RETURNING `+sessionColumns,
		now, sessionID, userID,
	)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrEmailAuthChallengeNotFound
	case err != nil:
		return nil, fmt.Errorf("refresh recent email auth session: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit recent email auth transaction: %w", err)
	}

	return session, nil
}

func consumeEmailAuthChallenge(
	ctx context.Context,
	tx *sqlx.Tx,
	challengeID, browserSecretHash, codeHash string,
	purpose model.EmailAuthChallengePurpose,
	userID, sessionID string,
	maxAttempts int,
	now timestamp.Time,
) (*model.EmailAuthChallenge, emailAuthChallengeVerification, error) {
	var challenge model.EmailAuthChallenge

	err := tx.GetContext(ctx, &challenge, `
		DELETE FROM email_auth_challenges
		WHERE id = $1
		  AND browser_secret_hash = $2
		  AND code_hash = $3
		  AND purpose = $4
		  AND expires_at > $5
		  AND failed_attempts < $6
		  AND ($7 = '' OR user_id = $7)
		  AND ($8 = '' OR session_id = $8)
		RETURNING `+emailAuthChallengeColumns,
		challengeID, browserSecretHash, codeHash, purpose, now, maxAttempts, userID, sessionID)
	if err == nil {
		return &challenge, emailAuthChallengeVerified, nil
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return nil, emailAuthChallengeTerminalFailure, fmt.Errorf("consume email auth challenge: %w", err)
	}

	var failedAttempts int

	err = tx.GetContext(ctx, &failedAttempts, `
		UPDATE email_auth_challenges
		SET failed_attempts = failed_attempts + 1
		WHERE id = $1
		  AND browser_secret_hash = $2
		  AND code_hash <> $3
		  AND purpose = $4
		  AND expires_at > $5
		  AND failed_attempts < $6
		  AND ($7 = '' OR user_id = $7)
		  AND ($8 = '' OR session_id = $8)
		RETURNING failed_attempts
	`, challengeID, browserSecretHash, codeHash, purpose, now, maxAttempts, userID, sessionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, emailAuthChallengeTerminalFailure, nil
	case err != nil:
		return nil, emailAuthChallengeTerminalFailure, fmt.Errorf("record failed email auth challenge: %w", err)
	case failedAttempts >= maxAttempts:
		return nil, emailAuthChallengeTerminalFailure, nil
	default:
		return nil, emailAuthChallengeRetryableFailure, nil
	}
}

func (r *authRepository) ProvisionOAuthAccount(
	ctx context.Context,
	user *model.User,
	profile *model.Profile,
	subscription *model.Subscription,
	identity *model.AuthIdentity,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin oauth account provisioning transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, email, password_hash, onboarded_at, created_at)
		VALUES ($1, $2, $3, $4, $5)
	`, user.ID, user.Email, user.PasswordHash, user.OnboardedAt, user.CreatedAt); err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return classified
		}

		return fmt.Errorf("create provisioned oauth user: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (id, user_id, name, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`, profile.ID, profile.UserID, profile.Name, profile.CreatedAt, profile.UpdatedAt); err != nil {
		return fmt.Errorf("create provisioned oauth profile: %w", err)
	}

	if err := insertSubscription(ctx, tx, subscription); err != nil {
		return fmt.Errorf("create provisioned oauth subscription: %w", err)
	}

	if err := insertAuthIdentity(ctx, tx, identity); err != nil {
		return fmt.Errorf("create provisioned oauth identity: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit oauth account provisioning transaction: %w", err)
	}

	return nil
}

func (r *authRepository) ConnectOAuthIdentity(ctx context.Context, identity *model.AuthIdentity) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin oauth identity connect transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := insertAuthIdentity(ctx, tx, identity); err != nil {
		return fmt.Errorf("create connected oauth identity: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit oauth identity connect transaction: %w", err)
	}

	return nil
}

// PasswordChange replaces a configured password and the caller's session.
// Replacement carries the new session's ID and refresh-token hash; the rest
// of the caller's session (device, expiry, sign-in and recent-auth times) is
// carried over.
type PasswordChange struct {
	UserID               string
	CurrentSessionID     string
	ExpectedPasswordHash string
	NewPasswordHash      string
	ReplacementID        string
	ReplacementTokenHash string
	Now                  timestamp.Time
}

// UpdatePasswordAndReplaceSession changes the password only if the caller's
// own session is still active, and in the same transaction deletes every
// session of the user, that one included, and creates its replacement, so
// nobody holding the old session's tokens, its refresh chain included,
// survives the change. It returns ErrSessionNotFound, changing nothing, when
// the caller's session is gone, and ErrPasswordStateChanged when the password
// changed concurrently.
func (r *authRepository) UpdatePasswordAndReplaceSession(ctx context.Context, change PasswordChange) (*model.Session, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin password change transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `
		UPDATE users
		SET password_hash = $1
		WHERE id = $2 AND password_hash = $3
	`, change.NewPasswordHash, change.UserID, change.ExpectedPasswordHash)
	if err != nil {
		return nil, fmt.Errorf("update password: %w", err)
	}

	if err := requireAffectedRows(result, ErrPasswordStateChanged); err != nil {
		return nil, err
	}

	current := &model.Session{}

	err = tx.GetContext(ctx, current, `
		DELETE FROM sessions
		WHERE id = $1 AND user_id = $2 AND expires_at > $3
		RETURNING `+sessionColumns,
		change.CurrentSessionID, change.UserID, change.Now,
	)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSessionNotFound
	case err != nil:
		return nil, fmt.Errorf("end current session for password change: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = $1`, change.UserID); err != nil {
		return nil, fmt.Errorf("delete other sessions: %w", err)
	}

	replacement := &model.Session{
		ID:                   change.ReplacementID,
		UserID:               change.UserID,
		TokenHash:            change.ReplacementTokenHash,
		UserAgent:            current.UserAgent,
		IPAddress:            current.IPAddress,
		ExpiresAt:            current.ExpiresAt,
		CreatedAt:            current.CreatedAt,
		LastSeenAt:           change.Now,
		RecentAuthVerifiedAt: current.RecentAuthVerifiedAt,
	}
	if err := insertSession(ctx, tx, replacement); err != nil {
		return nil, err
	}

	if err := invalidatePasswordRecovery(ctx, tx, change.UserID); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit password change transaction: %w", err)
	}

	return replacement, nil
}

func (r *authRepository) SetPasswordIfUnsetAndInvalidateRecovery(
	ctx context.Context,
	userID, passwordHash string,
) (*model.User, error) {
	return r.updatePasswordMethodAndInvalidateRecovery(ctx, userID, passwordHash, true)
}

func (r *authRepository) RemovePasswordIfSetAndInvalidateRecovery(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	return r.updatePasswordMethodAndInvalidateRecovery(ctx, userID, "", false)
}

//nolint:funcorder // Exported password-method entry points delegate to this shared transaction helper above.
func (r *authRepository) updatePasswordMethodAndInvalidateRecovery(
	ctx context.Context,
	userID, passwordHash string,
	setPassword bool,
) (*model.User, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin password method update: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	user := &model.User{}
	query := `
		UPDATE users
		SET password_hash = NULL
		WHERE id = $1 AND password_hash IS NOT NULL AND password_hash <> ''
		RETURNING ` + userSelectColumns
	args := []any{userID}
	missingStateErr := ErrPasswordNotSet

	if setPassword {
		query = `
			UPDATE users
			SET password_hash = $1
			WHERE id = $2 AND (password_hash IS NULL OR password_hash = '')
			RETURNING ` + userSelectColumns
		args = []any{passwordHash, userID}
		missingStateErr = ErrPasswordAlreadySet
	}

	err = tx.GetContext(ctx, user, query, args...)
	if errors.Is(err, sql.ErrNoRows) {
		var exists int
		if lookupErr := tx.GetContext(ctx, &exists, `SELECT 1 FROM users WHERE id = $1`, userID); errors.Is(lookupErr, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		} else if lookupErr != nil {
			return nil, fmt.Errorf("classify password method state: %w", lookupErr)
		}

		return nil, missingStateErr
	}

	if err != nil {
		return nil, fmt.Errorf("update password method: %w", err)
	}

	if err := invalidatePasswordRecovery(ctx, tx, userID); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit password method update: %w", err)
	}

	return user, nil
}

func lockPasswordResetGrantOwner(
	ctx context.Context,
	tx *sqlx.Tx,
	grantHash string,
	now timestamp.Time,
) (string, error) {
	var userID string

	err := tx.GetContext(ctx, &userID, `
		UPDATE users
		SET id = id
		WHERE id = (
			SELECT user_id FROM auth_grants
			WHERE token_hash = $1 AND type = $2 AND expires_at > $3
		)
		RETURNING id
	`, grantHash, model.AuthGrantTypePasswordReset, now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrAuthGrantNotFound
	case err != nil:
		return "", fmt.Errorf("lock password reset grant owner: %w", err)
	default:
		return userID, nil
	}
}

func (r *authRepository) CompletePasswordReset(
	ctx context.Context,
	grantHash, passwordHash string,
	session *model.Session,
	now timestamp.Time,
) (string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin password reset transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	userID, err := lockPasswordResetGrantOwner(ctx, tx, grantHash, now)
	if err != nil {
		return "", fmt.Errorf("lock password reset user: %w", err)
	}

	err = tx.QueryRowxContext(ctx, `
		DELETE FROM auth_grants
		WHERE token_hash = $1 AND type = $2 AND expires_at > $3
		RETURNING user_id
	`, grantHash, model.AuthGrantTypePasswordReset, now).Scan(&userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrAuthGrantNotFound
	case err != nil:
		return "", fmt.Errorf("consume auth grant: %w", err)
	}

	result, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = $1 WHERE id = $2`, passwordHash, userID)
	if err != nil {
		return "", fmt.Errorf("replace recovered password: %w", err)
	}

	if err := requireAffectedRows(result, ErrUserNotFound); err != nil {
		return "", err
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM sessions WHERE user_id = $1
	`, userID); err != nil {
		return "", fmt.Errorf("delete recovered user sessions: %w", err)
	}

	if err := invalidatePasswordRecovery(ctx, tx, userID); err != nil {
		return "", err
	}

	session.UserID = userID
	if err := insertSession(ctx, tx, session); err != nil {
		return "", err
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit password reset transaction: %w", err)
	}

	return userID, nil
}

func invalidatePasswordRecovery(ctx context.Context, tx *sqlx.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM email_auth_challenges
		WHERE user_id = $1 AND purpose = $2
	`, userID, model.EmailAuthChallengePurposePasswordReset); err != nil {
		return fmt.Errorf("invalidate password reset challenges: %w", err)
	}

	return invalidatePasswordResetGrants(ctx, tx, userID)
}

func invalidatePasswordResetGrants(ctx context.Context, tx *sqlx.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM auth_grants
		WHERE user_id = $1 AND type = $2
	`, userID, model.AuthGrantTypePasswordReset); err != nil {
		return fmt.Errorf("invalidate password recovery grants: %w", err)
	}

	return nil
}

func invalidateEmailDeliveredCredentials(ctx context.Context, tx *sqlx.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM email_auth_challenges
		WHERE user_id = $1
	`, userID); err != nil {
		return fmt.Errorf("invalidate email auth challenges: %w", err)
	}

	return invalidatePasswordResetGrants(ctx, tx, userID)
}

func lockOptionalEmailAuthChallengeOwner(
	ctx context.Context,
	tx *sqlx.Tx,
	challengeID, browserSecretHash string,
	purpose model.EmailAuthChallengePurpose,
	now timestamp.Time,
) error {
	var userID sql.NullString

	err := tx.GetContext(ctx, &userID, `
		SELECT user_id
		FROM email_auth_challenges
		WHERE id = $1
		  AND browser_secret_hash = $2
		  AND purpose = $3
		  AND expires_at > $4
	`, challengeID, browserSecretHash, purpose, now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("load email auth challenge owner: %w", err)
	case !userID.Valid:
		return nil
	}

	if err := lockUser(ctx, tx, userID.String, ErrEmailAuthChallengeNotFound); err != nil {
		return fmt.Errorf("lock email auth challenge owner: %w", err)
	}

	return nil
}

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertSubscription(ctx context.Context, executor sqlExecutor, sub *model.Subscription) error {
	query := `
		INSERT INTO subscriptions (
			id, user_id, plan_id, status, provider,
			provider_customer_id, provider_subscription_id,
			current_period_end, cancel_at_period_end, amount, currency, interval,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`

	if _, err := executor.ExecContext(ctx, query,
		sub.ID,
		sub.UserID,
		sub.PlanID,
		sub.Status,
		sub.Provider,
		sub.ProviderCustomerID,
		sub.ProviderSubscriptionID,
		sub.CurrentPeriodEnd,
		sub.CancelAtPeriodEnd,
		sub.Amount,
		sub.Currency,
		sub.Interval,
		sub.CreatedAt,
		sub.UpdatedAt,
	); err != nil {
		return fmt.Errorf("insert subscription: %w", err)
	}

	return nil
}
