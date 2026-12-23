//nolint:testpackage // Same-package tests swap in-memory exporters behind the private provider builder.
package telemetry

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	_ "modernc.org/sqlite"
)

const (
	testService = "boilerplate-test"
	testEnv     = "development"
	// unreachableEndpoint is a loopback port nothing listens on: the
	// connection is refused at once and no packet leaves the machine.
	unreachableEndpoint = "http://127.0.0.1:1"
)

type contextKey struct{}

// inMemory is a provider set whose spans and metrics stay in the test process.
type inMemory struct {
	*providers

	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
}

func newInMemory(t *testing.T) inMemory {
	t.Helper()

	spans := tracetest.NewInMemoryExporter()
	reader := sdkmetric.NewManualReader()
	sdk := buildProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv}, spans, reader)

	t.Cleanup(func() { sdk.shutdown(context.Background()) })

	return inMemory{providers: sdk, spans: spans, reader: reader}
}

func (m inMemory) middleware() func(http.Handler) http.Handler {
	return newHTTPMiddleware(newMiddlewareOptions(nil),
		otelhttp.WithTracerProvider(m.tracer),
		otelhttp.WithMeterProvider(m.meter),
		otelhttp.WithPropagators(propagation.TraceContext{}),
	)
}

func (m inMemory) endedSpans(t *testing.T) tracetest.SpanStubs {
	t.Helper()

	if err := m.tracer.ForceFlush(context.Background()); err != nil {
		t.Fatalf("ForceFlush() error = %v", err)
	}

	return m.spans.GetSpans()
}

// requestDurationAttributes returns the label sets recorded for the standard
// http.server.request.duration metric.
func (m inMemory) requestDurationAttributes(t *testing.T) []attribute.Set {
	t.Helper()

	var collected metricdata.ResourceMetrics
	if err := m.reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	var sets []attribute.Set

	for _, scope := range collected.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name != "http.server.request.duration" {
				continue
			}

			histogram, ok := metric.Data.(metricdata.Histogram[float64])
			if !ok {
				t.Fatalf("http.server.request.duration data = %T, want a float64 histogram", metric.Data)
			}

			for _, point := range histogram.DataPoints {
				sets = append(sets, point.Attributes)
			}
		}
	}

	return sets
}

// copyRequest stands in for the app middleware between the instrumentation and
// the mux, which replace the request with a copy.
func copyRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, true)))
	})
}

func testMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/goals/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/reset/{token}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/{path...}", http.NotFound)

	return mux
}

func serve(handler http.Handler, method, target string, header http.Header) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	maps.Copy(request.Header, header)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	return response
}

func logLine(t *testing.T, buffer *bytes.Buffer) map[string]any {
	t.Helper()

	var line map[string]any
	if err := json.Unmarshal(buffer.Bytes(), &line); err != nil {
		t.Fatalf("log output %q is not one JSON object: %v", buffer.String(), err)
	}

	return line
}

func spanAttribute(span tracetest.SpanStub, key string) (string, bool) {
	for _, attr := range span.Attributes {
		if string(attr.Key) == key {
			return attr.Value.String(), true
		}
	}

	return "", false
}

func TestLogLineCarriesServiceAndEnvWithoutTrace(t *testing.T) {
	t.Parallel()

	var buffer bytes.Buffer

	logger := slog.New(NewLogHandler(slog.NewJSONHandler(&buffer, nil), testService, testEnv))
	logger.InfoContext(context.Background(), "scheduled scan finished", "board_key", "acme")

	line := logLine(t, &buffer)

	for _, key := range []string{"time", "level", "msg"} {
		if _, ok := line[key]; !ok {
			t.Errorf("log line misses slog default key %q: %v", key, line)
		}
	}

	if line["service"] != testService || line["env"] != testEnv {
		t.Errorf("service = %v, env = %v, want %q and %q", line["service"], line["env"], testService, testEnv)
	}

	if line["msg"] != "scheduled scan finished" || line["board_key"] != "acme" {
		t.Errorf("log line lost its own fields: %v", line)
	}

	for _, key := range []string{"trace_id", "span_id"} {
		if _, ok := line[key]; ok {
			t.Errorf("log line outside a trace carries %q: %v", key, line)
		}
	}
}

