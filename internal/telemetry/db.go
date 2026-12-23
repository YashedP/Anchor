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
// so a busy worker cannot flood the trace store with one-query traces. Work
// under WithSpanBudget records at most that many query spans.
func OpenDB(driverName, dataSourceName string) (*sql.DB, error) {
	options := dbOptions(driverName)

	database, err := otelsql.Open(driverName, dataSourceName, options...)
	if err != nil {
		return nil, fmt.Errorf("open instrumented database: %w", err)
	}

	registerPoolMetrics(database, options)

	return database, nil
}

// OpenDBConnector is OpenDB for a pool built from a driver connector, such as
// pgx's stdlib.GetConnector with a parsed configuration. driverName is the
// database/sql name the pool would otherwise be opened with.
func OpenDBConnector(connector driver.Connector, driverName string) *sql.DB {
	options := dbOptions(driverName)
	database := otelsql.OpenDB(connector, options...)

	registerPoolMetrics(database, options)

	return database
}

func dbOptions(driverName string) []otelsql.Option {
	return []otelsql.Option{
		otelsql.WithAttributes(attribute.String("db.system.name", dbSystemName(driverName))),
		otelsql.WithSpanNameFormatter(statementSpanName),
		otelsql.WithAttributesGetter(statementAttributes),
		otelsql.WithSpanOptions(otelsql.SpanOptions{
			OmitConnResetSession: true,
			OmitConnPrepare:      true,
			OmitConnectorConnect: true,
			OmitRows:             true,
			SpanFilter:           recordsStatement,
		}),
	}
}

func registerPoolMetrics(database *sql.DB, options []otelsql.Option) {
	if _, err := otelsql.RegisterDBStatsMetrics(database, options...); err != nil {
		slog.Warn("database pool metrics not registered", "error", err.Error())
	}
}

// recordsStatement is the span filter: a run already declared idle records
// nothing more, and everything else follows insideTrace.
func recordsStatement(ctx context.Context, method otelsql.Method, query string, args []driver.NamedValue) bool {
	return !insideIdleJob(ctx) && insideTrace(ctx, method, query, args)
}

func insideTrace(ctx context.Context, _ otelsql.Method, _ string, _ []driver.NamedValue) bool {
	return trace.SpanContextFromContext(ctx).IsValid() && takeSpan(ctx)
}

func dbSystemName(driverName string) string {
	switch driverName {
	case "pgx":
		return "postgresql"
	default:
		return driverName
	}
}
