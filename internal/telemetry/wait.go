package telemetry

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	waitMetric = "wait"

	// minWaitSpan is the shortest wait that gets a span. Shorter ones are timer
	// noise and quick locks, which would only make a trace longer. They still
	// count in the metric.
	minWaitSpan = 50 * time.Millisecond
)

// WaitReason says why the app paused on purpose. It names the wait's span and is
// a metric label, so an app declares its reasons as constants, in words such as
// "retry_backoff": lower-case letters, digits, dots, dashes and underscores.
// Anything else is recorded as "invalid".
type WaitReason string

// PendingWait is a deliberate wait that has started.
type PendingWait struct {
	ctx     context.Context //nolint:containedctx // Where the span belongs, if the wait is long enough for one.
	reason  string
	started time.Time
}

// StartWait marks the start of a deliberate wait. Call End when it is over.
//
// The wait adds to the metric wait (wait_seconds_total in Prometheus), labelled
// reason. Inside a trace a wait of 50 ms or more also gets a span named "wait"
// and the reason, so a reader can tell a slow server from a pause the app took.
// The span counts against the client-span budget.
func StartWait(ctx context.Context, reason WaitReason) *PendingWait {
	return &PendingWait{ctx: ctx, reason: fixedName(string(reason)), started: time.Now()}
}

// End records the wait. interrupted says that it was cut short, as by a
// cancelled context.
func (w *PendingWait) End(interrupted bool) {
	ended := time.Now()
	waited := ended.Sub(w.started)

	w.count(waited)

	if waited < minWaitSpan || !trace.SpanFromContext(w.ctx).IsRecording() || insideIdleJob(w.ctx) ||
		!TakeClientSpan(w.ctx, interrupted) {
		return
	}

	attributes := []attribute.KeyValue{attribute.String("wait.reason", w.reason)}
	if interrupted {
		attributes = append(attributes, attribute.Bool("wait.interrupted", true))
	}

	_, span := Tracer().Start(w.ctx, "wait "+w.reason, trace.WithTimestamp(w.started), trace.WithAttributes(attributes...))
	span.End(trace.WithTimestamp(ended))
}

func (w *PendingWait) count(waited time.Duration) {
	counter, err := Meter().Float64Counter(waitMetric,
		metric.WithDescription("Time spent waiting on purpose"), metric.WithUnit("s"))
	if err != nil {
		return // Never for a fixed, valid name; monitoring does not stop the work.
	}

	counter.Add(w.ctx, waited.Seconds(), metric.WithAttributes(attribute.String("reason", w.reason)))
}

// Wait runs pause, a function that only waits, as a deliberate wait (StartWait)
// and returns its error. An error means the wait was cut short.
func Wait(ctx context.Context, reason WaitReason, pause func(ctx context.Context) error) error {
	wait := StartWait(ctx, reason)
	err := pause(ctx)
	wait.End(err != nil)

	return err
}
