package repository

import (
	"context"
	"fmt"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

type DashboardAnalyticsQuery struct {
	UserID string
	From   timestamp.Time
	To     timestamp.Time
}

type DashboardOutcomeRow struct {
	State               model.NotificationState   `db:"state"`
	StateChangedAt      timestamp.Time            `db:"state_changed_at"`
	ResponseRequirement model.ResponseRequirement `db:"response_requirement"`
	HadSnooze           bool                      `db:"had_snooze"`
	FirstAcceptedAt     *timestamp.Time           `db:"first_accepted_at"`
}

type DashboardAnalyticsResult struct {
	AutomationCounts   model.DashboardAutomationCounts
	NotificationCounts model.DashboardNotificationCounts
	AcceptedDeliveries int
	FailedDeliveries   int
	Outcomes           []DashboardOutcomeRow
}

func (r *anchorRepository) DashboardAnalytics(
	ctx context.Context,
	query DashboardAnalyticsQuery,
) (*DashboardAnalyticsResult, error) {
	result := &DashboardAnalyticsResult{}

	var automationCounts struct {
		Active int `db:"active"`
		Paused int `db:"paused"`
		Ended  int `db:"ended"`
	}
	if err := r.db.GetContext(ctx, &automationCounts, `SELECT
		COUNT(CASE WHEN r.state='active' AND r.next_due_at IS NOT NULL THEN 1 END) AS active,
		COUNT(CASE WHEN r.state='paused' THEN 1 END) AS paused,
		COUNT(CASE WHEN r.state='active' AND r.next_due_at IS NULL THEN 1 END) AS ended
		FROM notification_rules r
		JOIN automations a ON a.id=r.id AND a.user_id=r.user_id
		WHERE r.user_id=$1 AND r.feature_kind='automation'`, query.UserID); err != nil {
		return nil, fmt.Errorf("count dashboard automations: %w", err)
	}
	result.AutomationCounts.Active = automationCounts.Active
	result.AutomationCounts.Paused = automationCounts.Paused
	result.AutomationCounts.Ended = automationCounts.Ended

	responseExpression := notificationResponseRequirementExpression(r.db.DriverName())
	var notificationRows []struct {
		State string `db:"state"`
		Count int    `db:"count"`
	}
	if err := r.db.SelectContext(
		ctx,
		&notificationRows,
		r.db.Rebind(`SELECT state,COUNT(*) AS count FROM notifications
			WHERE user_id=? AND state IN ('queued','active','snoozed')
			GROUP BY state`),
		query.UserID,
	); err != nil {
		return nil, fmt.Errorf("count dashboard open notifications: %w", err)
	}
	for _, row := range notificationRows {
		switch model.NotificationState(row.State) {
		case model.NotificationActive:
			result.NotificationCounts.Open.Active = row.Count
		case model.NotificationSnoozed:
			result.NotificationCounts.Open.Snoozed = row.Count
		case model.NotificationQueued:
			result.NotificationCounts.Open.Queued = row.Count
		case model.NotificationSent,
			model.NotificationAcknowledged,
			model.NotificationCompleted,
			model.NotificationSkipped,
			model.NotificationMissed,
			model.NotificationSuppressed,
			model.NotificationDeliveryFailed,
			model.NotificationCanceled:
			continue
		}
	}
	result.NotificationCounts.Open.Total = result.NotificationCounts.Open.Active +
		result.NotificationCounts.Open.Snoozed + result.NotificationCounts.Open.Queued

	if err := r.db.GetContext(
		ctx,
		&result.NotificationCounts.AwaitingResponse,
		r.db.Rebind(`SELECT COUNT(*) FROM notifications WHERE user_id=? AND state='active'
			AND `+responseExpression+` IN ('acknowledge','complete')`),
		query.UserID,
	); err != nil {
		return nil, fmt.Errorf("count dashboard awaiting responses: %w", err)
	}

	var deliveryCounts struct {
		Accepted int `db:"accepted"`
		Failed   int `db:"failed"`
	}
	if err := r.db.GetContext(
		ctx,
		&deliveryCounts,
		r.db.Rebind(`SELECT
			COALESCE(SUM(CASE WHEN accepted_at IS NOT NULL AND accepted_at>=? AND accepted_at<? THEN 1 ELSE 0 END),0) AS accepted,
			COALESCE(SUM(CASE WHEN state='failed' AND accepted_at IS NULL AND updated_at>=? AND updated_at<? THEN 1 ELSE 0 END),0) AS failed
			FROM notification_deliveries WHERE user_id=?
			  AND ((accepted_at IS NOT NULL AND accepted_at>=? AND accepted_at<?)
			    OR (state='failed' AND accepted_at IS NULL AND updated_at>=? AND updated_at<?))`),
		query.From, query.To, query.From, query.To, query.UserID,
		query.From, query.To, query.From, query.To,
	); err != nil {
		return nil, fmt.Errorf("count dashboard delivery outcomes: %w", err)
	}
	result.AcceptedDeliveries = deliveryCounts.Accepted
	result.FailedDeliveries = deliveryCounts.Failed

	outcomeQuery := `SELECT n.state,n.state_changed_at,
		` + responseExpression + ` AS response_requirement,
		CASE WHEN EXISTS (
			SELECT 1 FROM notification_events se
			WHERE se.notification_id=n.id AND se.user_id=n.user_id
			  AND se.event_type='snoozed' AND se.occurred_at<=n.state_changed_at
		) THEN TRUE ELSE FALSE END AS had_snooze,
		(
			SELECT MIN(d.accepted_at) FROM notification_deliveries d
			WHERE d.notification_id=n.id AND d.user_id=n.user_id AND d.accepted_at IS NOT NULL
		) AS first_accepted_at
		FROM notifications n
		WHERE n.user_id=? AND n.state_changed_at>=? AND n.state_changed_at<?
		  AND ` + responseExpression + ` IN ('acknowledge','complete')
		  AND n.state IN ('acknowledged','completed','skipped','missed','delivery_failed')
		ORDER BY n.state_changed_at,n.id`
	if err := r.db.SelectContext(
		ctx,
		&result.Outcomes,
		r.db.Rebind(outcomeQuery),
		query.UserID,
		query.From,
		query.To,
	); err != nil {
		return nil, fmt.Errorf("list dashboard response outcomes: %w", err)
	}

	return result, nil
}
