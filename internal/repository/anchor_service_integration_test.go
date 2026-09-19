package repository_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

type fixedClock struct {
	now time.Time
}

const (
	testPushoverToken   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testPushoverUserKey = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func (c fixedClock) Now() time.Time {
	return c.now
}

func TestAnchorServiceSupportsCredentialFreeDraftMode(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "draft-owner")
	repo := repository.NewAnchorRepository(database)
	clock := fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	settings, err := anchor.UpdateSettings(context.Background(), "draft-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
	})
	if err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
	if settings.HasPushoverCredentials {
		t.Fatal("credential-free settings unexpectedly report Pushover credentials")
	}
	partialToken := testPushoverToken
	if _, err := anchor.UpdateSettings(context.Background(), "draft-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &partialToken,
	}); !errors.Is(err, service.ErrInvalidAutomation) {
		t.Fatalf("UpdateSettings(partial credentials) error = %v, want ErrInvalidAutomation", err)
	}

	title, message := "Draft", "Draft notification"
	draft := &model.Automation{
		Name: "Draft", State: model.AutomationStatePaused,
		ResponseRequirement: model.ResponseInform,
		InitialUrgency:      model.UrgencyRoutine,
		MaximumUrgency:      model.UrgencyRoutine,
		SkipEnabled:         true, SnoozeEnabled: true,
		RepeatSeconds: 300, CompletionGraceSeconds: 300, MaximumPrompts: 20,
		Title: &title, Message: &message, Schedule: testSchedule(),
	}
	created, err := anchor.CreateAutomation(context.Background(), "draft-owner", draft)
	if err != nil {
		t.Fatalf("CreateAutomation(paused) error = %v", err)
	}
	endedDraft := *draft
	endedDraft.ID = ""
	endedDraft.Name = "Ended draft"
	endedDraft.Schedule = model.ScheduleSpec{
		Version: 1, Kind: model.ScheduleOneTime,
		ActiveStart: "2026-01-01", OneTimeAt: "2026-01-01T09:00",
	}
	ended, err := anchor.CreateAutomation(context.Background(), "draft-owner", &endedDraft)
	if err != nil {
		t.Fatalf("CreateAutomation(ended draft) error = %v", err)
	}
	ended.State = model.AutomationStateActive
	if _, err := anchor.UpdateAutomation(context.Background(), "draft-owner", ended); !errors.Is(err, service.ErrAutomationEnded) {
		t.Fatalf("UpdateAutomation(ended resume) error = %v, want ErrAutomationEnded", err)
	}
	active := *draft
	active.ID = ""
	active.Name = "Active"
	active.State = model.AutomationStateActive
	if _, err := anchor.CreateAutomation(context.Background(), "draft-owner", &active); !errors.Is(err, service.ErrDeliveryIntegrationRequired) {
		t.Fatalf("CreateAutomation(active) error = %v, want ErrDeliveryIntegrationRequired", err)
	}
	if _, _, err := anchor.CreateDirectNotification(
		context.Background(),
		"draft-owner",
		service.DirectNotificationInput{
			IdempotencyKey: "draft-direct", Title: "Direct", Message: "Blocked",
		},
	); !errors.Is(err, service.ErrDeliveryIntegrationRequired) {
		t.Fatalf("CreateDirectNotification() error = %v, want ErrDeliveryIntegrationRequired", err)
	}

	token := testPushoverToken
	userKey := testPushoverUserKey
	if _, err := anchor.UpdateSettings(context.Background(), "draft-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("connect Pushover UpdateSettings() error = %v", err)
	}
	created.State = model.AutomationStateActive
	created, err = anchor.UpdateAutomation(context.Background(), "draft-owner", created)
	if err != nil {
		t.Fatalf("UpdateAutomation(active) error = %v", err)
	}
	if _, err := anchor.UpdateSettings(context.Background(), "draft-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		ClearPushoverCredentials: true,
	}); !errors.Is(err, service.ErrActiveAutomationsRequireDelivery) {
		t.Fatalf("clear with active Automation error = %v, want ErrActiveAutomationsRequireDelivery", err)
	}

	created.State = model.AutomationStatePaused
	if _, err := anchor.UpdateAutomation(context.Background(), "draft-owner", created); err != nil {
		t.Fatalf("UpdateAutomation(paused) error = %v", err)
	}
	assertActiveReminderBlocksCredentialClearing(t, anchor, clock)

	directInput := service.DirectNotificationInput{
		IdempotencyKey: "connected-direct", Title: "Direct", Message: "Queued",
	}
	direct, replay, err := anchor.CreateDirectNotification(
		context.Background(), "draft-owner", directInput,
	)
	if err != nil || replay {
		t.Fatalf("CreateDirectNotification() replay/error = %v/%v", replay, err)
	}
	integration, err := repo.DefaultDeliveryIntegration(
		context.Background(),
		"draft-owner",
		"pushover",
	)
	if err != nil {
		t.Fatalf("DefaultDeliveryIntegration() error = %v", err)
	}
	now := timestamp.From(clock.Now())
	delivery := &model.NotificationDelivery{
		ID: "draft-delivery", PublicID: "draft-delivery-public",
		NotificationID: direct.ID, UserID: "draft-owner",
		IntegrationID: integration.ID, Cycle: 1, Provider: "pushover",
		State: model.DeliveryQueued, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if _, err := repo.QueueDeliveryAndAdvancePrompt(
		context.Background(),
		delivery,
		0,
		model.UrgencyRoutine,
		now.Add(5*time.Minute),
		now,
	); err != nil {
		t.Fatalf("QueueDeliveryAndAdvancePrompt() error = %v", err)
	}
	cleared, err := anchor.UpdateSettings(context.Background(), "draft-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		ClearPushoverCredentials: true,
	})
	if err != nil {
		t.Fatalf("clear credentials UpdateSettings() error = %v", err)
	}
	if cleared.HasPushoverCredentials {
		t.Fatal("cleared settings still report Pushover credentials")
	}
	canceled, err := anchor.Notification(context.Background(), "draft-owner", direct.ID)
	if err != nil || canceled.State != model.NotificationCanceled {
		t.Fatalf("cleared active Notification state/error = %s/%v, want canceled/nil", canceled.State, err)
	}
	var deliveryState model.DeliveryState
	if err := database.Get(
		&deliveryState,
		"SELECT state FROM notification_deliveries WHERE id=$1",
		delivery.ID,
	); err != nil || deliveryState != model.DeliveryCanceled {
		t.Fatalf("cleared delivery state/error = %s/%v, want canceled/nil", deliveryState, err)
	}
	replayed, replay, err := anchor.CreateDirectNotification(
		context.Background(), "draft-owner", directInput,
	)
	if err != nil || !replay || replayed.ID != direct.ID {
		t.Fatalf("credential-free replay = %s/%v/%v, want %s/true/nil", replayed.ID, replay, err, direct.ID)
	}
}

