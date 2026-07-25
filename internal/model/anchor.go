package model

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/YashedP/Anchor/internal/timestamp"
)

var (
	errUnsupportedScheduleValue = errors.New("unsupported schedule value")
	errUnsupportedExternalValue = errors.New("unsupported external reference value")
)

type (
	AutomationState     string
	AutomationType      string
	ResponseRequirement string
	Urgency             string
	OccurrenceState     string
	DeliveryState       string
	ConnectionHealth    string
)

const (
	AutomationStateActive AutomationState = "active"
	AutomationStatePaused AutomationState = "paused"

	AutomationTypeReminder   AutomationType = "reminder"
	AutomationTypeAPITrigger AutomationType = "api_trigger"

	ResponseInform      ResponseRequirement = "inform"
	ResponseAcknowledge ResponseRequirement = "acknowledge"
	ResponseComplete    ResponseRequirement = "complete"

	UrgencyRoutine   Urgency = "routine"
	UrgencyImportant Urgency = "important"
	UrgencyEmergency Urgency = "emergency"

	OccurrenceQueued         OccurrenceState = "queued"
	OccurrenceActive         OccurrenceState = "active"
	OccurrenceSnoozed        OccurrenceState = "snoozed"
	OccurrenceSent           OccurrenceState = "sent"
	OccurrenceAcknowledged   OccurrenceState = "acknowledged"
	OccurrenceCompleted      OccurrenceState = "completed"
	OccurrenceSkipped        OccurrenceState = "skipped"
	OccurrenceMissed         OccurrenceState = "missed"
	OccurrenceSuppressed     OccurrenceState = "suppressed"
	OccurrenceDeliveryFailed OccurrenceState = "delivery_failed"
	OccurrenceCanceled       OccurrenceState = "canceled"

	DeliveryQueued   DeliveryState = "queued"
	DeliveryClaimed  DeliveryState = "claimed"
	DeliveryAccepted DeliveryState = "accepted"
	DeliveryCanceled DeliveryState = "canceled"
	DeliveryFailed   DeliveryState = "failed"

	ConnectionUntested  ConnectionHealth = "untested"
	ConnectionHealthy   ConnectionHealth = "healthy"
	ConnectionUnhealthy ConnectionHealth = "unhealthy"
)

type ScheduleKind string

const (
	ScheduleOneTime  ScheduleKind = "one_time"
	ScheduleDaily    ScheduleKind = "daily"
	ScheduleWeekly   ScheduleKind = "weekly"
	ScheduleMonthly  ScheduleKind = "monthly"
	ScheduleInterval ScheduleKind = "interval"
)

type ScheduleSpec struct {
	Version       int          `json:"version"`
	Kind          ScheduleKind `json:"kind"`
	OneTimeAt     string       `json:"one_time_at,omitempty"`
	Times         []string     `json:"times,omitempty"`
	Weekdays      []int        `json:"weekdays,omitempty"`
	DayOfMonth    int          `json:"day_of_month,omitempty"`
	IntervalValue int          `json:"interval_value,omitempty"`
	IntervalUnit  string       `json:"interval_unit,omitempty"`
	ActiveStart   string       `json:"active_start"`
	ActiveEnd     string       `json:"active_end,omitempty"`
}

func (s ScheduleSpec) Value() (driver.Value, error) {
	if s.Kind == "" {
		return nil, nil
	}

	value, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("marshal schedule specification: %w", err)
	}

	return string(value), nil
}

func (s *ScheduleSpec) Scan(value any) error {
	if value == nil {
		*s = ScheduleSpec{}

		return nil
	}

	var raw []byte
	switch typed := value.(type) {
	case string:
		raw = []byte(typed)
	case []byte:
		raw = typed
	default:
		return fmt.Errorf("%w: %T", errUnsupportedScheduleValue, value)
	}

	if err := json.Unmarshal(raw, s); err != nil {
		return fmt.Errorf("decode schedule specification: %w", err)
	}

	return nil
}

type ExternalReference struct {
	System       string `json:"system"`
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
}

type JSONExternalReference struct {
	Reference *ExternalReference
}

func (r JSONExternalReference) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.Reference)
}

func (r JSONExternalReference) ValueForDB() (driver.Value, error) {
	if r.Reference == nil {
		return nil, nil
	}

	value, err := json.Marshal(r.Reference)
	if err != nil {
		return nil, fmt.Errorf("marshal external reference: %w", err)
	}

	return string(value), nil
}

func (r JSONExternalReference) Value() (driver.Value, error) {
	return r.ValueForDB()
}

