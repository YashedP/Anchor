package service

import (
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestNextAllowedDeliveryQuietWindowDeadlineAndEmergency(t *testing.T) {
	t.Parallel()

	windowStart, windowEnd := "08:00", "18:00"
	settings := &model.AnchorSettings{
		QuietEnabled: true, QuietStart: "22:00", QuietEnd: "07:00",
	}
	notification := &model.Notification{
		ConfiguredTimezone: "America/New_York", CurrentUrgency: model.UrgencyRoutine,
		DeliveryWindowStart: &windowStart, DeliveryWindowEnd: &windowEnd,
	}
	desired := mustParseTime(t, "2026-07-24T03:30:00Z") // 23:30 local.
	got, err := NextAllowedDelivery(notification, settings, desired)
	if err != nil {
		t.Fatalf("NextAllowedDelivery() error = %v", err)
	}
	if want := "2026-07-24T12:00:00Z"; got.Format(time.RFC3339) != want {
		t.Fatalf("NextAllowedDelivery() = %s, want %s", got.Format(time.RFC3339), want)
	}

	deadline := timestamp.From(mustParseTime(t, "2026-07-24T11:00:00Z"))
	notification.DeadlineAt = &deadline
	got, err = NextAllowedDelivery(notification, settings, desired)
	if err != nil {
		t.Fatalf("deadline NextAllowedDelivery() error = %v", err)
	}
	if !got.IsZero() {
		t.Fatalf("deadline NextAllowedDelivery() = %s, want zero/missed", got)
	}

	notification.CurrentUrgency = model.UrgencyEmergency
	got, err = NextAllowedDelivery(notification, settings, desired)
	if err != nil || !got.Equal(desired) {
		t.Fatalf("emergency NextAllowedDelivery() = %s/%v, want desired/nil", got, err)
	}
}

func TestUrgencyForPromptUsesIndependentEscalationStages(t *testing.T) {
	t.Parallel()

	importantAt, emergencyAt := 2, 4
	notification := &model.Notification{
		InitialUrgency:               model.UrgencyRoutine,
		ImportantEscalationThreshold: &importantAt,
		EmergencyEscalationThreshold: &emergencyAt,
	}
	want := []model.Urgency{
		model.UrgencyRoutine,
		model.UrgencyImportant,
		model.UrgencyImportant,
		model.UrgencyEmergency,
	}
	for index, expected := range want {
		if got := UrgencyForPrompt(notification, index+1); got != expected {
			t.Errorf("UrgencyForPrompt(prompt %d) = %s, want %s", index+1, got, expected)
		}
	}

	notification.InitialUrgency = model.UrgencyImportant
	notification.ImportantEscalationThreshold = nil
	if got := UrgencyForPrompt(notification, 1); got != model.UrgencyImportant {
		t.Errorf("Important initial prompt = %s, want Important", got)
	}
	if got := UrgencyForPrompt(notification, 4); got != model.UrgencyEmergency {
		t.Errorf("Important to Emergency prompt = %s, want Emergency", got)
	}
}

func TestValidateEscalationStagesCoversSupportedTransitionsAndBounds(t *testing.T) {
	t.Parallel()

	two, three, four, five := 2, 3, 4, 5
	tests := []struct {
		name             string
		response         model.ResponseRequirement
		initial, maximum model.Urgency
		emergencyEnabled bool
		important        *int
		emergency        *int
		maximumPrompts   int
		valid            bool
	}{
		{"none", model.ResponseAcknowledge, model.UrgencyRoutine, model.UrgencyRoutine, false, nil, nil, 4, true},
		{"routine important", model.ResponseAcknowledge, model.UrgencyRoutine, model.UrgencyImportant, false, &two, nil, 4, true},
		{"important emergency", model.ResponseComplete, model.UrgencyImportant, model.UrgencyEmergency, true, nil, &four, 4, true},
		{"routine important emergency", model.ResponseComplete, model.UrgencyRoutine, model.UrgencyEmergency, true, &two, &four, 4, true},
		{"missing intermediate", model.ResponseAcknowledge, model.UrgencyRoutine, model.UrgencyEmergency, true, nil, &four, 4, false},
		{"unordered", model.ResponseAcknowledge, model.UrgencyRoutine, model.UrgencyEmergency, true, &four, &three, 4, false},
		{"emergency beyond maximum", model.ResponseAcknowledge, model.UrgencyRoutine, model.UrgencyEmergency, true, &two, &five, 4, false},
		{"threshold starts at one", model.ResponseAcknowledge, model.UrgencyRoutine, model.UrgencyImportant, false, intPointer(1), nil, 4, false},
		{"inform cannot escalate", model.ResponseInform, model.UrgencyRoutine, model.UrgencyImportant, false, &two, nil, 4, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := validateEscalationStages(
				test.response,
				test.initial,
				test.maximum,
				test.emergencyEnabled,
				test.important,
				test.emergency,
				test.maximumPrompts,
			)
			if test.valid && err != nil {
				t.Fatalf("validateEscalationStages() error = %v", err)
			}
			if !test.valid && err == nil {
				t.Fatal("validateEscalationStages() error = nil, want invalid")
			}
		})
	}
}
