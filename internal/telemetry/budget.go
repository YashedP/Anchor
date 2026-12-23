package telemetry

import (
	"context"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "app"

// Tracer returns the tracer for spans the app starts itself, such as one span
// around a unit of background work. Requests already get their span from
// HTTPMiddleware. Ids and keys may be span attributes; secrets never are.
//
//nolint:ireturn // The OpenTelemetry API hands out tracers as interfaces.
func Tracer() trace.Tracer {
	return panicSafeTracer{otel.Tracer(tracerName)}
}

// panicSafeTracer makes spans that never hold a panic's text. The SDK's own End,
// deferred as usual, adds a panic that passes through as an event with its text.
type panicSafeTracer struct{ trace.Tracer }

//nolint:ireturn // The interface of OpenTelemetry.
func (t panicSafeTracer) Start(ctx context.Context, name string, options ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := t.Tracer.Start(ctx, name, options...) //nolint:spancheck // The caller ends it.

	return ctx, panicSafeSpan{span} //nolint:spancheck // The caller ends it.
}

type panicSafeSpan struct{ trace.Span }

// End records a panic by its kind alone and lets it carry on, as the SDK does.
func (s panicSafeSpan) End(options ...trace.SpanEndOption) {
	recovered := recover()
	if recovered == nil {
		s.Span.End(options...)

		return
	}

	s.SetAttributes(semconv.ErrorTypeKey.String(panicKind))
	s.SetStatus(codes.Error, "")
	// Not deferred itself, so the SDK does not see the panic.
	s.Span.End(options...)
	panic(recovered)
}

type spanBudgetKey struct{}

// SpanBudget caps how many database spans one unit of work may record.
type SpanBudget struct {
	left    atomic.Int64
	refused atomic.Int64
	// bookkeeping counts calls kept out of the trace (WithoutStatementSpans).
	bookkeeping atomic.Int64
	// ofRequest marks HTTPMiddleware's default, which a job does not inherit.
	ofRequest bool
}

// WithSpanBudget returns a context under which at most spans database spans
// are recorded; later queries run as usual and are simply not traced. Use it
// around background work whose query count has no fixed bound, such as a
// board read that stores thousands of jobs, so one trace cannot grow without
// limit. Requests have one already (HTTPMiddleware).
func WithSpanBudget(ctx context.Context, spans int) (context.Context, *SpanBudget) {
	budget := &SpanBudget{}
	budget.left.Store(int64(spans))

	return context.WithValue(ctx, spanBudgetKey{}, budget), budget
}

// Refused reports how many database spans were left out because the budget
// was spent.
func (b *SpanBudget) Refused() int64 {
	return b.refused.Load()
}

// spanBudgetFrom returns the context's budget; nil has no limit.
func spanBudgetFrom(ctx context.Context) *SpanBudget {
	budget, _ := ctx.Value(spanBudgetKey{}).(*SpanBudget)

	return budget
}

// takeSpan spends one span of the context's budget and reports whether one was
// left. A context with no budget always has one.
func takeSpan(ctx context.Context) bool {
	budget := spanBudgetFrom(ctx)
	if budget == nil {
		return true
	}

	if budget.left.Add(-1) >= 0 {
		return true
	}

	budget.refused.Add(1)

	return false
}
