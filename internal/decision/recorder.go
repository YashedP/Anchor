package decision

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const (
	// Limit is the most notes one unit of work writes to the log and the trace,
	// unless WithLimit says otherwise.
	Limit = 50
	// RepeatLimit is how many of them may have the same kind and reason, unless
	// WithRepeatLimit says otherwise: work that asks for 200 pages twice says so
	// three times. It also bounds the span events of one routine reason.
	RepeatLimit = 3
)

// RecorderOption changes a unit of work's caps.
type RecorderOption func(*Recorder)

// WithLimit replaces Limit.
func WithLimit(notes int) RecorderOption {
	return func(r *Recorder) { r.limit = notes }
}

// WithRepeatLimit replaces RepeatLimit.
func WithRepeatLimit(notes int) RecorderOption {
	return func(r *Recorder) { r.repeatLimit = notes }
}

// Recorder keeps one unit of work's caps and totals. It is safe for concurrent
// use, and a nil one records nothing and has no totals.
type Recorder struct {
	limit, repeatLimit int

	mu sync.Mutex
	// counted is made by the first note: most units of work decide nothing.
	counted *counts
}

type counts struct {
	// kinds and routine are the totals in the order they are shown: the kinds as
	// registered, the routine reasons by name. Both are kept in the same form and
	// in order, so that what is read at the end of a request costs the same
	// whichever of the two a note was counted in (docs/features/security.md,
	// "Error Behavior").
	kinds, routine []total
	written        map[repeatKey]int
	lines, dropped int
}

type total struct {
	name        string
	rank, count int
}

// addTo counts one more of name in totals and returns how many there are now.
func addTo(totals *[]total, name string, rank int) int {
	at := slices.IndexFunc(*totals, func(t total) bool { return t.name == name })
	if at < 0 {
		at = slices.IndexFunc(*totals, func(t total) bool { return t.rank > rank || t.rank == rank && t.name > name })
		if at < 0 {
			at = len(*totals)
		}

		*totals = slices.Insert(*totals, at, total{name: name, rank: rank})
	}

	(*totals)[at].count++

	return (*totals)[at].count
}

func totalOf(totals []total, name string) int {
	for _, counted := range totals {
		if counted.name == name {
			return counted.count
		}
	}

	return 0
}

type repeatKey struct {
	kind   Kind
	reason Reason
}

type scopeKey struct{}

// scope is what a context knows: the recorder, and the facts of its subject.
type scope struct {
	recorder *Recorder
	common   []Fact
	observe  func(Note)
}

func scopeOf(ctx context.Context) scope {
	found, _ := ctx.Value(scopeKey{}).(scope)

	return found
}

// WithRecorder gives a unit of work its own caps and totals. PerJob and
// PerRequest do it for a whole job or every request.
func WithRecorder(ctx context.Context, options ...RecorderOption) (context.Context, *Recorder) {
	recorder := &Recorder{limit: Limit, repeatLimit: RepeatLimit}
	for _, option := range options {
		option(recorder)
	}

	within := scopeOf(ctx)
	within.recorder = recorder

	return context.WithValue(ctx, scopeKey{}, within), recorder
}

// RecorderOf returns the recorder of the unit of work ctx belongs to, or nil.
// Every method of a nil Recorder works.
func RecorderOf(ctx context.Context) *Recorder {
	return scopeOf(ctx).recorder
}

// PerJob is an option of telemetry.RunJob: the run gets its own recorder, and
// the totals go on its root span under prefix, such as "job". For the job's own
// line, take RecorderOf(ctx).LogAttrs().
func PerJob(prefix string, options ...RecorderOption) telemetry.JobOption {
	return telemetry.WithJobScope(unitScope(prefix, options))
}

// PerRequest is an option of telemetry.HTTPMiddleware: each request gets its own
// recorder, and the totals go on its span under prefix, such as "request". The
// request line takes RecorderOf(ctx).LogAttrs(). A request in which nothing is
// decided gets no attribute. The recorder costs it 5 allocations and about 170
// bytes, of the 124 and 17,460 that BenchmarkRequestThatDecidesNothing measures
// for the whole request in internal/routes.
func PerRequest(prefix string, options ...RecorderOption) telemetry.MiddlewareOption {
	return telemetry.WithRequestScope(unitScope(prefix, options))
}

