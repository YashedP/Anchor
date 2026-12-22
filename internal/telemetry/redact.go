package telemetry

import (
	"context"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	urlQueryKey   = attribute.Key("url.query")
	urlFullKey    = attribute.Key("url.full")
	redactedValue = "REDACTED"
)

// redactingProcessor removes query strings from spans before they are
// exported. Query strings carry OAuth codes, state and signed-URL secrets, and
// the request log never records them either.
type redactingProcessor struct{}

var _ sdktrace.SpanProcessor = redactingProcessor{}

func (redactingProcessor) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	for _, attr := range span.Attributes() {
		switch attr.Key {
		case urlQueryKey:
			span.SetAttributes(urlQueryKey.String(redactedValue))
		case urlFullKey:
			if base, _, found := strings.Cut(attr.Value.AsString(), "?"); found {
				span.SetAttributes(urlFullKey.String(base))
			}
		}
	}
}

func (redactingProcessor) OnEnd(sdktrace.ReadOnlySpan) {}

func (redactingProcessor) Shutdown(context.Context) error { return nil }

func (redactingProcessor) ForceFlush(context.Context) error { return nil }
