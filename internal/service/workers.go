package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/logger/logtext"
	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

type PushoverProvider interface {
	Send(ctx context.Context, request pushover.SendRequest) (pushover.SendResult, error)
	Receipt(ctx context.Context, token, receipt string) (pushover.ReceiptResult, error)
	Cancel(ctx context.Context, token, receipt string) error
}

var ErrCallbackInvalid = errors.New("pushover callback is invalid")

type anchorWorkerRepository interface {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository
}

type Workers struct {
	repo        anchorWorkerRepository
	anchor      *AnchorService
	tokens      *ResponseTokenService
	provider    PushoverProvider
	clock       Clock
	frontendURL string
	backendURL  string
	workerID    string
	waitGroup   sync.WaitGroup
	// urgentClaims counts consecutive claims above Routine urgency.
	urgentClaims atomic.Int32
	// metrics are the delivery instruments, created once with the workers.
	metrics deliveryInstruments
	// repeats spaces out what is written about an item in the same trouble.
	repeats repeatGate
	// confirmedCancels holds receipts Pushover confirmed canceled, until the
	// reconciler clears them from their rows.
	confirmedCancels repeatGate
	// queued has the exact times deliveries were queued at, for the record.
	queued queuedTimes
}

const (
	providerRecoveryWindow = 24 * time.Hour
	// Pushover asks for at least five seconds between attempts.
	providerMinimumRetryDelay = 5 * time.Second
	providerMaximumRetryDelay = time.Hour
	sweepBatchSize            = 100
	// urgentClaimStreak is how many Important or Emergency deliveries may go out
	// in a row before the oldest delivery of any urgency gets a turn.
	urgentClaimStreak = 10
)

func NewWorkers(
	repo anchorWorkerRepository,
	anchor *AnchorService,
	tokens *ResponseTokenService,
	provider PushoverProvider,
	clock Clock,
	frontendURL, backendURL string,
) *Workers {
	return &Workers{
		repo: repo, anchor: anchor, tokens: tokens, provider: provider, clock: clock,
		frontendURL: frontendURL, backendURL: backendURL, workerID: uuid.NewString(),
		metrics: newDeliveryInstruments(),
	}
}

func (w *Workers) Start(ctx context.Context) {
	w.startLoop(ctx, 30*time.Second, workerScheduler, w.RunScheduler)
	w.startLoop(ctx, time.Second, workerDispatcher, w.RunDispatcher)
	w.startLoop(ctx, 10*time.Second, workerSweeper, w.RunSweeper)
	w.startLoop(ctx, 30*time.Second, workerReconciler, w.RunReceiptReconciler)
	w.startLoop(ctx, backlogInterval, backlogMeter, w.MeasureBacklog)
}

func (w *Workers) Wait() {
	w.waitGroup.Wait()
}

func (w *Workers) startLoop(ctx context.Context, interval time.Duration, name string, run func(context.Context) error) {
	w.waitGroup.Add(1)
	go func() {
		defer w.waitGroup.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			// A failure is logged inside its trace, with its ids. This is for one
			// that was not, so none is lost.
			if err := run(ctx); err != nil && !interrupted(ctx) && !errors.Is(err, context.Canceled) && !FailureLogged(err) {
				slog.ErrorContext(ctx, "Anchor worker iteration failed",
					"worker", name, "error_kind", workErrorKind(err), "error", logtext.Clean(err))
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (w *Workers) RunScheduler(ctx context.Context) error {
	_, err := runWork(ctx, jobScheduler, nil, w.runScheduler, telemetry.WithJobSpanBudget(tickSpanBudget))

	return err
}

func (w *Workers) runScheduler(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	automations, err := w.repo.DueAutomations(ctx, now, 100)
	if err != nil {
		return w.loopFailed(ctx, workerScheduler, err)
	}
	if len(automations) > 0 {
		oldestLag := time.Duration(0)
		if automations[0].NextDueAt != nil {
			oldestLag = max(0, now.Sub(automations[0].NextDueAt.Time))
		}
		slog.InfoContext(ctx, "Anchor scheduler due-automation summary",
			"due_automations", len(automations), "scheduler_lag_seconds", int(oldestLag.Seconds()))
		noteWork(ctx, attribute.Int("anchor.due_automations", len(automations)),
			lagSecondsKey.Int64(int64(oldestLag.Seconds())))
	}

	recorded := 0
	for index, automation := range automations {
		quiet, err := w.runDueRule(ctx, dueRule{
			id: automation.ID, kind: ruleKindAutomation, userID: automation.UserID, due: automation.NextDueAt, idField: "automation_id",
			deferred: "Anchor scheduled delivery deferred because no integration is configured",
		}, now, func(ctx context.Context) error {
			return w.processDueAutomation(ctx, automation, now)
		})
		if err != nil {
			w.tickEnded(ctx, automation.ID, err, len(automations)-index-1, true)
			return err
		}
		if !quiet {
			recorded++
		}
	}

	reminders, err := w.repo.DueReminders(ctx, now, 100)
	if err != nil {
		return w.loopFailed(ctx, workerScheduler, err)
	}
	w.loopWorked(workerScheduler)
	noteWork(ctx, attribute.Int("anchor.due_reminders", len(reminders)))
	for index, reminder := range reminders {
		quiet, err := w.runDueRule(ctx, dueRule{
			id: reminder.ID, kind: string(reminder.Kind), userID: reminder.UserID, due: reminder.ScheduleDueAt, idField: "reminder_id",
			deferred:       "Anchor scheduled Reminder deferred because no integration is configured",
			conflictIsFine: true,
		}, now, func(ctx context.Context) error {
			return w.processDueReminder(ctx, reminder, now)
		})
		if err != nil {
			w.tickEnded(ctx, reminder.ID, err, len(reminders)-index-1, false)
			return err
		}
		if !quiet {
			recorded++
		}
	}
	if recorded == 0 {
		quietWork(ctx)
	}

	return nil
}

// errNothingToSend says that a due rule cannot make a notification and stays due.
var errNothingToSend = errors.New("due rule has nothing to send")

// dueRule is what the trace and lines of one due Automation or Reminder say.
// Its name is never among them.
type dueRule struct {
	id, kind, userID string
	due              *timestamp.Time
	idField          string
	// deferred is the line for an owner without an integration.
	deferred string
	// conflictIsFine: another write claimed the occurrence first, and the loop
	// goes on. For an Automation a conflict ends the tick.
	conflictIsFine bool
}

// runDueRule handles one due rule in a trace of its own. The error it returns
// ends the tick.
func (w *Workers) runDueRule(
	ctx context.Context,
	rule dueRule,
	now timestamp.Time,
	process func(ctx context.Context) error,
) (bool, error) {
	return runWork(ctx, jobSchedulerRule, []attribute.KeyValue{
		ruleIDKey.String(rule.id),
		ruleKindKey.String(rule.kind),
		userIDKey.String(rule.userID),
		dueAtKey.String(atOrNone(rule.due)),
		lagSecondsKey.Int64(secondsSince(now, rule.due)),
	}, func(ctx context.Context) error {
		fields := []any{rule.idField, rule.id, "rule_id", rule.id, "user_id", rule.userID}
		ctx = decision.With(ctx, decision.ID("rule_id", rule.id), decision.Name("rule_kind", rule.kind),
			decision.ID("user_id", rule.userID), decision.Name("due_at", atOrNone(rule.due)))
		err := process(ctx)
		switch {
		case err == nil:
			if rule.due != nil {
				metrics.SchedulerLag(ctx, rule.kind, now.Sub(rule.due.Time))
			}
			w.itemWorked(workerScheduler, rule.id)
			w.released(rule.id)
			return nil
		case errors.Is(err, errNothingToSend):
			noteOutcome(ctx, outcomeNothingToSend, "")
			w.hold(ctx, rule.id, outcomeNothingToSend, decision.New(vocabulary.PromptSkipped, "nothing_to_send"), "", slog.LevelInfo)
			return nil
		case rule.conflictIsFine && errors.Is(err, repository.ErrNotificationConflict):
			noteOutcome(ctx, outcomeConflict, "")
			decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "rule_claimed_elsewhere"))
			return nil
		case errors.Is(err, ErrDeliveryIntegrationRequired):
			noteOutcome(ctx, outcomeHeld, "")
			w.hold(ctx, rule.id, reasonNoIntegration, heldNote(reasonNoIntegration), rule.deferred, slog.LevelWarn, fields...)
			return nil
		default:
			return w.itemFailed(ctx, workerScheduler, rule.id, err, fields...)
		}
	}, itemOptions()...)
}

func (w *Workers) processDueReminder(ctx context.Context, reminder *model.Reminder, now timestamp.Time) error {
	if reminder.ScheduleDueAt == nil {
		return errNothingToSend
	}
	if err := w.anchor.requireDeliveryIntegration(ctx, reminder.UserID); err != nil {
		return err
	}
	settings, err := w.repo.Settings(ctx, reminder.UserID)
	if err != nil {
		return err
	}
	expectedDue := *reminder.ScheduleDueAt
	var nextDue *timestamp.Time
	var notification *model.Notification
	switch reminder.Kind {
	case model.ReminderKindOneTime:
		notification = newOneTimeReminderNotification(reminder, settings, now)
	case model.ReminderKindBirthday:
		policy, policyErr := w.anchor.BirthdayPolicy(ctx, reminder.UserID)
		if policyErr != nil {
			return policyErr
		}
		state, stateErr := birthdayOccurrenceState(reminder, policy, settings.HomeTimezone, expectedDue)
		if stateErr != nil {
			return stateErr
		}
		nextDue, err = nextBirthdayDueAfterOccasionYear(
			reminder.Birthday, policy.Steps, settings.HomeTimezone, state.CutoffAt.Time, state.OccasionYear+1,
		)
		if err != nil {
			return err
		}
		if !now.Before(state.CutoffAt.Time) {
			noteOutcome(ctx, outcomeOccurrencePassed, reasonOccurrenceCutoff)
			noteWork(ctx, nextDueAtKey.String(atOrNone(nextDue)))
			if err := w.repo.UpdateReminderNextDue(ctx, reminder.UserID, reminder.ID, reminder.Kind,
				expectedDue, reminder.Revision, nextDue, now); err != nil {
				return err
			}
			occurrencePassed(ctx, state, nextDue)

			return nil
		}
		notification = newBirthdayNotification(reminder, settings, policy, state, now)
	case model.ReminderKindExpiration:
		state, stateErr := expirationOccurrenceState(reminder, settings.HomeTimezone, expectedDue)
		if stateErr != nil {
			return stateErr
		}
		if !now.Before(state.CutoffAt.Time) {
			noteOutcome(ctx, outcomeOccurrencePassed, reasonOccurrenceCutoff)
			noteWork(ctx, nextDueAtKey.String(noTimeLeft))
			if err := w.repo.UpdateReminderNextDue(ctx, reminder.UserID, reminder.ID, reminder.Kind,
				expectedDue, reminder.Revision, nil, now); err != nil {
				return err
			}
			occurrencePassed(ctx, state, nil)

			return nil
		}
		notification = newExpirationNotification(reminder, settings, state, now)
	default:
		return errNothingToSend
	}

	if err := w.repo.CreateScheduledReminderNotification(ctx, reminder, notification, expectedDue, nextDue); err != nil {
		return err
	}
	noteCreated(ctx, notification, false)
	noteWork(ctx, nextDueAtKey.String(atOrNone(nextDue)))
	notificationCreated(ctx, notification, settings.GlobalPauseUntil)

	return nil
}

// occurrencePassed records an occurrence picked up after its cutoff: it is passed
// over whole, and no row of the database says so.
func occurrencePassed(ctx context.Context, state *model.CalendarScheduleState, nextDue *timestamp.Time) {
	decision.Record(ctx, decision.New(vocabulary.PromptSkipped, "occurrence_cutoff_passed",
		decision.Time("cutoff_at", state.CutoffAt.Time), decision.Int("steps", len(state.Steps)), decision.Name("next_due_at", atOrNone(nextDue))))
}

// noteCreated names what became of a due rule's notification.
func noteCreated(ctx context.Context, notification *model.Notification, replayed bool) {
	switch {
	case replayed:
		noteOutcome(ctx, outcomeReplayed, "")
	case notification.State == model.NotificationSuppressed:
		noteOutcome(ctx, outcomeSuppressed, reasonGlobalPause)
	default:
		noteOutcome(ctx, outcomeCreated, "")
	}
}

func newOneTimeReminderNotification(reminder *model.Reminder, settings *model.AnchorSettings, now timestamp.Time) *model.Notification {
	id, publicID := repository.NewNotificationID()
	key := "one-time:" + reminder.ID + ":" + reminder.DueAt.String()
	hash := sha256.Sum256([]byte(key))
	state := model.NotificationQueued
	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) && reminder.Policy.InitialUrgency != model.UrgencyEmergency {
		state = model.NotificationSuppressed
	}
	notification := &model.Notification{
		ID: id, PublicID: publicID, UserID: reminder.UserID, Origin: model.NotificationOriginReminder,
		RuleID: &reminder.ID, ReminderID: &reminder.ID, OccurrenceKey: &key,
		IdempotencyKey: &key, CanonicalRequestHash: stringPointer(hex.EncodeToString(hash[:])),
		Title: reminder.Name, Message: *reminder.Message, ResponseRequirement: reminder.Policy.ResponseRequirement,
		InitialUrgency: reminder.Policy.InitialUrgency, CurrentUrgency: reminder.Policy.InitialUrgency,
		MaximumUrgency: reminder.Policy.MaximumUrgency, EmergencyEscalationEnabled: reminder.Policy.EmergencyEscalationEnabled,
		SkipEnabled: reminder.Policy.SkipEnabled, SnoozeEnabled: reminder.Policy.SnoozeEnabled,
		RepeatSeconds: reminder.Policy.RepeatSeconds, CompletionGraceSeconds: reminder.Policy.CompletionGraceSeconds,
		ImportantEscalationThreshold: reminder.Policy.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: reminder.Policy.EmergencyEscalationThreshold,
		MaximumPrompts:               reminder.Policy.MaximumPrompts, DeadlineSeconds: reminder.Policy.DeadlineSeconds,
		DeliveryWindowStart: reminder.Policy.DeliveryWindowStart, DeliveryWindowEnd: reminder.Policy.DeliveryWindowEnd,
		State: state, ConfiguredTimezone: settings.HomeTimezone, DueAt: *reminder.DueAt,
		CreatedAt: now, UpdatedAt: now,
	}
	if reminder.Policy.DeadlineSeconds != nil {
		notification.DeadlineAt = timestamp.Ptr(reminder.DueAt.Add(time.Duration(*reminder.Policy.DeadlineSeconds) * time.Second).Time)
	}
	if state == model.NotificationQueued {
		notification.NextPromptAt = &now
	}
	return notification
}

