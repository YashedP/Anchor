package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

var (
	ErrAnchorSettingsNotFound     = errors.New("anchor settings not found")
	ErrAutomationNotFound         = errors.New("automation not found")
	ErrNotificationNotFound       = errors.New("notification not found")
	ErrIdempotencyConflict        = errors.New("idempotency key payload conflict")
	ErrAutomationConflict         = errors.New("automation state conflict")
	ErrAutomationOpenNotification = errors.New("automation has an open notification")
	ErrNotificationConflict       = errors.New("notification state conflict")
	ErrPolicyConflict             = errors.New("notification policy conflict")
)

const (
	sortAscending         = "ASC"
	sortDescending        = "DESC"
	directionAsc          = "asc"
	sortName              = "name"
	sortDueAt             = "due_at"
	notificationSortState = "state"
	postgresDriverName    = "pgx"
)

const settingsColumns = `user_id, home_timezone, quiet_enabled, quiet_start, quiet_end,
	global_pause_until, default_delivery_policy, created_at, updated_at`

const automationColumns = `id, user_id, name, state, response_requirement,
	initial_urgency, delivery_policy, title, message, source_metadata,
	schedule_kind, schedule_spec, next_due_at, created_at, updated_at`

const notificationColumns = `id, public_id, user_id, origin, automation_id, rule_id, occurrence_key, is_test,
	idempotency_key, canonical_request_hash, title, message, source_metadata,
	policy_snapshot, current_urgency, state, state_changed_at, configured_timezone,
	due_at, deadline_at, snoozed_until, prompt_count, attempt_count, next_prompt_at,
	schedule_state, created_at, updated_at`

const integrationColumns = `id, user_id, provider, name, state, is_default,
	configuration_ciphertext, configuration_nonce, encryption_key_version,
	configuration_version, connection_health, connection_last_tested_at,
	disabled_at, created_at, updated_at`

// AnchorRepository is the owner-scoped persistence boundary for Anchor.
// consumeriface:ignore
type AnchorRepository interface {
	Settings(ctx context.Context, userID string) (*model.AnchorSettings, error)
	UpsertSettings(ctx context.Context, settings *model.AnchorSettings) (*model.AnchorSettings, error)
	UpsertSettingsAndIntegration(ctx context.Context, settings *model.AnchorSettings, integration *model.DeliveryIntegration, clearCredentials bool) (*model.AnchorSettings, error)
	DefaultDeliveryIntegration(ctx context.Context, userID, provider string) (*model.DeliveryIntegration, error)
	UpsertDeliveryIntegration(ctx context.Context, integration *model.DeliveryIntegration) error
	DisableDeliveryIntegration(ctx context.Context, userID, provider string, at timestamp.Time) error
	CreateAutomation(ctx context.Context, automation *model.Automation) error
	Automation(ctx context.Context, userID, automationID string) (*model.Automation, error)
	Automations(ctx context.Context, query AutomationListQuery) (*AutomationListResult, error)
	AutomationsForRecompute(ctx context.Context, userID string, limit, offset int) ([]*model.Automation, error)
	HasActiveScheduledRules(ctx context.Context, userID string) (bool, error)
	UpdateAutomation(ctx context.Context, automation *model.Automation) (*model.Automation, error)
	DeleteAutomation(ctx context.Context, userID, automationID string) error
	DueAutomations(ctx context.Context, now timestamp.Time, limit int) ([]*model.Automation, error)
	UpdateAutomationNextDue(ctx context.Context, userID, automationID string, nextDueAt *timestamp.Time, updatedAt timestamp.Time) error
	CompleteNextAutomation(ctx context.Context, automation *model.Automation, notification *model.Notification, expectedDueAt, expectedUpdatedAt timestamp.Time, nextDueAt *timestamp.Time, completedAt timestamp.Time) (*model.Automation, error)
	CreateNotification(ctx context.Context, notification *model.Notification) error
	Notification(ctx context.Context, userID, notificationID string) (*model.Notification, error)
	NotificationByPublicID(ctx context.Context, publicID string) (*model.Notification, error)
	AutomationNotificationByIdempotency(ctx context.Context, userID, automationID, key string) (*model.Notification, error)
	DirectNotificationByIdempotency(ctx context.Context, userID, key string) (*model.Notification, error)
	Notifications(ctx context.Context, query NotificationListQuery) (*NotificationListResult, error)
	DashboardAnalytics(ctx context.Context, query DashboardAnalyticsQuery) (*DashboardAnalyticsResult, error)
	LatestNotificationForAutomation(ctx context.Context, userID, automationID, excludedIdempotencyKey string) (*model.Notification, error)
	UpdateNotificationState(ctx context.Context, userID, notificationID string, from []model.NotificationState, to model.NotificationState, at timestamp.Time, snoozedUntil *timestamp.Time, note *string) (*model.Notification, error)
	EndAutomaticReminders(ctx context.Context, userID, notificationID string, expectedPromptCount int, at timestamp.Time) (*model.Notification, error)
	SweepableNotifications(ctx context.Context, now timestamp.Time, order WorkOrder, limit int) ([]*model.Notification, error)
	MarkConnectionHealth(ctx context.Context, userID string, health model.ConnectionHealth, testedAt timestamp.Time) error
	RecordProviderAcknowledgment(ctx context.Context, userID, notificationID string, terminal bool, acknowledgedAt, nextPromptAt timestamp.Time) (*model.Notification, error)
	DeferNotification(ctx context.Context, userID, notificationID string, nextPromptAt, updatedAt timestamp.Time) error
	SuppressActiveForPause(ctx context.Context, userID string, pausedAt timestamp.Time) ([]string, error)
	CancelActiveNotifications(ctx context.Context, userID string, canceledAt timestamp.Time) ([]string, error)
	Reminder(ctx context.Context, userID, reminderID string) (*model.Reminder, error)
	ReminderByIdempotency(ctx context.Context, userID, key, requestHash string) (*model.Reminder, bool, error)
	CreateReminder(ctx context.Context, reminder *model.Reminder, policyID, idempotencyKey, requestHash string) error
	Reminders(ctx context.Context, query ReminderListQuery) (*ReminderListResult, error)
	UpdateReminder(ctx context.Context, reminder *model.Reminder, expectedRevision int) (*model.Reminder, error)
	DeleteReminder(ctx context.Context, userID, reminderID string, at timestamp.Time) error
	BirthdayPolicy(ctx context.Context, userID string) (*model.BirthdayPolicy, error)
	EnsureBirthdayPolicy(ctx context.Context, userID string, policy *model.BirthdayPolicy, at timestamp.Time) (*model.BirthdayPolicy, string, error)
	UpdateBirthdayPolicy(ctx context.Context, userID string, policy *model.BirthdayPolicy, at timestamp.Time) (*model.BirthdayPolicy, error)
	DueReminders(ctx context.Context, now timestamp.Time, limit int) ([]*model.Reminder, error)
	CreateScheduledReminderNotification(ctx context.Context, reminder *model.Reminder, notification *model.Notification, expectedDue timestamp.Time, nextDue *timestamp.Time) error
	UpdateReminderNextDue(ctx context.Context, userID, reminderID string, kind model.ReminderKind, expectedDue timestamp.Time, expectedRevision int, nextDue *timestamp.Time, updatedAt timestamp.Time) error
	BirthdayReminders(ctx context.Context, userID string) ([]*model.Reminder, error)
	ExpirationReminders(ctx context.Context, userID string) ([]*model.Reminder, error)
	LatestNotificationForRule(ctx context.Context, userID, ruleID string) (*model.Notification, error)
}

