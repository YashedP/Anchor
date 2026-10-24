package model

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	AnchorDocumentVersion     = 1
	pushoverEmergencyPriority = 2
)

var (
	ErrInvalidAnchorDocument     = errors.New("invalid Anchor document")
	ErrUnsupportedAnchorDocument = errors.New("unsupported Anchor document version")
)

type DeliveryDefaults struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version                      int `json:"version"`
	RepeatSeconds                int `json:"repeat_seconds"`
	CompletionGraceSeconds       int `json:"completion_grace_seconds"`
	ImportantEscalationThreshold int `json:"important_escalation_threshold"`
	EmergencyEscalationThreshold int `json:"emergency_escalation_threshold"`
	MaximumPrompts               int `json:"maximum_prompts"`
	CatchUpGraceSeconds          int `json:"catch_up_grace_seconds"`
}

type DeliveryPolicy struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version                      int                 `json:"version"`
	ResponseRequirement          ResponseRequirement `json:"response_requirement"`
	InitialUrgency               Urgency             `json:"initial_urgency"`
	MaximumUrgency               Urgency             `json:"maximum_urgency"`
	EmergencyEscalationEnabled   bool                `json:"emergency_escalation_enabled"`
	SkipEnabled                  bool                `json:"skip_enabled"`
	SnoozeEnabled                bool                `json:"snooze_enabled"`
	RepeatSeconds                int                 `json:"repeat_seconds"`
	CompletionGraceSeconds       int                 `json:"completion_grace_seconds"`
	ImportantEscalationThreshold *int                `json:"important_escalation_threshold,omitempty"`
	EmergencyEscalationThreshold *int                `json:"emergency_escalation_threshold,omitempty"`
	MaximumPrompts               int                 `json:"maximum_prompts"`
	DeadlineSeconds              *int                `json:"deadline_seconds,omitempty"`
	DeliveryWindowStart          *string             `json:"delivery_window_start,omitempty"`
	DeliveryWindowEnd            *string             `json:"delivery_window_end,omitempty"`
	OverlapEnabled               bool                `json:"overlap_enabled"`
}

type SourceMetadata struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version           int                `json:"version"`
	URL               *string            `json:"url,omitempty"`
	Label             *string            `json:"label,omitempty"`
	ExternalReference *ExternalReference `json:"external_reference,omitempty"`
	Attributes        map[string]any     `json:"attributes,omitempty"`
}

type NotificationEventDetails struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version      int            `json:"version"`
	Note         *string        `json:"note,omitempty"`
	SnoozedUntil *string        `json:"snoozed_until,omitempty"`
	Attributes   map[string]any `json:"attributes,omitempty"`
}

type ProviderOptions struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version       int     `json:"version"`
	Priority      int     `json:"priority"`
	Sound         *string `json:"sound,omitempty"`
	RetrySeconds  *int    `json:"retry_seconds,omitempty"`
	ExpireSeconds *int    `json:"expire_seconds,omitempty"`
}

type ProviderState struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version        int             `json:"version"`
	RecoveryActive bool            `json:"recovery_active,omitempty"`
	RetryExpiresAt *timestamp.Time `json:"retry_expires_at,omitempty"`
	LastErrorCode  *string         `json:"last_error_code,omitempty"`
	Attributes     map[string]any  `json:"attributes,omitempty"`
}

type ResolvedCalendarStep struct {
	ScheduledAt timestamp.Time `json:"scheduled_at"`
	Urgency     Urgency        `json:"urgency"`
	Disposition string         `json:"disposition,omitempty"`
}

type ResolvedBirthdayStep = ResolvedCalendarStep

type CalendarScheduleState struct {
	Version      int                    `json:"version"`
	OccasionYear int                    `json:"occasion_year"`
	OccasionDate string                 `json:"occasion_date"`
	Steps        []ResolvedCalendarStep `json:"steps"`
	NextStep     int                    `json:"next_step"`
	CutoffAt     timestamp.Time         `json:"cutoff_at"`
}

type JSONCalendarScheduleState struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	State *CalendarScheduleState
}

func (s CalendarScheduleState) Value() (driver.Value, error) {
	return documentValue(s, validateCalendarScheduleState)
}

