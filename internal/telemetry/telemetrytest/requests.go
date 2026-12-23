// Package telemetrytest checks what tracing does to the requests a client sends.
// Only tests import it.
package telemetrytest

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// Request is what a server received.
type Request struct {
	Method, Host, Path string
	Header             http.Header
}

// SentUntraced fails the test unless send's requests reach their server with the
// same headers whether tracing is on or off, so another party learns nothing of
// Anchor's traces. It returns what was received with tracing on.
//
// It runs send twice, the second time in a sampled span with every W3C
// propagator installed. send must make its client itself, because a transport
// may take the propagator when it is made, and call record for each request its
// local server receives. The test cannot be parallel.
func SentUntraced(t *testing.T, send func(ctx context.Context, record func(*http.Request))) []Request {
	t.Helper()

	plain := received(t.Context(), send)

	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
	propagator := otel.GetTextMapPropagator()

	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	defer func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetTextMapPropagator(propagator)
	}()

	member, err := baggage.NewMember("user", "someone")
	if err != nil {
		t.Fatalf("NewMember() error = %v", err)
	}

	bag, err := baggage.New(member)
	if err != nil {
		t.Fatalf("baggage.New() error = %v", err)
	}

	ctx, root := provider.Tracer("telemetrytest").Start(baggage.ContextWithBaggage(t.Context(), bag), "root")
	defer root.End()

	traced := received(ctx, send)

	if len(plain) == 0 || len(traced) != len(plain) {
		t.Fatalf("%d requests with tracing on and %d with it off, want the same number and at least one", len(traced), len(plain))
	}

	for i, request := range traced {
		for _, name := range []string{"Traceparent", "Tracestate", "Baggage"} {
			if value := request.Header.Get(name); value != "" {
				t.Errorf("%s %s%s received %s: %s", request.Method, request.Host, request.Path, name, value)
			}
		}

		if request.Method != plain[i].Method || request.Path != plain[i].Path || !reflect.DeepEqual(request.Header, plain[i].Header) {
			t.Errorf("request %d with tracing on = %+v, want what is sent with it off, %+v", i, request, plain[i])
		}
	}

	return traced
}

func received(ctx context.Context, send func(ctx context.Context, record func(*http.Request))) []Request {
	var (
		mu       sync.Mutex
		requests []Request
	)

	send(ctx, func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		requests = append(requests, Request{Method: r.Method, Host: r.Host, Path: r.URL.Path, Header: r.Header.Clone()})
	})

	mu.Lock()
	defer mu.Unlock()

	return requests
}