func assertActiveReminderBlocksCredentialClearing(t *testing.T, anchor *service.AnchorService, clock service.Clock) {
	t.Helper()

	due := timestamp.From(clock.Now().Add(time.Hour))
	message := "Call Ada"
	reminder, replayed, err := anchor.CreateReminder(context.Background(), "draft-owner", service.ReminderInput{
		IdempotencyKey: "active-reminder", Kind: model.ReminderKindOneTime,
		Name: "Call Ada", Message: &message, DueAt: &due,
	})
	if err != nil || replayed {
		t.Fatalf("CreateReminder(active) replay/error = %v/%v", replayed, err)
	}

	if _, err := anchor.UpdateSettings(context.Background(), "draft-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		ClearPushoverCredentials: true,
	}); !errors.Is(err, service.ErrActiveAutomationsRequireDelivery) {
		t.Fatalf("clear with active Reminder error = %v, want ErrActiveAutomationsRequireDelivery", err)
	}

	if err := anchor.DeleteReminder(context.Background(), "draft-owner", reminder.ID); err != nil {
		t.Fatalf("DeleteReminder() error = %v", err)
	}
}

func TestAnchorServiceCredentialsAndDirectNotificationIdempotency(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-a")
	seedUser(t, database, "owner-b")
	repo := repository.NewAnchorRepository(database)
	clock := fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{9}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	token := testPushoverToken
	userKey := testPushoverUserKey
	_, err = anchor.UpdateSettings(context.Background(), "owner-a", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: true, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
		DefaultRepeatSeconds:                intPointer(300),
		DefaultCompletionGrace:              intPointer(300),
		DefaultImportantEscalationThreshold: intPointer(10),
		DefaultEmergencyEscalationThreshold: intPointer(20),
		DefaultMaximumPrompts:               intPointer(20),
		DefaultCatchUpGraceSeconds:          intPointer(900),
	})
	if err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
	stored, err := repo.DefaultDeliveryIntegration(context.Background(), "owner-a", "pushover")
	if err != nil {
		t.Fatalf("DefaultDeliveryIntegration() error = %v", err)
	}
	if bytes.Contains(stored.ConfigurationCiphertext, []byte(token)) || bytes.Contains(stored.ConfigurationCiphertext, []byte(userKey)) {
		t.Fatal("stored credential ciphertext contains plaintext")
	}
	decryptedToken, decryptedUser, err := anchor.PushoverCredentials(context.Background(), "owner-a")
	if err != nil || decryptedToken != token || decryptedUser != userKey {
		t.Fatalf("PushoverCredentials() = %q/%q, %v", decryptedToken, decryptedUser, err)
	}
	if _, _, err := anchor.CreateDirectNotification(
		context.Background(),
		"owner-a",
		service.DirectNotificationInput{Title: "Missing key", Message: "Rejected."},
	); !errors.Is(err, service.ErrInvalidNotification) {
		t.Fatalf("CreateDirectNotification(missing idempotency key) error = %v, want ErrInvalidNotification", err)
	}

	input := service.DirectNotificationInput{
		IdempotencyKey: "stable-1",
		Title:          "Exercise",
		Message:        "No exercise recorded.",
	}
	first, replay, err := anchor.CreateDirectNotification(context.Background(), "owner-a", input)
	if err != nil || replay {
		t.Fatalf("first CreateDirectNotification() replay/error = %v/%v", replay, err)
	}
	if first.Origin != model.NotificationOriginAPI || first.AutomationID != nil || first.IsTest {
		t.Fatalf("direct notification origin/automation/test = %s/%v/%v", first.Origin, first.AutomationID, first.IsTest)
	}
	if first.ResponseRequirement != model.ResponseInform ||
		first.InitialUrgency != model.UrgencyRoutine ||
		first.MaximumUrgency != model.UrgencyRoutine ||
		!first.SkipEnabled || !first.SnoozeEnabled ||
		first.RepeatSeconds != 300 ||
		first.CompletionGraceSeconds != 300 ||
		first.ImportantEscalationThreshold != nil ||
		first.EmergencyEscalationThreshold != nil ||
		first.MaximumPrompts != 20 ||
		first.DeadlineAt != nil ||
		first.DeliveryWindowStart != nil ||
		first.DeliveryWindowEnd != nil {
		t.Fatalf("direct notification defaults = %#v", first)
	}
	second, replay, err := anchor.CreateDirectNotification(context.Background(), "owner-a", input)
	if err != nil || !replay || second.ID != first.ID {
		t.Fatalf("replay CreateDirectNotification() = %s, replay=%v, err=%v; want %s/true/nil", second.ID, replay, err, first.ID)
	}

	conflicting := input
	conflicting.Message = "Different payload"
	if _, _, err := anchor.CreateDirectNotification(context.Background(), "owner-a", conflicting); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("conflicting CreateDirectNotification() error = %v, want ErrIdempotencyConflict", err)
	}
	if _, err := anchor.UpdateSettings(context.Background(), "owner-b", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("owner-b UpdateSettings() error = %v", err)
	}
	otherOwner, replay, err := anchor.CreateDirectNotification(context.Background(), "owner-b", input)
	if err != nil {
		t.Fatalf("owner-scoped CreateDirectNotification() error = %v", err)
	}
	if replay || otherOwner.ID == first.ID {
		t.Fatalf("owner-scoped CreateDirectNotification() = %s, replay=%v", otherOwner.ID, replay)
	}

	pauseUntil := timestamp.From(clock.now.Add(time.Hour))
	if _, err := anchor.UpdateSettings(context.Background(), "owner-a", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: true, QuietStart: "22:00", QuietEnd: "07:00",
		GlobalPauseUntil:                    &pauseUntil,
		DefaultRepeatSeconds:                intPointer(300),
		DefaultCompletionGrace:              intPointer(300),
		DefaultImportantEscalationThreshold: intPointer(10),
		DefaultEmergencyEscalationThreshold: intPointer(20),
		DefaultMaximumPrompts:               intPointer(20),
		DefaultCatchUpGraceSeconds:          intPointer(900),
	}); err != nil {
		t.Fatalf("pause UpdateSettings() error = %v", err)
	}
	pausedInput := input
	pausedInput.IdempotencyKey = "stable-paused"
	paused, _, err := anchor.CreateDirectNotification(context.Background(), "owner-a", pausedInput)
	if err != nil || paused.State != model.NotificationSuppressed {
		t.Fatalf("global-pause direct notification state/error = %s/%v, want suppressed/nil", paused.State, err)
	}

	emergencyUrgency := model.UrgencyEmergency
	emergencyNotification, _, err := anchor.CreateDirectNotification(
		context.Background(),
		"owner-a",
		service.DirectNotificationInput{
			IdempotencyKey: "emergency-paused",
			Title:          "Emergency",
			Message:        "Explicit emergency.",
			InitialUrgency: &emergencyUrgency,
		},
	)
	if err != nil || emergencyNotification.State != model.NotificationQueued {
		t.Fatalf("emergency pause bypass state/error = %s/%v, want queued/nil", emergencyNotification.State, err)
	}
}

