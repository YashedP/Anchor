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
	AutomationStatus    string
	NotificationOrigin  string
	ResponseRequirement string
	Urgency             string
	NotificationState   string
	DeliveryState       string
	ConnectionHealth    string
)

const (
	AutomationStateActive AutomationState = "active"
	AutomationStatePaused AutomationState = "paused"

	AutomationStatusActive AutomationStatus = "active"
	AutomationStatusPaused AutomationStatus = "paused"
	AutomationStatusEnded  AutomationStatus = "ended"

	NotificationOriginAutomation NotificationOrigin = "automation"
	NotificationOriginAPI        NotificationOrigin = "api"
	NotificationOriginReminder   NotificationOrigin = "reminder"

	ResponseInform      ResponseRequirement = "inform"
	ResponseAcknowledge ResponseRequirement = "acknowledge"
	ResponseComplete    ResponseRequirement = "complete"

	UrgencyRoutine   Urgency = "routine"
	UrgencyImportant Urgency = "important"
	UrgencyEmergency Urgency = "emergency"

	NotificationQueued         NotificationState = "queued"
	NotificationActive         NotificationState = "active"
	NotificationSnoozed        NotificationState = "snoozed"
	NotificationSent           NotificationState = "sent"
	NotificationAcknowledged   NotificationState = "acknowledged"
	NotificationCompleted      NotificationState = "completed"
	NotificationSkipped        NotificationState = "skipped"
	NotificationMissed         NotificationState = "missed"
	NotificationSuppressed     NotificationState = "suppressed"
	NotificationDeliveryFailed NotificationState = "delivery_failed"
	NotificationCanceled       NotificationState = "canceled"

	DeliveryQueued   DeliveryState = "queued"
	DeliveryClaimed  DeliveryState = "claimed"
	DeliveryAccepted DeliveryState = "accepted"
	DeliveryCanceled DeliveryState = "canceled"
	DeliveryFailed   DeliveryState = "failed"

	// DeliveryAttemptAccepted is the outcome of an attempt that Pushover took.
	DeliveryAttemptAccepted = "accepted"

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

	return documentValue(s, validateScheduleDocument)
}

func (s *ScheduleSpec) Scan(value any) error {
	if value == nil {
		*s = ScheduleSpec{}

		return nil
	}

	if err := scanDocument(value, s, validateScheduleDocument); err != nil {
		return fmt.Errorf("%w: %w", errUnsupportedScheduleValue, err)
	}

	return nil
}

