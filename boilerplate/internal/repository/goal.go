package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
)

const (
	GoalSortRecent   = "recent"
	GoalSortProgress = "progress"
	GoalSortTitle    = "title"

	goalColumns = "id, user_id, title, description, status, current_step, created_at, updated_at"
)

var ErrGoalNotFound = errors.New("goal not found")

// GoalRepository defines persistence operations for goals.
// consumeriface:ignore
type GoalRepository interface {
	Create(ctx context.Context, goal *model.Goal) error
	ByID(ctx context.Context, userID, goalID string) (*model.Goal, error)
	Goals(ctx context.Context, userID, sortBy string, limit, offset int) ([]*model.Goal, error)
	CountUserGoals(ctx context.Context, userID string) (int, error)
	Update(ctx context.Context, goal *model.Goal) (*model.Goal, error)
	Delete(ctx context.Context, userID, goalID string) error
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

func (r *goalRepository) ByID(ctx context.Context, userID, goalID string) (*model.Goal, error) {
	goal := &model.Goal{}
	query := `SELECT ` + goalColumns + ` FROM goals WHERE id = $1 AND user_id = $2`

	err := r.db.GetContext(ctx, goal, query, goalID, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGoalNotFound
	}

	if err != nil {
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
	goal.UpdatedAt = time.Now()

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
