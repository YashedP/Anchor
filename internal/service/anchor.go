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

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var (
	ErrAnchorSettingsRequired  = errors.New("anchor settings are required")
	ErrAutomationInactive      = errors.New("automation is not active")
	ErrWrongAutomationType     = errors.New("automation has the wrong type")
	ErrInvalidAutomation       = errors.New("invalid automation")
	ErrInvalidOccurrenceAction = errors.New("invalid occurrence action")
	ErrInvalidSnoozeTime       = errors.New("invalid snooze time")
	ErrPushoverUnavailable     = errors.New("Pushover provider is unavailable") //nolint:staticcheck // Pushover is a proper noun.
)

const (
	maxNotificationTitleCharacters   = 250
	maxNotificationMessageCharacters = 1024
	defaultRepeatSeconds             = 5 * 60
	defaultCompletionGraceSeconds    = 5 * 60
	defaultEscalationThreshold       = 10
	defaultMaximumPrompts            = 20
	defaultCatchUpGraceSeconds       = 15 * 60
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
	HomeTimezone               string
	QuietEnabled               bool
	QuietStart                 string
	QuietEnd                   string
	GlobalPauseUntil           *timestamp.Time
	PushoverApplicationToken   *string
	PushoverUserKey            *string
	ClearPushoverCredentials   bool
	DefaultRepeatSeconds       *int
	DefaultCompletionGrace     *int
	DefaultEscalationThreshold *int
	DefaultMaximumPrompts      *int
	DefaultCatchUpGraceSeconds *int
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
	previousTimezone := ""
	if errors.Is(err, repository.ErrAnchorSettingsNotFound) {
		settings = &model.AnchorSettings{
			UserID:                     userID,
			ConnectionHealth:           model.ConnectionUntested,
			DefaultRepeatSeconds:       defaultRepeatSeconds,
			DefaultCompletionGrace:     defaultCompletionGraceSeconds,
			DefaultEscalationThreshold: defaultEscalationThreshold,
			DefaultMaximumPrompts:      defaultMaximumPrompts,
			DefaultCatchUpGraceSeconds: defaultCatchUpGraceSeconds,
			CreatedAt:                  now,
		}
	} else if err != nil {
		return nil, fmt.Errorf("load settings for update: %w", err)
	} else {
		previousTimezone = settings.HomeTimezone
	}

	repeatSeconds := valueOrCurrent(input.DefaultRepeatSeconds, settings.DefaultRepeatSeconds)
	completionGrace := valueOrCurrent(input.DefaultCompletionGrace, settings.DefaultCompletionGrace)
	escalationThreshold := valueOrCurrent(
		input.DefaultEscalationThreshold,
		settings.DefaultEscalationThreshold,
	)
	maximumPrompts := valueOrCurrent(input.DefaultMaximumPrompts, settings.DefaultMaximumPrompts)
	catchUpGraceSeconds := valueOrCurrent(
		input.DefaultCatchUpGraceSeconds,
		settings.DefaultCatchUpGraceSeconds,
	)
	if repeatSeconds < 60 || completionGrace < 60 ||
		escalationThreshold < 1 || maximumPrompts < escalationThreshold ||
		catchUpGraceSeconds < 0 {
		return nil, fmt.Errorf("%w: invalid delivery defaults", ErrInvalidAutomation)
	}

	if (input.ClearPushoverCredentials || input.PushoverApplicationToken != nil) &&
		settings.HasPushoverCredentials {
		if err := s.cancelOwnerReceiptsForCredentialChange(ctx, userID, now); err != nil {
			return nil, err
		}
	}

	settings.HomeTimezone = input.HomeTimezone
	settings.QuietEnabled = input.QuietEnabled
	settings.QuietStart = input.QuietStart
	settings.QuietEnd = input.QuietEnd
	settings.GlobalPauseUntil = input.GlobalPauseUntil
	settings.DefaultRepeatSeconds = repeatSeconds
	settings.DefaultCompletionGrace = completionGrace
	settings.DefaultEscalationThreshold = escalationThreshold
	settings.DefaultMaximumPrompts = maximumPrompts
	settings.DefaultCatchUpGraceSeconds = catchUpGraceSeconds
	settings.UpdatedAt = now

	if input.ClearPushoverCredentials {
		settings.PushoverTokenCiphertext = nil
		settings.PushoverTokenNonce = nil
		settings.PushoverUserCiphertext = nil
		settings.PushoverUserNonce = nil
		settings.ConnectionHealth = model.ConnectionUntested
		settings.ConnectionLastTestedAt = nil
	}

	if (input.PushoverApplicationToken == nil) != (input.PushoverUserKey == nil) {
		return nil, fmt.Errorf("%w: both Pushover credentials are required", ErrInvalidAutomation)
	}

	if input.PushoverApplicationToken != nil {
		token := strings.TrimSpace(*input.PushoverApplicationToken)
		userKey := strings.TrimSpace(*input.PushoverUserKey)
		if !validPushoverCredential(token) || !validPushoverCredential(userKey) {
			return nil, fmt.Errorf("%w: invalid Pushover credential format", ErrInvalidAutomation)
		}

		tokenCiphertext, tokenNonce, keyVersion, encryptErr := s.cipher.Encrypt(userID, "pushover_application_token", token)
		if encryptErr != nil {
			return nil, fmt.Errorf("encrypt Pushover application token: %w", encryptErr)
		}

		userCiphertext, userNonce, _, encryptErr := s.cipher.Encrypt(userID, "pushover_user_key", userKey)
		if encryptErr != nil {
			return nil, fmt.Errorf("encrypt Pushover user key: %w", encryptErr)
		}

		settings.PushoverTokenCiphertext = tokenCiphertext
		settings.PushoverTokenNonce = tokenNonce
		settings.PushoverUserCiphertext = userCiphertext
		settings.PushoverUserNonce = userNonce
		settings.EncryptionKeyVersion = keyVersion
		settings.ConnectionHealth = model.ConnectionUntested
		settings.ConnectionLastTestedAt = nil
	}

	updated, err := s.repo.UpsertSettings(ctx, settings)
	if err != nil {
		return nil, fmt.Errorf("save Anchor settings: %w", err)
	}

	if previousTimezone != "" && previousTimezone != updated.HomeTimezone {
		if err := s.recomputeScheduledAutomations(ctx, userID, updated.HomeTimezone, now); err != nil {
			return nil, err
		}
	}

	if updated.GlobalPauseUntil != nil && updated.GlobalPauseUntil.After(now.Time) {
		occurrenceIDs, suppressErr := s.repo.SuppressActiveForPause(ctx, userID, now)
		if suppressErr != nil {
			return nil, fmt.Errorf("apply global pause: %w", suppressErr)
		}
		for _, occurrenceID := range occurrenceIDs {
			if _, cancelErr := s.repo.CancelOccurrenceDeliveries(ctx, userID, occurrenceID, now); cancelErr != nil {
				return nil, fmt.Errorf("cancel paused occurrence deliveries: %w", cancelErr)
			}
		}
	}

	return updated, nil
}

