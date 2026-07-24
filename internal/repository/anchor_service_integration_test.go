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
		DefaultRepeatSeconds: 300, DefaultCompletionGrace: 300,
		DefaultEscalationThreshold: 10, DefaultMaximumPrompts: 20,
		DefaultCatchUpGraceSeconds: 900,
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

	rule, err := anchor.CreateRule(context.Background(), "owner-a", &model.NotificationRule{
		Name: "Life Tracker trigger", State: model.RuleStateActive,
		TriggerSource: model.TriggerSourceAPI, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyImportant,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, EscalationThreshold: 10, MaximumPrompts: 20,
		CooldownSeconds: 600,
	})
	if err != nil {
		t.Fatalf("CreateRule() error = %v", err)
	}

	input := service.TriggerInput{IdempotencyKey: "stable-1", Title: "Exercise", Message: "No exercise recorded."}
	first, replay, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, input)
	if err != nil || replay {
		t.Fatalf("first Trigger() replay/error = %v/%v", replay, err)
	}
	second, replay, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, input)
	if err != nil || !replay || second.ID != first.ID {
		t.Fatalf("replay Trigger() = %s, replay=%v, err=%v; want %s/true/nil", second.ID, replay, err, first.ID)
	}

	conflicting := input
	conflicting.Message = "Different payload"
	if _, _, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, conflicting); !errors.Is(err, repository.ErrIdempotencyConflict) {
		t.Fatalf("conflicting Trigger() error = %v, want ErrIdempotencyConflict", err)
	}

	suppressed, replay, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, service.TriggerInput{
		IdempotencyKey: "stable-2", Title: input.Title, Message: input.Message,
	})
	if err != nil || replay || suppressed.State != model.OccurrenceSuppressed {
		t.Fatalf("cooldown Trigger() state/replay/error = %s/%v/%v", suppressed.State, replay, err)
	}
	if _, _, err := anchor.Trigger(context.Background(), "owner-b", rule.ID, input); !errors.Is(err, repository.ErrRuleNotFound) {
		t.Fatalf("cross-owner Trigger() error = %v, want ErrRuleNotFound", err)
	}

	pauseUntil := timestamp.From(clock.now.Add(time.Hour))
	if _, err := anchor.UpdateSettings(context.Background(), "owner-a", service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: true, QuietStart: "22:00", QuietEnd: "07:00",
		GlobalPauseUntil: &pauseUntil, DefaultRepeatSeconds: 300,
		DefaultCompletionGrace: 300, DefaultEscalationThreshold: 10,
		DefaultMaximumPrompts: 20, DefaultCatchUpGraceSeconds: 900,
	}); err != nil {
		t.Fatalf("pause UpdateSettings() error = %v", err)
	}
	paused, _, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, service.TriggerInput{
		IdempotencyKey: "stable-paused", Title: input.Title, Message: input.Message,
	})
	if err != nil || paused.State != model.OccurrenceSuppressed {
		t.Fatalf("global-pause trigger state/error = %s/%v, want suppressed/nil", paused.State, err)
	}

	emergency, err := anchor.CreateRule(context.Background(), "owner-a", &model.NotificationRule{
		Name: "Emergency API", State: model.RuleStateActive, TriggerSource: model.TriggerSourceAPI,
		ResponseRequirement: model.ResponseAcknowledge, InitialUrgency: model.UrgencyEmergency,
		MaximumUrgency: model.UrgencyEmergency, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 300, CompletionGraceSeconds: 300, EscalationThreshold: 10,
		MaximumPrompts: 20,
	})
	if err != nil {
		t.Fatalf("CreateRule(emergency) error = %v", err)
	}
	emergencyOccurrence, _, err := anchor.Trigger(context.Background(), "owner-a", emergency.ID, service.TriggerInput{
		IdempotencyKey: "emergency-paused", Title: "Emergency", Message: "Explicit emergency.",
	})
	if err != nil || emergencyOccurrence.State != model.OccurrenceQueued {
		t.Fatalf("emergency pause bypass state/error = %s/%v, want queued/nil", emergencyOccurrence.State, err)
	}
	emergency.State = model.RuleStatePaused
	if _, err := anchor.UpdateRule(context.Background(), "owner-a", emergency); err != nil {
		t.Fatalf("UpdateRule(paused) error = %v", err)
	}
	continued, err := repo.Occurrence(context.Background(), "owner-a", emergencyOccurrence.ID)
	if err != nil || continued.State != model.OccurrenceQueued {
		t.Fatalf("active occurrence after rule pause = %s/%v, want queued/nil", continued.State, err)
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
		DefaultRepeatSeconds: 300, DefaultCompletionGrace: 300,
		DefaultEscalationThreshold: 3, DefaultMaximumPrompts: 10,
		DefaultCatchUpGraceSeconds: 900,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	rule, err := anchor.CreateRule(context.Background(), "snooze-owner", &model.NotificationRule{
		Name: "Snooze validation", State: model.RuleStateActive,
		TriggerSource: model.TriggerSourceAPI, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, EscalationThreshold: 3, MaximumPrompts: 10,
	})
	if err != nil {
		t.Fatalf("CreateRule() error = %v", err)
	}
	occurrence, _, err := anchor.Trigger(context.Background(), "snooze-owner", rule.ID, service.TriggerInput{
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

	rule.SnoozeEnabled = false
	rule.Name = "Snooze disabled"
	disabledRule, err := anchor.CreateRule(context.Background(), "snooze-owner", rule)
	if err != nil {
		t.Fatalf("CreateRule(disabled snooze) error = %v", err)
	}
	disabledOccurrence, _, err := anchor.Trigger(
		context.Background(),
		"snooze-owner",
		disabledRule.ID,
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
