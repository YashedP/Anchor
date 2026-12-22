package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/ctxkeys"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/pushover"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/validation"
)

type AnchorHandler struct {
	service    anchorService
	connection pushoverConnectionService
	// confirmIdentity guards the settings changes that touch Pushover credentials.
	confirmIdentity func(api.HandlerFunc) api.HandlerFunc
}

const (
	notificationGroupNeedsAttention = "needs_attention"
	notificationGroupHistory        = "history"
	notificationSortNextAction      = "next_action"
)

type pushoverConnectionService interface {
	Test(ctx context.Context, userID string) error
}

type anchorService interface {
	Settings(ctx context.Context, userID string) (*model.AnchorSettings, error)
	UpdateSettings(ctx context.Context, userID string, input service.SettingsUpdate) (*model.AnchorSettings, error)
	CreateAutomation(ctx context.Context, userID string, automation *model.Automation) (*model.Automation, error)
	PreviewAutomation(ctx context.Context, userID string, automation *model.Automation) (*model.AutomationPreview, error)
	Automation(ctx context.Context, userID, automationID string) (*model.Automation, error)
	Automations(ctx context.Context, userID string, input service.AutomationListInput) (*service.AutomationListPage, error)
	BulkAutomationAction(ctx context.Context, userID string, input service.BulkAutomationInput) *model.BulkAutomationResponse
	UpdateAutomation(ctx context.Context, userID string, automation *model.Automation) (*model.Automation, error)
	DuplicateAutomation(ctx context.Context, userID, automationID string) (*model.Automation, error)
	DeleteAutomation(ctx context.Context, userID, automationID string) error
	Trigger(ctx context.Context, userID, automationID string, input service.TriggerInput) (*model.Notification, bool, error)
	CompleteNextAutomation(ctx context.Context, userID, automationID string, input service.CompleteNextAutomationInput) (*model.CompleteNextAutomationResponse, bool, error)
	CreateDirectNotification(ctx context.Context, userID string, input service.DirectNotificationInput) (*model.Notification, bool, error)
	Notification(ctx context.Context, userID, notificationID string) (*model.Notification, error)
	Notifications(ctx context.Context, userID string, input service.NotificationListInput) (*service.NotificationListPage, error)
	Dashboard(ctx context.Context, userID, period string) (*model.DashboardSummary, error)
	Respond(ctx context.Context, userID, notificationID, action string, snoozedUntil *timestamp.Time, note *string) (*model.Notification, error)
	CreateReminder(ctx context.Context, userID string, input service.ReminderInput) (*model.Reminder, bool, error)
	Reminder(ctx context.Context, userID, reminderID string) (*model.Reminder, error)
	Reminders(ctx context.Context, userID string, input service.ReminderListInput) (*service.ReminderListPage, error)
	UpdateReminder(ctx context.Context, userID string, reminder *model.Reminder, localDueAt *string) (*model.Reminder, error)
	DeleteReminder(ctx context.Context, userID, reminderID string) error
	BirthdayPolicy(ctx context.Context, userID string) (*model.BirthdayPolicyResource, error)
	UpdateBirthdayPolicy(ctx context.Context, userID string, policy model.BirthdayPolicyResource) (*model.BirthdayPolicyResource, error)
}

var _ anchorService = (*service.AnchorService)(nil)

func NewAnchorHandler(
	anchorService anchorService,
	connection pushoverConnectionService,
	confirmIdentity func(api.HandlerFunc) api.HandlerFunc,
) *AnchorHandler {
	return &AnchorHandler{service: anchorService, connection: connection, confirmIdentity: confirmIdentity}
}

type settingsRequest struct {
	HomeTimezone                        string          `json:"home_timezone"                         validate:"required"`
	QuietEnabled                        bool            `json:"quiet_enabled"`
	QuietStart                          string          `json:"quiet_start"                           validate:"required"`
	QuietEnd                            string          `json:"quiet_end"                             validate:"required"`
	GlobalPauseUntil                    *timestamp.Time `json:"global_pause_until,omitempty"`
	PushoverApplicationToken            *string         `json:"pushover_application_token,omitempty"`
	PushoverUserKey                     *string         `json:"pushover_user_key,omitempty"`
	ClearPushoverCredentials            bool            `json:"clear_pushover_credentials"`
	DefaultRepeatSeconds                *int            `json:"default_repeat_seconds,omitempty"                validate:"omitempty,min=60,max=86400"`
	DefaultCompletionGrace              *int            `json:"default_completion_grace_seconds,omitempty"      validate:"omitempty,min=60,max=86400"`
	DefaultImportantEscalationThreshold *int            `json:"default_important_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	DefaultEmergencyEscalationThreshold *int            `json:"default_emergency_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	DefaultMaximumPrompts               *int            `json:"default_maximum_prompts,omitempty"                validate:"omitempty,min=1,max=100"`
	DefaultCatchUpGraceSeconds          *int            `json:"default_catch_up_grace_seconds,omitempty"        validate:"omitempty,min=0,max=86400"`
}

// changesPushoverCredentials reports whether the request saves or clears the
// stored credentials, rather than only preferences.
func (r settingsRequest) changesPushoverCredentials() bool {
	return r.PushoverApplicationToken != nil || r.PushoverUserKey != nil || r.ClearPushoverCredentials
}

func (r settingsRequest) Validate() error {
	fields := make(map[string]string)

	if _, err := time.LoadLocation(r.HomeTimezone); err != nil {
		fields["home_timezone"] = "Choose a valid IANA timezone."
	}
	if _, err := time.Parse("15:04", r.QuietStart); err != nil {
		fields["quiet_start"] = "Choose a valid time."
	}
	if _, err := time.Parse("15:04", r.QuietEnd); err != nil {
		fields["quiet_end"] = "Choose a valid time."
	}

	if (r.PushoverApplicationToken == nil) != (r.PushoverUserKey == nil) {
		fields["pushover_application_token"] = "Enter both Pushover credentials."
		fields["pushover_user_key"] = "Enter both Pushover credentials."
	} else if r.PushoverApplicationToken != nil {
		if !validPushoverCredentialInput(*r.PushoverApplicationToken) {
			fields["pushover_application_token"] = "Enter the 30-character application token."
		}
		if !validPushoverCredentialInput(*r.PushoverUserKey) {
			fields["pushover_user_key"] = "Enter the 30-character user key."
		}
	}

	if r.DefaultImportantEscalationThreshold != nil &&
		r.DefaultEmergencyEscalationThreshold != nil &&
		*r.DefaultImportantEscalationThreshold >= *r.DefaultEmergencyEscalationThreshold {
		fields["default_emergency_escalation_threshold"] = "Must be after the Important threshold."
	}
	if r.DefaultMaximumPrompts != nil && r.DefaultEmergencyEscalationThreshold != nil &&
		*r.DefaultMaximumPrompts < *r.DefaultEmergencyEscalationThreshold {
		fields["default_maximum_prompts"] = "Must include the Emergency threshold."
	}

	return validation.Fields(fields)
}

