package service

import (
	"errors"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
)

func TestNextScheduleInstantCalendarAndDSTBehavior(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		spec     model.ScheduleSpec
		timezone string
		after    string
		want     string
	}{
		{
			name: "monthly nonexistent day uses final day",
			spec: model.ScheduleSpec{
				Version: 1, Kind: model.ScheduleMonthly, ActiveStart: "2026-01-01",
				DayOfMonth: 31, Times: []string{"09:00"},
			},
			timezone: "America/New_York",
			after:    "2026-04-01T00:00:00Z",
			want:     "2026-04-30T13:00:00Z",
		},
		{
			name: "spring gap advances to next valid minute",
			spec: model.ScheduleSpec{
				Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-03-08",
				Times: []string{"02:30"},
			},
			timezone: "America/New_York",
			after:    "2026-03-08T00:00:00Z",
			want:     "2026-03-08T07:00:00Z",
		},
		{
			name: "fall fold chooses earlier matching instant once",
			spec: model.ScheduleSpec{
				Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-11-01",
				Times: []string{"01:30"},
			},
			timezone: "America/New_York",
			after:    "2026-11-01T00:00:00Z",
			want:     "2026-11-01T05:30:00Z",
		},
		{
			name: "weekly schedule with multiple sorted times",
			spec: model.ScheduleSpec{
				Version: 1, Kind: model.ScheduleWeekly, ActiveStart: "2026-07-01",
				Weekdays: []int{1, 3}, Times: []string{"17:00", "08:00"},
			},
			timezone: "UTC",
			after:    "2026-07-22T09:00:00Z",
			want:     "2026-07-22T17:00:00Z",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			after := mustParseTime(t, test.after)
			got, err := NextScheduleInstant(test.spec, test.timezone, after)
			if err != nil {
				t.Fatalf("NextScheduleInstant() error = %v", err)
			}
			if got.Format(time.RFC3339) != test.want {
				t.Fatalf("NextScheduleInstant() = %s, want %s", got.Format(time.RFC3339), test.want)
			}
		})
	}
}

func TestValidateScheduleRejectsUnsafeSpecifications(t *testing.T) {
	t.Parallel()

	tests := []model.ScheduleSpec{
		{Version: 2, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"09:00"}},
		{Version: 1, Kind: model.ScheduleDaily, ActiveStart: "bad", Times: []string{"09:00"}},
		{Version: 1, Kind: model.ScheduleInterval, ActiveStart: "2026-01-01", IntervalValue: 0, IntervalUnit: "minutes"},
		{Version: 1, Kind: model.ScheduleWeekly, ActiveStart: "2026-01-01", Weekdays: []int{8}, Times: []string{"09:00"}},
		{Version: 1, Kind: model.ScheduleKind("selected_weekdays"), ActiveStart: "2026-01-01", Weekdays: []int{1}, Times: []string{"09:00"}},
		{Version: 1, Kind: model.ScheduleDaily, ActiveStart: "2026-01-01", Times: []string{"25:00"}},
	}

	for _, spec := range tests {
		if err := ValidateSchedule(spec); !errors.Is(err, ErrInvalidSchedule) {
			t.Fatalf("ValidateSchedule(%+v) error = %v, want ErrInvalidSchedule", spec, err)
		}
	}
}

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse test timestamp: %v", err)
	}

	return parsed
}
