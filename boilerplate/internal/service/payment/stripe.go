package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/stripe/stripe-go/v85"
	portalsession "github.com/stripe/stripe-go/v85/billingportal/session"
	checkoutsession "github.com/stripe/stripe-go/v85/checkout/session"
	"github.com/stripe/stripe-go/v85/webhook"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type StripeProvider struct {
	cfg                 *config.Config
	subscriptionService subscriptionService
}

var _ Provider = (*StripeProvider)(nil)

type subscriptionService interface {
	Subscription(ctx context.Context, userID string) (*model.Subscription, error)
	ByID(ctx context.Context, userID, subscriptionID string) (*model.Subscription, error)
	ByProviderSubscriptionID(ctx context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error)
	ByProviderCustomerID(ctx context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error)
	IsNotFound(err error) bool
	RecordProviderEvent(ctx context.Context, event model.ProviderEvent, subscriptionID string) (bool, error)
	ReconcileProviderIdentifiers(ctx context.Context, event model.ProviderEvent, subscriptionID, providerCustomerID, providerSubscriptionID string) (bool, error)
	ApplyProviderEvent(ctx context.Context, event model.ProviderEvent, subscriptionID string, rank int, update model.ProviderSubscriptionUpdate) (bool, error)
}

var _ subscriptionService = (*service.SubscriptionService)(nil)

var (
	ErrStripePriceNotConfigured       = errors.New("stripe price not configured")
	ErrStripeSubscriptionItemsMissing = errors.New("stripe subscription has no items")
	ErrStripeSubscriptionUnresolved   = errors.New("stripe subscription could not be resolved")

	errUnsupportedStripeSubscriptionStatus = errors.New("unsupported stripe subscription status")
	errUnsupportedStripePriceInterval      = errors.New("unsupported stripe price interval")
)

const (
	stripeEventRankSubscriptionDeleted = 100
	stripeEventRankSubscriptionUpdated = 200
	stripeEventRankSubscriptionCreated = 300
	stripeEventRankInvoiceSucceeded    = 400
)

const (
	stripeSubscriptionStatusActive            = "active"
	stripeSubscriptionStatusTrialing          = "trialing"
	stripeSubscriptionStatusCanceled          = "canceled"
	stripeSubscriptionStatusIncompleteExpired = "incomplete_expired"
	stripeSubscriptionStatusUnpaid            = "unpaid"

	stripePriceIntervalMonth = "month"
	stripePriceIntervalYear  = "year"
)

func NewStripeProvider(cfg *config.Config, subscriptionService subscriptionService) *StripeProvider {
	// Set Stripe API key
	stripe.Key = cfg.StripeSecretKey

	slog.Info("stripe provider initialized", "app_env", cfg.AppEnv)

	return &StripeProvider{
		cfg:                 cfg,
		subscriptionService: subscriptionService,
	}
}

func (s *StripeProvider) Name() string {
	return string(model.ProviderStripe)
}

func (s *StripeProvider) WebhookEnabled() bool {
	return true
}

func (s *StripeProvider) CreateCheckoutURL(ctx context.Context, userID string, planID model.SubscriptionPlanID, interval model.SubscriptionInterval, customerEmail, customerName string) (string, error) {
	sub, err := s.subscriptionService.Subscription(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("failed to get subscription: %w", err)
	}

	if sub.PlanID != model.SubscriptionPlanFree ||
		sub.Provider != model.ProviderNone ||
		sub.ProviderCustomerID != nil ||
		sub.ProviderSubscriptionID != nil {
		return "", ErrActiveSubscription
	}

	priceID := s.getStripePriceID(planID, interval)
	if priceID == "" {
		return "", fmt.Errorf("%w: %s (%s)", ErrStripePriceNotConfigured, planID, interval)
	}

	successURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath) + "?session_id={CHECKOUT_SESSION_ID}"
	cancelURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath)

	params := &stripe.CheckoutSessionParams{
		Mode:       stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		SuccessURL: stripe.String(successURL),
		CancelURL:  stripe.String(cancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				Price:    stripe.String(priceID),
				Quantity: stripe.Int64(1),
			},
		},
		CustomerEmail: stripe.String(customerEmail),
		Metadata: map[string]string{
			"user_id":         userID,
			"subscription_id": sub.ID,
			"plan_id":         string(planID),
		},
		SubscriptionData: &stripe.CheckoutSessionSubscriptionDataParams{
			Metadata: map[string]string{
				"user_id":         userID,
				"subscription_id": sub.ID,
				"plan_id":         string(planID),
			},
		},
		AllowPromotionCodes: stripe.Bool(true),
		ManagedPayments: &stripe.CheckoutSessionManagedPaymentsParams{
			Enabled: stripe.Bool(true),
		},
	}

	sess, err := checkoutsession.New(params)
	if err != nil {
		return "", fmt.Errorf("failed to create checkout session: %w", err)
	}

	slog.InfoContext(ctx, "stripe checkout created", "user_id", userID, "plan_id", planID, "stripe_session_id", sess.ID)

	return sess.URL, nil
}

