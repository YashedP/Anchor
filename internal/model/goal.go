package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type GoalStatus string

const (
	GoalStatusActive    GoalStatus = "active"
	GoalStatusCompleted GoalStatus = "completed"
)

type Goal struct {
	ID          string         `db:"id"           json:"id"`
	UserID      string         `db:"user_id"      json:"user_id"`
	Title       string         `db:"title"        json:"title"`
	Description string         `db:"description"  json:"description"`
	Status      GoalStatus     `db:"status"       json:"status"`
	CurrentStep int            `db:"current_step" json:"current_step"`
	CreatedAt   timestamp.Time `db:"created_at"   json:"created_at"`
	UpdatedAt   timestamp.Time `db:"updated_at"   json:"updated_at"`
}

type GoalEntry struct {
	ID          string          `db:"id"           json:"id"`
	GoalID      string          `db:"goal_id"      json:"goal_id"`
	Step        int             `db:"step"         json:"step"`
	Completed   bool            `db:"completed"    json:"completed"`
	Note        string          `db:"note"         json:"note"`
	CompletedAt *timestamp.Time `db:"completed_at" json:"completed_at,omitempty"`
	CreatedAt   timestamp.Time  `db:"created_at"   json:"created_at"`
}
