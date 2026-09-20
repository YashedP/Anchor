//nolint:paralleltest,wsl_v5 // Migration-backed lifecycle tests favor sequential setup and state assertions.
package repository_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	calendarDispositionSuperseded = "superseded"
	expirationUpdatedLocalTime    = "11:00"
)

func TestExpirationReminderLifecycleAndRenewal(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "expiration-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "expiration-owner")

	reminder, replayed, err := anchor.CreateReminder(context.Background(), "expiration-owner", service.ReminderInput{
		IdempotencyKey: "passport-expiration", Kind: model.ReminderKindExpiration, Name: "Passport",
		Expiration: &model.ExpirationReminder{
			Date: "2026-07-05", CompletionGraceSeconds: 300,
			Steps: []model.CalendarAlertStep{
				{DayOffset: -1, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
				{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyImportant},
			},
		},
	})
	if err != nil || replayed {
		t.Fatalf("CreateReminder(expiration) = %#v, %v, %v", reminder, replayed, err)
	}
	if reminder.Expiration == nil || reminder.Expiration.Date != "2026-07-05" || reminder.NextDueAt == nil ||
		!reminder.NextDueAt.Equal(time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("created expiration Reminder = %#v", reminder)
	}
	reminder.Expiration.Steps[1].LocalTime = expirationUpdatedLocalTime
	reminder, err = anchor.UpdateReminder(context.Background(), "expiration-owner", reminder, nil)
	if err != nil {
		t.Fatalf("UpdateReminder(pre-start policy) error = %v", err)
	}
	if reminder.OccurrenceGeneration != 1 || reminder.Expiration.Steps[1].LocalTime != expirationUpdatedLocalTime {
		t.Fatalf("pre-start policy update = %#v", reminder)
	}

	clock.now = time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC)
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(first step) error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(first step) error = %v", err)
	}

	active, err := anchor.Reminder(context.Background(), "expiration-owner", reminder.ID)
	if err != nil {
		t.Fatalf("Reminder(active expiration) error = %v", err)
	}
	if active.Status != model.AutomationStatusActive || active.NextDueAt == nil ||
		!active.NextDueAt.Equal(time.Date(2026, 7, 5, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("active expiration Reminder = %#v", active)
	}

	notifications, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "expiration-owner", ReminderID: reminder.ID, Limit: 10,
	})
	if err != nil || len(notifications.Items) != 1 {
		t.Fatalf("Notifications(first occurrence) = %#v, %v", notifications, err)
	}
	if _, err := anchor.Respond(context.Background(), "expiration-owner", notifications.Items[0].ID, "complete", nil, nil); err != nil {
		t.Fatalf("Respond(complete) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 5, 11, 0, 0, 0, time.UTC)
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(after completion) error = %v", err)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries d
		JOIN notifications n ON n.id=d.notification_id WHERE n.rule_id=$1`, reminder.ID); got != 1 {
		t.Fatalf("delivery count after completion = %d, want 1", got)
	}

	ended, err := anchor.Reminder(context.Background(), "expiration-owner", reminder.ID)
	if err != nil {
		t.Fatalf("Reminder(ended expiration) error = %v", err)
	}
	ended.Expiration.Date = "2026-07-10"
	ended.Expiration.Steps[1].LocalTime = "10:00"
	renewed, err := anchor.UpdateReminder(context.Background(), "expiration-owner", ended, nil)
	if err != nil {
		t.Fatalf("UpdateReminder(renewal) error = %v", err)
	}
	if renewed.OccurrenceGeneration != 2 || renewed.NextDueAt == nil ||
		!renewed.NextDueAt.Equal(time.Date(2026, 7, 9, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("renewed expiration Reminder = %#v", renewed)
	}

	clock.now = time.Date(2026, 7, 9, 10, 0, 0, 0, time.UTC)
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(renewal) error = %v", err)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE rule_id=$1", reminder.ID); got != 2 {
		t.Fatalf("expiration occurrence history count = %d, want 2", got)
	}
}

func TestExpirationRenewalCancelsActiveOccurrenceAndPreservesHistory(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "active-renewal-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{5}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "active-renewal-owner")

	reminder, _, err := anchor.CreateReminder(context.Background(), "active-renewal-owner", service.ReminderInput{
		IdempotencyKey: "license-expiration", Kind: model.ReminderKindExpiration, Name: "License",
		Expiration: &model.ExpirationReminder{
			Date: "2026-08-03", CompletionGraceSeconds: 300,
			Steps: []model.CalendarAlertStep{
				{DayOffset: -1, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
				{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyImportant},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}
	clock.now = time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}

	active, err := anchor.Reminder(context.Background(), "active-renewal-owner", reminder.ID)
	if err != nil {
		t.Fatalf("Reminder() error = %v", err)
	}
	var activeNotificationID string
	if err := database.QueryRowContext(context.Background(), `SELECT id FROM notifications WHERE rule_id=$1`, reminder.ID).
		Scan(&activeNotificationID); err != nil {
		t.Fatalf("load active occurrence notification: %v", err)
	}
	now := timestamp.From(clock.now)
	if err := repo.CreateResponseToken(context.Background(), &model.NotificationResponseToken{
		ID: "active-renewal-response-token", NotificationID: activeNotificationID,
		UserID: "active-renewal-owner", TokenHash: "active-renewal-token-hash",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateResponseToken() error = %v", err)
	}
	active.Expiration.Steps[1].LocalTime = expirationUpdatedLocalTime
	renewed, err := anchor.UpdateReminder(context.Background(), "active-renewal-owner", active, nil)
	if err != nil {
		t.Fatalf("UpdateReminder(active renewal) error = %v", err)
	}
	if renewed.OccurrenceGeneration != 2 {
		t.Fatalf("renewed occurrence generation = %d, want 2", renewed.OccurrenceGeneration)
	}
	if renewed.Expiration == nil || renewed.Expiration.Steps[1].LocalTime != expirationUpdatedLocalTime {
		t.Fatalf("superseded expiration policy = %#v", renewed.Expiration)
	}

	var notificationState, deliveryState string
	if err := database.QueryRowContext(context.Background(), `SELECT n.state,d.state
		FROM notifications n JOIN notification_deliveries d ON d.notification_id=n.id
		WHERE n.rule_id=$1`, reminder.ID).Scan(&notificationState, &deliveryState); err != nil {
		t.Fatalf("load canceled occurrence: %v", err)
	}
	if notificationState != string(model.NotificationCanceled) || deliveryState != string(model.DeliveryCanceled) {
		t.Fatalf("renewed occurrence states = %s/%s, want canceled/canceled", notificationState, deliveryState)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE rule_id=$1", reminder.ID); got != 1 {
		t.Fatalf("preserved occurrence count = %d, want 1", got)
	}
	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_response_tokens t
		JOIN notifications n ON n.id=t.notification_id WHERE n.rule_id=$1 AND t.revoked_at IS NOT NULL`, reminder.ID); got == 0 {
		t.Fatal("superseded occurrence response capabilities were not revoked")
	}
}

