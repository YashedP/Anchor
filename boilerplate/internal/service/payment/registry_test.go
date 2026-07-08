//nolint:testpackage,paralleltest,wsl_v5
package payment

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/model"
)

var errPaymentProviderFailure = errors.New("payment provider failure")

type registryTestProvider struct {
	name           string
	checkoutURL    string
	portalURL      string
	checkoutErr    error
	portalErr      error
	webhookErr     error
	webhookEnabled bool

	checkoutUserID        string
	checkoutPlanID        model.SubscriptionPlanID
	checkoutInterval      model.SubscriptionInterval
	checkoutCustomerEmail string
	checkoutCustomerName  string
	portalUserID          string
	webhookPayload        []byte
	webhookHeaders        http.Header
}

func (p *registryTestProvider) CreateCheckoutURL(
	_ context.Context,
	userID string,
	planID model.SubscriptionPlanID,
	interval model.SubscriptionInterval,
	customerEmail, customerName string,
) (string, error) {
	p.checkoutUserID = userID
	p.checkoutPlanID = planID
	p.checkoutInterval = interval
	p.checkoutCustomerEmail = customerEmail
	p.checkoutCustomerName = customerName

	return p.checkoutURL, p.checkoutErr
}

func (p *registryTestProvider) CustomerPortalURL(_ context.Context, userID string) (string, error) {
	p.portalUserID = userID

	return p.portalURL, p.portalErr
}

func (p *registryTestProvider) HandleWebhook(_ context.Context, payload []byte, headers http.Header) error {
	p.webhookPayload = payload
	p.webhookHeaders = headers.Clone()

	return p.webhookErr
}

func (p *registryTestProvider) Name() string {
	return p.name
}

func (p *registryTestProvider) WebhookEnabled() bool {
	return p.webhookEnabled
}

func TestNewRegistryValidation(t *testing.T) {
	validProvider := &registryTestProvider{name: "stripe"}

	tests := []struct {
		name        string
		defaultName string
		providers   []Provider
		wantErr     error
	}{
		{
			name:        "empty default",
			defaultName: "",
			providers:   []Provider{validProvider},
			wantErr:     ErrProviderNotFound,
		},
		{
			name:        "unknown default",
			defaultName: "missing",
			providers:   []Provider{validProvider},
			wantErr:     ErrProviderNotFound,
		},
		{
			name:        "nil provider",
			defaultName: "stripe",
			providers:   []Provider{nil},
			wantErr:     ErrProviderNotFound,
		},
		{
			name:        "empty provider name",
			defaultName: "stripe",
			providers:   []Provider{&registryTestProvider{}},
			wantErr:     ErrProviderNotFound,
		},
		{
			name:        "duplicate provider",
			defaultName: "stripe",
			providers: []Provider{
				&registryTestProvider{name: "stripe"},
				&registryTestProvider{name: "stripe"},
			},
			wantErr: ErrDuplicateProvider,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewRegistry(tt.defaultName, tt.providers...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("NewRegistry() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRegistryDelegatesToSelectedProvider(t *testing.T) {
	stripeProvider := &registryTestProvider{name: "stripe", checkoutURL: "https://checkout.stripe.test/session"}
	otherProvider := &registryTestProvider{name: "other", portalURL: "https://portal.other.test/session"}
	registry, err := NewRegistry("stripe", stripeProvider, otherProvider)
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}

	checkoutURL, err := registry.CreateCheckoutURL(
		context.Background(),
		"",
		"user-1",
		model.SubscriptionPlanPro,
		model.SubscriptionIntervalMonthly,
		"ada@example.com",
		"Ada",
	)
	if err != nil {
		t.Fatalf("CreateCheckoutURL() error = %v", err)
	}
	if checkoutURL != stripeProvider.checkoutURL || stripeProvider.checkoutUserID != "user-1" ||
		stripeProvider.checkoutPlanID != model.SubscriptionPlanPro || stripeProvider.checkoutInterval != model.SubscriptionIntervalMonthly ||
		stripeProvider.checkoutCustomerEmail != "ada@example.com" || stripeProvider.checkoutCustomerName != "Ada" {
		t.Fatalf("CreateCheckoutURL() delegated incorrectly, url=%q provider=%#v", checkoutURL, stripeProvider)
	}

	portalURL, err := registry.CustomerPortalURL(context.Background(), "other", "user-2")
	if err != nil {
		t.Fatalf("CustomerPortalURL() error = %v", err)
	}
	if portalURL != otherProvider.portalURL || otherProvider.portalUserID != "user-2" {
		t.Fatalf("CustomerPortalURL() delegated incorrectly, url=%q provider=%#v", portalURL, otherProvider)
	}

	headers := http.Header{"Stripe-Signature": []string{"sig"}}
	if err := registry.HandleWebhook(context.Background(), "other", []byte(`{"id":"evt_1"}`), headers); err != nil {
		t.Fatalf("HandleWebhook() error = %v", err)
	}
	if string(otherProvider.webhookPayload) != `{"id":"evt_1"}` ||
		otherProvider.webhookHeaders.Get("Stripe-Signature") != "sig" {
		t.Fatalf("HandleWebhook() delegated incorrectly, payload=%q headers=%v", otherProvider.webhookPayload, otherProvider.webhookHeaders)
	}
}

func TestRegistryWrapsProviderErrors(t *testing.T) {
	provider := &registryTestProvider{
		name:        "stripe",
		checkoutErr: errPaymentProviderFailure,
		portalErr:   errPaymentProviderFailure,
		webhookErr:  errPaymentProviderFailure,
	}
	registry, err := NewRegistry("stripe", provider)
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}

	if _, err := registry.CreateCheckoutURL(context.Background(), "stripe", "user-1", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, "", ""); !errors.Is(err, errPaymentProviderFailure) {
		t.Fatalf("CreateCheckoutURL() error = %v, want provider sentinel", err)
	}
	if _, err := registry.CustomerPortalURL(context.Background(), "stripe", "user-1"); !errors.Is(err, errPaymentProviderFailure) {
		t.Fatalf("CustomerPortalURL() error = %v, want provider sentinel", err)
	}
	if err := registry.HandleWebhook(context.Background(), "stripe", nil, nil); !errors.Is(err, errPaymentProviderFailure) {
		t.Fatalf("HandleWebhook() error = %v, want provider sentinel", err)
	}
}

func TestRegistryUnknownProvider(t *testing.T) {
	registry, err := NewRegistry("stripe", &registryTestProvider{name: "stripe"})
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}

	if _, err := registry.CreateCheckoutURL(context.Background(), "missing", "user-1", model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, "", ""); !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("CreateCheckoutURL() error = %v, want ErrProviderNotFound", err)
	}
}

func TestDisabledProvider(t *testing.T) {
	provider := NewDisabledProvider()

	if provider.Name() != disabledProviderName {
		t.Fatalf("Name() = %q, want %q", provider.Name(), disabledProviderName)
	}
	if provider.WebhookEnabled() {
		t.Fatal("WebhookEnabled() = true, want false")
	}
	if _, err := provider.CreateCheckoutURL(context.Background(), "", "", "", "", ""); !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("CreateCheckoutURL() error = %v, want ErrProviderNotConfigured", err)
	}
	if _, err := provider.CustomerPortalURL(context.Background(), ""); !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("CustomerPortalURL() error = %v, want ErrProviderNotConfigured", err)
	}
	if err := provider.HandleWebhook(context.Background(), nil, nil); !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("HandleWebhook() error = %v, want ErrProviderNotConfigured", err)
	}
}
