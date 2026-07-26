//nolint:testpackage // Cursor encoding and date boundaries are internal service invariants.
package service

import (
	"errors"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestNotificationCursorRoundTripAndFingerprint(t *testing.T) {
	t.Parallel()

	input := NotificationListInput{
		Search: "skincare", StatusGroup: "history", State: model.NotificationCompleted,
		Origin: model.NotificationOriginAutomation, ResponseRequirement: model.ResponseComplete,
		Urgency: model.UrgencyImportant, AutomationID: "automation-id",
		ResolvedFrom: "2026-07-01", ResolvedTo: "2026-07-31",
		Sort: "resolved_at", Direction: "desc", Limit: 25,
	}
	at := timestamp.From(time.Date(2026, time.July, 25, 20, 0, 0, 0, time.UTC))
	notification := &model.Notification{
		ID: "notification-id", Title: "Evening skincare", State: model.NotificationCompleted,
		StateChangedAt: at, DueAt: at,
	}
	fingerprint := notificationListFingerprint(input)

	encoded, err := encodeNotificationCursor(cursorMoveNext, 25, notification, input.Sort, fingerprint)
	if err != nil {
		t.Fatalf("encodeNotificationCursor() error = %v", err)
	}

	cursor, present, err := decodeNotificationCursor(encoded, fingerprint)
	if err != nil {
		t.Fatalf("decodeNotificationCursor() error = %v", err)
	}

	if !present || cursor.PageStart != 25 || cursor.ID != notification.ID ||
		cursor.PrimaryAt != at || cursor.Title != "evening skincare" {
		t.Fatalf("decodeNotificationCursor() = %#v, present %v", cursor, present)
	}

	changed := input

	changed.Urgency = model.UrgencyEmergency
	if _, _, err := decodeNotificationCursor(encoded, notificationListFingerprint(changed)); !errors.Is(err, ErrInvalidNotificationCursor) {
		t.Fatalf("decodeNotificationCursor(changed view) error = %v, want ErrInvalidNotificationCursor", err)
	}
}

func TestNotificationDateRangeUsesAccountTimezoneAcrossDST(t *testing.T) {
	t.Parallel()

	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("time.LoadLocation() error = %v", err)
	}

	from, to, err := notificationDateRange("2026-03-08", "2026-03-08", location)
	if err != nil {
		t.Fatalf("notificationDateRange() error = %v", err)
	}

	if from == nil || from.String() != "2026-03-08T05:00:00Z" {
		t.Fatalf("notificationDateRange() from = %v", from)
	}

	if to == nil || to.String() != "2026-03-09T04:00:00Z" {
		t.Fatalf("notificationDateRange() to = %v", to)
	}
}

func TestNotificationListPrimaryAtUsesSnoozeThenPromptThenDue(t *testing.T) {
	t.Parallel()

	due := timestamp.From(time.Date(2026, time.July, 25, 20, 0, 0, 0, time.UTC))
	prompt := due.Add(10 * time.Minute)
	snooze := due.Add(20 * time.Minute)
	notification := &model.Notification{DueAt: due, NextPromptAt: &prompt, SnoozedUntil: &snooze}

	if got := notificationListPrimaryAt(notification, "next_action"); got != snooze {
		t.Fatalf("notificationListPrimaryAt(snoozed) = %s, want %s", got, snooze)
	}

	notification.SnoozedUntil = nil
	if got := notificationListPrimaryAt(notification, "next_action"); got != prompt {
		t.Fatalf("notificationListPrimaryAt(prompt) = %s, want %s", got, prompt)
	}

	notification.NextPromptAt = nil
	if got := notificationListPrimaryAt(notification, "next_action"); got != due {
		t.Fatalf("notificationListPrimaryAt(due) = %s, want %s", got, due)
	}
}