func (s JSONCalendarScheduleState) Value() (driver.Value, error) {
	if s.State == nil {
		return nil, nil //nolint:nilnil // SQL NULL is the valid representation of absent schedule state.
	}

	return documentValue(*s.State, validateCalendarScheduleState)
}

func (s *JSONCalendarScheduleState) Scan(value any) error {
	if value == nil {
		s.State = nil

		return nil
	}

	var state CalendarScheduleState
	if err := scanDocument(value, &state, validateCalendarScheduleState); err != nil {
		return fmt.Errorf("scan calendar schedule state: %w", err)
	}

	s.State = &state

	return nil
}

func validateCalendarScheduleState(state CalendarScheduleState) error {
	if err := validateVersion(state.Version); err != nil {
		return err
	}

	if state.OccasionYear < 1 || state.OccasionDate == "" || len(state.Steps) == 0 ||
		state.NextStep < 0 || state.NextStep > len(state.Steps) || state.CutoffAt.IsZero() {
		return ErrInvalidAnchorDocument
	}

	for index, step := range state.Steps {
		if step.ScheduledAt.IsZero() || !validUrgency(step.Urgency) {
			return ErrInvalidAnchorDocument
		}

		if index > 0 && step.ScheduledAt.Before(state.Steps[index-1].ScheduledAt.Time) {
			return ErrInvalidAnchorDocument
		}
	}

	return nil
}

type IntegrationConfiguration struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version          int    `json:"version"`
	ApplicationToken string `json:"application_token"`
	UserKey          string `json:"user_key"`
}

func documentValue[T any](document T, validate func(T) error) (driver.Value, error) {
	if err := validate(document); err != nil {
		return nil, err
	}

	value, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("marshal Anchor document: %w", err)
	}

	return string(value), nil
}

func scanDocument[T any](value any, destination *T, validate func(T) error) error {
	var raw []byte

	switch typed := value.(type) {
	case string:
		raw = []byte(typed)
	case []byte:
		raw = typed
	default:
		return fmt.Errorf("%w: unsupported scan type %T", ErrInvalidAnchorDocument, value)
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	var decoded T
	if err := decoder.Decode(&decoded); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidAnchorDocument, err)
	}

	if err := ensureDocumentEOF(decoder); err != nil {
		return err
	}

	if err := validate(decoded); err != nil {
		return err
	}

	*destination = decoded

	return nil
}

func ensureDocumentEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("%w: multiple JSON values", ErrInvalidAnchorDocument)
		}

		return fmt.Errorf("%w: %w", ErrInvalidAnchorDocument, err)
	}

	return nil
}

func validateVersion(version int) error {
	if version != AnchorDocumentVersion {
		return ErrUnsupportedAnchorDocument
	}

	return nil
}

func validateDeliveryDefaults(document DeliveryDefaults) error {
	if err := validateVersion(document.Version); err != nil {
		return err
	}

	if document.RepeatSeconds <= 0 || document.CompletionGraceSeconds <= 0 ||
		document.ImportantEscalationThreshold < 2 ||
		document.EmergencyEscalationThreshold <= document.ImportantEscalationThreshold ||
		document.MaximumPrompts < document.EmergencyEscalationThreshold ||
		document.MaximumPrompts > 100 ||
		document.CatchUpGraceSeconds < 0 {
		return ErrInvalidAnchorDocument
	}

	return nil
}

func validateDeliveryPolicy(document DeliveryPolicy) error {
	if err := validateVersion(document.Version); err != nil {
		return err
	}

	if !validResponseRequirement(document.ResponseRequirement) ||
		!validUrgency(document.InitialUrgency) ||
		!validUrgency(document.MaximumUrgency) ||
		document.RepeatSeconds <= 0 ||
		document.CompletionGraceSeconds <= 0 ||
		document.MaximumPrompts <= 0 ||
		document.MaximumPrompts > 100 ||
		!validDeliveryPolicyEscalation(document) {
		return ErrInvalidAnchorDocument
	}

	if document.DeadlineSeconds != nil && *document.DeadlineSeconds <= 0 {
		return ErrInvalidAnchorDocument
	}

	if (document.DeliveryWindowStart == nil) != (document.DeliveryWindowEnd == nil) {
		return ErrInvalidAnchorDocument
	}

	return nil
}

