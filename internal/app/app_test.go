//nolint:paralleltest // Application startup tests mutate Goose package-level migration state.
package app_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/app"
	"github.com/YashedP/Anchor/internal/config"
)

func TestNewAppliesMigrationsAndRestartIsIdempotent(t *testing.T) {
	cfg := testConfig("sqlite", filepath.Join(t.TempDir(), "anchor.db"))

	first, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() on empty database error = %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("Close() first application error = %v", err)
	}

	second, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() on migrated database error = %v", err)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("Close() second application error = %v", err)
	}
}

func TestNewFailsWhenStartupMigrationCannotRun(t *testing.T) {
	cfg := testConfig("sqlite", "file:anchor-read-only?mode=memory&cache=shared&_pragma=query_only(1)")

	application, err := app.New(context.Background(), cfg)
	if application != nil {
		_ = application.Close()
	}

	if err == nil {
		t.Fatal("New() succeeded when migrations could not write")
	}

	if !strings.Contains(err.Error(), "failed to run migrations") {
		t.Fatalf("New() error = %v, want migration failure", err)
	}
}

func TestNewAppliesPostgresMigrationsAndRestartIsIdempotent(t *testing.T) {
	dsn := os.Getenv("GOBOILERPLATE_POSTGRES_TEST_DSN")
	if dsn == "" {
		t.Skip("GOBOILERPLATE_POSTGRES_TEST_DSN is not set")
	}

	administrator, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open PostgreSQL administrator connection: %v", err)
	}

	t.Cleanup(func() { _ = administrator.Close() })

	schema := fmt.Sprintf("anchor_app_startup_%d", time.Now().UnixNano())
	quotedSchema := `"` + strings.ReplaceAll(schema, `"`, `""`) + `"`

	if _, err := administrator.ExecContext(context.Background(), "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create PostgreSQL schema: %v", err)
	}

	t.Cleanup(func() {
		_, _ = administrator.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE")
	})

	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}

	cfg := testConfig("pgx", dsn+separator+"search_path="+url.QueryEscape(schema))

	first, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() on empty PostgreSQL schema error = %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("Close() first PostgreSQL application error = %v", err)
	}

	second, err := app.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New() on migrated PostgreSQL schema error = %v", err)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("Close() second PostgreSQL application error = %v", err)
	}
}

func testConfig(driver, databasePath string) *config.Config {
	return &config.Config{
		AppName:                           "Anchor",
		AppEnv:                            "development",
		AppURL:                            "http://localhost:8090",
		FrontendURL:                       "http://localhost:3000",
		DBDriver:                          driver,
		DBConnection:                      databasePath,
		APIKeyPrefix:                      "anchor",
		APIKeyHashPepper:                  bytes.Repeat([]byte{1}, 32),
		APIKeyRateLimitWindow:             time.Minute,
		APIKeyFailedRateLimitWindow:       time.Minute,
		AnchorDataEncryptionKey:           bytes.Repeat([]byte{2}, 32),
		AnchorDataEncryptionKeyVersion:    1,
		PushoverAPIURL:                    "https://api.pushover.net",
		EmailFrom:                         "noreply@example.test",
		SessionExpiry:                     time.Hour,
		AccessTokenExpiry:                 5 * time.Minute,
		EmailTokenExpiry:                  time.Minute,
		APIKeyUsageMetadataUpdateInterval: time.Hour,
	}
}
