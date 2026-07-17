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
	errStripePriceUnrecognized             = errors.New("stripe price is not configured")
	errStripePriceIntervalMismatch         = errors.New("stripe price interval does not match configuration")
	errStripeSubscriptionItemCount         = errors.New("stripe subscription must contain exactly one item")
)

const (
	stripeEventRankInvoiceSucceeded    = 100
	stripeEventRankSubscriptionCreated = 200
	stripeEventRankSubscriptionUpdated = 300
	stripeEventRankSubscriptionDeleted = 400
)

const (
	stripeSubscriptionStatusActive            = "active"
	stripeSubscriptionStatusTrialing          = "trialing"
	stripeSubscriptionStatusCanceled          = "canceled"
	stripeSubscriptionStatusIncomplete        = "incomplete"
	stripeSubscriptionStatusIncompleteExpired = "incomplete_expired"
	stripeSubscriptionStatusPastDue           = "past_due"
	stripeSubscriptionStatusPaused            = "paused"
	stripeSubscriptionStatusUnpaid            = "unpaid"

	stripePriceIntervalMonth = "month"
	stripePriceIntervalYear  = "year"
)

type stripeSubscriptionPayload struct {
	ID                string                  `json:"id"`
	CustomerID        string                  `json:"customer"`
	Status            string                  `json:"status"`
	CurrentPeriodEnd  int64                   `json:"current_period_end"`
	CancelAtPeriodEnd bool                    `json:"cancel_at_period_end"`
	Items             stripeSubscriptionItems `json:"items"`
	Metadata          map[string]string       `json:"metadata"`
}

type stripeSubscriptionItems struct {
	Data []stripeSubscriptionItem `json:"data"`
}

type stripeSubscriptionItem struct {
	Price stripeSubscriptionPrice `json:"price"`
}

type stripeSubscriptionPrice struct {
	ID         string `json:"id"`
	UnitAmount int64  `json:"unit_amount"`
	Currency   string `json:"currency"`
	Recurring  struct {
		Interval string `json:"interval"`
	} `json:"recurring"`
}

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

	if sub.HasExistingBillingRelationship() {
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
		Customer:      stripe.String(*sub.ProviderCustomerID),
		ReturnURL:     stripe.String(returnURL),
		Configuration: stripe.String(s.cfg.StripePortalConfigurationID),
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

	eventLogger := stripeWebhookLogger(event)
	providerCreatedAt := time.Unix(event.Created, 0)
	eventLogger.InfoContext(ctx, "stripe webhook received",
		"outcome", "received",
		"delivery_delay_ms", time.Since(providerCreatedAt).Milliseconds(),
	)

	var handleErr error

	switch event.Type {
	case "checkout.session.completed":
		handleErr = s.handleCheckoutSessionCompleted(ctx, event)
	case "customer.subscription.created":
		handleErr = s.handleSubscriptionCreated(ctx, event)
	case "customer.subscription.updated":
		handleErr = s.handleSubscriptionUpdated(ctx, event)
	case "customer.subscription.deleted":
		handleErr = s.handleSubscriptionDeleted(ctx, event)
	case "invoice.payment_succeeded":
		handleErr = s.handleInvoicePaymentSucceeded(ctx, event)
	case "invoice.payment_failed":
		handleErr = s.handleInvoicePaymentFailed(ctx, event)
	default:
		eventLogger.WarnContext(ctx, "stripe webhook unknown event type", "outcome", "ignored")

		return nil
	}

	if handleErr != nil {
		eventLogger.ErrorContext(ctx, "stripe webhook processing failed", "outcome", "failed", "error", handleErr)
	}

	return handleErr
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

	stripeWebhookLogger(event).InfoContext(ctx, "stripe checkout completed",
		"user_id", userID,
		"subscription_id", subscriptionID,
		"stripe_customer_id", checkoutSession.CustomerID,
		"stripe_subscription_id", checkoutSession.SubscriptionID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return nil
}

func (s *StripeProvider) handleSubscriptionCreated(ctx context.Context, event stripe.Event) error {
	var subscription stripeSubscriptionPayload

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return fmt.Errorf("%w: parse subscription: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			stripeWebhookLogger(event).WarnContext(ctx, "stripe subscription could not be resolved, skipping creation",
				"stripe_sub_id", subscription.ID,
				"outcome", "ignored",
			)

			return nil
		}

		return err
	}

	update, err := s.stripeSubscriptionPriceUpdate(subscription.Items.Data)
	if err != nil {
		return classifyStripeSubscriptionPriceError(err)
	}

	status, err := s.mapStripeStatus(subscription.Status)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
	}

	periodEnd := timestamp.From(time.Unix(subscription.CurrentPeriodEnd, 0))
	cancelAtPeriodEnd := subscription.CancelAtPeriodEnd

	update.Status = &status
	update.ProviderCustomerID = &subscription.CustomerID
	update.ProviderSubscriptionID = &subscription.ID
	update.CurrentPeriodEnd = &periodEnd
	update.CancelAtPeriodEnd = &cancelAtPeriodEnd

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

	stripeWebhookLogger(event).InfoContext(ctx, "stripe subscription created",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"plan_id", *update.PlanID,
		"stripe_sub_id", subscription.ID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return nil
}

