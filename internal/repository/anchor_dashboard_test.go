package repository_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestDashboardAnalyticsUsesOwnerScopedFinalizedData(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-a")
	seedUser(t, database, "owner-b")
	repo := repository.NewAnchorRepository(database)
	ctx := context.Background()
	now := timestamp.From(time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC))

	for _, userID := range []string{"owner-a", "owner-b"} {
		settings := &model.AnchorSettings{
			UserID: userID, HomeTimezone: "UTC", QuietEnabled: true,
			QuietStart: "22:00", QuietEnd: "07:00",
			ConnectionHealth: model.ConnectionUntested, DefaultRepeatSeconds: 300,
			DefaultCompletionGrace: 300, DefaultImportantEscalationThreshold: 10,
			DefaultEmergencyEscalationThreshold: 20, DefaultMaximumPrompts: 20,
			DefaultCatchUpGraceSeconds: 900, CreatedAt: now, UpdatedAt: now,
		}
		if _, err := repo.UpsertSettings(ctx, settings); err != nil {
			t.Fatalf("UpsertSettings(%s): %v", userID, err)
		}
	}

	createDashboardAutomation(t, repo, "owner-a", model.AutomationStateActive, true, now)
	createDashboardAutomation(t, repo, "owner-a", model.AutomationStateActive, false, now)
	createDashboardAutomation(t, repo, "owner-a", model.AutomationStatePaused, false, now)
	createDashboardNotification(t, database, "owner-a", "completed-after-snooze", model.NotificationCompleted, model.ResponseComplete, now)
	createDashboardNotification(t, database, "owner-a", "missed", model.NotificationMissed, model.ResponseComplete, now.Add(time.Hour))
	createDashboardNotification(t, database, "owner-a", "failed", model.NotificationDeliveryFailed, model.ResponseAcknowledge, now.Add(2*time.Hour))
	createDashboardNotification(t, database, "owner-a", "active", model.NotificationActive, model.ResponseComplete, now.Add(3*time.Hour))
	createDashboardNotification(t, database, "owner-a", "queued-inform", model.NotificationQueued, model.ResponseInform, now.Add(4*time.Hour))
	createDashboardNotification(t, database, "owner-b", "foreign", model.NotificationCompleted, model.ResponseComplete, now)

	if _, err := database.ExecContext(ctx, `INSERT INTO notification_events
		(id,notification_id,user_id,event_type,actor_type,occurred_at,details,created_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		uuid.NewString(), "completed-after-snooze", "owner-a", "snoozed", "owner",
		now.Add(-time.Hour), `{"version":1}`, now.Add(-time.Hour)); err != nil {
		t.Fatalf("insert snooze event: %v", err)
	}

	integrationID := uuid.NewString()
	if _, err := database.ExecContext(ctx, `INSERT INTO delivery_integrations
		(id,user_id,provider,name,state,is_default,configuration_ciphertext,configuration_nonce,
		encryption_key_version,configuration_version,connection_health,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		integrationID, "owner-a", "pushover", "Pushover", "active", true,
		[]byte("cipher"), []byte("nonce"), 1, 1, "healthy", now, now); err != nil {
		t.Fatalf("insert integration: %v", err)
	}
	createDashboardDelivery(t, database, integrationID, "owner-a", "completed-after-snooze", "accepted", now.Add(-30*time.Minute), now)
	createDashboardDelivery(t, database, integrationID, "owner-a", "failed", "failed", timestamp.Time{}, now.Add(2*time.Hour))
	createDashboardDelivery(t, database, integrationID, "owner-a", "active", "queued", timestamp.Time{}, now.Add(3*time.Hour))

	result, err := repo.DashboardAnalytics(ctx, repository.DashboardAnalyticsQuery{
		UserID: "owner-a",
		From:   timestamp.From(time.Date(2026, time.July, 20, 0, 0, 0, 0, time.UTC)),
		To:     timestamp.From(time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)),
	})
	if err != nil {
		t.Fatalf("DashboardAnalytics(): %v", err)
	}
	if result.AutomationCounts.Active != 1 ||
		result.AutomationCounts.Paused != 1 ||
		result.AutomationCounts.Ended != 1 {
		t.Fatalf("Automation counts = %#v", result.AutomationCounts)
	}
	if result.NotificationCounts.AwaitingResponse != 1 ||
		result.NotificationCounts.Open.Active != 1 ||
		result.NotificationCounts.Open.Queued != 1 ||
		result.NotificationCounts.Open.Total != 2 {
		t.Fatalf("Notification counts = %#v", result.NotificationCounts)
	}
	if result.AcceptedDeliveries != 1 || result.FailedDeliveries != 1 {
		t.Fatalf("Delivery counts = %d/%d, want 1/1", result.AcceptedDeliveries, result.FailedDeliveries)
	}
	if len(result.Outcomes) != 3 {
		t.Fatalf("Outcome count = %d, want 3 owner-scoped terminal outcomes", len(result.Outcomes))
	}
	if !result.Outcomes[0].HadSnooze || result.Outcomes[0].FirstAcceptedAt == nil {
		t.Fatalf("completed outcome = %#v, want snooze and acceptance", result.Outcomes[0])
	}
}

