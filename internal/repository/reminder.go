package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/metrics"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

var (
	ErrReminderNotFound       = errors.New("reminder not found")
	ErrReminderDeleted        = errors.New("reminder was deleted")
	ErrBirthdayPolicyNotFound = errors.New("birthday policy not found")
	ErrInvalidReminderRecord  = errors.New("invalid reminder persistence record")
)

const reminderColumns = `id,user_id,kind,name,state,next_due_at,schedule_due_at,has_active_occurrence,message,due_at,
	birth_month,birth_day,birth_year,expiration_date,expiration_date_precision,occurrence_generation,policy_configuration,revision,created_at,updated_at`

type ReminderListQuery struct {
	UserID    string
	Kind      model.ReminderKind
	Status    model.AutomationStatus
	Search    string
	Sort      string
	Direction string
	Limit     int
	Backward  bool
	Boundary  *ReminderListBoundary
}

type ReminderListBoundary struct {
	PrimaryAt timestamp.Time
	Date      string
	ID        string
}

type ReminderListResult struct {
	Items []*model.Reminder
	Total int
}

type reminderRow struct {
	ID                      string                         `db:"id"`
	UserID                  string                         `db:"user_id"`
	Kind                    model.ReminderKind             `db:"kind"`
	Name                    string                         `db:"name"`
	State                   model.AutomationState          `db:"state"`
	NextDueAt               *timestamp.Time                `db:"next_due_at"`
	ScheduleDueAt           *timestamp.Time                `db:"schedule_due_at"`
	HasActiveOccurrence     bool                           `db:"has_active_occurrence"`
	Message                 *string                        `db:"message"`
	DueAt                   *timestamp.Time                `db:"due_at"`
	BirthMonth              *int                           `db:"birth_month"`
	BirthDay                *int                           `db:"birth_day"`
	BirthYear               *int                           `db:"birth_year"`
	ExpirationDate          *string                        `db:"expiration_date"`
	ExpirationDatePrecision *model.ExpirationDatePrecision `db:"expiration_date_precision"`
	OccurrenceGeneration    int                            `db:"occurrence_generation"`
	PolicyConfig            sql.NullString                 `db:"policy_configuration"`
	Revision                int                            `db:"revision"`
	CreatedAt               timestamp.Time                 `db:"created_at"`
	UpdatedAt               timestamp.Time                 `db:"updated_at"`
}

type reminderGetter interface {
	GetContext(ctx context.Context, dest any, query string, args ...any) error
}

func reminderRuntimeFrom() string {
	return `(SELECT r.id,r.user_id,'one_time' AS kind,o.name,r.state,r.next_due_at,
		r.next_due_at AS schedule_due_at,FALSE AS has_active_occurrence,
		o.message,o.due_at,NULL AS birth_month,NULL AS birth_day,NULL AS birth_year,
		NULL AS expiration_date,NULL AS expiration_date_precision,0 AS occurrence_generation,
		p.configuration AS policy_configuration,r.revision,r.created_at,r.updated_at
		FROM notification_rules r
		JOIN one_off_reminders o ON o.rule_id=r.id AND o.user_id=r.user_id
		JOIN notification_policies p ON p.id=r.policy_id AND p.user_id=r.user_id
		WHERE r.feature_kind='one_time'
		UNION ALL
		SELECT r.id,r.user_id,'birthday' AS kind,b.name,r.state,r.next_due_at,
		r.next_due_at AS schedule_due_at,FALSE AS has_active_occurrence,
		NULL AS message,NULL AS due_at,b.birth_month,b.birth_day,b.birth_year,
		NULL AS expiration_date,NULL AS expiration_date_precision,0 AS occurrence_generation,
		NULL AS policy_configuration,r.revision,r.created_at,r.updated_at
		FROM notification_rules r
		JOIN birthdays b ON b.rule_id=r.id AND b.user_id=r.user_id
		WHERE r.feature_kind='birthday'
		UNION ALL
		SELECT r.id,r.user_id,'expiration' AS kind,e.name,r.state,
		COALESCE(r.next_due_at,(SELECT n.next_prompt_at FROM notifications n
			WHERE n.rule_id=r.id AND n.occurrence_key='expiration:' || e.occurrence_generation
			AND n.state IN ('queued','active','snoozed') ORDER BY n.created_at DESC LIMIT 1)) AS next_due_at,
		r.next_due_at AS schedule_due_at,
		EXISTS(SELECT 1 FROM notifications n WHERE n.rule_id=r.id
			AND n.occurrence_key='expiration:' || e.occurrence_generation
			AND n.state IN ('queued','active','snoozed')) AS has_active_occurrence,
		NULL AS message,NULL AS due_at,NULL AS birth_month,NULL AS birth_day,NULL AS birth_year,
		CAST(e.expiration_date AS TEXT) AS expiration_date,e.date_precision AS expiration_date_precision,
		e.occurrence_generation,p.configuration AS policy_configuration,
		r.revision,r.created_at,r.updated_at
		FROM notification_rules r
		JOIN expirations e ON e.rule_id=r.id AND e.user_id=r.user_id
		JOIN notification_policies p ON p.id=r.policy_id AND p.user_id=r.user_id
		WHERE r.feature_kind='expiration') reminders`
}

