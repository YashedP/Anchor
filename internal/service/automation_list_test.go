//nolint:testpackage // Cursor encoding is an internal service invariant.
package service

import (
	"errors"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var errTestProviderResponse = errors.New("test provider response")

func TestAutomationCursorRejectsDifferentViewAndPreservesBoundary(t *testing.T) {
	t.Parallel()

	input := AutomationListInput{
		Search: "morning", Sort: "next_notification", Direction: "asc", Limit: 25,
	}
	dueAt := timestamp.From(time.Date(2026, time.July, 26, 11, 0, 0, 0, time.UTC))
	automation := &model.Automation{
		ID: "automation-1", Name: "Morning medication",
		State: model.AutomationStateActive, Status: model.AutomationStatusActive, NextDueAt: &dueAt,
	}
	fingerprint := automationListFingerprint(input)

	encoded, err := encodeAutomationCursor("next", 25, automation, fingerprint)
	if err != nil {
		t.Fatalf("encodeAutomationCursor() error = %v", err)
	}

	cursor, present, err := decodeAutomationCursor(encoded, fingerprint)
	if err != nil {
		t.Fatalf("decodeAutomationCursor() error = %v", err)
	}

	if !present {
		t.Fatal("decodeAutomationCursor() present = false")
	}

	if cursor.PageStart != 25 || cursor.Tier != 0 || cursor.Name != "morning medication" ||
		cursor.NextDueAt == nil || cursor.NextDueAt.String() != dueAt.String() {
		t.Fatalf("decoded cursor = %#v, want preserved boundary", cursor)
	}

	changed := input
	changed.Status = model.AutomationStatusPaused

	if _, _, err := decodeAutomationCursor(encoded, automationListFingerprint(changed)); !errors.Is(err, ErrInvalidAutomationCursor) {
		t.Fatalf("decodeAutomationCursor(changed view) error = %v, want ErrInvalidAutomationCursor", err)
	}
}

func TestBulkAutomationErrorDoesNotLeakInternalFailures(t *testing.T) {
	t.Parallel()

	code, message := bulkAutomationError(repository.ErrAutomationNotFound)
	if code != "not_found" || message != "The Automation could not be found." {
		t.Fatalf("bulkAutomationError(not found) = %q/%q", code, message)
	}

	code, message = bulkAutomationError(ErrDeliveryIntegrationRequired)
	if code != "delivery_integration_required" ||
		message != "Connect Pushover before resuming this Automation." {
		t.Fatalf("bulkAutomationError(delivery integration) = %q/%q", code, message)
	}

	code, message = bulkAutomationError(ErrAutomationEnded)
	if code != "automation_ended" ||
		message != "Update the Automation schedule before changing its lifecycle state." {
		t.Fatalf("bulkAutomationError(ended) = %q/%q", code, message)
	}

	code, message = bulkAutomationError(errTestProviderResponse)
	if code != "automation_action_failed" ||
		message != "The Automation action could not be completed." {
		t.Fatalf("bulkAutomationError(internal) = %q/%q", code, message)
	}
}