func TestLogLineCarriesTraceIDsInsideSpan(t *testing.T) {
	t.Parallel()

	sdk := newInMemory(t)

	ctx, span := sdk.tracer.Tracer("test").Start(context.Background(), "operation")
	defer span.End()

	var buffer bytes.Buffer

	// A logger derived with With must keep adding the ids.
	logger := slog.New(NewLogHandler(slog.NewJSONHandler(&buffer, nil), testService, testEnv)).With("component", "scanner")
	logger.WarnContext(ctx, "scan slow")

	line := logLine(t, &buffer)
	spanContext := span.SpanContext()

	if line["trace_id"] != spanContext.TraceID().String() {
		t.Errorf("trace_id = %v, want %s", line["trace_id"], spanContext.TraceID())
	}

	if line["span_id"] != spanContext.SpanID().String() {
		t.Errorf("span_id = %v, want %s", line["span_id"], spanContext.SpanID())
	}

	if line["service"] != testService || line["env"] != testEnv || line["component"] != "scanner" {
		t.Errorf("log line inside a trace lost fixed fields: %v", line)
	}
}

func TestExportIsOffWithoutEndpoint(t *testing.T) {
	t.Parallel()

	for _, endpoint := range []string{"", "   "} {
		sdk := newProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv, Endpoint: endpoint})
		if sdk.exporting {
			t.Errorf("endpoint %q: export is on, want off", endpoint)
		}

		// Spans still get ids, so log lines keep trace_id with export off.
		_, span := sdk.tracer.Tracer("test").Start(context.Background(), "operation")
		if !span.SpanContext().IsValid() {
			t.Errorf("endpoint %q: span has no ids", endpoint)
		}

		span.End()
		sdk.shutdown(context.Background())
	}
}

func TestExportIsOnWithEndpoint(t *testing.T) {
	t.Parallel()

	sdk := newProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv, Endpoint: unreachableEndpoint + "/"})
	if !sdk.exporting {
		t.Fatal("export is off with an endpoint set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	sdk.shutdown(ctx)
}

func TestRouteLabelIsThePatternNotTheRawPath(t *testing.T) {
	t.Parallel()

	sdk := newInMemory(t)
	handler := sdk.middleware()(copyRequest(RouteMiddleware(testMux())))

	const rawID = "8f2c1a77"

	response := serve(handler, http.MethodGet, "/v1/goals/"+rawID+"?code=oauth-secret", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}

	if response := serve(handler, http.MethodGet, "/no/such/page/"+rawID, nil); response.Code != http.StatusNotFound {
		t.Fatalf("unmatched status = %d, want 404", response.Code)
	}

	sets := sdk.requestDurationAttributes(t)
	if len(sets) != 2 {
		t.Fatalf("http.server.request.duration has %d label sets, want 2: %v", len(sets), sets)
	}

	routes := map[string]bool{}

	for _, set := range sets {
		route, _ := set.Value("http.route")
		routes[route.AsString()] = true

		for _, attr := range set.ToSlice() {
			switch string(attr.Key) {
			case "http.request.method", "http.response.status_code", "http.route":
			default:
				t.Errorf("metric carries unexpected label %q", attr.Key)
			}

			if strings.Contains(attr.Value.String(), rawID) {
				t.Errorf("metric label %q holds the raw path value: %q", attr.Key, attr.Value.String())
			}
		}
	}

	if !routes["/v1/goals/{id}"] || !routes["/{path...}"] {
		t.Errorf("http.route values = %v, want the patterns /v1/goals/{id} and /{path...}", routes)
	}

	spans := sdk.endedSpans(t)
	if len(spans) != 2 {
		t.Fatalf("exported %d spans, want 2", len(spans))
	}

	span := spans[0]
	if span.Name != "GET /v1/goals/{id}" {
		t.Errorf("span name = %q, want %q", span.Name, "GET /v1/goals/{id}")
	}

	if route, _ := spanAttribute(span, "http.route"); route != "/v1/goals/{id}" {
		t.Errorf("span http.route = %q, want /v1/goals/{id}", route)
	}

	for _, attr := range span.Attributes {
		if strings.Contains(attr.Value.String(), "oauth-secret") {
			t.Errorf("span attribute %q leaks the query string: %q", attr.Key, attr.Value.String())
		}
	}

	if query, ok := spanAttribute(span, "url.query"); !ok || query != redactedValue {
		t.Errorf("span url.query = %q (present %t), want %q", query, ok, redactedValue)
	}
}

func TestSpanPathIsThePatternForTokenRoutes(t *testing.T) {
	t.Parallel()

	sdk := newInMemory(t)
	handler := sdk.middleware()(copyRequest(RouteMiddleware(testMux())))

	const rawValue = "raw-reset-token"

	if response := serve(handler, http.MethodPost, "/v1/reset/"+rawValue, nil); response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", response.Code)
	}

	spans := sdk.endedSpans(t)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}

	for _, attr := range spans[0].Attributes {
		if strings.Contains(attr.Value.String(), rawValue) {
			t.Errorf("span attribute %q holds the raw token: %q", attr.Key, attr.Value.String())
		}
	}

	if path, _ := spanAttribute(spans[0], "url.path"); path != "/v1/reset/{token}" {
		t.Errorf("span url.path = %q, want the pattern", path)
	}
}