func TestOneTimeReminderRunsOnceAndStaysOutOfAutomations(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "reminder-owner")
	seedUser(t, database, "other-reminder-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{7}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "reminder-owner")

	due := timestamp.From(clock.now.Add(time.Hour))
	message := "Take the medication."

	reminder, replayed, err := anchor.CreateReminder(context.Background(), "reminder-owner", service.ReminderInput{
		IdempotencyKey: "medication-2026-07-03", Kind: model.ReminderKindOneTime,
		Name: "Medication", Message: &message, DueAt: &due,
	})
	if err != nil || replayed {
		t.Fatalf("CreateReminder() replay/error = %v/%v", replayed, err)
	}

	replayedReminder, replayed, err := anchor.CreateReminder(context.Background(), "reminder-owner", service.ReminderInput{
		IdempotencyKey: "medication-2026-07-03", Kind: model.ReminderKindOneTime,
		Name: "Medication", Message: &message, DueAt: &due,
	})
	if err != nil || !replayed || replayedReminder.ID != reminder.ID {
		t.Fatalf("CreateReminder(replay) = %#v, %v, %v", replayedReminder, replayed, err)
	}

	changedMessage := "Take a different medication."
	if _, _, err := anchor.CreateReminder(context.Background(), "reminder-owner", service.ReminderInput{
		IdempotencyKey: "medication-2026-07-03", Kind: model.ReminderKindOneTime,
		Name: "Medication", Message: &changedMessage, DueAt: &due,
	}); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("CreateReminder(changed replay) error = %v, want ErrIdempotencyConflict", err)
	}

	if _, err := anchor.Reminder(context.Background(), "other-reminder-owner", reminder.ID); !errors.Is(err, repository.ErrReminderNotFound) {
		t.Fatalf("Reminder(other owner) error = %v, want ErrReminderNotFound", err)
	}

	if err := anchor.DeleteReminder(context.Background(), "other-reminder-owner", reminder.ID); !errors.Is(err, repository.ErrReminderNotFound) {
		t.Fatalf("DeleteReminder(other owner) error = %v, want ErrReminderNotFound", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM automations"); got != 0 {
		t.Fatalf("Automation count = %d, want 0", got)
	}

	clock.now = due.Add(30 * time.Minute).Time
	secondWorkers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	start := make(chan struct{})
	errorsChannel := make(chan error, 2)

	var waitGroup sync.WaitGroup
	for _, scheduler := range []*service.Workers{workers, secondWorkers} {
		waitGroup.Go(func() {
			<-start

			errorsChannel <- scheduler.RunScheduler(context.Background())
		})
	}

	close(start)
	waitGroup.Wait()
	close(errorsChannel)

	for schedulerErr := range errorsChannel {
		if schedulerErr != nil {
			t.Fatalf("concurrent RunScheduler() error = %v", schedulerErr)
		}
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE rule_id=$1", reminder.ID); got != 1 {
		t.Fatalf("Reminder notification count = %d, want 1", got)
	}

	created, err := repo.Reminder(context.Background(), "reminder-owner", reminder.ID)
	if err != nil {
		t.Fatalf("Reminder() error = %v", err)
	}

	if created.Status != model.AutomationStatusEnded || created.NextDueAt != nil {
		t.Fatalf("Reminder after scheduling = %#v", created)
	}

	assertReminderReplayAfterDueAndSettingsChange(t, anchor, reminder, message, due)

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}

	var origin, reminderRule string
	if err := database.QueryRowContext(context.Background(), `SELECT origin,rule_id FROM notifications WHERE rule_id=$1`, reminder.ID).Scan(&origin, &reminderRule); err != nil {
		t.Fatalf("load Reminder notification: %v", err)
	}

	if origin != "reminder" || reminderRule != reminder.ID {
		t.Fatalf("Reminder provenance = %q/%q", origin, reminderRule)
	}

	if err := anchor.DeleteReminder(context.Background(), "reminder-owner", reminder.ID); err != nil {
		t.Fatalf("DeleteReminder() error = %v", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications"); got != 1 {
		t.Fatalf("preserved notification count = %d, want 1", got)
	}

	var (
		deletedRule  *string
		deletedState string
	)

	if err := database.QueryRowContext(context.Background(), `SELECT rule_id,state FROM notifications LIMIT 1`).Scan(&deletedRule, &deletedState); err != nil {
		t.Fatalf("load deleted Reminder history: %v", err)
	}

	if deletedRule != nil || deletedState != string(model.NotificationCanceled) {
		t.Fatalf("deleted Reminder history = rule %v state %s", deletedRule, deletedState)
	}

	if _, _, err := anchor.CreateReminder(context.Background(), "reminder-owner", service.ReminderInput{
		IdempotencyKey: "medication-2026-07-03", Kind: model.ReminderKindOneTime,
		Name: "Medication", Message: &message, DueAt: &due,
	}); !errors.Is(err, repository.ErrReminderDeleted) {
		t.Fatalf("CreateReminder(deleted replay) error = %v", err)
	}
}

