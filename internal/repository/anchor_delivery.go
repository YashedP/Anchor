package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jmoiron/sqlx"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

const deliveryColumns = `id, public_id, notification_id, user_id, integration_id, cycle, provider,
	provider_options, provider_state, state, lease_owner, lease_expires_at, next_attempt_at,
	provider_request_id, provider_receipt, callback_credential_hash, accepted_at,
	expires_at, acknowledged_at, canceled_at, created_at, updated_at`

const joinedDeliveryColumns = `d.id, d.public_id, d.notification_id, d.user_id, d.integration_id, d.cycle, d.provider,
	d.provider_options, d.provider_state, d.state, d.lease_owner, d.lease_expires_at, d.next_attempt_at,
	d.provider_request_id, d.provider_receipt, d.callback_credential_hash, d.accepted_at,
	d.expires_at, d.acknowledged_at, d.canceled_at, d.created_at, d.updated_at`

const attemptColumns = `id, delivery_id, user_id, attempt_number, started_at,
	finished_at, outcome, http_status, provider_request_id, safe_error_code`

// WorkOrder selects which due work a worker takes first.
type WorkOrder int

const (
	// MostUrgentFirst takes Emergency, then Important, then Routine work, oldest
	// first within each urgency.
	MostUrgentFirst WorkOrder = iota
	// OldestFirst ignores urgency.
	OldestFirst
)

// sqlPrefix returns the leading ORDER BY term for a trusted urgency column.
func (o WorkOrder) sqlPrefix(urgencyColumn string) string {
	if o == OldestFirst {
		return ""
	}

	return "CASE " + urgencyColumn +
		" WHEN '" + string(model.UrgencyEmergency) + "' THEN 0" +
		" WHEN '" + string(model.UrgencyImportant) + "' THEN 1 ELSE 2 END,"
}

// AnchorDeliveryRepository owns durable provider work, attempts, and capability tokens.
// consumeriface:ignore
type AnchorDeliveryRepository interface {
	QueueDeliveryAndAdvancePrompt(
		ctx context.Context,
		delivery *model.NotificationDelivery,
		expectedPromptCount int,
		urgency model.Urgency,
		nextPromptAt, updatedAt timestamp.Time,
	) (*model.Notification, error)
	QueueSnoozedDelivery(
		ctx context.Context,
		delivery *model.NotificationDelivery,
		expectedPromptCount int,
		nextPromptAt, updatedAt timestamp.Time,
	) (*model.Notification, error)
	QueueCompletionGraceDelivery(
		ctx context.Context,
		delivery *model.NotificationDelivery,
		expectedPromptCount int,
		nextPromptAt, updatedAt timestamp.Time,
	) (*model.Notification, error)
	QueueCalendarDelivery(
		ctx context.Context,
		delivery *model.NotificationDelivery,
		expectedPromptCount int,
		expectedStep int,
		urgency model.Urgency,
		state model.CalendarScheduleState,
		nextPromptAt *timestamp.Time,
		updatedAt timestamp.Time,
	) (*model.Notification, error)
	AdvanceCalendarWithoutDelivery(ctx context.Context, userID, notificationID string, expectedStep int, state model.CalendarScheduleState, nextPromptAt *timestamp.Time, updatedAt timestamp.Time) error
	Delivery(ctx context.Context, deliveryID string) (*model.NotificationDelivery, error)
	DeliveryByPublicID(ctx context.Context, publicID string) (*model.NotificationDelivery, error)
	ClaimDelivery(ctx context.Context, workerID string, order WorkOrder, now, leaseUntil timestamp.Time) (*model.NotificationDelivery, error)
	RecordAttempt(ctx context.Context, attempt *model.NotificationDeliveryAttempt) error
	AcceptDelivery(
		ctx context.Context,
		deliveryID, userID, notificationID string,
		requestID, receipt *string,
		acceptedAt timestamp.Time,
		expiresAt, nextPromptAt *timestamp.Time,
	) error
	AcceptInformDelivery(
		ctx context.Context,
		deliveryID, userID, notificationID string,
		requestID, receipt *string,
		acceptedAt timestamp.Time,
		expiresAt *timestamp.Time,
	) (*model.Notification, error)
	AcceptedDelivery(ctx context.Context, userID, notificationID string) (*model.NotificationDelivery, error)
	SettleAcceptedInform(ctx context.Context, accepted *model.NotificationDelivery, at timestamp.Time) (*model.Notification, error)
	RetryDelivery(
		ctx context.Context,
		deliveryID string,
		nextAttemptAt, updatedAt timestamp.Time,
		providerState model.ProviderState,
	) error
	FailDelivery(
		ctx context.Context,
		deliveryID string,
		updatedAt timestamp.Time,
		providerState model.ProviderState,
	) error
	CancelNotificationDeliveries(ctx context.Context, userID, notificationID string, canceledAt timestamp.Time) ([]string, error)
	ExpiredReceipts(ctx context.Context, now timestamp.Time, limit int) ([]*model.NotificationDelivery, error)
	ActiveReceipts(ctx context.Context, now timestamp.Time, limit int) ([]*model.NotificationDelivery, error)
	CanceledReceipts(ctx context.Context, limit int) ([]*model.NotificationDelivery, error)
	MarkProviderCanceled(ctx context.Context, deliveryID string, updatedAt timestamp.Time) error
	AutomationActiveReceipts(ctx context.Context, userID, automationID string) ([]*model.NotificationDelivery, error)
	RuleActiveReceipts(ctx context.Context, userID, ruleID string) ([]*model.NotificationDelivery, error)
	UserActiveReceipts(ctx context.Context, userID string) ([]*model.NotificationDelivery, error)
	MarkReceiptAcknowledged(ctx context.Context, deliveryID string, acknowledgedAt timestamp.Time) error
	MarkReceiptExpired(ctx context.Context, deliveryID string, expiredAt timestamp.Time) error
	CreateResponseToken(ctx context.Context, token *model.NotificationResponseToken) error
	ResponseTokens(ctx context.Context, publicNotificationID string) ([]*model.NotificationResponseToken, error)
	RevokeResponseTokens(ctx context.Context, userID, notificationID string, revokedAt timestamp.Time) error
	Backlog(ctx context.Context, now timestamp.Time) ([]QueueBacklog, error)
	DeliveryAttempts(ctx context.Context, userID, notificationID string) ([]*model.NotificationDeliveryAttempt, error)
	DeliveryAttemptCount(ctx context.Context, deliveryID string) (int, error)
}

