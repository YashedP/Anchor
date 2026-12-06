package repository_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/authtoken"
	"github.com/YashedP/Anchor/internal/identity"
	"github.com/YashedP/Anchor/internal/identity/store"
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
	automation := createEmergencyAutomation(t, anchor, "owner-delete", model.ResponseAcknowledge)
	if _, _, err := anchor.Trigger(context.Background(), "owner-delete", automation.ID, service.TriggerInput{
		IdempotencyKey: "delete-e2e",
	}); err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}

	emailService := email.NewDevEmailService("noreply@example.com", "Anchor")
	profiles := repository.NewProfileRepository(database)
	accounts := identity.NewService(
		store.NewAuthRepository(database),
		store.NewUserRepository(database),
		store.NewAuthIdentityRepository(database),
		store.NewSessionRepository(database),
		store.NewEmailAuthChallengeRepository(database),
		service.NewAccountHooks(profiles),
		emailService,
		newIntegrationAccessTokens(t),
		time.Hour,
		time.Hour,
	)
	userService := service.NewUserService(accounts, profiles, emailService, anchor)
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

func TestSweeperIsolatesOwnersWithoutDeliveryIntegration(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-unconfigured")
	seedUser(t, database, "owner-configured")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(
		repo,
		anchor,
		tokens,
		provider,
		clock,
		"https://anchor.example",
		"https://anchor-api.example",
	)
	configureAnchorOwner(t, anchor, "owner-unconfigured")
	configureAnchorOwner(t, anchor, "owner-configured")

	unconfiguredAutomation := createTestAutomation(
		t,
		anchor,
		"owner-unconfigured",
		model.ResponseAcknowledge,
	)
	unconfiguredNotification, _, err := anchor.Trigger(
		context.Background(),
		"owner-unconfigured",
		unconfiguredAutomation.ID,
		service.TriggerInput{IdempotencyKey: "unconfigured-worker"},
	)
	if err != nil {
		t.Fatalf("Trigger(unconfigured owner) error = %v", err)
	}
	configuredAutomation := createTestAutomation(
		t,
		anchor,
		"owner-configured",
		model.ResponseAcknowledge,
	)
	configuredNotification, _, err := anchor.Trigger(
		context.Background(),
		"owner-configured",
		configuredAutomation.ID,
		service.TriggerInput{IdempotencyKey: "configured-worker"},
	)
	if err != nil {
		t.Fatalf("Trigger(configured owner) error = %v", err)
	}
	if _, err := database.ExecContext(
		context.Background(),
		"DELETE FROM delivery_integrations WHERE user_id=$1",
		"owner-unconfigured",
	); err != nil {
		t.Fatalf("delete unconfigured owner integration: %v", err)
	}

	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}

	unconfiguredNotification, err = repo.Notification(
		context.Background(),
		"owner-unconfigured",
		unconfiguredNotification.ID,
	)
	if err != nil {
		t.Fatalf("reload unconfigured notification: %v", err)
	}
	if unconfiguredNotification.State != model.NotificationQueued ||
		unconfiguredNotification.PromptCount != 0 {
		t.Fatalf(
			"unconfigured notification = state %s prompts %d, want queued/0",
			unconfiguredNotification.State,
			unconfiguredNotification.PromptCount,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+
			unconfiguredNotification.ID+"'",
	); got != 0 {
		t.Fatalf("unconfigured delivery count = %d, want 0", got)
	}

	configuredNotification, err = repo.Notification(
		context.Background(),
		"owner-configured",
		configuredNotification.ID,
	)
	if err != nil {
		t.Fatalf("reload configured notification: %v", err)
	}
	if configuredNotification.State != model.NotificationActive ||
		configuredNotification.PromptCount != 1 {
		t.Fatalf(
			"configured notification = state %s prompts %d, want active/1",
			configuredNotification.State,
			configuredNotification.PromptCount,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+
			configuredNotification.ID+"'",
	); got != 1 {
		t.Fatalf("configured delivery count = %d, want 1", got)
	}
}

func TestSchedulerDuplicateTicksAndCatchUp(t *testing.T) {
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
	current := createScheduledAutomation(t, anchor, "Current")
	if err := repo.UpdateAutomationNextDue(context.Background(), "owner-scheduler", current.ID, &dueNow, dueNow); err != nil {
		t.Fatalf("set current due instant: %v", err)
	}
	secondWorkers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	startSchedulers := make(chan struct{})
	schedulerErrors := make(chan error, 2)
	var schedulerWaitGroup sync.WaitGroup
	for _, scheduler := range []*service.Workers{workers, secondWorkers} {
		schedulerWaitGroup.Add(1)
		go func() {
			defer schedulerWaitGroup.Done()
			<-startSchedulers
			schedulerErrors <- scheduler.RunScheduler(context.Background())
		}()
	}
	close(startSchedulers)
	schedulerWaitGroup.Wait()
	close(schedulerErrors)
	for schedulerErr := range schedulerErrors {
		if schedulerErr != nil {
			t.Fatalf("concurrent RunScheduler() error = %v", schedulerErr)
		}
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE automation_id='"+current.ID+"'"); got != 1 {
		t.Fatalf("duplicate scheduler notification count = %d, want 1", got)
	}
	var currentState string
	if err := database.Get(&currentState, "SELECT state FROM notifications WHERE automation_id=$1", current.ID); err != nil {
		t.Fatalf("read concurrent scheduler notification: %v", err)
	}
	if currentState != string(model.NotificationQueued) {
		t.Fatalf("concurrent scheduler notification state = %s, want queued", currentState)
	}

	late := createScheduledAutomation(t, anchor, "Late")
	lateDue := timestamp.From(clock.now.Add(-10 * time.Minute))
	if err := repo.UpdateAutomationNextDue(context.Background(), "owner-scheduler", late.ID, &lateDue, dueNow); err != nil {
		t.Fatalf("set late due instant: %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() late error = %v", err)
	}
	var lateState string
	if err := database.Get(&lateState, "SELECT state FROM notifications WHERE automation_id=$1", late.ID); err != nil {
		t.Fatalf("read late notification: %v", err)
	}
	if lateState != string(model.NotificationMissed) {
		t.Fatalf("late notification state = %s, want missed", lateState)
	}

	deadlineBound := createScheduledAutomation(t, anchor, "Deadline bound")
	deadlineSeconds := 60
	deadlineBound.DeadlineSeconds = &deadlineSeconds
	deadlineBound, err = anchor.UpdateAutomation(context.Background(), "owner-scheduler", deadlineBound)
	if err != nil {
		t.Fatalf("UpdateAutomation(deadline bound) error = %v", err)
	}
	deadlineDue := timestamp.From(clock.now.Add(-2 * time.Minute))
	if err := repo.UpdateAutomationNextDue(
		context.Background(),
		"owner-scheduler",
		deadlineBound.ID,
		&deadlineDue,
		dueNow,
	); err != nil {
		t.Fatalf("set deadline-bound due instant: %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler(deadline bound) error = %v", err)
	}
	deadlineNotification, err := repo.LatestNotificationForAutomation(
		context.Background(),
		"owner-scheduler",
		deadlineBound.ID,
		"",
	)
	if err != nil {
		t.Fatalf("load deadline-bound notification: %v", err)
	}
	wantDeadline := deadlineDue.Add(time.Minute)
	if deadlineNotification.DeadlineAt == nil || !deadlineNotification.DeadlineAt.Equal(wantDeadline.Time) {
		t.Fatalf("scheduled deadline = %v, want %s", deadlineNotification.DeadlineAt, wantDeadline)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(deadline bound) error = %v", err)
	}
	deadlineNotification, err = repo.Notification(
		context.Background(),
		"owner-scheduler",
		deadlineNotification.ID,
	)
	if err != nil {
		t.Fatalf("reload deadline-bound notification: %v", err)
	}
	if deadlineNotification.State != model.NotificationMissed {
		t.Fatalf("deadline-bound notification state = %s, want missed", deadlineNotification.State)
	}

	additional := createScheduledAutomation(t, anchor, "Additional")
	if err := repo.UpdateAutomationNextDue(context.Background(), "owner-scheduler", additional.ID, &dueNow, dueNow); err != nil {
		t.Fatalf("set additional due instant: %v", err)
	}
	if err := workers.RunScheduler(context.Background()); err != nil {
		t.Fatalf("RunScheduler() additional due error = %v", err)
	}
	if got := mustCount(t, database, "SELECT COUNT(*) FROM notifications WHERE automation_id='"+additional.ID+"'"); got != 1 {
		t.Fatalf("additional scheduled notification count = %d, want 1", got)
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
	automation := createTestAutomation(t, anchor, "owner-retry", model.ResponseAcknowledge)
	notification, _, err := anchor.Trigger(context.Background(), "owner-retry", automation.ID, service.TriggerInput{
		IdempotencyKey: "ambiguous-timeout",
	})
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("temporary RunDispatcher() error = %v", err)
	}
	retrying, err := repo.Notification(context.Background(), "owner-retry", notification.ID)
	if err != nil {
		t.Fatalf("Notification(retrying) error = %v", err)
	}
	if retrying.NextDeliveryAttemptAt == nil ||
		!retrying.NextDeliveryAttemptAt.Equal(clock.now.Add(5*time.Second)) ||
		retrying.DeliveryRetryExpiresAt == nil ||
		!retrying.DeliveryRetryExpiresAt.Equal(notification.CreatedAt.Add(24*time.Hour).Time) ||
		retrying.LastDeliveryErrorCode == nil ||
		*retrying.LastDeliveryErrorCode != "provider_temporary" {
		t.Fatalf("retry metadata = %#v", retrying)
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
	accepted, err := repo.Notification(context.Background(), "owner-retry", notification.ID)
	if err != nil {
		t.Fatalf("Notification(accepted) error = %v", err)
	}
	wantNextPrompt := timestamp.From(clock.now.Add(time.Minute))
	if accepted.NextPromptAt == nil || !accepted.NextPromptAt.Equal(wantNextPrompt.Time) {
		t.Fatalf("next prompt after acceptance = %v, want %s", accepted.NextPromptAt, wantNextPrompt)
	}
	if accepted.NextDeliveryAttemptAt != nil || accepted.DeliveryRetryExpiresAt != nil ||
		accepted.LastDeliveryErrorCode != nil {
		t.Fatalf("accepted retry metadata = %#v, want cleared computed fields", accepted)
	}

	if _, _, err := anchor.Trigger(context.Background(), "owner-retry", automation.ID, service.TriggerInput{
		IdempotencyKey: "invalid-credentials",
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

func TestDispatcherKeepsTemporaryProviderFailuresRetryableForRecoveryWindow(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-outage-recovery")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{6}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{sendErr: pushover.ErrTemporary}
	anchor.SetPushoverProvider(provider)
	workers := service.NewWorkers(
		repo,
		anchor,
		service.NewResponseTokenService(repo, anchor, clock),
		provider,
		clock,
		"https://anchor.example",
		"https://anchor-api.example",
	)
	configureAnchorOwner(t, anchor, "owner-outage-recovery")
	automation := createTestAutomation(t, anchor, "owner-outage-recovery", model.ResponseAcknowledge)
	notification, _, err := anchor.Trigger(
		context.Background(),
		"owner-outage-recovery",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "extended-provider-outage"},
	)
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}

	retryBases := []time.Duration{
		5 * time.Second,
		30 * time.Second,
		2 * time.Minute,
		5 * time.Minute,
		15 * time.Minute,
		30 * time.Minute,
		time.Hour,
	}
	var retrying *model.Notification
	for attempt, base := range retryBases {
		if err := workers.RunDispatcher(context.Background()); err != nil {
			t.Fatalf("RunDispatcher() attempt %d error = %v", attempt+1, err)
		}
		retrying, err = repo.Notification(context.Background(), "owner-outage-recovery", notification.ID)
		if err != nil {
			t.Fatalf("Notification(retrying attempt %d) error = %v", attempt+1, err)
		}
		if retrying.NextDeliveryAttemptAt == nil {
			t.Fatalf("next delivery attempt is missing after temporary failure %d", attempt+1)
		}
		delay := retrying.NextDeliveryAttemptAt.Sub(clock.now)
		maximumDelay := base
		if attempt >= 4 {
			maximumDelay += base / 10
		}
		if delay < base || delay > maximumDelay {
			t.Fatalf("retry delay %d = %s, want [%s,%s]", attempt+1, delay, base, maximumDelay)
		}
		clock.now = retrying.NextDeliveryAttemptAt.Time
	}
	if retrying.State != model.NotificationActive || retrying.LastDeliveryErrorCode == nil {
		t.Fatalf("state during temporary recovery = %s/%v, want active retry", retrying.State, retrying.LastDeliveryErrorCode)
	}

	clock.now = notification.CreatedAt.Add(24 * time.Hour).Time
	sendCount := provider.sendCount
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(recovery exhausted) error = %v", err)
	}
	exhausted, err := repo.Notification(context.Background(), "owner-outage-recovery", notification.ID)
	if err != nil {
		t.Fatalf("Notification(exhausted) error = %v", err)
	}
	if exhausted.State != model.NotificationDeliveryFailed {
		t.Fatalf("state after recovery window = %s, want delivery_failed", exhausted.State)
	}
	if exhausted.LastDeliveryErrorCode == nil ||
		*exhausted.LastDeliveryErrorCode != "provider_temporary_exhausted" {
		t.Fatalf("recovery exhaustion code = %v, want provider_temporary_exhausted", exhausted.LastDeliveryErrorCode)
	}
	if provider.sendCount != sendCount {
		t.Fatalf("provider sends after recovery window = %d, want %d", provider.sendCount, sendCount)
	}
}

func (c *mutableClock) Now() time.Time { return c.now }

type fakePushoverProvider struct {
	sendResult    pushover.SendResult
	sendErr       error
	receiptResult pushover.ReceiptResult
	receiptErr    error
	lastRequest   pushover.SendRequest
	sendCount     int
	cancelCount   int
	cancelErr     error
}

func (p *fakePushoverProvider) Send(_ context.Context, request pushover.SendRequest) (pushover.SendResult, error) {
	p.lastRequest = request
	p.sendCount++

	return p.sendResult, p.sendErr
}

func (p *fakePushoverProvider) Receipt(_ context.Context, _, _ string) (pushover.ReceiptResult, error) {
	return p.receiptResult, p.receiptErr
}

func (p *fakePushoverProvider) Cancel(_ context.Context, _, _ string) error {
	p.cancelCount++

	return p.cancelErr
}

func TestAnchorWorkersInformPriorityLifecycle(t *testing.T) {
	tests := []struct {
		name         string
		urgency      model.Urgency
		wantPriority int
		wantSound    string
		wantReceipt  bool
	}{
		{name: "routine", urgency: model.UrgencyRoutine, wantPriority: 0},
		{name: "important", urgency: model.UrgencyImportant, wantPriority: 1},
		{name: "emergency", urgency: model.UrgencyEmergency, wantPriority: 2, wantSound: "persistent", wantReceipt: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := newRepositoryTestDB(t)
			userID := "owner-" + test.name
			seedUser(t, database, userID)
			repo := repository.NewAnchorRepository(database)
			clock := &mutableClock{now: repositoryTestNow()}
			cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
			if err != nil {
				t.Fatalf("NewCredentialCipher() error = %v", err)
			}
			anchor := service.NewAnchorService(repo, cipher, clock)
			provider := &fakePushoverProvider{
				sendResult: pushover.SendResult{RequestID: "request-" + test.name, Receipt: "receipt-" + test.name},
			}
			anchor.SetPushoverProvider(provider)
			workers := service.NewWorkers(
				repo,
				anchor,
				service.NewResponseTokenService(repo, anchor, clock),
				provider,
				clock,
				"https://anchor.example",
				"https://anchor-api.example",
			)
			configureAnchorOwner(t, anchor, userID)
			automation := createUrgencyAutomation(t, anchor, userID, model.ResponseInform, test.urgency)
			notification, _, err := anchor.Trigger(context.Background(), userID, automation.ID, service.TriggerInput{
				IdempotencyKey: "priority-" + test.name,
			})
			if err != nil {
				t.Fatalf("Trigger() error = %v", err)
			}
			if err := workers.RunSweeper(context.Background()); err != nil {
				t.Fatalf("RunSweeper() error = %v", err)
			}
			if err := workers.RunDispatcher(context.Background()); err != nil {
				t.Fatalf("RunDispatcher() error = %v", err)
			}

			if provider.lastRequest.Priority != test.wantPriority || provider.lastRequest.Sound != test.wantSound {
				t.Fatalf("provider priority/sound = %d/%q, want %d/%q",
					provider.lastRequest.Priority, provider.lastRequest.Sound, test.wantPriority, test.wantSound)
			}
			if test.urgency == model.UrgencyEmergency {
				if provider.lastRequest.Retry != 60 || provider.lastRequest.Expire != 1800 ||
					provider.lastRequest.CallbackURL == "" {
					t.Fatalf("emergency retry/expire/callback = %d/%d/%q",
						provider.lastRequest.Retry, provider.lastRequest.Expire, provider.lastRequest.CallbackURL)
				}
			}

			storedNotification, err := repo.Notification(context.Background(), userID, notification.ID)
			if err != nil {
				t.Fatalf("Notification() error = %v", err)
			}
			if storedNotification.State != model.NotificationSent {
				t.Fatalf("notification state = %s, want sent", storedNotification.State)
			}
			deliveryID := ""
			if err := database.Get(&deliveryID,
				"SELECT id FROM notification_deliveries WHERE notification_id=$1", notification.ID); err != nil {
				t.Fatalf("read delivery ID: %v", err)
			}
			delivery, err := repo.Delivery(context.Background(), deliveryID)
			if err != nil {
				t.Fatalf("Delivery() error = %v", err)
			}
			if got := delivery.ProviderReceipt != nil; got != test.wantReceipt {
				t.Fatalf("provider receipt present = %t, want %t", got, test.wantReceipt)
			}
			if test.wantReceipt && delivery.State != model.DeliveryAccepted {
				t.Fatalf("emergency delivery state = %s, want accepted", delivery.State)
			}
			if !test.wantReceipt && delivery.State != model.DeliveryCanceled {
				t.Fatalf("one-shot delivery state = %s, want canceled", delivery.State)
			}

			if test.urgency == model.UrgencyEmergency {
				provider.receiptResult = pushover.ReceiptResult{Acknowledged: true}
				if err := workers.RunReceiptReconciler(context.Background()); err != nil {
					t.Fatalf("RunReceiptReconciler() error = %v", err)
				}
				afterAck, err := repo.Notification(context.Background(), userID, notification.ID)
				if err != nil {
					t.Fatalf("Notification(after acknowledgment) error = %v", err)
				}
				if afterAck.State != model.NotificationSent {
					t.Fatalf("Emergency Inform state after acknowledgment = %s, want sent", afterAck.State)
				}
				acknowledgedDelivery, err := repo.Delivery(context.Background(), deliveryID)
				if err != nil {
					t.Fatalf("Delivery(after acknowledgment) error = %v", err)
				}
				if acknowledgedDelivery.AcknowledgedAt == nil || acknowledgedDelivery.ProviderReceipt != nil {
					t.Fatalf("acknowledged delivery receipt state = %#v", acknowledgedDelivery)
				}
				if provider.cancelCount != 0 {
					t.Fatalf("acknowledged Emergency Inform cancel count = %d, want 0", provider.cancelCount)
				}
			}

			clock.now = clock.now.Add(time.Hour)
			if err := workers.RunSweeper(context.Background()); err != nil {
				t.Fatalf("terminal RunSweeper() error = %v", err)
			}
			if provider.sendCount != 1 {
				t.Fatalf("Inform provider send count = %d, want 1", provider.sendCount)
			}
		})
	}
}

func TestAnchorWorkersEmergencyInformExpirationStopsReceiptTracking(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-expired-inform")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{5}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "request-expired", Receipt: "receipt-expired"},
	}
	anchor.SetPushoverProvider(provider)
	workers := service.NewWorkers(repo, anchor, service.NewResponseTokenService(repo, anchor, clock), provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-expired-inform")
	automation := createUrgencyAutomation(t, anchor, "owner-expired-inform", model.ResponseInform, model.UrgencyEmergency)
	notification, _, err := anchor.Trigger(context.Background(), "owner-expired-inform", automation.ID, service.TriggerInput{
		IdempotencyKey: "expired-inform",
	})
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}
	clock.now = clock.now.Add(30 * time.Minute)
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("RunReceiptReconciler() error = %v", err)
	}

	stored, err := repo.Notification(context.Background(), "owner-expired-inform", notification.ID)
	if err != nil {
		t.Fatalf("Notification() error = %v", err)
	}
	if stored.State != model.NotificationSent {
		t.Fatalf("expired Emergency Inform state = %s, want sent", stored.State)
	}
	active, err := repo.ActiveReceipts(context.Background(), timestamp.From(clock.now), 10)
	if err != nil {
		t.Fatalf("ActiveReceipts() error = %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("active receipts after expiry = %d, want 0", len(active))
	}
}

