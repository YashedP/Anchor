//nolint:paralleltest // The notes are written through the process-wide logger, meter and registry.
package decision_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const (
	pagingStopped decision.Kind = "paging_stopped"
	partialRead   decision.Kind = "partial_read"
)

// configure registers an app's kinds, and the template's alone again afterwards.
func configure(t *testing.T) {
	t.Helper()

	decision.Configure(decision.Config{
		Message: "read decision",
		Metric:  "suzu.read.decisions",
		Label:   "platform", LabelValues: []string{"alpha"},
		Kinds: []decision.Definition{
			{Kind: pagingStopped, Meaning: "Paging ended early.", Notable: []decision.Reason{"page_limit"}, Routine: []decision.Reason{"known_jobs"}},
			{Kind: partialRead, Meaning: "A read was not whole.", Notable: []decision.Reason{"total_changed", "read_cut_off"}},
			{Kind: decision.Blocked, Notable: []decision.Reason{"bucket_held"}},
		},
		Without: []decision.Reason{"avatar_not_there", "logout_matched_no_session", "provider_not_connected"},
	})
	t.Cleanup(func() { decision.Configure(decision.Config{}) })
}

type recording struct {
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
	tracer trace.Tracer
}

func record(t *testing.T) recording {
	t.Helper()

	made := recording{spans: tracetest.NewInMemoryExporter(), reader: sdkmetric.NewManualReader()}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(made.spans))
	made.tracer = provider.Tracer("test")

	otel.SetTracerProvider(provider)
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(made.reader)))
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	return made
}

// counted is the counter's value by its labels, written "kind=x platform=y".
func (r recording) counted(t *testing.T, name string) map[string]int64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	if err := r.reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}

	counts := map[string]int64{}

	for _, scope := range collected.ScopeMetrics {
		for _, found := range scope.Metrics {
			sum, ok := found.Data.(metricdata.Sum[int64])
			if !ok || found.Name != name {
				continue
			}

			for _, point := range sum.DataPoints {
				labels := make([]string, 0, point.Attributes.Len())
				for _, label := range point.Attributes.ToSlice() {
					labels = append(labels, string(label.Key)+"="+label.Value.AsString())
				}

				counts[strings.Join(labels, " ")] = point.Value
			}
		}
	}

	return counts
}

// Hypothesis: a note misses the line, the span it happened in or its counter,
// the three disagree, or the app's own message, metric and label are not used.
func TestNoteIsOneLineOneEventAndOneCount(t *testing.T) {
	configure(t)

	seen, lines := record(t), logtest.Capture(t)
	ctx, root := seen.tracer.Start(t.Context(), "board read")
	ctx, recorder := decision.WithRecorder(decision.With(ctx, decision.Name("platform", "alpha"), decision.Name("board_key", "alpha:acme")))
	phase, step := seen.tracer.Start(ctx, "list jobs")

	decision.Record(phase, decision.New(pagingStopped, "page_limit", decision.Int("pages", 9)))
	decision.Record(decision.With(phase, decision.Name("platform", "unheard of"), decision.Name("board_key", "")), decision.New(pagingStopped, "page_limit"))
	step.End()
	root.End()

	written := lines.With("read decision")
	if len(written) != 2 {
		t.Fatalf("lines = %v, want two", written)
	}

	for key, want := range map[string]any{
		"level": "INFO", "kind": "paging_stopped", "reason": "page_limit", "platform": "alpha", "board_key": "alpha:acme", "pages": 9.0,
		"trace_id": root.SpanContext().TraceID().String(),
	} {
		if written[0][key] != want {
			t.Errorf("%s = %v, want %v", key, written[0][key], want)
		}
	}

	if _, kept := written[1]["board_key"]; kept {
		t.Errorf("an empty common fact was kept: %v", written[1])
	}

	phases := seen.spans.GetSpans()
	if events := phases[0].Events; phases[0].Name != "list jobs" || len(events) != 2 || events[0].Name != "read decision" || len(events[0].Attributes) != 5 {
		t.Errorf("events of %s = %+v, want both notes on the phase", phases[0].Name, phases[0].Events)
	}

	if recorder.Total(pagingStopped) != 2 || recorder.Dropped() != 0 {
		t.Errorf("totals = %v, want both under the unit's recorder", recorder.LogAttrs())
	}

	counts := seen.counted(t, "suzu.read.decisions")
	if len(counts) != 2 || counts["kind=paging_stopped platform=alpha"] != 1 || counts["kind=paging_stopped platform=other"] != 1 {
		t.Errorf("metric = %v", counts)
	}
}

