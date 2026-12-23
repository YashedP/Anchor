//nolint:testpackage,paralleltest // Same-package tests swap in-memory exporters; the request's line goes to the process-wide logger.
package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const secretMarker = "MARKER-7f3kq9" //nolint:gosec // Stands in for a credential.

var errPanicValue = errors.New("dial https://example.com/?token=" + secretMarker)

// captureAllLines sends every line, debug ones included, to the returned buffer.
func captureAllLines(t *testing.T) *bytes.Buffer {
	t.Helper()

	var lines bytes.Buffer

	previous := slog.Default()

	slog.SetDefault(slog.New(NewLogHandler(slog.NewJSONHandler(&lines, &slog.HandlerOptions{Level: slog.LevelDebug}), testService, testEnv)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return &lines
}

func (m inMemory) middlewareWith(options ...MiddlewareOption) func(http.Handler) http.Handler {
	return newHTTPMiddleware(newMiddlewareOptions(options),
		otelhttp.WithTracerProvider(m.tracer),
		otelhttp.WithMeterProvider(m.meter),
		otelhttp.WithPropagators(propagation.TraceContext{}),
	)
}

// logRoute stands in for the app's request logging: outside the mux, on a copy
// of the request.
func logRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)

		route, prefix := RequestRoute(r)
		slog.DebugContext(r.Context(), "http request", "route", route, "path_prefix", prefix, "route_match", RouteMatch(r))
	})
}

func refuse(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
}

func passOn(next http.Handler) http.Handler { return next }

