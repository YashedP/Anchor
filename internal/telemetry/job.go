package telemetry

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	jobRunsMetric     = "job.runs"
	jobDurationMetric = "job.duration"

	jobKeyLabel     = "job"
	jobOutcomeLabel = "outcome"
	jobOutcomeOK    = "ok"
	jobOutcomeError = "error"
	jobOutcomeIdle  = "idle"

	// jobPanic is the error.type of a run that never returned.
	jobPanic = "panic"
	// maxErrorText caps the error text kept on a failed run's span.
	maxErrorText = 1024
)

type jobContextKey struct{}

// Job is one run of background work, handed to the function RunJob runs. Its
// methods are safe for concurrent use.
type Job struct {
	span trace.Span
	// idle is set by Idle: record nothing more.
	idle atomic.Bool
	// discard is set just before the root span ends: the run was idle and
	// succeeded, so what it recorded before Idle goes too.
	discard atomic.Bool
	// held is set once jobSpanProcessor holds this run's trace.
	held atomic.Bool
}

// SetAttributes puts facts about the run on its span, such as how many items
// it handled or the id it worked on. Never put a secret here.
func (j *Job) SetAttributes(attributes ...attribute.KeyValue) {
	j.span.SetAttributes(attributes...)
}

// Idle declares that this run found nothing to do. Its trace is dropped,
// database spans included, and it is only counted. Call it as soon as that is
// known. A run that fails after Idle is still recorded, as an error.
func (j *Job) Idle() {
	j.idle.Store(true)
}

// JobOption changes how RunJob records a run.
type JobOption func(*jobOptions)

type jobOptions struct {
	limitSpans bool
	spans      int
}

// WithJobSpanBudget caps the database spans of one run, as WithSpanBudget
// does. The root span's db.spans_refused says how many were left out. Use it
// for a job whose statement count has no fixed bound.
func WithJobSpanBudget(spans int) JobOption {
	return func(options *jobOptions) {
		options.limitSpans = true
		options.spans = spans
	}
}

// RunJob runs one unit of background work under its own root span, and returns
// what fn returned. Statements and outbound calls made with the context fn
// receives join that trace. A panic in fn passes through after the span ended.
//
// name is both a span name and a metric label, so it must be a fixed phrase in
// the code, such as "database cleanup", never one holding an id. Ids go on
// Job.SetAttributes.
//
// Every run counts in job.runs and job.duration, labelled with job and with
// outcome: ok, error or idle. fn must wait for the goroutines it starts; a
// span that ends after the run is not covered by Idle.
func RunJob(ctx context.Context, name string, fn func(ctx context.Context, job *Job) error, options ...JobOption) error {
	var chosen jobOptions
	for _, option := range options {
		option(&chosen)
	}

	job := &Job{}
	jobCtx, span := Tracer().Start(context.WithValue(ctx, jobContextKey{}, job), name, trace.WithNewRoot())
	job.span = span

	var budget *SpanBudget
	if chosen.limitSpans {
		jobCtx, budget = WithSpanBudget(jobCtx, chosen.spans)
	}

	var (
		err      error
		returned bool
		started  = time.Now()
	)

	// No recover: the panic keeps its own value and stack, and a run ended by
	// runtime.Goexit is closed as well.
	defer func() {
		outcome := job.finish(err, returned, budget)
		recordJobRun(ctx, name, outcome, time.Since(started))
	}()

	err = fn(jobCtx, job)
	returned = true

	return err
}

// finish closes the root span and returns the run's outcome.
func (j *Job) finish(err error, returned bool, budget *SpanBudget) string {
	outcome := jobOutcomeOK

	switch {
	case !returned:
		outcome = jobOutcomeError

		j.span.SetAttributes(semconv.ErrorTypeKey.String(jobPanic))
		j.span.SetStatus(codes.Error, jobPanic)
	case err != nil:
		outcome = jobOutcomeError

		j.recordError(err)
	case j.idle.Load():
		outcome = jobOutcomeIdle

		j.discard.Store(true)
	}

	j.span.SetAttributes(attribute.String("job.outcome", outcome))

	if budget != nil && budget.Refused() > 0 {
		j.span.SetAttributes(attribute.Int64("db.spans_refused", budget.Refused()))
	}

	j.span.End()

	return outcome
}

// recordError writes the exception event itself instead of through
// span.RecordError, which would keep the query string of any URL in the text;
// http.Client quotes the whole URL in its errors.
func (j *Job) recordError(err error) {
	text := capText(cutURLQueries(err.Error()), maxErrorText)
	kind := semconv.ErrorType(err)

	j.span.SetAttributes(kind)
	j.span.AddEvent("exception", trace.WithAttributes(
		attribute.String("exception.type", kind.Value.AsString()),
		attribute.String("exception.message", text),
	))
	j.span.SetStatus(codes.Error, text)
}

// recordJobRun uses the caller's context, not the run's, so no metric exemplar
// points at the trace of an idle run.
func recordJobRun(ctx context.Context, name, outcome string, duration time.Duration) {
	labels := metric.WithAttributeSet(attribute.NewSet(
		attribute.String(jobKeyLabel, name),
		attribute.String(jobOutcomeLabel, outcome),
	))

	Counter(jobRunsMetric, "Background job runs finished").Add(ctx, 1, labels)
	Histogram(jobDurationMetric, "Duration of background job runs", "s", jobDurationBuckets()...).
		Record(ctx, duration.Seconds(), labels)
}

// jobDurationBuckets runs from an idle check to an hour, in seconds.
func jobDurationBuckets() []float64 {
	return []float64{0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300, 900, 3600}
}

// insideIdleJob reports whether the context belongs to a run declared idle.
func insideIdleJob(ctx context.Context) bool {
	job, ok := ctx.Value(jobContextKey{}).(*Job)

	return ok && job.idle.Load()
}

// cutURLQueries removes the query string and fragment of every URL in text.
func cutURLQueries(text string) string {
	const schemeEnd = "://"

	if !strings.Contains(text, schemeEnd) {
		return text
	}

	var cut strings.Builder

	for {
		start := strings.Index(text, schemeEnd)
		if start < 0 {
			cut.WriteString(text)

			return cut.String()
		}

		end := len(text)
		if length := strings.IndexAny(text[start:], " \t\r\n\"'`<>"); length >= 0 {
			end = start + length
		}

		link := text[start:end]
		if query := strings.IndexAny(link, "?#"); query >= 0 {
			link = link[:query]
		}

		cut.WriteString(text[:start])
		cut.WriteString(link)

		text = text[end:]
	}
}
