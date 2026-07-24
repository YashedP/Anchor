package repository_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/service/email"
	"github.com/YashedP/Anchor/internal/timestamp"
)

type mutableClock struct {
	now time.Time
}

func TestAccountDeletionCancelsProviderReceiptsBeforeCascade(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-delete")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{8}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "request-delete", Receipt: "receipt-delete"},
	}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-delete")
	rule := createAPIRule(t, anchor, "owner-delete", model.ResponseAcknowledge)
	if _, _, err := anchor.Trigger(context.Background(), "owner-delete", rule.ID, service.TriggerInput{
		IdempotencyKey: "delete-e2e", Title: "Delete test", Message: "Pending receipt.",
	}); err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}

	users := repository.NewUserRepository(database)
	userService := service.NewUserService(
		repository.NewAuthRepository(database),
		users,
		repository.NewProfileRepository(database),
		email.NewDevEmailService("noreply@example.com", "Anchor"),
		anchor,
	)
	if err := userService.DeleteAccount(context.Background(), "owner-delete"); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}
	if provider.cancelCount != 1 {
		t.Fatalf("provider cancellation count = %d, want 1", provider.cancelCount)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM users WHERE id='owner-delete'"); got != 0 {
		t.Fatalf("deleted user count = %d, want 0", got)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_deliveries"); got != 0 {
		t.Fatalf("cascaded delivery count = %d, want 0", got)
	}
}

func TestSchedulerDuplicateTicksCatchUpAndExceptions(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-scheduler")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-scheduler")

	dueNow := timestamp.From(clock.now)
	current := createScheduledRule(t, anchor, "owner-scheduler", "Current")
	if err := repo.UpdateRuleNextDue(context.Background(), "owner-scheduler", current.ID, &dueNow, dueNow); err != nil {
		t.Fatalf("set current due instant: %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() first error = %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() duplicate error = %v", err)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_occurrences WHERE rule_id='"+current.ID+"'"); got != 1 {
		t.Fatalf("duplicate scheduler occurrence count = %d, want 1", got)
	}

	late := createScheduledRule(t, anchor, "owner-scheduler", "Late")
	lateDue := timestamp.From(clock.now.Add(-10 * time.Minute))
	if err := repo.UpdateRuleNextDue(context.Background(), "owner-scheduler", late.ID, &lateDue, dueNow); err != nil {
		t.Fatalf("set late due instant: %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() late error = %v", err)
	}
	var lateState string
	if err := database.Get(&lateState, "SELECT state FROM notification_occurrences WHERE rule_id=$1", late.ID); err != nil {
		t.Fatalf("read late occurrence: %v", err)
	}
	if lateState != string(model.OccurrenceMissed) {
		t.Fatalf("late occurrence state = %s, want missed", lateState)
	}

	excepted := createScheduledRule(t, anchor, "owner-scheduler", "Excepted")
	if err := repo.UpdateRuleNextDue(context.Background(), "owner-scheduler", excepted.ID, &dueNow, dueNow); err != nil {
		t.Fatalf("set excepted due instant: %v", err)
	}
	if err := repo.ReplaceRuleExceptions(context.Background(), "owner-scheduler", excepted.ID,
		[]string{clock.now.Format(time.DateOnly)}, dueNow); err != nil {
		t.Fatalf("save exception: %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() exception error = %v", err)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notification_occurrences WHERE rule_id='"+excepted.ID+"'"); got != 0 {
		t.Fatalf("excepted occurrence count = %d, want 0", got)
	}
}

