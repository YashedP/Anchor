package repository_test

import (
	"context"
	"errors"
	"slices"
	"strings"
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
			QuietStart: "22:00", QuietEnd: "07:00",
			ConnectionHealth: model.ConnectionUntested, DefaultRepeatSeconds: 300,
			DefaultCompletionGrace:              300,
			DefaultImportantEscalationThreshold: 10,
			DefaultEmergencyEscalationThreshold: 20,
			DefaultMaximumPrompts:               20, DefaultCatchUpGraceSeconds: 900,
			CreatedAt: now, UpdatedAt: now,
		}
		if _, err := repo.UpsertSettings(context.Background(), settings); err != nil {
			t.Fatalf("UpsertSettings(%s) error = %v", owner, err)
		}
	}
	integration := &model.DeliveryIntegration{
		ID: uuid.NewString(), UserID: "owner-a", Provider: "pushover", Name: "Pushover",
		State: "active", IsDefault: true, ConfigurationCiphertext: []byte("ciphertext"),
		ConfigurationNonce: []byte("nonce"), EncryptionKeyVersion: 1, ConfigurationVersion: 1,
		ConnectionHealth: model.ConnectionUntested, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.UpsertDeliveryIntegration(context.Background(), integration); err != nil {
		t.Fatalf("UpsertDeliveryIntegration() error = %v", err)
	}
	foreignIntegration := *integration
	foreignIntegration.UserID = "owner-b"
	if err := repo.UpsertDeliveryIntegration(context.Background(), &foreignIntegration); !errors.Is(err, repository.ErrAnchorSettingsNotFound) {
		t.Fatalf("cross-owner UpsertDeliveryIntegration() error = %v, want safe not found", err)
	}

	title, message := "Daily check", "Respond when complete."
	automation := &model.Automation{
		ID: uuid.NewString(), UserID: "owner-a", Name: "Owner A automation",
		State: model.AutomationStateActive, ResponseRequirement: model.ResponseComplete, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyImportant, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 300, CompletionGraceSeconds: 300,
		ImportantEscalationThreshold: intPointer(10),
		MaximumPrompts:               20, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-07-01",
			Times: []string{"09:00"},
		},
		NextDueAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateAutomation(context.Background(), automation); err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	var projections struct {
		ScheduleKind        string `db:"schedule_kind"`
		ResponseRequirement string `db:"response_requirement"`
		InitialUrgency      string `db:"initial_urgency"`
	}
	if err := database.Get(&projections, `SELECT schedule_kind,response_requirement,initial_urgency
		FROM automations WHERE id=$1`, automation.ID); err != nil {
		t.Fatalf("read generated Automation projections: %v", err)
	}
	if projections.ScheduleKind != "daily" || projections.ResponseRequirement != "complete" ||
		projections.InitialUrgency != "routine" {
		t.Fatalf("generated Automation projections = %#v", projections)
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
		CompletionGraceSeconds:       300,
		ImportantEscalationThreshold: intPointer(10),
		MaximumPrompts:               20,
		State:                        model.NotificationQueued, ConfiguredTimezone: "UTC", DueAt: now,
		NextPromptAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateNotification(context.Background(), notification); err != nil {
		t.Fatalf("CreateNotification() error = %v", err)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_events WHERE notification_id='"+notification.ID+"' AND event_type='created'"); got != 1 {
		t.Fatalf("created Notification event count = %d, want 1", got)
	}
	if _, err := repo.Notification(context.Background(), "owner-b", notification.ID); !errors.Is(err, repository.ErrNotificationNotFound) {
		t.Fatalf("cross-owner Notification() error = %v, want ErrNotificationNotFound", err)
	}
	assertLatestNotificationExcludesIdempotencyKey(t, repo, notification)

	delivery := &model.NotificationDelivery{
		ID: uuid.NewString(), PublicID: uuid.NewString(), NotificationID: notification.ID,
		UserID: "owner-a", IntegrationID: integration.ID, Cycle: 1, Provider: "pushover", Priority: 0,
		State: model.DeliveryQueued, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
	}
	queueFirstDelivery(t, repo, notification, delivery, now)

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
	assertActiveReceiptBlocksNextCycle(t, repo, delivery.ID, notification.ID, recoveredAt)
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

func queueFirstDelivery(
	t *testing.T,
	repo repository.AnchorDeliveryRepository,
	notification *model.Notification,
	delivery *model.NotificationDelivery,
	now timestamp.Time,
) {
	t.Helper()

	if _, err := repo.QueueDeliveryAndAdvancePrompt(
		context.Background(),
		delivery,
		notification.PromptCount,
		model.UrgencyRoutine,
		now,
		now,
	); err != nil {
		t.Fatalf("QueueDeliveryAndAdvancePrompt() error = %v", err)
	}
}

func assertLatestNotificationExcludesIdempotencyKey(
	t *testing.T,
	repo repository.AnchorRepository,
	notification *model.Notification,
) {
	t.Helper()

	if _, err := repo.LatestNotificationForAutomation(
		context.Background(),
		notification.UserID,
		*notification.AutomationID,
		*notification.IdempotencyKey,
	); !errors.Is(err, repository.ErrNotificationNotFound) {
		t.Fatalf("excluded current scheduled notification error = %v, want ErrNotificationNotFound", err)
	}
}

func assertActiveReceiptBlocksNextCycle(
	t *testing.T,
	repo interface {
		repository.AnchorRepository
		MarkReceiptExpired(ctx context.Context, deliveryID string, expiredAt timestamp.Time) error
	},
	deliveryID string,
	notificationID string,
	at timestamp.Time,
) {
	t.Helper()

	sweepable, err := repo.SweepableNotifications(context.Background(), at, 10)
	if err != nil {
		t.Fatalf("SweepableNotifications(active receipt) error = %v", err)
	}
	if len(sweepable) != 0 {
		t.Fatalf("SweepableNotifications(active receipt) = %#v, want no overlapping cycle", sweepable)
	}
	if err := repo.MarkReceiptExpired(context.Background(), deliveryID, at); err != nil {
		t.Fatalf("MarkReceiptExpired() error = %v", err)
	}
	sweepable, err = repo.SweepableNotifications(context.Background(), at, 10)
	if err != nil {
		t.Fatalf("SweepableNotifications(expired receipt) error = %v", err)
	}
	if len(sweepable) != 1 || sweepable[0].ID != notificationID {
		t.Fatalf("SweepableNotifications(expired receipt) = %#v, want notification %s", sweepable, notificationID)
	}
}

func TestAnchorRepositoryAutomationListFilteringOrderingAndBoundaries(t *testing.T) {
	t.Parallel()

	database := newRepositoryTestDB(t)
	seedUser(t, database, "list-owner")
	seedUser(t, database, "other-owner")
	repo := repository.NewAnchorRepository(database)
	now := timestamp.From(repositoryTestNow())

	activeSoon := seedListAutomation(t, repo, "list-owner", "Beta", "Alternate title", model.AutomationStateActive, model.ResponseComplete, model.UrgencyImportant, model.ScheduleDaily, timestamp.Ptr(now.Add(time.Hour).Time))
	activeLater := seedListAutomation(t, repo, "list-owner", "alpha", "Literal 100% _ value", model.AutomationStateActive, model.ResponseInform, model.UrgencyRoutine, model.ScheduleWeekly, timestamp.Ptr(now.Add(2*time.Hour).Time))
	activeFinished := seedListAutomation(t, repo, "list-owner", "Finished", "No future run", model.AutomationStateActive, model.ResponseAcknowledge, model.UrgencyEmergency, model.ScheduleOneTime, nil)
	paused := seedListAutomation(t, repo, "list-owner", "Paused", "Paused title", model.AutomationStatePaused, model.ResponseInform, model.UrgencyRoutine, model.ScheduleMonthly, timestamp.Ptr(now.Add(30*time.Minute).Time))
	seedListAutomation(t, repo, "other-owner", "Foreign", "Alternate title", model.AutomationStateActive, model.ResponseComplete, model.UrgencyImportant, model.ScheduleDaily, timestamp.Ptr(now.Add(time.Minute).Time))

	page, err := repo.Automations(context.Background(), repository.AutomationListQuery{
		UserID: "list-owner", Sort: "next_notification", Direction: "asc", Limit: 10,
	})
	if err != nil {
		t.Fatalf("Automations(default) error = %v", err)
	}
	if page.Total != 4 {
		t.Fatalf("Automations(default) total = %d, want 4", page.Total)
	}
	gotIDs := []string{page.Items[0].ID, page.Items[1].ID, page.Items[2].ID, page.Items[3].ID}
	wantIDs := []string{activeSoon.ID, activeLater.ID, activeFinished.ID, paused.ID}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("Automations(default) IDs = %v, want %v", gotIDs, wantIDs)
	}

	filtered, err := repo.Automations(context.Background(), repository.AutomationListQuery{
		UserID: "list-owner", Search: "100% _", ScheduleKind: model.ScheduleWeekly,
		Sort: "name", Direction: "asc", Limit: 10,
	})
	if err != nil {
		t.Fatalf("Automations(filtered) error = %v", err)
	}
	if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0].ID != activeLater.ID {
		t.Fatalf("Automations(filtered) = total %d items %#v, want active-later", filtered.Total, filtered.Items)
	}

	first, err := repo.Automations(context.Background(), repository.AutomationListQuery{
		UserID: "list-owner", Sort: "name", Direction: "asc", Limit: 2,
	})
	if err != nil {
		t.Fatalf("Automations(first page) error = %v", err)
	}
	last := first.Items[len(first.Items)-1]
	second, err := repo.Automations(context.Background(), repository.AutomationListQuery{
		UserID: "list-owner", Sort: "name", Direction: "asc", Limit: 2,
		Boundary: &repository.AutomationListBoundary{Name: strings.ToLower(last.Name), ID: last.ID},
	})
	if err != nil {
		t.Fatalf("Automations(second page) error = %v", err)
	}
	backward, err := repo.Automations(context.Background(), repository.AutomationListQuery{
		UserID: "list-owner", Sort: "name", Direction: "asc", Limit: 2, Backward: true,
		Boundary: &repository.AutomationListBoundary{Name: strings.ToLower(second.Items[0].Name), ID: second.Items[0].ID},
	})
	if err != nil {
		t.Fatalf("Automations(previous page) error = %v", err)
	}
	if len(backward.Items) != len(first.Items) || backward.Items[0].ID != first.Items[0].ID || backward.Items[1].ID != first.Items[1].ID {
		t.Fatalf("Automations(previous page) = %#v, want %#v", backward.Items, first.Items)
	}
}

func seedListAutomation(
	t *testing.T,
	repo interface {
		CreateAutomation(ctx context.Context, automation *model.Automation) error
	},
	userID, name, title string,
	state model.AutomationState,
	response model.ResponseRequirement,
	urgency model.Urgency,
	scheduleKind model.ScheduleKind,
	nextDueAt *timestamp.Time,
) *model.Automation {
	t.Helper()
	message := "Notification body"
	now := timestamp.From(repositoryTestNow())
	automation := &model.Automation{
		ID: uuid.NewString(), UserID: userID, Name: name, State: state,
		ResponseRequirement: response, InitialUrgency: urgency, MaximumUrgency: urgency,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 300,
		CompletionGraceSeconds: 300, MaximumPrompts: 5,
		Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: scheduleKind, ActiveStart: "2026-07-01",
			Times: []string{"09:00"}, OneTimeAt: "2026-07-25T09:00",
			Weekdays: []int{1}, DayOfMonth: 1,
		},
		NextDueAt: nextDueAt, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateAutomation(context.Background(), automation); err != nil {
		t.Fatalf("CreateAutomation(%s) error = %v", name, err)
	}
	return automation
}
