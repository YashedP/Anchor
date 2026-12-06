//nolint:paralleltest,testpackage,wsl_v5 // Migration tests mutate goose package-level state and need unexported helpers.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

func TestNormalizeConnectionSQLitePragmas(t *testing.T) {
	tests := []struct {
		name       string
		driver     string
		connection string
		want       string
	}{
		{
			name:       "non sqlite unchanged",
			driver:     "pgx",
			connection: "postgres://example.test/db",
			want:       "postgres://example.test/db",
		},
		{
			name:       "sqlite without query appends busy timeout then foreign keys",
			driver:     "sqlite",
			connection: "data/app.db",
			want:       "data/app.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "sqlite with query preserves existing parameters",
			driver:     "sqlite",
			connection: "file:test.db?cache=shared",
			want:       "file:test.db?cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "sqlite trailing question mark",
			driver:     "sqlite",
			connection: "file:test.db?",
			want:       "file:test.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "sqlite trailing ampersand",
			driver:     "sqlite",
			connection: "file:test.db?cache=shared&",
			want:       "file:test.db?cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "existing busy timeout is preserved",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=busy_timeout(1000)",
			want:       "file:test.db?_pragma=busy_timeout(1000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "existing foreign keys is preserved",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=foreign_keys(ON)",
			want:       "file:test.db?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)",
		},
		{
			name:       "lookalike foreign key does not suppress enforcement",
			driver:     "sqlite",
			connection: "file:test.db?not_foreign_keys=1",
			want:       "file:test.db?not_foreign_keys=1&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "disabled foreign keys are overridden last",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=foreign_keys(0)",
			want:       "file:test.db?_pragma=foreign_keys(0)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
		{
			name:       "encoded case variant is recognized",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=FoReIgN_KeYs%28ON%29",
			want:       "file:test.db?_pragma=FoReIgN_KeYs%28ON%29&_pragma=busy_timeout(5000)",
		},
		{
			name:       "later disabled duplicate is overridden",
			driver:     "sqlite",
			connection: "file:test.db?_pragma=foreign_keys(ON)&_pragma=foreign_keys(OFF)",
			want:       "file:test.db?_pragma=foreign_keys(ON)&_pragma=foreign_keys(OFF)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeConnection(tt.driver, tt.connection)
			if got != tt.want {
				t.Fatalf("normalizeConnection() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInitSQLiteEnforcesForeignKeys(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "app.db")
	database, err := Init(context.Background(), "sqlite", databasePath+"?_pragma=foreign_keys(0)&not_foreign_keys=1")
	if err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})

	var foreignKeys int
	if err := database.GetContext(context.Background(), &foreignKeys, "PRAGMA foreign_keys"); err != nil {
		t.Fatalf("read PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", foreignKeys)
	}

	var busyTimeout int
	if err := database.GetContext(context.Background(), &busyTimeout, "PRAGMA busy_timeout"); err != nil {
		t.Fatalf("read PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("PRAGMA busy_timeout = %d, want 5000", busyTimeout)
	}

	if _, err := database.ExecContext(context.Background(), `
		CREATE TABLE parents (id TEXT PRIMARY KEY);
		CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES parents(id) ON DELETE CASCADE);
	`); err != nil {
		t.Fatalf("create foreign key fixture: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), `INSERT INTO children (id, parent_id) VALUES ('orphan', 'missing')`); err == nil {
		t.Fatal("orphan insert through Init succeeded")
	}
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO parents (id) VALUES ('parent');
		INSERT INTO children (id, parent_id) VALUES ('child', 'parent');
		DELETE FROM parents WHERE id = 'parent';
	`); err != nil {
		t.Fatalf("exercise foreign key cascade: %v", err)
	}
	var childCount int
	if err := database.GetContext(context.Background(), &childCount, `SELECT COUNT(*) FROM children WHERE id = 'child'`); err != nil {
		t.Fatalf("count cascaded child: %v", err)
	}
	if childCount != 0 {
		t.Fatalf("cascaded child count = %d, want 0", childCount)
	}
}

func TestRunMigrationsSQLiteIdempotentAndSchemaUsable(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() first error = %v", err)
	}
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() second error = %v", err)
	}

	for _, table := range []string{
		"users",
		"profiles",
		"sessions",
		"auth_grants",
		"email_auth_challenges",
		"subscriptions",
		"checkout_reservations",
		"provider_events",
		"goals",
		"goal_entries",
		"files",
		"api_keys",
		"object_cleanup_jobs",
	} {
		assertSQLiteObjectExists(t, database, "table", table)
	}

	for _, index := range []string{
		"idx_auth_identities_provider_subject",
		"idx_auth_grants_user_type",
		"idx_files_owner_type",
		"idx_subscriptions_provider_subscription",
		"idx_checkout_reservations_provider_session",
		"idx_api_keys_user_status",
		"idx_api_keys_user_created",
		"idx_api_keys_user_status_created",
		"idx_api_keys_user_name",
		"idx_api_keys_user_last_used",
		"idx_api_keys_user_expires",
		"idx_email_auth_challenges_expires_at",
		"idx_object_cleanup_jobs_ready",
	} {
		assertSQLiteObjectExists(t, database, "index", index)
	}

	assertSQLiteColumnExists(t, database, "subscriptions", "provider")
	assertSQLiteColumnExists(t, database, "subscriptions", "latest_provider_event_id")
	assertSQLiteColumnExists(t, database, "users", "email")
	assertSQLiteColumnExists(t, database, "api_keys", "user_id")
	assertSQLiteColumnExists(t, database, "api_keys", "key_hash")
	assertSQLiteTextColumn(t, database, "users", "created_at")
	assertSQLiteTextColumn(t, database, "sessions", "expires_at")
	assertSQLiteTextColumn(t, database, "api_keys", "created_at")
	assertSQLiteTextColumn(t, database, "checkout_reservations", "expires_at")
	assertSQLiteTimestampTextOrdering(t, database)
	assertSQLiteForeignKeysRejectOrphans(t, database)
	assertSQLiteForeignKeysCascadeOwnedRows(t, database)
}

func TestPaymentProviderMigrationPreservesSQLiteData(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 1); err != nil {
		t.Fatalf("apply migration 001: %v", err)
	}
	seedPaymentProviderMigrationFixture(t, database)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migration 002: %v", err)
	}
	assertPaymentProviderMigrationFixture(t, database)
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("repeat migration startup: %v", err)
	}
}

func TestAPIKeyListIndexesMigrationPreservesSQLiteData(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 2); err != nil {
		t.Fatalf("apply migrations through 002: %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('api-index-user', 'api-index@example.com', '2026-07-25T12:00:00Z');
		INSERT INTO api_keys (
			id, key_id, user_id, name, key_prefix, key_hash,
			hash_version, actions, status, created_at, updated_at
		) VALUES (
			'api-index-key', 'akindex', 'api-index-user', 'Index Key',
			'gbp_akindex', 'api-index-hash', 1, '["goals:read"]',
			'active', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		);
	`); err != nil {
		t.Fatalf("seed API key index migration fixture: %v", err)
	}

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migration 003: %v", err)
	}

	var name string
	if err := database.QueryRowContext(
		context.Background(),
		`SELECT name FROM api_keys WHERE id='api-index-key'`,
	).Scan(&name); err != nil {
		t.Fatalf("load preserved API key: %v", err)
	}
	if name != "Index Key" {
		t.Fatalf("preserved API key name = %q, want Index Key", name)
	}
	for _, index := range []string{
		"idx_api_keys_user_created",
		"idx_api_keys_user_status_created",
		"idx_api_keys_user_name",
		"idx_api_keys_user_last_used",
		"idx_api_keys_user_expires",
	} {
		assertSQLiteObjectExists(t, database, "index", index)
	}
}

func TestMigrateDownSQLiteLatestMigrationAndBackUp(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "api_keys")
	assertSQLiteObjectExists(t, database, "table", "object_cleanup_jobs")

	assertSQLiteColumnExists(t, database, "sessions", "previous_token_hash")
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")
	assertSQLiteTextColumn(t, database, "profiles", "onboarded_at")
	if _, exists := sqliteColumnInfoIfExists(t, database, "users", "onboarded_at"); exists {
		t.Fatal("users.onboarded_at survived migration 007")
	}

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown(007) error = %v", err)
	}
	assertSQLiteTextColumn(t, database, "users", "onboarded_at")
	if _, exists := sqliteColumnInfoIfExists(t, database, "profiles", "onboarded_at"); exists {
		t.Fatal("profiles.onboarded_at survived rolling back migration 007")
	}

	// 006 changes data only, so stepping it down leaves the 005 schema.
	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown(006) error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")
	assertSQLiteColumnExists(t, database, "sessions", "previous_token_hash")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown(005) error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "superseded_refresh_tokens")
	assertSQLiteTextColumn(t, database, "sessions", "rotated_at")
	assertSQLiteObjectExists(t, database, "index", "idx_sessions_previous_token_hash")
	assertSQLiteObjectExists(t, database, "index", "idx_api_keys_user_created")
	assertSQLiteObjectExists(t, database, "table", "object_cleanup_jobs")
	assertSQLiteColumnExists(t, database, "subscriptions", "provider")
	assertSQLiteColumnExists(t, database, "subscriptions", "latest_provider_event_id")
	assertSQLiteObjectExists(t, database, "table", "api_keys")

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() after down error = %v", err)
	}
	assertSQLiteColumnExists(t, database, "subscriptions", "provider")
	assertSQLiteColumnExists(t, database, "subscriptions", "latest_provider_event_id")
	assertSQLiteObjectExists(t, database, "index", "idx_api_keys_user_created")
	assertSQLiteObjectExists(t, database, "index", "idx_sessions_previous_token_hash")
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")
	if _, exists := sqliteColumnInfoIfExists(t, database, "sessions", "rotated_at"); exists {
		t.Fatal("sessions.rotated_at survived the re-applied migration 005")
	}
	assertSQLiteObjectExists(t, database, "table", "api_keys")
	assertSQLiteObjectExists(t, database, "table", "object_cleanup_jobs")
	assertSQLiteTextColumn(t, database, "profiles", "onboarded_at")
}