func TestAnchorServiceDirectNotificationPolicyOverrides(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "policy-owner")
	repo := repository.NewAnchorRepository(database)
	clock := fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{5}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	token := testPushoverToken
	userKey := testPushoverUserKey
	if _, err := anchor.UpdateSettings(context.Background(), "policy-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	response := model.ResponseComplete
	initial, maximum := model.UrgencyImportant, model.UrgencyEmergency
	disabled := false
	repeat, grace, emergencyThreshold, prompts, deadline := 600, 700, 2, 4, 900
	windowStart, windowEnd := "08:00", "18:00"
	notification, replay, err := anchor.CreateDirectNotification(
		context.Background(),
		"policy-owner",
		service.DirectNotificationInput{
			IdempotencyKey: "policy-full", Title: "Review", Message: "Complete the review.",
			ResponseRequirement: &response, InitialUrgency: &initial, MaximumUrgency: &maximum,
			EmergencyEscalationEnabled: true,
			SkipEnabled:                &disabled, SnoozeEnabled: &disabled,
			RepeatSeconds: &repeat, CompletionGraceSeconds: &grace,
			EmergencyEscalationThreshold: &emergencyThreshold, MaximumPrompts: &prompts,
			DeadlineSeconds:     &deadline,
			DeliveryWindowStart: &windowStart, DeliveryWindowEnd: &windowEnd,
		},
	)
	if err != nil || replay {
		t.Fatalf("CreateDirectNotification() replay/error = %v/%v", replay, err)
	}
	if notification.ResponseRequirement != response ||
		notification.InitialUrgency != initial ||
		notification.MaximumUrgency != maximum ||
		notification.SkipEnabled || notification.SnoozeEnabled ||
		notification.RepeatSeconds != repeat ||
		notification.CompletionGraceSeconds != grace ||
		notification.ImportantEscalationThreshold != nil ||
		notification.EmergencyEscalationThreshold == nil ||
		*notification.EmergencyEscalationThreshold != emergencyThreshold ||
		notification.MaximumPrompts != prompts ||
		notification.DeadlineAt == nil ||
		notification.DeliveryWindowStart == nil ||
		notification.DeliveryWindowEnd == nil {
		t.Fatalf("direct notification policy = %#v", notification)
	}

	invalid := model.UrgencyEmergency
	if _, _, err := anchor.CreateDirectNotification(
		context.Background(),
		"policy-owner",
		service.DirectNotificationInput{
			IdempotencyKey: "policy-invalid", Title: "Invalid", Message: "No opt in.",
			MaximumUrgency: &invalid,
		},
	); !errors.Is(err, service.ErrInvalidNotification) {
		t.Fatalf("CreateDirectNotification(invalid escalation) error = %v, want ErrInvalidNotification", err)
	}
}