func newBirthdayNotification(
	reminder *model.Reminder,
	settings *model.AnchorSettings,
	policy *model.BirthdayPolicyResource,
	state *model.CalendarScheduleState,
	now timestamp.Time,
) *model.Notification {
	id, publicID := repository.NewNotificationID()
	key := "birthday:" + strconv.Itoa(state.OccasionYear)
	hash := sha256.Sum256([]byte(reminder.ID + "\x00" + key))
	firstUrgency := state.Steps[0].Urgency
	maximumUrgency := state.Steps[len(state.Steps)-1].Urgency
	importantThreshold, emergencyThreshold := birthdayEscalationThresholds(state.Steps)
	emergencyEscalationEnabled := firstUrgency != model.UrgencyEmergency && maximumUrgency == model.UrgencyEmergency
	notificationState := model.NotificationQueued
	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) && firstUrgency != model.UrgencyEmergency {
		notificationState = model.NotificationSuppressed
	}
	title := "Birthday: " + reminder.Name
	message := reminder.Name + "'s birthday is " + state.OccasionDate + "."
	notification := &model.Notification{
		ID: id, PublicID: publicID, UserID: reminder.UserID, Origin: model.NotificationOriginReminder,
		RuleID: &reminder.ID, ReminderID: &reminder.ID, OccurrenceKey: &key,
		IdempotencyKey: &key, CanonicalRequestHash: stringPointer(hex.EncodeToString(hash[:])),
		Title: title, Message: message, ResponseRequirement: model.ResponseComplete,
		InitialUrgency: firstUrgency, CurrentUrgency: firstUrgency, MaximumUrgency: maximumUrgency,
		EmergencyEscalationEnabled: emergencyEscalationEnabled,
		SkipEnabled:                true, SnoozeEnabled: true, RepeatSeconds: 60,
		CompletionGraceSeconds:       policy.CompletionGraceSeconds,
		ImportantEscalationThreshold: importantThreshold, EmergencyEscalationThreshold: emergencyThreshold,
		MaximumPrompts: len(state.Steps),
		State:          notificationState, ConfiguredTimezone: settings.HomeTimezone,
		DueAt: state.Steps[0].ScheduledAt, ScheduleState: model.JSONCalendarScheduleState{State: state},
		CreatedAt: now, UpdatedAt: now,
	}
	if notificationState == model.NotificationQueued {
		notification.NextPromptAt = &state.Steps[0].ScheduledAt
	}
	return notification
}

func newExpirationNotification(
	reminder *model.Reminder,
	settings *model.AnchorSettings,
	state *model.CalendarScheduleState,
	now timestamp.Time,
) *model.Notification {
	id, publicID := repository.NewNotificationID()
	key := "expiration:" + strconv.Itoa(reminder.OccurrenceGeneration)
	hash := sha256.Sum256([]byte(reminder.ID + "\x00" + key))
	firstUrgency := state.Steps[0].Urgency
	maximumUrgency := state.Steps[len(state.Steps)-1].Urgency
	importantThreshold, emergencyThreshold := birthdayEscalationThresholds(state.Steps)
	notificationState := model.NotificationQueued
	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) && firstUrgency != model.UrgencyEmergency {
		notificationState = model.NotificationSuppressed
	}
	message := reminder.Name + " expires on " + state.OccasionDate + "."
	notification := &model.Notification{
		ID: id, PublicID: publicID, UserID: reminder.UserID, Origin: model.NotificationOriginReminder,
		RuleID: &reminder.ID, ReminderID: &reminder.ID, OccurrenceKey: &key,
		IdempotencyKey: &key, CanonicalRequestHash: stringPointer(hex.EncodeToString(hash[:])),
		Title: "Expiration: " + reminder.Name, Message: message, ResponseRequirement: model.ResponseComplete,
		InitialUrgency: firstUrgency, CurrentUrgency: firstUrgency, MaximumUrgency: maximumUrgency,
		EmergencyEscalationEnabled: reminder.ExpirationPolicy.EmergencyEscalationEnabled,
		SkipEnabled:                true, SnoozeEnabled: true, RepeatSeconds: 60,
		CompletionGraceSeconds:       reminder.ExpirationPolicy.CompletionGraceSeconds,
		ImportantEscalationThreshold: importantThreshold, EmergencyEscalationThreshold: emergencyThreshold,
		MaximumPrompts: len(state.Steps), State: notificationState,
		ConfiguredTimezone: settings.HomeTimezone, DueAt: state.Steps[0].ScheduledAt,
		ScheduleState: model.JSONCalendarScheduleState{State: state}, CreatedAt: now, UpdatedAt: now,
	}
	if notificationState == model.NotificationQueued {
		notification.NextPromptAt = &state.Steps[0].ScheduledAt
	}

	return notification
}

func birthdayEscalationThresholds(steps []model.ResolvedBirthdayStep) (*int, *int) {
	var importantThreshold, emergencyThreshold *int
	for index, step := range steps {
		promptNumber := index + 1
		if step.Urgency == model.UrgencyImportant && importantThreshold == nil && steps[0].Urgency == model.UrgencyRoutine {
			importantThreshold = &promptNumber
		}
		if step.Urgency == model.UrgencyEmergency && emergencyThreshold == nil && steps[0].Urgency != model.UrgencyEmergency {
			emergencyThreshold = &promptNumber
		}
	}

	return importantThreshold, emergencyThreshold
}

func stringPointer(value string) *string { return &value }