func TestAnchorWorkersImportantAcknowledgeRepeatsThroughAnchor(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-important-repeat")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{3}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{sendResult: pushover.SendResult{
		RequestID: "request-important", Receipt: "unexpected-non-emergency-receipt",
	}}
	anchor.SetPushoverProvider(provider)
	workers := service.NewWorkers(repo, anchor, service.NewResponseTokenService(repo, anchor, clock), provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-important-repeat")
	automation := createUrgencyAutomation(
		t, anchor, "owner-important-repeat", model.ResponseAcknowledge, model.UrgencyImportant,
	)
	if _, _, err := anchor.Trigger(context.Background(), "owner-important-repeat", automation.ID, service.TriggerInput{
		IdempotencyKey: "important-repeat",
	}); err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}

	for range 2 {
		if err := workers.RunSweeper(context.Background()); err != nil {
			t.Fatalf("RunSweeper() error = %v", err)
		}
		if err := workers.RunDispatcher(context.Background()); err != nil {
			t.Fatalf("RunDispatcher() error = %v", err)
		}
		clock.now = clock.now.Add(time.Minute)
	}
	if provider.sendCount != 2 {
		t.Fatalf("Important send count = %d, want 2", provider.sendCount)
	}
	if provider.lastRequest.Priority != 1 || provider.lastRequest.Retry != 0 ||
		provider.lastRequest.Expire != 0 || provider.lastRequest.CallbackURL != "" ||
		provider.lastRequest.Sound != "" {
		t.Fatalf("Important provider request = %+v", provider.lastRequest)
	}
	active, err := repo.ActiveReceipts(context.Background(), timestamp.From(clock.now), 10)
	if err != nil {
		t.Fatalf("ActiveReceipts() error = %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("Important active provider receipts = %d, want 0", len(active))
	}
}

