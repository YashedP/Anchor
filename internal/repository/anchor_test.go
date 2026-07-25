package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestAnchorRepositoryOwnerScopingAndHardDeleteCascade(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-a")
	seedUser(t, database, "owner-b")
	repo := repository.NewAnchorRepository(database)
	now := timestamp.From(repositoryTestNow())

	for _, owner := range []string{"owner-a", "owner-b"} {
		settings := &model.AnchorSettings{
			UserID: owner, HomeTimezone: "UTC", QuietEnabled: true,
			QuietStart: "22:00", QuietEnd: "07:00", EncryptionKeyVersion: 1,
			ConnectionHealth: model.ConnectionUntested, DefaultRepeatSeconds: 300,
			DefaultCompletionGrace: 300, DefaultEscalationThreshold: 10,
			DefaultMaximumPrompts: 20, DefaultCatchUpGraceSeconds: 900,
			CreatedAt: now, UpdatedAt: now,
		}
		if _, err := repo.UpsertSettings(context.Background(), settings); err != nil {
			t.Fatalf("UpsertSettings(%s) error = %v", owner, err)
		}
	}

	title, message := "Daily check", "Respond when complete."
	automation := &model.Automation{
		ID: uuid.NewString(), UserID: "owner-a", Name: "Owner A automation",
		State: model.AutomationStateActive, ResponseRequirement: model.ResponseComplete, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyImportant, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 300, CompletionGraceSeconds: 300, EscalationThreshold: 10,
		MaximumPrompts: 20, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-07-01",
			Times: []string{"09:00"},
		},
		NextDueAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateAutomation(context.Background(), automation); err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	if _, err := repo.Automation(context.Background(), "owner-b", automation.ID); !errors.Is(err, repository.ErrAutomationNotFound) {
		t.Fatalf("cross-owner Automation() error = %v, want ErrAutomationNotFound", err)
	}

	idempotencyKey := "stable-key"
	requestHash := "canonical-hash"
	notificationID, publicID := repository.NewNotificationID()
	automationID := automation.ID
	notification := &model.Notification{
		ID: notificationID, PublicID: publicID, UserID: "owner-a",
		Origin: model.NotificationOriginAutomation, AutomationID: &automationID,
		IdempotencyKey:       &idempotencyKey,
		CanonicalRequestHash: &requestHash, Title: title, Message: message,
		ResponseRequirement: model.ResponseComplete, InitialUrgency: model.UrgencyRoutine,
		CurrentUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyImportant,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, EscalationThreshold: 10, MaximumPrompts: 20,
		State: model.NotificationQueued, ConfiguredTimezone: "UTC", DueAt: now,
		NextPromptAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateNotification(context.Background(), notification); err != nil {
		t.Fatalf("CreateNotification() error = %v", err)
	}
	if _, err := repo.Notification(context.Background(), "owner-b", notification.ID); !errors.Is(err, repository.ErrNotificationNotFound) {
		t.Fatalf("cross-owner Notification() error = %v, want ErrNotificationNotFound", err)
	}

	delivery := &model.NotificationDelivery{
		ID: uuid.NewString(), PublicID: uuid.NewString(), NotificationID: notification.ID,
		UserID: "owner-a", Cycle: 1, Provider: "pushover", Priority: 0,
		State: model.DeliveryQueued, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateDelivery(context.Background(), delivery); err != nil {
		t.Fatalf("CreateDelivery() error = %v", err)
	}
	claimed, err := repo.ClaimDelivery(context.Background(), "worker-a", now, now.Add(30*time.Second))
	if err != nil {
		t.Fatalf("ClaimDelivery() first error = %v", err)
	}
	if _, err := repo.ClaimDelivery(context.Background(), "worker-b", now, now.Add(30*time.Second)); !errors.Is(err, repository.ErrNotificationNotFound) {
		t.Fatalf("overlapping ClaimDelivery() error = %v, want no available work", err)
	}
	recoveredAt := now.Add(31 * time.Second)
	recovered, err := repo.ClaimDelivery(context.Background(), "worker-b", recoveredAt, recoveredAt.Add(30*time.Second))
	if err != nil || recovered.ID != claimed.ID {
		t.Fatalf("expired lease recovery = %v/%v, want %s/nil", recovered, err, claimed.ID)
	}
	providerRequestID, providerReceipt := "provider-request", "provider-receipt"
	expiresAt := recoveredAt.Add(time.Hour)
	if err := repo.AcceptDelivery(
		context.Background(),
		recovered.ID,
		&providerRequestID,
		&providerReceipt,
		recoveredAt,
		&expiresAt,
	); err != nil {
		t.Fatalf("AcceptDelivery() error = %v", err)
	}
	activeReceipts, err := repo.AutomationActiveReceipts(context.Background(), "owner-a", automation.ID)
	if err != nil {
		t.Fatalf("AutomationActiveReceipts() error = %v", err)
	}
	if len(activeReceipts) != 1 || activeReceipts[0].ID != delivery.ID {
		t.Fatalf("AutomationActiveReceipts() = %#v, want delivery %s", activeReceipts, delivery.ID)
	}
	token := &model.NotificationResponseToken{
		ID: uuid.NewString(), NotificationID: notification.ID, UserID: "owner-a",
		TokenHash: "hashed-token", CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}
	if err := repo.CreateResponseToken(context.Background(), token); err != nil {
		t.Fatalf("CreateResponseToken() error = %v", err)
	}

	directID, directPublicID := repository.NewNotificationID()
	directKey, directHash := "direct-key", "direct-hash"
	direct := *notification
	direct.ID = directID
	direct.PublicID = directPublicID
	direct.Origin = model.NotificationOriginAPI
	direct.AutomationID = nil
	direct.IdempotencyKey = &directKey
	direct.CanonicalRequestHash = &directHash
	if err := repo.CreateNotification(context.Background(), &direct); err != nil {
		t.Fatalf("CreateNotification(direct) error = %v", err)
	}

	if err := repo.DeleteAutomation(context.Background(), "owner-a", automation.ID); err != nil {
		t.Fatalf("DeleteAutomation() error = %v", err)
	}
	for table, count := range map[string]int{
		"automations": 0, "notifications": 1,
		"notification_deliveries": 0, "notification_response_tokens": 0,
	} {
		if got := mustCount(t, database, "SELECT COUNT(*) FROM "+table); got != count {
			t.Fatalf("%s count = %d, want %d", table, got, count)
		}
	}
}
