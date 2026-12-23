package payment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/stripe/stripe-go/v85"
	portalsession "github.com/stripe/stripe-go/v85/billingportal/session"
	checkoutsession "github.com/stripe/stripe-go/v85/checkout/session"
	"github.com/stripe/stripe-go/v85/webhook"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/metrics"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// stripeTimeout is the Stripe package's own default.
const stripeTimeout = 80 * time.Second

type StripeProvider struct {
	cfg                 *config.Config
	subscriptionService subscriptionService
	checkoutService     checkoutService
}

var _ Provider = (*StripeProvider)(nil)

type subscriptionService interface {
	Subscription(ctx context.Context, userID string) (*model.Subscription, error)
	ByID(ctx context.Context, userID, subscriptionID string) (*model.Subscription, error)
	ByProviderSubscriptionID(ctx context.Context, provider model.SubscriptionProvider, providerSubID string) (*model.Subscription, error)
	ByProviderCustomerID(ctx context.Context, provider model.SubscriptionProvider, providerCustomerID string) (*model.Subscription, error)
	IsNotFound(err error) bool
	RecordProviderEvent(ctx context.Context, event model.ProviderEvent, subscriptionID string) (bool, error)
	ApplyProviderEvent(ctx context.Context, event model.ProviderEvent, subscriptionID string, rank int, update model.ProviderSubscriptionUpdate) (bool, error)
}

type checkoutService interface {
	ReserveCheckout(ctx context.Context, userID string, request service.CheckoutReservationRequest) (*model.CheckoutReservation, error)
	FinalizeCheckout(ctx context.Context, reservationID, providerSessionID, checkoutURL string) (*model.CheckoutReservation, error)
	ConfirmCheckoutExpired(ctx context.Context, reservationID, providerSessionID string) (bool, error)
	CompleteCheckout(ctx context.Context, event model.ProviderEvent, completion service.CheckoutCompletion) (bool, error)
	ExpireCheckout(ctx context.Context, event model.ProviderEvent, expiration service.CheckoutExpiration) (bool, error)
}

var (
	_ subscriptionService = (*service.SubscriptionService)(nil)
	_ checkoutService     = (*service.SubscriptionService)(nil)
)

var (
	ErrStripePriceNotConfigured       = errors.New("stripe price not configured")
	ErrStripeSubscriptionItemsMissing = errors.New("stripe subscription has no items")
	ErrStripeSubscriptionUnresolved   = errors.New("stripe subscription could not be resolved")

	errUnsupportedStripeSubscriptionStatus = errors.New("unsupported stripe subscription status")
	errUnsupportedStripePriceInterval      = errors.New("unsupported stripe price interval")
	errStripePriceUnrecognized             = errors.New("stripe price is not configured")
	errStripePriceIntervalMismatch         = errors.New("stripe price interval does not match configuration")
	errStripeSubscriptionItemCount         = errors.New("stripe subscription must contain exactly one item")
	errUnsupportedStripeCheckoutStatus     = errors.New("unsupported stripe checkout status")
)

const (
	stripeEventRankCheckoutCompleted   = 50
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

	stripeCheckoutLifetime = 30 * time.Minute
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

// What became of a webhook, on its span and in the metric. A line's own outcome
// uses the same words.
const (
	webhookIgnored  = "ignored"
	webhookFailed   = "failed"
	webhookRejected = "rejected"

	// unverifiedEvent is the type counted for a webhook that was not accepted.
	unverifiedEvent = "unverified"
)

func NewStripeProvider(
	cfg *config.Config,
	subscriptionService subscriptionService,
	checkoutService checkoutService,
) *StripeProvider {
	// Set Stripe API key
	stripe.Key = cfg.StripeSecretKey
	// The Stripe package's own default client, with its calls traced, and its own
	// default backend, with its messages sent through slog.
	client := &http.Client{
		Timeout:   stripeTimeout,
		Transport: telemetry.ExternalHTTPTransport(nil),
	}
	stripe.SetHTTPClient(client)
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		HTTPClient:    client,
		LeveledLogger: stripeLogger{},
	}))

	slog.Info("stripe provider initialized", "app_env", cfg.AppEnv)

	return &StripeProvider{
		cfg:                 cfg,
		subscriptionService: subscriptionService,
		checkoutService:     checkoutService,
	}
}

