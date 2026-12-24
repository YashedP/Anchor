package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

var (
	ErrAnchorSettingsRequired            = errors.New("anchor settings are required")
	ErrAutomationEnded                   = errors.New("automation schedule has ended")
	ErrAutomationInactive                = errors.New("automation is not active")
	ErrAutomationNotCompletionRequired   = errors.New("automation does not require completion")
	ErrAutomationOpenNotification        = errors.New("automation has an open notification")
	ErrAutomationUpcomingRunStarted      = errors.New("automation upcoming run has started")
	ErrAutomationCompleteNextUnavailable = errors.New("automation next run cannot be completed")
	ErrAutomationPreviewNoDelivery       = errors.New("automation preview has no reachable delivery")
	ErrAutomationPreviewNoRun            = errors.New("automation preview has no future scheduled run")
	ErrAutomationProviderCancel          = errors.New("automation provider cancellation failed")
	ErrActiveAutomationsRequireDelivery  = errors.New("active automations require a delivery integration")
	ErrDeliveryIntegrationRequired       = errors.New("delivery integration is required")
	ErrInvalidAutomation                 = errors.New("invalid automation")
	ErrInvalidNotification               = errors.New("invalid notification")
	ErrInvalidNotificationAction         = errors.New("invalid notification action")
	ErrSnoozeAfterDeadline               = errors.New("snooze time is not before deadline")
	ErrInvalidSnoozeTime                 = errors.New("invalid snooze time")
	errInvalidEscalationStages           = errors.New("invalid escalation stages")
	ErrPushoverUnavailable               = errors.New("Pushover provider is unavailable") //nolint:staticcheck // Pushover is a proper noun.
)

const (
	maxNotificationTitleCharacters      = 250
	maxNotificationMessageCharacters    = 1024
	defaultRepeatSeconds                = 5 * 60
	defaultCompletionGraceSeconds       = 5 * 60
	defaultImportantEscalationThreshold = 10
	defaultEmergencyEscalationThreshold = 20
	defaultMaximumPrompts               = 20
	defaultCatchUpGraceSeconds          = 15 * 60
)

type AnchorService struct {
	repo     anchorServiceRepository
	cipher   *CredentialCipher
	clock    Clock
	provider PushoverProvider
}

func (s *AnchorService) SetPushoverProvider(provider PushoverProvider) {
	s.provider = provider
}

type anchorServiceRepository interface {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository
}

func NewAnchorService(repo anchorServiceRepository, cipher *CredentialCipher, clock Clock) *AnchorService {
	return &AnchorService{repo: repo, cipher: cipher, clock: clock}
}

func (s *AnchorService) Settings(ctx context.Context, userID string) (*model.AnchorSettings, error) {
	settings, err := s.repo.Settings(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrAnchorSettingsNotFound) {
			return nil, ErrAnchorSettingsRequired
		}

		return nil, fmt.Errorf("get Anchor settings: %w", err)
	}

	return settings, nil
}

type SettingsUpdate struct {
	HomeTimezone                        string
	QuietEnabled                        bool
	QuietStart                          string
	QuietEnd                            string
	GlobalPauseUntil                    *timestamp.Time
	PushoverApplicationToken            *string
	PushoverUserKey                     *string
	ClearPushoverCredentials            bool
	DefaultRepeatSeconds                *int
	DefaultCompletionGrace              *int
	DefaultImportantEscalationThreshold *int
	DefaultEmergencyEscalationThreshold *int
	DefaultMaximumPrompts               *int
	DefaultCatchUpGraceSeconds          *int
}

func (s *AnchorService) UpdateSettings(ctx context.Context, userID string, input SettingsUpdate) (*model.AnchorSettings, error) {
	if _, err := time.LoadLocation(input.HomeTimezone); err != nil {
		return nil, fmt.Errorf("%w: invalid home_timezone", ErrInvalidAutomation)
	}

	if err := validateClockPair(input.QuietStart, input.QuietEnd); err != nil {
		return nil, err
	}

	now := timestamp.From(s.clock.Now())
	settings, err := s.repo.Settings(ctx, userID)
	var integration *model.DeliveryIntegration
	previousTimezone := ""
	if errors.Is(err, repository.ErrAnchorSettingsNotFound) {
		settings = &model.AnchorSettings{
			UserID:                              userID,
			ConnectionHealth:                    model.ConnectionUntested,
			DefaultRepeatSeconds:                defaultRepeatSeconds,
			DefaultCompletionGrace:              defaultCompletionGraceSeconds,
			DefaultImportantEscalationThreshold: defaultImportantEscalationThreshold,
			DefaultEmergencyEscalationThreshold: defaultEmergencyEscalationThreshold,
			DefaultMaximumPrompts:               defaultMaximumPrompts,
			DefaultCatchUpGraceSeconds:          defaultCatchUpGraceSeconds,
			CreatedAt:                           now,
		}
	} else if err != nil {
		return nil, fmt.Errorf("load settings for update: %w", err)
	} else {
		previousTimezone = settings.HomeTimezone
	}
	integration, integrationErr := s.repo.DefaultDeliveryIntegration(ctx, userID, "pushover")
	if integrationErr != nil && !errors.Is(integrationErr, repository.ErrAnchorSettingsNotFound) {
		return nil, fmt.Errorf("load Pushover integration: %w", integrationErr)
	}

	settings.HomeTimezone = input.HomeTimezone
	settings.QuietEnabled = input.QuietEnabled
	settings.QuietStart = input.QuietStart
	settings.QuietEnd = input.QuietEnd
	settings.GlobalPauseUntil = input.GlobalPauseUntil
	settings.UpdatedAt = now
	if err := applyDeliveryDefaultUpdate(settings, input); err != nil {
		return nil, err
	}

	integrationUpdate, err := s.prepareDeliveryIntegrationUpdate(
		ctx,
		userID,
		settings,
		integration,
		input,
		now,
	)
	if err != nil {
		return nil, err
	}

	updated, err := s.repo.UpsertSettingsAndIntegration(
		ctx, settings, integrationUpdate.integration, input.ClearPushoverCredentials,
	)
	if err != nil {
		return nil, fmt.Errorf("save Anchor settings: %w", err)
	}

	if previousTimezone != "" && previousTimezone != updated.HomeTimezone {
		if err := s.moveToTimezone(ctx, userID, updated.HomeTimezone, now); err != nil {
			return nil, err
		}
	}

	if updated.GlobalPauseUntil != nil && updated.GlobalPauseUntil.After(now.Time) {
		notificationIDs, suppressErr := s.repo.SuppressActiveForPause(ctx, userID, now)
		if suppressErr != nil {
			return nil, fmt.Errorf("apply global pause: %w", suppressErr)
		}
		for _, notificationID := range notificationIDs {
			if _, cancelErr := s.repo.CancelNotificationDeliveries(ctx, userID, notificationID, now); cancelErr != nil {
				return nil, fmt.Errorf("cancel paused notification deliveries: %w", cancelErr)
			}
		}
		if len(notificationIDs) > 0 {
			decision.Record(ctx, decision.New(vocabulary.NotificationSuppressed, "pause_started",
				decision.Int("count", len(notificationIDs)), decision.Time("paused_until", updated.GlobalPauseUntil.Time),
				decision.ID("first_notification_id", notificationIDs[0])))
			repository.NotificationsEnded(ctx, userID, notificationIDs, model.NotificationSuppressed, metrics.EndedGlobalPause)
		}
	}

	return updated, nil
}

// moveToTimezone computes every rule's next run again. The new zone is saved by
// then, so the choice is recorded also when a rule stops it half-way. Which zones is
// left out: they say where a person lives.
func (s *AnchorService) moveToTimezone(ctx context.Context, userID, timezone string, now timestamp.Time) error {
	automations, err := s.recomputeScheduledAutomations(ctx, userID, timezone, now)

	birthdays, expirations := 0, 0
	if err == nil {
		birthdays, err = s.recomputeBirthdayReminders(ctx, userID, timezone, now)
	}
	if err == nil {
		expirations, err = s.recomputeExpirationReminders(ctx, userID, timezone, now)
	}

	decision.Record(ctx, decision.New(vocabulary.PromptDeferred, "timezone_changed",
		decision.Int("count", automations+birthdays+expirations), decision.Int("automations", automations),
		decision.Int("birthdays", birthdays), decision.Int("expirations", expirations), decision.Bool("finished", err == nil)))

	return err
}

