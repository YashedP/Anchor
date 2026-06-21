package payment

import (
	"context"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/api"
)

var ErrProviderNotConfigured = api.Error( //nolint:wrapcheck
	http.StatusServiceUnavailable,
	"billing_unavailable",
	"Billing unavailable",
	"Billing is not configured in this environment.",
)

const disabledProviderName = "disabled"

type disabledProvider struct{}

var _ Provider = (*disabledProvider)(nil)

func NewDisabledProvider() *disabledProvider {
	return &disabledProvider{}
}

func (p *disabledProvider) CreateCheckoutURL(_ context.Context, _, _, _, _, _ string) (string, error) {
	return "", ErrProviderNotConfigured
}

func (p *disabledProvider) CustomerPortalURL(_ context.Context, _ string) (string, error) {
	return "", ErrProviderNotConfigured
}

func (p *disabledProvider) HandleWebhook(_ context.Context, _ []byte, _ http.Header) error {
	return ErrProviderNotConfigured
}

func (p *disabledProvider) Name() string {
	return disabledProviderName
}
