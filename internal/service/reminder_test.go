//nolint:testpackage,wsl_v5 // Same-package scheduling tests use compact table and lifecycle assertions.
package service

import (
	"errors"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestOneTimeReminderPolicyDefaultsSnoozeForActionableReminders(t *testing.T) {
	t.Parallel()

	settings := &model.AnchorSettings{
		DefaultRepeatSeconds: 300, DefaultCompletionGrace: 300, DefaultMaximumPrompts: 10,
	}

	policy := oneTimeReminderPolicy(ReminderInput{}, settings)
	if !policy.SnoozeEnabled {
		t.Fatal("default one-time Reminder snooze_enabled = false, want true")
	}

	disabled := false
	policy = oneTimeReminderPolicy(ReminderInput{SnoozeEnabled: &disabled}, settings)
	if policy.SnoozeEnabled {
		t.Fatal("explicit one-time Reminder snooze_enabled = true, want false")
	}

	inform := model.ResponseInform
	policy = oneTimeReminderPolicy(ReminderInput{ResponseRequirement: &inform}, settings)
	if policy.SnoozeEnabled {
		t.Fatal("Notify once Reminder snooze_enabled = true, want false")
	}
}

func TestResolveReminderLocalDueAtUsesHomeTimezoneStrictly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		localDueAt string
		now        time.Time
		want       string
		wantErr    error
	}{
		{
			name:       "ordinary wall time",
			localDueAt: "2026-09-20T09:00",
			now:        time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC),
			want:       "2026-09-20T13:00:00Z",
		},
		{
			name:       "fall fold chooses earlier instant",
			localDueAt: "2026-11-01T01:30",
			now:        time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
			want:       "2026-11-01T05:30:00Z",
		},
		{
			name:       "spring gap is rejected",
			localDueAt: "2026-03-08T02:30",
			now:        time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			wantErr:    ErrInvalidReminderLocalDueAt,
		},
		{
			name:       "past resolved instant is rejected",
			localDueAt: "2026-09-18T09:00",
			now:        time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC),
			wantErr:    ErrInvalidReminderLocalDueAt,
		},
		{
			name:       "seconds are rejected",
			localDueAt: "2026-09-20T09:00:00",
			now:        time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC),
			wantErr:    ErrInvalidReminderLocalDueAt,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			localDueAt := test.localDueAt
			input := ReminderInput{Kind: model.ReminderKindOneTime, LocalDueAt: &localDueAt}

			err := resolveReminderLocalDueAt(&input, "America/New_York", test.now)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("resolveReminderLocalDueAt() error = %v, want %v", err, test.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("resolveReminderLocalDueAt() error = %v", err)
			}

			if input.LocalDueAt != nil || input.DueAt == nil || input.DueAt.String() != test.want {
				t.Fatalf("resolveReminderLocalDueAt() input = %#v, want due_at %s", input, test.want)
			}
		})
	}
}

func TestNextBirthdayDueUsesFebruary28InNonLeapYear(t *testing.T) {
	t.Parallel()

	birthday := &model.BirthdayDate{Month: 2, Day: 29}
	steps := []model.BirthdayAlertStep{{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine}}

	next, err := nextBirthdayDue(birthday, steps, "UTC", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("nextBirthdayDue() error = %v", err)
	}

	want := time.Date(2027, 2, 28, 10, 0, 0, 0, time.UTC)
	if next == nil || !next.Equal(want) {
		t.Fatalf("nextBirthdayDue() = %v, want %s", next, want)
	}
}

