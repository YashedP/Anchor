//nolint:testpackage,paralleltest // Package-local tests exercise Stripe event reconciliation helpers.
package payment

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v85"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/model"
)

var (
	errTestSubscriptionLookup   = errors.New("test subscription lookup failed")
	errTestSubscriptionNotFound = errors.New("test subscription not found")
)

func TestStripeCheckoutAndSubscriptionEventsReconcileInEitherOrder(t *testing.T) {
	sequences := []struct {
		name   string
		events []stripe.Event
	}{
		{
			name: "checkout then subscription",
			events: []stripe.Event{
				testCheckoutEvent("evt_checkout_1", 100),
				testSubscriptionCreatedEvent("evt_subscription_1", 101),
			},
		},
		{
			name: "subscription then checkout",
			events: []stripe.Event{
				testSubscriptionCreatedEvent("evt_subscription_2", 100),
				testCheckoutEvent("evt_checkout_2", 101),
			},
		},
	}

	for _, test := range sequences {
		t.Run(test.name, func(t *testing.T) {
			subscriptions := newMemorySubscriptionService()
			provider := NewStripeProvider(&config.Config{
				StripePriceIDProMonthly: "price_pro_monthly",
			}, subscriptions)

			for _, event := range test.events {
				var err error

				if event.Type == "checkout.session.completed" {
					err = provider.handleCheckoutSessionCompleted(t.Context(), event)
				} else {
					err = provider.handleSubscriptionCreated(t.Context(), event)
				}

				if err != nil {
					t.Fatalf("handle %s: %v", event.Type, err)
				}
			}

			sub := subscriptions.subscription
			if sub.Provider != model.ProviderStripe {
				t.Fatalf("provider = %q", sub.Provider)
			}

			if sub.ProviderCustomerID == nil || *sub.ProviderCustomerID != "cus_123" {
				t.Fatalf("customer id = %v", sub.ProviderCustomerID)
			}

			if sub.ProviderSubscriptionID == nil || *sub.ProviderSubscriptionID != "sub_123" {
				t.Fatalf("subscription id = %v", sub.ProviderSubscriptionID)
			}

			if sub.PlanID != model.SubscriptionPlanPro || sub.Status != model.SubscriptionStatusActive {
				t.Fatalf("subscription state = plan %q status %q", sub.PlanID, sub.Status)
			}
		})
	}
}

func TestStripeProviderLookupFailurePropagates(t *testing.T) {
	subscriptions := &failingProviderSubscriptionLookup{
		memorySubscriptionService: newMemorySubscriptionService(),
		err:                       errTestSubscriptionLookup,
	}
	provider := NewStripeProvider(&config.Config{
		StripePriceIDProMonthly: "price_pro_monthly",
	}, subscriptions)
	event := stripe.Event{
		ID:      "evt_invoice_lookup_failure",
		Type:    stripe.EventType("invoice.payment_succeeded"),
		Created: 100,
		Data: &stripe.EventData{Raw: json.RawMessage(`{
			"subscription":"sub_lookup_failure"
		}`)},
	}

	err := provider.handleInvoicePaymentSucceeded(t.Context(), event)
	if !errors.Is(err, errTestSubscriptionLookup) {
		t.Fatalf("expected subscription lookup failure, got %v", err)
	}
}

func testCheckoutEvent(id string, created int64) stripe.Event {
	return stripe.Event{
		ID:      id,
		Type:    stripe.EventType("checkout.session.completed"),
		Created: created,
		Data: &stripe.EventData{Raw: json.RawMessage(`{
			"id":"cs_123",
			"customer":"cus_123",
			"subscription":"sub_123",
			"metadata":{"user_id":"user_123","subscription_id":"local_sub_123","plan_id":"pro"}
		}`)},
	}
}

func testSubscriptionCreatedEvent(id string, created int64) stripe.Event {
	return stripe.Event{
		ID:      id,
		Type:    stripe.EventType("customer.subscription.created"),
		Created: created,
		Data: &stripe.EventData{Raw: json.RawMessage(`{
			"id":"sub_123",
			"customer":"cus_123",
			"status":"active",
			"current_period_end":200,
			"metadata":{"user_id":"user_123","subscription_id":"local_sub_123","plan_id":"pro"},
			"items":{"data":[{"price":{"id":"price_pro_monthly","unit_amount":1200,"currency":"usd","recurring":{"interval":"month"}}}]}
		}`)},
	}
}

type memorySubscriptionService struct {
	subscription *model.Subscription
	events       map[string]struct{}
	latest       time.Time
	latestRank   int
}

