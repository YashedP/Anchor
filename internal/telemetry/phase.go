package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

// Phase runs one named step of longer work under its own span and returns what
// fn returned. A failed step's span has the error's kind, never its text. The
// name is a fixed phrase, such as "fetch feeds". Outside a trace, fn just runs.
func Phase(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	if !trace.SpanContextFromContext(ctx).IsValid() || insideIdleJob(ctx) {
		return fn(ctx)
	}

	ctx, span := Tracer().Start(ctx, name)
	defer span.End()

	err := fn(ctx)
	if err != nil {
		span.SetAttributes(semconv.ErrorTypeKey.String(ErrorKind(err)))
		span.SetStatus(codes.Error, "")
	}

	return err
}
