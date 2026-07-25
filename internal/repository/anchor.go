package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

var (
	ErrAnchorSettingsNotFound = errors.New("anchor settings not found")
	ErrAutomationNotFound     = errors.New("automation not found")
	ErrNotificationNotFound   = errors.New("notification not found")
	ErrIdempotencyConflict    = errors.New("idempotency key payload conflict")
	ErrAutomationConflict     = errors.New("automation state conflict")
	ErrNotificationConflict   = errors.New("notification state conflict")
)

const settingsColumns = `user_id, home_timezone, quiet_enabled, quiet_start, quiet_end,
	global_pause_until, pushover_token_ciphertext, pushover_token_nonce,
	pushover_user_ciphertext, pushover_user_nonce, encryption_key_version,
	connection_health, connection_last_tested_at, default_repeat_seconds,
	default_completion_grace_seconds, default_escalation_threshold,
	default_maximum_prompts, default_catch_up_grace_seconds, created_at, updated_at`

const automationColumns = `id, user_id, name, state, response_requirement,
	initial_urgency, maximum_urgency, emergency_escalation_enabled, skip_enabled,
	snooze_enabled, repeat_seconds, completion_grace_seconds, escalation_threshold,
	maximum_prompts, deadline_seconds, delivery_window_start, delivery_window_end,
	overlap_enabled, title, message, source_url, source_label,
	schedule_spec, next_due_at, created_at, updated_at`

const notificationColumns = `id, public_id, user_id, origin, automation_id, is_test,
	idempotency_key, canonical_request_hash, title, message, source_url, source_label,
	external_reference, response_requirement, initial_urgency, current_urgency,
	maximum_urgency, delivery_window_start, delivery_window_end, skip_enabled, snooze_enabled, repeat_seconds,
	completion_grace_seconds, escalation_threshold, maximum_prompts, state,
	configured_timezone, due_at, deadline_at, snoozed_until, acknowledged_at,
	completed_at, skipped_at, skip_note, missed_at, suppressed_at, prompt_count,
	attempt_count, next_prompt_at, created_at, updated_at`

// AnchorRepository is the owner-scoped persistence boundary for Anchor.
// consumeriface:ignore
type AnchorRepository interface {
	Settings(ctx context.Context, userID string) (*model.AnchorSettings, error)
	UpsertSettings(ctx context.Context, settings *model.AnchorSettings) (*model.AnchorSettings, error)
	CreateAutomation(ctx context.Context, automation *model.Automation) error
	Automation(ctx context.Context, userID, automationID string) (*model.Automation, error)
	Automations(ctx context.Context, userID, state string, limit, offset int) ([]*model.Automation, error)
	UpdateAutomation(ctx context.Context, automation *model.Automation) (*model.Automation, error)
	DeleteAutomation(ctx context.Context, userID, automationID string) error
	DueAutomations(ctx context.Context, now timestamp.Time, limit int) ([]*model.Automation, error)
	UpdateAutomationNextDue(ctx context.Context, userID, automationID string, nextDueAt *timestamp.Time, updatedAt timestamp.Time) error
	ReplaceAutomationExceptions(ctx context.Context, userID, automationID string, dates []string, createdAt timestamp.Time) error
	AutomationExceptions(ctx context.Context, userID, automationID string) ([]string, error)
	IsAutomationException(ctx context.Context, userID, automationID, localDate string) (bool, error)
	CreateNotification(ctx context.Context, notification *model.Notification) error
	Notification(ctx context.Context, userID, notificationID string) (*model.Notification, error)
	NotificationByPublicID(ctx context.Context, publicID string) (*model.Notification, error)
	AutomationNotificationByIdempotency(ctx context.Context, userID, automationID, key string) (*model.Notification, error)
	DirectNotificationByIdempotency(ctx context.Context, userID, key string) (*model.Notification, error)
	Notifications(ctx context.Context, userID, state, origin, automationID string, limit, offset int) ([]*model.Notification, error)
	LatestNotificationForAutomation(ctx context.Context, userID, automationID string) (*model.Notification, error)
	UpdateNotificationState(ctx context.Context, userID, notificationID string, from []model.NotificationState, to model.NotificationState, at timestamp.Time, snoozedUntil *timestamp.Time, note *string) (*model.Notification, error)
	SweepableNotifications(ctx context.Context, now timestamp.Time, limit int) ([]*model.Notification, error)
	AdvanceNotificationPrompt(ctx context.Context, userID, notificationID string, urgency model.Urgency, nextPromptAt timestamp.Time, updatedAt timestamp.Time) (*model.Notification, error)
	MarkConnectionHealth(ctx context.Context, userID string, health model.ConnectionHealth, testedAt timestamp.Time) error
	RecordProviderAcknowledgment(ctx context.Context, userID, notificationID string, terminal bool, acknowledgedAt, nextPromptAt timestamp.Time) (*model.Notification, error)
	DeferNotification(ctx context.Context, userID, notificationID string, nextPromptAt, updatedAt timestamp.Time) error
	SuppressActiveForPause(ctx context.Context, userID string, pausedAt timestamp.Time) ([]string, error)
}