type failingProviderSubscriptionLookup struct {
	*memorySubscriptionService

	err error
}

func (s *failingProviderSubscriptionLookup) ByProviderSubscriptionID(context.Context, string, string) (*model.Subscription, error) {
	return nil, s.err
}

func newMemorySubscriptionService() *memorySubscriptionService {
	return &memorySubscriptionService{
		subscription: &model.Subscription{
			ID:       "local_sub_123",
			UserID:   "user_123",
			PlanID:   model.SubscriptionPlanFree,
			Status:   model.SubscriptionStatusActive,
			Provider: model.ProviderNone,
		},
		events: make(map[string]struct{}),
	}
}

func (s *memorySubscriptionService) Subscription(context.Context, string) (*model.Subscription, error) {
	return s.subscription, nil
}

func (s *memorySubscriptionService) ByID(_ context.Context, userID, subscriptionID string) (*model.Subscription, error) {
	if userID == s.subscription.UserID && subscriptionID == s.subscription.ID {
		return s.subscription, nil
	}

	return nil, errTestSubscriptionNotFound
}

func (s *memorySubscriptionService) ByProviderSubscriptionID(_ context.Context, provider, id string) (*model.Subscription, error) {
	if provider == s.subscription.Provider &&
		s.subscription.ProviderSubscriptionID != nil &&
		*s.subscription.ProviderSubscriptionID == id {
		return s.subscription, nil
	}

	return nil, errTestSubscriptionNotFound
}

func (s *memorySubscriptionService) ByProviderCustomerID(_ context.Context, provider, id string) (*model.Subscription, error) {
	if provider == s.subscription.Provider &&
		s.subscription.ProviderCustomerID != nil &&
		*s.subscription.ProviderCustomerID == id {
		return s.subscription, nil
	}

	return nil, errTestSubscriptionNotFound
}

func (s *memorySubscriptionService) IsNotFound(err error) bool {
	return errors.Is(err, errTestSubscriptionNotFound)
}

func (s *memorySubscriptionService) RecordProviderEvent(
	_ context.Context,
	event model.ProviderEvent,
	_ string,
) (bool, error) {
	if _, exists := s.events[event.ID]; exists {
		return false, nil
	}

	s.events[event.ID] = struct{}{}

	return true, nil
}

func (s *memorySubscriptionService) ReconcileProviderIdentifiers(
	ctx context.Context,
	event model.ProviderEvent,
	_ string,
	customerID, subscriptionID string,
) (bool, error) {
	recorded, _ := s.RecordProviderEvent(ctx, event, s.subscription.ID)
	if !recorded {
		return false, nil
	}

	s.subscription.Provider = event.Provider
	s.subscription.ProviderCustomerID = &customerID
	s.subscription.ProviderSubscriptionID = &subscriptionID

	return true, nil
}

func (s *memorySubscriptionService) ApplyProviderEvent(
	ctx context.Context,
	event model.ProviderEvent,
	_ string,
	rank int,
	update model.ProviderSubscriptionUpdate,
) (bool, error) {
	recorded, _ := s.RecordProviderEvent(ctx, event, s.subscription.ID)
	if !recorded {
		return false, nil
	}

	if !s.latest.IsZero() &&
		(event.CreatedAt.Before(s.latest) || (event.CreatedAt.Equal(s.latest) && rank <= s.latestRank)) {
		return false, nil
	}

	applyMemorySubscriptionUpdate(s.subscription, event.Provider, update)
	s.latest = event.CreatedAt
	s.latestRank = rank

	return true, nil
}

func applyMemorySubscriptionUpdate(
	sub *model.Subscription,
	provider string,
	update model.ProviderSubscriptionUpdate,
) {
	sub.Provider = provider
	if update.PlanID != nil {
		sub.PlanID = *update.PlanID
	}

	if update.Status != nil {
		sub.Status = *update.Status
	}

	if update.ProviderCustomerID != nil {
		sub.ProviderCustomerID = update.ProviderCustomerID
	}

	if update.ProviderSubscriptionID != nil {
		sub.ProviderSubscriptionID = update.ProviderSubscriptionID
	}

	if update.CurrentPeriodEnd != nil {
		sub.CurrentPeriodEnd = update.CurrentPeriodEnd
	}

	if update.Amount != nil {
		sub.Amount = update.Amount
	}

	if update.Currency != nil {
		sub.Currency = *update.Currency
	}

	if update.Interval != nil {
		sub.Interval = update.Interval
	}
}