func (s *StripeProvider) Name() string {
	return string(model.ProviderStripe)
}

func (s *StripeProvider) CreateCheckoutURL(ctx context.Context, userID string, planID model.SubscriptionPlanID, interval model.SubscriptionInterval, customerEmail string) (string, error) {
	priceID := s.getStripePriceID(planID, interval)
	if priceID == "" {
		return "", fmt.Errorf("%w: %s (%s)", ErrStripePriceNotConfigured, planID, interval)
	}

	successURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath) + "?session_id={CHECKOUT_SESSION_ID}"
	cancelURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath)

	reservation, err := s.checkoutService.ReserveCheckout(ctx, userID, service.CheckoutReservationRequest{
		Provider:        model.ProviderStripe,
		PlanID:          planID,
		Interval:        interval,
		ProviderPriceID: priceID,
		CustomerEmail:   customerEmail,
		SuccessURL:      successURL,
		CancelURL:       cancelURL,
		ExpiresAt:       timestamp.Now().Add(stripeCheckoutLifetime),
	})
	switch {
	case errors.Is(err, service.ErrActiveSubscription):
		return "", ErrActiveSubscription
	case errors.Is(err, service.ErrCheckoutPending):
		return "", ErrCheckoutPending
	case err != nil:
		return "", fmt.Errorf("reserve checkout: %w", err)
	}

	if reservation.CheckoutURL != nil && reservation.ProviderSessionID != nil {
		if reservation.ExpiresAt.After(time.Now()) {
			decision.Record(ctx, decision.New(decision.RequestRepeated, "checkout_reused",
				decision.ID("reservation_id", reservation.ID), decision.Seconds("age_s", time.Since(reservation.CreatedAt.Time))))

			return *reservation.CheckoutURL, nil
		}

		return s.recoverExpiredCheckout(ctx, userID, planID, interval, customerEmail, reservation)
	}

	return s.createReservedCheckout(ctx, userID, reservation)
}

//nolint:funcorder // Checkout lifecycle helpers stay adjacent to CreateCheckoutURL.
func (s *StripeProvider) createReservedCheckout(
	ctx context.Context,
	userID string,
	reservation *model.CheckoutReservation,
) (string, error) {
	params := &stripe.CheckoutSessionParams{
		Context:    ctx,
		Mode:       stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		SuccessURL: stripe.String(reservation.SuccessURL),
		CancelURL:  stripe.String(reservation.CancelURL),
		ExpiresAt:  new(reservation.ExpiresAt.Unix()),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				Price:    stripe.String(reservation.ProviderPriceID),
				Quantity: stripe.Int64(1),
			},
		},
		CustomerEmail: stripe.String(reservation.CustomerEmail),
		Metadata: map[string]string{
			"reservation_id":  reservation.ID,
			"user_id":         userID,
			"subscription_id": reservation.SubscriptionID,
			"plan_id":         string(reservation.PlanID),
		},
		SubscriptionData: &stripe.CheckoutSessionSubscriptionDataParams{
			Metadata: map[string]string{
				"reservation_id":  reservation.ID,
				"user_id":         userID,
				"subscription_id": reservation.SubscriptionID,
				"plan_id":         string(reservation.PlanID),
			},
		},
		AllowPromotionCodes: new(true),
	}
	params.SetIdempotencyKey("checkout_session:" + reservation.ID)

	sess, err := checkoutsession.New(params)
	if err != nil {
		return "", fmt.Errorf("failed to create checkout session: %w", err)
	}

	finalized, err := s.checkoutService.FinalizeCheckout(ctx, reservation.ID, sess.ID, sess.URL)
	if err != nil {
		return "", fmt.Errorf("persist checkout session: %w", err)
	}

	slog.InfoContext(ctx, "stripe checkout created",
		"user_id", userID,
		"plan_id", reservation.PlanID,
		"reservation_id", reservation.ID,
		"stripe_session_id", sess.ID,
	)

	return *finalized.CheckoutURL, nil
}

