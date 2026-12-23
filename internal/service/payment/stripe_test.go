//nolint:testpackage,paralleltest,wsl_v5,gosec
package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v85"
	stripewebhook "github.com/stripe/stripe-go/v85/webhook"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	stripeTestUserID         = "user-1"
	stripeTestSubscriptionID = "subscription-1"
	stripeTestCustomerID     = "cus_test_123"
	stripeTestProviderSubID  = "sub_test_123"
	stripeTestWebhookSecret  = "whsec_test_secret"
	stripeTestCreatedAt      = int64(1_700_000_000)
)

var (
	errStripeSubscriptionNotFound = errors.New("stripe subscription not found")
	errStripeRepositoryFailure    = errors.New("stripe repository failure")
)

type stripeSubscriptionFake struct {
	subscription    *model.Subscription
	subscriptionErr error

	byID               map[string]*model.Subscription
	byProviderSub      map[string]*model.Subscription
	byProviderCustomer map[string]*model.Subscription
	byIDErr            error
	byProviderSubErr   error
	byProviderCustErr  error

	recordedProviderEvent bool
	recordErr             error
	reconcileApplied      bool
	reconcileErr          error
	applyApplied          bool
	applyErr              error
	reservation           *model.CheckoutReservation
	reservationErr        error
	finalizeErr           error
	completeErr           error
	expireErr             error

	subscriptionCalls int
	recordCalls       int
	reconcileCalls    int
	applyCalls        int
	reserveCalls      int
	finalizeCalls     int
	completeCalls     int
	expireCalls       int

	lastRecordEvent           model.ProviderEvent
	lastRecordSubscriptionID  string
	lastReconcileEvent        model.ProviderEvent
	lastReconcileSubID        string
	lastReconcileRank         int
	lastReconcileCustomerID   string
	lastReconcileProviderSub  string
	lastApplyEvent            model.ProviderEvent
	lastApplySubscriptionID   string
	lastApplyRank             int
	lastApplySubscriptionData model.ProviderSubscriptionUpdate
}

func newStripeSubscriptionFake() *stripeSubscriptionFake {
	subscription := &model.Subscription{
		ID:                     stripeTestSubscriptionID,
		UserID:                 stripeTestUserID,
		PlanID:                 model.SubscriptionPlanFree,
		Status:                 model.SubscriptionStatusActive,
		Provider:               model.ProviderNone,
		ProviderCustomerID:     new(stripeTestCustomerID),
		ProviderSubscriptionID: new(stripeTestProviderSubID),
	}

	return &stripeSubscriptionFake{
		subscription:          subscription,
		byID:                  map[string]*model.Subscription{stripeTestUserID + "/" + stripeTestSubscriptionID: subscription},
		byProviderSub:         map[string]*model.Subscription{stripeTestProviderSubID: subscription},
		byProviderCustomer:    map[string]*model.Subscription{stripeTestCustomerID: subscription},
		recordedProviderEvent: true,
		reconcileApplied:      true,
		applyApplied:          true,
	}
}

func newStripeCheckoutSubscriptionFake() *stripeSubscriptionFake {
	service := newStripeSubscriptionFake()
	service.subscription.ProviderCustomerID = nil
	service.subscription.ProviderSubscriptionID = nil

	return service
}

func (s *stripeSubscriptionFake) Subscription(_ context.Context, userID string) (*model.Subscription, error) {
	s.subscriptionCalls++
	if s.subscriptionErr != nil {
		return nil, s.subscriptionErr
	}
	if s.subscription == nil || s.subscription.UserID != userID {
		return nil, errStripeSubscriptionNotFound
	}

	return s.subscription, nil
}

func (s *stripeSubscriptionFake) ByID(_ context.Context, userID, subscriptionID string) (*model.Subscription, error) {
	if s.byIDErr != nil {
		return nil, s.byIDErr
	}
	if sub, ok := s.byID[userID+"/"+subscriptionID]; ok {
		return sub, nil
	}

	return nil, errStripeSubscriptionNotFound
}

func (s *stripeSubscriptionFake) ByProviderSubscriptionID(_ context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error) {
	if s.byProviderSubErr != nil {
		return nil, s.byProviderSubErr
	}
	if provider != model.ProviderStripe {
		return nil, errStripeSubscriptionNotFound
	}
	if sub, ok := s.byProviderSub[providerSubID]; ok {
		return sub, nil
	}

	return nil, errStripeSubscriptionNotFound
}

func (s *stripeSubscriptionFake) ByProviderCustomerID(_ context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error) {
	if s.byProviderCustErr != nil {
		return nil, s.byProviderCustErr
	}
	if provider != model.ProviderStripe {
		return nil, errStripeSubscriptionNotFound
	}
	if sub, ok := s.byProviderCustomer[providerCustomerID]; ok {
		return sub, nil
	}

	return nil, errStripeSubscriptionNotFound
}

func (s *stripeSubscriptionFake) IsNotFound(err error) bool {
	return errors.Is(err, errStripeSubscriptionNotFound)
}

func (s *stripeSubscriptionFake) RecordProviderEvent(_ context.Context, event model.ProviderEvent, subscriptionID string) (bool, error) {
	s.recordCalls++
	s.lastRecordEvent = event
	s.lastRecordSubscriptionID = subscriptionID

	return s.recordedProviderEvent, s.recordErr
}

func (s *stripeSubscriptionFake) ReconcileProviderIdentifiers(
	_ context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	providerCustomerID,
	providerSubscriptionID string,
) (bool, error) {
	s.reconcileCalls++
	s.lastReconcileEvent = event
	s.lastReconcileSubID = subscriptionID
	s.lastReconcileRank = rank
	s.lastReconcileCustomerID = providerCustomerID
	s.lastReconcileProviderSub = providerSubscriptionID

	return s.reconcileApplied, s.reconcileErr
}

func (s *stripeSubscriptionFake) ApplyProviderEvent(
	_ context.Context,
	event model.ProviderEvent,
	subscriptionID string,
	rank int,
	update model.ProviderSubscriptionUpdate,
) (bool, error) {
	s.applyCalls++
	s.lastApplyEvent = event
	s.lastApplySubscriptionID = subscriptionID
	s.lastApplyRank = rank
	s.lastApplySubscriptionData = update

	return s.applyApplied, s.applyErr
}

func (s *stripeSubscriptionFake) ReserveCheckout(
	ctx context.Context,
	userID string,
	request service.CheckoutReservationRequest,
) (*model.CheckoutReservation, error) {
	s.reserveCalls++
	if s.reservationErr != nil {
		return nil, s.reservationErr
	}

	subscription, err := s.Subscription(ctx, userID)
	if err != nil {
		return nil, err
	}
	if subscription.HasExistingBillingRelationship() {
		return nil, service.ErrActiveSubscription
	}
	if s.reservation != nil {
		switch s.reservation.Status {
		case model.CheckoutReservationPending:
			// Reuse the current pending reservation below.
		case model.CheckoutReservationExpired, model.CheckoutReservationReconciled:
			s.reservation = nil
		case model.CheckoutReservationCompleted:
			return nil, service.ErrCheckoutPending
		}
	}
	if s.reservation != nil {
		if !s.reservation.Matches(request.Provider, request.PlanID, request.Interval) {
			return nil, service.ErrCheckoutPending
		}

		return s.reservation, nil
	}

	s.reservation = &model.CheckoutReservation{
		ID:              fmt.Sprintf("reservation-%d", s.reserveCalls),
		SubscriptionID:  subscription.ID,
		Provider:        request.Provider,
		PlanID:          request.PlanID,
		Interval:        request.Interval,
		ProviderPriceID: request.ProviderPriceID,
		CustomerEmail:   request.CustomerEmail,
		SuccessURL:      request.SuccessURL,
		CancelURL:       request.CancelURL,
		Status:          model.CheckoutReservationPending,
		ExpiresAt:       request.ExpiresAt,
		CreatedAt:       timestamp.Now(),
		UpdatedAt:       timestamp.Now(),
	}

	return s.reservation, nil
}

