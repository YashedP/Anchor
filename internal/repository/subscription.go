package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var ErrSubscriptionNotFound = errors.New("subscription not found")

const subscriptionColumns = "id, user_id, plan_id, status, provider, provider_customer_id, provider_subscription_id, current_period_end, cancel_at_period_end, amount, currency, interval, latest_provider_event_at, latest_provider_event_rank, latest_provider_event_id, created_at, updated_at"

// SubscriptionRepository defines persistence operations for subscriptions.
// consumeriface:ignore
type SubscriptionRepository interface {
	Create(ctx context.Context, sub *model.Subscription) error
	ByID(ctx context.Context, userID, subscriptionID string) (*model.Subscription, error)
	ByUserID(ctx context.Context, userID string) (*model.Subscription, error)
	HasBillingState(ctx context.Context) (bool, error)
	ByProviderSubscriptionID(ctx context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error)
	ByProviderCustomerID(ctx context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error)
	RecordProviderEvent(ctx context.Context, event model.ProviderEvent, subscriptionID string) (bool, error)
	ReconcileProviderIdentifiers(ctx context.Context, event model.ProviderEvent, subscriptionID string, rank int, providerCustomerID, providerSubscriptionID string) (bool, error)
	ApplyProviderEvent(ctx context.Context, event model.ProviderEvent, subscriptionID string, rank int, update model.ProviderSubscriptionUpdate) (bool, error)
}

type subscriptionRepository struct {
	db       *sqlx.DB
	accounts AccountLocker
}

var _ SubscriptionRepository = (*subscriptionRepository)(nil)

func NewSubscriptionRepository(db *sqlx.DB, accounts AccountLocker) *subscriptionRepository {
	return &subscriptionRepository{db: db, accounts: accounts}
}

func (r *subscriptionRepository) Create(ctx context.Context, sub *model.Subscription) error {
	query := `
		INSERT INTO subscriptions (
			id, user_id, plan_id, status, provider,
			provider_customer_id, provider_subscription_id,
			current_period_end, cancel_at_period_end, amount, currency, interval,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`

	_, err := r.db.ExecContext(ctx,
		query,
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
	)
	if err != nil {
		return fmt.Errorf("create subscription: %w", err)
	}

	return nil
}

func (r *subscriptionRepository) ByID(ctx context.Context, userID, subscriptionID string) (*model.Subscription, error) {
	sub := &model.Subscription{}
	query := `SELECT ` + subscriptionColumns + ` FROM subscriptions WHERE id = $1 AND user_id = $2`

	err := r.db.GetContext(ctx, sub, query, subscriptionID, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("get subscription by id: %w", err)
	}

	return sub, nil
}

func (r *subscriptionRepository) ByUserID(ctx context.Context, userID string) (*model.Subscription, error) {
	sub := &model.Subscription{}
	query := `SELECT ` + subscriptionColumns + ` FROM subscriptions WHERE user_id = $1`

	err := r.db.GetContext(ctx, sub, query, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("get subscription by user id: %w", err)
	}

	return sub, nil
}

func (r *subscriptionRepository) HasBillingState(ctx context.Context) (bool, error) {
	var exists int
	if err := r.db.GetContext(ctx, &exists, `
		SELECT CASE WHEN EXISTS (
			SELECT 1
			FROM subscriptions
			WHERE provider <> $1
			   OR plan_id <> $2
			   OR provider_customer_id IS NOT NULL
			   OR provider_subscription_id IS NOT NULL
			UNION ALL
			SELECT 1
			FROM checkout_reservations
			WHERE status IN ($3, $4)
		) THEN 1 ELSE 0 END
	`, model.ProviderNone, model.SubscriptionPlanFree,
		model.CheckoutReservationPending, model.CheckoutReservationCompleted); err != nil {
		return false, fmt.Errorf("check billing state: %w", err)
	}

	return exists == 1, nil
}

func (r *subscriptionRepository) ByProviderSubscriptionID(ctx context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error) {
	sub := &model.Subscription{}
	query := `SELECT ` + subscriptionColumns + ` FROM subscriptions WHERE provider = $1 AND provider_subscription_id = $2`

	err := r.db.GetContext(ctx, sub, query, provider, providerSubID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("get subscription by provider subscription id: %w", err)
	}

	return sub, nil
}

func (r *subscriptionRepository) ByProviderCustomerID(ctx context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error) {
	sub := &model.Subscription{}
	query := `SELECT ` + subscriptionColumns + ` FROM subscriptions WHERE provider = $1 AND provider_customer_id = $2`

	err := r.db.GetContext(ctx, sub, query, provider, providerCustomerID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("get subscription by provider customer id: %w", err)
	}

	return sub, nil
}

