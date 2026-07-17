package model_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestSubscriptionEntitlements(t *testing.T) {
	t.Parallel()

	monthly := model.SubscriptionIntervalMonthly
	yearly := model.SubscriptionIntervalYearly
	usdAmount := 2900
	eurAmount := 9900
	unknownCurrencyAmount := 1234

	tests := []struct {
		name         string
		subscription model.Subscription
		active       bool
		paid         bool
		price        string
		goalLimit    int
		export       bool
		priority     bool
	}{
		{
			name: "free active",
			subscription: model.Subscription{
				PlanID: model.SubscriptionPlanFree,
				Status: model.SubscriptionStatusActive,
			},
			active:    true,
			goalLimit: 3,
		},
		{
			name: "pro active monthly",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanPro,
				Status:   model.SubscriptionStatusActive,
				Amount:   &usdAmount,
				Currency: "usd",
				Interval: &monthly,
			},
			active:    true,
			paid:      true,
			price:     "$29/month",
			goalLimit: 25,
			export:    true,
		},
		{
			name: "pro active canceling at period end keeps paid entitlements",
			subscription: model.Subscription{
				PlanID:            model.SubscriptionPlanPro,
				Status:            model.SubscriptionStatusActive,
				CancelAtPeriodEnd: true,
			},
			active:    true,
			paid:      true,
			goalLimit: 25,
			export:    true,
		},
		{
			name: "enterprise active yearly",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanEnterprise,
				Status:   model.SubscriptionStatusActive,
				Amount:   &eurAmount,
				Currency: "eur",
				Interval: &yearly,
			},
			active:    true,
			paid:      true,
			price:     "€99/year",
			goalLimit: -1,
			export:    true,
			priority:  true,
		},
		{
			name: "inactive paid plan falls back to free entitlements",
			subscription: model.Subscription{
				PlanID: model.SubscriptionPlanPro,
				Status: model.SubscriptionStatusCanceled,
			},
			goalLimit: 3,
		},
		{
			name: "unknown active plan is conservative",
			subscription: model.Subscription{
				PlanID: model.SubscriptionPlanID("custom"),
				Status: model.SubscriptionStatusActive,
			},
			active:    true,
			paid:      true,
			goalLimit: 3,
		},
		{
			name: "unknown currency defaults to dollars",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanPro,
				Status:   model.SubscriptionStatusActive,
				Amount:   &unknownCurrencyAmount,
				Currency: "cad",
				Interval: &monthly,
			},
			active:    true,
			paid:      true,
			price:     "$12/month",
			goalLimit: 25,
			export:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.subscription.IsActive(); got != tt.active {
				t.Fatalf("IsActive() = %v, want %v", got, tt.active)
			}

			if got := tt.subscription.IsPaid(); got != tt.paid {
				t.Fatalf("IsPaid() = %v, want %v", got, tt.paid)
			}

			if got := tt.subscription.FormatPrice(); got != tt.price {
				t.Fatalf("FormatPrice() = %q, want %q", got, tt.price)
			}

			if got := tt.subscription.GetGoalLimit(); got != tt.goalLimit {
				t.Fatalf("GetGoalLimit() = %d, want %d", got, tt.goalLimit)
			}

			if got := tt.subscription.HasFeature(model.FeatureExport); got != tt.export {
				t.Fatalf("HasFeature(export) = %v, want %v", got, tt.export)
			}

			if got := tt.subscription.HasFeature(model.FeaturePrioritySupport); got != tt.priority {
				t.Fatalf("HasFeature(priority_support) = %v, want %v", got, tt.priority)
			}
		})
	}
}