func TestLocalDueAtIdempotencySurvivesHomeTimezoneChange(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "local-reminder-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{8}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	token, userKey := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	if _, err := anchor.UpdateSettings(context.Background(), "local-reminder-owner", service.SettingsUpdate{
		HomeTimezone: "America/New_York", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings(New York) error = %v", err)
	}

	localDueAt := "2026-09-20T09:00"
	input := service.ReminderInput{
		IdempotencyKey: "home-time", Kind: model.ReminderKindOneTime,
		Name: "Local reminder", LocalDueAt: &localDueAt,
	}

	reminder, replayed, err := anchor.CreateReminder(context.Background(), "local-reminder-owner", input)
	if err != nil || replayed {
		t.Fatalf("CreateReminder(local) replay/error = %v/%v", replayed, err)
	}

	wantDue := timestamp.From(time.Date(2026, 9, 20, 13, 0, 0, 0, time.UTC))
	if reminder.DueAt == nil || !reminder.DueAt.Equal(wantDue.Time) || reminder.NextDueAt == nil || !reminder.NextDueAt.Equal(wantDue.Time) {
		t.Fatalf("CreateReminder(local) due times = %v/%v, want %s", reminder.DueAt, reminder.NextDueAt, wantDue)
	}

	if _, err := anchor.UpdateSettings(context.Background(), "local-reminder-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
	}); err != nil {
		t.Fatalf("UpdateSettings(UTC) error = %v", err)
	}

	clock.now = wantDue.Add(time.Hour).Time

	replayedReminder, replayed, err := anchor.CreateReminder(context.Background(), "local-reminder-owner", input)
	if err != nil || !replayed || replayedReminder.ID != reminder.ID {
		t.Fatalf("CreateReminder(local replay) = %#v, %v, %v", replayedReminder, replayed, err)
	}

	changedLocalDueAt := "2026-09-20T10:00"
	input.LocalDueAt = &changedLocalDueAt

	if _, _, err := anchor.CreateReminder(context.Background(), "local-reminder-owner", input); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("CreateReminder(changed local replay) error = %v, want ErrIdempotencyConflict", err)
	}

	input.LocalDueAt = nil
	input.DueAt = &wantDue

	if _, _, err := anchor.CreateReminder(context.Background(), "local-reminder-owner", input); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("CreateReminder(absolute replay) error = %v, want ErrIdempotencyConflict", err)
	}
}

func TestDueRemindersWithoutIntegrationCannotFillSchedulerBatch(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "batch-blocked-owner")
	seedUser(t, database, "batch-ready-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	configureAnchorOwner(t, anchor, "batch-blocked-owner")
	configureAnchorOwner(t, anchor, "batch-ready-owner")

	due := timestamp.From(clock.now.Add(time.Hour))

	message := "Batch scheduling"
	for index := range 100 {
		if _, _, err := anchor.CreateReminder(context.Background(), "batch-blocked-owner", service.ReminderInput{
			IdempotencyKey: "blocked-" + strconv.Itoa(index), Kind: model.ReminderKindOneTime,
			Name: "Blocked", Message: &message, DueAt: &due,
		}); err != nil {
			t.Fatalf("CreateReminder(blocked %d) error = %v", index, err)
		}
	}

	ready, _, err := anchor.CreateReminder(context.Background(), "batch-ready-owner", service.ReminderInput{
		IdempotencyKey: "ready", Kind: model.ReminderKindOneTime,
		Name: "Ready", Message: &message, DueAt: &due,
	})
	if err != nil {
		t.Fatalf("CreateReminder(ready) error = %v", err)
	}

	if _, err := database.ExecContext(context.Background(),
		"DELETE FROM delivery_integrations WHERE user_id=$1", "batch-blocked-owner"); err != nil {
		t.Fatalf("remove blocked owner integration: %v", err)
	}

	dueReminders, err := repo.DueReminders(context.Background(), due.Add(time.Minute), 100)
	if err != nil {
		t.Fatalf("DueReminders() error = %v", err)
	}

	if len(dueReminders) != 1 || dueReminders[0].ID != ready.ID {
		t.Fatalf("eligible due Reminders = %#v, want only %s", dueReminders, ready.ID)
	}
}

