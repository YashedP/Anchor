package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

type PushoverProvider interface {
	Send(ctx context.Context, request pushover.SendRequest) (pushover.SendResult, error)
	Receipt(ctx context.Context, token, receipt string) (pushover.ReceiptResult, error)
	Cancel(ctx context.Context, token, receipt string) error
}

var ErrCallbackInvalid = errors.New("pushover callback is invalid")

type anchorWorkerRepository interface {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository
}

type Workers struct {
	repo        anchorWorkerRepository
	anchor      *AnchorService
	tokens      *ResponseTokenService
	provider    PushoverProvider
	clock       Clock
	frontendURL string
	backendURL  string
	workerID    string
	waitGroup   sync.WaitGroup
}

var errRetryAttemptOutsideRange = errors.New("retry attempt outside configured range")

func NewWorkers(
	repo anchorWorkerRepository,
	anchor *AnchorService,
	tokens *ResponseTokenService,
	provider PushoverProvider,
	clock Clock,
	frontendURL, backendURL string,
) *Workers {
	return &Workers{
		repo: repo, anchor: anchor, tokens: tokens, provider: provider, clock: clock,
		frontendURL: frontendURL, backendURL: backendURL, workerID: uuid.NewString(),
	}
}

func (w *Workers) Start(ctx context.Context) {
	w.startLoop(ctx, 30*time.Second, "scheduler", w.RunScheduler)
	w.startLoop(ctx, time.Second, "dispatcher", w.RunDispatcher)
	w.startLoop(ctx, 10*time.Second, "notification_sweeper", w.RunSweeper)
	w.startLoop(ctx, 30*time.Second, "receipt_reconciler", w.RunReceiptReconciler)
}

func (w *Workers) Wait() {
	w.waitGroup.Wait()
}

