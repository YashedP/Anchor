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
	// ErrUserNotFound reports that the account owning a product write no
	// longer exists, typically because account deletion won the account lock.
	ErrUserNotFound           = errors.New("user not found")
	ErrAccountDeletionBlocked = errors.New("account deletion blocked")
	ErrAccountCheckoutPending = errors.New("account checkout pending")
)

// AccountLocker takes an account's row lock inside a product transaction.
// Account deletion takes the same lock first, so product writes that lock
// their owner serialize with deletion. Identity storage implements it; each
// method reports false when no account matched.
type AccountLocker interface {
	LockUser(ctx context.Context, tx *sqlx.Tx, userID string) (bool, error)
	LockUserOwning(ctx context.Context, tx *sqlx.Tx, ownerQuery string, args ...any) (bool, error)
}

func lockUser(ctx context.Context, accounts AccountLocker, tx *sqlx.Tx, userID string) error {
	found, err := accounts.LockUser(ctx, tx, userID)
	if err != nil {
		return fmt.Errorf("lock owner account: %w", err)
	}

	if !found {
		return ErrUserNotFound
	}

	return nil
}

func lockSubscriptionOwner(ctx context.Context, accounts AccountLocker, tx *sqlx.Tx, subscriptionID string) error {
	found, err := accounts.LockUserOwning(ctx, tx, `SELECT user_id FROM subscriptions WHERE id = $1`, subscriptionID)
	if err != nil {
		return fmt.Errorf("lock subscription owner: %w", err)
	}

	if !found {
		return ErrSubscriptionNotFound
	}

	return nil
}

// AccountProvisioning inserts the product rows every new account has, an
// empty profile and a free subscription, inside the identity transaction
// that inserts the user.
type AccountProvisioning struct {
	Profile      *model.Profile
	Subscription *model.Subscription
}

func (p *AccountProvisioning) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	profile := p.Profile
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (id, user_id, name, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`, profile.ID, profile.UserID, profile.Name, profile.CreatedAt, profile.UpdatedAt); err != nil {
		return fmt.Errorf("create account profile: %w", err)
	}

	if err := insertSubscription(ctx, tx, p.Subscription); err != nil {
		return fmt.Errorf("create account subscription: %w", err)
	}

	return nil
}

func insertSubscription(ctx context.Context, tx *sqlx.Tx, sub *model.Subscription) error {
	query := `
		INSERT INTO subscriptions (
			id, user_id, plan_id, status, provider,
			provider_customer_id, provider_subscription_id,
			current_period_end, cancel_at_period_end, amount, currency, interval,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`

	if _, err := tx.ExecContext(ctx, query,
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

// EmailChangeDisplayName loads the greeting name for email-change messages
// inside the identity transaction that records the request. DisplayName is
// the profile name, or "User" when it is blank or missing.
type EmailChangeDisplayName struct {
	UserID      string
	DisplayName string
}

func (d *EmailChangeDisplayName) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	d.DisplayName = "User"

	var profileName string

	err := tx.GetContext(ctx, &profileName, `SELECT name FROM profiles WHERE user_id = $1`, d.UserID)
	switch {
	case err == nil && profileName != "":
		d.DisplayName = profileName
	case err == nil:
		// Keep the generic fallback for blank profile names.
	case errors.Is(err, sql.ErrNoRows):
		// Keep the generic fallback for missing profile state.
	default:
		return fmt.Errorf("load email change display name: %w", err)
	}

	return nil
}

// OnboardingProfile records the display name chosen at onboarding inside the
// identity transaction that marks the account onboarded.
type OnboardingProfile struct {
	UserID string
	Name   string
	Now    timestamp.Time
}

func (o *OnboardingProfile) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE profiles
		SET name = $1, updated_at = $2
		WHERE user_id = $3
	`, o.Name, o.Now, o.UserID)
	if err != nil {
		return fmt.Errorf("complete onboarding profile: %w", err)
	}

	return requireAffectedRows(result, ErrProfileNotFound)
}

// AccountDeletion is the product side of account deletion, run inside the
// identity transaction that holds the account lock and then deletes the user.
// It blocks deletion while billing state or a checkout needs the account, and
// queues durable cleanup for the account's stored objects. On success it sets
// DisplayName and CleanupJobs for the side effects after commit.
type AccountDeletion struct {
	UserID string
	Now    timestamp.Time

	DisplayName string
	CleanupJobs []*model.ObjectCleanupJob
}

func (d *AccountDeletion) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	subscription := &model.Subscription{}

	err := tx.GetContext(ctx, subscription, `SELECT `+subscriptionColumns+` FROM subscriptions WHERE user_id = $1`, d.UserID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrSubscriptionNotFound
	case err != nil:
		return fmt.Errorf("load account deletion subscription: %w", err)
	}

	var blockingCheckoutCount int
	if err := tx.GetContext(ctx, &blockingCheckoutCount, `
		SELECT COUNT(*)
		FROM checkout_reservations
		WHERE subscription_id = $1
		  AND status IN ($2, $3)
	`, subscription.ID, model.CheckoutReservationPending, model.CheckoutReservationCompleted); err != nil {
		return fmt.Errorf("check account deletion checkout reservation: %w", err)
	}

	if blockingCheckoutCount > 0 {
		return ErrAccountCheckoutPending
	}

	if subscription.BlocksAccountDeletionAt(d.Now.Time) {
		return ErrAccountDeletionBlocked
	}

	displayName := "User"

	var profileName string

	err = tx.GetContext(ctx, &profileName, `SELECT name FROM profiles WHERE user_id = $1`, d.UserID)
	switch {
	case err == nil && strings.TrimSpace(profileName) != "":
		displayName = profileName
	case err == nil:
		// Keep the generic fallback for blank profile names.
	case errors.Is(err, sql.ErrNoRows):
		// Keep the generic fallback when profile state is unexpectedly absent.
	default:
		return fmt.Errorf("load account deletion profile: %w", err)
	}

	files := []*model.File{}
	if err := tx.SelectContext(ctx, &files, `SELECT `+fileColumns+` FROM files WHERE user_id = $1 ORDER BY created_at DESC`, d.UserID); err != nil {
		return fmt.Errorf("load account deletion files: %w", err)
	}

	cleanupJobs, err := enqueueObjectCleanupJobs(ctx, tx, files, d.Now)
	if err != nil {
		return err
	}

	d.DisplayName = displayName
	d.CleanupJobs = cleanupJobs

	return nil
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

func requireAffectedRows(result sql.Result, zeroRowsErr error) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check affected rows: %w", err)
	}

	if rows == 0 {
		return zeroRowsErr
	}

	return nil
}