func TestAnchorWorkersRetriesEmergencyResponseMissingReceipt(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-missing-receipt")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{2}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "ambiguous-request"},
		sendErr:    pushover.ErrMissingReceipt,
	}
	anchor.SetPushoverProvider(provider)
	workers := service.NewWorkers(repo, anchor, service.NewResponseTokenService(repo, anchor, clock), provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-missing-receipt")
	automation := createUrgencyAutomation(
		t, anchor, "owner-missing-receipt", model.ResponseInform, model.UrgencyEmergency,
	)
	notification, _, err := anchor.Trigger(context.Background(), "owner-missing-receipt", automation.ID, service.TriggerInput{
		IdempotencyKey: "missing-receipt",
	})
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}

	detailed, err := anchor.Notification(context.Background(), "owner-missing-receipt", notification.ID)
	if err != nil {
		t.Fatalf("Notification() error = %v", err)
	}
	if len(detailed.DeliveryAttempts) != 1 || detailed.DeliveryAttempts[0].SafeErrorCode == nil ||
		*detailed.DeliveryAttempts[0].SafeErrorCode != "provider_missing_receipt" {
		t.Fatalf("missing-receipt attempts = %#v", detailed.DeliveryAttempts)
	}

	provider.sendErr = nil
	provider.sendResult.Receipt = "recovered-receipt"
	clock.now = clock.now.Add(5 * time.Second)
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("retry RunDispatcher() error = %v", err)
	}
	recovered, err := repo.Notification(context.Background(), "owner-missing-receipt", notification.ID)
	if err != nil {
		t.Fatalf("Notification(after retry) error = %v", err)
	}
	if recovered.State != model.NotificationSent || provider.sendCount != 2 {
		t.Fatalf("recovered notification/send count = %s/%d, want sent/2", recovered.State, provider.sendCount)
	}
}

