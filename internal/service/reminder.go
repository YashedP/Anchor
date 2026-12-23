package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

var (
	ErrInvalidReminder           = errors.New("invalid reminder")
	ErrInvalidReminderLocalDueAt = errors.New("invalid reminder local due time")
	ErrInvalidReminderCursor     = errors.New("invalid reminder cursor")
	ErrReminderStarted           = errors.New("reminder occurrence has started")
	ErrInvalidBirthdayPolicy     = errors.New("invalid birthday policy")
)

const (
	maxReminderRecomputeAttempts = 8
	sortCreatedAt                = "created_at"
	sortDueAt                    = "due_at"
)

type ReminderInput struct {
	IdempotencyKey               string                     `json:"idempotency_key"`
	Kind                         model.ReminderKind         `json:"kind"`
	Name                         string                     `json:"name"`
	State                        model.AutomationState      `json:"state"`
	Message                      *string                    `json:"message,omitempty"`
	DueAt                        *timestamp.Time            `json:"due_at,omitempty"`
	LocalDueAt                   *string                    `json:"local_due_at,omitempty"`
	Birthday                     *model.BirthdayDate        `json:"birthday,omitempty"`
	Expiration                   *model.ExpirationReminder  `json:"expiration,omitempty"`
	ResponseRequirement          *model.ResponseRequirement `json:"response_requirement,omitempty"`
	InitialUrgency               *model.Urgency             `json:"initial_urgency,omitempty"`
	MaximumUrgency               *model.Urgency             `json:"maximum_urgency,omitempty"`
	EmergencyEscalationEnabled   bool                       `json:"emergency_escalation_enabled"`
	SkipEnabled                  *bool                      `json:"skip_enabled,omitempty"`
	SnoozeEnabled                *bool                      `json:"snooze_enabled,omitempty"`
	RepeatSeconds                *int                       `json:"repeat_seconds,omitempty"`
	CompletionGraceSeconds       *int                       `json:"completion_grace_seconds,omitempty"`
	ImportantEscalationThreshold *int                       `json:"important_escalation_threshold,omitempty"`
	EmergencyEscalationThreshold *int                       `json:"emergency_escalation_threshold,omitempty"`
	MaximumPrompts               *int                       `json:"maximum_prompts,omitempty"`
	DeadlineSeconds              *int                       `json:"deadline_seconds,omitempty"`
	DeliveryWindowStart          *string                    `json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string                    `json:"delivery_window_end,omitempty"`
}

type ReminderListInput struct {
	Kind      model.ReminderKind
	Status    model.AutomationStatus
	Search    string
	Sort      string
	Direction string
	Limit     int
	Cursor    string
}

type ReminderListPage struct {
	Items          []*model.Reminder `json:"items"`
	Limit          int               `json:"limit"`
	TotalCount     int               `json:"total_count"`
	NextCursor     string            `json:"next_cursor,omitempty"`
	PreviousCursor string            `json:"previous_cursor,omitempty"`
}

type reminderCursor struct {
	Version     int             `json:"v"`
	Move        string          `json:"move"`
	Fingerprint string          `json:"fingerprint"`
	PageStart   int             `json:"page_start"`
	CreatedAt   timestamp.Time  `json:"created_at"`
	DueAt       *timestamp.Time `json:"due_at,omitempty"`
	Date        string          `json:"date,omitempty"`
	ID          string          `json:"id"`
}

func (s *AnchorService) CreateReminder(
	ctx context.Context,
	userID string,
	input ReminderInput,
) (*model.Reminder, bool, error) {
	normalizeReminderInput(&input)

	hash, err := canonicalReminderHash(input)
	if err != nil {
		return nil, false, fmt.Errorf("hash reminder request: %w", err)
	}

	if existing, replayed, lookupErr := s.repo.ReminderByIdempotency(ctx, userID, input.IdempotencyKey, hash); lookupErr != nil {
		return nil, false, fmt.Errorf("look up reminder idempotency: %w", lookupErr)
	} else if replayed {
		reminderKeySeen(ctx, existing)

		return existing, true, nil
	}

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, false, err
	}

	if err := resolveReminderLocalDueAt(&input, settings.HomeTimezone, s.clock.Now()); err != nil {
		return nil, false, err
	}

	if input.Expiration != nil {
		normalizeExpirationInput(input.Expiration)
	}

	validationNow, err := reminderValidationTime(settings.HomeTimezone, s.clock.Now())
	if err != nil {
		return nil, false, err
	}

	if err := validateReminderInput(input, validationNow, true); err != nil {
		return nil, false, err
	}

	if input.State == model.AutomationStateActive {
		if err := s.requireDeliveryIntegration(ctx, userID); err != nil {
			return nil, false, err
		}
	}

	now := timestamp.From(s.clock.Now())

	reminder := &model.Reminder{
		ID: uuid.NewString(), UserID: userID, Kind: input.Kind, Name: input.Name,
		State: input.State, Message: input.Message, DueAt: input.DueAt, Birthday: input.Birthday,
		CreatedAt: now, UpdatedAt: now,
	}
	if reminder.State == "" {
		reminder.State = model.AutomationStateActive
	}

	policyID := ""

	switch reminder.Kind {
	case model.ReminderKindOneTime:
		policy := oneTimeReminderPolicy(input, settings)
		if err := validateNotificationPolicy(notificationPolicyFromDocument(policy), policy.EmergencyEscalationEnabled); err != nil {
			return nil, false, err
		}

		reminder.Policy = &policy
		reminder.NextDueAt = reminder.DueAt
		policyID = "one-time-policy:" + reminder.ID
	case model.ReminderKindBirthday:
		policy := defaultBirthdayPolicy(settings.DefaultCompletionGrace)
		effectivePolicy, effectivePolicyID, policyErr := s.repo.EnsureBirthdayPolicy(ctx, userID, &policy, now)
		policyID = effectivePolicyID

		err = policyErr
		if err != nil {
			return nil, false, err
		}

		reminder.NextDueAt, err = nextBirthdayDue(reminder.Birthday, effectivePolicy.Steps, settings.HomeTimezone, s.clock.Now())
		if err != nil {
			return nil, false, err
		}
	case model.ReminderKindExpiration:
		expiration := *input.Expiration
		if expiration.CompletionGraceSeconds == 0 {
			expiration.CompletionGraceSeconds = settings.DefaultCompletionGrace
		}

		policy := &model.ExpirationPolicy{
			Version: model.AnchorDocumentVersion, Steps: slices.Clone(expiration.Steps),
			EmergencyEscalationEnabled: expiration.EmergencyEscalationEnabled,
			CompletionGraceSeconds:     expiration.CompletionGraceSeconds,
		}

		effectiveDate, effectiveErr := effectiveExpirationDate(&expiration)
		if effectiveErr != nil {
			return nil, false, effectiveErr
		}

		reminder.ExpirationDate = &effectiveDate
		reminder.ExpirationDatePrecision = &expiration.DatePrecision
		reminder.ExpirationPolicy = policy
		reminder.OccurrenceGeneration = 1

		reminder.NextDueAt, err = nextExpirationDue(effectiveDate, policy.Steps, settings.HomeTimezone, s.clock.Now())
		if err != nil {
			return nil, false, err
		}

		reminder.ScheduleDueAt = reminder.NextDueAt
		policyID = "expiration-policy:" + reminder.ID
	}

	reminder.Hydrate()

	if err := s.repo.CreateReminder(ctx, reminder, policyID, input.IdempotencyKey, hash); err != nil {
		if existing, replayed, lookupErr := s.repo.ReminderByIdempotency(ctx, userID, input.IdempotencyKey, hash); lookupErr == nil && replayed {
			reminderKeySeen(ctx, existing)

			return existing, true, nil
		}

		return nil, false, fmt.Errorf("create reminder: %w", err)
	}

	return reminder, false, nil
}

func (s *AnchorService) Reminder(ctx context.Context, userID, reminderID string) (*model.Reminder, error) {
	reminder, err := s.repo.Reminder(ctx, userID, reminderID)
	if err != nil {
		return nil, fmt.Errorf("get reminder: %w", err)
	}

	return reminder, nil
}

func (s *AnchorService) Reminders(
	ctx context.Context,
	userID string,
	input ReminderListInput,
) (*ReminderListPage, error) {
	if input.Sort == "" {
		input.Sort = sortCreatedAt
	}

	if input.Direction == "" {
		input.Direction = "desc"
		if input.Sort != sortCreatedAt {
			input.Direction = "asc"
		}
	}

	fingerprint := reminderListFingerprint(userID, input)

	cursor, hasCursor, err := decodeReminderCursor(input.Cursor, input.Sort, fingerprint)
	if err != nil {
		return nil, err
	}

	query := repository.ReminderListQuery{
		UserID: userID, Kind: input.Kind, Status: input.Status,
		Search: strings.TrimSpace(input.Search), Limit: input.Limit,
		Sort: input.Sort, Direction: input.Direction,
	}

	pageStart := 0
	if hasCursor {
		pageStart = cursor.PageStart
		query.Backward = cursor.Move == cursorMovePrevious

		primaryAt := cursor.CreatedAt
		if input.Sort == sortDueAt {
			primaryAt = *cursor.DueAt
		}

		query.Boundary = &repository.ReminderListBoundary{PrimaryAt: primaryAt, Date: cursor.Date, ID: cursor.ID}
	}

	result, err := s.repo.Reminders(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list reminders: %w", err)
	}

	page := &ReminderListPage{Items: result.Items, Limit: input.Limit, TotalCount: result.Total}
	if len(result.Items) == 0 {
		return page, nil
	}

	if pageStart > 0 {
		page.PreviousCursor, err = encodeReminderCursor(cursorMovePrevious, max(0, pageStart-input.Limit), result.Items[0], input.Sort, fingerprint)
		if err != nil {
			return nil, err
		}
	}

	if pageStart+len(result.Items) < result.Total {
		page.NextCursor, err = encodeReminderCursor(cursorMoveNext, pageStart+len(result.Items), result.Items[len(result.Items)-1], input.Sort, fingerprint)
		if err != nil {
			return nil, err
		}
	}

	return page, nil
}

func (s *AnchorService) UpdateReminder(
	ctx context.Context,
	userID string,
	reminder *model.Reminder,
	localDueAt *string,
) (*model.Reminder, error) {
	existing, err := s.repo.Reminder(ctx, userID, reminder.ID)
	if err != nil {
		return nil, fmt.Errorf("get reminder for update: %w", err)
	}

	if reminder.Kind != existing.Kind {
		return nil, fmt.Errorf("%w: kind is immutable", ErrInvalidReminder)
	}

	if reminder.Kind == model.ReminderKindOneTime && reminder.Policy == nil {
		return nil, fmt.Errorf("%w: one-time policy is required", ErrInvalidReminder)
	}

	if reminder.State == model.AutomationStateActive && existing.State != model.AutomationStateActive {
		if err := s.requireDeliveryIntegration(ctx, userID); err != nil {
			return nil, err
		}
	}

	input := reminderInputFromModel(reminder)
	if localDueAt != nil {
		input.DueAt = nil
		input.LocalDueAt = localDueAt
	}

	normalizeReminderInput(&input)

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}

	if err := resolveReminderLocalDueAt(&input, settings.HomeTimezone, s.clock.Now()); err != nil {
		return nil, err
	}

	if existing.Kind == model.ReminderKindOneTime && existing.NextDueAt == nil &&
		(input.DueAt == nil || existing.DueAt == nil || input.DueAt.Equal(existing.DueAt.Time)) {
		return nil, ErrReminderStarted
	}

	if input.Expiration != nil {
		normalizeExpirationInput(input.Expiration)
		reminder.Expiration = input.Expiration
	}

	validationNow, err := reminderValidationTime(settings.HomeTimezone, s.clock.Now())
	if err != nil {
		return nil, err
	}

	if err := validateReminderInput(input, validationNow, false); err != nil {
		return nil, err
	}

	reminder.Name = input.Name
	reminder.Message = input.Message
	reminder.DueAt = input.DueAt

	reminder.UserID = userID
	reminder.CreatedAt = existing.CreatedAt
	reminder.OccurrenceGeneration = existing.OccurrenceGeneration

	reminder.UpdatedAt = timestamp.From(s.clock.Now())
	switch reminder.Kind {
	case model.ReminderKindOneTime:
		reminder.NextDueAt = reminder.DueAt
		reminder.ScheduleDueAt = reminder.DueAt
	case model.ReminderKindBirthday:
		policy, policyErr := s.BirthdayPolicy(ctx, userID)
		if policyErr != nil {
			return nil, policyErr
		}

		minimumYear, boundaryErr := s.birthdayMinimumOccasionYear(ctx, reminder)
		if boundaryErr != nil {
			return nil, boundaryErr
		}

		reminder.NextDueAt, err = nextBirthdayDueAfterOccasionYear(
			reminder.Birthday, policy.Steps, settings.HomeTimezone, s.clock.Now(), minimumYear,
		)
		if err != nil {
			return nil, err
		}

		reminder.ScheduleDueAt = reminder.NextDueAt
	case model.ReminderKindExpiration:
		if err := s.prepareExpirationReminderUpdate(existing, reminder, settings); err != nil {
			return nil, err
		}
	}

	return s.persistReminderUpdate(ctx, userID, existing, reminder, settings)
}

func (s *AnchorService) persistReminderUpdate(
	ctx context.Context,
	userID string,
	existing, reminder *model.Reminder,
	settings *model.AnchorSettings,
) (*model.Reminder, error) {
	for attempt := range maxReminderRecomputeAttempts {
		updated, updateErr := s.repo.UpdateReminder(ctx, reminder, existing.Revision)
		if updateErr == nil {
			return updated, nil
		}

		if reminder.Kind != model.ReminderKindExpiration || !errors.Is(updateErr, repository.ErrNotificationConflict) {
			return nil, fmt.Errorf("update reminder: %w", updateErr)
		}

		if attempt == maxReminderRecomputeAttempts-1 {
			return nil, fmt.Errorf("update expiration reminder after conflicts: %w", updateErr)
		}

		reloaded, err := s.repo.Reminder(ctx, userID, reminder.ID)
		if err != nil {
			return nil, fmt.Errorf("reload expiration reminder after conflict: %w", err)
		}

		existing = reloaded

		reminder.OccurrenceGeneration = existing.OccurrenceGeneration
		reminder.CreatedAt = existing.CreatedAt
		reminder.UpdatedAt = timestamp.From(s.clock.Now())

		if err := s.prepareExpirationReminderUpdate(existing, reminder, settings); err != nil {
			return nil, err
		}
	}

	return nil, fmt.Errorf("update expiration reminder: %w", repository.ErrNotificationConflict)
}

func (s *AnchorService) prepareExpirationReminderUpdate(
	existing, reminder *model.Reminder,
	settings *model.AnchorSettings,
) error {
	definitionChanged := !sameExpirationDefinition(existing.Expiration, reminder.Expiration)
	started := existing.ScheduleDueAt == nil

	expiration := *reminder.Expiration
	if expiration.CompletionGraceSeconds == 0 {
		expiration.CompletionGraceSeconds = settings.DefaultCompletionGrace
	}

	effectiveDate, err := effectiveExpirationDate(&expiration)
	if err != nil {
		return err
	}

	reminder.ExpirationDate = &effectiveDate
	reminder.ExpirationDatePrecision = &expiration.DatePrecision

	reminder.ExpirationPolicy = &model.ExpirationPolicy{
		Version: model.AnchorDocumentVersion, Steps: slices.Clone(expiration.Steps),
		EmergencyEscalationEnabled: expiration.EmergencyEscalationEnabled,
		CompletionGraceSeconds:     expiration.CompletionGraceSeconds,
	}
	if started && definitionChanged {
		reminder.OccurrenceGeneration++
	}

	if started && !definitionChanged {
		reminder.ScheduleDueAt = nil

		return nil
	}

	next, err := nextExpirationDue(effectiveDate, expiration.Steps, settings.HomeTimezone, s.clock.Now())
	if err != nil {
		return err
	}

	reminder.NextDueAt = next
	reminder.ScheduleDueAt = next

	return nil
}

func (s *AnchorService) DeleteReminder(ctx context.Context, userID, reminderID string) error {
	deliveries, err := s.repo.RuleActiveReceipts(ctx, userID, reminderID)
	if err != nil {
		return fmt.Errorf("list reminder receipts for deletion: %w", err)
	}

	if len(deliveries) != 0 && s.provider != nil {
		token, _, credentialErr := s.PushoverCredentials(ctx, userID)
		if credentialErr != nil {
			return fmt.Errorf("load credentials for reminder receipt cancellation: %w", credentialErr)
		}

		for _, delivery := range deliveries {
			if delivery.ProviderReceipt != nil {
				if cancelErr := s.provider.Cancel(ctx, token, *delivery.ProviderReceipt); cancelErr != nil {
					return fmt.Errorf("%w: %w", ErrAutomationProviderCancel, cancelErr)
				}
			}
		}
	}

	if err := s.repo.DeleteReminder(ctx, userID, reminderID, timestamp.From(s.clock.Now())); err != nil {
		return fmt.Errorf("delete reminder: %w", err)
	}

	return nil
}

func (s *AnchorService) BirthdayPolicy(ctx context.Context, userID string) (*model.BirthdayPolicyResource, error) {
	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("get birthday policy: %w", err)
	}

	policy, err := s.repo.BirthdayPolicy(ctx, userID)
	if errors.Is(err, repository.ErrBirthdayPolicyNotFound) {
		defaultPolicy := defaultBirthdayPolicy(settings.DefaultCompletionGrace)

		return birthdayPolicyResource(&defaultPolicy), nil
	}

	if err != nil {
		return nil, fmt.Errorf("load birthday policy: %w", err)
	}

	return birthdayPolicyResource(policy), nil
}

func (s *AnchorService) UpdateBirthdayPolicy(
	ctx context.Context,
	userID string,
	resource model.BirthdayPolicyResource,
) (*model.BirthdayPolicyResource, error) {
	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}

	now := timestamp.From(s.clock.Now())
	defaultPolicy := defaultBirthdayPolicy(settings.DefaultCompletionGrace)

	current, _, err := s.repo.EnsureBirthdayPolicy(ctx, userID, &defaultPolicy, now)
	if err != nil {
		return nil, fmt.Errorf("ensure birthday policy: %w", err)
	}

	policy := model.BirthdayPolicy{
		Version: model.AnchorDocumentVersion, Steps: slices.Clone(resource.Steps),
		EmergencyEscalationEnabled: resource.EmergencyEscalationEnabled,
		CompletionGraceSeconds:     resource.CompletionGraceSeconds, Revision: current.Revision + 1,
	}
	slices.SortFunc(policy.Steps, func(a, b model.BirthdayAlertStep) int {
		if a.DayOffset != b.DayOffset {
			return a.DayOffset - b.DayOffset
		}

		return strings.Compare(a.LocalTime, b.LocalTime)
	})

	if err := validateBirthdayPolicy(policy); err != nil {
		return nil, err
	}

	updated, err := s.repo.UpdateBirthdayPolicy(ctx, userID, &policy, now)
	if err != nil {
		return nil, fmt.Errorf("update birthday policy: %w", err)
	}

	moved, err := s.recomputeBirthdayReminders(ctx, userID, settings.HomeTimezone, now)
	if err != nil {
		return nil, err
	}

	if moved > 0 {
		decision.Record(ctx, decision.New(vocabulary.PromptDeferred, "birthday_policy_changed", decision.Int("count", moved)))
	}

	return birthdayPolicyResource(updated), nil
}

// recomputeBirthdayReminders returns how many next runs moved.
func (s *AnchorService) recomputeBirthdayReminders(
	ctx context.Context,
	userID, timezone string,
	now timestamp.Time,
) (int, error) {
	moved := 0

	policy, err := s.BirthdayPolicy(ctx, userID)
	if err != nil {
		return moved, err
	}

	reminders, err := s.repo.BirthdayReminders(ctx, userID)
	if err != nil {
		return moved, fmt.Errorf("list birthday reminders for recompute: %w", err)
	}

	for _, reminder := range reminders {
		reminderID := reminder.ID
		for attempt := range maxReminderRecomputeAttempts {
			if reminder.NextDueAt == nil {
				break
			}

			minimumYear, boundaryErr := s.birthdayMinimumOccasionYear(ctx, reminder)
			if boundaryErr != nil {
				return moved, boundaryErr
			}

			next, nextErr := nextBirthdayDueAfterOccasionYear(
				reminder.Birthday, policy.Steps, timezone, now.Time, minimumYear,
			)
			if nextErr != nil {
				return moved, nextErr
			}

			updateErr := s.repo.UpdateReminderNextDue(ctx, userID, reminder.ID, reminder.Kind,
				*reminder.NextDueAt, reminder.Revision, next, now)
			if updateErr == nil {
				moved += movedBy(reminder.NextDueAt, next)

				break
			}

			if !errors.Is(updateErr, repository.ErrNotificationConflict) {
				return moved, fmt.Errorf("recompute birthday reminder %s: %w", reminderID, updateErr)
			}

			reminder, err = s.repo.Reminder(ctx, userID, reminderID)
			if errors.Is(err, repository.ErrReminderNotFound) {
				break
			}

			if err != nil {
				return moved, fmt.Errorf("reload birthday reminder %s after conflict: %w", reminderID, err)
			}

			if attempt == maxReminderRecomputeAttempts-1 {
				return moved, fmt.Errorf("recompute birthday reminder %s after conflicts: %w", reminderID, repository.ErrNotificationConflict)
			}
		}
	}

	return moved, nil
}

// recomputeExpirationReminders returns how many next runs moved.
func (s *AnchorService) recomputeExpirationReminders(
	ctx context.Context,
	userID, timezone string,
	now timestamp.Time,
) (int, error) {
	moved := 0

	reminders, err := s.repo.ExpirationReminders(ctx, userID)
	if err != nil {
		return moved, fmt.Errorf("list expiration reminders for recompute: %w", err)
	}

	for _, reminder := range reminders {
		reminderID := reminder.ID
		for attempt := range maxReminderRecomputeAttempts {
			if reminder.ScheduleDueAt == nil {
				break
			}

			next, nextErr := nextExpirationDue(
				*reminder.ExpirationDate, reminder.ExpirationPolicy.Steps, timezone, now.Time,
			)
			if nextErr != nil {
				return moved, nextErr
			}

			updateErr := s.repo.UpdateReminderNextDue(ctx, userID, reminder.ID, reminder.Kind,
				*reminder.ScheduleDueAt, reminder.Revision, next, now)
			if updateErr == nil {
				moved += movedBy(reminder.ScheduleDueAt, next)

				break
			}

			if !errors.Is(updateErr, repository.ErrNotificationConflict) {
				return moved, fmt.Errorf("recompute expiration reminder %s: %w", reminderID, updateErr)
			}

			reminder, err = s.repo.Reminder(ctx, userID, reminderID)
			if errors.Is(err, repository.ErrReminderNotFound) {
				break
			}

			if err != nil {
				return moved, fmt.Errorf("reload expiration reminder %s after conflict: %w", reminderID, err)
			}

			if attempt == maxReminderRecomputeAttempts-1 {
				return moved, fmt.Errorf("recompute expiration reminder %s after conflicts: %w", reminderID, repository.ErrNotificationConflict)
			}
		}
	}

	return moved, nil
}

func (s *AnchorService) birthdayMinimumOccasionYear(ctx context.Context, reminder *model.Reminder) (int, error) {
	latest, err := s.repo.LatestNotificationForRule(ctx, reminder.UserID, reminder.ID)
	if errors.Is(err, repository.ErrNotificationNotFound) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("load latest birthday occurrence: %w", err)
	}

	if latest.ScheduleState.State == nil {
		return 0, nil
	}

	return latest.ScheduleState.State.OccasionYear + 1, nil
}

func nextBirthdayDue(
	birthday *model.BirthdayDate,
	steps []model.BirthdayAlertStep,
	timezone string,
	after time.Time,
) (*timestamp.Time, error) {
	return nextBirthdayDueAfterOccasionYear(birthday, steps, timezone, after, 0)
}

func defaultBirthdayPolicy(completionGrace int) model.BirthdayPolicy {
	return model.BirthdayPolicy{
		Version:                model.AnchorDocumentVersion,
		Steps:                  []model.BirthdayAlertStep{{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine}},
		CompletionGraceSeconds: completionGrace,
		Revision:               1,
	}
}

func birthdayPolicyResource(policy *model.BirthdayPolicy) *model.BirthdayPolicyResource {
	return &model.BirthdayPolicyResource{
		Steps: slices.Clone(policy.Steps), EmergencyEscalationEnabled: policy.EmergencyEscalationEnabled,
		CompletionGraceSeconds: policy.CompletionGraceSeconds, Revision: policy.Revision,
	}
}

func validateBirthdayPolicy(policy model.BirthdayPolicy) error {
	if len(policy.Steps) < 1 || len(policy.Steps) > 20 || policy.CompletionGraceSeconds < 60 || policy.CompletionGraceSeconds > 86400 {
		return ErrInvalidBirthdayPolicy
	}

	steps := slices.Clone(policy.Steps)
	slices.SortFunc(steps, func(a, b model.BirthdayAlertStep) int {
		if a.DayOffset != b.DayOffset {
			return a.DayOffset - b.DayOffset
		}

		return strings.Compare(a.LocalTime, b.LocalTime)
	})

	previousRank := -1

	for index, step := range steps {
		if step.DayOffset < -30 || step.DayOffset > 0 {
			return ErrInvalidBirthdayPolicy
		}

		if _, _, err := parseClock(step.LocalTime); err != nil || !containsUrgency(step.Urgency) {
			return ErrInvalidBirthdayPolicy
		}

		if index > 0 && step.DayOffset == steps[index-1].DayOffset && step.LocalTime == steps[index-1].LocalTime {
			return ErrInvalidBirthdayPolicy
		}

		rank := urgencyRank(step.Urgency)
		if rank < previousRank || (step.Urgency == model.UrgencyEmergency && index > 0 && !policy.EmergencyEscalationEnabled) {
			return ErrInvalidBirthdayPolicy
		}

		if step.Urgency == model.UrgencyEmergency && index > 0 && previousRank == 0 {
			return ErrInvalidBirthdayPolicy
		}

		previousRank = rank
	}

	policy.Steps = steps

	return nil
}

func nextBirthdayDueAfterOccasionYear(
	birthday *model.BirthdayDate,
	steps []model.BirthdayAlertStep,
	timezone string,
	after time.Time,
	minimumOccasionYear int,
) (*timestamp.Time, error) {
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid home timezone", ErrInvalidReminder)
	}

	for year := after.In(location).Year(); year <= after.In(location).Year()+2; year++ {
		if year < minimumOccasionYear || (birthday.Year != nil && year < *birthday.Year) {
			continue
		}

		month, day := time.Month(birthday.Month), birthday.Day
		if month == time.February && day == 29 && !isLeapYear(year) {
			day = 28
		}

		occasion := time.Date(year, month, day, 0, 0, 0, 0, location)

		cutoff := occasion.AddDate(0, 0, 1)
		if !after.Before(cutoff) {
			continue
		}

		first := steps[0]
		hour, minute, _ := parseClock(first.LocalTime)
		date := occasion.AddDate(0, 0, first.DayOffset)
		candidate := resolveLocalMinute(date.Year(), date.Month(), date.Day(), hour, minute, location)

		return timestamp.Ptr(candidate.UTC()), nil
	}

	return nil, fmt.Errorf("%w: no future birthday occurrence", ErrInvalidReminder)
}

func isLeapYear(year int) bool {
	return year%4 == 0 && (year%100 != 0 || year%400 == 0)
}

func birthdayOccurrenceState(
	reminder *model.Reminder,
	policy *model.BirthdayPolicyResource,
	timezone string,
	due timestamp.Time,
) (*model.CalendarScheduleState, error) {
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid home timezone", ErrInvalidReminder)
	}

	dueLocal := due.In(location)
	for year := dueLocal.Year(); year <= dueLocal.Year()+1; year++ {
		if reminder.Birthday.Year != nil && year < *reminder.Birthday.Year {
			continue
		}

		day := reminder.Birthday.Day
		if reminder.Birthday.Month == 2 && day == 29 && !isLeapYear(year) {
			day = 28
		}

		occasion := time.Date(year, time.Month(reminder.Birthday.Month), day, 0, 0, 0, 0, location)
		steps := make([]model.ResolvedBirthdayStep, 0, len(policy.Steps))
		matched := false

		for _, configured := range policy.Steps {
			hour, minute, parseErr := parseClock(configured.LocalTime)
			if parseErr != nil {
				return nil, parseErr
			}

			date := occasion.AddDate(0, 0, configured.DayOffset)

			instant := timestamp.From(resolveLocalMinute(date.Year(), date.Month(), date.Day(), hour, minute, location).UTC())
			if instant.Equal(due.Time) {
				matched = true
			}

			steps = append(steps, model.ResolvedBirthdayStep{ScheduledAt: instant, Urgency: configured.Urgency})
		}

		if matched {
			cutoff := timestamp.From(occasion.AddDate(0, 0, 1).UTC())

			return &model.CalendarScheduleState{
				Version: model.AnchorDocumentVersion, OccasionYear: year,
				OccasionDate: occasion.Format(time.DateOnly), Steps: steps, CutoffAt: cutoff,
			}, nil
		}
	}

	return nil, fmt.Errorf("%w: birthday due time does not match policy", ErrInvalidReminder)
}

func nextExpirationDue(
	date string,
	steps []model.CalendarAlertStep,
	timezone string,
	after time.Time,
) (*timestamp.Time, error) {
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid home timezone", ErrInvalidReminder)
	}

	expires, err := time.ParseInLocation(time.DateOnly, date, location)
	if err != nil {
		return nil, ErrInvalidReminder
	}

	cutoff := expires.AddDate(0, 0, 1)
	if !after.Before(cutoff) {
		return nil, fmt.Errorf("%w: expiration date has passed", ErrInvalidReminder)
	}

	first := steps[0]

	hour, minute, err := parseClock(first.LocalTime)
	if err != nil {
		return nil, ErrInvalidReminder
	}

	stepDate := expires.AddDate(0, 0, first.DayOffset)
	resolved := resolveLocalMinute(stepDate.Year(), stepDate.Month(), stepDate.Day(), hour, minute, location)

	return timestamp.Ptr(resolved.UTC()), nil
}

func expirationOccurrenceState(
	reminder *model.Reminder,
	timezone string,
	due timestamp.Time,
) (*model.CalendarScheduleState, error) {
	if reminder.ExpirationDate == nil || reminder.ExpirationPolicy == nil {
		return nil, ErrInvalidReminder
	}

	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid home timezone", ErrInvalidReminder)
	}

	expires, err := time.ParseInLocation(time.DateOnly, *reminder.ExpirationDate, location)
	if err != nil {
		return nil, ErrInvalidReminder
	}

	steps := make([]model.ResolvedCalendarStep, 0, len(reminder.ExpirationPolicy.Steps))
	matched := false

	for _, configured := range reminder.ExpirationPolicy.Steps {
		hour, minute, parseErr := parseClock(configured.LocalTime)
		if parseErr != nil {
			return nil, parseErr
		}

		stepDate := expires.AddDate(0, 0, configured.DayOffset)

		instant := timestamp.From(resolveLocalMinute(
			stepDate.Year(), stepDate.Month(), stepDate.Day(), hour, minute, location,
		).UTC())
		if instant.Equal(due.Time) {
			matched = true
		}

		steps = append(steps, model.ResolvedCalendarStep{ScheduledAt: instant, Urgency: configured.Urgency})
	}

	if !matched {
		return nil, fmt.Errorf("%w: expiration due time does not match policy", ErrInvalidReminder)
	}

	return &model.CalendarScheduleState{
		Version: model.AnchorDocumentVersion, OccasionYear: expires.Year(),
		OccasionDate: expires.Format(time.DateOnly), Steps: steps,
		CutoffAt: timestamp.From(expires.AddDate(0, 0, 1).UTC()),
	}, nil
}

func validateExpirationPolicy(expiration *model.ExpirationReminder) error {
	if expiration == nil || len(expiration.Steps) < 1 || len(expiration.Steps) > 20 ||
		expiration.CompletionGraceSeconds < 0 || expiration.CompletionGraceSeconds > 86400 ||
		(expiration.CompletionGraceSeconds > 0 && expiration.CompletionGraceSeconds < 60) {
		return ErrInvalidReminder
	}

	previousRank := -1

	for index, step := range expiration.Steps {
		if step.DayOffset < -3650 || step.DayOffset > 0 {
			return ErrInvalidReminder
		}

		if _, _, err := parseClock(step.LocalTime); err != nil || !containsUrgency(step.Urgency) {
			return ErrInvalidReminder
		}

		if index > 0 {
			previous := expiration.Steps[index-1]
			if step.DayOffset < previous.DayOffset ||
				(step.DayOffset == previous.DayOffset && step.LocalTime <= previous.LocalTime) {
				return ErrInvalidReminder
			}
		}

		rank := urgencyRank(step.Urgency)
		if rank < previousRank ||
			(step.Urgency == model.UrgencyEmergency && index > 0 && !expiration.EmergencyEscalationEnabled) ||
			(step.Urgency == model.UrgencyEmergency && index > 0 && previousRank == 0) {
			return ErrInvalidReminder
		}

		previousRank = rank
	}

	return nil
}

func sameExpirationDefinition(left, right *model.ExpirationReminder) bool {
	if left == nil || right == nil {
		return left == right
	}

	return left.Date == right.Date && left.DatePrecision == right.DatePrecision &&
		left.EmergencyEscalationEnabled == right.EmergencyEscalationEnabled &&
		left.CompletionGraceSeconds == right.CompletionGraceSeconds &&
		slices.Equal(left.Steps, right.Steps)
}

func normalizeReminderInput(input *ReminderInput) {
	input.IdempotencyKey = strings.TrimSpace(input.IdempotencyKey)

	input.Name = strings.TrimSpace(input.Name)
	if input.Message != nil {
		value := strings.TrimSpace(*input.Message)
		input.Message = &value
	} else if input.Kind == model.ReminderKindOneTime {
		input.Message = &input.Name
	}

	if input.LocalDueAt != nil {
		value := strings.TrimSpace(*input.LocalDueAt)
		input.LocalDueAt = &value
	}

	if input.Expiration != nil {
		input.Expiration.Date = strings.TrimSpace(input.Expiration.Date)
		input.Expiration.DatePrecision = model.ExpirationDatePrecision(strings.TrimSpace(string(input.Expiration.DatePrecision)))
	}

	if input.State == "" {
		input.State = model.AutomationStateActive
	}
}

func resolveReminderLocalDueAt(input *ReminderInput, timezone string, now time.Time) error {
	if input.LocalDueAt == nil {
		return nil
	}

	if input.Kind != model.ReminderKindOneTime || input.DueAt != nil || input.Birthday != nil {
		return ErrInvalidReminder
	}

	parsed, err := time.Parse("2006-01-02T15:04", *input.LocalDueAt)
	if err != nil {
		return ErrInvalidReminderLocalDueAt
	}

	location, err := time.LoadLocation(timezone)
	if err != nil {
		return fmt.Errorf("%w: invalid home timezone", ErrInvalidReminder)
	}

	resolved, exists := resolveExactLocalMinute(
		parsed.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), location,
	)
	if !exists || !resolved.After(now) {
		return ErrInvalidReminderLocalDueAt
	}

	input.DueAt = timestamp.Ptr(resolved.UTC())
	input.LocalDueAt = nil

	return nil
}

func reminderValidationTime(timezone string, now time.Time) (time.Time, error) {
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: invalid home timezone", ErrInvalidReminder)
	}

	return now.In(location), nil
}

func validateReminderInput(input ReminderInput, now time.Time, creating bool) error {
	if creating && (input.IdempotencyKey == "" || len(input.IdempotencyKey) > 200) {
		return fmt.Errorf("%w: invalid idempotency_key", ErrInvalidReminder)
	}

	nameLimit := 250
	if input.Kind == model.ReminderKindBirthday {
		nameLimit = 240
	}

	if input.Name == "" || utf8.RuneCountInString(input.Name) > nameLimit || !containsAutomationState(input.State) {
		return ErrInvalidReminder
	}

	return validateReminderKindInput(input, now)
}

func validateReminderKindInput(input ReminderInput, now time.Time) error {
	switch input.Kind {
	case model.ReminderKindOneTime:
		if input.DueAt == nil || !input.DueAt.After(now) || input.Birthday != nil || input.Expiration != nil ||
			input.Message == nil || *input.Message == "" || utf8.RuneCountInString(*input.Message) > maxNotificationMessageCharacters {
			return ErrInvalidReminder
		}
	case model.ReminderKindBirthday:
		if input.Birthday == nil || input.DueAt != nil || input.Message != nil || input.ResponseRequirement != nil ||
			input.Expiration != nil || !validBirthday(*input.Birthday, now.Year()) {
			return ErrInvalidReminder
		}
	case model.ReminderKindExpiration:
		return validateExpirationReminderInput(input, now)
	default:
		return ErrInvalidReminder
	}

	return nil
}

func validateExpirationReminderInput(input ReminderInput, now time.Time) error {
	if input.Expiration == nil || input.DueAt != nil || input.Birthday != nil || input.Message != nil ||
		hasOneTimePolicyInput(input) || validateExpirationPolicy(input.Expiration) != nil {
		return ErrInvalidReminder
	}

	effectiveDate, err := effectiveExpirationDate(input.Expiration)
	if err != nil {
		return ErrInvalidReminder
	}

	locationDate, err := time.Parse(time.DateOnly, effectiveDate)
	if err != nil {
		return ErrInvalidReminder
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if locationDate.Before(today) {
		return ErrInvalidReminder
	}

	return nil
}

func normalizeExpirationInput(expiration *model.ExpirationReminder) {
	expiration.Date = strings.TrimSpace(expiration.Date)

	expiration.DatePrecision = model.ExpirationDatePrecision(strings.TrimSpace(string(expiration.DatePrecision)))
	if expiration.DatePrecision == "" {
		expiration.DatePrecision = model.ExpirationDatePrecisionDay
	}
}

func effectiveExpirationDate(expiration *model.ExpirationReminder) (string, error) {
	if expiration == nil {
		return "", ErrInvalidReminder
	}

	switch expiration.DatePrecision {
	case model.ExpirationDatePrecisionDay:
		parsed, err := time.Parse(time.DateOnly, expiration.Date)
		if err != nil || parsed.Format(time.DateOnly) != expiration.Date {
			return "", ErrInvalidReminder
		}

		return expiration.Date, nil
	case model.ExpirationDatePrecisionMonth:
		parsed, err := time.Parse("2006-01", expiration.Date)
		if err != nil || parsed.Format("2006-01") != expiration.Date {
			return "", ErrInvalidReminder
		}

		return time.Date(parsed.Year(), parsed.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), nil
	default:
		return "", ErrInvalidReminder
	}
}

func hasOneTimePolicyInput(input ReminderInput) bool {
	return input.ResponseRequirement != nil || input.InitialUrgency != nil || input.MaximumUrgency != nil ||
		input.EmergencyEscalationEnabled || input.SkipEnabled != nil || input.SnoozeEnabled != nil ||
		input.RepeatSeconds != nil || input.CompletionGraceSeconds != nil ||
		input.ImportantEscalationThreshold != nil || input.EmergencyEscalationThreshold != nil ||
		input.MaximumPrompts != nil || input.DeadlineSeconds != nil ||
		input.DeliveryWindowStart != nil || input.DeliveryWindowEnd != nil
}

func validBirthday(birthday model.BirthdayDate, currentYear int) bool {
	if birthday.Month < 1 || birthday.Month > 12 || birthday.Day < 1 {
		return false
	}

	if birthday.Year != nil {
		if *birthday.Year < 1 || *birthday.Year > currentYear {
			return false
		}

		date := time.Date(*birthday.Year, time.Month(birthday.Month), birthday.Day, 0, 0, 0, 0, time.UTC)

		return int(date.Month()) == birthday.Month && date.Day() == birthday.Day
	}

	if birthday.Month == 2 && birthday.Day == 29 {
		return true
	}

	date := time.Date(2001, time.Month(birthday.Month), birthday.Day, 0, 0, 0, 0, time.UTC)

	return int(date.Month()) == birthday.Month && date.Day() == birthday.Day
}

func oneTimeReminderPolicy(input ReminderInput, settings *model.AnchorSettings) model.DeliveryPolicy {
	automation := &model.Automation{
		ResponseRequirement: model.ResponseComplete,
		InitialUrgency:      model.UrgencyRoutine, MaximumUrgency: model.UrgencyRoutine,
		SnoozeEnabled:                true,
		EmergencyEscalationEnabled:   input.EmergencyEscalationEnabled,
		ImportantEscalationThreshold: input.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: input.EmergencyEscalationThreshold,
		DeadlineSeconds:              input.DeadlineSeconds, DeliveryWindowStart: input.DeliveryWindowStart,
		DeliveryWindowEnd: input.DeliveryWindowEnd,
	}
	if input.ResponseRequirement != nil {
		automation.ResponseRequirement = *input.ResponseRequirement
	}

	if input.InitialUrgency != nil {
		automation.InitialUrgency = *input.InitialUrgency
		automation.MaximumUrgency = *input.InitialUrgency
	}

	if input.MaximumUrgency != nil {
		automation.MaximumUrgency = *input.MaximumUrgency
	}

	if input.SkipEnabled != nil {
		automation.SkipEnabled = *input.SkipEnabled
	}

	if input.SnoozeEnabled != nil {
		automation.SnoozeEnabled = *input.SnoozeEnabled
	}

	if input.RepeatSeconds != nil {
		automation.RepeatSeconds = *input.RepeatSeconds
	}

	if input.CompletionGraceSeconds != nil {
		automation.CompletionGraceSeconds = *input.CompletionGraceSeconds
	}

	if input.MaximumPrompts != nil {
		automation.MaximumPrompts = *input.MaximumPrompts
	}

	applyAutomationDefaults(automation, settings)

	if automation.ResponseRequirement == model.ResponseInform {
		automation.SnoozeEnabled = false
	}

	automation.PrepareDocuments()

	return automation.DeliveryPolicy
}

func notificationPolicyFromDocument(policy model.DeliveryPolicy) notificationPolicy {
	return notificationPolicy{
		ResponseRequirement: policy.ResponseRequirement, InitialUrgency: policy.InitialUrgency,
		MaximumUrgency: policy.MaximumUrgency, RepeatSeconds: policy.RepeatSeconds,
		CompletionGraceSeconds:       policy.CompletionGraceSeconds,
		ImportantEscalationThreshold: policy.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: policy.EmergencyEscalationThreshold,
		MaximumPrompts:               policy.MaximumPrompts, DeadlineSeconds: policy.DeadlineSeconds,
		DeliveryWindowStart: policy.DeliveryWindowStart, DeliveryWindowEnd: policy.DeliveryWindowEnd,
		SkipEnabled: policy.SkipEnabled, SnoozeEnabled: policy.SnoozeEnabled,
	}
}

func reminderInputFromModel(reminder *model.Reminder) ReminderInput {
	input := ReminderInput{
		Kind: reminder.Kind, Name: strings.TrimSpace(reminder.Name), State: reminder.State,
		Message: reminder.Message, DueAt: reminder.DueAt, Birthday: reminder.Birthday,
		Expiration: reminder.Expiration,
	}
	if reminder.Policy != nil {
		policy := reminder.Policy
		input.ResponseRequirement = &policy.ResponseRequirement
		input.InitialUrgency = &policy.InitialUrgency
		input.MaximumUrgency = &policy.MaximumUrgency
		input.EmergencyEscalationEnabled = policy.EmergencyEscalationEnabled
		input.SkipEnabled = &policy.SkipEnabled
		input.SnoozeEnabled = &policy.SnoozeEnabled
		input.RepeatSeconds = &policy.RepeatSeconds
		input.CompletionGraceSeconds = &policy.CompletionGraceSeconds
		input.ImportantEscalationThreshold = policy.ImportantEscalationThreshold
		input.EmergencyEscalationThreshold = policy.EmergencyEscalationThreshold
		input.MaximumPrompts = &policy.MaximumPrompts
		input.DeadlineSeconds = policy.DeadlineSeconds
		input.DeliveryWindowStart = policy.DeliveryWindowStart
		input.DeliveryWindowEnd = policy.DeliveryWindowEnd
	}

	return input
}

func canonicalReminderHash(input ReminderInput) (string, error) {
	if input.Expiration != nil && input.Expiration.DatePrecision == model.ExpirationDatePrecisionDay {
		expiration := *input.Expiration
		expiration.DatePrecision = ""
		input.Expiration = &expiration
	}

	raw, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("marshal canonical reminder request: %w", err)
	}

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:]), nil
}

func reminderListFingerprint(userID string, input ReminderListInput) string {
	value := userID + "\x00" + string(input.Kind) + "\x00" +
		string(input.Status) + "\x00" + strings.TrimSpace(input.Search) + "\x00" + strconv.Itoa(input.Limit)
	// Keep existing creation-order cursors valid for API clients and complete lists.
	if input.Sort != sortCreatedAt || input.Direction != "desc" {
		value += "\x00" + input.Sort + "\x00" + input.Direction
	}

	sum := sha256.Sum256([]byte(value))

	return hex.EncodeToString(sum[:16])
}

func decodeReminderCursor(value, sortBy, fingerprint string) (reminderCursor, bool, error) {
	if value == "" {
		return reminderCursor{}, false, nil
	}

	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return reminderCursor{}, false, ErrInvalidReminderCursor
	}

	var cursor reminderCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Version != 1 ||
		(cursor.Move != cursorMoveNext && cursor.Move != cursorMovePrevious) ||
		cursor.Fingerprint != fingerprint || cursor.PageStart < 0 || cursor.ID == "" || cursor.CreatedAt.IsZero() {
		return reminderCursor{}, false, ErrInvalidReminderCursor
	}

	if sortBy == "expiration_date" {
		if _, err := time.Parse(time.DateOnly, cursor.Date); err != nil {
			return reminderCursor{}, false, ErrInvalidReminderCursor
		}
	} else if sortBy == sortDueAt && (cursor.DueAt == nil || cursor.DueAt.IsZero()) {
		return reminderCursor{}, false, ErrInvalidReminderCursor
	}

	return cursor, true, nil
}

func encodeReminderCursor(move string, pageStart int, reminder *model.Reminder, sortBy, fingerprint string) (string, error) {
	cursor := reminderCursor{
		Version: 1, Move: move, Fingerprint: fingerprint, PageStart: pageStart,
		CreatedAt: reminder.CreatedAt, ID: reminder.ID,
	}

	switch sortBy {
	case sortDueAt:
		cursor.DueAt = reminder.DueAt
	case "expiration_date":
		cursor.Date = *reminder.ExpirationDate
		if reminder.ExpirationDatePrecision != nil && *reminder.ExpirationDatePrecision == model.ExpirationDatePrecisionMonth {
			cursor.Date = cursor.Date[:len("2006-01")] + "-01"
		}
	}

	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("marshal reminder cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}