func valueOrCurrent(value *int, current int) int {
	if value == nil {
		return current
	}

	return *value
}

func (s *AnchorService) cancelOwnerReceiptsForCredentialChange(
	ctx context.Context,
	userID string,
	now timestamp.Time,
) error {
	deliveries, err := s.repo.UserActiveReceipts(ctx, userID)
	if err != nil {
		return fmt.Errorf("list receipts before credential change: %w", err)
	}
	if len(deliveries) == 0 {
		return nil
	}
	if s.provider == nil {
		return ErrPushoverUnavailable
	}
	token, _, err := s.PushoverCredentials(ctx, userID)
	if err != nil {
		return fmt.Errorf("load prior credentials for receipt cancellation: %w", err)
	}
	occurrences := make(map[string]struct{}, len(deliveries))
	for _, delivery := range deliveries {
		if _, seen := occurrences[delivery.OccurrenceID]; seen {
			continue
		}
		occurrences[delivery.OccurrenceID] = struct{}{}
		receipts, cancelErr := s.repo.CancelOccurrenceDeliveries(ctx, userID, delivery.OccurrenceID, now)
		if cancelErr != nil {
			return fmt.Errorf("durably cancel receipt before credential change: %w", cancelErr)
		}
		for _, receipt := range receipts {
			if cancelErr := s.provider.Cancel(ctx, token, receipt); cancelErr != nil {
				return fmt.Errorf("cancel provider receipt before credential change: %w", cancelErr)
			}
		}
	}

	return nil
}

