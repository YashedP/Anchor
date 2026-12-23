package telemetry

import (
	"context"
	"sync"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// maxHeldSpans is how many finished spans one job run may keep in memory
// before its trace starts to be exported.
const maxHeldSpans = 128

// jobSpanProcessor keeps idle job runs out of the trace store. It sits in
// front of the exporting processor and holds the finished spans of a RunJob
// trace until the root ends, then passes them all on or drops them all.
//
// Holding is needed because a run usually learns that it is idle from a query,
// and that query's span has ended, and would have been exported, by then.
// Deciding before the first query would make every caller look for work
// outside its own trace.
//
// Memory is bounded by maxHeldSpans for each run in progress. A run that
// finishes more spans than that before it calls Job.Idle has done real work:
// its trace is passed on from there and stays, whatever it declares later.
// Once Job.Idle was called nothing more is held, so there is no limit after it.
//
// Runs still in progress when the provider shuts down lose what is held.
type jobSpanProcessor struct {
	sdktrace.SpanProcessor

	mu     sync.RWMutex
	traces map[trace.TraceID]*heldTrace
}

var _ sdktrace.SpanProcessor = (*jobSpanProcessor)(nil)

func newJobSpanProcessor(next sdktrace.SpanProcessor) *jobSpanProcessor {
	return &jobSpanProcessor{SpanProcessor: next, traces: map[trace.TraceID]*heldTrace{}}
}

func (p *jobSpanProcessor) OnStart(parent context.Context, span sdktrace.ReadWriteSpan) {
	p.SpanProcessor.OnStart(parent, span)

	job, ok := parent.Value(jobContextKey{}).(*Job)
	// The first span started under a run is its root; only that one opens a trace.
	if !ok || !job.held.CompareAndSwap(false, true) {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.traces[span.SpanContext().TraceID()] = &heldTrace{job: job, root: span.SpanContext().SpanID()}
}

func (p *jobSpanProcessor) OnEnd(span sdktrace.ReadOnlySpan) {
	traceID := span.SpanContext().TraceID()

	p.mu.RLock()
	held := p.traces[traceID]
	p.mu.RUnlock()

	if held == nil {
		p.SpanProcessor.OnEnd(span)

		return
	}

	for _, ready := range held.end(span) {
		p.SpanProcessor.OnEnd(ready)
	}

	if span.SpanContext().SpanID() == held.root {
		p.mu.Lock()
		delete(p.traces, traceID)
		p.mu.Unlock()
	}
}

// heldTrace is the trace of one job run in progress.
type heldTrace struct {
	job  *Job
	root trace.SpanID

	mu      sync.Mutex
	spans   []sdktrace.ReadOnlySpan
	passing bool
}

// end takes a finished span and returns the spans to pass on now.
func (h *heldTrace) end(span sdktrace.ReadOnlySpan) []sdktrace.ReadOnlySpan {
	h.mu.Lock()
	defer h.mu.Unlock()

	isRoot := span.SpanContext().SpanID() == h.root

	switch {
	case h.passing:
		return []sdktrace.ReadOnlySpan{span}
	case h.job.discard.Load():
		h.spans = nil

		return nil
	case h.job.idle.Load() && !isRoot:
		return nil
	}

	h.spans = append(h.spans, span)
	if !isRoot && len(h.spans) < maxHeldSpans {
		return nil
	}

	ready := h.spans
	h.spans = nil
	h.passing = true

	return ready
}
