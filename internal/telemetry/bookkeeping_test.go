package telemetry_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Hypothesis: the app's own bookkeeping statements take the spans a budget
// keeps for the work's statements.
//
//nolint:paralleltest // Replaces the process-wide OpenTelemetry tracer provider.
func TestBookkeepingStatementsLeaveTheTraceAndTheBudget(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	database, err := telemetry.OpenDB("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("OpenDB() error = %v", err)
	}

	defer func() { _ = database.Close() }()

	ctx, parent := telemetry.Tracer().Start(context.Background(), "background job")
	defer parent.End()

	ctx, budget := telemetry.WithSpanBudget(ctx, 1)

	const transactions = 5

	for range transactions {
		tx, err := database.BeginTx(telemetry.WithoutStatementSpans(ctx), nil)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := tx.ExecContext(telemetry.WithoutStatementSpans(ctx), "SELECT 1"); err != nil {
			t.Fatal(err)
		}

		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := database.ExecContext(ctx, "SELECT 2"); err != nil {
		t.Fatal(err)
	}

	if got := spans.GetSpans(); len(got) != 1 || budget.Refused() != 0 {
		t.Errorf("recorded %d spans and refused %d, want the work's one statement", len(got), budget.Refused())
	}

	if got := budget.Bookkeeping(); got != 3*transactions {
		t.Errorf("Bookkeeping() = %d, want begin, statement and commit of %d transactions", got, transactions)
	}
}