func (s *stripeSubscriptionFake) FinalizeCheckout(
	_ context.Context,
	reservationID, providerSessionID, checkoutURL string,
) (*model.CheckoutReservation, error) {
	s.finalizeCalls++
	if s.finalizeErr != nil {
		return nil, s.finalizeErr
	}
	if s.reservation == nil || s.reservation.ID != reservationID {
		return nil, errStripeRepositoryFailure
	}

	s.reservation.ProviderSessionID = &providerSessionID
	s.reservation.CheckoutURL = &checkoutURL

	return s.reservation, nil
}

func (s *stripeSubscriptionFake) ConfirmCheckoutExpired(_ context.Context, reservationID, providerSessionID string) (bool, error) {
	if s.reservation == nil || s.reservation.ID != reservationID ||
		s.reservation.ProviderSessionID == nil || *s.reservation.ProviderSessionID != providerSessionID {
		return false, errStripeRepositoryFailure
	}

	s.reservation.Status = model.CheckoutReservationExpired

	return true, nil
}

func (s *stripeSubscriptionFake) CompleteCheckout(
	_ context.Context,
	event model.ProviderEvent,
	completion service.CheckoutCompletion,
) (bool, error) {
	s.completeCalls++
	if s.completeErr != nil {
		return false, s.completeErr
	}

	s.reconcileCalls++
	s.lastReconcileEvent = event
	s.lastReconcileSubID = completion.SubscriptionID
	s.lastReconcileRank = completion.Rank
	s.lastReconcileCustomerID = completion.ProviderCustomerID
	s.lastReconcileProviderSub = completion.ProviderSubscriptionID

	return s.reconcileApplied, s.reconcileErr
}

func (s *stripeSubscriptionFake) ExpireCheckout(
	_ context.Context,
	_ model.ProviderEvent,
	_ service.CheckoutExpiration,
) (bool, error) {
	s.expireCalls++
	if s.expireErr != nil {
		return false, s.expireErr
	}

	return true, nil
}

func TestStripeCreateCheckoutURLUsesConfiguredPricesAndMetadata(t *testing.T) {
	tests := []struct {
		name      string
		planID    model.SubscriptionPlanID
		interval  model.SubscriptionInterval
		wantPrice string
	}{
		{name: "pro monthly", planID: model.SubscriptionPlanPro, interval: model.SubscriptionIntervalMonthly, wantPrice: "price_pro_monthly"},
		{name: "pro yearly", planID: model.SubscriptionPlanPro, interval: model.SubscriptionIntervalYearly, wantPrice: "price_pro_yearly"},
		{name: "enterprise monthly", planID: model.SubscriptionPlanEnterprise, interval: model.SubscriptionIntervalMonthly, wantPrice: "price_enterprise_monthly"},
		{name: "enterprise yearly", planID: model.SubscriptionPlanEnterprise, interval: model.SubscriptionIntervalYearly, wantPrice: "price_enterprise_yearly"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requestForm url.Values
			var idempotencyKey string
			withStripeAPIBackend(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/checkout/sessions" {
					t.Fatalf("stripe path = %q, want /v1/checkout/sessions", r.URL.Path)
				}

				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("read stripe request body: %v", err)
				}

				requestForm, err = url.ParseQuery(string(body))
				if err != nil {
					t.Fatalf("parse stripe form: %v", err)
				}
				idempotencyKey = r.Header.Get("Idempotency-Key")

				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"cs_test","object":"checkout.session","url":"https://checkout.stripe.test/session"}`))
			})

			provider := newStripeProviderForTest(newStripeCheckoutSubscriptionFake())
			provider.cfg.StripeHistoricalPriceIDsProMonthly = []string{"price_historical_pro_monthly"}
			provider.cfg.StripeHistoricalPriceIDsProYearly = []string{"price_historical_pro_yearly"}
			provider.cfg.StripeHistoricalPriceIDsEnterpriseMonthly = []string{"price_historical_enterprise_monthly"}
			provider.cfg.StripeHistoricalPriceIDsEnterpriseYearly = []string{"price_historical_enterprise_yearly"}
			checkoutURL, err := provider.CreateCheckoutURL(
				context.Background(),
				stripeTestUserID,
				tt.planID,
				tt.interval,
				"ada@example.com",
			)
			if err != nil {
				t.Fatalf("CreateCheckoutURL() error = %v", err)
			}
			if checkoutURL != "https://checkout.stripe.test/session" {
				t.Fatalf("CreateCheckoutURL() = %q, want checkout URL", checkoutURL)
			}

			assertFormValue(t, requestForm, "mode", "subscription")
			assertFormValue(t, requestForm, "success_url", "https://frontend.example.com/app/billing?session_id={CHECKOUT_SESSION_ID}")
			assertFormValue(t, requestForm, "cancel_url", "https://frontend.example.com/app/billing")
			assertFormValue(t, requestForm, "line_items[0][price]", tt.wantPrice)
			assertFormValue(t, requestForm, "line_items[0][quantity]", "1")
			assertFormValue(t, requestForm, "customer_email", "ada@example.com")
			assertFormValue(t, requestForm, "allow_promotion_codes", "true")
			assertFormValue(t, requestForm, "metadata[reservation_id]", "reservation-1")
			assertFormValue(t, requestForm, "metadata[user_id]", stripeTestUserID)
			assertFormValue(t, requestForm, "metadata[subscription_id]", stripeTestSubscriptionID)
			assertFormValue(t, requestForm, "metadata[plan_id]", string(tt.planID))
			assertFormValue(t, requestForm, "subscription_data[metadata][user_id]", stripeTestUserID)
			assertFormValue(t, requestForm, "subscription_data[metadata][reservation_id]", "reservation-1")
			assertFormValue(t, requestForm, "subscription_data[metadata][subscription_id]", stripeTestSubscriptionID)
			assertFormValue(t, requestForm, "subscription_data[metadata][plan_id]", string(tt.planID))
			assertFormMissing(t, requestForm, "managed_payments[enabled]")
			assertFormMissing(t, requestForm, "automatic_tax[enabled]")
			if idempotencyKey != "checkout_session:reservation-1" {
				t.Fatalf("Idempotency-Key = %q, want checkout reservation key", idempotencyKey)
			}
			expiresAt, err := time.ParseDuration(requestForm.Get("expires_at") + "s")
			if err != nil {
				t.Fatalf("parse expires_at: %v", err)
			}
			expiresTime := time.Unix(int64(expiresAt.Seconds()), 0)
			if remaining := time.Until(expiresTime); remaining < 29*time.Minute || remaining > 31*time.Minute {
				t.Fatalf("expires_at remaining = %v, want approximately 30 minutes", remaining)
			}
		})
	}
}

func TestStripeCreateCheckoutURLFailuresDoNotCallStripeWhenLocalDataIsInvalid(t *testing.T) {
	t.Run("missing local subscription", func(t *testing.T) {
		var called bool
		withStripeAPIBackend(t, func(http.ResponseWriter, *http.Request) {
			called = true
		})

		service := newStripeSubscriptionFake()
		service.subscriptionErr = errStripeRepositoryFailure
		provider := newStripeProviderForTest(service)

		_, err := provider.CreateCheckoutURL(context.Background(), stripeTestUserID, model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, "")
		if !errors.Is(err, errStripeRepositoryFailure) {
			t.Fatalf("CreateCheckoutURL() error = %v, want repository failure", err)
		}
		if called {
			t.Fatal("CreateCheckoutURL() called Stripe backend after local subscription failure")
		}
	})

	t.Run("missing configured price", func(t *testing.T) {
		var called bool
		withStripeAPIBackend(t, func(http.ResponseWriter, *http.Request) {
			called = true
		})

		provider := newStripeProviderForTest(newStripeCheckoutSubscriptionFake())

		_, err := provider.CreateCheckoutURL(context.Background(), stripeTestUserID, model.SubscriptionPlanFree, model.SubscriptionIntervalMonthly, "")
		if !errors.Is(err, ErrStripePriceNotConfigured) {
			t.Fatalf("CreateCheckoutURL() error = %v, want ErrStripePriceNotConfigured", err)
		}
		if called {
			t.Fatal("CreateCheckoutURL() called Stripe backend after missing price")
		}
	})

	t.Run("active or provider-backed subscription", func(t *testing.T) {
		var called bool
		withStripeAPIBackend(t, func(http.ResponseWriter, *http.Request) {
			called = true
		})

		service := newStripeSubscriptionFake()
		service.subscription.PlanID = model.SubscriptionPlanPro
		service.subscription.Provider = model.ProviderStripe
		provider := newStripeProviderForTest(service)

		_, err := provider.CreateCheckoutURL(context.Background(), stripeTestUserID, model.SubscriptionPlanEnterprise, model.SubscriptionIntervalMonthly, "")
		if !errors.Is(err, ErrActiveSubscription) {
			t.Fatalf("CreateCheckoutURL() error = %v, want ErrActiveSubscription", err)
		}
		if called {
			t.Fatal("CreateCheckoutURL() called Stripe backend with existing subscription")
		}
	})
}

func TestStripeCreateCheckoutURLWrapsBackendErrors(t *testing.T) {
	withStripeAPIBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"stripe down"}}`, http.StatusInternalServerError)
	})

	provider := newStripeProviderForTest(newStripeCheckoutSubscriptionFake())
	_, err := provider.CreateCheckoutURL(context.Background(), stripeTestUserID, model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, "")
	if err == nil || errors.Is(err, ErrStripePriceNotConfigured) {
		t.Fatalf("CreateCheckoutURL() error = %v, want wrapped Stripe backend error", err)
	}
}