func (w *Workers) startLoop(ctx context.Context, interval time.Duration, name string, run func(context.Context) error) {
	w.waitGroup.Add(1)
	go func() {
		defer w.waitGroup.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("Anchor worker iteration failed", "worker", name, "error", err)
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (w *Workers) RunScheduler(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	automations, err := w.repo.DueAutomations(ctx, now, 100)
	if err != nil {
		return err
	}
	if len(automations) > 0 {
		oldestLag := time.Duration(0)
		if automations[0].NextDueAt != nil {
			oldestLag = max(0, now.Sub(automations[0].NextDueAt.Time))
		}
		slog.InfoContext(ctx, "Anchor scheduler due-automation summary",
			"due_automations", len(automations), "scheduler_lag_seconds", int(oldestLag.Seconds()))
	}

	for _, automation := range automations {
		if err := w.processDueAutomation(ctx, automation, now); err != nil {
			if errors.Is(err, ErrDeliveryIntegrationRequired) {
				slog.WarnContext(ctx, "Anchor scheduled delivery deferred because no integration is configured",
					"automation_id", automation.ID, "user_id", automation.UserID)
				continue
			}
			return err
		}
	}

	return nil
}

func (w *Workers) processDueAutomation(ctx context.Context, automation *model.Automation, now timestamp.Time) error {
	if automation.NextDueAt == nil || automation.Title == nil || automation.Message == nil {
		return nil
	}

	settings, err := w.repo.Settings(ctx, automation.UserID)
	if err != nil {
		return fmt.Errorf("scheduler load settings: %w", err)
	}

	due := *automation.NextDueAt
	input := TriggerInput{
		IdempotencyKey: "schedule:" + due.String(),
		Scheduled:      true,
		DueAt:          &due,
	}
	notification, _, triggerErr := w.anchor.Trigger(ctx, automation.UserID, automation.ID, input)
	if triggerErr != nil {
		return fmt.Errorf("scheduler create notification: %w", triggerErr)
	}
	catchUpDeadline := due.Add(time.Duration(settings.DefaultCatchUpGraceSeconds) * time.Second)
	if now.After(catchUpDeadline.Time) {
		if _, updateErr := w.repo.UpdateNotificationState(ctx, automation.UserID, notification.ID,
			[]model.NotificationState{model.NotificationQueued}, model.NotificationMissed, now, nil, nil); updateErr != nil {
			return fmt.Errorf("mark late scheduled notification missed: %w", updateErr)
		}
	}

	next, err := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, due.Time)
	if err != nil {
		return fmt.Errorf("compute next scheduled instant: %w", err)
	}

	var nextTimestamp *timestamp.Time
	if !next.IsZero() {
		nextTimestamp = timestamp.Ptr(next)
	}

	return w.repo.UpdateAutomationNextDue(ctx, automation.UserID, automation.ID, nextTimestamp, now)
}

func (w *Workers) RunSweeper(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	notifications, err := w.repo.SweepableNotifications(ctx, now, 100)
	if err != nil {
		return err
	}

	for _, notification := range notifications {
		if notification.DeadlineAt != nil && !notification.DeadlineAt.After(now.Time) ||
			notification.PromptCount >= notification.MaximumPrompts {
			if _, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
				[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
				model.NotificationMissed, now, nil, nil); err != nil {
				return err
			}
			if err := w.cleanupNotification(ctx, notification, now); err != nil {
				return err
			}
			continue
		}

		nextPromptNumber := notification.PromptCount + 1
		urgency := UrgencyForPrompt(notification, nextPromptNumber)

		settings, settingsErr := w.repo.Settings(ctx, notification.UserID)
		if settingsErr != nil {
			return settingsErr
		}
		policyNotification := *notification
		policyNotification.CurrentUrgency = urgency
		allowedAt, policyErr := NextAllowedDelivery(&policyNotification, settings, now.Time)
		if policyErr != nil {
			return policyErr
		}
		if allowedAt.IsZero() {
			if _, updateErr := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
				[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
				model.NotificationMissed, now, nil, nil); updateErr != nil {
				return updateErr
			}
			continue
		}
		if allowedAt.After(now.Time) {
			if deferErr := w.repo.DeferNotification(ctx, notification.UserID, notification.ID, timestamp.From(allowedAt), now); deferErr != nil {
				return deferErr
			}
			continue
		}

		integration, integrationErr := w.repo.DefaultDeliveryIntegration(ctx, notification.UserID, "pushover")
		if integrationErr != nil {
			if errors.Is(integrationErr, repository.ErrAnchorSettingsNotFound) {
				slog.WarnContext(ctx, "Anchor notification delivery deferred because no integration is configured",
					"automation_id", notification.AutomationID,
					"notification_id", notification.ID,
					"user_id", notification.UserID)
				continue
			}
			return integrationErr
		}
		delivery := newDelivery(notification, integration.ID, nextPromptNumber, urgency, now)
		nextPromptAt := now.Add(time.Duration(notification.RepeatSeconds) * time.Second)
		if urgency == model.UrgencyEmergency {
			nextPromptAt = now.Add(30 * time.Minute)
		}
		if _, err := w.repo.QueueDeliveryAndAdvancePrompt(
			ctx,
			delivery,
			notification.PromptCount,
			urgency,
			nextPromptAt,
			now,
		); errors.Is(err, repository.ErrNotificationConflict) {
			continue
		} else if err != nil {
			return err
		}
		slog.InfoContext(ctx, "Anchor delivery queued",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID, "cycle", delivery.Cycle, "urgency", urgency)
	}

	return nil
}

func newDelivery(notification *model.Notification, integrationID string, cycle int, urgency model.Urgency, now timestamp.Time) *model.NotificationDelivery {
	priority := 0
	var sound *string
	switch urgency {
	case model.UrgencyRoutine:
	case model.UrgencyImportant:
		priority = 1
	case model.UrgencyEmergency:
		priority = 2
		persistent := "persistent"
		sound = &persistent
	}

	publicID := uuid.NewString()
	callbackHash := sha256.Sum256([]byte(publicID))
	callbackCredentialHash := hex.EncodeToString(callbackHash[:])

	return &model.NotificationDelivery{
		ID: uuid.NewString(), PublicID: publicID, NotificationID: notification.ID,
		UserID: notification.UserID, IntegrationID: integrationID, Cycle: cycle, Provider: "pushover",
		Priority: priority, Sound: sound, State: model.DeliveryQueued,
		NextAttemptAt: now, CallbackCredentialHash: &callbackCredentialHash,
		CreatedAt: now, UpdatedAt: now,
	}
}

func (w *Workers) RunDispatcher(ctx context.Context) error {
	now := timestamp.From(w.clock.Now())
	delivery, err := w.repo.ClaimDelivery(ctx, w.workerID, now, now.Add(30*time.Second))
	if errors.Is(err, repository.ErrNotificationNotFound) || errors.Is(err, repository.ErrNotificationConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	notification, err := w.repo.Notification(ctx, delivery.UserID, delivery.NotificationID)
	if err != nil {
		return err
	}
	if notification.Terminal() {
		_, err := w.repo.CancelNotificationDeliveries(ctx, notification.UserID, notification.ID, now)
		return err
	}

	settings, err := w.repo.Settings(ctx, delivery.UserID)
	if err != nil {
		return err
	}
	if settings.ConnectionHealth == model.ConnectionUnhealthy {
		return w.repo.RetryDelivery(ctx, delivery.ID, now.Add(time.Minute), now)
	}

	token, userKey, err := w.anchor.PushoverCredentials(ctx, delivery.UserID)
	if err != nil {
		if errors.Is(err, ErrDeliveryIntegrationRequired) {
			slog.WarnContext(ctx, "Anchor queued delivery deferred because no integration is configured",
				"automation_id", notification.AutomationID,
				"notification_id", notification.ID,
				"delivery_id", delivery.ID,
				"user_id", delivery.UserID)
		}
		return w.repo.RetryDelivery(ctx, delivery.ID, now.Add(time.Minute), now)
	}

	responseToken, err := w.tokens.Issue(ctx, notification)
	if err != nil {
		return err
	}

	responseURL := w.frontendURL + "/respond/" + notification.PublicID + "#token=" + responseToken
	callbackURL := w.backendURL + "/webhooks/pushover/receipts/" + delivery.PublicID
	expire := 1800
	if notification.DeadlineAt != nil {
		remaining := int(notification.DeadlineAt.Sub(now.Time).Seconds())
		expire = min(expire, max(60, remaining))
	}
	sendRequest := buildPushoverSendRequest(
		delivery, notification, token, userKey, responseURL, callbackURL, expire,
	)
	result, sendErr := w.provider.Send(ctx, sendRequest)
	finished := timestamp.From(w.clock.Now())
	attemptNumber, countErr := w.repo.DeliveryAttemptCount(ctx, delivery.ID)
	if countErr != nil {
		return countErr
	}
	attemptNumber++

	attempt := &model.NotificationDeliveryAttempt{
		ID: uuid.NewString(), DeliveryID: delivery.ID, UserID: delivery.UserID,
		AttemptNumber: attemptNumber, StartedAt: now, FinishedAt: &finished,
	}
	if result.RequestID != "" {
		attempt.ProviderRequestID = &result.RequestID
	}

	if sendErr == nil {
		attempt.Outcome = "accepted"
		if err := w.repo.RecordAttempt(ctx, attempt); err != nil {
			return err
		}
		var requestID, receipt *string
		if result.RequestID != "" {
			requestID = &result.RequestID
		}
		if delivery.Priority == 2 && result.Receipt != "" {
			receipt = &result.Receipt
		}
		var expiresAt *timestamp.Time
		if delivery.Priority == 2 {
			expiresAt = timestamp.Ptr(finished.Add(time.Duration(expire) * time.Second).Time)
		}
		if err := w.repo.AcceptDelivery(ctx, delivery.ID, requestID, receipt, finished, expiresAt); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Anchor delivery accepted",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID, "cycle", delivery.Cycle)

		_ = w.repo.MarkConnectionHealth(ctx, delivery.UserID, model.ConnectionHealthy, finished)
		if notification.ResponseRequirement == model.ResponseInform {
			return w.finishInformDelivery(ctx, notification, delivery, receipt, finished)
		}

		return nil
	}

	attempt.Outcome = "failed"
	safeCode := deliveryFailureCode(sendErr)
	if errors.Is(sendErr, pushover.ErrInvalidCredentials) {
		_ = w.repo.MarkConnectionHealth(ctx, delivery.UserID, model.ConnectionUnhealthy, finished)
	}
	attempt.SafeErrorCode = &safeCode
	if err := w.repo.RecordAttempt(ctx, attempt); err != nil {
		return err
	}

	if errors.Is(sendErr, pushover.ErrInvalidCredentials) {
		slog.WarnContext(ctx, "Anchor delivery suspended for invalid credentials",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID, "safe_error", safeCode)
		return w.repo.RetryDelivery(ctx, delivery.ID, finished.Add(time.Minute), finished)
	}
	if errors.Is(sendErr, pushover.ErrInvalidContent) || attemptNumber >= 5 {
		if err := w.repo.FailDelivery(ctx, delivery.ID, finished); err != nil {
			return err
		}
		_, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
			[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
			model.NotificationDeliveryFailed, finished, nil, nil)
		slog.WarnContext(ctx, "Anchor delivery failed",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID, "attempt", attemptNumber, "safe_error", safeCode)
		return err
	}

	var retryDelay time.Duration
	switch attemptNumber {
	case 1:
		retryDelay = 5 * time.Second
	case 2:
		retryDelay = 30 * time.Second
	case 3:
		retryDelay = 2 * time.Minute
	case 4:
		retryDelay = 5 * time.Minute
	default:
		return errRetryAttemptOutsideRange
	}
	nextAttempt := finished.Add(retryDelay)
	slog.InfoContext(ctx, "Anchor delivery retry scheduled",
		"automation_id", notification.AutomationID, "notification_id", notification.ID,
		"delivery_id", delivery.ID, "attempt", attemptNumber,
		"next_attempt_at", nextAttempt.String(), "safe_error", safeCode)

	return w.repo.RetryDelivery(ctx, delivery.ID, nextAttempt, finished)
}

func buildPushoverSendRequest(
	delivery *model.NotificationDelivery,
	notification *model.Notification,
	token, userKey, responseURL, callbackURL string,
	expire int,
) pushover.SendRequest {
	sound := ""
	if delivery.Sound != nil {
		sound = *delivery.Sound
	}
	request := pushover.SendRequest{
		Token: token, User: userKey, Title: notification.Title, Message: notification.Message,
		URL: responseURL, URLTitle: "Respond in Anchor", Priority: delivery.Priority,
		Sound: sound,
	}
	if delivery.Priority == 2 {
		request.Retry = 60
		request.Expire = expire
		request.CallbackURL = callbackURL
	}

	return request
}

func (w *Workers) finishInformDelivery(
	ctx context.Context,
	notification *model.Notification,
	delivery *model.NotificationDelivery,
	receipt *string,
	finished timestamp.Time,
) error {
	if _, err := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
		[]model.NotificationState{model.NotificationActive, model.NotificationQueued},
		model.NotificationSent, finished, nil, nil); err != nil {
		return err
	}
	if delivery.Priority == 2 && receipt != nil {
		if err := w.repo.RevokeResponseTokens(ctx, notification.UserID, notification.ID, finished); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Anchor emergency receipt retained",
			"automation_id", notification.AutomationID, "notification_id", notification.ID,
			"delivery_id", delivery.ID)

		return nil
	}

	return w.cleanupNotification(ctx, notification, finished)
}

