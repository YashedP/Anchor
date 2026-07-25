package model_test

import (
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/YashedP/Anchor/internal/model"
)

func TestAnchorDocumentsRoundTripAndRejectUnsupportedVersions(t *testing.T) {
	t.Parallel()

	policy := model.DeliveryPolicy{
		Version: model.AnchorDocumentVersion, ResponseRequirement: model.ResponseComplete,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyImportant,
		RepeatSeconds: 300, CompletionGraceSeconds: 600,
		ImportantEscalationThreshold: documentIntPointer(3),
		MaximumPrompts:               10, SnoozeEnabled: true,
	}

	value, err := policy.Value()
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}

	var decoded model.DeliveryPolicy
	if err := decoded.Scan(value); err != nil {
		t.Fatalf("Scan() error = %v", err)
	}

	if decoded.ResponseRequirement != policy.ResponseRequirement ||
		decoded.CompletionGraceSeconds != policy.CompletionGraceSeconds {
		t.Fatalf("decoded policy = %#v, want %#v", decoded, policy)
	}

	for _, value := range []driver.Value{
		`{"version":2,"response_requirement":"inform"}`,
		`{"response_requirement":"inform"}`,
	} {
		if err := decoded.Scan(value); !errors.Is(err, model.ErrUnsupportedAnchorDocument) {
			t.Fatalf("Scan(%s) error = %v, want ErrUnsupportedAnchorDocument", value, err)
		}
	}

	if err := decoded.Scan(`{`); !errors.Is(err, model.ErrInvalidAnchorDocument) {
		t.Fatalf("Scan(malformed) error = %v, want ErrInvalidAnchorDocument", err)
	}

	for _, value := range []driver.Value{
		`{"version":1,"unknown_field":true}`,
		`{"version":1,"response_requirement":"inform"}`,
	} {
		if err := decoded.Scan(value); !errors.Is(err, model.ErrInvalidAnchorDocument) {
			t.Fatalf("Scan(%s) error = %v, want ErrInvalidAnchorDocument", value, err)
		}
	}
}

func TestDeliveryPolicyDocumentRejectsInvalidEscalationStages(t *testing.T) {
	t.Parallel()

	valid := model.DeliveryPolicy{
		Version: model.AnchorDocumentVersion, ResponseRequirement: model.ResponseAcknowledge,
		InitialUrgency: model.UrgencyRoutine, MaximumUrgency: model.UrgencyEmergency,
		EmergencyEscalationEnabled: true,
		RepeatSeconds:              300, CompletionGraceSeconds: 300, MaximumPrompts: 4,
		ImportantEscalationThreshold: documentIntPointer(2),
		EmergencyEscalationThreshold: documentIntPointer(4),
	}
	if _, err := valid.Value(); err != nil {
		t.Fatalf("valid Value() error = %v", err)
	}

	tests := map[string]model.DeliveryPolicy{
		"missing important stage": func() model.DeliveryPolicy {
			value := valid
			value.ImportantEscalationThreshold = nil

			return value
		}(),
		"unordered stages": func() model.DeliveryPolicy {
			value := valid
			value.ImportantEscalationThreshold = documentIntPointer(4)

			return value
		}(),
		"emergency after limit": func() model.DeliveryPolicy {
			value := valid
			value.MaximumPrompts = 3

			return value
		}(),
		"inform with stages": func() model.DeliveryPolicy {
			value := valid
			value.ResponseRequirement = model.ResponseInform

			return value
		}(),
	}
	for name, policy := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := policy.Value(); !errors.Is(err, model.ErrInvalidAnchorDocument) {
				t.Fatalf("Value() error = %v, want ErrInvalidAnchorDocument", err)
			}
		})
	}
}

func documentIntPointer(value int) *int {
	return &value
}

func TestScheduleDocumentRequiresSupportedVersion(t *testing.T) {
	t.Parallel()

	var schedule model.ScheduleSpec
	if err := schedule.Scan(`{"version":2,"kind":"daily","active_start":"2026-07-25"}`); !errors.Is(err, model.ErrUnsupportedAnchorDocument) {
		t.Fatalf("Scan(unsupported schedule) error = %v, want ErrUnsupportedAnchorDocument", err)
	}
}