func TestBirthdayOccurrenceResolvesDSTGapAndFoldOnce(t *testing.T) {
	t.Parallel()

	policy := &model.BirthdayPolicyResource{
		Steps:                  []model.BirthdayAlertStep{{DayOffset: 0, LocalTime: "02:30", Urgency: model.UrgencyRoutine}},
		CompletionGraceSeconds: 300,
	}
	gapReminder := &model.Reminder{Birthday: &model.BirthdayDate{Month: 3, Day: 8}}

	gapDue, err := nextBirthdayDue(gapReminder.Birthday, policy.Steps, "America/New_York",
		time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("nextBirthdayDue(gap) error = %v", err)
	}

	wantGap := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)
	if gapDue == nil || !gapDue.Equal(wantGap) {
		t.Fatalf("DST gap due = %v, want %s", gapDue, wantGap)
	}

	foldPolicy := &model.BirthdayPolicyResource{
		Steps:                  []model.BirthdayAlertStep{{DayOffset: 0, LocalTime: "01:30", Urgency: model.UrgencyRoutine}},
		CompletionGraceSeconds: 300,
	}
	foldReminder := &model.Reminder{Birthday: &model.BirthdayDate{Month: 11, Day: 1}}

	foldDue, err := nextBirthdayDue(foldReminder.Birthday, foldPolicy.Steps, "America/New_York",
		time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("nextBirthdayDue(fold) error = %v", err)
	}

	wantFold := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	if foldDue == nil || !foldDue.Equal(wantFold) {
		t.Fatalf("DST fold due = %v, want %s", foldDue, wantFold)
	}
}

func TestBirthdayPolicyRequiresMonotonicUrgencyAndIntermediateImportant(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		policy model.BirthdayPolicy
	}{
		{
			name: "urgency decreases",
			policy: model.BirthdayPolicy{
				Version: 1, Revision: 1, CompletionGraceSeconds: 300,
				Steps: []model.BirthdayAlertStep{
					{DayOffset: -1, LocalTime: "10:00", Urgency: model.UrgencyImportant},
					{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
				},
			},
		},
		{
			name: "routine jumps to emergency",
			policy: model.BirthdayPolicy{
				Version: 1, Revision: 1, CompletionGraceSeconds: 300,
				EmergencyEscalationEnabled: true,
				Steps: []model.BirthdayAlertStep{
					{DayOffset: -1, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
					{DayOffset: 0, LocalTime: "10:00", Urgency: model.UrgencyEmergency},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if err := validateBirthdayPolicy(test.policy); err == nil {
				t.Fatal("validateBirthdayPolicy() error = nil")
			}
		})
	}
}

func TestBirthdayOccurrenceIdentityUsesOccasionYearAcrossCalendarBoundary(t *testing.T) {
	t.Parallel()

	reminder := &model.Reminder{Birthday: &model.BirthdayDate{Month: 1, Day: 1}}
	policy := &model.BirthdayPolicyResource{
		Steps:                  []model.BirthdayAlertStep{{DayOffset: -1, LocalTime: "22:00", Urgency: model.UrgencyRoutine}},
		CompletionGraceSeconds: 300,
	}
	due := timestamp.From(time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC))

	state, err := birthdayOccurrenceState(reminder, policy, "UTC", due)
	if err != nil {
		t.Fatalf("birthdayOccurrenceState() error = %v", err)
	}

	if state.OccasionYear != 2027 || state.OccasionDate != "2027-01-01" {
		t.Fatalf("occasion = %d/%s", state.OccasionYear, state.OccasionDate)
	}
}

func TestCalendarCompletionGraceReplayDoesNotDependOnConfiguredStepCount(t *testing.T) {
	t.Parallel()

	promptedAt := timestamp.From(time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC))
	acknowledgedAt := timestamp.From(promptedAt.Add(time.Minute).Time)
	notification := &model.Notification{
		State: model.NotificationActive, ResponseRequirement: model.ResponseComplete,
		PromptCount: 1, MaximumPrompts: 3, LastPromptedAt: &promptedAt, AcknowledgedAt: &acknowledgedAt,
	}

	if !calendarCompletionGraceReplayPending(notification) {
		t.Fatal("calendar completion-grace replay = false, want true before the final configured step")
	}
}