// Hypothesis: moving onboarded_at to profiles loses or invents onboarding
// state, in either direction.
func TestProfileOnboardedAtMigrationPreservesStateSQLite(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := setupGoose("sqlite"); err != nil {
		t.Fatalf("setupGoose() error = %v", err)
	}
	if err := goose.UpTo(database, ".", 6); err != nil {
		t.Fatalf("apply migrations through 006: %v", err)
	}
	seedProfileOnboardedAtMigrationFixture(t, database)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migration 007: %v", err)
	}
	assertOnboardingState(t, database, "profiles", "user_id")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown(007) error = %v", err)
	}
	assertOnboardingState(t, database, "users", "id")
}

// seedProfileOnboardedAtMigrationFixture adds, at version 006, one onboarded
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
	if err := goose.UpTo(database, ".", 3); err != nil {
		t.Fatalf("apply migrations through 003: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)

	if err := goose.UpTo(database, ".", 4); err != nil {
		t.Fatalf("apply migration 004: %v", err)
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
	if err := goose.UpTo(database, ".", 4); err != nil {
		t.Fatalf("apply migrations through 004: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)
	seedSupersededRefreshTokenMigrationFixture(t, database)

	if err := goose.UpTo(database, ".", 5); err != nil {
		t.Fatalf("apply migration 005: %v", err)
	}

	assertSupersededRefreshTokenMigrationFixture(t, database)
	assertSQLiteObjectExists(t, database, "table", "superseded_refresh_tokens")
	assertSQLiteTextColumn(t, database, "superseded_refresh_tokens", "superseded_at")
	assertSQLiteObjectExists(t, database, "index", "idx_superseded_refresh_tokens_session_id")
	if _, exists := sqliteColumnInfoIfExists(t, database, "sessions", "rotated_at"); exists {
		t.Fatal("sessions.rotated_at survived migration 005")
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
	if err := goose.UpTo(database, ".", 4); err != nil {
		t.Fatalf("apply migrations through 004: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)
	seedSupersededRefreshTokenMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 5); err != nil {
		t.Fatalf("apply migration 005: %v", err)
	}
	seedConsumedRecoveryMigrationFixture(t, database)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("apply migration 006: %v", err)
	}

	assertConsumedRecoveryMigrationFixture(t, database)
}

// seedConsumedRecoveryMigrationFixture adds, at version 005, a session in the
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

func TestInitialSchemaEnforcesCanonicalEmailAndAuthArtifactConstraints(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('security-user', 'user@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO email_auth_challenges (
			id, user_id, email, purpose, browser_secret_hash, code_hash, expires_at, created_at
		) VALUES (
			'old-challenge', 'security-user', 'user@example.com', 'password_reset',
			'old-browser-hash', 'old-code-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		INSERT INTO auth_grants (id, user_id, type, token_hash, expires_at, created_at)
		VALUES ('old-grant', 'security-user', 'password_reset', 'old-grant-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z');
	`)
	if err != nil {
		t.Fatalf("seed constrained auth state: %v", err)
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('duplicate-user', 'user@example.com', '2026-07-05T15:19:23Z')
	`); err == nil {
		t.Fatal("duplicate email succeeded, want unique constraint error")
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO email_auth_challenges (
			id, user_id, email, purpose, browser_secret_hash, code_hash, expires_at, created_at
		) VALUES (
			'duplicate-browser', 'security-user', 'user@example.com', 'password_reset',
			'old-browser-hash', 'new-code-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:20:23Z'
		)
	`); err == nil {
		t.Fatal("duplicate browser-secret hash succeeded, want unique constraint error")
	}

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO auth_grants (id, user_id, type, token_hash, expires_at, created_at)
		VALUES ('new-grant', 'security-user', 'password_reset', 'new-grant-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:20:23Z')
	`); err == nil {
		t.Fatal("second auth grant of one type succeeded, want unique constraint error")
	}
}

func TestMigrateDownSQLiteInitialSchemaWithChallengeAndSession(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at) VALUES ('down-user', 'down@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (
			id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES (
			'down-session', 'down-user', 'down-session-hash',
			'2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z',
			'2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		INSERT INTO email_auth_challenges (
			id, user_id, email, purpose, browser_secret_hash, code_hash, expires_at, created_at
		) VALUES (
			'down-challenge', 'down-user', 'down@example.com', 'password_reset',
			'down-browser-hash', 'down-code-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z'
		);
	`)
	if err != nil {
		t.Fatalf("seed challenge and session: %v", err)
	}

	for version := 7; version >= 1; version-- {
		if err := MigrateDown(database, "sqlite"); err != nil {
			t.Fatalf("MigrateDown() version %d error = %v", version, err)
		}
	}

	assertSQLiteTableMissing(t, database, "users")
	assertSQLiteTableMissing(t, database, "sessions")
	assertSQLiteTableMissing(t, database, "email_auth_challenges")
}

func TestRunMigrationsPostgresCompatibility(t *testing.T) {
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

	schema := fmt.Sprintf("goboilerplate_test_%d", time.Now().UnixNano())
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
	if err := goose.UpTo(database, ".", 1); err != nil {
		t.Fatalf("apply postgres migration 001: %v", err)
	}
	seedPaymentProviderMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 2); err != nil {
		t.Fatalf("apply postgres migration 002: %v", err)
	}
	assertPaymentProviderMigrationFixture(t, database)
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO api_keys (
			id, key_id, user_id, name, key_prefix, key_hash,
			hash_version, actions, status, created_at, updated_at
		) VALUES (
			'postgres-api-index-key', 'akpgindex', 'migration-user', 'Postgres Index Key',
			'gbp_akpgindex', 'postgres-api-index-hash', 1, '["goals:read"]',
			'active', '2026-07-25T12:00:00Z', '2026-07-25T12:00:00Z'
		)
	`); err != nil {
		t.Fatalf("seed postgres API key index migration fixture: %v", err)
	}
	if err := goose.UpTo(database, ".", 3); err != nil {
		t.Fatalf("apply postgres migration 003: %v", err)
	}
	seedSessionRefreshMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 4); err != nil {
		t.Fatalf("apply postgres migration 004: %v", err)
	}
	assertSessionRefreshMigrationFixture(t, database)
	assertPostgresColumnExists(t, database, schema, "sessions", "previous_token_hash")
	assertPostgresTimestampColumn(t, database, schema, "sessions", "rotated_at")
	assertPostgresIndexExists(t, database, schema, "idx_sessions_previous_token_hash")
	seedSupersededRefreshTokenMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 5); err != nil {
		t.Fatalf("apply postgres migration 005: %v", err)
	}
	assertSupersededRefreshTokenMigrationFixture(t, database)
	seedConsumedRecoveryMigrationFixture(t, database)
	if err := goose.UpTo(database, ".", 6); err != nil {
		t.Fatalf("apply postgres migration 006: %v", err)
	}
	assertConsumedRecoveryMigrationFixture(t, database)
	seedProfileOnboardedAtMigrationFixture(t, database)
	if err := RunMigrations(database, "pgx"); err != nil {
		t.Fatalf("RunMigrations(postgres) error = %v", err)
	}
	assertOnboardingState(t, database, "profiles", "user_id")
	assertPostgresTimestampColumn(t, database, schema, "profiles", "onboarded_at")
	assertPostgresColumnMissing(t, database, schema, "users", "onboarded_at")
	assertPostgresTableExists(t, database, schema, "superseded_refresh_tokens")
	assertPostgresTimestampColumn(t, database, schema, "superseded_refresh_tokens", "superseded_at")
	assertPostgresIndexExists(t, database, schema, "idx_superseded_refresh_tokens_session_id")
	assertPostgresColumnMissing(t, database, schema, "sessions", "rotated_at")
	var preservedName string
	if err := database.QueryRowContext(
		context.Background(),
		`SELECT name FROM api_keys WHERE id='postgres-api-index-key'`,
	).Scan(&preservedName); err != nil {
		t.Fatalf("load preserved postgres API key: %v", err)
	}
	if preservedName != "Postgres Index Key" {
		t.Fatalf("preserved postgres API key name = %q, want Postgres Index Key", preservedName)
	}

	assertPostgresTableExists(t, database, schema, "users")
	assertPostgresTableExists(t, database, schema, "api_keys")
	assertPostgresTableExists(t, database, schema, "checkout_reservations")
	assertPostgresTableExists(t, database, schema, "object_cleanup_jobs")
	assertPostgresColumnExists(t, database, schema, "users", "email")
	assertPostgresColumnExists(t, database, schema, "subscriptions", "latest_provider_event_id")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_status")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_created")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_status_created")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_name")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_last_used")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_user_expires")
	assertPostgresIndexExists(t, database, schema, "idx_email_auth_challenges_expires_at")
	assertPostgresIndexExists(t, database, schema, "idx_checkout_reservations_provider_session")
	assertPostgresIndexExists(t, database, schema, "idx_object_cleanup_jobs_ready")
	assertPostgresTimestampColumn(t, database, schema, "users", "created_at")
	assertPostgresTimestampColumn(t, database, schema, "sessions", "expires_at")
	assertPostgresTimestampColumn(t, database, schema, "api_keys", "created_at")
	assertPostgresTimestampColumn(t, database, schema, "checkout_reservations", "expires_at")
	assertPostgresTimestampColumn(t, database, schema, "object_cleanup_jobs", "next_attempt_at")
}

func seedPaymentProviderMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at)
		VALUES ('migration-user', 'migration@example.com', '2026-07-25T12:00:00Z');
		INSERT INTO subscriptions (id, user_id, created_at, updated_at)
		VALUES (
			'migration-subscription',
			'migration-user',
			'2026-07-25T12:00:00Z',
			'2026-07-25T12:00:00Z'
		);
	`); err != nil {
		t.Fatalf("seed migration fixture: %v", err)
	}
}

func assertPaymentProviderMigrationFixture(t *testing.T, database *sql.DB) {
	t.Helper()

	var planID, status, provider string
	if err := database.QueryRowContext(
		context.Background(),
		`SELECT plan_id,status,provider FROM subscriptions WHERE id=$1`,
		"migration-subscription",
	).Scan(&planID, &status, &provider); err != nil {
		t.Fatalf("load migrated subscription: %v", err)
	}
	if planID != "free" || status != "active" || provider != "none" {
		t.Fatalf(
			"migrated subscription = plan %q, status %q, provider %q; want free, active, none",
			planID,
			status,
			provider,
		)
	}
}

func openSQLiteMigrationDB(t *testing.T) *sql.DB {
	t.Helper()

	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	dsn := "file:" + name + "?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})
	database.SetMaxOpenConns(1)

	return database
}

func assertSQLiteObjectExists(t *testing.T, database *sql.DB, objectType, name string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(
		context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`,
		objectType,
		name,
	).Scan(&count)
	if err != nil {
		t.Fatalf("query sqlite_master for %s %s: %v", objectType, name, err)
	}
	if count != 1 {
		t.Fatalf("sqlite %s %s count = %d, want 1", objectType, name, count)
	}
}