func TestStripeCreateCheckoutURLReusesFinalizedReservationWithoutAnotherProviderCall(t *testing.T) {
	var calls int
	withStripeAPIBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cs_reused","object":"checkout.session","url":"https://checkout.stripe.test/reused"}`))
	})

	subscriptions := newStripeCheckoutSubscriptionFake()
	provider := newStripeProviderForTest(subscriptions)
	for range 2 {
		checkoutURL, err := provider.CreateCheckoutURL(
			context.Background(),
			stripeTestUserID,
			model.SubscriptionPlanPro,
			model.SubscriptionIntervalMonthly,
			"ada@example.com",
		)
		if err != nil {
			t.Fatalf("CreateCheckoutURL() error = %v", err)
		}
		if checkoutURL != "https://checkout.stripe.test/reused" {
			t.Fatalf("CreateCheckoutURL() = %q", checkoutURL)
		}
	}

	if calls != 1 || subscriptions.reserveCalls != 2 || subscriptions.finalizeCalls != 1 {
		t.Fatalf("calls = stripe:%d reserve:%d finalize:%d, want 1/2/1", calls, subscriptions.reserveCalls, subscriptions.finalizeCalls)
	}
}

func TestStripeCreateCheckoutURLRetriesAmbiguousFinalizationWithIdenticalRequest(t *testing.T) {
	var (
		requestBodies      []string
		idempotencyHeaders []string
	)
	withStripeAPIBackend(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read checkout request: %v", err)
		}
		requestBodies = append(requestBodies, string(body))
		idempotencyHeaders = append(idempotencyHeaders, r.Header.Get("Idempotency-Key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cs_ambiguous","object":"checkout.session","url":"https://checkout.stripe.test/ambiguous"}`))
	})

	subscriptions := newStripeCheckoutSubscriptionFake()
	subscriptions.finalizeErr = errStripeRepositoryFailure
	provider := newStripeProviderForTest(subscriptions)
	_, err := provider.CreateCheckoutURL(
		context.Background(),
		stripeTestUserID,
		model.SubscriptionPlanPro,
		model.SubscriptionIntervalMonthly,
		"ada@example.com",
	)
	if !errors.Is(err, errStripeRepositoryFailure) {
		t.Fatalf("CreateCheckoutURL() first error = %v, want finalization failure", err)
	}

	subscriptions.finalizeErr = nil
	provider.cfg.StripePriceIDProMonthly = "price_changed_after_reservation"
	provider.cfg.StripeHistoricalPriceIDsProMonthly = []string{"price_pro_monthly"}
	provider.cfg.FrontendURL = "https://changed.example.com"
	checkoutURL, err := provider.CreateCheckoutURL(
		context.Background(),
		stripeTestUserID,
		model.SubscriptionPlanPro,
		model.SubscriptionIntervalMonthly,
		"changed@example.com",
	)
	if err != nil {
		t.Fatalf("CreateCheckoutURL() retry error = %v", err)
	}
	if checkoutURL != "https://checkout.stripe.test/ambiguous" {
		t.Fatalf("CreateCheckoutURL() retry URL = %q", checkoutURL)
	}

	if len(requestBodies) != 2 || requestBodies[0] != requestBodies[1] {
		t.Fatalf("Stripe retry bodies differ: %#v", requestBodies)
	}
	if idempotencyHeaders[0] != "checkout_session:reservation-1" ||
		idempotencyHeaders[1] != idempotencyHeaders[0] {
		t.Fatalf("Stripe retry idempotency headers = %#v", idempotencyHeaders)
	}

	payload, headers := signedStripeEvent(t, "evt_rotated_reservation", "customer.subscription.created", stripeSubscriptionObject(
		stripeTestProviderSubID,
		stripeTestCustomerID,
		"active",
		"price_pro_monthly",
		"month",
		2900,
		map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
	))
	if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
		t.Fatalf("HandleWebhook() historical reservation price error = %v", err)
	}
	assertPtr(t, subscriptions.lastApplySubscriptionData.PlanID, model.SubscriptionPlanPro)
	assertPtr(t, subscriptions.lastApplySubscriptionData.Interval, model.SubscriptionIntervalMonthly)
}

func TestStripeCreateCheckoutURLReplacesOnlyProviderConfirmedExpiredSession(t *testing.T) {
	var (
		getCalls  int
		postCalls int
	)
	withStripeAPIBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions/cs_old":
			getCalls++
			_, _ = w.Write([]byte(`{"id":"cs_old","object":"checkout.session","status":"expired","url":"https://checkout.stripe.test/old"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions":
			postCalls++
			_, _ = w.Write([]byte(`{"id":"cs_new","object":"checkout.session","status":"open","url":"https://checkout.stripe.test/new"}`))
		default:
			http.NotFound(w, r)
		}
	})

	subscriptions := newStripeCheckoutSubscriptionFake()
	oldSessionID := "cs_old"
	oldURL := "https://checkout.stripe.test/old"
	subscriptions.reservation = &model.CheckoutReservation{
		ID:                "reservation-old",
		SubscriptionID:    stripeTestSubscriptionID,
		Provider:          model.ProviderStripe,
		PlanID:            model.SubscriptionPlanPro,
		Interval:          model.SubscriptionIntervalMonthly,
		Status:            model.CheckoutReservationPending,
		ProviderSessionID: &oldSessionID,
		CheckoutURL:       &oldURL,
		ExpiresAt:         timestamp.From(time.Now().Add(-time.Minute)),
	}

	provider := newStripeProviderForTest(subscriptions)
	checkoutURL, err := provider.CreateCheckoutURL(
		context.Background(),
		stripeTestUserID,
		model.SubscriptionPlanPro,
		model.SubscriptionIntervalMonthly,
		"ada@example.com",
	)
	if err != nil {
		t.Fatalf("CreateCheckoutURL() error = %v", err)
	}
	if checkoutURL != "https://checkout.stripe.test/new" || getCalls != 1 || postCalls != 1 {
		t.Fatalf("recovery = url:%q get:%d post:%d", checkoutURL, getCalls, postCalls)
	}
	if subscriptions.reservation.ID != "reservation-2" {
		t.Fatalf("replacement reservation ID = %q, want reservation-2", subscriptions.reservation.ID)
	}
}

