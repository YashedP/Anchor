package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrUserEmailNotFound   = errors.New("user email not found")
	ErrDuplicateUserEmail  = errors.New("user email already exists")
	ErrUserEmailNotPrimary = errors.New("user email must match primary email")
)

// UserEmailRepository defines persistence operations for verified account email identifiers.
// consumeriface:ignore
type UserEmailRepository interface {
	ByEmail(ctx context.Context, email string) (*model.UserEmail, error)
	ClaimEmail(ctx context.Context, userID, email string, now timestamp.Time) (*model.UserEmail, error)
}

type userEmailRepository struct {
	db *sqlx.DB
}

var _ UserEmailRepository = (*userEmailRepository)(nil)

func NewUserEmailRepository(db *sqlx.DB) *userEmailRepository {
	return &userEmailRepository{db: db}
}

func (r *userEmailRepository) ByEmail(ctx context.Context, email string) (*model.UserEmail, error) {
	userEmail := &model.UserEmail{}
	query := `
		SELECT ue.id, ue.user_id, ue.email, ue.created_at, ue.updated_at
		FROM user_emails ue
		JOIN users u ON u.id = ue.user_id AND u.primary_email = ue.email
		WHERE ue.email = $1
	`

	err := r.db.GetContext(ctx, userEmail, query, email)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserEmailNotFound
	case err != nil:
		return nil, fmt.Errorf("get user email by email: %w", err)
	}

	return userEmail, nil
}

func (r *userEmailRepository) ClaimEmail(
	ctx context.Context,
	userID, email string,
	now timestamp.Time,
) (*model.UserEmail, error) {
	var primaryEmail string
	if err := r.db.GetContext(ctx, &primaryEmail, `SELECT primary_email FROM users WHERE id = $1`, userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}

		return nil, fmt.Errorf("load user email owner: %w", err)
	}

	if primaryEmail != email {
		return nil, ErrUserEmailNotPrimary
	}

	existing, err := r.ByEmail(ctx, email)
	switch {
	case err == nil && existing.UserID != userID:
		return nil, ErrDuplicateUserEmail
	case err == nil:
		return existing, nil
	case errors.Is(err, ErrUserEmailNotFound):
		userEmail := &model.UserEmail{
			ID:        uuid.New().String(),
			UserID:    userID,
			Email:     email,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := insertUserEmail(ctx, r.db, userEmail); err != nil {
			return nil, err
		}

		return userEmail, nil
	default:
		return nil, err
	}
}

func isDuplicateUserEmailError(err error) bool {
	if err == nil {
		return false
	}

	message := strings.ToLower(err.Error())

	return (strings.Contains(message, "unique constraint failed") &&
		strings.Contains(message, "user_emails.email")) ||
		(strings.Contains(message, "duplicate key value") &&
			(strings.Contains(message, "user_emails_email") || strings.Contains(message, "(email)")))
}

func classifyUserEmailWriteError(err error) error {
	if isDuplicateUserEmailError(err) {
		return ErrDuplicateUserEmail
	}

	return err
}