func validateScheduleDocument(document ScheduleSpec) error {
	if err := validateVersion(document.Version); err != nil {
		return err
	}
	switch document.Kind {
	case ScheduleOneTime, ScheduleDaily, ScheduleWeekly, ScheduleMonthly, ScheduleInterval:
	default:
		return ErrInvalidAnchorDocument
	}
	if document.ActiveStart == "" {
		return ErrInvalidAnchorDocument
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
	UserID                              string           `db:"user_id" json:"-"`
	HomeTimezone                        string           `db:"home_timezone" json:"home_timezone"`
	QuietEnabled                        bool             `db:"quiet_enabled" json:"quiet_enabled"`
	QuietStart                          string           `db:"quiet_start" json:"quiet_start"`
	QuietEnd                            string           `db:"quiet_end" json:"quiet_end"`
	GlobalPauseUntil                    *timestamp.Time  `db:"global_pause_until" json:"global_pause_until,omitempty"`
	DefaultDeliveryPolicy               DeliveryDefaults `db:"default_delivery_policy" json:"-"`
	ConnectionHealth                    ConnectionHealth `db:"-" json:"connection_health"`
	ConnectionLastTestedAt              *timestamp.Time  `db:"-" json:"connection_last_tested_at,omitempty"`
	DefaultRepeatSeconds                int              `db:"-" json:"default_repeat_seconds"`
	DefaultCompletionGrace              int              `db:"-" json:"default_completion_grace_seconds"`
	DefaultImportantEscalationThreshold int              `db:"-" json:"default_important_escalation_threshold"`
	DefaultEmergencyEscalationThreshold int              `db:"-" json:"default_emergency_escalation_threshold"`
	DefaultMaximumPrompts               int              `db:"-" json:"default_maximum_prompts"`
	DefaultCatchUpGraceSeconds          int              `db:"-" json:"default_catch_up_grace_seconds"`
	HasPushoverCredentials              bool             `db:"-" json:"has_pushover_credentials"`
	CreatedAt                           timestamp.Time   `db:"created_at" json:"created_at"`
	UpdatedAt                           timestamp.Time   `db:"updated_at" json:"updated_at"`
}

type Automation struct {
	ID                           string              `db:"id"                           json:"id"`
	UserID                       string              `db:"user_id"                      json:"-"`
	Name                         string              `db:"name"                         json:"name"`
	State                        AutomationState     `db:"state"                        json:"state"`
	Status                       AutomationStatus    `db:"-"                            json:"status"`
	ResponseRequirement          ResponseRequirement `db:"response_requirement"         json:"response_requirement"`
	InitialUrgency               Urgency             `db:"initial_urgency"              json:"initial_urgency"`
	MaximumUrgency               Urgency             `db:"-" json:"maximum_urgency"`
	EmergencyEscalationEnabled   bool                `db:"-" json:"emergency_escalation_enabled"`
	SkipEnabled                  bool                `db:"-" json:"skip_enabled"`
	SnoozeEnabled                bool                `db:"-" json:"snooze_enabled"`
	RepeatSeconds                int                 `db:"-" json:"repeat_seconds"`
	CompletionGraceSeconds       int                 `db:"-" json:"completion_grace_seconds"`
	ImportantEscalationThreshold *int                `db:"-" json:"important_escalation_threshold,omitempty"`
	EmergencyEscalationThreshold *int                `db:"-" json:"emergency_escalation_threshold,omitempty"`
	MaximumPrompts               int                 `db:"-" json:"maximum_prompts"`
	DeadlineSeconds              *int                `db:"-" json:"deadline_seconds,omitempty"`
	DeliveryWindowStart          *string             `db:"-" json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string             `db:"-" json:"delivery_window_end,omitempty"`
	OverlapEnabled               bool                `db:"-" json:"overlap_enabled"`
	DeliveryPolicy               DeliveryPolicy      `db:"delivery_policy" json:"-"`
	Title                        *string             `db:"title"                         json:"title,omitempty"`
	Message                      *string             `db:"message"                       json:"message,omitempty"`
	SourceURL                    *string             `db:"-" json:"source_url,omitempty"`
	SourceLabel                  *string             `db:"-" json:"source_label,omitempty"`
	SourceMetadata               SourceMetadata      `db:"source_metadata" json:"-"`
	ScheduleKind                 ScheduleKind        `db:"schedule_kind"                 json:"-"`
	Schedule                     ScheduleSpec        `db:"schedule_spec"                 json:"schedule"`
	NextDueAt                    *timestamp.Time     `db:"next_due_at"                   json:"next_due_at,omitempty"`
	CreatedAt                    timestamp.Time      `db:"created_at"                    json:"created_at"`
	UpdatedAt                    timestamp.Time      `db:"updated_at"                    json:"updated_at"`
}

type BulkAutomationResult struct {
	AutomationID string `json:"automation_id"`
	Status       string `json:"status"`
	ErrorCode    string `json:"error_code,omitempty"`
	Message      string `json:"message,omitempty"`
}

type BulkAutomationResponse struct {
	SucceededCount int                    `json:"succeeded_count"`
	FailedCount    int                    `json:"failed_count"`
	Results        []BulkAutomationResult `json:"results"`
}

type AutomationPreviewPrompt struct {
	PromptNumber             int             `json:"prompt_number"`
	Urgency                  Urgency         `json:"urgency"`
	ScheduledAt              timestamp.Time  `json:"scheduled_at"`
	DeliverAt                timestamp.Time  `json:"deliver_at"`
	DelayReason              string          `json:"delay_reason,omitempty"`
	ProviderRepetitionEndsAt *timestamp.Time `json:"provider_repetition_ends_at,omitempty"`
	FinalAnchorDelivery      bool            `json:"final_anchor_delivery"`
}

type AutomationPreview struct {
	Timezone  string                    `json:"timezone"`
	DueAt     timestamp.Time            `json:"due_at"`
	Prompts   []AutomationPreviewPrompt `json:"prompts"`
	StoppedBy string                    `json:"stopped_by"`
	StoppedAt *timestamp.Time           `json:"stopped_at,omitempty"`
}

type CompleteNextAutomationResponse struct {
	Notification *Notification `json:"notification"`
	Automation   *Automation   `json:"automation"`
}

type Notification struct {
	ID                           string                    `db:"id"                      json:"id"`
	PublicID                     string                    `db:"public_id"               json:"public_id"`
	UserID                       string                    `db:"user_id"                 json:"-"`
	Origin                       NotificationOrigin        `db:"origin"                  json:"origin"`
	AutomationID                 *string                   `db:"automation_id"           json:"automation_id,omitempty"`
	RuleID                       *string                   `db:"rule_id"                 json:"-"`
	ReminderID                   *string                   `db:"-"                       json:"reminder_id,omitempty"`
	OccurrenceKey                *string                   `db:"occurrence_key"           json:"-"`
	IsTest                       bool                      `db:"is_test"                 json:"is_test"`
	IdempotencyKey               *string                   `db:"idempotency_key"         json:"-"`
	CanonicalRequestHash         *string                   `db:"canonical_request_hash"  json:"-"`
	Title                        string                    `db:"title"                   json:"title"`
	Message                      string                    `db:"message"                 json:"message"`
	SourceURL                    *string                   `db:"-" json:"source_url,omitempty"`
	SourceLabel                  *string                   `db:"-" json:"source_label,omitempty"`
	ExternalReference            JSONExternalReference     `db:"-" json:"external_reference,omitzero"`
	SourceMetadata               SourceMetadata            `db:"source_metadata" json:"-"`
	ResponseRequirement          ResponseRequirement       `db:"-" json:"response_requirement"`
	InitialUrgency               Urgency                   `db:"-" json:"initial_urgency"`
	CurrentUrgency               Urgency                   `db:"current_urgency"         json:"current_urgency"`
	MaximumUrgency               Urgency                   `db:"-" json:"maximum_urgency"`
	EmergencyEscalationEnabled   bool                      `db:"-" json:"-"`
	DeliveryWindowStart          *string                   `db:"-" json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string                   `db:"-" json:"delivery_window_end,omitempty"`
	DeadlineSeconds              *int                      `db:"-" json:"-"`
	OverlapEnabled               bool                      `db:"-" json:"-"`
	SkipEnabled                  bool                      `db:"-" json:"skip_enabled"`
	SnoozeEnabled                bool                      `db:"-" json:"snooze_enabled"`
	RepeatSeconds                int                       `db:"-" json:"repeat_seconds"`
	CompletionGraceSeconds       int                       `db:"-" json:"completion_grace_seconds"`
	ImportantEscalationThreshold *int                      `db:"-" json:"important_escalation_threshold,omitempty"`
	EmergencyEscalationThreshold *int                      `db:"-" json:"emergency_escalation_threshold,omitempty"`
	MaximumPrompts               int                       `db:"-" json:"maximum_prompts"`
	PolicySnapshot               DeliveryPolicy            `db:"policy_snapshot" json:"-"`
	State                        NotificationState         `db:"state"                    json:"state"`
	StateChangedAt               timestamp.Time            `db:"state_changed_at"         json:"state_changed_at"`
	ConfiguredTimezone           string                    `db:"configured_timezone"      json:"configured_timezone"`
	DueAt                        timestamp.Time            `db:"due_at"                  json:"due_at"`
	DeadlineAt                   *timestamp.Time           `db:"deadline_at"             json:"deadline_at,omitempty"`
	SnoozedUntil                 *timestamp.Time           `db:"snoozed_until"           json:"snoozed_until,omitempty"`
	AcknowledgedAt               *timestamp.Time           `db:"-" json:"acknowledged_at,omitempty"`
	CompletedAt                  *timestamp.Time           `db:"-" json:"completed_at,omitempty"`
	CompletedEarly               bool                      `db:"-" json:"completed_early"`
	SkippedAt                    *timestamp.Time           `db:"-" json:"skipped_at,omitempty"`
	SkipNote                     *string                   `db:"-" json:"skip_note,omitempty"`
	MissedAt                     *timestamp.Time           `db:"-" json:"missed_at,omitempty"`
	SuppressedAt                 *timestamp.Time           `db:"-" json:"suppressed_at,omitempty"`
	AutomaticRemindersEndedAt    *timestamp.Time           `db:"-" json:"automatic_reminders_ended_at,omitempty"`
	LastPromptedAt               *timestamp.Time           `db:"-" json:"-"`
	PromptCount                  int                       `db:"prompt_count"             json:"prompt_count"`
	AttemptCount                 int                       `db:"attempt_count"            json:"attempt_count"`
	NextPromptAt                 *timestamp.Time           `db:"next_prompt_at"           json:"next_prompt_at,omitempty"`
	ScheduleState                JSONCalendarScheduleState `db:"schedule_state"          json:"-"`
	NextDeliveryAttemptAt        *timestamp.Time           `db:"-" json:"next_delivery_attempt_at,omitempty"`
	DeliveryRetryExpiresAt       *timestamp.Time           `db:"-" json:"delivery_retry_expires_at,omitempty"`
	LastDeliveryErrorCode        *string                   `db:"-" json:"last_delivery_error_code,omitempty"`
	CreatedAt                    timestamp.Time            `db:"created_at"               json:"created_at"`
	UpdatedAt                    timestamp.Time            `db:"updated_at"               json:"updated_at"`
	DeliveryAttempts             []DeliveryAttemptSummary  `db:"-"                      json:"delivery_attempts,omitempty"`

	// Unchanged is set on what a state change returns when another write came
	// first and this one changed nothing. It is for the record alone.
	Unchanged bool `db:"-" json:"-"`
}

type NotificationDelivery struct {
	ID                     string          `db:"id"                       json:"id"`
	PublicID               string          `db:"public_id"                json:"public_id"`
	NotificationID         string          `db:"notification_id"            json:"notification_id"`
	UserID                 string          `db:"user_id"                  json:"-"`
	IntegrationID          string          `db:"integration_id"           json:"-"`
	Cycle                  int             `db:"cycle"                    json:"cycle"`
	Provider               string          `db:"provider"                 json:"provider"`
	Priority               int             `db:"-" json:"priority"`
	Sound                  *string         `db:"-" json:"sound,omitempty"`
	ProviderOptions        ProviderOptions `db:"provider_options" json:"-"`
	ProviderState          ProviderState   `db:"provider_state" json:"-"`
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

type DeliveryIntegration struct {
	ID                      string           `db:"id"`
	UserID                  string           `db:"user_id"`
	Provider                string           `db:"provider"`
	Name                    string           `db:"name"`
	State                   string           `db:"state"`
	IsDefault               bool             `db:"is_default"`
	ConfigurationCiphertext []byte           `db:"configuration_ciphertext"`
	ConfigurationNonce      []byte           `db:"configuration_nonce"`
	EncryptionKeyVersion    int              `db:"encryption_key_version"`
	ConfigurationVersion    int              `db:"configuration_version"`
	ConnectionHealth        ConnectionHealth `db:"connection_health"`
	ConnectionLastTestedAt  *timestamp.Time  `db:"connection_last_tested_at"`
	DisabledAt              *timestamp.Time  `db:"disabled_at"`
	CreatedAt               timestamp.Time   `db:"created_at"`
	UpdatedAt               timestamp.Time   `db:"updated_at"`
}

type NotificationEvent struct {
	ID             string                   `db:"id"`
	NotificationID string                   `db:"notification_id"`
	UserID         string                   `db:"user_id"`
	EventType      string                   `db:"event_type"`
	ActorType      string                   `db:"actor_type"`
	OccurredAt     timestamp.Time           `db:"occurred_at"`
	Details        NotificationEventDetails `db:"details"`
	CreatedAt      timestamp.Time           `db:"created_at"`
}

type DashboardPeriod struct {
	Preset            string `json:"preset"`
	Timezone          string `json:"timezone"`
	StartDate         string `json:"start_date"`
	EndDate           string `json:"end_date"`
	BucketGranularity string `json:"bucket_granularity"`
}

type DashboardAutomationCounts struct {
	Active int `json:"active"`
	Paused int `json:"paused"`
	Ended  int `json:"ended"`
}

type DashboardOpenNotificationCounts struct {
	Active  int `json:"active"`
	Snoozed int `json:"snoozed"`
	Queued  int `json:"queued"`
	Total   int `json:"total"`
}

type DashboardNotificationCounts struct {
	AwaitingResponse int                             `json:"awaiting_response"`
	Open             DashboardOpenNotificationCounts `json:"open"`
}

type DashboardDeliveryCounts struct {
	Accepted             int `json:"accepted"`
	Failed               int `json:"failed"`
	Finalized            int `json:"finalized"`
	NotificationFailures int `json:"notification_failures"`
}

type DashboardResponseOutcomeBucket struct {
	StartDate             string `json:"start_date"`
	EndDate               string `json:"end_date"`
	ResolvedWithoutSnooze int    `json:"resolved_without_snooze"`
	ResolvedAfterSnooze   int    `json:"resolved_after_snooze"`
	Missed                int    `json:"missed"`
	DeliveryFailed        int    `json:"delivery_failed"`
}

type DashboardResponseOutcomes struct {
	MedianResolutionSeconds *int64                           `json:"median_resolution_seconds,omitempty"`
	Buckets                 []DashboardResponseOutcomeBucket `json:"buckets"`
}

type DashboardSummary struct {
	Period        DashboardPeriod             `json:"period"`
	Automations   DashboardAutomationCounts   `json:"automations"`
	Notifications DashboardNotificationCounts `json:"notifications"`
	Delivery      DashboardDeliveryCounts     `json:"delivery"`
	Response      DashboardResponseOutcomes   `json:"response_outcomes"`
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

type NotificationResponseToken struct {
	ID             string          `db:"id"`
	NotificationID string          `db:"notification_id"`
	UserID         string          `db:"user_id"`
	TokenHash      string          `db:"token_hash"`
	CreatedAt      timestamp.Time  `db:"created_at"`
	ExpiresAt      timestamp.Time  `db:"expires_at"`
	UsedAt         *timestamp.Time `db:"used_at"`
	RevokedAt      *timestamp.Time `db:"revoked_at"`
}

func (o Notification) Terminal() bool {
	switch o.State {
	case NotificationSent, NotificationAcknowledged, NotificationCompleted, NotificationSkipped,
		NotificationMissed, NotificationSuppressed, NotificationDeliveryFailed, NotificationCanceled:
		return true
	default:
		return false
	}
}

func (o Notification) FinalCompletionGraceReplayPending() bool {
	if o.State != NotificationActive || o.ResponseRequirement != ResponseComplete || o.AcknowledgedAt == nil {
		return false
	}
	if o.PromptCount < o.MaximumPrompts {
		return false
	}

	return o.LastPromptedAt == nil || !o.AcknowledgedAt.Before(o.LastPromptedAt.Time)
}

var ErrInvalidAnchorState = errors.New("invalid Anchor state")