func TestIncomingTraceparentContinuesTheTrace(t *testing.T) {
	t.Parallel()

	sdk := newInMemory(t)
	handler := sdk.middleware()(copyRequest(RouteMiddleware(testMux())))

	const (
		callerTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		// The caller marks the trace unsampled; every trace is kept anyway.
		traceparent = "00-" + callerTraceID + "-00f067aa0ba902b7-00"
	)

	serve(handler, http.MethodGet, "/v1/goals/1", http.Header{"Traceparent": {traceparent}})

	spans := sdk.endedSpans(t)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1 even when the caller sent sampled=0", len(spans))
	}

	if got := spans[0].SpanContext.TraceID().String(); got != callerTraceID {
		t.Errorf("trace id = %s, want the caller's %s", got, callerTraceID)
	}
}

func TestAppServesWhenCollectorIsUnreachable(t *testing.T) {
	t.Parallel()

	// Real OTLP exporters pointed at a refused loopback port.
	sdk := newProviders(context.Background(), Config{ServiceName: testService, Environment: testEnv, Endpoint: unreachableEndpoint})
	if !sdk.exporting {
		t.Fatal("export is off with an endpoint set")
	}

	handler := newHTTPMiddleware(newMiddlewareOptions(nil),
		otelhttp.WithTracerProvider(sdk.tracer),
		otelhttp.WithMeterProvider(sdk.meter),
	)(copyRequest(RouteMiddleware(testMux())))

	const (
		requests      = 200
		flushDeadline = 300 * time.Millisecond
	)

	started := time.Now()

	for range requests {
		if response := serve(handler, http.MethodGet, "/v1/goals/1", nil); response.Code != http.StatusOK {
			t.Fatalf("status = %d with the Collector unreachable, want 200", response.Code)
		}
	}

	// Force the failing export while requests are still being served.
	flushCtx, cancelFlush := context.WithTimeout(context.Background(), flushDeadline)
	defer cancelFlush()

	if err := sdk.tracer.ForceFlush(flushCtx); err == nil {
		t.Error("ForceFlush() to a refused port reported no error; the export did not run")
	}

	if response := serve(handler, http.MethodGet, "/v1/goals/2", nil); response.Code != http.StatusOK {
		t.Fatalf("status after a failed export = %d, want 200", response.Code)
	}

	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("serving %d requests took %s with the Collector unreachable", requests, elapsed)
	}

	// Shutdown keeps to its deadline with unsent spans and no Collector. The
	// test passes a shorter one than the production five seconds to stay quick.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), flushDeadline)
	defer cancelShutdown()

	shutdownStarted := time.Now()

	sdk.shutdown(shutdownCtx)

	if elapsed := time.Since(shutdownStarted); elapsed > flushDeadline+time.Second {
		t.Errorf("shutdown took %s past a %s deadline", elapsed, flushDeadline)
	}
}

func TestErrorHandlerSpacesOutRepeatedFailures(t *testing.T) {
	t.Parallel()

	handler := newErrorHandler()
	handler.Handle(nil)

	if !handler.lastLogged.IsZero() {
		t.Fatal("a nil error was logged")
	}

	failure := errors.New("collector unreachable") //nolint:err113 // A one-off error value is the input under test.
	for range 3 {
		handler.Handle(failure)
	}

	if handler.suppressed != 2 {
		t.Errorf("suppressed = %d, want 2 of 3 failures inside the interval held back", handler.suppressed)
	}
}