func (r *anchorRepository) QueueCalendarDelivery(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	expectedPromptCount int,
	expectedStep int,
	urgency model.Urgency,
	state model.CalendarScheduleState,
	nextPromptAt *timestamp.Time,
	updatedAt timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin calendar delivery queue: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	notification := &model.Notification{}
	err = tx.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,current_urgency=$2,prompt_count=prompt_count+1,next_prompt_at=$3,
		snoozed_until=NULL,schedule_state=$4,state_changed_at=$5,updated_at=$5
		WHERE id=$6 AND user_id=$7 AND state IN ($8,$9,$10) AND prompt_count=$11
		AND `+calendarNextStepPredicate(r.db.DriverName())+`=$12
		RETURNING `+notificationColumns,
		model.NotificationActive, urgency, nextPromptAt, state, updatedAt,
		delivery.NotificationID, delivery.UserID, model.NotificationQueued, model.NotificationActive,
		model.NotificationSnoozed, expectedPromptCount, expectedStep)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotificationConflict
	}
	if err != nil {
		return nil, fmt.Errorf("advance calendar step: %w", err)
	}
	if err := allocateDeliveryCycle(ctx, tx, delivery); err != nil {
		return nil, err
	}
	if err := insertNotificationDelivery(ctx, tx, delivery); err != nil {
		return nil, err
	}
	if err := insertNotificationEvent(ctx, tx, delivery.NotificationID, delivery.UserID,
		"prompted", "system", updatedAt, &model.NotificationEventDetails{
			Version:    model.AnchorDocumentVersion,
			Attributes: map[string]any{"delivery_cycle": delivery.Cycle, "calendar_step": expectedStep, "urgency": urgency},
		}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit calendar delivery queue: %w", err)
	}
	notification.HydrateDocuments()
	return notification, nil
}

func (r *anchorRepository) AdvanceCalendarWithoutDelivery(
	ctx context.Context,
	userID, notificationID string,
	expectedStep int,
	state model.CalendarScheduleState,
	nextPromptAt *timestamp.Time,
	updatedAt timestamp.Time,
) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notifications SET schedule_state=$1,next_prompt_at=$2,updated_at=$3
		WHERE id=$4 AND user_id=$5 AND `+calendarNextStepPredicate(r.db.DriverName())+`=$6`,
		state, nextPromptAt, updatedAt, notificationID, userID, expectedStep)
	if err != nil {
		return fmt.Errorf("advance calendar steps without delivery: %w", err)
	}
	return requireAffectedRows(result, ErrNotificationConflict)
}

func calendarNextStepPredicate(driver string) string {
	if driver == postgresDriverName {
		return "CAST(COALESCE(schedule_state ->> 'next_step','-1') AS INTEGER)"
	}
	return "CAST(COALESCE(json_extract(schedule_state, '$.next_step'),-1) AS INTEGER)"
}

