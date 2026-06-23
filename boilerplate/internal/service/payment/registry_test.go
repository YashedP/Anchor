//nolint:testpackage,paralleltest // Package-local test validates private registry resolution.
package payment

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestRegistryDispatchesAndRejectsUnknownProviders(t *testing.T) {
	stripe := &stubProvider{name: "stripe", checkoutURL: "https://stripe.example/checkout"}
	other := &stubProvider{name: "other", checkoutURL: "https://other.example/checkout"}

	registry, err := NewRegistry("stripe", stripe, other)
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}

	url, err := registry.CreateCheckoutURL(
		context.Background(),
		"other",
		"user",
		"pro",
		"monthly",
		"user@example.com",
		"User",
	)
	if err != nil {
		t.Fatalf("dispatch checkout: %v", err)
	}

	if url != other.checkoutURL {
		t.Fatalf("expected other provider URL, got %q", url)
	}

	defaultURL, err := registry.CreateCheckoutURL(
		context.Background(),
		"",
		"user",
		"pro",
		"monthly",
		"user@example.com",
		"User",
	)
	if err != nil {
		t.Fatalf("dispatch default checkout: %v", err)
	}

	if defaultURL != stripe.checkoutURL {
		t.Fatalf("expected default provider URL, got %q", defaultURL)
	}

	if _, err := registry.CreateCheckoutURL(
		context.Background(),
		"missing",
		"user",
		"pro",
		"monthly",
		"user@example.com",
		"User",
	); !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("expected provider not found, got %v", err)
	}
}

func TestRegistryWebhookExemptionIsExact(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry("stripe", &stubProvider{name: "stripe"})
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}

	tests := []struct {
		method string
		path   string
		want   bool
	}{
		{method: http.MethodPost, path: "/webhooks/payment/stripe", want: true},
		{method: http.MethodGet, path: "/webhooks/payment/stripe", want: false},
		{method: http.MethodPost, path: "/webhooks/payment/unknown", want: false},
		{method: http.MethodPost, path: "/webhooks/payment/stripe/extra", want: false},
		{method: http.MethodPost, path: "/webhooks/other/stripe", want: false},
	}

	for _, test := range tests {
		request, err := http.NewRequestWithContext(t.Context(), test.method, test.path, nil)
		if err != nil {
			t.Fatalf("create request: %v", err)
		}

		if got := registry.IsWebhookRequest(request); got != test.want {
			t.Fatalf("%s %s exemption = %t, want %t", test.method, test.path, got, test.want)
		}
	}
}

func TestDisabledProviderDoesNotBypassCSRF(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry(disabledProviderName, NewDisabledProvider())
	if err != nil {
		t.Fatalf("create disabled registry: %v", err)
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/payment/disabled", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}

	if registry.IsWebhookRequest(request) {
		t.Fatal("disabled provider unexpectedly enabled webhook exemption")
	}
}

type stubProvider struct {
	name        string
	checkoutURL string
}

func (p *stubProvider) CreateCheckoutURL(context.Context, string, string, string, string, string) (string, error) {
	return p.checkoutURL, nil
}

func (p *stubProvider) CustomerPortalURL(context.Context, string) (string, error) {
	return "https://" + p.name + ".example/portal", nil
}

func (p *stubProvider) HandleWebhook(context.Context, []byte, http.Header) error {
	return nil
}

func (p *stubProvider) Name() string {
	return p.name
}

func (p *stubProvider) WebhookEnabled() bool {
	return true
}
