package telemetry

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	httpServerOperation = "http.server"
	// tokenPathParameter is always secret (WithSecretPathParameters).
	tokenPathParameter = "token"
	// unmatchedRoute is the http.route metric label of a request that no
	// route pattern matches. One fixed word, so dashboards never show an empty
	// route.
	unmatchedRoute = "unmatched"

	// What one request may record (docs/features/logging.md, "Span budgets").
	// The template's largest request, creating a goal, runs about 108
	// statements, and no request makes more than a handful of outside calls.
	requestStatementSpans = 200
	requestClientSpans    = 50
	requestClientReserve  = 10
)

// MiddlewareOption changes what HTTPMiddleware records.
type MiddlewareOption func(*middlewareOptions)

type middlewareOptions struct {
	routes                         *http.ServeMux
	patterns, secrets              []string
	table                          routeTable
	statements, clientSpans, spare int
	scopes                         []UnitScope
}

func newMiddlewareOptions(options []MiddlewareOption) *middlewareOptions {
	chosen := &middlewareOptions{
		secrets:     []string{tokenPathParameter},
		statements:  requestStatementSpans,
		clientSpans: requestClientSpans,
		spare:       requestClientReserve,
	}
	for _, option := range options {
		option(chosen)
	}

	chosen.table = newRouteTable(chosen.patterns, chosen.secrets)

	return chosen
}

// WithRoutes gives HTTPMiddleware the app's router and every pattern registered
// on it, host patterns and the catch-all included.
//
// From the router, a request that a middleware refuses before the router still
// names the route it was for: on its line (RequestRoute), its span and its
// metric. The router is only asked, and only for such a request and for one no
// route matched (RouteMatch).
//
// From the patterns, HTTPMiddleware knows where in a path a secret can be
// (WithSecretPathParameters). ServeMux does not list its patterns, so pass them.
// Without them no part of a raw path is recorded: the span's url.path shows the
// pattern, and the request line has no path_prefix.
func WithRoutes(mux *http.ServeMux, patterns ...string) MiddlewareOption {
	return func(options *middlewareOptions) { options.routes, options.patterns = mux, patterns }
}

// WithSecretPathParameters marks path parameters whose value is a credential,
// by the name they have in the route patterns: "receipt" for
// /webhooks/receipts/{receipt}. {token} is always marked.
//
// What is guaranteed: a value in the place where a registered route has a marked
// parameter is not written by this package to the request's line, or to the name
// or an attribute of its span. That holds whatever the method and the host,
// whatever other route or catch-all matched or none, also when a middleware
// refused the request, and however the path is encoded. "The place" is the
// position after the same literal segments, so a path that goes on after it, or
// ends early, is covered too.
//
// What is not: a value sent to another place, such as after a misspelled
// literal, is ordinary text to this package. Of such a path only the literal
// start of registered patterns is shown (RequestRoute), so the value is not,
// unless an ordinary route matches the path.
// The app's own log lines, spans and errors are the app's to keep clean. And a
// route missing from the patterns given to WithRoutes is protected only when it
// is the one that matched.
func WithSecretPathParameters(names ...string) MiddlewareOption {
	return func(options *middlewareOptions) { options.secrets = append(options.secrets, names...) }
}

// WithRequestSpanBudgets replaces the spans one request may record: statements
// for the database, and clients for outside calls and waits, of which reserve
// are kept for failed and slow ones (WithClientSpanBudget). The defaults are
// 200, 50 and 10.
func WithRequestSpanBudgets(statements, clients, reserve int) MiddlewareOption {
	return func(options *middlewareOptions) {
		options.statements, options.clientSpans, options.spare = statements, clients, reserve
	}
}