func (s *StripeProvider) CustomerPortalURL(ctx context.Context, userID string) (string, error) {
	sub, err := s.subscriptionService.Subscription(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("failed to get subscription: %w", err)
	}

	if sub.ProviderCustomerID == nil || *sub.ProviderCustomerID == "" {
		return "", ErrCustomerPortalUnavailable
	}

	returnURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath)

	params := &stripe.BillingPortalSessionParams{
		Customer:  stripe.String(*sub.ProviderCustomerID),
		ReturnURL: stripe.String(returnURL),
	}
	if s.cfg.StripePortalConfigurationID != "" {
		params.Configuration = stripe.String(s.cfg.StripePortalConfigurationID)
	}

	portalSession, err := portalsession.New(params)
	if err != nil {
		return "", fmt.Errorf("failed to create customer portal session: %w", err)
	}

	slog.InfoContext(ctx, "stripe customer portal session created", "user_id", userID)

	return portalSession.URL, nil
}

func (s *StripeProvider) HandleWebhook(ctx context.Context, payload []byte, headers http.Header) error {
	signature := headers.Get("Stripe-Signature")

	// Use ConstructEventWithOptions to ignore API version mismatch
	// Stripe's API versions are backwards compatible, so this is safe
	event, err := webhook.ConstructEventWithOptions(
		payload,
		signature,
		s.cfg.StripeWebhookSecret,
		webhook.ConstructEventOptions{
			IgnoreAPIVersionMismatch: true,
		},
	)
	if err != nil {
		return fmt.Errorf("%w: verify stripe signature: %w", ErrInvalidWebhook, err)
	}

	slog.InfoContext(ctx, "stripe webhook received", "event_id", event.ID, "event_type", event.Type)

	switch event.Type {
	case "checkout.session.completed":
		return s.handleCheckoutSessionCompleted(ctx, event)
	case "customer.subscription.created":
		return s.handleSubscriptionCreated(ctx, event)
	case "customer.subscription.updated":
		return s.handleSubscriptionUpdated(ctx, event)
	case "customer.subscription.deleted":
		return s.handleSubscriptionDeleted(ctx, event)
	case "invoice.payment_succeeded":
		return s.handleInvoicePaymentSucceeded(ctx, event)
	case "invoice.payment_failed":
		return s.handleInvoicePaymentFailed(ctx, event)
	default:
		slog.WarnContext(ctx, "stripe webhook unknown event type", "event_type", event.Type)

		return nil
	}
}

func (s *StripeProvider) handleCheckoutSessionCompleted(ctx context.Context, event stripe.Event) error {
	var checkoutSession struct {
		ID             string            `json:"id"`
		CustomerID     string            `json:"customer"`
		SubscriptionID string            `json:"subscription"`
		Metadata       map[string]string `json:"metadata"`
	}

	err := json.Unmarshal(event.Data.Raw, &checkoutSession)
	if err != nil {
		return fmt.Errorf("%w: parse checkout session: %w", ErrInvalidWebhook, err)
	}

	userID := checkoutSession.Metadata["user_id"]

	subscriptionID := checkoutSession.Metadata["subscription_id"]
	if userID == "" || subscriptionID == "" {
		return fmt.Errorf("%w: checkout metadata is incomplete", ErrInvalidWebhook)
	}

	if _, err := s.subscriptionService.ByID(ctx, userID, subscriptionID); err != nil {
		if s.subscriptionService.IsNotFound(err) {
			return fmt.Errorf("%w: checkout subscription metadata does not match", ErrInvalidWebhook)
		}

		return fmt.Errorf("load checkout subscription: %w", err)
	}

	applied, err := s.subscriptionService.ReconcileProviderIdentifiers(
		ctx,
		stripeProviderEvent(event),
		subscriptionID,
		checkoutSession.CustomerID,
		checkoutSession.SubscriptionID,
	)
	if err != nil {
		return fmt.Errorf("persist checkout identifiers: %w", err)
	}

	slog.InfoContext(ctx, "stripe checkout completed",
		"user_id", userID,
		"stripe_customer_id", checkoutSession.CustomerID,
		"stripe_subscription_id", checkoutSession.SubscriptionID,
		"applied", applied,
	)

	return nil
}

