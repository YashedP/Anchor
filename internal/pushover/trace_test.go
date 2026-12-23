package pushover

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/YashedP/Anchor/internal/telemetry"
)

const (
	markerToken   = "MARK-APP"
	markerUser    = "MARK-USER-KEY"
	markerReceipt = "MARK-RECEIPT"
	markerText    = "MARK-TEXT"
)

// traceCalls records spans until the test ends. It replaces the process-wide
// provider and propagator, so the test cannot run in parallel.
func traceCalls(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()

	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})

	return spans
}

func everyCall(ctx context.Context, client *Client) []error {
	_, sendErr := client.Send(ctx, SendRequest{
		Token: markerToken, User: markerUser, Title: markerText, Message: markerText, Priority: 2, Retry: 60, Expire: 1800,
		URL: "https://app.example/respond/x#token=" + markerText, URLTitle: "Respond", Sound: "persistent",
		CallbackURL: "https://api.example/webhooks/pushover/receipts/" + markerText,
	})
	_, receiptErr := client.Receipt(ctx, markerToken, markerReceipt)

	return []error{sendErr, receiptErr, client.Cancel(ctx, markerToken, markerReceipt)}
}

// rawPushover answers one request on each connection and returns the exact bytes
// of every request it was sent.
func rawPushover(ctx context.Context, t *testing.T) (string, func() [][]byte) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan []byte, 10)
	go func() {
		defer close(received)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			var raw bytes.Buffer
			request, err := http.ReadRequest(bufio.NewReader(io.TeeReader(connection, &raw)))
			if err == nil {
				_, _ = io.Copy(io.Discard, request.Body)
			}
			const body = `{"status":1,"request":"r","receipt":"rc"}`
			_, _ = fmt.Fprintf(connection, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
			_ = connection.Close()
			received <- raw.Bytes()
		}
	}()

	return "http://" + listener.Addr().String(), func() [][]byte {
		_ = listener.Close()
		var all [][]byte
		for raw := range received {
			all = append(all, raw)
		}

		return all
	}
}

// Hypothesis: tracing changes what Pushover is sent, such as a trace header.
func TestTracingChangesNoByteSentToPushover(t *testing.T) {
	send := func(ctx context.Context) [][]byte {
		address, stop := rawPushover(ctx, t)
		// The production client: no transport of its own.
		for _, err := range everyCall(ctx, NewClient(address, nil)) {
			if err != nil {
				t.Errorf("call error = %v", err)
			}
		}

		sent := stop()
		for i := range sent {
			sent[i] = bytes.ReplaceAll(sent[i], []byte(strings.TrimPrefix(address, "http://")), []byte("HOST"))
		}

		return sent
	}

	untraced := send(context.Background())

	spans := traceCalls(t)
	ctx, root := telemetry.Tracer().Start(context.Background(), "root")
	traced := send(ctx)
	root.End()

	if len(spans.GetSpans()) != 4 {
		t.Fatalf("%d spans, want the root and three calls", len(spans.GetSpans()))
	}
	if len(untraced) != 3 || len(traced) != 3 {
		t.Fatalf("%d and %d requests, want 3 and 3", len(untraced), len(traced))
	}
	for i := range traced {
		if !bytes.Equal(traced[i], untraced[i]) {
			t.Errorf("request %d changed:\n%s\nwas\n%s", i, traced[i], untraced[i])
		}
		if bytes.Contains(bytes.ToLower(traced[i]), []byte("traceparent")) {
			t.Errorf("request %d carries a trace header", i)
		}
	}
}

// Hypothesis: a call's span holds the token of its query, the receipt of its
// path, or a word of the message; or it does not say how the call went.
func TestCallSpansHoldNoSecret(t *testing.T) {
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()

	for name, test := range map[string]struct {
		status  int
		body    string
		closed  bool
		failed  bool
		kind    string
		wantErr error
	}{
		"answered":   {200, `{"status":1,"request":"request-1","receipt":"` + markerReceipt + `"}`, false, false, "", nil},
		"refused":    {400, `{"status":0,"errors":["user ` + markerUser + ` is invalid"]}`, false, true, "", nil},
		"broken":     {503, `{}`, false, true, "", ErrTemporary},
		"unreadable": {200, `<html>` + markerText, false, true, "*json.SyntaxError", nil},
		"no answer":  {0, "", true, true, "connection_refused", ErrTemporary},
	} {
		t.Run(name, func(t *testing.T) {
			spans := traceCalls(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			address := server.URL
			if test.closed {
				address = refused.URL
			}

			errs := everyCall(context.Background(), NewClient(address, nil))
			for _, err := range errs {
				if test.wantErr != nil && !errors.Is(err, test.wantErr) {
					t.Errorf("error = %v, want %v", err, test.wantErr)
				}
				if err != nil && strings.Contains(err.Error(), "MARK-") {
					t.Errorf("the error quotes a secret: %v", err)
				}
				if test.closed && FailureKind(err) != test.kind {
					t.Errorf("FailureKind() = %q, want %q", FailureKind(err), test.kind)
				}
				if _, known := HTTPStatus(err); test.closed && known {
					t.Error("a call with no answer reports an HTTP status, which would be stored with the attempt")
				}
			}

			ended := spans.GetSpans()
			if len(ended) != 3 || ended[0].Name != "pushover.send" || ended[1].Name != "pushover.receipt" || ended[2].Name != "pushover.cancel" {
				t.Fatalf("spans = %v", ended)
			}
			for _, span := range ended {
				text := fmt.Sprint(span.Name, span.Attributes, span.Events, span.Status)
				if strings.Contains(text, "MARK-") || strings.Contains(text, "/1/") {
					t.Errorf("%s holds a secret or a path: %s", span.Name, text)
				}
				if (span.Status.Code == codes.Error) != test.failed || span.Status.Description != "" {
					t.Errorf("%s status = %v", span.Name, span.Status)
				}
				if test.kind != "" && !strings.Contains(text, test.kind) {
					t.Errorf("%s does not say %q: %s", span.Name, test.kind, text)
				}
			}
		})
	}
}

// Hypothesis: the wait for one of the two slots is counted as Pushover's time.
func TestSlotWaitIsItsOwnSpan(t *testing.T) {
	spans := traceCalls(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()
	client := NewClient(server.URL, nil)
	client.sem <- struct{}{}
	client.sem <- struct{}{}

	const held = 120 * time.Millisecond
	time.AfterFunc(held, func() { <-client.sem })

	ctx, root := telemetry.Tracer().Start(context.Background(), "root")
	if err := client.Cancel(ctx, "token", "receipt"); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	root.End()

	ended := spans.GetSpans()
	if len(ended) != 3 || ended[0].Name != "wait provider_slot" || ended[1].Name != "pushover.cancel" {
		t.Fatalf("spans = %v", ended)
	}
	if waited := ended[0].EndTime.Sub(ended[0].StartTime); waited < 100*time.Millisecond {
		t.Errorf("waited %v, want about %v", waited, held)
	}
	if ended[1].StartTime.Before(ended[0].EndTime) {
		t.Error("the call's span starts before the wait ended")
	}
}
