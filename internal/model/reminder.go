package model

import (
	"database/sql/driver"
	"fmt"

	"github.com/YashedP/Anchor/internal/timestamp"
)

type ReminderKind string

type ExpirationDatePrecision string

const (
	ReminderKindOneTime    ReminderKind = "one_time"
	ReminderKindBirthday   ReminderKind = "birthday"
	ReminderKindExpiration ReminderKind = "expiration"

	ExpirationDatePrecisionDay   ExpirationDatePrecision = "day"
	ExpirationDatePrecisionMonth ExpirationDatePrecision = "month"
)

type BirthdayDate struct {
	Month int  `json:"month"`
	Day   int  `json:"day"`
	Year  *int `json:"year,omitempty"`
}

type CalendarAlertStep struct {
	DayOffset int     `json:"day_offset"`
	LocalTime string  `json:"local_time"`
	Urgency   Urgency `json:"urgency"`
}

type BirthdayAlertStep = CalendarAlertStep

type BirthdayPolicy struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version                    int                 `json:"version"`
	Steps                      []BirthdayAlertStep `json:"steps"`
	EmergencyEscalationEnabled bool                `json:"emergency_escalation_enabled"`
	CompletionGraceSeconds     int                 `json:"completion_grace_seconds"`
	Revision                   int                 `json:"revision"`
}

type ExpirationPolicy struct { //nolint:recvcheck // database/sql requires Valuer and Scanner on the same document type.
	Version                    int                 `json:"version"`
	Steps                      []CalendarAlertStep `json:"steps"`
	EmergencyEscalationEnabled bool                `json:"emergency_escalation_enabled"`
	CompletionGraceSeconds     int                 `json:"completion_grace_seconds"`
}

func (p ExpirationPolicy) Value() (driver.Value, error) {
	return documentValue(p, validateExpirationPolicyDocument)
}

func (p *ExpirationPolicy) Scan(value any) error {
	if err := scanDocument(value, p, validateExpirationPolicyDocument); err != nil {
		return fmt.Errorf("scan expiration policy: %w", err)
	}

	return nil
}

func validateExpirationPolicyDocument(policy ExpirationPolicy) error {
	if err := validateVersion(policy.Version); err != nil {
		return err
	}

	if len(policy.Steps) < 1 || len(policy.Steps) > 20 ||
		policy.CompletionGraceSeconds < 60 || policy.CompletionGraceSeconds > 86400 {
		return ErrInvalidAnchorDocument
	}

	return nil
}

type ExpirationReminder struct {
	Date                       string                  `json:"date"`
	DatePrecision              ExpirationDatePrecision `json:"date_precision,omitempty"`
	Steps                      []CalendarAlertStep     `json:"steps"`
	EmergencyEscalationEnabled bool                    `json:"emergency_escalation_enabled"`
	CompletionGraceSeconds     int                     `json:"completion_grace_seconds"`
}

func (p BirthdayPolicy) Value() (driver.Value, error) {
	return documentValue(p, validateBirthdayPolicyDocument)
}

func (p *BirthdayPolicy) Scan(value any) error {
	if err := scanDocument(value, p, validateBirthdayPolicyDocument); err != nil {
		return fmt.Errorf("scan birthday policy: %w", err)
	}

	return nil
}

func validateBirthdayPolicyDocument(policy BirthdayPolicy) error {
	if err := validateVersion(policy.Version); err != nil {
		return err
	}

	if len(policy.Steps) < 1 || len(policy.Steps) > 20 ||
		policy.CompletionGraceSeconds < 60 || policy.CompletionGraceSeconds > 86400 ||
		policy.Revision < 1 {
		return ErrInvalidAnchorDocument
	}

	return nil
}

type Reminder struct {
	ID                      string                   `db:"id"                        json:"id"`
	UserID                  string                   `db:"user_id"                   json:"-"`
	Kind                    ReminderKind             `db:"kind"                      json:"kind"`
	Name                    string                   `db:"name"                      json:"name"`
	State                   AutomationState          `db:"state"                     json:"state"`
	Status                  AutomationStatus         `db:"-"                         json:"status"`
	NextDueAt               *timestamp.Time          `db:"next_due_at"               json:"next_due_at,omitempty"`
	ScheduleDueAt           *timestamp.Time          `db:"-"                         json:"-"`
	HasActiveOccurrence     bool                     `db:"-"                         json:"-"`
	Message                 *string                  `db:"message"                   json:"message,omitempty"`
	DueAt                   *timestamp.Time          `db:"due_at"                    json:"due_at,omitempty"`
	Birthday                *BirthdayDate            `db:"-"                         json:"birthday,omitempty"`
	BirthMonth              *int                     `db:"birth_month"               json:"-"`
	BirthDay                *int                     `db:"birth_day"                 json:"-"`
	BirthYear               *int                     `db:"birth_year"                json:"-"`
	Expiration              *ExpirationReminder      `db:"-"                         json:"expiration,omitempty"`
	ExpirationDate          *string                  `db:"expiration_date"           json:"-"`
	ExpirationDatePrecision *ExpirationDatePrecision `db:"expiration_date_precision" json:"-"`
	OccurrenceGeneration    int                      `db:"occurrence_generation"     json:"-"`
	ExpirationPolicy        *ExpirationPolicy        `db:"-"                         json:"-"`
	Policy                  *DeliveryPolicy          `db:"-"                         json:"policy,omitempty"`
	Revision                int                      `db:"revision"                  json:"-"`
	CreatedAt               timestamp.Time           `db:"created_at"                json:"created_at"`
	UpdatedAt               timestamp.Time           `db:"updated_at"                json:"updated_at"`
}

func (r *Reminder) Hydrate() {
	if r.Kind == ReminderKindBirthday && r.BirthMonth != nil && r.BirthDay != nil {
		r.Birthday = &BirthdayDate{Month: *r.BirthMonth, Day: *r.BirthDay, Year: r.BirthYear}
	}

	if r.Kind == ReminderKindExpiration && r.ExpirationDate != nil && r.ExpirationPolicy != nil {
		precision := ExpirationDatePrecisionDay
		if r.ExpirationDatePrecision != nil {
			precision = *r.ExpirationDatePrecision
		}

		date := *r.ExpirationDate
		if precision == ExpirationDatePrecisionMonth && len(date) >= len("2006-01") {
			date = date[:len("2006-01")]
		}

		r.Expiration = &ExpirationReminder{
			Date: date, DatePrecision: precision, Steps: r.ExpirationPolicy.Steps,
			EmergencyEscalationEnabled: r.ExpirationPolicy.EmergencyEscalationEnabled,
			CompletionGraceSeconds:     r.ExpirationPolicy.CompletionGraceSeconds,
		}
	}

	switch {
	case r.State == AutomationStatePaused:
		r.Status = AutomationStatusPaused
	case r.Kind == ReminderKindOneTime && r.NextDueAt == nil:
		r.Status = AutomationStatusEnded
	case r.Kind == ReminderKindExpiration && r.NextDueAt == nil && !r.HasActiveOccurrence:
		r.Status = AutomationStatusEnded
	default:
		r.Status = AutomationStatusActive
	}
}

type BirthdayPolicyResource struct {
	Steps                      []BirthdayAlertStep `json:"steps"`
	EmergencyEscalationEnabled bool                `json:"emergency_escalation_enabled"`
	CompletionGraceSeconds     int                 `json:"completion_grace_seconds"`
	Revision                   int                 `json:"revision"`
}
