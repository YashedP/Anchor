package middleware

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/YashedP/go-boilerplate/internal/ctxkeys"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const requestIDHeader = "X-Request-ID"

// RequestContext assigns server-owned correlation data to each request.
func RequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID, identified := identify(r)
		w.Header().Set(requestIDHeader, requestID)

		next.ServeHTTP(w, identified)
	})
}

// identify gives a request its id, on its span and for its lines.
func identify(r *http.Request) (string, *http.Request) {
	requestID := uuid.NewString()
	telemetry.RecordRequestID(r.Context(), requestID)

	return requestID, r.WithContext(ctxkeys.Set(r.Context(), ctxkeys.RequestID, requestID))
}
