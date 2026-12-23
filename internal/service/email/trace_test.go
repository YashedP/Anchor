//nolint:testpackage,paralleltest // Points the private client at a local server; replaces the process-wide logger.
package email

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Hypothesis: an e-mail cannot be followed into Resend because its id is thrown
// away, or its address, code or text gets onto the trace.
func TestSentEmailIsNamedByKindAndID(t *testing.T) {
	const address, code = "someone@example.com", "MARK-CODE"

	spans := tracetest.NewInMemoryExporter()

	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	refuse := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if refuse {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"bad address `+address+`"}`)

			return
		}

		_, _ = io.WriteString(w, `{"id":"resend-1"}`)
	}))
	defer server.Close()

	service := NewEmailService("key", "from@example.com", "audience-1", "Acme")

	base, err := url.Parse(server.URL + "/")
	if err != nil {
		t.Fatal(err)
	}

	service.client.BaseURL = base

	lines := logtest.Capture(t)
	ctx, root := telemetry.Tracer().Start(t.Context(), "root")

	if err := service.SendSignInCodeEmail(ctx, address, code, time.Minute); err != nil {
		t.Errorf("SendSignInCodeEmail() error = %v", err)
	}

	if err := service.SendOAuthIdentityConnectedEmail(ctx, address, "github", address, "Ada"); err != nil {
		t.Errorf("SendOAuthIdentityConnectedEmail() error = %v", err)
	}

	if err := service.SubscribeNewsletter(ctx, address); err != nil {
		t.Errorf("SubscribeNewsletter() error = %v", err)
	}

	refuse = true

	if err := service.SendAccountDeletedEmail(ctx, address, "Ada"); err == nil {
		t.Error("a refused e-mail was reported as sent")
	}

	root.End()

	sent := lines.With("email sent")
	if len(sent) != 2 || sent[0]["type"] != "sign_in_code" || sent[0]["message_id"] != "resend-1" || sent[0]["to"] != address ||
		sent[1]["provider"] != "github" {
		t.Errorf("lines = %v", sent)
	}

	lines.Expect("newsletter subscription successful", map[string]any{"contact_id": "resend-1", "email": address})

	var kinds []string

	for _, span := range spans.GetSpans() {
		text := fmt.Sprint(span.Name, span.Attributes, span.Events, span.Status)
		if strings.Contains(text, "someone") || strings.Contains(text, code) {
			t.Errorf("a span holds the address or the code: %s", text)
		}

		for _, kv := range span.Attributes {
			if kv.Key == "email.type" {
				kinds = append(kinds, kv.Value.AsString())

				if failed := span.Status.Code == codes.Error; failed != (len(kinds) == 4) || !failed && !strings.Contains(text, "resend-1") {
					t.Errorf("span = %s", text)
				}
			}
		}
	}

	if fmt.Sprint(kinds) != "[sign_in_code oauth_identity_connected newsletter_contact account_deleted]" {
		t.Errorf("kinds = %v", kinds)
	}
}