// TestGlobalWiring covers what Setup installs process-wide, so it does not run
// in parallel with itself and restores the globals it replaces.
//
//nolint:paralleltest // Setup replaces process-wide OpenTelemetry globals.
func TestGlobalWiring(t *testing.T) {
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	shutdown := Setup(context.Background(), Config{ServiceName: testService, Environment: testEnv})
	t.Cleanup(shutdown)

	t.Run("outbound calls send traceparent", checkOutboundTraceparent)
	t.Run("database queries are traced only inside a trace and never with their arguments", checkDatabaseSpans)
}

func checkOutboundTraceparent(t *testing.T) {
	ctx, span := otel.Tracer("test").Start(context.Background(), "caller")
	defer span.End()

	var sent http.Header

	transport := HTTPTransport(roundTripFunc(func(request *http.Request) (*http.Response, error) {
		sent = request.Header.Clone()

		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: request}, nil
	}))

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://anchor.internal/v1/ping?token=secret", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext() error = %v", err)
	}

	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}

	_ = response.Body.Close()

	traceparent := sent.Get("Traceparent")
	if !strings.Contains(traceparent, span.SpanContext().TraceID().String()) {
		t.Errorf("outbound traceparent = %q, want the caller's trace id %s", traceparent, span.SpanContext().TraceID())
	}

	if baggage := sent.Get("Baggage"); baggage != "" {
		t.Errorf("outbound baggage = %q, want none", baggage)
	}
}

func checkDatabaseSpans(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	otel.SetTracerProvider(tracer)

	opened, err := OpenDB("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("OpenDB() error = %v", err)
	}

	// A plain pool only lends its uninstrumented driver to the connector.
	plain, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}

	defer func() { _ = plain.Close() }()

	pools := map[string]*sql.DB{
		"OpenDB":          opened,
		"OpenDBConnector": OpenDBConnector(memoryConnector{driver: plain.Driver()}, "sqlite"),
	}

	for name, database := range pools {
		t.Run(name, func(t *testing.T) {
			defer func() { _ = database.Close() }()

			spans.Reset()
			checkQuerySpans(t, tracer, spans, database)
		})
	}
}

// memoryConnector opens in-memory SQLite connections through a driver.
type memoryConnector struct {
	driver driver.Driver
}

func (c memoryConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(":memory:")
	if err != nil {
		return nil, fmt.Errorf("open in-memory connection: %w", err)
	}

	return conn, nil
}

func (c memoryConnector) Driver() driver.Driver {
	return c.driver
}

func checkQuerySpans(t *testing.T, tracer *sdktrace.TracerProvider, spans *tracetest.InMemoryExporter, database *sql.DB) {
	t.Helper()

	const argument = "secret-argument"

	var echoed string

	// No span in the context: background work stays untraced.
	if err := database.QueryRowContext(context.Background(), "SELECT ?", argument).Scan(&echoed); err != nil {
		t.Fatalf("query outside a trace error = %v", err)
	}

	if got := spans.GetSpans(); len(got) != 0 {
		t.Fatalf("query outside a trace exported %d spans, want none", len(got))
	}

	ctx, parent := tracer.Tracer("test").Start(context.Background(), "request")

	if err := database.QueryRowContext(ctx, "SELECT ?", argument).Scan(&echoed); err != nil {
		t.Fatalf("query inside a trace error = %v", err)
	}

	parent.End()

	var querySpans int

	for _, span := range spans.GetSpans() {
		if span.SpanKind != trace.SpanKindClient {
			continue
		}

		querySpans++

		if span.Parent.TraceID() != parent.SpanContext().TraceID() {
			t.Errorf("database span %q is not part of the request trace", span.Name)
		}

		if text, _ := spanAttribute(span, "db.query.text"); text != "SELECT ?" {
			t.Errorf("database span query text = %q, want the statement with its placeholder", text)
		}

		for _, attr := range span.Attributes {
			if strings.Contains(attr.Value.String(), argument) {
				t.Errorf("database span attribute %q holds the argument value", attr.Key)
			}
		}
	}

	if querySpans == 0 {
		t.Fatal("query inside a trace exported no database span")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
