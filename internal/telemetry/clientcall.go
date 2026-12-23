package telemetry

import (
	"context"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

// invalidName stands in for a name that is not one, such as a URL passed by
// mistake.
const invalidName = "invalid"

// ClientCall is the span of one outside call whose address must not be
// recorded. End it once.
type ClientCall struct {
	span trace.Span
}

// StartClientCall records an outside call by a name the app gives it, for a
// call whose path or query can hold a credential or a personal identifier. For
// every other call use ExternalHTTPTransport, which needs no code around the
// call and records the path.
//
//	call := telemetry.StartClientCall(ctx, "pushover.receipt", http.MethodGet, "api.pushover.net")
//	response, err := client.Do(request)
//	call.End(telemetry.StatusCode(response), err)
//
// operation is a fixed phrase in the code: lower-case letters, digits, dots,
// dashes and underscores. It is the span's name. host is the server's name
// alone. Anything else in either place is recorded as "invalid".
//
// The span holds the operation, method, host, status code, the error's kind and
// the duration. It never sees the request, so it can hold nothing of the path,
// query, headers or body, and nothing is added to what is sent: use a client
// whose transport is not wrapped. It counts against the client-span budget.
func StartClientCall(ctx context.Context, operation, method, host string) *ClientCall {
	operation = fixedName(operation)

	_, span := StartClientSpan(ctx, operation,
		attribute.String("client.operation", operation),
		semconv.HTTPRequestMethodKey.String(knownMethod(method, "_OTHER")),
		semconv.ServerAddress(hostName(host)),
	)

	return &ClientCall{span: span}
}

// SetAttributes adds facts the app knows about the call, such as a count or an
// id of its own. Never the address, a secret or an error's text.
func (c *ClientCall) SetAttributes(attributes ...attribute.KeyValue) {
	c.span.SetAttributes(attributes...)
}

// End records how the call ended and closes its span. status is the HTTP status
// code, or 0 when there was no answer; 400 and up is a failure. Of err only the
// kind is kept (ErrorKind), never its text. Only the first End counts.
func (c *ClientCall) End(status int, err error) {
	if status != 0 {
		recordClientStatus(c.span, status)
	}

	if err != nil {
		// A status says more than the type of the error made from it.
		if status < http.StatusBadRequest {
			c.span.SetAttributes(semconv.ErrorTypeKey.String(ErrorKind(err)))
		}

		c.span.SetStatus(codes.Error, "")
	}

	c.span.End()
}

// StatusCode is a response's status code, and 0 for no response.
func StatusCode(response *http.Response) int {
	if response == nil {
		return 0
	}

	return response.StatusCode
}

// fixedName returns name if it can be a fixed phrase of the code's own, and
// "invalid" if not.
func fixedName(name string) string {
	if name == "" || len(name) > maxFact || strings.ContainsFunc(name, func(char rune) bool {
		return (char < 'a' || char > 'z') && (char < '0' || char > '9') && !strings.ContainsRune("._-", char)
	}) {
		return invalidName
	}

	return name
}

// hostName returns host in lower case if it is a server's name or address, with
// or without a port, and "invalid" if it holds anything more.
func hostName(host string) string {
	host = strings.ToLower(host)
	if len(host) > maxHostInSpanName || strings.ContainsFunc(host, func(char rune) bool {
		return (char < 'a' || char > 'z') && (char < '0' || char > '9') && !strings.ContainsRune(".-_:[]", char)
	}) {
		return invalidName
	}

	return host
}