func (r *JSONExternalReference) Scan(value any) error {
	if value == nil {
		r.Reference = nil

		return nil
	}

	var raw []byte
	switch typed := value.(type) {
	case string:
		raw = []byte(typed)
	case []byte:
		raw = typed
	default:
		return fmt.Errorf("%w: %T", errUnsupportedExternalValue, value)
	}

	var decoded ExternalReference
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fmt.Errorf("decode external reference: %w", err)
	}

	r.Reference = &decoded

	return nil
}

type AnchorSettings struct {
	UserID                     string           `db:"user_id"                         json:"-"`
	HomeTimezone               string           `db:"home_timezone"                   json:"home_timezone"`
	QuietEnabled               bool             `db:"quiet_enabled"                   json:"quiet_enabled"`
	QuietStart                 string           `db:"quiet_start"                     json:"quiet_start"`
	QuietEnd                   string           `db:"quiet_end"                       json:"quiet_end"`
	GlobalPauseUntil           *timestamp.Time  `db:"global_pause_until"              json:"global_pause_until,omitempty"`
	PushoverTokenCiphertext    []byte           `db:"pushover_token_ciphertext"       json:"-"`
	PushoverTokenNonce         []byte           `db:"pushover_token_nonce"            json:"-"`
	PushoverUserCiphertext     []byte           `db:"pushover_user_ciphertext"        json:"-"`
	PushoverUserNonce          []byte           `db:"pushover_user_nonce"             json:"-"`
	EncryptionKeyVersion       int              `db:"encryption_key_version"          json:"-"`
	ConnectionHealth           ConnectionHealth `db:"connection_health"               json:"connection_health"`
	ConnectionLastTestedAt     *timestamp.Time  `db:"connection_last_tested_at"       json:"connection_last_tested_at,omitempty"`
	DefaultRepeatSeconds       int              `db:"default_repeat_seconds"          json:"default_repeat_seconds"`
	DefaultCompletionGrace     int              `db:"default_completion_grace_seconds" json:"default_completion_grace_seconds"`
	DefaultEscalationThreshold int              `db:"default_escalation_threshold"    json:"default_escalation_threshold"`
	DefaultMaximumPrompts      int              `db:"default_maximum_prompts"         json:"default_maximum_prompts"`
	DefaultCatchUpGraceSeconds int              `db:"default_catch_up_grace_seconds"  json:"default_catch_up_grace_seconds"`
	HasPushoverCredentials     bool             `db:"-"                               json:"has_pushover_credentials"`
	CreatedAt                  timestamp.Time   `db:"created_at"                      json:"created_at"`
	UpdatedAt                  timestamp.Time   `db:"updated_at"                      json:"updated_at"`
}

