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
	ErrUserNotFound           = errors.New("user not found")
	ErrDuplicateEmail         = errors.New("email already exists")
	ErrEmailAlreadySet        = errors.New("email already set")
	ErrProfileNotFound        = errors.New("profile not found")
	ErrPasswordAlreadySet     = errors.New("password already set")
	ErrPasswordNotSet         = errors.New("password not set")
	ErrAccountDeletionBlocked = errors.New("account deletion blocked")
	ErrAccountCheckoutPending = errors.New("account checkout pending")
)

const userSelectColumns = "id, email, password_hash, pending_email, onboarded_at, created_at"

type AccountDeletionData struct {
	Email       string
	DisplayName string
	CleanupJobs []*model.ObjectCleanupJob
}

// UserRepository defines persistence operations for users.
// consumeriface:ignore
type UserRepository interface {
	ByID(ctx context.Context, id string) (*model.User, error)
	ByEmail(ctx context.Context, email string) (*model.User, error)
	SetPasswordIfUnset(ctx context.Context, userID, passwordHash string) (*model.User, error)
	RemovePasswordIfSet(ctx context.Context, userID string) (*model.User, error)
	Update(ctx context.Context, user *model.User) error
	Delete(ctx context.Context, id string) error
	DeleteAccountIfAllowed(ctx context.Context, userID string, now timestamp.Time) (*AccountDeletionData, error)
	CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) (string, error)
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

	user, err := lockUserReturning(ctx, tx, userID, ErrUserNotFound)
	if err != nil {
		return nil, fmt.Errorf("lock account deletion user: %w", err)
	}

	subscription := &model.Subscription{}

	err = tx.GetContext(ctx, subscription, `SELECT `+subscriptionColumns+` FROM subscriptions WHERE user_id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("load account deletion subscription: %w", err)
	}

	var blockingCheckoutCount int
	if err := tx.GetContext(ctx, &blockingCheckoutCount, `
		SELECT COUNT(*)
		FROM checkout_reservations
		WHERE subscription_id = $1
		  AND status IN ($2, $3)
	`, subscription.ID, model.CheckoutReservationPending, model.CheckoutReservationCompleted); err != nil {
		return nil, fmt.Errorf("check account deletion checkout reservation: %w", err)
	}

	if blockingCheckoutCount > 0 {
		return nil, ErrAccountCheckoutPending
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

	cleanupJobs, err := enqueueObjectCleanupJobs(ctx, tx, files, now)
	if err != nil {
		return nil, err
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
		Email:       user.Email,
		DisplayName: displayName,
		CleanupJobs: cleanupJobs,
	}, nil
}

func enqueueObjectCleanupJobs(
	ctx context.Context,
	tx *sqlx.Tx,
	files []*model.File,
	now timestamp.Time,
) ([]*model.ObjectCleanupJob, error) {
	const batchSize = 100

	paths := make([]string, 0, len(files))
	seenPaths := make(map[string]struct{}, len(files))

	for _, file := range files {
		if _, exists := seenPaths[file.StoragePath]; exists {
			continue
		}

		seenPaths[file.StoragePath] = struct{}{}
		paths = append(paths, file.StoragePath)
	}

	jobs := make([]*model.ObjectCleanupJob, 0, len(paths))

	for start := 0; start < len(paths); start += batchSize {
		end := min(start+batchSize, len(paths))
		batchPaths := paths[start:end]

		if err := insertObjectCleanupJobs(ctx, tx, batchPaths, now); err != nil {
			return nil, err
		}

		batchJobs, err := selectObjectCleanupJobs(ctx, tx, batchPaths)
		if err != nil {
			return nil, err
		}

		jobsByPath := make(map[string]*model.ObjectCleanupJob, len(batchJobs))
		for _, job := range batchJobs {
			jobsByPath[job.StoragePath] = job
		}

		for _, storagePath := range batchPaths {
			job, exists := jobsByPath[storagePath]
			if !exists {
				return nil, fmt.Errorf("load account object cleanup job for storage path %q: %w", storagePath, sql.ErrNoRows)
			}

			jobs = append(jobs, job)
		}
	}

	return jobs, nil
}

func insertObjectCleanupJobs(
	ctx context.Context,
	tx *sqlx.Tx,
	storagePaths []string,
	now timestamp.Time,
) error {
	const parametersPerJob = 4

	valueClauses := make([]string, 0, len(storagePaths))
	args := make([]any, 0, len(storagePaths)*parametersPerJob)

	for _, storagePath := range storagePaths {
		valueClauses = append(valueClauses, "(?, ?, 0, ?, NULL, ?)")
		args = append(args, uuid.NewString(), storagePath, now, now)
	}

	query := tx.Rebind(`
		INSERT INTO object_cleanup_jobs (
			id, storage_path, attempt_count, next_attempt_at, last_attempt_at, created_at
		) VALUES ` + strings.Join(valueClauses, ", ") + `
		ON CONFLICT(storage_path) DO NOTHING
	`)
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("enqueue account object cleanup: %w", err)
	}

	return nil
}

func selectObjectCleanupJobs(
	ctx context.Context,
	tx *sqlx.Tx,
	storagePaths []string,
) ([]*model.ObjectCleanupJob, error) {
	query, args, err := sqlx.In(`
		SELECT `+objectCleanupJobColumns+`
		FROM object_cleanup_jobs
		WHERE storage_path IN (?)
	`, storagePaths)
	if err != nil {
		return nil, fmt.Errorf("build account object cleanup query: %w", err)
	}

	jobs := []*model.ObjectCleanupJob{}
	if err := tx.SelectContext(ctx, &jobs, tx.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("load account object cleanup jobs: %w", err)
	}

	return jobs, nil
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

// CompleteOnboarding records onboarding and the chosen display name in one
// transaction and returns the account email for the welcome message.
func (r *userRepository) CompleteOnboarding(ctx context.Context, userID, name string, now timestamp.Time) (string, error) {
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

	return email, nil
}
