package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/service/payment"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const paymentWebhookBodyLimit = 1 << 20

type BillingHandler struct {
	subscriptionService subscriptionReader
	userService         userReader
	paymentService      billingPaymentService
	billingEnabled      bool
}

type billingPaymentService interface {
	DefaultName() string
	CreateCheckoutURL(ctx context.Context, providerName, userID string, planID model.SubscriptionPlanID, interval model.SubscriptionInterval, customerEmail string) (string, error)
	CustomerPortalURL(ctx context.Context, providerName, userID string) (string, error)
	HandleWebhook(ctx context.Context, providerName string, payload []byte, headers http.Header) error
}

var _ billingPaymentService = (*payment.Registry)(nil)

func NewBillingHandler(subscriptionService subscriptionReader, userService userReader, paymentService billingPaymentService, billingEnabled bool) *BillingHandler {
	return &BillingHandler{
		subscriptionService: subscriptionService,
		userService:         userService,
		paymentService:      paymentService,
		billingEnabled:      billingEnabled,
	}
}

type apiCreateCheckoutRequest struct {
	PlanID   string `json:"plan_id"            validate:"required,oneof=pro enterprise"`
	Interval string `default:"monthly"         json:"interval"                          validate:"omitempty,oneof=monthly yearly"`
	Provider string `json:"provider,omitempty"`
}

type URLResponse struct {
	URL string `json:"url"`
}

type WebhookResponse struct {
	Received bool `json:"received"`
}

// APISubscription returns the current user's billing state.
//
//	@Summary		Get billing subscription
//	@Description	Returns the authenticated user's current subscription and entitlements.
//	@Tags			billing
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Success		200	{object}	model.BillingSubscriptionResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/v1/billing/subscription [get]
func (h *BillingHandler) APISubscription(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load billing subscription: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, model.BillingSubscriptionResponse{
		Subscription: subscription,
		Entitlements: newSessionEntitlements(subscription),
	})

	return nil
}

