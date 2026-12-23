//nolint:testpackage,paralleltest // Reaches the private fakes; replaces process-wide providers and the Stripe backend.
package payment

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	stripewebhook "github.com/stripe/stripe-go/v85/webhook"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// Hypothesis: a webhook that was refused does not say why, or something of its
// content, which nobody vouched for, is recorded.
func TestRefusedWebhookSaysWhyAndNothingOfItsContent(t *testing.T) {
	provider := newStripeProviderForTest(newStripeSubscriptionFake())
	payload, sound := signedStripeEvent(t, "evt_marker", "customer.created", map[string]any{"id": "cus_test"})

	sign := func(payload []byte, secret string, at time.Time) http.Header {
		return http.Header{"Stripe-Signature": {stripewebhook.GenerateTestSignedPayload(&stripewebhook.UnsignedPayload{
			Payload: payload, Secret: secret, Timestamp: at,
		}).Header}}
	}

	for reason, test := range map[string]struct {
		payload []byte
		headers http.Header
	}{
		"signature_missing":    {payload, http.Header{}},
		"signature_malformed":  {payload, http.Header{"Stripe-Signature": {"nonsense"}}},
		"signature_mismatch":   {payload, sign(payload, "whsec_other", time.Now())},
		"signature_too_old":    {payload, sign(payload, stripeTestWebhookSecret, time.Now().Add(-time.Hour))},
		"payload_not_an_event": {[]byte("not json"), sign([]byte("not json"), stripeTestWebhookSecret, time.Now())},
	} {
		spans := tracetest.NewInMemoryExporter()
		ctx, span := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)).Tracer("test").Start(t.Context(), "webhook")
		ctx, recorded := decisiontest.Record(ctx)

		if err := provider.HandleWebhook(ctx, test.payload, test.headers); !errors.Is(err, ErrInvalidWebhook) {
			t.Errorf("%s: error = %v", reason, err)
		}

		span.End()

		notes := recorded.Notes()
		decisiontest.Want(t, notes, "event_ignored "+reason)

		if len(notes[0].Facts) != 0 || len(spans.GetSpans()[0].Attributes) != 0 {
			t.Errorf("%s: facts %v, attributes %v, want none", reason, notes[0].Facts, spans.GetSpans()[0].Attributes)
		}
	}

	if err := provider.HandleWebhook(t.Context(), payload, sound); err != nil {
		t.Errorf("a sound webhook was refused: %v", err)
	}
}

// Hypothesis: an accepted webhook's id, type and outcome miss the span or the
// metric, or an event the app does not know becomes a label of its own.
func TestWebhookIsNamedOnItsSpanAndCounted(t *testing.T) {
	reader := sdkmetric.NewManualReader()

	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })

	provider := newStripeProviderForTest(newStripeSubscriptionFake())

	for _, test := range []struct {
		event, eventType string
		object           any
		outcome, want    string
		fails            bool
	}{
		{"evt_1", "customer.created", map[string]any{"id": "x"}, "ignored", "event_ignored event_type_unknown", false},
		{"evt_2", "invoice.payment_succeeded", map[string]any{}, "ignored", "event_ignored not_about_a_subscription", false},
		{"evt_3", "invoice.payment_failed", map[string]any{"subscription": "sub_x"}, "ignored", "event_ignored subscription_unknown stripe_subscription_id=sub_x", false},
		{"evt_4", "checkout.session.completed", map[string]any{"id": "cs_x"}, "failed", "", true},
	} {
		spans := tracetest.NewInMemoryExporter()
		ctx, span := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)).Tracer("test").Start(t.Context(), "webhook")
		ctx, recorded := decisiontest.Record(ctx)
		payload, headers := signedStripeEvent(t, test.event, test.eventType, test.object)

		if err := provider.HandleWebhook(ctx, payload, headers); (err != nil) != test.fails {
			t.Errorf("%s: error = %v", test.event, err)
		}

		span.End()

		if test.want == "" {
			decisiontest.Want(t, recorded.Notes())
		} else {
			decisiontest.Want(t, recorded.Notes(), test.want)
		}

		for _, want := range []attribute.KeyValue{
			attribute.String("payment.event_id", test.event), attribute.String("payment.event_type", test.eventType), attribute.String("payment.outcome", test.outcome),
		} {
			if !slices.Contains(spans.GetSpans()[0].Attributes, want) {
				t.Errorf("%s: attributes %v, want %v", test.event, spans.GetSpans()[0].Attributes, want)
			}
		}
	}

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}

	types := map[string]string{}

	for _, found := range collected.ScopeMetrics[0].Metrics {
		if sum, ok := found.Data.(metricdata.Sum[int64]); ok && found.Name == "webhooks.received" {
			for _, point := range sum.DataPoints {
				eventType, _ := point.Attributes.Value("type")
				outcome, _ := point.Attributes.Value("outcome")
				types[eventType.AsString()] = outcome.AsString()
			}
		}
	}

	if len(types) != 4 || types["other"] != "ignored" || types["checkout.session.completed"] != "failed" {
		t.Errorf("counted %v", types)
	}
}

// Hypothesis: a checkout that was handed out again, or replaced, looks like a new
// one.
func TestRepeatedCheckoutSaysSo(t *testing.T) {
	status := "open"

	withStripeAPIBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"cs_old","object":"checkout.session","status":"` + status + `","url":"https://checkout.test/old"}`))

			return
		}

		_, _ = w.Write([]byte(`{"id":"cs_new","object":"checkout.session","status":"open","url":"https://checkout.test/new"}`))
	})

	for _, test := range []struct {
		status string
		age    time.Duration
		want   string
	}{
		{"open", -time.Minute, "request_repeated checkout_reused reservation_id=reservation-old"},
		{"open", time.Minute, "request_repeated expired_checkout_still_open reservation_id=reservation-old"},
		{"complete", time.Minute, "blocked paid_waiting_for_webhook reservation_id=reservation-old"},
		{"expired", time.Minute, "request_repeated expired_checkout_replaced reservation_id=reservation-old new_reservation_id=reservation-2"},
	} {
		status = test.status
		session, address := "cs_old", "https://checkout.test/old"

		subscriptions := newStripeCheckoutSubscriptionFake()
		subscriptions.reservation = &model.CheckoutReservation{
			ID: "reservation-old", SubscriptionID: stripeTestSubscriptionID, Provider: model.ProviderStripe,
			PlanID: model.SubscriptionPlanPro, Interval: model.SubscriptionIntervalMonthly, Status: model.CheckoutReservationPending,
			ProviderSessionID: &session, CheckoutURL: &address, ExpiresAt: timestamp.From(time.Now().Add(-test.age)),
		}

		ctx, recorded := decisiontest.Record(t.Context())

		_, err := newStripeProviderForTest(subscriptions).CreateCheckoutURL(ctx, stripeTestUserID, model.SubscriptionPlanPro, model.SubscriptionIntervalMonthly, "ada@example.com")
		if (err != nil) != (test.status == "complete") {
			t.Errorf("%s: error = %v", test.status, err)
		}

		decisiontest.Want(t, recorded.Notes(), test.want)
	}
}