func TestStripeCustomerPortalURL(t *testing.T) {
	t.Run("happy path", func(t *testing.T) {
		var requestForm url.Values
		withStripeAPIBackend(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/billing_portal/sessions" {
				t.Fatalf("stripe path = %q, want /v1/billing_portal/sessions", r.URL.Path)
			}

			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read stripe request body: %v", err)
			}

			requestForm, err = url.ParseQuery(string(body))
			if err != nil {
				t.Fatalf("parse stripe form: %v", err)
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"bps_test","object":"billing_portal.session","url":"https://portal.stripe.test/session"}`))
		})

		provider := newStripeProviderForTest(newStripeSubscriptionFake())
		portalURL, err := provider.CustomerPortalURL(context.Background(), stripeTestUserID)
		if err != nil {
			t.Fatalf("CustomerPortalURL() error = %v", err)
		}
		if portalURL != "https://portal.stripe.test/session" {
			t.Fatalf("CustomerPortalURL() = %q, want portal URL", portalURL)
		}

		assertFormValue(t, requestForm, "customer", stripeTestCustomerID)
		assertFormValue(t, requestForm, "configuration", "bpc_test")
		assertFormValue(t, requestForm, "return_url", "https://frontend.example.com/app/billing")
	})

	t.Run("request cancellation reaches Stripe", func(t *testing.T) {
		var called bool
		withStripeAPIBackend(t, func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"bps_test","object":"billing_portal.session","url":"https://portal.stripe.test/session"}`))
		})

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		provider := newStripeProviderForTest(newStripeSubscriptionFake())
		if _, err := provider.CustomerPortalURL(ctx, stripeTestUserID); err == nil {
			t.Fatal("CustomerPortalURL() error = nil, want canceled request error")
		}
		if called {
			t.Fatal("CustomerPortalURL() reached Stripe after its context was canceled")
		}
	})

	t.Run("missing customer", func(t *testing.T) {
		var called bool
		withStripeAPIBackend(t, func(http.ResponseWriter, *http.Request) {
			called = true
		})

		service := newStripeSubscriptionFake()
		service.subscription.ProviderCustomerID = nil
		provider := newStripeProviderForTest(service)

		_, err := provider.CustomerPortalURL(context.Background(), stripeTestUserID)
		if !errors.Is(err, ErrCustomerPortalUnavailable) {
			t.Fatalf("CustomerPortalURL() error = %v, want ErrCustomerPortalUnavailable", err)
		}
		if called {
			t.Fatal("CustomerPortalURL() called Stripe backend without a customer id")
		}
	})
}

func TestStripeHandleWebhookSignatureAndMalformedPayload(t *testing.T) {
	provider := newStripeProviderForTest(newStripeSubscriptionFake())

	if err := provider.HandleWebhook(context.Background(), []byte(`{"id":"evt_bad"}`), http.Header{}); !errors.Is(err, ErrInvalidWebhook) || !errors.Is(err, ErrWebhookSignature) {
		t.Fatalf("HandleWebhook() missing signature error = %v, want ErrInvalidWebhook and ErrWebhookSignature", err)
	}

	payload, headers := signedStripeEvent(t, "evt_bad_object", "checkout.session.completed", "not-an-object")
	if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, ErrInvalidWebhook) || errors.Is(err, ErrWebhookSignature) {
		t.Fatalf("HandleWebhook() malformed object error = %v, want ErrInvalidWebhook alone", err)
	}
}