//nolint:funcorder // Checkout lifecycle helpers stay adjacent to CreateCheckoutURL.
func (s *StripeProvider) recoverExpiredCheckout(
	ctx context.Context,
	userID string,
	planID model.SubscriptionPlanID,
	interval model.SubscriptionInterval,
	customerEmail string,
	reservation *model.CheckoutReservation,
) (string, error) {
	params := &stripe.CheckoutSessionParams{Context: ctx}

	sess, err := checkoutsession.Get(*reservation.ProviderSessionID, params)
	if err != nil {
		return "", fmt.Errorf("retrieve expired checkout session: %w", err)
	}

	switch sess.Status {
	case stripe.CheckoutSessionStatusOpen:
		decision.Record(ctx, decision.New(decision.RequestRepeated, "expired_checkout_still_open", decision.ID("reservation_id", reservation.ID)))

		return *reservation.CheckoutURL, nil
	case stripe.CheckoutSessionStatusComplete:
		decision.Record(ctx, decision.New(decision.Blocked, "paid_waiting_for_webhook", decision.ID("reservation_id", reservation.ID)))

		return "", ErrCheckoutPending
	case stripe.CheckoutSessionStatusExpired:
		if _, err := s.checkoutService.ConfirmCheckoutExpired(
			ctx,
			reservation.ID,
			*reservation.ProviderSessionID,
		); err != nil {
			return "", fmt.Errorf("confirm expired checkout: %w", err)
		}

		priceID := s.getStripePriceID(planID, interval)
		successURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath) + "?session_id={CHECKOUT_SESSION_ID}"
		cancelURL := s.cfg.FrontendURLFor(s.cfg.FrontendBillingPath)

		replacement, err := s.checkoutService.ReserveCheckout(ctx, userID, service.CheckoutReservationRequest{
			Provider:        model.ProviderStripe,
			PlanID:          planID,
			Interval:        interval,
			ProviderPriceID: priceID,
			CustomerEmail:   customerEmail,
			SuccessURL:      successURL,
			CancelURL:       cancelURL,
			ExpiresAt:       timestamp.Now().Add(stripeCheckoutLifetime),
		})
		if err != nil {
			return "", fmt.Errorf("replace expired checkout: %w", err)
		}

		decision.Record(ctx, decision.New(decision.RequestRepeated, "expired_checkout_replaced",
			decision.ID("reservation_id", reservation.ID), decision.ID("new_reservation_id", replacement.ID)))

		return s.createReservedCheckout(ctx, userID, replacement)
	default:
		return "", fmt.Errorf("%w: %s", errUnsupportedStripeCheckoutStatus, sess.Status)
	}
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
		Context:       ctx,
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
		decision.Record(ctx, webhookRefusal(err))
		metrics.WebhookReceived(ctx, s.Name(), unverifiedEvent, webhookRejected)

		refusal := ErrInvalidWebhook
		if isStripeSignatureError(err) {
			refusal = ErrWebhookSignature
		}

		return fmt.Errorf("%w: verify stripe signature: %w", refusal, err)
	}

	// Signed by Stripe, so its own words from here on.
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.String("payment.event_id", event.ID), attribute.String("payment.event_type", string(event.Type)))
	ctx = decision.With(ctx, decision.ID("event_id", event.ID), decision.ID("event_type", string(event.Type)))

	eventLogger := stripeWebhookLogger(event)
	providerCreatedAt := time.Unix(event.Created, 0)
	eventLogger.InfoContext(ctx, "stripe webhook received",
		"outcome", "received",
		"delivery_delay_ms", time.Since(providerCreatedAt).Milliseconds(),
	)

	outcome, handled, handleErr := s.handleEvent(ctx, event)
	if !handled {
		eventLogger.WarnContext(ctx, "stripe webhook unknown event type", "outcome", webhookIgnored)
		decision.Record(ctx, decision.New(decision.EventIgnored, "event_type_unknown").LoggedElsewhere())
	}

	if handleErr != nil {
		outcome = webhookFailed

		eventLogger.ErrorContext(ctx, "stripe webhook processing failed", "outcome", webhookFailed, "error", logtext.Clean(handleErr))
	}

	span.SetAttributes(attribute.String("payment.outcome", outcome))
	metrics.WebhookReceived(ctx, s.Name(), eventTypeLabel(event, handled), outcome)

	return handleErr
}