func (s *AnchorService) recomputeScheduledAutomations(
	ctx context.Context,
	userID, timezone string,
	now timestamp.Time,
) error {
	for offset := 0; ; offset += 100 {
		automations, err := s.repo.Automations(ctx, userID, "", string(model.AutomationTypeReminder), 100, offset)
		if err != nil {
			return fmt.Errorf("list reminders for timezone change: %w", err)
		}
		for _, automation := range automations {
			next, nextErr := NextScheduleInstant(automation.Schedule, timezone, now.Time)
			if nextErr != nil {
				return fmt.Errorf("recompute reminder: %w", nextErr)
			}
			var nextTimestamp *timestamp.Time
			if !next.IsZero() {
				nextTimestamp = timestamp.Ptr(next)
			}
			if updateErr := s.repo.UpdateAutomationNextDue(ctx, userID, automation.ID, nextTimestamp, now); updateErr != nil {
				return fmt.Errorf("save recomputed reminder: %w", updateErr)
			}
		}
		if len(automations) < 100 {
			return nil
		}
	}
}

func (s *AnchorService) PushoverCredentials(ctx context.Context, userID string) (string, string, error) {
	settings, err := s.repo.Settings(ctx, userID)
	if err != nil {
		return "", "", fmt.Errorf("load Pushover credentials: %w", err)
	}

	if !settings.HasPushoverCredentials {
		return "", "", ErrAnchorSettingsRequired
	}

	token, err := s.cipher.Decrypt(userID, "pushover_application_token", settings.PushoverTokenCiphertext, settings.PushoverTokenNonce, settings.EncryptionKeyVersion)
	if err != nil {
		return "", "", fmt.Errorf("decrypt Pushover application token: %w", err)
	}

	userKey, err := s.cipher.Decrypt(userID, "pushover_user_key", settings.PushoverUserCiphertext, settings.PushoverUserNonce, settings.EncryptionKeyVersion)
	if err != nil {
		return "", "", fmt.Errorf("decrypt Pushover user key: %w", err)
	}

	return token, userKey, nil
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

	now := s.clock.Now()
	automation.ID = uuid.NewString()
	automation.UserID = userID
	automation.CreatedAt = timestamp.From(now)
	automation.UpdatedAt = automation.CreatedAt
	if automation.State == "" {
		automation.State = model.AutomationStatePaused
	}

	if automation.AutomationType == model.AutomationTypeReminder {
		next, nextErr := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, now.Add(-time.Second))
		if nextErr != nil {
			return nil, nextErr
		}

		if !next.IsZero() {
			automation.NextDueAt = timestamp.Ptr(next)
		}
	}

	if err := s.repo.CreateAutomation(ctx, automation); err != nil {
		return nil, fmt.Errorf("create automation: %w", err)
	}
	if err := s.repo.ReplaceAutomationExceptions(ctx, userID, automation.ID, automation.ExceptionDates, automation.CreatedAt); err != nil {
		_ = s.repo.DeleteAutomation(ctx, userID, automation.ID)

		return nil, fmt.Errorf("create automation exceptions: %w", err)
	}

	return automation, nil
}

func (s *AnchorService) Automation(ctx context.Context, userID, automationID string) (*model.Automation, error) {
	automation, err := s.repo.Automation(ctx, userID, automationID)
	if err != nil {
		return nil, fmt.Errorf("get automation: %w", err)
	}
	if err := s.hydrateAutomationExceptions(ctx, automation); err != nil {
		return nil, err
	}

	return automation, nil
}