func (w *Workers) processDueAutomation(ctx context.Context, automation *model.Automation, now timestamp.Time) error {
	if automation.NextDueAt == nil || automation.Title == nil || automation.Message == nil {
		return errNothingToSend
	}

	settings, err := w.repo.Settings(ctx, automation.UserID)
	if err != nil {
		return fmt.Errorf("scheduler load settings: %w", err)
	}

	due := *automation.NextDueAt
	input := TriggerInput{
		IdempotencyKey: "schedule:" + due.String(),
		Scheduled:      true,
		DueAt:          &due,
	}
	notification, replayed, triggerErr := w.anchor.Trigger(ctx, automation.UserID, automation.ID, input)
	if triggerErr != nil {
		return fmt.Errorf("scheduler create notification: %w", triggerErr)
	}
	noteCreated(ctx, notification, replayed)
	catchUpDeadline := due.Add(time.Duration(settings.DefaultCatchUpGraceSeconds) * time.Second)
	if now.After(catchUpDeadline.Time) {
		updated, updateErr := w.repo.UpdateNotificationState(ctx, automation.UserID, notification.ID,
			[]model.NotificationState{model.NotificationQueued}, model.NotificationMissed, now, nil, nil)
		if updateErr != nil {
			return fmt.Errorf("mark late scheduled notification missed: %w", updateErr)
		}
		if updated.State == model.NotificationMissed {
			noteOutcome(ctx, outcomeMissedLate, reasonPastCatchUpGrace)
			noteWork(ctx, notificationStateKey.String(string(updated.State)))
			// A rule that goes on failing comes here at every tick, with a
			// notification that an earlier one marked.
			if notification.State != model.NotificationMissed {
				decided(ctx, updated, decision.New(vocabulary.NotificationMissed, "past_catch_up_grace",
					decision.Seconds("late_s", now.Sub(due.Time)), decision.Int("grace_s", settings.DefaultCatchUpGraceSeconds)))
				notificationEnded(ctx, updated, model.NotificationMissed, metrics.EndedCatchUpGrace)
			}
		}
	}

	next, err := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, due.Time)
	if err != nil {
		return fmt.Errorf("compute next scheduled instant: %w", err)
	}

	var nextTimestamp *timestamp.Time
	if !next.IsZero() {
		nextTimestamp = timestamp.Ptr(next)
	}
	noteWork(ctx, nextDueAtKey.String(atOrNone(nextTimestamp)))

	if err := w.repo.UpdateAutomationNextDue(ctx, automation.UserID, automation.ID, nextTimestamp, now); err != nil {
		return err
	}
	if nextTimestamp == nil {
		decision.Record(ctx, decision.New(vocabulary.GaveUp, "schedule_ended"))
	}

	return nil
}

func (w *Workers) RunSweeper(ctx context.Context) error {
	_, err := runWork(ctx, jobSweeper, nil, w.runSweeper, telemetry.WithJobSpanBudget(tickSpanBudget))

	return err
}

func (w *Workers) runSweeper(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	urgent, err := w.repo.SweepableNotifications(ctx, now, repository.MostUrgentFirst, sweepBatchSize)
	if err != nil {
		return w.loopFailed(ctx, workerSweeper, err)
	}
	noteWork(ctx, attribute.Int("anchor.due_notifications", len(urgent)))
	recorded, sweepErr := w.sweepNotifications(ctx, urgent, now)
	if len(urgent) < sweepBatchSize {
		w.loopWorked(workerSweeper)
		if recorded == 0 {
			quietWork(ctx)
		}
		return sweepErr
	}

	// More was due than one batch holds. Take the oldest as well, so urgent
	// notifications cannot keep the others waiting indefinitely.
	oldest, err := w.repo.SweepableNotifications(ctx, now, repository.OldestFirst, sweepBatchSize)
	if err != nil {
		return errors.Join(sweepErr, w.loopFailed(ctx, workerSweeper, err))
	}
	w.loopWorked(workerSweeper)
	noteWork(ctx, attribute.Int("anchor.oldest_batch", len(oldest)))
	decision.Record(ctx, decision.New(decision.FallbackUsed, "oldest_batch_too",
		decision.Int("urgent", len(urgent)), decision.Int("oldest", len(oldest))))
	_, oldestErr := w.sweepNotifications(ctx, oldest, now)

	return errors.Join(sweepErr, oldestErr)
}

// sweepNotifications processes every notification and reports all failures, so
// one that cannot be processed does not hold back the rest. It also returns how
// many left a trace.
func (w *Workers) sweepNotifications(ctx context.Context, notifications []*model.Notification, now timestamp.Time) (int, error) {
	var failures []error
	recorded, newFailures := 0, 0
	for _, notification := range notifications {
		if err := ctx.Err(); err != nil {
			return recorded, errors.Join(append(failures, err)...)
		}
		// One that failed in the same way before has its own spacing. A new failure
		// needs one of the tick's lines.
		quiet, fresh, err := w.runSweep(ctx, notification, now, newFailures < sweepFailureLinesPerRun)
		if err != nil {
			failures = append(failures, fmt.Errorf("sweep notification %s: %w", notification.ID, err))
		}
		if fresh {
			newFailures++
		}
		if !quiet {
			recorded++
		}
	}
	if len(failures) > 0 {
		noteWork(ctx, attribute.Int("anchor.failed", len(failures)))
	}
	if unlogged := newFailures - sweepFailureLinesPerRun; unlogged > 0 {
		slog.ErrorContext(ctx, "Anchor sweeper failed for many notifications",
			"failed_count", len(failures), "unlogged_count", unlogged)
	}

	return recorded, errors.Join(failures...)
}

// runSweep handles one notification in a trace of its own. It reports whether
// the run was quiet, and whether it failed in a way this notification did not
// before. logNew is false once a tick has written enough lines about new
// failures; the trace is there all the same.
func (w *Workers) runSweep(ctx context.Context, notification *model.Notification, now timestamp.Time, logNew bool) (bool, bool, error) {
	due := notification.NextPromptAt
	if notification.State == model.NotificationSnoozed {
		due = notification.SnoozedUntil
	}
	attributes := append(notificationAttributes(notification),
		userIDKey.String(notification.UserID),
		dueAtKey.String(atOrNone(due)),
		lagSecondsKey.Int64(secondsSince(now, due)),
		promptNumberKey.Int(notification.PromptCount),
	)

	fresh := false
	quiet, err := runWork(ctx, jobSweeperItem, attributes, func(ctx context.Context) error {
		ctx = decision.With(ctx, notificationFacts(notification)...)
		err := w.sweepNotification(ctx, notification, now)
		if err == nil {
			w.itemWorked(workerSweeper, notification.ID)
			return nil
		}
		fresh = !w.itemKnown(workerSweeper, notification.ID, err)
		if fresh && !logNew {
			return &loggedError{err: err}
		}

		return w.itemFailed(ctx, workerSweeper, notification.ID, err, notificationFields(notification)...)
	}, itemOptions()...)

	return quiet, fresh, err
}

func (w *Workers) sweepNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	if notification.ScheduleState.State != nil {
		err := w.processCalendarNotification(ctx, notification, now)
		if errors.Is(err, repository.ErrNotificationConflict) {
			changedMeanwhile(ctx)
			return nil
		}
		return err
	}
	if settled, err := w.settleAcceptedInform(ctx, notification, now); settled || err != nil {
		if settled {
			noteOutcome(ctx, outcomeAlreadyAccepted, "")
		}
		return err
	}
	snoozedReplay := notification.State == model.NotificationSnoozed &&
		notification.PromptCount > 0
	if notification.DeadlineAt != nil && !notification.DeadlineAt.After(now.Time) {
		noteOutcome(ctx, outcomeMissed, reasonDeadlinePassed)
		updated, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
			model.NotificationMissed, now, nil, nil)
		if err != nil {
			return err
		}
		noteState(ctx, updated)
		if notificationEnded(ctx, updated, model.NotificationMissed, metrics.EndedDeadline) {
			decision.Record(ctx, decision.New(vocabulary.NotificationMissed, "deadline_passed",
				decision.Time("deadline_at", notification.DeadlineAt.Time), decision.Int("prompts_sent", notification.PromptCount),
				decision.Name("state_before", string(notification.State))))
		}
		if err := w.cleanupNotification(ctx, notification, now); err != nil {
			return err
		}
		return nil
	}

	completionGraceReplay := notification.FinalCompletionGraceReplayPending()
	if !snoozedReplay && !completionGraceReplay &&
		notification.PromptCount >= notification.MaximumPrompts {
		if _, endErr := w.repo.EndAutomaticReminders(
			ctx,
			notification.UserID,
			notification.ID,
			notification.PromptCount,
			now,
		); errors.Is(endErr, repository.ErrNotificationConflict) {
			changedMeanwhile(ctx)
			return nil
		} else if endErr != nil {
			return endErr
		}
		noteOutcome(ctx, outcomePromptsEnded, reasonMaximumPromptsUsed)
		slog.InfoContext(ctx, "Anchor automatic reminders ended", append(notificationFields(notification),
			"escalation_position", notification.PromptCount,
			"urgency", notification.CurrentUrgency)...)
		decision.Record(ctx, decision.New(vocabulary.GaveUp, "maximum_prompts_used",
			decision.Int("prompts_sent", notification.PromptCount)).LoggedElsewhere())
		return nil
	}

	nextPromptNumber := notification.PromptCount + 1
	urgency := UrgencyForPrompt(notification, nextPromptNumber)
	promptKind := promptEscalation
	if snoozedReplay || completionGraceReplay {
		nextPromptNumber = notification.PromptCount
		urgency = notification.CurrentUrgency
		promptKind = promptGrace
		if snoozedReplay {
			promptKind = promptSnooze
		}
	}
	noteWork(ctx, promptNumberKey.Int(nextPromptNumber), promptKindKey.String(promptKind), deliveryUrgencyKey.String(string(urgency)))

	if notification.State != model.NotificationSnoozed {
		settings, settingsErr := w.repo.Settings(ctx, notification.UserID)
		if settingsErr != nil {
			return settingsErr
		}
		policyNotification := *notification
		policyNotification.CurrentUrgency = urgency
		allowedAt, policyErr := NextAllowedDelivery(&policyNotification, settings, now.Time)
		if policyErr != nil {
			return policyErr
		}
		if allowedAt.IsZero() {
			updated, updateErr := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
				[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
				model.NotificationMissed, now, nil, nil)
			if updateErr != nil {
				return updateErr
			}
			noteOutcome(ctx, outcomeMissed, reasonNoAllowedTime)
			noteState(ctx, updated)
			if notificationEnded(ctx, updated, model.NotificationMissed, metrics.EndedNoAllowedTime) {
				decision.Record(ctx, decision.New(vocabulary.NotificationMissed, "no_allowed_time",
					append(allowedTimeFacts(notification, settings, notification.DeadlineAt),
						decision.Int("prompts_sent", notification.PromptCount))...))
			}
			return nil
		}
		if allowedAt.After(now.Time) {
			delayedBy := previewDelayReason(&policyNotification, settings, now.Time)
			noteOutcome(ctx, outcomeDeferred, delayedBy)
			noteWork(ctx, nextPromptAtKey.String(timestamp.From(allowedAt).String()))
			if deferErr := w.repo.DeferNotification(ctx, notification.UserID, notification.ID, timestamp.From(allowedAt), now); deferErr != nil {
				return deferErr
			}
			deferPrompt(ctx, notification, settings, delayedBy, timestamp.From(allowedAt), urgency)
			return nil
		}
	}

	integration, integrationErr := w.repo.DefaultDeliveryIntegration(ctx, notification.UserID, "pushover")
	if integrationErr != nil {
		if errors.Is(integrationErr, repository.ErrAnchorSettingsNotFound) {
			w.holdUndelivered(ctx, notification)
			return nil
		}
		return integrationErr
	}
	delivery := newDelivery(notification, integration.ID, 0, urgency, now)
	nextPromptAt := now.Add(time.Duration(notification.RepeatSeconds) * time.Second)
	if urgency == model.UrgencyEmergency {
		nextPromptAt = now.Add(30 * time.Minute)
	}
	var updated *model.Notification
	var queueErr error
	if snoozedReplay {
		updated, queueErr = w.repo.QueueSnoozedDelivery(
			ctx,
			delivery,
			notification.PromptCount,
			nextPromptAt,
			now,
		)
	} else if completionGraceReplay {
		updated, queueErr = w.repo.QueueCompletionGraceDelivery(
			ctx,
			delivery,
			notification.PromptCount,
			nextPromptAt,
			now,
		)
	} else {
		updated, queueErr = w.repo.QueueDeliveryAndAdvancePrompt(
			ctx,
			delivery,
			notification.PromptCount,
			urgency,
			nextPromptAt,
			now,
		)
	}
	if errors.Is(queueErr, repository.ErrNotificationConflict) {
		changedMeanwhile(ctx)
		return nil
	} else if queueErr != nil {
		return queueErr
	}
	noteState(ctx, updated)
	w.deliveryQueued(ctx, notification, delivery, nextPromptNumber, &nextPromptAt,
		"escalation_position", nextPromptNumber,
		"completion_grace_replay", completionGraceReplay,
		"snooze_replay", snoozedReplay,
		"urgency", urgency)

	return nil
}

