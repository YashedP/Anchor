package payment

import (
	"errors"
	"log/slog"

	"github.com/YashedP/go-boilerplate/internal/config"
)

var (
	ErrStripeSecretKeyRequired    = errors.New("STRIPE_SECRET_KEY is required")
	ErrStripeWebhookSecretMissing = errors.New("STRIPE_WEBHOOK_SECRET is required")
)

// NewProvider creates the Stripe payment provider.
//
//nolint:ireturn // Payment provider selection is config-driven, so callers depend on the Provider contract.
func NewProvider(cfg *config.Config, subscriptionService subscriptionService) (Provider, error) {
	slog.Info("initializing payment provider", "provider", "stripe")

	if cfg.StripeSecretKey == "" {
		return nil, ErrStripeSecretKeyRequired
	}

	if cfg.StripeWebhookSecret == "" {
		return nil, ErrStripeWebhookSecretMissing
	}

	return NewStripeProvider(cfg, subscriptionService), nil
}
