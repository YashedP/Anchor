//nolint:paralleltest // Replaces the process-wide tracer provider.
package telemetry_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

type scopeKey struct{}

// Hypothesis: the work does not run in the scope's context, or what the scope
// collected is lost when the work fails or panics.
func TestScopeEndsOnTheRootSpan(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	scope := func(ctx context.Context) (context.Context, func() []attribute.KeyValue) {
		seen := new(int)

		return context.WithValue(ctx, scopeKey{}, seen), func() []attribute.KeyValue {
			return []attribute.KeyValue{attribute.Int("scope.seen", *seen)}
		}
	}

	fall := func(ctx context.Context) {
		if seen, ok := ctx.Value(scopeKey{}).(*int); ok {
			*seen = 7
		}

		panic("marker")
	}

	func() {
		defer func() { _ = recover() }()

		_ = telemetry.RunJob(t.Context(), "scoped job", func(ctx context.Context, _ *telemetry.Job) error {
			fall(ctx)

			return nil
		}, telemetry.WithJobScope(scope))
	}()

	func() {
		defer func() { _ = recover() }()

		handler := telemetry.HTTPMiddleware(telemetry.WithRequestScope(scope))(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { fall(r.Context()) }))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	}()

	ended := spans.GetSpans()
	if len(ended) != 2 {
		t.Fatalf("%d spans, want the job's and the request's", len(ended))
	}

	for _, span := range ended {
		if !slices.Contains(span.Attributes, attribute.Int("scope.seen", 7)) {
			t.Errorf("%s has %v, want what the scope collected", span.Name, span.Attributes)
		}
	}
}