func (r *anchorRepository) Reminder(ctx context.Context, userID, reminderID string) (*model.Reminder, error) {
	return getReminder(ctx, r.db, userID, reminderID)
}

func getReminder(ctx context.Context, getter reminderGetter, userID, reminderID string) (*model.Reminder, error) {
	row := &reminderRow{}

	err := getter.GetContext(ctx, row, `SELECT `+reminderColumns+` FROM `+reminderRuntimeFrom()+
		` WHERE id=$1 AND user_id=$2`, reminderID, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrReminderNotFound
	case err != nil:
		return nil, fmt.Errorf("get reminder: %w", err)
	}

	return hydrateReminderRow(row)
}

func hydrateReminderRow(row *reminderRow) (*model.Reminder, error) {
	reminder := &model.Reminder{
		ID: row.ID, UserID: row.UserID, Kind: row.Kind, Name: row.Name, State: row.State,
		NextDueAt: row.NextDueAt, Message: row.Message, DueAt: row.DueAt,
		ScheduleDueAt: row.ScheduleDueAt, HasActiveOccurrence: row.HasActiveOccurrence,
		BirthMonth: row.BirthMonth, BirthDay: row.BirthDay, BirthYear: row.BirthYear,
		ExpirationDate: row.ExpirationDate, ExpirationDatePrecision: row.ExpirationDatePrecision,
		OccurrenceGeneration: row.OccurrenceGeneration,
		Revision:             row.Revision, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if row.PolicyConfig.Valid && row.Kind == model.ReminderKindExpiration {
		policy := &model.ExpirationPolicy{}
		if err := policy.Scan(row.PolicyConfig.String); err != nil {
			return nil, fmt.Errorf("decode expiration policy: %w", err)
		}

		reminder.ExpirationPolicy = policy
	} else if row.PolicyConfig.Valid {
		policy := &model.DeliveryPolicy{}
		if err := policy.Scan(row.PolicyConfig.String); err != nil {
			return nil, fmt.Errorf("decode reminder policy: %w", err)
		}

		reminder.Policy = policy
	}

	reminder.Hydrate()

	return reminder, nil
}

func (r *anchorRepository) ReminderByIdempotency(
	ctx context.Context,
	userID, key, requestHash string,
) (*model.Reminder, bool, error) {
	var row struct {
		Hash       string          `db:"canonical_request_hash"`
		ReminderID *string         `db:"reminder_id"`
		DeletedAt  *timestamp.Time `db:"deleted_at"`
	}

	err := r.db.GetContext(ctx, &row, `SELECT canonical_request_hash,reminder_id,deleted_at
		FROM reminder_create_idempotency WHERE user_id=$1 AND idempotency_key=$2`, userID, key)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("get reminder idempotency record: %w", err)
	case row.Hash != requestHash:
		return nil, false, ErrIdempotencyConflict
	case row.ReminderID == nil || row.DeletedAt != nil:
		return nil, false, ErrReminderDeleted
	}

	reminder, err := r.Reminder(ctx, userID, *row.ReminderID)
	if err != nil {
		return nil, false, err
	}

	return reminder, true, nil
}