func TestExpirationSchedulingUsesHomeTimezoneAndDSTRules(t *testing.T) {
	t.Parallel()

	steps := []model.CalendarAlertStep{{DayOffset: 0, LocalTime: "02:30", Urgency: model.UrgencyRoutine}}
	due, err := nextExpirationDue("2026-03-08", steps, "America/New_York",
		time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("nextExpirationDue(gap) error = %v", err)
	}
	if want := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC); due == nil || !due.Equal(want) {
		t.Fatalf("gap due = %v, want %s", due, want)
	}

	steps[0].LocalTime = "01:30"
	due, err = nextExpirationDue("2026-11-01", steps, "America/New_York",
		time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("nextExpirationDue(fold) error = %v", err)
	}
	if want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC); due == nil || !due.Equal(want) {
		t.Fatalf("fold due = %v, want %s", due, want)
	}
}

func TestEffectiveExpirationDatePrecision(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		date      string
		precision model.ExpirationDatePrecision
		want      string
		valid     bool
	}{
		{name: "exact day", date: "2030-05-17", precision: model.ExpirationDatePrecisionDay, want: "2030-05-17", valid: true},
		{name: "ordinary February", date: "2030-02", precision: model.ExpirationDatePrecisionMonth, want: "2030-02-28", valid: true},
		{name: "leap February", date: "2032-02", precision: model.ExpirationDatePrecisionMonth, want: "2032-02-29", valid: true},
		{name: "day with month value", date: "2030-05", precision: model.ExpirationDatePrecisionDay},
		{name: "month with day value", date: "2030-05-17", precision: model.ExpirationDatePrecisionMonth},
		{name: "invalid month", date: "2030-13", precision: model.ExpirationDatePrecisionMonth},
		{name: "unknown precision", date: "2030-05", precision: "quarter"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := effectiveExpirationDate(&model.ExpirationReminder{
				Date: test.date, DatePrecision: test.precision,
			})
			if test.valid && (err != nil || got != test.want) {
				t.Fatalf("effectiveExpirationDate() = %q, %v, want %q", got, err, test.want)
			}
			if !test.valid && err == nil {
				t.Fatalf("effectiveExpirationDate() = %q, nil, want error", got)
			}
		})
	}
}

func TestExpirationPolicyValidation(t *testing.T) {
	t.Parallel()

	valid := &model.ExpirationReminder{
		Date: "2034-05-17", CompletionGraceSeconds: 300,
		Steps: []model.CalendarAlertStep{
			{DayOffset: -30, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: -7, LocalTime: "10:00", Urgency: model.UrgencyImportant},
		},
	}
	if err := validateExpirationPolicy(valid); err != nil {
		t.Fatalf("validateExpirationPolicy(valid) error = %v", err)
	}

	invalid := []model.ExpirationReminder{
		{Date: valid.Date, CompletionGraceSeconds: 300, Steps: []model.CalendarAlertStep{
			{DayOffset: -7, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: -30, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
		}},
		{Date: valid.Date, CompletionGraceSeconds: 300, Steps: []model.CalendarAlertStep{
			{DayOffset: -30, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: -30, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
		}},
		{Date: valid.Date, CompletionGraceSeconds: 300, EmergencyEscalationEnabled: true, Steps: []model.CalendarAlertStep{
			{DayOffset: -30, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
			{DayOffset: -7, LocalTime: "10:00", Urgency: model.UrgencyEmergency},
		}},
		{Date: valid.Date, CompletionGraceSeconds: 300, Steps: []model.CalendarAlertStep{
			{DayOffset: -3651, LocalTime: "10:00", Urgency: model.UrgencyRoutine},
		}},
	}
	for index := range invalid {
		if err := validateExpirationPolicy(&invalid[index]); err == nil {
			t.Fatalf("validateExpirationPolicy(invalid %d) error = nil", index)
		}
	}
}