func (s *AnchorService) Automations(ctx context.Context, userID, state, automationType string, limit, offset int) ([]*model.Automation, error) {
	automations, err := s.repo.Automations(ctx, userID, state, automationType, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list automations: %w", err)
	}
	for _, automation := range automations {
		if err := s.hydrateAutomationExceptions(ctx, automation); err != nil {
			return nil, err
		}
	}

	return automations, nil
}

func (s *AnchorService) UpdateAutomation(ctx context.Context, userID string, automation *model.Automation) (*model.Automation, error) {
	existing, err := s.repo.Automation(ctx, userID, automation.ID)
	if err != nil {
		return nil, fmt.Errorf("load automation for update: %w", err)
	}

	automation.UserID = userID
	automation.AutomationType = existing.AutomationType
	automation.CreatedAt = existing.CreatedAt
	automation.UpdatedAt = timestamp.From(s.clock.Now())
	if err := validateAutomation(automation); err != nil {
		return nil, err
	}

	if automation.AutomationType == model.AutomationTypeReminder {
		settings, settingsErr := s.Settings(ctx, userID)
		if settingsErr != nil {
			return nil, settingsErr
		}

		next, nextErr := NextScheduleInstant(automation.Schedule, settings.HomeTimezone, s.clock.Now())
		if nextErr != nil {
			return nil, nextErr
		}

		automation.NextDueAt = timestamp.PtrFrom(timePointer(next))
	}

	updated, err := s.repo.UpdateAutomation(ctx, automation)
	if err != nil {
		return nil, fmt.Errorf("update automation: %w", err)
	}
	if err := s.repo.ReplaceAutomationExceptions(ctx, userID, automation.ID, automation.ExceptionDates, automation.UpdatedAt); err != nil {
		return nil, fmt.Errorf("update automation exceptions: %w", err)
	}
	updated.ExceptionDates = append([]string(nil), automation.ExceptionDates...)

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
				return fmt.Errorf("cancel automation receipt before deletion: %w", cancelErr)
			}
		}
	}

	if err := s.repo.DeleteAutomation(ctx, userID, automationID); err != nil {
		return fmt.Errorf("delete automation: %w", err)
	}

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

	return nil
}

type TriggerInput struct {
	IdempotencyKey    string
	Title             string
	Message           string
	SourceURL         *string
	SourceLabel       *string
	ExternalReference *model.ExternalReference
	IsTest            bool
	Scheduled         bool
	DueAt             *timestamp.Time
}

