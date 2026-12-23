package service

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry"
)

// Delivery tracing and metrics.
//
// A notification crosses several database-backed loops, so its life is not one
// trace. Each dispatch of a claimed delivery is one trace, "anchor.delivery",
// and the request that created the notification is another. Both carry
// anchor.notification_id, so a search for that id finds the whole story, and
// every log line inside them carries the trace id.
//
// Ids go on spans and log lines only. Metric labels come from the fixed lists
// below.

const (
	deliveryTracerName = "github.com/YashedP/Anchor/internal/service"

	notificationIDKey      = attribute.Key("anchor.notification_id")
	deliveryIDKey          = attribute.Key("anchor.delivery_id")
	deliveryCycleKey       = attribute.Key("anchor.delivery.cycle")
	deliveryAttemptKey     = attribute.Key("anchor.delivery.attempt")
	deliveryQueuedForKey   = attribute.Key("anchor.delivery.queued_seconds")
	deliveryOutcomeKey     = attribute.Key("outcome")
	deliveryUrgencyKey     = attribute.Key("urgency")
	deliveryErrorTypeKey   = attribute.Key("error.type")
	providerHTTPStatusKey  = attribute.Key("http.response.status_code")
	providerNameKey        = attribute.Key("anchor.delivery.provider")
	deliveryProviderSendOp = "pushover.send"

	// Pushover priorities, as newDelivery assigns them.
	pushoverPriorityImportant = 1
	pushoverPriorityEmergency = 2
)

// deliveryOutcome is the result of one dispatch. The list is fixed because the
// value is a metric label.
type deliveryOutcome string

const (
	// deliveryOutcomeAccepted: the provider took the message.
	deliveryOutcomeAccepted deliveryOutcome = "accepted"
	// deliveryOutcomeRetry: the send failed and another attempt is scheduled.
	deliveryOutcomeRetry deliveryOutcome = "retry_scheduled"
	// deliveryOutcomeSuspended: the provider refused the credentials; sends
	// wait until the owner replaces them.
	deliveryOutcomeSuspended deliveryOutcome = "suspended"
	// deliveryOutcomeFailed: the delivery is given up for good.
	deliveryOutcomeFailed deliveryOutcome = "failed"
	// deliveryOutcomeNotSent: nothing was sent this time, for example the
	// notification already ended or the owner has no usable integration. It
	// is recorded on the span only.
	deliveryOutcomeNotSent deliveryOutcome = "not_sent"

	sendOutcomeAccepted = "accepted"
	sendOutcomeError    = "error"
)

type deliveryInstruments struct {
	results      metric.Int64Counter
	sendDuration metric.Float64Histogram
	timeToAccept metric.Float64Histogram
}

// sendDurationBuckets are seconds; the provider client times out at 15.
func sendDurationBuckets() []float64 {
	return []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30}
}

// timeToAcceptBuckets are seconds, from the dispatcher's one-second poll up to
// the 24-hour provider recovery window.
func timeToAcceptBuckets() []float64 {
	return []float64{1, 2, 5, 10, 30, 60, 120, 300, 900, 1800, 3600, 14400, 86400}
}

// newDeliveryInstruments creates the delivery metrics. A failed creation
// leaves a no-op instrument: monitoring never breaks a delivery.
func newDeliveryInstruments() deliveryInstruments {
	meter := telemetry.Meter()

	// Errors are ignored on purpose: the API returns a usable no-op instrument
	// alongside any error.
	sendDuration, _ := meter.Float64Histogram("anchor.delivery.send.duration",
		metric.WithDescription("Time one send call to the delivery provider took"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(sendDurationBuckets()...),
	)
	timeToAccept, _ := meter.Float64Histogram("anchor.delivery.time_to_accept",
		metric.WithDescription("Time from a delivery being queued to the provider accepting it, retries included"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(timeToAcceptBuckets()...),
	)

	return deliveryInstruments{
		results:      telemetry.Counter("anchor.delivery.results", "Delivery dispatches by outcome"),
		sendDuration: sendDuration,
		timeToAccept: timeToAccept,
	}
}

// urgencyLabel maps a delivery's provider priority back to its urgency name.
func urgencyLabel(priority int) string {
	switch priority {
	case pushoverPriorityEmergency:
		return string(model.UrgencyEmergency)
	case pushoverPriorityImportant:
		return string(model.UrgencyImportant)
	default:
		return string(model.UrgencyRoutine)
	}
}

// startDeliverySpan opens the trace for one claimed delivery. It is called
// only after a claim succeeds, so the dispatcher's empty one-second polls make
// no traces.
//
//nolint:ireturn,spancheck // The OpenTelemetry API hands out spans as interfaces; endDeliverySpan ends this one.
func startDeliverySpan(ctx context.Context, delivery *model.NotificationDelivery, now time.Time) (context.Context, trace.Span) {
	return otel.Tracer(deliveryTracerName).Start(ctx, "anchor.delivery",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			notificationIDKey.String(delivery.NotificationID),
			deliveryIDKey.String(delivery.ID),
			deliveryCycleKey.Int(delivery.Cycle),
			deliveryUrgencyKey.String(urgencyLabel(delivery.Priority)),
			// Replaced when the dispatch reaches a result.
			deliveryOutcomeKey.String(string(deliveryOutcomeNotSent)),
			providerNameKey.String(delivery.Provider),
			deliveryQueuedForKey.Int64(int64(max(0, now.Sub(delivery.CreatedAt.Time)).Seconds())),
		),
	)
}

// endDeliverySpan closes the dispatch trace. An error that escapes the
// dispatch marks the span failed without putting the error text, which may
// name provider details, on it.
func endDeliverySpan(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, "delivery dispatch failed")
	}

	span.End()
}