func assertReminderReplayAfterDueAndSettingsChange(
	t *testing.T,
	anchor *service.AnchorService,
	reminder *model.Reminder,
	message string,
	due timestamp.Time,
) {
	t.Helper()

	if _, err := anchor.UpdateSettings(context.Background(), "reminder-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		DefaultRepeatSeconds: intPointer(120),
	}); err != nil {
		t.Fatalf("UpdateSettings(after due) error = %v", err)
	}

	replayedAfterDue, replayed, err := anchor.CreateReminder(context.Background(), "reminder-owner", service.ReminderInput{
		IdempotencyKey: "medication-2026-07-03", Kind: model.ReminderKindOneTime,
		Name: "Medication", Message: &message, DueAt: &due,
	})
	if err != nil || !replayed || replayedAfterDue.ID != reminder.ID {
		t.Fatalf("CreateReminder(after due/settings change) = %#v, %v, %v", replayedAfterDue, replayed, err)
	}
}

func TestReminderDeletionRetainsRuleWhenProviderCancellationFails(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "reminder-cancel-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 4, 8, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{5}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "birthday-delete", Receipt: "active-birthday-receipt"},
		cancelErr:  pushover.ErrTemporary,
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "reminder-cancel-owner")

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "reminder-cancel-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: 0, LocalTime: "09:00", Urgency: model.UrgencyEmergency},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy() error = %v", err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "reminder-cancel-owner", service.ReminderInput{
		IdempotencyKey: "cancel-failure-birthday", Kind: model.ReminderKindBirthday,
		Name: "Ada", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}

	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}

	err = anchor.DeleteReminder(context.Background(), "reminder-cancel-owner", reminder.ID)
	if !errors.Is(err, service.ErrAutomationProviderCancel) {
		t.Fatalf("DeleteReminder() error = %v, want ErrAutomationProviderCancel", err)
	}

	if provider.cancelCount != 1 {
		t.Fatalf("provider cancel count = %d, want 1", provider.cancelCount)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_rules WHERE id='"+reminder.ID+"'"); got != 1 {
		t.Fatalf("rule count after cancellation failure = %d, want 1", got)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_deliveries WHERE provider_receipt='active-birthday-receipt'"); got != 1 {
		t.Fatalf("receipt count after cancellation failure = %d, want 1", got)
	}
}

func TestReminderPaginationAndBirthdayPolicyRevisionConflict(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "reminder-list-owner")
	seedUser(t, database, "other-list-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	configureAnchorOwner(t, anchor, "reminder-list-owner")

	for index, name := range []string{"Ada", "Grace", "Katherine"} {
		due := timestamp.From(clock.now.Add(24 * time.Hour))

		message := "Call " + name
		if _, _, err := anchor.CreateReminder(context.Background(), "reminder-list-owner", service.ReminderInput{
			IdempotencyKey: "list-" + name, Kind: model.ReminderKindOneTime,
			Name: name, State: model.AutomationStatePaused, Message: &message, DueAt: &due,
		}); err != nil {
			t.Fatalf("CreateReminder(%d) error = %v", index, err)
		}

		clock.now = clock.now.Add(time.Second)
	}

	first, err := anchor.Reminders(context.Background(), "reminder-list-owner", service.ReminderListInput{Limit: 2})
	if err != nil || len(first.Items) != 2 || first.TotalCount != 3 || first.NextCursor == "" {
		t.Fatalf("Reminders(first page) = %#v, %v", first, err)
	}

	if _, err := anchor.Reminders(context.Background(), "other-list-owner", service.ReminderListInput{
		Limit: 2, Cursor: first.NextCursor,
	}); !errors.Is(err, service.ErrInvalidReminderCursor) {
		t.Fatalf("Reminders(other owner cursor) error = %v, want ErrInvalidReminderCursor", err)
	}

	second, err := anchor.Reminders(context.Background(), "reminder-list-owner", service.ReminderListInput{
		Limit: 2, Cursor: first.NextCursor,
	})
	if err != nil || len(second.Items) != 1 || second.PreviousCursor == "" {
		t.Fatalf("Reminders(second page) = %#v, %v", second, err)
	}

	if second.Items[0].ID == first.Items[0].ID || second.Items[0].ID == first.Items[1].ID {
		t.Fatalf("pagination repeated reminder %s", second.Items[0].ID)
	}

	firstUpdateReminder := *first.Items[0]
	firstUpdateReminder.Name = "Updated first"

	firstUpdateReminder.UpdatedAt = timestamp.From(clock.now)
	if _, err := repo.UpdateReminder(context.Background(), &firstUpdateReminder, first.Items[0].Revision); err != nil {
		t.Fatalf("UpdateReminder(first) error = %v", err)
	}

	staleReminder := *first.Items[0]
	staleReminder.Name = "Stale update"

	staleReminder.UpdatedAt = timestamp.From(clock.now.Add(time.Second))
	if _, err := repo.UpdateReminder(context.Background(), &staleReminder, staleReminder.Revision); !errors.Is(err, repository.ErrNotificationConflict) {
		t.Fatalf("UpdateReminder(stale) error = %v, want ErrNotificationConflict", err)
	}

	now := timestamp.From(clock.now)
	defaultPolicy := model.BirthdayPolicy{
		Version: 1, Revision: 1, CompletionGraceSeconds: 300,
		Steps: []model.BirthdayAlertStep{{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine}},
	}

	current, _, err := repo.EnsureBirthdayPolicy(context.Background(), "reminder-list-owner", &defaultPolicy, now)
	if err != nil {
		t.Fatalf("EnsureBirthdayPolicy() error = %v", err)
	}

	firstUpdate := *current

	firstUpdate.Revision++
	if _, err := repo.UpdateBirthdayPolicy(context.Background(), "reminder-list-owner", &firstUpdate, now); err != nil {
		t.Fatalf("UpdateBirthdayPolicy(first) error = %v", err)
	}

	staleUpdate := *current

	staleUpdate.Revision++
	if _, err := repo.UpdateBirthdayPolicy(context.Background(), "reminder-list-owner", &staleUpdate, now); !errors.Is(err, repository.ErrPolicyConflict) {
		t.Fatalf("UpdateBirthdayPolicy(stale) error = %v, want ErrPolicyConflict", err)
	}

	if _, err := database.ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, "reminder-list-owner"); err != nil {
		t.Fatalf("delete reminder owner: %v", err)
	}

	for _, table := range []string{"notification_rules", "notification_policies", "reminder_create_idempotency"} {
		if got := mustCount(t, database, `SELECT COUNT(*) FROM `+table+` WHERE user_id=$1`, "reminder-list-owner"); got != 0 {
			t.Fatalf("%s rows after account deletion = %d, want 0", table, got)
		}
	}
}

