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
