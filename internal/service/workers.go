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
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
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
	w.startLoop(ctx, 30*time.Second, "scheduler", w.RunScheduler)
	w.startLoop(ctx, time.Second, "dispatcher", w.RunDispatcher)
	w.startLoop(ctx, 10*time.Second, "notification_sweeper", w.RunSweeper)
	w.startLoop(ctx, 30*time.Second, "receipt_reconciler", w.RunReceiptReconciler)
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
			if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("Anchor worker iteration failed", "worker", name, "error", err)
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
	now := timestamp.From(w.clock.Now())
	automations, err := w.repo.DueAutomations(ctx, now, 100)
	if err != nil {
		return err
	}
	if len(automations) > 0 {
		oldestLag := time.Duration(0)
		if automations[0].NextDueAt != nil {
			oldestLag = max(0, now.Sub(automations[0].NextDueAt.Time))
		}
		slog.InfoContext(ctx, "Anchor scheduler due-automation summary",
			"due_automations", len(automations), "scheduler_lag_seconds", int(oldestLag.Seconds()))
	}

	for _, automation := range automations {
		if err := w.processDueAutomation(ctx, automation, now); err != nil {
			if errors.Is(err, ErrDeliveryIntegrationRequired) {
				slog.WarnContext(ctx, "Anchor scheduled delivery deferred because no integration is configured",
					"automation_id", automation.ID, "user_id", automation.UserID)
				continue
			}
			return err
		}
	}

	reminders, err := w.repo.DueReminders(ctx, now, 100)
	if err != nil {
		return err
	}
	for _, reminder := range reminders {
		if err := w.processDueReminder(ctx, reminder, now); errors.Is(err, repository.ErrNotificationConflict) {
			continue
		} else if err != nil {
			if errors.Is(err, ErrDeliveryIntegrationRequired) {
				slog.WarnContext(ctx, "Anchor scheduled Reminder deferred because no integration is configured",
					"reminder_id", reminder.ID, "user_id", reminder.UserID)
				continue
			}
			return err
		}
	}

	return nil
}