type anchorRepository struct {
	db *sqlx.DB
}

var _ AnchorRepository = (*anchorRepository)(nil)

func NewAnchorRepository(db *sqlx.DB) *anchorRepository {
	return &anchorRepository{db: db}
}

func (r *anchorRepository) Settings(ctx context.Context, userID string) (*model.AnchorSettings, error) {
	settings := &model.AnchorSettings{}
	err := r.db.GetContext(ctx, settings, `SELECT `+settingsColumns+` FROM anchor_settings WHERE user_id = $1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAnchorSettingsNotFound
	case err != nil:
		return nil, fmt.Errorf("get Anchor settings: %w", err)
	}

	settings.HasPushoverCredentials = len(settings.PushoverTokenCiphertext) != 0 && len(settings.PushoverUserCiphertext) != 0

	return settings, nil
}

func (r *anchorRepository) UpsertSettings(ctx context.Context, settings *model.AnchorSettings) (*model.AnchorSettings, error) {
	query := `INSERT INTO anchor_settings (` + settingsColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT(user_id) DO UPDATE SET
			home_timezone=excluded.home_timezone, quiet_enabled=excluded.quiet_enabled,
			quiet_start=excluded.quiet_start, quiet_end=excluded.quiet_end,
			global_pause_until=excluded.global_pause_until,
			pushover_token_ciphertext=excluded.pushover_token_ciphertext,
			pushover_token_nonce=excluded.pushover_token_nonce,
			pushover_user_ciphertext=excluded.pushover_user_ciphertext,
			pushover_user_nonce=excluded.pushover_user_nonce,
			encryption_key_version=excluded.encryption_key_version,
			connection_health=excluded.connection_health,
			connection_last_tested_at=excluded.connection_last_tested_at,
			default_repeat_seconds=excluded.default_repeat_seconds,
			default_completion_grace_seconds=excluded.default_completion_grace_seconds,
			default_escalation_threshold=excluded.default_escalation_threshold,
			default_maximum_prompts=excluded.default_maximum_prompts,
			default_catch_up_grace_seconds=excluded.default_catch_up_grace_seconds,
			updated_at=excluded.updated_at
		RETURNING ` + settingsColumns

	updated := &model.AnchorSettings{}
	err := r.db.GetContext(ctx, updated, query,
		settings.UserID, settings.HomeTimezone, settings.QuietEnabled, settings.QuietStart,
		settings.QuietEnd, settings.GlobalPauseUntil, settings.PushoverTokenCiphertext,
		settings.PushoverTokenNonce, settings.PushoverUserCiphertext, settings.PushoverUserNonce,
		settings.EncryptionKeyVersion, settings.ConnectionHealth, settings.ConnectionLastTestedAt,
		settings.DefaultRepeatSeconds, settings.DefaultCompletionGrace,
		settings.DefaultEscalationThreshold, settings.DefaultMaximumPrompts,
		settings.DefaultCatchUpGraceSeconds, settings.CreatedAt, settings.UpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("upsert Anchor settings: %w", err)
	}

	updated.HasPushoverCredentials = len(updated.PushoverTokenCiphertext) != 0 && len(updated.PushoverUserCiphertext) != 0

	return updated, nil
}

func (r *anchorRepository) CreateAutomation(ctx context.Context, automation *model.Automation) error {
	query := `INSERT INTO automations (` + automationColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26)`
	_, err := r.db.ExecContext(ctx, query, automationArgs(automation)...)
	if err != nil {
		return fmt.Errorf("create automation: %w", err)
	}

	return nil
}

func (r *anchorRepository) Automation(ctx context.Context, userID, automationID string) (*model.Automation, error) {
	automation := &model.Automation{}
	err := r.db.GetContext(ctx, automation, `SELECT `+automationColumns+` FROM automations WHERE id=$1 AND user_id=$2`, automationID, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAutomationNotFound
	case err != nil:
		return nil, fmt.Errorf("get automation: %w", err)
	}

	return automation, nil
}

func (r *anchorRepository) Automations(ctx context.Context, userID, state string, limit, offset int) ([]*model.Automation, error) {
	var automations []*model.Automation
	err := r.db.SelectContext(ctx, &automations, `SELECT `+automationColumns+` FROM automations
		WHERE user_id=$1 AND ($2='' OR state=$2)
		ORDER BY updated_at DESC, id ASC LIMIT $3 OFFSET $4`, userID, state, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list automations: %w", err)
	}

	return automations, nil
}

func (r *anchorRepository) UpdateAutomation(ctx context.Context, automation *model.Automation) (*model.Automation, error) {
	query := `UPDATE automations SET name=$1,state=$2,response_requirement=$3,
		initial_urgency=$4,maximum_urgency=$5,emergency_escalation_enabled=$6,
		skip_enabled=$7,snooze_enabled=$8,repeat_seconds=$9,completion_grace_seconds=$10,
		escalation_threshold=$11,maximum_prompts=$12,deadline_seconds=$13,
		delivery_window_start=$14,delivery_window_end=$15,overlap_enabled=$16,
		title=$17,message=$18,source_url=$19,source_label=$20,
		schedule_spec=$21,next_due_at=$22,updated_at=$23
		WHERE id=$24 AND user_id=$25 RETURNING ` + automationColumns
	updated := &model.Automation{}
	err := r.db.GetContext(ctx, updated, query,
		automation.Name, automation.State, automation.ResponseRequirement, automation.InitialUrgency, automation.MaximumUrgency,
		automation.EmergencyEscalationEnabled, automation.SkipEnabled, automation.SnoozeEnabled, automation.RepeatSeconds,
		automation.CompletionGraceSeconds, automation.EscalationThreshold, automation.MaximumPrompts,
		automation.DeadlineSeconds, automation.DeliveryWindowStart, automation.DeliveryWindowEnd,
		automation.OverlapEnabled, automation.Title, automation.Message, automation.SourceURL, automation.SourceLabel,
		automation.Schedule, automation.NextDueAt, automation.UpdatedAt, automation.ID, automation.UserID,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAutomationNotFound
	case err != nil:
		return nil, fmt.Errorf("update automation: %w", err)
	}

	return updated, nil
}

func (r *anchorRepository) DeleteAutomation(ctx context.Context, userID, automationID string) error {
	result, err := r.db.ExecContext(ctx, `DELETE FROM automations WHERE id=$1 AND user_id=$2`, automationID, userID)
	if err != nil {
		return fmt.Errorf("delete automation: %w", err)
	}

	return requireAffectedRows(result, ErrAutomationNotFound)
}

func (r *anchorRepository) DueAutomations(ctx context.Context, now timestamp.Time, limit int) ([]*model.Automation, error) {
	var automations []*model.Automation
	err := r.db.SelectContext(ctx, &automations, `SELECT `+automationColumns+` FROM automations
		WHERE state=$1 AND next_due_at IS NOT NULL AND next_due_at <= $2
		ORDER BY next_due_at, id LIMIT $3`, model.AutomationStateActive, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list due reminders: %w", err)
	}

	return automations, nil
}

func (r *anchorRepository) UpdateAutomationNextDue(ctx context.Context, userID, automationID string, nextDueAt *timestamp.Time, updatedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE automations SET next_due_at=$1,updated_at=$2 WHERE id=$3 AND user_id=$4`,
		nextDueAt, updatedAt, automationID, userID)
	if err != nil {
		return fmt.Errorf("update automation next due: %w", err)
	}

	return requireAffectedRows(result, ErrAutomationNotFound)
}

