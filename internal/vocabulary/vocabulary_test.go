//nolint:paralleltest // Replaces the process-wide logger and registry.
package vocabulary_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/Anchor/internal/decision"
	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/vocabulary"
)

// Hypothesis: a routine reason of some kind writes a line, a notable one writes
// none, or one of them is not registered and is recorded under another word.
func TestEachReasonIsWrittenAsItsClassSays(t *testing.T) {
	vocabulary.Configure()

	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	lines := logtest.Capture(t)
	check := func(kind decision.Kind, reason decision.Reason, wantLines int, total string) {
		t.Helper()

		before := len(lines.With("decision"))

		err := telemetry.RunJob(context.Background(), "test", func(ctx context.Context, _ *telemetry.Job) error {
			decision.Record(ctx, decision.Note{Kind: kind, Reason: reason})

			return nil
		}, decision.PerJob("job"))
		if err != nil {
			t.Fatal(err)
		}

		written := lines.With("decision")[before:]
		if len(written) != wantLines {
			t.Errorf("%s %s wrote %d lines, want %d", kind, reason, len(written), wantLines)
		} else if wantLines == 1 && (written[0]["kind"] != string(kind) || written[0]["reason"] != string(reason)) {
			t.Errorf("%s %s is written as %v", kind, reason, written[0])
		}

		ended := spans.GetSpans()
		root := ended[len(ended)-1]

		found := false
		for _, attr := range root.Attributes {
			found = found || attr == attribute.Int(total, 1)
		}

		if !found || len(root.Events) != 1 {
			t.Errorf("%s %s: the root has %v and %d events, want %s", kind, reason, root.Attributes, len(root.Events), total)
		}
	}

	for _, definition := range decision.Definitions() {
		for _, reason := range definition.Notable {
			check(definition.Kind, reason, 1, "job.decisions."+string(definition.Kind))
		}

		for _, reason := range definition.Routine {
			check(definition.Kind, reason, 0, "job.routine."+string(reason))
		}
	}
}
