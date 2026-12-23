//nolint:paralleltest // Replaces the process-wide providers and logger.
package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/Anchor/internal/guidetest"
	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/routes"
	"github.com/YashedP/Anchor/internal/service"
)

const (
	catchAllRoute = "/{path...}"
	problemJSON   = "application/problem+json"
	plainText     = "text/plain"
	jsonText      = "application/json"
)

// recorded is one request with all that was recorded of it.
type recorded struct {
	response *httptest.ResponseRecorder
	line     map[string]any
	span     tracetest.SpanStub
	children []string
	// route is the http.route of the request's metric.
	route string
	lines *logtest.Lines
}

// attribute is an attribute of the request's span, nil when it has none.
func (r recorded) attribute(key string) any {
	for _, found := range r.span.Attributes {
		if string(found.Key) == key {
			return found.Value.AsInterface()
		}
	}

	return nil
}

// watcher keeps the process-wide providers of a test. The middleware takes the
// meter when the routes are set up, so watch comes first.
type watcher struct {
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
}

func watch(t *testing.T) watcher {
	t.Helper()

	seen := watcher{
		spans: tracetest.NewInMemoryExporter(),
		reader: sdkmetric.NewManualReader(sdkmetric.WithTemporalitySelector(
			func(sdkmetric.InstrumentKind) metricdata.Temporality { return metricdata.DeltaTemporality })),
	}

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(seen.spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(seen.reader)))
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	return seen
}

// serve serves one request and reads its line, its span and its metric.
func (w watcher) serve(t *testing.T, handler http.Handler, request *http.Request) recorded {
	t.Helper()
	w.spans.Reset()

	seen := recorded{response: httptest.NewRecorder(), lines: logtest.Capture(t)}
	handler.ServeHTTP(seen.response, request)

	lines := seen.lines.With("http request")
	if len(lines) != 1 {
		t.Fatalf("%d request lines, want 1:\n%s", len(lines), seen.lines)
	}

	seen.line = lines[0]

	for _, span := range w.spans.GetSpans() {
		if span.SpanKind == trace.SpanKindServer {
			seen.span = span
		} else {
			seen.children = append(seen.children, span.Name)
		}
	}

	seen.route = strings.Join(requestDurationRoutes(t, w.reader, "\x00"), ",")

	return seen
}

func requestWith(method, target string, headers map[string]string) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	for name, value := range headers {
		request.Header.Set(name, value)
	}

	return request
}