func (w *Workers) processDueReminder(ctx context.Context, reminder *model.Reminder, now timestamp.Time) error {
	if reminder.ScheduleDueAt == nil {
		return nil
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
			return w.repo.UpdateReminderNextDue(ctx, reminder.UserID, reminder.ID, reminder.Kind,
				expectedDue, reminder.Revision, nextDue, now)
		}
		notification = newBirthdayNotification(reminder, settings, policy, state, now)
	case model.ReminderKindExpiration:
		state, stateErr := expirationOccurrenceState(reminder, settings.HomeTimezone, expectedDue)
		if stateErr != nil {
			return stateErr
		}
		if !now.Before(state.CutoffAt.Time) {
			return w.repo.UpdateReminderNextDue(ctx, reminder.UserID, reminder.ID, reminder.Kind,
				expectedDue, reminder.Revision, nil, now)
		}
		notification = newExpirationNotification(reminder, settings, state, now)
	default:
		return nil
	}

	return w.repo.CreateScheduledReminderNotification(ctx, reminder, notification, expectedDue, nextDue)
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
		return nil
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
	notification, _, triggerErr := w.anchor.Trigger(ctx, automation.UserID, automation.ID, input)
	if triggerErr != nil {
		return fmt.Errorf("scheduler create notification: %w", triggerErr)
	}
	catchUpDeadline := due.Add(time.Duration(settings.DefaultCatchUpGraceSeconds) * time.Second)
	if now.After(catchUpDeadline.Time) {
		if _, updateErr := w.repo.UpdateNotificationState(ctx, automation.UserID, notification.ID,
			[]model.NotificationState{model.NotificationQueued}, model.NotificationMissed, now, nil, nil); updateErr != nil {
			return fmt.Errorf("mark late scheduled notification missed: %w", updateErr)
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

	return w.repo.UpdateAutomationNextDue(ctx, automation.UserID, automation.ID, nextTimestamp, now)
}

func (w *Workers) RunSweeper(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	urgent, err := w.repo.SweepableNotifications(ctx, now, repository.MostUrgentFirst, sweepBatchSize)
	if err != nil {
		return err
	}
	sweepErr := w.sweepNotifications(ctx, urgent, now)
	if len(urgent) < sweepBatchSize {
		return sweepErr
	}

	// More was due than one batch holds. Take the oldest as well, so urgent
	// notifications cannot keep the others waiting indefinitely.
	oldest, err := w.repo.SweepableNotifications(ctx, now, repository.OldestFirst, sweepBatchSize)
	if err != nil {
		return errors.Join(sweepErr, err)
	}

	return errors.Join(sweepErr, w.sweepNotifications(ctx, oldest, now))
}

// sweepNotifications processes every notification and reports all failures, so
// one that cannot be processed does not hold back the rest.
func (w *Workers) sweepNotifications(ctx context.Context, notifications []*model.Notification, now timestamp.Time) error {
	var failures []error
	for _, notification := range notifications {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := w.sweepNotification(ctx, notification, now); err != nil {
			failures = append(failures, fmt.Errorf("sweep notification %s: %w", notification.ID, err))
		}
	}

	return errors.Join(failures...)
}

func (w *Workers) sweepNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	if notification.ScheduleState.State != nil {
		if err := w.processCalendarNotification(ctx, notification, now); err != nil && !errors.Is(err, repository.ErrNotificationConflict) {
			return err
		}
		return nil
	}
	snoozedReplay := notification.State == model.NotificationSnoozed &&
		notification.PromptCount > 0
	if notification.DeadlineAt != nil && !notification.DeadlineAt.After(now.Time) {
		if _, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
			model.NotificationMissed, now, nil, nil); err != nil {
			return err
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
			return nil
		} else if endErr != nil {
			return endErr
		}
		slog.InfoContext(ctx, "Anchor automatic reminders ended",
			"automation_id", notification.AutomationID,
			"notification_id", notification.ID,
			"escalation_position", notification.PromptCount,
			"urgency", notification.CurrentUrgency)
		return nil
	}

	nextPromptNumber := notification.PromptCount + 1
	urgency := UrgencyForPrompt(notification, nextPromptNumber)
	if snoozedReplay || completionGraceReplay {
		nextPromptNumber = notification.PromptCount
		urgency = notification.CurrentUrgency
	}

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
			if _, updateErr := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
				[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
				model.NotificationMissed, now, nil, nil); updateErr != nil {
				return updateErr
			}
			return nil
		}
		if allowedAt.After(now.Time) {
			if deferErr := w.repo.DeferNotification(ctx, notification.UserID, notification.ID, timestamp.From(allowedAt), now); deferErr != nil {
				return deferErr
			}
			return nil
		}
	}

	integration, integrationErr := w.repo.DefaultDeliveryIntegration(ctx, notification.UserID, "pushover")
	if integrationErr != nil {
		if errors.Is(integrationErr, repository.ErrAnchorSettingsNotFound) {
			slog.WarnContext(ctx, "Anchor notification delivery deferred because no integration is configured",
				"automation_id", notification.AutomationID,
				"notification_id", notification.ID,
				"user_id", notification.UserID)
			return nil
		}
		return integrationErr
	}
	delivery := newDelivery(notification, integration.ID, 0, urgency, now)
	nextPromptAt := now.Add(time.Duration(notification.RepeatSeconds) * time.Second)
	if urgency == model.UrgencyEmergency {
		nextPromptAt = now.Add(30 * time.Minute)
	}
	var queueErr error
	if snoozedReplay {
		_, queueErr = w.repo.QueueSnoozedDelivery(
			ctx,
			delivery,
			notification.PromptCount,
			nextPromptAt,
			now,
		)
	} else if completionGraceReplay {
		_, queueErr = w.repo.QueueCompletionGraceDelivery(
			ctx,
			delivery,
			notification.PromptCount,
			nextPromptAt,
			now,
		)
	} else {
		_, queueErr = w.repo.QueueDeliveryAndAdvancePrompt(
			ctx,
			delivery,
			notification.PromptCount,
			urgency,
			nextPromptAt,
			now,
		)
	}
	if errors.Is(queueErr, repository.ErrNotificationConflict) {
		return nil
	} else if queueErr != nil {
		return queueErr
	}
	slog.InfoContext(ctx, "Anchor delivery queued",
		"automation_id", notification.AutomationID, "notification_id", notification.ID,
		"delivery_id", delivery.ID, "cycle", delivery.Cycle,
		"escalation_position", nextPromptNumber,
		"completion_grace_replay", completionGraceReplay,
		"snooze_replay", snoozedReplay,
		"urgency", urgency)

	return nil
}