func (r *anchorRepository) ReplaceAutomationExceptions(ctx context.Context, userID, automationID string, dates []string, createdAt timestamp.Time) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin automation exception replacement: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_exceptions
		WHERE user_id=$1 AND automation_id=$2 AND EXISTS (
			SELECT 1 FROM automations r WHERE r.id=$2 AND r.user_id=$1
		)`, userID, automationID); err != nil {
		return fmt.Errorf("clear automation exceptions: %w", err)
	}

	for _, date := range dates {
		result, err := tx.ExecContext(ctx, `INSERT INTO automation_exceptions
			(id,user_id,automation_id,local_date,action,created_at)
			SELECT $1,$2,$3,$4,'skip',$5
			WHERE EXISTS (SELECT 1 FROM automations r WHERE r.id=$3 AND r.user_id=$2)`,
			uuid.NewString(), userID, automationID, date, createdAt)
		if err != nil {
			return fmt.Errorf("create automation exception: %w", err)
		}
		if err := requireAffectedRows(result, ErrAutomationNotFound); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit automation exception replacement: %w", err)
	}

	return nil
}

func (r *anchorRepository) AutomationExceptions(ctx context.Context, userID, automationID string) ([]string, error) {
	var dates []string
	err := r.db.SelectContext(ctx, &dates, `SELECT e.local_date FROM automation_exceptions e
		INNER JOIN automations r ON r.id=e.automation_id AND r.user_id=e.user_id
		WHERE e.user_id=$1 AND e.automation_id=$2 ORDER BY e.local_date`, userID, automationID)
	if err != nil {
		return nil, fmt.Errorf("list automation exceptions: %w", err)
	}

	return dates, nil
}

func (r *anchorRepository) IsAutomationException(ctx context.Context, userID, automationID, localDate string) (bool, error) {
	var exists bool
	err := r.db.GetContext(ctx, &exists, `SELECT EXISTS (
		SELECT 1 FROM automation_exceptions e
		INNER JOIN automations r ON r.id=e.automation_id AND r.user_id=e.user_id
		WHERE e.user_id=$1 AND e.automation_id=$2 AND e.local_date=$3
	)`, userID, automationID, localDate)
	if err != nil {
		return false, fmt.Errorf("check automation exception: %w", err)
	}

	return exists, nil
}

func (r *anchorRepository) CreateNotification(ctx context.Context, notification *model.Notification) error {
	query := `INSERT INTO notifications (` + notificationColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33,$34,$35,$36,$37,$38,$39,$40,$41)`
	_, err := r.db.ExecContext(ctx, query, notificationArgs(notification)...)
	if err != nil {
		return fmt.Errorf("create notification: %w", err)
	}

	return nil
}

