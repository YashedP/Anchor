//nolint:testpackage // Same-package test exercises the request DTO's custom validation contract.
package handler

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/validation"
)

var errTestProviderUnavailable = errors.New("provider unavailable")

func TestSettingsRequestValidationIdentifiesInvalidFields(t *testing.T) {
	t.Parallel()

	token := "short"
	userKey := "abcdefghijklmnopqrstuvwxyz1234"
	importantThreshold := 10
	emergencyThreshold := 15
	maximumPrompts := 5
	err := settingsRequest{
		HomeTimezone:                        "America/Not_A_Zone",
		QuietStart:                          "25:00",
		QuietEnd:                            "07:00",
		PushoverApplicationToken:            &token,
		PushoverUserKey:                     &userKey,
		DefaultImportantEscalationThreshold: &importantThreshold,
		DefaultEmergencyEscalationThreshold: &emergencyThreshold,
		DefaultMaximumPrompts:               &maximumPrompts,
	}.Validate()

	var validationErr *validation.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Validate() error = %v, want validation error", err)
	}

	fields := validationErr.Fields()
	for _, field := range []string{
		"home_timezone",
		"quiet_start",
		"pushover_application_token",
		"default_maximum_prompts",
	} {
		if fields[field] == "" {
			t.Errorf("Validate() missing field %q: %#v", field, fields)
		}
	}

	if fields["quiet_end"] != "" {
		t.Errorf("Validate() quiet_end = %q, want valid", fields["quiet_end"])
	}

	if fields["pushover_user_key"] != "" {
		t.Errorf("Validate() pushover_user_key = %q, want valid", fields["pushover_user_key"])
	}
}

func TestSettingsAndAutomationRequestsAllowBackendDeliveryDefaults(t *testing.T) {
	t.Parallel()

	zero := 0
	title, message := "Backend defaults", "Use account defaults."
	schedule := model.ScheduleSpec{Version: 1, Kind: model.ScheduleDaily}

	if err := api.Validate(settingsRequest{
		HomeTimezone:               "UTC",
		QuietStart:                 "22:00",
		QuietEnd:                   "07:00",
		DefaultCatchUpGraceSeconds: &zero,
	}); err != nil {
		t.Fatalf("Validate(settingsRequest) error = %v, want omitted backend defaults and explicit zero grace", err)
	}

	if err := api.Validate(automationRequest{
		Name:                "Backend defaults",
		State:               "paused",
		ResponseRequirement: "acknowledge",
		InitialUrgency:      "routine",
		MaximumUrgency:      "important",
		Title:               &title,
		Message:             &message,
		Schedule:            &schedule,
	}); err != nil {
		t.Fatalf("Validate(automationRequest) error = %v, want omitted backend defaults", err)
	}
}

func TestMapAnchorAPIErrorIdentifiesInvalidSnoozeTime(t *testing.T) {
	t.Parallel()

	err := mapAnchorAPIError(service.ErrInvalidSnoozeTime)
	if !api.IsProblem(err, http.StatusUnprocessableEntity, "invalid_snooze_time") {
		t.Fatalf("mapAnchorAPIError() = %v, want invalid_snooze_time problem", err)
	}
}

func TestMapAnchorAPIErrorIdentifiesSnoozeAfterDeadline(t *testing.T) {
	t.Parallel()

	err := mapAnchorAPIError(service.ErrSnoozeAfterDeadline)
	if !api.IsProblem(err, http.StatusUnprocessableEntity, "snooze_after_deadline") {
		t.Fatalf("mapAnchorAPIError() = %v, want snooze_after_deadline problem", err)
	}
}

func TestReminderRequestRejectsCrossKindFields(t *testing.T) {
	t.Parallel()

	due := timestamp.From(time.Now().Add(time.Hour))
	message := "Not allowed"

	tests := []reminderCreateRequest{
		{
			IdempotencyKey: "birthday", Kind: "birthday", Name: "Ada", DueAt: &due,
			Birthday: &model.BirthdayDate{Month: 12, Day: 10},
		},
		{
			IdempotencyKey: "one-time", Kind: "one_time", Name: "Call", Message: &message,
			DueAt: &due, Birthday: &model.BirthdayDate{Month: 12, Day: 10},
		},
	}
	for _, request := range tests {
		if err := api.Validate(request); err == nil {
			t.Fatalf("Validate(%s) error = nil", request.Kind)
		}
	}
}