func (s *AnchorService) Trigger(ctx context.Context, userID, automationID string, input TriggerInput) (*model.NotificationOccurrence, bool, error) {
	automation, err := s.repo.Automation(ctx, userID, automationID)
	if err != nil {
		return nil, false, fmt.Errorf("load automation for trigger: %w", err)
	}

	if automation.State != model.AutomationStateActive {
		return nil, false, ErrAutomationInactive
	}

	if !input.IsTest && !input.Scheduled && automation.AutomationType != model.AutomationTypeAPITrigger {
		return nil, false, ErrWrongAutomationType
	}

	if input.IsTest && input.Title == "" && automation.Title != nil {
		input.Title = *automation.Title
		input.Message = *automation.Message
		input.SourceURL = automation.SourceURL
		input.SourceLabel = automation.SourceLabel
	}

	if err := validateContent(input.Title, input.Message, input.SourceURL); err != nil {
		return nil, false, err
	}

	hash, err := canonicalTriggerHash(input)
	if err != nil {
		return nil, false, fmt.Errorf("hash trigger request: %w", err)
	}

	if input.IdempotencyKey != "" {
		existing, lookupErr := s.repo.OccurrenceByIdempotency(ctx, userID, automationID, input.IdempotencyKey)
		switch {
		case lookupErr == nil:
			if existing.CanonicalRequestHash == nil || *existing.CanonicalRequestHash != hash {
				return nil, false, repository.ErrIdempotencyConflict
			}

			return existing, true, nil
		case !errors.Is(lookupErr, repository.ErrOccurrenceNotFound):
			return nil, false, fmt.Errorf("check trigger idempotency: %w", lookupErr)
		}
	}

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, false, err
	}

	now := timestamp.From(s.clock.Now())
	if input.Scheduled && !automation.OverlapEnabled {
		previous, previousErr := s.repo.LatestOccurrenceForAutomation(ctx, userID, automationID)
		if previousErr == nil && !previous.Terminal() {
			if _, updateErr := s.repo.UpdateOccurrenceState(ctx, userID, previous.ID,
				[]model.OccurrenceState{model.OccurrenceQueued, model.OccurrenceActive, model.OccurrenceSnoozed},
				model.OccurrenceMissed, now, nil, nil); updateErr != nil {
				return nil, false, fmt.Errorf("supersede prior occurrence: %w", updateErr)
			}
			if _, cancelErr := s.repo.CancelOccurrenceDeliveries(ctx, userID, previous.ID, now); cancelErr != nil {
				return nil, false, fmt.Errorf("cancel superseded occurrence deliveries: %w", cancelErr)
			}
		} else if previousErr != nil && !errors.Is(previousErr, repository.ErrOccurrenceNotFound) {
			return nil, false, fmt.Errorf("load prior occurrence for supersession: %w", previousErr)
		}
	}

	dueAt := now
	if input.DueAt != nil {
		dueAt = *input.DueAt
	}
	state := model.OccurrenceQueued
	if !input.IsTest && automation.CooldownSeconds > 0 {
		latest, latestErr := s.repo.LatestOccurrenceForAutomation(ctx, userID, automationID)
		if latestErr == nil && now.Before(latest.CreatedAt.Add(time.Duration(automation.CooldownSeconds)*time.Second).Time) {
			state = model.OccurrenceSuppressed
		} else if latestErr != nil && !errors.Is(latestErr, repository.ErrOccurrenceNotFound) {
			return nil, false, fmt.Errorf("check trigger cooldown: %w", latestErr)
		}
	}

	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) && automation.InitialUrgency != model.UrgencyEmergency {
		state = model.OccurrenceSuppressed
	}

	id, publicID := repository.NewOccurrenceID()
	occurrence := &model.NotificationOccurrence{
		ID: id, PublicID: publicID, UserID: userID, AutomationID: automationID,
		AutomationType: automation.AutomationType, IsTest: input.IsTest,
		Title: input.Title, Message: input.Message, SourceURL: input.SourceURL,
		SourceLabel:         input.SourceLabel,
		ExternalReference:   model.JSONExternalReference{Reference: input.ExternalReference},
		ResponseRequirement: automation.ResponseRequirement, InitialUrgency: automation.InitialUrgency,
		CurrentUrgency: automation.InitialUrgency, MaximumUrgency: automation.MaximumUrgency,
		DeliveryWindowStart: automation.DeliveryWindowStart, DeliveryWindowEnd: automation.DeliveryWindowEnd,
		SkipEnabled: automation.SkipEnabled, SnoozeEnabled: automation.SnoozeEnabled,
		RepeatSeconds: automation.RepeatSeconds, CompletionGraceSeconds: automation.CompletionGraceSeconds,
		EscalationThreshold: automation.EscalationThreshold, MaximumPrompts: automation.MaximumPrompts,
		State: state, ConfiguredTimezone: settings.HomeTimezone, DueAt: dueAt,
		CreatedAt: now, UpdatedAt: now,
	}

	if input.IdempotencyKey != "" {
		occurrence.IdempotencyKey = &input.IdempotencyKey
		occurrence.CanonicalRequestHash = &hash
	}

	if automation.DeadlineSeconds != nil {
		occurrence.DeadlineAt = timestamp.Ptr(now.Add(time.Duration(*automation.DeadlineSeconds) * time.Second).Time)
	}

	if state == model.OccurrenceSuppressed {
		occurrence.SuppressedAt = &now
	} else {
		occurrence.NextPromptAt = &now
	}

	if err := s.repo.CreateOccurrence(ctx, occurrence); err != nil {
		if input.IdempotencyKey != "" {
			existing, lookupErr := s.repo.OccurrenceByIdempotency(ctx, userID, automationID, input.IdempotencyKey)
			if lookupErr == nil && existing.CanonicalRequestHash != nil && *existing.CanonicalRequestHash == hash {
				return existing, true, nil
			}
		}

		return nil, false, fmt.Errorf("persist triggered occurrence: %w", err)
	}

	return occurrence, false, nil
}