func (w *Workers) processCalendarNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	state := *notification.ScheduleState.State
	if !now.Before(state.CutoffAt.Time) && notification.State != model.NotificationSnoozed {
		for index := state.NextStep; index < len(state.Steps); index++ {
			state.Steps[index].Disposition = "expired"
		}
		expected := state.NextStep
		state.NextStep = len(state.Steps)
		return w.repo.AdvanceCalendarWithoutDelivery(ctx, notification.UserID, notification.ID, expected, state, nil, now)
	}

	replay := notification.State == model.NotificationSnoozed || calendarCompletionGraceReplayPending(notification)
	expectedStep := state.NextStep
	urgency := notification.CurrentUrgency
	if !replay {
		if expectedStep >= len(state.Steps) || state.Steps[expectedStep].ScheduledAt.After(now.Time) {
			return nil
		}
		urgency = state.Steps[expectedStep].Urgency
	}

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
			return w.repo.AdvanceCalendarWithoutDelivery(ctx, notification.UserID, notification.ID, expectedStep, state, next, now)
		}
		if allowedAt.After(now.Time) {
			return w.repo.DeferNotification(ctx, notification.UserID, notification.ID, timestamp.From(allowedAt), now)
		}
	}

	if !replay {
		state.Steps[expectedStep].Disposition = "queued"
		state.NextStep++
	}
	for state.NextStep < len(state.Steps) && !state.Steps[state.NextStep].ScheduledAt.After(now.Time) {
		state.Steps[state.NextStep].Disposition = "superseded"
		state.NextStep++
	}
	next := nextCalendarStepAt(&state)
	integration, err := w.repo.DefaultDeliveryIntegration(ctx, notification.UserID, "pushover")
	if err != nil {
		return err
	}
	delivery := newDelivery(notification, integration.ID, 0, urgency, now)
	_, err = w.repo.QueueCalendarDelivery(ctx, delivery, notification.PromptCount, expectedStep, urgency, state, next, now)
	return err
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

func (w *Workers) RunDispatcher(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	delivery, err := w.claimDelivery(ctx, now)
	if errors.Is(err, repository.ErrNotificationNotFound) || errors.Is(err, repository.ErrNotificationConflict) {
		return nil
	}
	if err != nil {
		return err
	}

	// One trace per claimed delivery; the empty polls above make none.
	ctx, span := startDeliverySpan(ctx, delivery, now.Time)
	err = w.dispatchClaimedDelivery(ctx, delivery, now)
	endDeliverySpan(span, err)

	return err
}