func unitScope(prefix string, options []RecorderOption) telemetry.UnitScope {
	return func(ctx context.Context) (context.Context, func() []attribute.KeyValue) {
		ctx, recorder := WithRecorder(ctx, options...)

		return ctx, func() []attribute.KeyValue { return recorder.SpanAttributes(prefix) }
	}
}

// With says what the choices recorded with the returned context are about, so no
// caller of Record has to: every note gets these facts, such as the posting's id.
// A fact replaces an earlier one with the same key, and an empty text takes that
// one out. The recorder stays the one of ctx.
func With(ctx context.Context, facts ...Fact) context.Context {
	within := scopeOf(ctx)
	common := slices.Clone(within.common)

	for _, fact := range facts {
		common = slices.DeleteFunc(common, func(known Fact) bool { return known.key == fact.key })

		if fact.key != "" && fact.value.String() != "" && len(common) < maxFacts {
			common = append(common, fact)
		}
	}

	within.common = common

	return context.WithValue(ctx, scopeKey{}, within)
}

// WithObserver calls observe with every note recorded with the returned context,
// as it was given, past the caps too. It is for tests; see decisiontest.
func WithObserver(ctx context.Context, observe func(Note)) context.Context {
	within := scopeOf(ctx)
	within.observe = observe

	return context.WithValue(ctx, scopeKey{}, within)
}

// Record writes each note as one log line and one event on the current span, and
// counts it. A routine one has no log line. It returns nothing and cannot fail:
// monitoring never breaks the work.
//
// With a trace and no recorder, notes are written without a cap or totals. With
// neither, as in a command run by hand or a test, it does nothing.
func Record(ctx context.Context, notes ...Note) {
	if len(notes) == 0 {
		return
	}

	within, known := scopeOf(ctx), current()
	for _, note := range notes {
		if within.observe != nil {
			within.observe(note)
		}

		within.record(ctx, known, known.resolve(note))
	}
}

func (s scope) record(ctx context.Context, known *registry, note Note) {
	span := trace.SpanFromContext(ctx)
	if s.recorder == nil && !span.SpanContext().IsValid() {
		return
	}

	attributes := s.attributes(note)
	countNote(ctx, known, note, attributes)

	routine := known.isRoutine(note)
	if s.recorder != nil && !s.recorder.count(note, routine, known.rank(note.Kind)) {
		return
	}

	if span.IsRecording() {
		span.AddEvent(known.message, trace.WithAttributes(attributes...))
	}

	if routine || note.loggedElsewhere {
		return
	}

	line := make([]slog.Attr, 0, len(attributes))
	for _, a := range attributes {
		line = append(line, slog.Any(string(a.Key), a.Value.AsInterface()))
	}

	slog.LogAttrs(ctx, slog.LevelInfo, known.message, line...)
}

// countNote adds one to the metric. The reason is never a label: with every kind
// and label value it would make too many series.
func countNote(ctx context.Context, known *registry, note Note, attributes []attribute.KeyValue) {
	labels := []attribute.KeyValue{attribute.String("kind", string(note.Kind))}

	if known.label != "" {
		value := ""

		for _, a := range attributes {
			if string(a.Key) == known.label {
				value = a.Value.String()
			}
		}

		labels = append(labels, attribute.String(known.label, known.labelValue(value)))
	}

	telemetry.Counter(known.metric, "Choices made that are not errors, by kind").Add(ctx, 1, metric.WithAttributes(labels...))
}

