package model

import (
	"fmt"
	"slices"
	"time"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type Subscription struct {
	ID                      string                `db:"id"                         json:"id"`
	UserID                  string                `db:"user_id"                    json:"user_id"`
	PlanID                  SubscriptionPlanID    `db:"plan_id"                    json:"plan_id"`
	Status                  SubscriptionStatus    `db:"status"                     json:"status"`
	Provider                SubscriptionProvider  `db:"provider"                   json:"provider"`
	ProviderCustomerID      *string               `db:"provider_customer_id"       json:"provider_customer_id,omitempty"`
	ProviderSubscriptionID  *string               `db:"provider_subscription_id"   json:"provider_subscription_id,omitempty"`
	CurrentPeriodEnd        *timestamp.Time       `db:"current_period_end"         json:"current_period_end,omitempty"`
	CancelAtPeriodEnd       bool                  `db:"cancel_at_period_end"       json:"cancel_at_period_end"`
	Amount                  *int                  `db:"amount"                     json:"amount,omitempty"`
	Currency                string                `db:"currency"                   json:"currency,omitempty"`
	Interval                *SubscriptionInterval `db:"interval"                   json:"interval,omitempty"`
	LatestProviderEventAt   *timestamp.Time       `db:"latest_provider_event_at"   json:"-"`
	LatestProviderEventRank int                   `db:"latest_provider_event_rank" json:"-"`
	LatestProviderEventID   string                `db:"latest_provider_event_id"   json:"-"`
	CreatedAt               timestamp.Time        `db:"created_at"                 json:"created_at"`
	UpdatedAt               timestamp.Time        `db:"updated_at"                 json:"updated_at"`
}

type ProviderEvent struct {
	Provider  SubscriptionProvider
	ID        string
	Type      string
	CreatedAt timestamp.Time
}

type ProviderSubscriptionUpdate struct {
	PlanID                 *SubscriptionPlanID
	Status                 *SubscriptionStatus
	ProviderCustomerID     *string
	ProviderSubscriptionID *string
	CurrentPeriodEnd       *timestamp.Time
	CancelAtPeriodEnd      *bool
	Amount                 *int
	Currency               *string
	Interval               *SubscriptionInterval
	ClearProviderData      bool
}

type BillingSubscriptionResponse struct {
	Subscription *Subscription       `json:"subscription"`
	Entitlements SessionEntitlements `json:"entitlements"`
}

type SubscriptionStatus string

const (
	SubscriptionStatusActive            SubscriptionStatus = "active"
	SubscriptionStatusTrialing          SubscriptionStatus = "trialing"
	SubscriptionStatusPastDue           SubscriptionStatus = "past_due"
	SubscriptionStatusIncomplete        SubscriptionStatus = "incomplete"
	SubscriptionStatusIncompleteExpired SubscriptionStatus = "incomplete_expired"
	SubscriptionStatusPaused            SubscriptionStatus = "paused"
	SubscriptionStatusUnpaid            SubscriptionStatus = "unpaid"
	SubscriptionStatusCanceled          SubscriptionStatus = "canceled"
)

type SubscriptionProvider string

const (
	ProviderNone   SubscriptionProvider = "none"
	ProviderStripe SubscriptionProvider = "stripe"
)

type SubscriptionPlanID string

const (
	SubscriptionPlanFree       SubscriptionPlanID = "free"
	SubscriptionPlanPro        SubscriptionPlanID = "pro"
	SubscriptionPlanEnterprise SubscriptionPlanID = "enterprise"
)

type SubscriptionInterval string

const (
	SubscriptionIntervalMonthly SubscriptionInterval = "monthly"
	SubscriptionIntervalYearly  SubscriptionInterval = "yearly"
)

const (
	FeatureExport          = "export"
	FeaturePrioritySupport = "priority_support"
)

const (
	centsPerDollar     = 100.0
	freePlanGoalLimit  = 3
	proPlanGoalLimit   = 25
	unlimitedGoalLimit = -1
)

func (s *Subscription) IsActive() bool {
	return s.Status == SubscriptionStatusActive || s.Status == SubscriptionStatusTrialing
}

// IsPaid reports whether the subscription is active on a paid plan.
//
// TODO: Revisit whether billing presentation helpers should stay in backend models.
//
//nolint:godox // Track this test-only billing helper cleanup separately.
func (s *Subscription) IsPaid() bool {
	return s.PlanID != SubscriptionPlanFree && s.IsActive()
}

func (s *Subscription) HasExistingBillingRelationship() bool {
	return s.Provider != ProviderNone ||
		s.PlanID != SubscriptionPlanFree ||
		s.ProviderCustomerID != nil ||
		s.ProviderSubscriptionID != nil
}

func (s *Subscription) BlocksAccountDeletionAt(now time.Time) bool {
	if !s.HasExistingBillingRelationship() {
		return false
	}

	switch s.Status {
	case SubscriptionStatusIncompleteExpired:
		return false
	case SubscriptionStatusCanceled:
		return s.CurrentPeriodEnd != nil && s.CurrentPeriodEnd.After(now)
	default:
		// Known nonterminal statuses and unknown provider states fail closed.
		return true
	}
}

func (s *Subscription) FormatPrice() string {
	if s.Amount == nil || *s.Amount == 0 {
		return ""
	}

	currencySymbols := map[string]string{
		"usd": "$",
		"eur": "€",
		"gbp": "£",
	}

	amount := float64(*s.Amount) / centsPerDollar

	symbol := currencySymbols[s.Currency]
	if symbol == "" {
		symbol = "$"
	}

	interval := "month"
	if s.Interval != nil && *s.Interval == SubscriptionIntervalYearly {
		interval = "year"
	}

	return fmt.Sprintf("%s%.0f/%s", symbol, amount, interval)
}

// GetGoalLimit returns the maximum number of goals allowed for this plan
// Returns -1 for unlimited
func (s *Subscription) GetGoalLimit() int {
	if !s.IsActive() {
		return freePlanGoalLimit
	}

	switch s.PlanID {
	case SubscriptionPlanFree:
		return freePlanGoalLimit
	case SubscriptionPlanPro:
		return proPlanGoalLimit
	case SubscriptionPlanEnterprise:
		return unlimitedGoalLimit
	default:
		return freePlanGoalLimit
	}
}

// HasFeature checks if the subscription has access to a specific feature
func (s *Subscription) HasFeature(feature string) bool {
	if !s.IsActive() {
		return false
	}

	// Feature mapping by plan
	features := map[SubscriptionPlanID][]string{
		SubscriptionPlanFree: {},
		SubscriptionPlanPro: {
			FeatureExport,
		},
		SubscriptionPlanEnterprise: {
			FeatureExport,
			FeaturePrioritySupport,
		},
	}

	planFeatures, exists := features[s.PlanID]
	if !exists {
		return false
	}

	return slices.Contains(planFeatures, feature)
}
