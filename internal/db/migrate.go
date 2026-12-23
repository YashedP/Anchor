package db

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/pressly/goose/v3"
)

var errUnsupportedMigrationDialect = errors.New("unsupported migration dialect")

// dialectMap maps database drivers to Goose dialect names
//
//nolint:gochecknoglobals // Immutable lookup table for supported migration dialects.
var dialectMap = map[string]string{
	"sqlite": "sqlite3",
	"pgx":    "postgres",
	"mysql":  "mysql",
}

// getDialect returns the Goose dialect for the given driver
func getDialect(driver string) string {
	dialect, ok := dialectMap[driver]
	if ok {
		return dialect
	}

	return driver // fallback to driver name
}

// setupGoose configures Goose with the correct dialect and filesystem
func setupGoose(driver string) error {
	// Set dialect based on driver
	dialect := getDialect(driver)

	err := goose.SetDialect(dialect)
	if err != nil {
		return fmt.Errorf("failed to set dialect: %w", err)
	}

	// Get migrations subdirectory from embed.FS
	migrationPath, err := migrationPathForDialect(dialect)
	if err != nil {
		return err
	}

	migrationsDir, err := fs.Sub(migrationsFS, migrationPath)
	if err != nil {
		return fmt.Errorf("failed to get migrations directory: %w", err)
	}

	// Set base filesystem for migrations
	goose.SetBaseFS(migrationsDir)

	return nil
}

func migrationPathForDialect(dialect string) (string, error) {
	switch dialect {
	case "sqlite3":
		return "migrations/sqlite", nil
	case "postgres":
		return "migrations/postgres", nil
	default:
		return "", fmt.Errorf("%w: %s", errUnsupportedMigrationDialect, dialect)
	}
}

func RunMigrations(db *sql.DB, driver string) error {
	output := &gooseLogger{}
	goose.SetLogger(output)

	err := setupGoose(driver)
	if err != nil {
		return err
	}

	err = goose.Up(db, ".")
	if err != nil {
		return fmt.Errorf("failed to run migrations: %w", err)
	}

	slog.Info("migrations completed successfully", "applied", output.applied, "version", output.version)

	return nil
}

// MigrateDown is intentionally kept for future manual rollback tooling.
// The application should continue to run migrations upward on startup through RunMigrations.
// Use this only from an explicit admin/CLI workflow when rolling back one Goose migration is the desired operator action.
// Do not delete this helper just because it has no runtime callers.
func MigrateDown(db *sql.DB, driver string) error {
	output := &gooseLogger{}
	goose.SetLogger(output)

	err := setupGoose(driver)
	if err != nil {
		return err
	}

	err = goose.Down(db, ".")
	if err != nil {
		return fmt.Errorf("failed to rollback migration: %w", err)
	}

	slog.Info("rolled back one migration", "undone", output.applied)

	return nil
}