func TestAnchorWorkersRetriesTemporaryReceiptCancellation(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-cancel-retry")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{1}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "cancel-request", Receipt: "cancel-receipt"},
		cancelErr:  pushover.ErrTemporary,
	}
	anchor.SetPushoverProvider(provider)
	workers := service.NewWorkers(repo, anchor, service.NewResponseTokenService(repo, anchor, clock), provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-cancel-retry")
	automation := createUrgencyAutomation(
		t, anchor, "owner-cancel-retry", model.ResponseAcknowledge, model.UrgencyEmergency,
	)
	notification, _, err := anchor.Trigger(context.Background(), "owner-cancel-retry", automation.ID, service.TriggerInput{
		IdempotencyKey: "cancel-retry",
	})
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher() error = %v", err)
	}
	if _, err := anchor.Respond(
		context.Background(), "owner-cancel-retry", notification.ID, "skip", nil, nil,
	); err != nil {
		t.Fatalf("Respond(skip) error = %v", err)
	}
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("temporary cancellation reconciliation error = %v", err)
	}
	if provider.cancelCount != 1 {
		t.Fatalf("temporary cancel count = %d, want 1", provider.cancelCount)
	}

	provider.cancelErr = nil
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("successful cancellation reconciliation error = %v", err)
	}
	if provider.cancelCount != 2 {
		t.Fatalf("retried cancel count = %d, want 2", provider.cancelCount)
	}
	deliveryID := ""
	if err := database.Get(&deliveryID,
		"SELECT id FROM notification_deliveries WHERE notification_id=$1", notification.ID); err != nil {
		t.Fatalf("read delivery ID: %v", err)
	}
	delivery, err := repo.Delivery(context.Background(), deliveryID)
	if err != nil {
		t.Fatalf("Delivery() error = %v", err)
	}
	if delivery.ProviderReceipt != nil {
		t.Fatalf("provider receipt after cancellation = %q, want nil", *delivery.ProviderReceipt)
	}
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
	automation := createEmergencyAutomation(t, anchor, "owner-a", model.ResponseComplete)
	notification, replay, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, service.TriggerInput{
		IdempotencyKey: "worker-e2e-1",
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

	clock.now = clock.now.Add(30 * time.Minute)
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("second RunSweeper() error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("second RunDispatcher() error = %v", err)
	}
	detailed, err := anchor.Notification(context.Background(), "owner-a", notification.ID)
	if err != nil {
		t.Fatalf("Notification(detail) error = %v", err)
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
	if _, err := tokens.View(context.Background(), notification.PublicID, rawToken); err != nil {
		t.Fatalf("View() error = %v", err)
	}
	storedToken := ""
	if err := database.Get(&storedToken, "SELECT token_hash FROM notification_response_tokens LIMIT 1"); err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	if storedToken == rawToken || strings.Contains(storedToken, rawToken) {
		t.Fatal("response capability was stored in plaintext")
	}

	provider.receiptResult = pushover.ReceiptResult{Acknowledged: true}
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("RunReceiptReconciler() error = %v", err)
	}
	afterAck, err := repo.Notification(context.Background(), "owner-a", notification.ID)
	if err != nil {
		t.Fatalf("Notification() error = %v", err)
	}
	if afterAck.State != model.NotificationActive || afterAck.AcknowledgedAt == nil {
		t.Fatalf("provider acknowledgment state = %s/%v, want active/non-nil", afterAck.State, afterAck.AcknowledgedAt)
	}

	completed, err := tokens.Respond(context.Background(), notification.PublicID, rawToken, "complete", nil, nil)
	if err != nil || completed.State != model.NotificationCompleted {
		t.Fatalf("Respond(complete) = %s/%v", completed.State, err)
	}
	if err := workers.RunReceiptReconciler(context.Background()); err != nil {
		t.Fatalf("receipt cancellation reconciliation error = %v", err)
	}
	activeReceipts, err := repo.ActiveReceipts(context.Background(), timestamp.From(clock.now), 10)
	if err != nil {
		t.Fatalf("ActiveReceipts() error = %v", err)
	}
	if len(activeReceipts) != 0 {
		t.Fatalf("active receipts after completion = %d, want 0", len(activeReceipts))
	}

	if _, err := tokens.View(
		context.Background(),
		notification.PublicID,
		rawToken,
	); !errors.Is(err, service.ErrResponseTokenExpired) {
		t.Fatalf("terminal capability error = %v, want expired", err)
	}
	if _, err := tokens.View(context.Background(), notification.PublicID, "wrong-owner-capability"); !errors.Is(err, service.ErrResponseTokenInvalid) {
		t.Fatalf("wrong capability error = %v", err)
	}

	expiring, _, err := anchor.Trigger(context.Background(), "owner-a", automation.ID, service.TriggerInput{
		IdempotencyKey: "worker-e2e-expiry",
	})
	if err != nil {
		t.Fatalf("expiry Trigger() error = %v", err)
	}
	expiringToken, err := tokens.Issue(context.Background(), expiring)
	if err != nil {
		t.Fatalf("Issue(expiring) error = %v", err)
	}
	var capabilityExpiresAt timestamp.Time
	if err := database.Get(
		&capabilityExpiresAt,
		`SELECT expires_at FROM notification_response_tokens WHERE notification_id=$1`,
		expiring.ID,
	); err != nil {
		t.Fatalf("load response capability expiry: %v", err)
	}
	if want := clock.now.Add(7 * 24 * time.Hour); !capabilityExpiresAt.Equal(want) {
		t.Fatalf("response capability expires at %s, want %s", capabilityExpiresAt, want)
	}
	if _, err := tokens.View(context.Background(), expiring.PublicID, rawToken); !errors.Is(err, service.ErrResponseTokenInvalid) {
		t.Fatalf("cross-notification capability error = %v, want invalid", err)
	}
	if _, err := database.ExecContext(context.Background(), `UPDATE notification_response_tokens SET expires_at=$1 WHERE notification_id=$2`,
		timestamp.From(clock.now.Add(-time.Second)), expiring.ID); err != nil {
		t.Fatalf("expire response token: %v", err)
	}
	if _, err := tokens.View(context.Background(), expiring.PublicID, expiringToken); !errors.Is(err, service.ErrResponseTokenExpired) {
		t.Fatalf("expired capability error = %v, want expired", err)
	}
}