func valueOrCurrent(value *int, current int) int {
	if value == nil {
		return current
	}

	return *value
}

func applyDeliveryDefaultUpdate(settings *model.AnchorSettings, input SettingsUpdate) error {
	repeatSeconds := valueOrCurrent(input.DefaultRepeatSeconds, settings.DefaultRepeatSeconds)
	completionGrace := valueOrCurrent(input.DefaultCompletionGrace, settings.DefaultCompletionGrace)
	importantThreshold := valueOrCurrent(
		input.DefaultImportantEscalationThreshold,
		settings.DefaultImportantEscalationThreshold,
	)
	emergencyThreshold := valueOrCurrent(
		input.DefaultEmergencyEscalationThreshold,
		settings.DefaultEmergencyEscalationThreshold,
	)
	maximumPrompts := valueOrCurrent(input.DefaultMaximumPrompts, settings.DefaultMaximumPrompts)
	catchUpGraceSeconds := valueOrCurrent(
		input.DefaultCatchUpGraceSeconds,
		settings.DefaultCatchUpGraceSeconds,
	)
	if repeatSeconds < 60 || repeatSeconds > 86400 ||
		completionGrace < 60 || completionGrace > 86400 ||
		importantThreshold < 2 ||
		emergencyThreshold <= importantThreshold ||
		emergencyThreshold > 100 ||
		maximumPrompts < emergencyThreshold ||
		maximumPrompts > 100 ||
		catchUpGraceSeconds < 0 || catchUpGraceSeconds > 86400 {
		return fmt.Errorf("%w: invalid delivery defaults", ErrInvalidAutomation)
	}

	settings.DefaultRepeatSeconds = repeatSeconds
	settings.DefaultCompletionGrace = completionGrace
	settings.DefaultImportantEscalationThreshold = importantThreshold
	settings.DefaultEmergencyEscalationThreshold = emergencyThreshold
	settings.DefaultMaximumPrompts = maximumPrompts
	settings.DefaultCatchUpGraceSeconds = catchUpGraceSeconds

	return nil
}

type deliveryIntegrationUpdate struct {
	integration *model.DeliveryIntegration
}

func (s *AnchorService) prepareDeliveryIntegrationUpdate(
	ctx context.Context,
	userID string,
	settings *model.AnchorSettings,
	integration *model.DeliveryIntegration,
	input SettingsUpdate,
	now timestamp.Time,
) (deliveryIntegrationUpdate, error) {
	token, userKey, supplied, err := pushoverCredentialsFromUpdate(input)
	if err != nil {
		return deliveryIntegrationUpdate{}, err
	}
	if input.ClearPushoverCredentials && supplied {
		return deliveryIntegrationUpdate{}, fmt.Errorf(
			"%w: cannot save and clear Pushover credentials together",
			ErrInvalidAutomation,
		)
	}
	if input.ClearPushoverCredentials {
		hasActiveAutomations, activeErr := s.repo.HasActiveScheduledRules(ctx, userID)
		if activeErr != nil {
			return deliveryIntegrationUpdate{}, activeErr
		}
		if hasActiveAutomations {
			return deliveryIntegrationUpdate{}, ErrActiveAutomationsRequireDelivery
		}
	}
	if (input.ClearPushoverCredentials || supplied) && settings.HasPushoverCredentials {
		notifications, receipts, err := s.cancelOwnerReceiptsForCredentialChange(ctx, userID, now)
		if err != nil {
			return deliveryIntegrationUpdate{}, err
		}
		if receipts > 0 {
			decision.Record(ctx, decision.New(vocabulary.GaveUp, "credentials_changed",
				decision.Int("receipts_canceled", receipts), decision.Int("notifications", notifications),
				decision.Bool("cleared", input.ClearPushoverCredentials)))
		}
	}
	if input.ClearPushoverCredentials {
		canceled, err := s.repo.CancelActiveNotifications(ctx, userID, now)
		if err != nil {
			return deliveryIntegrationUpdate{}, err
		}
		if len(canceled) > 0 {
			decision.Record(ctx, decision.New(vocabulary.GaveUp, "credentials_cleared",
				decision.Int("count", len(canceled)), decision.ID("first_notification_id", canceled[0])))
			repository.NotificationsEnded(ctx, userID, canceled, model.NotificationCanceled, metrics.EndedCredentialsCleared)
		}
		settings.ConnectionHealth = model.ConnectionUntested
		settings.ConnectionLastTestedAt = nil
		return deliveryIntegrationUpdate{}, nil
	}
	if !supplied {
		return deliveryIntegrationUpdate{integration: integration}, nil
	}

	updated, err := s.encryptDeliveryIntegration(userID, integration, token, userKey, now)
	if err != nil {
		return deliveryIntegrationUpdate{}, err
	}
	settings.ConnectionHealth = model.ConnectionUntested
	settings.ConnectionLastTestedAt = nil

	return deliveryIntegrationUpdate{integration: updated}, nil
}

func pushoverCredentialsFromUpdate(input SettingsUpdate) (string, string, bool, error) {
	if (input.PushoverApplicationToken == nil) != (input.PushoverUserKey == nil) {
		return "", "", false, fmt.Errorf(
			"%w: both Pushover credentials are required",
			ErrInvalidAutomation,
		)
	}
	if input.PushoverApplicationToken == nil {
		return "", "", false, nil
	}

	token := strings.TrimSpace(*input.PushoverApplicationToken)
	userKey := strings.TrimSpace(*input.PushoverUserKey)
	if !validPushoverCredential(token) || !validPushoverCredential(userKey) {
		return "", "", false, fmt.Errorf(
			"%w: invalid Pushover credential format",
			ErrInvalidAutomation,
		)
	}

	return token, userKey, true, nil
}

func (s *AnchorService) encryptDeliveryIntegration(
	userID string,
	integration *model.DeliveryIntegration,
	token, userKey string,
	now timestamp.Time,
) (*model.DeliveryIntegration, error) {
	if integration == nil {
		integration = &model.DeliveryIntegration{
			ID: uuid.NewString(), UserID: userID, Provider: "pushover", Name: "Pushover",
			State: "active", IsDefault: true, CreatedAt: now,
		}
	}
	configuration, err := (model.IntegrationConfiguration{
		Version: model.AnchorDocumentVersion, ApplicationToken: token, UserKey: userKey,
	}).Value()
	if err != nil {
		return nil, fmt.Errorf("encode Pushover integration: %w", err)
	}
	configurationText, ok := configuration.(string)
	if !ok {
		return nil, fmt.Errorf("encode Pushover integration: %w", model.ErrInvalidAnchorDocument)
	}

	ciphertext, nonce, keyVersion, err := s.cipher.Encrypt(
		userID,
		integrationCipherPurpose(integration.ID, integration.Provider),
		configurationText,
	)
	if err != nil {
		return nil, fmt.Errorf("encrypt Pushover integration: %w", err)
	}
	integration.ConfigurationCiphertext = ciphertext
	integration.ConfigurationNonce = nonce
	integration.EncryptionKeyVersion = keyVersion
	integration.ConfigurationVersion = model.AnchorDocumentVersion
	integration.ConnectionHealth = model.ConnectionUntested
	integration.ConnectionLastTestedAt = nil
	integration.State = "active"
	integration.IsDefault = true
	integration.DisabledAt = nil
	integration.UpdatedAt = now

	return integration, nil
}

