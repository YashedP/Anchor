//nolint:paralleltest // Replaces the process-wide tracer provider.
package service_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// Hypothesis: a failed cleanup does not say on its trace which step it was, or
// quotes the database's error there.
func TestCleanupPhaseIsNamed(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	cleanup := service.NewDatabaseCleanupService(identity.NewCleanup(&cleanupRepositoryStub{err: errCleanupDatabaseUnavailable}))

	err := telemetry.RunJob(t.Context(), "cleanup", func(ctx context.Context, _ *telemetry.Job) error {
		_, err := cleanup.Run(ctx, timestamp.Now(), 1, 1)

		return err //nolint:wrapcheck // Checked below.
	})
	if !errors.Is(err, errCleanupDatabaseUnavailable) {
		t.Fatalf("Run() error = %v", err)
	}

	ended := spans.GetSpans()
	if len(ended) != 2 || ended[0].Name != "delete expired sign-in data" ||
		ended[0].Status.Code != codes.Error || ended[0].Status.Description != "" {
		t.Errorf("spans = %+v", ended)
	}
}
