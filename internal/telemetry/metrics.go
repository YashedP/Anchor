package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

const meterName = "app"

// Meter returns the meter for metrics the app defines itself.
//
// Label rule: an attribute value must come from a short fixed list written in
// the code, such as a status or a platform. Never use an id, an email address,
// a URL, a raw path or an error message: every distinct value becomes a new
// time series, and Prometheus runs out of memory. Ids belong in logs and traces.
//
// Never name an attribute job or instance: Prometheus sets both on every
// series, and its value replaces the app's.
//
//nolint:ireturn // The OpenTelemetry API hands out meters and instruments as interfaces.
func Meter() metric.Meter {
	return otel.Meter(meterName)
}

// Counter returns a counter for app-defined events, for example
// Counter("goals.completed", "Goals completed"). Prometheus shows it as
// goals_completed_total. Labels follow the rule on Meter.
//
//nolint:ireturn // The OpenTelemetry API hands out meters and instruments as interfaces.
func Counter(name, description string) metric.Int64Counter {
	counter, err := Meter().Int64Counter(name, metric.WithDescription(description))
	if err != nil {
		slog.Warn("metric not created", "metric", name, "error", err.Error())

		return noop.Int64Counter{}
	}

	return counter
}

// Histogram returns a histogram for app-defined measurements in the given
// unit, "s" for durations. Labels follow the rule on Meter. Without boundaries
// the buckets are OpenTelemetry's defaults, which suit milliseconds; pass
// boundaries for anything measured in seconds.
//
//nolint:ireturn // The OpenTelemetry API hands out meters and instruments as interfaces.
func Histogram(name, description, unit string, boundaries ...float64) metric.Float64Histogram {
	options := []metric.Float64HistogramOption{metric.WithDescription(description), metric.WithUnit(unit)}
	if len(boundaries) > 0 {
		options = append(options, metric.WithExplicitBucketBoundaries(boundaries...))
	}

	histogram, err := Meter().Float64Histogram(name, options...)
	if err != nil {
		slog.Warn("metric not created", "metric", name, "error", err.Error())

		return noop.Float64Histogram{}
	}

	return histogram
}
