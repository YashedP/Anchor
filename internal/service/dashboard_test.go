package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	dashboardTestUserID = "dashboard-user"
	dailyGranularity    = "day"
	weeklyGranularity   = "week"
)

func TestDashboardUsesAccountLocalCalendarBoundaries(t *testing.T) {
	t.Parallel()

	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, time.March, 9, 12, 0, 0, 0, location)
	summary := dashboardSummary(t, now, "America/New_York", service.DashboardPeriodSevenDays, nil)

	if summary.Period.StartDate != "2026-03-03" || summary.Period.EndDate != "2026-03-09" {
		t.Fatalf("period = %s/%s, want 2026-03-03/2026-03-09", summary.Period.StartDate, summary.Period.EndDate)
	}

	if summary.Period.BucketGranularity != dailyGranularity || len(summary.Response.Buckets) != 7 {
		t.Fatalf(
			"granularity/buckets = %s/%d, want day/7",
			summary.Period.BucketGranularity,
			len(summary.Response.Buckets),
		)
	}
}

func TestDashboardThirtyDayPeriodUsesCalendarWeeks(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC)
	summary := dashboardSummary(t, now, "UTC", service.DashboardPeriodThirtyDays, nil)

	if summary.Period.StartDate != "2026-06-27" ||
		summary.Period.EndDate != "2026-07-26" ||
		summary.Period.BucketGranularity != weeklyGranularity {
		t.Fatalf(
			"period = %s/%s/%s",
			summary.Period.StartDate,
			summary.Period.EndDate,
			summary.Period.BucketGranularity,
		)
	}

	if len(summary.Response.Buckets) != 5 {
		t.Fatalf("bucket count = %d, want 5 calendar-week intersections", len(summary.Response.Buckets))
	}

	for index := 1; index < len(summary.Response.Buckets); index++ {
		start, err := time.Parse(time.DateOnly, summary.Response.Buckets[index].StartDate)
		if err != nil {
			t.Fatalf("parse bucket %d: %v", index, err)
		}

		if start.Weekday() != time.Monday {
			t.Fatalf("bucket %d starts on %s, want Monday", index, start.Weekday())
		}
	}
}

func TestDashboardClassifiesOutcomesAndCalculatesMedianResolution(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC)
	acceptedAt := timestamp.From(now.Add(-40 * time.Minute))
	outcomes := []repository.DashboardOutcomeRow{
		{
			State:           model.NotificationCompleted,
			StateChangedAt:  timestamp.From(now.Add(-30 * time.Minute)),
			HadSnooze:       false,
			FirstAcceptedAt: &acceptedAt,
		},
		{
			State:           model.NotificationAcknowledged,
			StateChangedAt:  timestamp.From(now.Add(-20 * time.Minute)),
			HadSnooze:       true,
			FirstAcceptedAt: &acceptedAt,
		},
		{
			State:          model.NotificationMissed,
			StateChangedAt: timestamp.From(now.Add(-10 * time.Minute)),
		},
		{
			State:          model.NotificationDeliveryFailed,
			StateChangedAt: timestamp.From(now.Add(-5 * time.Minute)),
		},
	}

	summary := dashboardSummary(t, now, "UTC", service.DashboardPeriodSevenDays, outcomes)
	lastBucket := summary.Response.Buckets[len(summary.Response.Buckets)-1]

	if lastBucket.ResolvedWithoutSnooze != 1 ||
		lastBucket.ResolvedAfterSnooze != 1 ||
		lastBucket.Missed != 1 ||
		lastBucket.DeliveryFailed != 1 {
		t.Fatalf("last bucket = %#v", lastBucket)
	}

	if summary.Response.MedianResolutionSeconds == nil ||
		*summary.Response.MedianResolutionSeconds != 900 {
		t.Fatalf("median = %v, want 900 seconds", summary.Response.MedianResolutionSeconds)
	}

	if summary.Delivery.NotificationFailures != 1 {
		t.Fatalf("notification failures = %d, want 1", summary.Delivery.NotificationFailures)
	}
}

func dashboardSummary(
	t *testing.T,
	now time.Time,
	timezone, period string,
	outcomes []repository.DashboardOutcomeRow,
) *model.DashboardSummary {
	t.Helper()

	repo := &dashboardRepositoryStub{
		settings: &model.AnchorSettings{
			UserID:       dashboardTestUserID,
			HomeTimezone: timezone,
		},
		analytics: &repository.DashboardAnalyticsResult{Outcomes: outcomes},
	}
	anchor := service.NewAnchorService(repo, nil, fixedDashboardClock{now: now})

	summary, err := anchor.Dashboard(context.Background(), dashboardTestUserID, period)
	if err != nil {
		t.Fatalf("Dashboard() error = %v", err)
	}

	return summary
}

type dashboardRepositoryStub struct {
	repository.AnchorRepository
	repository.AnchorDeliveryRepository

	settings  *model.AnchorSettings
	analytics *repository.DashboardAnalyticsResult
}

func (r *dashboardRepositoryStub) Settings(
	_ context.Context,
	_ string,
) (*model.AnchorSettings, error) {
	return r.settings, nil
}

func (r *dashboardRepositoryStub) DashboardAnalytics(
	_ context.Context,
	_ repository.DashboardAnalyticsQuery,
) (*repository.DashboardAnalyticsResult, error) {
	return r.analytics, nil
}

type fixedDashboardClock struct {
	now time.Time
}

func (c fixedDashboardClock) Now() time.Time {
	return c.now
}