func (r *anchorRepository) Delivery(ctx context.Context, deliveryID string) (*model.NotificationDelivery, error) {
	delivery := &model.NotificationDelivery{}
	err := r.db.GetContext(ctx, delivery, `SELECT `+deliveryColumns+` FROM notification_deliveries WHERE id=$1`, deliveryID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationNotFound
	case err != nil:
		return nil, fmt.Errorf("get notification delivery: %w", err)
	}
	delivery.HydrateDocuments()

	return delivery, nil
}

func (r *anchorRepository) DeliveryByPublicID(ctx context.Context, publicID string) (*model.NotificationDelivery, error) {
	delivery := &model.NotificationDelivery{}
	err := r.db.GetContext(ctx, delivery, `SELECT `+deliveryColumns+` FROM notification_deliveries WHERE public_id=$1`, publicID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationNotFound
	case err != nil:
		return nil, fmt.Errorf("get notification delivery by public id: %w", err)
	}
	delivery.HydrateDocuments()

	return delivery, nil
}

func (r *anchorRepository) QueueDeliveryAndAdvancePrompt(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	expectedPromptCount int,
	urgency model.Urgency,
	nextPromptAt, updatedAt timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin delivery queue and prompt advance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	notification := &model.Notification{}
	err = tx.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,current_urgency=$2,prompt_count=prompt_count+1,
			next_prompt_at=$3,snoozed_until=NULL,state_changed_at=$4,updated_at=$4
		WHERE id=$5 AND user_id=$6 AND state IN ($7,$8,$9) AND prompt_count=$10
		RETURNING `+notificationColumns,
		model.NotificationActive, urgency, nextPromptAt, updatedAt,
		delivery.NotificationID, delivery.UserID,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed,
		expectedPromptCount,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("advance notification prompt for delivery: %w", err)
	}

	if err := allocateDeliveryCycle(ctx, tx, delivery); err != nil {
		return nil, err
	}
	if err := insertNotificationDelivery(ctx, tx, delivery); err != nil {
		return nil, err
	}

	if err := insertNotificationEvent(
		ctx,
		tx,
		delivery.NotificationID,
		delivery.UserID,
		"prompted",
		"system",
		updatedAt,
		&model.NotificationEventDetails{
			Version: model.AnchorDocumentVersion,
			Attributes: map[string]any{
				"delivery_cycle":      delivery.Cycle,
				"escalation_position": expectedPromptCount + 1,
				"snooze_replay":       false,
				"urgency":             urgency,
			},
		},
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit delivery queue and prompt advance: %w", err)
	}
	notification.HydrateDocuments()

	return notification, nil
}

func (r *anchorRepository) QueueSnoozedDelivery(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	expectedPromptCount int,
	nextPromptAt, updatedAt timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin snoozed delivery queue: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	notification := &model.Notification{}
	err = tx.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,next_prompt_at=$2,snoozed_until=NULL,state_changed_at=$3,updated_at=$3
		WHERE id=$4 AND user_id=$5 AND state=$6 AND prompt_count=$7
		RETURNING `+notificationColumns,
		model.NotificationActive, nextPromptAt, updatedAt,
		delivery.NotificationID, delivery.UserID, model.NotificationSnoozed, expectedPromptCount,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("activate snoozed notification for replay: %w", err)
	}

	if err := allocateDeliveryCycle(ctx, tx, delivery); err != nil {
		return nil, err
	}
	if err := insertNotificationDelivery(ctx, tx, delivery); err != nil {
		return nil, err
	}

	if err := insertNotificationEvent(
		ctx,
		tx,
		delivery.NotificationID,
		delivery.UserID,
		"prompted",
		"system",
		updatedAt,
		&model.NotificationEventDetails{
			Version: model.AnchorDocumentVersion,
			Attributes: map[string]any{
				"delivery_cycle":      delivery.Cycle,
				"escalation_position": expectedPromptCount,
				"snooze_replay":       true,
				"urgency":             notification.CurrentUrgency,
			},
		},
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit snoozed delivery queue: %w", err)
	}
	notification.HydrateDocuments()

	return notification, nil
}