// deliveryQueued records that a prompt became a delivery, which the dispatcher
// takes from here.
func (w *Workers) deliveryQueued(
	ctx context.Context,
	notification *model.Notification,
	delivery *model.NotificationDelivery,
	promptNumber int,
	nextPromptAt *timestamp.Time,
	fields ...any,
) {
	w.queued.add(delivery.ID, w.clock.Now())
	w.released(notification.ID)
	again := promptsAgain(notification, promptNumber, nextPromptAt)
	noteOutcome(ctx, outcomeQueued, "")
	noteWork(ctx, deliveryIDKey.String(delivery.ID), deliveryCycleKey.Int(delivery.Cycle),
		nextPromptAtKey.String(atOrNone(nextPromptAt)), promptsAgainKey.Bool(again))
	slog.InfoContext(ctx, "Anchor delivery queued", append(append(deliveryFields(notification, delivery),
		"next_prompt_at", atOrNone(nextPromptAt), "prompts_again", again), fields...)...)
}

// holdUndelivered records a prompt that waits because the owner has no Pushover
// integration.
func (w *Workers) holdUndelivered(ctx context.Context, notification *model.Notification) {
	noteOutcome(ctx, outcomeHeld, "")
	w.hold(ctx, notification.ID, reasonNoIntegration, heldNote(reasonNoIntegration),
		"Anchor notification delivery deferred because no integration is configured", slog.LevelWarn,
		notificationFields(notification)...)
}

func (w *Workers) processCalendarNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	state := *notification.ScheduleState.State
	if !now.Before(state.CutoffAt.Time) && notification.State != model.NotificationSnoozed {
		for index := state.NextStep; index < len(state.Steps); index++ {
			state.Steps[index].Disposition = "expired"
		}
		expected := state.NextStep
		noteOutcome(ctx, outcomeStepExpired, reasonOccurrenceCutoff)
		noteWork(ctx, attribute.Int("anchor.steps_expired", len(state.Steps)-expected))
		state.NextStep = len(state.Steps)
		if err := w.repo.AdvanceCalendarWithoutDelivery(ctx, notification.UserID, notification.ID, expected, state, nil, now); err != nil {
			return err
		}
		decision.Record(ctx, decision.New(vocabulary.PromptSkipped, "steps_cutoff_passed",
			decision.Int("steps_expired", len(state.Steps)-expected), decision.Time("cutoff_at", state.CutoffAt.Time)))

		return nil
	}

	replay := notification.State == model.NotificationSnoozed || calendarCompletionGraceReplayPending(notification)
	expectedStep := state.NextStep
	urgency := notification.CurrentUrgency
	if !replay {
		if expectedStep >= len(state.Steps) || state.Steps[expectedStep].ScheduledAt.After(now.Time) {
			noteOutcome(ctx, outcomeNotDue, "")
			w.hold(ctx, notification.ID, outcomeNotDue, decision.New(vocabulary.PromptSkipped, "step_not_due",
				decision.Int("step", expectedStep), decision.Int("steps", len(state.Steps))), "", slog.LevelInfo)
			return nil
		}
		urgency = state.Steps[expectedStep].Urgency
	}
	promptKind := promptCalendar
	if replay {
		promptKind = promptGrace
		if notification.State == model.NotificationSnoozed {
			promptKind = promptSnooze
		}
	}
	noteWork(ctx, promptKindKey.String(promptKind), deliveryUrgencyKey.String(string(urgency)))

	settings, err := w.repo.Settings(ctx, notification.UserID)
	if err != nil {
		return err
	}
	if notification.State != model.NotificationSnoozed {
		policyNotification := *notification
		policyNotification.CurrentUrgency = urgency
		policyNotification.DeadlineAt = &state.CutoffAt
		allowedAt, policyErr := NextAllowedDelivery(&policyNotification, settings, now.Time)
		if policyErr != nil {
			return policyErr
		}
		if allowedAt.IsZero() || !allowedAt.Before(state.CutoffAt.Time) {
			state.Steps[expectedStep].Disposition = "expired"
			state.NextStep++
			next := nextCalendarStepAt(&state)
			noteOutcome(ctx, outcomeStepExpired, reasonNoAllowedTime)
			noteWork(ctx, nextPromptAtKey.String(atOrNone(next)))
			if err := w.repo.AdvanceCalendarWithoutDelivery(ctx, notification.UserID, notification.ID, expectedStep, state, next, now); err != nil {
				return err
			}
			decision.Record(ctx, decision.New(vocabulary.PromptSkipped, "step_has_no_allowed_time",
				append(allowedTimeFacts(notification, settings, &state.CutoffAt), decision.Int("step", expectedStep),
					decision.Name("urgency", string(urgency)), decision.Name("next_prompt_at", atOrNone(next)))...))

			return nil
		}
		if allowedAt.After(now.Time) {
			delayedBy := previewDelayReason(&policyNotification, settings, now.Time)
			noteOutcome(ctx, outcomeDeferred, delayedBy)
			noteWork(ctx, nextPromptAtKey.String(timestamp.From(allowedAt).String()))
			if err := w.repo.DeferNotification(ctx, notification.UserID, notification.ID, timestamp.From(allowedAt), now); err != nil {
				return err
			}
			deferPrompt(ctx, notification, settings, delayedBy, timestamp.From(allowedAt), urgency)

			return nil
		}
	}

	if !replay {
		state.Steps[expectedStep].Disposition = "queued"
		state.NextStep++
	}
	folded := 0
	for state.NextStep < len(state.Steps) && !state.Steps[state.NextStep].ScheduledAt.After(now.Time) {
		state.Steps[state.NextStep].Disposition = "superseded"
		state.NextStep++
		folded++
	}
	next := nextCalendarStepAt(&state)
	integration, err := w.repo.DefaultDeliveryIntegration(ctx, notification.UserID, "pushover")
	if errors.Is(err, repository.ErrAnchorSettingsNotFound) {
		// Nothing was stored, so the prompt stays due, as for any other notification.
		w.holdUndelivered(ctx, notification)
		return nil
	}
	if err != nil {
		return err
	}
	delivery := newDelivery(notification, integration.ID, 0, urgency, now)
	updated, err := w.repo.QueueCalendarDelivery(ctx, delivery, notification.PromptCount, expectedStep, urgency, state, next, now)
	if err != nil {
		return err
	}
	if folded > 0 {
		decision.Record(ctx, decision.New(vocabulary.PromptSkipped, "later_steps_folded",
			decision.Int("count", folded), decision.Int("step", expectedStep), decision.ID("delivery_id", delivery.ID)))
	}
	noteState(ctx, updated)
	w.deliveryQueued(ctx, notification, delivery, notification.PromptCount+1, next,
		"calendar_step", expectedStep,
		"completion_grace_replay", promptKind == promptGrace,
		"snooze_replay", promptKind == promptSnooze,
		"urgency", urgency)

	return nil
}

func calendarCompletionGraceReplayPending(notification *model.Notification) bool {
	if notification.State != model.NotificationActive ||
		notification.ResponseRequirement != model.ResponseComplete || notification.AcknowledgedAt == nil {
		return false
	}

	return notification.LastPromptedAt == nil || !notification.AcknowledgedAt.Before(notification.LastPromptedAt.Time)
}

func nextCalendarStepAt(state *model.CalendarScheduleState) *timestamp.Time {
	if state.NextStep >= len(state.Steps) {
		return nil
	}
	value := state.Steps[state.NextStep].ScheduledAt
	return &value
}

func newDelivery(notification *model.Notification, integrationID string, cycle int, urgency model.Urgency, now timestamp.Time) *model.NotificationDelivery {
	priority := 0
	var sound *string
	switch urgency {
	case model.UrgencyRoutine:
	case model.UrgencyImportant:
		priority = 1
	case model.UrgencyEmergency:
		priority = 2
		persistent := "persistent"
		sound = &persistent
	}

	publicID := uuid.NewString()
	callbackHash := sha256.Sum256([]byte(publicID))
	callbackCredentialHash := hex.EncodeToString(callbackHash[:])

	return &model.NotificationDelivery{
		ID: uuid.NewString(), PublicID: publicID, NotificationID: notification.ID,
		UserID: notification.UserID, IntegrationID: integrationID, Cycle: cycle, Provider: "pushover",
		Priority: priority, Sound: sound, State: model.DeliveryQueued,
		NextAttemptAt: now, CallbackCredentialHash: &callbackCredentialHash,
		ProviderState: model.ProviderState{
			Version:        model.AnchorDocumentVersion,
			RetryExpiresAt: providerRetryExpiry(notification, now),
		},
		CreatedAt: now, UpdatedAt: now,
	}
}

func providerRetryExpiry(notification *model.Notification, createdAt timestamp.Time) *timestamp.Time {
	expiresAt := createdAt.Add(providerRecoveryWindow)
	if notification.ScheduleState.State != nil && createdAt.Before(notification.ScheduleState.State.CutoffAt.Time) &&
		notification.ScheduleState.State.CutoffAt.Before(expiresAt.Time) {
		expiresAt = notification.ScheduleState.State.CutoffAt
	}
	if notification.DeadlineAt != nil && notification.DeadlineAt.Before(expiresAt.Time) {
		expiresAt = *notification.DeadlineAt
	}

	return &expiresAt
}