// cancelOwnerReceiptsForCredentialChange returns how many notifications had a
// receipt, and how many receipts Pushover confirmed canceled.
func (s *AnchorService) cancelOwnerReceiptsForCredentialChange(
	ctx context.Context,
	userID string,
	now timestamp.Time,
) (int, int, error) {
	deliveries, err := s.repo.UserActiveReceipts(ctx, userID)
	if err != nil {
		return 0, 0, fmt.Errorf("list receipts before credential change: %w", err)
	}
	if len(deliveries) == 0 {
		return 0, 0, nil
	}
	if s.provider == nil {
		return 0, 0, ErrPushoverUnavailable
	}
	token, _, err := s.PushoverCredentials(ctx, userID)
	if err != nil {
		return 0, 0, fmt.Errorf("load prior credentials for receipt cancellation: %w", err)
	}
	canceled := 0
	notifications := make(map[string]struct{}, len(deliveries))
	for _, delivery := range deliveries {
		if _, seen := notifications[delivery.NotificationID]; seen {
			continue
		}
		notifications[delivery.NotificationID] = struct{}{}
		receipts, cancelErr := s.repo.CancelNotificationDeliveries(ctx, userID, delivery.NotificationID, now)
		if cancelErr != nil {
			return 0, 0, fmt.Errorf("durably cancel receipt before credential change: %w", cancelErr)
		}
		for _, receipt := range receipts {
			if cancelErr := s.provider.Cancel(ctx, token, receipt); cancelErr != nil {
				return 0, 0, fmt.Errorf("cancel provider receipt before credential change: %w", cancelErr)
			}
			canceled++
		}
	}

	return len(notifications), canceled, nil
}

// recomputeScheduledAutomations returns how many next runs moved.
func (s *AnchorService) recomputeScheduledAutomations(
	ctx context.Context,
	userID, timezone string,
	now timestamp.Time,
) (int, error) {
	moved := 0
	for offset := 0; ; offset += 100 {
		automations, err := s.repo.AutomationsForRecompute(ctx, userID, 100, offset)
		if err != nil {
			return moved, fmt.Errorf("list reminders for timezone change: %w", err)
		}
		for _, automation := range automations {
			next, nextErr := NextScheduleInstant(automation.Schedule, timezone, now.Time)
			if nextErr != nil {
				return moved, fmt.Errorf("recompute reminder: %w", nextErr)
			}
			var nextTimestamp *timestamp.Time
			if !next.IsZero() {
				nextTimestamp = timestamp.Ptr(next)
			}
			if updateErr := s.repo.UpdateAutomationNextDue(ctx, userID, automation.ID, nextTimestamp, now); updateErr != nil {
				return moved, fmt.Errorf("save recomputed reminder: %w", updateErr)
			}
			moved += movedBy(automation.NextDueAt, nextTimestamp)
		}
		if len(automations) < 100 {
			return moved, nil
		}
	}
}

func (s *AnchorService) PushoverCredentials(ctx context.Context, userID string) (string, string, error) {
	integration, err := s.repo.DefaultDeliveryIntegration(ctx, userID, "pushover")
	if err != nil {
		if errors.Is(err, repository.ErrAnchorSettingsNotFound) {
			return "", "", ErrDeliveryIntegrationRequired
		}
		return "", "", fmt.Errorf("load Pushover credentials: %w", err)
	}

	if len(integration.ConfigurationCiphertext) == 0 {
		return "", "", ErrDeliveryIntegrationRequired
	}
	plaintext, err := s.cipher.Decrypt(
		userID, integrationCipherPurpose(integration.ID, integration.Provider),
		integration.ConfigurationCiphertext, integration.ConfigurationNonce, integration.EncryptionKeyVersion,
	)
	if err != nil {
		return "", "", fmt.Errorf("decrypt Pushover integration: %w", err)
	}

	var configuration model.IntegrationConfiguration
	if err := configuration.Scan(plaintext); err != nil {
		return "", "", fmt.Errorf("decode Pushover integration: %w", err)
	}

	return configuration.ApplicationToken, configuration.UserKey, nil
}

func integrationCipherPurpose(integrationID, provider string) string {
	return "delivery_integration\x00" + integrationID + "\x00" + provider + "\x00configuration"
}

func (s *AnchorService) CreateAutomation(ctx context.Context, userID string, automation *model.Automation) (*model.Automation, error) {
	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}

	applyAutomationDefaults(automation, settings)
	if err := validateAutomation(automation); err != nil {
		return nil, err
	}
	if automation.State == model.AutomationStateActive {
		if err := s.requireDeliveryIntegration(ctx, userID); err != nil {
			return nil, err
		}
	}

	now := s.clock.Now()
	automation.ID = uuid.NewString()
	automation.UserID = userID
	automation.CreatedAt = timestamp.From(now)
	automation.UpdatedAt = automation.CreatedAt
	if automation.State == "" {
		automation.State = model.AutomationStatePaused
	}

	next, nextErr := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, now.Add(-time.Second))
	if nextErr != nil {
		return nil, nextErr
	}
	if !next.IsZero() {
		automation.NextDueAt = timestamp.Ptr(next)
	}
	automation.RefreshStatus()

	if err := s.repo.CreateAutomation(ctx, automation); err != nil {
		return nil, fmt.Errorf("create automation: %w", err)
	}

	return automation, nil
}

func (s *AnchorService) PreviewAutomation(
	ctx context.Context,
	userID string,
	automation *model.Automation,
) (*model.AutomationPreview, error) {
	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}

	applyAutomationDefaults(automation, settings)
	automation.State = model.AutomationStateActive
	automation.Name = "Preview"
	previewContent := "Preview"
	automation.Title = &previewContent
	automation.Message = &previewContent
	if err := validateAutomation(automation); err != nil {
		return nil, err
	}

	dueAt, err := NextScheduleInstant(
		automation.Schedule,
		settings.HomeTimezone,
		s.clock.Now().Add(-time.Second),
	)
	if err != nil {
		return nil, err
	}
	if dueAt.IsZero() {
		return nil, ErrAutomationPreviewNoRun
	}

	preview := &model.AutomationPreview{
		Timezone: settings.HomeTimezone,
		DueAt:    timestamp.From(dueAt),
		Prompts:  make([]model.AutomationPreviewPrompt, 0, automation.MaximumPrompts),
	}
	var deadlineAt *timestamp.Time
	if automation.DeadlineSeconds != nil {
		deadlineAt = timestamp.Ptr(
			dueAt.Add(time.Duration(*automation.DeadlineSeconds) * time.Second),
		)
	}

	promptLimit := automation.MaximumPrompts
	if automation.ResponseRequirement == model.ResponseInform {
		promptLimit = 1
	}
	scheduledAt := dueAt
	for promptNumber := 1; promptNumber <= promptLimit; promptNumber++ {
		if deadlineAt != nil && !scheduledAt.Before(deadlineAt.Time) {
			preview.StoppedBy = "deadline"
			preview.StoppedAt = deadlineAt
			break
		}

		urgency := UrgencyForPrompt(&model.Notification{
			InitialUrgency:               automation.InitialUrgency,
			ImportantEscalationThreshold: automation.ImportantEscalationThreshold,
			EmergencyEscalationThreshold: automation.EmergencyEscalationThreshold,
		}, promptNumber)
		policyNotification := &model.Notification{
			CurrentUrgency:      urgency,
			ConfiguredTimezone:  settings.HomeTimezone,
			DeliveryWindowStart: automation.DeliveryWindowStart,
			DeliveryWindowEnd:   automation.DeliveryWindowEnd,
			DeadlineAt:          deadlineAt,
		}
		deliverAt, deliveryErr := NextAllowedDelivery(policyNotification, settings, scheduledAt)
		if deliveryErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrAutomationPreviewNoDelivery, deliveryErr)
		}
		if deliverAt.IsZero() {
			preview.StoppedBy = "deadline"
			preview.StoppedAt = deadlineAt
			break
		}

		prompt := model.AutomationPreviewPrompt{
			PromptNumber: promptNumber,
			Urgency:      urgency,
			ScheduledAt:  timestamp.From(scheduledAt),
			DeliverAt:    timestamp.From(deliverAt),
			DelayReason:  previewDelayReason(policyNotification, settings, scheduledAt),
		}
		if urgency == model.UrgencyEmergency {
			prompt.ProviderRepetitionEndsAt = timestamp.Ptr(deliverAt.Add(30 * time.Minute))
		}
		preview.Prompts = append(preview.Prompts, prompt)

		if promptNumber == promptLimit {
			preview.StoppedBy = "maximum_prompts"
			break
		}
		if urgency == model.UrgencyEmergency {
			scheduledAt = deliverAt.Add(30 * time.Minute)
		} else {
			scheduledAt = deliverAt.Add(time.Duration(automation.RepeatSeconds) * time.Second)
		}
	}
	if len(preview.Prompts) > 0 {
		preview.Prompts[len(preview.Prompts)-1].FinalAnchorDelivery = true
		if preview.StoppedAt == nil {
			last := preview.Prompts[len(preview.Prompts)-1].DeliverAt
			preview.StoppedAt = &last
		}
	}

	return preview, nil
}