// Hypothesis: a credential that lives in a URL's path reaches the log or the
// trace, by the route itself, by a wrong method that only the catch-all matches,
// by a middleware's refusal, or because the app did not hand over its routes.
func TestSecretPathParameterIsNeverRecorded(t *testing.T) {
	const pattern = "/webhooks/receipts/{receipt}"

	mux := http.NewServeMux()
	mux.HandleFunc("POST "+pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/{path...}", http.NotFound)

	secret, withRoutes := WithSecretPathParameters("receipt"), WithRoutes(mux, "POST "+pattern, "/{path...}")

	for name, test := range map[string]struct {
		method     string
		options    []MiddlewareOption
		between    func(http.Handler) http.Handler
		route      string
		pathPrefix string
		urlPath    string
	}{
		"served":                  {http.MethodPost, []MiddlewareOption{secret, withRoutes}, passOn, pattern, "", pattern},
		"wrong method":            {http.MethodGet, []MiddlewareOption{secret, withRoutes}, passOn, "/{path...}", "/webhooks/receipts/", "/webhooks/receipts/REDACTED"},
		"refused, routes known":   {http.MethodPost, []MiddlewareOption{secret, withRoutes}, refuse, pattern, "", pattern},
		"refused, routes unknown": {http.MethodPost, []MiddlewareOption{secret}, refuse, unmatchedRoute, "", redactedValue},
	} {
		t.Run(name, func(t *testing.T) {
			lines := captureAllLines(t)
			sdk := newInMemory(t)
			handler := sdk.middlewareWith(test.options...)(logRoute(copyRequest(test.between(RouteMiddleware(mux)))))

			serve(handler, test.method, "/webhooks/receipts/"+secretMarker+"?sig="+secretMarker, nil)

			line := logLine(t, lines)
			if line["route"] != test.route || line["path_prefix"] != test.pathPrefix {
				t.Errorf("logged route %v and prefix %v, want %q and %q", line["route"], line["path_prefix"], test.route, test.pathPrefix)
			}

			spans := sdk.endedSpans(t)
			if len(spans) != 1 {
				t.Fatalf("exported %d spans, want 1", len(spans))
			}

			if shown, _ := spanAttribute(spans[0], "url.path"); shown != test.urlPath {
				t.Errorf("span url.path = %q, want %q", shown, test.urlPath)
			}

			checkMarkerNowhere(t, spans, lines.String())
		})
	}
}

// Two halves of a credential as short and plain as a path prefix may be. A test
// can put an encoded slash between them, and neither may be recorded.
const (
	plainMarker = markerStart + markerEnd
	markerStart = "mk7q3x"
	markerEnd   = "k9zt42"
)

// Hypothesis: a credential that looks like an ordinary word reaches the log or
// the trace through a neighbour of its route: a subtree, a host's or another
// method's pattern, a slash too many or an encoded one, or no route at all.
func TestPlainSecretIsNeverRecorded(t *testing.T) {
	const catchAll = "/{path...}"

	for name, test := range map[string]struct {
		patterns   []string
		method     string
		target     string
		pathPrefix string
		urlPath    string
	}{
		"served":                         {[]string{"GET /w/{receipt}"}, "GET", "/w/" + plainMarker, "", "/w/{receipt}"},
		"wrong method, no catch-all":     {[]string{"GET /w/{receipt}"}, "POST", "/w/" + plainMarker, "/w/", "/w/REDACTED"},
		"wrong method, root catch-all":   {[]string{"GET /w/{receipt}", catchAll}, "POST", "/w/" + plainMarker, "/w/", "/w/REDACTED"},
		"wrong method, root slash":       {[]string{"GET /w/{receipt}", "/"}, "POST", "/w/" + plainMarker, "/w/", "/w/REDACTED"},
		"wrong method, subtree":          {[]string{"GET /w/{receipt}", "/w/"}, "POST", "/w/" + plainMarker, "", "/w/REDACTED"},
		"wrong method, named subtree":    {[]string{"GET /w/{receipt}", "/w/{path...}"}, "POST", "/w/" + plainMarker, "", "/w/REDACTED"},
		"wrong method, subtree's method": {[]string{"GET /w/{receipt}", "POST /w/"}, "POST", "/w/" + plainMarker, "", "/w/REDACTED"},
		"wrong method, host":             {[]string{"GET /w/{receipt}", "example.com/"}, "POST", "/w/" + plainMarker, "/w/", "/w/REDACTED"},
		"wrong method, host subtree":     {[]string{"GET /w/{receipt}", "example.com/w/{path...}"}, "POST", "/w/" + plainMarker, "", "/w/REDACTED"},
		"wrong host":                     {[]string{"other.example/w/{receipt}", "/w/{id}"}, "GET", "/w/" + plainMarker, "", "/w/{id}"},
		"other method's ordinary route":  {[]string{"GET /w/{receipt}", "POST /w/{id}"}, "POST", "/w/" + plainMarker, "", "/w/{id}"},
		"ordinary route goes on":         {[]string{"GET /w/{receipt}", "GET /w/{id}/parts/{part}"}, "GET", "/w/" + plainMarker + "/parts/1", "", "/w/{id}/parts/{part}"},
		"parameter before the secret":    {[]string{"GET /{org}/{receipt}", "POST /{org}/{id}"}, "POST", "/acme/" + plainMarker, "", "/{org}/{id}"},
		"goes on after the secret":       {[]string{"GET /w/{receipt}", catchAll}, "GET", "/w/" + plainMarker + "/x", "/w/", "/w/REDACTED"},
		"first segment, served":          {[]string{"GET /{receipt}"}, "GET", "/" + plainMarker, "", "/{receipt}"},
		"first segment, last slash":      {[]string{"GET /{receipt}"}, "GET", "/" + plainMarker + "/", "", redactedValue},
		"first segment, catch-all":       {[]string{"GET /{receipt}", catchAll}, "GET", "/" + plainMarker + "/", "", redactedValue},
		"first segment, goes on":         {[]string{"GET /{receipt}/confirm"}, "GET", "/" + plainMarker + "/x", "", redactedValue},
		"first segment on a host":        {[]string{"other.example/{receipt}/"}, "GET", "/" + plainMarker + "/x", "", redactedValue},
		"secret rest":                    {[]string{"/{receipt...}"}, "GET", "/" + plainMarker + "/x", "", "/{receipt...}"},
		"secret rest, later part":        {[]string{"GET /w/{receipt...}", "POST /w/{a}/{b}"}, "POST", "/w/x/" + plainMarker, "", "/w/{a}/{b}"},
		"encoded slash":                  {[]string{"GET /{receipt}"}, "GET", "/" + markerStart + "%2F" + markerEnd, "", "/{receipt}"},
		"encoded slash, wrong method":    {[]string{"GET /{receipt}"}, "POST", "/" + markerStart + "%2F" + markerEnd, "", redactedValue},
		"encoded slash, unmatched":       {[]string{"GET /a"}, "GET", "/" + markerStart + "%2F" + markerEnd, "", redactedValue},
		"encoded slash, ordinary route":  {[]string{"GET /w/{receipt}", "GET /{id}"}, "GET", "/w%2F" + plainMarker, "", "/{id}"},
		"encoded literal":                {[]string{"GET /w/{receipt}", "POST /w/{id}"}, "POST", "/%77/" + plainMarker, "", "/w/{id}"},
		"encoded literal in the pattern": {[]string{"GET /%77/{receipt}", "POST /w/{id}"}, "POST", "/w/" + plainMarker, "", "/w/{id}"},
		"doubled slash":                  {[]string{"GET /w/{receipt}", "GET /{a}/{b}/{c}"}, "GET", "/w//" + plainMarker, "", "/w/{receipt}"},
		"doubled slash, wrong method":    {[]string{"GET /w/{receipt}", "/w/{id}"}, "POST", "/w//" + plainMarker, "", "/w/{id}"},
		"dot segment":                    {[]string{"GET /w/{receipt}", "/w/{id}"}, "POST", "/x/../w/" + plainMarker, "", "/w/{id}"},
		"CONNECT without the last slash": {[]string{"/w/{receipt}/"}, "CONNECT", "/w/" + plainMarker, "/w/", "/w/REDACTED"},
	} {
		mux := http.NewServeMux()
		for _, pattern := range test.patterns {
			mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		}

		options := []MiddlewareOption{WithSecretPathParameters("receipt"), WithRoutes(mux, test.patterns...)}

		for way, between := range map[string]func(http.Handler) http.Handler{"reached the router": passOn, "refused": refuse} {
			t.Run(name+", "+way, func(t *testing.T) {
				lines := captureAllLines(t)
				sdk := newInMemory(t)
				handler := sdk.middlewareWith(options...)(logRoute(copyRequest(between(RouteMiddleware(mux)))))

				serve(handler, test.method, test.target, nil)

				spans := sdk.endedSpans(t)
				if len(spans) != 1 {
					t.Fatalf("exported %d spans, want 1", len(spans))
				}

				if line := logLine(t, lines); line["path_prefix"] != test.pathPrefix {
					t.Errorf("logged prefix %v, want %q", line["path_prefix"], test.pathPrefix)
				}

				if shown, _ := spanAttribute(spans[0], "url.path"); shown != test.urlPath {
					t.Errorf("span url.path = %q, want %q", shown, test.urlPath)
				}

				checkMarkerNowhere(t, spans, lines.String())

				for _, set := range sdk.requestDurationAttributes(t) {
					if route, _ := set.Value("http.route"); strings.Contains(route.AsString(), markerStart) {
						t.Errorf("the metric's route holds the marker: %s", route.AsString())
					}
				}
			})
		}
	}
}

// Hypothesis: a panic's line, or a handler under a cut path, shows the segment
// that the request's own line leaves out.
func TestPlainSecretStaysOutOfOtherLines(t *testing.T) {
	inner := http.NewServeMux()
	inner.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) {
		route, prefix := RequestRoute(r)
		slog.InfoContext(r.Context(), "handled", "route", route, "path_prefix", prefix)
		panic("broken")
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /w/{receipt}", http.NotFound)
	mux.Handle("POST /w/", http.StripPrefix("/w", inner))

	lines := captureAllLines(t)
	sdk := newInMemory(t)
	handler := sdk.middlewareWith(WithSecretPathParameters("receipt"), WithRoutes(mux, "GET /w/{receipt}", "POST /w/"))(
		copyRequest(RouteMiddleware(mux)))

	func() {
		defer func() { _ = recover() }()

		serve(handler, http.MethodPost, "/w/"+plainMarker+"/x", nil)
	}()

	if logged := lines.String(); strings.Count(logged, "\n") != 2 || !strings.Contains(logged, "request panicked") {
		t.Errorf("logged %s", logged)
	}

	checkMarkerNowhere(t, sdk.endedSpans(t), lines.String())
}

// Hypothesis: keeping secrets out also takes away what an ordinary request shows.
func TestOrdinaryPathIsStillRecorded(t *testing.T) {
	patterns := []string{
		"GET /v1/goals/{id}", "GET /v1/{token}", "GET /v1/goals/{id}/shares/{token}", "GET /docs/{path...}", "GET /", "GET /{$}",
	}

	mux := http.NewServeMux()
	for _, pattern := range patterns {
		mux.HandleFunc(pattern, http.NotFound)
	}

	for target, want := range map[string]string{
		"/v1/goals/42":    "/v1/goals/42",
		"/v1/goals/4%20":  "/v1/goals/{id}",
		"/docs/a/b":       "/docs/REDACTED",
		"/docs/":          "/docs/",
		"/":               "/",
		"/nothing":        redactedValue,
		"/wp-admin/a%2Fb": redactedValue,
	} {
		sdk := newInMemory(t)
		serve(sdk.middlewareWith(WithRoutes(mux, patterns...))(RouteMiddleware(mux)), http.MethodGet, target, nil)

		if shown, _ := spanAttribute(sdk.endedSpans(t)[0], "url.path"); shown != want {
			t.Errorf("%s: url.path = %q, want %q", target, shown, want)
		}
	}
}

func checkMarkerNowhere(t *testing.T, spans tracetest.SpanStubs, logged string) {
	t.Helper()

	for _, marker := range []string{secretMarker, markerStart, markerEnd} {
		if strings.Contains(logged, marker) {
			t.Errorf("the log holds %s: %s", marker, logged)
		}

		for _, span := range spans {
			if text := fmt.Sprintf("%s %v %v %v", span.Name, span.Attributes, span.Events, span.Status); strings.Contains(text, marker) {
				t.Errorf("a span holds %s: %s", marker, text)
			}
		}
	}
}

// Hypothesis: the start of a path nobody serves lets its sender's text, or a
// credential, into the log.
func TestPathPrefixIsOnlyTheAppsOwnText(t *testing.T) {
	table := newRouteTable([]string{
		"GET /v1/content/docs", "GET /v1/goals/{id}", "POST /webhooks/payment/{provider}", "other.example/partner/{token}",
		"GET /partner/list", "GET /files/{path...}", "/admin/", "GET /{$}", "/{path...}",
	}, []string{tokenPathParameter})

	for raw, want := range map[string]string{
		"/v1/goals/8f2c":             "/v1/goals/",
		"/v1/content/docs":           "/v1/content/docs",
		"/v1/content/docs/":          "/v1/content/docs/",
		"/v1/content/" + plainMarker: "/v1/content/",
		"/v1/content":                "/v1/content",
		"/v1//content":               "/v1/",
		"/v1/%63ontent":              "/v1/",
		"/v1%2Fcontent":              "",
		"/V1/content":                "",
		"/webhooks/stripe":           "/webhooks/",
		"/partner/list":              "/partner/", // {token} is registered there.
		"/partner/" + plainMarker:    "/partner/",
		"/files/a":                   "/files/",
		"/admin/x":                   "/admin/",
		"/" + plainMarker:            "",
		"/" + plainMarker + "/x":     "",
		"/" + plainMarker + "/v1":    "",
		"/wp-admin/setup.php":        "",
		"/":                          "",
		"":                           "",
		"*":                          "",
		"/a\nlevel=ERROR/x":          "",
		"//v1/content":               "",
		"/../v1/content":             "",
	} {
		if got := table.prefix(raw); got != want {
			t.Errorf("prefix(%q) = %q, want %q", raw, got, want)
		}
	}

	if got := newRouteTable(nil, nil).prefix("/v1/content"); got != "" {
		t.Errorf("prefix without patterns = %q", got)
	}
}

// Hypothesis: a credential someone puts in an address nobody serves is recorded,
// because it is short and looks like a word: as the only segment, the first of
// several, or after a start the app does serve; under some method, or when a
// middleware refused the request.
func TestSecretInAnUnknownPathIsNeverRecorded(t *testing.T) {
	const catchAll = "/{path...}"

	patterns := []string{"GET /v1/content/docs", "GET /v1/goals/{id}", catchAll}
	mux := http.NewServeMux()

	for _, pattern := range patterns {
		mux.HandleFunc(pattern, http.NotFound)
	}

	for target, want := range map[string]struct{ prefix, path string }{
		"/" + plainMarker:                                     {"", redactedValue},
		"/" + plainMarker + "/":                               {"", redactedValue},
		"/" + plainMarker + "/setup/x":                        {"", redactedValue},
		"/v1/" + plainMarker:                                  {"/v1/", "/v1/" + redactedValue},
		"/v1/content/" + plainMarker + "/x":                   {"/v1/content/", "/v1/content/" + redactedValue},
		"/v1/content/docs/" + plainMarker:                     {"/v1/content/docs/", "/v1/content/docs/" + redactedValue},
		"/v1/content/%2F" + plainMarker + "?a=" + plainMarker: {"/v1/content/", "/v1/content/" + redactedValue},
	} {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "CONNECT", "PURGE"} {
			for way, between := range map[string]func(http.Handler) http.Handler{"reached the router": passOn, "refused": refuse} {
				lines := captureAllLines(t)
				sdk := newInMemory(t)

				serve(sdk.middlewareWith(WithRoutes(mux, patterns...))(logRoute(copyRequest(between(RouteMiddleware(mux))))), method, target, nil)

				spans := sdk.endedSpans(t)

				if line := logLine(t, lines); line["path_prefix"] != want.prefix || line["route"] != catchAll {
					t.Errorf("%s %s, %s: logged %v", method, target, way, line)
				}

				if shown, _ := spanAttribute(spans[0], "url.path"); shown != want.path {
					t.Errorf("%s %s, %s: url.path = %q, want %q", method, target, way, shown, want.path)
				}

				checkMarkerNowhere(t, spans, lines.String())

				for _, set := range sdk.requestDurationAttributes(t) {
					if strings.Contains(fmt.Sprint(set.ToSlice()), markerStart) {
						t.Errorf("%s %s, %s: a label holds the marker", method, target, way)
					}
				}
			}
		}
	}
}

