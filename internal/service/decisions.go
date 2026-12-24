package service

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

// The choices of the loops and of the requests that change notifications
// (docs/guides/investigating.md, "Decisions"). A choice that has a line of its own
// is LoggedElsewhere. Nothing here can fail or change what happens. No fact holds
// a title, a message, a rule's name or a timezone.

// notificationFacts are the ids of a notification.
func notificationFacts(notification *model.Notification) []decision.Fact {
	facts := []decision.Fact{
		decision.ID("notification_id", notification.ID),
		decision.ID("user_id", notification.UserID),
		decision.Name("origin", string(notification.Origin)),
	}
	if notification.RuleID != nil {
		facts = append(facts, decision.ID("rule_id", *notification.RuleID))
	}

	return facts
}

func deliveryFacts(delivery *model.NotificationDelivery) []decision.Fact {
	return []decision.Fact{
		decision.ID("notification_id", delivery.NotificationID),
		decision.ID("delivery_id", delivery.ID),
		decision.ID("user_id", delivery.UserID),
		decision.Int("cycle", delivery.Cycle),
	}
}

// decided records a choice about a notification, with its ids.
func decided(ctx context.Context, notification *model.Notification, note decision.Note) {
	decision.Record(decision.With(ctx, notificationFacts(notification)...), note)
}

// changedMeanwhile records a lost race: another write, such as the owner's answer,
// changed the notification first.
func changedMeanwhile(ctx context.Context) {
	noteOutcome(ctx, outcomeConflict, "")
	decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "changed_meanwhile"))
}

// heldNote says why something due waits. reason is one of hold's.
func heldNote(reason string, facts ...decision.Fact) decision.Note {
	switch reason {
	case reasonNoIntegration:
		return decision.New(vocabulary.DeliveryHeld, "no_integration", facts...)
	case reasonUnhealthy:
		return decision.New(vocabulary.DeliveryHeld, "connection_unhealthy", facts...)
	default:
		return decision.New(vocabulary.DeliveryHeld, "credentials_unreadable", facts...)
	}
}

// receiptHeldNote says why a receipt was left for the next pass.
func receiptHeldNote(reason string, facts ...decision.Fact) decision.Note {
	switch reason {
	case reasonProviderTemporary:
		return decision.New(decision.FollowupSkipped, "pushover_unavailable", facts...)
	case reasonNoIntegration:
		return decision.New(decision.FollowupSkipped, "receipt_credentials_missing", facts...)
	default:
		return decision.New(decision.FollowupSkipped, "receipt_credentials_unreadable", facts...)
	}
}

// deferPrompt records that quiet hours or a delivery window moved a prompt, with
// the local clock times of the settings that did. Whose clock is not recorded.
func deferPrompt(
	ctx context.Context,
	notification *model.Notification,
	settings *model.AnchorSettings,
	delayedBy string,
	until timestamp.Time,
	urgency model.Urgency,
) {
	facts := []decision.Fact{decision.Time("until", until.Time), decision.Name("urgency", string(urgency))}
	quiet, window := quietHoursFacts(settings), deliveryWindowFacts(notification)

	switch delayedBy {
	case "quiet_hours_and_delivery_window":
		decision.Record(ctx, decision.New(vocabulary.PromptDeferred, "quiet_hours_and_delivery_window", slices.Concat(facts, quiet, window)...))
	case "delivery_window":
		decision.Record(ctx, decision.New(vocabulary.PromptDeferred, "delivery_window", append(facts, window...)...))
	default:
		decision.Record(ctx, decision.New(vocabulary.PromptDeferred, "quiet_hours", append(facts, quiet...)...))
	}
}

// allowedTimeFacts are the rules that left no time before a deadline.
func allowedTimeFacts(notification *model.Notification, settings *model.AnchorSettings, deadline *timestamp.Time) []decision.Fact {
	facts := []decision.Fact{decision.Name("deadline_at", atOrNone(deadline)), decision.Bool("quiet_enabled", settings.QuietEnabled)}
	facts = append(facts, quietHoursFacts(settings)...)

	return append(facts, deliveryWindowFacts(notification)...)
}

// quietHoursFacts are the owner's quiet hours, such as "22:00-06:00", if they are on.
func quietHoursFacts(settings *model.AnchorSettings) []decision.Fact {
	if !settings.QuietEnabled {
		return nil
	}

	return []decision.Fact{decision.Name("quiet_hours", settings.QuietStart+"-"+settings.QuietEnd)}
}

// deliveryWindowFacts are the notification's own window, if it has one.
func deliveryWindowFacts(notification *model.Notification) []decision.Fact {
	if notification.DeliveryWindowStart == nil || notification.DeliveryWindowEnd == nil {
		return nil
	}

	return []decision.Fact{decision.Name("delivery_window", *notification.DeliveryWindowStart+"-"+*notification.DeliveryWindowEnd)}
}

// retryNote says that the same message will be sent again, and what set the delay.
func retryNote(rule string, facts ...decision.Fact) decision.Note {
	switch rule {
	case "quota":
		return decision.New(decision.RequestRepeated, "quota", facts...)
	case "retry_after":
		return decision.New(decision.RequestRepeated, "retry_after", facts...)
	default:
		return decision.New(decision.RequestRepeated, "backoff", facts...)
	}
}