func deliveryFailureCode(err error) string {
	switch {
	case errors.Is(err, pushover.ErrInvalidCredentials):
		return "invalid_credentials"
	case errors.Is(err, pushover.ErrInvalidContent):
		return "invalid_content"
	case errors.Is(err, pushover.ErrMissingReceipt):
		return "provider_missing_receipt"
	default:
		return "provider_temporary"
	}
}

func (w *Workers) RunReceiptReconciler(ctx context.Context) error {
	canceled, err := w.repo.CanceledReceipts(ctx, 100)
	if err != nil {
		return err
	}
	for _, delivery := range canceled {
		if delivery.ProviderReceipt == nil {
			continue
		}
		token, _, credentialErr := w.anchor.PushoverCredentials(ctx, delivery.UserID)
		if credentialErr != nil {
			continue
		}
		if cancelErr := w.provider.Cancel(ctx, token, *delivery.ProviderReceipt); cancelErr != nil {
			if errors.Is(cancelErr, pushover.ErrTemporary) {
				continue
			}
			return cancelErr
		}
		if markErr := w.repo.MarkProviderCanceled(ctx, delivery.ID, timestamp.From(w.clock.Now())); markErr != nil {
			return markErr
		}
		slog.InfoContext(ctx, "Anchor emergency receipt canceled",
			"notification_id", delivery.NotificationID, "delivery_id", delivery.ID)
	}

	reconcileAt := timestamp.From(w.clock.Now())
	expired, err := w.repo.ExpiredReceipts(ctx, reconcileAt, 100)
	if err != nil {
		return err
	}
	for _, delivery := range expired {
		if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, reconcileAt); markErr != nil {
			return markErr
		}
		slog.InfoContext(ctx, "Anchor emergency receipt expired",
			"notification_id", delivery.NotificationID, "delivery_id", delivery.ID)
	}

	deliveries, err := w.repo.ActiveReceipts(ctx, reconcileAt, 100)
	if err != nil {
		return err
	}

	for _, delivery := range deliveries {
		if delivery.ProviderReceipt == nil {
			continue
		}
		token, _, credentialErr := w.anchor.PushoverCredentials(ctx, delivery.UserID)
		if credentialErr != nil {
			continue
		}

		result, receiptErr := w.provider.Receipt(ctx, token, *delivery.ProviderReceipt)
		if receiptErr != nil {
			if errors.Is(receiptErr, pushover.ErrTemporary) {
				continue
			}
			if errors.Is(receiptErr, pushover.ErrReceiptNotFound) {
				if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, timestamp.From(w.clock.Now())); markErr != nil {
					return markErr
				}
				slog.WarnContext(ctx, "Anchor emergency receipt no longer available",
					"notification_id", delivery.NotificationID, "delivery_id", delivery.ID,
					"safe_error", "provider_receipt_not_found")
				continue
			}
			return receiptErr
		}
		if !result.Acknowledged && !result.Expired {
			continue
		}

		now := timestamp.From(w.clock.Now())
		notification, notificationErr := w.repo.Notification(ctx, delivery.UserID, delivery.NotificationID)
		if notificationErr != nil {
			return notificationErr
		}
		if result.Acknowledged {
			if notification.ResponseRequirement == model.ResponseInform {
				if markErr := w.repo.MarkReceiptAcknowledged(ctx, delivery.ID, now); markErr != nil {
					return markErr
				}
				slog.InfoContext(ctx, "Anchor emergency receipt acknowledged",
					"notification_id", notification.ID, "delivery_id", delivery.ID)
				continue
			}
			terminal := notification.ResponseRequirement == model.ResponseAcknowledge
			next := now.Add(time.Duration(notification.CompletionGraceSeconds) * time.Second)
			updated, updateErr := w.repo.RecordProviderAcknowledgment(ctx, notification.UserID, notification.ID, terminal, now, next)
			if updateErr != nil {
				return updateErr
			}
			if markErr := w.repo.MarkReceiptAcknowledged(ctx, delivery.ID, now); markErr != nil {
				return markErr
			}
			slog.InfoContext(ctx, "Anchor emergency receipt acknowledged",
				"notification_id", notification.ID, "delivery_id", delivery.ID)
			if terminal {
				return w.cleanupNotification(ctx, updated, now)
			}
			if cancelErr := w.cancelNotificationReceipts(ctx, updated, now); cancelErr != nil {
				return cancelErr
			}
		}
		if result.Expired {
			if markErr := w.repo.MarkReceiptExpired(ctx, delivery.ID, now); markErr != nil {
				return markErr
			}
			slog.InfoContext(ctx, "Anchor emergency receipt expired",
				"notification_id", notification.ID, "delivery_id", delivery.ID)
		}
		if result.Expired && notification.PromptCount >= notification.MaximumPrompts &&
			notification.ResponseRequirement != model.ResponseInform {
			if _, updateErr := w.repo.UpdateNotificationState(ctx, notification.UserID, notification.ID,
				[]model.NotificationState{model.NotificationActive}, model.NotificationMissed, now, nil, nil); updateErr != nil {
				return updateErr
			}
		}
	}

	return nil
}

