//nolint:testpackage,paralleltest // Same-package tests swap in-memory exporters; RunJob uses the process-wide providers.
package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const testJob = "test job"

var errJobFailed = errors.New("job failed")

// installInMemory makes an in-memory provider set the process-wide one.
func installInMemory(t *testing.T) inMemory {
	t.Helper()

	sdk := newInMemory(t)

	otel.SetTracerProvider(sdk.tracer)
	otel.SetMeterProvider(sdk.meter)
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	return sdk
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()

	database, err := OpenDB("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("OpenDB() error = %v", err)
	}

	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })

	if _, err := database.ExecContext(context.Background(), "CREATE TABLE jobs (id INTEGER)"); err != nil {
		t.Fatalf("create table: %v", err)
	}

	return database
}

func runQueries(ctx context.Context, t *testing.T, database *sql.DB, count int) {
	t.Helper()

	for range count {
		var found int
		if err := database.QueryRowContext(ctx, "SELECT count(*) FROM jobs").Scan(&found); err != nil {
			t.Fatalf("query error = %v", err)
		}
	}
}

// jobOutcomes returns how many runs of testJob each outcome counted, and fails
// unless the duration metric agrees.
func (m inMemory) jobOutcomes(t *testing.T) map[string]int64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	if err := m.reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	runs, durations := map[string]int64{}, map[string]int64{}

	outcome := func(labels attribute.Set) string {
		name, _ := labels.Value(jobKeyLabel)
		value, _ := labels.Value(jobOutcomeLabel)

		// Prometheus overwrites a label called job with the service's name.
		if labels.HasValue("job") || name.AsString() != testJob || labels.Len() != 2 {
			t.Errorf("job metric labels = %v", labels.ToSlice())
		}

		return value.AsString()
	}

	for _, scope := range collected.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			switch data := recorded.Data.(type) {
			case metricdata.Sum[int64]:
				if recorded.Name != jobRunsMetric {
					continue
				}

				for _, point := range data.DataPoints {
					runs[outcome(point.Attributes)] = point.Value
				}
			case metricdata.Histogram[float64]:
				if recorded.Name != jobDurationMetric {
					continue
				}

				for _, point := range data.DataPoints {
					durations[outcome(point.Attributes)] = int64(point.Count) //nolint:gosec // A handful of runs.
				}
			}
		}
	}

	for key, count := range runs {
		if durations[key] != count {
			t.Errorf("outcome %q: %d runs but %d durations", key, count, durations[key])
		}
	}

	return runs
}

func spanNames(spans tracetest.SpanStubs) []string {
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name)
	}

	return names
}

func TestBusyJobExportsItsWholeTree(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	// A job is its own trace even when something already runs around it.
	outerCtx, outer := Tracer().Start(context.Background(), "outer")

	err := RunJob(outerCtx, testJob, func(ctx context.Context, job *Job) error {
		job.SetAttributes(attribute.Int("handled", 2))
		runQueries(ctx, t, database, 1)

		tx, err := database.BeginTx(ctx, nil)
		if err != nil {
			return err //nolint:wrapcheck // Reported by the test.
		}

		if _, err := tx.ExecContext(ctx, "INSERT INTO jobs (id) VALUES (?)", 1); err != nil {
			return err //nolint:wrapcheck // Reported by the test.
		}

		return tx.Commit()
	})
	if err != nil {
		t.Fatalf("RunJob() error = %v", err)
	}

	spans := sdk.endedSpans(t)

	outer.End()

	want := "SELECT jobs,sql.conn.begin_tx,INSERT jobs,sql.tx.commit," + testJob
	if got := strings.Join(spanNames(spans), ","); got != want {
		t.Fatalf("exported spans = %s, want %s", got, want)
	}

	root := spans[len(spans)-1]
	if root.Parent.IsValid() || root.SpanContext.TraceID() == outer.SpanContext().TraceID() {
		t.Error("the job's span is not the root of its own trace")
	}

	if handled, _ := spanAttribute(root, "handled"); handled != "2" {
		t.Errorf("handled = %q, want 2", handled)
	}

	if table, _ := spanAttribute(spans[0], "db.collection.name"); table != "jobs" {
		t.Errorf("db.collection.name = %q, want jobs", table)
	}

	for _, span := range spans[:len(spans)-1] {
		if span.Parent.SpanID() != root.SpanContext.SpanID() {
			t.Errorf("span %q is not a child of the job", span.Name)
		}
	}

	if got := sdk.jobOutcomes(t); len(got) != 1 || got[jobOutcomeOK] != 1 {
		t.Errorf("outcomes = %v, want one ok", got)
	}
}