// Hypothesis: a request a middleware refused has its route on the line alone, not
// on its span or its metric.
func TestRefusedRequestNamesTheRouteItWasFor(t *testing.T) {
	for name, test := range map[string]struct {
		method, target     string
		span, route, match string
	}{
		"a route":      {http.MethodGet, "/v1/goals/42", "GET /v1/goals/{id}", "/v1/goals/{id}", ""},
		"a secret one": {http.MethodPost, "/v1/reset/" + plainMarker, "POST /v1/reset/{token}", "/v1/reset/{token}", ""},
		"wrong method": {http.MethodDelete, "/v1/goals/42", "DELETE /{path...}", "/{path...}", MethodNotAllowed},
		"unknown path": {http.MethodPost, "/nope", "POST /{path...}", "/{path...}", UnknownPath},
		"unheard of":   {"PURGE", "/nope", "HTTP /{path...}", "/{path...}", UnknownPath},
	} {
		t.Run(name, func(t *testing.T) {
			lines := captureAllLines(t)
			sdk := newInMemory(t)
			mux := testMux()
			handler := sdk.middlewareWith(WithRoutes(mux, "GET /v1/goals/{id}", "POST /v1/reset/{token}", "/{path...}"))(
				logRoute(copyRequest(refuse(RouteMiddleware(mux)))))

			serve(handler, test.method, test.target, nil)

			if line := logLine(t, lines); line["route"] != test.route || line["route_match"] != test.match {
				t.Errorf("logged route = %v, match = %v", line["route"], line["route_match"])
			}

			sets := sdk.requestDurationAttributes(t)
			if route, _ := sets[0].Value("http.route"); len(sets) != 1 || route.AsString() != test.route {
				t.Errorf("metric route = %q, want %q", route.AsString(), test.route)
			}

			span := sdk.endedSpans(t)[0]
			if route, _ := spanAttribute(span, "http.route"); route != test.route || span.Name != test.span {
				t.Errorf("span %q has route %q, want %q and %q", span.Name, route, test.span, test.route)
			}

			if match, _ := spanAttribute(span, "route.match"); match != test.match {
				t.Errorf("route.match = %q, want %q", match, test.match)
			}

			checkMarkerNowhere(t, tracetest.SpanStubs{span}, lines.String())
		})
	}
}

