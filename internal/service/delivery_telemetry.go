package service

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/telemetry"
)

// Delivery tracing and metrics.
//
// A notification crosses several database-backed loops, so its life is not one
// trace. Each dispatch of a claimed delivery is one trace, "anchor.delivery",
// and the request that created the notification is another. Both carry
// anchor.notification_id, so a search for that id finds the whole story, and
// every log line inside them carries the trace id. The loops' own traces are in
// worker_telemetry.go, and the calls to Pushover have their spans in the
// pushover package.
//
// Ids go on spans and log lines only. Metric labels come from the fixed lists
// below.

const (
	notificationIDKey    = attribute.Key("anchor.notification_id")
	deliveryIDKey        = attribute.Key("anchor.delivery_id")
	deliveryCycleKey     = attribute.Key("anchor.delivery.cycle")
	deliveryAttemptKey   = attribute.Key("anchor.delivery.attempt")
	deliveryQueuedForKey = attribute.Key("anchor.delivery.queued_seconds")
	deliveryQueuedMSKey  = attribute.Key("anchor.delivery.queued_ms")
	deliveryOutcomeKey   = attribute.Key("outcome")
	deliveryUrgencyKey   = attribute.Key("urgency")
	deliveryErrorTypeKey = attribute.Key("error.type")
	providerNameKey      = attribute.Key("anchor.delivery.provider")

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

// noteDelivery puts a claimed delivery on its trace.
func noteDelivery(ctx context.Context, delivery *model.NotificationDelivery, now time.Time) {
	noteWork(ctx,
		notificationIDKey.String(delivery.NotificationID),
		deliveryIDKey.String(delivery.ID),
		userIDKey.String(delivery.UserID),
		deliveryCycleKey.Int(delivery.Cycle),
		deliveryUrgencyKey.String(urgencyLabel(delivery.Priority)),
		// Replaced when the dispatch reaches a result.
		deliveryOutcomeKey.String(string(deliveryOutcomeNotSent)),
		providerNameKey.String(delivery.Provider),
		deliveryQueuedForKey.Int64(int64(max(0, now.Sub(delivery.CreatedAt.Time)).Seconds())),
		attemptLagKey.Int64(int64(max(0, now.Sub(delivery.NextAttemptAt.Time)).Seconds())),
	)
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

	noteWork(ctx, deliveryOutcomeKey.String(string(outcome)))

	if safeErrorCode != "" {
		labels = append(labels, deliveryErrorTypeKey.String(safeErrorCode))
		noteWork(ctx, deliveryErrorTypeKey.String(safeErrorCode))
	}

	if outcome == deliveryOutcomeFailed || outcome == deliveryOutcomeSuspended {
		failWork(ctx)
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

// recordSend records how long one send call took, the wait for one of the
// client's two slots included. The call's own span leaves that wait out.
func (m deliveryInstruments) recordSend(ctx context.Context, started time.Time, failed bool) {
	outcome := sendOutcomeAccepted
	if failed {
		outcome = sendOutcomeError
	}

	m.sendDuration.Record(ctx, time.Since(started).Seconds(),
		metric.WithAttributes(deliveryOutcomeKey.String(outcome)))
}
