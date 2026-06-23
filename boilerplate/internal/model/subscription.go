package model

import (
	"fmt"
	"slices"
	"time"
)

type Subscription struct {
	ID                      string     `db:"id"                         json:"id"`
	UserID                  string     `db:"user_id"                    json:"user_id"`
	PlanID                  string     `db:"plan_id"                    json:"plan_id"`
	Status                  string     `db:"status"                     json:"status"`
	Provider                string     `db:"provider"                   json:"provider"`
	ProviderCustomerID      *string    `db:"provider_customer_id"       json:"provider_customer_id,omitempty"`
	ProviderSubscriptionID  *string    `db:"provider_subscription_id"   json:"provider_subscription_id,omitempty"`
	CurrentPeriodEnd        *time.Time `db:"current_period_end"         json:"current_period_end,omitempty"`
	Amount                  *int       `db:"amount"                     json:"amount,omitempty"`
	Currency                string     `db:"currency"                   json:"currency,omitempty"`
	Interval                *string    `db:"interval"                   json:"interval,omitempty"`
	LatestProviderEventAt   *time.Time `db:"latest_provider_event_at"   json:"-"`
	LatestProviderEventRank int        `db:"latest_provider_event_rank" json:"-"`
	CreatedAt               time.Time  `db:"created_at"                 json:"created_at"`
	UpdatedAt               time.Time  `db:"updated_at"                 json:"updated_at"`
}

type ProviderEvent struct {
	Provider  string
	ID        string
	Type      string
	CreatedAt time.Time
}

type ProviderSubscriptionUpdate struct {
	PlanID                 *string
	Status                 *string
	ProviderCustomerID     *string
	ProviderSubscriptionID *string
	CurrentPeriodEnd       *time.Time
	Amount                 *int
	Currency               *string
	Interval               *string
	ClearProviderData      bool
}

const (
	SubscriptionStatusActive    = "active"
	SubscriptionStatusCancelled = "cancelled"
)

const (
	ProviderNone   = "none"
	ProviderStripe = "stripe"
)

const (
	SubscriptionPlanFree       = "free"
	SubscriptionPlanPro        = "pro"
	SubscriptionPlanEnterprise = "enterprise"
)

const (
	SubscriptionIntervalMonthly = "monthly"
	SubscriptionIntervalYearly  = "yearly"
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
	return s.Status == SubscriptionStatusActive
}

func (s *Subscription) IsPaid() bool {
	return s.PlanID != SubscriptionPlanFree && s.IsActive()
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
	features := map[string][]string{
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