func TestDispatcherAmbiguousTimeoutAndInvalidCredentials(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-retry")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{5}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{sendErr: pushover.ErrTemporary}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-retry")
	rule := createAPIRule(t, anchor, "owner-retry", model.ResponseAcknowledge)
	if _, _, err := anchor.Trigger(context.Background(), "owner-retry", rule.ID, service.TriggerInput{
		IdempotencyKey: "ambiguous-timeout", Title: "Retry", Message: "Retry safely.",
	}); err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("temporary RunDispatcher() error = %v", err)
	}
	clock.now = clock.now.Add(5 * time.Second)
	provider.sendErr = nil
	provider.sendResult = pushover.SendResult{RequestID: "request-retry"}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("retry RunDispatcher() error = %v", err)
	}
	if provider.sendCount != 2 {
		t.Fatalf("at-least-once send count = %d, want 2", provider.sendCount)
	}

	if _, _, err := anchor.Trigger(context.Background(), "owner-retry", rule.ID, service.TriggerInput{
		IdempotencyKey: "invalid-credentials", Title: "Credentials", Message: "Suspend delivery.",
	}); err != nil {
		t.Fatalf("second Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("second RunSweeper() error = %v", err)
	}
	provider.sendErr = pushover.ErrInvalidCredentials
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("invalid-credentials RunDispatcher() error = %v", err)
	}
	settings, err := repo.Settings(context.Background(), "owner-retry")
	if err != nil || settings.ConnectionHealth != model.ConnectionUnhealthy {
		t.Fatalf("connection health = %v/%v, want unhealthy/nil", settings.ConnectionHealth, err)
	}
	clock.now = clock.now.Add(time.Minute)
	provider.sendErr = nil
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("suspended RunDispatcher() error = %v", err)
	}
	if provider.sendCount != 3 {
		t.Fatalf("unhealthy connection sent again: count = %d, want 3", provider.sendCount)
	}

	configureAnchorOwner(t, anchor, "owner-retry")
	clock.now = clock.now.Add(time.Minute)
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("credential-replacement RunDispatcher() error = %v", err)
	}
	if provider.sendCount != 4 {
		t.Fatalf("delivery did not resume after credential replacement: count = %d, want 4", provider.sendCount)
	}
}

func (c *mutableClock) Now() time.Time { return c.now }

type fakePushoverProvider struct {
	sendResult    pushover.SendResult
	sendErr       error
	receiptResult pushover.ReceiptResult
	lastRequest   pushover.SendRequest
	sendCount     int
	cancelCount   int
}

func (p *fakePushoverProvider) Send(_ context.Context, request pushover.SendRequest) (pushover.SendResult, error) {
	p.lastRequest = request
	p.sendCount++

	return p.sendResult, p.sendErr
}

func (p *fakePushoverProvider) Receipt(_ context.Context, _, _ string) (pushover.ReceiptResult, error) {
	return p.receiptResult, nil
}

func (p *fakePushoverProvider) Cancel(_ context.Context, _, _ string) error {
	p.cancelCount++

	return nil
}

func TestAnchorWorkersCompleteLifecycleAndReceiptCancellation(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-a")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{7}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "request-1", Receipt: "receipt-1"},
	}
	anchor.SetPushoverProvider(provider)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")

	configureAnchorOwner(t, anchor, "owner-a")
	rule := createAPIRule(t, anchor, "owner-a", model.ResponseComplete)
	occurrence, replay, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, service.TriggerInput{
		IdempotencyKey: "worker-e2e-1", Title: "Hydrate", Message: "Drink water.",
	})
	if err != nil || replay {
		t.Fatalf("Trigger() replay/error = %v/%v", replay, err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}
	if provider.sendCount != 1 || provider.lastRequest.User == "" ||
		strings.Contains(provider.lastRequest.URL, provider.lastRequest.User) {
		t.Fatal("dispatcher did not submit one sanitized all-device request")
	}

	clock.now = clock.now.Add(5 * time.Minute)
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("second RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("second RunDispatcher() error = %v", err)
	}
	detailed, err := anchor.Occurrence(context.Background(), "owner-a", occurrence.ID)
	if err != nil {
		t.Fatalf("Occurrence(detail) error = %v", err)
	}
	if len(detailed.DeliveryAttempts) != 2 {
		t.Fatalf("delivery attempt count = %d, want 2", len(detailed.DeliveryAttempts))
	}
	for index, attempt := range detailed.DeliveryAttempts {
		wantCycle := index + 1
		if attempt.DeliveryCycle != wantCycle || attempt.AttemptNumber != 1 {
			t.Fatalf(
				"delivery attempt %d cycle/attempt = %d/%d, want %d/1",
				index,
				attempt.DeliveryCycle,
				attempt.AttemptNumber,
				wantCycle,
			)
		}
	}

	rawToken := responseTokenFromURL(t, provider.lastRequest.URL)
	if _, err := tokens.View(context.Background(), occurrence.PublicID, rawToken); err != nil {
		t.Fatalf("View() error = %v", err)
	}
	storedToken := ""
	if err := database.Get(&storedToken, "SELECT token_hash FROM occurrence_response_tokens LIMIT 1"); err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	if storedToken == rawToken || strings.Contains(storedToken, rawToken) {
		t.Fatal("response capability was stored in plaintext")
	}

	provider.receiptResult = pushover.ReceiptResult{Acknowledged: true}
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("RunReceiptReconciler() error = %v", err)
	}
	afterAck, err := repo.Occurrence(context.Background(), "owner-a", occurrence.ID)
	if err != nil {
		t.Fatalf("Occurrence() error = %v", err)
	}
	if afterAck.State != model.OccurrenceActive || afterAck.AcknowledgedAt == nil {
		t.Fatalf("provider acknowledgment state = %s/%v, want active/non-nil", afterAck.State, afterAck.AcknowledgedAt)
	}

	completed, err := tokens.Respond(context.Background(), occurrence.PublicID, rawToken, "complete", nil, nil)
	if err != nil || completed.State != model.OccurrenceCompleted {
		t.Fatalf("Respond(complete) = %s/%v", completed.State, err)
	}
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("receipt cancellation reconciliation error = %v", err)
	}
	if provider.cancelCount == 0 {
		t.Fatal("terminal occurrence did not cancel the provider receipt")
	}

	replayed, err := tokens.View(context.Background(), occurrence.PublicID, rawToken)
	if err != nil || replayed.State != model.OccurrenceCompleted {
		t.Fatalf("terminal replay = %s/%v", replayed.State, err)
	}
	if _, err := tokens.View(context.Background(), occurrence.PublicID, "wrong-owner-capability"); !errors.Is(err, service.ErrResponseTokenInvalid) {
		t.Fatalf("wrong capability error = %v", err)
	}

	expiring, _, err := anchor.Trigger(context.Background(), "owner-a", rule.ID, service.TriggerInput{
		IdempotencyKey: "worker-e2e-expiry", Title: "Expiry", Message: "Token expiry.",
	})
	if err != nil {
		t.Fatalf("expiry Trigger() error = %v", err)
	}
	expiringToken, err := tokens.Issue(context.Background(), expiring)
	if err != nil {
		t.Fatalf("Issue(expiring) error = %v", err)
	}
	if _, err := tokens.View(context.Background(), expiring.PublicID, rawToken); !errors.Is(err, service.ErrResponseTokenInvalid) {
		t.Fatalf("cross-occurrence capability error = %v, want invalid", err)
	}
	if _, err := database.Exec(`UPDATE occurrence_response_tokens SET expires_at=$1 WHERE occurrence_id=$2`,
		timestamp.From(clock.now.Add(-time.Second)), expiring.ID); err != nil {
		t.Fatalf("expire response token: %v", err)
	}
	if _, err := tokens.View(context.Background(), expiring.PublicID, expiringToken); !errors.Is(err, service.ErrResponseTokenExpired) {
		t.Fatalf("expired capability error = %v, want expired", err)
	}
}