func TestIdleJobExportsNothing(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	external := &http.Client{Transport: ExternalHTTPTransport(nil)}

	for range 3 {
		err := RunJob(context.Background(), testJob, func(ctx context.Context, job *Job) error {
			runQueries(ctx, t, database, maxHeldSpans-2)
			job.Idle()
			// More than could be held: once idle, there is no limit.
			runQueries(ctx, t, database, 2*maxHeldSpans)
			get(ctx, t, external, server.URL)

			return nil
		})
		if err != nil {
			t.Fatalf("RunJob() error = %v", err)
		}
	}

	if spans := sdk.endedSpans(t); len(spans) != 0 {
		t.Fatalf("idle runs exported %d spans, want none: %v", len(spans), spanNames(spans))
	}

	if got := sdk.jobOutcomes(t); len(got) != 1 || got[jobOutcomeIdle] != 3 {
		t.Errorf("outcomes = %v, want three idle", got)
	}
}

func TestFailedJobIsRecordedEvenAfterIdle(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	failure := &url.Error{Op: "Get", URL: "https://example.com/feed?key=secret-value#frag", Err: errJobFailed}

	err := RunJob(context.Background(), testJob, func(ctx context.Context, job *Job) error {
		runQueries(ctx, t, database, 1)
		job.Idle()

		return failure
	})
	if !errors.Is(err, errJobFailed) {
		t.Fatalf("RunJob() error = %v, want the function's own", err)
	}

	spans := sdk.endedSpans(t)
	if len(spans) != 2 {
		t.Fatalf("exported spans = %v, want the query and the job", spanNames(spans))
	}

	root := spans[1]
	if root.Status.Code != codes.Error {
		t.Errorf("status = %+v, want an error", root.Status)
	}

	checkNoErrorText(t, root, "example.com", "secret-value", errJobFailed.Error())

	if got := sdk.jobOutcomes(t); len(got) != 1 || got[jobOutcomeError] != 1 {
		t.Errorf("outcomes = %v, want one error", got)
	}
}

// checkNoErrorText fails when any part of the span quotes one of the texts.
func checkNoErrorText(t *testing.T, span tracetest.SpanStub, texts ...string) {
	t.Helper()

	recorded := fmt.Sprintf("%v %v %v", span.Attributes, span.Events, span.Status)
	for _, text := range texts {
		if strings.Contains(recorded, text) {
			t.Errorf("span %q quotes the error's %q: %s", span.Name, text, recorded)
		}
	}
}

type namedError struct{ kind string }

func (e namedError) Error() string     { return "secret-value" }
func (e namedError) ErrorType() string { return e.kind }

func TestFailedJobNamesItsErrorByKind(t *testing.T) {
	sdk := installInMemory(t)

	for want, err := range map[string]error{
		"sqlstate_22P02":       fmt.Errorf("store: %w", &pgconn.PgError{Code: "22P02", Message: `invalid json: "secret-value"`}),
		"timeout":              fmt.Errorf("secret-value: %w", context.DeadlineExceeded),
		"canceled":             fmt.Errorf("secret-value: %w", context.Canceled), // Not the caller's context.
		"rate_limited":         fmt.Errorf("ask: %w", namedError{kind: "rate_limited"}),
		"telemetry.namedError": namedError{},
		"*errors.errorString":  errors.New("secret-value"), //nolint:err113 // An error of no known kind.
	} {
		sdk.spans.Reset()

		if got := RunJob(context.Background(), testJob, func(context.Context, *Job) error { return err }); !errors.Is(got, err) {
			t.Errorf("RunJob() error = %v, want the function's own", got)
		}

		root := sdk.endedSpans(t)[0]
		if kind, _ := spanAttribute(root, "error.type"); kind != want || root.Status.Code != codes.Error || root.Status.Description != "" {
			t.Errorf("error.type = %q with status %+v, want %q and no description", kind, root.Status, want)
		}

		checkNoErrorText(t, root, "secret-value")
	}
}

// Hypothesis: a run past its own time limit is recorded like one the stopping
// process cut off, or the other way round when a run has both.
func TestJobTellsATimeLimitFromAStop(t *testing.T) {
	for name, test := range map[string]struct {
		limit       time.Duration
		stop        bool
		err         error
		interrupted string
		status      codes.Code
		outcome     string
		errorType   string
	}{
		"time limit":                 {time.Millisecond, false, errJobFailed, "", codes.Error, jobOutcomeError, jobTimeout},
		"stopped before the limit":   {time.Hour, true, errJobFailed, "true", codes.Unset, jobOutcomeInterrupted, ""},
		"limit before a later stop":  {-time.Second, true, errJobFailed, "", codes.Error, jobOutcomeError, jobTimeout},
		"failed with time remaining": {time.Hour, false, errJobFailed, "", codes.Error, jobOutcomeError, "*errors.errorString"},
		"finished despite the stop":  {time.Hour, true, nil, "", codes.Unset, jobOutcomeOK, ""},
	} {
		t.Run(name, func(t *testing.T) {
			sdk := installInMemory(t)

			worker, stop := context.WithCancel(context.Background())
			defer stop()

			limited, cancel := context.WithTimeout(worker, test.limit)
			defer cancel()

			err := RunJob(limited, testJob, func(ctx context.Context, _ *Job) error {
				if test.stop {
					stop()
				}

				if test.stop || test.limit < time.Hour {
					<-ctx.Done()
				}

				// What the work was doing hides why it ended.
				return test.err
			})
			if !errors.Is(err, test.err) {
				t.Fatalf("RunJob() error = %v, want the function's own", err)
			}

			root := sdk.endedSpans(t)[0]
			interrupted, _ := spanAttribute(root, "job.interrupted")
			outcome, _ := spanAttribute(root, "job.outcome")
			errorType, _ := spanAttribute(root, "error.type")

			if root.Status.Code != test.status || interrupted != test.interrupted || outcome != test.outcome || errorType != test.errorType {
				t.Errorf("root = %v %v", root.Status, root.Attributes)
			}

			if got := sdk.jobOutcomes(t); len(got) != 1 || got[test.outcome] != 1 {
				t.Errorf("outcomes = %v, want one %s", got, test.outcome)
			}
		})
	}
}

