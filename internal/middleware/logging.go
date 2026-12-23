package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/clientip"
	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

type clientIPResolver interface {
	Resolve(request *http.Request) string
}

var _ clientIPResolver = (*clientip.Resolver)(nil)

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter

	statusCode int
	written    bool
}

var _ http.ResponseWriter = (*responseWriter)(nil)

func (rw *responseWriter) WriteHeader(code int) {
	if !rw.written {
		rw.statusCode = code
		rw.written = true
		rw.ResponseWriter.WriteHeader(code)
	}
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.written {
		rw.WriteHeader(http.StatusOK)
	}

	written, err := rw.ResponseWriter.Write(b)
	if err != nil {
		return written, fmt.Errorf("write response body: %w", err)
	}

	return written, nil
}

func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// RequestLogging writes one line for each request: what was asked for, how it was
// answered, and what the layers below learned about it. The route is the matched
// pattern, never the raw path, which can hold a credential
// (telemetry.RequestRoute). It also puts the client's checked address on the
// request's span. A request whose handler panicked has telemetry's own line
// instead.
//
// What a refused request came with (presentedCredential) is read from its headers
// after the answer, the same way whatever the answer was.
func RequestLogging(resolver clientIPResolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			address := resolver.Resolve(r)
			telemetry.RecordClientAddress(r.Context(), address)
			recordAddressSource(r, resolver)

			rw := &responseWriter{
				ResponseWriter: w,
				statusCode:     http.StatusOK,
				written:        false,
			}

			next.ServeHTTP(rw, r)

			recordUnserved(r, rw.statusCode)

			var credential, keyID string
			if rw.statusCode >= http.StatusBadRequest {
				credential, keyID = presentedCredential(r)
				recordCredential(r, credential, keyID)
			}

			facts := telemetry.FactsOf(r.Context())
			attributes := append([]any{"method", r.Method}, routeAttributes(r)...)
			attributes = append(attributes,
				"status", rw.statusCode,
				"duration_ms", time.Since(start).Milliseconds(),
				"remote_addr", address,
			)

			// This request's context is from before sign-in, so the caller is
			// named here and not by the logger.
			for _, field := range []struct{ key, value string }{
				{"content_type", mediaType(rw.Header().Get("Content-Type"))},
				{"problem_code", facts.ProblemCode},
				{"limiter", facts.Limiter},
				{"credential", credential},
				{"key_id", keyID},
				{"user_id", facts.UserID},
				{"session_id", facts.SessionID},
				{"api_key_id", facts.APIKeyID},
			} {
				if field.value != "" {
					attributes = append(attributes, field.key, field.value)
				}
			}

			attributes = append(attributes, decision.RecorderOf(r.Context()).LogAttrs()...)

			slog.InfoContext(r.Context(), "http request", attributes...)
		})
	}
}

// recordAddressSource says on the span where the client's address came from. When
// it is always "peer" behind a proxy, the proxy is not trusted and every user
// shares one rate limit.
func recordAddressSource(r *http.Request, resolver clientIPResolver) {
	if sourced, ok := resolver.(interface {
		Source(request *http.Request) string
	}); ok {
		trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("client.address_source", sourced.Source(r)))
	}
}

// recordUnserved gives the router's own 404 and 405 a problem code. They are plain
// text and go through nothing that would record one. An answer that has a code
// already, or that a catch-all of the app's gave with another status, keeps it.
func recordUnserved(r *http.Request, status int) {
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed || telemetry.FactsOf(r.Context()).ProblemCode != "" {
		return
	}

	switch telemetry.RouteMatch(r) {
	case telemetry.UnknownPath:
		telemetry.RecordProblem(r.Context(), "unknown_path")
	case telemetry.MethodNotAllowed:
		telemetry.RecordProblem(r.Context(), "method_not_allowed")
	}
}

// mediaType is a Content-Type without its parameters, and "other" for one that is
// not a plain word: an app may answer with the type somebody uploaded a file as.
func mediaType(contentType string) string {
	const longest = 80

	media, _, _ := strings.Cut(contentType, ";")
	media = strings.TrimSpace(media)

	if len(media) > longest || strings.ContainsFunc(media, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("/.+-", r)
	}) {
		return "other"
	}

	return media
}

// routeAttributes names the request's route for a log line. When no route of the
// app's own matched it adds why, and the start of the path as far as it is the
// app's own text.
func routeAttributes(r *http.Request) []any {
	route, prefix := telemetry.RequestRoute(r)
	attributes := []any{"route", route}

	if match := telemetry.RouteMatch(r); match != "" {
		attributes = append(attributes, "route_match", match)
	}

	if prefix != "" {
		attributes = append(attributes, "path_prefix", prefix)
	}

	return attributes
}
