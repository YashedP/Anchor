package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrAuthGrantNotFound          = errors.New("auth grant not found")
	ErrPasswordStateChanged       = errors.New("password changed concurrently")
	ErrEmailChangeSessionMismatch = errors.New("email change session mismatch")
	ErrPendingEmailMissing        = errors.New("pending email missing")
)

// AuthRepository owns transactions spanning authentication-related tables.
// consumeriface:ignore
type AuthRepository interface {
	ApproveMagicLinkAndProvisionAccount(ctx context.Context, magicTokenHash string, user *model.User, primaryEmail *model.UserEmail, profile *model.Profile, subscription *model.Subscription, approvedAt timestamp.Time) (string, error)
	ProvisionOAuthAccount(ctx context.Context, user *model.User, primaryEmail *model.UserEmail, profile *model.Profile, subscription *model.Subscription, identity *model.AuthIdentity) error
	ConnectOAuthIdentity(ctx context.Context, identity *model.AuthIdentity, email *model.UserEmail) error
	RequestEmailChange(ctx context.Context, userID, sessionID, newEmail, tokenHash string, expiresAt, now timestamp.Time) (*EmailChangeRequest, error)
	CompleteEmailChange(ctx context.Context, userID, sessionID, tokenHash string, now timestamp.Time) (*model.User, error)
	MarkOAuthIdentityUsed(ctx context.Context, identityID, userID, verifiedProviderEmail string, now timestamp.Time) (bool, error)
	ConsumeTokenAndCreateAuthGrant(ctx context.Context, tokenHash string, expectedType model.TokenType, grant *model.AuthGrant, now timestamp.Time) error
	CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) (string, error)
	UpdatePasswordAndRevokeOtherSessions(ctx context.Context, userID, currentSessionID, expectedPasswordHash, newPasswordHash string, now timestamp.Time) error
	CompletePasswordReset(ctx context.Context, grantHash, passwordHash string, session *model.Session, now timestamp.Time) (string, error)
}

type EmailChangeRequest struct {
	OldEmail    string
	DisplayName string
}

type authRepository struct {
	db *sqlx.DB
}

var _ AuthRepository = (*authRepository)(nil)

func NewAuthRepository(db *sqlx.DB) *authRepository {
	return &authRepository{db: db}
}