// Hypothesis: a wrong method on a path that is served looks like a path that is
// not, whichever way the router answers it, or a route's own answer gets a reason.
func TestRouteMatchTellsAWrongMethodFromAnUnknownPath(t *testing.T) {
	patterns := []string{"GET /v1/goals/{id}", "POST /v1/goals", "PURGE /cache", "GET /{$}"}

	for name, all := range map[string][]string{"with a catch-all": append([]string{"/{path...}"}, patterns...), "without": patterns} {
		mux := http.NewServeMux()
		for _, pattern := range all {
			mux.HandleFunc(pattern, http.NotFound)
		}

		for request, want := range map[string]string{
			"GET /v1/goals/42":    "",
			"HEAD /v1/goals/42":   "",
			"GET /":               "",
			"GET //v1/goals/42":   "", // The router redirects it to the route.
			"DELETE /v1/goals/42": MethodNotAllowed,
			"GET /v1/goals":       MethodNotAllowed,
			"GET /cache":          MethodNotAllowed,
			"POST /":              MethodNotAllowed,
			"GET /v1/typo":        UnknownPath,
			"POST /v1/goals/4/x":  UnknownPath,
		} {
			sdk := newInMemory(t)
			method, target, _ := strings.Cut(request, " ")

			serve(sdk.middlewareWith(WithRoutes(mux, all...))(RouteMiddleware(mux)), method, target, nil)

			if match, _ := spanAttribute(sdk.endedSpans(t)[0], "route.match"); match != want {
				t.Errorf("%s, %s: route.match = %q, want %q", request, name, match, want)
			}
		}
	}

	if match := RouteMatch(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/nope", nil)); match != "" {
		t.Errorf("without the middleware: %q", match)
	}
}