func (s *AnchorService) Occurrence(ctx context.Context, userID, occurrenceID string) (*model.NotificationOccurrence, error) {
	occurrence, err := s.repo.Occurrence(ctx, userID, occurrenceID)
	if err != nil {
		return nil, fmt.Errorf("get occurrence: %w", err)
	}
	attempts, err := s.repo.DeliveryAttempts(ctx, userID, occurrenceID)
	if err != nil {
		return nil, fmt.Errorf("get occurrence delivery attempts: %w", err)
	}
	occurrence.DeliveryAttempts = make([]model.DeliveryAttemptSummary, 0, len(attempts))
	for _, attempt := range attempts {
		occurrence.DeliveryAttempts = append(occurrence.DeliveryAttempts, model.DeliveryAttemptSummary{
			DeliveryCycle: attempt.DeliveryCycle,
			AttemptNumber: attempt.AttemptNumber,
			StartedAt:     attempt.StartedAt,
			FinishedAt:    attempt.FinishedAt,
			Outcome:       attempt.Outcome,
			HTTPStatus:    attempt.HTTPStatus,
			SafeErrorCode: attempt.SafeErrorCode,
		})
	}

	return occurrence, nil
}

func (s *AnchorService) Occurrences(ctx context.Context, userID, state, automationID string, limit, offset int) ([]*model.NotificationOccurrence, error) {
	occurrences, err := s.repo.Occurrences(ctx, userID, state, automationID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list occurrences: %w", err)
	}

	return occurrences, nil
}

