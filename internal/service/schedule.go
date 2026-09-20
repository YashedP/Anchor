package service

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YashedP/Anchor/internal/model"
)

var ErrInvalidSchedule = errors.New("invalid schedule")

type Clock interface {
	Now() time.Time
}

type SystemClock struct{}

func (SystemClock) Now() time.Time {
	return time.Now()
}

func ValidateSchedule(spec model.ScheduleSpec) error {
	if spec.Version != 1 {
		return fmt.Errorf("%w: version must be 1", ErrInvalidSchedule)
	}

	if _, err := time.Parse(time.DateOnly, spec.ActiveStart); err != nil {
		return fmt.Errorf("%w: active_start must be YYYY-MM-DD", ErrInvalidSchedule)
	}

	if spec.ActiveEnd != "" {
		end, err := time.Parse(time.DateOnly, spec.ActiveEnd)
		if err != nil {
			return fmt.Errorf("%w: active_end must be YYYY-MM-DD", ErrInvalidSchedule)
		}

		start, _ := time.Parse(time.DateOnly, spec.ActiveStart)
		if end.Before(start) {
			return fmt.Errorf("%w: active_end precedes active_start", ErrInvalidSchedule)
		}
	}

	switch spec.Kind {
	case model.ScheduleOneTime:
		if _, err := time.Parse("2006-01-02T15:04", spec.OneTimeAt); err != nil {
			return fmt.Errorf("%w: one_time_at must be a local minute", ErrInvalidSchedule)
		}
	case model.ScheduleDaily:
		if err := validateTimes(spec.Times); err != nil {
			return err
		}
	case model.ScheduleWeekly:
		if err := validateTimes(spec.Times); err != nil {
			return err
		}

		if len(spec.Weekdays) == 0 {
			return fmt.Errorf("%w: at least one weekday is required", ErrInvalidSchedule)
		}

		for _, day := range spec.Weekdays {
			if day < 0 || day > 6 {
				return fmt.Errorf("%w: weekday must be between 0 and 6", ErrInvalidSchedule)
			}
		}
	case model.ScheduleMonthly:
		if err := validateTimes(spec.Times); err != nil {
			return err
		}

		if spec.DayOfMonth < 1 || spec.DayOfMonth > 31 {
			return fmt.Errorf("%w: day_of_month must be between 1 and 31", ErrInvalidSchedule)
		}
	case model.ScheduleInterval:
		if spec.IntervalValue <= 0 {
			return fmt.Errorf("%w: interval_value must be positive", ErrInvalidSchedule)
		}

		if !slices.Contains([]string{"minutes", "hours", "days", "weeks"}, spec.IntervalUnit) {
			return fmt.Errorf("%w: unsupported interval_unit", ErrInvalidSchedule)
		}
	default:
		return fmt.Errorf("%w: unsupported kind", ErrInvalidSchedule)
	}

	return nil
}

func validateTimes(values []string) error {
	if len(values) == 0 {
		return fmt.Errorf("%w: at least one time is required", ErrInvalidSchedule)
	}

	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, _, err := parseClock(value); err != nil {
			return err
		}

		if _, ok := seen[value]; ok {
			return fmt.Errorf("%w: duplicate time", ErrInvalidSchedule)
		}

		seen[value] = struct{}{}
	}

	return nil
}