// RunDispatcher takes one due delivery and sends it. The run is one trace, its
// claim included; a run that finds nothing due leaves none.
func (w *Workers) RunDispatcher(ctx context.Context) error {
	_, err := runWork(ctx, jobDelivery, nil, w.runDispatcher, itemOptions()...)

	return err
}

func (w *Workers) runDispatcher(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	delivery, err := w.claimDelivery(ctx, now)
	if errors.Is(err, repository.ErrNotificationNotFound) || errors.Is(err, repository.ErrNotificationConflict) {
		if errors.Is(err, repository.ErrNotificationConflict) {
			decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "claim_lost"))
		}
		w.loopWorked(workerDispatcher)
		quietWork(ctx)
		return nil
	}
	if err != nil {
		return w.loopFailed(ctx, workerDispatcher, err)
	}
	w.loopWorked(workerDispatcher)

	noteDelivery(ctx, delivery, now.Time)
	ctx = decision.With(ctx, deliveryFacts(delivery)...)
	if err := w.dispatchClaimedDelivery(ctx, delivery, now); err != nil {
		return w.itemFailed(ctx, workerDispatcher, delivery.ID, err,
			"notification_id", delivery.NotificationID, "delivery_id", delivery.ID, "cycle", delivery.Cycle, "user_id", delivery.UserID)
	}
	w.itemWorked(workerDispatcher, delivery.ID)

	return nil
}

func (w *Workers) dispatchClaimedDelivery(ctx context.Context, delivery *model.NotificationDelivery, now timestamp.Time) error {
	var (
		notification *model.Notification
		preparation  *deliveryDispatchPreparation
	)
	if err := telemetry.Phase(ctx, phasePrepare, func(ctx context.Context) error {
		var err error
		notification, err = w.repo.Notification(ctx, delivery.UserID, delivery.NotificationID)
		if err != nil {
			return err
		}
		noteWork(ctx, originKey.String(string(notification.Origin)), notificationStateKey.String(string(notification.State)))
		if notification.RuleID != nil {
			noteWork(ctx, ruleIDKey.String(*notification.RuleID))
		}
		preparation, err = w.prepareDeliveryDispatch(ctx, delivery, notification, now)

		return err
	}); err != nil || preparation == nil {
		return err
	}

	return w.sendClaimedDelivery(ctx, delivery, notification, preparation, now)
}

// claimDelivery takes the most urgent due delivery. After a long run of urgent
// ones it takes the oldest instead, so a steady stream of urgent or repeatedly
// failing deliveries cannot hold back lower urgencies forever.
func (w *Workers) claimDelivery(ctx context.Context, now timestamp.Time) (*model.NotificationDelivery, error) {
	order := repository.MostUrgentFirst
	if w.urgentClaims.Load() >= urgentClaimStreak {
		order = repository.OldestFirst
		noteWork(ctx, claimOrderKey.String("oldest_first"))
	} else {
		noteWork(ctx, claimOrderKey.String("most_urgent_first"))
	}
	delivery, err := w.repo.ClaimDelivery(ctx, w.workerID, order, now, now.Add(30*time.Second))
	if errors.Is(err, repository.ErrNotificationNotFound) {
		w.urgentClaims.Store(0)
	}
	if err != nil {
		return nil, err
	}
	if order == repository.OldestFirst {
		decision.Record(ctx, decision.New(decision.FallbackUsed, "oldest_delivery_claimed",
			append(deliveryFacts(delivery), decision.Int("urgent_in_a_row", urgentClaimStreak))...))
	}
	if order == repository.OldestFirst || delivery.Priority == 0 {
		w.urgentClaims.Store(0)
	} else {
		w.urgentClaims.Add(1)
	}

	return delivery, nil
}

type deliveryDispatchPreparation struct {
	token          string
	userKey        string
	retryExpiresAt *timestamp.Time
}

func (w *Workers) prepareDeliveryDispatch(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	now timestamp.Time,
) (*deliveryDispatchPreparation, error) {
	if notification.Terminal() {
		noteWork(ctx, reasonKey.String(reasonNotificationEnded))
		decision.Record(ctx, decision.New(vocabulary.PromptSkipped, "notification_ended", decision.Name("state", string(notification.State))))
		_, err := w.repo.CancelNotificationDeliveries(ctx, notification.UserID, notification.ID, now)
		return nil, err
	}
	if settled, err := w.settleAcceptedInform(ctx, notification, now); settled || err != nil {
		if settled {
			noteWork(ctx, reasonKey.String(reasonAlreadyAccepted))
			w.queued.forget(delivery.ID)
		}
		return nil, err
	}
	retryExpiresAt := delivery.ProviderState.RetryExpiresAt
	if retryExpiresAt == nil {
		retryExpiresAt = providerRetryExpiry(notification, delivery.CreatedAt)
		delivery.ProviderState.Version = model.AnchorDocumentVersion
		delivery.ProviderState.RetryExpiresAt = retryExpiresAt
	}
	if notification.DeadlineAt != nil && !notification.DeadlineAt.After(now.Time) {
		noteWork(ctx, reasonKey.String(reasonDeadlinePassed))
		updated, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationActive, model.NotificationQueued, model.NotificationSnoozed},
			model.NotificationMissed, now, nil, nil)
		if err != nil {
			return nil, err
		}
		noteState(ctx, updated)
		if notificationEnded(ctx, updated, model.NotificationMissed, metrics.EndedDeadline) {
			decision.Record(ctx, decision.New(vocabulary.NotificationMissed, "deadline_passed_in_queue",
				decision.Time("deadline_at", notification.DeadlineAt.Time),
				decision.Int("queued_s", int(secondsSince(now, &delivery.CreatedAt))),
				decision.Int("prompts_sent", notification.PromptCount)))
		}

		return nil, w.cleanupNotification(ctx, notification, now)
	}
	if delivery.ProviderState.RecoveryActive && retryExpiresAt != nil && !retryExpiresAt.After(now.Time) {
		noteWork(ctx, reasonKey.String(reasonRecoveryWindowOver))
		return nil, w.exhaustDeliveryRecovery(ctx, notification, delivery, now)
	}

	settings, err := w.repo.Settings(ctx, delivery.UserID)
	if err != nil {
		return nil, err
	}
	if settings.ConnectionHealth == model.ConnectionUnhealthy {
		w.hold(ctx, delivery.ID, reasonUnhealthy, heldNote(reasonUnhealthy, decision.Name("unhealthy_since", atOrNone(settings.ConnectionLastTestedAt))),
			"Anchor queued delivery held because the Pushover connection is unhealthy", slog.LevelWarn,
			append(deliveryFields(notification, delivery), "unhealthy_since", atOrNone(settings.ConnectionLastTestedAt))...)
		return nil, w.repo.RetryDelivery(ctx, delivery.ID, now.Add(time.Minute), now, delivery.ProviderState)
	}

	token, userKey, err := w.anchor.PushoverCredentials(ctx, delivery.UserID)
	if err != nil {
		reason, level := credentialTrouble(err)
		message := "Anchor queued delivery deferred because no integration is configured"
		fields := deliveryFields(notification, delivery)
		if reason == reasonCredentials {
			message = "Anchor queued delivery held because its Pushover credentials cannot be read"
			fields = append(fields, credentialFields(err)...)
		}
		w.hold(ctx, delivery.ID, reason, heldNote(reason), message, level, fields...)
		return nil, w.repo.RetryDelivery(ctx, delivery.ID, now.Add(time.Minute), now, delivery.ProviderState)
	}

	if since, held := w.released(delivery.ID); held {
		slog.InfoContext(ctx, "Anchor held delivery resumed",
			append(deliveryFields(notification, delivery), "held_seconds", int64(now.Sub(since).Seconds()))...)
	}

	return &deliveryDispatchPreparation{
		token: token, userKey: userKey, retryExpiresAt: retryExpiresAt,
	}, nil
}

func (w *Workers) sendClaimedDelivery(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	preparation *deliveryDispatchPreparation,
	now timestamp.Time,
) error {
	responseToken, err := w.tokens.Issue(ctx, notification)
	if err != nil {
		return err
	}

	responseURL := w.frontendURL + "/respond/" + notification.PublicID + "#token=" + responseToken
	callbackURL := w.backendURL + "/webhooks/pushover/receipts/" + delivery.PublicID
	expire := 1800
	if notification.DeadlineAt != nil {
		remaining := int(notification.DeadlineAt.Sub(now.Time).Seconds())
		expire = min(expire, max(60, remaining))
	}
	sendRequest := buildPushoverSendRequest(
		delivery, notification, preparation.token, preparation.userKey, responseURL, callbackURL, expire,
	)
	sendStarted := time.Now()
	result, sendErr := w.provider.Send(ctx, sendRequest)
	w.metrics.recordSend(ctx, sendStarted, sendErr != nil)

	return telemetry.Phase(ctx, phaseStoreResult, func(ctx context.Context) error {
		return w.storeSendResult(ctx, delivery, notification, preparation, now, result, sendErr, expire)
	})
}

func (w *Workers) storeSendResult(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	preparation *deliveryDispatchPreparation,
	now timestamp.Time,
	result pushover.SendResult,
	sendErr error,
	expire int,
) error {
	answered := w.clock.Now()
	finished := timestamp.From(answered)
	queuedFor := w.noteQueued(ctx, delivery, answered)
	attemptNumber, countErr := w.repo.DeliveryAttemptCount(ctx, delivery.ID)
	if countErr != nil {
		if sendErr == nil {
			return w.sentButNotRecorded(ctx, delivery, notification, result.Receipt != "", countErr)
		}
		return countErr
	}
	attemptNumber++

	attempt := &model.NotificationDeliveryAttempt{
		ID: uuid.NewString(), DeliveryID: delivery.ID, UserID: delivery.UserID,
		AttemptNumber: attemptNumber, StartedAt: now, FinishedAt: &finished,
	}
	noteWork(ctx, deliveryAttemptKey.Int(attemptNumber))
	if result.RequestID != "" {
		attempt.ProviderRequestID = &result.RequestID
	}
	if result.HTTPStatus != 0 {
		attempt.HTTPStatus = &result.HTTPStatus
	}
	if status, ok := pushover.HTTPStatus(sendErr); ok {
		attempt.HTTPStatus = &status
	}

	if sendErr == nil {
		return w.acceptProviderDelivery(ctx, delivery, notification, attempt, result, finished, expire, queuedFor)
	}

	return w.handleProviderDeliveryFailure(
		ctx,
		delivery,
		notification,
		attempt,
		sendErr,
		attemptNumber,
		finished,
		preparation.retryExpiresAt,
	)
}

