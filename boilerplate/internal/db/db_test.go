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
	database, err := Init(context.Background(), "sqlite", databasePath)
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
		"tokens",
		"auth_grants",
		"login_attempts",
		"subscriptions",
		"provider_events",
		"goals",
		"goal_entries",
		"files",
		"api_keys",
	} {
		assertSQLiteObjectExists(t, database, "table", table)
	}

	for _, index := range []string{
		"idx_users_primary_email",
		"idx_auth_identities_provider_subject",
		"idx_auth_grants_active_user_type",
		"idx_files_owner_type",
		"idx_subscriptions_provider_subscription",
		"idx_api_keys_key_id",
		"idx_user_emails_user_id_unique",
		"idx_tokens_active_user_type",
		"idx_rate_limit_events_key_time",
	} {
		assertSQLiteObjectExists(t, database, "index", index)
	}

	assertSQLiteColumnExists(t, database, "subscriptions", "provider")
	assertSQLiteColumnExists(t, database, "api_keys", "user_id")
	assertSQLiteColumnExists(t, database, "api_keys", "key_hash")
	assertSQLiteColumnMissing(t, database, "api_keys", "created_by_user_id")
	assertSQLiteColumnType(t, database, "users", "created_at", "TEXT")
	assertSQLiteColumnType(t, database, "sessions", "expires_at", "TEXT")
	assertSQLiteColumnType(t, database, "api_keys", "created_at", "TEXT")
	assertSQLiteTimestampTextOrdering(t, database)
	assertSQLiteForeignKeysRejectOrphans(t, database)
	assertSQLiteForeignKeysCascadeOwnedRows(t, database)
}

func TestMigrateDownSQLiteLatestMigrationAndBackUp(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "api_keys")
	assertSQLiteObjectExists(t, database, "table", "rate_limit_keys")

	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() error = %v", err)
	}
	assertSQLiteTableMissing(t, database, "rate_limit_keys")
	assertSQLiteObjectExists(t, database, "table", "api_keys")

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() after down error = %v", err)
	}
	assertSQLiteObjectExists(t, database, "table", "api_keys")
	assertSQLiteObjectExists(t, database, "table", "rate_limit_keys")
}

func TestAuthSecurityMigrationRemovesAliasesAndCollapsesActiveTokens(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	if err := MigrateDown(database, "sqlite"); err != nil {
		t.Fatalf("MigrateDown() security migration error = %v", err)
	}

	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, primary_email, created_at)
		VALUES ('security-user', 'primary@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO user_emails (id, user_id, email, created_at, updated_at)
		VALUES
			('primary-email', 'security-user', 'primary@example.com', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'),
			('retired-email', 'security-user', 'retired@example.com', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO tokens (id, user_id, type, token_hash, expires_at, created_at)
		VALUES
			('old-token', 'security-user', 'forgot_password', 'old-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z'),
			('new-token', 'security-user', 'forgot_password', 'new-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:20:23Z');
	`)
	if err != nil {
		t.Fatalf("seed pre-hardening state: %v", err)
	}

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() security migration error = %v", err)
	}
	assertSQLiteQueryCount(t, database, `SELECT COUNT(*) FROM user_emails WHERE user_id = 'security-user' AND email = 'primary@example.com'`, 1)
	assertSQLiteQueryCount(t, database, `SELECT COUNT(*) FROM user_emails WHERE user_id = 'security-user' AND email = 'retired@example.com'`, 0)
	assertSQLiteQueryCount(t, database, `SELECT COUNT(*) FROM tokens WHERE user_id = 'security-user' AND type = 'forgot_password' AND used_at IS NULL`, 1)
}

func TestMigrateDownSQLiteInitialSchemaWithTokenAndSession(t *testing.T) {
	database := openSQLiteMigrationDB(t)

	if err := RunMigrations(database, "sqlite"); err != nil {
		t.Fatalf("RunMigrations() error = %v", err)
	}
	_, err := database.ExecContext(context.Background(), `
		INSERT INTO users (id, primary_email, created_at) VALUES ('down-user', 'down@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (
			id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at
		) VALUES (
			'down-session', 'down-user', 'down-session-hash',
			'2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z',
			'2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z'
		);
		INSERT INTO tokens (
			id, user_id, type, token_hash, expires_at, created_at
		) VALUES (
			'down-token', 'down-user', 'recent_auth_magic_link',
			'down-token-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z'
		);
	`)
	if err != nil {
		t.Fatalf("seed token and session: %v", err)
	}

	for version := 4; version >= 1; version-- {
		if err := MigrateDown(database, "sqlite"); err != nil {
			t.Fatalf("MigrateDown() version %d error = %v", version, err)
		}
	}

	assertSQLiteTableMissing(t, database, "users")
	assertSQLiteTableMissing(t, database, "sessions")
	assertSQLiteTableMissing(t, database, "tokens")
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

	if err := RunMigrations(database, "pgx"); err != nil {
		t.Fatalf("RunMigrations(postgres) error = %v", err)
	}

	assertPostgresTableExists(t, database, schema, "users")
	assertPostgresTableExists(t, database, schema, "api_keys")
	assertPostgresIndexExists(t, database, schema, "idx_api_keys_key_id")
	assertPostgresTimestampColumn(t, database, schema, "users", "created_at")
	assertPostgresTimestampColumn(t, database, schema, "sessions", "expires_at")
	assertPostgresTimestampColumn(t, database, schema, "api_keys", "created_at")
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

func assertSQLiteQueryCount(t *testing.T, database *sql.DB, query string, want int) {
	t.Helper()

	var got int
	if err := database.QueryRowContext(context.Background(), query).Scan(&got); err != nil {
		t.Fatalf("query count error = %v", err)
	}
	if got != want {
		t.Fatalf("query count = %d, want %d; query = %s", got, want, query)
	}
}

func assertSQLiteColumnExists(t *testing.T, database *sql.DB, tableName, columnName string) {
	t.Helper()

	_ = sqliteColumnInfo(t, database, tableName, columnName)
}

func assertSQLiteColumnMissing(t *testing.T, database *sql.DB, tableName, columnName string) {
	t.Helper()

	if _, ok := sqliteColumnInfoIfExists(t, database, tableName, columnName); ok {
		t.Fatalf("column %s.%s exists, want missing", tableName, columnName)
	}
}

func assertSQLiteColumnType(t *testing.T, database *sql.DB, tableName, columnName, wantType string) {
	t.Helper()

	column := sqliteColumnInfo(t, database, tableName, columnName)
	if !strings.EqualFold(column.columnType, wantType) {
		t.Fatalf("column %s.%s type = %q, want %q", tableName, columnName, column.columnType, wantType)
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
		INSERT INTO users (id, primary_email, created_at) VALUES ('ordering-user', 'ordering@example.com', '2026-07-05T15:19:23Z');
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
		INSERT INTO users (id, primary_email, created_at) VALUES ('cascade-user', 'cascade@example.com', '2026-07-05T15:19:23Z');
		INSERT INTO profiles (id, user_id, name, created_at, updated_at) VALUES ('cascade-profile', 'cascade-user', 'Cascade', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
		INSERT INTO sessions (id, user_id, token_hash, expires_at, created_at, last_seen_at, recent_auth_verified_at) VALUES ('cascade-session', 'cascade-user', 'cascade-session-hash', '2026-07-06T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z', '2026-07-05T15:19:23Z');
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
}

func assertPostgresTableExists(t *testing.T, database *sql.DB, schema, tableName string) {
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
	if count != 1 {
		t.Fatalf("postgres table %s count = %d, want 1", tableName, count)
	}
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