func (s *AnchorService) Respond(ctx context.Context, userID, occurrenceID, action string, snoozedUntil *timestamp.Time, note *string) (*model.NotificationOccurrence, error) {
	occurrence, err := s.repo.Occurrence(ctx, userID, occurrenceID)
	if err != nil {
		return nil, fmt.Errorf("load occurrence for response: %w", err)
	}

	now := timestamp.From(s.clock.Now())
	from := []model.OccurrenceState{model.OccurrenceQueued, model.OccurrenceActive, model.OccurrenceSnoozed}
	var target model.OccurrenceState
	switch action {
	case "acknowledge":
		if occurrence.ResponseRequirement == model.ResponseInform {
			return nil, ErrInvalidOccurrenceAction
		}
		if occurrence.ResponseRequirement == model.ResponseComplete {
			nextPrompt := now.Add(time.Duration(occurrence.CompletionGraceSeconds) * time.Second)
			updated, updateErr := s.repo.RecordProviderAcknowledgment(
				ctx, userID, occurrenceID, false, now, nextPrompt,
			)
			if updateErr != nil {
				return nil, fmt.Errorf("record completion acknowledgment: %w", updateErr)
			}
			if _, cancelErr := s.repo.CancelOccurrenceDeliveries(ctx, userID, occurrenceID, now); cancelErr != nil {
				return nil, fmt.Errorf("cancel acknowledged delivery cycle: %w", cancelErr)
			}

			return updated, nil
		} else {
			target = model.OccurrenceAcknowledged
		}
	case "complete":
		if occurrence.ResponseRequirement != model.ResponseComplete {
			return nil, ErrInvalidOccurrenceAction
		}
		target = model.OccurrenceCompleted
	case "snooze":
		if occurrence.ResponseRequirement == model.ResponseInform || !occurrence.SnoozeEnabled {
			return nil, ErrInvalidOccurrenceAction
		}
		if snoozedUntil == nil || !snoozedUntil.After(now.Time) {
			return nil, ErrInvalidSnoozeTime
		}
		target = model.OccurrenceSnoozed
	case "skip":
		if !occurrence.SkipEnabled {
			return nil, ErrInvalidOccurrenceAction
		}
		target = model.OccurrenceSkipped
	case "cancel":
		target = model.OccurrenceCanceled
	default:
		return nil, ErrInvalidOccurrenceAction
	}

	updated, err := s.repo.UpdateOccurrenceState(ctx, userID, occurrenceID, from, target, now, snoozedUntil, note)
	if err != nil {
		return nil, fmt.Errorf("apply occurrence response: %w", err)
	}
	if _, cancelErr := s.repo.CancelOccurrenceDeliveries(ctx, userID, occurrenceID, now); cancelErr != nil {
		return nil, fmt.Errorf("cancel responded delivery cycle: %w", cancelErr)
	}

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
		automation.EscalationThreshold < 1 || automation.MaximumPrompts < automation.EscalationThreshold {
		return fmt.Errorf("%w: invalid repetition bounds", ErrInvalidAutomation)
	}

	if automation.DeadlineSeconds != nil && *automation.DeadlineSeconds <= 0 {
		return fmt.Errorf("%w: deadline must be positive", ErrInvalidAutomation)
	}

	seenExceptionDates := make(map[string]struct{}, len(automation.ExceptionDates))
	for _, date := range automation.ExceptionDates {
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return fmt.Errorf("%w: exception_dates must use YYYY-MM-DD", ErrInvalidAutomation)
		}
		if _, exists := seenExceptionDates[date]; exists {
			return fmt.Errorf("%w: duplicate exception date", ErrInvalidAutomation)
		}
		seenExceptionDates[date] = struct{}{}
	}

	if (automation.DeliveryWindowStart == nil) != (automation.DeliveryWindowEnd == nil) {
		return fmt.Errorf("%w: complete delivery window is required", ErrInvalidAutomation)
	}

	if automation.DeliveryWindowStart != nil {
		if err := validateClockPair(*automation.DeliveryWindowStart, *automation.DeliveryWindowEnd); err != nil {
			return err
		}
	}

	switch automation.AutomationType {
	case model.AutomationTypeReminder:
		if automation.Title == nil || automation.Message == nil {
			return fmt.Errorf("%w: reminder content is required", ErrInvalidAutomation)
		}
		if err := validateContent(*automation.Title, *automation.Message, automation.SourceURL); err != nil {
			return err
		}
		if err := ValidateSchedule(automation.Schedule); err != nil {
			return err
		}
	case model.AutomationTypeAPITrigger:
		if automation.Title != nil || automation.Message != nil || automation.Schedule.Kind != "" {
			return fmt.Errorf("%w: API triggers cannot store content or schedules", ErrInvalidAutomation)
		}
	default:
		return fmt.Errorf("%w: unsupported automation type", ErrInvalidAutomation)
	}

	return nil
}

func (s *AnchorService) hydrateAutomationExceptions(ctx context.Context, automation *model.Automation) error {
	dates, err := s.repo.AutomationExceptions(ctx, automation.UserID, automation.ID)
	if err != nil {
		return fmt.Errorf("load automation exceptions: %w", err)
	}
	automation.ExceptionDates = dates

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

func canonicalTriggerHash(input TriggerInput) (string, error) {
	payload := struct {
		Title             string                   `json:"title"`
		Message           string                   `json:"message"`
		SourceURL         *string                  `json:"source_url,omitempty"`
		SourceLabel       *string                  `json:"source_label,omitempty"`
		ExternalReference *model.ExternalReference `json:"external_reference,omitempty"`
	}{
		Title: input.Title, Message: input.Message, SourceURL: input.SourceURL,
		SourceLabel: input.SourceLabel, ExternalReference: input.ExternalReference,
	}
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
	if automation.EscalationThreshold == 0 {
		automation.EscalationThreshold = settings.DefaultEscalationThreshold
	}
	if automation.MaximumPrompts == 0 {
		automation.MaximumPrompts = settings.DefaultMaximumPrompts
	}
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