// Hypothesis: a handler's panic puts its text on the span or uncleaned in the
// log, is logged twice or without its request, or stops cutting the connection.
func TestPanicIsOneCleanLine(t *testing.T) {
	lines := captureAllLines(t)
	sdk := newInMemory(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/goals/{id}", func(_ http.ResponseWriter, r *http.Request) {
		RecordRequestID(r.Context(), "request-1")
		RecordCaller(r.Context(), "user-1", "session-1", "")
		panic(fmt.Errorf("%w %s", errPanicValue, strings.Repeat("x", 5000)))
	})

	server := httptest.NewUnstartedServer(sdk.middlewareWith(WithRoutes(mux))(copyRequest(RouteMiddleware(mux))))
	server.Config.ErrorLog = slog.NewLogLogger(slog.Default().Handler(), slog.LevelInfo)
	server.Start()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/v1/goals/"+secretMarker, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext() error = %v", err)
	}

	response, err := server.Client().Do(request)
	if err == nil {
		_ = response.Body.Close()
	}

	if !errors.Is(err, io.EOF) {
		t.Errorf("the client got %v, want the connection cut", err)
	}

	server.Close()

	line := logLine(t, lines) // Fails for more than one line.
	for key, want := range map[string]any{
		"level": "ERROR", "msg": "request panicked", "route": "/v1/goals/{id}", "method": "GET", "error_kind": "panic",
		"request_id": "request-1", "user_id": "user-1", "session_id": "session-1",
	} {
		if line[key] != want {
			t.Errorf("%s = %v, want %v", key, line[key], want)
		}
	}

	if text, _ := line["error"].(string); !strings.HasPrefix(text, "dial https://example.com/") || len(text) > 1100 {
		t.Errorf("error = %q (%d bytes)", text, len(text))
	}

	if stack := fmt.Sprint(line["stack"]); !strings.Contains(stack, "TestPanicIsOneCleanLine") || !strings.Contains(stack, "request_test.go:") {
		t.Errorf("stack = %s, want the handler in it", stack)
	}

	spans := sdk.endedSpans(t)
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}

	if kind, _ := spanAttribute(spans[0], "error.type"); kind != "panic" || spans[0].Status.Code != codes.Error {
		t.Errorf("error.type = %q, status = %v", kind, spans[0].Status)
	}

	if len(spans[0].Events) != 0 || spans[0].Status.Description != "" {
		t.Errorf("events = %v, status = %v, want no text", spans[0].Events, spans[0].Status)
	}

	if strings.Contains(lines.String(), secretMarker) {
		t.Errorf("the log holds the marker: %s", lines)
	}
}