func TestStripeHandleCheckoutSessionCompleted(t *testing.T) {
	t.Run("reconciles identifiers", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)

		payload, headers := signedStripeEvent(t, "evt_checkout", "checkout.session.completed", map[string]any{
			"id":           "cs_test",
			"customer":     stripeTestCustomerID,
			"subscription": stripeTestProviderSubID,
			"metadata": map[string]string{
				"reservation_id":  "reservation-1",
				"user_id":         stripeTestUserID,
				"subscription_id": stripeTestSubscriptionID,
				"plan_id":         string(model.SubscriptionPlanPro),
			},
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.reconcileCalls != 1 || service.lastReconcileSubID != stripeTestSubscriptionID ||
			service.lastReconcileRank != stripeEventRankCheckoutCompleted ||
			service.lastReconcileCustomerID != stripeTestCustomerID || service.lastReconcileProviderSub != stripeTestProviderSubID {
			t.Fatalf("reconcile call = %d/%q/%d/%q/%q", service.reconcileCalls, service.lastReconcileSubID, service.lastReconcileRank, service.lastReconcileCustomerID, service.lastReconcileProviderSub)
		}
		assertProviderEvent(t, service.lastReconcileEvent, "evt_checkout", "checkout.session.completed")
	})

	t.Run("requires metadata", func(t *testing.T) {
		provider := newStripeProviderForTest(newStripeSubscriptionFake())
		payload, headers := signedStripeEvent(t, "evt_checkout_missing_metadata", "checkout.session.completed", map[string]any{
			"id":       "cs_test",
			"customer": stripeTestCustomerID,
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want ErrInvalidWebhook", err)
		}
	})

	t.Run("rejects mismatched metadata", func(t *testing.T) {
		subscriptionService := newStripeSubscriptionFake()
		subscriptionService.completeErr = service.ErrInvalidCheckoutReservation
		provider := newStripeProviderForTest(subscriptionService)
		payload, headers := signedStripeEvent(t, "evt_checkout_mismatch", "checkout.session.completed", map[string]any{
			"id":           "cs_test",
			"customer":     stripeTestCustomerID,
			"subscription": stripeTestProviderSubID,
			"metadata": map[string]string{
				"reservation_id":  "reservation-other",
				"user_id":         stripeTestUserID,
				"subscription_id": stripeTestSubscriptionID,
				"plan_id":         string(model.SubscriptionPlanPro),
			},
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want ErrInvalidWebhook", err)
		}
		if subscriptionService.reconcileCalls != 0 {
			t.Fatalf("reconcile calls = %d, want 0", subscriptionService.reconcileCalls)
		}
	})
}

func TestStripeHandleCheckoutSessionExpired(t *testing.T) {
	t.Run("expires matching durable reservation", func(t *testing.T) {
		subscriptions := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(subscriptions)
		payload, headers := signedStripeEvent(t, "evt_checkout_expired", "checkout.session.expired", map[string]any{
			"id": "cs_expired",
			"metadata": map[string]string{
				"reservation_id":  "reservation-1",
				"user_id":         stripeTestUserID,
				"subscription_id": stripeTestSubscriptionID,
				"plan_id":         string(model.SubscriptionPlanPro),
			},
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if subscriptions.expireCalls != 1 {
			t.Fatalf("ExpireCheckout() calls = %d, want 1", subscriptions.expireCalls)
		}
	})

	t.Run("rejects mismatched reservation metadata", func(t *testing.T) {
		subscriptions := newStripeSubscriptionFake()
		subscriptions.expireErr = service.ErrInvalidCheckoutReservation
		provider := newStripeProviderForTest(subscriptions)
		payload, headers := signedStripeEvent(t, "evt_checkout_expired_mismatch", "checkout.session.expired", map[string]any{
			"id": "cs_other",
			"metadata": map[string]string{
				"reservation_id":  "reservation-other",
				"user_id":         stripeTestUserID,
				"subscription_id": stripeTestSubscriptionID,
				"plan_id":         string(model.SubscriptionPlanEnterprise),
			},
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want ErrInvalidWebhook", err)
		}
	})
}

//nolint:gocognit // Subtests intentionally keep the full subscription-creation event matrix together.
func TestStripeHandleSubscriptionCreated(t *testing.T) {
	t.Run("applies mapped provider update", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_created", "customer.subscription.created", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"trialing",
			"price_pro_monthly",
			"month",
			2900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		))

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.lastApplyRank != stripeEventRankSubscriptionCreated || service.lastApplySubscriptionID != stripeTestSubscriptionID {
			t.Fatalf("ApplyProviderEvent() rank/subscription = %d/%q", service.lastApplyRank, service.lastApplySubscriptionID)
		}

		update := service.lastApplySubscriptionData
		assertPtr(t, update.PlanID, model.SubscriptionPlanPro)
		assertPtr(t, update.Status, model.SubscriptionStatusTrialing)
		assertPtr(t, update.ProviderCustomerID, stripeTestCustomerID)
		assertPtr(t, update.ProviderSubscriptionID, stripeTestProviderSubID)
		assertPtr(t, update.Currency, "usd")
		assertPtr(t, update.Interval, model.SubscriptionIntervalMonthly)
		assertIntPtr(t, update.Amount, 2900)
		assertTimePtr(t, update.CurrentPeriodEnd, time.Unix(stripeTestCreatedAt+3600, 0))
		assertBoolPtr(t, update.CancelAtPeriodEnd, false)
	})

	t.Run("missing items is invalid webhook", func(t *testing.T) {
		provider := newStripeProviderForTest(newStripeSubscriptionFake())
		payload, headers := signedStripeEvent(t, "evt_created_no_items", "customer.subscription.created", map[string]any{
			"id":                 stripeTestProviderSubID,
			"customer":           stripeTestCustomerID,
			"status":             "active",
			"current_period_end": stripeTestCreatedAt + 3600,
			"items":              map[string]any{"data": []any{}},
			"metadata": map[string]string{
				"user_id":         stripeTestUserID,
				"subscription_id": stripeTestSubscriptionID,
			},
		})

		err := provider.HandleWebhook(context.Background(), payload, headers)
		if !errors.Is(err, ErrInvalidWebhook) || !errors.Is(err, ErrStripeSubscriptionItemsMissing) {
			t.Fatalf("HandleWebhook() error = %v, want ErrInvalidWebhook and ErrStripeSubscriptionItemsMissing", err)
		}
	})

	t.Run("unknown status is invalid webhook", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_created_unknown_status", "customer.subscription.created", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"future_status",
			"price_pro_monthly",
			"month",
			2900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		))

		if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want ErrInvalidWebhook", err)
		}
		if service.applyCalls != 0 {
			t.Fatalf("ApplyProviderEvent() calls = %d, want 0", service.applyCalls)
		}
	})

	t.Run("unknown interval is invalid webhook", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_created_unknown_interval", "customer.subscription.created", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"active",
			"price_pro_monthly",
			"week",
			2900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		))

		if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want ErrInvalidWebhook", err)
		}
		if service.applyCalls != 0 {
			t.Fatalf("ApplyProviderEvent() calls = %d, want 0", service.applyCalls)
		}
	})

	t.Run("unknown price is retryable without state mutation", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_created_unknown_price", "customer.subscription.created", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"active",
			"price_not_configured",
			"month",
			4900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		))

		err := provider.HandleWebhook(context.Background(), payload, headers)
		if !errors.Is(err, errStripePriceUnrecognized) || errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want retryable errStripePriceUnrecognized", err)
		}
		if service.applyCalls != 0 || service.recordCalls != 0 || service.reconcileCalls != 0 {
			t.Fatalf("unknown price changed state: apply=%d record=%d reconcile=%d", service.applyCalls, service.recordCalls, service.reconcileCalls)
		}
	})

	t.Run("multiple prices are rejected without state mutation", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		object := stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"active",
			"price_pro_monthly",
			"month",
			2900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		)
		items, ok := object["items"].(map[string]any)
		if !ok {
			t.Fatalf("subscription items = %#v, want object", object["items"])
		}
		data, ok := items["data"].([]any)
		if !ok {
			t.Fatalf("subscription item data = %#v, want list", items["data"])
		}
		items["data"] = append(data, map[string]any{
			"price": map[string]any{
				"id":          "price_enterprise_monthly",
				"unit_amount": 9900,
				"currency":    "usd",
				"recurring":   map[string]any{"interval": "month"},
			},
		})
		payload, headers := signedStripeEvent(t, "evt_created_multiple_prices", "customer.subscription.created", object)

		err := provider.HandleWebhook(context.Background(), payload, headers)
		if !errors.Is(err, errStripeSubscriptionItemCount) || errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want retryable errStripeSubscriptionItemCount", err)
		}
		if service.applyCalls != 0 || service.recordCalls != 0 || service.reconcileCalls != 0 {
			t.Fatalf("multiple prices changed state: apply=%d record=%d reconcile=%d", service.applyCalls, service.recordCalls, service.reconcileCalls)
		}
	})

	t.Run("unresolved subscription is ignored", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		service.byID = map[string]*model.Subscription{}
		service.byProviderSub = map[string]*model.Subscription{}
		service.byProviderCustomer = map[string]*model.Subscription{}
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_created_unresolved", "customer.subscription.created", stripeSubscriptionObject(
			"sub_unknown",
			"cus_unknown",
			"active",
			"price_pro_monthly",
			"month",
			2900,
			nil,
		))

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() unresolved error = %v, want nil", err)
		}
		if service.applyCalls != 0 {
			t.Fatalf("ApplyProviderEvent() calls = %d, want 0", service.applyCalls)
		}
	})
}