func (r *anchorRepository) Notification(ctx context.Context, userID, notificationID string) (*model.Notification, error) {
	return r.notification(ctx, `id=$1 AND user_id=$2`, notificationID, userID)
}

func (r *anchorRepository) NotificationByPublicID(ctx context.Context, publicID string) (*model.Notification, error) {
	return r.notification(ctx, `public_id=$1`, publicID)
}

func (r *anchorRepository) AutomationNotificationByIdempotency(ctx context.Context, userID, automationID, key string) (*model.Notification, error) {
	return r.notification(ctx, `user_id=$1 AND origin=$2 AND automation_id=$3 AND idempotency_key=$4`,
		userID, model.NotificationOriginAutomation, automationID, key)
}

func (r *anchorRepository) DirectNotificationByIdempotency(ctx context.Context, userID, key string) (*model.Notification, error) {
	return r.notification(ctx, `user_id=$1 AND origin=$2 AND idempotency_key=$3`,
		userID, model.NotificationOriginAPI, key)
}

func (r *anchorRepository) notification(ctx context.Context, where string, args ...any) (*model.Notification, error) {
	notification := &model.Notification{}
	err := r.db.GetContext(ctx, notification, `SELECT `+notificationColumns+` FROM notifications WHERE `+where, args...)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationNotFound
	case err != nil:
		return nil, fmt.Errorf("get notification: %w", err)
	}

	return notification, nil
}

func (r *anchorRepository) Notifications(ctx context.Context, userID, state, origin, automationID string, limit, offset int) ([]*model.Notification, error) {
	var notifications []*model.Notification
	err := r.db.SelectContext(ctx, &notifications, `SELECT `+notificationColumns+` FROM notifications
		WHERE user_id=$1 AND ($2='' OR state=$2) AND ($3='' OR origin=$3)
		  AND ($4='' OR automation_id=$4)
		ORDER BY created_at DESC, id ASC LIMIT $5 OFFSET $6`,
		userID, state, origin, automationID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}

	return notifications, nil
}

