//nolint:testpackage,paralleltest // Replaces the Stripe package's backend and the process-wide logger.
package payment

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stripe/stripe-go/v85"
	checkoutsession "github.com/stripe/stripe-go/v85/checkout/session"

	"github.com/YashedP/go-boilerplate/internal/config"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
)

// Hypothesis: the Stripe package still prints plain text on stderr, or repeats
// at an error level a failure the app logs itself.
func TestStripePackageLogsThroughSlog(t *testing.T) {
	originalBackend, originalKey := stripe.GetBackend(stripe.APIBackend), stripe.Key

	t.Cleanup(func() {
		stripe.SetBackend(stripe.APIBackend, originalBackend)

		stripe.Key = originalKey
	})

	NewStripeProvider(&config.Config{StripeSecretKey: "sk_test_123"}, nil, nil)

	backend, ok := stripe.GetBackend(stripe.APIBackend).(*stripe.BackendImplementation)
	if !ok || backend.LeveledLogger != any(stripeLogger{}) || backend.HTTPClient.Transport == nil {
		t.Fatalf("backend = %#v", stripe.GetBackend(stripe.APIBackend))
	}

	if backend.MaxNetworkRetries != stripe.DefaultMaxNetworkRetries || backend.URL != stripe.APIURL {
		t.Errorf("retries %d, URL %s: not the package's own", backend.MaxNetworkRetries, backend.URL)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"no such person: someone@example.com"}}`))
	}))
	defer server.Close()

	backend.URL = server.URL

	lines := logtest.Capture(t)

	if _, err := checkoutsession.Get("cs_1", &stripe.CheckoutSessionParams{Context: t.Context()}); err == nil {
		t.Error("Get() succeeded")
	}

	lines.Expect("stripe package error", map[string]any{"level": "DEBUG"})

	if strings.Contains(lines.String(), "someone@example.com") {
		t.Errorf("logged an address: %s", lines)
	}

	stripeLogger{}.Warnf(t.Context(), "Initiating retry %v", 1)
	lines.Expect("stripe package warning", map[string]any{"level": "WARN", "detail": "Initiating retry 1"})
}
