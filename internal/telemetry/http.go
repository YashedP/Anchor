package telemetry

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	httpServerOperation = "http.server"
	// tokenPathSegment marks route patterns whose raw path holds a credential.
	tokenPathSegment = "{token}"
	// unmatchedRoute is the http.route metric label of a request that no
	// route pattern matched, most often one a middleware answered before the
	// router. One fixed word, so dashboards never show an empty route.
	unmatchedRoute = "unmatched"
)

// routeMatchKey carries a request's routeMatch from HTTPMiddleware to
// RouteMiddleware through the request copies made in between.
type routeMatchKey struct{}

// routeMatch records whether the mux matched a pattern for one request.
type routeMatch struct {
	matched atomic.Bool
}

// HTTPMiddleware gives each request a server span and the standard
// http.server.request.duration metric, and continues a W3C traceparent sent by
// the caller. Place it outermost, so every later middleware and log line runs
// inside the span, and pair it with RouteMiddleware around the mux.
func HTTPMiddleware() func(http.Handler) http.Handler {
	return newHTTPMiddleware()
}

func newHTTPMiddleware(options ...otelhttp.Option) func(http.Handler) http.Handler {
	instrument := otelhttp.NewMiddleware(httpServerOperation, append(options, otelhttp.WithRouteTracking())...)

	return func(next http.Handler) http.Handler {
		return instrument(labelUnmatchedRoute(next))
	}
}

// labelUnmatchedRoute runs inside the instrumented handler. When the request
// ends with no matched pattern, it gives the request's metrics the fixed
// http.route label "unmatched". The span is left without a route.
func labelUnmatchedRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		match := &routeMatch{}
		ctx := context.WithValue(r.Context(), routeMatchKey{}, match)

		// Deferred so a panicking handler is labelled the same way if an
		// outer recovery lets the metric be recorded.
		defer func() {
			if match.matched.Load() {
				return
			}

			if labeler, found := otelhttp.LabelerFromContext(ctx); found {
				labeler.Add(attribute.String("http.route", unmatchedRoute))
			}
		}()

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RouteMiddleware records the matched route pattern, such as /v1/goals/{id},
// as the span name and the metric's http.route label, never the raw path.
// Place it directly around the http.ServeMux: only the mux's own caller sees
// the pattern, because the middleware in between copy the request.
func RouteMiddleware(mux http.Handler) http.Handler {
	routed := otelhttp.RouteMiddleware(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer redactTokenPath(r)
		defer markRouteMatched(r)

		routed.ServeHTTP(w, r)
	})
}

// markRouteMatched tells HTTPMiddleware that the mux matched a pattern. The
// mux leaves the pattern empty when it answers by itself, as it does for a
// method no pattern allows.
func markRouteMatched(r *http.Request) {
	if r.Pattern == "" {
		return
	}

	if match, ok := r.Context().Value(routeMatchKey{}).(*routeMatch); ok {
		match.matched.Store(true)
	}
}

// redactTokenPath applies the request log's rule to the span: a path matched
// by a {token} pattern is recorded as the pattern.
func redactTokenPath(r *http.Request) {
	if !strings.Contains(r.Pattern, tokenPathSegment) {
		return
	}

	_, route, found := strings.Cut(r.Pattern, " ")
	if !found {
		route = r.Pattern
	}

	trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("url.path", route))
}

// HTTPTransport wraps an outbound transport so calls made with a request
// context get a client span and send the W3C traceparent header. Use it for
// calls to our own services; a nil base means http.DefaultTransport.
func HTTPTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base)
}