// ReconcileCallback verifies the unguessable callback credential before using
// the unsigned callback as a hint. Provider receipt state remains authoritative.
func (w *Workers) ReconcileCallback(ctx context.Context, publicID string) error {
	delivery, err := w.repo.DeliveryByPublicID(ctx, publicID)
	if err != nil || delivery.CallbackCredentialHash == nil {
		return ErrCallbackInvalid
	}
	sum := sha256.Sum256([]byte(publicID))
	candidate := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(candidate), []byte(*delivery.CallbackCredentialHash)) != 1 {
		slog.WarnContext(ctx, "Anchor callback verification failed", "delivery_id", delivery.ID)
		return ErrCallbackInvalid
	}
	slog.InfoContext(ctx, "Anchor callback verified", "delivery_id", delivery.ID)

	return w.RunReceiptReconciler(ctx)
}

func (w *Workers) cleanupNotification(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	if err := w.cancelNotificationReceipts(ctx, notification, now); err != nil {
		return err
	}
	_ = w.repo.RevokeResponseTokens(ctx, notification.UserID, notification.ID, now)

	return nil
}

func (w *Workers) cancelNotificationReceipts(ctx context.Context, notification *model.Notification, now timestamp.Time) error {
	receipts, err := w.repo.CancelNotificationDeliveries(ctx, notification.UserID, notification.ID, now)
	if err != nil {
		return err
	}
	if len(receipts) == 0 {
		return nil
	}

	token, _, err := w.anchor.PushoverCredentials(ctx, notification.UserID)
	if err != nil {
		return nil //nolint:nilerr // Local cancellation is durable; absent credentials only prevent best-effort remote cancellation.
	}
	confirmed := 0
	for _, receipt := range receipts {
		if cancelErr := w.provider.Cancel(ctx, token, receipt); cancelErr != nil &&
			!errors.Is(cancelErr, pushover.ErrTemporary) {
			slog.WarnContext(ctx, "Pushover receipt cancellation failed",
				"notification_id", notification.ID, "safe_error", "provider_cancel_failed")
		} else if cancelErr == nil {
			confirmed++
		}
	}
	if confirmed > 0 {
		slog.InfoContext(ctx, "Anchor emergency receipt cancellation accepted",
			"notification_id", notification.ID, "receipt_count", confirmed)
	}

	return nil
}

func DeliverySafeSummary(delivery *model.NotificationDelivery) string {
	return delivery.Provider + ":" + strconv.Itoa(delivery.Cycle) + ":" + string(delivery.State)
}