//nolint:gocognit // Subtests intentionally keep related subscription state transitions together.
func TestStripeHandleSubscriptionUpdatedAndDeleted(t *testing.T) {
	t.Run("updated applies higher plan immediately", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		service.byProviderSub = map[string]*model.Subscription{}
		provider := newStripeProviderForTest(service)
		object := stripeSubscriptionObject(
			"sub_unknown",
			stripeTestCustomerID,
			"active",
			"price_enterprise_yearly",
			"year",
			19900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		)
		payload, headers := signedStripeEvent(t, "evt_updated_upgrade", "customer.subscription.updated", object)

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.lastApplyRank != stripeEventRankSubscriptionUpdated {
			t.Fatalf("ApplyProviderEvent() rank = %d, want %d", service.lastApplyRank, stripeEventRankSubscriptionUpdated)
		}
		update := service.lastApplySubscriptionData
		assertPtr(t, update.PlanID, model.SubscriptionPlanEnterprise)
		assertPtr(t, update.Status, model.SubscriptionStatusActive)
		assertPtr(t, update.Interval, model.SubscriptionIntervalYearly)
		assertIntPtr(t, update.Amount, 19900)
		assertBoolPtr(t, update.CancelAtPeriodEnd, false)
	})

	t.Run("updated preserves active status when canceling at period end", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		service.byProviderSub = map[string]*model.Subscription{}
		provider := newStripeProviderForTest(service)
		object := stripeSubscriptionObject(
			"sub_unknown",
			stripeTestCustomerID,
			"active",
			"price_enterprise_yearly",
			"year",
			19900,
			map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
		)
		object["cancel_at_period_end"] = true
		payload, headers := signedStripeEvent(t, "evt_updated", "customer.subscription.updated", object)

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.lastApplyRank != stripeEventRankSubscriptionUpdated {
			t.Fatalf("ApplyProviderEvent() rank = %d, want %d", service.lastApplyRank, stripeEventRankSubscriptionUpdated)
		}
		update := service.lastApplySubscriptionData
		assertPtr(t, update.PlanID, model.SubscriptionPlanEnterprise)
		assertPtr(t, update.Status, model.SubscriptionStatusActive)
		assertPtr(t, update.Interval, model.SubscriptionIntervalYearly)
		assertIntPtr(t, update.Amount, 19900)
		assertBoolPtr(t, update.CancelAtPeriodEnd, true)
	})

	t.Run("updated unknown price preserves paid state and watermark", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		latestEventAt := timestamp.From(time.Unix(stripeTestCreatedAt-60, 0))
		paidAmount := 19900
		service.subscription.PlanID = model.SubscriptionPlanEnterprise
		service.subscription.Status = model.SubscriptionStatusActive
		service.subscription.Amount = &paidAmount
		service.subscription.LatestProviderEventAt = &latestEventAt
		service.subscription.LatestProviderEventRank = stripeEventRankSubscriptionCreated
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_updated_unknown_price", "customer.subscription.updated", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"past_due",
			"price_not_configured",
			"month",
			4900,
			nil,
		))

		err := provider.HandleWebhook(context.Background(), payload, headers)
		if !errors.Is(err, errStripePriceUnrecognized) || errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want retryable errStripePriceUnrecognized", err)
		}
		if service.applyCalls != 0 || service.recordCalls != 0 || service.reconcileCalls != 0 {
			t.Fatalf("unknown update changed state: apply=%d record=%d reconcile=%d", service.applyCalls, service.recordCalls, service.reconcileCalls)
		}
		if service.subscription.PlanID != model.SubscriptionPlanEnterprise ||
			service.subscription.Status != model.SubscriptionStatusActive ||
			service.subscription.Amount == nil ||
			*service.subscription.Amount != 19900 ||
			service.subscription.LatestProviderEventAt == nil ||
			*service.subscription.LatestProviderEventAt != latestEventAt ||
			service.subscription.LatestProviderEventRank != stripeEventRankSubscriptionCreated {
			t.Fatalf("subscription changed after unknown price: %#v", service.subscription)
		}
	})

	t.Run("unknown price replays after configuration is corrected", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_updated_reconfigured_price", "customer.subscription.updated", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"active",
			"price_new_pro_monthly",
			"month",
			3900,
			nil,
		))

		if err := provider.HandleWebhook(context.Background(), payload, headers); !errors.Is(err, errStripePriceUnrecognized) {
			t.Fatalf("HandleWebhook() initial error = %v, want errStripePriceUnrecognized", err)
		}
		if service.applyCalls != 0 {
			t.Fatalf("initial ApplyProviderEvent() calls = %d, want 0", service.applyCalls)
		}

		provider.cfg.StripePriceIDProMonthly = "price_new_pro_monthly"
		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() replay error = %v", err)
		}
		if service.applyCalls != 1 || service.lastApplyEvent.ID != "evt_updated_reconfigured_price" {
			t.Fatalf("replay apply calls/event = %d/%q, want 1/original event", service.applyCalls, service.lastApplyEvent.ID)
		}
		assertPtr(t, service.lastApplySubscriptionData.PlanID, model.SubscriptionPlanPro)
		assertPtr(t, service.lastApplySubscriptionData.Interval, model.SubscriptionIntervalMonthly)
	})

	t.Run("configured price with mismatched interval is rejected", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_updated_interval_mismatch", "customer.subscription.updated", stripeSubscriptionObject(
			stripeTestProviderSubID,
			stripeTestCustomerID,
			"active",
			"price_pro_monthly",
			"year",
			2900,
			nil,
		))

		err := provider.HandleWebhook(context.Background(), payload, headers)
		if !errors.Is(err, errStripePriceIntervalMismatch) || errors.Is(err, ErrInvalidWebhook) {
			t.Fatalf("HandleWebhook() error = %v, want retryable errStripePriceIntervalMismatch", err)
		}
		if service.applyCalls != 0 {
			t.Fatalf("ApplyProviderEvent() calls = %d, want 0", service.applyCalls)
		}
	})

	t.Run("deleted clears provider data", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		service.byProviderSub = map[string]*model.Subscription{}
		service.byProviderCustomer = map[string]*model.Subscription{}
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_deleted", "customer.subscription.deleted", map[string]any{
			"id":       "sub_unknown",
			"customer": "cus_unknown",
			"metadata": map[string]string{
				"user_id":         stripeTestUserID,
				"subscription_id": stripeTestSubscriptionID,
			},
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.lastApplyRank != stripeEventRankSubscriptionDeleted || !service.lastApplySubscriptionData.ClearProviderData {
			t.Fatalf("delete update rank/clear = %d/%v", service.lastApplyRank, service.lastApplySubscriptionData.ClearProviderData)
		}
	})
}

func TestStripeHistoricalPriceUpdateRemainsSynchronizedAfterRotation(t *testing.T) {
	service := newStripeSubscriptionFake()
	provider := newStripeProviderForTest(service)
	provider.cfg.StripePriceIDProMonthly = "price_pro_monthly_v3"
	provider.cfg.StripeHistoricalPriceIDsProMonthly = []string{"price_pro_monthly", "price_pro_monthly_v2"}
	payload, headers := signedStripeEvent(t, "evt_updated_historical_price", "customer.subscription.updated", stripeSubscriptionObject(
		stripeTestProviderSubID,
		stripeTestCustomerID,
		"past_due",
		"price_pro_monthly",
		"month",
		2900,
		nil,
	))

	if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
		t.Fatalf("HandleWebhook() error = %v", err)
	}
	if service.applyCalls != 1 || service.lastApplyEvent.ID != "evt_updated_historical_price" {
		t.Fatalf("ApplyProviderEvent() calls/event = %d/%q", service.applyCalls, service.lastApplyEvent.ID)
	}
	assertPtr(t, service.lastApplySubscriptionData.PlanID, model.SubscriptionPlanPro)
	assertPtr(t, service.lastApplySubscriptionData.Status, model.SubscriptionStatusPastDue)
	assertPtr(t, service.lastApplySubscriptionData.Interval, model.SubscriptionIntervalMonthly)
}

func TestStripeResolvePriceCatalog(t *testing.T) {
	provider := newStripeProviderForTest(newStripeSubscriptionFake())
	provider.cfg.StripeHistoricalPriceIDsProMonthly = []string{"price_pro_monthly_v1", "price_pro_monthly_v2"}
	provider.cfg.StripeHistoricalPriceIDsProYearly = []string{"price_pro_yearly_v1"}
	provider.cfg.StripeHistoricalPriceIDsEnterpriseMonthly = []string{"price_enterprise_monthly_v1"}
	provider.cfg.StripeHistoricalPriceIDsEnterpriseYearly = []string{"price_enterprise_yearly_v1"}
	tests := []struct {
		name         string
		priceID      string
		interval     string
		wantPlan     model.SubscriptionPlanID
		wantInterval model.SubscriptionInterval
		wantErr      error
	}{
		{name: "pro monthly", priceID: "price_pro_monthly", interval: "month", wantPlan: model.SubscriptionPlanPro, wantInterval: model.SubscriptionIntervalMonthly},
		{name: "pro yearly", priceID: "price_pro_yearly", interval: "year", wantPlan: model.SubscriptionPlanPro, wantInterval: model.SubscriptionIntervalYearly},
		{name: "enterprise monthly", priceID: "price_enterprise_monthly", interval: "month", wantPlan: model.SubscriptionPlanEnterprise, wantInterval: model.SubscriptionIntervalMonthly},
		{name: "enterprise yearly", priceID: "price_enterprise_yearly", interval: "year", wantPlan: model.SubscriptionPlanEnterprise, wantInterval: model.SubscriptionIntervalYearly},
		{name: "historical pro monthly first generation", priceID: "price_pro_monthly_v1", interval: "month", wantPlan: model.SubscriptionPlanPro, wantInterval: model.SubscriptionIntervalMonthly},
		{name: "historical pro monthly second generation", priceID: "price_pro_monthly_v2", interval: "month", wantPlan: model.SubscriptionPlanPro, wantInterval: model.SubscriptionIntervalMonthly},
		{name: "historical pro yearly", priceID: "price_pro_yearly_v1", interval: "year", wantPlan: model.SubscriptionPlanPro, wantInterval: model.SubscriptionIntervalYearly},
		{name: "historical enterprise monthly", priceID: "price_enterprise_monthly_v1", interval: "month", wantPlan: model.SubscriptionPlanEnterprise, wantInterval: model.SubscriptionIntervalMonthly},
		{name: "historical enterprise yearly", priceID: "price_enterprise_yearly_v1", interval: "year", wantPlan: model.SubscriptionPlanEnterprise, wantInterval: model.SubscriptionIntervalYearly},
		{name: "empty", interval: "month", wantErr: errStripePriceUnrecognized},
		{name: "unknown", priceID: "price_unknown", interval: "month", wantErr: errStripePriceUnrecognized},
		{name: "unknown with unsupported interval", priceID: "price_unknown", interval: "week", wantErr: errStripePriceUnrecognized},
		{name: "unsupported interval", priceID: "price_pro_monthly", interval: "week", wantErr: errUnsupportedStripePriceInterval},
		{name: "mismatched interval", priceID: "price_pro_monthly", interval: "year", wantErr: errStripePriceIntervalMismatch},
		{name: "historical mismatched interval", priceID: "price_pro_monthly_v1", interval: "year", wantErr: errStripePriceIntervalMismatch},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			planID, interval, err := provider.resolveStripePrice(tt.priceID, tt.interval)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("resolveStripePrice() error = %v, want %v", err, tt.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("resolveStripePrice() error = %v", err)
			}
			if planID != tt.wantPlan || interval != tt.wantInterval {
				t.Fatalf("resolveStripePrice() = %q/%q, want %q/%q", planID, interval, tt.wantPlan, tt.wantInterval)
			}
		})
	}
}

