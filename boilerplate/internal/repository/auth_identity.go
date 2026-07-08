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
	ErrAuthIdentityNotFound                 = errors.New("auth identity not found")
	ErrDuplicateAuthIdentityProviderSubject = errors.New("auth identity provider subject already exists")
	ErrDuplicateAuthIdentityUserProvider    = errors.New("auth identity user provider already exists")
)

const authIdentityColumns = "id, user_id, provider, provider_subject, provider_email, created_at, updated_at, last_used_at"

// AuthIdentityRepository defines persistence operations for connected OAuth identities.
// consumeriface:ignore
type AuthIdentityRepository interface {
	ByProviderSubject(ctx context.Context, provider model.OAuthProvider, providerSubject string) (*model.AuthIdentity, error)
	ByUserProvider(ctx context.Context, userID string, provider model.OAuthProvider) (*model.AuthIdentity, error)
	ListByUser(ctx context.Context, userID string) ([]*model.AuthIdentity, error)
	CountByUser(ctx context.Context, userID string) (int, error)
	MarkUsed(ctx context.Context, id string, now timestamp.Time) error
	MarkUsedWithProviderEmail(ctx context.Context, id, providerEmail string, now timestamp.Time) error
	DeleteByUserProvider(ctx context.Context, userID string, provider model.OAuthProvider) error
}

type authIdentityRepository struct {
	db *sqlx.DB
}

var _ AuthIdentityRepository = (*authIdentityRepository)(nil)

func NewAuthIdentityRepository(db *sqlx.DB) *authIdentityRepository {
	return &authIdentityRepository{db: db}
}

func insertAuthIdentity(ctx context.Context, executor sqlExecutor, identity *model.AuthIdentity) error {
	query := `
		INSERT INTO auth_identities (
			id, user_id, provider, provider_subject, provider_email,
			created_at, updated_at, last_used_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`

	if _, err := executor.ExecContext(ctx, query,
		identity.ID,
		identity.UserID,
		identity.Provider,
		identity.ProviderSubject,
		identity.ProviderEmail,
		identity.CreatedAt,
		identity.UpdatedAt,
		identity.LastUsedAt,
	); err != nil {
		classified := classifyAuthIdentityWriteError(err)
		switch {
		case errors.Is(classified, ErrDuplicateAuthIdentityProviderSubject),
			errors.Is(classified, ErrDuplicateAuthIdentityUserProvider):
			return classified
		default:
			return fmt.Errorf("insert auth identity: %w", err)
		}
	}

	return nil
}

func (r *authIdentityRepository) ByProviderSubject(ctx context.Context, provider model.OAuthProvider, providerSubject string) (*model.AuthIdentity, error) {
	identity := &model.AuthIdentity{}
	query := `SELECT ` + authIdentityColumns + ` FROM auth_identities WHERE provider = $1 AND provider_subject = $2`

	err := r.db.GetContext(ctx, identity, query, provider, providerSubject)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAuthIdentityNotFound
	case err != nil:
		return nil, fmt.Errorf("get auth identity by provider subject: %w", err)
	}

	return identity, nil
}

func (r *authIdentityRepository) ByUserProvider(ctx context.Context, userID string, provider model.OAuthProvider) (*model.AuthIdentity, error) {
	identity := &model.AuthIdentity{}
	query := `SELECT ` + authIdentityColumns + ` FROM auth_identities WHERE user_id = $1 AND provider = $2`

	err := r.db.GetContext(ctx, identity, query, userID, provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAuthIdentityNotFound
	case err != nil:
		return nil, fmt.Errorf("get auth identity by user provider: %w", err)
	}

	return identity, nil
}

func (r *authIdentityRepository) ListByUser(ctx context.Context, userID string) ([]*model.AuthIdentity, error) {
	identities := []*model.AuthIdentity{}
	query := `SELECT ` + authIdentityColumns + ` FROM auth_identities WHERE user_id = $1 ORDER BY provider`

	if err := r.db.SelectContext(ctx, &identities, query, userID); err != nil {
		return nil, fmt.Errorf("list auth identities by user: %w", err)
	}

	return identities, nil
}

func (r *authIdentityRepository) CountByUser(ctx context.Context, userID string) (int, error) {
	var count int
	if err := r.db.GetContext(ctx, &count, `SELECT COUNT(*) FROM auth_identities WHERE user_id = $1`, userID); err != nil {
		return 0, fmt.Errorf("count auth identities by user: %w", err)
	}

	return count, nil
}

func (r *authIdentityRepository) MarkUsed(
	ctx context.Context,
	id string,
	now timestamp.Time,
) error {
	result, err := r.db.ExecContext(ctx, `
		UPDATE auth_identities
		SET updated_at = $1,
		    last_used_at = $1
		WHERE id = $2
	`, now, id)
	if err != nil {
		return fmt.Errorf("mark auth identity used: %w", err)
	}

	return requireAffectedRows(result, ErrAuthIdentityNotFound)
}

func (r *authIdentityRepository) MarkUsedWithProviderEmail(
	ctx context.Context,
	id, providerEmail string,
	now timestamp.Time,
) error {
	result, err := r.db.ExecContext(ctx, `
		UPDATE auth_identities
		SET provider_email = $1,
		    updated_at = $2,
		    last_used_at = $2
		WHERE id = $3
	`, providerEmail, now, id)
	if err != nil {
		return fmt.Errorf("mark auth identity used with provider email: %w", err)
	}

	return requireAffectedRows(result, ErrAuthIdentityNotFound)
}

func (r *authIdentityRepository) DeleteByUserProvider(ctx context.Context, userID string, provider model.OAuthProvider) error {
	result, err := r.db.ExecContext(ctx, `DELETE FROM auth_identities WHERE user_id = $1 AND provider = $2`, userID, provider)
	if err != nil {
		return fmt.Errorf("delete auth identity by user provider: %w", err)
	}

	return requireAffectedRows(result, ErrAuthIdentityNotFound)
}

func classifyAuthIdentityWriteError(err error) error {
	switch {
	case isDuplicateAuthIdentityProviderSubjectError(err):
		return ErrDuplicateAuthIdentityProviderSubject
	case isDuplicateAuthIdentityUserProviderError(err):
		return ErrDuplicateAuthIdentityUserProvider
	default:
		return err
	}
}

func isDuplicateAuthIdentityProviderSubjectError(err error) bool {
	if err == nil {
		return false
	}

	message := strings.ToLower(err.Error())

	return (strings.Contains(message, "unique constraint failed") &&
		strings.Contains(message, "auth_identities.provider") &&
		strings.Contains(message, "auth_identities.provider_subject")) ||
		(strings.Contains(message, "duplicate key value") &&
			strings.Contains(message, "idx_auth_identities_provider_subject"))
}

func isDuplicateAuthIdentityUserProviderError(err error) bool {
	if err == nil {
		return false
	}

	message := strings.ToLower(err.Error())

	return (strings.Contains(message, "unique constraint failed") &&
		strings.Contains(message, "auth_identities.user_id") &&
		strings.Contains(message, "auth_identities.provider")) ||
		(strings.Contains(message, "duplicate key value") &&
			strings.Contains(message, "idx_auth_identities_user_provider"))
}