// Hypothesis: of the requests a blind reader was given to explain, one is still
// recorded without its route, its reason, what it came with or who sent it, or
// with text its sender chose. The span and the metric must say what the line does.
func TestABurstOfRefusalsExplainsItself(t *testing.T) {
	const (
		marker = "zz9secretvalue"
		keyID  = "ak000000000000000001"
	)

	key := "Bearer " + validRouteRawAPIKeyForTest()
	badEnd := key[:len(key)-1] + "!"

	watched := watch(t)
	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))

	for name, test := range map[string]struct {
		method, target string
		header         map[string]string
		status         int
		route          string
		urlPath        string
		want           map[string]any
	}{
		"key on a route without keys": {
			"GET", "/v1/session",
			map[string]string{"Authorization": key},
			403, "/v1/session", "/v1/session",
			map[string]any{"problem_code": "api_key_not_allowed", "credential": "api_key", "key_id": keyID, "content_type": problemJSON},
		},
		"key with a wrong end": {
			"GET", "/v1/session",
			map[string]string{"Authorization": badEnd},
			403, "/v1/session", "/v1/session",
			map[string]any{"problem_code": "api_key_not_allowed", "credential": "api_key", "key_id": keyID, "content_type": problemJSON},
		},
		"made-up bearer value": {
			"GET", "/v1/session",
			map[string]string{"Authorization": "Bearer " + marker},
			403, "/v1/session", "/v1/session",
			map[string]any{"problem_code": "api_key_not_allowed", "credential": "bearer_other", "content_type": problemJSON},
		},
		"two-word bearer value": {
			"GET", "/v1/session",
			map[string]string{"Authorization": "Bearer " + marker + " b"},
			403, "/v1/session", "/v1/session",
			map[string]any{"problem_code": "api_key_not_allowed", "credential": "bearer_other", "content_type": problemJSON},
		},
		"refresh without cookies": {
			"POST", "/v1/auth/refresh", nil, 403, "/v1/auth/refresh", "/v1/auth/refresh",
			map[string]any{"problem_code": "invalid_csrf_token", "credential": "none", "content_type": problemJSON},
		},
		"logout with a session cookie": {
			"POST", "/v1/auth/logout",
			map[string]string{"Cookie": "access_token=" + marker},
			403, "/v1/auth/logout", "/v1/auth/logout",
			map[string]any{"problem_code": "invalid_csrf_token", "credential": "session_cookie", "content_type": problemJSON},
		},
		"not a route, known start": {
			"GET", "/v1/content/legal", nil, 404, catchAllRoute, "/v1/content/legal",
			map[string]any{"problem_code": "unknown_path", "route_match": "unknown_path", "path_prefix": "/v1/content/legal", "content_type": plainText, "credential": "none"},
		},
		"not a route, unknown start": {
			"GET", "/" + marker + "/abc", nil, 404, catchAllRoute, "REDACTED",
			map[string]any{"problem_code": "unknown_path", "route_match": "unknown_path", "content_type": plainText, "credential": "none"},
		},
		"wrong method, refused before the router": {
			"DELETE", "/v1/content/docs", nil, 403, catchAllRoute, "/v1/content/docs",
			map[string]any{"problem_code": "invalid_csrf_token", "route_match": "method_not_allowed", "path_prefix": "/v1/content/docs", "content_type": problemJSON, "credential": "none"},
		},
		"wrong method, answered by the router": {
			"GET", "/v1/auth/refresh", nil, 405, catchAllRoute, "/v1/auth/refresh",
			map[string]any{"problem_code": "method_not_allowed", "route_match": "method_not_allowed", "path_prefix": "/v1/auth/refresh", "content_type": plainText, "credential": "none"},
		},
		"webhook to a wrong address": {
			"POST", "/webhooks/" + marker,
			map[string]string{"User-Agent": "Caller/1.0"},
			404, catchAllRoute, "/webhooks/REDACTED",
			map[string]any{"problem_code": "unknown_path", "route_match": "unknown_path", "path_prefix": "/webhooks/", "content_type": plainText, "credential": "none"},
		},
		"service's call to a wrong address": {
			"POST", "/v1/notification",
			map[string]string{"Authorization": key},
			403, catchAllRoute, "/v1/REDACTED",
			map[string]any{
				"problem_code": "invalid_csrf_token", "route_match": "unknown_path", "path_prefix": "/v1/", "content_type": problemJSON,
				"credential": "api_key", "key_id": keyID,
			},
		},
		"service's call with a wrong method": {
			"PUT", "/v1/notifications",
			map[string]string{"Authorization": key},
			403, catchAllRoute, "/v1/notifications",
			map[string]any{
				"problem_code": "invalid_csrf_token", "route_match": "method_not_allowed", "path_prefix": "/v1/notifications", "content_type": problemJSON,
				"credential": "api_key", "key_id": keyID,
			},
		},
		"receipt callback with a wrong method": {
			"GET", "/webhooks/pushover/receipts/" + marker, nil, 405, catchAllRoute, "/webhooks/pushover/receipts/REDACTED",
			map[string]any{
				"problem_code": "method_not_allowed", "route_match": "method_not_allowed", "path_prefix": "/webhooks/pushover/receipts/",
				"content_type": plainText, "credential": "none",
			},
		},
		"receipt callback nobody knows": {
			"POST", "/webhooks/pushover/receipts/" + marker, nil, 404, "/webhooks/pushover/receipts/{delivery_public_id}",
			"/webhooks/pushover/receipts/{delivery_public_id}",
			map[string]any{"problem_code": "callback_not_found", "content_type": problemJSON, "credential": "none"},
		},
		"response link to a wrong address": { // Passes the CSRF check, unlike other paths under /v1/.
			"POST", "/v1/notification-responses/" + marker + "/finish", nil, 404, catchAllRoute, "/v1/notification-responses/REDACTED",
			map[string]any{
				"problem_code": "unknown_path", "route_match": "unknown_path", "path_prefix": "/v1/notification-responses/",
				"content_type": plainText, "credential": "none",
			},
		},
		"foreign origin": {
			"OPTIONS", "/v1/session",
			map[string]string{"Origin": "https://evil.example"},
			403, catchAllRoute, "/v1/session",
			map[string]any{"problem_code": "cors_origin_not_allowed", "route_match": "method_not_allowed", "path_prefix": "/v1/session", "content_type": plainText, "credential": "none"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			seen := watched.serve(t, handler, requestWith(test.method, test.target, test.header))

			if seen.response.Code != test.status || seen.line["status"] != float64(test.status) {
				t.Errorf("answered %d, logged %v, want %d", seen.response.Code, seen.line["status"], test.status)
			}

			for _, field := range []string{"problem_code", "route_match", "path_prefix", "content_type", "credential", "key_id"} {
				if seen.line[field] != test.want[field] {
					t.Errorf("%s = %v, want %v", field, seen.line[field], test.want[field])
				}
			}

			if seen.span.Name != test.method+" "+test.route || seen.route != test.route || seen.line["route"] != test.route {
				t.Errorf("span %q, metric %q, line %v, want the route %q", seen.span.Name, seen.route, seen.line["route"], test.route)
			}

			for key, want := range map[string]any{
				"http.route": test.route, "url.path": test.urlPath, "client.address": seen.line["remote_addr"], "client.address_source": "peer",
				"problem.code": test.want["problem_code"], "route.match": test.want["route_match"],
				"credential.kind": test.want["credential"], "api_key.key_id": test.want["key_id"],
			} {
				if got := seen.attribute(key); got != want {
					t.Errorf("the span's %s = %v, want %v", key, got, want)
				}
			}

			if id, _ := seen.attribute("request.id").(string); id == "" {
				t.Error("the span has no request.id")
			}

			if text := seen.lines.String() + fmt.Sprint(seen.span.Attributes, seen.span.Events); strings.Contains(text, marker) {
				t.Errorf("the sender's text is recorded: %s", text)
			}
		})
	}
}

