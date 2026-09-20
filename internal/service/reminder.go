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

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var (
	ErrInvalidReminder           = errors.New("invalid reminder")
	ErrInvalidReminderLocalDueAt = errors.New("invalid reminder local due time")
	ErrInvalidReminderCursor     = errors.New("invalid reminder cursor")
	ErrReminderStarted           = errors.New("reminder occurrence has started")
	ErrInvalidBirthdayPolicy     = errors.New("invalid birthday policy")
)

const maxReminderRecomputeAttempts = 8

type ReminderInput struct {
	IdempotencyKey               string                     `json:"idempotency_key"`
	Kind                         model.ReminderKind         `json:"kind"`
	Name                         string                     `json:"name"`
	State                        model.AutomationState      `json:"state"`
	Message                      *string                    `json:"message,omitempty"`
	DueAt                        *timestamp.Time            `json:"due_at,omitempty"`
	LocalDueAt                   *string                    `json:"local_due_at,omitempty"`
	Birthday                     *model.BirthdayDate        `json:"birthday,omitempty"`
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
	Kind   model.ReminderKind
	Status model.AutomationStatus
	Search string
	Limit  int
	Cursor string
}

type ReminderListPage struct {
	Items          []*model.Reminder `json:"items"`
	Limit          int               `json:"limit"`
	TotalCount     int               `json:"total_count"`
	NextCursor     string            `json:"next_cursor,omitempty"`
	PreviousCursor string            `json:"previous_cursor,omitempty"`
}