func (w *Workers) dispatchClaimedDelivery(ctx context.Context, delivery *model.NotificationDelivery, now timestamp.Time) error {
	notification, err := w.repo.Notification(ctx, delivery.UserID, delivery.NotificationID)
	if err != nil {
		return err
	}
	preparation, err := w.prepareDeliveryDispatch(ctx, delivery, notification, now)
	if err != nil || preparation == nil {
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
	}
	delivery, err := w.repo.ClaimDelivery(ctx, w.workerID, order, now, now.Add(30*time.Second))
	if errors.Is(err, repository.ErrNotificationNotFound) {
		w.urgentClaims.Store(0)
	}
	if err != nil {
		return nil, err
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
		_, err := w.repo.CancelNotificationDeliveries(ctx, notification.UserID, notification.ID, now)
		return nil, err
	}
	retryExpiresAt := delivery.ProviderState.RetryExpiresAt
	if retryExpiresAt == nil {
		retryExpiresAt = providerRetryExpiry(notification, delivery.CreatedAt)
		delivery.ProviderState.Version = model.AnchorDocumentVersion
		delivery.ProviderState.RetryExpiresAt = retryExpiresAt
	}
	if notification.DeadlineAt != nil && !notification.DeadlineAt.After(now.Time) {
		if _, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationActive, model.NotificationQueued, model.NotificationSnoozed},
			model.NotificationMissed, now, nil, nil); err != nil {
			return nil, err
		}

		return nil, w.cleanupNotification(ctx, notification, now)
	}
	if delivery.ProviderState.RecoveryActive && retryExpiresAt != nil && !retryExpiresAt.After(now.Time) {
		return nil, w.exhaustDeliveryRecovery(ctx, notification, delivery, now)
	}

	settings, err := w.repo.Settings(ctx, delivery.UserID)
	if err != nil {
		return nil, err
	}
	if settings.ConnectionHealth == model.ConnectionUnhealthy {
		return nil, w.repo.RetryDelivery(ctx, delivery.ID, now.Add(time.Minute), now, delivery.ProviderState)
	}

	token, userKey, err := w.anchor.PushoverCredentials(ctx, delivery.UserID)
	if err != nil {
		if errors.Is(err, ErrDeliveryIntegrationRequired) {
			slog.WarnContext(ctx, "Anchor queued delivery deferred because no integration is configured",
				"automation_id", notification.AutomationID,
				"notification_id", notification.ID,
				"delivery_id", delivery.ID,
				"user_id", delivery.UserID)
		}
		return nil, w.repo.RetryDelivery(ctx, delivery.ID, now.Add(time.Minute), now, delivery.ProviderState)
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
	sendCtx, sendSpan := startProviderSendSpan(ctx)
	sendStarted := time.Now()
	result, sendErr := w.provider.Send(sendCtx, sendRequest)
	sendStatus := result.HTTPStatus
	if status, ok := pushover.HTTPStatus(sendErr); ok {
		sendStatus = status
	}
	sendErrorCode := ""
	if sendErr != nil {
		sendErrorCode = deliveryFailureCode(sendErr)
	}
	w.metrics.endProviderSendSpan(ctx, sendSpan, sendStarted, sendStatus, sendErrorCode)

	finished := timestamp.From(w.clock.Now())
	attemptNumber, countErr := w.repo.DeliveryAttemptCount(ctx, delivery.ID)
	if countErr != nil {
		return countErr
	}
	attemptNumber++

	attempt := &model.NotificationDeliveryAttempt{
		ID: uuid.NewString(), DeliveryID: delivery.ID, UserID: delivery.UserID,
		AttemptNumber: attemptNumber, StartedAt: now, FinishedAt: &finished,
	}
	trace.SpanFromContext(ctx).SetAttributes(deliveryAttemptKey.Int(attemptNumber))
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
		return w.acceptProviderDelivery(ctx, delivery, notification, attempt, result, finished, expire)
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
) error {
	// The provider has the message whatever happens to the bookkeeping below.
	w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeAccepted, "")
	w.metrics.recordAccepted(ctx, delivery, finished.Time)

	attempt.Outcome = "accepted"
	if err := w.repo.RecordAttempt(ctx, attempt); err != nil {
		return err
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
	if err := w.repo.AcceptDelivery(
		ctx,
		delivery.ID,
		notification.UserID,
		notification.ID,
		requestID,
		receipt,
		finished,
		expiresAt,
		nextPromptAt,
	); err != nil {
		return err
	}
	slog.InfoContext(ctx, "Anchor delivery accepted",
		"automation_id", notification.AutomationID, "notification_id", notification.ID,
		"delivery_id", delivery.ID, "cycle", delivery.Cycle)

	_ = w.repo.MarkConnectionHealth(ctx, delivery.UserID, model.ConnectionHealthy, finished)
	if notification.ResponseRequirement == model.ResponseInform {
		return w.finishInformDelivery(ctx, notification, delivery, receipt, finished)
	}

	return nil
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
		_ = w.repo.MarkConnectionHealth(ctx, delivery.UserID, model.ConnectionUnhealthy, finished)
	}
	attempt.SafeErrorCode = &safeCode
	if err := w.repo.RecordAttempt(ctx, attempt); err != nil {
		return err
	}

	if errors.Is(sendErr, pushover.ErrInvalidCredentials) {
		slog.WarnContext(ctx, "Anchor delivery suspended for invalid credentials",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID, "safe_error", safeCode)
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
		_, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
			model.NotificationDeliveryFailed, finished, nil, nil)
		slog.WarnContext(ctx, "Anchor delivery failed",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID, "attempt", attemptNumber, "safe_error", safeCode)
		w.metrics.recordOutcome(ctx, delivery, deliveryOutcomeFailed, safeCode)
		return err
	}

	retryDelay := failureRetryDelay(sendErr, delivery.ID, attemptNumber)
	nextAttempt := finished.Add(retryDelay)
	if retryExpiresAt != nil && nextAttempt.After(retryExpiresAt.Time) {
		nextAttempt = *retryExpiresAt
	}
	slog.InfoContext(ctx, "Anchor delivery retry scheduled",
		"automation_id", notification.AutomationID, "notification_id", notification.ID,
		"delivery_id", delivery.ID, "attempt", attemptNumber,
		"next_attempt_at", nextAttempt.String(), "safe_error", safeCode)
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
	delivery.ProviderState.LastErrorCode = &safeCode
	if err := w.repo.FailDelivery(ctx, delivery.ID, now, delivery.ProviderState); err != nil {
		return err
	}
	_, err := w.repo.UpdateNotificationState(
		ctx,
		notification.UserID,
		notification.ID,
		[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
		model.NotificationDeliveryFailed,
		now,
		nil,
		nil,
	)
	slog.WarnContext(ctx, "Anchor delivery recovery window exhausted",
		"automation_id", notification.AutomationID,
		"notification_id", notification.ID,
		"delivery_id", delivery.ID,
		"safe_error", safeCode)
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

func (w *Workers) finishInformDelivery(
	ctx context.Context,
	notification *model.Notification,
	delivery *model.NotificationDelivery,
	receipt *string,
	finished timestamp.Time,
) error {
	if _, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
		[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
		model.NotificationSent, finished, nil, nil); err != nil {
		return err
	}
	if delivery.Priority == 2 && receipt != nil {
		if err := w.repo.RevokeResponseTokens(ctx, notification.UserID, notification.ID, finished); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Anchor emergency receipt retained",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID)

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
	canceled, err := w.repo.CanceledReceipts(ctx, 100)
	if err != nil {
		return err
	}
	for _, delivery := range canceled {
		if delivery.ProviderReceipt == nil {
			continue
		}
		token, _, credentialErr := w.anchor.PushoverCredentials(ctx, delivery.UserID)
		if credentialErr != nil {
			continue
		}
		if cancelErr := w.provider.Cancel(ctx, token, *delivery.ProviderReceipt); cancelErr != nil {
			if errors.Is(cancelErr, pushover.ErrTemporary) {
				continue
			}
			return cancelErr
		}
		if markErr := w.repo.MarkProviderCanceled(ctx, delivery.ID, timestamp.From(w.clock.Now())); markErr != nil {
			return markErr
		}
		slog.InfoContext(ctx, "Anchor emergency receipt canceled",
			"notification_id", delivery.NotificationID, "delivery_id", delivery.ID)
	}

	reconcileAt := timestamp.From(w.clock.Now())
	expired, err := w.repo.ExpiredReceipts(ctx, reconcileAt, 100)
	if err != nil {
		return err
	}
	for _, delivery := range expired {
		if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, reconcileAt); markErr != nil {
			return markErr
		}
		slog.InfoContext(ctx, "Anchor emergency receipt expired",
			"notification_id", delivery.NotificationID, "delivery_id", delivery.ID)
	}

	deliveries, err := w.repo.ActiveReceipts(ctx, reconcileAt, 100)
	if err != nil {
		return err
	}

	for _, delivery := range deliveries {
		if delivery.ProviderReceipt == nil {
			continue
		}
		token, _, credentialErr := w.anchor.PushoverCredentials(ctx, delivery.UserID)
		if credentialErr != nil {
			continue
		}

		result, receiptErr := w.provider.Receipt(ctx, token, *delivery.ProviderReceipt)
		if receiptErr != nil {
			if errors.Is(receiptErr, pushover.ErrTemporary) {
				continue
			}
			if errors.Is(receiptErr, pushover.ErrReceiptNotFound) {
				if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, timestamp.From(w.clock.Now())); markErr != nil {
					return markErr
				}
				slog.WarnContext(ctx, "Anchor emergency receipt no longer available",
					"notification_id", delivery.NotificationID, "delivery_id", delivery.ID,
					"safe_error", "provider_receipt_not_found")
				continue
			}
			return receiptErr
		}
		if !result.Acknowledged && !result.Expired {
			continue
		}

		now := timestamp.From(w.clock.Now())
		notification, notificationErr := w.repo.Notification(ctx, delivery.UserID, delivery.NotificationID)
		if notificationErr != nil {
			return notificationErr
		}
		if result.Acknowledged {
			if notification.ResponseRequirement == model.ResponseInform {
				if markErr := w.repo.MarkReceiptAcknowledged(ctx, delivery.ID, now); markErr != nil {
					return markErr
				}
				slog.InfoContext(ctx, "Anchor emergency receipt acknowledged",
					"notification_id", notification.ID, "delivery_id", delivery.ID)
				continue
			}
			terminal := notification.ResponseRequirement == model.ResponseAcknowledge
			next := now.Add(time.Duration(notification.CompletionGraceSeconds) * time.Second)
			updated, updateErr := w.repo.RecordProviderAcknowledgment(ctx, notification.UserID, notification.ID, terminal, now, next)
			if updateErr != nil {
				return updateErr
			}
			if markErr := w.repo.MarkReceiptAcknowledged(ctx, delivery.ID, now); markErr != nil {
				return markErr
			}
			slog.InfoContext(ctx, "Anchor emergency receipt acknowledged",
				"notification_id", notification.ID, "delivery_id", delivery.ID)
			if terminal {
				return w.cleanupNotification(ctx, updated, now)
			}
			if cancelErr := w.cancelNotificationReceipts(ctx, updated, now); cancelErr != nil {
				return cancelErr
			}
		}
		if result.Expired {
			if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, now); markErr != nil {
				return markErr
			}
			slog.InfoContext(ctx, "Anchor emergency receipt expired",
				"notification_id", notification.ID, "delivery_id", delivery.ID)
		}
		if result.Expired && notification.PromptCount >= notification.MaximumPrompts &&
			notification.ResponseRequirement != model.ResponseInform {
			if _, endErr := w.repo.EndAutomaticReminders(
				ctx,
				notification.UserID,
				notification.ID,
				notification.PromptCount,
				now,
			); endErr != nil && !errors.Is(endErr, repository.ErrNotificationConflict) {
				return endErr
			}
		}
	}

	return nil
}

