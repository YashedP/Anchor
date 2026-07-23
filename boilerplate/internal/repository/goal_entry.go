package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

var (
	ErrGoalEntryNotFound     = errors.New("goal entry not found")
	ErrInvalidGoalEntryCount = errors.New("invalid goal entry count")
)

const goalEntrySelectColumns = "ge.id, ge.goal_id, ge.step, ge.completed, ge.note, ge.completed_at, ge.created_at"

// GoalEntryRepository defines persistence operations for goal entries.
// consumeriface:ignore
type GoalEntryRepository interface {
	Entries(ctx context.Context, userID, goalID string) ([]*model.GoalEntry, error)
	UpdateEntry(ctx context.Context, userID, goalID string, step int, note string, completedAt *timestamp.Time) error
}

type goalEntryRepository struct {
	db *sqlx.DB
}

var _ GoalEntryRepository = (*goalEntryRepository)(nil)

func NewGoalEntryRepository(db *sqlx.DB) *goalEntryRepository {
	return &goalEntryRepository{db: db}
}

func (r *goalEntryRepository) Entries(ctx context.Context, userID, goalID string) ([]*model.GoalEntry, error) {
	var entries []*model.GoalEntry

	query := `SELECT ` + goalEntrySelectColumns + `
	          FROM goal_entries ge
	          INNER JOIN goals g ON g.id = ge.goal_id
	          WHERE ge.goal_id = $1 AND g.user_id = $2
	          ORDER BY ge.step ASC`

	err := r.db.SelectContext(ctx, &entries, query, goalID, userID)
	if err != nil {
		return nil, fmt.Errorf("list goal entries: %w", err)
	}

	return entries, nil
}

func (r *goalEntryRepository) UpdateEntry(ctx context.Context, userID, goalID string, step int, note string, completedAt *timestamp.Time) error {
	query := `UPDATE goal_entries
	          SET note = $1, completed_at = $2
	          WHERE goal_id = $3
	            AND step = $4
	            AND completed = true
	            AND EXISTS (
	              SELECT 1 FROM goals
	              WHERE goals.id = goal_entries.goal_id AND goals.user_id = $5
	            )`

	result, err := r.db.ExecContext(ctx, query, note, completedAt, goalID, step, userID)
	if err != nil {
		return fmt.Errorf("update goal entry: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check updated goal entry rows: %w", err)
	}

	if rows == 0 {
		return ErrGoalEntryNotFound
	}

	return nil
}
