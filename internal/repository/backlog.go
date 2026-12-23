package repository

import (
	"context"
	"fmt"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

// The queues Backlog looks at. They are metric labels, so the list is fixed.
const (
	QueueRulesDue                = "rules_due"
	QueueRulesWithoutIntegration = "rules_without_integration"
	QueuePromptsDue              = "prompts_due"
	QueuePromptsBehindDelivery   = "prompts_behind_delivery"
	QueueDeliveriesDue           = "deliveries_due"
	QueueDeliveriesHeld          = "deliveries_held"
	QueueDeliveriesRetrying      = "deliveries_retrying"
	QueueReceiptsActive          = "receipts_active"
	QueueReceiptsToCancel        = "receipts_to_cancel"
)

// BacklogQueues are all of them, so that an empty one is reported as empty.
func BacklogQueues() []string {
	return []string{
		QueueRulesDue, QueueRulesWithoutIntegration, QueuePromptsDue, QueuePromptsBehindDelivery, QueueDeliveriesDue,
		QueueDeliveriesHeld, QueueDeliveriesRetrying, QueueReceiptsActive, QueueReceiptsToCancel,
	}
}

// QueueBacklog is what waits in one queue. An empty queue has no row.
type QueueBacklog struct {
	Queue   string          `db:"queue"`
	Waiting int64           `db:"waiting"`
	Oldest  *timestamp.Time `db:"oldest"`
}

// Backlog counts what waits, in one statement that only reads. It has the same
// conditions as the loops' own queries, and shows what those leave out: rules of
// owners without an integration, and prompts behind an open delivery.
func (r *anchorRepository) Backlog(ctx context.Context, now timestamp.Time) ([]QueueBacklog, error) {
	var queues []QueueBacklog

	err := r.db.SelectContext(ctx, &queues, `SELECT queue,COUNT(*) AS waiting,MIN(since) AS oldest FROM (
		SELECT CASE WHEN EXISTS (SELECT 1 FROM delivery_integrations i WHERE i.user_id=r.user_id
				AND i.provider='pushover' AND i.is_default=TRUE AND i.disabled_at IS NULL)
			THEN 'rules_due' ELSE 'rules_without_integration' END AS queue,r.next_due_at AS since
		FROM notification_rules r WHERE r.state=$1 AND r.next_due_at IS NOT NULL AND r.next_due_at <= $2
		UNION ALL
		SELECT CASE WHEN EXISTS (SELECT 1 FROM notification_deliveries d WHERE d.notification_id=n.id
				AND (d.state IN ($3,$4) OR (d.state=$5 AND d.provider_receipt IS NOT NULL
					AND (d.expires_at IS NULL OR d.expires_at > $2))))
			THEN 'prompts_behind_delivery' ELSE 'prompts_due' END AS queue,
			CASE WHEN n.state=$6 THEN n.snoozed_until ELSE n.next_prompt_at END AS since
		FROM notifications n WHERE (n.state IN ($7,$8) AND n.next_prompt_at IS NOT NULL AND n.next_prompt_at <= $2)
			OR (n.state=$6 AND n.snoozed_until IS NOT NULL AND n.snoozed_until <= $2)
		UNION ALL
		SELECT CASE WHEN i.id IS NULL OR i.connection_health=$9 THEN 'deliveries_held'
				WHEN d.next_attempt_at <= $2 THEN 'deliveries_due' ELSE 'deliveries_retrying' END AS queue,d.created_at AS since
		FROM notification_deliveries d
		LEFT JOIN delivery_integrations i ON i.user_id=d.user_id AND i.provider='pushover'
			AND i.is_default=TRUE AND i.disabled_at IS NULL
		WHERE d.state=$3 OR (d.state=$4 AND d.lease_expires_at <= $2)
		UNION ALL
		SELECT 'receipts_active' AS queue,accepted_at AS since FROM notification_deliveries
		WHERE state=$5 AND provider_receipt IS NOT NULL AND acknowledged_at IS NULL
			AND (expires_at IS NULL OR expires_at > $2)
		UNION ALL
		SELECT 'receipts_to_cancel' AS queue,canceled_at AS since FROM notification_deliveries
		WHERE state=$10 AND provider_receipt IS NOT NULL
	) waiting_work GROUP BY queue`,
		model.AutomationStateActive, now, model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryAccepted,
		model.NotificationSnoozed, model.NotificationQueued, model.NotificationActive, model.ConnectionUnhealthy, model.DeliveryCanceled)
	if err != nil {
		return nil, fmt.Errorf("count waiting work: %w", err)
	}

	return queues, nil
}