func previewDelayReason(
	notification *model.Notification,
	settings *model.AnchorSettings,
	desired time.Time,
) string {
	if notification.CurrentUrgency == model.UrgencyEmergency {
		return ""
	}
	location, err := time.LoadLocation(notification.ConfiguredTimezone)
	if err != nil {
		return ""
	}
	local := desired.In(location)
	minute := local.Hour()*60 + local.Minute()
	quiet := settings.QuietEnabled &&
		insideClockRange(minute, mustClockMinute(settings.QuietStart), mustClockMinute(settings.QuietEnd))
	window := notification.DeliveryWindowStart != nil &&
		!insideClockRange(
			minute,
			mustClockMinute(*notification.DeliveryWindowStart),
			mustClockMinute(*notification.DeliveryWindowEnd),
		)
	switch {
	case quiet && window:
		return "quiet_hours_and_delivery_window"
	case quiet:
		return "quiet_hours"
	case window:
		return "delivery_window"
	default:
		return ""
	}
}

func (s *AnchorService) Automation(ctx context.Context, userID, automationID string) (*model.Automation, error) {
	automation, err := s.repo.Automation(ctx, userID, automationID)
	if err != nil {
		return nil, fmt.Errorf("get automation: %w", err)
	}

	return automation, nil
}

func (s *AnchorService) UpdateAutomation(ctx context.Context, userID string, automation *model.Automation) (*model.Automation, error) {
	existing, err := s.repo.Automation(ctx, userID, automation.ID)
	if err != nil {
		return nil, fmt.Errorf("load automation for update: %w", err)
	}
	existing.RefreshStatus()

	automation.UserID = userID
	automation.CreatedAt = existing.CreatedAt
	automation.UpdatedAt = timestamp.From(s.clock.Now())
	if err := validateAutomation(automation); err != nil {
		return nil, err
	}
	if existing.Status == model.AutomationStatusEnded &&
		automation.State == model.AutomationStatePaused {
		return nil, ErrAutomationEnded
	}

	settings, settingsErr := s.Settings(ctx, userID)
	if settingsErr != nil {
		return nil, settingsErr
	}
	next, nextErr := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, s.clock.Now())
	if nextErr != nil {
		return nil, nextErr
	}
	automation.NextDueAt = timestamp.PtrFrom(timePointer(next))
	automation.RefreshStatus()
	if existing.State != model.AutomationStateActive &&
		automation.State == model.AutomationStateActive {
		if automation.Status == model.AutomationStatusEnded {
			return nil, ErrAutomationEnded
		}
		if err := s.requireDeliveryIntegration(ctx, userID); err != nil {
			return nil, err
		}
	}

	updated, err := s.repo.UpdateAutomation(ctx, automation)
	if err != nil {
		return nil, fmt.Errorf("update automation: %w", err)
	}

	return updated, nil
}

func (s *AnchorService) DuplicateAutomation(ctx context.Context, userID, automationID string) (*model.Automation, error) {
	automation, err := s.repo.Automation(ctx, userID, automationID)
	if err != nil {
		return nil, fmt.Errorf("load automation for duplicate: %w", err)
	}

	automation.ID = ""
	automation.Name += " copy"
	automation.State = model.AutomationStatePaused

	return s.CreateAutomation(ctx, userID, automation)
}

func (s *AnchorService) DeleteAutomation(ctx context.Context, userID, automationID string) error {
	deliveries, err := s.repo.AutomationActiveReceipts(ctx, userID, automationID)
	if err != nil {
		return fmt.Errorf("list automation receipts for deletion: %w", err)
	}
	if len(deliveries) != 0 && s.provider != nil {
		token, _, credentialErr := s.PushoverCredentials(ctx, userID)
		if credentialErr != nil {
			return fmt.Errorf("load credentials for automation receipt cancellation: %w", credentialErr)
		}
		for _, delivery := range deliveries {
			if delivery.ProviderReceipt == nil {
				continue
			}
			if cancelErr := s.provider.Cancel(ctx, token, *delivery.ProviderReceipt); cancelErr != nil {
				return fmt.Errorf("%w: %w", ErrAutomationProviderCancel, cancelErr)
			}
		}
	}

	if err := s.repo.DeleteAutomation(ctx, userID, automationID); err != nil {
		return fmt.Errorf("delete automation: %w", err)
	}
	// Its notifications, deliveries and attempts go with the row, so this is all
	// that says where they went.
	decision.Record(ctx, decision.New(vocabulary.GaveUp, "automation_deleted",
		decision.ID("rule_id", automationID), decision.Int("receipts_canceled", len(deliveries))))

	return nil
}

// PrepareAccountDeletion cancels every outstanding provider retry before the
// account cascade removes the credentials and durable delivery records.
func (s *AnchorService) PrepareAccountDeletion(ctx context.Context, userID string) error {
	deliveries, err := s.repo.UserActiveReceipts(ctx, userID)
	if err != nil {
		return fmt.Errorf("list account receipts for deletion: %w", err)
	}
	if len(deliveries) == 0 {
		return nil
	}
	if s.provider == nil {
		return ErrPushoverUnavailable
	}

	token, _, err := s.PushoverCredentials(ctx, userID)
	if err != nil {
		return fmt.Errorf("load credentials for account receipt cancellation: %w", err)
	}
	for _, delivery := range deliveries {
		if delivery.ProviderReceipt == nil {
			continue
		}
		if err := s.provider.Cancel(ctx, token, *delivery.ProviderReceipt); err != nil {
			return fmt.Errorf("cancel account receipt before deletion: %w", err)
		}
	}
	decision.Record(ctx, decision.New(vocabulary.GaveUp, "account_deleted", decision.Int("receipts_canceled", len(deliveries))))

	return nil
}

type TriggerInput struct {
	IdempotencyKey string
	IsTest         bool
	Scheduled      bool
	DueAt          *timestamp.Time
}

type CompleteNextAutomationInput struct {
	ExpectedDueAt timestamp.Time
}

