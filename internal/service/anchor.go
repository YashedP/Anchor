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
	ErrRuleInactive            = errors.New("notification rule is not active")
	ErrWrongTriggerSource      = errors.New("notification rule has the wrong trigger source")
	ErrInvalidRule             = errors.New("invalid notification rule")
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
		return nil, fmt.Errorf("%w: invalid home_timezone", ErrInvalidRule)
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
		return nil, fmt.Errorf("%w: invalid delivery defaults", ErrInvalidRule)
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
		return nil, fmt.Errorf("%w: both Pushover credentials are required", ErrInvalidRule)
	}

	if input.PushoverApplicationToken != nil {
		token := strings.TrimSpace(*input.PushoverApplicationToken)
		userKey := strings.TrimSpace(*input.PushoverUserKey)
		if !validPushoverCredential(token) || !validPushoverCredential(userKey) {
			return nil, fmt.Errorf("%w: invalid Pushover credential format", ErrInvalidRule)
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
		if err := s.recomputeScheduledRules(ctx, userID, updated.HomeTimezone, now); err != nil {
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

func (s *AnchorService) recomputeScheduledRules(
	ctx context.Context,
	userID, timezone string,
	now timestamp.Time,
) error {
	for offset := 0; ; offset += 100 {
		rules, err := s.repo.Rules(ctx, userID, "", string(model.TriggerSourceSchedule), 100, offset)
		if err != nil {
			return fmt.Errorf("list scheduled rules for timezone change: %w", err)
		}
		for _, rule := range rules {
			next, nextErr := NextScheduleInstant(rule.Schedule, timezone, now.Time)
			if nextErr != nil {
				return fmt.Errorf("recompute scheduled rule: %w", nextErr)
			}
			var nextTimestamp *timestamp.Time
			if !next.IsZero() {
				nextTimestamp = timestamp.Ptr(next)
			}
			if updateErr := s.repo.UpdateRuleNextDue(ctx, userID, rule.ID, nextTimestamp, now); updateErr != nil {
				return fmt.Errorf("save recomputed scheduled rule: %w", updateErr)
			}
		}
		if len(rules) < 100 {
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

func (s *AnchorService) CreateRule(ctx context.Context, userID string, rule *model.NotificationRule) (*model.NotificationRule, error) {
	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}

	applyRuleDefaults(rule, settings)
	if err := validateRule(rule); err != nil {
		return nil, err
	}

	now := s.clock.Now()
	rule.ID = uuid.NewString()
	rule.UserID = userID
	rule.CreatedAt = timestamp.From(now)
	rule.UpdatedAt = rule.CreatedAt
	if rule.State == "" {
		rule.State = model.RuleStatePaused
	}

	if rule.TriggerSource == model.TriggerSourceSchedule {
		next, nextErr := NextScheduleInstant(rule.Schedule, settings.HomeTimezone, now.Add(-time.Second))
		if nextErr != nil {
			return nil, nextErr
		}

		if !next.IsZero() {
			rule.NextDueAt = timestamp.Ptr(next)
		}
	}

	if err := s.repo.CreateRule(ctx, rule); err != nil {
		return nil, fmt.Errorf("create rule: %w", err)
	}
	if err := s.repo.ReplaceRuleExceptions(ctx, userID, rule.ID, rule.ExceptionDates, rule.CreatedAt); err != nil {
		_ = s.repo.DeleteRule(ctx, userID, rule.ID)

		return nil, fmt.Errorf("create rule exceptions: %w", err)
	}

	return rule, nil
}

func (s *AnchorService) Rule(ctx context.Context, userID, ruleID string) (*model.NotificationRule, error) {
	rule, err := s.repo.Rule(ctx, userID, ruleID)
	if err != nil {
		return nil, fmt.Errorf("get rule: %w", err)
	}
	if err := s.hydrateRuleExceptions(ctx, rule); err != nil {
		return nil, err
	}

	return rule, nil
}

func (s *AnchorService) Rules(ctx context.Context, userID, state, triggerSource string, limit, offset int) ([]*model.NotificationRule, error) {
	rules, err := s.repo.Rules(ctx, userID, state, triggerSource, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	for _, rule := range rules {
		if err := s.hydrateRuleExceptions(ctx, rule); err != nil {
			return nil, err
		}
	}

	return rules, nil
}

func (s *AnchorService) UpdateRule(ctx context.Context, userID string, rule *model.NotificationRule) (*model.NotificationRule, error) {
	existing, err := s.repo.Rule(ctx, userID, rule.ID)
	if err != nil {
		return nil, fmt.Errorf("load rule for update: %w", err)
	}

	rule.UserID = userID
	rule.TriggerSource = existing.TriggerSource
	rule.CreatedAt = existing.CreatedAt
	rule.UpdatedAt = timestamp.From(s.clock.Now())
	if err := validateRule(rule); err != nil {
		return nil, err
	}

	if rule.TriggerSource == model.TriggerSourceSchedule {
		settings, settingsErr := s.Settings(ctx, userID)
		if settingsErr != nil {
			return nil, settingsErr
		}

		next, nextErr := NextScheduleInstant(rule.Schedule, settings.HomeTimezone, s.clock.Now())
		if nextErr != nil {
			return nil, nextErr
		}

		rule.NextDueAt = timestamp.PtrFrom(timePointer(next))
	}

	updated, err := s.repo.UpdateRule(ctx, rule)
	if err != nil {
		return nil, fmt.Errorf("update rule: %w", err)
	}
	if err := s.repo.ReplaceRuleExceptions(ctx, userID, rule.ID, rule.ExceptionDates, rule.UpdatedAt); err != nil {
		return nil, fmt.Errorf("update rule exceptions: %w", err)
	}
	updated.ExceptionDates = append([]string(nil), rule.ExceptionDates...)

	return updated, nil
}

func (s *AnchorService) DuplicateRule(ctx context.Context, userID, ruleID string) (*model.NotificationRule, error) {
	rule, err := s.repo.Rule(ctx, userID, ruleID)
	if err != nil {
		return nil, fmt.Errorf("load rule for duplicate: %w", err)
	}

	rule.ID = ""
	rule.Name += " copy"
	rule.State = model.RuleStatePaused

	return s.CreateRule(ctx, userID, rule)
}

func (s *AnchorService) DeleteRule(ctx context.Context, userID, ruleID string) error {
	deliveries, err := s.repo.RuleActiveReceipts(ctx, userID, ruleID)
	if err != nil {
		return fmt.Errorf("list rule receipts for deletion: %w", err)
	}
	if len(deliveries) != 0 && s.provider != nil {
		token, _, credentialErr := s.PushoverCredentials(ctx, userID)
		if credentialErr != nil {
			return fmt.Errorf("load credentials for rule receipt cancellation: %w", credentialErr)
		}
		for _, delivery := range deliveries {
			if delivery.ProviderReceipt == nil {
				continue
			}
			if cancelErr := s.provider.Cancel(ctx, token, *delivery.ProviderReceipt); cancelErr != nil {
				return fmt.Errorf("cancel rule receipt before deletion: %w", cancelErr)
			}
		}
	}

	if err := s.repo.DeleteRule(ctx, userID, ruleID); err != nil {
		return fmt.Errorf("delete rule: %w", err)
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

func (s *AnchorService) Trigger(ctx context.Context, userID, ruleID string, input TriggerInput) (*model.NotificationOccurrence, bool, error) {
	rule, err := s.repo.Rule(ctx, userID, ruleID)
	if err != nil {
		return nil, false, fmt.Errorf("load rule for trigger: %w", err)
	}

	if rule.State != model.RuleStateActive {
		return nil, false, ErrRuleInactive
	}

	if !input.IsTest && !input.Scheduled && rule.TriggerSource != model.TriggerSourceAPI {
		return nil, false, ErrWrongTriggerSource
	}

	if input.IsTest && input.Title == "" && rule.Title != nil {
		input.Title = *rule.Title
		input.Message = *rule.Message
		input.SourceURL = rule.SourceURL
		input.SourceLabel = rule.SourceLabel
	}

	if err := validateContent(input.Title, input.Message, input.SourceURL); err != nil {
		return nil, false, err
	}

	hash, err := canonicalTriggerHash(input)
	if err != nil {
		return nil, false, fmt.Errorf("hash trigger request: %w", err)
	}

	if input.IdempotencyKey != "" {
		existing, lookupErr := s.repo.OccurrenceByIdempotency(ctx, userID, ruleID, input.IdempotencyKey)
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
	if input.Scheduled && !rule.OverlapEnabled {
		previous, previousErr := s.repo.LatestOccurrenceForRule(ctx, userID, ruleID)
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
	if !input.IsTest && rule.CooldownSeconds > 0 {
		latest, latestErr := s.repo.LatestOccurrenceForRule(ctx, userID, ruleID)
		if latestErr == nil && now.Before(latest.CreatedAt.Add(time.Duration(rule.CooldownSeconds)*time.Second).Time) {
			state = model.OccurrenceSuppressed
		} else if latestErr != nil && !errors.Is(latestErr, repository.ErrOccurrenceNotFound) {
			return nil, false, fmt.Errorf("check trigger cooldown: %w", latestErr)
		}
	}

	if settings.GlobalPauseUntil != nil && settings.GlobalPauseUntil.After(now.Time) && rule.InitialUrgency != model.UrgencyEmergency {
		state = model.OccurrenceSuppressed
	}

	id, publicID := repository.NewOccurrenceID()
	occurrence := &model.NotificationOccurrence{
		ID: id, PublicID: publicID, UserID: userID, RuleID: ruleID,
		TriggerSource: rule.TriggerSource, IsTest: input.IsTest,
		Title: input.Title, Message: input.Message, SourceURL: input.SourceURL,
		SourceLabel:         input.SourceLabel,
		ExternalReference:   model.JSONExternalReference{Reference: input.ExternalReference},
		ResponseRequirement: rule.ResponseRequirement, InitialUrgency: rule.InitialUrgency,
		CurrentUrgency: rule.InitialUrgency, MaximumUrgency: rule.MaximumUrgency,
		DeliveryWindowStart: rule.DeliveryWindowStart, DeliveryWindowEnd: rule.DeliveryWindowEnd,
		SkipEnabled: rule.SkipEnabled, SnoozeEnabled: rule.SnoozeEnabled,
		RepeatSeconds: rule.RepeatSeconds, CompletionGraceSeconds: rule.CompletionGraceSeconds,
		EscalationThreshold: rule.EscalationThreshold, MaximumPrompts: rule.MaximumPrompts,
		State: state, ConfiguredTimezone: settings.HomeTimezone, DueAt: dueAt,
		CreatedAt: now, UpdatedAt: now,
	}

	if input.IdempotencyKey != "" {
		occurrence.IdempotencyKey = &input.IdempotencyKey
		occurrence.CanonicalRequestHash = &hash
	}

	if rule.DeadlineSeconds != nil {
		occurrence.DeadlineAt = timestamp.Ptr(now.Add(time.Duration(*rule.DeadlineSeconds) * time.Second).Time)
	}

	if state == model.OccurrenceSuppressed {
		occurrence.SuppressedAt = &now
	} else {
		occurrence.NextPromptAt = &now
	}

	if err := s.repo.CreateOccurrence(ctx, occurrence); err != nil {
		if input.IdempotencyKey != "" {
			existing, lookupErr := s.repo.OccurrenceByIdempotency(ctx, userID, ruleID, input.IdempotencyKey)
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

func (s *AnchorService) Occurrences(ctx context.Context, userID, state, ruleID string, limit, offset int) ([]*model.NotificationOccurrence, error) {
	occurrences, err := s.repo.Occurrences(ctx, userID, state, ruleID, limit, offset)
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

func validateRule(rule *model.NotificationRule) error {
	if strings.TrimSpace(rule.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidRule)
	}

	if !containsRuleState(rule.State) || !containsResponse(rule.ResponseRequirement) ||
		!containsUrgency(rule.InitialUrgency) || !containsUrgency(rule.MaximumUrgency) {
		return fmt.Errorf("%w: unsupported rule value", ErrInvalidRule)
	}

	if urgencyRank(rule.MaximumUrgency) < urgencyRank(rule.InitialUrgency) {
		return fmt.Errorf("%w: maximum urgency is below initial urgency", ErrInvalidRule)
	}

	if rule.MaximumUrgency == model.UrgencyEmergency && rule.InitialUrgency != model.UrgencyEmergency &&
		!rule.EmergencyEscalationEnabled {
		return fmt.Errorf("%w: emergency escalation requires explicit opt-in", ErrInvalidRule)
	}

	if rule.RepeatSeconds < 60 || rule.CompletionGraceSeconds < 60 ||
		rule.EscalationThreshold < 1 || rule.MaximumPrompts < rule.EscalationThreshold {
		return fmt.Errorf("%w: invalid repetition bounds", ErrInvalidRule)
	}

	if rule.DeadlineSeconds != nil && *rule.DeadlineSeconds <= 0 {
		return fmt.Errorf("%w: deadline must be positive", ErrInvalidRule)
	}

	seenExceptionDates := make(map[string]struct{}, len(rule.ExceptionDates))
	for _, date := range rule.ExceptionDates {
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return fmt.Errorf("%w: exception_dates must use YYYY-MM-DD", ErrInvalidRule)
		}
		if _, exists := seenExceptionDates[date]; exists {
			return fmt.Errorf("%w: duplicate exception date", ErrInvalidRule)
		}
		seenExceptionDates[date] = struct{}{}
	}

	if (rule.DeliveryWindowStart == nil) != (rule.DeliveryWindowEnd == nil) {
		return fmt.Errorf("%w: complete delivery window is required", ErrInvalidRule)
	}

	if rule.DeliveryWindowStart != nil {
		if err := validateClockPair(*rule.DeliveryWindowStart, *rule.DeliveryWindowEnd); err != nil {
			return err
		}
	}

	switch rule.TriggerSource {
	case model.TriggerSourceSchedule:
		if rule.Title == nil || rule.Message == nil {
			return fmt.Errorf("%w: scheduled content is required", ErrInvalidRule)
		}
		if err := validateContent(*rule.Title, *rule.Message, rule.SourceURL); err != nil {
			return err
		}
		if err := ValidateSchedule(rule.Schedule); err != nil {
			return err
		}
	case model.TriggerSourceAPI:
		if rule.Title != nil || rule.Message != nil || rule.Schedule.Kind != "" {
			return fmt.Errorf("%w: API rules cannot store content or schedules", ErrInvalidRule)
		}
	default:
		return fmt.Errorf("%w: unsupported trigger source", ErrInvalidRule)
	}

	return nil
}

func (s *AnchorService) hydrateRuleExceptions(ctx context.Context, rule *model.NotificationRule) error {
	dates, err := s.repo.RuleExceptions(ctx, rule.UserID, rule.ID)
	if err != nil {
		return fmt.Errorf("load rule exceptions: %w", err)
	}
	rule.ExceptionDates = dates

	return nil
}

func validateContent(title, message string, sourceURL *string) error {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(message) == "" {
		return fmt.Errorf("%w: title and message are required", ErrInvalidRule)
	}

	if utf8.RuneCountInString(title) > maxNotificationTitleCharacters ||
		utf8.RuneCountInString(message) > maxNotificationMessageCharacters ||
		!utf8.ValidString(title) || !utf8.ValidString(message) {
		return fmt.Errorf("%w: notification content exceeds Pushover limits", ErrInvalidRule)
	}

	if sourceURL != nil {
		parsed, err := url.Parse(*sourceURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
			return fmt.Errorf("%w: source_url must use HTTPS", ErrInvalidRule)
		}
	}

	return nil
}

func validateClockPair(start, end string) error {
	if _, _, err := parseClock(start); err != nil {
		return fmt.Errorf("%w: invalid time", ErrInvalidRule)
	}
	if _, _, err := parseClock(end); err != nil {
		return fmt.Errorf("%w: invalid time", ErrInvalidRule)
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

func applyRuleDefaults(rule *model.NotificationRule, settings *model.AnchorSettings) {
	if rule.ResponseRequirement == "" {
		rule.ResponseRequirement = model.ResponseInform
	}
	if rule.InitialUrgency == "" {
		rule.InitialUrgency = model.UrgencyRoutine
	}
	if rule.MaximumUrgency == "" {
		rule.MaximumUrgency = rule.InitialUrgency
	}
	if rule.RepeatSeconds == 0 {
		rule.RepeatSeconds = settings.DefaultRepeatSeconds
	}
	if rule.CompletionGraceSeconds == 0 {
		rule.CompletionGraceSeconds = settings.DefaultCompletionGrace
	}
	if rule.EscalationThreshold == 0 {
		rule.EscalationThreshold = settings.DefaultEscalationThreshold
	}
	if rule.MaximumPrompts == 0 {
		rule.MaximumPrompts = settings.DefaultMaximumPrompts
	}
}

func containsRuleState(value model.RuleState) bool {
	return value == model.RuleStateActive || value == model.RuleStatePaused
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