func (r *anchorRepository) QueueCompletionGraceDelivery(
	ctx context.Context,
	delivery *model.NotificationDelivery,
	expectedPromptCount int,
	nextPromptAt, updatedAt timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin completion grace delivery queue: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	notification := &model.Notification{}
	err = tx.GetContext(ctx, notification, `UPDATE notifications
		SET next_prompt_at=$1,updated_at=$2
		WHERE id=$3 AND user_id=$4 AND state=$5
			AND prompt_count=$6 AND next_prompt_at IS NOT NULL AND next_prompt_at <= $2
		RETURNING `+notificationColumns,
		nextPromptAt, updatedAt,
		delivery.NotificationID, delivery.UserID,
		model.NotificationActive, expectedPromptCount,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("queue completion grace delivery: %w", err)
	}

	if err := allocateDeliveryCycle(ctx, tx, delivery); err != nil {
		return nil, err
	}
	if err := insertNotificationDelivery(ctx, tx, delivery); err != nil {
		return nil, err
	}

	if err := insertNotificationEvent(
		ctx,
		tx,
		delivery.NotificationID,
		delivery.UserID,
		"prompted",
		"system",
		updatedAt,
		&model.NotificationEventDetails{
			Version: model.AnchorDocumentVersion,
			Attributes: map[string]any{
				"completion_grace_replay": true,
				"delivery_cycle":          delivery.Cycle,
				"escalation_position":     expectedPromptCount,
				"snooze_replay":           false,
				"urgency":                 notification.CurrentUrgency,
			},
		},
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit completion grace delivery queue: %w", err)
	}
	notification.HydrateDocuments()

	return notification, nil
}

func allocateDeliveryCycle(
	ctx context.Context,
	tx *sqlx.Tx,
	delivery *model.NotificationDelivery,
) error {
	if err := tx.GetContext(
		ctx,
		&delivery.Cycle,
		`SELECT COALESCE(MAX(cycle),0)+1 FROM notification_deliveries WHERE notification_id=$1`,
		delivery.NotificationID,
	); err != nil {
		return fmt.Errorf("allocate notification delivery cycle: %w", err)
	}
	delivery.PrepareDocuments()

	return nil
}

func insertNotificationDelivery(
	ctx context.Context,
	tx *sqlx.Tx,
	delivery *model.NotificationDelivery,
) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO notification_deliveries (`+deliveryColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)
		`,
		delivery.ID, delivery.PublicID, delivery.NotificationID, delivery.UserID, delivery.IntegrationID,
		delivery.Cycle, delivery.Provider, delivery.ProviderOptions, delivery.ProviderState, delivery.State, delivery.LeaseOwner,
		delivery.LeaseExpiresAt, delivery.NextAttemptAt, delivery.ProviderRequestID,
		delivery.ProviderReceipt, delivery.CallbackCredentialHash, delivery.AcceptedAt,
		delivery.ExpiresAt, delivery.AcknowledgedAt, delivery.CanceledAt, delivery.CreatedAt,
		delivery.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("create notification delivery: %w", err)
	}

	return nil
}

func (r *anchorRepository) ClaimDelivery(ctx context.Context, workerID string, order WorkOrder, now, leaseUntil timestamp.Time) (*model.NotificationDelivery, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin delivery claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var candidate struct {
		ID         string  `db:"id"`
		State      string  `db:"state"`
		LeaseOwner *string `db:"lease_owner"`
	}
	err = tx.GetContext(ctx, &candidate, `SELECT d.id,d.state,d.lease_owner FROM notification_deliveries d
		INNER JOIN notifications n ON n.id=d.notification_id
		WHERE d.state IN ($1,$2) AND d.next_attempt_at <= $3
		  AND (d.lease_expires_at IS NULL OR d.lease_expires_at <= $3)
		ORDER BY `+order.sqlPrefix("n.current_urgency")+`d.next_attempt_at,n.created_at,n.id,d.id LIMIT 1`,
		model.DeliveryQueued, model.DeliveryClaimed, now)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotificationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select delivery claim: %w", err)
	}

	delivery := &model.NotificationDelivery{}
	err = tx.GetContext(ctx, delivery, `UPDATE notification_deliveries
		SET state=$1,lease_owner=$2,lease_expires_at=$3,updated_at=$4
		WHERE id=$5 AND (lease_expires_at IS NULL OR lease_expires_at <= $4)
		RETURNING `+deliveryColumns,
		model.DeliveryClaimed, workerID, leaseUntil, now, candidate.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotificationConflict
	}
	if err != nil {
		return nil, fmt.Errorf("claim delivery: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit delivery claim: %w", err)
	}
	if candidate.State == string(model.DeliveryClaimed) {
		// The earlier send may have reached the phone, so this one can repeat it.
		trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("anchor.delivery.lease_recovered", true))
		slog.WarnContext(ctx, "Anchor delivery lease recovered",
			"notification_id", delivery.NotificationID, "delivery_id", candidate.ID, "cycle", delivery.Cycle,
			"user_id", delivery.UserID, "previous_worker_present", candidate.LeaseOwner != nil)
		decision.Record(ctx, decision.New(decision.RequestRepeated, "lease_recovered",
			decision.ID("notification_id", delivery.NotificationID), decision.ID("delivery_id", delivery.ID),
			decision.ID("user_id", delivery.UserID), decision.Int("cycle", delivery.Cycle)).LoggedElsewhere())
	}
	delivery.HydrateDocuments()

	return delivery, nil
}