func TestBirthdayTimezoneChangeRetriesConcurrentSchedulingConflict(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-timezone-owner")
	sqlRepo := repository.NewAnchorRepository(database)
	repo := &reminderConflictOnceRepository{
		AnchorRepository:         sqlRepo,
		AnchorDeliveryRepository: sqlRepo,
	}
	clock := &mutableClock{now: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	configureAnchorOwner(t, anchor, "birthday-timezone-owner")

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-timezone-owner", service.ReminderInput{
		IdempotencyKey: "timezone-birthday", Kind: model.ReminderKindBirthday,
		Name: "Grace", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	wantUTC := time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC)
	if reminder.NextDueAt == nil || !reminder.NextDueAt.Equal(wantUTC) {
		t.Fatalf("initial next due = %v, want %s", reminder.NextDueAt, wantUTC)
	}

	repo.injectConflict = true

	if _, err := anchor.UpdateSettings(context.Background(), "birthday-timezone-owner", service.SettingsUpdate{
		HomeTimezone: "America/New_York", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
	}); err != nil {
		t.Fatalf("UpdateSettings(timezone) error = %v", err)
	}

	updated, err := anchor.Reminder(context.Background(), "birthday-timezone-owner", reminder.ID)
	if err != nil {
		t.Fatalf("Reminder() error = %v", err)
	}

	wantNewYork := time.Date(2026, 7, 4, 14, 0, 0, 0, time.UTC)
	if updated.NextDueAt == nil || !updated.NextDueAt.Equal(wantNewYork) {
		t.Fatalf("recomputed next due = %v, want %s", updated.NextDueAt, wantNewYork)
	}
}

func TestBirthdayBirthYearUsesOwnersCurrentLocalYear(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-year-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	configureAnchorOwner(t, anchor, "birthday-year-owner")

	if _, err := anchor.UpdateSettings(context.Background(), "birthday-year-owner", service.SettingsUpdate{
		HomeTimezone: "America/Los_Angeles", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
	}); err != nil {
		t.Fatalf("UpdateSettings(timezone) error = %v", err)
	}

	birthYear := 2027
	if _, _, err := anchor.CreateReminder(context.Background(), "birthday-year-owner", service.ReminderInput{
		IdempotencyKey: "future-local-birth-year", Kind: model.ReminderKindBirthday,
		Name: "Future locally", Birthday: &model.BirthdayDate{Month: 1, Day: 1, Year: &birthYear},
	}); !errors.Is(err, service.ErrInvalidReminder) {
		t.Fatalf("CreateReminder(future local birth year) error = %v, want ErrInvalidReminder", err)
	}
}

type reminderConflictOnceRepository struct {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository

	injectConflict bool
}

func (r *reminderConflictOnceRepository) UpdateReminderNextDue(
	ctx context.Context,
	userID, reminderID string,
	kind model.ReminderKind,
	expectedDue timestamp.Time,
	expectedRevision int,
	nextDue *timestamp.Time,
	updatedAt timestamp.Time,
) error {
	if r.injectConflict {
		r.injectConflict = false

		competingNext := timestamp.From(expectedDue.AddDate(1, 0, 0))
		if err := r.AnchorRepository.UpdateReminderNextDue(ctx, userID, reminderID, kind,
			expectedDue, expectedRevision, &competingNext, updatedAt); err != nil {
			return fmt.Errorf("inject competing Reminder update: %w", err)
		}

		return repository.ErrNotificationConflict
	}

	if err := r.AnchorRepository.UpdateReminderNextDue(ctx, userID, reminderID, kind,
		expectedDue, expectedRevision, nextDue, updatedAt); err != nil {
		return fmt.Errorf("forward Reminder next-due update: %w", err)
	}

	return nil
}

