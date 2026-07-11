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
	ErrAPIKeyNotFound = errors.New("api key not found")
	ErrAPIKeyRevoked  = errors.New("api key revoked")
)

//nolint:gosec // Column list names sensitive fields but does not contain credential material.
const apiKeyColumns = "id, key_id, user_id, name, key_prefix, key_hash, hash_version, actions, status, not_before, expires_at, revoked_at, revoked_reason, last_used_at, last_used_ip, last_used_user_agent, ip_allowlist, created_at, updated_at"

// APIKeyRepository defines persistence operations for account-owned API keys.
// consumeriface:ignore
type APIKeyRepository interface {
	Create(ctx context.Context, key *model.APIKey) error
	ByID(ctx context.Context, userID, id string) (*model.APIKey, error)
	ByKeyID(ctx context.Context, keyID string) (*model.APIKey, error)
	ListByUserID(ctx context.Context, userID, status string, limit, offset int) ([]*model.APIKey, error)
	Update(ctx context.Context, key *model.APIKey) (*model.APIKey, error)
	Revoke(ctx context.Context, userID, id, reason string, revokedAt timestamp.Time) error
	TouchUsageIfActive(ctx context.Context, id, ip, userAgent string, usedAt, staleBefore timestamp.Time) (bool, error)
}

type apiKeyRepository struct {
	db *sqlx.DB
}

var _ APIKeyRepository = (*apiKeyRepository)(nil)

func NewAPIKeyRepository(db *sqlx.DB) *apiKeyRepository {
	return &apiKeyRepository{db: db}
}

func (r *apiKeyRepository) Create(ctx context.Context, key *model.APIKey) error {
	query := `
		INSERT INTO api_keys (
			id, key_id, user_id, name, key_prefix, key_hash,
			hash_version, actions, status, not_before, expires_at, revoked_at,
			revoked_reason, last_used_at, last_used_ip, last_used_user_agent,
			ip_allowlist, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11, $12,
			$13, $14, $15, $16, $17, $18, $19
		)
	`

	_, err := r.db.ExecContext(ctx,
		query,
		key.ID,
		key.KeyID,
		key.UserID,
		key.Name,
		key.KeyPrefix,
		key.KeyHash,
		key.HashVersion,
		key.Actions,
		key.Status,
		key.NotBefore,
		key.ExpiresAt,
		key.RevokedAt,
		key.RevokedReason,
		key.LastUsedAt,
		key.LastUsedIP,
		key.LastUsedUserAgent,
		key.IPAllowlist,
		key.CreatedAt,
		key.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("create api key: %w", err)
	}

	return nil
}

func (r *apiKeyRepository) ByID(ctx context.Context, userID, id string) (*model.APIKey, error) {
	key := &model.APIKey{}
	query := `SELECT ` + apiKeyColumns + ` FROM api_keys WHERE id = $1 AND user_id = $2`

	err := r.db.GetContext(ctx, key, query, id, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAPIKeyNotFound
	case err != nil:
		return nil, fmt.Errorf("get api key by id: %w", err)
	}

	return key, nil
}

func (r *apiKeyRepository) ByKeyID(ctx context.Context, keyID string) (*model.APIKey, error) {
	key := &model.APIKey{}
	query := `SELECT ` + apiKeyColumns + ` FROM api_keys WHERE key_id = $1`

	err := r.db.GetContext(ctx, key, query, keyID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAPIKeyNotFound
	case err != nil:
		return nil, fmt.Errorf("get api key by key id: %w", err)
	}

	return key, nil
}

func (r *apiKeyRepository) ListByUserID(ctx context.Context, userID, status string, limit, offset int) ([]*model.APIKey, error) {
	var keys []*model.APIKey

	query := `SELECT ` + apiKeyColumns + `
		FROM api_keys
		WHERE user_id = $1
		  AND ($2 = 'all' OR status = $2)
		ORDER BY created_at DESC, id ASC
		LIMIT $3 OFFSET $4`

	if err := r.db.SelectContext(ctx, &keys, query, userID, status, limit, offset); err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}

	return keys, nil
}

func (r *apiKeyRepository) Update(ctx context.Context, key *model.APIKey) (*model.APIKey, error) {
	key.UpdatedAt = timestamp.Now()
	query := `
		UPDATE api_keys
		SET name = $1,
		    not_before = $2,
		    expires_at = $3,
		    ip_allowlist = $4,
		    updated_at = $5
		WHERE id = $6 AND user_id = $7
		  AND status = $8
		RETURNING ` + apiKeyColumns

	updated := &model.APIKey{}
	err := r.db.GetContext(ctx, updated, query,
		key.Name,
		key.NotBefore,
		key.ExpiresAt,
		key.IPAllowlist,
		key.UpdatedAt,
		key.ID,
		key.UserID,
		model.APIKeyStatusActive,
	)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		existing, lookupErr := r.ByID(ctx, key.UserID, key.ID)
		if lookupErr != nil {
			return nil, lookupErr
		}

		if existing.Status == model.APIKeyStatusRevoked {
			return nil, ErrAPIKeyRevoked
		}

		return nil, ErrAPIKeyNotFound
	case err != nil:
		return nil, fmt.Errorf("update api key: %w", err)
	}

	return updated, nil
}

func (r *apiKeyRepository) Revoke(ctx context.Context, userID, id, reason string, revokedAt timestamp.Time) error {
	query := `
		UPDATE api_keys
		SET status = $1,
		    revoked_at = $2,
		    revoked_reason = $3,
		    updated_at = $4
			WHERE id = $5 AND user_id = $6 AND status = $7
	`

	result, err := r.db.ExecContext(ctx, query, model.APIKeyStatusRevoked, revokedAt, reason, revokedAt, id, userID, model.APIKeyStatusActive)
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check revoked api key rows: %w", err)
	}

	if rows > 0 {
		return nil
	}

	existing, err := r.ByID(ctx, userID, id)
	if err != nil {
		return err
	}

	if existing.Status == model.APIKeyStatusRevoked {
		return nil
	}

	return ErrAPIKeyNotFound
}

func (r *apiKeyRepository) TouchUsageIfActive(ctx context.Context, id, ip, userAgent string, usedAt, staleBefore timestamp.Time) (bool, error) {
	query := `
		UPDATE api_keys
		SET last_used_at = CASE WHEN last_used_at IS NULL OR last_used_at < $6 THEN $1 ELSE last_used_at END,
		    last_used_ip = CASE WHEN last_used_at IS NULL OR last_used_at < $6 THEN $2 ELSE last_used_ip END,
		    last_used_user_agent = CASE WHEN last_used_at IS NULL OR last_used_at < $6 THEN $3 ELSE last_used_user_agent END,
		    updated_at = CASE WHEN last_used_at IS NULL OR last_used_at < $6 THEN $4 ELSE updated_at END
		WHERE id = $5
		  AND status = $7
		RETURNING id
	`

	var matchedID string

	err := r.db.QueryRowContext(ctx, query, usedAt, ip, userAgent, usedAt, id, staleBefore, model.APIKeyStatusActive).Scan(&matchedID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("update api key usage: %w", err)
	}

	return true, nil
}
