package metrics

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/YashedP/Anchor/internal/telemetry"
)

// EndReason is why a notification will be sent no more.
type EndReason string

const (
	EndedByOwner            EndReason = "owner"
	EndedByPushover         EndReason = "pushover"
	EndedDelivered          EndReason = "delivered"
	EndedGlobalPause        EndReason = "global_pause"
	EndedDeadline           EndReason = "deadline"
	EndedCatchUpGrace       EndReason = "catch_up_grace"
	EndedNoAllowedTime      EndReason = "no_allowed_time"
	EndedSuperseded         EndReason = "superseded"
	EndedRecoveryWindow     EndReason = "recovery_window"
	EndedRefused            EndReason = "refused"
	EndedCredentialsCleared EndReason = "credentials_cleared"
	EndedReminderChanged    EndReason = "reminder_changed"
	EndedReminderDeleted    EndReason = "reminder_deleted"
)

// ProviderOutcome is how one call to Pushover ended.
type ProviderOutcome string

const (
	ProviderOK      ProviderOutcome = "ok"
	ProviderRefused ProviderOutcome = "refused"
	ProviderLimited ProviderOutcome = "limited"
	ProviderFailed  ProviderOutcome = "failed"
)

// NotificationCreated counts one new notification. origin and state are the
// model's own words: automation, reminder or api, and queued, suppressed or
// completed.
func NotificationCreated(ctx context.Context, origin, state string) {
	telemetry.Counter("anchor.notifications.created", "Notifications created").Add(ctx, 1, metric.WithAttributes(
		attribute.String("origin", origin), attribute.String("state", state)))
}

// NotificationsEnded counts notifications that ended. state is the model's own
// word, such as missed or completed.
func NotificationsEnded(ctx context.Context, state string, reason EndReason, count int) {
	if count <= 0 {
		return
	}

	telemetry.Counter("anchor.notifications.ended", "Notifications that ended, by final state").Add(ctx, int64(count), metric.WithAttributes(
		attribute.String("state", state), attribute.String("reason", string(reason))))
}

// SchedulerLag records how long after its time a due rule was worked on. ruleKind
// is automation, one_time, birthday or expiration.
func SchedulerLag(ctx context.Context, ruleKind string, lag time.Duration) {
	telemetry.Histogram("anchor.scheduler.lag", "Time from a rule being due to the scheduler working on it", "s",
		1, 5, 15, 30, 60, 120, 300, 900, 3600, 14400, 86400, //nolint:mnd // Seconds: one tick is 30.
	).Record(ctx, max(0, lag).Seconds(), metric.WithAttributes(attribute.String("rule_kind", ruleKind)))
}

// ProviderCall records one call to Pushover, without the wait for a slot.
// operation is the name of the call's span.
func ProviderCall(ctx context.Context, operation string, outcome ProviderOutcome, took time.Duration) {
	telemetry.Histogram("anchor.provider.duration", "Time one call to Pushover took", "s",
		0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, //nolint:mnd // Seconds: the client gives up after 15.
	).Record(ctx, took.Seconds(), metric.WithAttributes(attribute.String("operation", operation), attribute.String("outcome", string(outcome))))
}

// Backlog records how much waits in one queue and for how long its oldest entry
// has. queue is one of the repository's fixed words.
func Backlog(ctx context.Context, queue string, waiting int64, oldest time.Duration) {
	backlogItems(ctx, queue, waiting)
	backlogOldest(ctx, queue, oldest)
}

func backlogItems(ctx context.Context, queue string, waiting int64) {
	gauge, err := telemetry.Meter().Int64Gauge("anchor.backlog.items", metric.WithDescription("Rules, prompts, deliveries and receipts that wait"))
	if err != nil {
		gauge = noop.Int64Gauge{}
	}

	gauge.Record(ctx, waiting, metric.WithAttributes(attribute.String("queue", queue)))
}

func backlogOldest(ctx context.Context, queue string, oldest time.Duration) {
	gauge, err := telemetry.Meter().Float64Gauge("anchor.backlog.oldest", metric.WithDescription("How long the oldest entry has waited"), metric.WithUnit("s"))
	if err != nil {
		gauge = noop.Float64Gauge{}
	}

	gauge.Record(ctx, max(0, oldest).Seconds(), metric.WithAttributes(attribute.String("queue", queue)))
}
