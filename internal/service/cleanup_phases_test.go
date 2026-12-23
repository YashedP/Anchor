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

	"github.com/YashedP/go-boilerplate/internal/identity"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

// Hypothesis: a slow or failed cleanup does not say which of its two halves it
// was.
func TestCleanupPhasesAreNamed(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	cleanup := service.NewDatabaseCleanupService(
		identity.NewCleanup(&fakeDatabaseCleanupRepository{}), &fakeDatabaseObjectCleanup{err: errCleanupUnavailable})

	err := telemetry.RunJob(t.Context(), "cleanup", func(ctx context.Context, _ *telemetry.Job) error {
		_, err := cleanup.Run(ctx, timestamp.Now(), 1, 1)

		return err //nolint:wrapcheck // Checked below.
	})
	if !errors.Is(err, errCleanupUnavailable) {
		t.Fatalf("Run() error = %v", err)
	}

	ended := spans.GetSpans()
	if len(ended) != 3 || ended[0].Name != "delete expired sign-in data" || ended[1].Name != "delete queued objects" ||
		ended[0].Status.Code == codes.Error || ended[1].Status.Code != codes.Error || ended[1].Status.Description != "" {
		t.Errorf("spans = %+v", ended)
	}
}
