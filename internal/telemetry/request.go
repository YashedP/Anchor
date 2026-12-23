package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"runtime"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
)

const (
	// maxFact caps a recorded code or name. All of them are fixed words.
	maxFact = 64
	// maxPanicFrames is how much of the stack a panic's line shows.
	maxPanicFrames = 20

	panicKind = "panic"
)

// Why a request matched no route of the app's own (RouteMatch).
const (
	// UnknownPath: no registered pattern has the path under any method.
	UnknownPath = "unknown_path"
	// MethodNotAllowed: a registered pattern has the path under another method.
	MethodNotAllowed = "method_not_allowed"
)

// requestRecordKey carries a request's record from HTTPMiddleware to everything
// below it, through the request copies made in between.
type requestRecordKey struct{}

// RequestFacts is what was learned about a request while it was served. The
// request line is written by a middleware that runs outside sign-in, the rate
// limits and the router, so it cannot see any of this in its own request.
type RequestFacts struct {
	// ProblemCode is the code of the problem the request was answered with.
	ProblemCode string
	// Limiter names the rate limiter that refused the request.
	Limiter string
	// UserID, SessionID and APIKeyID say who made the request.
	UserID, SessionID, APIKeyID string
}

// requestRecord is one request's facts, filled in by the layers that know them.
type requestRecord struct {
	span    trace.Span
	request *http.Request
	started time.Time
	options *middlewareOptions
	// escapedPath is the path as it came, before a handler could change it.
	escapedPath string

	mu sync.Mutex
	// pattern is the one the mux matched; empty until it did.
	pattern string
	// expected is the pattern the request would have matched, looked up for one
	// that was answered before the router.
	expected string
	lookedUp bool
	// unserved is what RouteMatch says, once it was asked.
	unserved  string
	requestID string
	address   string
	facts     RequestFacts
}

func requestRecordFrom(ctx context.Context) *requestRecord {
	record, _ := ctx.Value(requestRecordKey{}).(*requestRecord)

	return record
}

// note changes the request's record, and puts the same facts on its span. With
// no HTTPMiddleware around the request only the context's span is told.
func note(ctx context.Context, change func(*requestRecord), attributes ...attribute.KeyValue) {
	record := requestRecordFrom(ctx)
	if record == nil {
		trace.SpanFromContext(ctx).SetAttributes(attributes...)

		return
	}

	record.mu.Lock()
	change(record)
	record.mu.Unlock()

	record.span.SetAttributes(attributes...)
}

// FactsOf returns what is known so far about the request of the context.
func FactsOf(ctx context.Context) RequestFacts {
	record := requestRecordFrom(ctx)
	if record == nil {
		return RequestFacts{}
	}

	record.mu.Lock()
	defer record.mu.Unlock()

	return record.facts
}

// RecordProblem records the code of the problem a request was refused or failed
// with, such as "goal_limit_reached", on its span (problem.code) and for its
// request line. The code is a fixed word in the code, never a message.
// api.WriteError calls it; call it yourself only next to an answer that does
// not go through there.
func RecordProblem(ctx context.Context, code string) {
	code = capText(code, maxFact)
	note(ctx, func(r *requestRecord) { r.facts.ProblemCode = code }, attribute.String("problem.code", code))
}

// RecordLimiter records which rate limiter refused a request, by its fixed name.
func RecordLimiter(ctx context.Context, name string) {
	name = capText(name, maxFact)
	note(ctx, func(r *requestRecord) { r.facts.Limiter = name }, attribute.String("rate_limit.limiter", name))
}

// RecordCaller records who made a request: the user's id and the id of the
// session or API key that authenticated them. An empty id is left out. Never
// pass an e-mail address, a token or a key.
func RecordCaller(ctx context.Context, userID, sessionID, apiKeyID string) {
	var attributes []attribute.KeyValue

	for _, id := range []struct{ key, value string }{
		{"user.id", userID}, {"session.id", sessionID}, {"api_key.id", apiKeyID},
	} {
		if id.value != "" {
			attributes = append(attributes, attribute.String(id.key, id.value))
		}
	}

	note(ctx, func(r *requestRecord) {
		r.facts.UserID, r.facts.SessionID, r.facts.APIKeyID = userID, sessionID, apiKeyID
	}, attributes...)
}

// RecordRequestID records the id the response carries in X-Request-ID.
func RecordRequestID(ctx context.Context, id string) {
	note(ctx, func(r *requestRecord) { r.requestID = id }, attribute.String("request.id", id))
}

// RecordClientAddress puts the client's checked address on the request's span.
// Pass what the app's own resolver returned, the value its log lines use.
func RecordClientAddress(ctx context.Context, address string) {
	note(ctx, func(r *requestRecord) { r.address = address }, semconv.ClientAddress(address))
}