func (s *AnchorService) CompleteNextAutomation(
	ctx context.Context,
	userID, automationID string,
	input CompleteNextAutomationInput,
) (*model.CompleteNextAutomationResponse, bool, error) {
	automation, err := s.repo.Automation(ctx, userID, automationID)
	if err != nil {
		return nil, false, fmt.Errorf("load automation for early completion: %w", err)
	}
	noteWork(ctx, actionKey.String(actionCompleteNext), ruleIDKey.String(automation.ID), dueAtKey.String(input.ExpectedDueAt.String()))

	idempotencyKey := "schedule:" + input.ExpectedDueAt.String()
	existing, lookupErr := s.repo.AutomationNotificationByIdempotency(ctx, userID, automationID, idempotencyKey)
	switch {
	case lookupErr == nil && existing.CompletedEarly:
		notificationReplayed(ctx, existing)

		return &model.CompleteNextAutomationResponse{Notification: existing, Automation: automation}, true, nil
	case lookupErr == nil:
		return nil, false, ErrAutomationUpcomingRunStarted
	case !errors.Is(lookupErr, repository.ErrNotificationNotFound):
		return nil, false, fmt.Errorf("check early completion idempotency: %w", lookupErr)
	}

	now := timestamp.From(s.clock.Now())
	if automation.State != model.AutomationStateActive || automation.NextDueAt == nil ||
		!automation.NextDueAt.Equal(input.ExpectedDueAt.Time) || !input.ExpectedDueAt.After(now.Time) {
		return nil, false, ErrAutomationCompleteNextUnavailable
	}
	if automation.ResponseRequirement != model.ResponseComplete {
		return nil, false, ErrAutomationNotCompletionRequired
	}
	if automation.Title == nil || automation.Message == nil {
		return nil, false, ErrInvalidAutomation
	}

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, false, err
	}
	next, err := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, input.ExpectedDueAt.Time)
	if err != nil {
		return nil, false, fmt.Errorf("compute schedule after early completion: %w", err)
	}
	var nextDueAt *timestamp.Time
	if !next.IsZero() {
		nextDueAt = timestamp.Ptr(next)
	}

	triggerInput := TriggerInput{
		IdempotencyKey: idempotencyKey,
		Scheduled:      true,
		DueAt:          &input.ExpectedDueAt,
	}
	hash, err := canonicalAutomationTriggerHash(automation, triggerInput)
	if err != nil {
		return nil, false, fmt.Errorf("hash early completion: %w", err)
	}
	notification := newAutomationNotification(
		automation,
		settings,
		triggerInput,
		hash,
		now,
		model.NotificationCompleted,
	)
	notification.CompletedAt = &now
	notification.CompletedEarly = true

	updatedAutomation, err := s.repo.CompleteNextAutomation(
		ctx,
		automation,
		notification,
		input.ExpectedDueAt,
		automation.UpdatedAt,
		nextDueAt,
		now,
	)
	if errors.Is(err, repository.ErrAutomationOpenNotification) {
		return nil, false, ErrAutomationOpenNotification
	}
	if errors.Is(err, repository.ErrAutomationConflict) {
		existing, lookupErr = s.repo.AutomationNotificationByIdempotency(ctx, userID, automationID, idempotencyKey)
		if lookupErr == nil && existing.CompletedEarly {
			current, currentErr := s.repo.Automation(ctx, userID, automationID)
			if currentErr != nil {
				return nil, false, fmt.Errorf("reload automation after early completion replay: %w", currentErr)
			}
			notificationReplayed(ctx, existing)

			return &model.CompleteNextAutomationResponse{Notification: existing, Automation: current}, true, nil
		}
		if lookupErr == nil {
			return nil, false, ErrAutomationUpcomingRunStarted
		}
		return nil, false, ErrAutomationCompleteNextUnavailable
	}
	if err != nil {
		return nil, false, fmt.Errorf("complete automation next run: %w", err)
	}

	notificationCreated(ctx, notification, settings.GlobalPauseUntil)
	completedEarly(ctx, notification, nextDueAt)

	return &model.CompleteNextAutomationResponse{
		Notification: notification,
		Automation:   updatedAutomation,
	}, false, nil
}

func (s *AnchorService) Trigger(ctx context.Context, userID, automationID string, input TriggerInput) (*model.Notification, bool, error) {
	automation, err := s.repo.Automation(ctx, userID, automationID)
	if err != nil {
		return nil, false, fmt.Errorf("load automation for trigger: %w", err)
	}

	if automation.State != model.AutomationStateActive {
		return nil, false, ErrAutomationInactive
	}

	if automation.Title == nil || automation.Message == nil {
		return nil, false, ErrInvalidAutomation
	}

	if err := validateContent(*automation.Title, *automation.Message, automation.SourceURL); err != nil {
		return nil, false, err
	}

	hash, err := canonicalAutomationTriggerHash(automation, input)
	if err != nil {
		return nil, false, fmt.Errorf("hash trigger request: %w", err)
	}

	if input.IdempotencyKey != "" {
		existing, lookupErr := s.repo.AutomationNotificationByIdempotency(ctx, userID, automationID, input.IdempotencyKey)
		switch {
		case lookupErr == nil:
			if existing.CanonicalRequestHash == nil || *existing.CanonicalRequestHash != hash {
				triggerKeyReused(ctx, existing, input.Scheduled)

				return nil, false, repository.ErrIdempotencyConflict
			}
			triggerReplayed(ctx, existing, input.Scheduled)

			return existing, true, nil
		case !errors.Is(lookupErr, repository.ErrNotificationNotFound):
			return nil, false, fmt.Errorf("check trigger idempotency: %w", lookupErr)
		}
	}
	if err := s.requireDeliveryIntegration(ctx, userID); err != nil {
		return nil, false, err
	}

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, false, err
	}

	now := timestamp.From(s.clock.Now())
	var superseded *model.Notification
	if input.Scheduled && !automation.OverlapEnabled {
		previous, previousErr := s.repo.LatestNotificationForAutomation(
			ctx,
			userID,
			automationID,
			input.IdempotencyKey,
		)
		if previousErr == nil && !previous.Terminal() {
			updated, updateErr := s.repo.UpdateNotificationState(ctx, userID, previous.ID,
				[]model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed},
				model.NotificationMissed, now, nil, nil)
			if updateErr != nil {
				return nil, false, fmt.Errorf("supersede prior notification: %w", updateErr)
			}
			if _, cancelErr := s.repo.CancelNotificationDeliveries(ctx, userID, previous.ID, now); cancelErr != nil {
				return nil, false, fmt.Errorf("cancel superseded notification deliveries: %w", cancelErr)
			}
			if notificationEnded(ctx, updated, model.NotificationMissed, metrics.EndedSuperseded) {
				superseded = previous
			}
		} else if previousErr != nil && !errors.Is(previousErr, repository.ErrNotificationNotFound) {
			return nil, false, fmt.Errorf("load prior notification for supersession: %w", previousErr)
		}
	}

	state := model.NotificationQueued
	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) && automation.InitialUrgency != model.UrgencyEmergency {
		state = model.NotificationSuppressed
	}

	notification := newAutomationNotification(automation, settings, input, hash, now, state)
	if superseded != nil {
		decided(ctx, superseded, decision.New(vocabulary.NotificationMissed, "superseded_by_next_run",
			decision.ID("next_notification_id", notification.ID), decision.Int("prompts_sent", superseded.PromptCount),
			decision.Name("state_before", string(superseded.State))))
	}

	if state == model.NotificationSuppressed {
		notification.SuppressedAt = &now
	} else {
		notification.NextPromptAt = &now
	}

	if err := s.repo.CreateNotification(ctx, notification); err != nil {
		if input.IdempotencyKey != "" {
			existing, lookupErr := s.repo.AutomationNotificationByIdempotency(ctx, userID, automationID, input.IdempotencyKey)
			if lookupErr == nil && existing.CanonicalRequestHash != nil && *existing.CanonicalRequestHash == hash {
				triggerReplayed(ctx, existing, input.Scheduled)

				return existing, true, nil
			}
		}

		return nil, false, fmt.Errorf("persist triggered notification: %w", err)
	}
	notificationCreated(ctx, notification, settings.GlobalPauseUntil)

	return notification, false, nil
}

func newAutomationNotification(
	automation *model.Automation,
	settings *model.AnchorSettings,
	input TriggerInput,
	hash string,
	now timestamp.Time,
	state model.NotificationState,
) *model.Notification {
	dueAt := now
	if input.DueAt != nil {
		dueAt = *input.DueAt
	}
	id, publicID := repository.NewNotificationID()
	automationID := automation.ID
	notification := &model.Notification{
		ID: id, PublicID: publicID, UserID: automation.UserID, Origin: model.NotificationOriginAutomation,
		AutomationID: &automationID, RuleID: &automationID, IsTest: input.IsTest,
		Title: *automation.Title, Message: *automation.Message, SourceURL: automation.SourceURL,
		SourceLabel:         automation.SourceLabel,
		ResponseRequirement: automation.ResponseRequirement, InitialUrgency: automation.InitialUrgency,
		CurrentUrgency: automation.InitialUrgency, MaximumUrgency: automation.MaximumUrgency,
		EmergencyEscalationEnabled: automation.EmergencyEscalationEnabled,
		DeliveryWindowStart:        automation.DeliveryWindowStart, DeliveryWindowEnd: automation.DeliveryWindowEnd,
		DeadlineSeconds: automation.DeadlineSeconds, OverlapEnabled: automation.OverlapEnabled,
		SkipEnabled: automation.SkipEnabled, SnoozeEnabled: automation.SnoozeEnabled,
		RepeatSeconds: automation.RepeatSeconds, CompletionGraceSeconds: automation.CompletionGraceSeconds,
		ImportantEscalationThreshold: automation.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: automation.EmergencyEscalationThreshold,
		MaximumPrompts:               automation.MaximumPrompts,
		State:                        state, ConfiguredTimezone: settings.HomeTimezone, DueAt: dueAt,
		CreatedAt: now, UpdatedAt: now,
	}
	if input.IdempotencyKey != "" {
		notification.IdempotencyKey = &input.IdempotencyKey
		notification.CanonicalRequestHash = &hash
		notification.OccurrenceKey = &input.IdempotencyKey
	}
	if automation.DeadlineSeconds != nil {
		notification.DeadlineAt = timestamp.Ptr(
			dueAt.Add(time.Duration(*automation.DeadlineSeconds) * time.Second).Time,
		)
	}
	return notification
}

