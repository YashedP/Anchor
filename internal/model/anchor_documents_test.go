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
		RepeatSeconds: 300, CompletionGraceSeconds: 600, EscalationThreshold: 3,
		MaximumPrompts: 10, SnoozeEnabled: true,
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

func TestScheduleDocumentRequiresSupportedVersion(t *testing.T) {
	t.Parallel()

	var schedule model.ScheduleSpec
	if err := schedule.Scan(`{"version":2,"kind":"daily","active_start":"2026-07-25"}`); !errors.Is(err, model.ErrUnsupportedAnchorDocument) {
		t.Fatalf("Scan(unsupported schedule) error = %v, want ErrUnsupportedAnchorDocument", err)
	}
}
