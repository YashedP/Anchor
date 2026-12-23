package telemetry

import (
	"context"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// SlowClientCall is how long an outside call may take before it counts as slow
// and may use the spans a budget holds back. Providers answer well under a
// second, and the shortest time limit the template sets on one is five.
const SlowClientCall = 2 * time.Second

type clientSpanBudgetKey struct{}

// ClientSpanBudget caps how many spans one unit of work may record for outside
// calls and deliberate waits. The last ones are kept for calls that failed or
// were slow: the end of long work is where it usually goes wrong, and a plain
// cap would drop exactly that.
type ClientSpanBudget struct {
	mu      sync.Mutex
	limit   int
	reserve int
	used    int
	refused int64
	// ofRequest marks HTTPMiddleware's default, which a job does not inherit.
	ofRequest bool
}

// WithClientSpanBudget returns a context under which at most spans client and
// wait spans are recorded, the last reserve of them only for calls that failed
// or took SlowClientCall. Calls past it run as usual and are counted in
// Refused. It covers HTTPTransport, ExternalHTTPTransport, StartClientCall,
// StartClientSpan and StartWait; the database has its own (WithSpanBudget). A
// context without one records every call. Requests have one already.
func WithClientSpanBudget(ctx context.Context, spans, reserve int) (context.Context, *ClientSpanBudget) {
	budget := &ClientSpanBudget{limit: spans, reserve: min(max(reserve, 0), spans)}

	return context.WithValue(ctx, clientSpanBudgetKey{}, budget), budget
}

// Refused reports how many calls and waits left no span because the budget was
// spent.
func (b *ClientSpanBudget) Refused() int64 {
	if b == nil {
		return 0
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	return b.refused
}

// clientSpanBudgetFrom returns the context's budget; nil has no limit.
func clientSpanBudgetFrom(ctx context.Context) *ClientSpanBudget {
	budget, _ := ctx.Value(clientSpanBudgetKey{}).(*ClientSpanBudget)

	return budget
}

// take claims one span. Only a notable one may come out of the reserve.
func (b *ClientSpanBudget) take(notable bool) bool {
	if b == nil {
		return true
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	limit := b.limit
	if !notable {
		limit -= b.reserve
	}

	if b.used >= limit {
		return false
	}

	b.used++

	return true
}

// takeOrRefuse is take, and counts the span that was not given.
func (b *ClientSpanBudget) takeOrRefuse(notable bool) bool {
	if b.take(notable) {
		return true
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.refused++

	return false
}

// TakeClientSpan asks the context's client-span budget for one span and reports
// whether it may be recorded. It is for code that makes the span itself after
// the call is over: ask once for each call, with notable set when the call
// failed or took SlowClientCall. A refusal is counted. Code that can start its
// span before the call uses StartClientSpan, which asks by itself.
func TakeClientSpan(ctx context.Context, notable bool) bool {
	return clientSpanBudgetFrom(ctx).takeOrRefuse(notable)
}

// StartClientSpan starts a client span under the context's budget. End it as
// usual, and set the error status if the call failed. Once the budget is spent
// the span is kept back and recorded only if the call turns out failed or slow
// and the reserve has room; until then it lends the id of its parent, so log
// lines and calls made with the returned context stay in the trace.
//
// Prefer a transport or StartClientCall; this is for a client of another kind.
//
//nolint:ireturn // The OpenTelemetry API hands out spans as interfaces.
func StartClientSpan(ctx context.Context, name string, attributes ...attribute.KeyValue) (context.Context, trace.Span) {
	return budgetTracer{Tracer()}.Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attributes...))
}

// budgetProvider makes spans that ask the client-span budget first.
type budgetProvider struct{ trace.TracerProvider }

//nolint:ireturn // The interface of OpenTelemetry.
func (p budgetProvider) Tracer(name string, options ...trace.TracerOption) trace.Tracer {
	return budgetTracer{p.TracerProvider.Tracer(name, options...)}
}

type budgetTracer struct{ trace.Tracer }

//nolint:ireturn // The interface of OpenTelemetry.
func (t budgetTracer) Start(ctx context.Context, name string, options ...trace.SpanStartOption) (context.Context, trace.Span) {
	budget := clientSpanBudgetFrom(ctx)
	if budget.take(false) {
		return t.Tracer.Start(ctx, name, options...) //nolint:spancheck // The caller ends it.
	}

	span := &lateSpan{
		tracer:  t.Tracer,
		budget:  budget,
		parent:  ctx,
		name:    name,
		options: slices.Clone(options),
		started: time.Now(),
	}

	return trace.ContextWithSpan(ctx, span), span
}

// lateSpan stands in for a client span the budget had no room for. It is
// recorded when it ends, with its true times, if the call was notable and the
// reserve has room.
type lateSpan struct {
	noop.Span

	tracer  trace.Tracer
	budget  *ClientSpanBudget
	parent  context.Context //nolint:containedctx // Where the span belongs, if it is recorded.
	options []trace.SpanStartOption
	started time.Time

	mu         sync.Mutex
	name       string
	attributes []attribute.KeyValue
	status     codes.Code
	ended      bool
}

var _ trace.Span = (*lateSpan)(nil)

// SpanContext is the parent's: an id nobody recorded would lead nowhere.
func (s *lateSpan) SpanContext() trace.SpanContext {
	return trace.SpanContextFromContext(s.parent)
}

func (s *lateSpan) IsRecording() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return !s.ended && trace.SpanFromContext(s.parent).IsRecording()
}

func (s *lateSpan) SetName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.name = name
}

func (s *lateSpan) SetAttributes(attributes ...attribute.KeyValue) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.ended {
		s.attributes = append(s.attributes, attributes...)
	}
}

func (s *lateSpan) SetStatus(code codes.Code, _ string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.status = code
}

func (s *lateSpan) End(options ...trace.SpanEndOption) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.ended {
		return
	}

	s.ended = true

	if !s.budget.takeOrRefuse(s.status == codes.Error || time.Since(s.started) >= SlowClientCall) {
		return
	}

	_, span := s.tracer.Start(s.parent, s.name, append(s.options, trace.WithTimestamp(s.started))...)
	span.SetAttributes(s.attributes...)
	span.SetStatus(s.status, "")
	span.End(options...)
}
