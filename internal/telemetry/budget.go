package telemetry

import (
	"context"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "app"

// Tracer returns the tracer for spans the app starts itself, such as one span
// around a unit of background work. Requests already get their span from
// HTTPMiddleware. Ids and keys may be span attributes; secrets never are.
//
//nolint:ireturn // The OpenTelemetry API hands out tracers as interfaces.
func Tracer() trace.Tracer {
	return otel.Tracer(tracerName)
}

type spanBudgetKey struct{}

// SpanBudget caps how many database spans one unit of work may record.
type SpanBudget struct {
	left    atomic.Int64
	refused atomic.Int64
	// bookkeeping counts calls kept out of the trace (WithoutStatementSpans).
	bookkeeping atomic.Int64
}

// WithSpanBudget returns a context under which at most spans database spans
// are recorded; later queries run as usual and are simply not traced. Use it
// around background work whose query count has no fixed bound, such as a
// board read that stores thousands of jobs, so one trace cannot grow without
// limit. Requests carry no budget and trace every query.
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

// take spends one span of the context's budget and reports whether one was
// left. A context with no budget always has one.
func takeSpan(ctx context.Context) bool {
	budget, ok := ctx.Value(spanBudgetKey{}).(*SpanBudget)
	if !ok {
		return true
	}

	if budget.left.Add(-1) >= 0 {
		return true
	}

	budget.refused.Add(1)

	return false
}
