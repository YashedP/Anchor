package telemetry_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

var errNotSupported = errors.New("not supported")

// failingDriver is a driver whose every statement and transaction ends in err.
type failingDriver struct{ err error }

func (d failingDriver) Connect(context.Context) (driver.Conn, error) { return failingConn(d), nil }
func (d failingDriver) Driver() driver.Driver                        { return d }
func (d failingDriver) Open(string) (driver.Conn, error)             { return failingConn(d), nil }

type failingConn struct{ err error }

func (c failingConn) Prepare(string) (driver.Stmt, error) { return nil, errNotSupported }
func (c failingConn) Close() error                        { return nil }
func (c failingConn) Begin() (driver.Tx, error)           { return nil, c.err }

func (c failingConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, c.err
}

func (c failingConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, c.err
}

// Hypothesis: a failed statement's span quotes the value PostgreSQL refused,
// or hiding it also hides that the statement failed.
//
//nolint:paralleltest // Replaces the process-wide OpenTelemetry tracer provider.
func TestFailedStatementSpanHoldsOnlyTheErrorsKind(t *testing.T) {
	const marker = "secret-value"

	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	refused := &pgconn.PgError{
		Severity: "ERROR", Code: "22P02", Message: `invalid input syntax for type json: "` + marker + `"`, Detail: marker, Where: marker,
	}

	for name, test := range map[string]struct {
		err    error
		kind   string
		status codes.Code
	}{
		"postgres":       {refused, "sqlstate_22P02", codes.Error},
		"wrapped":        {fmt.Errorf("%s: %w", marker, refused), "sqlstate_22P02", codes.Error},
		"timeout":        {fmt.Errorf("%s: %w", marker, context.DeadlineExceeded), "timeout", codes.Error},
		"another error":  {errors.New(marker), "*errors.errorString", codes.Error}, //nolint:err113 // An error of no known kind.
		"no rows":        {sql.ErrNoRows, "", codes.Unset},
		"driver skipped": {driver.ErrSkip, "", codes.Unset},
	} {
		t.Run(name, func(t *testing.T) {
			spans.Reset()

			database := telemetry.OpenDBConnector(failingDriver{err: test.err}, "pgx")
			defer func() { _ = database.Close() }()

			ctx, parent := telemetry.Tracer().Start(context.Background(), "request")

			var got string

			queryErr := database.QueryRowContext(ctx, "SELECT $1::json", marker).Scan(&got)
			_, execErr := database.ExecContext(ctx, "UPDATE jobs SET a = $1", marker)
			_, beginErr := database.BeginTx(ctx, nil)

			parent.End()

			if queryErr == nil || execErr == nil || !errors.Is(beginErr, test.err) {
				t.Fatalf("errors = %v, %v, %v, want the driver's", queryErr, execErr, beginErr)
			}

			statements := 0

			for _, span := range spans.GetSpans() {
				if span.SpanKind != trace.SpanKindClient {
					continue
				}

				statements++

				checkFailedSpan(t, span, marker, test.kind, test.status)
			}

			if statements != 3 {
				t.Fatalf("%d database spans, want 3", statements)
			}
		})
	}
}

func checkFailedSpan(t *testing.T, span tracetest.SpanStub, marker, kind string, status codes.Code) {
	t.Helper()

	if text := fmt.Sprintf("%v %v %v", span.Attributes, span.Events, span.Status); strings.Contains(text, marker) {
		t.Errorf("span %q quotes the error: %s", span.Name, text)
	}

	got := ""

	for _, kv := range span.Attributes {
		if kv.Key == "error.type" {
			got = kv.Value.AsString()
		}
	}

	if span.Status.Code != status || got != kind || len(span.Events) != 0 {
		t.Errorf("span %q: status %v, error.type %q, events %v; want %v, %q and none", span.Name, span.Status, got, span.Events, status, kind)
	}
}
