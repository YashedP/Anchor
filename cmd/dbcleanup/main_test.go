package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/decision/decisiontest"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/service"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	errStatement = errors.New("statement failed")
	errPool      = errors.New("connection busy")
)

// Hypothesis: a pool that could not be closed is logged nowhere when the
// cleanup failed too, or a failed cleanup is logged a second time.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestEveryFailureIsLoggedOnce(t *testing.T) {
	for name, test := range map[string]struct {
		cleanup, closing error
		lines            int
	}{
		"neither":      {nil, nil, 0},
		"cleanup only": {errStatement, nil, 0}, // Logged inside the run.
		"close only":   {nil, errPool, 1},
		"both":         {errStatement, errPool, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var lines bytes.Buffer

			previous := slog.Default()

			slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			err := finish(t.Context(), test.cleanup, test.closing)

			for _, want := range []error{test.cleanup, test.closing} {
				if want != nil && !errors.Is(err, want) {
					t.Errorf("finish() = %v, want %v in it", err, want)
				}
			}

			logged := lines.String()
			if strings.Count(logged, "\n") != test.lines || strings.Count(logged, errPool.Error()) != test.lines ||
				strings.Contains(logged, errStatement.Error()) {
				t.Errorf("logged %q, want %d lines about the pool alone", logged, test.lines)
			}
		})
	}
}

// Hypothesis: a failed cleanup says it finished, or one stopped by a deploy
// raises an error.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestCleanupLineSaysHowTheRunEnded(t *testing.T) {
	stopped, stop := context.WithCancel(t.Context())
	stop()

	late, cancel := context.WithTimeout(t.Context(), -time.Second)
	defer cancel()

	for name, test := range map[string]struct {
		ctx  context.Context //nolint:containedctx // A test table.
		err  error
		want string
	}{
		"finished":    {t.Context(), nil, `"level":"INFO","msg":"database cleanup run finished"`},
		"failed":      {t.Context(), errStatement, `"level":"ERROR","msg":"database cleanup failed"`},
		"interrupted": {stopped, errStatement, `"level":"INFO","msg":"database cleanup interrupted"`},
		"timed out":   {late, errStatement, `"level":"ERROR","msg":"database cleanup failed"`},
	} {
		t.Run(name, func(t *testing.T) {
			var lines bytes.Buffer

			previous := slog.Default()

			slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			logCleanup(test.ctx, service.DatabaseCleanupResult{}, time.Second, test.err)

			if logged := lines.String(); strings.Count(logged, "\n") != 1 || !strings.Contains(logged, test.want) {
				t.Errorf("logged %s, want one line with %s", logged, test.want)
			}
		})
	}
}

var errOpen = errors.New("open https://db.example/?password=marker-value")

type fakeCleaner struct {
	result service.DatabaseCleanupResult
	err    error
}

func (c fakeCleaner) Run(context.Context, timestamp.Time, int, int) (service.DatabaseCleanupResult, error) {
	return c.result, c.err
}

// Hypothesis: a cleanup that cannot start, for want of its configuration, its
// database or its storage, leaves no trace and no metric; or an idle one leaves a
// trace.
//
//nolint:paralleltest // Replaces the process-wide providers and logger.
func TestWholeCommandIsOneJob(t *testing.T) {
	busy := service.DatabaseCleanupResult{Objects: service.ObjectCleanupResult{Attempted: 3, Deleted: 2, Failed: 1, BatchLimitReached: true}}

	for name, test := range map[string]struct {
		open    error
		batch   int
		cleaner fakeCleaner
		line    string
		level   string
		outcome string
		failed  bool
		success bool
	}{
		"not started":  {errOpen, 1, fakeCleaner{}, "database cleanup did not run", "ERROR", "error", true, false},
		"wrong limits": {nil, 0, fakeCleaner{}, "database cleanup did not run", "ERROR", "error", true, false},
		"failed":       {nil, 1, fakeCleaner{busy, errStatement}, "database cleanup failed", "ERROR", "error", true, false},
		"worked":       {nil, 1, fakeCleaner{busy, nil}, "database cleanup run finished", "INFO", "ok", false, true},
		"idle":         {nil, 1, fakeCleaner{}, "database cleanup run finished", "INFO", "idle", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			spans := tracetest.NewInMemoryExporter()
			reader := sdkmetric.NewManualReader()

			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
			otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
			t.Cleanup(func() {
				otel.SetTracerProvider(tracenoop.NewTracerProvider())
				otel.SetMeterProvider(metricnoop.NewMeterProvider())
			})

			lines := logtest.Capture(t)

			err := runJob(t.Context(), test.batch, 7, func(context.Context) (cleaner, func() error, error) {
				return test.cleaner, func() error { return nil }, test.open
			})
			if (err != nil) != test.failed {
				t.Errorf("runJob() error = %v", err)
			}

			ended := spans.GetSpans()
			if len(ended) != 1 || (ended[0].Status.Code == codes.Error) != test.failed {
				t.Fatalf("spans = %v", ended)
			}

			lines.Expect(test.line, map[string]any{"level": test.level, "outcome": test.outcome, "trace_id": ended[0].SpanContext.TraceID().String()})

			if strings.Count(lines.String(), "\n") != 1 || strings.Contains(lines.String()+fmt.Sprint(ended[0].Attributes), "marker-value") {
				t.Errorf("logged:\n%s", lines)
			}

			if text := fmt.Sprint(ended[0].Attributes); test.success &&
				(!strings.Contains(text, "cleanup.max_batches") || !strings.Contains(text, "cleanup.objects_limit_reached")) {
				t.Errorf("attributes = %s", text)
			}

			var collected metricdata.ResourceMetrics
			if err := reader.Collect(context.Background(), &collected); err != nil {
				t.Fatalf("Collect() error = %v", err)
			}

			text := fmt.Sprintf("%+v", collected)
			if recorded := strings.Contains(text, "job.last_success"); recorded != test.success {
				t.Errorf("last success recorded = %t, want %t", recorded, test.success)
			}

			// Every run says that it ran, and as what.
			for _, want := range []string{"job.runs", "job.last_run", cleanupJobName, test.outcome} {
				if !strings.Contains(text, want) {
					t.Errorf("the metrics do not have %q", want)
				}
			}
		})
	}
}

// Hypothesis: what a run left for the next one is not on its root span.
//
//nolint:paralleltest // Replaces the process-wide tracer provider and logger.
func TestCleanupSaysWhatItLeft(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	lines := logtest.Capture(t)
	result := service.DatabaseCleanupResult{
		Sessions: service.DatabaseCleanupResourceResult{Deleted: 10, BatchLimitReached: true},
		Objects:  service.ObjectCleanupResult{Attempted: 5, Deleted: 2, Failed: 3},
	}

	ctx, recorded := decisiontest.Record(t.Context())

	err := runJob(ctx, 10, 1, func(context.Context) (cleaner, func() error, error) {
		return fakeCleaner{result: result}, func() error { return nil }, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	decisiontest.Want(t, recorded.Notes(),
		"followup_skipped cleanup_limit_reached resource=sessions", "followup_skipped object_deletion_put_off count=3")

	root := spans.GetSpans()[0]
	if !slices.Contains(root.Attributes, attribute.Int("job.decisions.followup_skipped", 2)) || len(root.Events) != 2 {
		t.Errorf("attributes = %v, events = %v", root.Attributes, root.Events)
	}

	if len(lines.With("decision")) != 0 {
		t.Errorf("a second line says what the run's own line does: %s", lines)
	}
}
