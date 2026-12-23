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

var (
	ErrCheckoutPending = errors.New("checkout pending")
	// ErrCheckoutOtherPlanPending is an ErrCheckoutPending: one for another plan is
	// open.
	ErrCheckoutOtherPlanPending = fmt.Errorf("%w: for another plan", ErrCheckoutPending)
	// ErrCheckoutAwaitingWebhook is an ErrCheckoutPending: one was paid, and its
	// webhook has not arrived.
	ErrCheckoutAwaitingWebhook    = fmt.Errorf("%w: completed, webhook not received", ErrCheckoutPending)
	ErrCheckoutReservationMissing = errors.New("checkout reservation not found")
	ErrCheckoutReservationInvalid = errors.New("checkout reservation does not match")
	ErrSubscriptionBillingActive  = errors.New("subscription has an existing billing relationship")
	errUnsupportedCheckoutStatus  = errors.New("unsupported checkout reservation status")
)

const checkoutReservationColumns = "id, subscription_id, provider, plan_id, interval, provider_price_id, customer_email, success_url, cancel_url, status, provider_session_id, provider_subscription_id, checkout_url, expires_at, created_at, updated_at"

type CheckoutCompletion struct {
	ReservationID          string
	UserID                 string
	SubscriptionID         string
	PlanID                 model.SubscriptionPlanID
	Rank                   int
	ProviderSessionID      string
	ProviderCustomerID     string
	ProviderSubscriptionID string
}

type CheckoutExpiration struct {
	ReservationID     string
	UserID            string
	SubscriptionID    string
	PlanID            model.SubscriptionPlanID
	ProviderSessionID string
}

// CheckoutReservationRepository owns durable Checkout creation state.
// consumeriface:ignore
type CheckoutReservationRepository interface {
	Acquire(ctx context.Context, userID string, candidate *model.CheckoutReservation) (*model.CheckoutReservation, error)
	Finalize(ctx context.Context, reservationID, providerSessionID, checkoutURL string, now timestamp.Time) (*model.CheckoutReservation, error)
	ConfirmExpired(ctx context.Context, reservationID, providerSessionID string, now timestamp.Time) (bool, error)
	Complete(ctx context.Context, event model.ProviderEvent, completion CheckoutCompletion) (bool, error)
	Expire(ctx context.Context, event model.ProviderEvent, expiration CheckoutExpiration) (bool, error)
}

type checkoutReservationRepository struct {
	db       *sqlx.DB
	accounts AccountLocker
}

var _ CheckoutReservationRepository = (*checkoutReservationRepository)(nil)

func NewCheckoutReservationRepository(db *sqlx.DB, accounts AccountLocker) *checkoutReservationRepository {
	return &checkoutReservationRepository{db: db, accounts: accounts}
}

func (r *checkoutReservationRepository) Acquire(
	ctx context.Context,
	userID string,
	candidate *model.CheckoutReservation,
) (*model.CheckoutReservation, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin checkout reservation transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockUser(ctx, r.accounts, tx, userID); err != nil {
		return nil, fmt.Errorf("lock checkout user: %w", err)
	}

	subscription := &model.Subscription{}

	err = tx.GetContext(ctx, subscription, `SELECT `+subscriptionColumns+` FROM subscriptions WHERE user_id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrSubscriptionNotFound
	case err != nil:
		return nil, fmt.Errorf("load checkout subscription: %w", err)
	}

	if subscription.HasExistingBillingRelationship() {
		return nil, ErrSubscriptionBillingActive
	}

	existing, err := checkoutReservationBySubscription(ctx, tx, subscription.ID)
	switch {
	case err == nil:
		switch existing.Status {
		case model.CheckoutReservationPending:
			if existing.Matches(candidate.Provider, candidate.PlanID, candidate.Interval) {
				if err := tx.Commit(); err != nil {
					return nil, fmt.Errorf("commit reused checkout reservation: %w", err)
				}

				return existing, nil
			}

			return nil, ErrCheckoutOtherPlanPending
		case model.CheckoutReservationCompleted:
			return nil, ErrCheckoutAwaitingWebhook
		case model.CheckoutReservationExpired, model.CheckoutReservationReconciled:
			if _, err := tx.ExecContext(ctx, `DELETE FROM checkout_reservations WHERE subscription_id = $1`, subscription.ID); err != nil {
				return nil, fmt.Errorf("replace checkout reservation: %w", err)
			}
		default:
			return nil, fmt.Errorf("%w: %s", errUnsupportedCheckoutStatus, existing.Status)
		}
	case errors.Is(err, ErrCheckoutReservationMissing):
		// The subscription has no reserved Checkout slot yet.
	default:
		return nil, err
	}

	candidate.SubscriptionID = subscription.ID
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO checkout_reservations (
			id, subscription_id, provider, plan_id, interval,
			provider_price_id, customer_email, success_url, cancel_url, status,
			provider_session_id, provider_subscription_id, checkout_url,
			expires_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
	`, candidate.ID, candidate.SubscriptionID, candidate.Provider, candidate.PlanID, candidate.Interval,
		candidate.ProviderPriceID, candidate.CustomerEmail, candidate.SuccessURL, candidate.CancelURL,
		candidate.Status, nil, nil, nil, candidate.ExpiresAt, candidate.CreatedAt, candidate.UpdatedAt); err != nil {
		return nil, fmt.Errorf("create checkout reservation: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit checkout reservation: %w", err)
	}

	return candidate, nil
}

