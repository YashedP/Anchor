package payment

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/model"
)

var (
	ErrCustomerPortalUnavailable = errors.New("customer portal unavailable")
	ErrInvalidWebhook            = errors.New("invalid payment webhook")
	// ErrWebhookSignature is the ErrInvalidWebhook of an event nobody proved to
	// have sent.
	ErrWebhookSignature   = fmt.Errorf("%w signature", ErrInvalidWebhook)
	ErrActiveSubscription = errors.New("active subscription")
	ErrCheckoutPending    = errors.New("checkout pending")
)

// Provider defines the interface that all payment providers must implement.
// consumeriface:ignore
type Provider interface {
	// CreateCheckoutURL creates a checkout session and returns the URL
	CreateCheckoutURL(ctx context.Context, userID string, planID model.SubscriptionPlanID, interval model.SubscriptionInterval, customerEmail string) (string, error)

	// CustomerPortalURL creates a customer portal session and returns the URL
	CustomerPortalURL(ctx context.Context, userID string) (string, error)

	// HandleWebhook processes webhook events from the payment provider
	HandleWebhook(ctx context.Context, payload []byte, headers http.Header) error

	// Name returns the provider name.
	Name() string
}
