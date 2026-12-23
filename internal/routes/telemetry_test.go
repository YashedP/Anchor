package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/routes"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// TestRoutesRecordPatternAndTraceID runs a request through the real middleware
// chain, whose layers copy the request, and checks what monitoring sees.
//
//nolint:paralleltest // Replaces the process-wide OpenTelemetry providers and slog default.
func TestRoutesRecordPatternAndTraceID(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	reader := sdkmetric.NewManualReader()
	previousLogger := slog.Default()

	var logs bytes.Buffer

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	slog.SetDefault(slog.New(telemetry.NewLogHandler(slog.NewJSONHandler(&logs, nil), "routes-test", "development")))

	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
		slog.SetDefault(previousLogger)
	})

	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))

	const rawSlug = "post-8f2c1a77"

	for _, target := range []string{"/health", "/v1/content/blog/posts/" + rawSlug} {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}

	// The health check bypasses the chain, so the ten-second probe makes no trace.
	// The request's own steps, such as reading the post, are not counted here.
	ended := slices.DeleteFunc(spans.GetSpans(), func(span tracetest.SpanStub) bool { return span.SpanKind != trace.SpanKindServer })
	if len(ended) != 1 {
		t.Fatalf("exported %d spans, want 1 for the API request and none for /health", len(ended))
	}

	const wantRoute = "/v1/content/blog/posts/{slug}"

	if ended[0].Name != "GET "+wantRoute {
		t.Errorf("span name = %q, want %q", ended[0].Name, "GET "+wantRoute)
	}

	if labels := requestDurationRoutes(t, reader, rawSlug); len(labels) != 1 || labels[0] != wantRoute {
		t.Errorf("http.route labels = %v, want [%s]", labels, wantRoute)
	}

	requestLine := requestLogLine(t, logs.String())

	if requestLine == nil {
		t.Fatalf("no request log line in %q", logs.String())
	}

	if requestLine["trace_id"] != ended[0].SpanContext.TraceID().String() || requestLine["span_id"] != ended[0].SpanContext.SpanID().String() {
		t.Errorf("request log trace_id/span_id = %v/%v, want the server span's %s/%s",
			requestLine["trace_id"], requestLine["span_id"], ended[0].SpanContext.TraceID(), ended[0].SpanContext.SpanID())
	}

	if requestLine["service"] != "routes-test" || requestLine["env"] != "development" {
		t.Errorf("request log service/env = %v/%v", requestLine["service"], requestLine["env"])
	}
}

// requestDurationRoutes returns the http.route label of every
// http.server.request.duration series and fails if a label holds rawValue.
func requestDurationRoutes(t *testing.T, reader *sdkmetric.ManualReader, rawValue string) []string {
	t.Helper()

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	var routeLabels []string

	for _, scope := range collected.ScopeMetrics {
		for _, metric := range scope.Metrics {
			histogram, ok := metric.Data.(metricdata.Histogram[float64])
			if !ok || metric.Name != "http.server.request.duration" {
				continue
			}

			for _, point := range histogram.DataPoints {
				route, _ := point.Attributes.Value("http.route")
				routeLabels = append(routeLabels, route.AsString())

				for _, attr := range point.Attributes.ToSlice() {
					if strings.Contains(attr.Value.String(), rawValue) {
						t.Errorf("metric label %q holds the raw path value", attr.Key)
					}
				}
			}
		}
	}

	return routeLabels
}

// requestLogLine returns the request-logging middleware's line from JSON logs.
func requestLogLine(t *testing.T, logs string) map[string]any {
	t.Helper()

	var requestLine map[string]any

	for line := range strings.Lines(logs) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}

		if entry["msg"] == "http request" {
			requestLine = entry
		}
	}

	return requestLine
}
