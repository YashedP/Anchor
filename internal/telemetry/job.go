package telemetry

import (
	"context"
	"errors"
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
	jobRunMetric      = "job.last_run"
	jobSuccessMetric  = "job.last_success"

	// jobKeyLabel is not "job": Prometheus gives every series a job label of
	// its own, the service, and it would replace this one.
	jobKeyLabel           = "job.name"
	jobOutcomeLabel       = "outcome"
	jobOutcomeOK          = "ok"
	jobOutcomeError       = "error"
	jobOutcomeIdle        = "idle"
	jobOutcomeInterrupted = "interrupted"

	// jobTimeout is the error.type of a run that its context's deadline ended.
	jobTimeout = "timeout"
)

type jobContextKey struct{}

// Job is one run of background work, handed to the function RunJob runs. Its
// methods are safe for concurrent use.
type Job struct {
	span trace.Span
	// budget is WithJobSpanBudget's, or an unused one.
	budget *SpanBudget
	// clientBudget is WithJobClientSpanBudget's, or an unused one.
	clientBudget *ClientSpanBudget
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

// SpanBudget returns the budget set with WithJobSpanBudget, so the run can read
// what its trace left out. Without that option its counts stay zero. It is
// never nil.
func (j *Job) SpanBudget() *SpanBudget {
	return j.budget
}

// ClientSpanBudget is SpanBudget for outside calls and waits, set with
// WithJobClientSpanBudget.
func (j *Job) ClientSpanBudget() *ClientSpanBudget {
	return j.clientBudget
}

// JobOption changes how RunJob records a run.
type JobOption func(*jobOptions)

type jobOptions struct {
	limitSpans bool
	spans      int

	limitClientSpans           bool
	clientSpans, clientReserve int

	scopes []UnitScope
}

// WithJobSpanBudget caps the database spans of one run, as WithSpanBudget
// does. The root span's db.spans_refused says how many were left out, and
// db.bookkeeping_calls how many calls ran under WithoutStatementSpans. Use it
// for a job whose statement count has no fixed bound.
func WithJobSpanBudget(spans int) JobOption {
	return func(options *jobOptions) {
		options.limitSpans = true
		options.spans = spans
	}
}

// WithJobClientSpanBudget caps the spans of one run's outside calls and waits,
// as WithClientSpanBudget does: at most spans, the last reserve of them only for
// calls that failed or were slow. The root span's client.spans_refused says how
// many were left out.
func WithJobClientSpanBudget(spans, reserve int) JobOption {
	return func(options *jobOptions) {
		options.limitClientSpans = true
		options.clientSpans = spans
		options.clientReserve = reserve
	}
}

// WithJobLastSuccess asked for the gauge job.last_success. Every run records it
// now, so the option changes nothing. It stays for the commands that name it.
func WithJobLastSuccess() JobOption {
	return func(*jobOptions) {}
}

// RunJob runs one unit of background work under its own root span, and returns
// what fn returned. Statements and outbound calls made with the context fn
// receives join that trace. A panic in fn passes through after the span ended.
//
// name is both a span name and a metric label, so it must be a fixed phrase in
// the code, such as "database cleanup", never one holding an id. Ids go on
// Job.SetAttributes.
//
// A failed run's span holds the error's kind (ErrorKind), never its text, and
// RunJob logs nothing: log the error inside fn, so the line has the trace's id.
// An error returned after ctx was cancelled, as when the process stops, is no
// failure: the run is recorded as interrupted. One returned after ctx's
// deadline passed is a failure of kind "timeout".
//
// Every run counts in job.runs and job.duration, labelled with job.name and
// with outcome: ok, error, idle or interrupted. Every run also sets the gauge
// job.last_run, and one that ended ok or idle job.last_success, to its end in
// Unix seconds, labelled job.name. They are what tells that a command ran that is
// a new process each time: its job.runs starts at 1 on every run, so the
// counter's increase never shows one. fn must wait for the goroutines it starts;
// a span that ends after the run is not covered by Idle.
func RunJob(ctx context.Context, name string, fn func(ctx context.Context, job *Job) error, options ...JobOption) error {
	var chosen jobOptions
	for _, option := range options {
		option(&chosen)
	}

	job := &Job{budget: &SpanBudget{}, clientBudget: &ClientSpanBudget{}}
	ctx = withoutRequestBudgets(ctx)
	jobCtx, span := Tracer().Start(context.WithValue(ctx, jobContextKey{}, job), name, trace.WithNewRoot())
	job.span = span

	if chosen.limitSpans {
		jobCtx, job.budget = WithSpanBudget(jobCtx, chosen.spans)
	}

	if chosen.limitClientSpans {
		jobCtx, job.clientBudget = WithClientSpanBudget(jobCtx, chosen.clientSpans, chosen.clientReserve)
	}

	jobCtx, closeScopes := openScopes(jobCtx, span, chosen.scopes)

	var (
		err      error
		returned bool
		started  = time.Now()
	)

	// No recover: the panic keeps its own value and stack, and a run ended by
	// runtime.Goexit is closed as well.
	defer func() {
		closeScopes()

		outcome := job.finish(ctx.Err(), err, returned)
		recordJobRun(ctx, name, outcome, time.Since(started))
		recordJobTimes(ctx, name, outcome == jobOutcomeOK || outcome == jobOutcomeIdle)
	}()

	err = fn(jobCtx, job)
	returned = true

	return err
}

// finish closes the root span and returns the run's outcome. ended is the error
// of the caller's context: why the run was cut off, if it was.
func (j *Job) finish(ended, err error, returned bool) string {
	outcome := jobOutcomeOK

	switch {
	case !returned:
		outcome = jobOutcomeError

		j.fail(panicKind)
	case err != nil && errors.Is(ended, context.Canceled):
		outcome = jobOutcomeInterrupted

		j.span.SetAttributes(attribute.Bool("job.interrupted", true))
	case err != nil && ended != nil:
		outcome = jobOutcomeError

		// Whatever the run was waiting for, its time limit ended it.
		j.fail(jobTimeout)
	case err != nil:
		outcome = jobOutcomeError

		j.fail(jobErrorKind(err))
	case j.idle.Load():
		outcome = jobOutcomeIdle

		j.discard.Store(true)
	}

	j.span.SetAttributes(attribute.String("job.outcome", outcome))

	recordRefused(j.span, j.budget, j.clientBudget)

	if calls := j.budget.Bookkeeping(); calls > 0 {
		j.span.SetAttributes(attribute.Int64("db.bookkeeping_calls", calls))
	}

	j.span.End()

	return outcome
}

func (j *Job) fail(kind string) {
	j.span.SetAttributes(semconv.ErrorTypeKey.String(kind))
	j.span.SetStatus(codes.Error, "")
}

// jobErrorKind is ErrorKind, except that an error may name its own kind with an
// ErrorType method, as OpenTelemetry's semconv.ErrorType allows.
func jobErrorKind(err error) string {
	var named interface{ ErrorType() string }
	if errors.As(err, &named) && named.ErrorType() != "" {
		return named.ErrorType()
	}

	return ErrorKind(err)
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

// recordJobTimes sets when the job last ran and, if it ended well, when it last
// did so. An error is for a name that is not valid, and these are.
func recordJobTimes(ctx context.Context, name string, succeeded bool) {
	now := float64(time.Now().Unix())
	job := metric.WithAttributes(attribute.String(jobKeyLabel, name))

	lastRun, err := Meter().Float64Gauge(jobRunMetric,
		metric.WithDescription("When a background job last ended, however it did, in Unix time"), metric.WithUnit("s"))
	if err == nil {
		lastRun.Record(ctx, now, job)
	}

	if !succeeded {
		return
	}

	lastSuccess, err := Meter().Float64Gauge(jobSuccessMetric,
		metric.WithDescription("When a background job last ended well, in Unix time"), metric.WithUnit("s"))
	if err == nil {
		lastSuccess.Record(ctx, now, job)
	}
}

// withoutRequestBudgets drops the default budgets of a request that starts a
// job: they belong to the request's trace, and the job has its own.
func withoutRequestBudgets(ctx context.Context) context.Context {
	if budget := spanBudgetFrom(ctx); budget != nil && budget.ofRequest {
		ctx = context.WithValue(ctx, spanBudgetKey{}, (*SpanBudget)(nil))
	}

	if budget := clientSpanBudgetFrom(ctx); budget != nil && budget.ofRequest {
		ctx = context.WithValue(ctx, clientSpanBudgetKey{}, (*ClientSpanBudget)(nil))
	}

	return ctx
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