func (w *Workers) acceptProviderDelivery(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	attempt *model.NotificationDeliveryAttempt,
	result pushover.SendResult,
	finished timestamp.Time,
	expire int,
	queuedFor []any,
) error {
	// The provider has the message whatever happens to the bookkeeping below.
	w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeAccepted, "")
	w.metrics.recordAccepted(ctx, delivery, finished.Time)

	attempt.Outcome = model.DeliveryAttemptAccepted
	if err := w.repo.RecordAttempt(ctx, attempt); err != nil {
		return w.sentButNotRecorded(ctx, delivery, notification, result.Receipt != "", err)
	}
	var requestID, receipt *string
	if result.RequestID != "" {
		requestID = &result.RequestID
	}
	if delivery.Priority == 2 && result.Receipt != "" {
		receipt = &result.Receipt
	}
	var expiresAt *timestamp.Time
	if delivery.Priority == 2 {
		expiresAt = timestamp.Ptr(finished.Add(time.Duration(expire) * time.Second).Time)
	}
	var nextPromptAt *timestamp.Time
	if notification.ResponseRequirement != model.ResponseInform {
		next := finished.Add(time.Duration(notification.RepeatSeconds) * time.Second)
		if expiresAt != nil {
			next = *expiresAt
		}
		nextPromptAt = &next
	}
	var (
		sent *model.Notification
		err  error
	)
	if notification.ResponseRequirement == model.ResponseInform {
		sent, err = w.repo.AcceptInformDelivery(
			ctx, delivery.ID, notification.UserID, notification.ID, requestID, receipt, finished, expiresAt,
		)
	} else {
		err = w.repo.AcceptDelivery(
			ctx, delivery.ID, notification.UserID, notification.ID, requestID, receipt, finished, expiresAt, nextPromptAt,
		)
	}
	if err != nil {
		return w.sentButNotRecorded(ctx, delivery, notification, receipt != nil, err)
	}
	noteWork(ctx, nextPromptAtKey.String(atOrNone(nextPromptAt)))
	w.queued.forget(delivery.ID)
	slog.InfoContext(ctx, "Anchor delivery accepted", append(append(deliveryFields(notification, delivery),
		"attempt", attempt.AttemptNumber,
		"urgency", urgencyLabel(delivery.Priority),
		"queued_seconds", secondsSince(finished, &delivery.CreatedAt),
		"next_prompt_at", atOrNone(nextPromptAt)), queuedFor...)...)
	if sent != nil {
		noteState(ctx, sent)
		notificationEnded(ctx, sent, model.NotificationSent, metrics.EndedDelivered)
	}

	if err := w.repo.MarkConnectionHealth(ctx, delivery.UserID, model.ConnectionHealthy, finished); err != nil && !interrupted(ctx) {
		connectionHealthNotSaved(ctx, delivery.UserID, model.ConnectionHealthy, err)
	}
	if sent != nil {
		return w.finishInformDelivery(ctx, notification, delivery, receipt, finished)
	}

	return nil
}

// noteQueued puts on the trace how long the delivery had been queued when Pushover
// answered, and returns the same for a line. It is empty when this process did not
// queue the delivery.
func (w *Workers) noteQueued(ctx context.Context, delivery *model.NotificationDelivery, answered time.Time) []any {
	waited, known := w.queued.since(delivery.ID, answered)
	if !known {
		return nil
	}
	noteWork(ctx, deliveryQueuedMSKey.Int64(waited.Milliseconds()))

	return []any{"queued_ms", waited.Milliseconds()}
}

// sentButNotRecorded writes the line of the one failure that can repeat a message
// or leave a phone ringing: Pushover has the message, and Anchor could not save
// that. A delivery that is still claimed is sent again when its lease ends, unless it
// is an inform whose attempt was saved (settleAcceptedInform), and a receipt that was
// not saved cannot be canceled.
func (w *Workers) sentButNotRecorded(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	receiptLost bool,
	err error,
) error {
	level := slog.LevelError
	if interrupted(ctx) {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, "Anchor delivery sent but not recorded", append(deliveryFields(notification, delivery),
		"receipt_lost", receiptLost, "error_kind", workErrorKind(err), "error", logtext.Clean(err))...)
	decision.Record(ctx, sentNotRecorded(err, decision.Bool("receipt_lost", receiptLost), decision.Name("error_kind", workErrorKind(err))))

	return &loggedError{err: err}
}

func (w *Workers) handleProviderDeliveryFailure(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	attempt *model.NotificationDeliveryAttempt,
	sendErr error,
	attemptNumber int,
	finished timestamp.Time,
	retryExpiresAt *timestamp.Time,
) error {
	attempt.Outcome = "failed"
	safeCode := deliveryFailureCode(sendErr)
	delivery.ProviderState.LastErrorCode = &safeCode
	if errors.Is(sendErr, pushover.ErrTemporary) ||
		errors.Is(sendErr, pushover.ErrRateLimited) ||
		errors.Is(sendErr, pushover.ErrQuotaExhausted) {
		delivery.ProviderState.RecoveryActive = true
	}
	if errors.Is(sendErr, pushover.ErrInvalidCredentials) {
		if err := w.repo.MarkConnectionHealth(ctx, delivery.UserID, model.ConnectionUnhealthy, finished); err != nil && !interrupted(ctx) {
			connectionHealthNotSaved(ctx, delivery.UserID, model.ConnectionUnhealthy, err)
		}
	}
	attempt.SafeErrorCode = &safeCode
	if err := w.repo.RecordAttempt(ctx, attempt); err != nil {
		return err
	}

	if errors.Is(sendErr, pushover.ErrInvalidCredentials) {
		noteWork(ctx, reasonKey.String(reasonRefusedByProvider))
		slog.WarnContext(ctx, "Anchor delivery suspended for invalid credentials",
			append(deliveryFields(notification, delivery), "attempt", attemptNumber, "safe_error", safeCode)...)
		decision.Record(ctx, decision.New(vocabulary.DeliveryHeld, "credentials_refused", decision.Int("attempt", attemptNumber)).LoggedElsewhere())
		w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeSuspended, safeCode)
		return w.repo.RetryDelivery(
			ctx,
			delivery.ID,
			finished.Add(time.Minute),
			finished,
			delivery.ProviderState,
		)
	}
	if errors.Is(sendErr, pushover.ErrInvalidContent) ||
		errors.Is(sendErr, pushover.ErrMissingReceipt) && attemptNumber >= 5 {
		if err := w.repo.FailDelivery(ctx, delivery.ID, finished, delivery.ProviderState); err != nil {
			return err
		}
		updated, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
			model.NotificationDeliveryFailed, finished, nil, nil)
		w.queued.forget(delivery.ID)
		if err == nil {
			noteState(ctx, updated)
			notificationEnded(ctx, updated, model.NotificationDeliveryFailed, metrics.EndedRefused)
		}
		slog.ErrorContext(ctx, "Anchor delivery failed",
			append(deliveryFields(notification, delivery), "attempt", attemptNumber, "safe_error", safeCode)...)
		refused := decision.New(vocabulary.GaveUp, "content_refused", decision.Int("attempt", attemptNumber))
		if errors.Is(sendErr, pushover.ErrMissingReceipt) {
			refused = decision.New(vocabulary.GaveUp, "receipt_never_given", decision.Int("attempt", attemptNumber))
		}
		decision.Record(ctx, refused.LoggedElsewhere())
		w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeFailed, safeCode)
		return err
	}

	retryDelay := failureRetryDelay(sendErr, delivery.ID, attemptNumber)
	nextAttempt := finished.Add(retryDelay)
	clipped := false
	if retryExpiresAt != nil && nextAttempt.After(retryExpiresAt.Time) {
		nextAttempt = *retryExpiresAt
		clipped = true
	}
	rule := failureRetryRule(sendErr, delivery.ID, attemptNumber)
	noteWork(ctx, nextAttemptAtKey.String(nextAttempt.String()), retryRuleKey.String(rule), retryClippedKey.Bool(clipped))
	slog.WarnContext(ctx, "Anchor delivery retry scheduled", append(deliveryFields(notification, delivery),
		"attempt", attemptNumber,
		"next_attempt_at", nextAttempt.String(),
		"retry_rule", rule,
		"clipped", clipped,
		"safe_error", safeCode,
		"error_kind", workErrorKind(sendErr))...)
	decision.Record(ctx, retryNote(rule, decision.Int("attempt", attemptNumber), decision.Seconds("delay_s", nextAttempt.Sub(finished.Time)),
		decision.Bool("clipped", clipped), decision.Name("safe_error", safeCode)).LoggedElsewhere())
	w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeRetry, safeCode)

	return w.repo.RetryDelivery(ctx, delivery.ID, nextAttempt, finished, delivery.ProviderState)
}

// failureRetryDelay adapts the standard backoff to what Pushover said. An
// exhausted quota is checked about hourly, because it can be raised before it
// resets, or at the reset if that comes sooner. A short-term limit is never
// retried before the time Pushover asked for, up to the maximum delay.
func failureRetryDelay(sendErr error, deliveryID string, attemptNumber int) time.Duration {
	retryAfter := pushover.RetryAfter(sendErr)
	if errors.Is(sendErr, pushover.ErrQuotaExhausted) {
		delay := jitteredRetryDelay(providerMaximumRetryDelay, deliveryID, attemptNumber)
		if retryAfter > 0 {
			delay = min(delay, max(retryAfter, providerMinimumRetryDelay))
		}

		return delay
	}

	return max(providerRetryDelay(deliveryID, attemptNumber), min(retryAfter, providerMaximumRetryDelay))
}

// failureRetryRule names what set the delay of failureRetryDelay: Anchor's own
// backoff, the time Pushover asked for, or a used-up quota.
func failureRetryRule(sendErr error, deliveryID string, attemptNumber int) string {
	switch {
	case errors.Is(sendErr, pushover.ErrQuotaExhausted):
		return "quota"
	case min(pushover.RetryAfter(sendErr), providerMaximumRetryDelay) > providerRetryDelay(deliveryID, attemptNumber):
		return "retry_after"
	default:
		return "backoff"
	}
}

func providerRetryDelay(deliveryID string, attemptNumber int) time.Duration {
	var base time.Duration
	switch attemptNumber {
	case 1:
		return providerMinimumRetryDelay
	case 2:
		return 30 * time.Second
	case 3:
		return 2 * time.Minute
	case 4:
		return 5 * time.Minute
	case 5:
		base = 15 * time.Minute
	case 6:
		base = 30 * time.Minute
	default:
		base = providerMaximumRetryDelay
	}

	return jitteredRetryDelay(base, deliveryID, attemptNumber)
}

func jitteredRetryDelay(base time.Duration, deliveryID string, attemptNumber int) time.Duration {
	sum := sha256.Sum256([]byte(deliveryID + ":" + strconv.Itoa(attemptNumber)))
	bucket := int(sum[0])<<8 | int(sum[1])
	jitter := time.Duration(bucket%1001) * base / 10000

	return base + jitter
}