// handleEvent applies one verified event and says what became of it. handled is
// false for a type the app does not know.
func (s *StripeProvider) handleEvent(ctx context.Context, event stripe.Event) (outcome string, handled bool, err error) {
	switch event.Type {
	case "checkout.session.completed":
		outcome, err = s.handleCheckoutSessionCompleted(ctx, event)
	case "checkout.session.expired":
		outcome, err = s.handleCheckoutSessionExpired(ctx, event)
	case "customer.subscription.created":
		outcome, err = s.handleSubscriptionCreated(ctx, event)
	case "customer.subscription.updated":
		outcome, err = s.handleSubscriptionUpdated(ctx, event)
	case "customer.subscription.deleted":
		outcome, err = s.handleSubscriptionDeleted(ctx, event)
	case "invoice.payment_succeeded":
		outcome, err = s.handleInvoicePaymentSucceeded(ctx, event)
	case "invoice.payment_failed":
		outcome, err = s.handleInvoicePaymentFailed(ctx, event)
	default:
		return webhookIgnored, false, nil
	}

	return outcome, true, err
}

// eventTypeLabel is the event's type as a metric label: one of those handleEvent
// knows, else "other".
func eventTypeLabel(event stripe.Event, handled bool) string {
	if handled {
		return string(event.Type)
	}

	return "other"
}

// webhookRefusal says why a webhook was not accepted. Its content is not to be
// believed, so none of it is recorded.
func webhookRefusal(err error) decision.Note {
	switch {
	case errors.Is(err, webhook.ErrNotSigned):
		return decision.New(decision.EventIgnored, "signature_missing")
	case errors.Is(err, webhook.ErrInvalidHeader):
		return decision.New(decision.EventIgnored, "signature_malformed")
	case errors.Is(err, webhook.ErrTooOld):
		return decision.New(decision.EventIgnored, "signature_too_old")
	case errors.Is(err, webhook.ErrNoValidSignature):
		return decision.New(decision.EventIgnored, "signature_mismatch")
	default:
		return decision.New(decision.EventIgnored, "payload_not_an_event")
	}
}

// isStripeSignatureError tells a missing, wrong or too old signature from a
// signed payload that is not an event.
func isStripeSignatureError(err error) bool {
	return errors.Is(err, webhook.ErrNotSigned) || errors.Is(err, webhook.ErrInvalidHeader) ||
		errors.Is(err, webhook.ErrNoValidSignature) || errors.Is(err, webhook.ErrTooOld)
}