func (r *authRepository) RequestEmailChange(
	ctx context.Context,
	userID, sessionID, newEmail, tokenHash string,
	expiresAt, now timestamp.Time,
) (*EmailChangeRequest, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin email change request transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	user := &model.User{}

	err = tx.GetContext(ctx, user, `SELECT `+userSelectColumns+` FROM users WHERE id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, fmt.Errorf("load email change request user: %w", err)
	}

	if user.PrimaryEmail == newEmail {
		return nil, ErrEmailAlreadySet
	}

	var existingOwnerID string

	err = tx.GetContext(ctx, &existingOwnerID, `SELECT user_id FROM user_emails WHERE email = $1`, newEmail)
	switch {
	case err == nil && existingOwnerID != user.ID:
		return nil, ErrDuplicateUserEmail
	case err == nil:
		// Same-user aliases can be promoted to primary after token verification.
	case errors.Is(err, sql.ErrNoRows):
		// Unclaimed email; verification will claim it if it is still unowned.
	default:
		return nil, fmt.Errorf("lookup email change request alias owner: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE user_id = $1 AND type = $2 AND used_at IS NULL`, user.ID, model.TokenTypeEmailChange); err != nil {
		return nil, fmt.Errorf("delete previous email change tokens: %w", err)
	}

	result, err := tx.ExecContext(ctx, `UPDATE users SET pending_email = $1 WHERE id = $2`, newEmail, user.ID)
	if err != nil {
		return nil, fmt.Errorf("save pending email: %w", err)
	}

	if err := requireAffectedRows(result, ErrUserNotFound); err != nil {
		return nil, err
	}

	token := &model.Token{
		ID:        uuid.New().String(),
		UserID:    user.ID,
		SessionID: &sessionID,
		Type:      model.TokenTypeEmailChange,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}
	if err := insertToken(ctx, tx, token); err != nil {
		return nil, fmt.Errorf("create email change token: %w", err)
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

	return &EmailChangeRequest{OldEmail: user.PrimaryEmail, DisplayName: displayName}, nil
}

func (r *authRepository) CompleteEmailChange(ctx context.Context, userID, sessionID, tokenHash string, now timestamp.Time) (*model.User, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin email change transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	err = tx.QueryRowxContext(ctx, `
		UPDATE tokens
		SET used_at = $1
		WHERE token_hash = $2
		AND type = $3
		AND user_id = $4
		AND session_id = $5
		AND used_at IS NULL
		AND expires_at > $1
		RETURNING user_id
	`, now, tokenHash, model.TokenTypeEmailChange, userID, sessionID).Scan(&userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if hasValidEmailChangeTokenForDifferentSession(ctx, tx, userID, sessionID, tokenHash, now) {
			return nil, ErrEmailChangeSessionMismatch
		}

		return nil, ErrTokenNotFound
	case err != nil:
		return nil, fmt.Errorf("consume email change token: %w", err)
	}

	var user model.User

	err = tx.GetContext(ctx, &user, `SELECT `+userSelectColumns+` FROM users WHERE id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, fmt.Errorf("load email change user: %w", err)
	}

	if user.PendingEmail == nil || *user.PendingEmail == "" {
		return nil, ErrPendingEmailMissing
	}

	pendingEmail := *user.PendingEmail

	var existingOwnerID string

	err = tx.GetContext(ctx, &existingOwnerID, `SELECT user_id FROM user_emails WHERE email = $1`, pendingEmail)
	switch {
	case err == nil && existingOwnerID != user.ID:
		return nil, ErrDuplicateUserEmail
	case err == nil:
		// Already owned by this user; keep the alias and promote it to primary.
	case errors.Is(err, sql.ErrNoRows):
		email := &model.UserEmail{
			ID:        uuid.New().String(),
			UserID:    user.ID,
			Email:     pendingEmail,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := insertUserEmail(ctx, tx, email); err != nil {
			return nil, fmt.Errorf("claim email change alias: %w", err)
		}
	default:
		return nil, fmt.Errorf("lookup email change alias owner: %w", err)
	}

	err = tx.GetContext(ctx, &user, `
		UPDATE users
		SET primary_email = $1, pending_email = NULL
		WHERE id = $2
		RETURNING `+userSelectColumns+`
	`, pendingEmail, user.ID)
	if err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return nil, classified
		}

		return nil, fmt.Errorf("complete email change user update: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit email change transaction: %w", err)
	}

	return &user, nil
}

func hasValidEmailChangeTokenForDifferentSession(ctx context.Context, tx *sqlx.Tx, userID, sessionID, tokenHash string, now timestamp.Time) bool {
	var storedSessionID string

	err := tx.GetContext(ctx, &storedSessionID, `
		SELECT session_id
		FROM tokens
		WHERE token_hash = $1
		AND type = $2
		AND user_id = $3
		AND used_at IS NULL
		AND expires_at > $4
		AND session_id IS NOT NULL
	`, tokenHash, model.TokenTypeEmailChange, userID, now)
	if err != nil {
		return false
	}

	return storedSessionID != sessionID
}

func (r *authRepository) MarkOAuthIdentityUsed(
	ctx context.Context,
	identityID, userID, verifiedProviderEmail string,
	now timestamp.Time,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin oauth identity use transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	useProviderEmail := verifiedProviderEmail != ""
	if useProviderEmail {
		var existingOwnerID string

		err = tx.GetContext(ctx, &existingOwnerID, `SELECT user_id FROM user_emails WHERE email = $1`, verifiedProviderEmail)
		switch {
		case err == nil && existingOwnerID != userID:
			useProviderEmail = false
		case err == nil:
			if _, err := tx.ExecContext(ctx, `UPDATE user_emails SET updated_at = $1 WHERE email = $2 AND user_id = $3`, now, verifiedProviderEmail, userID); err != nil {
				return false, fmt.Errorf("refresh oauth provider email alias: %w", err)
			}
		case errors.Is(err, sql.ErrNoRows):
			if err := insertUserEmail(ctx, tx, &model.UserEmail{
				ID:        uuid.New().String(),
				UserID:    userID,
				Email:     verifiedProviderEmail,
				CreatedAt: now,
				UpdatedAt: now,
			}); err != nil {
				return false, fmt.Errorf("claim oauth provider email alias: %w", err)
			}
		default:
			return false, fmt.Errorf("lookup oauth provider email alias: %w", err)
		}
	}

	var result sql.Result
	if useProviderEmail {
		result, err = tx.ExecContext(ctx, `
			UPDATE auth_identities
			SET provider_email = $1,
			    updated_at = $2,
			    last_used_at = $2
			WHERE id = $3
			  AND user_id = $4
		`, verifiedProviderEmail, now, identityID, userID)
	} else {
		result, err = tx.ExecContext(ctx, `
			UPDATE auth_identities
			SET updated_at = $1,
			    last_used_at = $1
			WHERE id = $2
			  AND user_id = $3
		`, now, identityID, userID)
	}

	if err != nil {
		return false, fmt.Errorf("mark oauth identity used: %w", err)
	}

	if err := requireAffectedRows(result, ErrAuthIdentityNotFound); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit oauth identity use transaction: %w", err)
	}

	return useProviderEmail, nil
}

func (r *authRepository) ConsumeTokenAndCreateAuthGrant(
	ctx context.Context,
	tokenHash string,
	expectedType model.TokenType,
	grant *model.AuthGrant,
	now timestamp.Time,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reset verification transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	err = tx.QueryRowxContext(ctx, `
		UPDATE tokens
		SET used_at = $1
		WHERE token_hash = $2
		  AND type = $3
		  AND used_at IS NULL
		  AND expires_at > $1
		RETURNING user_id
	`, now, tokenHash, expectedType).Scan(&grant.UserID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrTokenNotFound
	case err != nil:
		return fmt.Errorf("consume reset verification token: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM auth_grants WHERE user_id = $1 AND type = $2 AND used_at IS NULL
	`, grant.UserID, grant.Type); err != nil {
		return fmt.Errorf("delete previous auth grants: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO auth_grants (
			id, user_id, type, token_hash, expires_at, used_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, grant.ID, grant.UserID, grant.Type, grant.TokenHash, grant.ExpiresAt, grant.UsedAt, grant.CreatedAt); err != nil {
		return fmt.Errorf("create auth grant: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reset verification transaction: %w", err)
	}

	return nil
}

func (r *authRepository) ApproveMagicLinkAndProvisionAccount(
	ctx context.Context,
	magicTokenHash string,
	user *model.User,
	primaryEmail *model.UserEmail,
	profile *model.Profile,
	subscription *model.Subscription,
	approvedAt timestamp.Time,
) (string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin magic link account transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var attempt struct {
		Email  string  `db:"email"`
		UserID *string `db:"user_id"`
	}

	err = tx.GetContext(ctx, &attempt, `
		UPDATE login_attempts
		SET status = $1, approved_at = $2
		WHERE magic_token_hash = $3
		AND purpose = $4
		AND status = $5
		AND expires_at > $2
		RETURNING email, user_id
	`, model.LoginAttemptStatusApproved, approvedAt, magicTokenHash, model.LoginAttemptPurposeSignIn, model.LoginAttemptStatusPending)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrLoginAttemptNotFound
	case err != nil:
		return "", fmt.Errorf("approve magic link login attempt: %w", err)
	}

	// Existing-email sign-ins are already bound when the link is sent, so
	// approval only needs to mark the login attempt as ready to complete.
	if attempt.UserID != nil {
		if err := tx.Commit(); err != nil {
			return "", fmt.Errorf("commit existing-user magic link approval: %w", err)
		}

		return *attempt.UserID, nil
	}

	var existingUserID string

	// The email may have been claimed after the link was sent, for example by a
	// concurrent OAuth signup. Rebind to that owner instead of creating another
	// account for the same verified email.
	err = tx.GetContext(ctx, &existingUserID, `SELECT user_id FROM user_emails WHERE email = $1`, attempt.Email)
	switch {
	case err == nil:
		if _, err := tx.ExecContext(ctx, `UPDATE login_attempts SET user_id = $1 WHERE magic_token_hash = $2`, existingUserID, magicTokenHash); err != nil {
			return "", fmt.Errorf("bind magic link attempt to existing user: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return "", fmt.Errorf("commit rebound magic link approval: %w", err)
		}

		return existingUserID, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("lookup magic link email owner: %w", err)
	}

	// No user owns the verified email yet. Create the full account now so
	// unverified magic-link requests never leave half-provisioned users behind.
	user.PrimaryEmail = attempt.Email
	primaryEmail.Email = attempt.Email

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, primary_email, password_hash, onboarded_at, created_at)
		VALUES ($1, $2, $3, $4, $5)
	`, user.ID, user.PrimaryEmail, user.PasswordHash, user.OnboardedAt, user.CreatedAt); err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return "", classified
		}

		return "", fmt.Errorf("create magic link user: %w", err)
	}

	if err := insertUserEmail(ctx, tx, primaryEmail); err != nil {
		return "", fmt.Errorf("create magic link primary email: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (id, user_id, name, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`, profile.ID, profile.UserID, profile.Name, profile.CreatedAt, profile.UpdatedAt); err != nil {
		return "", fmt.Errorf("create magic link profile: %w", err)
	}

	if err := insertSubscription(ctx, tx, subscription); err != nil {
		return "", fmt.Errorf("create magic link subscription: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE login_attempts SET user_id = $1 WHERE magic_token_hash = $2`, user.ID, magicTokenHash); err != nil {
		return "", fmt.Errorf("bind magic link attempt to provisioned user: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit magic link account transaction: %w", err)
	}

	return user.ID, nil
}

func (r *authRepository) ProvisionOAuthAccount(
	ctx context.Context,
	user *model.User,
	primaryEmail *model.UserEmail,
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
		INSERT INTO users (id, primary_email, password_hash, onboarded_at, created_at)
		VALUES ($1, $2, $3, $4, $5)
	`, user.ID, user.PrimaryEmail, user.PasswordHash, user.OnboardedAt, user.CreatedAt); err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return classified
		}

		return fmt.Errorf("create provisioned oauth user: %w", err)
	}

	if err := insertUserEmail(ctx, tx, primaryEmail); err != nil {
		return fmt.Errorf("create provisioned oauth user primary email: %w", err)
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

func (r *authRepository) ConnectOAuthIdentity(ctx context.Context, identity *model.AuthIdentity, email *model.UserEmail) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin oauth identity connect transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := insertAuthIdentity(ctx, tx, identity); err != nil {
		return fmt.Errorf("create connected oauth identity: %w", err)
	}

	if email != nil {
		if err := insertUserEmail(ctx, tx, email); err != nil {
			return fmt.Errorf("create connected oauth email alias: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit oauth identity connect transaction: %w", err)
	}

	return nil
}

func (r *authRepository) CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) (string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin onboarding transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var primaryEmail string

	err = tx.QueryRowxContext(ctx, `
		UPDATE users
		SET onboarded_at = $1
		WHERE id = $2
		RETURNING primary_email
	`, now, userID).Scan(&primaryEmail)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrUserNotFound
	case err != nil:
		return "", fmt.Errorf("complete onboarding user: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE profiles
		SET name = $1, updated_at = $2
		WHERE user_id = $3
	`, name, now, userID)
	if err != nil {
		return "", fmt.Errorf("complete onboarding profile: %w", err)
	}

	if err := requireAffectedRows(result, ErrProfileNotFound); err != nil {
		return "", err
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit onboarding transaction: %w", err)
	}

	return primaryEmail, nil
}