// Hypothesis: long work floods the log, one repeated choice uses up the cap, or
// what was left out is not counted.
func TestCapAndRepeatsAreCountedNotWritten(t *testing.T) {
	configure(t)

	lines := logtest.Capture(t)
	ctx, recorder := decision.WithRecorder(t.Context(), decision.WithLimit(5), decision.WithRepeatLimit(4))

	for range 200 {
		decision.Record(ctx, decision.New(partialRead, "total_changed"))
	}

	for range 100 {
		decision.Record(ctx, decision.New(pagingStopped, "page_limit"))
	}

	if written := lines.With("read decision"); len(written) != 5 || written[4]["kind"] != "paging_stopped" {
		t.Errorf("%d lines, want 4 of the first choice and one of the second", len(written))
	}

	if recorder.Total(partialRead) != 200 || recorder.Total(pagingStopped) != 100 || recorder.Dropped() != 295 {
		t.Errorf("totals = %v", recorder.LogAttrs())
	}

	attributes := recorder.SpanAttributes("suzu.read")
	if len(attributes) != 3 || attributes[0] != attribute.Int("suzu.read.decisions.paging_stopped", 100) || attributes[2] != attribute.Int("suzu.read.decisions_dropped", 295) {
		t.Errorf("span attributes = %v", attributes)
	}
}

// Hypothesis: the default caps are not the documented 50 and 3.
func TestDefaultCaps(t *testing.T) {
	reasons := make([]decision.Reason, 40)
	for i := range reasons {
		reasons[i] = decision.Reason("reason_" + strings.Repeat("x", i))
	}

	decision.Configure(decision.Config{Kinds: []decision.Definition{{Kind: partialRead, Notable: reasons}}})
	t.Cleanup(func() { decision.Configure(decision.Config{}) })

	lines := logtest.Capture(t)
	ctx, recorder := decision.WithRecorder(t.Context())

	for _, reason := range reasons {
		for range 5 {
			decision.Record(ctx, decision.New(partialRead, reason))
		}
	}

	if written := lines.With("decision"); len(written) != decision.Limit || written[decision.RepeatLimit]["reason"] == written[0]["reason"] {
		t.Errorf("%d lines, want %d with each reason at most %d times", len(written), decision.Limit, decision.RepeatLimit)
	}

	if recorder.Dropped() != 200-decision.Limit {
		t.Errorf("dropped = %d", recorder.Dropped())
	}
}

// Hypothesis: a routine choice writes a line, uses up the cap of the notable
// ones, floods its span or is missing from the totals and the metric. Or a note
// that is logged elsewhere writes a second line or loses its event.
func TestRoutineAndLoggedElsewhereWriteNoLine(t *testing.T) {
	configure(t)

	seen, lines := record(t), logtest.Capture(t)
	ctx, span := seen.tracer.Start(t.Context(), "board read")
	ctx, recorder := decision.WithRecorder(ctx)

	for range 2 * decision.Limit {
		decision.Record(ctx, decision.New(pagingStopped, "known_jobs", decision.Int("page", 1)))
	}

	decision.Record(ctx, decision.New(partialRead, "read_cut_off").LoggedElsewhere())
	span.End()

	if written := lines.With("read decision"); len(written) != 0 {
		t.Errorf("lines = %v, want none", written)
	}

	if recorder.Dropped() != 0 || recorder.Total(pagingStopped) != 0 || recorder.RoutineTotal("known_jobs") != 2*decision.Limit || recorder.Total(partialRead) != 1 {
		t.Errorf("totals = %v", recorder.LogAttrs())
	}

	if events := seen.spans.GetSpans()[0].Events; len(events) != decision.RepeatLimit+1 {
		t.Errorf("%d events, want %d routine ones and the other", len(events), decision.RepeatLimit)
	}

	if counts := seen.counted(t, "suzu.read.decisions"); counts["kind=paging_stopped platform=other"] != 2*decision.Limit || counts["kind=partial_read platform=other"] != 1 {
		t.Errorf("metric = %v", counts)
	}
}

