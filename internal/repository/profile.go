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

var ErrProfileNotFound = errors.New("profile not found")

// ProfileRepository defines persistence operations for profiles.
// consumeriface:ignore
type ProfileRepository interface {
	ByUserID(ctx context.Context, userID string) (*model.Profile, error)
	Create(ctx context.Context, profile *model.Profile) error
	UpdateName(ctx context.Context, userID, name string) (*model.Profile, error)
	CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) error
}

const profileColumns = "id, user_id, name, onboarded_at, created_at, updated_at"

type profileRepository struct {
	db *sqlx.DB
}

var _ ProfileRepository = (*profileRepository)(nil)

func NewProfileRepository(db *sqlx.DB) *profileRepository {
	return &profileRepository{db: db}
}

func (r *profileRepository) ByUserID(ctx context.Context, userID string) (*model.Profile, error) {
	var profile model.Profile

	err := r.db.GetContext(ctx, &profile, `SELECT `+profileColumns+` FROM profiles WHERE user_id = $1`, userID)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrProfileNotFound
	case err != nil:
		return nil, fmt.Errorf("get profile by user id: %w", err)
	}

	return &profile, nil
}

func (r *profileRepository) Create(ctx context.Context, profile *model.Profile) error {
	if profile.ID == "" {
		profile.ID = uuid.New().String()
	}

	if profile.CreatedAt.IsZero() {
		profile.CreatedAt = timestamp.Now()
	}

	if profile.UpdatedAt.IsZero() {
		profile.UpdatedAt = timestamp.Now()
	}

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO profiles (id, user_id, name, onboarded_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, profile.ID, profile.UserID, profile.Name, profile.OnboardedAt, profile.CreatedAt, profile.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create profile: %w", err)
	}

	return nil
}

func (r *profileRepository) UpdateName(ctx context.Context, userID, name string) (*model.Profile, error) {
	profile := &model.Profile{}

	err := r.db.GetContext(ctx, profile, `
		UPDATE profiles
		SET name = $1, updated_at = $2
		WHERE user_id = $3
		RETURNING `+profileColumns+`
	`, name, timestamp.Now(), userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrProfileNotFound
	case err != nil:
		return nil, fmt.Errorf("update profile name: %w", err)
	}

	return profile, nil
}

// CompleteOnboarding records the display name chosen at onboarding and marks
// the profile onboarded.
func (r *profileRepository) CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `
		UPDATE profiles
		SET name = $1, onboarded_at = $2, updated_at = $2
		WHERE user_id = $3
	`, name, now, userID)
	if err != nil {
		return fmt.Errorf("complete onboarding: %w", err)
	}

	return requireAffectedRows(result, ErrProfileNotFound)
}
