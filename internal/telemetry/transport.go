package telemetry

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	urlPathKey = attribute.Key("url.path")
	// maxURLAttribute caps a recorded URL or path. Other sites choose their
	// own paths, so their length has no bound.
	maxURLAttribute = 1024
	// maxHostInSpanName is the longest name DNS allows.
	maxHostInSpanName = 253
)

// HTTPTransport wraps the transport of a client that calls our own services.
// Each request gets a client span and sends the W3C traceparent header, so the
// called service continues the trace. Never use it for another party's site:
// it would send them our trace ids. ExternalHTTPTransport is for those.
//
// A nil base means http.DefaultTransport. The span records what
// ExternalHTTPTransport's does, under the same budget (WithClientSpanBudget). A
// call past the budget still sends traceparent, with its parent's id.
func HTTPTransport(base http.RoundTripper) http.RoundTripper {
	base = baseTransport(base)

	return idleClosingTransport{
		RoundTripper: otelhttp.NewTransport(
			spanURLTransport{base: base},
			otelhttp.WithTracerProvider(kindOnlyProvider{budgetProvider{otel.GetTracerProvider()}}),
			otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return clientSpanName(r) }),
		),
		base: base,
	}
}

// ExternalHTTPTransport wraps the transport of a client that calls another
// party's site. Each request gets a client span, and the request goes to base
// untouched: no traceparent, baggage or other header is added, and base
// receives the caller's own *http.Request, not a copy.
//
// The span is named "GET host" and records method, host, path, status code
// and error type, never the query string, headers, cookies, bodies or error
// text. It ends when the response body is read to its end or closed. No metric
// is recorded, because the hosts are not a fixed list.
//
// The path is recorded, so do not wrap a client whose URLs carry a credential
// or a personal identifier in the path, as chat webhook URLs do: record those
// calls with StartClientCall. A nil base means http.DefaultTransport.
func ExternalHTTPTransport(base http.RoundTripper) http.RoundTripper {
	base = baseTransport(base)

	return idleClosingTransport{RoundTripper: externalTransport{base: base}, base: base}
}

// SetStatus leaves the description out: otelhttp puts the error's text there.
// It names the kind itself, in error.type.
func (s kindOnlySpan) SetStatus(code codes.Code, _ string) {
	s.Span.SetStatus(code, "")
}

func baseTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		return http.DefaultTransport
	}

	return base
}

// idleClosingTransport keeps http.Client.CloseIdleConnections working through
// a wrapper; the client looks for the method and otherwise does nothing.
type idleClosingTransport struct {
	http.RoundTripper

	base http.RoundTripper
}

func (t idleClosingTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// spanURLTransport runs inside the otelhttp transport and replaces the URL it
// recorded. otelhttp sets url.full after the span has started, too late for
// redactingProcessor, and keeps the query string in it.
type spanURLTransport struct {
	base http.RoundTripper
}

func (t spanURLTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	trace.SpanFromContext(request.Context()).SetAttributes(urlAttributes(request.URL)...)

	return t.base.RoundTrip(request) //nolint:wrapcheck // A transport wrapper returns the base's error unchanged.
}

type externalTransport struct {
	base http.RoundTripper
}

func (t externalTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	_, span := StartClientSpan(request.Context(), clientSpanName(request))
	if !span.IsRecording() {
		span.End()

		return t.base.RoundTrip(request) //nolint:wrapcheck // A transport wrapper returns the base's error unchanged.
	}

	span.SetAttributes(clientRequestAttributes(request)...)

	// The original request, not one carrying the span's context: what is
	// sent cannot differ if nothing is copied or changed.
	response, err := t.base.RoundTrip(request)
	if err != nil {
		recordClientError(span, err)
		span.End()

		return response, err //nolint:wrapcheck // A transport wrapper returns the base's error unchanged.
	}

	if response == nil {
		span.End()

		return nil, nil //nolint:nilnil // The base broke its contract; http.Client reports that itself.
	}

	recordClientStatus(span, response.StatusCode)

	if response.Body == nil || response.Body == http.NoBody {
		span.End()

		return response, nil
	}

	response.Body = newSpanBody(response.Body, span)

	return response, nil
}

func clientRequestAttributes(request *http.Request) []attribute.KeyValue {
	method := semconv.HTTPRequestMethodKey.String(knownMethod(request.Method, "_OTHER"))
	if request.URL == nil {
		return []attribute.KeyValue{method}
	}

	return append(urlAttributes(request.URL), method, semconv.ServerAddress(spanHost(request.URL)))
}

func recordClientStatus(span trace.Span, status int) {
	span.SetAttributes(semconv.HTTPResponseStatusCode(status))

	if status >= http.StatusBadRequest {
		span.SetAttributes(semconv.ErrorTypeKey.Int(status))
		span.SetStatus(codes.Error, "")
	}
}

// recordClientError keeps the error's type only: its text can quote the URL or
// what the site answered.
func recordClientError(span trace.Span, err error) {
	span.SetAttributes(semconv.ErrorType(err))
	span.SetStatus(codes.Error, "")
}

// clientSpanName is the method and host, such as "GET api.stripe.com".
func clientSpanName(request *http.Request) string {
	method := knownMethod(request.Method, "HTTP")
	if request.URL == nil {
		return method
	}

	host := spanHost(request.URL)
	if host == "" {
		return method
	}

	return method + " " + host
}

func spanHost(address *url.URL) string {
	return capText(strings.ToLower(address.Hostname()), maxHostInSpanName)
}

// knownMethod returns the method if HTTP defines it and other if not.
func knownMethod(method, other string) string {
	switch method {
	case "":
		return http.MethodGet // What http.Client sends for an empty method.
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return other
	}
}

// urlAttributes returns url.full without credentials, query string and
// fragment, and url.path.
func urlAttributes(address *url.URL) []attribute.KeyValue {
	if address == nil {
		return nil
	}

	opaque, _, _ := strings.Cut(address.Opaque, "?")
	shown := url.URL{
		Scheme:  address.Scheme,
		Opaque:  opaque,
		Host:    address.Host,
		Path:    address.Path,
		RawPath: address.RawPath,
	}

	return []attribute.KeyValue{
		urlFullKey.String(capText(shown.String(), maxURLAttribute)),
		urlPathKey.String(capText(shown.EscapedPath(), maxURLAttribute)),
	}
}

// capText cuts text to limit bytes and drops invalid UTF-8, which would make
// the exporter refuse the whole batch.
func capText(text string, limit int) string {
	if len(text) > limit {
		text = text[:limit]
	}

	return strings.ToValidUTF8(text, "")
}

// spanBody ends the client span when the response has been read or closed.
type spanBody struct {
	io.ReadCloser

	span trace.Span
}

// spanReadWriteBody keeps the body of a protocol switch writable.
type spanReadWriteBody struct {
	*spanBody
	io.Writer
}

func newSpanBody(body io.ReadCloser, span trace.Span) io.ReadCloser {
	wrapped := &spanBody{ReadCloser: body, span: span}
	if writer, ok := body.(io.Writer); ok {
		return spanReadWriteBody{spanBody: wrapped, Writer: writer}
	}

	return wrapped
}

func (b *spanBody) Read(buffer []byte) (int, error) {
	count, err := b.ReadCloser.Read(buffer)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			recordClientError(b.span, err)
		}

		b.span.End() // Ending twice is harmless; the first time counts.
	}

	return count, err //nolint:wrapcheck // A reader must return io.EOF and the base's errors unchanged.
}

func (b *spanBody) Close() error {
	b.span.End()

	return b.ReadCloser.Close() //nolint:wrapcheck // The base's error is returned unchanged.
}
