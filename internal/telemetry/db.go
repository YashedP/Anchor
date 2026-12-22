package telemetry

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"log/slog"

	"github.com/XSAM/otelsql"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// OpenDB opens a database/sql pool whose queries appear as spans inside the
// request that ran them, and registers connection-pool metrics. Spans carry
// the SQL text with its placeholders, never the argument values. Work with no
// span in its context, such as migrations and background jobs, is not traced,
// so a busy worker cannot flood the trace store with one-query traces.
func OpenDB(driverName, dataSourceName string) (*sql.DB, error) {
	options := []otelsql.Option{
		otelsql.WithAttributes(attribute.String("db.system.name", dbSystemName(driverName))),
		otelsql.WithSpanOptions(otelsql.SpanOptions{
			OmitConnResetSession: true,
			OmitConnPrepare:      true,
			OmitConnectorConnect: true,
			OmitRows:             true,
			SpanFilter:           insideTrace,
		}),
	}

	database, err := otelsql.Open(driverName, dataSourceName, options...)
	if err != nil {
		return nil, fmt.Errorf("open instrumented database: %w", err)
	}

	if _, err := otelsql.RegisterDBStatsMetrics(database, options...); err != nil {
		slog.Warn("database pool metrics not registered", "error", err.Error())
	}

	return database, nil
}

func insideTrace(ctx context.Context, _ otelsql.Method, _ string, _ []driver.NamedValue) bool {
	return trace.SpanContextFromContext(ctx).IsValid()
}

func dbSystemName(driverName string) string {
	switch driverName {
	case "pgx":
		return "postgresql"
	default:
		return driverName
	}
}