func (r *subscriptionRepository) ReconcileProviderIdentifiers(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	providerCustomerID, providerSubscriptionID string,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin provider identifier transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockSubscriptionOwner(ctx, r.accounts, tx, subscriptionID); err != nil {
		return false, err
	}

	inserted, err := insertProviderEvent(ctx, tx, event, subscriptionID)
	if err != nil {
		return false, err
	}

	if !inserted {
		recordDuplicateEvent(ctx, subscriptionID)

		return false, nil
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE subscriptions
		SET provider = $1,
		    provider_customer_id = $2,
		    provider_subscription_id = $3,
		    latest_provider_event_at = $4,
		    latest_provider_event_rank = $5,
		    latest_provider_event_id = $6,
		    updated_at = $7
		WHERE id = $8
		  AND (
		    latest_provider_event_at IS NULL
		    OR latest_provider_event_at < $4
		    OR (
		      latest_provider_event_at = $4
		      AND (
		        latest_provider_event_rank < $5
		        OR (latest_provider_event_rank = $5 AND latest_provider_event_id < $6)
		      )
		    )
		  )
	`, event.Provider, nullableString(providerCustomerID), nullableString(providerSubscriptionID),
		event.CreatedAt, rank, event.ID, timestamp.Now(), subscriptionID)
	if err != nil {
		return false, fmt.Errorf("reconcile provider identifiers: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check reconciled provider identifier rows: %w", err)
	}

	if rows == 0 {
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("commit stale provider identifier event: %w", err)
		}

		recordStaleEvent(ctx, subscriptionID)

		return false, nil
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit provider identifier transaction: %w", err)
	}

	return true, nil
}

func (r *subscriptionRepository) RecordProviderEvent(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID string,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin provider event record transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := requireSubscription(ctx, tx, subscriptionID); err != nil {
		return false, err
	}

	inserted, err := insertProviderEvent(ctx, tx, event, subscriptionID)
	if err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit provider event record: %w", err)
	}

	if !inserted {
		recordDuplicateEvent(ctx, subscriptionID)
	}

	return inserted, nil
}

func (r *subscriptionRepository) ApplyProviderEvent(
	ctx context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	update model.ProviderSubscriptionUpdate,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin provider event transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockSubscriptionOwner(ctx, r.accounts, tx, subscriptionID); err != nil {
		return false, err
	}

	inserted, err := insertProviderEvent(ctx, tx, event, subscriptionID)
	if err != nil {
		return false, err
	}

	if !inserted {
		recordDuplicateEvent(ctx, subscriptionID)

		return false, nil
	}

	values := providerUpdateValues(event.Provider, update)

	result, err := tx.ExecContext(ctx, `
		UPDATE subscriptions
		SET plan_id = CASE WHEN $1 THEN $2 ELSE plan_id END,
		    status = CASE WHEN $3 THEN $4 ELSE status END,
		    provider = $5,
		    provider_customer_id = CASE WHEN $6 THEN $7 ELSE provider_customer_id END,
		    provider_subscription_id = CASE WHEN $8 THEN $9 ELSE provider_subscription_id END,
		    current_period_end = CASE WHEN $10 THEN $11 ELSE current_period_end END,
		    cancel_at_period_end = CASE WHEN $12 THEN $13 ELSE cancel_at_period_end END,
		    amount = CASE WHEN $14 THEN $15 ELSE amount END,
		    currency = CASE WHEN $16 THEN $17 ELSE currency END,
		    interval = CASE WHEN $18 THEN $19 ELSE interval END,
		    latest_provider_event_at = $20,
		    latest_provider_event_rank = $21,
		    latest_provider_event_id = $22,
		    updated_at = $23
		WHERE id = $24
		  AND (
		    latest_provider_event_at IS NULL
		    OR latest_provider_event_at < $20
		    OR (
		      latest_provider_event_at = $20
		      AND (
		        latest_provider_event_rank < $21
		        OR (latest_provider_event_rank = $21 AND latest_provider_event_id < $22)
		      )
		    )
		  )
	`, values.planSet, values.planID, values.statusSet, values.status, values.provider,
		values.customerSet, values.customerID, values.subscriptionSet, values.subscriptionID,
		values.periodEndSet, values.periodEnd, values.cancelAtPeriodEndSet, values.cancelAtPeriodEnd,
		values.amountSet, values.amount, values.currencySet, values.currency, values.intervalSet, values.interval,
		event.CreatedAt, rank, event.ID, timestamp.Now(), subscriptionID)
	if err != nil {
		return false, fmt.Errorf("apply provider subscription event: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check provider event update rows: %w", err)
	}

	if rows == 0 {
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("commit concurrently stale provider event: %w", err)
		}

		recordStaleEvent(ctx, subscriptionID)

		return false, nil
	}

	if update.ClearProviderData {
		if _, err := tx.ExecContext(ctx, `
			UPDATE checkout_reservations
			SET status = $1, updated_at = $2
			WHERE subscription_id = $3
			  AND provider = $4
			  AND status = $5
		`, model.CheckoutReservationReconciled, timestamp.Now(), subscriptionID,
			event.Provider, model.CheckoutReservationCompleted); err != nil {
			return false, fmt.Errorf("reconcile deleted checkout reservation: %w", err)
		}
	} else if update.ProviderSubscriptionID != nil {
		if _, err := tx.ExecContext(ctx, `
			UPDATE checkout_reservations
			SET status = $1, provider_subscription_id = $2, updated_at = $3
			WHERE subscription_id = $4
			  AND provider = $5
			  AND status = $6
			  AND (provider_subscription_id IS NULL OR provider_subscription_id = $2)
			  AND EXISTS (
			    SELECT 1
			    FROM subscriptions
			    WHERE id = $4
			      AND plan_id = checkout_reservations.plan_id
			      AND interval = checkout_reservations.interval
			      AND provider = $5
			      AND provider_subscription_id = $2
			  )
		`, model.CheckoutReservationReconciled, *update.ProviderSubscriptionID, timestamp.Now(),
			subscriptionID, event.Provider, model.CheckoutReservationCompleted); err != nil {
			return false, fmt.Errorf("reconcile completed checkout reservation: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit provider event transaction: %w", err)
	}

	return true, nil
}

// recordDuplicateEvent records that this event id was handled before.
func recordDuplicateEvent(ctx context.Context, subscriptionID string) {
	decision.Record(ctx, decision.New(decision.EventIgnored, "event_duplicate", decision.ID("subscription_id", subscriptionID)))
}

// recordStaleEvent records that the subscription already has a newer event. Which
// one is in subscriptions.latest_provider_event_id.
func recordStaleEvent(ctx context.Context, subscriptionID string, facts ...decision.Fact) {
	decision.Record(ctx, decision.New(decision.EventIgnored, "event_stale",
		append(facts, decision.ID("subscription_id", subscriptionID))...))
}

func insertProviderEvent(
	ctx context.Context,
	tx *sqlx.Tx,
	event model.ProviderEvent,
	subscriptionID string,
) (bool, error) {
	result, err := tx.ExecContext(ctx, `
		INSERT INTO provider_events (
			provider, event_id, subscription_id
		) VALUES ($1, $2, $3)
		ON CONFLICT (provider, event_id) DO NOTHING
	`, event.Provider, event.ID, subscriptionID)
	if err != nil {
		return false, fmt.Errorf("record provider event: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check provider event insert rows: %w", err)
	}

	return rows == 1, nil
}

func requireSubscription(ctx context.Context, tx *sqlx.Tx, subscriptionID string) error {
	var exists int

	err := tx.GetContext(ctx, &exists, `SELECT 1 FROM subscriptions WHERE id = $1`, subscriptionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrSubscriptionNotFound
	case err != nil:
		return fmt.Errorf("check provider event subscription: %w", err)
	}

	return nil
}

type providerUpdate struct {
	planSet              bool
	planID               model.SubscriptionPlanID
	statusSet            bool
	status               model.SubscriptionStatus
	provider             model.SubscriptionProvider
	customerSet          bool
	customerID           any
	subscriptionSet      bool
	subscriptionID       any
	periodEndSet         bool
	periodEnd            any
	cancelAtPeriodEndSet bool
	cancelAtPeriodEnd    bool
	amountSet            bool
	amount               any
	currencySet          bool
	currency             string
	intervalSet          bool
	interval             any
}

func providerUpdateValues(provider model.SubscriptionProvider, update model.ProviderSubscriptionUpdate) providerUpdate {
	if update.ClearProviderData {
		return providerUpdate{
			planSet:              true,
			planID:               model.SubscriptionPlanFree,
			statusSet:            true,
			status:               model.SubscriptionStatusActive,
			provider:             model.ProviderNone,
			customerSet:          true,
			subscriptionSet:      true,
			periodEndSet:         true,
			cancelAtPeriodEndSet: true,
			cancelAtPeriodEnd:    false,
			amountSet:            true,
			currencySet:          true,
			intervalSet:          true,
		}
	}

	values := providerUpdate{provider: provider}

	if update.PlanID != nil {
		values.planSet = true
		values.planID = *update.PlanID
	}

	if update.Status != nil {
		values.statusSet = true
		values.status = *update.Status
	}

	if update.ProviderCustomerID != nil {
		values.customerSet = true
		values.customerID = *update.ProviderCustomerID
	}

	if update.ProviderSubscriptionID != nil {
		values.subscriptionSet = true
		values.subscriptionID = *update.ProviderSubscriptionID
	}

	if update.CurrentPeriodEnd != nil {
		values.periodEndSet = true
		values.periodEnd = *update.CurrentPeriodEnd
	}

	if update.CancelAtPeriodEnd != nil {
		values.cancelAtPeriodEndSet = true
		values.cancelAtPeriodEnd = *update.CancelAtPeriodEnd
	}

	if update.Amount != nil {
		values.amountSet = true
		values.amount = *update.Amount
	}

	if update.Currency != nil {
		values.currencySet = true
		values.currency = *update.Currency
	}

	if update.Interval != nil {
		values.intervalSet = true
		values.interval = *update.Interval
	}

	return values
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}

	return value
}