func (r *anchorRepository) CreateReminder(
	ctx context.Context,
	reminder *model.Reminder,
	policyID, idempotencyKey, requestHash string,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reminder creation: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := createReminderPolicy(ctx, tx, reminder, policyID); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO notification_rules
		(id,user_id,feature_kind,state,policy_id,next_due_at,revision,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,1,$7,$8)`, reminder.ID, reminder.UserID, reminder.Kind,
		reminder.State, policyID, reminder.NextDueAt, reminder.CreatedAt, reminder.UpdatedAt); err != nil {
		return fmt.Errorf("create reminder rule: %w", err)
	}

	switch reminder.Kind {
	case model.ReminderKindOneTime:
		if _, err := tx.ExecContext(ctx, `INSERT INTO one_off_reminders
			(rule_id,user_id,name,message,due_at,created_at,updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, reminder.ID, reminder.UserID, reminder.Name,
			*reminder.Message, *reminder.DueAt, reminder.CreatedAt, reminder.UpdatedAt); err != nil {
			return fmt.Errorf("create one-time reminder: %w", err)
		}
	case model.ReminderKindBirthday:
		if reminder.Birthday == nil {
			return fmt.Errorf("%w: birthday date is required", ErrInvalidReminderRecord)
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO birthdays
			(rule_id,user_id,name,birth_month,birth_day,birth_year,created_at,updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, reminder.ID, reminder.UserID, reminder.Name,
			reminder.Birthday.Month, reminder.Birthday.Day, reminder.Birthday.Year,
			reminder.CreatedAt, reminder.UpdatedAt); err != nil {
			return fmt.Errorf("create birthday reminder: %w", err)
		}
	case model.ReminderKindExpiration:
		if reminder.ExpirationDate == nil || reminder.ExpirationDatePrecision == nil || reminder.ExpirationPolicy == nil {
			return fmt.Errorf("%w: expiration definition is required", ErrInvalidReminderRecord)
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO expirations
			(rule_id,user_id,name,expiration_date,date_precision,occurrence_generation,created_at,updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, reminder.ID, reminder.UserID, reminder.Name,
			*reminder.ExpirationDate, *reminder.ExpirationDatePrecision, reminder.OccurrenceGeneration,
			reminder.CreatedAt, reminder.UpdatedAt); err != nil {
			return fmt.Errorf("create expiration reminder: %w", err)
		}
	default:
		return fmt.Errorf("%w: unsupported kind %q", ErrInvalidReminderRecord, reminder.Kind)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO reminder_create_idempotency
		(user_id,idempotency_key,canonical_request_hash,reminder_id,created_at)
		VALUES ($1,$2,$3,$4,$5)`, reminder.UserID, idempotencyKey, requestHash,
		reminder.ID, reminder.CreatedAt); err != nil {
		return fmt.Errorf("create reminder idempotency record: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reminder creation: %w", err)
	}

	return nil
}

func createReminderPolicy(ctx context.Context, tx *sqlx.Tx, reminder *model.Reminder, policyID string) error {
	switch reminder.Kind {
	case model.ReminderKindOneTime:
		if reminder.Policy == nil {
			return fmt.Errorf("%w: one-time policy is required", ErrInvalidReminderRecord)
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at)
			VALUES ($1,$2,'interval_count',$3,1,$4,$5)`, policyID, reminder.UserID,
			*reminder.Policy, reminder.CreatedAt, reminder.UpdatedAt); err != nil {
			return fmt.Errorf("create reminder policy: %w", err)
		}
	case model.ReminderKindExpiration:
		if reminder.ExpirationPolicy == nil {
			return fmt.Errorf("%w: expiration policy is required", ErrInvalidReminderRecord)
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO notification_policies
			(id,user_id,timing_strategy,configuration,revision,created_at,updated_at)
			VALUES ($1,$2,'calendar_steps',$3,1,$4,$5)`, policyID, reminder.UserID,
			*reminder.ExpirationPolicy, reminder.CreatedAt, reminder.UpdatedAt); err != nil {
			return fmt.Errorf("create expiration policy: %w", err)
		}
	case model.ReminderKindBirthday:
	}

	return nil
}

func (r *anchorRepository) Reminders(ctx context.Context, input ReminderListQuery) (*ReminderListResult, error) {
	conditions := []string{"user_id=?"}

	args := []any{input.UserID}
	if input.Kind != "" {
		conditions = append(conditions, "kind=?")
		args = append(args, input.Kind)
	}

	if input.Status != "" {
		switch input.Status {
		case model.AutomationStatusActive:
			conditions = append(conditions, "state='active' AND (kind='birthday' OR next_due_at IS NOT NULL OR has_active_occurrence)")
		case model.AutomationStatusPaused:
			conditions = append(conditions, "state='paused'")
		case model.AutomationStatusEnded:
			conditions = append(conditions, "kind IN ('one_time','expiration') AND state='active' AND next_due_at IS NULL AND NOT has_active_occurrence")
		}
	}

	if input.Search != "" {
		conditions = append(conditions, `LOWER(name) LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(strings.ToLower(input.Search))+"%")
	}

	where := strings.Join(conditions, " AND ")

	var total int
	if err := r.db.GetContext(ctx, &total, r.db.Rebind(`SELECT COUNT(*) FROM `+reminderRuntimeFrom()+` WHERE `+where), args...); err != nil {
		return nil, fmt.Errorf("count reminders: %w", err)
	}

	column := "created_at"

	switch input.Sort {
	case sortDueAt:
		column = sortDueAt
	case "expiration_date":
		// Month-only dates are displayed and counted from the first of the
		// month, although their delivery schedule uses the last day.
		column = `(CASE WHEN expiration_date_precision='month'
			THEN SUBSTR(expiration_date,1,7) || '-01' ELSE expiration_date END)`
	}

	if input.Boundary != nil {
		operator := orderedOperator(input.Direction, !input.Backward)

		var value any = input.Boundary.PrimaryAt
		if input.Sort == "expiration_date" {
			value = input.Boundary.Date
		}

		where += ` AND (` + column + ` ` + operator + ` ? OR (` + column + `=? AND id ` + operator + ` ?))`

		args = append(args, value, value, input.Boundary.ID)
	}

	direction := sortDescending
	if input.Direction == directionAsc {
		direction = sortAscending
	}

	if input.Backward {
		if direction == sortAscending {
			direction = sortDescending
		} else {
			direction = sortAscending
		}
	}

	order := column + " " + direction + ",id " + direction

	args = append(args, input.Limit)

	var rows []*reminderRow
	if err := r.db.SelectContext(ctx, &rows, r.db.Rebind(`SELECT `+reminderColumns+` FROM `+reminderRuntimeFrom()+
		` WHERE `+where+` ORDER BY `+order+` LIMIT ?`), args...); err != nil {
		return nil, fmt.Errorf("list reminders: %w", err)
	}

	if input.Backward {
		slices.Reverse(rows)
	}

	items := make([]*model.Reminder, 0, len(rows))
	for _, row := range rows {
		reminder, err := hydrateReminderRow(row)
		if err != nil {
			return nil, err
		}

		items = append(items, reminder)
	}

	return &ReminderListResult{Items: items, Total: total}, nil
}