// ReconcileCallback verifies the unguessable callback credential before using
// the unsigned callback as a hint. Provider receipt state remains authoritative.
func (w *Workers) ReconcileCallback(ctx context.Context, publicID string) error {
	delivery, err := w.repo.DeliveryByPublicID(ctx, publicID)
	if err != nil || delivery.CallbackCredentialHash == nil {
		return ErrCallbackInvalid
	}
	sum := sha256.Sum256([]byte(publicID))
	candidate := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(candidate), []byte(*delivery.CallbackCredentialHash)) != 1 {
		slog.WarnContext(ctx, "Anchor callback verification failed", "delivery_id", delivery.ID)
		return ErrCallbackInvalid
	}
	slog.InfoContext(ctx, "Anchor callback verified", "delivery_id", delivery.ID)

	return w.RunReceiptReconciler(ctx)
}

func (w *Workers) cleanupNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	if err := w.cancelNotificationReceipts(ctx, notification, now); err != nil {
		return err
	}
	_ = w.repo.RevokeResponseTokens(ctx, notification.UserID, notification.ID, now)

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
		return nil //nolint:nilerr // Local cancellation is durable; absent credentials only prevent best-effort remote cancellation.
	}
	confirmed := 0
	for _, receipt := range receipts {
		if cancelErr := w.provider.Cancel(ctx, token, receipt); cancelErr != nil &&
			!errors.Is(cancelErr, pushover.ErrTemporary) {
			slog.WarnContext(ctx, "Pushover receipt cancellation failed",
				"notification_id", notification.ID, "safe_error", "provider_cancel_failed")
		} else if cancelErr == nil {
			confirmed++
		}
	}
	if confirmed > 0 {
		slog.InfoContext(ctx, "Anchor emergency receipt cancellation accepted",
			"notification_id", notification.ID, "receipt_count", confirmed)
	}

	return nil
}

func DeliverySafeSummary(delivery *model.NotificationDelivery) string {
	return delivery.Provider + ":" + strconv.Itoa(delivery.Cycle) + ":" + string(delivery.State)
}