// Hypothesis: a handler that cuts the connection on purpose is reported as a
// fault, or its panic is swallowed.
func TestDeliberateAbortIsNotAFault(t *testing.T) {
	lines := captureAllLines(t)
	sdk := newInMemory(t)
	handler := sdk.middlewareWith()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))

	func() {
		defer func() {
			if recovered := recover(); !isAbort(recovered) {
				t.Errorf("recovered %v, want http.ErrAbortHandler", recovered)
			}
		}()

		serve(handler, http.MethodGet, "/", nil)
	}()

	if lines.Len() != 0 {
		t.Errorf("logged %s", lines)
	}

	if span := sdk.endedSpans(t)[0]; span.Status.Code == codes.Error || len(span.Events) != 0 {
		t.Errorf("status = %v, events = %v", span.Status, span.Events)
	}
}

// Hypothesis: a span the app ends with defer takes a panic's text, or the panic
// stops there.
func TestAppSpanKeepsOnlyAPanicsKind(t *testing.T) {
	sdk := installInMemory(t)
	ctx, root := Tracer().Start(t.Context(), "root")

	for name, run := range map[string]func(){
		"span":  func() { _, span := Tracer().Start(ctx, "step"); defer span.End(); panic(errPanicValue) },
		"phase": func() { _ = Phase(ctx, "step", func(context.Context) error { panic(errPanicValue) }) },
	} {
		sdk.spans.Reset()

		func() {
			defer func() {
				if recovered := recover(); recovered != any(errPanicValue) {
					t.Errorf("%s: recovered %v", name, recovered)
				}
			}()

			run()
		}()

		spans := sdk.endedSpans(t)
		if len(spans) != 1 {
			t.Fatalf("%s: %d spans", name, len(spans))
		}

		if kind, _ := spanAttribute(spans[0], "error.type"); kind != "panic" || spans[0].Status.Code != codes.Error {
			t.Errorf("%s: error.type %q, status %v", name, kind, spans[0].Status)
		}

		checkMarkerNowhere(t, spans, "")
	}

	root.End()
}

