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
	ErrAuthGrantNotFound    = errors.New("auth grant not found")
	ErrPasswordStateChanged = errors.New("password changed concurrently")
)

// AuthRepository owns transactions spanning authentication-related tables.
// consumeriface:ignore
type AuthRepository interface {
	ProvisionAccount(ctx context.Context, user *model.User, profile *model.Profile, subscription *model.Subscription) error
	ProvisionOAuthAccount(ctx context.Context, user *model.User, profile *model.Profile, subscription *model.Subscription, identity *model.AuthIdentity) error
	ConsumeTokenAndCreateAuthGrant(ctx context.Context, tokenHash string, expectedType model.TokenType, grant *model.AuthGrant, now timestamp.Time) error
	CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) (*model.User, *model.Profile, error)
	UpdatePasswordAndRevokeOtherSessions(ctx context.Context, userID, currentSessionID, expectedPasswordHash, newPasswordHash string, now timestamp.Time) error
	CompletePasswordReset(ctx context.Context, grantHash, passwordHash string, session *model.Session, now timestamp.Time) (string, error)
}

type authRepository struct {
	db *sqlx.DB
}

var _ AuthRepository = (*authRepository)(nil)

//nolint:funcorder // Constructor follows the aggregate method declaration to keep the interface flow readable.
func NewAuthRepository(db *sqlx.DB) *authRepository {
	return &authRepository{db: db}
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

func (r *authRepository) ProvisionAccount(
	ctx context.Context,
	user *model.User,
	profile *model.Profile,
	subscription *model.Subscription,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account provisioning transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, email, password_hash, email_verified_at, onboarded_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, user.ID, user.Email, user.PasswordHash, user.EmailVerifiedAt, user.OnboardedAt, user.CreatedAt); err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return classified
		}

		return fmt.Errorf("create provisioned user: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (id, user_id, name, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`, profile.ID, profile.UserID, profile.Name, profile.CreatedAt, profile.UpdatedAt); err != nil {
		return fmt.Errorf("create provisioned profile: %w", err)
	}

	if err := insertSubscription(ctx, tx, subscription); err != nil {
		return fmt.Errorf("create provisioned subscription: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account provisioning transaction: %w", err)
	}

	return nil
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
		INSERT INTO users (id, email, password_hash, email_verified_at, onboarded_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, user.ID, user.Email, user.PasswordHash, user.EmailVerifiedAt, user.OnboardedAt, user.CreatedAt); err != nil {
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

func (r *authRepository) CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) (*model.User, *model.Profile, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin onboarding transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	user := &model.User{}
	err = tx.GetContext(ctx, user, `
		UPDATE users
		SET onboarded_at = $1
		WHERE id = $2
		RETURNING `+userColumns+`
	`, now, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil, ErrUserNotFound
	case err != nil:
		return nil, nil, fmt.Errorf("complete onboarding user: %w", err)
	}

	profile := &model.Profile{}
	err = tx.GetContext(ctx, profile, `
		UPDATE profiles
		SET name = $1, updated_at = $2
		WHERE user_id = $3
		RETURNING `+profileColumns+`
	`, name, now, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil, ErrProfileNotFound
	case err != nil:
		return nil, nil, fmt.Errorf("complete onboarding profile: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit onboarding transaction: %w", err)
	}

	return user, profile, nil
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
			current_period_end, amount, currency, interval,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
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