func TestUnfinishedBirthdayOccurrenceRemainsActionableAndDoesNotBlockNextYear(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-annual-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 4, 8, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{9}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-annual-owner")

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-annual-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: 0, LocalTime: "09:00", Urgency: model.UrgencyRoutine},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy() error = %v", err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-annual-owner", service.ReminderInput{
		IdempotencyKey: "annual-birthday", Kind: model.ReminderKindBirthday,
		Name: "Katherine", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(first year) error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(first year) error = %v", err)
	}

	firstPage, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "birthday-annual-owner", ReminderID: reminder.ID, Limit: 10,
	})
	if err != nil || len(firstPage.Items) != 1 {
		t.Fatalf("Notifications(first year) = %#v, %v", firstPage, err)
	}

	firstNotificationID := firstPage.Items[0].ID

	clock.now = time.Date(2026, 7, 6, 9, 0, 0, 0, time.UTC)

	definition, err := anchor.Reminder(context.Background(), "birthday-annual-owner", reminder.ID)
	if err != nil {
		t.Fatalf("Reminder(before date edit) error = %v", err)
	}

	definition.Birthday = &model.BirthdayDate{Month: 9, Day: 1}

	updated, err := anchor.UpdateReminder(context.Background(), "birthday-annual-owner", definition, nil)
	if err != nil {
		t.Fatalf("UpdateReminder(date edit) error = %v", err)
	}

	wantNextYear := time.Date(2027, 9, 1, 9, 0, 0, 0, time.UTC)
	if updated.NextDueAt == nil || !updated.NextDueAt.Equal(wantNextYear) {
		t.Fatalf("next due after same-year date edit = %v, want %s", updated.NextDueAt, wantNextYear)
	}

	clock.now = time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(edited date in same year) error = %v", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE rule_id='"+reminder.ID+"'"); got != 1 {
		t.Fatalf("same-year occurrence count after date edit = %d, want 1", got)
	}

	clock.now = wantNextYear

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(second year) error = %v", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE rule_id='"+reminder.ID+"'"); got != 2 {
		t.Fatalf("annual occurrence count = %d, want 2", got)
	}

	completed, err := anchor.Respond(context.Background(), "birthday-annual-owner", firstNotificationID, "complete", nil, nil)
	if err != nil {
		t.Fatalf("Respond(complete after birthday cutoff) error = %v", err)
	}

	if completed.State != model.NotificationCompleted {
		t.Fatalf("old occurrence state = %s, want %s", completed.State, model.NotificationCompleted)
	}
}

func TestBirthdayReminderUsesConfiguredCalendarSteps(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 3, 21, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{9}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-owner")

	policy, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: -1, LocalTime: "22:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "17:30", Urgency: model.UrgencyImportant},
		},
		CompletionGraceSeconds: 60,
	})
	if err != nil || len(policy.Steps) != 3 {
		t.Fatalf("UpdateBirthdayPolicy() = %#v, %v", policy, err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-owner", service.ReminderInput{
		IdempotencyKey: "ada-birthday", Kind: model.ReminderKindBirthday,
		Name: "Ada", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder(birthday) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 3, 22, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(first step) error = %v", err)
	}

	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(first step) error = %v", err)
	}

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: -2, LocalTime: "08:00", Urgency: model.UrgencyRoutine},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy(after occurrence start) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC)

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(second step) error = %v", err)
	}

	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(second step) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 17, 30, 0, 0, time.UTC)

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(third step) error = %v", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE rule_id=$1", reminder.ID); got != 1 {
		t.Fatalf("Birthday occurrence count = %d, want 1", got)
	}

	var routine, important int
	if err := database.QueryRowContext(context.Background(), `SELECT
		COUNT(CASE WHEN json_extract(provider_options,'$.priority')=0 THEN 1 END),
		COUNT(CASE WHEN json_extract(provider_options,'$.priority')=1 THEN 1 END)
		FROM notification_deliveries d JOIN notifications n ON n.id=d.notification_id WHERE n.rule_id=$1`, reminder.ID).Scan(&routine, &important); err != nil {
		t.Fatalf("count birthday delivery priorities: %v", err)
	}

	if routine != 2 || important != 1 {
		t.Fatalf("Birthday delivery priorities = routine %d important %d", routine, important)
	}

	var nextDue timestamp.Time
	if err := database.QueryRowContext(context.Background(), `SELECT next_due_at FROM notification_rules WHERE id=$1`, reminder.ID).Scan(&nextDue); err != nil {
		t.Fatalf("load next birthday due: %v", err)
	}

	if !nextDue.Equal(time.Date(2027, 7, 2, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("next birthday due = %s", nextDue)
	}
}

