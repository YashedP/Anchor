package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const (
	GoalSortRecent   = "recent"
	GoalSortProgress = "progress"
	GoalSortTitle    = "title"

	goalColumns = "id, user_id, title, description, status, current_step, created_at, updated_at"
)

var (
	ErrGoalNotFound           = errors.New("goal not found")
	ErrGoalLimitReached       = errors.New("goal limit reached")
	ErrGoalAlreadyCompleted   = errors.New("goal already completed")
	ErrGoalTransitionConflict = errors.New("goal transition conflict")
)

// GoalRepository defines persistence operations for goals.
// consumeriface:ignore
type GoalRepository interface {
	Create(ctx context.Context, goal *model.Goal) error
	CreateWithEntries(ctx context.Context, goal *model.Goal, entryCount int) error
	CreateWithEntriesWithinLimit(ctx context.Context, goal *model.Goal, entryCount, limit int) error
	ByID(ctx context.Context, userID, goalID string) (*model.Goal, error)
	Goals(ctx context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error)
	CountUserGoals(ctx context.Context, userID string) (int, error)
	Update(ctx context.Context, goal *model.Goal) (*model.Goal, error)
	Delete(ctx context.Context, userID, goalID string) error
	CompleteEntry(ctx context.Context, userID, goalID string, step, totalSteps int) (*model.Goal, error)
	UncompleteEntry(ctx context.Context, userID, goalID string, step int) (*model.Goal, error)
}

type goalRepository struct {
	db *sqlx.DB
}

var _ GoalRepository = (*goalRepository)(nil)

func NewGoalRepository(db *sqlx.DB) *goalRepository {
	return &goalRepository{db: db}
}

func (r *goalRepository) Create(ctx context.Context, goal *model.Goal) error {
	query := `INSERT INTO goals (id, user_id, title, description, status, current_step, created_at, updated_at)
	          VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`

	_, err := r.db.ExecContext(ctx, query,
		goal.ID,
		goal.UserID,
		goal.Title,
		goal.Description,
		goal.Status,
		goal.CurrentStep,
		goal.CreatedAt,
		goal.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("create goal: %w", err)
	}

	return nil
}

func (r *goalRepository) CreateWithEntries(ctx context.Context, goal *model.Goal, entryCount int) error {
	return r.CreateWithEntriesWithinLimit(ctx, goal, entryCount, -1)
}

func (r *goalRepository) CreateWithEntriesWithinLimit(ctx context.Context, goal *model.Goal, entryCount, limit int) error {
	if entryCount <= 0 || entryCount > 100 {
		return fmt.Errorf("%w: %d", ErrInvalidGoalEntryCount, entryCount)
	}

	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin goal creation transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := lockUser(ctx, tx, goal.UserID, ErrUserNotFound); err != nil {
		return fmt.Errorf("lock goal owner: %w", err)
	}

	if limit != -1 {
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM goals WHERE user_id = $1 AND status = $2`,
			goal.UserID,
			model.GoalStatusActive,
		).Scan(&count); err != nil {
			return fmt.Errorf("count active goals: %w", err)
		}

		if count >= limit {
			return ErrGoalLimitReached
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO goals (id, user_id, title, description, status, current_step, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, goal.ID, goal.UserID, goal.Title, goal.Description, goal.Status, goal.CurrentStep, goal.CreatedAt, goal.UpdatedAt); err != nil {
		return fmt.Errorf("create goal: %w", err)
	}

	for step := 1; step <= entryCount; step++ {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO goal_entries (id, goal_id, step, completed, note, created_at)
			VALUES ($1, $2, $3, false, '', $4)
		`, uuid.New().String(), goal.ID, step, goal.CreatedAt); err != nil {
			return fmt.Errorf("create goal entry %d: %w", step, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit goal creation transaction: %w", err)
	}

	return nil
}

func (r *goalRepository) ByID(ctx context.Context, userID, goalID string) (*model.Goal, error) {
	goal := &model.Goal{}
	query := `SELECT ` + goalColumns + ` FROM goals WHERE id = $1 AND user_id = $2`

	err := r.db.GetContext(ctx, goal, query, goalID, userID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrGoalNotFound
	case err != nil:
		return nil, fmt.Errorf("get goal by id: %w", err)
	}

	return goal, nil
}

func (r *goalRepository) Goals(ctx context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error) {
	var goals []*model.Goal

	// Validate and build ORDER BY clause
	var orderBy string

	switch sortBy {
	case GoalSortProgress:
		orderBy = "ORDER BY current_step DESC, updated_at DESC, id ASC"
	case GoalSortTitle:
		orderBy = "ORDER BY LOWER(title) ASC, id ASC"
	default: // GoalSortRecent or empty
		orderBy = "ORDER BY updated_at DESC, id ASC"
	}

	query := `SELECT ` + goalColumns + ` FROM goals WHERE user_id = $1 ` + orderBy + ` LIMIT $2 OFFSET $3`

	err := r.db.SelectContext(ctx, &goals, query, userID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}

	return goals, nil
}

func (r *goalRepository) CountUserGoals(ctx context.Context, userID string) (int, error) {
	var count int

	query := `SELECT COUNT(*) FROM goals WHERE user_id = $1 AND status = $2`

	err := r.db.QueryRowContext(ctx, query, userID, model.GoalStatusActive).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count user goals: %w", err)
	}

	return count, nil
}