func validDeliveryPolicyEscalation(document DeliveryPolicy) bool {
	initialRank := documentUrgencyRank(document.InitialUrgency)

	maximumRank := documentUrgencyRank(document.MaximumUrgency)
	if maximumRank < initialRank {
		return false
	}

	noEscalation := document.ResponseRequirement == ResponseInform ||
		document.InitialUrgency == UrgencyEmergency ||
		document.InitialUrgency == document.MaximumUrgency
	if noEscalation {
		return document.InitialUrgency == document.MaximumUrgency &&
			document.ImportantEscalationThreshold == nil &&
			document.EmergencyEscalationThreshold == nil &&
			!document.EmergencyEscalationEnabled
	}

	validThreshold := func(value *int) bool {
		return value != nil && *value >= 2 && *value <= document.MaximumPrompts
	}

	switch {
	case document.InitialUrgency == UrgencyRoutine && document.MaximumUrgency == UrgencyImportant:
		return validThreshold(document.ImportantEscalationThreshold) &&
			document.EmergencyEscalationThreshold == nil &&
			!document.EmergencyEscalationEnabled
	case document.InitialUrgency == UrgencyImportant && document.MaximumUrgency == UrgencyEmergency:
		return document.ImportantEscalationThreshold == nil &&
			validThreshold(document.EmergencyEscalationThreshold) &&
			document.EmergencyEscalationEnabled
	case document.InitialUrgency == UrgencyRoutine && document.MaximumUrgency == UrgencyEmergency:
		return validThreshold(document.ImportantEscalationThreshold) &&
			validThreshold(document.EmergencyEscalationThreshold) &&
			*document.ImportantEscalationThreshold < *document.EmergencyEscalationThreshold &&
			document.EmergencyEscalationEnabled
	default:
		return false
	}
}

func documentUrgencyRank(value Urgency) int {
	const (
		routineRank = iota
		importantRank
		emergencyRank
	)

	switch value {
	case UrgencyEmergency:
		return emergencyRank
	case UrgencyImportant:
		return importantRank
	default:
		return routineRank
	}
}

func validResponseRequirement(value ResponseRequirement) bool {
	return value == ResponseInform || value == ResponseAcknowledge || value == ResponseComplete
}

func validUrgency(value Urgency) bool {
	return value == UrgencyRoutine || value == UrgencyImportant || value == UrgencyEmergency
}

func validateSourceMetadata(document SourceMetadata) error {
	return validateVersion(document.Version)
}

func validateEventDetails(document NotificationEventDetails) error {
	return validateVersion(document.Version)
}

func validateProviderOptions(document ProviderOptions) error {
	if err := validateVersion(document.Version); err != nil {
		return err
	}

	if document.Priority < 0 || document.Priority > pushoverEmergencyPriority {
		return ErrInvalidAnchorDocument
	}

	return nil
}

func validateProviderState(document ProviderState) error {
	return validateVersion(document.Version)
}

func validateIntegrationConfiguration(document IntegrationConfiguration) error {
	if err := validateVersion(document.Version); err != nil {
		return err
	}

	if document.ApplicationToken == "" || document.UserKey == "" {
		return ErrInvalidAnchorDocument
	}

	return nil
}

func (d DeliveryDefaults) Value() (driver.Value, error) {
	return documentValue(d, validateDeliveryDefaults)
}

func (d *DeliveryDefaults) Scan(value any) error {
	return scanDocument(value, d, validateDeliveryDefaults)
}

func (d DeliveryPolicy) Value() (driver.Value, error) {
	return documentValue(d, validateDeliveryPolicy)
}

func (d *DeliveryPolicy) Scan(value any) error {
	return scanDocument(value, d, validateDeliveryPolicy)
}

func (d SourceMetadata) Value() (driver.Value, error) {
	return documentValue(d, validateSourceMetadata)
}

func (d *SourceMetadata) Scan(value any) error {
	return scanDocument(value, d, validateSourceMetadata)
}

func (d NotificationEventDetails) Value() (driver.Value, error) {
	return documentValue(d, validateEventDetails)
}

func (d *NotificationEventDetails) Scan(value any) error {
	return scanDocument(value, d, validateEventDetails)
}

func (d ProviderOptions) Value() (driver.Value, error) {
	return documentValue(d, validateProviderOptions)
}

func (d *ProviderOptions) Scan(value any) error {
	return scanDocument(value, d, validateProviderOptions)
}

func (d ProviderState) Value() (driver.Value, error) {
	return documentValue(d, validateProviderState)
}