func (r *authRepository) UpdatePasswordAndRevokeOtherSessions(
	ctx context.Context,
	userID, currentSessionID, expectedPasswordHash, newPasswordHash string,
	now timestamp.Time,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin password change transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `
		UPDATE users
		SET password_hash = $1
		WHERE id = $2 AND password_hash = $3
	`, newPasswordHash, userID, expectedPasswordHash)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}

	if err := requireAffectedRows(result, ErrPasswordStateChanged); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET revoked_at = $1
		WHERE user_id = $2 AND id <> $3 AND revoked_at IS NULL
	`, now, userID, currentSessionID); err != nil {
		return fmt.Errorf("revoke other sessions: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit password change transaction: %w", err)
	}

	return nil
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

	var userID string

	err = tx.QueryRowxContext(ctx, `
		UPDATE auth_grants
		SET used_at = $1
		WHERE token_hash = $2 AND type = $3 AND used_at IS NULL AND expires_at > $1
		RETURNING user_id
	`, now, grantHash, model.AuthGrantTypePasswordReset).Scan(&userID)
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
		UPDATE sessions SET revoked_at = $1 WHERE user_id = $2 AND revoked_at IS NULL
	`, now, userID); err != nil {
		return "", fmt.Errorf("revoke recovered user sessions: %w", err)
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

func insertSession(ctx context.Context, executor sqlExecutor, session *model.Session) error {
	query := `
		INSERT INTO sessions (
			id, user_id, token_hash, user_agent, ip_address,
			expires_at, revoked_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`

	if _, err := executor.ExecContext(ctx, query,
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
	); err != nil {
		return fmt.Errorf("insert session: %w", err)
	}

	return nil
}

func insertUserEmail(ctx context.Context, executor sqlExecutor, email *model.UserEmail) error {
	query := `
		INSERT INTO user_emails (id, user_id, email, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`

	if _, err := executor.ExecContext(ctx, query,
		email.ID,
		email.UserID,
		email.Email,
		email.CreatedAt,
		email.UpdatedAt,
	); err != nil {
		if classified := classifyUserEmailWriteError(err); errors.Is(classified, ErrDuplicateUserEmail) {
			return classified
		}

		return fmt.Errorf("insert user email: %w", err)
	}

	return nil
}
