package service

import (
	"fmt"
	"time"

	"github.com/YashedP/Anchor/internal/model"
)

func NextAllowedDelivery(
	occurrence *model.NotificationOccurrence,
	settings *model.AnchorSettings,
	desired time.Time,
) (time.Time, error) {
	if occurrence.CurrentUrgency == model.UrgencyEmergency {
		return desired, nil
	}

	location, err := time.LoadLocation(occurrence.ConfiguredTimezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("load occurrence timezone: %w", err)
	}

	if allowedDeliveryMinute(occurrence, settings, desired.In(location)) {
		return desired, nil
	}

	candidate := desired.Truncate(time.Minute).Add(time.Minute)
	for range 3 * 24 * 60 {
		if allowedDeliveryMinute(occurrence, settings, candidate.In(location)) {
			if occurrence.DeadlineAt != nil && candidate.After(occurrence.DeadlineAt.Time) {
				return time.Time{}, nil
			}

			return candidate, nil
		}
		candidate = candidate.Add(time.Minute)
	}

	return time.Time{}, errorsNewDeliveryWindow()
}

func allowedDeliveryMinute(
	occurrence *model.NotificationOccurrence,
	settings *model.AnchorSettings,
	local time.Time,
) bool {
	minute := local.Hour()*60 + local.Minute()
	if settings.QuietEnabled && insideClockRange(minute, mustClockMinute(settings.QuietStart), mustClockMinute(settings.QuietEnd)) {
		return false
	}

	if occurrence.DeliveryWindowStart != nil &&
		!insideClockRange(minute, mustClockMinute(*occurrence.DeliveryWindowStart), mustClockMinute(*occurrence.DeliveryWindowEnd)) {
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
