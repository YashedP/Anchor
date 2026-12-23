//nolint:paralleltest // These tests replace the process-wide tracer provider and logger.
package routes_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/service"
)

// requestTrace is what one request left behind.
type requestTrace struct {
	response *httptest.ResponseRecorder
	line     map[string]any
	span     map[string]any
	// all is every span's name, attributes, events and status, as text.
	all string
}

type requestTracer struct {
	*authenticatedSecurityRouteFixture

	t     *testing.T
	spans *tracetest.InMemoryExporter
	lines *logtest.Lines
}

func newRequestTracer(t *testing.T) *requestTracer {
	t.Helper()

	tracer := &requestTracer{
		authenticatedSecurityRouteFixture: newAuthenticatedSecurityRouteFixture(t), t: t,
		spans: tracetest.NewInMemoryExporter(), lines: logtest.Capture(t),
	}

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(tracer.spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	return tracer
}

func (r *requestTracer) serve(request *http.Request) requestTrace {
	r.t.Helper()
	r.spans.Reset()

	before := len(r.lines.With("http request"))
	result := requestTrace{response: httptest.NewRecorder(), span: map[string]any{}}
	r.handler.ServeHTTP(result.response, request)

	if lines := r.lines.With("http request"); len(lines) == before+1 {
		result.line = lines[before]
	} else {
		r.t.Fatalf("%d request lines, want one more than %d", len(lines), before)
	}

	var text strings.Builder

	for _, span := range r.spans.GetSpans() {
		_, _ = fmt.Fprintln(&text, span.Name, span.Status, span.Events)

		for _, attr := range span.Attributes {
			_, _ = fmt.Fprintln(&text, attr.Key, attr.Value.String())

			if span.SpanContext.SpanID().String() == result.line["span_id"] {
				result.span[string(attr.Key)] = attr.Value.AsInterface()
			}
		}
	}

	result.all = text.String()

	return result
}

func (r *requestTracer) exec(query string, args ...any) {
	r.t.Helper()

	if _, err := r.database.ExecContext(context.Background(), query, args...); err != nil {
		r.t.Fatalf("exec %q: %v", query, err)
	}
}

// addDelivery stores an accepted Emergency delivery whose callback credential is
// publicID, and returns its notification's id.
func (r *requestTracer) addDelivery(id, publicID string) string {
	r.t.Helper()

	urgency := model.UrgencyEmergency

	notification, _, err := r.anchor.CreateDirectNotification(context.Background(), r.userID, service.DirectNotificationInput{
		IdempotencyKey: id, Title: "title", Message: "message", InitialUrgency: &urgency,
	})
	if err != nil {
		r.t.Fatalf("CreateDirectNotification() error = %v", err)
	}

	hash := sha256.Sum256([]byte(publicID))
	r.exec(`INSERT INTO notification_deliveries (id,public_id,notification_id,user_id,integration_id,cycle,provider,
		provider_options,provider_state,state,next_attempt_at,callback_credential_hash,created_at,updated_at)
		SELECT $1,$2,$3,$4,id,1,'pushover','{"version":1,"priority":2}','{"version":1}','accepted',created_at,$5,created_at,created_at
		FROM delivery_integrations`, id, publicID, notification.ID, r.userID, hex.EncodeToString(hash[:]))

	return notification.ID
}

// Hypothesis: the id in a receipt callback's path, which is all a caller needs to
// use the callback, reaches a log line or a span: when it is served, refused, or
// never reaches its handler; or when it is somewhere in an address nobody serves.
func TestCallbackCredentialIsRecordedNowhere(t *testing.T) {
	const marker = "CALLBACK-MARKER-51d0"

	tracer := newRequestTracer(t)
	tracer.connectPushover(t)

	notificationID := tracer.addDelivery("delivery-1", marker)
	path := "/webhooks/pushover/receipts/"

	for name, test := range map[string]struct {
		method, target string
		status         int
		reason         any
	}{
		"served":        {http.MethodPost, path + marker, http.StatusNoContent, nil},
		"unknown":       {http.MethodPost, path + marker + "-other", http.StatusNotFound, "unknown"},
		"wrong method":  {http.MethodGet, path + marker, http.StatusMethodNotAllowed, nil},
		"longer path":   {http.MethodPost, path + marker + "/more", http.StatusNotFound, nil},
		"encoded":       {http.MethodPost, path + "%43ALLBACK-MARKER-51d0", http.StatusNoContent, nil},
		"double slash":  {http.MethodPost, "/webhooks/pushover//receipts/" + marker, http.StatusTemporaryRedirect, nil},
		"options probe": {http.MethodOptions, path + marker, http.StatusMethodNotAllowed, nil},
		"put":           {http.MethodPut, path + marker, http.StatusMethodNotAllowed, nil},
		// The id where no route has one.
		"first segment":  {http.MethodGet, "/" + marker + "/receipts", http.StatusNotFound, nil},
		"whole address":  {http.MethodGet, "/" + marker, http.StatusNotFound, nil},
		"no such hook":   {http.MethodPost, "/webhooks/" + marker, http.StatusNotFound, nil},
		"no provider":    {http.MethodPost, "/webhooks/" + marker + "/receipts/" + marker, http.StatusNotFound, nil},
		"misspelled":     {http.MethodPost, "/webhooks/pushover/reciepts/" + marker, http.StatusNotFound, nil},
		"refused before": {http.MethodPost, "/" + marker, http.StatusForbidden, nil},
	} {
		t.Run(name, func(t *testing.T) {
			tracer.t = t
			result := tracer.serve(httptest.NewRequestWithContext(context.Background(), test.method, test.target, nil))

			if result.response.Code != test.status {
				t.Errorf("status = %d, want %d", result.response.Code, test.status)
			}

			if strings.Contains(result.all, "MARKER") {
				t.Errorf("a span holds the credential:\n%s", result.all)
			}

			if strings.Contains(tracer.lines.String(), "MARKER") {
				t.Errorf("a line holds the credential:\n%s", tracer.lines)
			}

			if result.span["anchor.callback.refused_reason"] != test.reason {
				t.Errorf("refused_reason = %v, want %v", result.span["anchor.callback.refused_reason"], test.reason)
			}

			if test.status == http.StatusNoContent && (result.span["anchor.delivery_id"] != "delivery-1" ||
				result.span["anchor.notification_id"] != notificationID || result.line["route"] != path+"{delivery_public_id}") {
				t.Errorf("span = %v, line = %v", result.span, result.line)
			}
		})
	}
}

// Hypothesis: a callback whose pass fails has two error lines for the one
// failure, or its answer changed when the second went.
func TestFailedCallbackHasOneErrorLine(t *testing.T) {
	tracer := newRequestTracer(t)
	tracer.connectPushover(t)
	tracer.addDelivery("good", "public-good")
	tracer.addDelivery("bad", "public-bad")
	tracer.exec(`UPDATE notification_deliveries SET state='canceled', provider_receipt='r',
		provider_options='{"version":1,"priority":"x"}' WHERE id='bad'`)

	result := tracer.serve(httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/pushover/receipts/public-good", nil))

	unexpected := httptest.NewRecorder()
	api.WriteError(unexpected, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil), http.ErrNotSupported)

	if result.response.Code != http.StatusInternalServerError || result.response.Body.String() != unexpected.Body.String() ||
		result.response.Header().Get("Content-Type") != unexpected.Header().Get("Content-Type") {
		t.Errorf("answered %d %s, want what any unexpected error is answered with", result.response.Code, result.response.Body)
	}

	if result.line["problem_code"] != "internal_error" {
		t.Errorf("line = %v", result.line)
	}

	tracer.lines.Expect("Anchor worker iteration failed", map[string]any{
		"level": "ERROR", "worker": "receipt_reconciler", "request_id": nil,
	})

	if lines := tracer.lines.With("unhandled api error"); len(lines) != 1 { // The one made above.
		t.Errorf("%d unhandled api error lines, want none for the callback", len(lines)-1)
	}
}

// Hypothesis: a request one of Anchor's own limiters refused does not say which.
func TestAnchorLimiterIsNamed(t *testing.T) {
	tracer := newRequestTracer(t)

	for range 31 {
		result := tracer.serve(httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhooks/pushover/receipts/nobody", nil))
		if result.response.Code == http.StatusTooManyRequests {
			if result.line["limiter"] != "receipt_callback" || result.span["rate_limit.limiter"] != "receipt_callback" {
				t.Errorf("line = %v", result.line)
			}

			return
		}
	}

	t.Fatal("the callback limiter never refused")
}

// Hypothesis: a service that says it sent a notification cannot be answered: its
// replay, its conflict or its refusal names no notification and no reason.
func TestNotificationRequestsNameTheirNotification(t *testing.T) {
	const title, message = "MARK-TITLE", "MARK-MESSAGE"

	tracer := newRequestTracer(t)
	body := func(text string) string {
		return `{"idempotency_key":"one","title":"` + title + `","message":"` + text + `","response_requirement":"complete"}`
	}
	post := func(path, content string) requestTrace {
		return tracer.serve(tracer.authenticatedJSONRequest(http.MethodPost, path, content))
	}

	refused := post("/v1/notifications", body(message))
	if refused.line["problem_code"] != "delivery_integration_required" || refused.span["problem.code"] != "delivery_integration_required" {
		t.Errorf("refused: line %v", refused.line)
	}

	tracer.connectPushover(t)

	created := post("/v1/notifications", body(message))

	var notification struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.response.Body.Bytes(), &notification); err != nil || notification.ID == "" {
		t.Fatalf("created %d %s", created.response.Code, created.response.Body)
	}

	tracer.lines.Expect("Anchor notification created", map[string]any{
		"level": "INFO", "notification_id": notification.ID, "user_id": tracer.userID, "origin": "api", "state": "queued", "rule_id": nil,
	})

	action := "/v1/notifications/" + notification.ID
	for name, test := range map[string]struct {
		result requestTrace
		status int
		span   map[string]any
	}{
		"created":  {created, 201, map[string]any{"anchor.notification.state": "queued", "anchor.notification.replay": nil, "anchor.origin": "api"}},
		"replayed": {post("/v1/notifications", body(message)), 200, map[string]any{"anchor.notification.replay": true}},
		"conflict": {post("/v1/notifications", body("other")), 409, map[string]any{"problem.code": "idempotency_conflict", "anchor.notification.replay": nil}},
		"wrong action": {post(action+"/snooze", `{"snoozed_until":"2020-01-01T00:00:00Z"}`), 422, map[string]any{
			"anchor.action": "snooze", "problem.code": "invalid_snooze_time",
		}},
		"completed": {post(action+"/complete", ""), 200, map[string]any{"anchor.action": "complete", "anchor.notification.state": "completed"}},
	} {
		if test.result.response.Code != test.status {
			t.Errorf("%s: status = %d, want %d", name, test.result.response.Code, test.status)
		}

		test.span["anchor.notification_id"], test.span["user.id"] = notification.ID, tracer.userID
		for key, want := range test.span {
			if got := test.result.span[key]; got != want {
				t.Errorf("%s: %s = %v, want %v", name, key, got, want)
			}
		}

		if strings.Contains(test.result.all, "MARK-") {
			t.Errorf("%s: a span holds the notification's text", name)
		}
	}

	if strings.Contains(tracer.lines.String(), "MARK-") {
		t.Error("a line holds the notification's text")
	}
}

// Hypothesis: a refused response link does not say why, or the caller can now
// tell one reason from another.
func TestRefusedResponseLinkSaysWhyOnlyToUs(t *testing.T) {
	const token = "MARK-RESPONSE-TOKEN"

	tracer := newRequestTracer(t)
	tracer.connectPushover(t)

	notification, _, err := tracer.anchor.CreateDirectNotification(context.Background(), tracer.userID, service.DirectNotificationInput{
		IdempotencyKey: "link", Title: "title", Message: "message",
	})
	if err != nil {
		t.Fatalf("CreateDirectNotification() error = %v", err)
	}

	hash := sha256.Sum256([]byte(token))
	tracer.exec(`INSERT INTO notification_response_tokens (id,notification_id,user_id,token_hash,created_at,expires_at)
		VALUES ('token-1',$1,$2,$3,'2020-01-01T00:00:00Z','2020-01-02T00:00:00Z')`, notification.ID, tracer.userID, hex.EncodeToString(hash[:]))

	ask := func(publicID, given string) requestTrace {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/notification-responses/"+publicID, nil)
		if given != "" {
			request.Header.Set("X-Anchor-Response-Token", given)
		}

		return tracer.serve(request)
	}

	invalid := ask("nobody", token).response.Body.String()

	for name, test := range map[string]struct {
		publicID, token, reason string
		id                      any
	}{
		"missing":              {notification.PublicID, "", "missing", nil},
		"unknown notification": {"nobody", token, "unknown_notification", nil},
		"unknown token":        {notification.PublicID, "guess", "unknown_token", notification.ID},
		"expired":              {notification.PublicID, token, "link_expired", notification.ID},
	} {
		result := ask(test.publicID, test.token)
		if result.span["anchor.response_link.refused_reason"] != test.reason || result.span["anchor.notification_id"] != test.id {
			t.Errorf("%s: span = %v", name, result.span)
		}

		if name != "expired" && result.response.Body.String() != invalid {
			t.Errorf("%s: the caller is told %s", name, result.response.Body)
		}
	}

	if strings.Contains(tracer.lines.String(), token) {
		t.Error("a line holds the response token")
	}
}

// Hypothesis: another service's calls stop at a refused key and nothing says
// why, or the answer now tells a stranger which keys exist.
func TestRefusedKeySaysWhyOnlyToUs(t *testing.T) {
	tracer := newRequestTracer(t)

	newKey := func(name string) (id, secret string) {
		created, err := tracer.apiKeys.Create(context.Background(), service.APIKeyCreateInput{
			UserID: tracer.userID, Name: name, Actions: []string{string(model.APIActionNotificationsCreate)},
		})
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		return created.APIKey.ID, created.Secret
	}
	call := func(authorization string) requestTrace {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/notifications", strings.NewReader("{}"))
		request.Header.Set("Authorization", authorization)

		return tracer.serve(request)
	}

	revokedID, revoked := newKey("revoked")
	if err := tracer.apiKeys.Revoke(context.Background(), tracer.userID, revokedID, ""); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	expiredID, expired := newKey("expired")
	tracer.exec("UPDATE api_keys SET expires_at='2020-01-01T00:00:00Z' WHERE id=$1", expiredID)

	suspendedID, suspended := newKey("suspended")
	tracer.exec("UPDATE api_keys SET status='suspended' WHERE id=$1", suspendedID)

	goneID, gone := newKey("gone")
	tracer.exec("DELETE FROM api_keys WHERE id=$1", goneID)

	answers := make([]string, 0, 5)

	for _, test := range []struct{ key, reason string }{
		{revoked, "revoked"}, {expired, "expired"}, {suspended, "suspended"}, {gone, "invalid"}, {"not-a-key", "malformed"},
	} {
		result := call("Bearer " + test.key)
		if result.response.Code != http.StatusUnauthorized || result.span["api_key.refused_reason"] != test.reason ||
			result.line["problem_code"] != "invalid_token" {
			t.Errorf("%s: status %d, span %v", test.reason, result.response.Code, result.span)
		}

		answers = append(answers, fmt.Sprint(result.response.Result().Header["Www-Authenticate"], result.response.Body))

		if parts := strings.Split(test.key, "_"); len(parts) == 4 {
			if result.span["api_key.key_id"] != parts[1] {
				t.Errorf("%s: key_id = %v, want the public part", test.reason, result.span["api_key.key_id"])
			}

			if strings.Contains(result.all+tracer.lines.String(), parts[2]) {
				t.Errorf("%s: the key's secret was recorded", test.reason)
			}
		}
	}

	for _, answer := range answers {
		if answer != answers[0] {
			t.Errorf("answers differ: %q and %q", answer, answers[0])
		}
	}

	if malformed := call("Bearer a b"); malformed.span["api_key.refused_reason"] != "malformed_header" {
		t.Errorf("malformed header: span %v", malformed.span)
	}

	lines := tracer.lines.With("api key refused")
	if len(lines) != 6 || lines[0]["level"] != "WARN" || lines[0]["reason"] != "revoked" || lines[0]["route"] != "/v1/notifications" {
		t.Errorf("lines = %v", lines)
	}
}