func (s *StripeProvider) handleSubscriptionCreated(ctx context.Context, event stripe.Event) error {
	var subscription struct {
		ID                string `json:"id"`
		CustomerID        string `json:"customer"`
		Status            string `json:"status"`
		CurrentPeriodEnd  int64  `json:"current_period_end"`
		CancelAtPeriodEnd bool   `json:"cancel_at_period_end"`
		Items             struct {
			Data []struct {
				Price struct {
					ID         string `json:"id"`
					UnitAmount int64  `json:"unit_amount"`
					Currency   string `json:"currency"`
					Recurring  struct {
						Interval string `json:"interval"`
					} `json:"recurring"`
				} `json:"price"`
			} `json:"data"`
		} `json:"items"`
		Metadata map[string]string `json:"metadata"`
	}

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return fmt.Errorf("%w: parse subscription: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			slog.WarnContext(ctx, "stripe subscription could not be resolved, skipping creation",
				"stripe_sub_id", subscription.ID,
			)

			return nil
		}

		return err
	}

	if len(subscription.Items.Data) == 0 {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, ErrStripeSubscriptionItemsMissing)
	}

	planID := s.getLocalPlanID(subscription.Items.Data[0].Price.ID)

	status, err := s.mapStripeStatus(subscription.Status)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
	}

	amount := int(subscription.Items.Data[0].Price.UnitAmount)
	currency := subscription.Items.Data[0].Price.Currency

	interval, err := s.mapStripeInterval(subscription.Items.Data[0].Price.Recurring.Interval)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
	}

	periodEnd := timestamp.From(time.Unix(subscription.CurrentPeriodEnd, 0))
	cancelAtPeriodEnd := subscription.CancelAtPeriodEnd

	update := model.ProviderSubscriptionUpdate{
		Status:                 &status,
		ProviderCustomerID:     &subscription.CustomerID,
		ProviderSubscriptionID: &subscription.ID,
		CurrentPeriodEnd:       &periodEnd,
		CancelAtPeriodEnd:      &cancelAtPeriodEnd,
		Amount:                 &amount,
		Currency:               &currency,
		Interval:               &interval,
	}
	if planID != "" {
		update.PlanID = &planID
	}

	applied, err := s.subscriptionService.ApplyProviderEvent(
		ctx,
		stripeProviderEvent(event),
		sub.ID,
		stripeEventRankSubscriptionCreated,
		update,
	)
	if err != nil {
		return fmt.Errorf("apply stripe subscription creation: %w", err)
	}

	slog.InfoContext(ctx, "stripe subscription created",
		"user_id", sub.UserID,
		"plan_id", planID,
		"stripe_sub_id", subscription.ID,
		"applied", applied,
	)

	return nil
}

func (s *StripeProvider) handleSubscriptionUpdated(ctx context.Context, event stripe.Event) error {
	var subscription struct {
		ID                string            `json:"id"`
		CustomerID        string            `json:"customer"`
		Status            string            `json:"status"`
		CurrentPeriodEnd  int64             `json:"current_period_end"`
		CancelAtPeriodEnd bool              `json:"cancel_at_period_end"`
		Metadata          map[string]string `json:"metadata"`
		Items             struct {
			Data []struct {
				Price struct {
					ID         string `json:"id"`
					UnitAmount int64  `json:"unit_amount"`
					Currency   string `json:"currency"`
					Recurring  struct {
						Interval string `json:"interval"`
					} `json:"recurring"`
				} `json:"price"`
			} `json:"data"`
		} `json:"items"`
	}

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return fmt.Errorf("%w: parse subscription update: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			slog.WarnContext(ctx, "stripe subscription not found, skipping update", "stripe_sub_id", subscription.ID)

			return nil
		}

		return err
	}

	update := model.ProviderSubscriptionUpdate{}

	if len(subscription.Items.Data) > 0 {
		priceID := subscription.Items.Data[0].Price.ID

		planID := s.getLocalPlanID(priceID)
		if planID != "" {
			update.PlanID = &planID
		}

		amount := int(subscription.Items.Data[0].Price.UnitAmount)
		update.Amount = &amount
		currency := subscription.Items.Data[0].Price.Currency
		update.Currency = &currency

		interval, err := s.mapStripeInterval(subscription.Items.Data[0].Price.Recurring.Interval)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
		}

		update.Interval = &interval
	}

	status, err := s.mapStripeStatus(subscription.Status)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
	}

	cancelAtPeriodEnd := subscription.CancelAtPeriodEnd
	update.Status = &status
	update.ProviderCustomerID = &subscription.CustomerID
	update.ProviderSubscriptionID = &subscription.ID
	periodEnd := timestamp.From(time.Unix(subscription.CurrentPeriodEnd, 0))
	update.CurrentPeriodEnd = &periodEnd
	update.CancelAtPeriodEnd = &cancelAtPeriodEnd

	applied, err := s.subscriptionService.ApplyProviderEvent(
		ctx,
		stripeProviderEvent(event),
		sub.ID,
		stripeEventRankSubscriptionUpdated,
		update,
	)
	if err != nil {
		return fmt.Errorf("apply stripe subscription update: %w", err)
	}

	slog.InfoContext(ctx, "stripe subscription updated",
		"user_id", sub.UserID,
		"stripe_sub_id", subscription.ID,
		"status", status,
		"applied", applied,
	)

	return nil
}