func (s *StripeProvider) handleCheckoutSessionCompleted(ctx context.Context, event stripe.Event) (string, error) {
	var checkoutSession struct {
		ID             string            `json:"id"`
		CustomerID     string            `json:"customer"`
		SubscriptionID string            `json:"subscription"`
		Metadata       map[string]string `json:"metadata"`
	}

	err := json.Unmarshal(event.Data.Raw, &checkoutSession)
	if err != nil {
		return "", fmt.Errorf("%w: parse checkout session: %w", ErrInvalidWebhook, err)
	}

	userID := checkoutSession.Metadata["user_id"]
	reservationID := checkoutSession.Metadata["reservation_id"]
	subscriptionID := checkoutSession.Metadata["subscription_id"]

	planID := model.SubscriptionPlanID(checkoutSession.Metadata["plan_id"])
	if reservationID == "" || userID == "" || subscriptionID == "" || planID == "" ||
		checkoutSession.ID == "" {
		return "", fmt.Errorf("%w: checkout metadata is incomplete", ErrInvalidWebhook)
	}

	applied, err := s.checkoutService.CompleteCheckout(
		ctx,
		stripeProviderEvent(event),
		service.CheckoutCompletion{
			ReservationID:          reservationID,
			UserID:                 userID,
			SubscriptionID:         subscriptionID,
			PlanID:                 planID,
			Rank:                   stripeEventRankCheckoutCompleted,
			ProviderSessionID:      checkoutSession.ID,
			ProviderCustomerID:     checkoutSession.CustomerID,
			ProviderSubscriptionID: checkoutSession.SubscriptionID,
		},
	)
	if err != nil {
		if errors.Is(err, service.ErrInvalidCheckoutReservation) {
			return "", fmt.Errorf("%w: checkout reservation metadata does not match", ErrInvalidWebhook)
		}

		return "", fmt.Errorf("persist checkout identifiers: %w", err)
	}

	stripeWebhookLogger(event).InfoContext(ctx, "stripe checkout completed",
		"user_id", userID,
		"subscription_id", subscriptionID,
		"stripe_customer_id", checkoutSession.CustomerID,
		"stripe_subscription_id", checkoutSession.SubscriptionID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return appliedWebhookOutcome(applied), nil
}

func (s *StripeProvider) handleCheckoutSessionExpired(ctx context.Context, event stripe.Event) (string, error) {
	var checkoutSession struct {
		ID       string            `json:"id"`
		Metadata map[string]string `json:"metadata"`
	}

	if err := json.Unmarshal(event.Data.Raw, &checkoutSession); err != nil {
		return "", fmt.Errorf("%w: parse expired checkout session: %w", ErrInvalidWebhook, err)
	}

	expiration := service.CheckoutExpiration{
		ReservationID:     checkoutSession.Metadata["reservation_id"],
		UserID:            checkoutSession.Metadata["user_id"],
		SubscriptionID:    checkoutSession.Metadata["subscription_id"],
		PlanID:            model.SubscriptionPlanID(checkoutSession.Metadata["plan_id"]),
		ProviderSessionID: checkoutSession.ID,
	}
	if expiration.ReservationID == "" || expiration.UserID == "" ||
		expiration.SubscriptionID == "" || expiration.PlanID == "" ||
		expiration.ProviderSessionID == "" {
		return "", fmt.Errorf("%w: expired checkout metadata is incomplete", ErrInvalidWebhook)
	}

	applied, err := s.checkoutService.ExpireCheckout(ctx, stripeProviderEvent(event), expiration)
	if err != nil {
		if errors.Is(err, service.ErrInvalidCheckoutReservation) {
			return "", fmt.Errorf("%w: expired checkout reservation metadata does not match", ErrInvalidWebhook)
		}

		return "", fmt.Errorf("expire checkout reservation: %w", err)
	}

	stripeWebhookLogger(event).InfoContext(ctx, "stripe checkout expired",
		"user_id", expiration.UserID,
		"subscription_id", expiration.SubscriptionID,
		"reservation_id", expiration.ReservationID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return appliedWebhookOutcome(applied), nil
}

func (s *StripeProvider) handleSubscriptionCreated(ctx context.Context, event stripe.Event) (string, error) {
	var subscription stripeSubscriptionPayload

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return "", fmt.Errorf("%w: parse subscription: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			stripeWebhookLogger(event).WarnContext(ctx, "stripe subscription could not be resolved, skipping creation",
				"stripe_sub_id", subscription.ID,
				"outcome", webhookIgnored,
			)
			recordUnknownSubscription(ctx, subscription.ID)

			return webhookIgnored, nil
		}

		return "", err
	}

	update, err := s.stripeSubscriptionPriceUpdate(subscription.Items.Data)
	if err != nil {
		return "", classifyStripeSubscriptionPriceError(err)
	}

	status, err := s.mapStripeStatus(subscription.Status)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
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
		return "", fmt.Errorf("apply stripe subscription creation: %w", err)
	}

	stripeWebhookLogger(event).InfoContext(ctx, "stripe subscription created",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"plan_id", *update.PlanID,
		"stripe_sub_id", subscription.ID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return appliedWebhookOutcome(applied), nil
}

