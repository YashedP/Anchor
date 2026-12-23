//nolint:testpackage // Same-package tests reach the private provider builder and its shutdown.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// stalledSpanExporter stands in for a Collector that accepts the connection
// and never answers: every call lasts until its deadline.
type stalledSpanExporter struct{}

func (stalledSpanExporter) ExportSpans(ctx context.Context, _ []sdktrace.ReadOnlySpan) error {
	<-ctx.Done()

	return fmt.Errorf("collector did not answer: %w", context.Cause(ctx))
}

func (stalledSpanExporter) Shutdown(ctx context.Context) error {
	<-ctx.Done()

	return fmt.Errorf("collector did not answer: %w", context.Cause(ctx))
}

// recordingMetricExporter notes whether the final metric export was called
// while its deadline was still open.
type recordingMetricExporter struct {
	exportedInTime atomic.Bool
}

func (*recordingMetricExporter) Temporality(sdkmetric.InstrumentKind) metricdata.Temporality {
	return metricdata.CumulativeTemporality
}

//nolint:ireturn // The exporter interface returns the aggregation as an interface.
func (*recordingMetricExporter) Aggregation(kind sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(kind)
}

func (e *recordingMetricExporter) Export(ctx context.Context, _ *metricdata.ResourceMetrics) error {
	if ctx.Err() == nil {
		e.exportedInTime.Store(true)
	}

	return nil
}

func (*recordingMetricExporter) ForceFlush(context.Context) error { return nil }

func (*recordingMetricExporter) Shutdown(context.Context) error { return nil }

func TestShutdownFlushesMetricsWhileSpanExportStalls(t *testing.T) {
	t.Parallel()

	const deadline = 300 * time.Millisecond

	metrics := &recordingMetricExporter{}
	// An hour between exports: only shutdown's final flush can send the metric.
	reader := sdkmetric.NewPeriodicReader(metrics, sdkmetric.WithInterval(time.Hour))
	sdk := buildProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv}, stalledSpanExporter{}, reader)

	counter, err := sdk.meter.Meter("test").Int64Counter("test.events")
	if err != nil {
		t.Fatalf("Int64Counter() error = %v", err)
	}

	counter.Add(context.Background(), 1)

	_, span := sdk.tracer.Tracer("test").Start(context.Background(), "operation")
	span.End()

	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()

	started := time.Now()

	sdk.shutdown(ctx)

	if elapsed := time.Since(started); elapsed > deadline+time.Second {
		t.Errorf("shutdown took %s past a %s deadline", elapsed, deadline)
	}

	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Error("the span export did not stall for the whole deadline; the test proves nothing")
	}

	if !metrics.exportedInTime.Load() {
		t.Error("the final metric export did not run inside the deadline while the span export stalled")
	}
}