func TestSubscriptionHasExistingBillingRelationship(t *testing.T) {
	t.Parallel()

	providerCustomerID := "cus_123"
	providerSubscriptionID := "sub_123"

	tests := []struct {
		name         string
		subscription model.Subscription
		want         bool
	}{
		{
			name: "new free subscription",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanFree,
				Provider: model.ProviderNone,
			},
		},
		{
			name: "paid plan",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanPro,
				Provider: model.ProviderNone,
			},
			want: true,
		},
		{
			name: "provider assigned",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanFree,
				Provider: model.ProviderStripe,
			},
			want: true,
		},
		{
			name: "provider customer retained",
			subscription: model.Subscription{
				PlanID:             model.SubscriptionPlanFree,
				Provider:           model.ProviderNone,
				ProviderCustomerID: &providerCustomerID,
			},
			want: true,
		},
		{
			name: "provider subscription retained",
			subscription: model.Subscription{
				PlanID:                 model.SubscriptionPlanFree,
				Provider:               model.ProviderNone,
				ProviderSubscriptionID: &providerSubscriptionID,
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.subscription.HasExistingBillingRelationship(); got != tt.want {
				t.Fatalf("HasExistingBillingRelationship() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSubscriptionFormatPriceEmpty(t *testing.T) {
	t.Parallel()

	zero := 0
	tests := []struct {
		name         string
		subscription model.Subscription
	}{
		{name: "nil amount", subscription: model.Subscription{Status: model.SubscriptionStatusActive}},
		{name: "zero amount", subscription: model.Subscription{Status: model.SubscriptionStatusActive, Amount: &zero}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.subscription.FormatPrice(); got != "" {
				t.Fatalf("FormatPrice() = %q, want empty string", got)
			}
		})
	}
}

func TestIsOAuthProvider(t *testing.T) {
	t.Parallel()

	tests := []struct {
		provider model.OAuthProvider
		want     bool
	}{
		{provider: model.OAuthProviderGoogle, want: true},
		{provider: model.OAuthProviderGitHub, want: true},
		{provider: model.OAuthProvider("linkedin")},
		{provider: ""},
	}

	for _, tt := range tests {
		t.Run(string(tt.provider), func(t *testing.T) {
			t.Parallel()

			if got := model.IsOAuthProvider(tt.provider); got != tt.want {
				t.Fatalf("IsOAuthProvider(%q) = %v, want %v", tt.provider, got, tt.want)
			}
		})
	}
}

func TestSubscriptionBlocksAccountDeletionAt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 5, 15, 19, 23, 0, time.UTC)
	past := timestamp.Ptr(now.Add(-time.Second))
	exact := timestamp.Ptr(now)
	future := timestamp.Ptr(now.Add(time.Second))
	customerID := "cus_relationship"
	subscriptionID := "sub_relationship"

	tests := []struct {
		name         string
		subscription model.Subscription
		want         bool
	}{
		{
			name: "free active does not block",
			subscription: model.Subscription{
				PlanID:           model.SubscriptionPlanFree,
				Status:           model.SubscriptionStatusActive,
				Provider:         model.ProviderNone,
				CurrentPeriodEnd: future,
			},
		},
		{
			name: "provider-only active blocks",
			subscription: model.Subscription{
				PlanID:   model.SubscriptionPlanFree,
				Status:   model.SubscriptionStatusActive,
				Provider: model.ProviderStripe,
			},
			want: true,
		},
		{
			name: "customer identifier-only active blocks",
			subscription: model.Subscription{
				PlanID:             model.SubscriptionPlanFree,
				Status:             model.SubscriptionStatusActive,
				ProviderCustomerID: &customerID,
			},
			want: true,
		},
		{
			name: "subscription identifier-only active blocks",
			subscription: model.Subscription{
				PlanID:                 model.SubscriptionPlanFree,
				Status:                 model.SubscriptionStatusActive,
				ProviderSubscriptionID: &subscriptionID,
			},
			want: true,
		},
		{
			name: "paid active with nil period blocks",
			subscription: model.Subscription{
				PlanID: model.SubscriptionPlanPro,
				Status: model.SubscriptionStatusActive,
			},
			want: true,
		},
		{
			name: "trialing with past period blocks",
			subscription: model.Subscription{
				PlanID:           model.SubscriptionPlanPro,
				Status:           model.SubscriptionStatusTrialing,
				CurrentPeriodEnd: past,
			},
			want: true,
		},
		{
			name: "past due with nil period blocks",
			subscription: model.Subscription{
				Provider: model.ProviderStripe,
				Status:   model.SubscriptionStatusPastDue,
			},
			want: true,
		},
		{
			name: "incomplete with future period blocks",
			subscription: model.Subscription{
				Provider:         model.ProviderStripe,
				Status:           model.SubscriptionStatusIncomplete,
				CurrentPeriodEnd: future,
			},
			want: true,
		},
		{
			name: "paused at exact period end blocks",
			subscription: model.Subscription{
				Provider:         model.ProviderStripe,
				Status:           model.SubscriptionStatusPaused,
				CurrentPeriodEnd: exact,
			},
			want: true,
		},
		{
			name: "unpaid with past period blocks",
			subscription: model.Subscription{
				Provider:         model.ProviderStripe,
				Status:           model.SubscriptionStatusUnpaid,
				CurrentPeriodEnd: past,
			},
			want: true,
		},
		{
			name: "scheduled cancellation remains active and blocks",
			subscription: model.Subscription{
				Provider:          model.ProviderStripe,
				Status:            model.SubscriptionStatusActive,
				CurrentPeriodEnd:  future,
				CancelAtPeriodEnd: true,
			},
			want: true,
		},
		{
			name: "incomplete expired is terminal despite future period",
			subscription: model.Subscription{
				Provider:               model.ProviderStripe,
				Status:                 model.SubscriptionStatusIncompleteExpired,
				ProviderSubscriptionID: &subscriptionID,
				CurrentPeriodEnd:       future,
			},
		},
		{
			name: "cancelled with future period blocks",
			subscription: model.Subscription{
				Provider:         model.ProviderStripe,
				Status:           model.SubscriptionStatusCanceled,
				CurrentPeriodEnd: future,
			},
			want: true,
		},
		{
			name: "cancelled with nil period does not block",
			subscription: model.Subscription{
				Provider: model.ProviderStripe,
				Status:   model.SubscriptionStatusCanceled,
			},
		},
		{
			name: "cancelled with past period does not block",
			subscription: model.Subscription{
				Provider:         model.ProviderStripe,
				Status:           model.SubscriptionStatusCanceled,
				CurrentPeriodEnd: past,
			},
		},
		{
			name: "cancelled at exact current period end does not block",
			subscription: model.Subscription{
				Provider:         model.ProviderStripe,
				Status:           model.SubscriptionStatusCanceled,
				CurrentPeriodEnd: exact,
			},
		},
		{
			name: "unknown provider status fails closed",
			subscription: model.Subscription{
				Provider: model.ProviderStripe,
				Status:   model.SubscriptionStatus("unknown"),
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.subscription.BlocksAccountDeletionAt(now); got != tt.want {
				t.Fatalf("BlocksAccountDeletionAt() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAPIActionHelpers(t *testing.T) {
	t.Parallel()

	allowTests := []struct {
		name     string
		actions  model.APIKeyActions
		required model.APIAction
		want     bool
	}{
		{name: "same action", actions: model.APIKeyActions{model.APIActionAccountRead}, required: model.APIActionAccountRead, want: true},
		{name: "goals write implies goals read", actions: model.APIKeyActions{model.APIActionGoalsWrite}, required: model.APIActionGoalsRead, want: true},
		{name: "goals read does not imply goals write", actions: model.APIKeyActions{model.APIActionGoalsRead}, required: model.APIActionGoalsWrite},
		{name: "account read does not imply billing subscription read", actions: model.APIKeyActions{model.APIActionAccountRead}, required: model.APIActionBillingSubscriptionRead},
		{name: "billing subscription read does not imply account read", actions: model.APIKeyActions{model.APIActionBillingSubscriptionRead}, required: model.APIActionAccountRead},
		{name: "unknown denied", actions: model.APIKeyActions{model.APIAction("unknown")}, required: model.APIActionGoalsRead},
	}

	for _, tt := range allowTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := model.APIActionAllows(tt.actions, tt.required); got != tt.want {
				t.Fatalf("APIActionAllows(%#v, %q) = %v, want %v", tt.actions, tt.required, got, tt.want)
			}
		})
	}

	actionTests := []struct {
		value string
		want  bool
	}{
		{value: string(model.APIActionAccountRead), want: true},
		{value: string(model.APIActionBillingSubscriptionRead), want: true},
		{value: string(model.APIActionGoalsRead), want: true},
		{value: string(model.APIActionGoalsWrite), want: true},
		{value: ""},
		{value: "invalid:write"},
	}

	for _, tt := range actionTests {
		t.Run("action_"+tt.value, func(t *testing.T) {
			t.Parallel()

			if got := model.IsAPIKeyAction(tt.value); got != tt.want {
				t.Fatalf("IsAPIKeyAction(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}

	normalized, err := model.NormalizeAPIKeyActions([]string{
		string(model.APIActionGoalsWrite),
		" " + string(model.APIActionAccountRead) + " ",
		string(model.APIActionGoalsWrite),
	})
	if err != nil {
		t.Fatalf("NormalizeAPIKeyActions() error = %v", err)
	}

	want := model.APIKeyActions{model.APIActionAccountRead, model.APIActionGoalsWrite}
	if !reflect.DeepEqual(normalized, want) {
		t.Fatalf("NormalizeAPIKeyActions() = %#v, want %#v", normalized, want)
	}

	if _, err := model.NormalizeAPIKeyActions(nil); err == nil {
		t.Fatal("NormalizeAPIKeyActions(nil) error = nil, want error")
	}

	if _, err := model.NormalizeAPIKeyActions([]string{"unknown"}); err == nil {
		t.Fatal("NormalizeAPIKeyActions(unknown) error = nil, want error")
	}
}

func TestAPIKeyIPAllowlistSQLAndJSON(t *testing.T) {
	t.Parallel()

	allowlist := model.APIKeyIPAllowlist{"127.0.0.1/32", "203.0.113.0/24"}

	value, err := allowlist.Value()
	if err != nil {
		t.Fatalf("APIKeyIPAllowlist.Value() error = %v", err)
	}

	if value != `["127.0.0.1/32","203.0.113.0/24"]` {
		t.Fatalf("APIKeyIPAllowlist.Value() = %v, want JSON array", value)
	}

	var scanned model.APIKeyIPAllowlist
	if err := scanned.Scan([]byte(`["127.0.0.1/32","203.0.113.0/24"]`)); err != nil {
		t.Fatalf("APIKeyIPAllowlist.Scan([]byte) error = %v", err)
	}

	if !reflect.DeepEqual(scanned, allowlist) {
		t.Fatalf("APIKeyIPAllowlist.Scan([]byte) = %#v, want %#v", scanned, allowlist)
	}

	if err := scanned.Scan(`["198.51.100.0/24"]`); err != nil {
		t.Fatalf("APIKeyIPAllowlist.Scan(string) error = %v", err)
	}

	if !reflect.DeepEqual(scanned, model.APIKeyIPAllowlist{"198.51.100.0/24"}) {
		t.Fatalf("APIKeyIPAllowlist.Scan(string) = %#v", scanned)
	}

	if err := scanned.Scan(`{"cidr":"127.0.0.1/32"}`); err == nil {
		t.Fatal("APIKeyIPAllowlist.Scan(object) error = nil, want error")
	}

	if err := scanned.Scan(123); err == nil {
		t.Fatal("APIKeyIPAllowlist.Scan(int) error = nil, want error")
	}
}

func TestAPIKeyJSONExposure(t *testing.T) {
	t.Parallel()

	key := model.APIKey{
		ID:          "key-1",
		KeyID:       "ak123",
		UserID:      "user-1",
		Name:        "Worker",
		KeyPrefix:   "gbp_ak123",
		KeyHash:     "hash-material",
		HashVersion: model.APIKeyHashVersionHMACSHA256,
		Actions:     model.APIKeyActions{model.APIActionGoalsRead},
		Status:      model.APIKeyStatusActive,
		IPAllowlist: model.APIKeyIPAllowlist{"127.0.0.1/32"},
		CreatedAt:   timestamp.From(time.Date(2026, 7, 5, 15, 19, 23, 0, time.UTC)),
		UpdatedAt:   timestamp.From(time.Date(2026, 7, 5, 15, 19, 23, 0, time.UTC)),
	}

	encoded, err := json.Marshal(key)
	if err != nil {
		t.Fatalf("json.Marshal(APIKey) error = %v", err)
	}

	body := string(encoded)
	for _, leaked := range []string{"user_id", "key_hash", "hash_version", "hash-material"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("APIKey JSON leaked %q: %s", leaked, body)
		}
	}

	if !strings.Contains(body, `"ip_allowlist":["127.0.0.1/32"]`) {
		t.Fatalf("APIKey JSON = %s, want ip_allowlist array", body)
	}
}

func TestSessionIsActive(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		session model.Session
		want    bool
	}{
		{name: "before expiry", session: model.Session{ExpiresAt: timestamp.From(now.Add(time.Minute))}, want: true},
		{name: "at exact expiry", session: model.Session{ExpiresAt: timestamp.From(now)}},
		{name: "after expiry", session: model.Session{ExpiresAt: timestamp.From(now.Add(-time.Second))}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.session.IsActive(now); got != tt.want {
				t.Fatalf("IsActive() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUserPasswordHelpers(t *testing.T) {
	t.Parallel()

	emptyHash := ""
	hash := "hashed-password"
	onboardedAt := timestamp.Now()

	if (&model.User{}).HasPasswordConfigured() {
		t.Fatal("HasPasswordConfigured() with nil hash = true, want false")
	}

	if (&model.User{PasswordHash: &emptyHash}).HasPasswordConfigured() {
		t.Fatal("HasPasswordConfigured() with empty hash = true, want false")
	}

	user := &model.User{PasswordHash: &hash, OnboardedAt: &onboardedAt}
	if !user.HasPasswordConfigured() {
		t.Fatal("HasPasswordConfigured() with non-empty hash = false, want true")
	}

	response := model.NewUserResponse(user)
	if response == nil {
		t.Fatal("NewUserResponse() returned nil")
	}

	if user.PasswordHash == nil || *user.PasswordHash != hash {
		t.Fatal("NewUserResponse() mutated PasswordHash")
	}

	if !response.HasPassword {
		t.Fatal("NewUserResponse() HasPassword = false, want true")
	}

	if response.OnboardedAt == nil || !response.OnboardedAt.Equal(onboardedAt.Time) {
		t.Fatalf("NewUserResponse() OnboardedAt = %#v, want preserved", response.OnboardedAt)
	}

	var nilUser *model.User
	if model.NewUserResponse(nilUser) != nil {
		t.Fatal("NewUserResponse() on nil user returned non-nil")
	}
}

func TestUserRequiresOnboarding(t *testing.T) {
	t.Parallel()

	onboardedAt := timestamp.Now()

	tests := []struct {
		name string
		user *model.User
		want bool
	}{
		{name: "nil user", want: true},
		{name: "nil onboarded at", user: &model.User{}, want: true},
		{name: "onboarded", user: &model.User{OnboardedAt: &onboardedAt}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.user.RequiresOnboarding(); got != tt.want {
				t.Fatalf("RequiresOnboarding() = %v, want %v", got, tt.want)
			}
		})
	}
}