// APICreateCheckout creates a payment-provider checkout session.
//
//	@Summary		Create checkout session
//	@Description	Durably reserves a checkout session with the selected payment provider and returns its URL. Identical pending requests reuse the URL. Requires a browser session whose row still exists, because the Stripe session outlives the access token: a revoked or expired session returns 401 unauthorized and clears both auth cookies.
//	@Tags			billing
//	@Produce		json
//	@Param			request	body	apiCreateCheckoutRequest	true	"Checkout request"
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	URLResponse
//	@Failure		400	{object}	api.Problem
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		409	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Failure		503	{object}	api.Problem
//	@Router			/v1/billing/checkout [post]
func (h *BillingHandler) APICreateCheckout(w http.ResponseWriter, r *http.Request) error {
	if !h.billingEnabled {
		return billingUnavailableError()
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	var body apiCreateCheckoutRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	interval := body.Interval
	if interval == "" {
		interval = string(model.SubscriptionIntervalMonthly)
		body.Interval = interval
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load checkout subscription: %w", err)
	}

	if subscription.HasExistingBillingRelationship() {
		return api.Error( //nolint:wrapcheck
			http.StatusConflict,
			"active_subscription",
			"Active subscription",
			"Manage your existing subscription from the billing portal.",
		)
	}

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load checkout user: %w", err)
	}

	providerName := body.Provider
	if providerName == "" {
		providerName = h.paymentService.DefaultName()
	}

	checkoutURL, err := h.paymentService.CreateCheckoutURL(r.Context(), providerName, userID, model.SubscriptionPlanID(body.PlanID), model.SubscriptionInterval(interval), user.Email)
	if err != nil {
		switch {
		case errors.Is(err, payment.ErrProviderNotFound):
			return api.Validation(map[string]string{"provider": "unsupported payment provider"}) //nolint:wrapcheck
		case errors.Is(err, payment.ErrProviderNotConfigured):
			return api.Error( //nolint:wrapcheck
				http.StatusServiceUnavailable,
				"billing_unavailable",
				"Billing unavailable",
				"Billing is not configured in this environment.",
			)
		case errors.Is(err, payment.ErrActiveSubscription):
			return api.Error( //nolint:wrapcheck
				http.StatusConflict,
				"active_subscription",
				"Active subscription",
				"Manage your existing subscription from the billing portal.",
			)
		case errors.Is(err, payment.ErrCheckoutPending):
			return api.Error( //nolint:wrapcheck
				http.StatusConflict,
				"checkout_pending",
				"Checkout pending",
				"Complete or expire the existing Checkout session before choosing another plan.",
			)
		}

		return fmt.Errorf("create checkout url: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, URLResponse{URL: checkoutURL})

	return nil
}

// APICustomerPortal creates the current subscription provider's customer portal session.
//
//	@Summary		Create customer portal session
//	@Description	Creates a customer portal session using the provider associated with the current subscription. Requires a browser session whose row still exists, because the Stripe session outlives the access token: a revoked or expired session returns 401 unauthorized and clears both auth cookies.
//	@Tags			billing
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Success		200	{object}	URLResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Failure		503	{object}	api.Problem
//	@Router			/v1/billing/portal [post]
func (h *BillingHandler) APICustomerPortal(w http.ResponseWriter, r *http.Request) error {
	if !h.billingEnabled {
		return billingUnavailableError()
	}

	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load portal subscription: %w", err)
	}

	if subscription.Provider == model.ProviderNone {
		return api.Error(http.StatusUnprocessableEntity, //nolint:wrapcheck
			"billing_portal_unavailable",
			"Billing portal unavailable",
			"A billing portal is only available after a paid checkout has created a provider customer.",
		)
	}

	portalURL, err := h.paymentService.CustomerPortalURL(r.Context(), string(subscription.Provider), userID)
	if err != nil {
		switch {
		case errors.Is(err, payment.ErrCustomerPortalUnavailable):
			return api.Error(http.StatusUnprocessableEntity, //nolint:wrapcheck
				"billing_portal_unavailable",
				"Billing portal unavailable",
				"A billing portal is only available after a paid checkout has created a provider customer.",
			)
		case errors.Is(err, payment.ErrProviderNotConfigured):
			return api.Error( //nolint:wrapcheck
				http.StatusServiceUnavailable,
				"billing_unavailable",
				"Billing unavailable",
				"Billing is not configured in this environment.",
			)
		}

		return fmt.Errorf("create customer portal url: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, URLResponse{URL: portalURL})

	return nil
}

// Webhook handles payment provider webhook events.
//
//	@Summary		Handle payment webhook
//	@Description	Receives provider-signed webhook events, verifies the provider signature, and applies subscription updates. This route does not use browser session or CSRF authentication.
//	@Tags			webhooks
//	@Accept			json
//	@Produce		json
//	@Param			provider	path		string	true	"Payment provider name"
//	@Success		200			{object}	WebhookResponse
//	@Failure		400			{string}	string	"Failed to process webhook"
//	@Failure		404			{string}	string	"Unknown or disabled payment provider"
//	@Failure		413			{string}	string	"Webhook payload too large"
//	@Failure		500			{string}	string	"Failed to process webhook"
//	@Router			/webhooks/payment/{provider} [post]
func (h *BillingHandler) Webhook(w http.ResponseWriter, r *http.Request) {
	if !h.billingEnabled {
		refuseWebhook(w, r, "billing_unavailable", "Unknown payment provider", http.StatusNotFound)

		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, paymentWebhookBodyLimit)
	defer func(ctx context.Context) {
		closeErr := r.Body.Close()
		if closeErr != nil {
			slog.WarnContext(ctx, "failed to close request body", "error", closeErr)
		}
	}(r.Context())

	payload, err := io.ReadAll(r.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			refuseWebhook(w, r, "payload_too_large", "Webhook payload too large", http.StatusRequestEntityTooLarge)

			return
		}

		slog.WarnContext(r.Context(), "failed to read webhook payload", "error", err)
		refuseWebhook(w, r, "webhook_unreadable", "Failed to read payload", http.StatusBadRequest)

		return
	}

	providerName := r.PathValue("provider")

	err = h.paymentService.HandleWebhook(r.Context(), providerName, payload, r.Header)
	if err != nil {
		switch {
		case errors.Is(err, payment.ErrProviderNotFound):
			refuseWebhook(w, r, "unknown_payment_provider", "Unknown payment provider", http.StatusNotFound)

			return
		case errors.Is(err, payment.ErrWebhookSignature): // One kind of ErrInvalidWebhook.
			refuseWebhook(w, r, "invalid_webhook_signature", "Failed to process webhook", http.StatusBadRequest)

			return
		case errors.Is(err, payment.ErrInvalidWebhook):
			refuseWebhook(w, r, "invalid_webhook", "Failed to process webhook", http.StatusBadRequest)

			return
		}

		// The provider logged it, with the event it was about.
		refuseWebhook(w, r, "webhook_failed", "Failed to process webhook", http.StatusInternalServerError)

		return
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, WebhookResponse{Received: true})
}

// refuseWebhook answers a provider in plain text and records why, as
// api.WriteError does for the other routes. The code is not in the answer.
func refuseWebhook(w http.ResponseWriter, r *http.Request, code, text string, status int) {
	telemetry.RecordProblem(r.Context(), code)
	http.Error(w, text, status)
}

func billingUnavailableError() error {
	return api.Error( //nolint:wrapcheck
		http.StatusServiceUnavailable,
		"billing_unavailable",
		"Billing unavailable",
		"Billing is not configured in this environment.",
	)
}
