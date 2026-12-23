//nolint:testpackage,paralleltest // Same-package tests swap in-memory exporters; the transports use the process-wide providers.
package telemetry

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

var errDial = errors.New("cannot reach https://example.com/?key=secret-value")

// useAllPropagators installs every W3C propagator, the worst case for a
// transport that must not add a header.
func useAllPropagators(t *testing.T) {
	t.Helper()

	previous := otel.GetTextMapPropagator()

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })
}

func get(ctx context.Context, t *testing.T, client *http.Client, target string) {
	t.Helper()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext() error = %v", err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}

	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
}

// rawRequests answers every connection with 204 and returns the exact bytes
// received on it, up to the end of the short body.
func rawRequests(t *testing.T) (string, <-chan string) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	received := make(chan string, 1)

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			var request strings.Builder

			buffer := make([]byte, 4096)
			for !strings.HasSuffix(request.String(), "the-body") {
				count, err := conn.Read(buffer)
				if err != nil {
					break
				}

				request.Write(buffer[:count])
			}

			_, _ = io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
			_ = conn.Close()

			received <- request.String()
		}
	}()

	return listener.Addr().String(), received
}

func TestExternalRequestIsByteForByteUnchanged(t *testing.T) {
	sdk := installInMemory(t)
	useAllPropagators(t)

	address, received := rawRequests(t)

	member, err := baggage.NewMember("user", "someone")
	if err != nil {
		t.Fatalf("NewMember() error = %v", err)
	}

	bag, err := baggage.New(member)
	if err != nil {
		t.Fatalf("baggage.New() error = %v", err)
	}

	ctx, parent := Tracer().Start(baggage.ContextWithBaggage(context.Background(), bag), "caller")
	defer parent.End()

	send := func(wrap func(http.RoundTripper) http.RoundTripper) string {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost,
			"http://"+address+"/a%2Fb/c?q=1&token=x", strings.NewReader("the-body"))
		if err != nil {
			t.Fatalf("NewRequestWithContext() error = %v", err)
		}

		request.Header.Set("X-Custom", "value")
		request.Header["x-odd-Case"] = []string{"one", "two"}
		request.Header["User-Agent"] = nil

		response, err := (&http.Client{Transport: wrap(&http.Transport{})}).Do(request)
		if err != nil {
			t.Fatalf("Do() error = %v", err)
		}

		_ = response.Body.Close()

		return <-received
	}

	plain := send(func(base http.RoundTripper) http.RoundTripper { return base })
	external := send(ExternalHTTPTransport)

	if external != plain {
		t.Errorf("external request differs from a plain client's:\n%q\nwant\n%q", external, plain)
	}

	// The same check does catch an added header.
	if own := send(HTTPTransport); own == plain || !strings.Contains(own, "Traceparent: ") {
		t.Errorf("own-service request carries no traceparent: %q", own)
	}

	if spans := sdk.endedSpans(t); len(spans) != 2 {
		t.Errorf("exported %d client spans, want 2", len(spans))
	}
}

func TestExternalHeadersMatchAPlainClient(t *testing.T) {
	installInMemory(t)
	useAllPropagators(t)

	received := make(chan http.Header, 1)

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
	}))
	defer server.Close()

	ctx, parent := Tracer().Start(context.Background(), "caller")
	defer parent.End()

	get(ctx, t, &http.Client{Transport: http.DefaultTransport}, server.URL)

	plain := <-received

	get(ctx, t, &http.Client{Transport: ExternalHTTPTransport(nil)}, server.URL)

	external := <-received
	if len(external) != len(plain) {
		t.Fatalf("headers = %v, want %v", external, plain)
	}

	for name := range plain {
		if external.Get(name) != plain.Get(name) {
			t.Errorf("header %s = %q, want %q", name, external.Get(name), plain.Get(name))
		}
	}
}

func TestExternalPassesOnTheCallersRequest(t *testing.T) {
	installInMemory(t)

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/", nil)

	transport := ExternalHTTPTransport(roundTripFunc(func(got *http.Request) (*http.Response, error) {
		if got != request {
			t.Error("the base transport received a different request")
		}

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))

	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}

	_ = response.Body.Close()
}

// bothTransports runs a check against each mode.
func bothTransports(t *testing.T, check func(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper)) {
	t.Helper()

	for name, wrap := range map[string]func(http.RoundTripper) http.RoundTripper{
		"own services":   HTTPTransport,
		"external sites": ExternalHTTPTransport,
	} {
		t.Run(name, func(t *testing.T) { check(t, wrap) })
	}
}