func assertSQLiteTableMissing(t *testing.T, database *sql.DB, name string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(
		context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`,
		"table",
		name,
	).Scan(&count)
	if err != nil {
		t.Fatalf("query sqlite_master for missing table %s: %v", name, err)
	}
	if count != 0 {
		t.Fatalf("sqlite table %s count = %d, want 0", name, count)
	}
}

func assertSQLiteColumnExists(t *testing.T, database *sql.DB, tableName, columnName string) {
	t.Helper()

	_ = sqliteColumnInfo(t, database, tableName, columnName)
}

func assertSQLiteTextColumn(t *testing.T, database *sql.DB, tableName, columnName string) {
	t.Helper()

	column := sqliteColumnInfo(t, database, tableName, columnName)
	if !strings.EqualFold(column.columnType, "TEXT") {
		t.Fatalf("column %s.%s type = %q, want TEXT", tableName, columnName, column.columnType)
	}
}

type sqliteColumn struct {
	columnType string
}

func sqliteColumnInfo(t *testing.T, database *sql.DB, tableName, columnName string) sqliteColumn {
	t.Helper()

	column, ok := sqliteColumnInfoIfExists(t, database, tableName, columnName)
	if ok {
		return column
	}

	t.Fatalf("column %s.%s was not found", tableName, columnName)

	return sqliteColumn{}
}

func sqliteColumnInfoIfExists(t *testing.T, database *sql.DB, tableName, columnName string) (sqliteColumn, bool) {
	t.Helper()

	rows, err := database.QueryContext(context.Background(), "PRAGMA table_info("+tableName+")")
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", tableName, err)
	}
	defer func() {
		_ = rows.Close()
	}()

	for rows.Next() {
		var (
			cid        int
			name       string
			columnType string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultVal, &pk); err != nil {
			t.Fatalf("scan PRAGMA table_info(%s): %v", tableName, err)
		}
		if name == columnName {
			return sqliteColumn{columnType: columnType}, true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate PRAGMA table_info(%s): %v", tableName, err)
	}

	return sqliteColumn{}, false
}

func assertSQLiteTimestampTextOrdering(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at) VALUES ('ordering-user', 'ordering@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at) VALUES
			('ordering-session-late', 'ordering-user', 'ordering-session-hash-late', '2026-07-05T15:19:24Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'),
			('ordering-session-early', 'ordering-user', 'ordering-session-hash-early', '2026-07-05T15:19:22Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
	`)
	if err != nil {
		t.Fatalf("seed timestamp ordering rows: %v", err)
	}

	var firstID string
	err = database.QueryRowContext(
		context.Background(),
		`SELECT id FROM sessions WHERE user_id = 'ordering-user' ORDER BY expires_at ASC LIMIT 1`,
	).Scan(&firstID)
	if err != nil {
		t.Fatalf("query timestamp ordering row: %v", err)
	}
	if firstID != "ordering-session-early" {
		t.Fatalf("first session by expires_at = %q, want ordering-session-early", firstID)
	}
}

