package telemetry_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	_ "modernc.org/sqlite"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Hypothesis: a long background job's trace grows with every query it runs.
//
//nolint:paralleltest // Replaces the process-wide OpenTelemetry tracer provider.
func TestSpanBudgetCapsDatabaseSpans(t *testing.T) {
	const (
		budgetSpans = 3
		queries     = 10
	)

	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	database, err := telemetry.OpenDB("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("OpenDB() error = %v", err)
	}

	defer func() { _ = database.Close() }()

	ctx, parent := telemetry.Tracer().Start(context.Background(), "background job")
	ctx, budget := telemetry.WithSpanBudget(ctx, budgetSpans)

	for range queries {
		var one int
		if err := database.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
			t.Fatalf("query under a spent budget = %d, %v; queries must still run", one, err)
		}
	}

	parent.End()

	var querySpans int

	for _, span := range spans.GetSpans() {
		if span.SpanKind == trace.SpanKindClient {
			querySpans++
		}
	}

	if querySpans != budgetSpans {
		t.Fatalf("recorded %d database spans, want the budget's %d", querySpans, budgetSpans)
	}

	if refused := budget.Refused(); refused != queries-budgetSpans {
		t.Fatalf("Refused() = %d, want %d", refused, queries-budgetSpans)
	}
}
