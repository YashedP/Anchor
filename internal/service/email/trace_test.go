//nolint:testpackage,paralleltest // Points the private client at a local server; replaces the process-wide logger.
package email

import (
	"context"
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

	"github.com/YashedP/Anchor/internal/logger/logtest"
	"github.com/YashedP/Anchor/internal/telemetry"
	"github.com/YashedP/Anchor/internal/telemetry/telemetrytest"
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

	service := NewEmailService("key", "from@example.com", "Acme")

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

	var kinds []string

	for _, span := range spans.GetSpans() {
		text := fmt.Sprint(span.Name, span.Attributes, span.Events, span.Status)
		if strings.Contains(text, "someone") || strings.Contains(text, code) {
			t.Errorf("a span holds the address or the code: %s", text)
		}

		for _, kv := range span.Attributes {
			if kv.Key == "email.type" {
				kinds = append(kinds, kv.Value.AsString())

				if failed := span.Status.Code == codes.Error; failed != (len(kinds) == 3) || !failed && !strings.Contains(text, "resend-1") {
					t.Errorf("span = %s", text)
				}
			}
		}
	}

	if fmt.Sprint(kinds) != "[sign_in_code oauth_identity_connected account_deleted]" {
		t.Errorf("kinds = %v", kinds)
	}
}

// Hypothesis: Resend receives Anchor's trace ids, because its client was given
// the transport for our own services.
func TestResendReceivesNoTraceHeader(t *testing.T) {
	requests := telemetrytest.SentUntraced(t, func(ctx context.Context, record func(*http.Request)) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			record(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"resend-1"}`)
		}))
		defer server.Close()

		base, err := url.Parse(server.URL + "/")
		if err != nil {
			t.Fatal(err)
		}

		service := NewEmailService("key", "from@example.com", "Acme")
		service.client.BaseURL = base

		if err := service.SendSignInCodeEmail(ctx, "someone@example.com", "MARK-CODE", time.Minute); err != nil {
			t.Errorf("SendSignInCodeEmail() error = %v", err)
		}
	})

	if len(requests) != 1 || requests[0].Path != "/emails" {
		t.Errorf("requests = %+v, want one e-mail", requests)
	}
}
