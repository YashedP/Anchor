package telemetry

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"

	"github.com/XSAM/otelsql"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

// OpenDB opens a database/sql pool whose queries appear as spans inside the
// request that ran them, and registers connection-pool metrics. Spans carry
// the SQL text with its placeholders, never the argument values. Work with no
// span in its context, such as migrations and background jobs, is not traced,
// so a busy worker cannot flood the trace store with one-query traces. Work
// under WithSpanBudget records at most that many query spans. A failed
// statement's span says only the error's kind, never its text.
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
		otelsql.WithTracerProvider(kindOnlyProvider{otel.GetTracerProvider()}),
		otelsql.WithAttributes(attribute.String("db.system.name", dbSystemName(driverName))),
		otelsql.WithSpanNameFormatter(statementSpanName),
		otelsql.WithAttributesGetter(statementAttributes),
		otelsql.WithSpanOptions(otelsql.SpanOptions{
			OmitConnResetSession: true,
			OmitConnPrepare:      true,
			OmitConnectorConnect: true,
			OmitRows:             true,
			SpanFilter:           recordsStatement,
			RecordError:          failsStatement,
		}),
	}
}

// failsStatement reports whether err marks a statement's span as failed. "No
// rows" is an answer, and ErrSkip sends database/sql to another driver method.
func failsStatement(err error) bool {
	return !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, driver.ErrSkip)
}

// kindOnlyProvider makes spans that record an error by its kind alone.
// PostgreSQL quotes the value it refuses ("invalid input syntax for type json:
// ..."), and otelsql puts an error's text on the span with span.RecordError.
// Its RecordError option cannot stop only that: turned off, it also leaves the
// error status out, and no other hook is given the span. So otelsql gets spans
// whose RecordError keeps the kind, and still sets the status itself.
type kindOnlyProvider struct{ trace.TracerProvider }

//nolint:ireturn // The interface of OpenTelemetry.
func (p kindOnlyProvider) Tracer(name string, options ...trace.TracerOption) trace.Tracer {
	return kindOnlyTracer{p.TracerProvider.Tracer(name, options...)}
}

type kindOnlyTracer struct{ trace.Tracer }

//nolint:ireturn // The interface of OpenTelemetry.
func (t kindOnlyTracer) Start(ctx context.Context, name string, options ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := t.Tracer.Start(ctx, name, options...) //nolint:spancheck // The caller ends it.

	return ctx, kindOnlySpan{panicSafeSpan{span}} //nolint:spancheck // The caller ends it.
}

type kindOnlySpan struct{ trace.Span }

func (s kindOnlySpan) RecordError(err error, _ ...trace.EventOption) {
	if err != nil {
		s.SetAttributes(semconv.ErrorTypeKey.String(ErrorKind(err)))
	}
}

func registerPoolMetrics(database *sql.DB, options []otelsql.Option) {
	if _, err := otelsql.RegisterDBStatsMetrics(database, options...); err != nil {
		slog.Warn("database pool metrics not registered", "error", err.Error())
	}
}

// recordsStatement is the span filter: a run already declared idle records
// nothing more, bookkeeping statements are only counted, and everything else
// follows insideTrace.
func recordsStatement(ctx context.Context, method otelsql.Method, query string, args []driver.NamedValue) bool {
	return !insideIdleJob(ctx) && !isBookkeeping(ctx) && insideTrace(ctx, method, query, args)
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