func TestAnchorServiceValidatesSnoozeTimeSeparatelyFromActionConflicts(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "snooze-owner")
	repo := repository.NewAnchorRepository(database)
	clock := fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{7}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	token := testPushoverToken
	userKey := testPushoverUserKey
	if _, err := anchor.UpdateSettings(context.Background(), "snooze-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
		DefaultImportantEscalationThreshold: intPointer(3),
		DefaultEmergencyEscalationThreshold: intPointer(10),
		DefaultMaximumPrompts:               intPointer(10),
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	title, message := "Take a break", "Step away from the screen."
	automation, err := anchor.CreateAutomation(context.Background(), "snooze-owner", &model.Automation{
		Name: "Snooze validation", State: model.AutomationStateActive,
		ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency:      model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, MaximumPrompts: 10,
		Title: &title, Message: &message, Schedule: testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	notification, _, err := anchor.Trigger(context.Background(), "snooze-owner", automation.ID, service.TriggerInput{
		IdempotencyKey: "snooze-validation",
	})
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}

	equal := timestamp.From(clock.now)
	past := timestamp.From(clock.now.Add(-time.Minute))
	for name, snoozedUntil := range map[string]*timestamp.Time{
		"missing": nil,
		"equal":   &equal,
		"past":    &past,
	} {
		t.Run(name, func(t *testing.T) {
			_, respondErr := anchor.Respond(
				context.Background(),
				"snooze-owner",
				notification.ID,
				"snooze",
				snoozedUntil,
				nil,
			)
			if !errors.Is(respondErr, service.ErrInvalidSnoozeTime) {
				t.Fatalf("Respond(snooze) error = %v, want ErrInvalidSnoozeTime", respondErr)
			}
		})
	}

	future := timestamp.From(clock.now.Add(15 * time.Minute))
	snoozed, err := anchor.Respond(
		context.Background(),
		"snooze-owner",
		notification.ID,
		"snooze",
		&future,
		nil,
	)
	if err != nil || snoozed.State != model.NotificationSnoozed {
		t.Fatalf("Respond(future snooze) state/error = %s/%v, want snoozed/nil", snoozed.State, err)
	}

	automation.SnoozeEnabled = false
	automation.Name = "Snooze disabled"
	disabledAutomation, err := anchor.CreateAutomation(context.Background(), "snooze-owner", automation)
	if err != nil {
		t.Fatalf("CreateAutomation(disabled snooze) error = %v", err)
	}
	disabledNotification, _, err := anchor.Trigger(
		context.Background(),
		"snooze-owner",
		disabledAutomation.ID,
		service.TriggerInput{
			IdempotencyKey: "snooze-disabled",
		},
	)
	if err != nil {
		t.Fatalf("Trigger(disabled snooze) error = %v", err)
	}
	if _, err := anchor.Respond(
		context.Background(),
		"snooze-owner",
		disabledNotification.ID,
		"snooze",
		&future,
		nil,
	); !errors.Is(err, service.ErrInvalidNotificationAction) {
		t.Fatalf("Respond(disabled snooze) error = %v, want ErrInvalidNotificationAction", err)
	}
}

func TestAnchorServiceRejectsSnoozeAtOrAfterDeadline(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "snooze-deadline-owner")
	repo := repository.NewAnchorRepository(database)
	clock := &fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{8}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	token := testPushoverToken
	userKey := testPushoverUserKey
	if _, err := anchor.UpdateSettings(context.Background(), "snooze-deadline-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
		DefaultImportantEscalationThreshold: intPointer(3),
		DefaultEmergencyEscalationThreshold: intPointer(10),
		DefaultMaximumPrompts:               intPointer(10),
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	title, message := "Deadline snooze", "Snooze before the deadline."
	deadlineSeconds := int(time.Hour / time.Second)
	automation, err := anchor.CreateAutomation(context.Background(), "snooze-deadline-owner", &model.Automation{
		Name: "Deadline snooze", State: model.AutomationStateActive,
		ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency:      model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, MaximumPrompts: 10, DeadlineSeconds: &deadlineSeconds,
		Title: &title, Message: &message, Schedule: testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}

	notification, _, err := anchor.Trigger(
		context.Background(),
		"snooze-deadline-owner",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "deadline-boundary"},
	)
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if notification.DeadlineAt == nil {
		t.Fatal("Trigger() deadline = nil, want configured deadline")
	}

	atDeadline := *notification.DeadlineAt
	afterDeadline := notification.DeadlineAt.Add(time.Minute)
	for name, snoozedUntil := range map[string]*timestamp.Time{
		"equal": &atDeadline,
		"after": &afterDeadline,
	} {
		t.Run(name, func(t *testing.T) {
			_, respondErr := anchor.Respond(
				context.Background(),
				"snooze-deadline-owner",
				notification.ID,
				"snooze",
				snoozedUntil,
				nil,
			)
			if !errors.Is(respondErr, service.ErrSnoozeAfterDeadline) {
				t.Fatalf("Respond(snooze) error = %v, want ErrSnoozeAfterDeadline", respondErr)
			}
		})
	}

	responseTokens := service.NewResponseTokenService(repo, anchor, clock)
	responseToken, err := responseTokens.Issue(context.Background(), notification)
	if err != nil {
		t.Fatalf("Issue(response token) error = %v", err)
	}
	if _, err := responseTokens.Respond(
		context.Background(),
		notification.PublicID,
		responseToken,
		"snooze",
		&afterDeadline,
		nil,
	); !errors.Is(err, service.ErrSnoozeAfterDeadline) {
		t.Fatalf("Respond(capability after deadline) error = %v, want ErrSnoozeAfterDeadline", err)
	}

	beforeDeadline := notification.DeadlineAt.Add(-time.Second)
	snoozed, err := anchor.Respond(
		context.Background(),
		"snooze-deadline-owner",
		notification.ID,
		"snooze",
		&beforeDeadline,
		nil,
	)
	if err != nil || snoozed.State != model.NotificationSnoozed {
		t.Fatalf("Respond(before deadline) state/error = %s/%v, want snoozed/nil", snoozed.State, err)
	}

	elapsedNotification, _, err := anchor.Trigger(
		context.Background(),
		"snooze-deadline-owner",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "elapsed-deadline"},
	)
	if err != nil {
		t.Fatalf("Trigger(elapsed deadline) error = %v", err)
	}
	clock.now = clock.now.Add(2 * time.Hour)
	afterElapsedDeadline := timestamp.From(clock.now.Add(time.Minute))
	if _, err := anchor.Respond(
		context.Background(),
		"snooze-deadline-owner",
		elapsedNotification.ID,
		"snooze",
		&afterElapsedDeadline,
		nil,
	); !errors.Is(err, service.ErrSnoozeAfterDeadline) {
		t.Fatalf("Respond(elapsed deadline) error = %v, want ErrSnoozeAfterDeadline", err)
	}
}