func createDashboardAutomation(
	t *testing.T,
	repo repository.AnchorRepository,
	userID string,
	state model.AutomationState,
	hasNextDue bool,
	now timestamp.Time,
) {
	t.Helper()
	title, message := "Dashboard automation", "Dashboard message"
	automation := &model.Automation{
		ID: uuid.NewString(), UserID: userID, Name: uuid.NewString(), State: state,
		ResponseRequirement: model.ResponseComplete, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyRoutine, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 300, CompletionGraceSeconds: 300, MaximumPrompts: 20,
		Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-07-01",
			Times: []string{"09:00"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	if hasNextDue {
		automation.NextDueAt = timestamp.Ptr(now.Add(time.Hour).Time)
	}
	if err := repo.CreateAutomation(context.Background(), automation); err != nil {
		t.Fatalf("CreateAutomation(): %v", err)
	}
}

func createDashboardNotification(
	t *testing.T,
	database execer,
	userID, id string,
	state model.NotificationState,
	response model.ResponseRequirement,
	at timestamp.Time,
) {
	t.Helper()
	_, err := database.Exec(`INSERT INTO notifications
		(id,public_id,user_id,origin,automation_id,is_test,idempotency_key,canonical_request_hash,
		title,message,source_metadata,policy_snapshot,current_urgency,state,state_changed_at,
		configured_timezone,due_at,prompt_count,attempt_count,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, uuid.NewString(), userID, "api", nil, false, id, "hash-"+id,
		id, "message", `{"version":1}`,
		`{"version":1,"response_requirement":"`+string(response)+`"}`,
		"routine", state, at, "UTC", at, 1, 1, at, at)
	if err != nil {
		t.Fatalf("insert Notification %s: %v", id, err)
	}
}

func createDashboardDelivery(
	t *testing.T,
	database execer,
	integrationID, userID, notificationID, state string,
	acceptedAt, updatedAt timestamp.Time,
) {
	t.Helper()
	var accepted any
	if !acceptedAt.IsZero() {
		accepted = acceptedAt
	}
	_, err := database.Exec(`INSERT INTO notification_deliveries
		(id,public_id,notification_id,user_id,integration_id,cycle,provider,provider_options,
		provider_state,state,next_attempt_at,accepted_at,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		uuid.NewString(), uuid.NewString(), notificationID, userID, integrationID, 1,
		"pushover", `{"version":1}`, `{"version":1}`, state, updatedAt, accepted, updatedAt, updatedAt)
	if err != nil {
		t.Fatalf("insert delivery %s: %v", notificationID, err)
	}
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}