func assertSQLiteForeignKeysRejectOrphans(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(
		context.Background(),
		`INSERT INTO profiles (id, user_id, name) VALUES ('profile-orphan', 'missing-user', 'Missing')`,
	)
	if err == nil {
		t.Fatal("orphan profile insert succeeded, want foreign key failure")
	}
}

func assertSQLiteForeignKeysCascadeOwnedRows(t *testing.T, database *sql.DB) {
	t.Helper()

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, email, created_at) VALUES ('cascade-user', 'cascade@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ('cascade-profile', 'cascade-user', 'Cascade', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at) VALUES ('cascade-session', 'cascade-user', 'cascade-session-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO subscriptions (id, user_id, plan_id, status, created_at, updated_at) VALUES ('cascade-subscription', 'cascade-user', 'free', 'active', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO checkout_reservations (
			id, subscription_id, provider, plan_id, interval,
			provider_price_id, customer_email, success_url, cancel_url, status,
			expires_at, created_at, updated_at
		) VALUES (
			'cascade-reservation', 'cascade-subscription', 'stripe', 'pro', 'monthly',
			'price_pro', 'cascade@example.com', 'https://example.com/success', 'https://example.com/cancel', 'pending',
			'2026-07-05T15:49:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		INSERT INTO api_keys (
			id, key_id, user_id, name, key_prefix, key_hash,
			hash_version, actions, status, created_at, updated_at
		) VALUES (
			'cascade-api-key', 'akcascade', 'cascade-user',
			'Cascade Key', 'gbp_akcascade', 'cascade-api-key-hash',
			1, '["goals:read"]', 'active', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		DELETE FROM users WHERE id = 'cascade-user';
	`)
	if err != nil {
		t.Fatalf("seed and delete cascade rows: %v", err)
	}

	for _, table := range []string{"profiles", "sessions", "api_keys"} {
		var count int
		err := database.QueryRowContext(
			context.Background(),
			"SELECT COUNT(*) FROM "+table+" WHERE user_id = 'cascade-user'",
		).Scan(&count)
		if err != nil {
			t.Fatalf("count cascade rows in %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s cascade row count = %d, want 0", table, count)
		}
	}

	var reservationCount int
	if err := database.QueryRowContext(
		context.Background(),
		`SELECT COUNT(*) FROM checkout_reservations WHERE subscription_id = 'cascade-subscription'`,
	).Scan(&reservationCount); err != nil {
		t.Fatalf("count cascaded checkout reservation: %v", err)
	}
	if reservationCount != 0 {
		t.Fatalf("checkout reservation cascade row count = %d, want 0", reservationCount)
	}
}

func assertPostgresTableExists(t *testing.T, database *sql.DB, schema, tableName string) {
	t.Helper()

	count := postgresTableCount(t, database, schema, tableName)
	if count != 1 {
		t.Fatalf("postgres table %s count = %d, want 1", tableName, count)
	}
}

func postgresTableCount(t *testing.T, database *sql.DB, schema, tableName string) int {
	t.Helper()

	var count int
	err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*)
		FROM information_schema.tables
		WHERE table_schema = $1 AND table_name = $2
	`, schema, tableName).Scan(&count)
	if err != nil {
		t.Fatalf("query postgres table %s: %v", tableName, err)
	}

	return count
}

func assertPostgresColumnMissing(t *testing.T, database *sql.DB, schema, tableName, columnName string) {
	t.Helper()

	if postgresColumnCount(t, database, schema, tableName, columnName) != 0 {
		t.Fatalf("postgres column %s.%s still exists", tableName, columnName)
	}
}

func assertPostgresColumnExists(t *testing.T, database *sql.DB, schema, tableName, columnName string) {
	t.Helper()

	if postgresColumnCount(t, database, schema, tableName, columnName) != 1 {
		t.Fatalf("postgres column %s.%s is missing", tableName, columnName)
	}
}

func postgresColumnCount(t *testing.T, database *sql.DB, schema, tableName, columnName string) int {
	t.Helper()

	var count int
	err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*)
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND column_name = $3
	`, schema, tableName, columnName).Scan(&count)
	if err != nil {
		t.Fatalf("query postgres column %s.%s: %v", tableName, columnName, err)
	}

	return count
}

func assertPostgresIndexExists(t *testing.T, database *sql.DB, schema, indexName string) {
	t.Helper()

	var count int
	err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*)
		FROM pg_indexes
		WHERE schemaname = $1 AND indexname = $2
	`, schema, indexName).Scan(&count)
	if err != nil {
		t.Fatalf("query postgres index %s: %v", indexName, err)
	}
	if count != 1 {
		t.Fatalf("postgres index %s count = %d, want 1", indexName, count)
	}
}

func assertPostgresTimestampColumn(t *testing.T, database *sql.DB, schema, tableName, columnName string) {
	t.Helper()

	var (
		dataType  string
		precision sql.NullInt64
	)
	err := database.QueryRowContext(context.Background(), `
		SELECT data_type, datetime_precision
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND column_name = $3
	`, schema, tableName, columnName).Scan(&dataType, &precision)
	if err != nil {
		t.Fatalf("query postgres timestamp column %s.%s: %v", tableName, columnName, err)
	}
	if dataType != "timestamp with time zone" {
		t.Fatalf("postgres column %s.%s data_type = %q, want timestamp with time zone", tableName, columnName, dataType)
	}
	if !precision.Valid || precision.Int64 != 0 {
		t.Fatalf("postgres column %s.%s datetime_precision = %v, want 0", tableName, columnName, precision)
	}
}

func quotePostgresIdent(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