func TestAnchorServiceCompletesNextAutomationRunEarly(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "early-owner")
	repo := repository.NewAnchorRepository(database)
	now := repositoryTestNow()
	clock := fixedClock{now: now}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{8}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	if _, err := anchor.UpdateSettings(context.Background(), "early-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	createAutomation := func(id string, schedule model.ScheduleSpec, dueAt timestamp.Time) *model.Automation {
		t.Helper()
		title, message := "Prepare early", "Complete this before it is due."
		automation := &model.Automation{
			ID: id, UserID: "early-owner", Name: title, State: model.AutomationStateActive,
			ResponseRequirement: model.ResponseComplete,
			InitialUrgency:      model.UrgencyRoutine,
			MaximumUrgency:      model.UrgencyRoutine,
			SkipEnabled:         true, SnoozeEnabled: true,
			RepeatSeconds: 300, CompletionGraceSeconds: 300, MaximumPrompts: 3,
			Title: &title, Message: &message, Schedule: schedule, NextDueAt: &dueAt,
			CreatedAt: timestamp.From(now), UpdatedAt: timestamp.From(now),
		}
		if err := repo.CreateAutomation(context.Background(), automation); err != nil {
			t.Fatalf("CreateAutomation(%s) error = %v", id, err)
		}
		return automation
	}

	t.Run("recurring run advances without delivery and replays idempotently", func(t *testing.T) {
		dueAt := timestamp.From(now.Add(2 * time.Hour))
		automation := createAutomation("early-daily", model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"14:00"},
		}, dueAt)

		response, replayed, err := anchor.CompleteNextAutomation(
			context.Background(),
			"early-owner",
			automation.ID,
			service.CompleteNextAutomationInput{ExpectedDueAt: dueAt},
		)
		if err != nil || replayed {
			t.Fatalf("CompleteNextAutomation() replayed/error = %v/%v, want false/nil", replayed, err)
		}
		if response.Notification.State != model.NotificationCompleted || !response.Notification.CompletedEarly ||
			response.Notification.PromptCount != 0 || response.Notification.AttemptCount != 0 {
			t.Fatalf("early Notification = %#v", response.Notification)
		}
		wantNext := timestamp.From(dueAt.Add(24 * time.Hour).Time)
		if response.Automation.NextDueAt == nil || !response.Automation.NextDueAt.Equal(wantNext.Time) {
			t.Fatalf("next due = %v, want %s", response.Automation.NextDueAt, wantNext.String())
		}

		var deliveries int
		if err := database.Get(&deliveries, `SELECT COUNT(*) FROM notification_deliveries WHERE notification_id=$1`, response.Notification.ID); err != nil {
			t.Fatalf("count deliveries: %v", err)
		}
		if deliveries != 0 {
			t.Fatalf("delivery count = %d, want 0", deliveries)
		}

		replayedResponse, replayed, err := anchor.CompleteNextAutomation(
			context.Background(),
			"early-owner",
			automation.ID,
			service.CompleteNextAutomationInput{ExpectedDueAt: dueAt},
		)
		if err != nil || !replayed || replayedResponse.Notification.ID != response.Notification.ID {
			t.Fatalf("idempotent replay = %#v/%v/%v", replayedResponse, replayed, err)
		}
	})

	t.Run("one-time run ends", func(t *testing.T) {
		dueAt := timestamp.From(now.Add(3 * time.Hour))
		automation := createAutomation("early-once", model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleOneTime, ActiveStart: "2026-07-04", OneTimeAt: "2026-07-04T15:00",
		}, dueAt)
		response, _, err := anchor.CompleteNextAutomation(
			context.Background(),
			"early-owner",
			automation.ID,
			service.CompleteNextAutomationInput{ExpectedDueAt: dueAt},
		)
		if err != nil {
			t.Fatalf("CompleteNextAutomation(one-time) error = %v", err)
		}
		if response.Automation.NextDueAt != nil || response.Automation.Status != model.AutomationStatusEnded {
			t.Fatalf("one-time Automation = %#v, want ended", response.Automation)
		}
	})

	t.Run("open notification blocks the next run", func(t *testing.T) {
		dueAt := timestamp.From(now.Add(4 * time.Hour))
		automation := createAutomation("early-blocked", model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"16:00"},
		}, dueAt)
		automationID := automation.ID
		open := &model.Notification{
			ID: "early-open", PublicID: "early-open-public", UserID: "early-owner",
			Origin: model.NotificationOriginAutomation, AutomationID: &automationID,
			Title: "Already open", Message: "Complete this first.",
			ResponseRequirement: model.ResponseComplete,
			InitialUrgency:      model.UrgencyRoutine,
			CurrentUrgency:      model.UrgencyRoutine,
			MaximumUrgency:      model.UrgencyRoutine,
			SkipEnabled:         true, SnoozeEnabled: true,
			RepeatSeconds: 300, CompletionGraceSeconds: 300, MaximumPrompts: 3,
			State: model.NotificationActive, ConfiguredTimezone: "UTC",
			DueAt: timestamp.From(now), CreatedAt: timestamp.From(now), UpdatedAt: timestamp.From(now),
		}
		if err := repo.CreateNotification(context.Background(), open); err != nil {
			t.Fatalf("CreateNotification(open) error = %v", err)
		}
		if _, _, err := anchor.CompleteNextAutomation(
			context.Background(),
			"early-owner",
			automation.ID,
			service.CompleteNextAutomationInput{ExpectedDueAt: dueAt},
		); !errors.Is(err, service.ErrAutomationOpenNotification) {
			t.Fatalf("CompleteNextAutomation(open) error = %v, want ErrAutomationOpenNotification", err)
		}
	})

	t.Run("stale expected due time is rejected", func(t *testing.T) {
		dueAt := timestamp.From(now.Add(5 * time.Hour))
		automation := createAutomation("early-stale", model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"17:00"},
		}, dueAt)
		if _, _, err := anchor.CompleteNextAutomation(
			context.Background(),
			"early-owner",
			automation.ID,
			service.CompleteNextAutomationInput{ExpectedDueAt: timestamp.From(dueAt.Add(time.Minute).Time)},
		); !errors.Is(err, service.ErrAutomationCompleteNextUnavailable) {
			t.Fatalf("CompleteNextAutomation(stale) error = %v, want ErrAutomationCompleteNextUnavailable", err)
		}
	})
}