func (s *StripeProvider) handleSubscriptionUpdated(ctx context.Context, event stripe.Event) (string, error) {
	var subscription stripeSubscriptionPayload

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return "", fmt.Errorf("%w: parse subscription update: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			stripeWebhookLogger(event).WarnContext(ctx, "stripe subscription not found, skipping update",
				"stripe_sub_id", subscription.ID,
				"outcome", webhookIgnored,
			)
			recordUnknownSubscription(ctx, subscription.ID)

			return webhookIgnored, nil
		}

		return "", err
	}

	update, err := s.stripeSubscriptionPriceUpdate(subscription.Items.Data)
	if err != nil {
		return "", classifyStripeSubscriptionPriceError(err)
	}

	status, err := s.mapStripeStatus(subscription.Status)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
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
		return "", fmt.Errorf("apply stripe subscription update: %w", err)
	}

	stripeWebhookLogger(event).InfoContext(ctx, "stripe subscription updated",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_sub_id", subscription.ID,
		"status", status,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return appliedWebhookOutcome(applied), nil
}

func (s *StripeProvider) handleSubscriptionDeleted(ctx context.Context, event stripe.Event) (string, error) {
	var subscription struct {
		ID         string            `json:"id"`
		CustomerID string            `json:"customer"`
		Metadata   map[string]string `json:"metadata"`
	}

	err := json.Unmarshal(event.Data.Raw, &subscription)
	if err != nil {
		return "", fmt.Errorf("%w: parse subscription deletion: %w", ErrInvalidWebhook, err)
	}

	sub, err := s.resolveSubscription(ctx, subscription.ID, subscription.CustomerID, subscription.Metadata)
	if err != nil {
		if errors.Is(err, ErrStripeSubscriptionUnresolved) {
			stripeWebhookLogger(event).WarnContext(ctx, "stripe subscription not found, ignoring deletion",
				"stripe_sub_id", subscription.ID,
				"outcome", webhookIgnored,
			)
			recordUnknownSubscription(ctx, subscription.ID)

			return webhookIgnored, nil
		}

		return "", err
	}

	applied, err := s.subscriptionService.ApplyProviderEvent(
		ctx,
		stripeProviderEvent(event),
		sub.ID,
		stripeEventRankSubscriptionDeleted,
		model.ProviderSubscriptionUpdate{ClearProviderData: true},
	)
	if err != nil {
		return "", fmt.Errorf("apply stripe subscription deletion: %w", err)
	}

	stripeWebhookLogger(event).InfoContext(ctx, "stripe subscription deleted, downgraded to free",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_sub_id", subscription.ID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return appliedWebhookOutcome(applied), nil
}

func (s *StripeProvider) handleInvoicePaymentSucceeded(ctx context.Context, event stripe.Event) (string, error) {
	var invoice struct {
		SubscriptionID string `json:"subscription"`
	}

	err := json.Unmarshal(event.Data.Raw, &invoice)
	if err != nil {
		return "", fmt.Errorf("%w: parse successful invoice: %w", ErrInvalidWebhook, err)
	}

	if invoice.SubscriptionID == "" {
		// One-time payment, not subscription-related
		stripeWebhookLogger(event).InfoContext(ctx, "stripe invoice ignored",
			"outcome", webhookIgnored,
			"reason", "not_subscription_related",
		)
		decision.Record(ctx, decision.New(decision.EventIgnored, "not_about_a_subscription").LoggedElsewhere())

		return webhookIgnored, nil
	}

	sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, invoice.SubscriptionID)
	if err != nil {
		if !s.subscriptionService.IsNotFound(err) {
			return "", fmt.Errorf("load invoice subscription: %w", err)
		}

		stripeWebhookLogger(event).WarnContext(ctx, "stripe invoice has unknown subscription, skipping",
			"stripe_subscription_id", invoice.SubscriptionID,
			"outcome", webhookIgnored,
		)
		recordUnknownSubscription(ctx, invoice.SubscriptionID)

		return webhookIgnored, nil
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
		return "", fmt.Errorf("apply successful stripe invoice: %w", err)
	}

	stripeWebhookLogger(event).InfoContext(ctx, "stripe invoice payment succeeded",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_subscription_id", invoice.SubscriptionID,
		"applied", applied,
		"outcome", appliedWebhookOutcome(applied),
	)

	return appliedWebhookOutcome(applied), nil
}