type Automation struct {
	ID                         string              `db:"id"                           json:"id"`
	UserID                     string              `db:"user_id"                      json:"-"`
	Name                       string              `db:"name"                         json:"name"`
	State                      AutomationState     `db:"state"                        json:"state"`
	AutomationType             AutomationType      `db:"automation_type"               json:"automation_type"`
	ResponseRequirement        ResponseRequirement `db:"response_requirement"         json:"response_requirement"`
	InitialUrgency             Urgency             `db:"initial_urgency"              json:"initial_urgency"`
	MaximumUrgency             Urgency             `db:"maximum_urgency"              json:"maximum_urgency"`
	EmergencyEscalationEnabled bool                `db:"emergency_escalation_enabled" json:"emergency_escalation_enabled"`
	SkipEnabled                bool                `db:"skip_enabled"                  json:"skip_enabled"`
	SnoozeEnabled              bool                `db:"snooze_enabled"                json:"snooze_enabled"`
	RepeatSeconds              int                 `db:"repeat_seconds"                json:"repeat_seconds"`
	CompletionGraceSeconds     int                 `db:"completion_grace_seconds"      json:"completion_grace_seconds"`
	EscalationThreshold        int                 `db:"escalation_threshold"          json:"escalation_threshold"`
	MaximumPrompts             int                 `db:"maximum_prompts"               json:"maximum_prompts"`
	DeadlineSeconds            *int                `db:"deadline_seconds"              json:"deadline_seconds,omitempty"`
	DeliveryWindowStart        *string             `db:"delivery_window_start"         json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd          *string             `db:"delivery_window_end"           json:"delivery_window_end,omitempty"`
	CooldownSeconds            int                 `db:"cooldown_seconds"              json:"cooldown_seconds"`
	OverlapEnabled             bool                `db:"overlap_enabled"               json:"overlap_enabled"`
	Title                      *string             `db:"title"                         json:"title,omitempty"`
	Message                    *string             `db:"message"                       json:"message,omitempty"`
	SourceURL                  *string             `db:"source_url"                    json:"source_url,omitempty"`
	SourceLabel                *string             `db:"source_label"                  json:"source_label,omitempty"`
	Schedule                   ScheduleSpec        `db:"schedule_spec"                 json:"schedule,omitzero"`
	ExceptionDates             []string            `db:"-"                             json:"exception_dates,omitempty"`
	NextDueAt                  *timestamp.Time     `db:"next_due_at"                   json:"next_due_at,omitempty"`
	CreatedAt                  timestamp.Time      `db:"created_at"                    json:"created_at"`
	UpdatedAt                  timestamp.Time      `db:"updated_at"                    json:"updated_at"`
}

type NotificationOccurrence struct {
	ID                     string                   `db:"id"                      json:"id"`
	PublicID               string                   `db:"public_id"               json:"public_id"`
	UserID                 string                   `db:"user_id"                 json:"-"`
	AutomationID           string                   `db:"automation_id"                 json:"automation_id"`
	AutomationType         AutomationType           `db:"automation_type"          json:"automation_type"`
	IsTest                 bool                     `db:"is_test"                 json:"is_test"`
	IdempotencyKey         *string                  `db:"idempotency_key"         json:"-"`
	CanonicalRequestHash   *string                  `db:"canonical_request_hash"  json:"-"`
	Title                  string                   `db:"title"                   json:"title"`
	Message                string                   `db:"message"                 json:"message"`
	SourceURL              *string                  `db:"source_url"              json:"source_url,omitempty"`
	SourceLabel            *string                  `db:"source_label"            json:"source_label,omitempty"`
	ExternalReference      JSONExternalReference    `db:"external_reference"      json:"external_reference,omitzero"`
	ResponseRequirement    ResponseRequirement      `db:"response_requirement"    json:"response_requirement"`
	InitialUrgency         Urgency                  `db:"initial_urgency"         json:"initial_urgency"`
	CurrentUrgency         Urgency                  `db:"current_urgency"         json:"current_urgency"`
	MaximumUrgency         Urgency                  `db:"maximum_urgency"         json:"maximum_urgency"`
	DeliveryWindowStart    *string                  `db:"delivery_window_start"   json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd      *string                  `db:"delivery_window_end"     json:"delivery_window_end,omitempty"`
	SkipEnabled            bool                     `db:"skip_enabled"             json:"skip_enabled"`
	SnoozeEnabled          bool                     `db:"snooze_enabled"           json:"snooze_enabled"`
	RepeatSeconds          int                      `db:"repeat_seconds"           json:"repeat_seconds"`
	CompletionGraceSeconds int                      `db:"completion_grace_seconds" json:"completion_grace_seconds"`
	EscalationThreshold    int                      `db:"escalation_threshold"     json:"escalation_threshold"`
	MaximumPrompts         int                      `db:"maximum_prompts"          json:"maximum_prompts"`
	State                  OccurrenceState          `db:"state"                    json:"state"`
	ConfiguredTimezone     string                   `db:"configured_timezone"      json:"configured_timezone"`
	DueAt                  timestamp.Time           `db:"due_at"                  json:"due_at"`
	DeadlineAt             *timestamp.Time          `db:"deadline_at"             json:"deadline_at,omitempty"`
	SnoozedUntil           *timestamp.Time          `db:"snoozed_until"           json:"snoozed_until,omitempty"`
	AcknowledgedAt         *timestamp.Time          `db:"acknowledged_at"         json:"acknowledged_at,omitempty"`
	CompletedAt            *timestamp.Time          `db:"completed_at"            json:"completed_at,omitempty"`
	SkippedAt              *timestamp.Time          `db:"skipped_at"              json:"skipped_at,omitempty"`
	SkipNote               *string                  `db:"skip_note"               json:"skip_note,omitempty"`
	MissedAt               *timestamp.Time          `db:"missed_at"               json:"missed_at,omitempty"`
	SuppressedAt           *timestamp.Time          `db:"suppressed_at"           json:"suppressed_at,omitempty"`
	PromptCount            int                      `db:"prompt_count"             json:"prompt_count"`
	AttemptCount           int                      `db:"attempt_count"            json:"attempt_count"`
	NextPromptAt           *timestamp.Time          `db:"next_prompt_at"           json:"next_prompt_at,omitempty"`
	CreatedAt              timestamp.Time           `db:"created_at"               json:"created_at"`
	UpdatedAt              timestamp.Time           `db:"updated_at"               json:"updated_at"`
	DeliveryAttempts       []DeliveryAttemptSummary `db:"-"                      json:"delivery_attempts,omitempty"`
}