func configureAnchorOwner(t *testing.T, anchor *service.AnchorService, userID string) {
	t.Helper()
	token, userKey := strings.Repeat("a", 30), strings.Repeat("b", 30)
	_, err := anchor.UpdateSettings(context.Background(), userID, service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
		DefaultRepeatSeconds: 60, DefaultCompletionGrace: 60,
		DefaultEscalationThreshold: 2, DefaultMaximumPrompts: 3,
		DefaultCatchUpGraceSeconds: 300,
	})
	if err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
}

func createAPIRule(t *testing.T, anchor *service.AnchorService, userID string, requirement model.ResponseRequirement) *model.NotificationRule {
	t.Helper()
	rule, err := anchor.CreateRule(context.Background(), userID, &model.NotificationRule{
		Name: "Worker E2E", State: model.RuleStateActive, TriggerSource: model.TriggerSourceAPI,
		ResponseRequirement: requirement, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyImportant, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 60, CompletionGraceSeconds: 60, EscalationThreshold: 2,
		MaximumPrompts: 3,
	})
	if err != nil {
		t.Fatalf("CreateRule() error = %v", err)
	}

	return rule
}

func createScheduledRule(t *testing.T, anchor *service.AnchorService, userID, name string) *model.NotificationRule {
	t.Helper()
	title, message := name, "Scheduled notification."
	rule, err := anchor.CreateRule(context.Background(), userID, &model.NotificationRule{
		Name: name, State: model.RuleStateActive, TriggerSource: model.TriggerSourceSchedule,
		ResponseRequirement: model.ResponseAcknowledge, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyImportant, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 60, CompletionGraceSeconds: 60, EscalationThreshold: 2,
		MaximumPrompts: 3, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01",
			Times: []string{"09:00"},
		},
	})
	if err != nil {
		t.Fatalf("CreateRule() error = %v", err)
	}

	return rule
}

func responseTokenFromURL(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse response URL: %v", err)
	}
	token := parsed.Fragment
	token = strings.TrimPrefix(token, "token=")
	if token == "" {
		t.Fatal("response URL has no fragment capability")
	}

	return token
}
