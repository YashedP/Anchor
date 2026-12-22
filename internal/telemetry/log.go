package telemetry

import (
	"context"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

type logHandler struct {
	slog.Handler
}

var _ slog.Handler = logHandler{}

// NewLogHandler wraps a stdout handler so every line carries service and env,
// and trace_id and span_id when the log call's context holds a span. Loki
// reads service as the service name and trace_id as the link to the trace.
//
// The ids come from the context, so use the Context forms (slog.InfoContext)
// inside requests. A logger built with WithGroup nests the ids in that group.
func NewLogHandler(next slog.Handler, service, env string) slog.Handler {
	return logHandler{Handler: next.WithAttrs([]slog.Attr{
		slog.String("service", service),
		slog.String("env", env),
	})}
}

func (h logHandler) Handle(ctx context.Context, record slog.Record) error {
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		record = record.Clone()
		record.AddAttrs(
			slog.String("trace_id", span.TraceID().String()),
			slog.String("span_id", span.SpanID().String()),
		)
	}

	if err := h.Handler.Handle(ctx, record); err != nil {
		return fmt.Errorf("handle traced log record: %w", err)
	}

	return nil
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h logHandler) WithGroup(name string) slog.Handler {
	return logHandler{Handler: h.Handler.WithGroup(name)}
}