func (d *ProviderState) Scan(value any) error {
	return scanDocument(value, d, validateProviderState)
}

func (d IntegrationConfiguration) Value() (driver.Value, error) {
	return documentValue(d, validateIntegrationConfiguration)
}

func (d *IntegrationConfiguration) Scan(value any) error {
	return scanDocument(value, d, validateIntegrationConfiguration)
}

func (s *AnchorSettings) PrepareDocuments() {
	s.DefaultDeliveryPolicy = DeliveryDefaults{
		Version:                      AnchorDocumentVersion,
		RepeatSeconds:                s.DefaultRepeatSeconds,
		CompletionGraceSeconds:       s.DefaultCompletionGrace,
		ImportantEscalationThreshold: s.DefaultImportantEscalationThreshold,
		EmergencyEscalationThreshold: s.DefaultEmergencyEscalationThreshold,
		MaximumPrompts:               s.DefaultMaximumPrompts,
		CatchUpGraceSeconds:          s.DefaultCatchUpGraceSeconds,
	}
}

func (s *AnchorSettings) HydrateDocuments() {
	s.DefaultRepeatSeconds = s.DefaultDeliveryPolicy.RepeatSeconds
	s.DefaultCompletionGrace = s.DefaultDeliveryPolicy.CompletionGraceSeconds
	s.DefaultImportantEscalationThreshold = s.DefaultDeliveryPolicy.ImportantEscalationThreshold
	s.DefaultEmergencyEscalationThreshold = s.DefaultDeliveryPolicy.EmergencyEscalationThreshold
	s.DefaultMaximumPrompts = s.DefaultDeliveryPolicy.MaximumPrompts
	s.DefaultCatchUpGraceSeconds = s.DefaultDeliveryPolicy.CatchUpGraceSeconds
}

func (a *Automation) PrepareDocuments() {
	a.DeliveryPolicy = DeliveryPolicy{
		Version:                      AnchorDocumentVersion,
		ResponseRequirement:          a.ResponseRequirement,
		InitialUrgency:               a.InitialUrgency,
		MaximumUrgency:               a.MaximumUrgency,
		EmergencyEscalationEnabled:   a.EmergencyEscalationEnabled,
		SkipEnabled:                  a.SkipEnabled,
		SnoozeEnabled:                a.SnoozeEnabled,
		RepeatSeconds:                a.RepeatSeconds,
		CompletionGraceSeconds:       a.CompletionGraceSeconds,
		ImportantEscalationThreshold: a.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: a.EmergencyEscalationThreshold,
		MaximumPrompts:               a.MaximumPrompts,
		DeadlineSeconds:              a.DeadlineSeconds,
		DeliveryWindowStart:          a.DeliveryWindowStart,
		DeliveryWindowEnd:            a.DeliveryWindowEnd,
		OverlapEnabled:               a.OverlapEnabled,
	}
	a.SourceMetadata = SourceMetadata{
		Version: AnchorDocumentVersion,
		URL:     a.SourceURL,
		Label:   a.SourceLabel,
	}
}

func (a *Automation) HydrateDocuments() {
	a.ResponseRequirement = a.DeliveryPolicy.ResponseRequirement
	a.InitialUrgency = a.DeliveryPolicy.InitialUrgency
	a.MaximumUrgency = a.DeliveryPolicy.MaximumUrgency
	a.EmergencyEscalationEnabled = a.DeliveryPolicy.EmergencyEscalationEnabled
	a.SkipEnabled = a.DeliveryPolicy.SkipEnabled
	a.SnoozeEnabled = a.DeliveryPolicy.SnoozeEnabled
	a.RepeatSeconds = a.DeliveryPolicy.RepeatSeconds
	a.CompletionGraceSeconds = a.DeliveryPolicy.CompletionGraceSeconds
	a.ImportantEscalationThreshold = a.DeliveryPolicy.ImportantEscalationThreshold
	a.EmergencyEscalationThreshold = a.DeliveryPolicy.EmergencyEscalationThreshold
	a.MaximumPrompts = a.DeliveryPolicy.MaximumPrompts
	a.DeadlineSeconds = a.DeliveryPolicy.DeadlineSeconds
	a.DeliveryWindowStart = a.DeliveryPolicy.DeliveryWindowStart
	a.DeliveryWindowEnd = a.DeliveryPolicy.DeliveryWindowEnd
	a.OverlapEnabled = a.DeliveryPolicy.OverlapEnabled
	a.SourceURL = a.SourceMetadata.URL
	a.SourceLabel = a.SourceMetadata.Label
	a.RefreshStatus()
}