type AutomationListQuery struct {
	UserID              string
	Search              string
	State               model.AutomationState
	Status              model.AutomationStatus
	ResponseRequirement model.ResponseRequirement
	Urgency             model.Urgency
	ScheduleKind        model.ScheduleKind
	Sort                string
	Direction           string
	Limit               int
	Backward            bool
	Boundary            *AutomationListBoundary
}

type AutomationListBoundary struct {
	Tier       int
	Name       string
	ID         string
	StateRank  int
	StatusRank int
	NextDueAt  *timestamp.Time
}

type AutomationListResult struct {
	Items []*model.Automation
	Total int
}

type NotificationListQuery struct {
	UserID              string
	Search              string
	StatusGroup         string
	State               model.NotificationState
	Origin              model.NotificationOrigin
	ResponseRequirement model.ResponseRequirement
	Urgency             model.Urgency
	AutomationID        string
	ReminderID          string
	DueFrom             *timestamp.Time
	DueTo               *timestamp.Time
	ResolvedFrom        *timestamp.Time
	ResolvedTo          *timestamp.Time
	Sort                string
	Direction           string
	Limit               int
	Backward            bool
	Boundary            *NotificationListBoundary
}

type NotificationListBoundary struct {
	PrimaryAt timestamp.Time
	DueAt     timestamp.Time
	Title     string
	State     string
	ID        string
}

type NotificationListResult struct {
	Items []*model.Notification
	Total int
}

type anchorRepository struct {
	db *sqlx.DB
}

var _ AnchorRepository = (*anchorRepository)(nil)

func NewAnchorRepository(db *sqlx.DB) *anchorRepository {
	return &anchorRepository{db: db}
}

func (r *anchorRepository) automationRuntimeFrom() string {
	responseRequirement := "json_extract(p.configuration, '$.response_requirement')"
	initialUrgency := "json_extract(p.configuration, '$.initial_urgency')"
	if r.db.DriverName() == postgresDriverName {
		responseRequirement = "p.configuration ->> 'response_requirement'"
		initialUrgency = "p.configuration ->> 'initial_urgency'"
	}

	return `(SELECT a.id, r.user_id, a.name, r.state, ` + responseRequirement + ` AS response_requirement,
		` + initialUrgency + ` AS initial_urgency, p.configuration AS delivery_policy,
		a.title, a.message, a.source_metadata, a.schedule_kind, a.schedule_spec,
		r.next_due_at, r.created_at, r.updated_at
		FROM automations a
		JOIN notification_rules r ON r.id=a.id AND r.feature_kind='automation'
		JOIN notification_policies p ON p.id=r.policy_id AND p.user_id=r.user_id) automations`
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

	settings.HydrateDocuments()
	integration, integrationErr := r.DefaultDeliveryIntegration(ctx, userID, "pushover")
	if integrationErr == nil {
		settings.HasPushoverCredentials = len(integration.ConfigurationCiphertext) != 0
		settings.ConnectionHealth = integration.ConnectionHealth
		settings.ConnectionLastTestedAt = integration.ConnectionLastTestedAt
	} else if !errors.Is(integrationErr, ErrAnchorSettingsNotFound) {
		return nil, integrationErr
	} else {
		settings.ConnectionHealth = model.ConnectionUntested
	}

	return settings, nil
}

func (r *anchorRepository) UpsertSettings(ctx context.Context, settings *model.AnchorSettings) (*model.AnchorSettings, error) {
	settings.PrepareDocuments()
	query := `INSERT INTO anchor_settings (` + settingsColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(user_id) DO UPDATE SET
			home_timezone=excluded.home_timezone, quiet_enabled=excluded.quiet_enabled,
			quiet_start=excluded.quiet_start, quiet_end=excluded.quiet_end,
			global_pause_until=excluded.global_pause_until,
			default_delivery_policy=excluded.default_delivery_policy,
			updated_at=excluded.updated_at
		RETURNING ` + settingsColumns

	updated := &model.AnchorSettings{}
	err := r.db.GetContext(ctx, updated, query,
		settings.UserID, settings.HomeTimezone, settings.QuietEnabled, settings.QuietStart,
		settings.QuietEnd, settings.GlobalPauseUntil, settings.DefaultDeliveryPolicy,
		settings.CreatedAt, settings.UpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("upsert Anchor settings: %w", err)
	}

	updated.HydrateDocuments()
	updated.HasPushoverCredentials = settings.HasPushoverCredentials
	updated.ConnectionHealth = settings.ConnectionHealth
	updated.ConnectionLastTestedAt = settings.ConnectionLastTestedAt

	return updated, nil
}

func (r *anchorRepository) DefaultDeliveryIntegration(ctx context.Context, userID, provider string) (*model.DeliveryIntegration, error) {
	integration := &model.DeliveryIntegration{}
	err := r.db.GetContext(ctx, integration, `SELECT `+integrationColumns+` FROM delivery_integrations
		WHERE user_id=$1 AND provider=$2 AND is_default=TRUE AND disabled_at IS NULL`, userID, provider)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAnchorSettingsNotFound
	case err != nil:
		return nil, fmt.Errorf("get default delivery integration: %w", err)
	default:
		return integration, nil
	}
}

func (r *anchorRepository) UpsertDeliveryIntegration(ctx context.Context, integration *model.DeliveryIntegration) error {
	result, err := r.db.ExecContext(ctx, `INSERT INTO delivery_integrations (`+integrationColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name,state=excluded.state,
		is_default=excluded.is_default,configuration_ciphertext=excluded.configuration_ciphertext,
		configuration_nonce=excluded.configuration_nonce,encryption_key_version=excluded.encryption_key_version,
		configuration_version=excluded.configuration_version,connection_health=excluded.connection_health,
		connection_last_tested_at=excluded.connection_last_tested_at,disabled_at=excluded.disabled_at,
		updated_at=excluded.updated_at WHERE delivery_integrations.user_id=excluded.user_id`,
		integration.ID, integration.UserID, integration.Provider, integration.Name, integration.State,
		integration.IsDefault, integration.ConfigurationCiphertext, integration.ConfigurationNonce,
		integration.EncryptionKeyVersion, integration.ConfigurationVersion, integration.ConnectionHealth,
		integration.ConnectionLastTestedAt, integration.DisabledAt, integration.CreatedAt, integration.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert delivery integration: %w", err)
	}
	return requireAffectedRows(result, ErrAnchorSettingsNotFound)
}