func (s scope) attributes(note Note) []attribute.KeyValue {
	const ownFields = 2

	attributes := make([]attribute.KeyValue, 0, ownFields+len(note.Facts)+len(s.common))
	attributes = append(attributes, attribute.String("kind", string(note.Kind)), attribute.String("reason", string(note.Reason)))

	for _, fact := range s.common {
		// The note's own value is nearer to the choice, and a key goes on a line once.
		if !slices.ContainsFunc(note.Facts, func(own Fact) bool { return own.key == fact.key }) {
			attributes = append(attributes, attribute.KeyValue{Key: attribute.Key(fact.key), Value: fact.value})
		}
	}

	for _, fact := range note.Facts {
		attributes = append(attributes, attribute.KeyValue{Key: attribute.Key(fact.key), Value: fact.value})
	}

	return attributes
}

// Total is how many notes of one kind were recorded, written or not. Routine
// ones are not in it.
func (r *Recorder) Total(kind Kind) int {
	kinds, _, _ := r.snapshot()

	return totalOf(kinds, string(kind))
}

// RoutineTotal is how many routine notes with this reason were recorded.
func (r *Recorder) RoutineTotal(reason Reason) int {
	_, routine, _ := r.snapshot()

	return totalOf(routine, string(reason))
}

// Dropped is how many notable notes were counted and not written, because the
// limit was reached or the same choice had been written often enough.
func (r *Recorder) Dropped() int {
	_, _, dropped := r.snapshot()

	return dropped
}

// LogAttrs are the totals for the summary line of the work: a group "decisions"
// with a count for each kind that occurred, decisions_dropped, and a group
// "routine" with a count for each routine reason. Work in which nothing was
// decided adds nothing.
func (r *Recorder) LogAttrs() []any {
	kinds, reasons, dropped := r.snapshot()

	var attrs []any

	if len(kinds) > 0 {
		attrs = append(attrs, totalsGroup("decisions", kinds))
	}

	if dropped > 0 {
		attrs = append(attrs, slog.Int("decisions_dropped", dropped))
	}

	if len(reasons) > 0 {
		attrs = append(attrs, totalsGroup("routine", reasons))
	}

	return attrs
}

func totalsGroup(name string, totals []total) slog.Attr {
	counts := make([]any, len(totals))
	for i, counted := range totals {
		counts[i] = slog.Int(counted.name, counted.count)
	}

	return slog.Group(name, counts...)
}

// SpanAttributes are the same totals for a root span: prefix.decisions.<kind>,
// prefix.decisions_dropped and prefix.routine.<reason>.
func (r *Recorder) SpanAttributes(prefix string) []attribute.KeyValue {
	kinds, reasons, dropped := r.snapshot()

	var attributes []attribute.KeyValue

	for _, counted := range kinds {
		attributes = append(attributes, attribute.Int(prefix+".decisions."+counted.name, counted.count))
	}

	if dropped > 0 {
		attributes = append(attributes, attribute.Int(prefix+".decisions_dropped", dropped))
	}

	for _, counted := range reasons {
		attributes = append(attributes, attribute.Int(prefix+".routine."+counted.name, counted.count))
	}

	return attributes
}

// snapshot is everything counted so far.
func (r *Recorder) snapshot() (kinds, routine []total, dropped int) {
	if r == nil {
		return nil, nil, 0
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.counted == nil {
		return nil, nil, 0
	}

	return slices.Clone(r.counted.kinds), slices.Clone(r.counted.routine), r.counted.dropped
}

// count adds a note to the totals and reports whether it is still written. A
// routine note leaves the limit alone; its own repeats are bounded all the same,
// because a span keeps a fixed number of events and drops the oldest.
func (r *Recorder) count(note Note, routine bool, rank int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.counted == nil {
		r.counted = &counts{}
	}

	if routine {
		return addTo(&r.counted.routine, string(note.Reason), 0) <= r.repeatLimit
	}

	addTo(&r.counted.kinds, string(note.Kind), rank)

	key := repeatKey{kind: note.Kind, reason: note.Reason}
	if r.counted.lines >= r.limit || r.counted.written[key] >= r.repeatLimit {
		r.counted.dropped++

		return false
	}

	if r.counted.written == nil {
		r.counted.written = map[repeatKey]int{}
	}

	r.counted.written[key]++
	r.counted.lines++

	return true
}
