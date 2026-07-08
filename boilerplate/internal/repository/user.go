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
	ErrUserNotFound           = errors.New("user not found")
	ErrDuplicateEmail         = errors.New("email already exists")
	ErrEmailAlreadySet        = errors.New("email already set")
	ErrProfileNotFound        = errors.New("profile not found")
	ErrPasswordAlreadySet     = errors.New("password already set")
	ErrPasswordNotSet         = errors.New("password not set")
	ErrAccountDeletionBlocked = errors.New("account deletion blocked")
)

const userSelectColumns = "id, primary_email, password_hash, pending_email, onboarded_at, created_at"

type AccountDeletionData struct {
	Email       string
	DisplayName string
	Files       []*model.File
}

// UserRepository defines persistence operations for users.
// consumeriface:ignore
type UserRepository interface {
	ByID(ctx context.Context, id string) (*model.User, error)
	ByLoginEmail(ctx context.Context, email string) (*model.User, error)
	SetPasswordIfUnset(ctx context.Context, userID, passwordHash string) (*model.User, error)
	RemovePasswordIfSet(ctx context.Context, userID string) (*model.User, error)
	Update(ctx context.Context, user *model.User) error
	Delete(ctx context.Context, id string) error
	DeleteAccountIfAllowed(ctx context.Context, userID string, now timestamp.Time) (*AccountDeletionData, error)
}

type userRepository struct {
	db *sqlx.DB
}

var _ UserRepository = (*userRepository)(nil)

func NewUserRepository(db *sqlx.DB) *userRepository {
	return &userRepository{db: db}
}

func (r *userRepository) ByID(ctx context.Context, id string) (*model.User, error) {
	user := &model.User{}
	query := `SELECT ` + userSelectColumns + ` FROM users WHERE id = $1`

	err := r.db.GetContext(ctx, user, query, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, fmt.Errorf("get user by id: %w", err)
	}

	return user, nil
}

func (r *userRepository) ByLoginEmail(ctx context.Context, email string) (*model.User, error) {
	user := &model.User{}
	query := `
		SELECT u.id, u.primary_email, u.password_hash, u.pending_email, u.onboarded_at, u.created_at
		FROM user_emails ue
		JOIN users u ON u.id = ue.user_id
		WHERE ue.email = $1
	`

	err := r.db.GetContext(ctx, user, query, email)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, fmt.Errorf("get user by login email: %w", err)
	}

	return user, nil
}

func (r *userRepository) Update(ctx context.Context, user *model.User) error {
	query := `UPDATE users SET primary_email = $1, password_hash = $2, pending_email = $3, onboarded_at = $4 WHERE id = $5`

	result, err := r.db.ExecContext(ctx, query, user.PrimaryEmail, user.PasswordHash, user.PendingEmail, user.OnboardedAt, user.ID)
	if err != nil {
		if classified := classifyUserWriteError(err); errors.Is(classified, ErrDuplicateEmail) {
			return classified
		}

		return fmt.Errorf("update user: %w", err)
	}

	return requireAffectedRows(result, ErrUserNotFound)
}

func (r *userRepository) SetPasswordIfUnset(ctx context.Context, userID, passwordHash string) (*model.User, error) {
	user := &model.User{}

	err := r.db.GetContext(ctx, user, `
		UPDATE users
		SET password_hash = $1
		WHERE id = $2
		  AND (password_hash IS NULL OR password_hash = '')
		RETURNING `+userSelectColumns,
		passwordHash,
		userID,
	)
	switch {
	case err == nil:
		return user, nil
	case errors.Is(err, sql.ErrNoRows):
		if _, lookupErr := r.ByID(ctx, userID); lookupErr != nil {
			return nil, lookupErr
		}

		return nil, ErrPasswordAlreadySet
	default:
		return nil, fmt.Errorf("set password if unset: %w", err)
	}
}

func (r *userRepository) RemovePasswordIfSet(ctx context.Context, userID string) (*model.User, error) {
	user := &model.User{}

	err := r.db.GetContext(ctx, user, `
		UPDATE users
		SET password_hash = NULL
		WHERE id = $1
		  AND password_hash IS NOT NULL
		  AND password_hash <> ''
		RETURNING `+userSelectColumns,
		userID,
	)
	switch {
	case err == nil:
		return user, nil
	case errors.Is(err, sql.ErrNoRows):
		if _, lookupErr := r.ByID(ctx, userID); lookupErr != nil {
			return nil, lookupErr
		}

		return nil, ErrPasswordNotSet
	default:
		return nil, fmt.Errorf("remove password if set: %w", err)
	}
}

func (r *userRepository) Delete(ctx context.Context, id string) error {
	query := `DELETE FROM users WHERE id = $1`

	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check deleted user rows: %w", err)
	}

	if rows == 0 {
		return ErrUserNotFound
	}

	return nil
}

func (r *userRepository) DeleteAccountIfAllowed(ctx context.Context, userID string, now timestamp.Time) (*AccountDeletionData, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin account deletion transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	user := &model.User{}

	err = tx.GetContext(ctx, user, `SELECT `+userSelectColumns+` FROM users WHERE id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, fmt.Errorf("load account deletion user: %w", err)
	}

	subscription := &model.Subscription{}

	err = tx.GetContext(ctx, subscription, `SELECT `+subscriptionColumns+` FROM subscriptions WHERE user_id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("load account deletion subscription: %w", err)
	}

	if subscription.BlocksAccountDeletionAt(now.Time) {
		return nil, ErrAccountDeletionBlocked
	}

	displayName := "User"

	var profileName string

	err = tx.GetContext(ctx, &profileName, `SELECT name FROM profiles WHERE user_id = $1`, userID)
	switch {
	case err == nil && strings.TrimSpace(profileName) != "":
		displayName = profileName
	case err == nil:
		// Keep the generic fallback for blank profile names.
	case errors.Is(err, sql.ErrNoRows):
		// Keep the generic fallback when profile state is unexpectedly absent.
	default:
		return nil, fmt.Errorf("load account deletion profile: %w", err)
	}

	files := []*model.File{}
	if err := tx.SelectContext(ctx, &files, `SELECT `+fileColumns+` FROM files WHERE user_id = $1 ORDER BY created_at DESC`, userID); err != nil {
		return nil, fmt.Errorf("load account deletion files: %w", err)
	}

	result, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("delete account user: %w", err)
	}

	if err := requireAffectedRows(result, ErrUserNotFound); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit account deletion transaction: %w", err)
	}

	return &AccountDeletionData{
		Email:       user.PrimaryEmail,
		DisplayName: displayName,
		Files:       files,
	}, nil
}

func isDuplicateEmailError(err error) bool {
	if err == nil {
		return false
	}

	message := strings.ToLower(err.Error())

	return (strings.Contains(message, "unique constraint failed") &&
		strings.Contains(message, "users.primary_email")) ||
		(strings.Contains(message, "duplicate key value") &&
			(strings.Contains(message, "users_primary_email") || strings.Contains(message, "(primary_email)")))
}

func classifyUserWriteError(err error) error {
	if isDuplicateEmailError(err) {
		return ErrDuplicateEmail
	}

	return err
}