func TestPanickingJobEndsItsSpanAndStillPanics(t *testing.T) {
	sdk := installInMemory(t)

	func() {
		defer func() {
			if recovered := recover(); recovered != "boom" {
				t.Errorf("recovered %v, want the job's own panic", recovered)
			}
		}()

		_ = RunJob(context.Background(), testJob, func(context.Context, *Job) error { panic("boom") })
	}()

	spans := sdk.endedSpans(t)
	if len(spans) != 1 || spans[0].Status.Code != codes.Error {
		t.Fatalf("exported spans = %+v, want the failed job", spans)
	}

	if kind, _ := spanAttribute(spans[0], "error.type"); kind != panicKind {
		t.Errorf("error.type = %q, want %q", kind, panicKind)
	}

	if got := sdk.jobOutcomes(t); got[jobOutcomeError] != 1 {
		t.Errorf("outcomes = %v, want one error", got)
	}
}

func TestLongJobIsExportedWhileItRuns(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	const queries = maxHeldSpans + 10

	//nolint:contextcheck // The flush in endedSpans is the test's own, not the job's.
	err := RunJob(context.Background(), testJob, func(ctx context.Context, _ *Job) error {
		runQueries(ctx, t, database, queries)

		if got := len(sdk.endedSpans(t)); got != queries {
			t.Errorf("exported %d spans while the job runs, want %d", got, queries)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("RunJob() error = %v", err)
	}

	if got := len(sdk.endedSpans(t)); got != queries+1 {
		t.Errorf("exported %d spans, want every query and the job", got)
	}
}

func TestJobSpanBudget(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	const (
		budget  = 3
		queries = 10
	)

	err := RunJob(context.Background(), testJob, func(ctx context.Context, job *Job) error {
		runQueries(WithoutStatementSpans(ctx), t, database, 2)
		runQueries(ctx, t, database, queries)

		if got := job.SpanBudget(); got.Refused() != queries-budget || got.Bookkeeping() != 2 {
			t.Errorf("inside the run: refused %d, bookkeeping %d", got.Refused(), got.Bookkeeping())
		}

		return nil
	}, WithJobSpanBudget(budget))
	if err != nil {
		t.Fatalf("RunJob() error = %v", err)
	}

	spans := sdk.endedSpans(t)
	if len(spans) != budget+1 {
		t.Fatalf("exported %d spans, want %d queries and the job", len(spans), budget)
	}

	if refused, _ := spanAttribute(spans[budget], "db.spans_refused"); refused != "7" {
		t.Errorf("db.spans_refused = %q, want 7", refused)
	}

	if calls, _ := spanAttribute(spans[budget], "db.bookkeeping_calls"); calls != "2" {
		t.Errorf("db.bookkeeping_calls = %q, want 2", calls)
	}
}

func TestFinishedJobsLeaveNothingInMemory(t *testing.T) {
	processor := newJobSpanProcessor(tracetest.NewSpanRecorder())
	recorder := newTestTracer(t, processor)

	for _, idle := range []bool{true, false} {
		err := RunJob(context.Background(), testJob, func(ctx context.Context, job *Job) error {
			_, child := recorder.Start(ctx, "child")
			child.End()

			if len(processor.traces) != 1 {
				t.Errorf("%d traces held during the run, want 1", len(processor.traces))
			}

			if idle {
				job.Idle()
			}

			return nil
		})
		if err != nil {
			t.Fatalf("RunJob() error = %v", err)
		}
	}

	if len(processor.traces) != 0 {
		t.Errorf("%d traces held after their jobs ended, want none", len(processor.traces))
	}
}

//nolint:ireturn // The OpenTelemetry API hands out tracers as interfaces.
func newTestTracer(t *testing.T, processor *jobSpanProcessor) trace.Tracer {
	t.Helper()

	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(processor))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	return provider.Tracer("test")
}

func TestJobRunsWithTelemetryOff(t *testing.T) {
	otel.SetTracerProvider(tracenoop.NewTracerProvider())

	ran := false
	err := RunJob(context.Background(), testJob, func(_ context.Context, job *Job) error {
		ran = true

		job.SetAttributes(attribute.Bool("ran", true))
		job.Idle()

		return nil
	}, WithJobSpanBudget(1))

	if err != nil || !ran {
		t.Fatalf("RunJob() = %v, ran %t", err, ran)
	}
}