// NextScheduleInstant returns the first configured instant strictly after after.
// Local gap times move forward to the next valid minute and local folds run once
// at the earlier matching instant.
func NextScheduleInstant(spec model.ScheduleSpec, timezone string, after time.Time) (time.Time, error) {
	if err := ValidateSchedule(spec); err != nil {
		return time.Time{}, err
	}

	location, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: invalid timezone", ErrInvalidSchedule)
	}

	startDate, _ := time.ParseInLocation(time.DateOnly, spec.ActiveStart, location)
	var endDate time.Time
	if spec.ActiveEnd != "" {
		endDate, _ = time.ParseInLocation(time.DateOnly, spec.ActiveEnd, location)
	}

	if spec.Kind == model.ScheduleOneTime {
		local, _ := time.ParseInLocation("2006-01-02T15:04", spec.OneTimeAt, location)
		hour, minute := local.Hour(), local.Minute()
		candidate := resolveLocalMinute(local.Year(), local.Month(), local.Day(), hour, minute, location)
		if !candidate.After(after) || candidate.Before(startDate) || (!endDate.IsZero() && localDate(candidate, location).After(endDate)) {
			return time.Time{}, nil
		}

		return candidate.UTC(), nil
	}

	if spec.Kind == model.ScheduleInterval {
		duration := intervalDuration(spec)
		anchor := startDate
		if after.Before(anchor) {
			return anchor.UTC(), nil
		}

		steps := int64(after.Sub(anchor)/duration) + 1
		candidate := anchor.Add(time.Duration(steps) * duration)
		if !endDate.IsZero() && localDate(candidate, location).After(endDate) {
			return time.Time{}, nil
		}

		return candidate.UTC(), nil
	}

	date := localDate(after, location)
	if date.Before(startDate) {
		date = startDate
	}

	for dayOffset := 0; dayOffset <= 3700; dayOffset++ {
		current := date.AddDate(0, 0, dayOffset)
		if !endDate.IsZero() && current.After(endDate) {
			return time.Time{}, nil
		}

		if !dateMatches(spec, current) {
			continue
		}

		for _, value := range sortedTimes(spec.Times) {
			hour, minute, _ := parseClock(value)
			candidate := resolveLocalMinute(current.Year(), current.Month(), current.Day(), hour, minute, location)
			if candidate.After(after) {
				return candidate.UTC(), nil
			}
		}
	}

	return time.Time{}, fmt.Errorf("%w: search horizon exceeded", ErrInvalidSchedule)
}

func intervalDuration(spec model.ScheduleSpec) time.Duration {
	unit := time.Minute
	switch spec.IntervalUnit {
	case "hours":
		unit = time.Hour
	case "days":
		unit = 24 * time.Hour
	case "weeks":
		unit = 7 * 24 * time.Hour
	}

	return time.Duration(spec.IntervalValue) * unit
}

func dateMatches(spec model.ScheduleSpec, date time.Time) bool {
	switch spec.Kind {
	case model.ScheduleDaily:
		return true
	case model.ScheduleWeekly:
		return slices.Contains(spec.Weekdays, int(date.Weekday()))
	case model.ScheduleMonthly:
		lastDay := time.Date(date.Year(), date.Month()+1, 0, 0, 0, 0, 0, date.Location()).Day()
		return date.Day() == min(spec.DayOfMonth, lastDay)
	default:
		return false
	}
}

func sortedTimes(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)

	return result
}

func parseClock(value string) (int, int, error) {
	parts := strings.Split(value, ":")
	if len(parts) != 2 || len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, 0, fmt.Errorf("%w: time must be HH:MM", ErrInvalidSchedule)
	}

	hour, hourErr := strconv.Atoi(parts[0])
	minute, minuteErr := strconv.Atoi(parts[1])
	if hourErr != nil || minuteErr != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("%w: time must be HH:MM", ErrInvalidSchedule)
	}

	return hour, minute, nil
}

func localDate(value time.Time, location *time.Location) time.Time {
	local := value.In(location)

	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
}

func resolveLocalMinute(year int, month time.Month, day, hour, minute int, location *time.Location) time.Time {
	// Search absolute time to handle both DST gaps and folds deterministically.
	matching, nextValid := localMinuteCandidates(year, month, day, hour, minute, location)
	if !matching.IsZero() {
		return matching
	}

	return nextValid
}

func resolveExactLocalMinute(year int, month time.Month, day, hour, minute int, location *time.Location) (time.Time, bool) {
	matching, _ := localMinuteCandidates(year, month, day, hour, minute, location)

	return matching, !matching.IsZero()
}

func localMinuteCandidates(year int, month time.Month, day, hour, minute int, location *time.Location) (time.Time, time.Time) {
	nominal := time.Date(year, month, day, hour, minute, 0, 0, location)
	start := nominal.Add(-4 * time.Hour).UTC().Truncate(time.Minute)
	var nextValid time.Time
	targetMinute := hour*60 + minute

	for offset := 0; offset <= 8*60; offset++ {
		candidate := start.Add(time.Duration(offset) * time.Minute)
		local := candidate.In(location)
		if local.Year() != year || local.Month() != month || local.Day() != day {
			continue
		}

		wallMinute := local.Hour()*60 + local.Minute()
		if wallMinute == targetMinute {
			return candidate, nextValid
		}

		if wallMinute > targetMinute && (nextValid.IsZero() || candidate.Before(nextValid)) {
			nextValid = candidate
		}
	}

	return time.Time{}, nextValid
}