func (r *checkoutReservationRepository) Finalize(
	ctx context.Context,
	reservationID, providerSessionID, checkoutURL string,
	now timestamp.Time,
) (*model.CheckoutReservation, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin checkout finalization transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	reservation, err := checkoutReservationByID(ctx, tx, reservationID)
	if err != nil {
		return nil, err
	}

	if err := lockSubscriptionOwner(ctx, r.accounts, tx, reservation.SubscriptionID); err != nil {
		return nil, err
	}

	reservation, err = checkoutReservationByID(ctx, tx, reservationID)
	if err != nil {
		return nil, err
	}

	if reservation.Status != model.CheckoutReservationPending {
		return nil, ErrCheckoutPending
	}

	if reservation.ProviderSessionID != nil && *reservation.ProviderSessionID != providerSessionID {
		return nil, ErrCheckoutReservationInvalid
	}

	if reservation.CheckoutURL != nil && *reservation.CheckoutURL != checkoutURL {
		return nil, ErrCheckoutReservationInvalid
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE checkout_reservations
		SET provider_session_id = $1, checkout_url = $2, updated_at = $3
		WHERE id = $4 AND status = $5
	`, providerSessionID, checkoutURL, now, reservationID, model.CheckoutReservationPending); err != nil {
		return nil, fmt.Errorf("finalize checkout reservation: %w", err)
	}

	if err := tx.GetContext(ctx, reservation, `
		SELECT `+checkoutReservationColumns+`
		FROM checkout_reservations
		WHERE id = $1
	`, reservationID); err != nil {
		return nil, fmt.Errorf("reload finalized checkout reservation: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit checkout finalization: %w", err)
	}

	return reservation, nil
}

func (r *checkoutReservationRepository) ConfirmExpired(
	ctx context.Context,
	reservationID, providerSessionID string,
	now timestamp.Time,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin checkout expiration confirmation: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	reservation, err := checkoutReservationByID(ctx, tx, reservationID)
	if err != nil {
		return false, err
	}

	if err := lockSubscriptionOwner(ctx, r.accounts, tx, reservation.SubscriptionID); err != nil {
		return false, err
	}

	reservation, err = checkoutReservationByID(ctx, tx, reservationID)
	if err != nil {
		return false, err
	}

	if reservation.ProviderSessionID == nil || *reservation.ProviderSessionID != providerSessionID {
		return false, ErrCheckoutReservationInvalid
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE checkout_reservations
		SET status = $1, updated_at = $2
		WHERE id = $3 AND status = $4
	`, model.CheckoutReservationExpired, now, reservationID, model.CheckoutReservationPending)
	if err != nil {
		return false, fmt.Errorf("confirm expired checkout reservation: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check confirmed checkout expiration rows: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit checkout expiration confirmation: %w", err)
	}

	return rows == 1, nil
}