func (r *anchorRepository) DisableDeliveryIntegration(ctx context.Context, userID, provider string, at timestamp.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE delivery_integrations SET state='disabled',
		configuration_ciphertext=NULL,configuration_nonce=NULL,is_default=FALSE,
		disabled_at=$1,updated_at=$1 WHERE user_id=$2 AND provider=$3 AND is_default=TRUE`,
		at, userID, provider)
	if err != nil {
		return fmt.Errorf("disable delivery integration: %w", err)
	}
	return nil
}

func (r *anchorRepository) UpsertSettingsAndIntegration(
	ctx context.Context,
	settings *model.AnchorSettings,
	integration *model.DeliveryIntegration,
	clearCredentials bool,
) (*model.AnchorSettings, error) {
	settings.PrepareDocuments()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin settings and integration update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := `INSERT INTO anchor_settings (` + settingsColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(user_id) DO UPDATE SET home_timezone=excluded.home_timezone,
		quiet_enabled=excluded.quiet_enabled,quiet_start=excluded.quiet_start,
		quiet_end=excluded.quiet_end,global_pause_until=excluded.global_pause_until,
		default_delivery_policy=excluded.default_delivery_policy,updated_at=excluded.updated_at
		RETURNING ` + settingsColumns
	updated := &model.AnchorSettings{}
	if err := tx.GetContext(ctx, updated, query,
		settings.UserID, settings.HomeTimezone, settings.QuietEnabled, settings.QuietStart,
		settings.QuietEnd, settings.GlobalPauseUntil, settings.DefaultDeliveryPolicy,
		settings.CreatedAt, settings.UpdatedAt); err != nil {
		return nil, fmt.Errorf("upsert Anchor settings: %w", err)
	}
	if clearCredentials {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_integrations SET state='disabled',
			configuration_ciphertext=NULL,configuration_nonce=NULL,is_default=FALSE,
			disabled_at=$1,updated_at=$1 WHERE user_id=$2 AND provider='pushover'
			AND is_default=TRUE`, settings.UpdatedAt, settings.UserID); err != nil {
			return nil, fmt.Errorf("disable delivery integration: %w", err)
		}
	}
	if integration != nil {
		result, err := tx.ExecContext(ctx, `INSERT INTO delivery_integrations (`+integrationColumns+`)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
			ON CONFLICT(id) DO UPDATE SET name=excluded.name,state=excluded.state,
			is_default=excluded.is_default,configuration_ciphertext=excluded.configuration_ciphertext,
			configuration_nonce=excluded.configuration_nonce,encryption_key_version=excluded.encryption_key_version,
			configuration_version=excluded.configuration_version,connection_health=excluded.connection_health,
			connection_last_tested_at=excluded.connection_last_tested_at,disabled_at=excluded.disabled_at,
			updated_at=excluded.updated_at WHERE delivery_integrations.user_id=excluded.user_id`,
			integration.ID, integration.UserID, integration.Provider, integration.Name, integration.State,
			integration.IsDefault, integration.ConfigurationCiphertext, integration.ConfigurationNonce,
			integration.EncryptionKeyVersion, integration.ConfigurationVersion, integration.ConnectionHealth,
			integration.ConnectionLastTestedAt, integration.DisabledAt, integration.CreatedAt,
			integration.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("upsert delivery integration: %w", err)
		}
		if err := requireAffectedRows(result, ErrAnchorSettingsNotFound); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit settings and integration update: %w", err)
	}
	updated.HydrateDocuments()
	updated.HasPushoverCredentials = integration != nil && len(integration.ConfigurationCiphertext) != 0
	if integration != nil {
		updated.ConnectionHealth = integration.ConnectionHealth
		updated.ConnectionLastTestedAt = integration.ConnectionLastTestedAt
	} else {
		updated.ConnectionHealth = model.ConnectionUntested
	}
	return updated, nil
}

func (r *anchorRepository) CreateAutomation(ctx context.Context, automation *model.Automation) error {
	automation.PrepareDocuments()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin automation creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	policyID := automationPolicyID(automation.ID)
	if _, err := tx.ExecContext(ctx, `INSERT INTO notification_policies
		(id,user_id,timing_strategy,configuration,revision,created_at,updated_at)
		VALUES ($1,$2,'interval_count',$3,1,$4,$5)`, policyID, automation.UserID,
		automation.DeliveryPolicy, automation.CreatedAt, automation.UpdatedAt); err != nil {
		return fmt.Errorf("create automation policy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO notification_rules
		(id,user_id,feature_kind,state,policy_id,next_due_at,revision,created_at,updated_at)
		VALUES ($1,$2,'automation',$3,$4,$5,1,$6,$7)`, automation.ID, automation.UserID,
		automation.State, policyID, automation.NextDueAt, automation.CreatedAt, automation.UpdatedAt); err != nil {
		return fmt.Errorf("create automation rule: %w", err)
	}
	query := `INSERT INTO automations (id,user_id,name,state,delivery_policy,title,message,
		source_metadata,schedule_spec,next_due_at,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`
	_, err = tx.ExecContext(ctx, query, automationArgs(automation)...)
	if err != nil {
		return fmt.Errorf("create automation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit automation creation: %w", err)
	}

	return nil
}

func (r *anchorRepository) Automation(ctx context.Context, userID, automationID string) (*model.Automation, error) {
	automation := &model.Automation{}
	err := r.db.GetContext(ctx, automation, `SELECT `+automationColumns+` FROM `+r.automationRuntimeFrom()+` WHERE id=$1 AND user_id=$2`, automationID, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAutomationNotFound
	case err != nil:
		return nil, fmt.Errorf("get automation: %w", err)
	}
	automation.HydrateDocuments()

	return automation, nil
}

func (r *anchorRepository) Automations(ctx context.Context, input AutomationListQuery) (*AutomationListResult, error) {
	where, args := automationListWhere(input)

	var total int
	if err := r.db.GetContext(ctx, &total, r.db.Rebind(`SELECT COUNT(*) FROM `+r.automationRuntimeFrom()+` WHERE `+where), args...); err != nil {
		return nil, fmt.Errorf("count automations: %w", err)
	}

	boundary, boundaryArgs := automationListBoundary(input)
	if boundary != "" {
		where += " AND (" + boundary + ")"
		args = append(args, boundaryArgs...)
	}

	order := automationListOrder(input.Sort, input.Direction, input.Backward)
	args = append(args, input.Limit)
	query := `SELECT ` + automationColumns + ` FROM ` + r.automationRuntimeFrom() + ` WHERE ` + where + ` ORDER BY ` + order + ` LIMIT ?`

	var automations []*model.Automation
	if err := r.db.SelectContext(ctx, &automations, r.db.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("list automations: %w", err)
	}
	if input.Backward {
		slices.Reverse(automations)
	}
	hydrateAutomations(automations)

	return &AutomationListResult{Items: automations, Total: total}, nil
}

func (r *anchorRepository) AutomationsForRecompute(
	ctx context.Context,
	userID string,
	limit, offset int,
) ([]*model.Automation, error) {
	var automations []*model.Automation
	err := r.db.SelectContext(ctx, &automations, `SELECT `+automationColumns+` FROM `+r.automationRuntimeFrom()+`
		WHERE user_id=$1 ORDER BY id LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list automations for recompute: %w", err)
	}
	hydrateAutomations(automations)

	return automations, nil
}

func (r *anchorRepository) HasActiveScheduledRules(ctx context.Context, userID string) (bool, error) {
	var exists bool
	if err := r.db.GetContext(ctx, &exists,
		`SELECT EXISTS(SELECT 1 FROM notification_rules WHERE user_id=$1 AND state=$2 AND next_due_at IS NOT NULL)`,
		userID, model.AutomationStateActive,
	); err != nil {
		return false, fmt.Errorf("check active scheduled rules: %w", err)
	}
	return exists, nil
}

func (r *anchorRepository) UpdateAutomation(ctx context.Context, automation *model.Automation) (*model.Automation, error) {
	automation.PrepareDocuments()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin automation update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `UPDATE notification_rules SET state=$1,next_due_at=$2,
		revision=revision+1,updated_at=$3 WHERE id=$4 AND user_id=$5 AND feature_kind='automation'`,
		automation.State, automation.NextDueAt, automation.UpdatedAt, automation.ID, automation.UserID)
	switch {
	case err == nil:
		err = requireAffectedRows(result, ErrAutomationNotFound)
	case err != nil:
		return nil, fmt.Errorf("update automation rule: %w", err)
	}
	if errors.Is(err, ErrAutomationNotFound) {
		return nil, ErrAutomationNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE notification_policies SET configuration=$1,
		revision=revision+1,updated_at=$2 WHERE id=$3 AND user_id=$4`, automation.DeliveryPolicy,
		automation.UpdatedAt, automationPolicyID(automation.ID), automation.UserID); err != nil {
		return nil, fmt.Errorf("update automation policy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automations SET name=$1,title=$2,message=$3,
		source_metadata=$4,schedule_spec=$5 WHERE id=$6 AND user_id=$7`, automation.Name,
		automation.Title, automation.Message, automation.SourceMetadata, automation.Schedule,
		automation.ID, automation.UserID); err != nil {
		return nil, fmt.Errorf("update automation feature: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit automation update: %w", err)
	}

	return r.Automation(ctx, automation.UserID, automation.ID)
}

func (r *anchorRepository) DeleteAutomation(ctx context.Context, userID, automationID string) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin automation deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var policyID string
	if err := tx.GetContext(ctx, &policyID, `SELECT policy_id FROM notification_rules
		WHERE id=$1 AND user_id=$2 AND feature_kind='automation'`, automationID, userID); errors.Is(err, sql.ErrNoRows) {
		return ErrAutomationNotFound
	} else if err != nil {
		return fmt.Errorf("load automation rule for deletion: %w", err)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM automations WHERE id=$1 AND user_id=$2`, automationID, userID)
	if err != nil {
		return fmt.Errorf("delete automation: %w", err)
	}
	if err := requireAffectedRows(result, ErrAutomationNotFound); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_rules WHERE id=$1 AND user_id=$2`, automationID, userID); err != nil {
		return fmt.Errorf("delete automation rule: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_policies WHERE id=$1 AND user_id=$2`, policyID, userID); err != nil {
		return fmt.Errorf("delete automation policy: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit automation deletion: %w", err)
	}
	return nil
}

func (r *anchorRepository) DueAutomations(ctx context.Context, now timestamp.Time, limit int) ([]*model.Automation, error) {
	var automations []*model.Automation
	err := r.db.SelectContext(ctx, &automations, `SELECT `+automationColumns+` FROM `+r.automationRuntimeFrom()+`
		WHERE state=$1 AND next_due_at IS NOT NULL AND next_due_at <= $2
		AND EXISTS (SELECT 1 FROM delivery_integrations i WHERE i.user_id=automations.user_id
			AND i.provider='pushover' AND i.is_default=TRUE AND i.disabled_at IS NULL)
		ORDER BY next_due_at, id LIMIT $3`, model.AutomationStateActive, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list due reminders: %w", err)
	}
	hydrateAutomations(automations)

	return automations, nil
}

func (r *anchorRepository) UpdateAutomationNextDue(ctx context.Context, userID, automationID string, nextDueAt *timestamp.Time, updatedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_rules SET next_due_at=$1,
		revision=revision+1,updated_at=$2 WHERE id=$3 AND user_id=$4 AND feature_kind='automation'`,
		nextDueAt, updatedAt, automationID, userID)
	if err != nil {
		return fmt.Errorf("update automation next due: %w", err)
	}

	return requireAffectedRows(result, ErrAutomationNotFound)
}

func (r *anchorRepository) CompleteNextAutomation(
	ctx context.Context,
	automation *model.Automation,
	notification *model.Notification,
	expectedDueAt, expectedUpdatedAt timestamp.Time,
	nextDueAt *timestamp.Time,
	completedAt timestamp.Time,
) (*model.Automation, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin early completion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var hasOpenNotification bool
	if err := tx.GetContext(ctx, &hasOpenNotification, `SELECT EXISTS(
		SELECT 1 FROM notifications
		WHERE user_id=$1 AND automation_id=$2 AND state IN ($3,$4,$5)
	)`, automation.UserID, automation.ID, model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed); err != nil {
		return nil, fmt.Errorf("check early completion conflicts: %w", err)
	}
	if hasOpenNotification {
		return nil, ErrAutomationOpenNotification
	}

	var updatedID string
	err = tx.GetContext(ctx, &updatedID, `UPDATE notification_rules
		SET next_due_at=$1,revision=revision+1,updated_at=$2
		WHERE id=$3 AND user_id=$4 AND feature_kind='automation' AND state=$5 AND next_due_at=$6 AND updated_at=$7
		RETURNING id`,
		nextDueAt, completedAt, automation.ID, automation.UserID, model.AutomationStateActive,
		expectedDueAt, expectedUpdatedAt,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrAutomationConflict
	case err != nil:
		return nil, fmt.Errorf("advance automation after early completion: %w", err)
	}

	notification.PrepareDocuments()
	notification.StateChangedAt = completedAt
	query := `INSERT INTO notifications (` + notificationColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`
	if _, err := tx.ExecContext(ctx, query, notificationArgs(notification)...); err != nil {
		return nil, fmt.Errorf("create early-completed notification: %w", err)
	}
	if err := insertNotificationEvent(ctx, tx, notification.ID, notification.UserID, "created", "system", notification.CreatedAt, nil); err != nil {
		return nil, err
	}
	if err := insertNotificationEvent(ctx, tx, notification.ID, notification.UserID, "completed", "owner", completedAt, &model.NotificationEventDetails{
		Version: model.AnchorDocumentVersion,
		Attributes: map[string]any{
			"completed_early": true,
			"scheduled_for":   expectedDueAt.String(),
		},
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit early completion: %w", err)
	}

	notification.CompletedAt = &completedAt
	notification.CompletedEarly = true

	return r.Automation(ctx, automation.UserID, updatedID)
}

func (r *anchorRepository) CreateNotification(ctx context.Context, notification *model.Notification) error {
	notification.PrepareDocuments()
	notification.StateChangedAt = notification.CreatedAt
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin notification creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := `INSERT INTO notifications (` + notificationColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`
	if _, err := tx.ExecContext(ctx, query, notificationArgs(notification)...); err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	if err := insertNotificationEvent(ctx, tx, notification.ID, notification.UserID, "created", "system", notification.CreatedAt, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit notification creation: %w", err)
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
	if err := r.hydrateNotifications(ctx, []*model.Notification{notification}); err != nil {
		return nil, err
	}

	return notification, nil
}

func (r *anchorRepository) Notifications(ctx context.Context, input NotificationListQuery) (*NotificationListResult, error) {
	where, args := notificationListWhere(input, r.db.DriverName())

	var total int
	if err := r.db.GetContext(ctx, &total, r.db.Rebind(`SELECT COUNT(*) FROM notifications WHERE `+where), args...); err != nil {
		return nil, fmt.Errorf("count notifications: %w", err)
	}

	boundary, boundaryArgs := notificationListBoundary(input)
	if boundary != "" {
		where += " AND (" + boundary + ")"
		args = append(args, boundaryArgs...)
	}

	order := notificationListOrder(input.Sort, input.Direction, input.Backward)
	args = append(args, input.Limit)
	query := `SELECT ` + notificationColumns + ` FROM notifications WHERE ` + where + ` ORDER BY ` + order + ` LIMIT ?`

	var notifications []*model.Notification
	if err := r.db.SelectContext(ctx, &notifications, r.db.Rebind(query), args...); err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	if input.Backward {
		slices.Reverse(notifications)
	}
	if err := r.hydrateNotifications(ctx, notifications); err != nil {
		return nil, err
	}

	return &NotificationListResult{Items: notifications, Total: total}, nil
}

func (r *anchorRepository) LatestNotificationForAutomation(
	ctx context.Context,
	userID, automationID, excludedIdempotencyKey string,
) (*model.Notification, error) {
	return r.notification(
		ctx,
		`user_id=$1 AND automation_id=$2 AND (idempotency_key IS NULL OR idempotency_key<>$3)
		 ORDER BY created_at DESC LIMIT 1`,
		userID,
		automationID,
		excludedIdempotencyKey,
	)
}

func (r *anchorRepository) LatestNotificationForRule(ctx context.Context, userID, ruleID string) (*model.Notification, error) {
	return r.notification(ctx, `user_id=$1 AND rule_id=$2 ORDER BY created_at DESC LIMIT 1`, userID, ruleID)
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
		snoozed_until=?,state_changed_at=?,updated_at=?
		WHERE id=? AND user_id=? AND state IN (?)
		RETURNING `+notificationColumns,
		to, snoozedValue, at, at, notificationID, userID, fromValues,
	)
	if err != nil {
		return nil, fmt.Errorf("build notification state update: %w", err)
	}

	tx, txErr := r.db.BeginTxx(ctx, nil)
	if txErr != nil {
		return nil, fmt.Errorf("begin notification state update: %w", txErr)
	}
	defer func() { _ = tx.Rollback() }()
	updated := &model.Notification{}
	err = tx.GetContext(ctx, updated, r.db.Rebind(query), args...)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_ = tx.Rollback()
		existing, lookupErr := r.Notification(ctx, userID, notificationID)
		if lookupErr != nil {
			return nil, lookupErr
		}

		if existing.State == to || existing.Terminal() {
			alreadyEnded(ctx, existing, to)

			return existing, nil
		}

		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("update notification state: %w", err)
	}
	if err := insertNotificationEvent(ctx, tx, notificationID, userID, string(to), notificationEventActor(to), at, &model.NotificationEventDetails{
		Version: model.AnchorDocumentVersion, Note: note, SnoozedUntil: timestampString(snoozedUntil),
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit notification state update: %w", err)
	}
	if err := r.hydrateNotifications(ctx, []*model.Notification{updated}); err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *anchorRepository) EndAutomaticReminders(
	ctx context.Context,
	userID, notificationID string,
	expectedPromptCount int,
	at timestamp.Time,
) (*model.Notification, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin automatic reminder exhaustion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	updated := &model.Notification{}
	err = tx.GetContext(ctx, updated, `UPDATE notifications
		SET next_prompt_at=NULL,snoozed_until=NULL,updated_at=$1
		WHERE id=$2 AND user_id=$3 AND state=$4 AND prompt_count=$5
			AND next_prompt_at IS NOT NULL AND next_prompt_at <= $1
		RETURNING `+notificationColumns,
		at, notificationID, userID, model.NotificationActive, expectedPromptCount,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		existing, lookupErr := r.Notification(ctx, userID, notificationID)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if existing.State == model.NotificationActive && existing.NextPromptAt == nil &&
			existing.PromptCount == expectedPromptCount {
			return existing, nil
		}

		return nil, ErrNotificationConflict
	case err != nil:
		return nil, fmt.Errorf("end automatic reminders: %w", err)
	}

	if err := insertNotificationEvent(
		ctx,
		tx,
		notificationID,
		userID,
		"automatic_reminders_ended",
		"system",
		at,
		&model.NotificationEventDetails{
			Version: model.AnchorDocumentVersion,
			Attributes: map[string]any{
				"escalation_position": expectedPromptCount,
				"urgency":             updated.CurrentUrgency,
			},
		},
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit automatic reminder exhaustion: %w", err)
	}
	if err := r.hydrateNotifications(ctx, []*model.Notification{updated}); err != nil {
		return nil, err
	}

	return updated, nil
}

// SweepableNotifications lists what the sweeper has to act on: due prompts, passed
// deadlines, and inform notifications that are still open although Pushover has
// taken them, whatever their next prompt time. Work of equal standing comes in the
// order it was created.
func (r *anchorRepository) SweepableNotifications(ctx context.Context, now timestamp.Time, order WorkOrder, limit int) ([]*model.Notification, error) {
	var notifications []*model.Notification
	err := r.db.SelectContext(ctx, &notifications, `SELECT `+notificationColumns+` FROM notifications
		WHERE (
			((state IN ($1,$2) AND next_prompt_at IS NOT NULL AND next_prompt_at <= $4)
			 OR (state=$3 AND snoozed_until IS NOT NULL AND snoozed_until <= $4))
			AND NOT EXISTS (
				SELECT 1 FROM notification_deliveries
				WHERE notification_id=notifications.id
				AND (
					state IN ($5,$6)
					OR (
						state=$7
						AND provider_receipt IS NOT NULL
						AND (expires_at IS NULL OR expires_at > $4)
					)
				)
			)
		)
		OR (state IN ($1,$2,$3) AND deadline_at IS NOT NULL AND deadline_at <= $4)
		OR (state IN ($1,$2,$3) AND `+notificationResponseRequirementExpression(r.db.DriverName())+`=$9
			AND EXISTS (SELECT 1 FROM notification_deliveries WHERE notification_id=notifications.id AND state=$7))
		ORDER BY `+order.sqlPrefix("current_urgency")+`COALESCE(next_prompt_at,snoozed_until,deadline_at),created_at,id LIMIT $8`,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed, now,
		model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryAccepted, limit, model.ResponseInform)
	if err != nil {
		return nil, fmt.Errorf("list sweepable notifications: %w", err)
	}
	if err := r.hydrateNotifications(ctx, notifications); err != nil {
		return nil, err
	}

	return notifications, nil
}

func (r *anchorRepository) MarkConnectionHealth(ctx context.Context, userID string, health model.ConnectionHealth, testedAt timestamp.Time) error {
	result, err := r.db.ExecContext(ctx, `UPDATE delivery_integrations SET connection_health=$1,
		connection_last_tested_at=$2,updated_at=$2 WHERE user_id=$3 AND provider='pushover'
		AND is_default=TRUE AND disabled_at IS NULL`, health, testedAt, userID)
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
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin provider acknowledgment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	err = tx.GetContext(ctx, notification, `UPDATE notifications
		SET state=$1,state_changed_at=$2,next_prompt_at=$3,updated_at=$2
		WHERE id=$4 AND user_id=$5 AND state IN ($6,$7)
		RETURNING `+notificationColumns, state, acknowledgedAt, next, notificationID, userID,
		model.NotificationActive, model.NotificationQueued)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		existing, lookupErr := r.Notification(ctx, userID, notificationID)
		if lookupErr == nil {
			alreadyEnded(ctx, existing, state)
		}

		return existing, lookupErr
	case err != nil:
		return nil, fmt.Errorf("record provider acknowledgment: %w", err)
	}
	if err := insertNotificationEvent(ctx, tx, notificationID, userID, "provider_acknowledged", "provider", acknowledgedAt, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit provider acknowledgment: %w", err)
	}
	if err := r.hydrateNotifications(ctx, []*model.Notification{notification}); err != nil {
		return nil, err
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
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin notification suppression: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var ids []string
	err = tx.SelectContext(ctx, &ids, `UPDATE notifications SET state=$1,
		state_changed_at=$2,next_prompt_at=NULL,updated_at=$2
		WHERE user_id=$3 AND current_urgency<>$4 AND state IN ($5,$6,$7)
		RETURNING id`, model.NotificationSuppressed, pausedAt, userID, model.UrgencyEmergency,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed)
	if err != nil {
		return nil, fmt.Errorf("suppress active notifications for pause: %w", err)
	}
	for _, id := range ids {
		if err := insertNotificationEvent(ctx, tx, id, userID, "suppressed", "system", pausedAt, nil); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit notification suppression: %w", err)
	}
	return ids, nil
}

func (r *anchorRepository) CancelActiveNotifications(
	ctx context.Context,
	userID string,
	canceledAt timestamp.Time,
) ([]string, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin active notification cancellation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,
		canceled_at=$2,lease_owner=NULL,lease_expires_at=NULL,updated_at=$2
		WHERE user_id=$3 AND state IN ($4,$5,$6)
		  AND notification_id IN (
			SELECT id FROM notifications
			WHERE user_id=$3 AND state IN ($7,$8,$9)
		  )`,
		model.DeliveryCanceled, canceledAt, userID,
		model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryAccepted,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed,
	); err != nil {
		return nil, fmt.Errorf("cancel active notification deliveries: %w", err)
	}

	var ids []string
	err = tx.SelectContext(ctx, &ids, `UPDATE notifications SET state=$1,
		state_changed_at=$2,next_prompt_at=NULL,snoozed_until=NULL,updated_at=$2
		WHERE user_id=$3 AND state IN ($4,$5,$6)
		RETURNING id`, model.NotificationCanceled, canceledAt, userID,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed)
	if err != nil {
		return nil, fmt.Errorf("cancel active notifications: %w", err)
	}
	for _, id := range ids {
		if err := insertNotificationEvent(ctx, tx, id, userID, "canceled", "system", canceledAt, nil); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit active notification cancellation: %w", err)
	}

	return ids, nil
}

func automationArgs(automation *model.Automation) []any {
	return []any{
		automation.ID, automation.UserID, automation.Name, automation.State,
		automation.DeliveryPolicy, automation.Title, automation.Message,
		automation.SourceMetadata, automation.Schedule, automation.NextDueAt,
		automation.CreatedAt, automation.UpdatedAt,
	}
}

func automationPolicyID(automationID string) string {
	return "automation-policy:" + automationID
}

func hydrateAutomations(automations []*model.Automation) {
	for _, automation := range automations {
		automation.HydrateDocuments()
	}
}

func automationListWhere(input AutomationListQuery) (string, []any) {
	conditions := []string{"user_id=?"}
	args := []any{input.UserID}
	if input.Search != "" {
		conditions = append(conditions, `(LOWER(name) LIKE ? ESCAPE '\' OR LOWER(COALESCE(title, '')) LIKE ? ESCAPE '\')`)
		search := "%" + escapeLike(strings.ToLower(input.Search)) + "%"
		args = append(args, search, search)
	}
	if input.State != "" {
		conditions = append(conditions, "state=?")
		args = append(args, input.State)
	}
	if input.Status != "" {
		switch input.Status {
		case model.AutomationStatusActive:
			conditions = append(conditions, "state='active' AND next_due_at IS NOT NULL")
		case model.AutomationStatusPaused:
			conditions = append(conditions, "state='paused'")
		case model.AutomationStatusEnded:
			conditions = append(conditions, "state='active' AND next_due_at IS NULL")
		}
	}
	if input.ResponseRequirement != "" {
		conditions = append(conditions, "response_requirement=?")
		args = append(args, input.ResponseRequirement)
	}
	if input.Urgency != "" {
		conditions = append(conditions, "initial_urgency=?")
		args = append(args, input.Urgency)
	}
	if input.ScheduleKind != "" {
		conditions = append(conditions, "schedule_kind=?")
		args = append(args, input.ScheduleKind)
	}

	return strings.Join(conditions, " AND "), args
}

func automationListOrder(sortBy, direction string, backward bool) string {
	dueDirection := direction
	stateDirection := direction
	nameDirection := direction
	if backward {
		dueDirection = reverseDirection(dueDirection)
		stateDirection = reverseDirection(stateDirection)
		nameDirection = reverseDirection(nameDirection)
	}

	switch sortBy {
	case sortName:
		return "LOWER(name) " + nameDirection + ", id " + nameDirection
	case notificationSortState:
		tieDirection := sortAscending
		if backward {
			tieDirection = sortDescending
		}
		return automationStateRankExpression() + " " + stateDirection +
			", LOWER(name) " + tieDirection + ", id " + tieDirection
	case "status":
		tieDirection := sortAscending
		if backward {
			tieDirection = sortDescending
		}
		return automationStatusRankExpression() + " " + stateDirection +
			", LOWER(name) " + tieDirection + ", id " + tieDirection
	default:
		tierDirection := sortAscending
		tieDirection := sortAscending
		if backward {
			tierDirection = sortDescending
			tieDirection = sortDescending
		}
		return automationNextTierExpression() + " " + tierDirection +
			", next_due_at " + dueDirection + ", LOWER(name) " + tieDirection + ", id " + tieDirection
	}
}

func automationListBoundary(input AutomationListQuery) (string, []any) {
	if input.Boundary == nil {
		return "", nil
	}

	forward := !input.Backward
	switch input.Sort {
	case sortName:
		operator := orderedOperator(input.Direction, forward)
		return `(LOWER(name) ` + operator + ` ? OR (LOWER(name)=? AND id ` + operator + ` ?))`,
			[]any{input.Boundary.Name, input.Boundary.Name, input.Boundary.ID}
	case notificationSortState:
		operator := orderedOperator(input.Direction, forward)
		tieOperator := orderedOperator("asc", forward)
		rank := automationStateRankExpression()
		return `(` + rank + ` ` + operator + ` ? OR (` + rank + `=? AND
			(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))`,
			[]any{input.Boundary.StateRank, input.Boundary.StateRank, input.Boundary.Name, input.Boundary.Name, input.Boundary.ID}
	case "status":
		operator := orderedOperator(input.Direction, forward)
		tieOperator := orderedOperator("asc", forward)
		rank := automationStatusRankExpression()
		return `(` + rank + ` ` + operator + ` ? OR (` + rank + `=? AND
			(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))`,
			[]any{input.Boundary.StatusRank, input.Boundary.StatusRank, input.Boundary.Name, input.Boundary.Name, input.Boundary.ID}
	default:
		return automationNextBoundary(input, forward)
	}
}

func automationNextBoundary(input AutomationListQuery, forward bool) (string, []any) {
	tierOperator := orderedOperator("asc", forward)
	tieOperator := orderedOperator("asc", forward)
	tier := automationNextTierExpression()
	boundary := input.Boundary

	if boundary.Tier != 0 || boundary.NextDueAt == nil {
		return `(` + tier + ` ` + tierOperator + ` ? OR (` + tier + `=? AND
			(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))`,
			[]any{boundary.Tier, boundary.Tier, boundary.Name, boundary.Name, boundary.ID}
	}

	dueOperator := orderedOperator(input.Direction, forward)
	return `(` + tier + ` ` + tierOperator + ` ? OR (` + tier + `=? AND
		(next_due_at ` + dueOperator + ` ? OR (next_due_at=? AND
		(LOWER(name) ` + tieOperator + ` ? OR (LOWER(name)=? AND id ` + tieOperator + ` ?))))))`,
		[]any{boundary.Tier, boundary.Tier, boundary.NextDueAt, boundary.NextDueAt, boundary.Name, boundary.Name, boundary.ID}
}

func automationNextTierExpression() string {
	return `CASE
		WHEN state='active' AND next_due_at IS NOT NULL THEN 0
		WHEN state='active' THEN 1
		ELSE 2
	END`
}

func automationStateRankExpression() string {
	return `CASE WHEN state='active' THEN 0 ELSE 1 END`
}

func automationStatusRankExpression() string {
	return `CASE
		WHEN state='active' AND next_due_at IS NOT NULL THEN 0
		WHEN state='active' THEN 1
		ELSE 2
	END`
}

func orderedOperator(direction string, forward bool) string {
	if (direction == directionAsc) == forward {
		return ">"
	}
	return "<"
}

func reverseDirection(direction string) string {
	if direction == directionAsc {
		return "desc"
	}
	return "asc"
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	return strings.ReplaceAll(value, `_`, `\_`)
}

func notificationListWhere(input NotificationListQuery, driverName string) (string, []any) {
	conditions := []string{"user_id=?"}
	args := []any{input.UserID}

	switch input.StatusGroup {
	case "needs_attention":
		conditions = append(conditions, "state IN ('queued','active','snoozed')")
	case "history":
		conditions = append(conditions, "state IN ('sent','acknowledged','completed','skipped','missed','suppressed','delivery_failed','canceled')")
	}
	if input.Search != "" {
		search := "%" + escapeLike(strings.ToLower(input.Search)) + "%"
		conditions = append(conditions, `(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(message) LIKE ? ESCAPE '\')`)
		args = append(args, search, search)
	}
	if input.State != "" {
		conditions = append(conditions, "state=?")
		args = append(args, input.State)
	}
	if input.Origin != "" {
		conditions = append(conditions, "origin=?")
		args = append(args, input.Origin)
	}
	if input.ResponseRequirement != "" {
		conditions = append(conditions, notificationResponseRequirementExpression(driverName)+"=?")
		args = append(args, input.ResponseRequirement)
	}
	if input.Urgency != "" {
		conditions = append(conditions, "current_urgency=?")
		args = append(args, input.Urgency)
	}
	if input.AutomationID != "" {
		conditions = append(conditions, "automation_id=?")
		args = append(args, input.AutomationID)
	}
	if input.ReminderID != "" {
		conditions = append(conditions, "rule_id=? AND origin='reminder'")
		args = append(args, input.ReminderID)
	}
	if input.DueFrom != nil {
		conditions = append(conditions, "due_at>=?")
		args = append(args, input.DueFrom)
	}
	if input.DueTo != nil {
		conditions = append(conditions, "due_at<?")
		args = append(args, input.DueTo)
	}
	if input.ResolvedFrom != nil {
		conditions = append(conditions, "state_changed_at>=?")
		args = append(args, input.ResolvedFrom)
	}
	if input.ResolvedTo != nil {
		conditions = append(conditions, "state_changed_at<?")
		args = append(args, input.ResolvedTo)
	}

	return strings.Join(conditions, " AND "), args
}

func notificationResponseRequirementExpression(driverName string) string {
	if driverName == postgresDriverName {
		return "(policy_snapshot->>'response_requirement')"
	}

	return "json_extract(policy_snapshot, '$.response_requirement')"
}

func notificationListOrder(sortBy, direction string, backward bool) string {
	primaryDirection := direction
	tieDirection := direction
	if backward {
		primaryDirection = reverseDirection(primaryDirection)
		tieDirection = reverseDirection(tieDirection)
	}

	switch sortBy {
	case "title":
		return "LOWER(title) " + primaryDirection + ", id " + tieDirection
	case "state":
		return "state " + primaryDirection + ", LOWER(title) " + tieDirection + ", id " + tieDirection
	case sortDueAt:
		return "due_at " + primaryDirection + ", LOWER(title) " + tieDirection + ", id " + tieDirection
	case "next_action":
		return notificationNextActionExpression() + " " + primaryDirection +
			", due_at " + primaryDirection + ", LOWER(title) " + tieDirection + ", id " + tieDirection
	default:
		return "state_changed_at " + primaryDirection + ", LOWER(title) " + tieDirection + ", id " + tieDirection
	}
}

func notificationListBoundary(input NotificationListQuery) (string, []any) {
	if input.Boundary == nil {
		return "", nil
	}

	forward := !input.Backward
	operator := orderedOperator(input.Direction, forward)
	boundary := input.Boundary

	switch input.Sort {
	case "title":
		return `(LOWER(title) ` + operator + ` ? OR (LOWER(title)=? AND id ` + operator + ` ?))`,
			[]any{boundary.Title, boundary.Title, boundary.ID}
	case "state":
		return `(state ` + operator + ` ? OR (state=? AND
			(LOWER(title) ` + operator + ` ? OR (LOWER(title)=? AND id ` + operator + ` ?))))`,
			[]any{boundary.State, boundary.State, boundary.Title, boundary.Title, boundary.ID}
	case "next_action":
		primary := notificationNextActionExpression()
		return `(` + primary + ` ` + operator + ` ? OR (` + primary + `=? AND
			(due_at ` + operator + ` ? OR (due_at=? AND
			(LOWER(title) ` + operator + ` ? OR (LOWER(title)=? AND id ` + operator + ` ?))))))`,
			[]any{boundary.PrimaryAt, boundary.PrimaryAt, boundary.DueAt, boundary.DueAt, boundary.Title, boundary.Title, boundary.ID}
	case sortDueAt:
		return `(due_at ` + operator + ` ? OR (due_at=? AND
			(LOWER(title) ` + operator + ` ? OR (LOWER(title)=? AND id ` + operator + ` ?))))`,
			[]any{boundary.PrimaryAt, boundary.PrimaryAt, boundary.Title, boundary.Title, boundary.ID}
	default:
		return `(state_changed_at ` + operator + ` ? OR (state_changed_at=? AND
			(LOWER(title) ` + operator + ` ? OR (LOWER(title)=? AND id ` + operator + ` ?))))`,
			[]any{boundary.PrimaryAt, boundary.PrimaryAt, boundary.Title, boundary.Title, boundary.ID}
	}
}

func notificationNextActionExpression() string {
	return `COALESCE(
		(SELECT MIN(delivery.next_attempt_at) FROM notification_deliveries AS delivery
			WHERE delivery.notification_id=notifications.id AND delivery.state IN ('queued','claimed')),
		snoozed_until, next_prompt_at, due_at)`
}

func notificationArgs(notification *model.Notification) []any {
	return []any{
		notification.ID, notification.PublicID, notification.UserID, notification.Origin,
		notification.AutomationID, notification.RuleID, notification.OccurrenceKey,
		notification.IsTest, notification.IdempotencyKey,
		notification.CanonicalRequestHash, notification.Title, notification.Message,
		notification.SourceMetadata, notification.PolicySnapshot, notification.CurrentUrgency,
		notification.State, notification.StateChangedAt, notification.ConfiguredTimezone,
		notification.DueAt, notification.DeadlineAt, notification.SnoozedUntil,
		notification.PromptCount, notification.AttemptCount, notification.NextPromptAt,
		notification.ScheduleState,
		notification.CreatedAt, notification.UpdatedAt,
	}
}

type notificationEventRow struct {
	NotificationID string                         `db:"notification_id"`
	EventType      string                         `db:"event_type"`
	OccurredAt     timestamp.Time                 `db:"occurred_at"`
	Details        model.NotificationEventDetails `db:"details"`
}

type notificationRetryRow struct {
	ID             string              `db:"id"`
	NotificationID string              `db:"notification_id"`
	State          model.DeliveryState `db:"state"`
	NextAttemptAt  timestamp.Time      `db:"next_attempt_at"`
	ProviderState  model.ProviderState `db:"provider_state"`
}

type deliveryErrorRow struct {
	DeliveryID    string  `db:"delivery_id"`
	SafeErrorCode *string `db:"safe_error_code"`
}

func (r *anchorRepository) hydrateNotifications(ctx context.Context, notifications []*model.Notification) error {
	if len(notifications) == 0 {
		return nil
	}
	byID := make(map[string]*model.Notification, len(notifications))
	ids := make([]string, 0, len(notifications))
	for _, notification := range notifications {
		notification.HydrateDocuments()
		if notification.Origin == model.NotificationOriginReminder && notification.RuleID != nil {
			notification.ReminderID = notification.RuleID
		}
		byID[notification.ID] = notification
		ids = append(ids, notification.ID)
	}
	query, args, err := sqlx.In(`SELECT notification_id,event_type,occurred_at,details
		FROM notification_events WHERE notification_id IN (?)
		AND event_type IN ('prompted','acknowledged','provider_acknowledged','completed','skipped','missed','suppressed','automatic_reminders_ended')
		ORDER BY occurred_at,id`, ids)
	if err != nil {
		return fmt.Errorf("build notification event hydration query: %w", err)
	}
	var events []notificationEventRow
	if err := r.db.SelectContext(ctx, &events, r.db.Rebind(query), args...); err != nil {
		return fmt.Errorf("hydrate notification events: %w", err)
	}
	for _, event := range events {
		notification := byID[event.NotificationID]
		switch event.EventType {
		case "prompted":
			value := event.OccurredAt
			notification.LastPromptedAt = &value
		case "acknowledged", "provider_acknowledged":
			value := event.OccurredAt
			notification.AcknowledgedAt = &value
		case "completed":
			value := event.OccurredAt
			notification.CompletedAt = &value
			if completedEarly, ok := event.Details.Attributes["completed_early"].(bool); ok {
				notification.CompletedEarly = completedEarly
			}
		case "skipped":
			value := event.OccurredAt
			notification.SkippedAt = &value
			notification.SkipNote = event.Details.Note
		case "missed":
			value := event.OccurredAt
			notification.MissedAt = &value
		case "suppressed":
			value := event.OccurredAt
			notification.SuppressedAt = &value
		case "automatic_reminders_ended":
			value := event.OccurredAt
			notification.AutomaticRemindersEndedAt = &value
		}
	}
	for _, notification := range notifications {
		if notification.State != model.NotificationActive || notification.NextPromptAt != nil ||
			notification.SnoozedUntil != nil {
			notification.AutomaticRemindersEndedAt = nil
		}
	}

	retryQuery, retryArgs, err := sqlx.In(`SELECT id,notification_id,state,next_attempt_at,provider_state
		FROM notification_deliveries
		WHERE notification_id IN (?) AND state IN (?,?,?)
		ORDER BY notification_id,cycle DESC`,
		ids, model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryFailed)
	if err != nil {
		return fmt.Errorf("build notification retry hydration query: %w", err)
	}
	var retries []notificationRetryRow
	if err := r.db.SelectContext(ctx, &retries, r.db.Rebind(retryQuery), retryArgs...); err != nil {
		return fmt.Errorf("hydrate notification delivery retries: %w", err)
	}
	deliveryIDs := make([]string, 0, len(retries))
	seenNotifications := make(map[string]struct{}, len(retries))
	retryByDeliveryID := make(map[string]notificationRetryRow, len(retries))
	for _, retry := range retries {
		if _, seen := seenNotifications[retry.NotificationID]; seen {
			continue
		}
		seenNotifications[retry.NotificationID] = struct{}{}
		if retry.State == model.DeliveryQueued || retry.State == model.DeliveryClaimed {
			nextAttemptAt := retry.NextAttemptAt
			byID[retry.NotificationID].NextDeliveryAttemptAt = &nextAttemptAt
		}
		if retry.ProviderState.LastErrorCode != nil {
			byID[retry.NotificationID].LastDeliveryErrorCode = retry.ProviderState.LastErrorCode
		}
		deliveryIDs = append(deliveryIDs, retry.ID)
		retryByDeliveryID[retry.ID] = retry
	}
	if len(deliveryIDs) == 0 {
		return nil
	}

	errorQuery, errorArgs, err := sqlx.In(`SELECT delivery_id,safe_error_code
		FROM notification_delivery_attempts
		WHERE delivery_id IN (?) AND safe_error_code IS NOT NULL
		ORDER BY delivery_id,attempt_number DESC`, deliveryIDs)
	if err != nil {
		return fmt.Errorf("build notification retry error hydration query: %w", err)
	}
	var deliveryErrors []deliveryErrorRow
	if err := r.db.SelectContext(ctx, &deliveryErrors, r.db.Rebind(errorQuery), errorArgs...); err != nil {
		return fmt.Errorf("hydrate notification retry errors: %w", err)
	}
	seenDeliveries := make(map[string]struct{}, len(deliveryErrors))
	for _, deliveryError := range deliveryErrors {
		if _, seen := seenDeliveries[deliveryError.DeliveryID]; seen {
			continue
		}
		seenDeliveries[deliveryError.DeliveryID] = struct{}{}
		retry, ok := retryByDeliveryID[deliveryError.DeliveryID]
		if !ok {
			continue
		}
		if notification := byID[retry.NotificationID]; notification != nil {
			if retry.ProviderState.RecoveryActive {
				notification.DeliveryRetryExpiresAt = retry.ProviderState.RetryExpiresAt
			}
			if notification.LastDeliveryErrorCode == nil {
				notification.LastDeliveryErrorCode = deliveryError.SafeErrorCode
			}
		}
	}

	return nil
}

// alreadyEnded records that a change came after the notification had ended, or had
// been made before: the call succeeds and changes nothing.
func alreadyEnded(ctx context.Context, existing *model.Notification, wanted model.NotificationState) {
	existing.Unchanged = true
	decision.Record(ctx, decision.New(vocabulary.DuplicateIgnored, "already_ended",
		decision.ID("notification_id", existing.ID), decision.Name("state", string(existing.State)), decision.Name("wanted", string(wanted))))
}

func insertNotificationEvent(
	ctx context.Context,
	tx *sqlx.Tx,
	notificationID, userID, eventType, actorType string,
	at timestamp.Time,
	details *model.NotificationEventDetails,
) error {
	value := model.NotificationEventDetails{Version: model.AnchorDocumentVersion}
	if details != nil {
		value = *details
		if value.Version == 0 {
			value.Version = model.AnchorDocumentVersion
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO notification_events
		(id,notification_id,user_id,event_type,actor_type,occurred_at,details,created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$6)`,
		uuid.NewString(), notificationID, userID, eventType, actorType, at, value)
	if err != nil {
		return fmt.Errorf("record notification event: %w", err)
	}
	return nil
}

func notificationEventActor(state model.NotificationState) string {
	switch state {
	case model.NotificationAcknowledged, model.NotificationCompleted,
		model.NotificationSkipped, model.NotificationSnoozed:
		return "owner"
	default:
		return "system"
	}
}

func timestampString(value *timestamp.Time) *string {
	if value == nil {
		return nil
	}
	encoded := value.String()
	return &encoded
}

// NewNotificationID returns an id and a public id. The id is a UUIDv7: within one
// process each is greater than the one before, also inside one millisecond, so it
// puts notifications of the same second in the order they were created. The public
// id is part of the response link and stays random.
func NewNotificationID() (string, string) {
	return uuid.Must(uuid.NewV7()).String(), uuid.NewString()
}