func (a *Automation) RefreshStatus() {
	switch {
	case a.State == AutomationStatePaused:
		a.Status = AutomationStatusPaused
	case a.NextDueAt == nil:
		a.Status = AutomationStatusEnded
	default:
		a.Status = AutomationStatusActive
	}
}

func (n *Notification) PrepareDocuments() {
	n.PolicySnapshot = DeliveryPolicy{
		Version:                      AnchorDocumentVersion,
		ResponseRequirement:          n.ResponseRequirement,
		InitialUrgency:               n.InitialUrgency,
		MaximumUrgency:               n.MaximumUrgency,
		EmergencyEscalationEnabled:   n.EmergencyEscalationEnabled,
		SkipEnabled:                  n.SkipEnabled,
		SnoozeEnabled:                n.SnoozeEnabled,
		RepeatSeconds:                n.RepeatSeconds,
		CompletionGraceSeconds:       n.CompletionGraceSeconds,
		ImportantEscalationThreshold: n.ImportantEscalationThreshold,
		EmergencyEscalationThreshold: n.EmergencyEscalationThreshold,
		MaximumPrompts:               n.MaximumPrompts,
		DeadlineSeconds:              n.DeadlineSeconds,
		DeliveryWindowStart:          n.DeliveryWindowStart,
		DeliveryWindowEnd:            n.DeliveryWindowEnd,
		OverlapEnabled:               n.OverlapEnabled,
	}
	n.SourceMetadata = SourceMetadata{
		Version:           AnchorDocumentVersion,
		URL:               n.SourceURL,
		Label:             n.SourceLabel,
		ExternalReference: n.ExternalReference.Reference,
	}
}

func (n *Notification) HydrateDocuments() {
	n.ResponseRequirement = n.PolicySnapshot.ResponseRequirement
	n.InitialUrgency = n.PolicySnapshot.InitialUrgency
	n.MaximumUrgency = n.PolicySnapshot.MaximumUrgency
	n.EmergencyEscalationEnabled = n.PolicySnapshot.EmergencyEscalationEnabled
	n.SkipEnabled = n.PolicySnapshot.SkipEnabled
	n.SnoozeEnabled = n.PolicySnapshot.SnoozeEnabled
	n.RepeatSeconds = n.PolicySnapshot.RepeatSeconds
	n.CompletionGraceSeconds = n.PolicySnapshot.CompletionGraceSeconds
	n.ImportantEscalationThreshold = n.PolicySnapshot.ImportantEscalationThreshold
	n.EmergencyEscalationThreshold = n.PolicySnapshot.EmergencyEscalationThreshold
	n.MaximumPrompts = n.PolicySnapshot.MaximumPrompts
	n.DeadlineSeconds = n.PolicySnapshot.DeadlineSeconds
	n.DeliveryWindowStart = n.PolicySnapshot.DeliveryWindowStart
	n.DeliveryWindowEnd = n.PolicySnapshot.DeliveryWindowEnd
	n.OverlapEnabled = n.PolicySnapshot.OverlapEnabled
	n.SourceURL = n.SourceMetadata.URL
	n.SourceLabel = n.SourceMetadata.Label
	n.ExternalReference = JSONExternalReference{Reference: n.SourceMetadata.ExternalReference}
}

func (d *NotificationDelivery) PrepareDocuments() {
	var retrySeconds, expireSeconds *int

	if d.Priority == pushoverEmergencyPriority {
		retry := 60
		expire := 1800
		retrySeconds = &retry
		expireSeconds = &expire
	}

	d.ProviderOptions = ProviderOptions{
		Version:       AnchorDocumentVersion,
		Priority:      d.Priority,
		Sound:         d.Sound,
		RetrySeconds:  retrySeconds,
		ExpireSeconds: expireSeconds,
	}
	if d.ProviderState.Version == 0 {
		d.ProviderState.Version = AnchorDocumentVersion
	}
}

func (d *NotificationDelivery) HydrateDocuments() {
	d.Priority = d.ProviderOptions.Priority
	d.Sound = d.ProviderOptions.Sound
}
