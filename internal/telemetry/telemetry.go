// Package telemetry is the one shared setup for logs, traces and metrics.
//
// Logs stay on stdout as slog lines and are collected from Docker's log
// files; this package only adds the fields that tie a line to its service and
// trace. Traces and metrics leave over OTLP/HTTP when an endpoint is
// configured. Telemetry never fails a request or a start-up: every failure
// here is logged and the app carries on without the data.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	// shutdownTimeout bounds the final flush so an unreachable Collector
	// cannot hold up process exit.
	shutdownTimeout = 5 * time.Second
	// exportTimeout bounds one background export attempt, retries included.
	exportTimeout = 10 * time.Second

	tracesPath  = "/v1/traces"
	metricsPath = "/v1/metrics"
)

// Config names the process and where its telemetry goes.
type Config struct {
	// ServiceName is OTEL_SERVICE_NAME: the service.name resource attribute.
	ServiceName string
	// Environment is APP_ENV: the deployment.environment.name resource attribute.
	Environment string
	// Endpoint is OTEL_EXPORTER_OTLP_ENDPOINT, the Collector's OTLP/HTTP base
	// URL such as http://otelcol-agent:4318. Empty turns export off, and so
	// does a value that is not an http or https URL with a host.
	Endpoint string
}

// providers holds the SDK objects one process owns.
type providers struct {
	tracer    *sdktrace.TracerProvider
	meter     *sdkmetric.MeterProvider
	exporting bool
}

// Setup installs the global tracer provider, meter provider and W3C
// trace-context propagator, and returns the function that flushes and stops
// them. Call it once at start-up, after logger.Init, and defer the result.
//
// With no endpoint, spans still get ids, so log lines carry trace_id, but
// nothing is recorded or sent. A Collector that is down or unreachable only
// costs the telemetry: exports run in the background from bounded queues.
func Setup(ctx context.Context, cfg Config) func() {
	otel.SetErrorHandler(newErrorHandler())
	// OpenTelemetry's own diagnostics go through slog, not plain text on stderr.
	otel.SetLogger(newInternalLogger())

	sdk := newProviders(ctx, cfg)

	otel.SetTracerProvider(sdk.tracer)
	otel.SetMeterProvider(sdk.meter)
	otel.SetTextMapPropagator(propagation.TraceContext{})

	return func() {
		// The start-up context is already cancelled at exit, so detach from it.
		sdk.shutdown(context.WithoutCancel(ctx))
	}
}

func newProviders(ctx context.Context, cfg Config) *providers {
	endpoint, err := parseEndpoint(cfg.Endpoint)
	if err != nil {
		// The exporters would not fail on this value: they would fall back to
		// localhost. Export stays off instead, and the line says why.
		slog.WarnContext(ctx, "telemetry export disabled: OTEL_EXPORTER_OTLP_ENDPOINT is not valid",
			"error", err.Error())

		return buildProviders(ctx, cfg, nil, nil)
	}

	if endpoint == nil {
		return buildProviders(ctx, cfg, nil, nil)
	}

	if endpoint.Port() == grpcPort {
		slog.WarnContext(ctx, "OTEL_EXPORTER_OTLP_ENDPOINT uses port 4317, the usual OTLP gRPC port; "+
			"export here is OTLP over HTTP, usually port 4318")
	}

	var (
		spans  sdktrace.SpanExporter
		reader sdkmetric.Reader
	)

	// Creating an OTLP/HTTP exporter does not connect, so a Collector that is
	// down cannot delay start-up.
	traceOptions := []otlptracehttp.Option{otlptracehttp.WithEndpointURL(endpoint.JoinPath(tracesPath).String())}
	if client := exportClient("TRACES"); client != nil {
		traceOptions = append(traceOptions, otlptracehttp.WithHTTPClient(client))
	}

	traceExporter, err := otlptracehttp.New(ctx, traceOptions...)
	if err != nil {
		slog.WarnContext(ctx, "trace export disabled", "error", err.Error())
	} else {
		spans = traceExporter
	}

	metricOptions := []otlpmetrichttp.Option{otlpmetrichttp.WithEndpointURL(endpoint.JoinPath(metricsPath).String())}
	if client := exportClient("METRICS"); client != nil {
		metricOptions = append(metricOptions, otlpmetrichttp.WithHTTPClient(client))
	}

	metricExporter, err := otlpmetrichttp.New(ctx, metricOptions...)
	if err != nil {
		slog.WarnContext(ctx, "metric export disabled", "error", err.Error())
	} else {
		reader = sdkmetric.NewPeriodicReader(metricExporter, sdkmetric.WithTimeout(exportTimeout))
	}

	return buildProviders(ctx, cfg, spans, reader)
}

// buildProviders assembles the SDK around the given exporter and reader. A nil
// exporter or reader leaves that signal unexported. Tests pass in-memory ones.
func buildProviders(ctx context.Context, cfg Config, spans sdktrace.SpanExporter, reader sdkmetric.Reader) *providers {
	res := newResource(ctx, cfg)

	// Every trace is kept: the sampler ignores a caller's sampled flag, so an
	// outside client cannot switch tracing off.
	tracerOptions := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	}
	if spans != nil {
		tracerOptions = append(tracerOptions,
			sdktrace.WithSpanProcessor(redactingProcessor{}),
			sdktrace.WithSpanProcessor(newJobSpanProcessor(
				sdktrace.NewBatchSpanProcessor(spans, sdktrace.WithExportTimeout(exportTimeout)),
			)),
		)
	}

	meterOptions := []sdkmetric.Option{
		sdkmetric.WithResource(res),
		sdkmetric.WithView(httpServerMetricView()),
	}
	if reader != nil {
		meterOptions = append(meterOptions, sdkmetric.WithReader(reader))
	}

	return &providers{
		tracer:    sdktrace.NewTracerProvider(tracerOptions...),
		meter:     sdkmetric.NewMeterProvider(meterOptions...),
		exporting: spans != nil || reader != nil,
	}
}

func newResource(ctx context.Context, cfg Config) *resource.Resource {
	res, err := resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
		resource.WithAttributes(
			attribute.String("service.name", cfg.ServiceName),
			attribute.String("service.version", Version()),
			attribute.String("deployment.environment.name", cfg.Environment),
		),
	)
	if err != nil {
		slog.WarnContext(ctx, "telemetry resource incomplete", "error", err.Error())
	}

	if res == nil {
		return resource.Empty()
	}

	return res
}

// httpServerMetricView keeps HTTP server metrics to labels with a short fixed
// set of values. The Host header and protocol details are dropped: a client
// chooses the Host header, so it must never become a label.
func httpServerMetricView() sdkmetric.View {
	return sdkmetric.NewView(
		sdkmetric.Instrument{Name: "http.server.*"},
		sdkmetric.Stream{AttributeFilter: attribute.NewAllowKeysFilter(
			"http.request.method",
			"http.response.status_code",
			"http.route",
			"error.type",
		)},
	)
}

func (p *providers) shutdown(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()

	// Side by side, so each signal has the whole deadline: a Collector that
	// is slow to take the last spans cannot use up the time metrics need.
	var (
		tracerErr, meterErr error
		flushes             sync.WaitGroup
	)

	flushes.Go(func() { tracerErr = p.tracer.Shutdown(ctx) })
	flushes.Go(func() { meterErr = p.meter.Shutdown(ctx) })
	flushes.Wait()

	err := errors.Join(tracerErr, meterErr)
	if err != nil {
		slog.WarnContext(ctx, "telemetry shutdown incomplete", "error", err.Error())
	}
}
