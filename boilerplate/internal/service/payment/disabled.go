package payment

import (
	"context"
	"errors"
	"net/http"

	"github.com/YashedP/go-boilerplate/internal/model"
)

var ErrProviderNotConfigured = errors.New("payment provider not configured")

const disabledProviderName = "disabled"

type disabledProvider struct{}

var _ Provider = (*disabledProvider)(nil)

func NewDisabledProvider() *disabledProvider {
	return &disabledProvider{}
}

func (p *disabledProvider) CreateCheckoutURL(_ context.Context, _ string, _ model.SubscriptionPlanID, _ model.SubscriptionInterval, _, _ string) (string, error) {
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

func (p *disabledProvider) WebhookEnabled() bool {
	return false
}
