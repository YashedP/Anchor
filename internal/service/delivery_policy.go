package service

import (
	"fmt"
	"time"

	"github.com/YashedP/Anchor/internal/model"
)

func UrgencyForPrompt(notification *model.Notification, promptNumber int) model.Urgency {
	if notification.EmergencyEscalationThreshold != nil &&
		promptNumber >= *notification.EmergencyEscalationThreshold {
		return model.UrgencyEmergency
	}
	if notification.ImportantEscalationThreshold != nil &&
		promptNumber >= *notification.ImportantEscalationThreshold {
		return model.UrgencyImportant
	}

	return notification.InitialUrgency
}

func NextAllowedDelivery(
	notification *model.Notification,
	settings *model.AnchorSettings,
	desired time.Time,
) (time.Time, error) {
	if notification.DeadlineAt != nil && !desired.Before(notification.DeadlineAt.Time) {
		return time.Time{}, nil
	}
	if notification.CurrentUrgency == model.UrgencyEmergency {
		return desired, nil
	}

	location, err := time.LoadLocation(notification.ConfiguredTimezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("load notification timezone: %w", err)
	}

	if allowedDeliveryMinute(notification, settings, desired.In(location)) {
		return desired, nil
	}

	candidate := desired.Truncate(time.Minute).Add(time.Minute)
	for range 3 * 24 * 60 {
		if allowedDeliveryMinute(notification, settings, candidate.In(location)) {
			if notification.DeadlineAt != nil && !candidate.Before(notification.DeadlineAt.Time) {
				return time.Time{}, nil
			}

			return candidate, nil
		}
		candidate = candidate.Add(time.Minute)
	}

	return time.Time{}, errorsNewDeliveryWindow()
}

func allowedDeliveryMinute(
	notification *model.Notification,
	settings *model.AnchorSettings,
	local time.Time,
) bool {
	minute := local.Hour()*60 + local.Minute()
	if settings.QuietEnabled && insideClockRange(minute, mustClockMinute(settings.QuietStart), mustClockMinute(settings.QuietEnd)) {
		return false
	}

	if notification.DeliveryWindowStart != nil &&
		!insideClockRange(minute, mustClockMinute(*notification.DeliveryWindowStart), mustClockMinute(*notification.DeliveryWindowEnd)) {
		return false
	}

	return true
}

func insideClockRange(value, start, end int) bool {
	if start == end {
		return true
	}
	if start < end {
		return value >= start && value < end
	}

	return value >= start || value < end
}

func mustClockMinute(value string) int {
	hour, minute, _ := parseClock(value)

	return hour*60 + minute
}

func errorsNewDeliveryWindow() error {
	return fmt.Errorf("%w: no allowed instant within search horizon", ErrInvalidAutomation)
}