func (s *StripeProvider) handleSubscriptionDeleted(ctx context.Context, event stripe.Event) error {
	var subscription struct {
		ID         string            `json:"id"`
		CustomerID string            `json:"customer"`
		Metadata   map[string]string `json:"metadata"`
	}

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return fmt.Errorf("%w: parse subscription deletion: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			slog.WarnContext(ctx, "stripe subscription not found, ignoring deletion", "stripe_sub_id", subscription.ID)

			return nil
		}

		return err
	}

	applied, err := s.subscriptionService.ApplyProviderEvent(
		ctx,
		stripeProviderEvent(event),
		sub.ID,
		stripeEventRankSubscriptionDeleted,
		model.ProviderSubscriptionUpdate{ClearProviderData: true},
	)
	if err != nil {
		return fmt.Errorf("apply stripe subscription deletion: %w", err)
	}

	slog.InfoContext(ctx, "stripe subscription deleted, downgraded to free",
		"user_id", sub.UserID,
		"stripe_sub_id", subscription.ID,
		"applied", applied,
	)

	return nil
}

func (s *StripeProvider) handleInvoicePaymentSucceeded(ctx context.Context, event stripe.Event) error {
	var invoice struct {
		SubscriptionID string `json:"subscription"`
	}

	err := json.Unmarshal(event.Data.Raw, &invoice)
	if err != nil {
		return fmt.Errorf("%w: parse successful invoice: %w", ErrInvalidWebhook, err)
	}

	if invoice.SubscriptionID == "" {
		// One-time payment, not subscription-related
		return nil
	}

	sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, invoice.SubscriptionID)
	if err != nil {
		if !s.subscriptionService.IsNotFound(err) {
			return fmt.Errorf("load invoice subscription: %w", err)
		}

		slog.WarnContext(ctx, "stripe invoice has unknown subscription, skipping", "subscription_id", invoice.SubscriptionID)

		return nil
	}

	status := model.SubscriptionStatusActive

	applied, err := s.subscriptionService.ApplyProviderEvent(
		ctx,
		stripeProviderEvent(event),
		sub.ID,
		stripeEventRankInvoiceSucceeded,
		model.ProviderSubscriptionUpdate{Status: &status},
	)
	if err != nil {
		return fmt.Errorf("apply successful stripe invoice: %w", err)
	}

	slog.InfoContext(ctx, "stripe invoice payment succeeded",
		"user_id", sub.UserID,
		"subscription_id", invoice.SubscriptionID,
		"applied", applied,
	)

	return nil
}

func (s *StripeProvider) handleInvoicePaymentFailed(ctx context.Context, event stripe.Event) error {
	var invoice struct {
		SubscriptionID string `json:"subscription"`
	}

	err := json.Unmarshal(event.Data.Raw, &invoice)
	if err != nil {
		return fmt.Errorf("%w: parse failed invoice: %w", ErrInvalidWebhook, err)
	}

	if invoice.SubscriptionID == "" {
		return nil
	}

	sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, invoice.SubscriptionID)
	if err != nil {
		if !s.subscriptionService.IsNotFound(err) {
			return fmt.Errorf("load failed invoice subscription: %w", err)
		}

		slog.WarnContext(ctx, "stripe invoice has unknown subscription, skipping", "subscription_id", invoice.SubscriptionID)

		return nil
	}

	recorded, err := s.subscriptionService.RecordProviderEvent(ctx, stripeProviderEvent(event), sub.ID)
	if err != nil {
		return fmt.Errorf("record failed stripe invoice: %w", err)
	}

	slog.WarnContext(ctx, "stripe invoice payment failed",
		"user_id", sub.UserID,
		"subscription_id", invoice.SubscriptionID,
		"recorded", recorded,
	)
	// Note: Don't automatically cancel - Stripe will retry and eventually send subscription.deleted
	return nil
}

