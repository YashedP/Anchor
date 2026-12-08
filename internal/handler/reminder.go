package handler

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/validation"
)

const (
	defaultReminderListLimit    = 25
	dueTimeChoiceValidation     = "Choose either an absolute or local due time, not both."
	localDueAtFormatValidation  = "Use YYYY-MM-DDTHH:MM in your Anchor home timezone."
	birthdayPolicyUseValidation = "Birthday Reminders use the shared birthday policy."
)

type reminderPolicyRequest struct {
	ResponseRequirement          *model.ResponseRequirement `enums:"inform,acknowledge,complete"             json:"response_requirement,omitempty"`
	InitialUrgency               *model.Urgency             `enums:"routine,important,emergency"             json:"initial_urgency,omitempty"`
	MaximumUrgency               *model.Urgency             `enums:"routine,important,emergency"             json:"maximum_urgency,omitempty"`
	EmergencyEscalationEnabled   bool                       `json:"emergency_escalation_enabled"`
	SkipEnabled                  *bool                      `json:"skip_enabled,omitempty"`
	SnoozeEnabled                *bool                      `json:"snooze_enabled,omitempty"`
	RepeatSeconds                *int                       `json:"repeat_seconds,omitempty"                 validate:"omitempty,min=60,max=86400"`
	CompletionGraceSeconds       *int                       `json:"completion_grace_seconds,omitempty"       validate:"omitempty,min=60,max=86400"`
	ImportantEscalationThreshold *int                       `json:"important_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	EmergencyEscalationThreshold *int                       `json:"emergency_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	MaximumPrompts               *int                       `json:"maximum_prompts,omitempty"                validate:"omitempty,min=1,max=100"`
	DeadlineSeconds              *int                       `json:"deadline_seconds,omitempty"               validate:"omitempty,min=1,max=2592000"`
	DeliveryWindowStart          *string                    `json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string                    `json:"delivery_window_end,omitempty"`
}

type reminderCreateRequest struct {
	IdempotencyKey string                 `json:"idempotency_key"               validate:"required,max=200"`
	Kind           string                 `enums:"one_time,birthday,expiration" json:"kind"                   validate:"required,oneof=one_time birthday expiration"`
	Name           string                 `json:"name"                          validate:"required,max=250"`
	State          string                 `enums:"active,paused"                json:"state,omitempty"        validate:"omitempty,oneof=active paused"`
	Message        *string                `json:"message,omitempty"             validate:"omitempty,max=1024"`
	DueAt          *timestamp.Time        `json:"due_at,omitempty"`
	LocalDueAt     *string                `example:"2026-11-02T09:00"           json:"local_due_at,omitempty"`
	Birthday       *model.BirthdayDate    `json:"birthday,omitempty"`
	Expiration     *expirationRequest     `json:"expiration,omitempty"`
	Policy         *reminderPolicyRequest `json:"policy,omitempty"`
}

type expirationRequest struct {
	Date                       string                    `example:"2034-05-17"                      json:"date"                           validate:"required"`
	DatePrecision              *string                   `enums:"day,month"                         json:"date_precision,omitempty"       validate:"omitempty,oneof=day month"`
	Steps                      []model.CalendarAlertStep `json:"steps"                              validate:"required,min=1,max=20"`
	EmergencyEscalationEnabled bool                      `json:"emergency_escalation_enabled"`
	CompletionGraceSeconds     *int                      `json:"completion_grace_seconds,omitempty" validate:"omitempty,min=60,max=86400"`
}

func (request reminderCreateRequest) Validate() error {
	fields := make(map[string]string)

	switch request.Kind {
	case string(model.ReminderKindOneTime):
		validateOneTimeReminderCreate(request, fields)
	case string(model.ReminderKindBirthday):
		validateBirthdayReminderCreate(request, fields)
	case string(model.ReminderKindExpiration):
		validateExpirationReminderCreate(request, fields)
	}

	if err := validation.Fields(fields); err != nil {
		return fmt.Errorf("validate reminder kind fields: %w", err)
	}

	return nil
}

func validateOneTimeReminderCreate(request reminderCreateRequest, fields map[string]string) {
	switch {
	case request.DueAt == nil && request.LocalDueAt == nil:
		fields["due_at"] = "Choose an absolute or local due time."
	case request.DueAt != nil && request.LocalDueAt != nil:
		fields["due_at"] = dueTimeChoiceValidation
		fields["local_due_at"] = dueTimeChoiceValidation
	case request.LocalDueAt != nil && !validLocalReminderTime(*request.LocalDueAt):
		fields["local_due_at"] = localDueAtFormatValidation
	}

	if request.Birthday != nil {
		fields["birthday"] = "Birthday fields are not allowed for a one-time Reminder."
	}

	if request.Expiration != nil {
		fields["expiration"] = "Expiration fields are not allowed for a one-time Reminder."
	}
}

func validateBirthdayReminderCreate(request reminderCreateRequest, fields map[string]string) {
	if request.Birthday == nil {
		fields["birthday"] = "Enter a birthday."
	}

	if request.DueAt != nil || request.LocalDueAt != nil || request.Message != nil || request.Policy != nil || request.Expiration != nil {
		fields["kind"] = birthdayPolicyUseValidation
	}
}

func validateExpirationReminderCreate(request reminderCreateRequest, fields map[string]string) {
	if request.Expiration == nil {
		fields["expiration"] = "Enter an expiration date and alert steps."
	}

	if request.DueAt != nil || request.LocalDueAt != nil || request.Message != nil || request.Policy != nil || request.Birthday != nil {
		fields["kind"] = "Expiration Reminders use their expiration alert policy."
	}
}

type reminderPatchRequest struct {
	Name       string                  `json:"name,omitempty"       validate:"omitempty,max=250"`
	State      string                  `enums:"active,paused"       json:"state,omitempty"        validate:"omitempty,oneof=active paused"`
	Message    *string                 `json:"message,omitempty"    validate:"omitempty,max=1024"`
	DueAt      *timestamp.Time         `json:"due_at,omitempty"`
	LocalDueAt *string                 `example:"2026-11-02T09:00"  json:"local_due_at,omitempty"`
	Birthday   *model.BirthdayDate     `json:"birthday,omitempty"`
	Expiration *expirationPatchRequest `json:"expiration,omitempty"`
	Policy     *reminderPolicyRequest  `json:"policy,omitempty"`
}

type expirationPatchRequest struct {
	Date                       string                    `example:"2034-05-17"                          json:"date,omitempty"`
	DatePrecision              *string                   `enums:"day,month"                             json:"date_precision,omitempty"       validate:"omitempty,oneof=day month"`
	Steps                      []model.CalendarAlertStep `json:"steps,omitempty"                        validate:"omitempty,min=1,max=20"`
	EmergencyEscalationEnabled bool                      `json:"emergency_escalation_enabled,omitempty"`
	CompletionGraceSeconds     *int                      `json:"completion_grace_seconds,omitempty"     validate:"omitempty,min=60,max=86400"`
}

type reminderPatchResource struct {
	model.Reminder

	LocalDueAt *string `json:"local_due_at,omitempty"`
}

type reminderListRequest struct {
	Kind      string `query:"kind"      validate:"omitempty,oneof=one_time birthday expiration"`
	Status    string `query:"status"    validate:"omitempty,oneof=active paused ended"`
	Search    string `query:"q"         validate:"omitempty,max=120"`
	Sort      string `query:"sort"      validate:"oneof=created_at due_at expiration_date"`
	Direction string `query:"direction" validate:"oneof=asc desc"`
	Limit     int    `query:"limit"     validate:"min=1,max=100"`
	Cursor    string `query:"cursor"`
}

func (r reminderListRequest) Validate() error {
	fields := map[string]string{}
	if r.Sort == "due_at" && r.Kind != "one_time" {
		fields["sort"] = "Due date sorting requires kind=one_time."
	}

	if r.Sort == "expiration_date" && r.Kind != "expiration" {
		fields["sort"] = "Expiration date sorting requires kind=expiration."
	}

	if err := validation.Fields(fields); err != nil {
		return fmt.Errorf("validate reminder sort: %w", err)
	}

	return nil
}

type remindersListResponse struct {
	Items          []*model.Reminder `json:"items"`
	Limit          int               `json:"limit"`
	TotalCount     int               `json:"total_count"`
	NextCursor     string            `json:"next_cursor,omitempty"`
	PreviousCursor string            `json:"previous_cursor,omitempty"`
}

type birthdayPolicyPatchRequest struct {
	Steps                      []model.BirthdayAlertStep `json:"steps"                        validate:"required,min=1,max=20"`
	EmergencyEscalationEnabled bool                      `json:"emergency_escalation_enabled"`
	CompletionGraceSeconds     int                       `json:"completion_grace_seconds"     validate:"min=60,max=86400"`
}

// APICreateReminder creates a one-time, birthday, or expiration Reminder.
//
//	@Summary		Create reminder
//	@Description	Creates an owner-scoped one-time, birthday, or expiration Reminder. Actionable one-time Reminders are snoozable by default unless policy.snooze_enabled is false. Notify-once Reminders remain terminal after delivery and cannot be snoozed. Expiration dates and alert steps use the owner's Anchor home timezone. API keys require the anchor:manage action.
//	@Tags			reminders
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			request	body		reminderCreateRequest	true	"Reminder"
//	@Success		201		{object}	model.Reminder
//	@Success		200		{object}	model.Reminder
//	@Failure		409		{object}	api.Problem
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/reminders [post]
func (h *AnchorHandler) APICreateReminder(w http.ResponseWriter, r *http.Request) error {
	var body reminderCreateRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return fmt.Errorf("decode reminder request: %w", err)
	}

	body.IdempotencyKey = strings.TrimSpace(body.IdempotencyKey)

	body.Name = strings.TrimSpace(body.Name)
	if body.Message != nil {
		message := strings.TrimSpace(*body.Message)
		body.Message = &message
	}

	if body.LocalDueAt != nil {
		localDueAt := strings.TrimSpace(*body.LocalDueAt)
		body.LocalDueAt = &localDueAt
	}

	if err := api.Validate(body); err != nil {
		return fmt.Errorf("validate reminder request: %w", err)
	}

	input := reminderServiceInput(body)

	reminder, replayed, err := h.service.CreateReminder(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, input)
	if err != nil {
		return mapAnchorAPIError(err)
	}

	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}

	api.WriteJSON(r.Context(), w, status, reminder)

	return nil
}

// APIReminders lists owner-scoped Reminders.
//
//	@Summary	List reminders
//	@Tags		reminders
//	@Produce	json
//	@Security	SessionCookie
//	@Security	BearerAPIKey
//	@Param		kind		query		string	false	"Reminder kind"		Enums(one_time,birthday,expiration)
//	@Param		status		query		string	false	"Derived status"	Enums(active,paused,ended)
//	@Param		q			query		string	false	"Name search"
//	@Param		sort		query		string	false	"Sort field; date sorts require the matching kind"					Enums(created_at,due_at,expiration_date)	default(created_at)
//	@Param		direction	query		string	false	"Sort direction; defaults to desc for created_at and asc for dates"	Enums(asc,desc)
//	@Param		limit		query		int		false	"Page size from 1 to 100"											default(25)
//	@Param		cursor		query		string	false	"Opaque cursor"
//	@Success	200			{object}	remindersListResponse
//	@Router		/v1/reminders [get]
func (h *AnchorHandler) APIReminders(w http.ResponseWriter, r *http.Request) error {
	request := reminderListRequest{Limit: defaultReminderListLimit, Sort: "created_at"}
	if err := api.ParseQuery(r, &request); err != nil {
		return fmt.Errorf("parse reminder list query: %w", err)
	}

	request.Search = strings.TrimSpace(request.Search)
	if request.Direction == "" {
		request.Direction = "desc"
		if request.Sort != "created_at" {
			request.Direction = "asc"
		}
	}

	if err := api.Validate(request); err != nil {
		return fmt.Errorf("validate reminder list query: %w", err)
	}

	page, err := h.service.Reminders(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, service.ReminderListInput{
		Kind: model.ReminderKind(request.Kind), Status: model.AutomationStatus(request.Status), Search: request.Search, Limit: request.Limit, Cursor: request.Cursor,
		Sort: request.Sort, Direction: request.Direction,
	})
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, remindersListResponse{
		Items: page.Items, Limit: page.Limit, TotalCount: page.TotalCount,
		NextCursor: page.NextCursor, PreviousCursor: page.PreviousCursor,
	})

	return nil
}

// APIReminder returns one owner-scoped Reminder.
//
//	@Summary	Get reminder
//	@Tags		reminders
//	@Produce	json
//	@Security	SessionCookie
//	@Security	BearerAPIKey
//	@Param		reminder_id	path		string	true	"Reminder ID"
//	@Success	200			{object}	model.Reminder
//	@Failure	404			{object}	api.Problem
//	@Router		/v1/reminders/{reminder_id} [get]
func (h *AnchorHandler) APIReminder(w http.ResponseWriter, r *http.Request) error {
	reminder, err := h.service.Reminder(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("reminder_id"))
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, reminder)

	return nil
}

// APIUpdateReminder updates a Reminder definition.
//
//	@Summary		Update reminder
//	@Description	Updates a Reminder with JSON Merge Patch. For a one-time Reminder, due_at or local_due_at may replace the due time; local_due_at is resolved once in the owner's current Anchor home timezone. A started one-time Reminder can be rescheduled to a future due time, canceling its open occurrence and pending deliveries while preserving history. Expiration date, precision, and alert-policy changes update an unstarted occurrence or safely supersede an active occurrence while preserving its history. Nonexistent DST wall times are rejected; ambiguous times use the earlier instant.
//	@Tags			reminders
//	@Accept			application/merge-patch+json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			reminder_id	path		string					true	"Reminder ID"
//	@Param			request		body		reminderPatchRequest	true	"Reminder merge patch"
//	@Success		200			{object}	model.Reminder
//	@Failure		404			{object}	api.Problem
//	@Failure		409			{object}	api.Problem
//	@Failure		422			{object}	api.Problem
//	@Router			/v1/reminders/{reminder_id} [patch]
func (h *AnchorHandler) APIUpdateReminder(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	current, err := h.service.Reminder(r.Context(), userID, r.PathValue("reminder_id"))
	if err != nil {
		return mapAnchorAPIError(err)
	}

	currentResource := reminderPatchResource{Reminder: *current}

	merged, request, fields, err := api.MergePatchWithFields[reminderPatchResource, reminderPatchRequest](r, currentResource)
	if err != nil {
		return err
	}

	request.Name = strings.TrimSpace(request.Name)
	merged.Name = request.Name

	if request.LocalDueAt != nil {
		localDueAt := strings.TrimSpace(*request.LocalDueAt)
		request.LocalDueAt = &localDueAt
		merged.LocalDueAt = &localDueAt
	}

	if err := api.Validate(request); err != nil {
		return fmt.Errorf("validate reminder update: %w", err)
	}

	if err := validateReminderPatch(current.Kind, request, fields); err != nil {
		return fmt.Errorf("validate reminder update fields: %w", err)
	}

	var localDueAt *string
	if fields.Has("local_due_at") {
		localDueAt = merged.LocalDueAt
	}

	updated, err := h.service.UpdateReminder(r.Context(), userID, &merged.Reminder, localDueAt)
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, updated)

	return nil
}

// APIDeleteReminder deletes a Reminder while preserving notification history.
//
//	@Summary	Delete reminder
//	@Tags		reminders
//	@Security	SessionCookie && CSRFToken
//	@Security	BearerAPIKey
//	@Param		reminder_id	path	string	true	"Reminder ID"
//	@Success	204
//	@Failure	404	{object}	api.Problem
//	@Router		/v1/reminders/{reminder_id} [delete]
func (h *AnchorHandler) APIDeleteReminder(w http.ResponseWriter, r *http.Request) error {
	if err := h.service.DeleteReminder(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("reminder_id")); err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteNoContent(w)

	return nil
}

// APIBirthdayPolicy returns the shared birthday alert policy.
//
//	@Summary	Get birthday policy
//	@Tags		reminders
//	@Produce	json
//	@Security	SessionCookie
//	@Security	BearerAPIKey
//	@Success	200	{object}	model.BirthdayPolicyResource
//	@Router		/v1/birthday-policy [get]
func (h *AnchorHandler) APIBirthdayPolicy(w http.ResponseWriter, r *http.Request) error {
	policy, err := h.service.BirthdayPolicy(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject)
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, policy)

	return nil
}

// APIUpdateBirthdayPolicy updates the shared birthday alert policy.
//
//	@Summary	Update birthday policy
//	@Tags		reminders
//	@Accept		application/merge-patch+json
//	@Produce	json
//	@Security	SessionCookie && CSRFToken
//	@Security	BearerAPIKey
//	@Param		request	body		birthdayPolicyPatchRequest	true	"Birthday policy merge patch"
//	@Success	200		{object}	model.BirthdayPolicyResource
//	@Failure	422		{object}	api.Problem
//	@Router		/v1/birthday-policy [patch]
func (h *AnchorHandler) APIUpdateBirthdayPolicy(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject

	current, err := h.service.BirthdayPolicy(r.Context(), userID)
	if err != nil {
		return mapAnchorAPIError(err)
	}

	merged, request, err := api.MergePatch[model.BirthdayPolicyResource, birthdayPolicyPatchRequest](r, *current)
	if err != nil {
		return err
	}

	if err := api.Validate(request); err != nil {
		return fmt.Errorf("validate birthday policy update: %w", err)
	}

	updated, err := h.service.UpdateBirthdayPolicy(r.Context(), userID, merged)
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, updated)

	return nil
}

func reminderServiceInput(body reminderCreateRequest) service.ReminderInput {
	input := service.ReminderInput{
		IdempotencyKey: body.IdempotencyKey, Kind: model.ReminderKind(body.Kind), Name: body.Name, State: model.AutomationState(body.State),
		Message: body.Message, DueAt: body.DueAt, LocalDueAt: body.LocalDueAt, Birthday: body.Birthday,
	}
	if body.Expiration != nil {
		input.Expiration = expirationServiceInput(body.Expiration)
	}

	if body.Policy != nil {
		input.ResponseRequirement = body.Policy.ResponseRequirement
		input.InitialUrgency = body.Policy.InitialUrgency
		input.MaximumUrgency = body.Policy.MaximumUrgency
		input.EmergencyEscalationEnabled = body.Policy.EmergencyEscalationEnabled
		input.SkipEnabled = body.Policy.SkipEnabled
		input.SnoozeEnabled = body.Policy.SnoozeEnabled
		input.RepeatSeconds = body.Policy.RepeatSeconds
		input.CompletionGraceSeconds = body.Policy.CompletionGraceSeconds
		input.ImportantEscalationThreshold = body.Policy.ImportantEscalationThreshold
		input.EmergencyEscalationThreshold = body.Policy.EmergencyEscalationThreshold
		input.MaximumPrompts = body.Policy.MaximumPrompts
		input.DeadlineSeconds = body.Policy.DeadlineSeconds
		input.DeliveryWindowStart = body.Policy.DeliveryWindowStart
		input.DeliveryWindowEnd = body.Policy.DeliveryWindowEnd
	}

	return input
}

func expirationServiceInput(request *expirationRequest) *model.ExpirationReminder {
	if request == nil {
		return nil
	}

	result := &model.ExpirationReminder{
		Date: request.Date, Steps: request.Steps,
		EmergencyEscalationEnabled: request.EmergencyEscalationEnabled,
	}
	if request.DatePrecision != nil {
		result.DatePrecision = model.ExpirationDatePrecision(*request.DatePrecision)
	}

	if request.CompletionGraceSeconds != nil {
		result.CompletionGraceSeconds = *request.CompletionGraceSeconds
	}

	return result
}

func validLocalReminderTime(value string) bool {
	_, err := time.Parse("2006-01-02T15:04", value)

	return err == nil
}

func validateReminderPatch(kind model.ReminderKind, request reminderPatchRequest, fields api.MergePatchFieldSet) error {
	validationFields := make(map[string]string)
	if fields.Has("due_at") && fields.Has("local_due_at") {
		validationFields["due_at"] = dueTimeChoiceValidation
		validationFields["local_due_at"] = dueTimeChoiceValidation
	}

	if fields.Has("local_due_at") && (request.LocalDueAt == nil || !validLocalReminderTime(*request.LocalDueAt)) {
		validationFields["local_due_at"] = localDueAtFormatValidation
	}

	if kind == model.ReminderKindOneTime && fields.Has("due_at") && request.DueAt == nil {
		validationFields["due_at"] = "Choose a future due time."
	}

	if kind == model.ReminderKindBirthday && (fields.Has("due_at") || fields.Has("local_due_at")) {
		validationFields["kind"] = birthdayPolicyUseValidation
	}

	if fields.Has("expiration") {
		switch {
		case kind != model.ReminderKindExpiration:
			validationFields["expiration"] = "Expiration fields are only allowed for expiration Reminders."
		case request.Expiration == nil:
			validationFields["expiration"] = "Enter an expiration date and alert steps."
		case request.Expiration.DatePrecision == nil:
			validationFields["expiration.date_precision"] = "Choose day or month precision."
		}
	}

	if kind == model.ReminderKindExpiration && (fields.Has("due_at") || fields.Has("local_due_at") ||
		fields.Has("birthday") || fields.Has("message") || fields.Has("policy")) {
		validationFields["kind"] = "Expiration Reminders use their expiration alert policy."
	}

	if len(validationFields) == 0 {
		return nil
	}

	return fmt.Errorf("validate reminder patch: %w", api.Validation(validationFields))
}
