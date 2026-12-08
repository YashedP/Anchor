//nolint:paralleltest,wsl_v5 // The routed lifecycle shares a migrated application and mutable clock.
package app_test

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

//nolint:gocognit,gocyclo // Keep the HTTP reschedule and durable worker sequence together.
func TestRoutedPastReminderCanBeRescheduledWithoutLosingHistory(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig("sqlite", filepath.Join(t.TempDir(), "reschedule.db"))
	cfg.APIKeyPerKeyRateLimitRequests = 100
	cfg.APIKeyPerUserRateLimitRequests = 100
	cfg.APIKeyFailedIPRateLimitRequests = 100
	cfg.APIKeyFailedKeyRateLimitRequests = 100
	application, err := app.New(ctx, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })
	clock := &routedReminderClock{now: time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)}
	repo := repository.NewAnchorRepository(application.DB)
	cipher, err := service.NewCredentialCipher(cfg.AnchorDataEncryptionKey, cfg.AnchorDataEncryptionKeyVersion)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	application.AnchorService = service.NewAnchorService(repo, cipher, clock)
	provider := &routedReminderProvider{}
	application.AnchorService.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, application.AnchorService, clock)
	workers := service.NewWorkers(repo, application.AnchorService, tokens, provider, clock, cfg.FrontendURL, cfg.AppURL)
	const owner = "reschedule-owner"
	if _, err := application.DB.ExecContext(ctx, `INSERT INTO users (id,email,password_hash,created_at) VALUES ($1,$2,$3,$4)`, owner, "reschedule@example.test", "hash", timestamp.From(clock.now)); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	token, userKey := "cccccccccccccccccccccccccccccc", "dddddddddddddddddddddddddddddd"
	if _, err := application.AnchorService.UpdateSettings(ctx, owner, service.SettingsUpdate{HomeTimezone: "UTC", QuietStart: "22:00", QuietEnd: "07:00", PushoverApplicationToken: &token, PushoverUserKey: &userKey}); err != nil {
		t.Fatalf("settings: %v", err)
	}
	key, err := application.APIKeyService.Create(ctx, service.APIKeyCreateInput{UserID: owner, Name: "reschedule", Actions: []string{string(model.APIActionAnchorRead), string(model.APIActionAnchorManage)}})
	if err != nil {
		t.Fatalf("API key: %v", err)
	}
	handler := routes.SetupRoutes(application)
	due := timestamp.From(clock.now.Add(time.Hour))
	response := routedRequest(t, handler, http.MethodPost, "/v1/reminders", key.Secret, "application/json", `{"idempotency_key":"reschedule","kind":"one_time","name":"Unfinished task","due_at":"`+due.String()+`"}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	var original model.Reminder
	decodeRoutedJSON(t, response.Body, &original)
	clock.now = due.Add(time.Second).Time
	if err := workers.RunScheduler(ctx); err != nil {
		t.Fatalf("scheduler: %v", err)
	}
	if err := workers.RunSweeper(ctx); err != nil {
		t.Fatalf("sweeper: %v", err)
	}
	if err := workers.RunDispatcher(ctx); err != nil {
		t.Fatalf("dispatcher: %v", err)
	}
	var oldID string
	if err := application.DB.GetContext(ctx, &oldID, `SELECT id FROM notifications WHERE rule_id=$1`, original.ID); err != nil {
		t.Fatalf("old notification: %v", err)
	}
	// A deployed occurrence can still have the original one-per-rule key.
	if _, err := application.DB.ExecContext(ctx, `UPDATE notifications SET occurrence_key=$1,idempotency_key=$1 WHERE id=$2`, "one-time:"+original.ID, oldID); err != nil {
		t.Fatalf("legacy key: %v", err)
	}
	clock.now = clock.now.Add(time.Hour)
	if err := workers.RunSweeper(ctx); err != nil {
		t.Fatalf("queue repeat: %v", err)
	}
	var queued int
	if err := application.DB.GetContext(ctx, &queued, `SELECT COUNT(*) FROM notification_deliveries WHERE notification_id=$1 AND state='queued'`, oldID); err != nil || queued == 0 {
		t.Fatalf("queued repeats = %d, %v", queued, err)
	}
	var liveTokens int
	if err := application.DB.GetContext(ctx, &liveTokens, `SELECT COUNT(*) FROM notification_response_tokens WHERE notification_id=$1 AND revoked_at IS NULL`, oldID); err != nil || liveTokens == 0 {
		t.Fatalf("initial response links = %d, %v", liveTokens, err)
	}

	// Metadata-only edits remain locked; a future date explicitly reschedules.
	response = routedRequest(t, handler, http.MethodPatch, "/v1/reminders/"+original.ID, key.Secret, "application/merge-patch+json", `{"name":"Changed"}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("started edit: %d %s", response.Code, response.Body.String())
	}
	response = routedRequest(t, handler, http.MethodPatch, "/v1/reminders/"+original.ID, key.Secret, "application/merge-patch+json", `{"due_at":"`+due.Add(-24*time.Hour).String()+`"}`)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("past target: %d %s", response.Code, response.Body.String())
	}
	newDue := due.Add(24 * time.Hour)
	response = routedRequest(t, handler, http.MethodPatch, "/v1/reminders/"+original.ID, key.Secret, "application/merge-patch+json", `{"due_at":"`+newDue.String()+`"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("reschedule: %d %s", response.Code, response.Body.String())
	}
	var moved model.Reminder
	decodeRoutedJSON(t, response.Body, &moved)
	if moved.NextDueAt == nil || !moved.NextDueAt.Equal(newDue.Time) || moved.Name != original.Name || moved.Message == nil || *moved.Message != *original.Message {
		t.Fatalf("rescheduled reminder = %#v", moved)
	}
	var state string
	if err := application.DB.GetContext(ctx, &state, `SELECT state FROM notifications WHERE id=$1`, oldID); err != nil || state != string(model.NotificationCanceled) {
		t.Fatalf("old state = %s, %v", state, err)
	}
	var pending int
	if err := application.DB.GetContext(ctx, &pending, `SELECT COUNT(*) FROM notification_deliveries WHERE notification_id=$1 AND state IN ('queued','claimed','accepted')`, oldID); err != nil || pending != 0 {
		t.Fatalf("pending old deliveries = %d, %v", pending, err)
	}
	if err := application.DB.GetContext(ctx, &liveTokens, `SELECT COUNT(*) FROM notification_response_tokens WHERE notification_id=$1 AND revoked_at IS NULL`, oldID); err != nil || liveTokens != 0 {
		t.Fatalf("live old responses = %d, %v", liveTokens, err)
	}
	if err := workers.RunScheduler(ctx); err != nil {
		t.Fatalf("early scheduler: %v", err)
	}
	clock.now = newDue.Add(time.Second).Time
	for range 2 {
		if err := workers.RunScheduler(ctx); err != nil {
			t.Fatalf("new scheduler: %v", err)
		}
	}
	var count int
	if err := application.DB.GetContext(ctx, &count, `SELECT COUNT(*) FROM notifications WHERE rule_id=$1`, original.ID); err != nil || count != 2 {
		t.Fatalf("occurrences = %d, %v", count, err)
	}
	var freshDue timestamp.Time
	if err := application.DB.GetContext(ctx, &freshDue, `SELECT due_at FROM notifications WHERE rule_id=$1 AND id<>$2`, original.ID, oldID); err != nil || !freshDue.Equal(newDue.Time) {
		t.Fatalf("new occurrence due = %v, %v", freshDue, err)
	}
}