func TestReminderRequestValidatesLocalDueAtContract(t *testing.T) {
	t.Parallel()

	due := timestamp.From(time.Now().Add(time.Hour))
	validLocal := "2026-11-02T09:00"
	invalidLocal := "2026-11-02T09:00:00"

	tests := []reminderCreateRequest{
		{IdempotencyKey: "missing", Kind: "one_time", Name: "Missing"},
		{IdempotencyKey: "both", Kind: "one_time", Name: "Both", DueAt: &due, LocalDueAt: &validLocal},
		{IdempotencyKey: "malformed", Kind: "one_time", Name: "Malformed", LocalDueAt: &invalidLocal},
		{
			IdempotencyKey: "birthday-local", Kind: "birthday", Name: "Ada",
			LocalDueAt: &validLocal, Birthday: &model.BirthdayDate{Month: 12, Day: 10},
		},
	}
	for _, request := range tests {
		if err := api.Validate(request); err == nil {
			t.Fatalf("Validate(%s) error = nil", request.IdempotencyKey)
		}
	}

	valid := reminderCreateRequest{
		IdempotencyKey: "local", Kind: "one_time", Name: "Local", LocalDueAt: &validLocal,
	}
	if err := api.Validate(valid); err != nil {
		t.Fatalf("Validate(valid local reminder) error = %v", err)
	}
}

func TestReminderPatchValidatesDueTimeFieldPresence(t *testing.T) {
	t.Parallel()

	validLocal := "2026-11-02T09:00"

	tests := []struct {
		name    string
		kind    model.ReminderKind
		request reminderPatchRequest
		fields  api.MergePatchFieldSet
	}{
		{
			name:    "both due representations",
			kind:    model.ReminderKindOneTime,
			request: reminderPatchRequest{LocalDueAt: &validLocal},
			fields:  api.MergePatchFieldSet{"due_at": {}, "local_due_at": {}},
		},
		{
			name:   "explicit local null",
			kind:   model.ReminderKindOneTime,
			fields: api.MergePatchFieldSet{"local_due_at": {}},
		},
		{
			name:    "birthday local due",
			kind:    model.ReminderKindBirthday,
			request: reminderPatchRequest{LocalDueAt: &validLocal},
			fields:  api.MergePatchFieldSet{"local_due_at": {}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if err := validateReminderPatch(test.kind, test.request, test.fields); err == nil {
				t.Fatal("validateReminderPatch() error = nil")
			}
		})
	}
}

func TestMapAnchorAPIErrorIdentifiesReminderConflicts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err  error
		code string
	}{
		{err: repository.ErrReminderDeleted, code: "reminder_deleted"},
		{err: service.ErrReminderStarted, code: "reminder_started"},
	}
	for _, test := range tests {
		if err := mapAnchorAPIError(test.err); !api.IsProblem(err, http.StatusConflict, test.code) {
			t.Fatalf("mapAnchorAPIError(%v) = %v", test.err, err)
		}
	}
}

func TestMapAnchorAPIErrorMakesProviderCancellationRetryable(t *testing.T) {
	t.Parallel()

	err := mapAnchorAPIError(errors.Join(service.ErrAutomationProviderCancel, errTestProviderUnavailable))
	if !api.IsProblem(err, http.StatusServiceUnavailable, "provider_cancellation_failed") {
		t.Fatalf("mapAnchorAPIError() = %v, want retryable provider cancellation problem", err)
	}
}

func TestAutomationListAndBulkRequestValidation(t *testing.T) {
	t.Parallel()

	if err := api.Validate(automationListRequest{
		Limit: 25, Sort: "next_notification", Direction: "asc",
		State: "active", Status: "ended", ResponseRequirement: "complete",
		Urgency: "important", ScheduleKind: "weekly",
	}); err != nil {
		t.Fatalf("Validate(automationListRequest) error = %v", err)
	}

	if err := api.Validate(automationListRequest{
		Limit: 30, Sort: "updated_at", Direction: "sideways",
	}); err == nil {
		t.Fatal("Validate(invalid automationListRequest) error = nil")
	}

	ids := uniqueNonemptyStrings([]string{" automation-1 ", "automation-1", "automation-2"})
	if len(ids) != 2 || ids[0] != "automation-1" || ids[1] != "automation-2" {
		t.Fatalf("uniqueNonemptyStrings() = %#v", ids)
	}

	if err := api.Validate(bulkAutomationRequest{Action: "pause", AutomationIDs: ids}); err != nil {
		t.Fatalf("Validate(bulkAutomationRequest) error = %v", err)
	}
}