// recordOutcome puts the dispatch result on the span and counts it.
// safeErrorCode is one of the fixed codes from deliveryFailureCode, or empty.
func (m deliveryInstruments) recordOutcome(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	outcome deliveryOutcome,
	safeErrorCode string,
) {
	urgency := urgencyLabel(delivery.Priority)
	labels := []attribute.KeyValue{
		deliveryOutcomeKey.String(string(outcome)),
		deliveryUrgencyKey.String(urgency),
	}

	span := trace.SpanFromContext(ctx)
	span.SetAttributes(deliveryOutcomeKey.String(string(outcome)))

	if safeErrorCode != "" {
		labels = append(labels, deliveryErrorTypeKey.String(safeErrorCode))
		span.SetAttributes(deliveryErrorTypeKey.String(safeErrorCode))
	}

	if outcome == deliveryOutcomeFailed || outcome == deliveryOutcomeSuspended {
		span.SetStatus(codes.Error, safeErrorCode)
	}

	m.results.Add(ctx, 1, metric.WithAttributes(labels...))
}

// recordAccepted records how long the delivery waited from being
// queued to the provider accepting it.
func (m deliveryInstruments) recordAccepted(ctx context.Context, delivery *model.NotificationDelivery, accepted time.Time) {
	waited := max(0, accepted.Sub(delivery.CreatedAt.Time))

	m.timeToAccept.Record(ctx, waited.Seconds(),
		metric.WithAttributes(deliveryUrgencyKey.String(urgencyLabel(delivery.Priority))))
}

// startProviderSendSpan opens the span around the provider call. The provider
// client is not instrumented at the HTTP layer on purpose: Pushover is a third
// party, so it gets no traceparent header, and its URLs can hold receipt ids.
//
//nolint:ireturn,spancheck // The OpenTelemetry API hands out spans as interfaces; endProviderSendSpan ends this one.
func startProviderSendSpan(ctx context.Context) (context.Context, trace.Span) {
	return otel.Tracer(deliveryTracerName).Start(ctx, deliveryProviderSendOp, trace.WithSpanKind(trace.SpanKindClient))
}

// endProviderSendSpan closes the provider span and records the call's
// duration. httpStatus is zero when no response arrived; safeErrorCode is
// empty on success.
func (m deliveryInstruments) endProviderSendSpan(ctx context.Context, span trace.Span, started time.Time, httpStatus int, safeErrorCode string) {
	outcome := sendOutcomeAccepted

	if httpStatus != 0 {
		span.SetAttributes(providerHTTPStatusKey.Int(httpStatus))
	}

	if safeErrorCode != "" {
		outcome = sendOutcomeError

		span.SetAttributes(deliveryErrorTypeKey.String(safeErrorCode))
		span.SetStatus(codes.Error, safeErrorCode)
	}

	span.End()

	m.sendDuration.Record(ctx, time.Since(started).Seconds(),
		metric.WithAttributes(deliveryOutcomeKey.String(outcome)))
}

// markNotificationCreated ties the creating request to the notification: the
// request span gets the id that every later delivery trace carries.
func markNotificationCreated(ctx context.Context, notification *model.Notification) {
	trace.SpanFromContext(ctx).SetAttributes(notificationIDKey.String(notification.ID))
}