// Hypothesis: a kind or reason nobody registered panics, disappears, or reaches
// the metric as it is.
func TestUnregisteredIsCountedUnderAFixedWord(t *testing.T) {
	seen, lines := record(t), logtest.Capture(t)
	ctx, recorder := decision.WithRecorder(t.Context())

	decision.Record(ctx, decision.New(decision.Kind("user 42"), "from data 1"), decision.New(decision.Blocked, "from data 2"), decision.Note{})

	if strings.Contains(lines.String(), "from data") || strings.Contains(lines.String(), "user 42") {
		t.Errorf("an unregistered name was written: %s", lines)
	}

	if recorder.Total(decision.UnregisteredKind) != 2 || recorder.Total(decision.Blocked) != 1 || len(recorder.SpanAttributes("x")) != 2 {
		t.Errorf("totals = %v", recorder.LogAttrs())
	}

	if counts := seen.counted(t, "decisions"); len(counts) != 2 || counts["kind=unregistered"] != 2 || counts["kind=blocked"] != 1 {
		t.Errorf("metric = %v", counts)
	}
}

// Hypothesis: a command run by hand or a test logs a line, or panics; or work with
// a trace and no recorder loses its notes.
func TestWithoutARecorder(t *testing.T) {
	var none *decision.Recorder

	lines := logtest.Capture(t)
	note := decision.New(decision.Blocked, "another_plan_pending")

	decision.Record(context.Background(), note)
	decision.Record(decision.With(context.Background(), decision.Name("source", "x")), note)

	if lines.String() != "" || none.LogAttrs() != nil || none.SpanAttributes("x") != nil || none.Total(decision.Blocked)+none.RoutineTotal("x")+none.Dropped() != 0 ||
		decision.RecorderOf(context.Background()) != nil {
		t.Errorf("lines = %s", lines)
	}

	ctx, span := sdktrace.NewTracerProvider().Tracer("test").Start(t.Context(), "work without a recorder")
	defer span.End()

	decision.Record(ctx, note)

	if written := lines.With("decision"); len(written) != 1 {
		t.Errorf("lines in a trace without a recorder = %v, want one", written)
	}
}