func TestNotificationListRequestValidation(t *testing.T) {
	t.Parallel()

	if err := api.Validate(notificationListRequest{
		Limit: 25, StatusGroup: "history", State: "completed",
		Origin: "automation", ResponseRequirement: "complete",
		Urgency: "important", ResolvedFrom: "2026-07-01",
		ResolvedTo: "2026-07-31", Sort: "resolved_at", Direction: "desc",
	}); err != nil {
		t.Fatalf("Validate(notificationListRequest) error = %v", err)
	}

	err := (notificationListRequest{
		Limit: 25, StatusGroup: "history", State: "active",
		DueFrom: "2026-07-31", DueTo: "2026-07-01",
		ResolvedFrom: "not-a-date", Sort: "next_action", Direction: "desc",
	}).Validate()

	var validationErr *validation.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Validate(notificationListRequest) error = %v, want validation error", err)
	}

	fields := validationErr.Fields()
	for _, field := range []string{"state", "due_from", "due_to", "resolved_from", "sort"} {
		if fields[field] == "" {
			t.Errorf("Validate(notificationListRequest) missing field %q: %#v", field, fields)
		}
	}
}

func TestDashboardRequestValidation(t *testing.T) {
	t.Parallel()

	for _, period := range []string{"7d", "30d"} {
		if err := api.Validate(dashboardRequest{Period: period}); err != nil {
			t.Fatalf("Validate(dashboardRequest{%q}) error = %v", period, err)
		}
	}

	if err := api.Validate(dashboardRequest{Period: "90d"}); err == nil {
		t.Fatal("Validate(dashboardRequest{90d}) error = nil")
	}
}

func TestMapAnchorAPIErrorIdentifiesInvalidNotificationCursor(t *testing.T) {
	t.Parallel()

	err := mapAnchorAPIError(service.ErrInvalidNotificationCursor)
	if !api.IsProblem(err, http.StatusBadRequest, "invalid_cursor") {
		t.Fatalf("mapAnchorAPIError() = %v, want invalid_cursor problem", err)
	}
}

func TestAutomationPreviewRequestReturnsFieldSpecificPolicyAndScheduleErrors(t *testing.T) {
	t.Parallel()

	importantAt, emergencyAt := 4, 3
	windowStart := "25:00"
	err := (automationPreviewRequest{
		ResponseRequirement:          "acknowledge",
		InitialUrgency:               "routine",
		MaximumUrgency:               "emergency",
		EmergencyEscalationEnabled:   true,
		ImportantEscalationThreshold: &importantAt,
		EmergencyEscalationThreshold: &emergencyAt,
		MaximumPrompts:               4,
		DeliveryWindowStart:          &windowStart,
		Schedule: &model.ScheduleSpec{
			Version: 1, Kind: model.ScheduleDaily, ActiveStart: "not-a-date",
		},
	}).Validate()

	var validationErr *validation.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Validate() error = %v, want validation error", err)
	}

	fields := validationErr.Fields()
	for _, field := range []string{
		"emergency_escalation_threshold",
		"delivery_window",
		"schedule",
	} {
		if fields[field] == "" {
			t.Errorf("Validate() missing field %q: %#v", field, fields)
		}
	}
}

func TestMapAnchorAPIErrorIdentifiesInvalidAutomationCursor(t *testing.T) {
	t.Parallel()

	err := mapAnchorAPIError(service.ErrInvalidAutomationCursor)
	if !api.IsProblem(err, http.StatusBadRequest, "invalid_cursor") {
		t.Fatalf("mapAnchorAPIError() = %v, want invalid_cursor problem", err)
	}
}

func TestMapAnchorAPIErrorIdentifiesCompleteNextConflicts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		code string
	}{
		{name: "response requirement", err: service.ErrAutomationNotCompletionRequired, code: "automation_not_completion_required"},
		{name: "open notification", err: service.ErrAutomationOpenNotification, code: "open_notification_requires_action"},
		{name: "run started", err: service.ErrAutomationUpcomingRunStarted, code: "upcoming_run_started"},
		{name: "schedule changed", err: service.ErrAutomationCompleteNextUnavailable, code: "complete_next_unavailable"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := mapAnchorAPIError(test.err)
			if !api.IsProblem(err, http.StatusConflict, test.code) {
				t.Fatalf("mapAnchorAPIError() = %v, want %s problem", err, test.code)
			}
		})
	}
}