func (r *anchorRepository) RecordAttempt(ctx context.Context, attempt *model.NotificationDeliveryAttempt) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO notification_delivery_attempts (`+attemptColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		attempt.ID, attempt.DeliveryID, attempt.UserID, attempt.AttemptNumber, attempt.StartedAt,
		attempt.FinishedAt, attempt.Outcome, attempt.HTTPStatus, attempt.ProviderRequestID,
		attempt.SafeErrorCode)
	if err != nil {
		return fmt.Errorf("record delivery attempt: %w", err)
	}
	return nil
}

func (r *anchorRepository) AcceptDelivery(
	ctx context.Context,
	deliveryID, userID, notificationID string,
	requestID, receipt *string,
	acceptedAt timestamp.Time,
	expiresAt, nextPromptAt *timestamp.Time,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin notification delivery acceptance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := acceptClaimedDelivery(ctx, tx, deliveryID, requestID, receipt, acceptedAt, expiresAt); err != nil {
		return err
	}
	if nextPromptAt != nil {
		result, err := tx.ExecContext(ctx, `UPDATE notifications SET next_prompt_at=$1,updated_at=$2
			WHERE id=$3 AND user_id=$4 AND state=$5`,
			nextPromptAt, acceptedAt, notificationID, userID, model.NotificationActive)
		if err != nil {
			return fmt.Errorf("rebase notification prompt after provider acceptance: %w", err)
		}
		if err := requireAffectedRows(result, ErrNotificationConflict); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit notification delivery acceptance: %w", err)
	}

	return nil
}

// AcceptInformDelivery saves that Pushover took an inform notification and ends the
// notification as sent, in one transaction: an accepted one is never left open. A
// notification that something else ended first is returned as it is, Unchanged.
func (r *anchorRepository) AcceptInformDelivery(
	ctx context.Context,
	deliveryID, userID, notificationID string,
	requestID, receipt *string,
	acceptedAt timestamp.Time,
	expiresAt *timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin inform delivery acceptance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := acceptClaimedDelivery(ctx, tx, deliveryID, requestID, receipt, acceptedAt, expiresAt); err != nil {
		return nil, err
	}
	notification, err := markInformSent(ctx, tx, userID, notificationID, acceptedAt)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit inform delivery acceptance: %w", err)
	}

	return notification, nil
}

// AcceptedDelivery returns the notification's latest delivery that Pushover took. A
// saved attempt says so too: it is written before the delivery's own row is.
func (r *anchorRepository) AcceptedDelivery(ctx context.Context, userID, notificationID string) (*model.NotificationDelivery, error) {
	delivery := &model.NotificationDelivery{}
	err := r.db.GetContext(ctx, delivery, `SELECT `+joinedDeliveryColumns+` FROM notification_deliveries d
		WHERE d.user_id=$1 AND d.notification_id=$2 AND (d.accepted_at IS NOT NULL OR EXISTS (
			SELECT 1 FROM notification_delivery_attempts a WHERE a.delivery_id=d.id AND a.outcome=$3))
		ORDER BY d.cycle DESC LIMIT 1`, userID, notificationID, model.DeliveryAttemptAccepted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationNotFound
	case err != nil:
		return nil, fmt.Errorf("get accepted notification delivery: %w", err)
	}
	delivery.HydrateDocuments()

	return delivery, nil
}

// SettleAcceptedInform finishes what was cut off after Pushover took an inform
// notification: the delivery is accepted, any other that waits is canceled, and the
// notification ends as sent, in one transaction. Nothing is sent.
func (r *anchorRepository) SettleAcceptedInform(
	ctx context.Context,
	accepted *model.NotificationDelivery,
	at timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin accepted inform settlement: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,
		accepted_at=COALESCE(accepted_at,(SELECT finished_at FROM notification_delivery_attempts
			WHERE delivery_id=$2 AND outcome=$3 ORDER BY attempt_number LIMIT 1),$4),
		provider_request_id=COALESCE(provider_request_id,(SELECT provider_request_id FROM notification_delivery_attempts
			WHERE delivery_id=$2 AND outcome=$3 ORDER BY attempt_number LIMIT 1)),
		lease_owner=NULL,lease_expires_at=NULL,updated_at=$4
		WHERE id=$2 AND state IN ($5,$6)`,
		model.DeliveryAccepted, accepted.ID, model.DeliveryAttemptAccepted, at, model.DeliveryQueued, model.DeliveryClaimed); err != nil {
		return nil, fmt.Errorf("settle accepted delivery: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,canceled_at=$2,
		lease_owner=NULL,lease_expires_at=NULL,updated_at=$2
		WHERE notification_id=$3 AND id<>$4 AND state IN ($5,$6)`,
		model.DeliveryCanceled, at, accepted.NotificationID, accepted.ID, model.DeliveryQueued, model.DeliveryClaimed); err != nil {
		return nil, fmt.Errorf("cancel repeated inform deliveries: %w", err)
	}
	notification, err := markInformSent(ctx, tx, accepted.UserID, accepted.NotificationID, at)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit accepted inform settlement: %w", err)
	}

	return notification, nil
}

func acceptClaimedDelivery(
	ctx context.Context,
	tx *sqlx.Tx,
	deliveryID string,
	requestID, receipt *string,
	acceptedAt timestamp.Time,
	expiresAt *timestamp.Time,
) error {
	result, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,
		provider_request_id=$2,provider_receipt=$3,accepted_at=$4,expires_at=$5,
		lease_owner=NULL,lease_expires_at=NULL,updated_at=$4 WHERE id=$6 AND state=$7`,
		model.DeliveryAccepted, requestID, receipt, acceptedAt, expiresAt, deliveryID, model.DeliveryClaimed)
	if err != nil {
		return fmt.Errorf("accept notification delivery: %w", err)
	}

	return requireAffectedRows(result, ErrNotificationConflict)
}