func TestResponseCapabilitiesRejectRevokedAndTerminalTokens(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-response-capability")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{3}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	configureAnchorOwner(t, anchor, "owner-response-capability")
	automation := createTestAutomation(
		t,
		anchor,
		"owner-response-capability",
		model.ResponseComplete,
	)

	revoked, _, err := anchor.Trigger(
		context.Background(),
		"owner-response-capability",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "response-capability-revoked"},
	)
	if err != nil {
		t.Fatalf("Trigger(revoked) error = %v", err)
	}
	revokedToken, err := tokens.Issue(context.Background(), revoked)
	if err != nil {
		t.Fatalf("Issue(revoked) error = %v", err)
	}
	if err := repo.RevokeResponseTokens(
		context.Background(),
		revoked.UserID,
		revoked.ID,
		timestamp.From(clock.now),
	); err != nil {
		t.Fatalf("RevokeResponseTokens() error = %v", err)
	}
	if _, err := tokens.View(
		context.Background(),
		revoked.PublicID,
		revokedToken,
	); !errors.Is(err, service.ErrResponseTokenExpired) {
		t.Fatalf("revoked capability error = %v, want expired", err)
	}

	terminal, _, err := anchor.Trigger(
		context.Background(),
		"owner-response-capability",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "response-capability-terminal"},
	)
	if err != nil {
		t.Fatalf("Trigger(terminal) error = %v", err)
	}
	terminalToken, err := tokens.Issue(context.Background(), terminal)
	if err != nil {
		t.Fatalf("Issue(terminal) error = %v", err)
	}
	if _, err := anchor.Respond(
		context.Background(),
		terminal.UserID,
		terminal.ID,
		"complete",
		nil,
		nil,
	); err != nil {
		t.Fatalf("Respond(terminal) error = %v", err)
	}
	if _, err := tokens.View(
		context.Background(),
		terminal.PublicID,
		terminalToken,
	); !errors.Is(err, service.ErrResponseTokenExpired) {
		t.Fatalf("terminal capability error = %v, want expired", err)
	}
}

type snoozeReplayEventMetadata struct {
	Cycle      int    `db:"cycle"`
	Position   int    `db:"position"`
	ReplayFlag int    `db:"replay_flag"`
	Urgency    string `db:"urgency"`
}

func assertSnoozeReplayEventMetadata(
	t *testing.T,
	database repositoryGetter,
	notificationID string,
	want snoozeReplayEventMetadata,
) {
	t.Helper()

	var got snoozeReplayEventMetadata
	if err := database.GetContext(
		context.Background(),
		&got,
		`SELECT
			CAST(json_extract(details,'$.attributes.delivery_cycle') AS INTEGER) AS cycle,
			CAST(json_extract(details,'$.attributes.escalation_position') AS INTEGER) AS position,
			CAST(json_extract(details,'$.attributes.snooze_replay') AS INTEGER) AS replay_flag,
			json_extract(details,'$.attributes.urgency') AS urgency
		FROM notification_events
		WHERE notification_id=$1 AND event_type='prompted'
		ORDER BY occurred_at DESC,id DESC LIMIT 1`,
		notificationID,
	); err != nil {
		t.Fatalf("load snoozed replay event metadata: %v", err)
	}
	if got != want {
		t.Fatalf("snoozed replay event metadata = %#v, want %#v", got, want)
	}
}

