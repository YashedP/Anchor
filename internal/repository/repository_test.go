//nolint:wsl_v5 // Repository test helpers group setup and assertions tightly for readability.
package repository_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	dbpkg "github.com/YashedP/Anchor/internal/db"
	"github.com/YashedP/Anchor/internal/timestamp"
)

//nolint:gochecknoglobals // Test helper serializes goose package-level migration setup.
var repositoryMigrationMu sync.Mutex

type repositoryGetter interface {
	GetContext(ctx context.Context, dest any, query string, args ...any) error
}

func newRepositoryTestDB(t *testing.T) *sqlx.DB {
	t.Helper()

	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	dsn := "file:" + name + "?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

	database, err := sqlx.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})
	database.SetMaxOpenConns(1)

	repositoryMigrationMu.Lock()
	defer repositoryMigrationMu.Unlock()

	if err := dbpkg.RunMigrations(database.DB, "sqlite"); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	assertRepositoryForeignKeysEnabled(t, database)

	return database
}

func repositoryTestNow() time.Time {
	return time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
}

func mustExec(t *testing.T, database *sqlx.DB, query string, args ...any) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec query %q: %v", query, err)
	}
}

func mustCount(t *testing.T, database *sqlx.DB, query string, args ...any) int {
	t.Helper()

	var count int
	if err := database.GetContext(context.Background(), &count, query, args...); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}

	return count
}

func assertRepositoryForeignKeysEnabled(t *testing.T, database *sqlx.DB) {
	t.Helper()

	var foreignKeys int
	if err := database.GetContext(context.Background(), &foreignKeys, "PRAGMA foreign_keys"); err != nil {
		t.Fatalf("read PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", foreignKeys)
	}
}

func seedUser(t *testing.T, database *sqlx.DB, id string) {
	t.Helper()

	seedUserWithEmail(t, database, id, id+"@example.com")
}

func seedUserWithEmail(t *testing.T, database *sqlx.DB, id, email string) {
	t.Helper()

	now := repositoryTestNow()
	passwordHash := "hash-" + id
	mustExec(
		t,
		database,
		`INSERT INTO users (id, email, password_hash, created_at) VALUES ($1, $2, $3, $4)`,
		id,
		email,
		&passwordHash,
		timestamp.From(now),
	)
}
