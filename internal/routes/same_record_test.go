//nolint:paralleltest // Replaces the process-wide tracer provider and logger.
package routes_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
)

// entry is one total of the decisions of a request, without its name.
type entry struct {
	// size is the length of the name with its group's.
	size  int
	count float64
}

// recordShape is what recording a request cost: how much of what sort, and none of
// what it says. A total is the same entry whether it is a kind's or a reason's.
type recordShape struct {
	// notes are the events on the request's span, each as the types of its facts.
	notes [][]string
	// onLine and onSpan are the totals.
	onLine, onSpan []entry
	// lineFields and spanAttributes are the other fields of the request line and the
	// other attributes of the request's span.
	lineFields, spanAttributes []string
}

type shapeRecorder struct {
	handler http.Handler
	spans   *tracetest.InMemoryExporter
	lines   *logtest.Lines
}

func recordShapes(t *testing.T, handler http.Handler) shapeRecorder {
	t.Helper()

	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	return shapeRecorder{handler: handler, spans: spans, lines: logtest.Capture(t)}
}

// serve answers one request through every middleware.
func (r shapeRecorder) serve(t *testing.T, request *http.Request) (*httptest.ResponseRecorder, recordShape) {
	t.Helper()
	r.spans.Reset()

	before := len(r.lines.With("http request"))
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)

	lines := r.lines.With("http request")
	if len(lines) != before+1 {
		t.Fatalf("%d request lines, want one", len(lines)-before)
	}

	ended := r.spans.GetSpans()

	root := slices.IndexFunc(ended, func(span tracetest.SpanStub) bool { return span.SpanKind == trace.SpanKindServer })
	if root < 0 {
		t.Fatal("no span of the request")
	}

	shape := recordShape{}
	shape.addLine(lines[before])
	shape.addSpan(ended[root])

	return response, shape
}

func (s *recordShape) addLine(line map[string]any) {
	for key, value := range line {
		totals, isGroup := value.(map[string]any)
		if !isGroup {
			s.lineFields = append(s.lineFields, key)

			continue
		}

		for name, count := range totals {
			number, _ := count.(float64)
			s.onLine = append(s.onLine, entry{len(key) + len(name), number})
		}
	}

	slices.Sort(s.lineFields)
}

func (s *recordShape) addSpan(span tracetest.SpanStub) {
	for _, found := range span.Attributes {
		key := string(found.Key)
		if strings.HasPrefix(key, "request.decisions") || strings.HasPrefix(key, "request.routine") {
			s.onSpan = append(s.onSpan, entry{len(key), float64(found.Value.AsInt64())})
		} else {
			s.spanAttributes = append(s.spanAttributes, key)
		}
	}

	slices.Sort(s.spanAttributes)

	for _, event := range span.Events {
		s.notes = append(s.notes, factTypes(event.Attributes))
	}
}

func factTypes(attributes []attribute.KeyValue) []string {
	types := make([]string, 0, len(attributes))
	for _, fact := range attributes {
		types = append(types, string(fact.Key)+" "+fact.Value.Type().String())
	}

	return types
}

// Hypothesis: what is recorded about a password-reset request differs with
// whether a code was sent. The request line and the span's totals are written
// after the handler's deliberate delay, so a difference there is in the answer's
// time.
func TestPasswordResetRecordsTheSameForEveryAccount(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	recorder := recordShapes(t, fixture.handler)

	answer := func(address string) recordShape {
		response, shape := recorder.serve(t, fixture.authenticatedJSONRequest(
			http.MethodPost, "/v1/auth/password-reset/email-challenges", `{"email":"`+address+`"}`))
		if response.Code != http.StatusAccepted {
			t.Errorf("%s: status = %d, want 202: %s", address, response.Code, response.Body)
		}

		return shape
	}

	unknown := answer("nobody@example.com")
	if len(unknown.notes) != 1 || len(unknown.onLine) != 1 || len(unknown.onSpan) != 1 || unknown.onLine[0].count != 1 || unknown.onSpan[0].count != 1 {
		t.Errorf("no account: %+v, want one note, counted once on the line and once on the span", unknown)
	}

	withoutPassword := answer("route@example.com")

	setRouteUserPassword(t, fixture, "right-password")

	sent := answer("route@example.com")

	if len(recorder.lines.With("password reset code sent")) != 1 {
		t.Error("no code was sent to the account that has a password")
	}

	fixture.mustExec(t, "UPDATE users SET email = '"+undeliverableAddress+"' WHERE id = 'route-user'")

	undelivered := answer(undeliverableAddress)

	if len(recorder.lines.With("password reset code delivery failed")) != 1 {
		t.Error("the delivery did not fail")
	}

	for name, shape := range map[string]recordShape{"no password": withoutPassword, "sent": sent, "not delivered": undelivered} {
		if !reflect.DeepEqual(shape, unknown) {
			t.Errorf("%s: recorded %+v\nno account: %+v", name, shape, unknown)
		}
	}

	for _, line := range recorder.lines.With("decision") {
		for key, value := range line {
			if text, ok := value.(string); ok && strings.Contains(text, "@") {
				t.Errorf("a decision holds an address in %s: %v", key, line)
			}
		}
	}
}

// Hypothesis: another answer that hides its cause is recorded with more or less
// when the cause is a different one.
func TestAnswersThatHideTheirCauseRecordTheSame(t *testing.T) {
	fixture := newAuthenticatedSecurityRouteFixture(t)
	recorder := recordShapes(t, fixture.handler)
	refused := map[string]func() *http.Request{}

	for name, key := range refusedAPIKeys(t, fixture) {
		refused[name] = func() *http.Request { return bearerRequest(key) }
	}

	post := func(path, body string) func() *http.Request {
		return func() *http.Request { return fixture.authenticatedJSONRequest(http.MethodPost, path, body) }
	}

	setRouteUserPassword(t, fixture, "right-password")

	for route, causes := range map[string]map[string]func() *http.Request{
		"e-mail code": {
			"account":    post("/v1/auth/email-challenges", `{"email":"route@example.com"}`),
			"no account": post("/v1/auth/email-challenges", `{"email":"nobody@example.com"}`),
		},
		"password": {
			"wrong password": post("/v1/auth/password", `{"email":"route@example.com","password":"wrong-password"}`),
			"no account":     post("/v1/auth/password", `{"email":"nobody@example.com","password":"wrong-password"}`),
		},
		"API key": refused,
	} {
		t.Run(route, func(t *testing.T) {
			var (
				first     *recordShape
				firstName string
			)

			for name, request := range causes {
				_, shape := recorder.serve(t, request())
				if first == nil {
					first, firstName = &shape, name
				}

				if !reflect.DeepEqual(shape, *first) {
					t.Errorf("%s: recorded %+v\n%s: %+v", name, shape, firstName, *first)
				}
			}
		})
	}
}