func TestAnchorServiceAppliesBackendDeliveryDefaults(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "defaults-owner")
	repo := repository.NewAnchorRepository(database)
	clock := fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)

	settings, err := anchor.UpdateSettings(context.Background(), "defaults-owner", service.SettingsUpdate{
		HomeTimezone: "UTC",
		QuietEnabled: true,
		QuietStart:   "22:00",
		QuietEnd:     "07:00",
	})
	if err != nil {
		t.Fatalf("UpdateSettings(defaults) error = %v", err)
	}
	if settings.DefaultRepeatSeconds != 300 || settings.DefaultCompletionGrace != 300 ||
		settings.DefaultImportantEscalationThreshold != 10 ||
		settings.DefaultEmergencyEscalationThreshold != 20 ||
		settings.DefaultMaximumPrompts != 20 ||
		settings.DefaultCatchUpGraceSeconds != 900 {
		t.Fatalf("initial delivery defaults = %#v, want backend defaults", settings)
	}

	automation := createAutomationWithBackendDefaults(t, anchor, "defaults-owner")
	assertAutomationDeliveryDefaults(t, automation, settings)

	settings, err = anchor.UpdateSettings(context.Background(), "defaults-owner", service.SettingsUpdate{
		HomeTimezone:                        "UTC",
		QuietEnabled:                        true,
		QuietStart:                          "22:00",
		QuietEnd:                            "07:00",
		DefaultRepeatSeconds:                intPointer(420),
		DefaultCompletionGrace:              intPointer(360),
		DefaultImportantEscalationThreshold: intPointer(3),
		DefaultEmergencyEscalationThreshold: intPointer(10),
		DefaultMaximumPrompts:               intPointer(10),
		DefaultCatchUpGraceSeconds:          intPointer(0),
	})
	if err != nil {
		t.Fatalf("UpdateSettings(custom defaults) error = %v", err)
	}
	if settings.DefaultCatchUpGraceSeconds != 0 {
		t.Fatalf("custom missed-run grace = %d, want explicit zero", settings.DefaultCatchUpGraceSeconds)
	}
	assertAutomationDeliveryDefaults(t, createAutomationWithBackendDefaults(t, anchor, "defaults-owner"), settings)
}

