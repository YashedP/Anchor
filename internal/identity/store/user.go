package store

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
	ErrUserNotFound       = errors.New("user not found")
	ErrDuplicateEmail     = errors.New("email already exists")
	ErrEmailAlreadySet    = errors.New("email already set")
	ErrPasswordAlreadySet = errors.New("password already set")
	ErrPasswordNotSet     = errors.New("password not set")
)

const userSelectColumns = "id, email, password_hash, pending_email, onboarded_at, created_at"

// UserRepository defines persistence operations for users.
// consumeriface:ignore
type UserRepository interface {
	ByID(ctx context.Context, id string) (*model.User, error)
	ByEmail(ctx context.Context, email string) (*model.User, error)
	SetPasswordIfUnset(ctx context.Context, userID, passwordHash string) (*model.User, error)
	RemovePasswordIfSet(ctx context.Context, userID string) (*model.User, error)
	Update(ctx context.Context, user *model.User) error
	DeleteAccountIfAllowed(ctx context.Context, userID string, checkAndPrepare TxHook) (string, error)
	CompleteOnboarding(ctx context.Context, userID string, now timestamp.Time, updateProfile TxHook) (string, error)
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

func (r *userRepository) ByEmail(ctx context.Context, email string) (*model.User, error) {
	user := &model.User{}
	query := `SELECT ` + userSelectColumns + ` FROM users WHERE email = $1`

	err := r.db.GetContext(ctx, user, query, email)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrUserNotFound
	case err != nil:
		return nil, fmt.Errorf("get user by email: %w", err)
	}

	return user, nil
}

func (r *userRepository) Update(ctx context.Context, user *model.User) error {
	query := `UPDATE users SET email = $1, password_hash = $2, pending_email = $3, onboarded_at = $4 WHERE id = $5`

	result, err := r.db.ExecContext(ctx, query, user.Email, user.PasswordHash, user.PendingEmail, user.OnboardedAt, user.ID)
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

// DeleteAccountIfAllowed locks the user, runs checkAndPrepare, and deletes the
// user row, cascading its identity rows, sessions, and product rows, all in one
// transaction. checkAndPrepare is the product side of deletion: it may veto
// the deletion with an error, or record state the caller needs after commit. It returns the deleted account's email.
func (r *userRepository) DeleteAccountIfAllowed(ctx context.Context, userID string, checkAndPrepare TxHook) (string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin account deletion transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	user, err := lockUserReturning(ctx, tx, userID, ErrUserNotFound)
	if err != nil {
		return "", fmt.Errorf("lock account deletion user: %w", err)
	}

	if err := checkAndPrepare.RunInTx(ctx, tx); err != nil {
		return "", fmt.Errorf("check account deletion: %w", err)
	}

	result, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, userID)
	if err != nil {
		return "", fmt.Errorf("delete account user: %w", err)
	}

	if err := requireAffectedRows(result, ErrUserNotFound); err != nil {
		return "", err
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit account deletion transaction: %w", err)
	}

	return user.Email, nil
}

// LockUser takes userID's row lock inside a transaction another package owns.
// Account deletion takes the same lock first, so a product write that locks
// its owner this way serializes with deletion. It reports false when no user
// matched.
func (r *userRepository) LockUser(ctx context.Context, tx *sqlx.Tx, userID string) (bool, error) {
	return lockAffectedUser(ctx, tx, `UPDATE users SET id = id WHERE id = $1`, userID)
}

// LockUserOwning is LockUser for the user whose ID ownerQuery selects.
// ownerQuery is the caller's scalar subquery, such as one resolving a product
// row to its owner, so the lock stays the transaction's first write.
func (r *userRepository) LockUserOwning(ctx context.Context, tx *sqlx.Tx, ownerQuery string, args ...any) (bool, error) {
	return lockAffectedUser(ctx, tx, `
		UPDATE users
		SET id = id
		WHERE id = (`+ownerQuery+`)
	`, args...)
}

func lockAffectedUser(ctx context.Context, tx *sqlx.Tx, query string, args ...any) (bool, error) {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("lock user: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check affected rows: %w", err)
	}

	return rows > 0, nil
}

func isDuplicateEmailError(err error) bool {
	if err == nil {
		return false
	}

	message := strings.ToLower(err.Error())

	return (strings.Contains(message, "unique constraint failed") &&
		strings.Contains(message, "users.email")) ||
		(strings.Contains(message, "duplicate key value") &&
			(strings.Contains(message, "users_email") || strings.Contains(message, "(email)")))
}

func classifyUserWriteError(err error) error {
	if isDuplicateEmailError(err) {
		return ErrDuplicateEmail
	}

	return err
}

// CompleteOnboarding sets users.onboarded_at, the one piece of product UX
// state that lives on users, and runs updateProfile in the same transaction.
// It returns the account email for the welcome message.
func (r *userRepository) CompleteOnboarding(ctx context.Context, userID string, now timestamp.Time, updateProfile TxHook) (string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin onboarding transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var email string

	err = tx.QueryRowxContext(ctx, `
		UPDATE users
		SET onboarded_at = $1
		WHERE id = $2
		RETURNING email
	`, now, userID).Scan(&email)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrUserNotFound
	case err != nil:
		return "", fmt.Errorf("complete onboarding user: %w", err)
	}

	if err := updateProfile.RunInTx(ctx, tx); err != nil {
		return "", fmt.Errorf("run onboarding hook: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit onboarding transaction: %w", err)
	}

	return email, nil
}