// markInformSent ends an open notification as sent. The caller's transaction
// commits it.
func markInformSent(ctx context.Context, tx *sqlx.Tx, userID, notificationID string, at timestamp.Time) (*model.Notification, error) {
	notification := &model.Notification{}
	err := tx.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,snoozed_until=NULL,state_changed_at=$2,updated_at=$2
		WHERE id=$3 AND user_id=$4 AND state IN ($5,$6,$7)
		RETURNING `+notificationColumns,
		model.NotificationSent, at, notificationID, userID,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.GetContext(ctx, notification, `SELECT `+notificationColumns+` FROM notifications WHERE id=$1 AND user_id=$2`,
			notificationID, userID); err != nil {
			return nil, fmt.Errorf("get ended notification: %w", err)
		}
		notification.HydrateDocuments()
		alreadyEnded(ctx, notification, model.NotificationSent)

		return notification, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mark inform notification sent: %w", err)
	}
	if err := insertNotificationEvent(ctx, tx, notificationID, userID, string(model.NotificationSent), "system", at, nil); err != nil {
		return nil, err
	}
	notification.HydrateDocuments()

	return notification, nil
}

func (r *anchorRepository) RetryDelivery(
	ctx context.Context,
	deliveryID string,
	nextAttemptAt, updatedAt timestamp.Time,
	providerState model.ProviderState,
) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,
		next_attempt_at=$2,provider_state=$3,lease_owner=NULL,lease_expires_at=NULL,updated_at=$4
		WHERE id=$5 AND state=$6`,
		model.DeliveryQueued, nextAttemptAt, providerState, updatedAt, deliveryID, model.DeliveryClaimed)
	if err != nil {
		return fmt.Errorf("retry notification delivery: %w", err)
	}
	return requireAffectedRows(result, ErrNotificationConflict)
}

func (r *anchorRepository) FailDelivery(
	ctx context.Context,
	deliveryID string,
	updatedAt timestamp.Time,
	providerState model.ProviderState,
) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,
		provider_state=$2,lease_owner=NULL,lease_expires_at=NULL,updated_at=$3 WHERE id=$4 AND state=$5`,
		model.DeliveryFailed, providerState, updatedAt, deliveryID, model.DeliveryClaimed)
	if err != nil {
		return fmt.Errorf("fail notification delivery: %w", err)
	}
	return requireAffectedRows(result, ErrNotificationConflict)
}

func (r *anchorRepository) CancelNotificationDeliveries(ctx context.Context, userID, notificationID string, canceledAt timestamp.Time) ([]string, error) {
	var receipts []string
	if err := r.db.SelectContext(ctx, &receipts, `SELECT provider_receipt FROM notification_deliveries
		WHERE user_id=$1 AND notification_id=$2 AND provider_receipt IS NOT NULL
		  AND state IN ($3,$4)`, userID, notificationID, model.DeliveryQueued, model.DeliveryAccepted); err != nil {
		return nil, fmt.Errorf("list active provider receipts: %w", err)
	}

	_, err := r.db.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,canceled_at=$2,
		lease_owner=NULL,lease_expires_at=NULL,updated_at=$2
		WHERE user_id=$3 AND notification_id=$4 AND state IN ($5,$6,$7)`,
		model.DeliveryCanceled, canceledAt, userID, notificationID,
		model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryAccepted)
	if err != nil {
		return nil, fmt.Errorf("cancel notification deliveries: %w", err)
	}
	return receipts, nil
}

