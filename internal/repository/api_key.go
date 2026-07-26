package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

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

const (
	apiKeySortAscending  = "asc"
	apiKeySortDescending = "desc"
)

// APIKeyRepository defines persistence operations for account-owned API keys.
// consumeriface:ignore
type APIKeyRepository interface {
	Create(ctx context.Context, key *model.APIKey) error
	ByID(ctx context.Context, userID, id string) (*model.APIKey, error)
	ByKeyID(ctx context.Context, keyID string) (*model.APIKey, error)
	ListByUserID(ctx context.Context, input APIKeyListQuery) (*APIKeyListResult, error)
	Update(ctx context.Context, key *model.APIKey) (*model.APIKey, error)
	Revoke(ctx context.Context, userID, id, reason string, revokedAt timestamp.Time) error
	TouchUsageIfStale(ctx context.Context, id, ip, userAgent string, usedAt, staleBefore timestamp.Time) error
}

type APIKeyListQuery struct {
	UserID       string
	Status       string
	Availability string
	Search       string
	Sort         string
	Direction    string
	Limit        int
	EvaluatedAt  timestamp.Time
	Backward     bool
	Boundary     *APIKeyListBoundary
}

type APIKeyListBoundary struct {
	Tier       int
	Name       string
	ID         string
	CreatedAt  timestamp.Time
	LastUsedAt *timestamp.Time
	ExpiresAt  *timestamp.Time
}