func (r *anchorRepository) UpdateReminder(
	ctx context.Context,
	reminder *model.Reminder,
	expectedRevision int,
) (*model.Reminder, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin reminder update: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var canceled []string

	nextDueAt := reminder.NextDueAt
	if reminder.Kind == model.ReminderKindExpiration {
		nextDueAt = reminder.ScheduleDueAt
	}

	result, err := tx.ExecContext(ctx, `UPDATE notification_rules SET state=$1,next_due_at=$2,
		revision=revision+1,updated_at=$3 WHERE id=$4 AND user_id=$5 AND feature_kind=$6 AND revision=$7`,
		reminder.State, nextDueAt, reminder.UpdatedAt, reminder.ID, reminder.UserID, reminder.Kind, expectedRevision)
	if err != nil {
		return nil, fmt.Errorf("update reminder rule: %w", err)
	}

	if err := requireAffectedRows(result, ErrNotificationConflict); err != nil {
		return nil, err
	}

	switch reminder.Kind {
	case model.ReminderKindOneTime:
		if reminder.Policy == nil || reminder.Message == nil || reminder.DueAt == nil {
			return nil, fmt.Errorf("%w: incomplete one-time update", ErrInvalidReminderRecord)
		}

		var previousDue timestamp.Time
		if err := tx.GetContext(ctx, &previousDue, `SELECT due_at FROM one_off_reminders
			WHERE rule_id=$1 AND user_id=$2`, reminder.ID, reminder.UserID); err != nil {
			return nil, fmt.Errorf("load previous reminder due time: %w", err)
		}

		if !reminder.DueAt.Equal(previousDue.Time) {
			if canceled, err = cancelReminderOccurrences(ctx, tx, reminder); err != nil {
				return nil, err
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE one_off_reminders SET name=$1,message=$2,due_at=$3,updated_at=$4
			WHERE rule_id=$5 AND user_id=$6`, reminder.Name, *reminder.Message, *reminder.DueAt,
			reminder.UpdatedAt, reminder.ID, reminder.UserID); err != nil {
			return nil, fmt.Errorf("update one-time reminder: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE notification_policies SET configuration=$1,
			revision=revision+1,updated_at=$2 WHERE id=(SELECT policy_id FROM notification_rules WHERE id=$3 AND user_id=$4)
			AND user_id=$4`, *reminder.Policy, reminder.UpdatedAt, reminder.ID, reminder.UserID); err != nil {
			return nil, fmt.Errorf("update one-time reminder policy: %w", err)
		}
	case model.ReminderKindBirthday:
		if reminder.Birthday == nil {
			return nil, fmt.Errorf("%w: incomplete birthday update", ErrInvalidReminderRecord)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE birthdays SET name=$1,birth_month=$2,birth_day=$3,
			birth_year=$4,updated_at=$5 WHERE rule_id=$6 AND user_id=$7`, reminder.Name,
			reminder.Birthday.Month, reminder.Birthday.Day, reminder.Birthday.Year,
			reminder.UpdatedAt, reminder.ID, reminder.UserID); err != nil {
			return nil, fmt.Errorf("update birthday reminder: %w", err)
		}
	case model.ReminderKindExpiration:
		if canceled, err = updateExpirationReminder(ctx, tx, reminder); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit reminder update: %w", err)
	}

	if len(canceled) > 0 {
		decision.Record(ctx, decision.New(vocabulary.GaveUp, "reminder_changed",
			decision.ID("rule_id", reminder.ID), decision.Int("count", len(canceled))))
		NotificationsEnded(ctx, reminder.UserID, canceled, model.NotificationCanceled, metrics.EndedReminderChanged, "rule_id", reminder.ID)
	}

	return r.Reminder(ctx, reminder.UserID, reminder.ID)
}

// updateExpirationReminder returns the ids of the open notifications it canceled.
func updateExpirationReminder(ctx context.Context, tx *sqlx.Tx, reminder *model.Reminder) ([]string, error) {
	var canceled []string

	if reminder.ExpirationDate == nil || reminder.ExpirationDatePrecision == nil || reminder.ExpirationPolicy == nil {
		return nil, fmt.Errorf("%w: incomplete expiration update", ErrInvalidReminderRecord)
	}

	var currentGeneration int
	if err := tx.GetContext(ctx, &currentGeneration, `SELECT occurrence_generation FROM expirations
		WHERE rule_id=$1 AND user_id=$2`, reminder.ID, reminder.UserID); err != nil {
		return nil, fmt.Errorf("load expiration generation: %w", err)
	}

	if reminder.OccurrenceGeneration > currentGeneration {
		var err error
		if canceled, err = cancelReminderOccurrences(ctx, tx, reminder); err != nil {
			return nil, err
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE expirations SET name=$1,expiration_date=$2,date_precision=$3,
		occurrence_generation=$4,updated_at=$5 WHERE rule_id=$6 AND user_id=$7`, reminder.Name,
		*reminder.ExpirationDate, *reminder.ExpirationDatePrecision, reminder.OccurrenceGeneration,
		reminder.UpdatedAt, reminder.ID, reminder.UserID); err != nil {
		return nil, fmt.Errorf("update expiration reminder: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE notification_policies SET configuration=$1,
		revision=revision+1,updated_at=$2 WHERE id=(SELECT policy_id FROM notification_rules
		WHERE id=$3 AND user_id=$4) AND user_id=$4`, *reminder.ExpirationPolicy,
		reminder.UpdatedAt, reminder.ID, reminder.UserID); err != nil {
		return nil, fmt.Errorf("update expiration policy: %w", err)
	}

	return canceled, nil
}

// cancelReminderOccurrences cancels the open notifications of an occurrence that
// was replaced, and returns their ids.
func cancelReminderOccurrences(ctx context.Context, tx *sqlx.Tx, reminder *model.Reminder) ([]string, error) {
	var notificationIDs []string
	if err := tx.SelectContext(ctx, &notificationIDs, `UPDATE notifications SET state=$1,state_changed_at=$2,
		next_prompt_at=NULL,snoozed_until=NULL,updated_at=$2
		WHERE user_id=$3 AND rule_id=$4 AND state IN ($5,$6,$7) RETURNING id`,
		model.NotificationCanceled, reminder.UpdatedAt, reminder.UserID, reminder.ID,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed); err != nil {
		return nil, fmt.Errorf("cancel superseded reminder occurrence: %w", err)
	}

	for _, notificationID := range notificationIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,canceled_at=$2,
			lease_owner=NULL,lease_expires_at=NULL,updated_at=$2 WHERE notification_id=$3 AND user_id=$4
			AND state IN ($5,$6,$7)`, model.DeliveryCanceled, reminder.UpdatedAt,
			notificationID, reminder.UserID, model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryAccepted); err != nil {
			return nil, fmt.Errorf("cancel superseded reminder deliveries: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE notification_response_tokens SET revoked_at=$1
			WHERE notification_id=$2 AND user_id=$3 AND revoked_at IS NULL`,
			reminder.UpdatedAt, notificationID, reminder.UserID); err != nil {
			return nil, fmt.Errorf("revoke superseded reminder responses: %w", err)
		}

		if err := insertNotificationEvent(ctx, tx, notificationID, reminder.UserID,
			"canceled", "system", reminder.UpdatedAt, nil); err != nil {
			return nil, err
		}
	}

	return notificationIDs, nil
}

func (r *anchorRepository) DeleteReminder(ctx context.Context, userID, reminderID string, at timestamp.Time) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reminder deletion: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var policyID, kind string
	if err := tx.QueryRowxContext(ctx, `SELECT policy_id,feature_kind FROM notification_rules
		WHERE id=$1 AND user_id=$2 AND feature_kind IN ('one_time','birthday','expiration')`, reminderID, userID).Scan(&policyID, &kind); errors.Is(err, sql.ErrNoRows) {
		return ErrReminderNotFound
	} else if err != nil {
		return fmt.Errorf("load reminder for deletion: %w", err)
	}

	var notificationIDs []string
	if err := tx.SelectContext(ctx, &notificationIDs, `UPDATE notifications SET state=$1,state_changed_at=$2,
		next_prompt_at=NULL,snoozed_until=NULL,updated_at=$2
		WHERE user_id=$3 AND rule_id=$4 AND state IN ($5,$6,$7) RETURNING id`,
		model.NotificationCanceled, at, userID, reminderID,
		model.NotificationQueued, model.NotificationActive, model.NotificationSnoozed); err != nil {
		return fmt.Errorf("cancel reminder notifications: %w", err)
	}

	for _, notificationID := range notificationIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET state=$1,canceled_at=$2,
			lease_owner=NULL,lease_expires_at=NULL,updated_at=$2
			WHERE notification_id=$3 AND user_id=$4 AND state IN ($5,$6,$7)`,
			model.DeliveryCanceled, at, notificationID, userID,
			model.DeliveryQueued, model.DeliveryClaimed, model.DeliveryAccepted); err != nil {
			return fmt.Errorf("cancel reminder deliveries: %w", err)
		}

		if err := insertNotificationEvent(ctx, tx, notificationID, userID, "canceled", "system", at, nil); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE reminder_create_idempotency SET reminder_id=NULL,deleted_at=$1
		WHERE user_id=$2 AND reminder_id=$3`, at, userID, reminderID); err != nil {
		return fmt.Errorf("tombstone reminder idempotency: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_rules WHERE id=$1 AND user_id=$2`, reminderID, userID); err != nil {
		return fmt.Errorf("delete reminder rule: %w", err)
	}

	if kind == string(model.ReminderKindOneTime) || kind == string(model.ReminderKindExpiration) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM notification_policies WHERE id=$1 AND user_id=$2`, policyID, userID); err != nil {
			return fmt.Errorf("delete reminder policy: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit reminder deletion: %w", err)
	}

	decision.Record(ctx, decision.New(vocabulary.GaveUp, "reminder_deleted",
		decision.ID("rule_id", reminderID), decision.Int("count", len(notificationIDs))))
	NotificationsEnded(ctx, userID, notificationIDs, model.NotificationCanceled, metrics.EndedReminderDeleted, "rule_id", reminderID)

	return nil
}

func (r *anchorRepository) BirthdayPolicy(ctx context.Context, userID string) (*model.BirthdayPolicy, error) {
	policy := &model.BirthdayPolicy{}

	err := r.db.GetContext(ctx, policy, `SELECT p.configuration FROM anchor_settings s
		JOIN notification_policies p ON p.id=s.birthday_policy_id AND p.user_id=s.user_id
		WHERE s.user_id=$1`, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrBirthdayPolicyNotFound
	case err != nil:
		return nil, fmt.Errorf("get birthday policy: %w", err)
	}

	return policy, nil
}

func (r *anchorRepository) EnsureBirthdayPolicy(
	ctx context.Context,
	userID string,
	policy *model.BirthdayPolicy,
	at timestamp.Time,
) (*model.BirthdayPolicy, string, error) {
	policyID := birthdayPolicyID(userID)

	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, "", fmt.Errorf("begin birthday policy creation: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `INSERT INTO notification_policies
		(id,user_id,timing_strategy,configuration,revision,created_at,updated_at)
		VALUES ($1,$2,'calendar_steps',$3,1,$4,$4) ON CONFLICT(id) DO NOTHING`,
		policyID, userID, *policy, at); err != nil {
		return nil, "", fmt.Errorf("create birthday policy: %w", err)
	}

	result, err := tx.ExecContext(ctx, `UPDATE anchor_settings SET birthday_policy_id=$1,updated_at=$2
		WHERE user_id=$3 AND birthday_policy_id IS NULL`, policyID, at, userID)
	if err != nil {
		return nil, "", fmt.Errorf("associate birthday policy: %w", err)
	}

	if _, err := result.RowsAffected(); err != nil {
		return nil, "", fmt.Errorf("inspect birthday policy association: %w", err)
	}

	current := &model.BirthdayPolicy{}
	if err := tx.GetContext(ctx, current, `SELECT p.configuration FROM anchor_settings s
		JOIN notification_policies p ON p.id=s.birthday_policy_id AND p.user_id=s.user_id
		WHERE s.user_id=$1`, userID); err != nil {
		return nil, "", fmt.Errorf("load birthday policy: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, "", fmt.Errorf("commit birthday policy creation: %w", err)
	}

	return current, policyID, nil
}

func (r *anchorRepository) UpdateBirthdayPolicy(
	ctx context.Context,
	userID string,
	policy *model.BirthdayPolicy,
	at timestamp.Time,
) (*model.BirthdayPolicy, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_policies SET configuration=$1,
		revision=$2,updated_at=$3 WHERE id=(SELECT birthday_policy_id FROM anchor_settings WHERE user_id=$4)
		AND user_id=$4 AND timing_strategy='calendar_steps' AND revision=$5`,
		*policy, policy.Revision, at, userID, policy.Revision-1)
	if err != nil {
		return nil, fmt.Errorf("update birthday policy: %w", err)
	}

	if err := requireAffectedRows(result, ErrPolicyConflict); err != nil {
		return nil, err
	}

	return r.BirthdayPolicy(ctx, userID)
}

func (r *anchorRepository) DueReminders(ctx context.Context, now timestamp.Time, limit int) ([]*model.Reminder, error) {
	var rows []*reminderRow

	err := r.db.SelectContext(ctx, &rows, `SELECT `+reminderColumns+` FROM `+reminderRuntimeFrom()+`
		WHERE state=$1 AND schedule_due_at IS NOT NULL AND schedule_due_at <= $2
		AND EXISTS (SELECT 1 FROM delivery_integrations i WHERE i.user_id=reminders.user_id
			AND i.provider='pushover' AND i.is_default=TRUE AND i.disabled_at IS NULL)
		ORDER BY kind,schedule_due_at,id LIMIT $3`, model.AutomationStateActive, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list due reminders: %w", err)
	}

	reminders := make([]*model.Reminder, 0, len(rows))
	for _, row := range rows {
		reminder, hydrateErr := hydrateReminderRow(row)
		if hydrateErr != nil {
			return nil, hydrateErr
		}

		reminders = append(reminders, reminder)
	}

	return reminders, nil
}

func (r *anchorRepository) ExpirationReminders(ctx context.Context, userID string) ([]*model.Reminder, error) {
	var rows []*reminderRow
	if err := r.db.SelectContext(ctx, &rows, `SELECT `+reminderColumns+` FROM `+reminderRuntimeFrom()+`
		WHERE user_id=$1 AND kind='expiration' ORDER BY id`, userID); err != nil {
		return nil, fmt.Errorf("list expiration reminders for recompute: %w", err)
	}

	reminders := make([]*model.Reminder, 0, len(rows))
	for _, row := range rows {
		reminder, err := hydrateReminderRow(row)
		if err != nil {
			return nil, err
		}

		reminders = append(reminders, reminder)
	}

	return reminders, nil
}

func (r *anchorRepository) BirthdayReminders(ctx context.Context, userID string) ([]*model.Reminder, error) {
	var rows []*reminderRow
	if err := r.db.SelectContext(ctx, &rows, `SELECT `+reminderColumns+` FROM `+reminderRuntimeFrom()+`
		WHERE user_id=$1 AND kind='birthday' ORDER BY id`, userID); err != nil {
		return nil, fmt.Errorf("list birthday reminders for recompute: %w", err)
	}

	reminders := make([]*model.Reminder, 0, len(rows))
	for _, row := range rows {
		reminder, err := hydrateReminderRow(row)
		if err != nil {
			return nil, err
		}

		reminders = append(reminders, reminder)
	}

	return reminders, nil
}

func (r *anchorRepository) CreateScheduledReminderNotification(
	ctx context.Context,
	reminder *model.Reminder,
	notification *model.Notification,
	expectedDue timestamp.Time,
	nextDue *timestamp.Time,
) error {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scheduled reminder occurrence: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `UPDATE notification_rules SET next_due_at=$1,
		revision=revision+1,updated_at=$2 WHERE id=$3 AND user_id=$4 AND feature_kind=$5
		AND state=$6 AND next_due_at=$7 AND revision=$8`, nextDue, notification.CreatedAt, reminder.ID,
		reminder.UserID, reminder.Kind, model.AutomationStateActive, expectedDue, reminder.Revision)
	if err != nil {
		return fmt.Errorf("claim scheduled reminder occurrence: %w", err)
	}

	if err := requireAffectedRows(result, ErrNotificationConflict); err != nil {
		return err
	}

	notification.PrepareDocuments()
	notification.StateChangedAt = notification.CreatedAt

	query := `INSERT INTO notifications (` + notificationColumns + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`
	if _, err := tx.ExecContext(ctx, query, notificationArgs(notification)...); err != nil {
		return fmt.Errorf("create scheduled reminder notification: %w", err)
	}

	if err := insertNotificationEvent(ctx, tx, notification.ID, notification.UserID, "created", "system", notification.CreatedAt, nil); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit scheduled reminder occurrence: %w", err)
	}

	return nil
}

func (r *anchorRepository) UpdateReminderNextDue(
	ctx context.Context,
	userID, reminderID string,
	kind model.ReminderKind,
	expectedDue timestamp.Time,
	expectedRevision int,
	nextDue *timestamp.Time,
	updatedAt timestamp.Time,
) error {
	result, err := r.db.ExecContext(ctx, `UPDATE notification_rules SET next_due_at=$1,
		revision=revision+1,updated_at=$2 WHERE id=$3 AND user_id=$4 AND feature_kind=$5
		AND state=$6 AND next_due_at=$7 AND revision=$8`, nextDue, updatedAt, reminderID, userID, kind,
		model.AutomationStateActive, expectedDue, expectedRevision)
	if err != nil {
		return fmt.Errorf("advance reminder next due: %w", err)
	}

	return requireAffectedRows(result, ErrNotificationConflict)
}

func birthdayPolicyID(userID string) string {
	return "birthday-policy:" + userID
}

var _ sqlx.ExtContext = (*sqlx.Tx)(nil)