func (s *StripeProvider) handleInvoicePaymentFailed(ctx context.Context, event stripe.Event) (string, error) {
	var invoice struct {
		SubscriptionID string `json:"subscription"`
	}

	err := json.Unmarshal(event.Data.Raw, &invoice)
	if err != nil {
		return "", fmt.Errorf("%w: parse failed invoice: %w", ErrInvalidWebhook, err)
	}

	if invoice.SubscriptionID == "" {
		stripeWebhookLogger(event).InfoContext(ctx, "stripe invoice ignored",
			"outcome", webhookIgnored,
			"reason", "not_subscription_related",
		)
		decision.Record(ctx, decision.New(decision.EventIgnored, "not_about_a_subscription").LoggedElsewhere())

		return webhookIgnored, nil
	}

	sub, err := s.subscriptionService.ByProviderSubscriptionID(ctx, model.ProviderStripe, invoice.SubscriptionID)
	if err != nil {
		if !s.subscriptionService.IsNotFound(err) {
			return "", fmt.Errorf("load failed invoice subscription: %w", err)
		}

		stripeWebhookLogger(event).WarnContext(ctx, "stripe invoice has unknown subscription, skipping",
			"stripe_subscription_id", invoice.SubscriptionID,
			"outcome", webhookIgnored,
		)
		recordUnknownSubscription(ctx, invoice.SubscriptionID)

		return webhookIgnored, nil
	}

	recorded, err := s.subscriptionService.RecordProviderEvent(ctx, stripeProviderEvent(event), sub.ID)
	if err != nil {
		return "", fmt.Errorf("record failed stripe invoice: %w", err)
	}

	stripeWebhookLogger(event).WarnContext(ctx, "stripe invoice payment failed",
		"user_id", sub.UserID,
		"subscription_id", sub.ID,
		"stripe_subscription_id", invoice.SubscriptionID,
		"recorded", recorded,
		"outcome", recordedWebhookOutcome(recorded),
	)
	// Note: Don't automatically cancel - Stripe will retry and eventually send subscription.deleted
	return recordedWebhookOutcome(recorded), nil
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
			decision.Record(ctx, decision.New(decision.FallbackUsed, "subscription_matched_by_customer", decision.ID("subscription_id", sub.ID)))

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

	decision.Record(ctx, decision.New(decision.FallbackUsed, "subscription_matched_by_metadata", decision.ID("subscription_id", sub.ID)))

	return sub, nil
}

// recordUnknownSubscription records that Stripe named a subscription the app does
// not have. The event's own line says so too.
func recordUnknownSubscription(ctx context.Context, providerSubscriptionID string) {
	decision.Record(ctx, decision.New(decision.EventIgnored, "subscription_unknown",
		decision.ID("stripe_subscription_id", providerSubscriptionID)).LoggedElsewhere())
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

	switch {
	case stripePriceIDConfigured(
		priceID,
		s.cfg.StripePriceIDProMonthly,
		s.cfg.StripeHistoricalPriceIDsProMonthly,
	):
		planID = model.SubscriptionPlanPro
		expectedInterval = model.SubscriptionIntervalMonthly
	case stripePriceIDConfigured(
		priceID,
		s.cfg.StripePriceIDProYearly,
		s.cfg.StripeHistoricalPriceIDsProYearly,
	):
		planID = model.SubscriptionPlanPro
		expectedInterval = model.SubscriptionIntervalYearly
	case stripePriceIDConfigured(
		priceID,
		s.cfg.StripePriceIDEnterpriseMonthly,
		s.cfg.StripeHistoricalPriceIDsEnterpriseMonthly,
	):
		planID = model.SubscriptionPlanEnterprise
		expectedInterval = model.SubscriptionIntervalMonthly
	case stripePriceIDConfigured(
		priceID,
		s.cfg.StripePriceIDEnterpriseYearly,
		s.cfg.StripeHistoricalPriceIDsEnterpriseYearly,
	):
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

func stripePriceIDConfigured(priceID, current string, historical []string) bool {
	if priceID == "" {
		return false
	}

	if priceID == current {
		return true
	}

	return slices.Contains(historical, priceID)
}

func classifyStripeSubscriptionPriceError(err error) error {
	if errors.Is(err, ErrStripeSubscriptionItemsMissing) ||
		errors.Is(err, errUnsupportedStripePriceInterval) {
		return fmt.Errorf("%w: %w", ErrInvalidWebhook, err)
	}

	return err
}
