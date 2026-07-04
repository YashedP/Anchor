package db

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

const (
	dataDirMode     = 0o755
	maxOpenConns    = 25
	maxIdleConns    = 5
	connMaxLifetime = 5 * time.Minute
)

const sqliteBusyTimeoutPragma = "_pragma=busy_timeout(5000)"

func Init(ctx context.Context, driver, connection string) (*sqlx.DB, error) {
	// SQLite: create data directory if needed
	if driver == "sqlite" {
		dir := filepath.Dir(connection)

		err := os.MkdirAll(dir, dataDirMode)
		if err != nil {
			return nil, fmt.Errorf("failed to create data directory: %w", err)
		}
	}

	connection = normalizeConnection(driver, connection)

	db, err := sqlx.Connect(driver, connection)
	if err != nil {
		return nil, fmt.Errorf("failed to connect: %w", err)
	}

	// Connection pool configuration (good defaults for all drivers)
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxIdleConns)
	db.SetConnMaxLifetime(connMaxLifetime)

	slog.Info("database connected", "driver", driver)

	err = db.PingContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	return db, nil
}

func normalizeConnection(driver, connection string) string {
	if driver != "sqlite" || sqliteDSNHasBusyTimeout(connection) {
		return connection
	}

	separator := "?"
	if strings.Contains(connection, "?") {
		separator = "&"
	}
	if strings.HasSuffix(connection, "?") || strings.HasSuffix(connection, "&") {
		separator = ""
	}

	return connection + separator + sqliteBusyTimeoutPragma
}

func sqliteDSNHasBusyTimeout(connection string) bool {
	queryStart := strings.Index(connection, "?")
	if queryStart == -1 {
		return false
	}

	return strings.Contains(strings.ToLower(connection[queryStart+1:]), "busy_timeout")
}
