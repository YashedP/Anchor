package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type CheckoutReservationStatus string

const (
	CheckoutReservationPending    CheckoutReservationStatus = "pending"
	CheckoutReservationCompleted  CheckoutReservationStatus = "completed"
	CheckoutReservationReconciled CheckoutReservationStatus = "reconciled"
	CheckoutReservationExpired    CheckoutReservationStatus = "expired"
)

type CheckoutReservation struct {
	ID                     string                    `db:"id"                       json:"-"`
	SubscriptionID         string                    `db:"subscription_id"          json:"-"`
	Provider               SubscriptionProvider      `db:"provider"                 json:"-"`
	PlanID                 SubscriptionPlanID        `db:"plan_id"                  json:"-"`
	Interval               SubscriptionInterval      `db:"interval"                 json:"-"`
	ProviderPriceID        string                    `db:"provider_price_id"        json:"-"`
	CustomerEmail          string                    `db:"customer_email"           json:"-"`
	SuccessURL             string                    `db:"success_url"              json:"-"`
	CancelURL              string                    `db:"cancel_url"               json:"-"`
	Status                 CheckoutReservationStatus `db:"status"                   json:"-"`
	ProviderSessionID      *string                   `db:"provider_session_id"      json:"-"`
	ProviderSubscriptionID *string                   `db:"provider_subscription_id" json:"-"`
	CheckoutURL            *string                   `db:"checkout_url"             json:"-"`
	ExpiresAt              timestamp.Time            `db:"expires_at"               json:"-"`
	CreatedAt              timestamp.Time            `db:"created_at"               json:"-"`
	UpdatedAt              timestamp.Time            `db:"updated_at"               json:"-"`
}

func (r *CheckoutReservation) Matches(
	provider SubscriptionProvider,
	planID SubscriptionPlanID,
	interval SubscriptionInterval,
) bool {
	return r.Provider == provider && r.PlanID == planID && r.Interval == interval
}