func (r *anchorRepository) LatestNotificationForAutomation(ctx context.Context, userID, automationID string) (*model.Notification, error) {
	return r.notification(ctx, `user_id=$1 AND automation_id=$2 ORDER BY created_at DESC LIMIT 1`, userID, automationID)
}

func (r *anchorRepository) UpdateNotificationState(
	ctx context.Context,
	userID, notificationID string,
	from []model.NotificationState,
	to model.NotificationState,
	at timestamp.Time,
	snoozedUntil *timestamp.Time,
	note *string,
) (*model.Notification, error) {
	fromValues := make([]string, len(from))
	for index, state := range from {
		fromValues[index] = string(state)
	}
	var snoozedValue any
	if snoozedUntil != nil {
		snoozedValue = *snoozedUntil
	}

	query, args, err := sqlx.In(`UPDATE notifications SET state=?,
		snoozed_until=?, skip_note=?,
		acknowledged_at=CASE WHEN ?='acknowledged' THEN ? ELSE acknowledged_at END,
		completed_at=CASE WHEN ?='completed' THEN ? ELSE completed_at END,
		skipped_at=CASE WHEN ?='skipped' THEN ? ELSE skipped_at END,
		missed_at=CASE WHEN ?='missed' THEN ? ELSE missed_at END,
		suppressed_at=CASE WHEN ?='suppressed' THEN ? ELSE suppressed_at END,
		updated_at=?
		WHERE id=? AND user_id=? AND state IN (?)
		RETURNING `+notificationColumns,
		to, snoozedValue, note,
		to, at, to, at, to, at, to, at, to, at, at,
		notificationID, userID, fromValues,
	)
	if err != nil {
		return nil, fmt.Errorf("build notification state update: %w", err)
	}

	updated := &model.Notification{}
	err = r.db.GetContext(ctx, updated, r.db.Rebind(query), args...)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		existing, lookupErr := r.Notification(ctx, userID, notificationID)
		if lookupErr != nil {
			return nil, lookupErr
		}

		if existing.State == to || existing.Terminal() {
			return existing, nil
		}

		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("update notification state: %w", err)
	}

	return updated, nil
}

func (r *anchorRepository) SweepableNotifications(ctx context.Context, now timestamp.Time, limit int) ([]*model.Notification, error) {
	var notifications []*model.Notification
	err := r.db.SelectContext(ctx, &notifications, `SELECT `+notificationColumns+` FROM notifications
		WHERE (state IN ($1,$2) AND next_prompt_at IS NOT NULL AND next_prompt_at <= $4)
		   OR (state=$3 AND snoozed_until IS NOT NULL AND snoozed_until <= $4)
		   OR (state IN ($1,$2,$3) AND deadline_at IS NOT NULL AND deadline_at <= $4)
		ORDER BY COALESCE(next_prompt_at,snoozed_until,deadline_at),id LIMIT $5`,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list sweepable notifications: %w", err)
	}

	return notifications, nil
}

func (r *anchorRepository) AdvanceNotificationPrompt(
	ctx context.Context,
	userID, notificationID string,
	urgency model.Urgency,
	nextPromptAt timestamp.Time,
	updatedAt timestamp.Time,
) (*model.Notification, error) {
	notification := &model.Notification{}
	err := r.db.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,current_urgency=$2,prompt_count=prompt_count+1,
			next_prompt_at=$3,snoozed_until=NULL,updated_at=$4
		WHERE id=$5 AND user_id=$6 AND state IN ($7,$8,$9)
		RETURNING `+notificationColumns,
		model.NotificationActive, urgency, nextPromptAt, updatedAt, notificationID, userID,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("advance notification prompt: %w", err)
	}

	return notification, nil
}

func (r *anchorRepository) MarkConnectionHealth(ctx context.Context, userID string, health model.ConnectionHealth, testedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE anchor_settings SET connection_health=$1,
		connection_last_tested_at=$2,updated_at=$2 WHERE user_id=$3`, health, testedAt, userID)
	if err != nil {
		return fmt.Errorf("update Pushover connection health: %w", err)
	}

	return requireAffectedRows(result, ErrAnchorSettingsNotFound)
}