// sentNotRecorded says what follows when Pushover has a message and Anchor could
// not save that. A conflict means that an answer canceled the delivery while it
// was being sent: it is not sent again, and an Emergency's receipt is lost. After
// any other failure the delivery is still claimed, and is sent again.
func sentNotRecorded(err error, facts ...decision.Fact) decision.Note {
	if errors.Is(err, repository.ErrNotificationConflict) {
		return decision.New(decision.FollowupSkipped, "answered_during_send", facts...).LoggedElsewhere()
	}

	return decision.New(decision.RequestRepeated, "sent_not_recorded", facts...).LoggedElsewhere()
}

// tickEnded records that the scheduler stopped at a rule that failed, and what
// was behind it. It happens at every tick for as long as the rule fails, so its
// line is spaced like the rule's own; it is counted, and on the trace, each time.
func (w *Workers) tickEnded(ctx context.Context, ruleID string, err error, rulesLeft int, remindersNotRead bool) {
	if interrupted(ctx) || rulesLeft == 0 && !remindersNotRead {
		return
	}

	w.recordSpaced(ctx, "tick-ended:"+ruleID, decision.New(vocabulary.DeliveryHeld, "tick_ended_by_error",
		decision.ID("rule_id", ruleID),
		decision.Name("error_kind", workErrorKind(err)),
		decision.Int("rules_left", rulesLeft),
		decision.Bool("reminders_not_read", remindersNotRead)))
}

// passEnded is tickEnded for the reconciler, which stops at a receipt that failed.
// Until it is read, an answer on another owner's phone is not seen.
func (w *Workers) passEnded(ctx context.Context, delivery *model.NotificationDelivery, step string, err error, receiptsLeft int) {
	if interrupted(ctx) || receiptsLeft == 0 && step == receiptStepCheck {
		return
	}

	w.recordSpaced(ctx, "pass-ended:"+delivery.ID, decision.New(decision.FollowupSkipped, "pass_ended_by_error",
		append(deliveryFacts(delivery),
			decision.Name("step", step),
			decision.Name("error_kind", workErrorKind(err)),
			decision.Int("receipts_left_in_step", receiptsLeft),
			decision.Bool("active_receipts_not_read", step != receiptStepCheck))...))
}

// recordSpaced records a choice that is made again at every tick: its line is
// written the first time and then once an hour.
func (w *Workers) recordSpaced(ctx context.Context, key string, note decision.Note) {
	if _, ok := w.repeats.allow(key, "", w.clock.Now(), repeatInterval); !ok {
		note = note.LoggedElsewhere()
	}

	decision.Record(ctx, note)
}

// notificationEnded counts a notification that a rule of Anchor's or the owner's
// answer ended, and writes the line that says so. An update that found it ended in
// another state changed nothing and is not counted. One that found it in the same
// state looks like a change, so a caller that can meet its own earlier work checks
// the state before.
func notificationEnded(ctx context.Context, updated *model.Notification, state model.NotificationState, reason metrics.EndReason) bool {
	if updated.State != state {
		return false
	}

	metrics.NotificationsEnded(ctx, string(state), reason, 1)
	slog.InfoContext(ctx, "Anchor notification ended", append(notificationFields(updated), "state", state, "reason", reason)...)

	return true
}

// shownAsUnavailable is the code of a failed connection test whose cause the owner
// is told only as "unavailable", or empty when the answer says it.
func shownAsUnavailable(err error) string {
	switch {
	case errors.Is(err, pushover.ErrInvalidCredentials), errors.Is(err, pushover.ErrInvalidContent), errors.Is(err, pushover.ErrTemporary):
		return ""
	default:
		return deliveryFailureCode(err)
	}
}

// idempotencyKeyReused names the notification a refused request's key belongs to.
func idempotencyKeyReused(ctx context.Context, existing *model.Notification) {
	recordKeyReused(ctx, existing, keyReusedNote(existing))
}

// triggerKeyReused is idempotencyKeyReused for a trigger. The scheduler is refused
// again at every tick, and its rule's failure has a line, spaced, so this has none.
func triggerKeyReused(ctx context.Context, existing *model.Notification, scheduled bool) {
	note := keyReusedNote(existing)
	if scheduled {
		note = note.LoggedElsewhere()
	}

	recordKeyReused(ctx, existing, note)
}

func keyReusedNote(existing *model.Notification) decision.Note {
	return decision.New(vocabulary.RequestRefused, "idempotency_key_reused", decision.Time("created_at", existing.CreatedAt.Time))
}

func recordKeyReused(ctx context.Context, existing *model.Notification, note decision.Note) {
	noteWork(ctx, notificationAttributes(existing)...)
	decided(ctx, existing, note)
}

// reminderKeySeen records that a Reminder was asked for again with the same key:
// the first one was returned.
func reminderKeySeen(ctx context.Context, existing *model.Reminder) {
	decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "reminder_key_seen",
		decision.ID("rule_id", existing.ID), decision.Time("created_at", existing.CreatedAt.Time)))
}

// movedBy is 1 when a rule's next run is another moment than before, and 0 when it
// is not.
func movedBy(before, after *timestamp.Time) int {
	if before == nil && after == nil || before != nil && after != nil && before.Equal(after.Time) {
		return 0
	}

	return 1
}
