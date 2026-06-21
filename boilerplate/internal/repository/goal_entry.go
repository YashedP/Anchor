package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
)

var (
	ErrGoalEntryNotFound     = errors.New("goal entry not found")
	ErrInvalidGoalEntryCount = errors.New("invalid goal entry count")
)

const (
	goalEntryColumns       = "id, goal_id, step, completed, note, completed_at, created_at"
	goalEntrySelectColumns = "ge.id, ge.goal_id, ge.step, ge.completed, ge.note, ge.completed_at, ge.created_at"
)

// GoalEntryRepository defines persistence operations for goal entries.
// consumeriface:ignore
type GoalEntryRepository interface {
	CreateEntries(ctx context.Context, goalID string, count int) error
	Entries(ctx context.Context, userID, goalID string) ([]*model.GoalEntry, error)
	Entry(ctx context.Context, goalID string, step int) (*model.GoalEntry, error)
	CompleteEntry(ctx context.Context, userID, goalID string, step int) error
	UpdateEntry(ctx context.Context, userID, goalID string, step int, note string, completedAt *time.Time) error
	UncompleteEntry(ctx context.Context, userID, goalID string, step int) error
}

type goalEntryRepository struct {
	db *sqlx.DB
}

var _ GoalEntryRepository = (*goalEntryRepository)(nil)

func NewGoalEntryRepository(db *sqlx.DB) *goalEntryRepository {
	return &goalEntryRepository{db: db}
}

// CreateEntries creates bulk entries for a goal (typically 100)
func (r *goalEntryRepository) CreateEntries(ctx context.Context, goalID string, count int) error {
	if count <= 0 || count > 100 {
		return fmt.Errorf("%w: %d", ErrInvalidGoalEntryCount, count)
	}

	// Begin transaction for bulk insert
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin goal entries transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	query := `INSERT INTO goal_entries (id, goal_id, step, completed, note, created_at)
	          VALUES ($1, $2, $3, $4, $5, $6)`

	now := time.Now()
	for i := 1; i <= count; i++ {
		_, err := tx.ExecContext(ctx, query, uuid.New().String(), goalID, i, false, "", now)
		if err != nil {
			return fmt.Errorf("failed to create entry %d: %w", i, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit goal entries transaction: %w", err)
	}

	return nil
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

func (r *goalEntryRepository) Entry(ctx context.Context, goalID string, step int) (*model.GoalEntry, error) {
	entry := &model.GoalEntry{}
	query := `SELECT ` + goalEntryColumns + ` FROM goal_entries WHERE goal_id = $1 AND step = $2`

	err := r.db.GetContext(ctx, entry, query, goalID, step)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGoalEntryNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("get goal entry: %w", err)
	}

	return entry, nil
}

func (r *goalEntryRepository) CompleteEntry(ctx context.Context, userID, goalID string, step int) error {
	now := time.Now()
	query := `UPDATE goal_entries
	          SET completed = true, completed_at = $1
	          WHERE goal_id = $2
	            AND step = $3
	            AND EXISTS (
	              SELECT 1 FROM goals
	              WHERE goals.id = goal_entries.goal_id AND goals.user_id = $4
	            )`

	result, err := r.db.ExecContext(ctx, query, now, goalID, step, userID)
	if err != nil {
		return fmt.Errorf("complete goal entry: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check completed goal entry rows: %w", err)
	}

	if rows == 0 {
		return ErrGoalEntryNotFound
	}

	return nil
}

func (r *goalEntryRepository) UpdateEntry(ctx context.Context, userID, goalID string, step int, note string, completedAt *time.Time) error {
	query := `UPDATE goal_entries
	          SET note = $1, completed_at = $2
	          WHERE goal_id = $3
	            AND step = $4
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

func (r *goalEntryRepository) UncompleteEntry(ctx context.Context, userID, goalID string, step int) error {
	query := `UPDATE goal_entries
	          SET completed = false, note = '', completed_at = NULL
	          WHERE goal_id = $1
	            AND step = $2
	            AND EXISTS (
	              SELECT 1 FROM goals
	              WHERE goals.id = goal_entries.goal_id AND goals.user_id = $3
	            )`

	result, err := r.db.ExecContext(ctx, query, goalID, step, userID)
	if err != nil {
		return fmt.Errorf("uncomplete goal entry: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check uncompleted goal entry rows: %w", err)
	}

	if rows == 0 {
		return ErrGoalEntryNotFound
	}

	return nil
}