// Hypothesis: free text, a query string, an address, a key every line has, or an
// unbounded value gets into a note.
func TestFactsHoldNoFreeText(t *testing.T) {
	note := decision.New(decision.AnswerReclassified, "issuer_unreachable",
		decision.Path("location", "https://me:pw@jobs.example.com/gone?token=secret#top"),
		decision.ID("job_id", "Senior Engineer, owner@example.com"),
		decision.ID("plain_id", "R-1234_a:b.c"),
		decision.Name("source", strings.Repeat("a", 500)),
		decision.Name("who", "owner@example.com"),
		decision.Path("broken", "http://[::1"),
		decision.Name("to", "x"), decision.Name("email", "x"), decision.ID("trace_id", "x"), decision.Int("Not A Key", 1),
	)

	if len(note.Facts) != 6 {
		t.Errorf("facts = %v, want the refused keys left out", note.Facts)
	}

	for key, want := range map[string]string{
		"location": "jobs.example.com/gone", "job_id": "unusual", "plain_id": "R-1234_a:b.c", "source": strings.Repeat("a", 80),
		"who": "unusual", "broken": "unreadable", "to": "",
	} {
		if got := note.Fact(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	var notes decision.Notes
	for range 1000 {
		notes.Add(partialRead, "total_changed")
	}

	if len(notes) > 100 {
		t.Errorf("%d notes carried, want a bound", len(notes))
	}

	notes = nil
	notes.AddOnce(partialRead, "total_changed", decision.Int("offset", 1))
	notes.AddOnce(partialRead, "total_changed", decision.Int("offset", 2))
	notes.AddCount(partialRead, "read_cut_off", 0)
	notes.AddCount(partialRead, "read_cut_off", 7)

	if len(notes) != 2 || notes[0].Fact("offset") != "1" || notes[1].Fact("count") != "7" {
		t.Errorf("notes = %v, want the first and the counted one", notes)
	}
}

// Hypothesis: a note's own fact and the scope's share a key, so the line has the
// field twice.
func TestANotesOwnFactWins(t *testing.T) {
	lines := logtest.Capture(t)
	ctx, _ := decision.WithRecorder(decision.With(t.Context(), decision.Int("page", 1), decision.Name("source", "feed")))

	decision.Record(ctx, decision.New(decision.Blocked, "another_plan_pending", decision.Int("page", 2)))

	if strings.Count(lines.String(), `"page"`) != 1 {
		t.Errorf("line = %s, want one page", lines)
	}

	lines.Expect("decision", map[string]any{"page": 2.0, "source": "feed"})
}

// Hypothesis: a job's or a request's totals miss its root span, or work that
// decides nothing gets attributes.
func TestPerJobAndPerRequestPutTheTotalsOnTheRoot(t *testing.T) {
	seen := record(t)

	err := telemetry.RunJob(t.Context(), "test job", func(ctx context.Context, _ *telemetry.Job) error {
		return telemetry.Phase(ctx, "step", func(ctx context.Context) error {
			decision.Record(ctx, decision.New(decision.Blocked, "another_plan_pending"), decision.New(decision.RequestRepeated, "checkout_reused"))

			return nil
		})
	}, decision.PerJob("job"))
	if err != nil {
		t.Fatal(err)
	}

	var totals []any

	mux := http.NewServeMux()
	mux.HandleFunc("GET /decides", func(_ http.ResponseWriter, r *http.Request) {
		decision.Record(r.Context(), decision.New(decision.Blocked, "another_plan_pending"))
		totals = decision.RecorderOf(r.Context()).LogAttrs()
	})
	mux.HandleFunc("GET /quiet", func(_ http.ResponseWriter, _ *http.Request) {})

	handler := telemetry.HTTPMiddleware(decision.PerRequest("request"))(telemetry.RouteMiddleware(mux))
	for _, path := range []string{"/decides", "/quiet"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	}

	if len(totals) != 1 {
		t.Errorf("totals for the request line = %v", totals)
	}

	want := map[string][]attribute.KeyValue{
		"test job":     {attribute.Int("job.decisions.blocked", 1), attribute.Int("job.routine.checkout_reused", 1)},
		"GET /decides": {attribute.Int("request.decisions.blocked", 1)},
		"GET /quiet":   nil,
	}

	for _, span := range seen.spans.GetSpans() {
		var found []attribute.KeyValue

		for _, a := range span.Attributes {
			if key := string(a.Key); strings.Contains(key, ".decisions") || strings.Contains(key, ".routine") {
				found = append(found, a)
			}
		}

		if len(found) != len(want[span.Name]) {
			t.Errorf("%s has %v, want %v", span.Name, found, want[span.Name])
		}

		for i := range found {
			if found[i] != want[span.Name][i] {
				t.Errorf("%s has %v, want %v", span.Name, found[i], want[span.Name][i])
			}
		}
	}
}

// Hypothesis: an app's kinds replace the template's, or a reason it took out is
// still known.
func TestConfigureAddsToTheTemplate(t *testing.T) {
	configure(t)

	kinds := decision.Kinds()
	if len(kinds) != len(decision.TemplateKinds())+1 { // Two more, and one with no reason left.
		t.Errorf("kinds = %v", kinds)
	}

	if !decision.Routine(pagingStopped, "known_jobs") || decision.Routine(decision.Blocked, "bucket_held") || !decision.Routine(decision.Blocked, "origin_not_allowed") {
		t.Error("a class is wrong")
	}

	for _, definition := range decision.Definitions() {
		if definition.Kind == decision.TreatedAsEmpty {
			t.Error("a kind the app took every reason of is still there")
		}

		if definition.Kind == decision.Blocked && (definition.Meaning == "" || len(definition.Notable) != 4) {
			t.Errorf("blocked = %+v, want the template's reasons and the app's", definition)
		}
	}
}

// Hypothesis: work that decides nothing pays for totals it does not have, or
// reading them costs more for a notable note than for a routine one, which would
// tell the two apart after a deliberate delay (docs/features/security.md).
func TestReadingTheTotalsCostsTheSameForEveryNote(t *testing.T) {
	const runs = 100

	read := func(notes ...decision.Note) float64 {
		ctx, recorder := decision.WithRecorder(t.Context())
		decision.Record(ctx, notes...)

		return testing.AllocsPerRun(runs, func() {
			_ = recorder.LogAttrs()
			_ = recorder.SpanAttributes("request")
		})
	}

	record(t)
	logtest.Capture(t)

	if nothing := read(); nothing != 0 {
		t.Errorf("no note: %v allocations, want none", nothing)
	}

	notable, routine := read(decision.New(decision.CredentialRejected, "access_token_invalid")), read(decision.New(decision.CredentialRejected, "access_token_expired"))
	if notable != routine {
		t.Errorf("a notable note: %v allocations, a routine one: %v", notable, routine)
	}
}
