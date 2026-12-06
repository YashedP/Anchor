//nolint:paralleltest,testpackage,wsl_v5 // Migration tests mutate goose package-level state and need unexported helpers.
package db

// Upgrade tests for the identity migrations synced from the boilerplate:
// 009 session refresh tokens, 010 superseded refresh tokens, 011 consumed
// recovery tokens, and 012 profile onboarded_at.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/YashedP/Anchor/internal/timestamp"
)

// Hypothesis: moving onboarded_at to profiles loses or invents onboarding
// state, in either direction.
func TestProfileOnboardedAtMigrationPreservesStateSQLite(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 11); err != nil {
		t.Fatalf("apply migrations through 011: %v", err)
	}
	seedProfileOnboardedAtMigrationFixture(t, database)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migration 012: %v", err)
	}
	assertOnboardingState(t, database, "profiles", "user_id")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown(007) error = %v", err)
	}
	assertOnboardingState(t, database, "users", "id")
}

// seedProfileOnboardedAtMigrationFixture adds, at version 011, one onboarded
// and one not-yet-onboarded account, each with its profile.
func seedProfileOnboardedAtMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, onboarded_at, created_at) VALUES
			('onboarded-user', 'onboarded@example.com', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'),
			('pending-user', 'pending@example.com', NULL, '2026-07-25T12:00:00Z');
		INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES
			('onboarded-profile', 'onboarded-user', 'Onboarded', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'),
			('pending-profile', 'pending-user', '', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z');
	`); err != nil {
		t.Fatalf("seed onboarded_at migration fixture: %v", err)
	}
}

// assertOnboardingState checks the fixture's onboarding state in whichever
// table holds onboarded_at, keyed by that table's user column.
func assertOnboardingState(t *testing.T, database *sql.DB, table, userColumn string) {
	t.Helper()

	for userID, wantOnboarded := range map[string]bool{"onboarded-user": true, "pending-user": false} {
		var onboarded bool
		query := `SELECT onboarded_at IS NOT NULL FROM ` + table + ` WHERE ` + userColumn + ` = $1`
		if err := database.QueryRowContext(context.Background(), query, userID).Scan(&onboarded); err != nil {
			t.Fatalf("load %s onboarding state for %s: %v", table, userID, err)
		}
		if onboarded != wantOnboarded {
			t.Fatalf("%s onboarded for %s = %v, want %v", table, userID, onboarded, wantOnboarded)
		}
	}
}

// Hypothesis: the refresh-token migration loses unrelated data or leaves a
// session row whose token_hash the new code would misread as a refresh token.
func TestSessionRefreshTokenMigrationEndsExistingSessionsOnlySQLite(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 8); err != nil {
		t.Fatalf("apply migrations through 008: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)

	if err := goose.UpTo(database, ".", 9); err != nil {
		t.Fatalf("apply migration 009: %v", err)
	}

	assertSessionRefreshMigrationFixture(t, database)
	assertSQLiteColumnExists(t, database, "sessions", "previous_token_hash")
	assertSQLiteTextColumn(t, database, "sessions", "rotated_at")
	assertSQLiteObjectExists(t, database, "index", "idx_sessions_previous_token_hash")
}

func seedSessionRefreshMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('refresh-user', 'refresh@example.com', '2026-07-25T12:00:00Z');
		INSERT INTO profiles (id, user_id, name, created_at, updated_at)
		VALUES ('refresh-profile', 'refresh-user', 'Refresh User', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z');
		INSERT INTO sessions (
			id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES (
			'existing-session', 'refresh-user', 'existing-token-hash',
			'2026-08-01T12:00:00Z', '2026-07-25T12:00:00Z',
			'2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		);
		INSERT INTO email_auth_challenges (
			id, user_id, email, purpose, browser_secret_hash, code_hash, expires_at, created_at
		) VALUES (
			'unbound-challenge', 'refresh-user', 'refresh@example.com', 'password_reset',
			'refresh-browser-hash', 'refresh-code-hash', '2026-07-26T12:00:00Z', '2026-07-25T12:00:00Z'
		);
	`); err != nil {
		t.Fatalf("seed session refresh migration fixture: %v", err)
	}
}

func assertSessionRefreshMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	counts := map[string]string{
		"existing sessions":       `SELECT COUNT(*) FROM sessions`,
		"users":                   `SELECT COUNT(*) FROM users WHERE id = 'refresh-user'`,
		"profiles":                `SELECT COUNT(*) FROM profiles WHERE id = 'refresh-profile'`,
		"session-free challenges": `SELECT COUNT(*) FROM email_auth_challenges WHERE id = 'unbound-challenge'`,
	}
	want := map[string]int{
		"existing sessions":       0,
		"users":                   1,
		"profiles":                1,
		"session-free challenges": 1,
	}
	for name, query := range counts {
		var count int
		if err := database.QueryRowContext(context.Background(), query).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != want[name] {
			t.Fatalf("%s = %d, want %d", name, count, want[name])
		}
	}
}

