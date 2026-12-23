package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// UnitScope prepares the context of one unit of work, a request or a job run.
// The function it returns is called once when the work is over, and what that
// returns is put on the root span. internal/decision counts choices this way.
// Neither may panic.
type UnitScope func(ctx context.Context) (context.Context, func() []attribute.KeyValue)

// WithJobScope runs one job run inside scope.
func WithJobScope(scope UnitScope) JobOption {
	return func(options *jobOptions) { options.scopes = append(options.scopes, scope) }
}

// WithRequestScope runs each request inside scope. It is set up before every
// other middleware, so the request line can read what was collected.
func WithRequestScope(scope UnitScope) MiddlewareOption {
	return func(options *middlewareOptions) { options.scopes = append(options.scopes, scope) }
}

// openScopes returns the context to work in, and the function that closes the
// scopes and puts their attributes on root.
func openScopes(ctx context.Context, root trace.Span, scopes []UnitScope) (context.Context, func()) {
	closers := make([]func() []attribute.KeyValue, 0, len(scopes))

	for _, scope := range scopes {
		var closer func() []attribute.KeyValue

		ctx, closer = scope(ctx) //nolint:fatcontext // One level for each scope, and an app has one or two.
		closers = append(closers, closer)
	}

	return ctx, func() {
		for _, closer := range closers {
			root.SetAttributes(closer()...)
		}
	}
}