func (r *anchorRepository) RecordProviderAcknowledgment(
	ctx context.Context,
	userID, notificationID string,
	terminal bool,
	acknowledgedAt, nextPromptAt timestamp.Time,
) (*model.Notification, error) {
	state := model.NotificationActive
	next := &nextPromptAt
	if terminal {
		state = model.NotificationAcknowledged
		next = nil
	}

	notification := &model.Notification{}
	err := r.db.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,acknowledged_at=COALESCE(acknowledged_at,$2),next_prompt_at=$3,updated_at=$2
		WHERE id=$4 AND user_id=$5 AND state IN ($6,$7)
		RETURNING `+notificationColumns, state, acknowledgedAt, next, notificationID, userID,
		model.NotificationActive, model.NotificationQueued)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return r.Notification(ctx, userID, notificationID)
	case err != nil:
		return nil, fmt.Errorf("record provider acknowledgment: %w", err)
	}

	return notification, nil
}

func (r *anchorRepository) DeferNotification(ctx context.Context, userID, notificationID string, nextPromptAt, updatedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notifications SET next_prompt_at=$1,
		updated_at=$2 WHERE id=$3 AND user_id=$4 AND state IN ($5,$6,$7)`,
		nextPromptAt, updatedAt, notificationID, userID, model.NotificationQueued,
		model.NotificationActive, model.NotificationSnoozed)
	if err != nil {
		return fmt.Errorf("defer notification: %w", err)
	}

	return requireAffectedRows(result, ErrNotificationConflict)
}

func (r *anchorRepository) SuppressActiveForPause(ctx context.Context, userID string, pausedAt timestamp.Time) ([]string, error) {
	var ids []string
	err := r.db.SelectContext(ctx, &ids, `UPDATE notifications SET state=$1,
		suppressed_at=$2,next_prompt_at=NULL,updated_at=$2
		WHERE user_id=$3 AND current_urgency<>$4 AND state IN ($5,$6,$7)
		RETURNING id`, model.NotificationSuppressed, pausedAt, userID, model.UrgencyEmergency,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed)
	if err != nil {
		return nil, fmt.Errorf("suppress active notifications for pause: %w", err)
	}

	return ids, nil
}

func automationArgs(automation *model.Automation) []any {
	return []any{
		automation.ID, automation.UserID, automation.Name, automation.State, automation.ResponseRequirement,
		automation.InitialUrgency, automation.MaximumUrgency, automation.EmergencyEscalationEnabled, automation.SkipEnabled,
		automation.SnoozeEnabled, automation.RepeatSeconds, automation.CompletionGraceSeconds, automation.EscalationThreshold,
		automation.MaximumPrompts, automation.DeadlineSeconds, automation.DeliveryWindowStart, automation.DeliveryWindowEnd,
		automation.OverlapEnabled, automation.Title, automation.Message, automation.SourceURL,
		automation.SourceLabel, automation.Schedule, automation.NextDueAt, automation.CreatedAt, automation.UpdatedAt,
	}
}

func notificationArgs(notification *model.Notification) []any {
	externalReference, _ := notification.ExternalReference.ValueForDB()

	return []any{
		notification.ID, notification.PublicID, notification.UserID, notification.Origin,
		notification.AutomationID, notification.IsTest, notification.IdempotencyKey,
		notification.CanonicalRequestHash, notification.Title, notification.Message,
		notification.SourceURL, notification.SourceLabel, externalReference,
		notification.ResponseRequirement, notification.InitialUrgency, notification.CurrentUrgency,
		notification.MaximumUrgency, notification.DeliveryWindowStart, notification.DeliveryWindowEnd,
		notification.SkipEnabled, notification.SnoozeEnabled,
		notification.RepeatSeconds, notification.CompletionGraceSeconds, notification.EscalationThreshold,
		notification.MaximumPrompts, notification.State, notification.ConfiguredTimezone,
		notification.DueAt, notification.DeadlineAt, notification.SnoozedUntil,
		notification.AcknowledgedAt, notification.CompletedAt, notification.SkippedAt,
		notification.SkipNote, notification.MissedAt, notification.SuppressedAt,
		notification.PromptCount, notification.AttemptCount, notification.NextPromptAt,
		notification.CreatedAt, notification.UpdatedAt,
	}
}

func NewNotificationID() (string, string) {
	return uuid.NewString(), uuid.NewString()
}
