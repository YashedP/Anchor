package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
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
				{"problem_code", facts.ProblemCode},
				{"limiter", facts.Limiter},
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

// routeAttributes names the request's route for a log line, with the start of
// the path when no route of the app's own matched.
func routeAttributes(r *http.Request) []any {
	route, prefix := telemetry.RequestRoute(r)
	if prefix == "" {
		return []any{"route", route}
	}

	return []any{"route", route, "path_prefix", prefix}
}
