package middleware

import (
	"net/http"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
)

const requestIDHeader = "X-Request-ID"

// RequestContext assigns server-owned correlation data to each request.
func RequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := uuid.NewString()
		w.Header().Set(requestIDHeader, requestID)

		trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("request.id", requestID))

		ctx := ctxkeys.Set(r.Context(), ctxkeys.RequestID, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