// Hypothesis: giving the refusal of an origin a line and a request id changed what
// the caller gets.
func TestARefusedOriginIsAnsweredAsBefore(t *testing.T) {
	seen := watch(t).serve(t, routes.SetupRoutes(newSecurityRouteTestApp(t)),
		requestWith(http.MethodGet, "/v1/session", map[string]string{"Origin": "https://evil.example"}))

	want := http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "X-Content-Type-Options": {"nosniff"}}
	if got := seen.response; got.Code != http.StatusForbidden || got.Body.String() != "CORS origin not allowed\n" ||
		!maps.EqualFunc(got.Header(), want, slices.Equal[[]string]) {
		t.Errorf("answered %d %v %q", got.Code, got.Header(), got.Body)
	}

	if seen.line["level"] != "INFO" || seen.line["routine"] == nil || len(seen.span.Events) != 1 {
		t.Errorf("line = %v, events = %v", seen.line, seen.span.Events)
	}
}

// Hypothesis: a CSRF refusal does not say whether the token was missing or wrong,
// holds the token, or records more for one cause than for another.
func TestCSRFRefusalSaysWhatWasWrong(t *testing.T) {
	const token = "marker-token-of-no-use"

	watched := watch(t)
	handler := routes.SetupRoutes(newSecurityRouteTestApp(t))
	cookie := "csrf_token=" + strings.Repeat("A", 43)

	for reason, header := range map[string]map[string]string{
		"csrf_token_missing":  {"Cookie": cookie},
		"csrf_cookie_missing": {"X-Csrf-Token": token},
		"csrf_token_mismatch": {"X-Csrf-Token": token, "Cookie": cookie},
	} {
		seen := watched.serve(t, handler, requestWith(http.MethodPost, "/v1/auth/refresh", header))

		seen.lines.Expect("csrf validation failed", map[string]any{
			"level": "WARN", "reason": reason, "remote_addr": "192.0.2.1", "ip": nil, "route": "/v1/auth/refresh", "method": "POST",
		})

		if len(seen.lines.With("decision")) != 0 {
			t.Errorf("%s has a second line: %s", reason, seen.lines)
		}

		events := seen.span.Events
		if len(events) != 1 || !strings.Contains(fmt.Sprint(events[0].Attributes), reason) || len(events[0].Attributes) != 2 {
			t.Errorf("%s: events = %v", reason, events)
		}

		if seen.attribute("request.decisions.blocked") != int64(1) {
			t.Errorf("%s is not counted: %v", reason, seen.span.Attributes)
		}

		if text := seen.lines.String() + fmt.Sprint(seen.span); strings.Contains(text, token) || strings.Contains(text, "AAAA") {
			t.Errorf("%s: the token is recorded: %s", reason, text)
		}
	}
}

