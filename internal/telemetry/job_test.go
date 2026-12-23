//nolint:testpackage,paralleltest // Same-package tests swap in-memory exporters; RunJob uses the process-wide providers.
package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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

		if name.AsString() != testJob || labels.Len() != 2 {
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
	if root.Status.Code != codes.Error || !strings.Contains(root.Status.Description, "https://example.com/feed") {
		t.Errorf("status = %+v, want the error with its URL", root.Status)
	}

	if len(root.Events) != 1 || root.Events[0].Name != "exception" {
		t.Fatalf("events = %v, want one exception", root.Events)
	}

	recorded := make([]string, 0, 1+len(root.Events[0].Attributes))
	recorded = append(recorded, root.Status.Description)

	for _, attr := range root.Events[0].Attributes {
		recorded = append(recorded, attr.Value.String())
	}

	if strings.Contains(strings.Join(recorded, " "), "secret-value") {
		t.Errorf("the span keeps the URL's query string: %q", recorded)
	}

	if got := sdk.jobOutcomes(t); len(got) != 1 || got[jobOutcomeError] != 1 {
		t.Errorf("outcomes = %v, want one error", got)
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

	if kind, _ := spanAttribute(spans[0], "error.type"); kind != jobPanic {
		t.Errorf("error.type = %q, want %q", kind, jobPanic)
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

	err := RunJob(context.Background(), testJob, func(ctx context.Context, _ *Job) error {
		runQueries(ctx, t, database, queries)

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