func (w *Workers) exhaustDeliveryRecovery(
	ctx context.Context,
	notification *model.Notification,
	delivery *model.NotificationDelivery,
	now timestamp.Time,
) error {
	safeCode := "provider_temporary_exhausted"
	lastError := "none"
	if delivery.ProviderState.LastErrorCode != nil {
		lastError = *delivery.ProviderState.LastErrorCode
	}
	delivery.ProviderState.LastErrorCode = &safeCode
	if err := w.repo.FailDelivery(ctx, delivery.ID, now, delivery.ProviderState); err != nil {
		return err
	}
	updated, err := w.repo.UpdateNotificationState(
		ctx,
		notification.UserID,
		notification.ID,
		[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
		model.NotificationDeliveryFailed,
		now,
		nil,
		nil,
	)
	w.queued.forget(delivery.ID)
	if err == nil {
		noteState(ctx, updated)
		notificationEnded(ctx, updated, model.NotificationDeliveryFailed, metrics.EndedRecoveryWindow)
	}
	slog.ErrorContext(ctx, "Anchor delivery recovery window exhausted",
		append(deliveryFields(notification, delivery), "safe_error", safeCode, "last_error", lastError,
			"queued_seconds", secondsSince(now, &delivery.CreatedAt))...)
	decision.Record(ctx, decision.New(vocabulary.GaveUp, "recovery_window_over", decision.Name("last_error", lastError),
		decision.Int("queued_s", int(secondsSince(now, &delivery.CreatedAt)))).LoggedElsewhere())
	w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeFailed, safeCode)

	return err
}

func buildPushoverSendRequest(
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	token, userKey, responseURL, callbackURL string,
	expire int,
) pushover.SendRequest {
	sound := ""
	if delivery.Sound != nil {
		sound = *delivery.Sound
	}
	request := pushover.SendRequest{
		Token: token, User: userKey, Title: notification.Title, Message: notification.Message,
		URL: responseURL, URLTitle: "Respond in Anchor", Priority: delivery.Priority,
		Sound: sound,
	}
	if delivery.Priority == 2 {
		request.Retry = 60
		request.Expire = expire
		request.CallbackURL = callbackURL
	}

	return request
}

// settleAcceptedInform ends an inform notification that Pushover has taken and that
// is still open, instead of sending it again. The acceptance and the end are one
// write, so this finds only what was cut off before that write, with the attempt
// saved, and what builds that wrote the two apart left behind.
func (w *Workers) settleAcceptedInform(ctx context.Context, notification *model.Notification, now timestamp.Time) (bool, error) {
	if notification.ResponseRequirement != model.ResponseInform {
		return false, nil
	}
	accepted, err := w.repo.AcceptedDelivery(ctx, notification.UserID, notification.ID)
	if errors.Is(err, repository.ErrNotificationNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	sent, err := w.repo.SettleAcceptedInform(ctx, accepted, now)
	if err != nil {
		return false, err
	}
	w.queued.forget(accepted.ID)
	noteState(ctx, sent)
	if notificationEnded(ctx, sent, model.NotificationSent, metrics.EndedDelivered) {
		// The delivery's own trace has these ids already.
		decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "already_accepted",
			decision.ID("accepted_delivery_id", accepted.ID), decision.Name("accepted_at", atOrNone(accepted.AcceptedAt)),
			decision.Name("state_before", string(notification.State))))
	}

	return true, w.finishInformDelivery(ctx, notification, accepted, accepted.ProviderReceipt, now)
}

// finishInformDelivery puts away what an inform notification that ended as sent
// leaves behind.
func (w *Workers) finishInformDelivery(
	ctx context.Context,
	notification *model.Notification,
	delivery *model.NotificationDelivery,
	receipt *string,
	finished timestamp.Time,
) error {
	if delivery.Priority == 2 && receipt != nil {
		if err := w.repo.RevokeResponseTokens(ctx, notification.UserID, notification.ID, finished); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Anchor emergency receipt retained", deliveryFields(notification, delivery)...)
		decision.Record(ctx, decision.New(decision.FollowupSkipped, "receipt_left_active").LoggedElsewhere())

		return nil
	}

	return w.cleanupNotification(ctx, notification, finished)
}

func deliveryFailureCode(err error) string {
	switch {
	case errors.Is(err, pushover.ErrInvalidCredentials):
		return "invalid_credentials"
	case errors.Is(err, pushover.ErrInvalidContent):
		return "invalid_content"
	case errors.Is(err, pushover.ErrMissingReceipt):
		return "provider_missing_receipt"
	case errors.Is(err, pushover.ErrRateLimited):
		return "provider_rate_limited"
	case errors.Is(err, pushover.ErrQuotaExhausted):
		return "provider_quota_exhausted"
	default:
		return "provider_temporary"
	}
}

func (w *Workers) RunReceiptReconciler(ctx context.Context) error {
	return w.runReceiptReconciler(ctx, triggerTimer)
}

// runReceiptReconciler makes one pass over every owner's receipts. Its trace
// says who started it; a pass of the timer that changed nothing leaves none.
func (w *Workers) runReceiptReconciler(ctx context.Context, trigger string) error {
	attributes := []attribute.KeyValue{triggerKey.String(trigger)}
	if request := trace.SpanContextFromContext(ctx); request.IsValid() {
		attributes = append(attributes, requestTraceIDKey.String(request.TraceID().String()))
	}

	_, err := runWork(ctx, jobReconciler, attributes, func(ctx context.Context) error {
		changed, err := w.reconcileReceipts(ctx, attributes)
		noteWork(ctx, attribute.Int("anchor.receipts_recorded", changed))
		if err == nil && changed == 0 && trigger == triggerTimer {
			quietWork(ctx)
		}

		return err
	}, telemetry.WithJobSpanBudget(tickSpanBudget))

	return err
}

// reconcileReceipts returns how many receipts left a trace of their own.
func (w *Workers) reconcileReceipts(ctx context.Context, origin []attribute.KeyValue) (int, error) {
	recorded := 0
	// item works on one receipt in its own trace. The error ends the pass.
	item := func(delivery *model.NotificationDelivery, step string, process func(ctx context.Context) error) error {
		attributes := append([]attribute.KeyValue{
			notificationIDKey.String(delivery.NotificationID),
			deliveryIDKey.String(delivery.ID),
			userIDKey.String(delivery.UserID),
			attribute.String("anchor.receipt.step", step),
		}, origin...)
		quiet, err := runWork(ctx, jobReconcilerItem, attributes, func(ctx context.Context) error {
			ctx = decision.With(ctx, deliveryFacts(delivery)...)
			if err := process(ctx); err != nil {
				return w.itemFailed(ctx, workerReconciler, delivery.ID, err, append(receiptFields(delivery), "step", step)...)
			}
			w.itemWorked(workerReconciler, delivery.ID)

			return nil
		}, itemOptions()...)
		if !quiet {
			recorded++
		}

		return err
	}

	canceled, err := w.repo.CanceledReceipts(ctx, 100)
	if err != nil {
		return recorded, w.loopFailed(ctx, workerReconciler, err)
	}
	for index, delivery := range canceled {
		if delivery.ProviderReceipt == nil {
			continue
		}
		if err := item(delivery, receiptStepCancel, func(ctx context.Context) error {
			return w.settleCanceledReceipt(ctx, delivery)
		}); err != nil {
			w.passEnded(ctx, delivery, receiptStepCancel, err, len(canceled)-index-1)
			return recorded, err
		}
	}

	reconcileAt := timestamp.From(w.clock.Now())
	expired, err := w.repo.ExpiredReceipts(ctx, reconcileAt, 100)
	if err != nil {
		return recorded, w.loopFailed(ctx, workerReconciler, err)
	}
	for index, delivery := range expired {
		if err := item(delivery, receiptStepExpire, func(ctx context.Context) error {
			if err := w.repo.MarkReceiptExpired(ctx, delivery.ID, reconcileAt); err != nil {
				return err
			}
			w.released(delivery.ID)
			noteOutcome(ctx, outcomeExpired, "")
			slog.InfoContext(ctx, "Anchor emergency receipt expired",
				append(receiptFields(delivery), "decided_by", decidedByAnchor)...)
			decision.Record(ctx, decision.New(decision.FollowupSkipped, "closed_by_own_clock",
				decision.Name("expired_at", atOrNone(delivery.ExpiresAt))).LoggedElsewhere())

			return nil
		}); err != nil {
			w.passEnded(ctx, delivery, receiptStepExpire, err, len(expired)-index-1)
			return recorded, err
		}
	}

	deliveries, err := w.repo.ActiveReceipts(ctx, reconcileAt, 100)
	if err != nil {
		return recorded, w.loopFailed(ctx, workerReconciler, err)
	}
	w.loopWorked(workerReconciler)
	noteWork(ctx, attribute.Int("anchor.receipts_canceled", len(canceled)),
		attribute.Int("anchor.receipts_expired", len(expired)), attribute.Int("anchor.receipts_active", len(deliveries)))

	for index, delivery := range deliveries {
		if delivery.ProviderReceipt == nil {
			continue
		}
		passEnded := false
		if err := item(delivery, receiptStepCheck, func(ctx context.Context) error {
			ended, err := w.checkActiveReceipt(ctx, delivery)
			passEnded = ended

			return err
		}); err != nil {
			w.passEnded(ctx, delivery, receiptStepCheck, err, len(deliveries)-index-1)
			return recorded, err
		}
		if passEnded {
			if left := len(deliveries) - index - 1; left > 0 {
				// They are read at the next pass, 30 seconds later.
				decision.Record(ctx, decision.New(decision.FollowupSkipped, "pass_ended_after_answer",
					decision.Int("count", left), decision.ID("delivery_id", delivery.ID)))
			}
			return recorded, nil
		}
	}

	return recorded, nil
}

// settleCanceledReceipt stops Pushover repeating a message whose delivery was
// canceled, and clears the receipt from the row.
func (w *Workers) settleCanceledReceipt(ctx context.Context, delivery *model.NotificationDelivery) error {
	token, _, credentialErr := w.anchor.PushoverCredentials(ctx, delivery.UserID)
	if credentialErr != nil {
		w.holdReceipt(ctx, delivery, receiptStepCancel, credentialErr)
		return nil
	}
	if cancelErr := w.provider.Cancel(ctx, token, *delivery.ProviderReceipt); cancelErr != nil {
		if errors.Is(cancelErr, pushover.ErrTemporary) {
			w.holdReceipt(ctx, delivery, receiptStepCancel, cancelErr)
			return nil
		}
		return cancelErr
	}
	if markErr := w.repo.MarkProviderCanceled(ctx, delivery.ID, timestamp.From(w.clock.Now())); markErr != nil {
		return markErr
	}
	w.released(delivery.ID)
	noteOutcome(ctx, outcomeCanceled, "")
	if _, logged := w.confirmedCancels.clear(*delivery.ProviderReceipt); !logged {
		slog.InfoContext(ctx, "Anchor emergency receipt canceled", receiptFields(delivery)...)
	}

	return nil
}

