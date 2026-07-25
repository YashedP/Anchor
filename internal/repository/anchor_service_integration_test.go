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

func (c fixedClock) Now() time.Time {
	return c.now
}

func TestAnchorServiceCredentialsIdempotencyConflictAndCooldown(t *testing.T) {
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
	token := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	userKey := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	_, err = anchor.UpdateSettings(context.Background(), "owner-a", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: true, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
		DefaultRepeatSeconds:       intPointer(300),
		DefaultCompletionGrace:     intPointer(300),
		DefaultEscalationThreshold: intPointer(10),
		DefaultMaximumPrompts:      intPointer(20),
		DefaultCatchUpGraceSeconds: intPointer(900),
	})
	if err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
	stored, err := repo.Settings(context.Background(), "owner-a")
	if err != nil {
		t.Fatalf("Settings() error = %v", err)
	}
	if bytes.Contains(stored.PushoverTokenCiphertext, []byte(token)) || bytes.Contains(stored.PushoverUserCiphertext, []byte(userKey)) {
		t.Fatal("stored credential ciphertext contains plaintext")
	}
	decryptedToken, decryptedUser, err := anchor.PushoverCredentials(context.Background(), "owner-a")
	if err != nil || decryptedToken != token || decryptedUser != userKey {
		t.Fatalf("PushoverCredentials() = %q/%q, %v", decryptedToken, decryptedUser, err)
	}

	automation, err := anchor.CreateAutomation(context.Background(), "owner-a", &model.Automation{
		Name: "Life Tracker trigger", State: model.AutomationStateActive,
		AutomationType: model.AutomationTypeAPITrigger, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyImportant,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, EscalationThreshold: 10, MaximumPrompts: 20,
		CooldownSeconds: 600,
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	input := service.TriggerInput{IdempotencyKey: "stable-1", Title: "Exercise", Message: "No exercise recorded."}
	first, replay, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, input)
	if err != nil || replay {
		t.Fatalf("first Trigger() replay/error = %v/%v", replay, err)
	}
	second, replay, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, input)
	if err != nil || !replay || second.ID != first.ID {
		t.Fatalf("replay Trigger() = %s, replay=%v, err=%v; want %s/true/nil", second.ID, replay, err, first.ID)
	}

	conflicting := input
	conflicting.Message = "Different payload"
	if _, _, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, conflicting); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("conflicting Trigger() error = %v, want ErrIdempotencyConflict", err)
	}

	suppressed, replay, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, service.TriggerInput{
		IdempotencyKey: "stable-2", Title: input.Title, Message: input.Message,
	})
	if err != nil || replay || suppressed.State != model.OccurrenceSuppressed {
		t.Fatalf("cooldown Trigger() state/replay/error = %s/%v/%v", suppressed.State, replay, err)
	}
	if _, _, err := anchor.Trigger(context.Background(), "owner-b", automation.ID, input); !errors.Is(err, repository.ErrAutomationNotFound) {
		t.Fatalf("cross-owner Trigger() error = %v, want ErrAutomationNotFound", err)
	}

	pauseUntil := timestamp.From(clock.now.Add(time.Hour))
	if _, err := anchor.UpdateSettings(context.Background(), "owner-a", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: true, QuietStart: "22:00", QuietEnd: "07:00",
		GlobalPauseUntil:           &pauseUntil,
		DefaultRepeatSeconds:       intPointer(300),
		DefaultCompletionGrace:     intPointer(300),
		DefaultEscalationThreshold: intPointer(10),
		DefaultMaximumPrompts:      intPointer(20),
		DefaultCatchUpGraceSeconds: intPointer(900),
	}); err != nil {
		t.Fatalf("pause UpdateSettings() error = %v", err)
	}
	paused, _, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, service.TriggerInput{
		IdempotencyKey: "stable-paused", Title: input.Title, Message: input.Message,
	})
	if err != nil || paused.State != model.OccurrenceSuppressed {
		t.Fatalf("global-pause trigger state/error = %s/%v, want suppressed/nil", paused.State, err)
	}

	emergency, err := anchor.CreateAutomation(context.Background(), "owner-a", &model.Automation{
		Name: "Emergency API", State: model.AutomationStateActive, AutomationType: model.AutomationTypeAPITrigger,
		ResponseRequirement: model.ResponseAcknowledge, InitialUrgency: model.UrgencyEmergency,
		MaximumUrgency: model.UrgencyEmergency, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 300, CompletionGraceSeconds: 300, EscalationThreshold: 10,
		MaximumPrompts: 20,
	})
	if err != nil {
		t.Fatalf("CreateAutomation(emergency) error = %v", err)
	}
	emergencyOccurrence, _, err := anchor.Trigger(context.Background(), "owner-a", emergency.ID, service.TriggerInput{
		IdempotencyKey: "emergency-paused", Title: "Emergency", Message: "Explicit emergency.",
	})
	if err != nil || emergencyOccurrence.State != model.OccurrenceQueued {
		t.Fatalf("emergency pause bypass state/error = %s/%v, want queued/nil", emergencyOccurrence.State, err)
	}
	emergency.State = model.AutomationStatePaused
	if _, err := anchor.UpdateAutomation(context.Background(), "owner-a", emergency); err != nil {
		t.Fatalf("UpdateAutomation(paused) error = %v", err)
	}
	continued, err := repo.Occurrence(context.Background(), "owner-a", emergencyOccurrence.ID)
	if err != nil || continued.State != model.OccurrenceQueued {
		t.Fatalf("active occurrence after automation pause = %s/%v, want queued/nil", continued.State, err)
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
	if _, err := anchor.UpdateSettings(context.Background(), "snooze-owner", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00",
		DefaultEscalationThreshold: intPointer(3),
		DefaultMaximumPrompts:      intPointer(10),
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	automation, err := anchor.CreateAutomation(context.Background(), "snooze-owner", &model.Automation{
		Name: "Snooze validation", State: model.AutomationStateActive,
		AutomationType: model.AutomationTypeAPITrigger, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, EscalationThreshold: 3, MaximumPrompts: 10,
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	occurrence, _, err := anchor.Trigger(context.Background(), "snooze-owner", automation.ID, service.TriggerInput{
		IdempotencyKey: "snooze-validation", Title: "Take a break", Message: "Step away from the screen.",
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
				occurrence.ID,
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
		occurrence.ID,
		"snooze",
		&future,
		nil,
	)
	if err != nil || snoozed.State != model.OccurrenceSnoozed {
		t.Fatalf("Respond(future snooze) state/error = %s/%v, want snoozed/nil", snoozed.State, err)
	}

	automation.SnoozeEnabled = false
	automation.Name = "Snooze disabled"
	disabledAutomation, err := anchor.CreateAutomation(context.Background(), "snooze-owner", automation)
	if err != nil {
		t.Fatalf("CreateAutomation(disabled snooze) error = %v", err)
	}
	disabledOccurrence, _, err := anchor.Trigger(
		context.Background(),
		"snooze-owner",
		disabledAutomation.ID,
		service.TriggerInput{
			IdempotencyKey: "snooze-disabled", Title: "No snooze", Message: "Respond now.",
		},
	)
	if err != nil {
		t.Fatalf("Trigger(disabled snooze) error = %v", err)
	}
	if _, err := anchor.Respond(
		context.Background(),
		"snooze-owner",
		disabledOccurrence.ID,
		"snooze",
		&future,
		nil,
	); !errors.Is(err, service.ErrInvalidOccurrenceAction) {
		t.Fatalf("Respond(disabled snooze) error = %v, want ErrInvalidOccurrenceAction", err)
	}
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
		settings.DefaultEscalationThreshold != 10 || settings.DefaultMaximumPrompts != 20 ||
		settings.DefaultCatchUpGraceSeconds != 900 {
		t.Fatalf("initial delivery defaults = %#v, want backend defaults", settings)
	}

	automation := createAutomationWithBackendDefaults(t, anchor, "defaults-owner")
	assertAutomationDeliveryDefaults(t, automation, settings)

	settings, err = anchor.UpdateSettings(context.Background(), "defaults-owner", service.SettingsUpdate{
		HomeTimezone:               "UTC",
		QuietEnabled:               true,
		QuietStart:                 "22:00",
		QuietEnd:                   "07:00",
		DefaultRepeatSeconds:       intPointer(420),
		DefaultCompletionGrace:     intPointer(360),
		DefaultEscalationThreshold: intPointer(3),
		DefaultMaximumPrompts:      intPointer(10),
		DefaultCatchUpGraceSeconds: intPointer(0),
	})
	if err != nil {
		t.Fatalf("UpdateSettings(custom defaults) error = %v", err)
	}
	if settings.DefaultCatchUpGraceSeconds != 0 {
		t.Fatalf("custom missed-run grace = %d, want explicit zero", settings.DefaultCatchUpGraceSeconds)
	}
	assertAutomationDeliveryDefaults(t, createAutomationWithBackendDefaults(t, anchor, "defaults-owner"), settings)
}

func createAutomationWithBackendDefaults(
	t *testing.T,
	anchor *service.AnchorService,
	userID string,
) *model.Automation {
	t.Helper()

	automation, err := anchor.CreateAutomation(context.Background(), userID, &model.Automation{
		Name: "Backend-owned defaults", State: model.AutomationStatePaused,
		AutomationType: model.AutomationTypeAPITrigger, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyImportant,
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
		automation.EscalationThreshold != settings.DefaultEscalationThreshold ||
		automation.MaximumPrompts != settings.DefaultMaximumPrompts {
		t.Fatalf("automation delivery defaults = %#v, want saved owner defaults %#v", automation, settings)
	}
}

func intPointer(value int) *int {
	return &value
}