func TestStripeResolvePriceCatalogRejectsEmptyUnconfiguredPrice(t *testing.T) {
	provider := newStripeProviderForTest(newStripeSubscriptionFake())
	provider.cfg.StripePriceIDProMonthly = ""
	provider.cfg.StripePriceIDProYearly = ""
	provider.cfg.StripePriceIDEnterpriseMonthly = ""
	provider.cfg.StripePriceIDEnterpriseYearly = ""
	provider.cfg.StripeHistoricalPriceIDsProMonthly = []string{""}

	_, _, err := provider.resolveStripePrice("", "month")
	if !errors.Is(err, errStripePriceUnrecognized) {
		t.Fatalf("resolveStripePrice() error = %v, want errStripePriceUnrecognized", err)
	}
}

func TestStripeSubscriptionStatusesPersistWithExplicitEntitlements(t *testing.T) {
	statuses := []struct {
		stripe   string
		internal model.SubscriptionStatus
		entitled bool
	}{
		{stripe: "active", internal: model.SubscriptionStatusActive, entitled: true},
		{stripe: "trialing", internal: model.SubscriptionStatusTrialing, entitled: true},
		{stripe: "past_due", internal: model.SubscriptionStatusPastDue},
		{stripe: "incomplete", internal: model.SubscriptionStatusIncomplete},
		{stripe: "incomplete_expired", internal: model.SubscriptionStatusIncompleteExpired},
		{stripe: "paused", internal: model.SubscriptionStatusPaused},
		{stripe: "unpaid", internal: model.SubscriptionStatusUnpaid},
		{stripe: "canceled", internal: model.SubscriptionStatusCanceled},
	}

	for _, eventType := range []string{"customer.subscription.created", "customer.subscription.updated"} {
		for _, status := range statuses {
			t.Run(eventType+"/"+status.stripe, func(t *testing.T) {
				service := newStripeSubscriptionFake()
				provider := newStripeProviderForTest(service)
				object := stripeSubscriptionObject(
					stripeTestProviderSubID,
					stripeTestCustomerID,
					status.stripe,
					"price_pro_monthly",
					"month",
					2900,
					map[string]string{"user_id": stripeTestUserID, "subscription_id": stripeTestSubscriptionID},
				)
				payload, headers := signedStripeEvent(t, "evt_"+strings.ReplaceAll(eventType, ".", "_")+"_"+status.stripe, eventType, object)

				if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
					t.Fatalf("HandleWebhook() error = %v", err)
				}
				assertPtr(t, service.lastApplySubscriptionData.Status, status.internal)
				subscription := &model.Subscription{PlanID: model.SubscriptionPlanPro, Status: status.internal}
				if subscription.IsPaid() != status.entitled || (subscription.GetGoalLimit() > 3) != status.entitled {
					t.Fatalf("status %q entitlement paid/limit = %v/%d", status.stripe, subscription.IsPaid(), subscription.GetGoalLimit())
				}
			})
		}
	}
}

func TestStripeSameTimestampRanksMakeDeletionTerminal(t *testing.T) {
	type rankedEvent struct {
		name string
		rank int
	}
	events := []rankedEvent{
		{name: "invoice", rank: stripeEventRankInvoiceSucceeded},
		{name: "created", rank: stripeEventRankSubscriptionCreated},
		{name: "updated", rank: stripeEventRankSubscriptionUpdated},
		{name: "deleted", rank: stripeEventRankSubscriptionDeleted},
	}

	permutations := 0
	var visit func([]rankedEvent, []rankedEvent)
	visit = func(prefix, remaining []rankedEvent) {
		if len(remaining) == 0 {
			permutations++
			winner := prefix[0]
			for _, event := range prefix[1:] {
				if event.rank > winner.rank {
					winner = event
				}
			}
			if winner.name != "deleted" {
				t.Fatalf("permutation %#v winner = %s", prefix, winner.name)
			}

			return
		}

		for index, event := range remaining {
			next := append(append([]rankedEvent{}, remaining[:index]...), remaining[index+1:]...)
			visit(append(prefix, event), next)
		}
	}
	visit(nil, events)
	if permutations != 24 {
		t.Fatalf("permutations = %d, want 24", permutations)
	}
}

func TestStripeHandleInvoiceEvents(t *testing.T) {
	t.Run("success activates subscription", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_invoice_success", "invoice.payment_succeeded", map[string]any{
			"subscription": stripeTestProviderSubID,
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.lastApplyRank != stripeEventRankInvoiceSucceeded {
			t.Fatalf("ApplyProviderEvent() rank = %d, want %d", service.lastApplyRank, stripeEventRankInvoiceSucceeded)
		}
		assertPtr(t, service.lastApplySubscriptionData.Status, model.SubscriptionStatusActive)
	})

	t.Run("failure records only provider event", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		service.recordedProviderEvent = false
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_invoice_failed", "invoice.payment_failed", map[string]any{
			"subscription": stripeTestProviderSubID,
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() error = %v", err)
		}
		if service.recordCalls != 1 || service.applyCalls != 0 || service.lastRecordSubscriptionID != stripeTestSubscriptionID {
			t.Fatalf("invoice failure record/apply calls = %d/%d sub=%q", service.recordCalls, service.applyCalls, service.lastRecordSubscriptionID)
		}
		assertProviderEvent(t, service.lastRecordEvent, "evt_invoice_failed", "invoice.payment_failed")
	})

	t.Run("empty and unknown subscription are no-ops", func(t *testing.T) {
		service := newStripeSubscriptionFake()
		provider := newStripeProviderForTest(service)
		payload, headers := signedStripeEvent(t, "evt_invoice_empty", "invoice.payment_succeeded", map[string]any{})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() empty subscription error = %v", err)
		}

		service.byProviderSub = map[string]*model.Subscription{}
		payload, headers = signedStripeEvent(t, "evt_invoice_unknown", "invoice.payment_succeeded", map[string]any{
			"subscription": "sub_unknown",
		})

		if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
			t.Fatalf("HandleWebhook() unknown subscription error = %v", err)
		}
		if service.applyCalls != 0 {
			t.Fatalf("ApplyProviderEvent() calls = %d, want 0", service.applyCalls)
		}
	})
}