func TestClientSpanSaysWhereAndHowItWent(t *testing.T) {
	bothTransports(t, func(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) {
		t.Helper()

		sdk := installInMemory(t)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Answer", "secret-value")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "secret-value")
		}))
		defer server.Close()

		target := strings.Replace(server.URL, "http://", "http://user:secret-value@", 1)
		get(context.Background(), t, &http.Client{Transport: wrap(nil)}, target+"/jobs/42?key=secret-value#secret-value")

		spans := sdk.endedSpans(t)
		if len(spans) != 1 {
			t.Fatalf("exported %d spans, want 1", len(spans))
		}

		span := spans[0]
		if span.Name != "GET 127.0.0.1" || span.SpanKind != trace.SpanKindClient || span.Status.Code != codes.Error {
			t.Errorf("span = %q, %v, %v, want a failed client span GET 127.0.0.1", span.Name, span.SpanKind, span.Status)
		}

		for key, want := range map[string]string{
			"http.request.method":       http.MethodGet,
			"http.response.status_code": "404",
			"error.type":                "404",
			"server.address":            "127.0.0.1",
			"url.path":                  "/jobs/42",
			"url.full":                  server.URL + "/jobs/42",
		} {
			if got, _ := spanAttribute(span, key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}

		checkNoSecret(t, span)
	})
}

func checkNoSecret(t *testing.T, span tracetest.SpanStub) {
	t.Helper()

	for _, attr := range span.Attributes {
		if strings.Contains(attr.Value.String(), "secret-value") {
			t.Errorf("span attribute %s holds a secret: %q", attr.Key, attr.Value.String())
		}
	}
}

func TestFailureKeepsOnlyTheErrorType(t *testing.T) {
	bothTransports(t, func(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) {
		t.Helper()

		sdk := installInMemory(t)

		transport := wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errDial
		}))

		request := httptest.NewRequestWithContext(context.Background(), "BREW", "https://Example.com/pot", nil)

		response, err := transport.RoundTrip(request)
		if response != nil {
			_ = response.Body.Close()
		}

		if !errors.Is(err, errDial) {
			t.Fatalf("RoundTrip() error = %v, want the base's own", err)
		}

		spans := sdk.endedSpans(t)
		if len(spans) != 1 {
			t.Fatalf("exported %d spans, want 1", len(spans))
		}

		span := spans[0]
		if span.Name != "HTTP example.com" || span.Status.Code != codes.Error || span.Status.Description != "" || len(span.Events) != 0 {
			t.Errorf("span = %q, %+v, %v, want an error with no text", span.Name, span.Status, span.Events)
		}

		if kind, ok := spanAttribute(span, "error.type"); !ok || kind == "" {
			t.Error("span has no error.type")
		}

		checkNoSecret(t, span)
	})
}

func TestWrappedTransportReusesConnections(t *testing.T) {
	bothTransports(t, func(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) {
		t.Helper()

		installInMemory(t)

		var opened, closed atomic.Int64

		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "hello")
		}))
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				opened.Add(1)
			case http.StateClosed:
				closed.Add(1)
			default:
			}
		}

		server.Start()
		defer server.Close()

		base := &http.Transport{}
		client := &http.Client{Transport: wrap(base)}

		for range 5 {
			get(context.Background(), t, client, server.URL)
		}

		if got := opened.Load(); got != 1 {
			t.Errorf("5 requests opened %d connections, want 1", got)
		}

		// http.Client only finds this method if the wrapper has it.
		client.CloseIdleConnections()
		get(context.Background(), t, client, server.URL)

		if got := opened.Load(); got != 2 {
			t.Errorf("%d connections after CloseIdleConnections, want 2", got)
		}

		base.CloseIdleConnections()
	})
}

func TestWrappedClientStillFollowsRedirects(t *testing.T) {
	bothTransports(t, func(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) {
		t.Helper()

		sdk := installInMemory(t)

		mux := http.NewServeMux()
		mux.Handle("/from", http.RedirectHandler("/to", http.StatusFound))
		mux.HandleFunc("/to", func(http.ResponseWriter, *http.Request) {})

		server := httptest.NewServer(mux)
		defer server.Close()

		get(context.Background(), t, &http.Client{Transport: wrap(nil)}, server.URL+"/from")

		if got := len(sdk.endedSpans(t)); got != 2 {
			t.Errorf("exported %d spans for a redirect, want one per request", got)
		}
	})
}

func TestExternalKeepsAnUpgradedBodyWritable(t *testing.T) {
	sdk := installInMemory(t)

	local, remote := net.Pipe()
	defer func() { _ = remote.Close() }()

	transport := ExternalHTTPTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusSwitchingProtocols, Body: local}, nil
	}))

	response, err := transport.RoundTrip(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/", nil))
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}

	if _, ok := response.Body.(io.ReadWriteCloser); !ok {
		t.Errorf("body %T is no longer writable", response.Body)
	}

	if got := len(sdk.endedSpans(t)); got != 0 {
		t.Errorf("%d spans ended before the body was closed", got)
	}

	_ = response.Body.Close()

	if got := len(sdk.endedSpans(t)); got != 1 {
		t.Errorf("exported %d spans after the body was closed, want 1", got)
	}
}