// Hypothesis: the span's client address is whatever the caller wrote in
// X-Forwarded-For.
func TestClientAddressIsTheCheckedOneOrNone(t *testing.T) {
	const forged, checked = "203.0.113.9", "198.51.100.7"

	for name, test := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"not checked": {func(http.ResponseWriter, *http.Request) {}, ""},
		"checked":     {func(_ http.ResponseWriter, r *http.Request) { RecordClientAddress(r.Context(), checked) }, checked},
	} {
		sdk := newInMemory(t)
		serve(sdk.middlewareWith()(test.handler), http.MethodGet, "/", http.Header{"X-Forwarded-For": {forged}})

		span := sdk.endedSpans(t)[0]
		if address, _ := spanAttribute(span, "client.address"); address != test.want {
			t.Errorf("%s: client.address = %q, want %q", name, address, test.want)
		}

		if strings.Contains(fmt.Sprint(span.Attributes), forged) {
			t.Errorf("%s: the span holds the forged address", name)
		}
	}
}

// Hypothesis: one request can fill the trace store, or its trace hides that
// something was left out.
func TestRequestHasSpanBudgets(t *testing.T) {
	sdk := installInMemory(t)
	database := openTestDB(t)

	const over = 7

	handler := HTTPMiddleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		runQueries(r.Context(), t, database, requestStatementSpans+over)

		for range requestClientSpans - requestClientReserve + over {
			StartClientCall(r.Context(), "test.call", http.MethodGet, "example.com").End(http.StatusOK, nil)
		}
	}))

	serve(handler, http.MethodGet, "/", nil)

	spans := sdk.endedSpans(t)
	if want := requestStatementSpans + requestClientSpans - requestClientReserve + 1; len(spans) != want {
		t.Errorf("exported %d spans, want %d", len(spans), want)
	}

	root := spans[len(spans)-1]
	for _, key := range []string{"db.spans_refused", "client.spans_refused"} {
		if refused, _ := spanAttribute(root, key); refused != strconv.Itoa(over) {
			t.Errorf("%s = %q, want %d", key, refused, over)
		}
	}
}