func (r *anchorRepository) ActiveReceipts(ctx context.Context, now timestamp.Time, limit int) ([]*model.NotificationDelivery, error) {
	var deliveries []*model.NotificationDelivery
	err := r.db.SelectContext(ctx, &deliveries, `SELECT `+deliveryColumns+`
		FROM notification_deliveries WHERE state=$1 AND provider_receipt IS NOT NULL
		  AND acknowledged_at IS NULL AND (expires_at IS NULL OR expires_at > $2)
		ORDER BY updated_at,id LIMIT $3`, model.DeliveryAccepted, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list active receipts: %w", err)
	}
	hydrateDeliveries(deliveries)

	return deliveries, nil
}

func (r *anchorRepository) ExpiredReceipts(ctx context.Context, now timestamp.Time, limit int) ([]*model.NotificationDelivery, error) {
	var deliveries []*model.NotificationDelivery
	err := r.db.SelectContext(ctx, &deliveries, `SELECT `+deliveryColumns+`
		FROM notification_deliveries WHERE state=$1 AND provider_receipt IS NOT NULL
		  AND acknowledged_at IS NULL AND expires_at IS NOT NULL AND expires_at <= $2
		ORDER BY expires_at,id LIMIT $3`, model.DeliveryAccepted, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list expired provider receipts: %w", err)
	}
	hydrateDeliveries(deliveries)

	return deliveries, nil
}

func (r *anchorRepository) CanceledReceipts(ctx context.Context, limit int) ([]*model.NotificationDelivery, error) {
	var deliveries []*model.NotificationDelivery
	err := r.db.SelectContext(ctx, &deliveries, `SELECT `+deliveryColumns+`
		FROM notification_deliveries WHERE state=$1 AND provider_receipt IS NOT NULL
		ORDER BY updated_at,id LIMIT $2`, model.DeliveryCanceled, limit)
	if err != nil {
		return nil, fmt.Errorf("list canceled provider receipts: %w", err)
	}
	hydrateDeliveries(deliveries)

	return deliveries, nil
}

func (r *anchorRepository) MarkProviderCanceled(ctx context.Context, deliveryID string, updatedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_deliveries
		SET provider_receipt=NULL,updated_at=$1 WHERE id=$2 AND state=$3`,
		updatedAt, deliveryID, model.DeliveryCanceled)
	if err != nil {
		return fmt.Errorf("mark provider receipt canceled: %w", err)
	}

	return requireAffectedRows(result, ErrNotificationConflict)
}

func (r *anchorRepository) AutomationActiveReceipts(ctx context.Context, userID, automationID string) ([]*model.NotificationDelivery, error) {
	var deliveries []*model.NotificationDelivery
	err := r.db.SelectContext(ctx, &deliveries, `SELECT `+joinedDeliveryColumns+`
		FROM notification_deliveries d
		INNER JOIN notifications o ON o.id=d.notification_id AND o.user_id=d.user_id
		WHERE d.user_id=$1 AND o.automation_id=$2 AND d.provider_receipt IS NOT NULL
		  AND d.state IN ($3,$4) ORDER BY d.created_at,d.id`,
		userID, automationID, model.DeliveryAccepted, model.DeliveryCanceled)
	if err != nil {
		return nil, fmt.Errorf("list automation active receipts: %w", err)
	}
	hydrateDeliveries(deliveries)

	return deliveries, nil
}

func (r *anchorRepository) RuleActiveReceipts(ctx context.Context, userID, ruleID string) ([]*model.NotificationDelivery, error) {
	var deliveries []*model.NotificationDelivery
	err := r.db.SelectContext(ctx, &deliveries, `SELECT `+joinedDeliveryColumns+`
		FROM notification_deliveries d
		INNER JOIN notifications o ON o.id=d.notification_id AND o.user_id=d.user_id
		WHERE d.user_id=$1 AND o.rule_id=$2 AND d.provider_receipt IS NOT NULL
		  AND d.state IN ($3,$4) ORDER BY d.created_at,d.id`,
		userID, ruleID, model.DeliveryAccepted, model.DeliveryCanceled)
	if err != nil {
		return nil, fmt.Errorf("list rule active receipts: %w", err)
	}
	hydrateDeliveries(deliveries)

	return deliveries, nil
}

func (r *anchorRepository) UserActiveReceipts(ctx context.Context, userID string) ([]*model.NotificationDelivery, error) {
	var deliveries []*model.NotificationDelivery
	err := r.db.SelectContext(ctx, &deliveries, `SELECT `+deliveryColumns+`
		FROM notification_deliveries
		WHERE user_id=$1 AND provider_receipt IS NOT NULL
		  AND state IN ($2,$3) ORDER BY created_at,id`,
		userID, model.DeliveryAccepted, model.DeliveryCanceled)
	if err != nil {
		return nil, fmt.Errorf("list user active receipts: %w", err)
	}
	hydrateDeliveries(deliveries)

	return deliveries, nil
}

func (r *anchorRepository) MarkReceiptAcknowledged(ctx context.Context, deliveryID string, acknowledgedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_deliveries
		SET acknowledged_at=$1,provider_receipt=NULL,updated_at=$1
		WHERE id=$2 AND state=$3`, acknowledgedAt, deliveryID, model.DeliveryAccepted)
	if err != nil {
		return fmt.Errorf("mark receipt acknowledged: %w", err)
	}

	return requireAffectedRows(result, ErrNotificationConflict)
}

