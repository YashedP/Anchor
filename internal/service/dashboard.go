package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/repository"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const (
	DashboardPeriodSevenDays   = "7d"
	DashboardPeriodThirtyDays  = "30d"
	dashboardDailyGranularity  = "day"
	dashboardWeeklyGranularity = "week"
	medianPairSize             = 2
)

type dashboardBucketRange struct {
	Start time.Time
	End   time.Time
}

func (s *AnchorService) Dashboard(
	ctx context.Context,
	userID, period string,
) (*model.DashboardSummary, error) {
	startedAt := time.Now()

	settings, err := s.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}

	location, err := time.LoadLocation(settings.HomeTimezone)
	if err != nil {
		return nil, fmt.Errorf("load dashboard timezone: %w", err)
	}

	now := s.clock.Now().In(location)
	start, end, granularity, bucketRanges := dashboardPeriodRange(now, period)

	result, err := s.repo.DashboardAnalytics(ctx, repository.DashboardAnalyticsQuery{
		UserID: userID,
		From:   timestamp.From(start.UTC()),
		To:     timestamp.From(end.UTC()),
	})
	if err != nil {
		return nil, fmt.Errorf("load dashboard analytics: %w", err)
	}

	buckets := make([]model.DashboardResponseOutcomeBucket, len(bucketRanges))
	for index, bucketRange := range bucketRanges {
		buckets[index].StartDate = bucketRange.Start.Format(time.DateOnly)
		buckets[index].EndDate = bucketRange.End.AddDate(0, 0, -1).Format(time.DateOnly)
	}

	var resolutionDurations []int64

	notificationFailures := 0

	for _, outcome := range result.Outcomes {
		localOccurredAt := outcome.StateChangedAt.In(location)
		bucketIndex := dashboardBucketIndex(bucketRanges, localOccurredAt)

		if bucketIndex < 0 {
			continue
		}

		bucket := &buckets[bucketIndex]

		switch outcome.State {
		case model.NotificationAcknowledged, model.NotificationCompleted, model.NotificationSkipped:
			if outcome.HadSnooze {
				bucket.ResolvedAfterSnooze++
			} else {
				bucket.ResolvedWithoutSnooze++
			}

			if outcome.FirstAcceptedAt != nil && outcome.StateChangedAt.After(outcome.FirstAcceptedAt.Time) {
				resolutionDurations = append(
					resolutionDurations,
					int64(outcome.StateChangedAt.Sub(outcome.FirstAcceptedAt.Time).Seconds()),
				)
			}
		case model.NotificationMissed:
			bucket.Missed++
		case model.NotificationDeliveryFailed:
			bucket.DeliveryFailed++
			notificationFailures++
		case model.NotificationQueued,
			model.NotificationActive,
			model.NotificationSnoozed,
			model.NotificationSent,
			model.NotificationSuppressed,
			model.NotificationCanceled:
			continue
		}
	}

	summary := &model.DashboardSummary{
		Period: model.DashboardPeriod{
			Preset:            period,
			Timezone:          settings.HomeTimezone,
			StartDate:         start.Format(time.DateOnly),
			EndDate:           end.AddDate(0, 0, -1).Format(time.DateOnly),
			BucketGranularity: granularity,
		},
		Automations:   result.AutomationCounts,
		Notifications: result.NotificationCounts,
		Delivery: model.DashboardDeliveryCounts{
			Accepted:             result.AcceptedDeliveries,
			Failed:               result.FailedDeliveries,
			Finalized:            result.AcceptedDeliveries + result.FailedDeliveries,
			NotificationFailures: notificationFailures,
		},
		Response: model.DashboardResponseOutcomes{
			MedianResolutionSeconds: medianDurationSeconds(resolutionDurations),
			Buckets:                 buckets,
		},
	}
	slog.DebugContext(ctx, "Anchor Dashboard analytics loaded",
		"period", period,
		"bucket_count", len(buckets),
		"open_notification_count", summary.Notifications.Open.Total,
		"duration_ms", time.Since(startedAt).Milliseconds())

	return summary, nil
}

func dashboardPeriodRange(
	now time.Time,
	period string,
) (time.Time, time.Time, string, []dashboardBucketRange) {
	days := 7
	granularity := dashboardDailyGranularity

	if period == DashboardPeriodThirtyDays {
		days = 30
		granularity = dashboardWeeklyGranularity
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	start := today.AddDate(0, 0, -(days - 1))
	end := today.AddDate(0, 0, 1)

	if granularity == dashboardDailyGranularity {
		buckets := make([]dashboardBucketRange, 0, days)
		for cursor := start; cursor.Before(end); cursor = cursor.AddDate(0, 0, 1) {
			buckets = append(buckets, dashboardBucketRange{
				Start: cursor,
				End:   cursor.AddDate(0, 0, 1),
			})
		}

		return start, end, granularity, buckets
	}

	var buckets []dashboardBucketRange

	for cursor := start; cursor.Before(end); {
		next := cursor.AddDate(0, 0, 1)
		for next.Before(end) && next.Weekday() != time.Monday {
			next = next.AddDate(0, 0, 1)
		}

		buckets = append(buckets, dashboardBucketRange{Start: cursor, End: next})
		cursor = next
	}

	return start, end, granularity, buckets
}

func dashboardBucketIndex(buckets []dashboardBucketRange, value time.Time) int {
	for index, bucket := range buckets {
		if !value.Before(bucket.Start) && value.Before(bucket.End) {
			return index
		}
	}

	return -1
}

func medianDurationSeconds(values []int64) *int64 {
	if len(values) == 0 {
		return nil
	}

	slices.Sort(values)
	middle := len(values) / medianPairSize
	value := values[middle]

	if len(values)%medianPairSize == 0 {
		value = (values[middle-1] + values[middle]) / medianPairSize
	}

	return &value
}