func TestAnchorServicePreviewsMultiStageEscalation(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "preview-owner")
	repo := repository.NewAnchorRepository(database)
	clock := fixedClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	if _, err := anchor.UpdateSettings(context.Background(), "preview-owner", service.SettingsUpdate{
		HomeTimezone:                        "UTC",
		QuietEnabled:                        true,
		QuietStart:                          "22:00",
		QuietEnd:                            "07:00",
		DefaultImportantEscalationThreshold: intPointer(2),
		DefaultEmergencyEscalationThreshold: intPointer(4),
		DefaultMaximumPrompts:               intPointer(4),
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	importantAt, emergencyAt := 2, 4
	preview, err := anchor.PreviewAutomation(context.Background(), "preview-owner", &model.Automation{
		ResponseRequirement:          model.ResponseComplete,
		InitialUrgency:               model.UrgencyRoutine,
		MaximumUrgency:               model.UrgencyEmergency,
		EmergencyEscalationEnabled:   true,
		RepeatSeconds:                10 * 60,
		CompletionGraceSeconds:       5 * 60,
		ImportantEscalationThreshold: &importantAt,
		EmergencyEscalationThreshold: &emergencyAt,
		MaximumPrompts:               4,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-07-05",
			Times: []string{"07:30"},
		},
	})
	if err != nil {
		t.Fatalf("PreviewAutomation() error = %v", err)
	}
	if preview.StoppedBy != "maximum_prompts" || len(preview.Prompts) != 4 {
		t.Fatalf("preview stop/prompts = %s/%d, want maximum_prompts/4", preview.StoppedBy, len(preview.Prompts))
	}
	wantUrgencies := []model.Urgency{
		model.UrgencyRoutine,
		model.UrgencyImportant,
		model.UrgencyImportant,
		model.UrgencyEmergency,
	}
	wantTimes := []string{"07:30", "07:40", "07:50", "08:00"}
	for index, prompt := range preview.Prompts {
		if prompt.PromptNumber != index+1 || prompt.Urgency != wantUrgencies[index] ||
			prompt.DeliverAt.In(time.UTC).Format("15:04") != wantTimes[index] {
			t.Errorf("prompt %d = %#v, want urgency=%s/time=%s", index+1, prompt, wantUrgencies[index], wantTimes[index])
		}
	}
	if !preview.Prompts[3].FinalAnchorDelivery ||
		preview.Prompts[3].ProviderRepetitionEndsAt == nil {
		t.Fatalf("final Emergency prompt = %#v", preview.Prompts[3])
	}

	deadlineSeconds := 3 * 60 * 60
	deadlinePreview, err := anchor.PreviewAutomation(context.Background(), "preview-owner", &model.Automation{
		ResponseRequirement: model.ResponseInform,
		InitialUrgency:      model.UrgencyRoutine,
		MaximumUrgency:      model.UrgencyRoutine,
		MaximumPrompts:      1,
		DeadlineSeconds:     &deadlineSeconds,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-07-05",
			Times: []string{"22:00"},
		},
	})
	if err != nil {
		t.Fatalf("PreviewAutomation(deadline) error = %v", err)
	}
	if deadlinePreview.StoppedBy != "deadline" || len(deadlinePreview.Prompts) != 0 ||
		deadlinePreview.StoppedAt == nil {
		t.Fatalf("deadline preview = %#v, want no delivery before deadline", deadlinePreview)
	}
}