// RequestRoute says which route a request is for, as a log line may show it.
//
// route is the matched pattern without its method, such as /v1/goals/{id}, never
// the raw path: a path can hold a credential. For a request a middleware
// answered before the router it is the pattern that would have matched, when
// HTTPMiddleware was given the routes (WithRoutes), else "unmatched".
//
// prefix is set only when no route of the app's own matched, that is for
// "unmatched" and for a catch-all of every path such as /{path...}. The caller
// of such a request chose its whole path, so prefix is only the leading segments
// that are the literal start of a registered pattern: "/v1/content/" for
// /v1/content/typo when there is a /v1/content/docs, and "" for /wp-admin/x. It
// ends in a slash when the path goes on. It stops where a registered route has a
// secret parameter, and is empty when HTTPMiddleware was not given the
// registered patterns.
func RequestRoute(r *http.Request) (route, prefix string) {
	record := requestRecordFrom(r.Context())
	if record == nil {
		route = patternPath(routeTable{}.trusted(r.Method, r.Pattern))
		if route == "" {
			route = unmatchedRoute
		}

		return route, ""
	}

	pattern := record.options.table.trusted(r.Method, r.Pattern)
	if pattern == "" {
		pattern = record.matchedOrExpected()
	}

	// The path is the one the request came with: r may be a copy whose path was
	// cut, as http.StripPrefix does, so that a later segment comes first.
	if isRootCatchAll(patternURLPath(pattern)) {
		prefix = record.options.table.prefix(record.escapedPath)
	}

	route = patternPath(pattern)
	if route == "" {
		route = unmatchedRoute
	}

	return route, prefix
}

// RouteMatch says why a request matched no route of the app's own: UnknownPath or
// MethodNotAllowed, and "" for one that did match. A catch-all of every path,
// such as /{path...}, is no route in this sense. It knows it also of a request a
// middleware refused, and is "" when HTTPMiddleware was not given the router
// (WithRoutes). The request's span has it as route.match.
func RouteMatch(r *http.Request) string {
	record := requestRecordFrom(r.Context())
	if record == nil {
		return ""
	}

	return record.routeMatch()
}

func (r *requestRecord) routeMatch() string {
	if r.options.routes == nil || !isRootCatchAll(patternURLPath(r.matchedOrExpected())) {
		return ""
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.unserved != "" {
		return r.unserved
	}

	r.unserved = UnknownPath

	for _, method := range r.options.table.methods {
		other := *r.request
		other.Method = method

		if _, pattern := r.options.routes.Handler(&other); !isRootCatchAll(patternURLPath(pattern)) {
			r.unserved = MethodNotAllowed

			break
		}
	}

	return r.unserved
}

// describeRoute puts on the span what is known about the request's route once it
// was answered, and returns the route for the metric's label. The router names
// the route by itself (RouteMiddleware), so this is about a request that never
// reached it.
func (r *requestRecord) describeRoute() string {
	r.span.SetAttributes(urlPathKey.String(r.options.table.shownPath(r.matchedOrExpected(), r.escapedPath)))

	if match := r.routeMatch(); match != "" {
		r.span.SetAttributes(attribute.String("route.match", match))
	}

	route := patternURLPath(r.matchedOrExpected())
	if route != "" && !r.matched() {
		r.span.SetName(knownMethod(r.request.Method, "HTTP") + " " + route)
		r.span.SetAttributes(semconv.HTTPRoute(route))
	}

	return route
}

// matchedOrExpected returns the matched pattern, or the one that would have
// matched had the request reached the router.
func (r *requestRecord) matchedOrExpected() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.pattern != "" {
		return r.pattern
	}

	if !r.lookedUp && r.options.routes != nil {
		_, expected := r.options.routes.Handler(r.request)
		r.expected = r.options.table.trusted(r.request.Method, expected)
	}

	r.lookedUp = true

	return r.expected
}

func (r *requestRecord) match(pattern string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.pattern = pattern
}

func (r *requestRecord) matched() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.pattern != ""
}

// logPanic writes the one line about a handler that panicked. It stands in for
// the request line, which such a request does not get.
func (r *requestRecord) logPanic(ctx context.Context, value any) {
	r.span.SetAttributes(semconv.ErrorTypeKey.String(panicKind))
	r.span.SetStatus(codes.Error, "")

	route, prefix := RequestRoute(r.request.WithContext(ctx))

	r.mu.Lock()
	requestID, address, facts := r.requestID, r.address, r.facts
	r.mu.Unlock()

	attributes := []any{
		"method", knownMethod(r.request.Method, "_OTHER"),
		"route", route,
		"duration_ms", time.Since(r.started).Milliseconds(),
		"error_kind", panicKind,
		"error", logtext.Clean(fmt.Errorf("%v", value)), //nolint:err113 // The panic's own value, cleaned.
		"stack", panicFrames(),
	}

	for _, field := range []struct{ key, value string }{
		{"path_prefix", prefix},
		{"request_id", requestID},
		{"remote_addr", address},
		{"user_id", facts.UserID},
		{"session_id", facts.SessionID},
		{"api_key_id", facts.APIKeyID},
	} {
		if field.value != "" {
			attributes = append(attributes, field.key, field.value)
		}
	}

	slog.ErrorContext(ctx, "request panicked", attributes...)
}

// panicFrames lists the functions that led to the panic being recovered,
// innermost first, without their arguments.
func panicFrames() []string {
	const deepest = 128

	callers := make([]uintptr, deepest)
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers)])

	var (
		shown     []string
		panicking bool
	)

	for len(shown) < maxPanicFrames {
		frame, more := frames.Next()

		switch {
		case frame.Function == "runtime.gopanic":
			panicking = true
		case panicking && !strings.HasPrefix(frame.Function, "runtime."):
			shown = append(shown, fmt.Sprintf("%s %s:%d", frame.Function, path.Base(frame.File), frame.Line))
		}

		if !more {
			break
		}
	}

	return shown
}

// isAbort reports a panic with http.ErrAbortHandler, a handler's way to cut the
// connection on purpose.
func isAbort(value any) bool {
	err, ok := value.(error)

	return ok && errors.Is(err, http.ErrAbortHandler)
}