func (r *checkoutReservationRepository) Complete(
	ctx context.Context,
	event model.ProviderEvent,
	completion CheckoutCompletion,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin checkout completion transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockSubscriptionOwner(ctx, r.accounts, tx, completion.SubscriptionID); err != nil {
		return false, err
	}

	inserted, err := insertProviderEvent(ctx, tx, event, completion.SubscriptionID)
	if err != nil {
		return false, err
	}

	if !inserted {
		recordDuplicateEvent(ctx, completion.SubscriptionID)

		return false, nil
	}

	reservation, err := checkoutReservationByID(ctx, tx, completion.ReservationID)
	if err != nil {
		return false, err
	}

	if reservation.SubscriptionID != completion.SubscriptionID ||
		reservation.Provider != event.Provider ||
		reservation.PlanID != completion.PlanID ||
		(reservation.Status != model.CheckoutReservationPending &&
			reservation.Status != model.CheckoutReservationCompleted) ||
		(reservation.ProviderSessionID != nil &&
			*reservation.ProviderSessionID != completion.ProviderSessionID) {
		return false, ErrCheckoutReservationInvalid
	}

	var ownerID string
	if err := tx.GetContext(ctx, &ownerID, `SELECT user_id FROM subscriptions WHERE id = $1`, completion.SubscriptionID); err != nil {
		return false, fmt.Errorf("load checkout subscription owner: %w", err)
	}

	if ownerID != completion.UserID {
		return false, ErrCheckoutReservationInvalid
	}

	subscription := &model.Subscription{}
	if err := tx.GetContext(ctx, subscription, `
		SELECT `+subscriptionColumns+`
		FROM subscriptions
		WHERE id = $1
	`, completion.SubscriptionID); err != nil {
		return false, fmt.Errorf("load checkout subscription state: %w", err)
	}

	status := model.CheckoutReservationCompleted
	if completion.ProviderSubscriptionID != "" &&
		subscription.PlanID == reservation.PlanID &&
		subscription.Interval != nil &&
		*subscription.Interval == reservation.Interval &&
		subscription.Provider == event.Provider &&
		subscription.ProviderSubscriptionID != nil &&
		*subscription.ProviderSubscriptionID == completion.ProviderSubscriptionID {
		status = model.CheckoutReservationReconciled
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
	`, event.Provider, nullableString(completion.ProviderCustomerID),
		nullableString(completion.ProviderSubscriptionID), event.CreatedAt,
		completion.Rank, event.ID, timestamp.Now(), completion.SubscriptionID)
	if err != nil {
		return false, fmt.Errorf("reconcile checkout identifiers: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check reconciled checkout identifier rows: %w", err)
	}

	if rows == 0 {
		status = model.CheckoutReservationReconciled
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE checkout_reservations
		SET status = $1,
		    provider_session_id = $2,
		    provider_subscription_id = $3,
		    updated_at = $4
		WHERE id = $5
	`, status, completion.ProviderSessionID, nullableString(completion.ProviderSubscriptionID),
		timestamp.Now(), completion.ReservationID); err != nil {
		return false, fmt.Errorf("complete checkout reservation: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit checkout completion: %w", err)
	}

	if rows == 0 {
		recordStaleEvent(ctx, completion.SubscriptionID, decision.Bool("reservation_settled", true),
			decision.ID("reservation_id", completion.ReservationID))
	}

	return rows == 1, nil
}

func (r *checkoutReservationRepository) Expire(
	ctx context.Context,
	event model.ProviderEvent,
	expiration CheckoutExpiration,
) (bool, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin checkout expiration transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockSubscriptionOwner(ctx, r.accounts, tx, expiration.SubscriptionID); err != nil {
		return false, err
	}

	inserted, err := insertProviderEvent(ctx, tx, event, expiration.SubscriptionID)
	if err != nil {
		return false, err
	}

	if !inserted {
		recordDuplicateEvent(ctx, expiration.SubscriptionID)

		return false, nil
	}

	reservation, err := checkoutReservationByID(ctx, tx, expiration.ReservationID)
	if err != nil {
		return false, err
	}

	if reservation.SubscriptionID != expiration.SubscriptionID ||
		reservation.Provider != event.Provider ||
		reservation.PlanID != expiration.PlanID ||
		reservation.ProviderSessionID == nil ||
		*reservation.ProviderSessionID != expiration.ProviderSessionID {
		return false, ErrCheckoutReservationInvalid
	}

	var ownerID string
	if err := tx.GetContext(ctx, &ownerID, `SELECT user_id FROM subscriptions WHERE id = $1`, expiration.SubscriptionID); err != nil {
		return false, fmt.Errorf("load expired checkout subscription owner: %w", err)
	}

	if ownerID != expiration.UserID {
		return false, ErrCheckoutReservationInvalid
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE checkout_reservations
		SET status = $1, updated_at = $2
		WHERE id = $3 AND status = $4
	`, model.CheckoutReservationExpired, timestamp.Now(), expiration.ReservationID, model.CheckoutReservationPending)
	if err != nil {
		return false, fmt.Errorf("expire checkout reservation: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check expired checkout reservation rows: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit checkout expiration: %w", err)
	}

	if rows == 0 {
		decision.Record(ctx, decision.New(decision.EventIgnored, "reservation_already_settled",
			decision.ID("reservation_id", expiration.ReservationID), decision.Name("status", string(reservation.Status))))
	}

	return rows == 1, nil
}

func checkoutReservationBySubscription(
	ctx context.Context,
	tx *sqlx.Tx,
	subscriptionID string,
) (*model.CheckoutReservation, error) {
	reservation := &model.CheckoutReservation{}

	err := tx.GetContext(ctx, reservation, `
		SELECT `+checkoutReservationColumns+`
		FROM checkout_reservations
		WHERE subscription_id = $1
	`, subscriptionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrCheckoutReservationMissing
	case err != nil:
		return nil, fmt.Errorf("get checkout reservation by subscription: %w", err)
	default:
		return reservation, nil
	}
}

func checkoutReservationByID(
	ctx context.Context,
	tx *sqlx.Tx,
	reservationID string,
) (*model.CheckoutReservation, error) {
	reservation := &model.CheckoutReservation{}

	err := tx.GetContext(ctx, reservation, `
		SELECT `+checkoutReservationColumns+`
		FROM checkout_reservations
		WHERE id = $1
	`, reservationID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrCheckoutReservationMissing
	case err != nil:
		return nil, fmt.Errorf("get checkout reservation by id: %w", err)
	default:
		return reservation, nil
	}
}