type NotificationDelivery struct {
	ID                     string          `db:"id"                       json:"id"`
	PublicID               string          `db:"public_id"                json:"public_id"`
	OccurrenceID           string          `db:"occurrence_id"            json:"occurrence_id"`
	UserID                 string          `db:"user_id"                  json:"-"`
	Cycle                  int             `db:"cycle"                    json:"cycle"`
	Provider               string          `db:"provider"                 json:"provider"`
	Priority               int             `db:"priority"                 json:"priority"`
	Sound                  *string         `db:"sound"                    json:"sound,omitempty"`
	State                  DeliveryState   `db:"state"                    json:"state"`
	LeaseOwner             *string         `db:"lease_owner"              json:"-"`
	LeaseExpiresAt         *timestamp.Time `db:"lease_expires_at"         json:"-"`
	NextAttemptAt          timestamp.Time  `db:"next_attempt_at"          json:"next_attempt_at"`
	ProviderRequestID      *string         `db:"provider_request_id"      json:"provider_request_id,omitempty"`
	ProviderReceipt        *string         `db:"provider_receipt"         json:"provider_receipt,omitempty"`
	CallbackCredentialHash *string         `db:"callback_credential_hash" json:"-"`
	AcceptedAt             *timestamp.Time `db:"accepted_at"              json:"accepted_at,omitempty"`
	ExpiresAt              *timestamp.Time `db:"expires_at"               json:"expires_at,omitempty"`
	AcknowledgedAt         *timestamp.Time `db:"acknowledged_at"          json:"acknowledged_at,omitempty"`
	CanceledAt             *timestamp.Time `db:"canceled_at"              json:"canceled_at,omitempty"`
	CreatedAt              timestamp.Time  `db:"created_at"               json:"created_at"`
	UpdatedAt              timestamp.Time  `db:"updated_at"               json:"updated_at"`
}

type NotificationDeliveryAttempt struct {
	ID                string          `db:"id"                  json:"id"`
	DeliveryID        string          `db:"delivery_id"         json:"delivery_id"`
	DeliveryCycle     int             `db:"delivery_cycle"      json:"delivery_cycle"`
	UserID            string          `db:"user_id"             json:"-"`
	AttemptNumber     int             `db:"attempt_number"      json:"attempt_number"`
	StartedAt         timestamp.Time  `db:"started_at"          json:"started_at"`
	FinishedAt        *timestamp.Time `db:"finished_at"         json:"finished_at,omitempty"`
	Outcome           string          `db:"outcome"             json:"outcome"`
	HTTPStatus        *int            `db:"http_status"         json:"http_status,omitempty"`
	ProviderRequestID *string         `db:"provider_request_id" json:"provider_request_id,omitempty"`
	SafeErrorCode     *string         `db:"safe_error_code"     json:"safe_error_code,omitempty"`
}

type DeliveryAttemptSummary struct {
	DeliveryCycle int             `json:"delivery_cycle"`
	AttemptNumber int             `json:"attempt_number"`
	StartedAt     timestamp.Time  `json:"started_at"`
	FinishedAt    *timestamp.Time `json:"finished_at,omitempty"`
	Outcome       string          `json:"outcome"`
	HTTPStatus    *int            `json:"http_status,omitempty"`
	SafeErrorCode *string         `json:"safe_error_code,omitempty"`
}

type OccurrenceResponseToken struct {
	ID           string          `db:"id"`
	OccurrenceID string          `db:"occurrence_id"`
	UserID       string          `db:"user_id"`
	TokenHash    string          `db:"token_hash"`
	CreatedAt    timestamp.Time  `db:"created_at"`
	ExpiresAt    timestamp.Time  `db:"expires_at"`
	UsedAt       *timestamp.Time `db:"used_at"`
	RevokedAt    *timestamp.Time `db:"revoked_at"`
}

func (o NotificationOccurrence) Terminal() bool {
	switch o.State {
	case OccurrenceSent, OccurrenceAcknowledged, OccurrenceCompleted, OccurrenceSkipped,
		OccurrenceMissed, OccurrenceSuppressed, OccurrenceDeliveryFailed, OccurrenceCanceled:
		return true
	default:
		return false
	}
}

var ErrInvalidAnchorState = errors.New("invalid Anchor state")