type DirectNotificationInput struct {
	IdempotencyKey               string
	Title                        string
	Message                      string
	SourceURL                    *string
	SourceLabel                  *string
	ExternalReference            *model.ExternalReference
	ResponseRequirement          *model.ResponseRequirement
	InitialUrgency               *model.Urgency
	MaximumUrgency               *model.Urgency
	EmergencyEscalationEnabled   bool
	SkipEnabled                  *bool
	SnoozeEnabled                *bool
	RepeatSeconds                *int
	CompletionGraceSeconds       *int
	ImportantEscalationThreshold *int
	EmergencyEscalationThreshold *int
	MaximumPrompts               *int
	DeadlineSeconds              *int
	DeliveryWindowStart          *string
	DeliveryWindowEnd            *string
}

func (s *AnchorService) CreateDirectNotification(
	ctx context.Context,
	userID string,
	input DirectNotificationInput,
) (*model.Notification, bool, error) {
	input.IdempotencyKey = strings.TrimSpace(input.IdempotencyKey)
	input.Title = strings.TrimSpace(input.Title)
	input.Message = strings.TrimSpace(input.Message)
	if input.IdempotencyKey == "" || len(input.IdempotencyKey) > 255 {
		return nil, false, fmt.Errorf("%w: idempotency key is required and must not exceed 255 characters", ErrInvalidNotification)
	}
	if err := validateContent(input.Title, input.Message, input.SourceURL); err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrInvalidNotification, err)
	}
	hash, err := canonicalDirectNotificationHash(input)
	if err != nil {
		return nil, false, fmt.Errorf("hash direct notification request: %w", err)
	}
	existing, lookupErr := s.repo.DirectNotificationByIdempotency(ctx, userID, input.IdempotencyKey)
	switch {
	case lookupErr == nil:
		if existing.CanonicalRequestHash == nil || *existing.CanonicalRequestHash != hash {
			idempotencyKeyReused(ctx, existing)

			return nil, false, repository.ErrIdempotencyConflict
		}
		notificationReplayed(ctx, existing)

		return existing, true, nil
	case !errors.Is(lookupErr, repository.ErrNotificationNotFound):
		return nil, false, fmt.Errorf("check direct notification idempotency: %w", lookupErr)
	}
	if err := s.requireDeliveryIntegration(ctx, userID); err != nil {
		return nil, false, err
	}

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, false, err
	}
	policy := directNotificationPolicy(input, settings)
	if err := validateNotificationPolicy(policy, input.EmergencyEscalationEnabled); err != nil {
		return nil, false, err
	}

	now := timestamp.From(s.clock.Now())
	state := model.NotificationQueued
	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) &&
		policy.InitialUrgency != model.UrgencyEmergency {
		state = model.NotificationSuppressed
	}
	id, publicID := repository.NewNotificationID()
	idempotencyKey := input.IdempotencyKey
	notification := &model.Notification{
		ID: id, PublicID: publicID, UserID: userID, Origin: model.NotificationOriginAPI,
		IsTest: false, IdempotencyKey: &idempotencyKey, CanonicalRequestHash: &hash,
		Title: input.Title, Message: input.Message, SourceURL: input.SourceURL,
		SourceLabel:         input.SourceLabel,
		ExternalReference:   model.JSONExternalReference{Reference: input.ExternalReference},
		ResponseRequirement: policy.ResponseRequirement, InitialUrgency: policy.InitialUrgency,
		CurrentUrgency: policy.InitialUrgency, MaximumUrgency: policy.MaximumUrgency,
		EmergencyEscalationEnabled: input.EmergencyEscalationEnabled,
		DeliveryWindowStart:        policy.DeliveryWindowStart, DeliveryWindowEnd: policy.DeliveryWindowEnd,
		DeadlineSeconds: policy.DeadlineSeconds,
		SkipEnabled:     policy.SkipEnabled, SnoozeEnabled: policy.SnoozeEnabled,
		RepeatSeconds: policy.RepeatSeconds, CompletionGraceSeconds: policy.CompletionGraceSeconds,
		ImportantEscalationThreshold: policy.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: policy.EmergencyEscalationThreshold,
		MaximumPrompts:               policy.MaximumPrompts,
		State:                        state, ConfiguredTimezone: settings.HomeTimezone, DueAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if policy.DeadlineSeconds != nil {
		notification.DeadlineAt = timestamp.Ptr(
			now.Add(time.Duration(*policy.DeadlineSeconds) * time.Second).Time,
		)
	}
	if state == model.NotificationSuppressed {
		notification.SuppressedAt = &now
	} else {
		notification.NextPromptAt = &now
	}

	if err := s.repo.CreateNotification(ctx, notification); err != nil {
		existing, lookupErr := s.repo.DirectNotificationByIdempotency(ctx, userID, input.IdempotencyKey)
		if lookupErr == nil && existing.CanonicalRequestHash != nil &&
			*existing.CanonicalRequestHash == hash {
			notificationReplayed(ctx, existing)

			return existing, true, nil
		}

		return nil, false, fmt.Errorf("persist direct notification: %w", err)
	}
	notificationCreated(ctx, notification, settings.GlobalPauseUntil)

	return notification, false, nil
}

func (s *AnchorService) requireDeliveryIntegration(ctx context.Context, userID string) error {
	integration, err := s.repo.DefaultDeliveryIntegration(ctx, userID, "pushover")
	switch {
	case errors.Is(err, repository.ErrAnchorSettingsNotFound):
		return ErrDeliveryIntegrationRequired
	case err != nil:
		return fmt.Errorf("load delivery integration: %w", err)
	case len(integration.ConfigurationCiphertext) == 0:
		return ErrDeliveryIntegrationRequired
	default:
		return nil
	}
}

type notificationPolicy struct {
	ResponseRequirement          model.ResponseRequirement
	InitialUrgency               model.Urgency
	MaximumUrgency               model.Urgency
	SkipEnabled                  bool
	SnoozeEnabled                bool
	RepeatSeconds                int
	CompletionGraceSeconds       int
	ImportantEscalationThreshold *int
	EmergencyEscalationThreshold *int
	MaximumPrompts               int
	DeadlineSeconds              *int
	DeliveryWindowStart          *string
	DeliveryWindowEnd            *string
}