func (r *goalRepository) Update(ctx context.Context, goal *model.Goal) (*model.Goal, error) {
	goal.UpdatedAt = timestamp.Now()

	query := `UPDATE goals
	          SET title = $1, description = $2, status = $3, current_step = $4, updated_at = $5
	          WHERE id = $6 AND user_id = $7`

	result, err := r.db.ExecContext(ctx, query,
		goal.Title,
		goal.Description,
		goal.Status,
		goal.CurrentStep,
		goal.UpdatedAt,
		goal.ID,
		goal.UserID,
	)
	if err != nil {
		return nil, fmt.Errorf("update goal: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("check updated goal rows: %w", err)
	}

	if rows == 0 {
		return nil, ErrGoalNotFound
	}

	return goal, nil
}

func (r *goalRepository) Delete(ctx context.Context, userID, goalID string) error {
	query := `DELETE FROM goals WHERE id = $1 AND user_id = $2`

	result, err := r.db.ExecContext(ctx, query, goalID, userID)
	if err != nil {
		return fmt.Errorf("delete goal: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check deleted goal rows: %w", err)
	}

	if rows == 0 {
		return ErrGoalNotFound
	}

	return nil
}

func (r *goalRepository) CompleteEntry(
	ctx context.Context,
	userID, goalID string,
	step, totalSteps int,
) (*model.Goal, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin complete entry transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	current := &model.Goal{}

	err = tx.GetContext(ctx, current,
		`SELECT `+goalColumns+` FROM goals WHERE id = $1 AND user_id = $2`,
		goalID,
		userID,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrGoalNotFound
	case err != nil:
		return nil, fmt.Errorf("get goal before completion: %w", err)
	}

	if current.Status == model.GoalStatusCompleted {
		return nil, ErrGoalAlreadyCompleted
	}

	if step != current.CurrentStep+1 {
		return nil, ErrGoalTransitionConflict
	}

	now := timestamp.Now()

	status := model.GoalStatusActive
	if step == totalSteps {
		status = model.GoalStatusCompleted
	}

	goal := &model.Goal{}
	query := `
		UPDATE goals
		SET current_step = $1, status = $2, updated_at = $3
		WHERE id = $4
		  AND user_id = $5
		  AND status = $6
		  AND current_step = $7
		RETURNING ` + goalColumns

	err = tx.GetContext(ctx, goal, query,
		step,
		status,
		now,
		goalID,
		userID,
		model.GoalStatusActive,
		step-1,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrGoalTransitionConflict
	case err != nil:
		return nil, fmt.Errorf("advance goal: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE goal_entries
		SET completed = true, completed_at = $1
		WHERE goal_id = $2 AND step = $3 AND completed = false
	`, now, goalID, step)
	if err != nil {
		return nil, fmt.Errorf("complete goal entry: %w", err)
	}

	if err := requireAffectedRows(result, ErrGoalTransitionConflict); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit complete entry transaction: %w", err)
	}

	return goal, nil
}

func (r *goalRepository) UncompleteEntry(
	ctx context.Context,
	userID, goalID string,
	step int,
) (*model.Goal, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin uncomplete entry transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	current := &model.Goal{}

	err = tx.GetContext(ctx, current,
		`SELECT `+goalColumns+` FROM goals WHERE id = $1 AND user_id = $2`,
		goalID,
		userID,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrGoalNotFound
	case err != nil:
		return nil, fmt.Errorf("get goal before uncompletion: %w", err)
	}

	if step != current.CurrentStep {
		return nil, ErrGoalTransitionConflict
	}

	now := timestamp.Now()
	goal := &model.Goal{}
	query := `
		UPDATE goals
		SET current_step = $1, status = $2, updated_at = $3
		WHERE id = $4
		  AND user_id = $5
		  AND current_step = $6
		RETURNING ` + goalColumns

	err = tx.GetContext(ctx, goal, query,
		step-1,
		model.GoalStatusActive,
		now,
		goalID,
		userID,
		step,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrGoalTransitionConflict
	case err != nil:
		return nil, fmt.Errorf("rewind goal: %w", err)
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE goal_entries
		SET completed = false, note = '', completed_at = NULL
		WHERE goal_id = $1 AND step = $2 AND completed = true
	`, goalID, step)
	if err != nil {
		return nil, fmt.Errorf("uncomplete goal entry: %w", err)
	}

	if err := requireAffectedRows(result, ErrGoalTransitionConflict); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit uncomplete entry transaction: %w", err)
	}

	return goal, nil
}