// HTTPMiddleware gives each request a server span and the standard
// http.server.request.duration metric, and continues a W3C traceparent sent by
// the caller. Place it outermost, so every later middleware and log line runs
// inside the span, and pair it with RouteMiddleware around the mux.
//
// Each request has a span budget for its statements and one for its outside
// calls (WithRequestSpanBudgets); what they left out is counted on its span, in
// db.spans_refused and client.spans_refused.
//
// A handler's panic is logged here as one ERROR line with a cleaned value, and
// marks the span failed with error.type "panic". Then http.ErrAbortHandler goes
// on in its place: the client sees the connection cut, as without this
// middleware, and neither net/http nor the span repeats the panic's text.
func HTTPMiddleware(options ...MiddlewareOption) func(http.Handler) http.Handler {
	return newHTTPMiddleware(newMiddlewareOptions(options))
}

func newHTTPMiddleware(options *middlewareOptions, instrumentation ...otelhttp.Option) func(http.Handler) http.Handler {
	instrument := otelhttp.NewMiddleware(httpServerOperation, append(instrumentation, otelhttp.WithRouteTracking())...)

	return func(next http.Handler) http.Handler {
		return instrument(recordRequest(options, next))
	}
}

// recordRequest runs inside the instrumented handler and keeps the request's
// record.
func recordRequest(options *middlewareOptions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		span := trace.SpanFromContext(r.Context())
		record := &requestRecord{span: span, request: r, started: time.Now(), options: options, escapedPath: r.URL.EscapedPath()}

		// otelhttp takes the first X-Forwarded-For value, which any caller can
		// set. Nothing is better than a wrong address: the app gives the checked
		// one (RecordClientAddress).
		span.SetAttributes(semconv.ClientAddress(""))

		ctx := context.WithValue(r.Context(), requestRecordKey{}, record)

		ctx, statements := WithSpanBudget(ctx, options.statements)
		statements.ofRequest = true

		ctx, clients := WithClientSpanBudget(ctx, options.clientSpans, options.spare)
		clients.ofRequest = true

		ctx, closeScopes := openScopes(ctx, span, options.scopes)

		defer func() {
			recovered := recover()

			closeScopes()

			route := record.describeRoute()

			recordRefused(span, statements, clients)

			if recovered != nil {
				if isAbort(recovered) {
					span.SetAttributes(attribute.Bool("http.response.aborted", true))
				} else {
					record.logPanic(ctx, recovered)
				}

				// Ended here, or the SDK would add the panic to it as an event.
				span.End()
				panic(http.ErrAbortHandler)
			}

			// A request the router never saw gets its label here. One that no
			// pattern matches gets the fixed word, and its span no route.
			if labeler, found := otelhttp.LabelerFromContext(ctx); found && !record.matched() {
				if route == "" {
					route = unmatchedRoute
				}

				labeler.Add(attribute.String("http.route", route))
			}
		}()

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// recordRefused puts what the budgets left out on the root of the trace.
func recordRefused(root trace.Span, statements *SpanBudget, clients *ClientSpanBudget) {
	if refused := statements.Refused(); refused > 0 {
		root.SetAttributes(attribute.Int64("db.spans_refused", refused))
	}

	if refused := clients.Refused(); refused > 0 {
		root.SetAttributes(attribute.Int64("client.spans_refused", refused))
	}
}

// RouteMiddleware records the matched route pattern, such as /v1/goals/{id},
// as the span name and the metric's http.route label, never the raw path.
// Place it directly around the http.ServeMux: only the mux's own caller sees
// the pattern, because the middleware in between copy the request.
func RouteMiddleware(mux http.Handler) http.Handler {
	routed := otelhttp.RouteMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)

		// Before the pattern becomes the span's name and the metric's label. A
		// request with a raw path in its place got the mux's own redirect, so no
		// handler of the app's can have panicked past this.
		if record := requestRecordFrom(r.Context()); record != nil && record.options.table.trusted(r.Method, r.Pattern) == "" {
			r.Pattern = ""
		}
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The mux leaves the pattern empty when it answers by itself, as it does
		// for a method no pattern allows.
		if record := requestRecordFrom(r.Context()); record != nil {
			defer func() { record.match(r.Pattern) }()
		}

		routed.ServeHTTP(w, r)
	})
}