type APIKeyListResult struct {
	Items []*model.APIKey
	Total int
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

func (r *apiKeyRepository) ListByUserID(ctx context.Context, input APIKeyListQuery) (*APIKeyListResult, error) {
	where, args := apiKeyListWhere(input)

	var total int
	if err := r.db.GetContext(ctx, &total, r.db.Rebind(`SELECT COUNT(*) FROM api_keys WHERE `+where), args...); err != nil {
		return nil, fmt.Errorf("count api keys: %w", err)
	}

	boundary, boundaryArgs := apiKeyListBoundaryCondition(input)
	if boundary != "" {
		where += " AND (" + boundary + ")"

		args = append(args, boundaryArgs...)
	}

	args = append(args, input.Limit)
	query := `SELECT ` + apiKeyColumns + ` FROM api_keys WHERE ` + where +
		` ORDER BY ` + apiKeyListOrder(input.Sort, input.Direction, input.Backward) + ` LIMIT ?`

	var keys []*model.APIKey
	if err := r.db.SelectContext(ctx, &keys, r.db.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}

	if input.Backward {
		slices.Reverse(keys)
	}

	for _, key := range keys {
		key.Availability = key.EffectiveAvailability(input.EvaluatedAt)
	}

	return &APIKeyListResult{Items: keys, Total: total}, nil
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

func (r *apiKeyRepository) TouchUsageIfStale(ctx context.Context, id, ip, userAgent string, usedAt, staleBefore timestamp.Time) error {
	query := `
		UPDATE api_keys
		SET last_used_at = $1,
		    last_used_ip = $2,
		    last_used_user_agent = $3,
		    updated_at = $4
		WHERE id = $5
		  AND status = $7
		  AND (last_used_at IS NULL OR last_used_at < $6)
	`

	if _, err := r.db.ExecContext(ctx, query, usedAt, ip, userAgent, usedAt, id, staleBefore, model.APIKeyStatusActive); err != nil {
		return fmt.Errorf("update stale api key usage: %w", err)
	}

	return nil
}

func apiKeyListWhere(input APIKeyListQuery) (string, []any) {
	conditions := []string{"user_id=?"}
	args := []any{input.UserID}

	if input.Status != "" && input.Status != "all" {
		conditions = append(conditions, "status=?")
		args = append(args, input.Status)
	}

	if input.Search != "" {
		search := "%" + escapeAPIKeyLike(strings.ToLower(input.Search)) + "%"

		conditions = append(conditions, `(LOWER(name) LIKE ? ESCAPE '\' OR LOWER(key_prefix) LIKE ? ESCAPE '\' OR LOWER(key_id) LIKE ? ESCAPE '\')`)
		args = append(args, search, search, search)
	}

	switch input.Availability {
	case string(model.APIKeyAvailabilityActive):
		conditions = append(conditions, `status='active' AND (not_before IS NULL OR not_before<=?) AND (expires_at IS NULL OR expires_at>?)`)
		args = append(args, input.EvaluatedAt, input.EvaluatedAt)
	case string(model.APIKeyAvailabilityNotYetValid):
		conditions = append(conditions, `status='active' AND not_before>? AND (expires_at IS NULL OR expires_at>?)`)
		args = append(args, input.EvaluatedAt, input.EvaluatedAt)
	case string(model.APIKeyAvailabilityExpired):
		conditions = append(conditions, `(status='expired' OR (status='active' AND expires_at IS NOT NULL AND expires_at<=?))`)
		args = append(args, input.EvaluatedAt)
	case string(model.APIKeyAvailabilitySuspended):
		conditions = append(conditions, `status='suspended'`)
	case string(model.APIKeyAvailabilityRevoked):
		conditions = append(conditions, `status='revoked'`)
	}

	return strings.Join(conditions, " AND "), args
}

func apiKeyListOrder(sortBy, direction string, backward bool) string {
	valueDirection := direction
	tieDirection := apiKeySortAscending
	tierDirection := apiKeySortAscending

	if backward {
		valueDirection = reverseAPIKeyDirection(valueDirection)
		tieDirection = apiKeySortDescending
		tierDirection = apiKeySortDescending
	}

	switch sortBy {
	case "name":
		return "LOWER(name) " + valueDirection + ", id " + tieDirection
	case "last_used_at":
		return apiKeyLastUsedTierExpression() + " " + tierDirection + ", last_used_at " + valueDirection +
			", LOWER(name) " + tieDirection + ", id " + tieDirection
	case "expires_at":
		return apiKeyExpiresTierExpression() + " " + tierDirection + ", expires_at " + valueDirection +
			", LOWER(name) " + tieDirection + ", id " + tieDirection
	default:
		return "created_at " + valueDirection + ", LOWER(name) " + tieDirection + ", id " + tieDirection
	}
}

func apiKeyListBoundaryCondition(input APIKeyListQuery) (string, []any) {
	if input.Boundary == nil {
		return "", nil
	}

	forward := !input.Backward
	valueOperator := orderedAPIKeyOperator(input.Direction, forward)
	tieOperator := orderedAPIKeyOperator("asc", forward)
	boundary := input.Boundary

	switch input.Sort {
	case "name":
		return `(LOWER(name) ` + valueOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))`,
			[]any{boundary.Name, boundary.Name, boundary.ID}
	case "last_used_at":
		return apiKeyNullableTimeBoundary(
			apiKeyLastUsedTierExpression(),
			"last_used_at",
			boundary.Tier,
			boundary.LastUsedAt,
			boundary.Name,
			boundary.ID,
			valueOperator,
			tieOperator,
			forward,
		)
	case "expires_at":
		return apiKeyNullableTimeBoundary(
			apiKeyExpiresTierExpression(),
			"expires_at",
			boundary.Tier,
			boundary.ExpiresAt,
			boundary.Name,
			boundary.ID,
			valueOperator,
			tieOperator,
			forward,
		)
	default:
		return `(created_at ` + valueOperator + ` ? OR (created_at=? AND
			(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))`,
			[]any{boundary.CreatedAt, boundary.CreatedAt, boundary.Name, boundary.Name, boundary.ID}
	}
}

func apiKeyNullableTimeBoundary(
	tierExpression, column string,
	tier int,
	value *timestamp.Time,
	name, id, valueOperator, tieOperator string,
	forward bool,
) (string, []any) {
	tierOperator := orderedAPIKeyOperator("asc", forward)
	if tier != 0 || value == nil {
		return `(` + tierExpression + ` ` + tierOperator + ` ? OR (` + tierExpression + `=? AND
			(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))`,
			[]any{tier, tier, name, name, id}
	}

	return `(` + tierExpression + ` ` + tierOperator + ` ? OR (` + tierExpression + `=? AND
		(` + column + ` ` + valueOperator + ` ? OR (` + column + `=? AND
		(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))))`,
		[]any{tier, tier, value, value, name, name, id}
}

func apiKeyLastUsedTierExpression() string {
	return "CASE WHEN last_used_at IS NULL THEN 1 ELSE 0 END"
}

func apiKeyExpiresTierExpression() string {
	return "CASE WHEN expires_at IS NULL THEN 1 ELSE 0 END"
}

func orderedAPIKeyOperator(direction string, forward bool) string {
	if (direction == apiKeySortAscending) == forward {
		return ">"
	}

	return "<"
}

func reverseAPIKeyDirection(direction string) string {
	if direction == apiKeySortAscending {
		return apiKeySortDescending
	}

	return apiKeySortAscending
}

func escapeAPIKeyLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)

	return strings.ReplaceAll(value, `_`, `\_`)
}