func TestStripeHandleUnknownWebhookEventIsNoop(t *testing.T) {
	var logs bytes.Buffer
	originalLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })

	service := newStripeSubscriptionFake()
	provider := newStripeProviderForTest(service)
	payload, headers := signedStripeEvent(t, "evt_unknown", "customer.created", map[string]any{"id": "cus_test"})

	if err := provider.HandleWebhook(context.Background(), payload, headers); err != nil {
		t.Fatalf("HandleWebhook() unknown event error = %v", err)
	}
	if service.applyCalls != 0 || service.recordCalls != 0 || service.reconcileCalls != 0 {
		t.Fatalf("unknown event changed state: apply=%d record=%d reconcile=%d", service.applyCalls, service.recordCalls, service.reconcileCalls)
	}

	for _, field := range []string{
		`"provider":"stripe"`,
		`"event_id":"evt_unknown"`,
		`"event_type":"customer.created"`,
		`"provider_created_at":"2023-11-14T22:13:20Z"`,
		`"delivery_delay_ms":`,
		`"outcome":"ignored"`,
	} {
		if !strings.Contains(logs.String(), field) {
			t.Fatalf("webhook logs missing %s: %s", field, logs.String())
		}
	}
}

func TestStripeResolveSubscriptionPrecedence(t *testing.T) {
	service := newStripeSubscriptionFake()
	providerSub := &model.Subscription{ID: "provider-sub", UserID: stripeTestUserID}
	customerSub := &model.Subscription{ID: "customer-sub", UserID: stripeTestUserID}
	metadataSub := &model.Subscription{ID: "metadata-sub", UserID: stripeTestUserID}
	service.byProviderSub = map[string]*model.Subscription{"sub_precedence": providerSub}
	service.byProviderCustomer = map[string]*model.Subscription{"cus_precedence": customerSub}
	service.byID = map[string]*model.Subscription{stripeTestUserID + "/metadata-sub": metadataSub}
	provider := newStripeProviderForTest(service)

	sub, err := provider.resolveSubscription(context.Background(), "sub_precedence", "cus_precedence", map[string]string{
		"user_id":         stripeTestUserID,
		"subscription_id": "metadata-sub",
	})
	if err != nil {
		t.Fatalf("resolveSubscription() provider sub error = %v", err)
	}
	if sub.ID != "provider-sub" {
		t.Fatalf("resolveSubscription() = %q, want provider-sub", sub.ID)
	}

	service.byProviderSub = map[string]*model.Subscription{}
	sub, err = provider.resolveSubscription(context.Background(), "sub_missing", "cus_precedence", map[string]string{
		"user_id":         stripeTestUserID,
		"subscription_id": "metadata-sub",
	})
	if err != nil {
		t.Fatalf("resolveSubscription() customer error = %v", err)
	}
	if sub.ID != "customer-sub" {
		t.Fatalf("resolveSubscription() = %q, want customer-sub", sub.ID)
	}

	service.byProviderCustomer = map[string]*model.Subscription{}
	sub, err = provider.resolveSubscription(context.Background(), "sub_missing", "cus_missing", map[string]string{
		"user_id":         stripeTestUserID,
		"subscription_id": "metadata-sub",
	})
	if err != nil {
		t.Fatalf("resolveSubscription() metadata error = %v", err)
	}
	if sub.ID != "metadata-sub" {
		t.Fatalf("resolveSubscription() = %q, want metadata-sub", sub.ID)
	}
}

func newStripeProviderForTest(service *stripeSubscriptionFake) *StripeProvider {
	return &StripeProvider{
		cfg: &config.Config{
			AppEnv:                         "development",
			FrontendURL:                    "https://frontend.example.com",
			FrontendBillingPath:            "/app/billing",
			StripeSecretKey:                "sk_test_123",
			StripeWebhookSecret:            stripeTestWebhookSecret,
			StripePriceIDProMonthly:        "price_pro_monthly",
			StripePriceIDProYearly:         "price_pro_yearly",
			StripePriceIDEnterpriseMonthly: "price_enterprise_monthly",
			StripePriceIDEnterpriseYearly:  "price_enterprise_yearly",
			StripePortalConfigurationID:    "bpc_test",
		},
		subscriptionService: service,
		checkoutService:     service,
	}
}

func withStripeAPIBackend(t *testing.T, handler http.HandlerFunc) {
	t.Helper()

	originalBackend := stripe.GetBackend(stripe.APIBackend)
	originalKey := stripe.Key
	server := httptest.NewServer(handler)

	stripe.Key = "sk_test_123"
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		URL:               stripe.String(server.URL),
		MaxNetworkRetries: stripe.Int64(0),
	}))

	t.Cleanup(func() {
		stripe.SetBackend(stripe.APIBackend, originalBackend)
		stripe.Key = originalKey
		server.Close()
	})
}

func signedStripeEvent(t *testing.T, eventID, eventType string, object any) ([]byte, http.Header) {
	t.Helper()

	payload, err := json.Marshal(map[string]any{
		"id":      eventID,
		"object":  "event",
		"created": stripeTestCreatedAt,
		"type":    eventType,
		"data":    map[string]any{"object": object},
	})
	if err != nil {
		t.Fatalf("marshal stripe event: %v", err)
	}

	signedPayload := stripewebhook.GenerateTestSignedPayload(&stripewebhook.UnsignedPayload{
		Payload:   payload,
		Secret:    stripeTestWebhookSecret,
		Timestamp: time.Now(),
	})

	return payload, http.Header{"Stripe-Signature": []string{signedPayload.Header}}
}

func stripeSubscriptionObject(
	id,
	customerID,
	status,
	priceID,
	interval string,
	amount int64,
	metadata map[string]string,
) map[string]any {
	return map[string]any{
		"id":                 id,
		"customer":           customerID,
		"status":             status,
		"current_period_end": stripeTestCreatedAt + 3600,
		"items": map[string]any{
			"data": []any{
				map[string]any{
					"price": map[string]any{
						"id":          priceID,
						"unit_amount": amount,
						"currency":    "usd",
						"recurring":   map[string]any{"interval": interval},
					},
				},
			},
		},
		"metadata": metadata,
	}
}

func assertFormValue(t *testing.T, form url.Values, key, want string) {
	t.Helper()

	if got := form.Get(key); got != want {
		t.Fatalf("form %s = %q, want %q; form=%s", key, got, want, form.Encode())
	}
}

func assertFormMissing(t *testing.T, form url.Values, key string) {
	t.Helper()

	if form.Has(key) {
		t.Fatalf("form unexpectedly contains %s; form=%s", key, form.Encode())
	}
}

func assertPtr[T comparable](t *testing.T, got *T, want T) {
	t.Helper()

	if got == nil || *got != want {
		t.Fatalf("pointer = %v, want %v", got, want)
	}
}

func assertIntPtr(t *testing.T, got *int, want int) {
	t.Helper()

	if got == nil || *got != want {
		t.Fatalf("int pointer = %v, want %d", got, want)
	}
}

func assertBoolPtr(t *testing.T, got *bool, want bool) {
	t.Helper()

	if got == nil || *got != want {
		t.Fatalf("bool pointer = %v, want %t", got, want)
	}
}

func assertTimePtr(t *testing.T, got *timestamp.Time, want time.Time) {
	t.Helper()

	if got == nil || !got.Equal(want) {
		t.Fatalf("time pointer = %v, want %s", got, want)
	}
}

func assertProviderEvent(t *testing.T, got model.ProviderEvent, id, eventType string) {
	t.Helper()

	if got.Provider != model.ProviderStripe || got.ID != id || got.Type != eventType ||
		!got.CreatedAt.Equal(time.Unix(stripeTestCreatedAt, 0)) {
		t.Fatalf("provider event = %#v, want id=%q type=%q created=%s", got, id, eventType, time.Unix(stripeTestCreatedAt, 0))
	}
}