func directNotificationPolicy(input DirectNotificationInput, settings *model.AnchorSettings) notificationPolicy {
	policy := notificationPolicy{
		ResponseRequirement:          model.ResponseInform,
		InitialUrgency:               model.UrgencyRoutine,
		SkipEnabled:                  true,
		SnoozeEnabled:                true,
		RepeatSeconds:                settings.DefaultRepeatSeconds,
		CompletionGraceSeconds:       settings.DefaultCompletionGrace,
		ImportantEscalationThreshold: intPointer(settings.DefaultImportantEscalationThreshold),
		EmergencyEscalationThreshold: intPointer(settings.DefaultEmergencyEscalationThreshold),
		MaximumPrompts:               settings.DefaultMaximumPrompts,
		DeadlineSeconds:              input.DeadlineSeconds,
		DeliveryWindowStart:          input.DeliveryWindowStart,
		DeliveryWindowEnd:            input.DeliveryWindowEnd,
	}
	if input.ResponseRequirement != nil {
		policy.ResponseRequirement = *input.ResponseRequirement
	}
	if input.InitialUrgency != nil {
		policy.InitialUrgency = *input.InitialUrgency
	}
	policy.MaximumUrgency = policy.InitialUrgency
	if input.MaximumUrgency != nil {
		policy.MaximumUrgency = *input.MaximumUrgency
	}
	if input.SkipEnabled != nil {
		policy.SkipEnabled = *input.SkipEnabled
	}
	if input.SnoozeEnabled != nil {
		policy.SnoozeEnabled = *input.SnoozeEnabled
	}
	if input.RepeatSeconds != nil {
		policy.RepeatSeconds = *input.RepeatSeconds
	}
	if input.CompletionGraceSeconds != nil {
		policy.CompletionGraceSeconds = *input.CompletionGraceSeconds
	}
	if input.ImportantEscalationThreshold != nil {
		policy.ImportantEscalationThreshold = input.ImportantEscalationThreshold
	}
	if input.EmergencyEscalationThreshold != nil {
		policy.EmergencyEscalationThreshold = input.EmergencyEscalationThreshold
	}
	if input.MaximumPrompts != nil {
		policy.MaximumPrompts = *input.MaximumPrompts
	}
	normalizeNotificationPolicyStages(&policy)

	return policy
}

func normalizeNotificationPolicyStages(policy *notificationPolicy) {
	if policy.ResponseRequirement == model.ResponseInform ||
		policy.InitialUrgency == policy.MaximumUrgency ||
		policy.InitialUrgency == model.UrgencyEmergency {
		policy.ImportantEscalationThreshold = nil
		policy.EmergencyEscalationThreshold = nil
		return
	}
	if policy.InitialUrgency == model.UrgencyImportant {
		policy.ImportantEscalationThreshold = nil
	}
	if policy.MaximumUrgency == model.UrgencyImportant {
		policy.EmergencyEscalationThreshold = nil
	}
}

func (s *AnchorService) Notification(ctx context.Context, userID, notificationID string) (*model.Notification, error) {
	notification, err := s.repo.Notification(ctx, userID, notificationID)
	if err != nil {
		return nil, fmt.Errorf("get notification: %w", err)
	}
	noteWork(ctx, notificationAttributes(notification)...)
	attempts, err := s.repo.DeliveryAttempts(ctx, userID, notificationID)
	if err != nil {
		return nil, fmt.Errorf("get notification delivery attempts: %w", err)
	}
	notification.DeliveryAttempts = make([]model.DeliveryAttemptSummary, 0, len(attempts))
	for _, attempt := range attempts {
		notification.DeliveryAttempts = append(notification.DeliveryAttempts, model.DeliveryAttemptSummary{
			DeliveryCycle: attempt.DeliveryCycle,
			AttemptNumber: attempt.AttemptNumber,
			StartedAt:     attempt.StartedAt,
			FinishedAt:    attempt.FinishedAt,
			Outcome:       attempt.Outcome,
			HTTPStatus:    attempt.HTTPStatus,
			SafeErrorCode: attempt.SafeErrorCode,
		})
	}

	return notification, nil
}

func (s *AnchorService) Respond(ctx context.Context, userID, notificationID, action string, snoozedUntil *timestamp.Time, note *string) (*model.Notification, error) {
	notification, err := s.repo.Notification(ctx, userID, notificationID)
	if err != nil {
		return nil, fmt.Errorf("load notification for response: %w", err)
	}
	noteWork(ctx, notificationAttributes(notification)...)
	noteWork(ctx, actionKey.String(action))

	now := timestamp.From(s.clock.Now())
	from := []model.NotificationState{model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed}
	var target model.NotificationState
	switch action {
	case "acknowledge":
		if notification.ResponseRequirement == model.ResponseInform {
			return nil, ErrInvalidNotificationAction
		}
		if notification.ResponseRequirement == model.ResponseComplete {
			nextPrompt := now.Add(time.Duration(notification.CompletionGraceSeconds) * time.Second)
			updated, updateErr := s.repo.RecordProviderAcknowledgment(
				ctx, userID, notificationID, false, now, nextPrompt,
			)
			if updateErr != nil {
				return nil, fmt.Errorf("record completion acknowledgment: %w", updateErr)
			}
			if _, cancelErr := s.repo.CancelNotificationDeliveries(ctx, userID, notificationID, now); cancelErr != nil {
				return nil, fmt.Errorf("cancel acknowledged delivery cycle: %w", cancelErr)
			}
			notificationAnswered(ctx, notification, updated, action)
			acknowledged(ctx, updated, nextPrompt)

			return updated, nil
		} else {
			target = model.NotificationAcknowledged
		}
	case "complete":
		if notification.ResponseRequirement != model.ResponseComplete {
			return nil, ErrInvalidNotificationAction
		}
		target = model.NotificationCompleted
	case "snooze":
		if notification.ResponseRequirement == model.ResponseInform || !notification.SnoozeEnabled {
			return nil, ErrInvalidNotificationAction
		}
		if snoozedUntil == nil || !snoozedUntil.After(now.Time) {
			return nil, ErrInvalidSnoozeTime
		}
		if notification.DeadlineAt != nil && !snoozedUntil.Before(notification.DeadlineAt.Time) {
			return nil, ErrSnoozeAfterDeadline
		}
		target = model.NotificationSnoozed
	case "skip":
		if !notification.SkipEnabled {
			return nil, ErrInvalidNotificationAction
		}
		target = model.NotificationSkipped
	case "cancel":
		target = model.NotificationCanceled
	default:
		return nil, ErrInvalidNotificationAction
	}

	updated, err := s.repo.UpdateNotificationState(ctx, userID, notificationID, from, target, now, snoozedUntil, note)
	if err != nil {
		return nil, fmt.Errorf("apply notification response: %w", err)
	}
	if _, cancelErr := s.repo.CancelNotificationDeliveries(ctx, userID, notificationID, now); cancelErr != nil {
		return nil, fmt.Errorf("cancel responded delivery cycle: %w", cancelErr)
	}
	notificationAnswered(ctx, notification, updated, action)

	return updated, nil
}

func validateAutomation(automation *model.Automation) error {
	if strings.TrimSpace(automation.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidAutomation)
	}

	if !containsAutomationState(automation.State) || !containsResponse(automation.ResponseRequirement) ||
		!containsUrgency(automation.InitialUrgency) || !containsUrgency(automation.MaximumUrgency) {
		return fmt.Errorf("%w: unsupported automation value", ErrInvalidAutomation)
	}

	if urgencyRank(automation.MaximumUrgency) < urgencyRank(automation.InitialUrgency) {
		return fmt.Errorf("%w: maximum urgency is below initial urgency", ErrInvalidAutomation)
	}

	if automation.MaximumUrgency == model.UrgencyEmergency && automation.InitialUrgency != model.UrgencyEmergency &&
		!automation.EmergencyEscalationEnabled {
		return fmt.Errorf("%w: emergency escalation requires explicit opt-in", ErrInvalidAutomation)
	}

	if automation.RepeatSeconds < 60 || automation.CompletionGraceSeconds < 60 ||
		automation.MaximumPrompts < 1 ||
		validateEscalationStages(
			automation.ResponseRequirement,
			automation.InitialUrgency,
			automation.MaximumUrgency,
			automation.EmergencyEscalationEnabled,
			automation.ImportantEscalationThreshold,
			automation.EmergencyEscalationThreshold,
			automation.MaximumPrompts,
		) != nil {
		return fmt.Errorf("%w: invalid repetition bounds", ErrInvalidAutomation)
	}

	if automation.DeadlineSeconds != nil && *automation.DeadlineSeconds <= 0 {
		return fmt.Errorf("%w: deadline must be positive", ErrInvalidAutomation)
	}

	if (automation.DeliveryWindowStart == nil) != (automation.DeliveryWindowEnd == nil) {
		return fmt.Errorf("%w: complete delivery window is required", ErrInvalidAutomation)
	}

	if automation.DeliveryWindowStart != nil {
		if err := validateClockPair(*automation.DeliveryWindowStart, *automation.DeliveryWindowEnd); err != nil {
			return err
		}
	}

	if automation.Title == nil || automation.Message == nil {
		return fmt.Errorf("%w: notification content is required", ErrInvalidAutomation)
	}
	if err := validateContent(*automation.Title, *automation.Message, automation.SourceURL); err != nil {
		return err
	}
	if err := ValidateSchedule(automation.Schedule); err != nil {
		return err
	}

	return nil
}

