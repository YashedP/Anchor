package payment

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

var (
	ErrDuplicateProvider = errors.New("duplicate payment provider")
	ErrProviderNotFound  = errors.New("payment provider not found")
)

type Registry struct {
	providers   map[string]Provider
	defaultName string
}

func NewRegistry(defaultName string, providers ...Provider) (*Registry, error) {
	registry := &Registry{
		providers:   make(map[string]Provider, len(providers)),
		defaultName: defaultName,
	}

	for _, provider := range providers {
		if provider == nil || provider.Name() == "" {
			return nil, fmt.Errorf("%w: provider name is required", ErrProviderNotFound)
		}

		if _, exists := registry.providers[provider.Name()]; exists {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateProvider, provider.Name())
		}

		registry.providers[provider.Name()] = provider
	}

	if _, ok := registry.providers[defaultName]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, defaultName)
	}

	return registry, nil
}

func (r *Registry) DefaultName() string {
	return r.defaultName
}

func (r *Registry) IsWebhookRequest(request *http.Request) bool {
	if request.Method != http.MethodPost {
		return false
	}

	const prefix = "/webhooks/payment/"
	if !strings.HasPrefix(request.URL.Path, prefix) {
		return false
	}

	name := strings.TrimPrefix(request.URL.Path, prefix)
	if name == "" || strings.Contains(name, "/") {
		return false
	}

	provider, ok := r.providers[name]

	return ok && provider.WebhookEnabled()
}

func (r *Registry) CreateCheckoutURL(
	ctx context.Context,
	providerName, userID, planID, interval, customerEmail, customerName string,
) (string, error) {
	provider, err := r.provider(providerName)
	if err != nil {
		return "", err
	}

	url, err := provider.CreateCheckoutURL(ctx, userID, planID, interval, customerEmail, customerName)
	if err != nil {
		return "", fmt.Errorf("create %s checkout: %w", provider.Name(), err)
	}

	return url, nil
}

func (r *Registry) CustomerPortalURL(ctx context.Context, providerName, userID string) (string, error) {
	provider, err := r.provider(providerName)
	if err != nil {
		return "", err
	}

	url, err := provider.CustomerPortalURL(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("create %s customer portal: %w", provider.Name(), err)
	}

	return url, nil
}

func (r *Registry) HandleWebhook(
	ctx context.Context,
	providerName string,
	payload []byte,
	headers http.Header,
) error {
	provider, err := r.provider(providerName)
	if err != nil {
		return err
	}

	if err := provider.HandleWebhook(ctx, payload, headers); err != nil {
		return fmt.Errorf("handle %s webhook: %w", provider.Name(), err)
	}

	return nil
}

//nolint:ireturn // A registry intentionally resolves the shared provider contract.
func (r *Registry) provider(name string) (Provider, error) {
	if name == "" {
		name = r.defaultName
	}

	provider, ok := r.providers[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrProviderNotFound, name)
	}

	return provider, nil
}
