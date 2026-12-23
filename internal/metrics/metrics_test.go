//nolint:paralleltest // Replaces the process-wide meter provider.
package metrics_test

import (
	"errors"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/YashedP/go-boilerplate/internal/metrics"
)

var errRefused = errors.New("refused")

// Hypothesis: a count lands under the wrong label, or a label has a name that
// Prometheus replaces.
func TestCountsHaveTheirLabels(t *testing.T) {
	reader := sdkmetric.NewManualReader()

	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })

	metrics.AuthAttempt(t.Context(), metrics.AuthPassword, metrics.AuthRefused)
	metrics.EmailSent(t.Context(), "welcome", nil)
	metrics.EmailSent(t.Context(), "welcome", errRefused)
	metrics.WebhookReceived(t.Context(), "stripe", "other", "ignored")
	metrics.RateLimitRefused(t.Context(), "password")

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}

	counted := map[string]int64{}

	for _, found := range collected.ScopeMetrics[0].Metrics {
		sum, ok := found.Data.(metricdata.Sum[int64])
		if !ok {
			t.Fatalf("%s is no counter", found.Name)
		}

		for _, point := range sum.DataPoints {
			name := append(make([]string, 0, 1+point.Attributes.Len()), found.Name)

			for _, label := range point.Attributes.ToSlice() {
				if label.Key == "job" || label.Key == "instance" {
					t.Errorf("%s has the reserved label %s", found.Name, label.Key)
				}

				name = append(name, string(label.Key)+"="+label.Value.AsString())
			}

			counted[strings.Join(name, " ")] = point.Value
		}
	}

	for _, want := range []string{
		"auth.attempts method=password outcome=refused", "emails.sent outcome=sent type=welcome", "emails.sent outcome=failed type=welcome",
		"webhooks.received outcome=ignored provider=stripe type=other", "rate_limit.refused limiter=password",
	} {
		if counted[want] != 1 {
			t.Errorf("%q was not counted once: %v", want, counted)
		}
	}
}