func (s *StripeProvider) handleSubscriptionUpdated(ctx context.Context, event stripe.Event) error {
	var subscription stripeSubscriptionPayload

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return fmt.Errorf("%w: parse subscription update: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			stripeWebhookLogger(event).WarnContext(ctx, "stripe subscription not found, skipping update",
				"stripe_sub_id", subscription.ID,
				"outcome", "ignored",
			)

			return nil
		}

		return err
	}

	update, err := s.stripeSubscriptionPriceUpdate(subscription.Items.Data)
	if err != nil {
		return classifyStripeSubscriptionPriceError(err)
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

	stripeWebhookLogger(event).InfoContext(ctx, "stripe subscription updated",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_sub_id", subscription.ID,
		"status", status,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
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
			stripeWebhookLogger(event).WarnContext(ctx, "stripe subscription not found, ignoring deletion",
				"stripe_sub_id", subscription.ID,
				"outcome", "ignored",
			)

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

	stripeWebhookLogger(event).InfoContext(ctx, "stripe subscription deleted, downgraded to free",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_sub_id", subscription.ID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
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
		stripeWebhookLogger(event).InfoContext(ctx, "stripe invoice ignored",
			"outcome", "ignored",
			"reason", "not_subscription_related",
		)

		return nil
	}

	sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, invoice.SubscriptionID)
	if err != nil {
		if !s.subscriptionService.IsNotFound(err) {
			return fmt.Errorf("load invoice subscription: %w", err)
		}

		stripeWebhookLogger(event).WarnContext(ctx, "stripe invoice has unknown subscription, skipping",
			"stripe_subscription_id", invoice.SubscriptionID,
			"outcome", "ignored",
		)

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

	stripeWebhookLogger(event).InfoContext(ctx, "stripe invoice payment succeeded",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_subscription_id", invoice.SubscriptionID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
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
		stripeWebhookLogger(event).InfoContext(ctx, "stripe invoice ignored",
			"outcome", "ignored",
			"reason", "not_subscription_related",
		)

		return nil
	}

	sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, invoice.SubscriptionID)
	if err != nil {
		if !s.subscriptionService.IsNotFound(err) {
			return fmt.Errorf("load failed invoice subscription: %w", err)
		}

		stripeWebhookLogger(event).WarnContext(ctx, "stripe invoice has unknown subscription, skipping",
			"stripe_subscription_id", invoice.SubscriptionID,
			"outcome", "ignored",
		)

		return nil
	}

	recorded, err := s.subscriptionService.RecordProviderEvent(ctx, stripeProviderEvent(event), sub.ID)
	if err != nil {
		return fmt.Errorf("record failed stripe invoice: %w", err)
	}

	stripeWebhookLogger(event).WarnContext(ctx, "stripe invoice payment failed",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_subscription_id", invoice.SubscriptionID,
		"recorded", recorded,
		"outcome", recordedWebhookOutcome(recorded),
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

func stripeWebhookLogger(event stripe.Event) *slog.Logger {
	return slog.Default().With(
		"provider", model.ProviderStripe,
		"event_id", event.ID,
		"event_type", event.Type,
		"provider_created_at", timestamp.From(time.Unix(event.Created, 0)),
	)
}

func appliedWebhookOutcome(applied bool) string {
	if applied {
		return "applied"
	}

	return "duplicate_or_stale"
}

func recordedWebhookOutcome(recorded bool) string {
	if recorded {
		return "recorded"
	}

	return "duplicate"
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

func (s *StripeProvider) mapStripeStatus(status string) (model.SubscriptionStatus, error) {
	switch status {
	case stripeSubscriptionStatusActive:
		return model.SubscriptionStatusActive, nil
	case stripeSubscriptionStatusTrialing:
		return model.SubscriptionStatusTrialing, nil
	case stripeSubscriptionStatusPastDue:
		return model.SubscriptionStatusPastDue, nil
	case stripeSubscriptionStatusIncomplete:
		return model.SubscriptionStatusIncomplete, nil
	case stripeSubscriptionStatusIncompleteExpired:
		return model.SubscriptionStatusIncompleteExpired, nil
	case stripeSubscriptionStatusPaused:
		return model.SubscriptionStatusPaused, nil
	case stripeSubscriptionStatusUnpaid:
		return model.SubscriptionStatusUnpaid, nil
	case stripeSubscriptionStatusCanceled:
		return model.SubscriptionStatusCanceled, nil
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

func (s *StripeProvider) stripeSubscriptionPriceUpdate(items []stripeSubscriptionItem) (model.ProviderSubscriptionUpdate, error) {
	switch len(items) {
	case 0:
		return model.ProviderSubscriptionUpdate{}, ErrStripeSubscriptionItemsMissing
	case 1:
		// Continue with the single subscription price represented by the local model.
	default:
		return model.ProviderSubscriptionUpdate{}, fmt.Errorf("%w: got %d", errStripeSubscriptionItemCount, len(items))
	}

	price := items[0].Price

	planID, interval, err := s.resolveStripePrice(price.ID, price.Recurring.Interval)
	if err != nil {
		return model.ProviderSubscriptionUpdate{}, err
	}

	amount := int(price.UnitAmount)
	currency := price.Currency

	return model.ProviderSubscriptionUpdate{
		PlanID:   &planID,
		Amount:   &amount,
		Currency: &currency,
		Interval: &interval,
	}, nil
}

func (s *StripeProvider) resolveStripePrice(
	priceID, providerInterval string,
) (model.SubscriptionPlanID, model.SubscriptionInterval, error) {
	if priceID == "" {
		return "", "", fmt.Errorf("%w: empty price ID", errStripePriceUnrecognized)
	}

	var (
		planID           model.SubscriptionPlanID
		expectedInterval model.SubscriptionInterval
	)

	switch priceID {
	case s.cfg.StripePriceIDProMonthly:
		planID = model.SubscriptionPlanPro
		expectedInterval = model.SubscriptionIntervalMonthly
	case s.cfg.StripePriceIDProYearly:
		planID = model.SubscriptionPlanPro
		expectedInterval = model.SubscriptionIntervalYearly
	case s.cfg.StripePriceIDEnterpriseMonthly:
		planID = model.SubscriptionPlanEnterprise
		expectedInterval = model.SubscriptionIntervalMonthly
	case s.cfg.StripePriceIDEnterpriseYearly:
		planID = model.SubscriptionPlanEnterprise
		expectedInterval = model.SubscriptionIntervalYearly
	default:
		return "", "", fmt.Errorf("%w: %s", errStripePriceUnrecognized, priceID)
	}

	interval, err := s.mapStripeInterval(providerInterval)
	if err != nil {
		return "", "", err
	}

	if interval != expectedInterval {
		return "", "", fmt.Errorf(
			"%w: price %s is configured as %s but Stripe sent %s",
			errStripePriceIntervalMismatch,
			priceID,
			expectedInterval,
			interval,
		)
	}

	return planID, interval, nil
}

func classifyStripeSubscriptionPriceError(err error) error {
	if errors.Is(err, ErrStripeSubscriptionItemsMissing) ||
		errors.Is(err, errUnsupportedStripePriceInterval) {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
	}

	return err
}