func validPushoverCredentialInput(value string) bool {
	if len(strings.TrimSpace(value)) != 30 {
		return false
	}

	for _, char := range strings.TrimSpace(value) {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') {
			return false
		}
	}

	return true
}

type automationRequest struct {
	Name                         string              `json:"name"                           validate:"required"`
	State                        string              `enums:"active,paused"                         json:"state"                validate:"required,oneof=active paused"`
	ResponseRequirement          string              `enums:"inform,acknowledge,complete"            json:"response_requirement" validate:"required,oneof=inform acknowledge complete"`
	InitialUrgency               string              `enums:"routine,important,emergency"            json:"initial_urgency"       validate:"required,oneof=routine important emergency"`
	MaximumUrgency               string              `enums:"routine,important,emergency"            json:"maximum_urgency"       validate:"required,oneof=routine important emergency"`
	EmergencyEscalationEnabled   bool                `json:"emergency_escalation_enabled"`
	SkipEnabled                  bool                `json:"skip_enabled"`
	SnoozeEnabled                bool                `json:"snooze_enabled"`
	RepeatSeconds                int                 `json:"repeat_seconds,omitempty"                  validate:"omitempty,min=60,max=86400"`
	CompletionGraceSeconds       int                 `json:"completion_grace_seconds,omitempty"        validate:"omitempty,min=60,max=86400"`
	ImportantEscalationThreshold *int                `json:"important_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	EmergencyEscalationThreshold *int                `json:"emergency_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	MaximumPrompts               int                 `json:"maximum_prompts,omitempty"                  validate:"omitempty,min=1,max=100"`
	DeadlineSeconds              *int                `json:"deadline_seconds,omitempty"`
	DeliveryWindowStart          *string             `json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string             `json:"delivery_window_end,omitempty"`
	OverlapEnabled               bool                `json:"overlap_enabled"`
	Title                        *string             `json:"title" validate:"required"`
	Message                      *string             `json:"message" validate:"required"`
	SourceURL                    *string             `json:"source_url,omitempty"`
	SourceLabel                  *string             `json:"source_label,omitempty"`
	Schedule                     *model.ScheduleSpec `json:"schedule" validate:"required"`
}

type automationPreviewRequest struct {
	ResponseRequirement          string              `enums:"inform,acknowledge,complete" json:"response_requirement" validate:"required,oneof=inform acknowledge complete"`
	InitialUrgency               string              `enums:"routine,important,emergency" json:"initial_urgency" validate:"required,oneof=routine important emergency"`
	MaximumUrgency               string              `enums:"routine,important,emergency" json:"maximum_urgency" validate:"required,oneof=routine important emergency"`
	EmergencyEscalationEnabled   bool                `json:"emergency_escalation_enabled"`
	RepeatSeconds                int                 `json:"repeat_seconds,omitempty" validate:"omitempty,min=60,max=86400"`
	CompletionGraceSeconds       int                 `json:"completion_grace_seconds,omitempty" validate:"omitempty,min=60,max=86400"`
	ImportantEscalationThreshold *int                `json:"important_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	EmergencyEscalationThreshold *int                `json:"emergency_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	MaximumPrompts               int                 `json:"maximum_prompts,omitempty" validate:"omitempty,min=1,max=100"`
	DeadlineSeconds              *int                `json:"deadline_seconds,omitempty" validate:"omitempty,min=1,max=2592000"`
	DeliveryWindowStart          *string             `json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string             `json:"delivery_window_end,omitempty"`
	Schedule                     *model.ScheduleSpec `json:"schedule" validate:"required"`
}

func (r automationRequest) Validate() error {
	return validation.Fields(escalationRequestFields(
		r.ResponseRequirement,
		r.InitialUrgency,
		r.MaximumUrgency,
		r.EmergencyEscalationEnabled,
		r.ImportantEscalationThreshold,
		r.EmergencyEscalationThreshold,
		r.MaximumPrompts,
	))
}

func (r automationPreviewRequest) Validate() error {
	fields := escalationRequestFields(
		r.ResponseRequirement,
		r.InitialUrgency,
		r.MaximumUrgency,
		r.EmergencyEscalationEnabled,
		r.ImportantEscalationThreshold,
		r.EmergencyEscalationThreshold,
		r.MaximumPrompts,
	)
	if r.Schedule != nil {
		if err := service.ValidateSchedule(*r.Schedule); err != nil {
			fields["schedule"] = "Choose a valid schedule with a future eligible time."
		}
	}
	if (r.DeliveryWindowStart == nil) != (r.DeliveryWindowEnd == nil) {
		fields["delivery_window"] = "Choose both a delivery window start and end."
	} else if r.DeliveryWindowStart != nil {
		if _, err := time.Parse("15:04", *r.DeliveryWindowStart); err != nil {
			fields["delivery_window_start"] = "Use a valid local time."
		}
		if _, err := time.Parse("15:04", *r.DeliveryWindowEnd); err != nil {
			fields["delivery_window_end"] = "Use a valid local time."
		}
	}

	return validation.Fields(fields)
}

func escalationRequestFields(
	response, initial, maximum string,
	emergencyEnabled bool,
	importantThreshold, emergencyThreshold *int,
	maximumPrompts int,
) map[string]string {
	fields := make(map[string]string)
	if handlerUrgencyRank(maximum) < handlerUrgencyRank(initial) {
		fields["maximum_urgency"] = "Cannot be lower than the initial urgency."
		return fields
	}

	noEscalation := response == string(model.ResponseInform) || initial == maximum || initial == string(model.UrgencyEmergency)
	if noEscalation {
		if importantThreshold != nil {
			fields["important_escalation_threshold"] = "Remove escalation from this delivery policy."
		}
		if emergencyThreshold != nil {
			fields["emergency_escalation_threshold"] = "Remove escalation from this delivery policy."
		}
		if maximum != initial {
			fields["maximum_urgency"] = "Must match the initial urgency when escalation is unavailable."
		}
		return fields
	}

	if maximum == string(model.UrgencyEmergency) {
		if !emergencyEnabled {
			fields["emergency_escalation_enabled"] = "Confirm Emergency escalation."
		}
	} else if emergencyThreshold != nil || emergencyEnabled {
		fields["emergency_escalation_threshold"] = "Remove the Emergency stage or set maximum urgency to Emergency."
	}
	if initial != string(model.UrgencyRoutine) && importantThreshold != nil {
		fields["important_escalation_threshold"] = "Important escalation is only available from Routine."
	}
	if importantThreshold != nil && emergencyThreshold != nil && *importantThreshold >= *emergencyThreshold {
		fields["emergency_escalation_threshold"] = "Must start after the Important stage."
	}
	if maximumPrompts > 0 {
		if importantThreshold != nil && *importantThreshold > maximumPrompts {
			fields["important_escalation_threshold"] = "Must not exceed the notification limit."
		}
		if emergencyThreshold != nil && *emergencyThreshold > maximumPrompts {
			fields["emergency_escalation_threshold"] = "Must not exceed the notification limit."
		}
	}

	return fields
}

func handlerUrgencyRank(value string) int {
	switch value {
	case string(model.UrgencyEmergency):
		return 2
	case string(model.UrgencyImportant):
		return 1
	default:
		return 0
	}
}

type notificationRequest struct {
	IdempotencyKey               string                   `json:"idempotency_key" validate:"required,max=255"`
	Title                        string                   `json:"title" validate:"required"`
	Message                      string                   `json:"message" validate:"required"`
	SourceURL                    *string                  `json:"source_url,omitempty"`
	SourceLabel                  *string                  `json:"source_label,omitempty"`
	ExternalReference            *model.ExternalReference `json:"external_reference,omitempty"`
	ResponseRequirement          *string                  `enums:"inform,acknowledge,complete" json:"response_requirement,omitempty" validate:"omitempty,oneof=inform acknowledge complete"`
	InitialUrgency               *string                  `enums:"routine,important,emergency" json:"initial_urgency,omitempty" validate:"omitempty,oneof=routine important emergency"`
	MaximumUrgency               *string                  `enums:"routine,important,emergency" json:"maximum_urgency,omitempty" validate:"omitempty,oneof=routine important emergency"`
	EmergencyEscalationEnabled   bool                     `json:"emergency_escalation_enabled,omitempty"`
	SkipEnabled                  *bool                    `json:"skip_enabled,omitempty"`
	SnoozeEnabled                *bool                    `json:"snooze_enabled,omitempty"`
	RepeatSeconds                *int                     `json:"repeat_seconds,omitempty" validate:"omitempty,min=60,max=86400"`
	CompletionGraceSeconds       *int                     `json:"completion_grace_seconds,omitempty" validate:"omitempty,min=60,max=86400"`
	ImportantEscalationThreshold *int                     `json:"important_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	EmergencyEscalationThreshold *int                     `json:"emergency_escalation_threshold,omitempty" validate:"omitempty,min=2,max=100"`
	MaximumPrompts               *int                     `json:"maximum_prompts,omitempty" validate:"omitempty,min=1,max=100"`
	DeadlineSeconds              *int                     `json:"deadline_seconds,omitempty" validate:"omitempty,min=1,max=2592000"`
	DeliveryWindowStart          *string                  `json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string                  `json:"delivery_window_end,omitempty"`
}

type responseRequest struct {
	SnoozedUntil *timestamp.Time `json:"snoozed_until,omitempty"`
	Note         *string         `json:"note,omitempty"`
}

type notificationListRequest struct {
	Limit               int    `query:"limit"                validate:"min=1,max=100"`
	Cursor              string `query:"cursor"`
	Search              string `query:"search"               validate:"max=120"`
	StatusGroup         string `query:"status_group"         validate:"omitempty,oneof=needs_attention history"`
	State               string `query:"state"                validate:"omitempty,oneof=queued active snoozed sent acknowledged completed skipped missed suppressed delivery_failed canceled"`
	Origin              string `query:"origin"               validate:"omitempty,oneof=automation api reminder"`
	ResponseRequirement string `query:"response_requirement" validate:"omitempty,oneof=inform acknowledge complete"`
	Urgency             string `query:"urgency"              validate:"omitempty,oneof=routine important emergency"`
	AutomationID        string `query:"automation_id"`
	ReminderID          string `query:"reminder_id"`
	DueFrom             string `query:"due_from"`
	DueTo               string `query:"due_to"`
	ResolvedFrom        string `query:"resolved_from"`
	ResolvedTo          string `query:"resolved_to"`
	Sort                string `query:"sort"                 validate:"oneof=next_action resolved_at due_at title state"`
	Direction           string `query:"direction"            validate:"oneof=asc desc"`
}

type dashboardRequest struct {
	Period string `query:"period" validate:"oneof=7d 30d"`
}

func (r notificationListRequest) Validate() error {
	fields := make(map[string]string)
	for name, value := range map[string]string{
		"due_from":      r.DueFrom,
		"due_to":        r.DueTo,
		"resolved_from": r.ResolvedFrom,
		"resolved_to":   r.ResolvedTo,
	} {
		if value == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, value); err != nil {
			fields[name] = "Use a valid date in YYYY-MM-DD format."
		}
	}
	if r.DueFrom != "" && r.DueTo != "" && r.DueFrom > r.DueTo {
		fields["due_to"] = "Choose a date on or after the start date."
	}
	if r.ResolvedFrom != "" && r.ResolvedTo != "" && r.ResolvedFrom > r.ResolvedTo {
		fields["resolved_to"] = "Choose a date on or after the start date."
	}

	needsAttentionStates := map[string]bool{"queued": true, "active": true, "snoozed": true}
	if r.State != "" {
		if r.StatusGroup == notificationGroupNeedsAttention && !needsAttentionStates[r.State] {
			fields["state"] = "Choose a state that needs attention."
		}
		if r.StatusGroup == notificationGroupHistory && needsAttentionStates[r.State] {
			fields["state"] = "Choose a historical state."
		}
	}
	if r.StatusGroup == notificationGroupNeedsAttention && (r.ResolvedFrom != "" || r.ResolvedTo != "") {
		fields["resolved_from"] = "Use due dates for Notifications needing attention."
	}
	if r.StatusGroup == notificationGroupHistory && (r.DueFrom != "" || r.DueTo != "") {
		fields["due_from"] = "Use resolved dates for Notification history."
	}
	if r.Sort == notificationSortNextAction && r.StatusGroup == notificationGroupHistory {
		fields["sort"] = "Next action sorting is only available for Notifications needing attention."
	}
	if r.Sort == "resolved_at" && r.StatusGroup == notificationGroupNeedsAttention {
		fields["sort"] = "Resolved sorting is only available for Notification history."
	}

	return validation.Fields(fields)
}

type automationListRequest struct {
	Limit               int    `query:"limit"                validate:"oneof=25 50 100"`
	Cursor              string `query:"cursor"`
	Search              string `query:"search"               validate:"max=120"`
	State               string `query:"state"                validate:"omitempty,oneof=active paused"`
	Status              string `query:"status"               validate:"omitempty,oneof=active paused ended"`
	ResponseRequirement string `query:"response_requirement" validate:"omitempty,oneof=inform acknowledge complete"`
	Urgency             string `query:"urgency"              validate:"omitempty,oneof=routine important emergency"`
	ScheduleKind        string `query:"schedule_kind"        validate:"omitempty,oneof=one_time daily weekly monthly interval"`
	Sort                string `query:"sort"                 validate:"oneof=next_notification name state status"`
	Direction           string `query:"direction"            validate:"oneof=asc desc"`
}

type automationsListResponse struct {
	Items          []*model.Automation `json:"items"`
	Limit          int                 `json:"limit"`
	TotalCount     int                 `json:"total_count"`
	PageStart      int                 `json:"page_start"`
	NextCursor     string              `json:"next_cursor,omitempty"`
	PreviousCursor string              `json:"previous_cursor,omitempty"`
}

type notificationsListResponse struct {
	Items          []*model.Notification `json:"items"`
	Limit          int                   `json:"limit"`
	TotalCount     int                   `json:"total_count"`
	PageStart      int                   `json:"page_start"`
	NextCursor     string                `json:"next_cursor,omitempty"`
	PreviousCursor string                `json:"previous_cursor,omitempty"`
}

// APISettings returns sanitized owner settings.
//
//	@Summary		Get Anchor settings
//	@Description	Returns sanitized Anchor settings. API keys require the anchor:read action.
//	@Tags			settings
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Success		200	{object}	model.AnchorSettings
//	@Failure		401	{object}	api.Problem
//	@Failure		404	{object}	api.Problem
//	@Router			/v1/anchor-settings [get]
func (h *AnchorHandler) APISettings(w http.ResponseWriter, r *http.Request) error {
	settings, err := h.service.Settings(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject)
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, settings)

	return nil
}

// APIUpdateSettings creates or updates owner settings.
//
//	@Summary		Update Anchor settings
//	@Description	Updates Anchor settings, including optional Pushover credentials. Clearing credentials requires no Active Automation with a future scheduled run. Omitted delivery defaults use backend defaults for initial settings and retain saved values afterward. Browser sessions need recent authentication only to save or clear Pushover credentials. API keys require the anchor:manage action.
//	@Tags			settings
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			request	body		settingsRequest	true	"Settings"
//	@Success		200		{object}	model.AnchorSettings
//	@Failure		400		{object}	api.Problem
//	@Failure		401		{object}	api.Problem
//	@Failure		403		{object}	api.Problem	"recent_auth_required when a browser session changes Pushover credentials without recent authentication"
//	@Failure		409		{object}	api.Problem	"active_automations_require_delivery when credential clearing is blocked"
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/anchor-settings [patch]
func (h *AnchorHandler) APIUpdateSettings(w http.ResponseWriter, r *http.Request) error {
	var body settingsRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	if err := api.Validate(body); err != nil {
		return err
	}

	update := func(w http.ResponseWriter, r *http.Request) error {
		return h.updateSettings(w, r, body)
	}
	if body.changesPushoverCredentials() {
		update = h.confirmIdentity(update)
	}

	return update(w, r)
}

func (h *AnchorHandler) updateSettings(w http.ResponseWriter, r *http.Request, body settingsRequest) error {
	updated, err := h.service.UpdateSettings(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, service.SettingsUpdate{
		HomeTimezone: body.HomeTimezone, QuietEnabled: body.QuietEnabled,
		QuietStart: body.QuietStart, QuietEnd: body.QuietEnd, GlobalPauseUntil: body.GlobalPauseUntil,
		PushoverApplicationToken: body.PushoverApplicationToken, PushoverUserKey: body.PushoverUserKey,
		ClearPushoverCredentials: body.ClearPushoverCredentials,
		DefaultRepeatSeconds:     body.DefaultRepeatSeconds, DefaultCompletionGrace: body.DefaultCompletionGrace,
		DefaultImportantEscalationThreshold: body.DefaultImportantEscalationThreshold,
		DefaultEmergencyEscalationThreshold: body.DefaultEmergencyEscalationThreshold,
		DefaultMaximumPrompts:               body.DefaultMaximumPrompts,
		DefaultCatchUpGraceSeconds:          body.DefaultCatchUpGraceSeconds,
	})
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, updated)

	return nil
}

// APITestPushover sends one immediate Routine/Inform test.
//
//	@Summary		Test Pushover connection
//	@Description	Sends a Pushover test notification. API keys require the anchor:manage action.
//	@Tags			settings
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Success		204
//	@Failure		409	{object}	api.Problem	"delivery_integration_required when Pushover is not connected"
//	@Failure		422	{object}	api.Problem
//	@Failure		503	{object}	api.Problem
//	@Router			/v1/anchor-settings/pushover-test [post]
func (h *AnchorHandler) APITestPushover(w http.ResponseWriter, r *http.Request) error {
	if err := h.connection.Test(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject); err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteNoContent(w)

	return nil
}

// APIAutomations lists owner automations.
//
//	@Summary		List automations
//	@Description	Lists owner-scoped automations. API keys require the anchor:read action.
//	@Tags			automations
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Param			limit					query		int		false	"Page size: 25, 50, or 100"
//	@Param			cursor					query		string	false	"Opaque pagination cursor"
//	@Param			search					query		string	false	"Case-insensitive name or notification-title search"
//	@Param			state					query		string	false	"Automation state"
//	@Param			status					query		string	false	"Derived schedule status: active, paused, or ended"
//	@Param			response_requirement	query		string	false	"Response requirement"
//	@Param			urgency					query		string	false	"Initial urgency"
//	@Param			schedule_kind			query		string	false	"Schedule kind"
//	@Param			sort					query		string	false	"Sort field: next_notification, name, state, or status"
//	@Param			direction				query		string	false	"Sort direction: asc or desc"
//	@Success		200						{object}	automationsListResponse
//	@Router			/v1/automations [get]
func (h *AnchorHandler) APIAutomations(w http.ResponseWriter, r *http.Request) error {
	request := automationListRequest{Limit: 25, Sort: "next_notification", Direction: "asc"}
	if err := api.ParseQuery(r, &request); err != nil {
		return err
	}
	request.Search = strings.TrimSpace(request.Search)
	if err := api.Validate(request); err != nil {
		return err
	}

	page, err := h.service.Automations(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, service.AutomationListInput{
		Search:              request.Search,
		State:               model.AutomationState(request.State),
		Status:              model.AutomationStatus(request.Status),
		ResponseRequirement: model.ResponseRequirement(request.ResponseRequirement),
		Urgency:             model.Urgency(request.Urgency),
		ScheduleKind:        model.ScheduleKind(request.ScheduleKind),
		Sort:                request.Sort,
		Direction:           request.Direction,
		Limit:               request.Limit,
		Cursor:              request.Cursor,
	})
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, automationsListResponse{
		Items:          page.Items,
		Limit:          page.Limit,
		TotalCount:     page.TotalCount,
		PageStart:      page.PageStart,
		NextCursor:     page.NextCursor,
		PreviousCursor: page.PreviousCursor,
	})

	return nil
}

type bulkAutomationRequest struct {
	Action        string   `json:"action" validate:"required,oneof=pause resume delete"`
	AutomationIDs []string `json:"automation_ids" validate:"required,min=1,max=100,dive,required"`
}

type completeNextAutomationRequest struct {
	ExpectedDueAt timestamp.Time `json:"expected_due_at"`
}

func (r completeNextAutomationRequest) Validate() error {
	if r.ExpectedDueAt.IsZero() {
		return validation.Fields(map[string]string{
			"expected_due_at": "Choose the scheduled run to complete.",
		})
	}
	return nil
}

// APIBulkAutomationAction applies one lifecycle action to owner-scoped automations.
//
//	@Summary		Bulk automation action
//	@Description	Pauses, resumes, or deletes up to 100 owner-scoped automations. Resume results fail safely when Pushover is not connected. Valid batches return per-item results. API keys require anchor:manage.
//	@Tags			automations
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			request	body		bulkAutomationRequest	true	"Bulk action"
//	@Success		200		{object}	model.BulkAutomationResponse
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/automations/bulk-actions [post]
func (h *AnchorHandler) APIBulkAutomationAction(w http.ResponseWriter, r *http.Request) error {
	var body bulkAutomationRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	body.Action = strings.TrimSpace(body.Action)
	body.AutomationIDs = uniqueNonemptyStrings(body.AutomationIDs)
	if err := api.Validate(body); err != nil {
		return err
	}

	response := h.service.BulkAutomationAction(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, service.BulkAutomationInput{
		Action:        service.BulkAutomationAction(body.Action),
		AutomationIDs: body.AutomationIDs,
	})
	api.WriteJSON(r.Context(), w, http.StatusOK, response)

	return nil
}

func uniqueNonemptyStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			result = append(result, value)
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

// APICreateAutomation creates an automation.
//
//	@Summary		Create automation
//	@Description	Creates an owner-scoped scheduled automation. Omitted delivery controls inherit the owner's current backend settings. API keys require the anchor:manage action.
//	@Tags			automations
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			request	body		automationRequest	true	"Automation"
//	@Success		201		{object}	model.Automation
//	@Failure		409		{object}	api.Problem	"delivery_integration_required for an Active Automation without Pushover"
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/automations [post]
func (h *AnchorHandler) APICreateAutomation(w http.ResponseWriter, r *http.Request) error {
	var body automationRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	normalizeAutomationRequest(&body)
	if err := api.Validate(body); err != nil {
		return err
	}

	automation, err := h.service.CreateAutomation(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, body.automation())
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusCreated, automation)

	return nil
}

// APIAutomationPreview returns the no-action delivery sequence for the next scheduled run.
//
//	@Summary		Preview automation delivery sequence
//	@Description	Validates an automation schedule and policy without persisting it, then returns the next no-action delivery sequence. API keys require the anchor:manage action.
//	@Tags			automations
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			request	body		automationPreviewRequest	true	"Automation preview"
//	@Success		200		{object}	model.AutomationPreview
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/automations/preview [post]
func (h *AnchorHandler) APIAutomationPreview(w http.ResponseWriter, r *http.Request) error {
	var body automationPreviewRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	if err := api.Validate(body); err != nil {
		return err
	}

	preview, err := h.service.PreviewAutomation(
		r.Context(),
		ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject,
		body.automation(),
	)
	if err != nil {
		if errors.Is(err, service.ErrAutomationPreviewNoRun) {
			return validation.Field("schedule", "This schedule has no future eligible run.")
		}
		if errors.Is(err, service.ErrAutomationPreviewNoDelivery) {
			return validation.Field("delivery_window", "Quiet hours and the delivery window do not allow a reachable delivery.")
		}

		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, preview)

	return nil
}

// APIAutomation returns one owner-scoped automation.
//
//	@Summary		Get automation
//	@Description	Returns one owner-scoped automation. API keys require the anchor:read action.
//	@Tags			automations
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Param			automation_id	path		string	true	"Automation ID"
//	@Success		200				{object}	model.Automation
//	@Failure		404				{object}	api.Problem
//	@Router			/v1/automations/{automation_id} [get]
func (h *AnchorHandler) APIAutomation(w http.ResponseWriter, r *http.Request) error {
	automation, err := h.service.Automation(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("automation_id"))
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, automation)

	return nil
}

// APIUpdateAutomation updates future automation configuration.
//
//	@Summary		Update automation
//	@Description	Updates future automation configuration. API keys require the anchor:manage action.
//	@Tags			automations
//	@Accept			application/merge-patch+json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			automation_id	path		string				true	"Automation ID"
//	@Param			request			body		automationRequest	true	"Automation merge patch"
//	@Success		200				{object}	model.Automation
//	@Failure		404				{object}	api.Problem
//	@Failure		409				{object}	api.Problem	"delivery_integration_required when activating without Pushover"
//	@Failure		422				{object}	api.Problem
//	@Router			/v1/automations/{automation_id} [patch]
func (h *AnchorHandler) APIUpdateAutomation(w http.ResponseWriter, r *http.Request) error {
	userID := ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject
	current, err := h.service.Automation(r.Context(), userID, r.PathValue("automation_id"))
	if err != nil {
		return mapAnchorAPIError(err)
	}

	merged, request, err := api.MergePatch[model.Automation, automationRequest](r, *current)
	if err != nil {
		return err
	}
	normalizeAutomationRequest(&request)
	if err := api.Validate(request); err != nil {
		return err
	}

	updated, err := h.service.UpdateAutomation(r.Context(), userID, &merged)
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, updated)

	return nil
}

// APIDeleteAutomation permanently deletes an automation and its cascaded operational state.
//
//	@Summary		Delete automation
//	@Description	Permanently deletes an automation and its operational state. API keys require the anchor:manage action.
//	@Tags			automations
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			automation_id	path	string	true	"Automation ID"
//	@Success		204
//	@Failure		404	{object}	api.Problem
//	@Router			/v1/automations/{automation_id} [delete]
func (h *AnchorHandler) APIDeleteAutomation(w http.ResponseWriter, r *http.Request) error {
	if err := h.service.DeleteAutomation(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("automation_id")); err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteNoContent(w)

	return nil
}

// APIDuplicateAutomation creates a paused copy.
//
//	@Summary		Duplicate automation
//	@Description	Creates a paused copy of an automation. API keys require the anchor:manage action.
//	@Tags			automations
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			automation_id	path		string	true	"Automation ID"
//	@Success		201				{object}	model.Automation
//	@Router			/v1/automations/{automation_id}/duplicate [post]
func (h *AnchorHandler) APIDuplicateAutomation(w http.ResponseWriter, r *http.Request) error {
	automation, err := h.service.DuplicateAutomation(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("automation_id"))
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusCreated, automation)

	return nil
}

// APIManualTriggerAutomation creates an immediate test notification from an automation.
//
//	@Summary		Trigger automation now
//	@Description	Creates an immediate test notification from the stored automation. API keys require the anchor:manage action.
//	@Tags			automations
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			automation_id	path		string	true	"Automation ID"
//	@Success		201				{object}	model.Notification
//	@Failure		409				{object}	api.Problem	"delivery_integration_required when Pushover is not connected"
//	@Router			/v1/automations/{automation_id}/trigger [post]
func (h *AnchorHandler) APIManualTriggerAutomation(w http.ResponseWriter, r *http.Request) error {
	notification, _, err := h.service.Trigger(
		r.Context(),
		ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject,
		r.PathValue("automation_id"),
		service.TriggerInput{IsTest: true},
	)
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusCreated, notification)

	return nil
}

// APICompleteNextAutomation completes the next scheduled run without delivery.
//
//	@Summary		Complete next automation run early
//	@Description	Records the exact next scheduled run as completed without creating delivery work, then advances the Automation schedule. API keys require the anchor:manage action.
//	@Tags			automations
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			automation_id	path		string							true	"Automation ID"
//	@Param			request			body		completeNextAutomationRequest	true	"Expected next scheduled run"
//	@Success		201				{object}	model.CompleteNextAutomationResponse
//	@Success		200				{object}	model.CompleteNextAutomationResponse	"Idempotent replay"
//	@Failure		404				{object}	api.Problem
//	@Failure		409				{object}	api.Problem	"Run unavailable, already started, or blocked by an open Notification"
//	@Failure		422				{object}	api.Problem
//	@Router			/v1/automations/{automation_id}/complete-next [post]
func (h *AnchorHandler) APICompleteNextAutomation(w http.ResponseWriter, r *http.Request) error {
	var body completeNextAutomationRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	if err := api.Validate(body); err != nil {
		return err
	}

	response, replayed, err := h.service.CompleteNextAutomation(
		r.Context(),
		ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject,
		r.PathValue("automation_id"),
		service.CompleteNextAutomationInput{ExpectedDueAt: body.ExpectedDueAt},
	)
	if err != nil {
		return mapAnchorAPIError(err)
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	api.WriteJSON(r.Context(), w, status, response)

	return nil
}

// APINotifications lists owner notifications.
//
//	@Summary		List notifications
//	@Description	Lists owner-scoped notifications with server-side search, filtering, stable sorting, and opaque cursor pagination. Date filters use the account home timezone. API keys require the anchor:read action.
//	@Tags			notifications
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Param			limit					query		int		false	"Page size from 1 to 100"	default(25)
//	@Param			cursor					query		string	false	"Opaque pagination cursor"
//	@Param			search					query		string	false	"Case-insensitive title and message search"
//	@Param			status_group			query		string	false	"Lifecycle group"	Enums(needs_attention,history)
//	@Param			state					query		string	false	"Exact Notification state"
//	@Param			origin					query		string	false	"Notification origin"	Enums(automation,api,reminder)
//	@Param			response_requirement	query		string	false	"Response requirement"	Enums(inform,acknowledge,complete)
//	@Param			urgency					query		string	false	"Current urgency"		Enums(routine,important,emergency)
//	@Param			automation_id			query		string	false	"Automation ID"
//	@Param			reminder_id				query		string	false	"Reminder ID"
//	@Param			due_from				query		string	false	"Inclusive due date in YYYY-MM-DD"
//	@Param			due_to					query		string	false	"Inclusive due date in YYYY-MM-DD"
//	@Param			resolved_from			query		string	false	"Inclusive resolved date in YYYY-MM-DD"
//	@Param			resolved_to				query		string	false	"Inclusive resolved date in YYYY-MM-DD"
//	@Param			sort					query		string	false	"Sort field"		Enums(next_action,resolved_at,due_at,title,state)
//	@Param			direction				query		string	false	"Sort direction"	Enums(asc,desc)
//	@Success		200						{object}	notificationsListResponse
//	@Failure		400						{object}	api.Problem	"invalid_cursor when the cursor does not match the view"
//	@Failure		422						{object}	api.Problem
//	@Router			/v1/notifications [get]
func (h *AnchorHandler) APINotifications(w http.ResponseWriter, r *http.Request) error {
	request := notificationListRequest{Limit: 25}
	if err := api.ParseQuery(r, &request); err != nil {
		return err
	}
	request.Search = strings.TrimSpace(request.Search)
	request.AutomationID = strings.TrimSpace(request.AutomationID)
	request.ReminderID = strings.TrimSpace(request.ReminderID)
	if request.Sort == "" {
		if request.StatusGroup == notificationGroupNeedsAttention {
			request.Sort = notificationSortNextAction
		} else {
			request.Sort = "resolved_at"
		}
	}
	if request.Direction == "" {
		switch request.Sort {
		case notificationSortNextAction, "title", "state":
			request.Direction = "asc"
		default:
			request.Direction = "desc"
		}
	}
	if err := api.Validate(request); err != nil {
		return err
	}

	page, err := h.service.Notifications(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, service.NotificationListInput{
		Search:              request.Search,
		StatusGroup:         request.StatusGroup,
		State:               model.NotificationState(request.State),
		Origin:              model.NotificationOrigin(request.Origin),
		ResponseRequirement: model.ResponseRequirement(request.ResponseRequirement),
		Urgency:             model.Urgency(request.Urgency),
		AutomationID:        request.AutomationID,
		ReminderID:          request.ReminderID,
		DueFrom:             request.DueFrom,
		DueTo:               request.DueTo,
		ResolvedFrom:        request.ResolvedFrom,
		ResolvedTo:          request.ResolvedTo,
		Sort:                request.Sort,
		Direction:           request.Direction,
		Limit:               request.Limit,
		Cursor:              request.Cursor,
	})
	if err != nil {
		return mapAnchorAPIError(err)
	}

	api.WriteJSON(r.Context(), w, http.StatusOK, notificationsListResponse{
		Items:          page.Items,
		Limit:          page.Limit,
		TotalCount:     page.TotalCount,
		PageStart:      page.PageStart,
		NextCursor:     page.NextCursor,
		PreviousCursor: page.PreviousCursor,
	})

	return nil
}

// APIDashboard returns owner-scoped operational Dashboard analytics.
//
//	@Summary		Get Dashboard analytics
//	@Description	Returns point-in-time operational counts and account-timezone response and delivery analytics. API keys require the anchor:read action.
//	@Tags			dashboard
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Param			period	query		string	false	"Analytics period"	Enums(7d,30d)	default(7d)
//	@Success		200		{object}	model.DashboardSummary
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/dashboard [get]
func (h *AnchorHandler) APIDashboard(w http.ResponseWriter, r *http.Request) error {
	request := dashboardRequest{Period: service.DashboardPeriodSevenDays}
	if err := api.ParseQuery(r, &request); err != nil {
		return err
	}
	if err := api.Validate(request); err != nil {
		return err
	}

	summary, err := h.service.Dashboard(
		r.Context(),
		ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject,
		request.Period,
	)
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, summary)

	return nil
}

// APICreateNotification creates an immediate owner-scoped notification.
//
//	@Summary		Create notification
//	@Description	Creates an immediate notification. Omitted policy fields inherit product and account defaults. API keys require the notifications:create action.
//	@Tags			notifications
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			request	body		notificationRequest	true	"Notification"
//	@Success		201		{object}	model.Notification
//	@Success		200		{object}	model.Notification
//	@Failure		409		{object}	api.Problem	"delivery_integration_required or idempotency_conflict"
//	@Failure		422		{object}	api.Problem
//	@Router			/v1/notifications [post]
func (h *AnchorHandler) APICreateNotification(w http.ResponseWriter, r *http.Request) error {
	var body notificationRequest
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	body.IdempotencyKey = strings.TrimSpace(body.IdempotencyKey)
	body.Title = strings.TrimSpace(body.Title)
	body.Message = strings.TrimSpace(body.Message)
	if err := api.Validate(body); err != nil {
		return err
	}
	responseRequirement := optionalResponseRequirement(body.ResponseRequirement)
	initialUrgency := optionalUrgency(body.InitialUrgency)
	maximumUrgency := optionalUrgency(body.MaximumUrgency)

	notification, replay, err := h.service.CreateDirectNotification(
		r.Context(),
		ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject,
		service.DirectNotificationInput{
			IdempotencyKey: body.IdempotencyKey, Title: body.Title, Message: body.Message,
			SourceURL: body.SourceURL, SourceLabel: body.SourceLabel,
			ExternalReference:   body.ExternalReference,
			ResponseRequirement: responseRequirement, InitialUrgency: initialUrgency,
			MaximumUrgency:             maximumUrgency,
			EmergencyEscalationEnabled: body.EmergencyEscalationEnabled,
			SkipEnabled:                body.SkipEnabled, SnoozeEnabled: body.SnoozeEnabled,
			RepeatSeconds: body.RepeatSeconds, CompletionGraceSeconds: body.CompletionGraceSeconds,
			ImportantEscalationThreshold: body.ImportantEscalationThreshold,
			EmergencyEscalationThreshold: body.EmergencyEscalationThreshold,
			MaximumPrompts:               body.MaximumPrompts,
			DeadlineSeconds:              body.DeadlineSeconds,
			DeliveryWindowStart:          body.DeliveryWindowStart, DeliveryWindowEnd: body.DeliveryWindowEnd,
		},
	)
	if err != nil {
		return mapAnchorAPIError(err)
	}
	status := http.StatusCreated
	if replay {
		status = http.StatusOK
	}
	api.WriteJSON(r.Context(), w, status, notification)

	return nil
}

func optionalResponseRequirement(value *string) *model.ResponseRequirement {
	if value == nil {
		return nil
	}
	converted := model.ResponseRequirement(*value)

	return &converted
}

func optionalUrgency(value *string) *model.Urgency {
	if value == nil {
		return nil
	}
	converted := model.Urgency(*value)

	return &converted
}

// APINotification returns one owner-scoped notification.
//
//	@Summary		Get notification
//	@Description	Returns one owner-scoped notification. API keys require the anchor:read action.
//	@Tags			notifications
//	@Produce		json
//	@Security		SessionCookie
//	@Security		BearerAPIKey
//	@Param			notification_id	path		string	true	"Notification ID"
//	@Success		200				{object}	model.Notification
//	@Failure		404				{object}	api.Problem
//	@Router			/v1/notifications/{notification_id} [get]
func (h *AnchorHandler) APINotification(w http.ResponseWriter, r *http.Request) error {
	notification, err := h.service.Notification(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("notification_id"))
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, notification)

	return nil
}

// APIRespondNotification applies an explicit owner action.
//
//	@Summary		Respond to notification
//	@Description	Applies an action to an owner-scoped notification. API keys require the anchor:manage action.
//	@Tags			notifications
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			notification_id	path		string			true	"Notification ID"
//	@Param			request			body		responseRequest	false	"Action parameters"
//	@Success		200				{object}	model.Notification
//	@Failure		409				{object}	api.Problem
//	@Router			/v1/notifications/{notification_id}/acknowledge [post]
//	@Router			/v1/notifications/{notification_id}/complete [post]
//	@Router			/v1/notifications/{notification_id}/skip [post]
//	@Router			/v1/notifications/{notification_id}/cancel [post]
func (h *AnchorHandler) APIRespondNotification(w http.ResponseWriter, r *http.Request) error {
	var body responseRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &body); err != nil {
			return err
		}
	}

	notification, err := h.service.Respond(r.Context(), ctxkeys.Get(r.Context(), ctxkeys.Principal).Subject, r.PathValue("notification_id"), r.PathValue("action"), body.SnoozedUntil, body.Note)
	if err != nil {
		return mapAnchorAPIError(err)
	}
	api.WriteJSON(r.Context(), w, http.StatusOK, notification)

	return nil
}

func (h *AnchorHandler) APIAcknowledgeNotification(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "acknowledge")

	return h.APIRespondNotification(w, r)
}

func (h *AnchorHandler) APICompleteNotification(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "complete")

	return h.APIRespondNotification(w, r)
}

// APISnoozeNotification postpones the current escalation step before its fixed deadline.
//
//	@Summary		Snooze notification
//	@Description	Postpones an owner-scoped notification and replays the same escalation step and urgency at the requested time. Explicit snooze times bypass quiet hours and delivery windows but must be in the future and strictly before the fixed deadline. API keys require the anchor:manage action.
//	@Tags			notifications
//	@Accept			json
//	@Produce		json
//	@Security		SessionCookie && CSRFToken
//	@Security		BearerAPIKey
//	@Param			notification_id	path		string			true	"Notification ID"
//	@Param			request			body		responseRequest	true	"Snooze parameters"
//	@Success		200				{object}	model.Notification
//	@Failure		409				{object}	api.Problem
//	@Failure		422				{object}	api.Problem
//	@Router			/v1/notifications/{notification_id}/snooze [post]
func (h *AnchorHandler) APISnoozeNotification(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "snooze")

	return h.APIRespondNotification(w, r)
}

func (h *AnchorHandler) APISkipNotification(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "skip")

	return h.APIRespondNotification(w, r)
}

func (h *AnchorHandler) APICancelNotification(w http.ResponseWriter, r *http.Request) error {
	r.SetPathValue("action", "cancel")

	return h.APIRespondNotification(w, r)
}

func (r automationRequest) automation() *model.Automation {
	schedule := model.ScheduleSpec{}
	if r.Schedule != nil {
		schedule = *r.Schedule
	}

	return &model.Automation{
		Name: r.Name, State: model.AutomationState(r.State),
		ResponseRequirement: model.ResponseRequirement(r.ResponseRequirement),
		InitialUrgency:      model.Urgency(r.InitialUrgency),
		MaximumUrgency:      model.Urgency(r.MaximumUrgency), EmergencyEscalationEnabled: r.EmergencyEscalationEnabled,
		SkipEnabled: r.SkipEnabled, SnoozeEnabled: r.SnoozeEnabled, RepeatSeconds: r.RepeatSeconds,
		CompletionGraceSeconds:       r.CompletionGraceSeconds,
		ImportantEscalationThreshold: r.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: r.EmergencyEscalationThreshold,
		MaximumPrompts:               r.MaximumPrompts, DeadlineSeconds: r.DeadlineSeconds,
		DeliveryWindowStart: r.DeliveryWindowStart, DeliveryWindowEnd: r.DeliveryWindowEnd,
		OverlapEnabled: r.OverlapEnabled,
		Title:          r.Title, Message: r.Message, SourceURL: r.SourceURL, SourceLabel: r.SourceLabel,
		Schedule: schedule,
	}
}

func (r automationPreviewRequest) automation() *model.Automation {
	schedule := model.ScheduleSpec{}
	if r.Schedule != nil {
		schedule = *r.Schedule
	}

	return &model.Automation{
		ResponseRequirement:          model.ResponseRequirement(r.ResponseRequirement),
		InitialUrgency:               model.Urgency(r.InitialUrgency),
		MaximumUrgency:               model.Urgency(r.MaximumUrgency),
		EmergencyEscalationEnabled:   r.EmergencyEscalationEnabled,
		RepeatSeconds:                r.RepeatSeconds,
		CompletionGraceSeconds:       r.CompletionGraceSeconds,
		ImportantEscalationThreshold: r.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: r.EmergencyEscalationThreshold,
		MaximumPrompts:               r.MaximumPrompts,
		DeadlineSeconds:              r.DeadlineSeconds,
		DeliveryWindowStart:          r.DeliveryWindowStart,
		DeliveryWindowEnd:            r.DeliveryWindowEnd,
		Schedule:                     schedule,
	}
}

func normalizeAutomationRequest(request *automationRequest) {
	request.Name = strings.TrimSpace(request.Name)
	if request.Title != nil {
		value := strings.TrimSpace(*request.Title)
		request.Title = &value
	}
	if request.Message != nil {
		value := strings.TrimSpace(*request.Message)
		request.Message = &value
	}
}

func mapAnchorAPIError(err error) error {
	switch {
	case errors.Is(err, repository.ErrAutomationNotFound), errors.Is(err, repository.ErrNotificationNotFound),
		errors.Is(err, repository.ErrReminderNotFound):
		return api.Error(http.StatusNotFound, "not_found", "Not found", "The requested resource was not found.")
	case errors.Is(err, service.ErrAnchorSettingsRequired):
		return api.Error(http.StatusNotFound, "anchor_settings_required", "Settings required", "Complete Anchor onboarding first.")
	case errors.Is(err, service.ErrAutomationInactive):
		return api.Error(http.StatusConflict, "automation_inactive", "Automation inactive", "The selected automation is not active.")
	case errors.Is(err, service.ErrAutomationNotCompletionRequired):
		return api.Error(http.StatusConflict, "automation_not_completion_required", "Completion unavailable", "This Automation does not require completion.")
	case errors.Is(err, service.ErrAutomationOpenNotification):
		return api.Error(http.StatusConflict, "open_notification_requires_action", "Complete the current Notification", "This Automation already has an unresolved Notification. Complete it before completing the next run early.")
	case errors.Is(err, service.ErrAutomationUpcomingRunStarted):
		return api.Error(http.StatusConflict, "upcoming_run_started", "Notification already started", "This scheduled run has already created a Notification.")
	case errors.Is(err, service.ErrAutomationCompleteNextUnavailable):
		return api.Error(http.StatusConflict, "complete_next_unavailable", "Scheduled run changed", "The next scheduled run is no longer available to complete early.")
	case errors.Is(err, service.ErrAutomationEnded):
		return api.Error(http.StatusConflict, "automation_ended", "Automation schedule ended", "Update the Automation schedule before resuming it.")
	case errors.Is(err, service.ErrDeliveryIntegrationRequired):
		return api.Error(http.StatusConflict, "delivery_integration_required", "Pushover connection required", "Connect Pushover in Anchor Settings before enabling delivery.")
	case errors.Is(err, service.ErrActiveAutomationsRequireDelivery):
		return api.Error(http.StatusConflict, "active_automations_require_delivery", "Pause active schedules", "Pause every Automation and Reminder with a future scheduled run before clearing Pushover credentials.")
	case errors.Is(err, repository.ErrIdempotencyConflict):
		return api.Error(http.StatusConflict, "idempotency_conflict", "Idempotency conflict", "The idempotency key was already used with different content.")
	case errors.Is(err, repository.ErrReminderDeleted):
		return api.Error(http.StatusConflict, "reminder_deleted", "Reminder deleted", "This idempotent request refers to a deleted Reminder.")
	case errors.Is(err, service.ErrReminderStarted):
		return api.Error(http.StatusConflict, "reminder_started", "Reminder already started", "Manage the existing Notification or create a new Reminder.")
	case errors.Is(err, repository.ErrPolicyConflict):
		return api.Error(http.StatusConflict, "policy_conflict", "Policy changed", "Reload the birthday policy and retry the update.")
	case errors.Is(err, service.ErrAutomationProviderCancel):
		return api.Error(http.StatusServiceUnavailable, "provider_cancellation_failed", "Cancellation incomplete", "Provider cancellation could not be confirmed. Retry the request.")
	case errors.Is(err, service.ErrSnoozeAfterDeadline):
		return api.Error(http.StatusUnprocessableEntity, "snooze_after_deadline", "Snooze exceeds deadline", "Choose a snooze time before this Notification's deadline.")
	case errors.Is(err, service.ErrInvalidSnoozeTime):
		return api.Error(http.StatusUnprocessableEntity, "invalid_snooze_time", "Invalid snooze time", "Choose a snooze time later than the current time.")
	case errors.Is(err, service.ErrInvalidReminderLocalDueAt):
		return api.Validation(map[string]string{
			"local_due_at": "Choose a future local time that exists in your Anchor home timezone.",
		})
	case errors.Is(err, service.ErrInvalidNotificationAction), errors.Is(err, repository.ErrNotificationConflict):
		return api.Error(http.StatusConflict, "notification_action_conflict", "Action unavailable", "The action is unavailable in the current notification state.")
	case errors.Is(err, service.ErrInvalidAutomation), errors.Is(err, service.ErrInvalidNotification), errors.Is(err, service.ErrInvalidSchedule),
		errors.Is(err, service.ErrInvalidReminder), errors.Is(err, service.ErrInvalidBirthdayPolicy):
		return api.Error(http.StatusUnprocessableEntity, "invalid_anchor_configuration", "Invalid configuration", "One or more Anchor fields are invalid.")
	case errors.Is(err, service.ErrInvalidAutomationCursor):
		return api.Error(http.StatusBadRequest, "invalid_cursor", "Invalid cursor", "The automation page cursor is invalid for this view.")
	case errors.Is(err, service.ErrInvalidNotificationCursor):
		return api.Error(http.StatusBadRequest, "invalid_cursor", "Invalid cursor", "The notification page cursor is invalid for this view.")
	case errors.Is(err, service.ErrInvalidReminderCursor):
		return api.Error(http.StatusUnprocessableEntity, "invalid_cursor", "Invalid cursor", "The reminder page cursor is invalid for this view.")
	case errors.Is(err, pushover.ErrInvalidCredentials):
		return api.Error(http.StatusUnprocessableEntity, "pushover_invalid_credentials", "Pushover credentials rejected", "Pushover rejected the configured credentials.")
	case errors.Is(err, pushover.ErrInvalidContent):
		return api.Error(http.StatusUnprocessableEntity, "pushover_invalid_content", "Pushover request rejected", "Pushover rejected the test notification.")
	case errors.Is(err, pushover.ErrTemporary):
		return api.Error(http.StatusServiceUnavailable, "pushover_unavailable", "Pushover unavailable", "Pushover could not be reached. Try again later.")
	default:
		return err
	}
}
