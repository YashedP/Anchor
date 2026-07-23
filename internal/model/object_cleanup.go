package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type ObjectCleanupJob struct {
	ID            string          `db:"id"`
	StoragePath   string          `db:"storage_path"`
	AttemptCount  int             `db:"attempt_count"`
	NextAttemptAt timestamp.Time  `db:"next_attempt_at"`
	LastAttemptAt *timestamp.Time `db:"last_attempt_at"`
	CreatedAt     timestamp.Time  `db:"created_at"`
}