func TestSnoozeReplaysCurrentStageBeforeAutomaticEscalation(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-snooze-stage")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "request-snooze-stage"},
	}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-snooze-stage")
	automation := createTestAutomation(t, anchor, "owner-snooze-stage", model.ResponseAcknowledge)
	notification, _, err := anchor.Trigger(
		context.Background(),
		"owner-snooze-stage",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "snooze-stage"},
	)
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(initial) error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(initial) error = %v", err)
	}

	snoozedUntil := timestamp.From(clock.now.Add(15 * time.Minute))
	if _, err := anchor.Respond(
		context.Background(),
		notification.UserID,
		notification.ID,
		"snooze",
		&snoozedUntil,
		nil,
	); err != nil {
		t.Fatalf("Respond(snooze) error = %v", err)
	}
	if _, err := anchor.UpdateSettings(context.Background(), notification.UserID, service.SettingsUpdate{
		HomeTimezone: "UTC",
		QuietEnabled: true,
		QuietStart:   "00:00",
		QuietEnd:     "23:59",
	}); err != nil {
		t.Fatalf("UpdateSettings(quiet) error = %v", err)
	}

	clock.now = snoozedUntil.Time
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(replay) error = %v", err)
	}
	replayed, err := repo.Notification(context.Background(), notification.UserID, notification.ID)
	if err != nil {
		t.Fatalf("Notification(replayed) error = %v", err)
	}
	if replayed.PromptCount != 1 || replayed.CurrentUrgency != model.UrgencyRoutine {
		t.Fatalf(
			"replayed notification = prompts %d urgency %s, want 1/routine",
			replayed.PromptCount,
			replayed.CurrentUrgency,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+notification.ID+"'",
	); got != 2 {
		t.Fatalf("delivery count after replay = %d, want 2", got)
	}
	assertSnoozeReplayEventMetadata(t, database, notification.ID, snoozeReplayEventMetadata{
		Cycle:      2,
		Position:   1,
		ReplayFlag: 1,
		Urgency:    string(model.UrgencyRoutine),
	})
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(replay) error = %v", err)
	}

	if _, err := anchor.UpdateSettings(context.Background(), notification.UserID, service.SettingsUpdate{
		HomeTimezone: "UTC",
		QuietEnabled: false,
		QuietStart:   "22:00",
		QuietEnd:     "07:00",
	}); err != nil {
		t.Fatalf("UpdateSettings(delivery resumed) error = %v", err)
	}
	clock.now = clock.now.Add(time.Minute)
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(next escalation) error = %v", err)
	}
	escalated, err := repo.Notification(context.Background(), notification.UserID, notification.ID)
	if err != nil {
		t.Fatalf("Notification(escalated) error = %v", err)
	}
	if escalated.PromptCount != 2 || escalated.CurrentUrgency != model.UrgencyImportant {
		t.Fatalf(
			"escalated notification = prompts %d urgency %s, want 2/important",
			escalated.PromptCount,
			escalated.CurrentUrgency,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+notification.ID+"'",
	); got != 3 {
		t.Fatalf("delivery count after escalation = %d, want 3", got)
	}
}

func TestSnoozeBeforeFirstDeliveryStillStartsAtFirstEscalationStep(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-snooze-before-first")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{RequestID: "request-snooze-before-first"},
	}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-snooze-before-first")
	automation := createTestAutomation(
		t,
		anchor,
		"owner-snooze-before-first",
		model.ResponseAcknowledge,
	)
	windowStart, windowEnd := "13:00", "13:05"
	automation.DeliveryWindowStart = &windowStart
	automation.DeliveryWindowEnd = &windowEnd
	automation, err = anchor.UpdateAutomation(context.Background(), automation.UserID, automation)
	if err != nil {
		t.Fatalf("UpdateAutomation(delivery window) error = %v", err)
	}
	beforeFirst, _, err := anchor.Trigger(
		context.Background(),
		automation.UserID,
		automation.ID,
		service.TriggerInput{IdempotencyKey: "snooze-before-first"},
	)
	if err != nil {
		t.Fatalf("Trigger(before first delivery) error = %v", err)
	}
	firstSnoozedUntil := timestamp.From(clock.now.Add(15 * time.Minute))
	if _, err := anchor.Respond(
		context.Background(),
		beforeFirst.UserID,
		beforeFirst.ID,
		"snooze",
		&firstSnoozedUntil,
		nil,
	); err != nil {
		t.Fatalf("Respond(snooze before first delivery) error = %v", err)
	}
	clock.now = firstSnoozedUntil.Time
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(first delivery after snooze) error = %v", err)
	}
	firstDelivered, err := repo.Notification(
		context.Background(),
		beforeFirst.UserID,
		beforeFirst.ID,
	)
	if err != nil {
		t.Fatalf("Notification(first delivery after snooze) error = %v", err)
	}
	if firstDelivered.PromptCount != 1 ||
		firstDelivered.CurrentUrgency != model.UrgencyRoutine {
		t.Fatalf(
			"first delivery after snooze = prompts %d urgency %s, want 1/routine",
			firstDelivered.PromptCount,
			firstDelivered.CurrentUrgency,
		)
	}
	var firstCycle int
	if err := database.Get(
		&firstCycle,
		`SELECT cycle FROM notification_deliveries WHERE notification_id=$1`,
		beforeFirst.ID,
	); err != nil {
		t.Fatalf("load first delivery cycle after snooze: %v", err)
	}
	if firstCycle != 1 {
		t.Fatalf("first delivery cycle after snooze = %d, want 1", firstCycle)
	}
}

func TestFinalCompleteAcknowledgmentGetsOneGraceReplayThenRemainsActionable(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-final-complete")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{sendResult: pushover.SendResult{RequestID: "final-complete"}}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-final-complete")
	title, message := "Final Complete", "Complete after acknowledgement."
	automation, err := anchor.CreateAutomation(context.Background(), "owner-final-complete", &model.Automation{
		Name: "Final Complete", State: model.AutomationStateActive,
		ResponseRequirement:    model.ResponseComplete,
		InitialUrgency:         model.UrgencyImportant,
		MaximumUrgency:         model.UrgencyImportant,
		SkipEnabled:            true,
		SnoozeEnabled:          true,
		RepeatSeconds:          60,
		CompletionGraceSeconds: 60,
		MaximumPrompts:         1,
		Title:                  &title,
		Message:                &message,
		Schedule:               testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	notification, _, err := anchor.Trigger(
		context.Background(),
		"owner-final-complete",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "final-complete"},
	)
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(initial) error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(initial) error = %v", err)
	}
	if _, err := anchor.Respond(
		context.Background(), notification.UserID, notification.ID, "acknowledge", nil, nil,
	); err != nil {
		t.Fatalf("Respond(acknowledge) error = %v", err)
	}

	clock.now = clock.now.Add(time.Minute)
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(completion grace) error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(completion grace) error = %v", err)
	}
	clock.now = clock.now.Add(time.Minute)
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(exhaustion) error = %v", err)
	}

	exhausted, err := repo.Notification(context.Background(), notification.UserID, notification.ID)
	if err != nil {
		t.Fatalf("Notification(exhausted) error = %v", err)
	}
	if exhausted.State != model.NotificationActive || exhausted.PromptCount != 1 ||
		exhausted.NextPromptAt != nil || exhausted.AutomaticRemindersEndedAt == nil {
		t.Fatalf(
			"exhausted completion = state %s prompts %d next %v ended %v",
			exhausted.State,
			exhausted.PromptCount,
			exhausted.NextPromptAt,
			exhausted.AutomaticRemindersEndedAt,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+notification.ID+"'",
	); got != 2 {
		t.Fatalf("completion delivery count = %d, want 2", got)
	}
	completed, err := anchor.Respond(
		context.Background(), notification.UserID, notification.ID, "complete", nil, nil,
	)
	if err != nil {
		t.Fatalf("Respond(complete exhausted) error = %v", err)
	}
	if completed.State != model.NotificationCompleted {
		t.Fatalf("completed exhausted state = %s, want completed", completed.State)
	}
}