// checkActiveReceipt asks Pushover about one receipt and stores what changed. It
// reports whether the pass ends here, as it does after an answer that ended the
// notification.
func (w *Workers) checkActiveReceipt(ctx context.Context, delivery *model.NotificationDelivery) (bool, error) {
	token, _, credentialErr := w.anchor.PushoverCredentials(ctx, delivery.UserID)
	if credentialErr != nil {
		w.holdReceipt(ctx, delivery, receiptStepCheck, credentialErr)
		return false, nil
	}

	result, receiptErr := w.provider.Receipt(ctx, token, *delivery.ProviderReceipt)
	if receiptErr != nil {
		if errors.Is(receiptErr, pushover.ErrTemporary) {
			w.holdReceipt(ctx, delivery, receiptStepCheck, receiptErr)
			return false, nil
		}
		if errors.Is(receiptErr, pushover.ErrReceiptNotFound) {
			if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, timestamp.From(w.clock.Now())); markErr != nil {
				return false, markErr
			}
			w.released(delivery.ID)
			noteOutcome(ctx, outcomeReceiptNotFound, "")
			slog.WarnContext(ctx, "Anchor emergency receipt no longer available",
				append(receiptFields(delivery), "safe_error", "provider_receipt_not_found")...)
			decision.Record(ctx, decision.New(decision.AnswerReclassified, "receipt_not_found").LoggedElsewhere())
			return false, nil
		}
		return false, receiptErr
	}
	w.released(delivery.ID)
	if !result.Acknowledged && !result.Expired {
		noteOutcome(ctx, outcomeUnchanged, "")
		quietWork(ctx)
		return false, nil
	}

	now := timestamp.From(w.clock.Now())
	notification, notificationErr := w.repo.Notification(ctx, delivery.UserID, delivery.NotificationID)
	if notificationErr != nil {
		return false, notificationErr
	}
	if result.Acknowledged {
		noteOutcome(ctx, outcomeAcknowledged, "")
		if notification.ResponseRequirement == model.ResponseInform {
			if markErr := w.repo.MarkReceiptAcknowledged(ctx, delivery.ID, now); markErr != nil {
				return false, markErr
			}
			slog.InfoContext(ctx, "Anchor emergency receipt acknowledged",
				append(deliveryFields(notification, delivery), "state", notification.State)...)
			return false, nil
		}
		terminal := notification.ResponseRequirement == model.ResponseAcknowledge
		next := now.Add(time.Duration(notification.CompletionGraceSeconds) * time.Second)
		updated, updateErr := w.repo.RecordProviderAcknowledgment(ctx, notification.UserID, notification.ID, terminal, now, next)
		if updateErr != nil {
			return false, updateErr
		}
		if terminal {
			// At once: a pass that is cut off below finds it ended the next time.
			notificationEnded(ctx, updated, model.NotificationAcknowledged, metrics.EndedByPushover)
		}
		if markErr := w.repo.MarkReceiptAcknowledged(ctx, delivery.ID, now); markErr != nil {
			return false, markErr
		}
		noteWork(ctx, notificationStateKey.String(string(updated.State)), nextPromptAtKey.String(atOrNone(updated.NextPromptAt)))
		slog.InfoContext(ctx, "Anchor emergency receipt acknowledged", append(deliveryFields(notification, delivery),
			"state", updated.State, "next_prompt_at", atOrNone(updated.NextPromptAt))...)
		acknowledged(ctx, updated, next)
		if terminal {
			return true, w.cleanupNotification(ctx, updated, now)
		}
		if cancelErr := w.cancelNotificationReceipts(ctx, updated, now); cancelErr != nil {
			return false, cancelErr
		}
	}
	if result.Expired {
		if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, now); markErr != nil {
			return false, markErr
		}
		if !result.Acknowledged {
			noteOutcome(ctx, outcomeExpired, "")
		}
		slog.InfoContext(ctx, "Anchor emergency receipt expired",
			append(deliveryFields(notification, delivery), "decided_by", decidedByPushover)...)
	}
	if result.Expired && notification.PromptCount >= notification.MaximumPrompts &&
		notification.ResponseRequirement != model.ResponseInform {
		if _, endErr := w.repo.EndAutomaticReminders(
			ctx,
			notification.UserID,
			notification.ID,
			notification.PromptCount,
			now,
		); endErr == nil {
			decision.Record(ctx, decision.New(vocabulary.GaveUp, "last_receipt_expired",
				decision.Int("prompts_sent", notification.PromptCount)))
		} else if !errors.Is(endErr, repository.ErrNotificationConflict) {
			return false, endErr
		} else {
			decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "changed_meanwhile"))
		}
	}

	return false, nil
}

// holdReceipt records a receipt that was passed over and is tried again at the
// next pass. Until then the phone may go on ringing, or an answer stays unseen.
func (w *Workers) holdReceipt(ctx context.Context, delivery *model.NotificationDelivery, step string, err error) {
	reason, level := reasonProviderTemporary, slog.LevelWarn
	if !errors.Is(err, pushover.ErrTemporary) {
		reason, level = credentialTrouble(err)
	}
	noteOutcome(ctx, outcomeHeld, "")
	w.hold(ctx, delivery.ID, reason, receiptHeldNote(reason, decision.Name("step", step)), "Anchor emergency receipt left for the next pass", level,
		append(receiptFields(delivery), "step", step, "error_kind", workErrorKind(err))...)
}

// ReconcileCallback verifies the unguessable callback credential before using
// the unsigned callback as a hint. Provider receipt state remains authoritative.
func (w *Workers) ReconcileCallback(ctx context.Context, publicID string) error {
	delivery, err := w.repo.DeliveryByPublicID(ctx, publicID)
	if err != nil {
		if errors.Is(err, repository.ErrNotificationNotFound) {
			noteWork(ctx, callbackRefusedKey.String("unknown"))
			decision.Record(ctx, decision.New(vocabulary.RequestRefused, "callback_unknown"))
			return ErrCallbackInvalid
		}
		noteWork(ctx, callbackRefusedKey.String("database_error"))
		if !interrupted(ctx) {
			// The sender is told the callback is invalid, so this is the only record.
			// Its text is left out: a database can quote the credential it was given.
			slog.ErrorContext(ctx, "Anchor callback not checked", "error_kind", workErrorKind(err))
			decision.Record(ctx, decision.New(vocabulary.RequestRefused, "callback_not_checked").LoggedElsewhere())
		}
		return ErrCallbackInvalid
	}
	noteWork(ctx, deliveryIDKey.String(delivery.ID), notificationIDKey.String(delivery.NotificationID))
	if delivery.CallbackCredentialHash == nil {
		noteWork(ctx, callbackRefusedKey.String("no_credential"))
		decision.Record(ctx, decision.New(vocabulary.RequestRefused, "callback_without_credential"))
		return ErrCallbackInvalid
	}
	sum := sha256.Sum256([]byte(publicID))
	candidate := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(candidate), []byte(*delivery.CallbackCredentialHash)) != 1 {
		noteWork(ctx, callbackRefusedKey.String("credential_mismatch"))
		slog.WarnContext(ctx, "Anchor callback verification failed", receiptFields(delivery)...)
		decision.Record(ctx, decision.New(vocabulary.RequestRefused, "callback_mismatch").LoggedElsewhere())
		return ErrCallbackInvalid
	}
	slog.InfoContext(ctx, "Anchor callback verified", receiptFields(delivery)...)

	// The pass has traces of its own, because it also works on other owners'
	// receipts. This span says how long the callback waited for it.
	return telemetry.Phase(ctx, phaseReconcile, func(ctx context.Context) error {
		return w.runReceiptReconciler(ctx, triggerCallback)
	})
}

func (w *Workers) cleanupNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	if err := w.cancelNotificationReceipts(ctx, notification, now); err != nil {
		return err
	}
	if err := w.repo.RevokeResponseTokens(ctx, notification.UserID, notification.ID, now); err != nil && !interrupted(ctx) {
		// The links stay valid until they expire; the notification has ended, so
		// they can change nothing.
		slog.WarnContext(ctx, "Anchor response links not revoked",
			append(notificationFields(notification), "error_kind", workErrorKind(err), "error", logtext.Error(err))...)
	}

	return nil
}

func (w *Workers) cancelNotificationReceipts(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	receipts, err := w.repo.CancelNotificationDeliveries(ctx, notification.UserID, notification.ID, now)
	if err != nil {
		return err
	}
	if len(receipts) == 0 {
		return nil
	}

	token, _, err := w.anchor.PushoverCredentials(ctx, notification.UserID)
	if err != nil {
		if reason, level := credentialTrouble(err); !interrupted(ctx) {
			slog.Log(ctx, level, "Pushover receipt cancellation skipped", append(notificationFields(notification),
				"receipt_count", len(receipts), "reason", reason, "error_kind", workErrorKind(err))...)
			decided(ctx, notification, decision.New(decision.FollowupSkipped, "cancel_without_credentials",
				decision.Int("count", len(receipts)), decision.Name("credentials", reason)).LoggedElsewhere())
		}
		return nil // Local cancellation is durable; absent credentials only prevent best-effort remote cancellation.
	}
	confirmed, failed := 0, 0
	var lastErr error
	for _, receipt := range receipts {
		if cancelErr := w.provider.Cancel(ctx, token, receipt); cancelErr != nil {
			failed++
			lastErr = cancelErr
		} else {
			confirmed++
			// The reconciler clears the receipt from its row, without a second line.
			w.confirmedCancels.allow(receipt, "", w.clock.Now(), 0)
		}
	}
	if failed > 0 && !interrupted(ctx) {
		// The phone may go on ringing until the reconciler's next pass, which has
		// the delivery's id.
		slog.WarnContext(ctx, "Pushover receipt cancellation failed", append(notificationFields(notification),
			"receipt_count", failed, "safe_error", "provider_cancel_failed", "error_kind", workErrorKind(lastErr))...)
		decided(ctx, notification, decision.New(decision.FollowupSkipped, "cancel_failed",
			decision.Int("count", failed), decision.Name("error_kind", workErrorKind(lastErr))).LoggedElsewhere())
	}
	if confirmed > 0 {
		slog.InfoContext(ctx, "Anchor emergency receipt cancellation accepted",
			append(notificationFields(notification), "receipt_count", confirmed)...)
	}

	return nil
}

func DeliverySafeSummary(delivery *model.NotificationDelivery) string {
	return delivery.Provider + ":" + strconv.Itoa(delivery.Cycle) + ":" + string(delivery.State)
}