func createAutomationWithBackendDefaults(
	t *testing.T,
	anchor *service.AnchorService,
	userID string,
) *model.Automation {
	t.Helper()

	title, message := "Backend-owned defaults", "Use saved delivery defaults."
	automation, err := anchor.CreateAutomation(context.Background(), userID, &model.Automation{
		Name: "Backend-owned defaults", State: model.AutomationStatePaused,
		ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency:      model.UrgencyRoutine, MaximumUrgency: model.UrgencyImportant,
		Title: &title, Message: &message, Schedule: testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation(defaults) error = %v", err)
	}

	return automation
}

func assertAutomationDeliveryDefaults(
	t *testing.T,
	automation *model.Automation,
	settings *model.AnchorSettings,
) {
	t.Helper()

	if automation.RepeatSeconds != settings.DefaultRepeatSeconds ||
		automation.CompletionGraceSeconds != settings.DefaultCompletionGrace ||
		automation.ImportantEscalationThreshold == nil ||
		*automation.ImportantEscalationThreshold != settings.DefaultImportantEscalationThreshold ||
		automation.EmergencyEscalationThreshold != nil ||
		automation.MaximumPrompts != settings.DefaultMaximumPrompts {
		t.Fatalf("automation delivery defaults = %#v, want saved owner defaults %#v", automation, settings)
	}
}

func intPointer(value int) *int {
	return &value
}

func testSchedule() model.ScheduleSpec {
	return model.ScheduleSpec{
		Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01",
		Times: []string{"09:00"},
	}
}