func TestFinalEmergencyStageSupportsRepeatedSnoozeReplaysThenRemainsActionable(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-final-snooze")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{
		sendResult: pushover.SendResult{
			RequestID: "request-final-snooze",
			Receipt:   "receipt-final-snooze",
		},
	}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	workers := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	configureAnchorOwner(t, anchor, "owner-final-snooze")
	title, message := "Final Emergency", "Snooze the final escalation stage."
	automation, err := anchor.CreateAutomation(context.Background(), "owner-final-snooze", &model.Automation{
		Name: "Final Emergency", State: model.AutomationStateActive,
		ResponseRequirement:    model.ResponseAcknowledge,
		InitialUrgency:         model.UrgencyEmergency,
		MaximumUrgency:         model.UrgencyEmergency,
		SkipEnabled:            true,
		SnoozeEnabled:          true,
		RepeatSeconds:          60,
		CompletionGraceSeconds: 60,
		MaximumPrompts:         1,
		Title:                  &title,
		Message:                &message,
		Schedule:               testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}
	notification, _, err := anchor.Trigger(
		context.Background(),
		"owner-final-snooze",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "final-snooze"},
	)
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(initial) error = %v", err)
	}
	if err := workers.RunDispatcher(context.Background()); err != nil {
		t.Fatalf("RunDispatcher(initial) error = %v", err)
	}

	for replay := 1; replay <= 2; replay++ {
		snoozedUntil := timestamp.From(clock.now.Add(10 * time.Minute))
		if _, err := anchor.Respond(
			context.Background(),
			notification.UserID,
			notification.ID,
			"snooze",
			&snoozedUntil,
			nil,
		); err != nil {
			t.Fatalf("Respond(snooze %d) error = %v", replay, err)
		}
		clock.now = snoozedUntil.Time
		if err := workers.RunSweeper(context.Background()); err != nil {
			t.Fatalf("RunSweeper(replay %d) error = %v", replay, err)
		}
		replayed, reloadErr := repo.Notification(
			context.Background(),
			notification.UserID,
			notification.ID,
		)
		if reloadErr != nil {
			t.Fatalf("Notification(replay %d) error = %v", replay, reloadErr)
		}
		if replayed.PromptCount != 1 || replayed.CurrentUrgency != model.UrgencyEmergency {
			t.Fatalf(
				"replay %d = prompts %d urgency %s, want 1/emergency",
				replay,
				replayed.PromptCount,
				replayed.CurrentUrgency,
			)
		}
		if err := workers.RunDispatcher(context.Background()); err != nil {
			t.Fatalf("RunDispatcher(replay %d) error = %v", replay, err)
		}
	}

	var latestDeliveryID string
	if err := database.Get(
		&latestDeliveryID,
		`SELECT id FROM notification_deliveries WHERE notification_id=$1 ORDER BY cycle DESC LIMIT 1`,
		notification.ID,
	); err != nil {
		t.Fatalf("load latest delivery: %v", err)
	}
	clock.now = clock.now.Add(30 * time.Minute)
	if err := repo.MarkReceiptExpired(
		context.Background(),
		latestDeliveryID,
		timestamp.From(clock.now),
	); err != nil {
		t.Fatalf("MarkReceiptExpired() error = %v", err)
	}
	if err := workers.RunSweeper(context.Background()); err != nil {
		t.Fatalf("RunSweeper(final expiration) error = %v", err)
	}
	exhausted, err := repo.Notification(context.Background(), notification.UserID, notification.ID)
	if err != nil {
		t.Fatalf("Notification(exhausted) error = %v", err)
	}
	if exhausted.State != model.NotificationActive || exhausted.PromptCount != 1 ||
		exhausted.NextPromptAt != nil || exhausted.AutomaticRemindersEndedAt == nil {
		t.Fatalf(
			"final notification = state %s prompts %d next %v ended %v, want active/1/nil/non-nil",
			exhausted.State,
			exhausted.PromptCount,
			exhausted.NextPromptAt,
			exhausted.AutomaticRemindersEndedAt,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+notification.ID+"'",
	); got != 3 {
		t.Fatalf("final delivery count = %d, want 3", got)
	}
	rawToken := responseTokenFromURL(t, provider.lastRequest.URL)
	if _, err := tokens.View(context.Background(), notification.PublicID, rawToken); err != nil {
		t.Fatalf("View(exhausted capability) error = %v", err)
	}
	completed, err := tokens.Respond(
		context.Background(),
		notification.PublicID,
		rawToken,
		"acknowledge",
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("Respond(acknowledge exhausted) error = %v", err)
	}
	if completed.State != model.NotificationAcknowledged {
		t.Fatalf("acknowledged exhausted state = %s, want acknowledged", completed.State)
	}
}