func TestBirthdayRecoveryQueuesOneMissedStepAndKeepsFutureStep(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-recovery-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 3, 21, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{3}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-recovery-owner")

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-recovery-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: -1, LocalTime: "22:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "17:30", Urgency: model.UrgencyImportant},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy() error = %v", err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-recovery-owner", service.ReminderInput{
		IdempotencyKey: "grace-birthday", Kind: model.ReminderKindBirthday,
		Name: "Grace", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 16, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(recovery) error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(recovery) error = %v", err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries d
		JOIN notifications n ON n.id=d.notification_id WHERE n.rule_id=$1`, reminder.ID); got != 1 {
		t.Fatalf("recovered delivery count = %d, want 1", got)
	}

	notifications, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "birthday-recovery-owner", ReminderID: reminder.ID, Limit: 10,
	})
	if err != nil || len(notifications.Items) != 1 {
		t.Fatalf("Notifications() = %#v, %v", notifications, err)
	}

	notification := notifications.Items[0]

	wantNext := time.Date(2026, 7, 4, 17, 30, 0, 0, time.UTC)
	if notification.NextPromptAt == nil || !notification.NextPromptAt.Equal(wantNext) {
		t.Fatalf("recovered next prompt = %v, want %s", notification.NextPromptAt, wantNext)
	}

	state := notification.ScheduleState.State
	if state == nil || state.NextStep != 2 || state.Steps[1].Disposition != calendarDispositionSuperseded {
		t.Fatalf("recovered calendar state = %#v", state)
	}

	if _, err := anchor.Respond(context.Background(), "birthday-recovery-owner", notification.ID, "complete", nil, nil); err != nil {
		t.Fatalf("Respond(complete) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 18, 0, 0, 0, time.UTC)

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(after completion) error = %v", err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries d
		JOIN notifications n ON n.id=d.notification_id WHERE n.rule_id=$1`, reminder.ID); got != 1 {
		t.Fatalf("delivery count after early completion = %d, want 1", got)
	}
}

func TestBirthdayCreatedAfterEarlierStepsStartsRecoveryImmediately(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-late-create-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 4, 16, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{2}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-late-create-owner")

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-late-create-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: -1, LocalTime: "22:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "17:30", Urgency: model.UrgencyImportant},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy() error = %v", err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-late-create-owner", service.ReminderInput{
		IdempotencyKey: "late-created-birthday", Kind: model.ReminderKindBirthday,
		Name: "Late creation", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	wantDue := time.Date(2026, 7, 3, 22, 0, 0, 0, time.UTC)
	if reminder.NextDueAt == nil || !reminder.NextDueAt.Equal(wantDue) {
		t.Fatalf("late-created next due = %v, want %s", reminder.NextDueAt, wantDue)
	}

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}

	page, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "birthday-late-create-owner", ReminderID: reminder.ID, Limit: 10,
	})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("Notifications() = %#v, %v", page, err)
	}

	state := page.Items[0].ScheduleState.State

	wantNext := time.Date(2026, 7, 4, 17, 30, 0, 0, time.UTC)
	if state == nil || state.NextStep != 2 || state.Steps[1].Disposition != calendarDispositionSuperseded ||
		page.Items[0].NextPromptAt == nil || !page.Items[0].NextPromptAt.Equal(wantNext) {
		t.Fatalf("late-created recovery state = notification %#v schedule %#v", page.Items[0], state)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_deliveries"); got != 1 {
		t.Fatalf("late-created recovery deliveries = %d, want 1", got)
	}
}