func (r *anchorRepository) MarkReceiptExpired(ctx context.Context, deliveryID string, expiredAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_deliveries
		SET expires_at=$1,provider_receipt=NULL,updated_at=$1
		WHERE id=$2 AND state=$3`, expiredAt, deliveryID, model.DeliveryAccepted)
	if err != nil {
		return fmt.Errorf("mark provider receipt expired: %w", err)
	}

	return requireAffectedRows(result, ErrNotificationConflict)
}

func (r *anchorRepository) CreateResponseToken(ctx context.Context, token *model.NotificationResponseToken) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO notification_response_tokens
		(id,notification_id,user_id,token_hash,created_at,expires_at,used_at,revoked_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, token.ID, token.NotificationID, token.UserID,
		token.TokenHash, token.CreatedAt, token.ExpiresAt, token.UsedAt, token.RevokedAt)
	if err != nil {
		return fmt.Errorf("create notification response token: %w", err)
	}

	return nil
}

func (r *anchorRepository) ResponseTokens(ctx context.Context, publicNotificationID string) ([]*model.NotificationResponseToken, error) {
	var tokens []*model.NotificationResponseToken
	err := r.db.SelectContext(ctx, &tokens, `SELECT t.id,t.notification_id,t.user_id,t.token_hash,
		t.created_at,t.expires_at,t.used_at,t.revoked_at FROM notification_response_tokens t
		INNER JOIN notifications o ON o.id=t.notification_id
		WHERE o.public_id=$1`, publicNotificationID)
	if err != nil {
		return nil, fmt.Errorf("list notification response tokens: %w", err)
	}

	return tokens, nil
}

func (r *anchorRepository) RevokeResponseTokens(ctx context.Context, userID, notificationID string, revokedAt timestamp.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE notification_response_tokens SET revoked_at=$1
		WHERE user_id=$2 AND notification_id=$3 AND revoked_at IS NULL`, revokedAt, userID, notificationID)
	if err != nil {
		return fmt.Errorf("revoke notification response tokens: %w", err)
	}

	return nil
}

func (r *anchorRepository) DeliveryAttempts(ctx context.Context, userID, notificationID string) ([]*model.NotificationDeliveryAttempt, error) {
	var attempts []*model.NotificationDeliveryAttempt
	query := `SELECT a.id,a.delivery_id,d.cycle AS delivery_cycle,a.user_id,a.attempt_number,
		a.started_at,a.finished_at,a.outcome,a.http_status,a.provider_request_id,a.safe_error_code
		FROM notification_delivery_attempts a
		JOIN notification_deliveries d ON d.id=a.delivery_id AND d.user_id=a.user_id
		WHERE a.user_id=$1 AND d.notification_id=$2
		ORDER BY a.started_at,a.id`
	if err := r.db.SelectContext(ctx, &attempts, query, userID, notificationID); err != nil {
		return nil, fmt.Errorf("list delivery attempts: %w", err)
	}

	return attempts, nil
}

func (r *anchorRepository) DeliveryAttemptCount(ctx context.Context, deliveryID string) (int, error) {
	var count int
	if err := r.db.GetContext(ctx, &count, `SELECT COUNT(*) FROM notification_delivery_attempts WHERE delivery_id=$1`, deliveryID); err != nil {
		return 0, fmt.Errorf("count notification delivery attempts: %w", err)
	}

	return count, nil
}

var _ AnchorDeliveryRepository = (*anchorRepository)(nil)

func hydrateDeliveries(deliveries []*model.NotificationDelivery) {
	for _, delivery := range deliveries {
		delivery.HydrateDocuments()
	}
}