func TestConcurrentSweepersQueueOneDeliveryPerAutomaticAndSnoozedCycle(t *testing.T) {
	database := newRepositoryTestDB(t)
	seedUser(t, database, "owner-concurrent-sweeper")
	repo := repository.NewAnchorRepository(database)
	clock := &mutableClock{now: repositoryTestNow()}
	cipher, err := service.NewCredentialCipher(bytes.Repeat([]byte{4}, 32), 1)
	if err != nil {
		t.Fatalf("NewCredentialCipher() error = %v", err)
	}
	anchor := service.NewAnchorService(repo, cipher, clock)
	provider := &fakePushoverProvider{}
	tokens := service.NewResponseTokenService(repo, anchor, clock)
	configureAnchorOwner(t, anchor, "owner-concurrent-sweeper")
	automation := createTestAutomation(
		t,
		anchor,
		"owner-concurrent-sweeper",
		model.ResponseAcknowledge,
	)
	notification, _, err := anchor.Trigger(
		context.Background(),
		"owner-concurrent-sweeper",
		automation.ID,
		service.TriggerInput{IdempotencyKey: "concurrent-sweeper"},
	)
	if err != nil {
		t.Fatalf("Trigger() error = %v", err)
	}

	first := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	second := service.NewWorkers(repo, anchor, tokens, provider, clock,
		"https://anchor.example", "https://anchor-api.example")
	runConcurrentSweepers := func() {
		t.Helper()
		startSweepers := make(chan struct{})
		sweeperErrors := make(chan error, 2)
		var sweeperWaitGroup sync.WaitGroup
		for _, sweeper := range []*service.Workers{first, second} {
			sweeperWaitGroup.Add(1)
			go func() {
				defer sweeperWaitGroup.Done()
				<-startSweepers
				sweeperErrors <- sweeper.RunSweeper(context.Background())
			}()
		}
		close(startSweepers)
		sweeperWaitGroup.Wait()
		close(sweeperErrors)
		for sweeperErr := range sweeperErrors {
			if sweeperErr != nil {
				t.Fatalf("concurrent RunSweeper() error = %v", sweeperErr)
			}
		}
	}
	runConcurrentSweepers()

	stored, err := repo.Notification(context.Background(), "owner-concurrent-sweeper", notification.ID)
	if err != nil {
		t.Fatalf("Notification() error = %v", err)
	}
	if stored.PromptCount != 1 {
		t.Fatalf("prompt count = %d, want 1", stored.PromptCount)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+notification.ID+"'",
	); got != 1 {
		t.Fatalf("delivery count = %d, want 1", got)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_events WHERE notification_id='"+notification.ID+"' AND event_type='prompted'",
	); got != 1 {
		t.Fatalf("prompted event count = %d, want 1", got)
	}

	snoozedUntil := timestamp.From(clock.now.Add(15 * time.Minute))
	if _, err := anchor.Respond(
		context.Background(),
		notification.UserID,
		notification.ID,
		"snooze",
		&snoozedUntil,
		nil,
	); err != nil {
		t.Fatalf("Respond(snooze) error = %v", err)
	}
	clock.now = snoozedUntil.Time
	runConcurrentSweepers()

	stored, err = repo.Notification(context.Background(), notification.UserID, notification.ID)
	if err != nil {
		t.Fatalf("Notification(replayed) error = %v", err)
	}
	if stored.PromptCount != 1 || stored.CurrentUrgency != model.UrgencyRoutine {
		t.Fatalf(
			"replayed notification = prompts %d urgency %s, want 1/routine",
			stored.PromptCount,
			stored.CurrentUrgency,
		)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_deliveries WHERE notification_id='"+notification.ID+"'",
	); got != 2 {
		t.Fatalf("delivery count after replay = %d, want 2", got)
	}
	if got := mustCount(
		t,
		database,
		"SELECT COUNT(*) FROM notification_events WHERE notification_id='"+notification.ID+"' AND event_type='prompted'",
	); got != 2 {
		t.Fatalf("prompted event count after replay = %d, want 2", got)
	}
}

func configureAnchorOwner(t *testing.T, anchor *service.AnchorService, userID string) {
	t.Helper()
	token, userKey := strings.Repeat("a", 30), strings.Repeat("b", 30)
	_, err := anchor.UpdateSettings(context.Background(), userID, service.SettingsUpdate{
		HomeTimezone: "UTC", QuietEnabled: false, QuietStart: "22:00", QuietEnd: "07:00",
		PushoverApplicationToken: &token, PushoverUserKey: &userKey,
		DefaultRepeatSeconds:                intPointer(60),
		DefaultCompletionGrace:              intPointer(60),
		DefaultImportantEscalationThreshold: intPointer(2),
		DefaultEmergencyEscalationThreshold: intPointer(3),
		DefaultMaximumPrompts:               intPointer(3),
		DefaultCatchUpGraceSeconds:          intPointer(300),
	})
	if err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}
}

func createTestAutomation(t *testing.T, anchor *service.AnchorService, userID string, requirement model.ResponseRequirement) *model.Automation {
	t.Helper()
	title, message := "Worker notification", "Exercise the delivery lifecycle."
	automation, err := anchor.CreateAutomation(context.Background(), userID, &model.Automation{
		Name: "Worker E2E", State: model.AutomationStateActive, ResponseRequirement: requirement, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyImportant, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 60, CompletionGraceSeconds: 60,
		ImportantEscalationThreshold: intPointer(2),
		MaximumPrompts:               3, Title: &title, Message: &message, Schedule: testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}

	return automation
}

func createEmergencyAutomation(
	t *testing.T,
	anchor *service.AnchorService,
	userID string,
	requirement model.ResponseRequirement,
) *model.Automation {
	t.Helper()
	title, message := "Emergency notification", "Exercise emergency delivery."
	automation, err := anchor.CreateAutomation(context.Background(), userID, &model.Automation{
		Name: "Emergency Worker E2E", State: model.AutomationStateActive, ResponseRequirement: requirement, InitialUrgency: model.UrgencyEmergency,
		MaximumUrgency: model.UrgencyEmergency, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 60, CompletionGraceSeconds: 60,
		MaximumPrompts: 3, Title: &title, Message: &message, Schedule: testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation(emergency) error = %v", err)
	}

	return automation
}

func createUrgencyAutomation(
	t *testing.T,
	anchor *service.AnchorService,
	userID string,
	requirement model.ResponseRequirement,
	urgency model.Urgency,
) *model.Automation {
	t.Helper()
	title, message := "Priority notification", "Exercise priority delivery."
	automation, err := anchor.CreateAutomation(context.Background(), userID, &model.Automation{
		Name: "Priority Worker E2E", State: model.AutomationStateActive, ResponseRequirement: requirement, InitialUrgency: urgency, MaximumUrgency: urgency,
		SkipEnabled: true, SnoozeEnabled: true, RepeatSeconds: 60,
		CompletionGraceSeconds: 60, MaximumPrompts: 3,
		Title: &title, Message: &message, Schedule: testSchedule(),
	})
	if err != nil {
		t.Fatalf("CreateAutomation(%s) error = %v", urgency, err)
	}

	return automation
}

func createScheduledAutomation(t *testing.T, anchor *service.AnchorService, name string) *model.Automation {
	t.Helper()
	title, message := name, "Scheduled notification."
	automation, err := anchor.CreateAutomation(context.Background(), "owner-scheduler", &model.Automation{
		Name: name, State: model.AutomationStateActive, ResponseRequirement: model.ResponseAcknowledge, InitialUrgency: model.UrgencyRoutine,
		MaximumUrgency: model.UrgencyImportant, SkipEnabled: true, SnoozeEnabled: true,
		RepeatSeconds: 60, CompletionGraceSeconds: 60,
		ImportantEscalationThreshold: intPointer(2),
		MaximumPrompts:               3, Title: &title, Message: &message,
		Schedule: model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01",
			Times: []string{"09:00"},
		},
	})
	if err != nil {
		t.Fatalf("CreateAutomation() error = %v", err)
	}

	return automation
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

func newIntegrationAccessTokens(t *testing.T) *authtoken.Service {
	t.Helper()

	key, err := authtoken.GenerateKey(authtoken.AlgorithmMLDSA44)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}

	keys, err := authtoken.NewKeySet(key)
	if err != nil {
		t.Fatalf("NewKeySet() error = %v", err)
	}

	tokens, err := authtoken.NewService(keys, "https://anchor-api.example", 5*time.Minute)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}

	return tokens
}