type reminderCursor struct {
	Version     int            `json:"v"`
	Move        string         `json:"move"`
	Fingerprint string         `json:"fingerprint"`
	PageStart   int            `json:"page_start"`
	CreatedAt   timestamp.Time `json:"created_at"`
	ID          string         `json:"id"`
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
		return existing, true, nil
	}

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, false, err
	}

	if err := resolveReminderLocalDueAt(&input, settings.HomeTimezone, s.clock.Now()); err != nil {
		return nil, false, err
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
	}

	reminder.Hydrate()

	if err := s.repo.CreateReminder(ctx, reminder, policyID, input.IdempotencyKey, hash); err != nil {
		if existing, replayed, lookupErr := s.repo.ReminderByIdempotency(ctx, userID, input.IdempotencyKey, hash); lookupErr == nil && replayed {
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
	fingerprint := reminderListFingerprint(userID, input)

	cursor, hasCursor, err := decodeReminderCursor(input.Cursor, fingerprint)
	if err != nil {
		return nil, err
	}

	query := repository.ReminderListQuery{
		UserID: userID, Kind: input.Kind, Status: input.Status,
		Search: strings.TrimSpace(input.Search), Limit: input.Limit,
	}

	pageStart := 0
	if hasCursor {
		pageStart = cursor.PageStart
		query.Backward = cursor.Move == cursorMovePrevious
		query.Boundary = &repository.ReminderListBoundary{CreatedAt: cursor.CreatedAt, ID: cursor.ID}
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
		page.PreviousCursor, err = encodeReminderCursor(cursorMovePrevious, max(0, pageStart-input.Limit), result.Items[0], fingerprint)
		if err != nil {
			return nil, err
		}
	}

	if pageStart+len(result.Items) < result.Total {
		page.NextCursor, err = encodeReminderCursor(cursorMoveNext, pageStart+len(result.Items), result.Items[len(result.Items)-1], fingerprint)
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

	if existing.Kind == model.ReminderKindOneTime && existing.NextDueAt == nil {
		return nil, ErrReminderStarted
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

	reminder.UpdatedAt = timestamp.From(s.clock.Now())
	if reminder.Kind == model.ReminderKindOneTime {
		reminder.NextDueAt = reminder.DueAt
	} else {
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
	}

	updated, err := s.repo.UpdateReminder(ctx, reminder, existing.Revision)
	if err != nil {
		return nil, fmt.Errorf("update reminder: %w", err)
	}

	return updated, nil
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

	if err := s.recomputeBirthdayReminders(ctx, userID, settings.HomeTimezone, now); err != nil {
		return nil, err
	}

	return birthdayPolicyResource(updated), nil
}

func (s *AnchorService) recomputeBirthdayReminders(
	ctx context.Context,
	userID, timezone string,
	now timestamp.Time,
) error {
	policy, err := s.BirthdayPolicy(ctx, userID)
	if err != nil {
		return err
	}

	reminders, err := s.repo.BirthdayReminders(ctx, userID)
	if err != nil {
		return fmt.Errorf("list birthday reminders for recompute: %w", err)
	}

	for _, reminder := range reminders {
		reminderID := reminder.ID
		for attempt := range maxReminderRecomputeAttempts {
			if reminder.NextDueAt == nil {
				break
			}

			minimumYear, boundaryErr := s.birthdayMinimumOccasionYear(ctx, reminder)
			if boundaryErr != nil {
				return boundaryErr
			}

			next, nextErr := nextBirthdayDueAfterOccasionYear(
				reminder.Birthday, policy.Steps, timezone, now.Time, minimumYear,
			)
			if nextErr != nil {
				return nextErr
			}

			updateErr := s.repo.UpdateReminderNextDue(ctx, userID, reminder.ID, reminder.Kind,
				*reminder.NextDueAt, reminder.Revision, next, now)
			if updateErr == nil {
				break
			}

			if !errors.Is(updateErr, repository.ErrNotificationConflict) {
				return fmt.Errorf("recompute birthday reminder %s: %w", reminderID, updateErr)
			}

			reminder, err = s.repo.Reminder(ctx, userID, reminderID)
			if errors.Is(err, repository.ErrReminderNotFound) {
				break
			}

			if err != nil {
				return fmt.Errorf("reload birthday reminder %s after conflict: %w", reminderID, err)
			}

			if attempt == maxReminderRecomputeAttempts-1 {
				return fmt.Errorf("recompute birthday reminder %s after conflicts: %w", reminderID, repository.ErrNotificationConflict)
			}
		}
	}

	return nil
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

	switch input.Kind {
	case model.ReminderKindOneTime:
		if input.DueAt == nil || !input.DueAt.After(now) || input.Birthday != nil {
			return ErrInvalidReminder
		}

		if input.Message == nil || *input.Message == "" || utf8.RuneCountInString(*input.Message) > maxNotificationMessageCharacters {
			return ErrInvalidReminder
		}
	case model.ReminderKindBirthday:
		if input.Birthday == nil || input.DueAt != nil || input.Message != nil ||
			input.ResponseRequirement != nil || !validBirthday(*input.Birthday, now.Year()) {
			return ErrInvalidReminder
		}
	default:
		return ErrInvalidReminder
	}

	return nil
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
	raw, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("marshal canonical reminder request: %w", err)
	}

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:]), nil
}

func reminderListFingerprint(userID string, input ReminderListInput) string {
	sum := sha256.Sum256([]byte(userID + "\x00" + string(input.Kind) + "\x00" +
		string(input.Status) + "\x00" + strings.TrimSpace(input.Search) + "\x00" + strconv.Itoa(input.Limit)))

	return hex.EncodeToString(sum[:16])
}

func decodeReminderCursor(value, fingerprint string) (reminderCursor, bool, error) {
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

	return cursor, true, nil
}

func encodeReminderCursor(move string, pageStart int, reminder *model.Reminder, fingerprint string) (string, error) {
	raw, err := json.Marshal(reminderCursor{
		Version: 1, Move: move, Fingerprint: fingerprint, PageStart: pageStart,
		CreatedAt: reminder.CreatedAt, ID: reminder.ID,
	})
	if err != nil {
		return "", fmt.Errorf("marshal reminder cursor: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}