func (s *StripeProvider) resolveSubscription(
	ctx context.Context,
	providerSubscriptionID, providerCustomerID string,
	metadata map[string]string,
) (*model.Subscription, error) {
	if providerSubscriptionID != "" {
		sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, providerSubscriptionID)
		if err == nil {
			return sub, nil
		}

		if !s.subscriptionService.IsNotFound(err) {
			return nil, fmt.Errorf("load subscription by provider subscription id: %w", err)
		}
	}

	if providerCustomerID != "" {
		sub, err := s.subscriptionService.ByProviderCustomerID(ctx, model.ProviderStripe, providerCustomerID)
		if err == nil {
			return sub, nil
		}

		if !s.subscriptionService.IsNotFound(err) {
			return nil, fmt.Errorf("load subscription by provider customer id: %w", err)
		}
	}

	userID := metadata["user_id"]

	subscriptionID := metadata["subscription_id"]
	if userID == "" || subscriptionID == "" {
		return nil, ErrStripeSubscriptionUnresolved
	}

	sub, err := s.subscriptionService.ByID(ctx, userID, subscriptionID)
	if err != nil {
		if s.subscriptionService.IsNotFound(err) {
			return nil, ErrStripeSubscriptionUnresolved
		}

		return nil, fmt.Errorf("load subscription by stripe metadata: %w", err)
	}

	return sub, nil
}

func stripeProviderEvent(event stripe.Event) model.ProviderEvent {
	return model.ProviderEvent{
		Provider:  model.ProviderStripe,
		ID:        event.ID,
		Type:      string(event.Type),
		CreatedAt: timestamp.From(time.Unix(event.Created, 0)),
	}
}

func (s *StripeProvider) getStripePriceID(planID model.SubscriptionPlanID, interval model.SubscriptionInterval) string {
	switch {
	case planID == model.SubscriptionPlanPro && interval == model.SubscriptionIntervalMonthly:
		return s.cfg.StripePriceIDProMonthly
	case planID == model.SubscriptionPlanPro && interval == model.SubscriptionIntervalYearly:
		return s.cfg.StripePriceIDProYearly
	case planID == model.SubscriptionPlanEnterprise && interval == model.SubscriptionIntervalMonthly:
		return s.cfg.StripePriceIDEnterpriseMonthly
	case planID == model.SubscriptionPlanEnterprise && interval == model.SubscriptionIntervalYearly:
		return s.cfg.StripePriceIDEnterpriseYearly
	default:
		return ""
	}
}

func (s *StripeProvider) getLocalPlanID(priceID string) model.SubscriptionPlanID {
	switch priceID {
	case s.cfg.StripePriceIDProMonthly, s.cfg.StripePriceIDProYearly:
		return model.SubscriptionPlanPro
	case s.cfg.StripePriceIDEnterpriseMonthly, s.cfg.StripePriceIDEnterpriseYearly:
		return model.SubscriptionPlanEnterprise
	default:
		return ""
	}
}

func (s *StripeProvider) mapStripeStatus(status string) (model.SubscriptionStatus, error) {
	switch status {
	case stripeSubscriptionStatusActive, stripeSubscriptionStatusTrialing:
		return model.SubscriptionStatusActive, nil
	case stripeSubscriptionStatusCanceled, stripeSubscriptionStatusIncompleteExpired, stripeSubscriptionStatusUnpaid:
		return model.SubscriptionStatusCancelled, nil
	default:
		return "", fmt.Errorf("%w: %s", errUnsupportedStripeSubscriptionStatus, status)
	}
}

func (s *StripeProvider) mapStripeInterval(interval string) (model.SubscriptionInterval, error) {
	switch interval {
	case stripePriceIntervalMonth:
		return model.SubscriptionIntervalMonthly, nil
	case stripePriceIntervalYear:
		return model.SubscriptionIntervalYearly, nil
	default:
		return "", fmt.Errorf("%w: %s", errUnsupportedStripePriceInterval, interval)
	}
}