func validateNotificationPolicy(policy notificationPolicy, emergencyEscalationEnabled bool) error {
	if !containsResponse(policy.ResponseRequirement) ||
		!containsUrgency(policy.InitialUrgency) ||
		!containsUrgency(policy.MaximumUrgency) {
		return fmt.Errorf("%w: unsupported policy value", ErrInvalidNotification)
	}
	if urgencyRank(policy.MaximumUrgency) < urgencyRank(policy.InitialUrgency) {
		return fmt.Errorf("%w: maximum urgency is below initial urgency", ErrInvalidNotification)
	}
	if policy.MaximumUrgency == model.UrgencyEmergency &&
		policy.InitialUrgency != model.UrgencyEmergency &&
		!emergencyEscalationEnabled {
		return fmt.Errorf("%w: emergency escalation requires explicit opt-in", ErrInvalidNotification)
	}
	if policy.RepeatSeconds < 60 || policy.RepeatSeconds > 86400 ||
		policy.CompletionGraceSeconds < 60 || policy.CompletionGraceSeconds > 86400 ||
		policy.MaximumPrompts < 1 || policy.MaximumPrompts > 100 ||
		validateEscalationStages(
			policy.ResponseRequirement,
			policy.InitialUrgency,
			policy.MaximumUrgency,
			emergencyEscalationEnabled,
			policy.ImportantEscalationThreshold,
			policy.EmergencyEscalationThreshold,
			policy.MaximumPrompts,
		) != nil {
		return fmt.Errorf("%w: invalid repetition bounds", ErrInvalidNotification)
	}
	if policy.DeadlineSeconds != nil && *policy.DeadlineSeconds <= 0 {
		return fmt.Errorf("%w: deadline must be positive", ErrInvalidNotification)
	}
	if (policy.DeliveryWindowStart == nil) != (policy.DeliveryWindowEnd == nil) {
		return fmt.Errorf("%w: complete delivery window is required", ErrInvalidNotification)
	}
	if policy.DeliveryWindowStart != nil {
		if err := validateClockPair(*policy.DeliveryWindowStart, *policy.DeliveryWindowEnd); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidNotification, err)
		}
	}

	return nil
}

func validateEscalationStages(
	response model.ResponseRequirement,
	initial model.Urgency,
	maximum model.Urgency,
	emergencyEnabled bool,
	importantThreshold *int,
	emergencyThreshold *int,
	maximumPrompts int,
) error {
	if response == model.ResponseInform || initial == model.UrgencyEmergency || initial == maximum {
		if initial != maximum || importantThreshold != nil || emergencyThreshold != nil || emergencyEnabled {
			return errInvalidEscalationStages
		}
		return nil
	}

	validThreshold := func(value *int) bool {
		return value != nil && *value >= 2 && *value <= maximumPrompts && *value <= 100
	}

	switch {
	case initial == model.UrgencyRoutine && maximum == model.UrgencyImportant:
		if !validThreshold(importantThreshold) || emergencyThreshold != nil || emergencyEnabled {
			return errInvalidEscalationStages
		}
	case initial == model.UrgencyImportant && maximum == model.UrgencyEmergency:
		if importantThreshold != nil || !validThreshold(emergencyThreshold) || !emergencyEnabled {
			return errInvalidEscalationStages
		}
	case initial == model.UrgencyRoutine && maximum == model.UrgencyEmergency:
		if !validThreshold(importantThreshold) || !validThreshold(emergencyThreshold) ||
			*importantThreshold >= *emergencyThreshold || !emergencyEnabled {
			return errInvalidEscalationStages
		}
	default:
		return errInvalidEscalationStages
	}

	return nil
}

func validateContent(title, message string, sourceURL *string) error {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(message) == "" {
		return fmt.Errorf("%w: title and message are required", ErrInvalidAutomation)
	}

	if utf8.RuneCountInString(title) > maxNotificationTitleCharacters ||
		utf8.RuneCountInString(message) > maxNotificationMessageCharacters ||
		!utf8.ValidString(title) || !utf8.ValidString(message) {
		return fmt.Errorf("%w: notification content exceeds Pushover limits", ErrInvalidAutomation)
	}

	if sourceURL != nil {
		parsed, err := url.Parse(*sourceURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
			return fmt.Errorf("%w: source_url must use HTTPS", ErrInvalidAutomation)
		}
	}

	return nil
}

func validateClockPair(start, end string) error {
	if _, _, err := parseClock(start); err != nil {
		return fmt.Errorf("%w: invalid time", ErrInvalidAutomation)
	}
	if _, _, err := parseClock(end); err != nil {
		return fmt.Errorf("%w: invalid time", ErrInvalidAutomation)
	}

	return nil
}

func validPushoverCredential(value string) bool {
	if len(value) != 30 {
		return false
	}

	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') {
			return false
		}
	}

	return true
}

func canonicalAutomationTriggerHash(automation *model.Automation, input TriggerInput) (string, error) {
	payload := struct {
		AutomationID string          `json:"automation_id"`
		IsTest       bool            `json:"is_test"`
		DueAt        *timestamp.Time `json:"due_at,omitempty"`
	}{
		AutomationID: automation.ID,
		IsTest:       input.IsTest,
		DueAt:        input.DueAt,
	}
	return canonicalHash(payload)
}

func canonicalDirectNotificationHash(input DirectNotificationInput) (string, error) {
	return canonicalHash(input)
}

func canonicalHash(payload any) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(encoded)

	return hex.EncodeToString(sum[:]), nil
}

func applyAutomationDefaults(automation *model.Automation, settings *model.AnchorSettings) {
	if automation.ResponseRequirement == "" {
		automation.ResponseRequirement = model.ResponseInform
	}
	if automation.InitialUrgency == "" {
		automation.InitialUrgency = model.UrgencyRoutine
	}
	if automation.MaximumUrgency == "" {
		automation.MaximumUrgency = automation.InitialUrgency
	}
	if automation.RepeatSeconds == 0 {
		automation.RepeatSeconds = settings.DefaultRepeatSeconds
	}
	if automation.CompletionGraceSeconds == 0 {
		automation.CompletionGraceSeconds = settings.DefaultCompletionGrace
	}
	if automation.MaximumPrompts == 0 {
		automation.MaximumPrompts = settings.DefaultMaximumPrompts
	}
	if automation.ResponseRequirement != model.ResponseInform {
		if automation.InitialUrgency == model.UrgencyRoutine &&
			urgencyRank(automation.MaximumUrgency) >= urgencyRank(model.UrgencyImportant) &&
			automation.ImportantEscalationThreshold == nil {
			automation.ImportantEscalationThreshold = intPointer(settings.DefaultImportantEscalationThreshold)
		}
		if automation.MaximumUrgency == model.UrgencyEmergency &&
			automation.InitialUrgency != model.UrgencyEmergency &&
			automation.EmergencyEscalationThreshold == nil {
			automation.EmergencyEscalationThreshold = intPointer(settings.DefaultEmergencyEscalationThreshold)
		}
	}
}

func intPointer(value int) *int {
	return &value
}

func containsAutomationState(value model.AutomationState) bool {
	return value == model.AutomationStateActive || value == model.AutomationStatePaused
}

func containsResponse(value model.ResponseRequirement) bool {
	return value == model.ResponseInform || value == model.ResponseAcknowledge || value == model.ResponseComplete
}

func containsUrgency(value model.Urgency) bool {
	return value == model.UrgencyRoutine || value == model.UrgencyImportant || value == model.UrgencyEmergency
}

func urgencyRank(value model.Urgency) int {
	switch value {
	case model.UrgencyEmergency:
		return 2
	case model.UrgencyImportant:
		return 1
	default:
		return 0
	}
}

func timePointer(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}

	return &value
}