// Hypothesis: what the inner layers learn about a request does not reach its
// line, or recording it without the middleware panics.
func TestFactsReachTheOutside(t *testing.T) {
	record := func(ctx context.Context) {
		RecordProblem(ctx, "goal_limit_reached")
		RecordLimiter(ctx, "password")
		RecordCaller(ctx, "user-1", "", "key-1")
	}
	record(t.Context())

	if facts := FactsOf(t.Context()); facts != (RequestFacts{}) {
		t.Errorf("facts outside a request = %+v", facts)
	}

	var facts RequestFacts

	sdk := newInMemory(t)
	outside := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		copyRequest(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { record(r.Context()) })).ServeHTTP(w, r)

		facts = FactsOf(r.Context())
	})

	serve(sdk.middlewareWith()(outside), http.MethodGet, "/", nil)

	if want := (RequestFacts{ProblemCode: "goal_limit_reached", Limiter: "password", UserID: "user-1", APIKeyID: "key-1"}); facts != want {
		t.Errorf("facts = %+v, want %+v", facts, want)
	}

	span := sdk.endedSpans(t)[0]
	for key, want := range map[string]string{
		"problem.code": "goal_limit_reached", "rate_limit.limiter": "password", "user.id": "user-1", "api_key.id": "key-1",
	} {
		if got, _ := spanAttribute(span, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	if _, found := spanAttribute(span, "session.id"); found {
		t.Error("an empty id is on the span")
	}
}