func TestBirthdayRoutineStepObeysQuietHours(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-quiet-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 3, 21, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{2}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-quiet-owner")

	if _, err := anchor.UpdateSettings(context.Background(), "birthday-quiet-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: true, QuietStart: "21:00", QuietEnd: "07:00",
	}); err != nil {
		t.Fatalf("UpdateSettings(quiet hours) error = %v", err)
	}

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-quiet-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: -1, LocalTime: "22:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
		}, CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy() error = %v", err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-quiet-owner", service.ReminderInput{
		IdempotencyKey: "quiet-birthday", Kind: model.ReminderKindBirthday,
		Name: "Katherine", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	clock.now = time.Date(2026, 7, 3, 22, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(quiet) error = %v", err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries`); got != 0 {
		t.Fatalf("quiet-hour delivery count = %d, want 0", got)
	}

	notifications, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "birthday-quiet-owner", ReminderID: reminder.ID, Limit: 10,
	})
	if err != nil || len(notifications.Items) != 1 {
		t.Fatalf("Notifications() = %#v, %v", notifications, err)
	}

	wantDeferred := time.Date(2026, 7, 4, 7, 0, 0, 0, time.UTC)
	if notifications.Items[0].NextPromptAt == nil || !notifications.Items[0].NextPromptAt.Equal(wantDeferred) {
		t.Fatalf("quiet-hour deferral = %v, want %s", notifications.Items[0].NextPromptAt, wantDeferred)
	}

	clock.now = wantDeferred

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(after quiet hours) error = %v", err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries`); got != 1 {
		t.Fatalf("post-quiet delivery count = %d, want 1", got)
	}

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-quiet-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: -1, LocalTime: "22:00", Urgency: model.UrgencyEmergency},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy(emergency) error = %v", err)
	}

	if _, _, err := anchor.CreateReminder(context.Background(), "birthday-quiet-owner", service.ReminderInput{
		IdempotencyKey: "emergency-birthday", Kind: model.ReminderKindBirthday,
		Name: "Margaret", Birthday: &model.BirthdayDate{Month: 7, Day: 5},
	}); err != nil {
		t.Fatalf("CreateReminder(emergency birthday) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 22, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(emergency) error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(emergency during quiet hours) error = %v", err)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries`); got != 2 {
		t.Fatalf("delivery count after Emergency quiet-hour bypass = %d, want 2", got)
	}
}

func TestBirthdayGlobalPauseSuppressesRoutineAndAllowsEmergency(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-pause-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 4, 8, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{1}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-pause-owner")

	pauseUntil := timestamp.From(time.Date(2026, 7, 4, 11, 0, 0, 0, time.UTC))
	if _, err := anchor.UpdateSettings(context.Background(), "birthday-pause-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		GlobalPauseUntil: &pauseUntil,
	}); err != nil {
		t.Fatalf("UpdateSettings(pause) error = %v", err)
	}

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-pause-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: 0, LocalTime: "09:00", Urgency: model.UrgencyRoutine},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy(routine) error = %v", err)
	}

	routine, _, err := anchor.CreateReminder(context.Background(), "birthday-pause-owner", service.ReminderInput{
		IdempotencyKey: "paused-routine-birthday", Kind: model.ReminderKindBirthday,
		Name: "Routine", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder(routine) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(routine) error = %v", err)
	}

	routineNotifications, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "birthday-pause-owner", ReminderID: routine.ID, Limit: 10,
	})
	if err != nil || len(routineNotifications.Items) != 1 || routineNotifications.Items[0].State != model.NotificationSuppressed {
		t.Fatalf("paused Routine notification = %#v, %v", routineNotifications, err)
	}

	clock.now = time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(after pause) error = %v", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_deliveries"); got != 0 {
		t.Fatalf("Routine delivery count after pause = %d, want 0", got)
	}

	pauseUntil = timestamp.From(time.Date(2026, 7, 5, 11, 0, 0, 0, time.UTC))
	if _, err := anchor.UpdateSettings(context.Background(), "birthday-pause-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		GlobalPauseUntil: &pauseUntil,
	}); err != nil {
		t.Fatalf("UpdateSettings(second pause) error = %v", err)
	}

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-pause-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: 0, LocalTime: "09:00", Urgency: model.UrgencyEmergency},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy(emergency) error = %v", err)
	}

	if _, _, err := anchor.CreateReminder(context.Background(), "birthday-pause-owner", service.ReminderInput{
		IdempotencyKey: "paused-emergency-birthday", Kind: model.ReminderKindBirthday,
		Name: "Emergency", Birthday: &model.BirthdayDate{Month: 7, Day: 5},
	}); err != nil {
		t.Fatalf("CreateReminder(emergency) error = %v", err)
	}

	clock.now = time.Date(2026, 7, 5, 9, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(emergency) error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(emergency) error = %v", err)
	}

	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_deliveries"); got != 1 {
		t.Fatalf("Emergency delivery count during pause = %d, want 1", got)
	}
}

func TestBirthdaySnoozeSpanningStepReplaysCurrentUrgency(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "birthday-snooze-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: time.Date(2026, 7, 4, 8, 0, 0, 0, time.UTC)}

	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{8}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}

	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "birthday-snooze-owner")

	if _, err := anchor.UpdateBirthdayPolicy(context.Background(), "birthday-snooze-owner", model.BirthdayPolicyResource{
		Steps: []model.BirthdayAlertStep{
			{DayOffset: 0, LocalTime: "09:00", Urgency: model.UrgencyRoutine},
			{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyImportant},
			{DayOffset: 0, LocalTime: "17:00", Urgency: model.UrgencyImportant},
		},
		CompletionGraceSeconds: 60,
	}); err != nil {
		t.Fatalf("UpdateBirthdayPolicy() error = %v", err)
	}

	reminder, _, err := anchor.CreateReminder(context.Background(), "birthday-snooze-owner", service.ReminderInput{
		IdempotencyKey: "snooze-birthday", Kind: model.ReminderKindBirthday,
		Name: "Dorothy", Birthday: &model.BirthdayDate{Month: 7, Day: 4},
	})
	if err != nil {
		t.Fatalf("CreateReminder() error = %v", err)
	}

	clock.now = time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)

	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() error = %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(first step) error = %v", err)
	}

	notifications, err := repo.Notifications(context.Background(), repository.NotificationListQuery{
		UserID: "birthday-snooze-owner", ReminderID: reminder.ID, Limit: 10,
	})
	if err != nil || len(notifications.Items) != 1 {
		t.Fatalf("Notifications() = %#v, %v", notifications, err)
	}

	clock.now = time.Date(2026, 7, 4, 9, 5, 0, 0, time.UTC)

	snoozedUntil := timestamp.From(time.Date(2026, 7, 4, 11, 0, 0, 0, time.UTC))
	if _, err := anchor.Respond(context.Background(), "birthday-snooze-owner", notifications.Items[0].ID,
		"snooze", &snoozedUntil, nil); err != nil {
		t.Fatalf("Respond(snooze) error = %v", err)
	}

	clock.now = snoozedUntil.Time

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(snooze replay) error = %v", err)
	}

	notification, err := repo.Notification(context.Background(), "birthday-snooze-owner", notifications.Items[0].ID)
	if err != nil {
		t.Fatalf("Notification() error = %v", err)
	}

	state := notification.ScheduleState.State

	wantNext := time.Date(2026, 7, 4, 17, 0, 0, 0, time.UTC)
	if state == nil || state.NextStep != 2 || state.Steps[1].Disposition != calendarDispositionSuperseded ||
		notification.CurrentUrgency != model.UrgencyRoutine || notification.NextPromptAt == nil ||
		!notification.NextPromptAt.Equal(wantNext) {
		t.Fatalf("snooze replay state = notification %#v schedule %#v", notification, state)
	}

	if got := mustCount(t, database, `SELECT COUNT(*) FROM notification_deliveries d
		JOIN notifications n ON n.id=d.notification_id WHERE n.rule_id=$1`, reminder.ID); got != 2 {
		t.Fatalf("delivery count after snooze replay = %d, want 2", got)
	}
}