// Hypothesis: the superseded-token migration loses sessions or unrelated data,
// or forgets the one previous token that 004 already remembered, so a replay
// of it right after the deploy is "unknown" instead of reuse.
func TestSupersededRefreshTokenMigrationPreservesSessionsSQLite(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 9); err != nil {
		t.Fatalf("apply migrations through 009: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)
	seedSupersededRefreshTokenMigrationFixture(t, database)

	if err := goose.UpTo(database, ".", 10); err != nil {
		t.Fatalf("apply migration 010: %v", err)
	}

	assertSupersededRefreshTokenMigrationFixture(t, database)
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")
	assertSQLiteTextColumn(t, database, "superseded_refresh_tokens", "superseded_at")
	assertSQLiteObjectExists(t, database, "index", "idx_superseded_refresh_tokens_session_id")
	if _, exists := sqliteColumnInfoIfExists(t, database, "sessions", "rotated_at"); exists {
		t.Fatal("sessions.rotated_at survived migration 010")
	}

	// Rows cascade with their session.
	if _, err := database.ExecContext(context.Background(), `DELETE FROM sessions WHERE id = 'rotated-session'`); err != nil {
		t.Fatalf("delete rotated session: %v", err)
	}
	var remaining int
	if err := database.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM superseded_refresh_tokens`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("superseded rows after session delete = %d, %v; want 0", remaining, err)
	}
}

// Hypothesis: the consumed-recovery migration loses sessions, superseded
// tokens, or unrelated data, or leaves a previous token that the old recovery
// code may already have used, so its holder could recover a second time.
func TestConsumeRecoveredRefreshTokensMigrationSQLite(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 9); err != nil {
		t.Fatalf("apply migrations through 009: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)
	seedSupersededRefreshTokenMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 10); err != nil {
		t.Fatalf("apply migration 010: %v", err)
	}
	seedConsumedRecoveryMigrationFixture(t, database)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migration 011: %v", err)
	}

	assertConsumedRecoveryMigrationFixture(t, database)
}

// seedConsumedRecoveryMigrationFixture adds, at version 010, a session in the
// state the old recovery code left behind: the recovered-from token is still
// previous, and it and the retired undelivered token share one supersession
// time.
func seedConsumedRecoveryMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO sessions (
			id, user_id, token_hash, previous_token_hash,
			expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES (
			'recovered-session', 'refresh-user', 'recovered-current-hash', 'recovered-previous-hash',
			'2026-08-01T12:00:00Z', '2026-07-25T12:00:00Z', '2026-07-25T12:10:00Z', '2026-07-25T12:00:00Z'
		);
		INSERT INTO superseded_refresh_tokens (token_hash, session_id, superseded_at) VALUES
			('recovered-previous-hash', 'recovered-session', '2026-07-25T12:10:00Z'),
			('recovered-undelivered-hash', 'recovered-session', '2026-07-25T12:10:00Z');
	`); err != nil {
		t.Fatalf("seed consumed-recovery migration fixture: %v", err)
	}
}

func assertConsumedRecoveryMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	counts := map[string]string{ //nolint:gosec // Test SQL that counts token-hash fixtures, not credentials.
		"sessions":        `SELECT COUNT(*) FROM sessions WHERE id IN ('rotated-session', 'fresh-session', 'recovered-session')`,
		"current tokens":  `SELECT COUNT(*) FROM sessions WHERE token_hash IN ('rotated-current-hash', 'fresh-current-hash', 'recovered-current-hash')`,
		"previous tokens": `SELECT COUNT(*) FROM sessions WHERE previous_token_hash IS NOT NULL`,
		"superseded rows": `SELECT COUNT(*) FROM superseded_refresh_tokens`,
		"superseded kept": `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE token_hash IN ('rotated-previous-hash', 'recovered-previous-hash', 'recovered-undelivered-hash')`,
		"users":           `SELECT COUNT(*) FROM users WHERE id = 'refresh-user'`,
		"profiles":        `SELECT COUNT(*) FROM profiles WHERE id = 'refresh-profile'`,
		"challenges":      `SELECT COUNT(*) FROM email_auth_challenges WHERE id = 'unbound-challenge'`,
	}
	want := map[string]int{
		"sessions": 3, "current tokens": 3, "previous tokens": 0, "superseded rows": 3,
		"superseded kept": 3, "users": 1, "profiles": 1, "challenges": 1,
	}
	for name, query := range counts {
		var count int
		if err := database.QueryRowContext(context.Background(), query).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != want[name] {
			t.Fatalf("%s = %d, want %d", name, count, want[name])
		}
	}
}

func seedSupersededRefreshTokenMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO sessions (
			id, user_id, token_hash, previous_token_hash, rotated_at,
			expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES (
			'rotated-session', 'refresh-user', 'rotated-current-hash', 'rotated-previous-hash',
			'2026-07-25T12:05:00Z', '2026-08-01T12:00:00Z', '2026-07-25T12:00:00Z',
			'2026-07-25T12:05:00Z', '2026-07-25T12:00:00Z'
		);
		INSERT INTO sessions (
			id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES (
			'fresh-session', 'refresh-user', 'fresh-current-hash',
			'2026-08-01T12:00:00Z', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		);
	`); err != nil {
		t.Fatalf("seed superseded refresh-token migration fixture: %v", err)
	}
}

func assertSupersededRefreshTokenMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	counts := map[string]string{ //nolint:gosec // Test SQL that counts token-hash fixtures, not credentials.
		"sessions":                  `SELECT COUNT(*) FROM sessions WHERE id IN ('rotated-session', 'fresh-session')`,
		"current tokens":            `SELECT COUNT(*) FROM sessions WHERE token_hash IN ('rotated-current-hash', 'fresh-current-hash')`,
		"previous token kept":       `SELECT COUNT(*) FROM sessions WHERE id = 'rotated-session' AND previous_token_hash = 'rotated-previous-hash'`,
		"superseded rows":           `SELECT COUNT(*) FROM superseded_refresh_tokens`,
		"previous token superseded": `SELECT COUNT(*) FROM superseded_refresh_tokens WHERE token_hash = 'rotated-previous-hash' AND session_id = 'rotated-session'`,
		"users":                     `SELECT COUNT(*) FROM users WHERE id = 'refresh-user'`,
		"profiles":                  `SELECT COUNT(*) FROM profiles WHERE id = 'refresh-profile'`,
		"challenges":                `SELECT COUNT(*) FROM email_auth_challenges WHERE id = 'unbound-challenge'`,
	}
	want := map[string]int{
		"sessions": 2, "current tokens": 2, "previous token kept": 1, "superseded rows": 1,
		"previous token superseded": 1, "users": 1, "profiles": 1, "challenges": 1,
	}
	for name, query := range counts {
		var count int
		if err := database.QueryRowContext(context.Background(), query).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != want[name] {
			t.Fatalf("%s = %d, want %d", name, count, want[name])
		}
	}

	var supersededAt timestamp.Time
	if err := database.QueryRowContext(context.Background(),
		`SELECT superseded_at FROM superseded_refresh_tokens WHERE token_hash = 'rotated-previous-hash'`,
	).Scan(&supersededAt); err != nil {
		t.Fatalf("load migrated superseded_at: %v", err)
	}
	if want := time.Date(2026, 7, 25, 12, 5, 0, 0, time.UTC); !supersededAt.Equal(want) {
		t.Fatalf("migrated superseded_at = %v, want the 004 rotated_at %v", supersededAt, want)
	}
}

// Hypothesis: the identity migrations (009-012) lose data or produce the
// wrong column types on PostgreSQL.
func TestIdentityMigrationsPostgresCompatibility(t *testing.T) {
	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}

	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	schema := fmt.Sprintf("anchor_identity_test_%d", time.Now().UnixNano())
	quotedSchema := quotePostgresIdent(schema)
	if _, err := database.ExecContext(context.Background(), "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create postgres schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = database.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE")
	})
	if _, err := database.ExecContext(context.Background(), "SET search_path TO "+quotedSchema); err != nil {
		t.Fatalf("set postgres search_path: %v", err)
	}

	if err := setupGoose("pgx"); err != nil {
		t.Fatalf("setupGoose(postgres) error = %v", err)
	}
	if err := goose.UpTo(database, ".", 8); err != nil {
		t.Fatalf("apply postgres migrations through 008: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 9); err != nil {
		t.Fatalf("apply postgres migration 009: %v", err)
	}
	assertSessionRefreshMigrationFixture(t, database)
	assertPostgresColumnExists(t, database, schema, "sessions", "previous_token_hash")
	assertPostgresTimestampColumn(t, database, schema, "sessions", "rotated_at")
	assertPostgresIndexExists(t, database, schema, "idx_sessions_previous_token_hash")
	seedSupersededRefreshTokenMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 10); err != nil {
		t.Fatalf("apply postgres migration 010: %v", err)
	}
	assertSupersededRefreshTokenMigrationFixture(t, database)
	seedConsumedRecoveryMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 11); err != nil {
		t.Fatalf("apply postgres migration 011: %v", err)
	}
	assertConsumedRecoveryMigrationFixture(t, database)
	seedProfileOnboardedAtMigrationFixture(t, database)
	if err := RunMigrations(database, "pgx"); err != nil {
		t.Fatalf("RunMigrations(postgres) error = %v", err)
	}
	assertOnboardingState(t, database, "profiles", "user_id")
	assertPostgresTableExists(t, database, schema, "superseded_refresh_tokens")
	assertPostgresTimestampColumn(t, database, schema, "superseded_refresh_tokens", "superseded_at")
	assertPostgresIndexExists(t, database, schema, "idx_superseded_refresh_tokens_session_id")
	assertPostgresColumnMissing(t, database, schema, "sessions", "rotated_at")
	assertPostgresTimestampColumn(t, database, schema, "profiles", "onboarded_at")
	assertPostgresColumnMissing(t, database, schema, "users", "onboarded_at")
}

func assertPostgresColumnMissing(t *testing.T, database *sql.DB, schema, tableName, columnName string) {
	t.Helper()

	if postgresColumnCount(t, database, schema, tableName, columnName) != 0 {
		t.Fatalf("postgres column %s.%s still exists", tableName, columnName)
	}
}