// Hypothesis: the time a content request takes is on no step of its trace, or a
// page that is not there is a failed step.
func TestContentWorkHasASpan(t *testing.T) {
	content := t.TempDir()
	for file, text := range map[string]string{"legal/privacy.md": "# Privacy", "docs/start.md": "# Start"} {
		path := filepath.Join(content, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	application := newSecurityRouteTestApp(t)
	application.LegalService = service.NewLegalService(content)
	application.DocsService = service.NewDocsService(content)

	watched := watch(t)
	handler := routes.SetupRoutes(application)

	for target, want := range map[string]string{
		"/v1/content/legal/privacy": "load legal pages",
		"/v1/content/legal/none":    "load legal pages",
		"/v1/content/docs":          "", // Rendered once, at start-up.
	} {
		seen := watched.serve(t, handler, requestWith(http.MethodGet, target, nil))
		if got := strings.Join(seen.children, ","); got != want {
			t.Errorf("%s has the steps %q, want %q", target, got, want)
		}

		if want := map[bool]int{true: http.StatusNotFound, false: http.StatusOK}[strings.HasSuffix(target, "/none")]; seen.response.Code != want {
			t.Errorf("%s = %d, want %d", target, seen.response.Code, want)
		}
	}
}

// Hypothesis: the guide's order of the checks is not the one requests meet. Each
// request below fails its own check and every later one that can be combined with
// it, so its code names the first of them.
func TestTheGuidesOrderOfChecksIsTheRealOne(t *testing.T) {
	const refusedColumn = 2

	positions := map[string][]int{}

	for at, row := range guidetest.Tables(t, "../..", []string{"docs/guides/investigating.md"}, "checks") {
		for _, code := range row.Words(refusedColumn) {
			positions[code] = append(positions[code], at)
		}
	}

	fixture := newAuthenticatedSecurityRouteFixture(t)
	setRouteUserPassword(t, fixture, "right-password")

	const route = "/v1/auth/recent/password"

	// Too many wrong passwords, so the limit would refuse the next one.
	for range 5 {
		fixture.serve(fixture.authenticatedJSONRequest(http.MethodPost, route, `{"password":"wrong-password"}`))
	}

	foreign := requestWith(http.MethodPost, route, map[string]string{"Origin": "https://evil.example", "Authorization": "Bearer x"})
	withKey := requestWith(http.MethodPost, route, map[string]string{"Authorization": "Bearer x"})
	unknownWithoutToken := requestWith(http.MethodPost, "/v1/nope", nil)
	unknown := fixture.authenticatedJSONRequest(http.MethodPost, "/v1/nope", "")

	signedOut := fixture.authenticatedJSONRequest(http.MethodPost, route, "{")
	token := signedOut.Header.Get("X-Csrf-Token")
	signedOut.Header.Set("Cookie", fixture.authCookies.CSRFCookieName()+"="+token)

	limited := fixture.authenticatedJSONRequest(http.MethodPost, route, "{")
	unreadable := fixture.authenticatedJSONRequest(http.MethodPost, "/v1/notifications", "{")

	watched := watch(t)
	last := -1

	for _, step := range []struct {
		name    string
		request *http.Request
		code    string
	}{
		{"foreign origin", foreign, "cors_origin_not_allowed"},
		{"key on a route without keys", withKey, "api_key_not_allowed"},
		{"no CSRF token, unknown path", unknownWithoutToken, "invalid_csrf_token"},
		{"unknown path", unknown, "unknown_path"},
		{"signed out, over the limit", signedOut, "unauthorized"},
		{"over the limit, unreadable body", limited, "rate_limited"},
		{"unreadable body", unreadable, "bad_request"},
	} {
		seen := watched.serve(t, fixture.handler, step.request)
		if seen.line["problem_code"] != step.code {
			t.Errorf("%s: problem_code = %v, want %q", step.name, seen.line["problem_code"], step.code)
		}

		// Two checks refuse with rate_limited.
		next := slices.IndexFunc(positions[step.code], func(at int) bool { return at > last })
		if next < 0 {
			t.Errorf("the guide has %q in the rows %v of the checks, counted from 0, and it comes after row %d", step.code, positions[step.code], last)

			continue
		}

		last = positions[step.code][next]
	}
}
