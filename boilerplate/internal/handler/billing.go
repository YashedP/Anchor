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
)

type BillingHandler struct {
	subscriptionService subscriptionReader
	userService         userReader
	profileService      profileReader
	paymentService      payment.Provider
}

func NewBillingHandler(subscriptionService subscriptionReader, userService userReader, profileService profileReader, paymentService payment.Provider) *BillingHandler {
	return &BillingHandler{
		subscriptionService: subscriptionService,
		userService:         userService,
		profileService:      profileService,
		paymentService:      paymentService,
	}
}

type billingSubscriptionResponse struct {
	Subscription *model.Subscription `json:"subscription"`
	Entitlements sessionEntitlements `json:"entitlements"`
}

type apiCreateCheckoutRequest struct {
	PlanID   string `json:"plan_id"    validate:"required,oneof=pro enterprise"`
	Interval string `default:"monthly" json:"interval"                          validate:"omitempty,oneof=monthly yearly"`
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
//	@Success		200	{object}	billingSubscriptionResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/billing/subscription [get]
func (h *BillingHandler) APISubscription(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	subscription, err := h.subscriptionService.Subscription(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load billing subscription: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, billingSubscriptionResponse{
		Subscription: subscription,
		Entitlements: newSessionEntitlements(subscription),
	})

	return nil
}

// APICreateCheckout creates a Stripe checkout session.
//
//	@Summary		Create checkout session
//	@Description	Creates a Stripe checkout session and returns its provider URL.
//	@Tags			billing
//	@Produce		json
//	@Param			request	body		apiCreateCheckoutRequest	true	"Checkout request"
//	@Success		200		{object}	URLResponse
//	@Failure		400		{object}	api.Problem
//	@Failure		401		{object}	api.Problem
//	@Failure		403		{object}	api.Problem
//	@Failure		422		{object}	api.Problem
//	@Failure		500		{object}	api.Problem
//	@Router			/api/v1/billing/checkout [post]
func (h *BillingHandler) APICreateCheckout(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	var body apiCreateCheckoutRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err //nolint:wrapcheck
	}

	interval := body.Interval
	if interval == "" {
		interval = model.SubscriptionIntervalMonthly
		body.Interval = interval
	}

	if err := api.Validate(body); err != nil {
		return err //nolint:wrapcheck
	}

	user, err := h.userService.ByID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load checkout user: %w", err)
	}

	profile, err := h.profileService.ByUserID(r.Context(), userID)
	if err != nil {
		return fmt.Errorf("load checkout profile: %w", err)
	}

	checkoutURL, err := h.paymentService.CreateCheckoutURL(r.Context(), userID, body.PlanID, interval, user.Email, profile.Name)
	if err != nil {
		return fmt.Errorf("create checkout url: %w", err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, URLResponse{URL: checkoutURL})

	return nil
}

// APICustomerPortal creates a Stripe customer portal session.
//
//	@Summary		Create customer portal session
//	@Description	Creates a Stripe customer portal session and returns its provider URL.
//	@Tags			billing
//	@Produce		json
//	@Success		200	{object}	URLResponse
//	@Failure		401	{object}	api.Problem
//	@Failure		403	{object}	api.Problem
//	@Failure		422	{object}	api.Problem
//	@Failure		500	{object}	api.Problem
//	@Router			/api/v1/billing/portal [get]
func (h *BillingHandler) APICustomerPortal(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.UserID)

	portalURL, err := h.paymentService.CustomerPortalURL(r.Context(), userID)
	if err != nil {
		if errors.Is(err, payment.ErrCustomerPortalUnavailable) {
			return api.Error(http.StatusUnprocessableEntity, //nolint:wrapcheck
				"billing_portal_unavailable",
				"Billing portal unavailable",
				"A billing portal is only available after a paid checkout has created a Stripe customer.",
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
//	@Description	Receives and verifies payment provider webhook events, then applies subscription updates.
//	@Tags			billing,internal
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	WebhookResponse
//	@Failure		400	{string}	string	"Failed to process webhook"
//	@Router			/webhooks/payment [post]
func (h *BillingHandler) Webhook(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to read webhook payload", "error", err)
		http.Error(w, "Failed to read payload", http.StatusBadRequest)

		return
	}

	defer func(ctx context.Context) {
		closeErr := r.Body.Close()
		if closeErr != nil {
			slog.ErrorContext(ctx, "failed to close request body", "error", closeErr)
		}
	}(r.Context())

	err = h.paymentService.HandleWebhook(r.Context(), payload, r.Header)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to handle webhook", "error", err, "provider", h.paymentService.Name())
		http.Error(w, "Failed to process webhook", http.StatusBadRequest)

		return
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, WebhookResponse{Received: true})
}
